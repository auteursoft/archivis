package web

import (
	"database/sql"
	"fmt"
	"math/rand"
	"net/http"
	"net/url"
	"strings"
	"testing"
	"time"

	"github.com/auteursoft/archivis/internal/catalog"
	"github.com/auteursoft/archivis/internal/indexer"
	"github.com/auteursoft/archivis/internal/ml"
	"github.com/auteursoft/archivis/internal/store"
	"github.com/auteursoft/archivis/internal/vindex"
)

// waitJob waits for the model job under way to end, and returns it.
func waitJob(t *testing.T, s *Server) modelJob {
	t.Helper()
	deadline := time.Now().Add(60 * time.Second)
	for {
		s.mmu.Lock()
		j := s.modelJob
		running := j != nil && j.Running
		var cp modelJob
		if j != nil {
			cp = *j
		}
		s.mmu.Unlock()
		if !running {
			return cp
		}
		if time.Now().After(deadline) {
			t.Fatal("the model job did not end")
		}
		time.Sleep(20 * time.Millisecond)
	}
}

// misnamedFaces catalogues Ada's faces (one direction) and Carol's
// (another), names Ada's and one of Carol's "Ada", and returns that one.
func misnamedFaces(t *testing.T, cat *catalog.Catalog) (misnamed int64, carol []int64) {
	t.Helper()
	rng := rand.New(rand.NewSource(1))
	face := func(dir int) []byte {
		v := make([]float32, 512)
		for i := range v {
			v[i] = float32(0.01 * rng.NormFloat64())
		}
		v[dir] += 1
		return vindex.EncodeF16(ml.Normalize(v))
	}
	var rs []*store.Result
	for i, dir := range []int{0, 0, 0, 0, 2, 2, 2, 2} {
		p := fmt.Sprintf("/m/%d.jpg", i)
		rs = append(rs, &store.Result{Photo: store.Photo{Path: p, Size: 1, MTime: 1, Fingerprint: fmt.Sprintf("%032x", i+1), Version: store.SchemaVersion, FaceCount: 1},
			Faces: []store.Face{{X1: .1, Y1: .1, X2: .3, Y2: .4, Score: .9, WidthPx: 120, Embedding: face(dir)}}})
	}
	if err := cat.Store.Save(rs); err != nil {
		t.Fatal(err)
	}
	if err := cat.Refresh(); err != nil {
		t.Fatal(err)
	}
	var ada []int64
	for i, r := range rs {
		if i < 4 {
			ada = append(ada, r.Faces[0].ID)
		} else {
			carol = append(carol, r.Faces[0].ID)
		}
	}
	misnamed = carol[0]
	if _, err := cat.Store.LabelFaces("Ada", append(ada, misnamed)); err != nil {
		t.Fatal(err)
	}
	return misnamed, carol[1:]
}

// The Models page is for admins; it lists a misnamed face with what it
// caused, and taking the name off and matching again undoes it.
func TestModelsFaces(t *testing.T) {
	s, cat, _ := accountsServer(t)
	misnamed, carol := misnamedFaces(t, cat)
	ed, _ := signIn(t, s, cat, "ed", store.RoleEditor)
	if rec := ed.do("GET", "/admin/models", nil); rec.Code != http.StatusForbidden {
		t.Fatalf("an editor saw the Models page: %d", rec.Code)
	}
	if rec := ed.do("POST", "/admin/models/unlabel", url.Values{"face": {fmt.Sprint(misnamed)}}); rec.Code != http.StatusForbidden {
		t.Fatalf("an editor took a name off: %d", rec.Code)
	}
	admin := &browser{t: t, h: s.Handler()}
	admin.login("root", testPassword)
	// matching waits for an index run, which saves faces anew and keeps
	// only their names given by hand
	unlock, err := indexer.LockIndex(cat.Layout.Dir)
	if err != nil {
		t.Fatal(err)
	}
	admin.do("POST", "/admin/models/match", nil)
	j := waitJob(t, s)
	unlock()
	if auto, _ := cat.Store.AutoLabelled(); !strings.Contains(j.Err, "already running") || len(auto) != 0 {
		t.Fatalf("matched during an index run: %+v; auto-labelled %v", j, auto)
	}
	if rec := admin.do("POST", "/admin/models/match", nil); rec.Code != http.StatusSeeOther {
		t.Fatalf("match: %d", rec.Code)
	}
	if j := waitJob(t, s); j.Err != "" || !strings.Contains(strings.Join(j.Result, " "), fmt.Sprintf("Auto-labelled %d faces", len(carol))) {
		t.Fatalf("match job: %+v", j)
	}
	page := admin.do("GET", "/admin/models", nil).Body.String()
	mustContain(t, "models page", page, "Aesthetic score", "People", "Faces that may be misnamed", "Named <b>Ada</b>",
		fmt.Sprintf("<b>%d</b> faces were auto-labelled Ada", len(carol)), `name="face" value="`+fmt.Sprint(misnamed)+`"`, "Fixed models")
	if rec := admin.do("POST", "/admin/models/unlabel", url.Values{"face": {fmt.Sprint(misnamed)}}); rec.Code != http.StatusSeeOther {
		t.Fatalf("unlabel: %d %s", rec.Code, rec.Body)
	}
	admin.do("POST", "/admin/models/match", nil)
	waitJob(t, s)
	if auto, _ := cat.Store.AutoLabelled(); len(auto) != 0 {
		t.Fatalf("auto-labels left after the fix: %v", auto)
	}
	if strings.Contains(admin.do("GET", "/admin/models", nil).Body.String(), "Named <b>Ada</b>") {
		t.Fatal("still listed")
	}
	// a face that is not named can't be kept or renamed
	if rec := admin.do("POST", "/admin/models/keep", url.Values{"face": {fmt.Sprint(misnamed)}}); rec.Code != http.StatusBadRequest {
		t.Fatalf("keep an unnamed face: %d", rec.Code)
	}
}

// Keeping a suspect face takes it off the list; naming it someone else
// moves it.
func TestModelsKeepAndRename(t *testing.T) {
	s, cat, _ := newTestServer(t) // without accounts: anyone the server admits
	misnamed, _ := misnamedFaces(t, cat)
	b := &browser{t: t, h: s.Handler()}
	if rec := b.do("POST", "/admin/models/keep", url.Values{"face": {fmt.Sprint(misnamed)}}); rec.Code != http.StatusSeeOther {
		t.Fatalf("keep: %d", rec.Code)
	}
	if strings.Contains(b.do("GET", "/admin/models", nil).Body.String(), "Named <b>Ada</b>") {
		t.Fatal("a kept face is listed")
	}
	carol, _ := cat.Store.EnsurePerson("Carol")
	if rec := b.do("POST", "/admin/models/rename", url.Values{"face": {fmt.Sprint(misnamed)}, "person": {fmt.Sprint(carol)}}); rec.Code != http.StatusSeeOther {
		t.Fatalf("rename: %d", rec.Code)
	}
	if fs, _ := cat.Store.FacesByID([]int64{misnamed}); fs[0].PersonID.Int64 != carol || fs[0].PersonSource.String != "manual" {
		t.Fatalf("renamed to %+v", fs[0])
	}
	if rec := b.do("POST", "/admin/models/rename", url.Values{"face": {fmt.Sprint(misnamed)}, "person": {"999999"}}); rec.Code != http.StatusBadRequest {
		t.Fatalf("to nobody: %d", rec.Code)
	}
	// the match settings
	if rec := b.do("POST", "/admin/models/match-settings", url.Values{"match_threshold": {"60"}, "match_margin": {"12"}}); rec.Code != http.StatusSeeOther {
		t.Fatalf("settings: %d", rec.Code)
	}
	if v := cat.Store.GetSettings(); v.MatchThreshold != 60 || v.MatchMargin != 12 {
		t.Fatalf("settings: %+v", v)
	}
	if rec := b.do("POST", "/admin/models/match-settings", url.Values{"match_threshold": {"95"}, "match_margin": {"12"}}); rec.Code != http.StatusBadRequest {
		t.Fatalf("out of range: %d", rec.Code)
	}
}

// judgedPhotos catalogues n photos with CLIP embeddings, rated by raters
// who agree, and one rater who rates the opposite way; it returns the
// feedback ids of that rater's judgements.
func judgedPhotos(t *testing.T, cat *catalog.Catalog, n int) []int64 {
	t.Helper()
	rng := rand.New(rand.NewSource(9))
	b := ml.DefaultAesthetic()
	taste := make([]float32, 512)
	taste[7] = 1
	var rs []*store.Result
	var xs [][]float32
	for i := 0; i < n; i++ {
		x := make([]float32, 512)
		for j := range x {
			x[j] = float32(rng.NormFloat64())
		}
		t := float32(rng.NormFloat64())
		x = ml.Normalize(x)
		x[7] += 0.5 * t
		x = ml.Normalize(x)
		xs = append(xs, x)
		p := fmt.Sprintf("/j/%d.jpg", i)
		rs = append(rs, &store.Result{Photo: store.Photo{Path: p, Size: 1, MTime: 1, Fingerprint: fmt.Sprintf("%032x", 1000+i), Version: store.SchemaVersion, CLIP: vindex.EncodeF16(x)}})
	}
	if err := cat.Store.Save(rs); err != nil {
		t.Fatal(err)
	}
	var zed []int64
	for i, r := range rs {
		base := float64(b.Score(xs[i]))
		like := 3 * float64(ml.Dot(taste, xs[i]))
		rater, y := []string{"ann", "bob"}[i%2], base+like
		if i%3 == 0 {
			rater, y = "zed", base-like
		}
		id, err := cat.Store.AddFeedback(store.Feedback{PhotoID: r.Photo.ID, Rater: rater, Rating: sql.NullFloat64{Float64: min(max(y, 0), 10), Valid: true}})
		if err != nil {
			t.Fatal(err)
		}
		if rater == "zed" {
			zed = append(zed, id)
		}
	}
	return zed
}

// Checking the feedback runs in the background and lists what it found;
// judgements and raters are left out of training and taken back; training
// saves a model and joins it to the blend, and waits for an index run.
func TestModelsFeedback(t *testing.T) {
	s, cat, _ := newTestServer(t)
	if _, err := indexer.SyncAesthetics(cat.Store, ml.DefaultAesthetic()); err != nil {
		t.Fatal(err)
	}
	zed := judgedPhotos(t, cat, 150)
	b := &browser{t: t, h: s.Handler()}
	mustContain(t, "before checking", b.do("GET", "/admin/models", nil).Body.String(), "Not checked since the server started")
	if rec := b.do("POST", "/admin/models/check", nil); rec.Code != http.StatusSeeOther {
		t.Fatalf("check: %d", rec.Code)
	}
	if j := waitJob(t, s); j.Err != "" {
		t.Fatalf("check job: %+v", j)
	}
	page := b.do("GET", "/admin/models", nil).Body.String()
	mustContain(t, "after checking", page, "Checked 150 judgements", `<tr class="hurts"><td>zed</td>`, `name="rater" value="zed"`)
	// one judgement out, and back
	if rec := b.do("POST", "/admin/models/exclude", url.Values{"id": {fmt.Sprint(zed[0])}}); rec.Code != http.StatusSeeOther {
		t.Fatalf("exclude: %d", rec.Code)
	}
	if fb, _, _ := cat.Store.LatestFeedback(""); len(fb) != 149 {
		t.Fatalf("%d judgements left in training", len(fb))
	}
	mustContain(t, "left out", b.do("GET", "/admin/models", nil).Body.String(), "Left out of training", "1 judgements left out")
	b.do("POST", "/admin/models/include", url.Values{"id": {fmt.Sprint(zed[0])}})
	if fb, _, _ := cat.Store.LatestFeedback(""); len(fb) != 150 {
		t.Fatalf("taken back: %d", len(fb))
	}
	// the rater out
	b.do("POST", "/admin/models/exclude", url.Values{"rater": {"zed"}})
	if fb, _, _ := cat.Store.LatestFeedback(""); len(fb) != 100 {
		t.Fatalf("without zed: %d", len(fb))
	}
	mustContain(t, "rater out", b.do("GET", "/admin/models", nil).Body.String(), "Every judgement of <b>zed</b>", "zed 50 <span class=\"bad\">(left out)</span>")
	// training waits for an index run
	unlock, err := indexer.LockIndex(cat.Layout.Dir)
	if err != nil {
		t.Fatal(err)
	}
	b.do("POST", "/admin/models/train", url.Values{"force": {"1"}})
	j := waitJob(t, s)
	unlock()
	if !strings.Contains(j.Err, "already running") {
		t.Fatalf("trained during an index run: %+v", j)
	}
	before, _ := cat.Store.AestheticModels()
	b.do("POST", "/admin/models/train", url.Values{"force": {"1"}})
	if j := waitJob(t, s); j.Err != "" || !strings.Contains(strings.Join(j.Result, " "), "added to the blend") {
		t.Fatalf("train: %+v", j)
	}
	after, _ := cat.Store.AestheticModels()
	if len(after) != len(before)+1 {
		t.Fatalf("models: %d -> %d", len(before), len(after))
	}
	// back to the built-in model alone
	f := url.Values{}
	for _, m := range after {
		if m.Kind == "builtin" {
			f.Set("on_"+m.ID, "1")
			f.Set("w_"+m.ID, "1")
		}
	}
	b.do("POST", "/admin/models/blend", f)
	if j := waitJob(t, s); j.Err != "" {
		t.Fatalf("blend: %+v", j)
	}
	for _, m := range mustModels(t, cat) {
		if m.Active != (m.Kind == "builtin") {
			t.Fatalf("%s active %v", m.ID, m.Active)
		}
	}
	if rec := b.do("POST", "/admin/models/blend", url.Values{}); rec.Code != http.StatusBadRequest {
		t.Fatalf("an empty blend: %d", rec.Code)
	}
}

func mustModels(t *testing.T, cat *catalog.Catalog) []store.AestheticModel {
	t.Helper()
	ms, err := cat.Store.AestheticModels()
	if err != nil {
		t.Fatal(err)
	}
	return ms
}

// One model job at a time.
func TestModelsOneJobAtATime(t *testing.T) {
	s, _, _ := newTestServer(t)
	release := make(chan struct{})
	if err := s.startModelJob("a slow job", false, func() ([]string, error) { <-release; return nil, nil }); err != nil {
		t.Fatal(err)
	}
	b := &browser{t: t, h: s.Handler()}
	rec := b.do("POST", "/admin/models/check", nil)
	close(release)
	if rec.Code != http.StatusBadRequest || !strings.Contains(rec.Body.String(), "a slow job is under way") {
		t.Fatalf("a second job: %d %s", rec.Code, rec.Body)
	}
	waitJob(t, s)
}
