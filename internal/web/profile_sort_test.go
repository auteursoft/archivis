package web

import (
	"fmt"
	"net/http"
	"net/url"
	"regexp"
	"sort"
	"strings"
	"testing"

	"github.com/auteursoft/archivis/internal/catalog"
	"github.com/auteursoft/archivis/internal/indexer"
	"github.com/auteursoft/archivis/internal/ml"
	"github.com/auteursoft/archivis/internal/store"
)

// profileScored gives the albums' photos (seedAlbums) scores for the
// profile Photojournalism that go against their overall scores; c.jpg has
// none.
func profileScored(t *testing.T, cat *catalog.Catalog) {
	t.Helper()
	if _, err := cat.Store.AddProfile("Photojournalism", "root"); err != nil {
		t.Fatal(err)
	}
	for p, v := range map[string]float64{
		"/pics/2019/trip/a.jpg": 9, "/pics/2019/trip/b.jpg": 3, "/pics/2020/d.jpg": 8, "/pics2/e.jpg": 1,
		"/m/Photos Library.photoslibrary/originals/A/f.heic": 5, "/n/Old.photoslibrary/originals/B/g.heic": 2,
	} {
		if _, err := cat.Store.DB.Exec(`INSERT INTO profile_scores (photo_id, profile, score) SELECT id, 'photojournalism', ? FROM photos WHERE path = ?`, v, p); err != nil {
			t.Fatal(err)
		}
	}
}

// thumb is a photo's thumbnail on a page.
func thumb(path string) string {
	return `src="/t/` + strings.ReplaceAll(path, " ", "%20") + `.jpg"`
}

// With profiles, the Sort menu of every page with the filter form offers
// each one, named, after Most aesthetic, and the help explains it in
// place; without, the menu is as it was.
func TestSortMenuOffersProfiles(t *testing.T) {
	s, cat, _ := newTestServer(t)
	seedAlbums(t, cat, []string{"/pics", "/pics2"})
	starPhotos(t, cat, 3)
	set, err := cat.Store.CreateSet(0, "Book")
	if err != nil {
		t.Fatal(err)
	}
	groupNow(t, cat)
	h := s.Handler()
	if body := get(t, h, "/"); strings.Contains(body, `value="aesthetic:`) {
		t.Fatal("a profile's sort offered in a catalogue without profiles")
	}
	profileScored(t, cat)
	if _, err := cat.Store.AddProfile("Magazine & print", "root"); err != nil {
		t.Fatal(err)
	}
	anchors := guideAnchors(t, s)
	for _, path := range []string{"/", "/albums", "/albums?dir=%2Fpics", "/bursts", "/duplicates", fmt.Sprintf("/set/%d", set)} {
		body := get(t, h, path)
		sel := strings.Index(body, `name="sort"`)
		menu := body[sel : sel+strings.Index(body[sel:], `</select>`)]
		at := order(t, menu, `<option value="aesthetic" >Most aesthetic</option>`,
			`<option value="aesthetic:magazine-print" >Most aesthetic (Magazine &amp; print)</option>`,
			`<option value="aesthetic:photojournalism" >Most aesthetic (Photojournalism)</option>`,
			`<option value="sharpness" >Sharpest</option>`)
		if !sort.IntsAreSorted(at) {
			t.Errorf("%s: the profiles' sorts are not after Most aesthetic: %v", path, at)
		}
		_, text := helpBlock(t, path, body, "sort-help")
		options := regexp.MustCompile(`<option value="[^"]*"[^>]*>([^<]+)</option>`).FindAllStringSubmatch(menu, -1)
		lines := regexp.MustCompile(`(?s)<li>(.*?)</li>`).FindAllStringSubmatch(text, -1)
		if len(lines) != len(options) {
			t.Fatalf("%s: %d lines of help for %d options", path, len(lines), len(options))
		}
		for i, o := range options {
			if !strings.HasPrefix(strings.TrimSpace(lines[i][1]), "<b>"+o[1]+"</b>") {
				t.Errorf("%s: line %d of the help is not about %q: %s", path, i+1, o[1], lines[i][1])
			}
		}
		line := regexp.MustCompile(`(?s)<li><b>Most aesthetic \(Photojournalism\)</b>:(.*?)</li>`).FindStringSubmatch(text)
		if line == nil || !strings.Contains(line[1], "Photojournalism profile") || !strings.Contains(line[1], `href="/guide#aesthetic"`) {
			t.Errorf("%s: the help for the profile's sort: %v", path, line)
		}
		checkHelpLinks(t, path, text, anchors)
	}
	// chosen: selected in the menu
	body := get(t, h, "/?sort=aesthetic%3Aphotojournalism")
	mustContain(t, "chosen", body, `<option value="aesthetic:photojournalism" selected>Most aesthetic (Photojournalism)</option>`)
	if strings.Contains(body, `<option value="aesthetic" selected>`) {
		t.Error("Most aesthetic is selected with a profile's sort chosen")
	}
}

// The Photos page under a profile's sort lists the photos by that
// profile's score, the unscored last; the album list shows each album by
// the photo the profile scores highest, in that order. A sort for a
// profile there is none of any more lists by overall score, as any
// unknown sort does.
func TestPagesSortedByProfile(t *testing.T) {
	s, cat, _ := newTestServer(t)
	seedAlbums(t, cat, []string{"/pics", "/pics2"})
	profileScored(t, cat)
	h := s.Handler()
	const by = "sort=aesthetic%3Aphotojournalism"
	body := get(t, h, "/?source=all&"+by)
	at := order(t, body, thumb("/pics/2019/trip/a.jpg"), thumb("/pics/2020/d.jpg"), thumb("/m/Photos Library.photoslibrary/originals/A/f.heic"),
		thumb("/pics/2019/trip/b.jpg"), thumb("/n/Old.photoslibrary/originals/B/g.heic"), thumb("/pics2/e.jpg"), thumb("/pics/2019/c.jpg"))
	if !sort.IntsAreSorted(at) {
		t.Errorf("the Photos page is not in the profile's order: %v", at)
	}
	// with a filter
	body = get(t, h, "/?source=all&min_overall=55&"+by)
	at = order(t, body, thumb("/pics/2019/trip/b.jpg"), thumb("/n/Old.photoslibrary/originals/B/g.heic"), thumb("/pics2/e.jpg"), thumb("/pics/2019/c.jpg"))
	if !sort.IntsAreSorted(at) || strings.Contains(body, thumb("/pics/2019/trip/a.jpg")) {
		t.Errorf("filtered: %v", at)
	}
	// the album list: each album by its best for the profile (a: 9, f: 5, e: 1), in that order
	body = get(t, h, "/albums?"+by)
	at = order(t, body, `dir=%2Fpics&amp;`, `iphone=1&amp;`, `dir=%2Fpics2&amp;`)
	if !sort.IntsAreSorted(at) {
		t.Errorf("album cards not ordered by their best for the profile: %v", at)
	}
	mustContain(t, "covers", body, thumb("/pics/2019/trip/a.jpg"), thumb("/m/Photos Library.photoslibrary/originals/A/f.heic"), thumb("/pics2/e.jpg"))
	// inside an album: its subfolders by their best (2019: a, 9; 2020: d, 8)
	body = get(t, h, "/albums?dir=%2Fpics&"+by)
	at = order(t, body, `dir=%2Fpics%2F2019&amp;`, `dir=%2Fpics%2F2020&amp;`)
	if !sort.IntsAreSorted(at) {
		t.Errorf("subfolders not ordered by their best for the profile: %v", at)
	}
	// the general taste's and the overall sorts are as they were
	body = get(t, h, "/?source=all&sort=overall")
	if at := order(t, body, thumb("/pics2/e.jpg"), thumb("/n/Old.photoslibrary/originals/B/g.heic"), thumb("/pics/2019/trip/b.jpg")); !sort.IntsAreSorted(at) {
		t.Errorf("overall: %v", at)
	}
	// a profile removed since the link was made: by overall, and the menu shows no such choice
	body = get(t, h, "/?source=all&sort=aesthetic%3Afashion")
	if at := order(t, body, thumb("/pics2/e.jpg"), thumb("/n/Old.photoslibrary/originals/B/g.heic"), thumb("/pics/2019/trip/b.jpg"), thumb("/pics/2019/c.jpg")); !sort.IntsAreSorted(at) {
		t.Errorf("a profile there is none of: %v", at)
	}
	sel := strings.Index(body, `name="sort"`)
	if menu := body[sel : sel+strings.Index(body[sel:], `</select>`)]; strings.Contains(menu, "fashion") || strings.Contains(menu, "selected") {
		t.Errorf("the menu with a profile there is none of chosen:\n%s", menu)
	}
}

// A profile's Models page evaluates and trains a model on the judgements
// given for that profile: Evaluate changes nothing; Train saves the model
// and adds it to the profile's blend, and the general blend stays as it
// was. Training the general taste's model is as before.
func TestModelsTrainAProfile(t *testing.T) {
	s, cat, _ := newTestServer(t)
	st := cat.Store
	if _, err := indexer.SyncAesthetics(st, ml.DefaultAesthetic()); err != nil {
		t.Fatal(err)
	}
	judgedPhotos(t, cat, 150) // ann, bob and zed: 50 general judgements each
	if _, err := indexer.SyncAesthetics(st, ml.DefaultAesthetic()); err != nil {
		t.Fatal(err)
	}
	const pj = "photojournalism"
	if _, err := indexer.CreateProfile(st, "Photojournalism", "root"); err != nil {
		t.Fatal(err)
	}
	// zed is the photojournalist: zed's 50 judgements are the profile's
	if n, err := st.MoveFeedback("zed", "", pj); err != nil || n != 50 {
		t.Fatalf("moved %d: %v", n, err)
	}
	b := &browser{t: t, h: s.Handler()}
	page := b.do("GET", "/admin/models?profile="+pj, nil).Body.String()
	for _, action := range []string{"evaluate", "train"} {
		form := regexp.MustCompile(`(?s)<form method="post" action="/admin/models/` + action + `">(.*?)</form>`).FindStringSubmatch(page)
		if form == nil || !strings.Contains(form[1], `<input type="hidden" name="profile" value="photojournalism">`) {
			t.Fatalf("the profile's page has no %s form for the profile: %v", action, form)
		}
	}
	mustContain(t, "the profile's page", page, "archivis aesthetic train --profile photojournalism")
	general := b.do("GET", "/admin/models", nil).Body.String()
	if form := regexp.MustCompile(`(?s)<form method="post" action="/admin/models/train">(.*?)</form>`).FindStringSubmatch(general); form == nil || strings.Contains(form[1], `name="profile"`) {
		t.Fatalf("the general page's train form: %v", form)
	}
	before := mustModels(t, cat)
	weights, _ := st.ProfileWeights(pj)
	// Evaluate: says how a model would do, saves nothing
	if rec := b.do("POST", "/admin/models/evaluate", url.Values{"profile": {pj}}); rec.Code != http.StatusSeeOther || !strings.Contains(rec.Header().Get("Location"), "profile="+pj) {
		t.Fatalf("evaluate: %d %s", rec.Code, rec.Header().Get("Location"))
	}
	j := waitJob(t, s)
	if j.Err != "" || !strings.Contains(j.Kind, "Photojournalism") || !strings.Contains(strings.Join(j.Result, " "), "Trained on 50 judgements") {
		t.Fatalf("evaluate: %+v", j)
	}
	if after := mustModels(t, cat); len(after) != len(before) {
		t.Fatalf("Evaluate saved a model: %d -> %d", len(before), len(after))
	}
	// Train: saved, and in the profile's blend
	b.do("POST", "/admin/models/train", url.Values{"profile": {pj}, "force": {"1"}})
	j = waitJob(t, s)
	text := strings.Join(j.Result, " ")
	if j.Err != "" || !strings.Contains(text, "Trained on 50 judgements") || !strings.Contains(text, "added to Photojournalism's blend") {
		t.Fatalf("train: %+v", j)
	}
	after := mustModels(t, cat)
	if len(after) != len(before)+1 {
		t.Fatalf("models: %d -> %d", len(before), len(after))
	}
	var trained store.AestheticModel
	for _, m := range after {
		if m.Kind == "user" {
			trained = m
		}
		if m.Active != (m.Kind == "builtin") {
			t.Fatalf("the general blend changed: %s active %v", m.ID, m.Active)
		}
	}
	if !strings.HasPrefix(trained.ID, pj+"-") {
		t.Fatalf("the trained model is called %q", trained.ID)
	}
	now, _ := st.ProfileWeights(pj)
	if now[trained.ID] <= 0 || weights[trained.ID] != 0 {
		t.Fatalf("the profile's blend: %v -> %v", weights, now)
	}
	page = b.do("GET", "/admin/models?profile="+pj, nil).Body.String()
	mustContain(t, "the profile's page after training", page, `name="on_`+trained.ID+`" value="1" aria-label="`+trained.ID+` in the blend" checked`,
		"trained on 50 judgements given for the profile photojournalism")
	// training waits for an index run, for a profile too
	unlock, err := indexer.LockIndex(cat.Layout.Dir)
	if err != nil {
		t.Fatal(err)
	}
	b.do("POST", "/admin/models/train", url.Values{"profile": {pj}, "force": {"1"}})
	j = waitJob(t, s)
	unlock()
	if !strings.Contains(j.Err, "already running") {
		t.Fatalf("trained during an index run: %+v", j)
	}
	// a profile there is none of
	if rec := b.do("POST", "/admin/models/train", url.Values{"profile": {"fashion"}}); rec.Code != http.StatusBadRequest {
		t.Fatalf("training a profile there is none of: %d", rec.Code)
	}
	// the general taste: its own 100 judgements, its own blend
	b.do("POST", "/admin/models/train", url.Values{"force": {"1"}})
	j = waitJob(t, s)
	if text := strings.Join(j.Result, " "); j.Err != "" || !strings.Contains(text, "Trained on 100 judgements") || !strings.Contains(text, "added to the blend") {
		t.Fatalf("general train: %+v", j)
	}
	if w, _ := st.ProfileWeights(pj); len(w) != len(now) {
		t.Fatalf("the profile's blend after general training: %v", w)
	}
}
