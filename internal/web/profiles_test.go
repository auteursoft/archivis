package web

import (
	"database/sql"
	"encoding/base64"
	"fmt"
	"math"
	"net/http"
	"net/http/httptest"
	"net/url"
	"regexp"
	"strings"
	"testing"

	"github.com/auteursoft/archivis/internal/indexer"
	"github.com/auteursoft/archivis/internal/ml"
	"github.com/auteursoft/archivis/internal/store"
	"github.com/auteursoft/archivis/internal/vindex"
)

// eightModel registers a model that rates every photo 8.
func eightModel(t *testing.T, st *store.Store) *ml.Aesthetic {
	t.Helper()
	a, err := ml.NewAesthetic("eight", make([]float32, ml.EmbedDim), 8)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := st.AddAestheticModel(store.AestheticModel{ID: a.ID, Name: a.Name, Kind: "imported", Model: a.JSON()}); err != nil {
		t.Fatal(err)
	}
	return a
}

// On a photo page a rating is given for a profile: the one set for the
// rater unless they choose another. Each profile's own score is shown and
// is the score a verdict is about. Without profiles the page is as before.
func TestRatingForAProfile(t *testing.T) {
	s, cat, _ := newTestServer(t)
	s.Auth = "pat:pw"
	st := cat.Store
	if _, err := indexer.SyncAesthetics(st, ml.DefaultAesthetic()); err != nil {
		t.Fatal(err)
	}
	x := make([]float32, ml.EmbedDim)
	x[3] = 1
	r := &store.Result{Photo: store.Photo{Path: "/pics/x.jpg", Size: 1, MTime: 1, Fingerprint: "fpx", Version: store.SchemaVersion, CLIP: vindex.EncodeF16(x)}}
	if err := st.Save([]*store.Result{r}); err != nil {
		t.Fatal(err)
	}
	if _, err := indexer.SyncAesthetics(st, ml.DefaultAesthetic()); err != nil {
		t.Fatal(err)
	}
	ph, _ := st.Photo(r.Photo.ID)
	b := &browser{t: t, h: s.Handler(), hdr: map[string]string{"Authorization": "Basic " + base64.StdEncoding.EncodeToString([]byte("pat:pw"))}}
	path := fmt.Sprintf("/photo/%d", ph.ID)
	if page := b.do("GET", path, nil).Body.String(); strings.Contains(page, "Judging for") || strings.Contains(page, `name="profile"`) {
		t.Fatal("a choice of profiles is offered though there is none")
	}
	pj, err := indexer.CreateProfile(st, "Photojournalism", "root")
	if err != nil {
		t.Fatal(err)
	}
	if err := indexer.ActivateProfile(st, pj.Name, map[string]float64{eightModel(t, st).ID: 1}); err != nil {
		t.Fatal(err)
	}
	if _, err := indexer.CreateProfile(st, "Magazine", "root"); err != nil {
		t.Fatal(err)
	}
	page := b.do("GET", path, nil).Body.String()
	mustContain(t, "the photo page with profiles", page, "Judging for", `<option value="general" selected`, `<option value="photojournalism"`,
		`<option value="magazine"`, "Aesthetic: Photojournalism", "8.0 / 10")
	send := func(body string) int {
		t.Helper()
		req := httptest.NewRequest(http.MethodPost, fmt.Sprintf("/api/photo/%d/aesthetic", ph.ID), strings.NewReader(body))
		req.Host = "127.0.0.1:8088"
		req.Header.Set("Content-Type", "application/json")
		req.Header.Set("Sec-Fetch-Site", "same-origin")
		req.SetBasicAuth("pat", "pw")
		rec := httptest.NewRecorder()
		s.Handler().ServeHTTP(rec, req)
		return rec.Code
	}
	said := func() map[string]store.Feedback {
		t.Helper()
		by, err := st.PhotoFeedbacks(ph.ID, "pat")
		if err != nil {
			t.Fatal(err)
		}
		return by
	}
	// no profile said, none set for pat: the general taste, as before profiles
	if code := send(`{"rating": 4}`); code != 200 {
		t.Fatalf("a rating: %d", code)
	}
	if by := said(); len(by) != 1 || by[""].Rating.Float64 != 4 || math.Abs(by[""].Shown-ph.Aesthetic.Float64) > 1e-9 {
		t.Fatalf("a rating with no profile: %+v", by)
	}
	// by choice
	if code := send(`{"verdict": "high", "profile": "photojournalism"}`); code != 200 {
		t.Fatalf("a verdict for a profile: %d", code)
	}
	by := said()
	if f := by[pj.Name]; len(by) != 2 || f.Verdict != "high" || f.Shown != 8 || !strings.Contains(f.Models, "eight-") || strings.Contains(f.Models, ml.BuiltinAestheticID) {
		t.Fatalf("a verdict for a profile is about the profile's score and blend: %+v", by)
	}
	if code := send(`{"rating": 5, "profile": "fashion"}`); code != 400 {
		t.Fatalf("a rating for a profile never added: %d", code)
	}
	// by rater: pat is a photojournalist
	if err := st.SetRaterProfile("pat", pj.Name, "root"); err != nil {
		t.Fatal(err)
	}
	if code := send(`{"rating": 9}`); code != 200 {
		t.Fatalf("a rating: %d", code)
	}
	if by := said(); by[pj.Name].Rating.Float64 != 9 || by[""].Rating.Float64 != 4 {
		t.Fatalf("pat's rating, pat rating for the profile: %+v", by)
	}
	// and pat can still rate for the general taste by choosing it
	if code := send(`{"rating": 2, "profile": "general"}`); code != 200 {
		t.Fatalf("a rating for the general taste: %d", code)
	}
	if by := said(); by[pj.Name].Rating.Float64 != 9 || by[""].Rating.Float64 != 2 {
		t.Fatalf("pat's general rating by choice: %+v", by)
	}
	page = b.do("GET", path, nil).Body.String()
	mustContain(t, "the photo page for a rater with a profile", page, `<option value="photojournalism" selected`, "You said: 9 / 10.")
	if strings.Contains(page, `<option value="general" selected`) {
		t.Error("the general taste is selected for a rater whose ratings go to a profile")
	}
	// the general taste trains on pat's general rating alone
	if fb, _, _ := st.LatestFeedback(""); len(fb) != 1 || fb[0].Rating.Float64 != 2 {
		t.Fatalf("the general taste trains on: %+v", fb)
	}
	// a verdict needs a score in that profile
	bare := &store.Result{Photo: store.Photo{Path: "/pics/y.jpg", Size: 1, MTime: 1, Fingerprint: "fpy", Version: store.SchemaVersion}}
	if err := st.Save([]*store.Result{bare}); err != nil {
		t.Fatal(err)
	}
	req := httptest.NewRequest(http.MethodPost, fmt.Sprintf("/api/photo/%d/aesthetic", bare.Photo.ID), strings.NewReader(`{"verdict": "agree"}`))
	req.Host = "127.0.0.1:8088"
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("Sec-Fetch-Site", "same-origin")
	req.SetBasicAuth("pat", "pw")
	rec := httptest.NewRecorder()
	s.Handler().ServeHTTP(rec, req)
	if rec.Code != 400 {
		t.Fatalf("a verdict on a photo with no score in the profile: %d", rec.Code)
	}
}

// The Models page adds profiles and shows each one's own blend, feedback,
// check and what is left out; a rater's ratings are sent to a profile,
// with those they gave before if asked.
func TestModelsProfiles(t *testing.T) {
	s, cat, _ := newTestServer(t)
	st := cat.Store
	if _, err := indexer.SyncAesthetics(st, ml.DefaultAesthetic()); err != nil {
		t.Fatal(err)
	}
	zed := judgedPhotos(t, cat, 150) // ann, bob and zed: 50 general judgements each
	if _, err := indexer.SyncAesthetics(st, ml.DefaultAesthetic()); err != nil {
		t.Fatal(err)
	}
	b := &browser{t: t, h: s.Handler()}
	mustContain(t, "before any profile", b.do("GET", "/admin/models", nil).Body.String(), "Profiles", `action="/admin/models/profile-add"`)
	if rec := b.do("POST", "/admin/models/profile-add", url.Values{"title": {"Photojournalism"}}); rec.Code != http.StatusSeeOther {
		t.Fatalf("adding a profile: %d %s", rec.Code, rec.Body)
	}
	if j := waitJob(t, s); j.Err != "" {
		t.Fatalf("adding a profile: %+v", j)
	}
	if rec := b.do("POST", "/admin/models/profile-add", url.Values{"title": {"photojournalism"}}); rec.Code != http.StatusBadRequest {
		t.Fatalf("the same profile twice: %d", rec.Code)
	}
	if rec := b.do("POST", "/admin/models/profile-add", url.Values{"title": {"General"}}); rec.Code != http.StatusBadRequest {
		t.Fatalf("a profile called General: %d", rec.Code)
	}
	const pj = "photojournalism"
	if p, _ := st.Profile(pj); p == nil {
		t.Fatal("the profile was not added")
	}
	mustContain(t, "the general page with a profile", b.do("GET", "/admin/models", nil).Body.String(),
		`href="/admin/models?profile=photojournalism"`, "Photojournalism", "150 photos judged")
	page := b.do("GET", "/admin/models?profile="+pj, nil).Body.String()
	mustContain(t, "a new profile's page", page, "Aesthetic score: Photojournalism", "0 photos judged",
		`name="profile" value="photojournalism"`, `name="on_`+ml.BuiltinAestheticID+`" value="1" aria-label="`+ml.BuiltinAestheticID+` in the blend" checked`)
	// what its page evaluates, trains, checks and blends is the profile's, never the general taste's
	forms := regexp.MustCompile(`(?s)<form method="post" action="/admin/models/(evaluate|train|check|blend)"[^>]*>(.*?)</form>`).FindAllStringSubmatch(page, -1)
	if len(forms) != 4 {
		t.Fatalf("a profile's page has %d of the forms to evaluate, train, check and blend", len(forms))
	}
	for _, f := range forms {
		if !strings.Contains(f[2], `name="profile" value="photojournalism"`) {
			t.Errorf("a profile's page offers to %s for the general taste", f[1])
		}
	}
	if rec := b.do("GET", "/admin/models?profile=fashion", nil); rec.Code != http.StatusNotFound {
		t.Fatalf("the page of a profile never added: %d", rec.Code)
	}
	// its own blend
	eight := eightModel(t, st)
	b.do("POST", "/admin/models/blend", url.Values{"profile": {pj}, "on_" + eight.ID: {"1"}, "w_" + eight.ID: {"2"}})
	if j := waitJob(t, s); j.Err != "" {
		t.Fatalf("a profile's blend: %+v", j)
	}
	if w, _ := st.ProfileWeights(pj); len(w) != 1 || w[eight.ID] != 2 {
		t.Fatalf("the profile's blend: %v", w)
	}
	for _, m := range mustModels(t, cat) {
		if m.Active != (m.Kind == "builtin") {
			t.Fatalf("the general blend followed the profile's: %s active %v", m.ID, m.Active)
		}
	}
	if rec := b.do("POST", "/admin/models/blend", url.Values{"profile": {"fashion"}, "on_" + eight.ID: {"1"}}); rec.Code != http.StatusBadRequest {
		t.Fatalf("a blend for a profile never added: %d", rec.Code)
	}
	// zed's ratings go to the profile, with those zed gave before
	if rec := b.do("POST", "/admin/models/rater-profile", url.Values{"rater": {"zed"}, "to": {pj}, "move": {"1"}}); rec.Code != http.StatusSeeOther {
		t.Fatalf("sending zed's ratings to the profile: %d %s", rec.Code, rec.Body)
	}
	if def, _ := st.RaterProfile("zed"); def != pj {
		t.Fatalf("zed rates for %q", def)
	}
	if fb, _, _ := st.LatestFeedback(""); len(fb) != 100 {
		t.Fatalf("%d general judgements once zed's moved", len(fb))
	}
	if fb, _, _ := st.LatestProfileFeedback(pj, ""); len(fb) != 50 {
		t.Fatalf("%d judgements in the profile", len(fb))
	}
	mustContain(t, "the profile's page with zed", b.do("GET", "/admin/models?profile="+pj, nil).Body.String(), "50 photos judged", "zed 50", "zed</b> rates for <b>Photojournalism")
	mustContain(t, "the general page without zed", b.do("GET", "/admin/models", nil).Body.String(), "100 photos judged")
	// the check is the profile's own, and so is what is left out of it
	b.do("POST", "/admin/models/check", url.Values{"profile": {pj}})
	if j := waitJob(t, s); j.Err != "" || !strings.Contains(strings.Join(j.Result, " "), "Checked 50 judgements") {
		t.Fatalf("the profile's check: %+v", j)
	}
	mustContain(t, "the profile's page, checked", b.do("GET", "/admin/models?profile="+pj, nil).Body.String(), "50 judgements; a model fitted to them")
	mustContain(t, "the general page, not checked", b.do("GET", "/admin/models", nil).Body.String(), "Not checked since the server started")
	b.do("POST", "/admin/models/check", nil)
	if j := waitJob(t, s); j.Err != "" || !strings.Contains(strings.Join(j.Result, " "), "Checked 100 judgements") {
		t.Fatalf("the general check: %+v", j)
	}
	if page := b.do("GET", "/admin/models", nil).Body.String(); strings.Contains(page, `<tr class="hurts"><td>zed</td>`) {
		t.Error("zed, rating for a profile, is still found to pull the general taste the wrong way")
	}
	if rec := b.do("POST", "/admin/models/exclude", url.Values{"profile": {pj}, "rater": {"zed"}}); rec.Code != http.StatusSeeOther {
		t.Fatalf("leaving zed out of the profile: %d", rec.Code)
	} else if loc := rec.Header().Get("Location"); !strings.Contains(loc, "profile="+pj) {
		t.Errorf("after a change to a profile the page shown is %s", loc)
	}
	if rs, _ := st.ExcludedProfileRaters(pj); len(rs) != 1 || rs[0].Rater != "zed" {
		t.Fatalf("left out of the profile: %+v", rs)
	}
	if rs, _ := st.ExcludedRaters(); len(rs) != 0 {
		t.Fatalf("left out of the general taste: %+v", rs)
	}
	mustContain(t, "the profile's page with zed left out", b.do("GET", "/admin/models?profile="+pj, nil).Body.String(), "Every judgement of <b>zed</b>")
	if page := b.do("GET", "/admin/models", nil).Body.String(); strings.Contains(page, "Every judgement of <b>zed</b>") {
		t.Error("the general page lists zed as left out")
	}
	b.do("POST", "/admin/models/include", url.Values{"profile": {pj}, "rater": {"zed"}})
	if rs, _ := st.ExcludedProfileRaters(pj); len(rs) != 0 {
		t.Fatalf("taken back: %+v", rs)
	}
	// one judgement, by its id: of the taste the form is about, and of no other
	general, _, _ := st.LatestFeedback("")
	for what, f := range map[string]url.Values{
		"the profile's judgement sent as a general one": {"id": {fmt.Sprint(zed[0])}},
		"a general judgement sent as the profile's":     {"profile": {pj}, "id": {fmt.Sprint(general[0].ID)}},
	} {
		if rec := b.do("POST", "/admin/models/exclude", f); rec.Code != http.StatusBadRequest || !strings.Contains(rec.Body.String(), "given for") {
			t.Fatalf("%s: %d %s", what, rec.Code, rec.Body)
		}
	}
	if ex, _ := st.ExcludedProfileFeedback(pj, 10); len(ex) != 0 {
		t.Fatalf("left out of the profile by a form about another taste: %+v", ex)
	}
	if ex, _ := st.ExcludedFeedback(10); len(ex) != 0 {
		t.Fatalf("left out of the general taste by a form about the profile: %+v", ex)
	}
	if rec := b.do("POST", "/admin/models/exclude", url.Values{"profile": {pj}, "id": {fmt.Sprint(zed[0])}}); rec.Code != http.StatusSeeOther {
		t.Fatalf("leaving one of the profile's out: %d %s", rec.Code, rec.Body)
	}
	if ex, _ := st.ExcludedProfileFeedback(pj, 10); len(ex) != 1 || ex[0].ID != zed[0] {
		t.Fatalf("one judgement left out of the profile: %+v", ex)
	}
	if rec := b.do("POST", "/admin/models/include", url.Values{"id": {fmt.Sprint(zed[0])}}); rec.Code != http.StatusBadRequest {
		t.Fatalf("taking the profile's back as a general one: %d", rec.Code)
	}
	if ex, _ := st.ExcludedProfileFeedback(pj, 10); len(ex) != 1 {
		t.Fatalf("still left out of the profile: %+v", ex)
	}
	// taken back by the profile's own form, and left out again
	if rec := b.do("POST", "/admin/models/include", url.Values{"profile": {pj}, "id": {fmt.Sprint(zed[0])}}); rec.Code != http.StatusSeeOther {
		t.Fatalf("taking the profile's back: %d %s", rec.Code, rec.Body)
	}
	if ex, _ := st.ExcludedProfileFeedback(pj, 10); len(ex) != 0 {
		t.Fatalf("taken back into the profile: %+v", ex)
	}
	b.do("POST", "/admin/models/exclude", url.Values{"profile": {pj}, "id": {fmt.Sprint(zed[0])}})
	if ex, _ := st.ExcludedProfileFeedback(pj, 10); len(ex) != 1 {
		t.Fatalf("left out of the profile again: %+v", ex)
	}
	// a profile with judgements stays; zed back to the general taste, and it can go
	if rec := b.do("POST", "/admin/models/profile-remove", url.Values{"profile": {pj}}); rec.Code != http.StatusBadRequest || !strings.Contains(rec.Body.String(), "judgement") {
		t.Fatalf("removing a profile with judgements: %d %s", rec.Code, rec.Body)
	}
	if rec := b.do("POST", "/admin/models/rater-profile", url.Values{"rater": {"zed"}, "to": {"general"}, "move": {"1"}}); rec.Code != http.StatusSeeOther {
		t.Fatalf("sending zed's ratings back: %d %s", rec.Code, rec.Body)
	}
	if def, _ := st.RaterProfile("zed"); def != "" {
		t.Fatalf("zed still rates for %q", def)
	}
	if fb, _, _ := st.LatestFeedback(""); len(fb) != 149 { // the one left out came back left out
		t.Fatalf("%d general judgements once zed's are back", len(fb))
	}
	if rec := b.do("POST", "/admin/models/rater-profile", url.Values{"rater": {"zed"}, "to": {"fashion"}}); rec.Code != http.StatusBadRequest {
		t.Fatalf("sending ratings to a profile never added: %d", rec.Code)
	}
	if rec := b.do("POST", "/admin/models/profile-remove", url.Values{"profile": {pj}}); rec.Code != http.StatusSeeOther {
		t.Fatalf("removing an empty profile: %d %s", rec.Code, rec.Body)
	}
	if p, _ := st.Profile(pj); p != nil {
		t.Fatal("the profile is still there")
	}
}

// A profile is not added during an index run, which would go on scoring
// new photos without it.
func TestProfileNotAddedDuringAnIndex(t *testing.T) {
	s, cat, _ := newTestServer(t)
	unlock, err := indexer.LockIndex(cat.Layout.Dir)
	if err != nil {
		t.Fatal(err)
	}
	b := &browser{t: t, h: s.Handler()}
	b.do("POST", "/admin/models/profile-add", url.Values{"title": {"Magazine"}})
	j := waitJob(t, s)
	unlock()
	if !strings.Contains(j.Err, "already running") {
		t.Fatalf("added during an index run: %+v", j)
	}
	if ps, _ := cat.Store.Profiles(); len(ps) != 0 {
		t.Fatalf("profiles: %+v", ps)
	}
}

// rating is a rating of a photo by a rater, for tests.
func rating(photo int64, rater, profile string, v float64) store.Feedback {
	return store.Feedback{PhotoID: photo, Rater: rater, Profile: profile, Rating: sql.NullFloat64{Float64: v, Valid: true}}
}

// The photo page says what the viewer said for each profile they judged
// it for.
func TestPhotoPageSaysWhatWasSaidPerProfile(t *testing.T) {
	s, cat, _ := newTestServer(t)
	st := cat.Store
	r := &store.Result{Photo: store.Photo{Path: "/pics/x.jpg", Size: 1, MTime: 1, Fingerprint: "fpx", Version: store.SchemaVersion,
		Aesthetic: sql.NullFloat64{Float64: 6.2, Valid: true}}}
	if err := st.Save([]*store.Result{r}); err != nil {
		t.Fatal(err)
	}
	pj, err := st.AddProfile("Photojournalism", "root")
	if err != nil {
		t.Fatal(err)
	}
	for _, f := range []store.Feedback{rating(r.Photo.ID, "local", "", 4), rating(r.Photo.ID, "local", pj.Name, 9)} {
		if _, err := st.AddFeedback(f); err != nil {
			t.Fatal(err)
		}
	}
	page := (&browser{t: t, h: s.Handler()}).do("GET", fmt.Sprintf("/photo/%d", r.Photo.ID), nil).Body.String()
	mustContain(t, "the photo page", page, "You said: 4 / 10.", `data-said="9 / 10"`, `data-said="4 / 10"`)
}

// The rating script says what was saved where "You said" is (.fb-said) and
// leaves the rest of the status line alone. Replacing the whole line would
// drop that place, and choosing another profile afterwards could no longer
// say what was said for it.
func TestRatingScriptKeepsWhatWasSaid(t *testing.T) {
	js, err := staticFS.ReadFile("static/app.js")
	if err != nil {
		t.Fatal(err)
	}
	from := strings.Index(string(js), "// aesthetic feedback on the photo page")
	to := strings.Index(string(js), "// flags:")
	if from < 0 || to < from {
		t.Fatalf("the rating script is not where it was: %d, %d", from, to)
	}
	block := string(js)[from:to]
	if strings.Contains(block, "fb-status") {
		t.Error("the rating script writes over the whole status line (.fb-status), and with it the place that says what was said")
	}
	for _, want := range []string{`said.textContent = "Saved: "`, `said.textContent = "Not saved: "`, "`You said: ${o.dataset.said}. `"} {
		if !strings.Contains(block, want) {
			t.Errorf("the rating script lacks %s", want)
		}
	}
	// the page gives the script that place, with the rest of the line beside it
	s, cat, _ := newTestServer(t)
	id := starPhotos(t, cat, 1)[0]
	body := get(t, s.Handler(), fmt.Sprintf("/photo/%d", id))
	if !regexp.MustCompile(`<p class="note fb-status" role="status"><span class="fb-said">[^<]*</span>Your judgements train`).MatchString(body) {
		t.Error("the photo page's status line is not a place for what was said, then the rest")
	}
}

// Sending a rater's ratings to a profile with the ones they gave before is
// one change: if the move fails the rater is not assigned either, and the
// same form sent again moves them.
func TestRaterMoveIsOneChange(t *testing.T) {
	s, cat, _ := newTestServer(t)
	st := cat.Store
	ids := starPhotos(t, cat, 2)
	if _, err := st.AddProfile("Photojournalism", "root"); err != nil {
		t.Fatal(err)
	}
	for _, id := range ids {
		if _, err := st.AddFeedback(rating(id, "zed", "", 7)); err != nil {
			t.Fatal(err)
		}
	}
	if _, err := st.DB.Exec(`CREATE TRIGGER no_move BEFORE UPDATE OF profile ON aesthetic_feedback BEGIN SELECT RAISE(ABORT, 'the move failed'); END`); err != nil {
		t.Fatal(err)
	}
	b := &browser{t: t, h: s.Handler()}
	form := url.Values{"rater": {"zed"}, "to": {"photojournalism"}, "move": {"1"}}
	if rec := b.do("POST", "/admin/models/rater-profile", form); rec.Code == http.StatusSeeOther || !strings.Contains(rec.Body.String(), "the move failed") {
		t.Fatalf("a failed move: %d %s", rec.Code, rec.Body)
	}
	if def, _ := st.RaterProfile("zed"); def != "" {
		t.Fatalf("after a failed move zed rates for %q", def)
	}
	if _, err := st.DB.Exec(`DROP TRIGGER no_move`); err != nil {
		t.Fatal(err)
	}
	if rec := b.do("POST", "/admin/models/rater-profile", form); rec.Code != http.StatusSeeOther {
		t.Fatalf("the same form again: %d %s", rec.Code, rec.Body)
	}
	if def, _ := st.RaterProfile("zed"); def != "photojournalism" {
		t.Fatalf("zed rates for %q", def)
	}
	var moved int
	if err := st.DB.QueryRow(`SELECT COUNT(*) FROM aesthetic_feedback WHERE rater = 'zed' AND profile = 'photojournalism'`).Scan(&moved); err != nil || moved != 2 {
		t.Fatalf("%d of zed's judgements moved (%v)", moved, err)
	}
}

// A profile that has no score for the photo offers no verdict on one: the
// buttons are hidden, and stay hidden under the form's own layout.
func TestVerdictHiddenWithoutAScore(t *testing.T) {
	s, cat, _ := newTestServer(t)
	id := starPhotos(t, cat, 1)[0] // no aesthetic score
	if _, err := cat.Store.AddProfile("Photojournalism", "root"); err != nil {
		t.Fatal(err)
	}
	body := get(t, s.Handler(), fmt.Sprintf("/photo/%d", id))
	mustContain(t, "the photo page", body, `<fieldset class="seg fb-verdict" hidden>`)
	css, err := staticFS.ReadFile("static/app.css")
	if err != nil {
		t.Fatal(err)
	}
	flex := strings.Index(string(css), ".aesthetic-feedback .seg { ")
	hidden := strings.Index(string(css), ".aesthetic-feedback .seg[hidden] { display: none; }")
	if flex < 0 || !strings.Contains(string(css)[flex:flex+120], "display: flex") {
		t.Fatal("the form's layout rule is not where it was")
	}
	if hidden < flex {
		t.Errorf("the form's layout shows a hidden part: no rule hides .seg[hidden] after it (%d, %d)", flex, hidden)
	}
}
