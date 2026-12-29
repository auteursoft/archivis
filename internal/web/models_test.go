package web

import (
	"database/sql"
	"encoding/json"
	"fmt"
	"html"
	"html/template"
	"math/rand"
	"net/http"
	"net/url"
	"path/filepath"
	"regexp"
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

// shownFace is what the forms of a face say of which face they are for,
// as the Models page shows it now.
func shownFace(t *testing.T, cat *catalog.Catalog, face int64) string {
	t.Helper()
	fs, err := cat.Store.FacesByID([]int64{face})
	if err != nil || len(fs) != 1 {
		t.Fatal(fs, err)
	}
	ps, err := cat.Store.Photos([]int64{fs[0].PhotoID})
	if err != nil || len(ps) != 1 {
		t.Fatal(ps, err)
	}
	return faceShown(fs[0].Place(ps[0].Fingerprint))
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
	ada, _ := cat.Store.PersonByName("Ada") // the forms say who the page showed the face named
	if rec := admin.do("POST", "/admin/models/unlabel", url.Values{"face": {fmt.Sprint(misnamed)}, "was": {fmt.Sprint(ada.ID)}, "shown": {shownFace(t, cat, misnamed)}}); rec.Code != http.StatusSeeOther {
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
	ada, _ := cat.Store.PersonByName("Ada") // the forms say who the page showed the face named
	if rec := b.do("POST", "/admin/models/keep", url.Values{"face": {fmt.Sprint(misnamed)}, "was": {fmt.Sprint(ada.ID)}, "shown": {shownFace(t, cat, misnamed)}}); rec.Code != http.StatusSeeOther {
		t.Fatalf("keep: %d", rec.Code)
	}
	if strings.Contains(b.do("GET", "/admin/models", nil).Body.String(), "Named <b>Ada</b>") {
		t.Fatal("a kept face is listed")
	}
	carol, _ := cat.Store.EnsurePerson("Carol")
	if rec := b.do("POST", "/admin/models/rename", url.Values{"face": {fmt.Sprint(misnamed)}, "was": {fmt.Sprint(ada.ID)}, "shown": {shownFace(t, cat, misnamed)}, "person": {fmt.Sprint(carol)}}); rec.Code != http.StatusSeeOther {
		t.Fatalf("rename: %d", rec.Code)
	}
	if fs, _ := cat.Store.FacesByID([]int64{misnamed}); fs[0].PersonID.Int64 != carol || fs[0].PersonSource.String != "manual" {
		t.Fatalf("renamed to %+v", fs[0])
	}
	if rec := b.do("POST", "/admin/models/rename", url.Values{"face": {fmt.Sprint(misnamed)}, "was": {fmt.Sprint(carol)}, "shown": {shownFace(t, cat, misnamed)}, "person": {"999999"}}); rec.Code != http.StatusBadRequest {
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

// Matching from the People page (naming faces, or Re-match all faces)
// waits its turn as the Models page's does: an index run saves faces anew,
// so nothing is matched while one runs. The name given is saved all the
// same.
func TestPeopleMatchingNotDuringAnIndex(t *testing.T) {
	s, cat, _ := newTestServer(t)
	f1, f2 := twoFaces(t, cat)
	auto := func() bool {
		fs, _ := cat.Store.FacesForPhoto(cat.PhotoOfFace(f2))
		return fs[0].PersonID.Valid
	}
	unlock, err := indexer.LockIndex(cat.Layout.Dir)
	if err != nil {
		t.Fatal(err)
	}
	rec := jsonPost(s.Handler(), "/api/assign", fmt.Sprintf(`{"name":"Grace","faces":[%d],"match":true}`, f1))
	var resp struct {
		Assigned  int    `json:"assigned"`
		Later     string `json:"auto_later"`
		AutoError string `json:"auto_error"`
	}
	json.Unmarshal(rec.Body.Bytes(), &resp)
	if rec.Code != http.StatusOK || resp.Assigned != 1 || resp.Later == "" || resp.AutoError != "" {
		t.Fatalf("assign during an index: %d %s", rec.Code, rec.Body)
	}
	if auto() {
		t.Fatal("matched during an index run")
	}
	if rec := jsonPost(s.Handler(), "/api/match", `{}`); rec.Code != http.StatusConflict || !strings.Contains(rec.Body.String(), "try again") {
		t.Fatalf("re-match during an index: %d %s", rec.Code, rec.Body)
	}
	if auto() {
		t.Fatal("matched during an index run")
	}
	unlock()
	if rec := jsonPost(s.Handler(), "/api/match", `{}`); rec.Code != http.StatusOK || !auto() {
		t.Fatalf("re-match after it: %d %s", rec.Code, rec.Body)
	}
	// and the lock is let go again
	unlock, err = indexer.LockIndex(cat.Layout.Dir)
	if err != nil {
		t.Fatal(err)
	}
	unlock()
}

// Matching works on the faces as they are once it has the lock, not as
// the server last loaded them: an index run since may have added faces, or
// given a face's number to another.
func TestMatchingUsesTheFacesAsTheyAreNow(t *testing.T) {
	// the faces of a.jpg (named Ada) and b.jpg are loaded; then an index
	// adds c.jpg, a face like them, and b.jpg's becomes someone else's
	setup := func(t *testing.T) (*Server, *catalog.Catalog, func(string) bool) {
		s, cat, _ := newTestServer(t)
		f1, _ := twoFaces(t, cat)
		if _, err := cat.Store.LabelFaces("Grace", []int64{f1}); err != nil {
			t.Fatal(err)
		}
		like, other := make([]byte, 1024), make([]byte, 1024)
		like[0], like[1] = 0x00, 0x3C
		other[2], other[3] = 0x00, 0x3C
		var rs []*store.Result
		for i, p := range []string{"/c.jpg", "/b.jpg"} { // c's face first: it can take the number b's had
			emb := [][]byte{like, other}[i]
			rs = append(rs, &store.Result{
				Photo: store.Photo{Path: p, Size: 2, MTime: 2, Fingerprint: p + "2", Version: store.SchemaVersion, FaceCount: 1},
				Faces: []store.Face{{X1: .1, Y1: .1, X2: .3, Y2: .4, Score: .9, Embedding: emb}},
			})
		}
		if err := cat.Store.Save(rs); err != nil {
			t.Fatal(err)
		}
		return s, cat, func(path string) bool {
			for _, r := range rs {
				if r.Photo.Path == path {
					fs, err := cat.Store.FacesForPhoto(r.Photo.ID)
					if err != nil || len(fs) != 1 {
						t.Fatalf("%s: %v %v", path, fs, err)
					}
					return fs[0].PersonID.Valid
				}
			}
			t.Fatal("no " + path)
			return false
		}
	}
	check := func(t *testing.T, named func(string) bool) {
		t.Helper()
		if !named("/c.jpg") || named("/b.jpg") {
			t.Fatalf("matched on faces from before: the new one like Grace's %v, the one no longer like it %v", named("/c.jpg"), named("/b.jpg"))
		}
	}
	t.Run("people page", func(t *testing.T) {
		s, _, named := setup(t)
		if rec := jsonPost(s.Handler(), "/api/match", `{}`); rec.Code != http.StatusOK {
			t.Fatalf("%d %s", rec.Code, rec.Body)
		}
		check(t, named)
	})
	t.Run("models page", func(t *testing.T) {
		s, _, named := setup(t)
		b := &browser{t: t, h: s.Handler()}
		if rec := b.do("POST", "/admin/models/match", nil); rec.Code != http.StatusSeeOther {
			t.Fatalf("%d %s", rec.Code, rec.Body)
		}
		if j := waitJob(t, s); j.Err != "" {
			t.Fatal(j.Err)
		}
		check(t, named)
	})
}

// Names given at the same moment each have their match: one waits for
// another's, not taking it for an index run.
func TestPeopleMatchesTakeTurns(t *testing.T) {
	s, cat, _ := newTestServer(t)
	f1, _ := twoFaces(t, cat)
	h := s.Handler()
	const n = 16
	out := make(chan string, n)
	for range n {
		go func() {
			out <- jsonPost(h, "/api/assign", fmt.Sprintf(`{"name":"Grace","faces":[%d],"match":true}`, f1)).Body.String()
		}()
	}
	for range n {
		if b := <-out; !strings.Contains(b, `"auto":1`) || strings.Contains(b, "auto_") {
			t.Errorf("a match gave way to another: %s", b)
		}
	}
}

// The raters' check offers to leave out a rater who hurts only when the
// others together have more judgements: for an owner with most of them it
// says that tastes differ, with the numbers, and offers nothing.
func TestModelsRaterCheckDoesNotOfferTheMajority(t *testing.T) {
	s, _, _ := newTestServer(t)
	s.mmu.Lock()
	s.feedbackChecked = &feedbackChecked{At: time.Now(), Check: &indexer.FeedbackCheck{Samples: 370, RMSE: 1, Raters: []indexer.RaterCheck{
		{Rater: "owner", Judgements: 300, Others: 70, With: 0.75, Without: 0.41, Hurts: true},
		{Rater: "guest", Judgements: 30, Others: 340, With: 0.80, Without: 0.40, Hurts: true},
		{Rater: "pal", Judgements: 40, Others: 330, With: 0.50, Without: 0.50},
	}}}
	s.mmu.Unlock()
	page := (&browser{t: t, h: s.Handler()}).do("GET", "/admin/models", nil).Body.String()
	mustContain(t, "raters", page, `name="rater" value="guest"`, `<tr class="hurts"><td>guest</td>`,
		"tastes differ", "300 judgements", "the others 70", "helps, or makes no difference")
	for _, not := range []string{`name="rater" value="owner"`, `<tr class="hurts"><td>owner</td>`, "Leave owner", `name="rater" value="pal"`} {
		if strings.Contains(page, not) {
			t.Errorf("the page has %q", not)
		}
	}
}

// The forms of a suspect face say who the page showed it named. If it has
// been named someone else since (the page may be hours old, and a face's
// number can pass to another face), nothing is changed and the page says
// so; a form that does not say is refused.
func TestModelsStaleFaceForm(t *testing.T) {
	s, cat, _ := newTestServer(t)
	misnamed, _ := misnamedFaces(t, cat)
	ada, err := cat.Store.PersonByName("Ada")
	if err != nil || ada == nil {
		t.Fatalf("Ada: %v %v", ada, err)
	}
	b := &browser{t: t, h: s.Handler()}
	was := fmt.Sprint(ada.ID)
	mustContain(t, "the forms", b.do("GET", "/admin/models", nil).Body.String(),
		`name="face" value="`+fmt.Sprint(misnamed)+`"><input type="hidden" name="was" value="`+was+`"`)
	// meanwhile it is named Carol by hand, on the People page
	carol, err := cat.Store.LabelFaces("Carol", []int64{misnamed})
	if err != nil {
		t.Fatal(err)
	}
	dan, _ := cat.Store.EnsurePerson("Dan")
	isCarols := func(what string) {
		t.Helper()
		fs, err := cat.Store.FacesByID([]int64{misnamed})
		if err != nil || len(fs) != 1 {
			t.Fatalf("%s: %d faces, %v", what, len(fs), err)
		}
		if fs[0].PersonID.Int64 != carol || fs[0].PersonSource.String != "manual" {
			t.Fatalf("%s: the name given by hand since is gone: person %d (%q), not %d", what, fs[0].PersonID.Int64, fs[0].PersonSource.String, carol)
		}
		if kept, _ := cat.Store.KeptLabels(); len(kept) != 0 {
			t.Fatalf("%s: kept, as someone the page did not show: %v", what, kept)
		}
	}
	for _, c := range []struct {
		action string
		form   url.Values
	}{
		{"unlabel", url.Values{"face": {fmt.Sprint(misnamed)}, "was": {was}, "shown": {shownFace(t, cat, misnamed)}}},
		{"rename", url.Values{"face": {fmt.Sprint(misnamed)}, "was": {was}, "shown": {shownFace(t, cat, misnamed)}, "person": {fmt.Sprint(dan)}}},
		{"keep", url.Values{"face": {fmt.Sprint(misnamed)}, "was": {was}, "shown": {shownFace(t, cat, misnamed)}}},
	} {
		rec := b.do("POST", "/admin/models/"+c.action, c.form)
		isCarols("a stale " + c.action)
		if rec.Code != http.StatusSeeOther || !strings.Contains(rec.Header().Get("Location"), "done=stale") {
			t.Fatalf("a stale %s: %d to %q", c.action, rec.Code, rec.Header().Get("Location"))
		}
		// a form that does not say who the page showed
		c.form.Del("was")
		if rec := b.do("POST", "/admin/models/"+c.action, c.form); rec.Code != http.StatusBadRequest {
			t.Fatalf("%s without the person shown: %d", c.action, rec.Code)
		}
		isCarols(c.action + " without the person shown")
	}
	mustContain(t, "the notice", b.do("GET", "/admin/models?done=stale", nil).Body.String(), "Nothing was changed", "named someone else since")
	// as the page shows it now, the form works
	if rec := b.do("POST", "/admin/models/unlabel", url.Values{"face": {fmt.Sprint(misnamed)}, "was": {fmt.Sprint(carol)}, "shown": {shownFace(t, cat, misnamed)}}); rec.Code != http.StatusSeeOther ||
		!strings.Contains(rec.Header().Get("Location"), "done=unlabelled") {
		t.Fatalf("unlabel: %d %s", rec.Code, rec.Body)
	}
	if fs, _ := cat.Store.FacesByID([]int64{misnamed}); fs[0].PersonID.Valid {
		t.Fatalf("still named: %+v", fs[0])
	}
}

var hiddenInput = regexp.MustCompile(`<input type="hidden" name="([^"]+)" value="([^"]*)">`)

// suspectForm returns the form the Models page has for a face and an
// action, as a browser sends it.
func suspectForm(t *testing.T, page, action string, face int64) url.Values {
	t.Helper()
	for _, part := range strings.Split(page, `<form method="post" action="/admin/models/`+action+`">`)[1:] {
		part, _, _ = strings.Cut(part, "</form>")
		f := url.Values{}
		for _, m := range hiddenInput.FindAllStringSubmatch(part, -1) {
			f.Set(m[1], html.UnescapeString(m[2]))
		}
		if f.Get("face") == fmt.Sprint(face) {
			return f
		}
	}
	t.Fatalf("the page has no %s form for face %d", action, face)
	return nil
}

// The forms of a suspect face say which face the page showed: its photo's
// content and its place there, not only its number. A photo indexed again
// has its faces saved anew, and a number given up goes to the next face
// saved: if another face has the number since, named the same person,
// nothing is changed and the page says so. The same face found again at
// the same place is the one shown, whatever its number.
func TestModelsFaceFormForAnotherFace(t *testing.T) {
	s, cat, _ := newTestServer(t)
	misnamed, _ := misnamedFaces(t, cat)
	ada, err := cat.Store.PersonByName("Ada")
	if err != nil || ada == nil {
		t.Fatalf("Ada: %v %v", ada, err)
	}
	fs, err := cat.Store.FacesByID([]int64{misnamed})
	if err != nil || len(fs) != 1 {
		t.Fatal(fs, err)
	}
	ps, err := cat.Store.Photos([]int64{fs[0].PhotoID})
	if err != nil || len(ps) != 1 {
		t.Fatal(ps, err)
	}
	// index saves the photo again, with that content and that face found
	index := func(fingerprint string, f store.Face) store.Face {
		t.Helper()
		r := &store.Result{Photo: store.Photo{Path: ps[0].Path, Size: 1, MTime: 1, Fingerprint: fingerprint, Version: store.SchemaVersion, FaceCount: 1},
			Faces: []store.Face{{X1: f.X1, Y1: f.Y1, X2: f.X2, Y2: f.Y2, Score: .9, WidthPx: 120, Embedding: f.Embedding}}}
		if err := cat.Store.Save([]*store.Result{r}); err != nil {
			t.Fatal(err)
		}
		if err := cat.Refresh(); err != nil {
			t.Fatal(err)
		}
		now, err := cat.Store.FacesByID([]int64{r.Faces[0].ID})
		if err != nil || len(now) != 1 {
			t.Fatal(now, err)
		}
		return now[0]
	}
	// indexed again unchanged, the face has the largest number there is
	shown := index(ps[0].Fingerprint, fs[0])
	if shown.ID == misnamed || shown.PersonID.Int64 != ada.ID {
		t.Fatalf("found again: face %d (was %d), named %d", shown.ID, misnamed, shown.PersonID.Int64)
	}
	b := &browser{t: t, h: s.Handler()}
	page := b.do("GET", "/admin/models", nil).Body.String()
	unlabel, keep := suspectForm(t, page, "unlabel", shown.ID), suspectForm(t, page, "keep", shown.ID)
	dan, _ := cat.Store.EnsurePerson("Dan")
	rename := url.Values{"person": {fmt.Sprint(dan)}}
	for k, v := range unlabel {
		rename[k] = v
	}
	// indexed once more, unchanged: the face found at the same place is the
	// one the page showed, and the form holds
	if again := index(ps[0].Fingerprint, fs[0]); again.ID != shown.ID || again.PersonID.Int64 != ada.ID {
		t.Fatalf("found once more: face %d (was %d), named %d", again.ID, shown.ID, again.PersonID.Int64)
	}
	if rec := b.do("POST", "/admin/models/keep", keep); rec.Code != http.StatusSeeOther || !strings.Contains(rec.Header().Get("Location"), "done=kept") {
		t.Fatalf("keep the face shown, its photo indexed again: %d to %q", rec.Code, rec.Header().Get("Location"))
	}
	if kept, _ := cat.Store.KeptLabels(); kept[shown.ID] != ada.ID {
		t.Fatalf("kept: %v", kept)
	}
	// then the file is replaced by another picture, with one face elsewhere
	// in it: it gets the number, and is named Ada by hand
	other := index(strings.Repeat("e", 32), store.Face{X1: .6, Y1: .5, X2: .8, Y2: .9, Embedding: fs[0].Embedding})
	if other.ID != shown.ID || other.PersonID.Valid {
		t.Fatalf("the other face is %d (the one shown was %d), named %d", other.ID, shown.ID, other.PersonID.Int64)
	}
	if _, err := cat.Store.LabelFaces("Ada", []int64{other.ID}); err != nil {
		t.Fatal(err)
	}
	isAdas := func(what string) {
		t.Helper()
		now, err := cat.Store.FacesByID([]int64{other.ID})
		if err != nil || len(now) != 1 {
			t.Fatalf("%s: %d faces, %v", what, len(now), err)
		}
		if now[0].PersonID.Int64 != ada.ID || now[0].PersonSource.String != "manual" {
			t.Fatalf("%s: the name of the face that has the number now is gone: person %d (%q), not %d", what, now[0].PersonID.Int64, now[0].PersonSource.String, ada.ID)
		}
		if kept, _ := cat.Store.KeptLabels(); len(kept) != 0 {
			t.Fatalf("%s: kept, a face the page did not show: %v", what, kept)
		}
	}
	isAdas("before")
	for _, c := range []struct {
		action string
		form   url.Values
	}{{"unlabel", unlabel}, {"rename", rename}, {"keep", keep}} {
		rec := b.do("POST", "/admin/models/"+c.action, c.form)
		isAdas(c.action + " by a form for another face")
		if rec.Code != http.StatusSeeOther || !strings.Contains(rec.Header().Get("Location"), "done=stale") {
			t.Fatalf("%s by a form for another face: %d to %q", c.action, rec.Code, rec.Header().Get("Location"))
		}
		// a form that does not say which face the page showed
		c.form.Del("shown")
		if rec := b.do("POST", "/admin/models/"+c.action, c.form); rec.Code != http.StatusBadRequest {
			t.Fatalf("%s without the face shown: %d", c.action, rec.Code)
		}
		isAdas(c.action + " without the face shown")
	}
	mustContain(t, "the notice", b.do("GET", "/admin/models?done=stale", nil).Body.String(), "Nothing was changed", "indexed again")
}

// Leave it out acts on the judgement the page showed. If its rater has
// judged the photo again since the check, nothing is left out and the page
// says so; and a judgement left out whose rater judges the photo again is
// no longer listed as left out, since the new judgement counts.
func TestModelsStaleExclusion(t *testing.T) {
	s, cat, _ := newTestServer(t)
	zed := judgedPhotos(t, cat, 30)
	b := &browser{t: t, h: s.Handler()}
	shown, _, err := cat.Store.LatestFeedback("zed")
	if err != nil || len(shown) == 0 || shown[0].ID != zed[0] {
		t.Fatalf("zed's judgements: %v %v", shown, err)
	}
	inTraining := func() int {
		t.Helper()
		fb, _, err := cat.Store.LatestFeedback("")
		if err != nil {
			t.Fatal(err)
		}
		return len(fb)
	}
	// zed rates the photo again after the page listed the first rating
	again, err := cat.Store.AddFeedback(store.Feedback{PhotoID: shown[0].PhotoID, Rater: "zed", Rating: sql.NullFloat64{Float64: 5, Valid: true}})
	if err != nil {
		t.Fatal(err)
	}
	rec := b.do("POST", "/admin/models/exclude", url.Values{"id": {fmt.Sprint(zed[0])}})
	if inTraining() != 30 {
		t.Fatalf("zed's new rating was left out with the one the page showed: %d in training", inTraining())
	}
	if rec.Code != http.StatusSeeOther || !strings.Contains(rec.Header().Get("Location"), "done=judged-again") {
		t.Fatalf("a stale exclusion: %d to %q", rec.Code, rec.Header().Get("Location"))
	}
	mustContain(t, "the notice", b.do("GET", "/admin/models?done=judged-again", nil).Body.String(), "Nothing was left out", "Check the feedback again")
	// the rating that counts now is left out, and listed with its value
	if rec := b.do("POST", "/admin/models/exclude", url.Values{"id": {fmt.Sprint(again)}}); rec.Code != http.StatusSeeOther ||
		!strings.Contains(rec.Header().Get("Location"), "done=excluded") || inTraining() != 29 {
		t.Fatalf("exclude: %d to %q; %d in training", rec.Code, rec.Header().Get("Location"), inTraining())
	}
	mustContain(t, "left out", b.do("GET", "/admin/models", nil).Body.String(), "1 judgements left out", `<b>zed</b>: 5`,
		`action="/admin/models/include"><input type="hidden" name="id" value="`+fmt.Sprint(again)+`"`)
	// zed rates it once more: that counts, and nothing is listed as left out
	if _, err := cat.Store.AddFeedback(store.Feedback{PhotoID: shown[0].PhotoID, Rater: "zed", Rating: sql.NullFloat64{Float64: 6, Valid: true}}); err != nil {
		t.Fatal(err)
	}
	page := b.do("GET", "/admin/models", nil).Body.String()
	if inTraining() != 30 || strings.Contains(page, "Left out of training") || strings.Contains(page, "judgements left out") {
		t.Fatalf("%d in training; the page lists a judgement as left out: %v", inTraining(), strings.Contains(page, "Left out of training"))
	}
}

// Take back acts on the judgement the page showed as left out. If its
// rater has judged the photo again since, that judgement counts: nothing
// is taken back (the rating left out would count again, before the newer
// verdict), and the page says so.
func TestModelsStaleInclusion(t *testing.T) {
	s, cat, _ := newTestServer(t)
	zed := judgedPhotos(t, cat, 30)
	b := &browser{t: t, h: s.Handler()}
	shown, _, err := cat.Store.LatestFeedback("zed")
	if err != nil || len(shown) == 0 || shown[0].ID != zed[0] {
		t.Fatalf("zed's judgements: %v %v", shown, err)
	}
	counts := func() int64 { // zed's judgement of that photo in training
		t.Helper()
		fb, _, err := cat.Store.LatestFeedback("zed")
		if err != nil {
			t.Fatal(err)
		}
		for _, f := range fb {
			if f.PhotoID == shown[0].PhotoID {
				return f.ID
			}
		}
		return 0
	}
	if rec := b.do("POST", "/admin/models/exclude", url.Values{"id": {fmt.Sprint(zed[0])}}); rec.Code != http.StatusSeeOther {
		t.Fatalf("exclude: %d", rec.Code)
	}
	take := `action="/admin/models/include"><input type="hidden" name="id" value="` + fmt.Sprint(zed[0]) + `"`
	mustContain(t, "left out", b.do("GET", "/admin/models", nil).Body.String(), "1 judgements left out", take)
	// zed says the score is too low after the page listed the rating
	verdict, err := cat.Store.AddFeedback(store.Feedback{PhotoID: shown[0].PhotoID, Rater: "zed", Verdict: "low", Shown: 4})
	if err != nil {
		t.Fatal(err)
	}
	rec := b.do("POST", "/admin/models/include", url.Values{"id": {fmt.Sprint(zed[0])}})
	if got := counts(); got != verdict {
		t.Fatalf("the rating the page showed counts again, before zed's verdict given since: in training %d, not %d", got, verdict)
	}
	if rec.Code != http.StatusSeeOther || !strings.Contains(rec.Header().Get("Location"), "done=not-taken-back") {
		t.Fatalf("a stale inclusion: %d to %q", rec.Code, rec.Header().Get("Location"))
	}
	page := b.do("GET", "/admin/models?done=not-taken-back", nil).Body.String()
	mustContain(t, "the notice", page, "Nothing was taken back", "judged that photo again since")
	if strings.Contains(page, take) {
		t.Fatal("still listed as left out")
	}
}

// The Models page keeps its list of faces that may be misnamed while
// nothing has changed, and shows it as the labels are after every change:
// by the People page, by a command (another process, writing the
// catalogue directly), and by the page's own actions.
func TestModelsSuspectsFollowEveryChange(t *testing.T) {
	s, cat, _ := newTestServer(t)
	misnamed, carol := misnamedFaces(t, cat)
	b := &browser{t: t, h: s.Handler()}
	form := `name="face" value="` + fmt.Sprint(misnamed) + `"`
	listed := func(what string, want bool) string {
		t.Helper()
		var page string
		for range 2 { // the second time from the list kept
			page = b.do("GET", "/admin/models", nil).Body.String()
			if got := strings.Contains(page, form); got != want {
				t.Fatalf("%s: the misnamed face listed: %v", what, got)
			}
		}
		return page
	}
	listed("at first", true)
	if rec := jsonPost(s.Handler(), "/api/unassign", fmt.Sprintf(`{"faces":[%d]}`, misnamed)); rec.Code != http.StatusOK {
		t.Fatalf("unassign: %d %s", rec.Code, rec.Body)
	}
	listed("the name taken off on the People page", false)
	ada, err := cat.Store.LabelFaces("Ada", []int64{misnamed})
	if err != nil {
		t.Fatal(err)
	}
	if page := listed("named again by a command", true); strings.Contains(page, "faces were auto-labelled Ada") {
		t.Fatal("auto-labelled before matching")
	}
	if rec := b.do("POST", "/admin/models/match", nil); rec.Code != http.StatusSeeOther {
		t.Fatalf("match: %d", rec.Code)
	}
	if j := waitJob(t, s); j.Err != "" {
		t.Fatalf("match job: %+v", j)
	}
	mustContain(t, "after matching", listed("after matching", true), fmt.Sprintf("<b>%d</b> faces were auto-labelled Ada", len(carol)))
	if rec := b.do("POST", "/admin/models/keep", url.Values{"face": {fmt.Sprint(misnamed)}, "was": {fmt.Sprint(ada)}, "shown": {shownFace(t, cat, misnamed)}}); rec.Code != http.StatusSeeOther {
		t.Fatalf("keep: %d %s", rec.Code, rec.Body)
	}
	listed("kept", false)
	if _, err := cat.Store.DB.Exec(`DELETE FROM label_reviews`); err != nil { // as if never kept
		t.Fatal(err)
	}
	listed("no longer kept", true)
	if rec := b.do("POST", "/admin/models/unlabel", url.Values{"face": {fmt.Sprint(misnamed)}, "was": {fmt.Sprint(ada)}, "shown": {shownFace(t, cat, misnamed)}}); rec.Code != http.StatusSeeOther {
		t.Fatalf("unlabel: %d %s", rec.Code, rec.Body)
	}
	listed("the name taken off", false)
}

// A model job is background work like any other: none starts once the
// server is shutting down, when the catalogue is about to close.
func TestModelsNoJobWhileShuttingDown(t *testing.T) {
	s, _, _ := newTestServer(t)
	s.stopBackground()
	ran := make(chan struct{}, 1)
	err := s.startModelJob("a late job", false, func() ([]string, error) { ran <- struct{}{}; return nil, nil })
	if err == nil || !strings.Contains(err.Error(), "shutting down") {
		t.Fatalf("a job taken while shutting down: %v", err)
	}
	select {
	case <-ran:
		t.Fatal("the job ran while shutting down")
	case <-time.After(100 * time.Millisecond):
	}
	s.mmu.Lock()
	job := s.modelJob
	s.mmu.Unlock()
	if job != nil && job.Running {
		t.Fatalf("a job that never ran is shown as under way: %+v", job)
	}
}

// The categories file is in the data folder, which --data can put anywhere:
// the page names the file where it is, not under ~/.archivis.
func TestModelsPageNamesTheCategoriesFileWhereItIs(t *testing.T) {
	s, cat, _ := accountsServer(t)
	admin := &browser{t: t, h: s.Handler()}
	admin.login("root", testPassword)
	page := admin.do("GET", "/admin/models", nil).Body.String()
	want := template.HTMLEscapeString(filepath.Join(cat.Layout.Dir, "categories.txt"))
	if !strings.Contains(page, "<code>"+want+"</code>") || strings.Contains(page, "~/.archivis/categories.txt") {
		t.Fatalf("the page does not name %s, or names the file under ~/.archivis", want)
	}
}
