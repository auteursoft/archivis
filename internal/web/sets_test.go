package web

import (
	"fmt"
	"net/http"
	"net/url"
	"regexp"
	"strings"
	"testing"

	"github.com/auteursoft/archivis/internal/auth"
	"github.com/auteursoft/archivis/internal/catalog"
	"github.com/auteursoft/archivis/internal/store"
)

// meant adds to a set form what says which set it means: when the set id
// was made (made=…), as the set's own pages give it.
func meant(t *testing.T, cat *catalog.Catalog, id int64, f url.Values) url.Values {
	t.Helper()
	x, err := cat.Store.Set(id)
	if err != nil || x == nil {
		t.Fatalf("set %d: %+v, %v", id, x, err)
	}
	if f == nil {
		f = url.Values{}
	}
	f.Set("made", fmt.Sprint(x.CreatedAt))
	return f
}

// chosen is how a list page's form names the set id (set=NUMBER.MADE).
func chosen(t *testing.T, cat *catalog.Catalog, id int64) string {
	t.Helper()
	return fmt.Sprintf("%d.%s", id, meant(t, cat, id, nil).Get("made"))
}

func formIDs(ids ...int64) url.Values {
	v := url.Values{}
	for _, id := range ids {
		v.Add("id", fmt.Sprint(id))
	}
	return v
}

// Anyone signed in makes and fills their own sets; a private set is no one
// else's business (not found), a shared one is seen by all and changed by
// its owner; admins see and change every set.
func TestSetsAcrossAccounts(t *testing.T) {
	s, cat, _ := accountsServer(t)
	ids := starPhotos(t, cat, 4)
	vi, viID := signIn(t, s, cat, "vi", store.RoleViewer)
	ed, _ := signIn(t, s, cat, "ed", store.RoleEditor)
	admin := &browser{t: t, h: s.Handler()}
	admin.login("root", testPassword)

	// a viewer makes a set from two photos, as from a photo list page
	f := formIDs(ids[0], ids[3])
	f.Set("name", "Viewer's picks")
	f.Set("back", "/?page=0")
	rec := vi.do("POST", "/sets/new", f)
	if rec.Code != http.StatusSeeOther || !strings.HasPrefix(rec.Header().Get("Location"), "/?") || !strings.Contains(rec.Header().Get("Location"), "done=added") {
		t.Fatalf("new set: %d %q", rec.Code, rec.Header().Get("Location"))
	}
	own, _ := cat.Store.OwnSets(store.SetViewer{User: viID, Accounts: true})
	if len(own) != 1 || own[0].Count != 2 {
		t.Fatalf("vi's sets: %+v", own)
	}
	set := fmt.Sprintf("/set/%d", own[0].ID)

	// private: the owner and admins see it; to others it does not exist
	if rec := vi.do("GET", set, nil); rec.Code != 200 || !strings.Contains(rec.Body.String(), "Viewer&#39;s picks") {
		t.Fatalf("owner: %d", rec.Code)
	}
	if rec := ed.do("GET", set, nil); rec.Code != http.StatusNotFound {
		t.Fatalf("another account saw a private set: %d", rec.Code)
	}
	if rec := ed.do("POST", set+"/add", formIDs(ids[1])); rec.Code != http.StatusNotFound {
		t.Fatalf("another account added to a private set: %d", rec.Code)
	}
	if !strings.Contains(admin.do("GET", "/sets", nil).Body.String(), "Others' private sets") {
		t.Fatal("the admin's list lacks others' private sets")
	}
	if rec := admin.do("GET", set, nil); rec.Code != 200 {
		t.Fatalf("admin: %d", rec.Code)
	}
	if strings.Contains(ed.do("GET", "/sets", nil).Body.String(), "Viewer&#39;s picks") {
		t.Fatal("a private set is listed to another account")
	}
	// the Photos page's filters can't be used to peek
	if body := ed.do("GET", fmt.Sprintf("/?set=%d", own[0].ID), nil).Body.String(); !strings.Contains(body, `<h1 class="summary">4 photos`) {
		t.Fatal("set= narrowed the Photos page")
	}

	// shared: everyone sees it; only the owner (and admins) change it
	if rec := vi.do("POST", set+"/share", meant(t, cat, own[0].ID, url.Values{"shared": {"1"}})); rec.Code != http.StatusSeeOther {
		t.Fatalf("share: %d", rec.Code)
	}
	if rec := ed.do("GET", set, nil); rec.Code != 200 || strings.Contains(rec.Body.String(), "Change this set") {
		t.Fatalf("shared, to another account: %d (or it offered changes)", rec.Code)
	}
	if rec := ed.do("POST", set+"/add", formIDs(ids[1])); rec.Code != http.StatusForbidden {
		t.Fatalf("another account changed a shared set: %d", rec.Code)
	}
	if rec := ed.do("POST", "/sets/add", url.Values{"set": {fmt.Sprint(own[0].ID)}, "id": {fmt.Sprint(ids[1])}}); rec.Code != http.StatusForbidden {
		t.Fatalf("another account added to it from a page: %d", rec.Code)
	}
	// the admin overrides: makes it private again, renames, adds
	if rec := admin.do("POST", set+"/share", meant(t, cat, own[0].ID, url.Values{"shared": {"0"}})); rec.Code != http.StatusSeeOther {
		t.Fatalf("admin unshare: %d", rec.Code)
	}
	admin.do("POST", set+"/rename", meant(t, cat, own[0].ID, url.Values{"name": {"Renamed by root"}}))
	admin.do("POST", set+"/add", meant(t, cat, own[0].ID, formIDs(ids[2])))
	x, _ := cat.Store.Set(own[0].ID)
	if x.Shared || x.Name != "Renamed by root" || x.Count != 3 {
		t.Fatalf("after the admin: %+v", x)
	}
	if rec := ed.do("GET", set, nil); rec.Code != http.StatusNotFound {
		t.Fatalf("private again, to another account: %d", rec.Code)
	}
	// take photos out, then delete; the photos stay
	vi.do("POST", set+"/remove", meant(t, cat, own[0].ID, formIDs(ids[0], ids[2])))
	if x, _ := cat.Store.Set(own[0].ID); x.Count != 1 {
		t.Fatalf("after removing: %+v", x)
	}
	if rec := ed.do("POST", set+"/delete", nil); rec.Code != http.StatusNotFound {
		t.Fatalf("another account deleted it: %d", rec.Code)
	}
	if rec := vi.do("POST", set+"/delete", meant(t, cat, own[0].ID, nil)); rec.Code != http.StatusSeeOther {
		t.Fatalf("delete: %d", rec.Code)
	}
	if x, _ := cat.Store.Set(own[0].ID); x != nil {
		t.Fatal("not deleted")
	}
	if n := cat.Store.Count(false); n != 4 {
		t.Fatalf("%d photos left", n)
	}
	// signed out: nothing
	anon := &browser{t: t, h: s.Handler()}
	if rec := anon.do("POST", "/sets/new", url.Values{"name": {"x"}}); rec.Code == http.StatusSeeOther && !strings.HasPrefix(rec.Header().Get("Location"), "/login") {
		t.Fatalf("signed out: %d %s", rec.Code, rec.Header().Get("Location"))
	}
}

// Without accounts every set is everyone's; the photo page lists the sets
// with a button each, and a set's page shows its photos, unstacked, with
// the filters; the add-this-page form is below lists of photos.
func TestSetsWithoutAccounts(t *testing.T) {
	s, cat, _ := newTestServer(t)
	ids := starPhotos(t, cat, 3)
	b := &browser{t: t, h: s.Handler()}
	id, err := cat.Store.CreateSet(0, "Book")
	if err != nil {
		t.Fatal(err)
	}
	photo := fmt.Sprintf("/photo/%d", ids[1])
	page := b.do("GET", photo, nil).Body.String()
	mustContain(t, "photo page", page, `action="/set/`+fmt.Sprint(id)+`/add"`, `aria-pressed="false"`, "Book", `action="/sets/new"`)
	if rec := b.do("POST", fmt.Sprintf("/set/%d/add", id), meant(t, cat, id, url.Values{"id": {fmt.Sprint(ids[1])}, "back": {photo}})); rec.Code != http.StatusSeeOther || !strings.HasPrefix(rec.Header().Get("Location"), photo) {
		t.Fatalf("add from the photo page: %d %s", rec.Code, rec.Header().Get("Location"))
	}
	mustContain(t, "photo page after", b.do("GET", photo, nil).Body.String(), `action="/set/`+fmt.Sprint(id)+`/remove"`, `aria-pressed="true"`)
	// a back that leaves the site goes home instead
	if rec := b.do("POST", fmt.Sprintf("/set/%d/add", id), meant(t, cat, id, url.Values{"id": {fmt.Sprint(ids[0])}, "back": {"//evil.example/x"}})); !strings.HasPrefix(rec.Header().Get("Location"), "/?") {
		t.Fatalf("back to another site: %s", rec.Header().Get("Location"))
	}
	setPage := b.do("GET", fmt.Sprintf("/set/%d", id), nil).Body.String()
	mustContain(t, "set page", setPage, `<h1 class="summary">2 photos`, "Change this set", `href="/photo/`+fmt.Sprint(ids[0])+`"`)
	if strings.Contains(setPage, "Share with everyone") {
		t.Fatal("sharing offered without accounts")
	}
	mustContain(t, "edit", b.do("GET", fmt.Sprintf("/set/%d?edit=1", id), nil).Body.String(), `action="/set/`+fmt.Sprint(id)+`/remove"`, `type="checkbox" name="id" value="`+fmt.Sprint(ids[0])+`"`)
	list := b.do("GET", "/", nil).Body.String()
	mustContain(t, "photos page", list, `class="addtoset`, "Add the 3 photos on this page to", `<option value="`+chosen(t, cat, id)+`">Book</option>`)
	f := formIDs(ids...)
	f.Set("set", chosen(t, cat, id))
	f.Set("back", "/")
	if rec := b.do("POST", "/sets/add", f); rec.Code != http.StatusSeeOther {
		t.Fatalf("add the page: %d", rec.Code)
	}
	if x, _ := cat.Store.Set(id); x.Count != 3 {
		t.Fatalf("count: %d", x.Count)
	}
	mustContain(t, "sets list", b.do("GET", "/sets", nil).Body.String(), `<span class="title">Book</span><small>3 photos`)
	if rec := b.do("GET", "/set/999999", nil); rec.Code != http.StatusNotFound {
		t.Fatalf("no such set: %d", rec.Code)
	}
	if rec := b.do("POST", "/sets/new", url.Values{"name": {"  "}}); rec.Code != http.StatusBadRequest {
		t.Fatalf("a set without a name: %d", rec.Code)
	}
}

// A photo in a set shows on the set's page even when it is a hidden frame
// of a stack whose top is in the set too: a set is photos picked one by
// one.
func TestSetShowsStackedFrames(t *testing.T) {
	s, cat, _ := newTestServer(t)
	ids := starPhotos(t, cat, 2)
	// ids[1] is a frame hidden under ids[0]
	if _, err := cat.Store.DB.Exec(`UPDATE photos SET stack_top = ?, stack_size = 2, stacked = 1 WHERE id = ?`, ids[0], ids[1]); err != nil {
		t.Fatal(err)
	}
	cat.Store.DB.Exec(`UPDATE photos SET stack_top = ?, stack_size = 2 WHERE id = ?`, ids[0], ids[0])
	id, _ := cat.Store.CreateSet(0, "frames")
	cat.Store.AddToSet(id, 0, []int64{ids[0], ids[1]})
	b := &browser{t: t, h: s.Handler()}
	if body := b.do("GET", fmt.Sprintf("/set/%d", id), nil).Body.String(); !strings.Contains(body, fmt.Sprintf(`href="/photo/%d"`, ids[1])) {
		t.Fatal("a stacked frame in a set is hidden on its page")
	}
}

// A set's page shows the memes and screenshots put in it, unless the
// filter is set to hide them.
func TestSetShowsMemes(t *testing.T) {
	s, cat, _ := newTestServer(t)
	ids := starPhotos(t, cat, 2)
	cat.Store.DB.Exec(`UPDATE photos SET source = ? WHERE id = ?`, store.SourceMeme, ids[1])
	id, _ := cat.Store.CreateSet(0, "with a meme")
	cat.Store.AddToSet(id, 0, ids)
	b := &browser{t: t, h: s.Handler()}
	meme := fmt.Sprintf(`href="/photo/%d"`, ids[1])
	if body := b.do("GET", fmt.Sprintf("/set/%d", id), nil).Body.String(); !strings.Contains(body, meme) {
		t.Fatal("the meme put in the set is hidden")
	}
	if body := b.do("GET", fmt.Sprintf("/set/%d?source=photos", id), nil).Body.String(); strings.Contains(body, meme) {
		t.Fatal("the filter does not hide it")
	}
}

// On a set's page the header searches within the set; choosing photos to
// take out goes page by page, as the set's pages do.
func TestSetPageSearchAndEditPages(t *testing.T) {
	s, cat, _ := newTestServer(t)
	ids := starPhotos(t, cat, 125)
	b := &browser{t: t, h: s.Handler()}
	id, err := cat.Store.CreateSet(0, "Many")
	if err != nil {
		t.Fatal(err)
	}
	if _, err := cat.Store.AddToSet(id, 0, ids); err != nil {
		t.Fatal(err)
	}
	set := fmt.Sprintf("/set/%d", id)
	mustContain(t, "set page", b.do("GET", set, nil).Body.String(), `<form class="search" action="`+set+`"`, "Search this set")
	if strings.Contains(b.do("GET", "/", nil).Body.String(), "Search this set") {
		t.Fatal("the Photos page searches a set")
	}
	edit := b.do("GET", set+"?edit=1", nil).Body.String()
	mustContain(t, "edit view", edit, `href="`+set+`?edit=1&amp;page=1"`, "Next →")
	mustContain(t, "edit view, page 2", b.do("GET", set+"?edit=1&page=1", nil).Body.String(), `href="`+set+`?edit=1&amp;page=0"`, "← Previous", `name="id"`)
}

// A set shows memes and screenshots unless the filter says otherwise, and its
// filter form says so: submitted unchanged, it shows the same photos.
func TestSetPageSourceChoice(t *testing.T) {
	s, cat, _ := newTestServer(t)
	b := &browser{t: t, h: s.Handler()}
	id, err := cat.Store.CreateSet(0, "Mixed")
	if err != nil {
		t.Fatal(err)
	}
	set := fmt.Sprintf("/set/%d", id)
	everything := `<option value="all" selected>everything</option>`
	mustContain(t, "set page", b.do("GET", set, nil).Body.String(), everything)
	if strings.Contains(b.do("GET", set+"?source=", nil).Body.String(), everything) {
		t.Fatal(`"no memes or screenshots", asked for, shows as "everything"`)
	}
	mustContain(t, "camera only", b.do("GET", set+"?source=camera", nil).Body.String(), `<option value="camera" selected>`)
}

// A page still open on a set that was deleted can't change a set made
// since: its forms name the deleted set's id, which no set has again, and
// say when that set was made.
func TestSetStaleFormAfterDelete(t *testing.T) {
	s, cat, _ := newTestServer(t)
	b := &browser{t: t, h: s.Handler()}
	id, err := cat.Store.CreateSet(0, "A")
	if err != nil {
		t.Fatal(err)
	}
	stale := fmt.Sprintf("/set/%d", id)
	form := meant(t, cat, id, url.Values{"shared": {"1"}})
	if rec := b.do("POST", stale+"/delete", meant(t, cat, id, nil)); rec.Code != http.StatusSeeOther {
		t.Fatalf("delete: %d", rec.Code)
	}
	next, _ := cat.Store.CreateSet(0, "B")
	if next == id {
		t.Fatalf("the new set has the deleted one's id %d", id)
	}
	if rec := b.do("POST", stale+"/share", form); rec.Code != http.StatusNotFound {
		t.Fatalf("a form for the deleted set: %d", rec.Code)
	}
	if x, _ := cat.Store.Set(next); x == nil || x.Shared {
		t.Fatalf("a form for the deleted set shared the new one: %+v", x)
	}
}

// A form says which set it means by the set's number and by when the set
// was made. A catalogue from an early build kept no record of the numbers
// it had given to sets since deleted, so one of them can come round again,
// and a page left open since then still names it: such a page changes
// nothing, and neither does a form that doesn't say when its set was made.
func TestSetFormForAnotherSetOfTheSameNumber(t *testing.T) {
	s, cat, _ := newTestServer(t)
	ids := starPhotos(t, cat, 2)
	b := &browser{t: t, h: s.Handler()}
	old, err := cat.Store.CreateSet(0, "Old")
	if err != nil {
		t.Fatal(err)
	}
	if _, err := cat.Store.DB.Exec(`UPDATE sets SET created_at = created_at - 3600 WHERE id = ?`, old); err != nil {
		t.Fatal(err)
	}
	x, _ := cat.Store.Set(old)
	made := fmt.Sprint(x.CreatedAt)
	set := fmt.Sprintf("/set/%d", old)
	field := `name="made" value="` + made + `"`
	mustContain(t, "set page", b.do("GET", set, nil).Body.String(), field)
	mustContain(t, "edit page", b.do("GET", set+"?edit=1", nil).Body.String(), field)
	mustContain(t, "photo page", b.do("GET", fmt.Sprintf("/photo/%d", ids[0]), nil).Body.String(), field)
	mustContain(t, "photos page", b.do("GET", "/", nil).Body.String(), fmt.Sprintf(`<option value="%d.%s">Old</option>`, old, made))

	// the set goes, and its number comes round again, as only a table
	// from an early build lets it
	if err := cat.Store.DeleteSet(old); err != nil {
		t.Fatal(err)
	}
	if _, err := cat.Store.DB.Exec(`UPDATE sqlite_sequence SET seq = ? WHERE name = 'sets'`, old-1); err != nil {
		t.Fatal(err)
	}
	next, err := cat.Store.CreateSet(0, "New")
	if err != nil || next != old {
		t.Fatalf("the new set should have the old one's number %d: %d, %v", old, next, err)
	}
	same := func(what string) {
		t.Helper()
		x, _ := cat.Store.Set(next)
		if x == nil || x.Name != "New" || x.Count != 0 {
			t.Fatalf("%s changed the new set: %+v", what, x)
		}
	}
	refused := func(what, path string, f url.Values) {
		t.Helper()
		if rec := b.do("POST", path, f); rec.Code != http.StatusConflict {
			t.Fatalf("%s: %d, want %d", what, rec.Code, http.StatusConflict)
		}
		same(what)
	}
	photo := fmt.Sprint(ids[0])
	refused("the old page's rename", set+"/rename", url.Values{"made": {made}, "name": {"Mine now"}})
	refused("the old page's add", set+"/add", url.Values{"made": {made}, "id": {photo}})
	refused("the old page's delete", set+"/delete", url.Values{"made": {made}})
	refused("the old list page's add", "/sets/add", url.Values{"set": {fmt.Sprintf("%d.%s", old, made)}, "id": {photo}})
	// a page from before forms said when their set was made
	refused("a rename that doesn't say when the set was made", set+"/rename", url.Values{"name": {"Mine now"}})
	refused("a delete that doesn't say when the set was made", set+"/delete", nil)
	refused("an add from a list page that doesn't say it", "/sets/add", url.Values{"set": {fmt.Sprint(old)}, "id": {photo}})

	// the page as it is now changes the set it shows
	y, _ := cat.Store.Set(next)
	if rec := b.do("POST", set+"/rename", url.Values{"made": {fmt.Sprint(y.CreatedAt)}, "name": {"Renamed"}}); rec.Code != http.StatusSeeOther {
		t.Fatalf("rename from the page as it is: %d", rec.Code)
	}
	if rec := b.do("POST", "/sets/add", url.Values{"set": {fmt.Sprintf("%d.%d", next, y.CreatedAt)}, "id": {photo}}); rec.Code != http.StatusSeeOther {
		t.Fatalf("add from the list page as it is: %d", rec.Code)
	}
	if x, _ := cat.Store.Set(next); x.Name != "Renamed" || x.Count != 1 {
		t.Fatalf("the page as it is: %+v", x)
	}
}

// Enter in the form's "a new set" field posts as its first button, Add,
// does (to /sets/add, with the set the list happens to show): a name given
// makes a new set of the page's photos, and the listed set stays as it was.
// The page of photos, or the album, says what was done, once.
func TestNewSetNameWinsOverTheChosenSet(t *testing.T) {
	s, cat, _ := newTestServer(t)
	ids := starPhotos(t, cat, 125)
	b := &browser{t: t, h: s.Handler()}
	book, err := cat.Store.CreateSet(0, "Book")
	if err != nil {
		t.Fatal(err)
	}
	for _, from := range []string{"/", "/albums?dir=%2Fst"} {
		name := "Rome from " + from
		f := formIDs(ids[:3]...)
		f.Set("set", chosen(t, cat, book))
		f.Set("name", " "+name+" ")
		f.Set("back", from)
		rec := b.do("POST", "/sets/add", f)
		to := rec.Header().Get("Location")
		if rec.Code != http.StatusSeeOther || !strings.HasPrefix(to, from) {
			t.Fatalf("from %s: %d %q", from, rec.Code, to)
		}
		if x, _ := cat.Store.Set(book); x.Count != 0 {
			t.Fatalf("from %s: the photos went into the listed set (%d of them)", from, x.Count)
		}
		if x, _ := cat.Store.SetByName(0, name); x == nil || x.Count != 3 {
			t.Fatalf("from %s: the new set: %+v", from, x)
		}
		page := b.do("GET", to, nil).Body.String()
		mustContain(t, "after making a set from "+from, page, `role="status">Added the photos on this page to the set.`)
		if next := regexp.MustCompile(`href="([^"]*)">Next →`).FindStringSubmatch(page); next == nil || strings.Contains(next[1], "done") {
			t.Errorf("from %s: the link to the next page (it would say so again there): %q", from, next)
		}
	}
	// no name: the chosen set, as before, and the page says so
	f := formIDs(ids[0])
	f.Set("set", chosen(t, cat, book))
	f.Set("name", "  ")
	f.Set("back", "/")
	for _, want := range []string{"Added the photos on this page to the set.", "Those photos were in the set already."} {
		rec := b.do("POST", "/sets/add", f)
		if rec.Code != http.StatusSeeOther {
			t.Fatalf("add to the chosen set: %d", rec.Code)
		}
		mustContain(t, "after adding to the chosen set", b.do("GET", rec.Header().Get("Location"), nil).Body.String(), `role="status">`+want)
	}
	if x, _ := cat.Store.Set(book); x.Count != 1 {
		t.Fatalf("the chosen set holds %d", x.Count)
	}
	// a name one of their sets has: refused, nothing added anywhere
	f.Set("name", "book")
	f["id"] = []string{fmt.Sprint(ids[5])}
	if rec := b.do("POST", "/sets/add", f); rec.Code != http.StatusBadRequest {
		t.Fatalf("a new set named as one they have: %d", rec.Code)
	}
	if x, _ := cat.Store.Set(book); x.Count != 1 {
		t.Fatalf("after the refusal the set holds %d", x.Count)
	}
}

// A set made before the first account is everyone's to see once there are
// accounts, and the admins' to change and to add to; its pages say whose
// it is.
func TestSetsFromBeforeAccountsOnTheWeb(t *testing.T) {
	s, cat, _ := newTestServer(t)
	ids := starPhotos(t, cat, 2)
	old, err := cat.Store.CreateSet(0, "Old picks")
	if err != nil {
		t.Fatal(err)
	}
	if _, err := cat.Store.AddToSet(old, 0, ids[:1]); err != nil {
		t.Fatal(err)
	}
	hash, _ := auth.HashPassword(testPassword)
	if _, err := cat.Store.CreateUser("root", store.RoleAdmin, hash); err != nil {
		t.Fatal(err)
	}
	vi, _ := signIn(t, s, cat, "vi", store.RoleViewer)
	admin := &browser{t: t, h: s.Handler()}
	admin.login("root", testPassword)
	set := fmt.Sprintf("/set/%d", old)
	option := `<option value="` + chosen(t, cat, old) + `">Old picks</option>`
	photo := fmt.Sprintf("/photo/%d", ids[0])

	// another account: sees it, listed with the shared ones; can't change it
	list := vi.do("GET", "/sets", nil).Body.String()
	mustContain(t, "a viewer's sets", list, "Old picks", "From before accounts")
	page := vi.do("GET", set, nil)
	if page.Code != 200 || strings.Contains(page.Body.String(), "Change this set") {
		t.Fatalf("a viewer on the set's page: %d (or it offered changes)", page.Code)
	}
	if strings.Contains(page.Body.String(), "private") {
		t.Error("a set everyone sees is called private")
	}
	if rec := vi.do("POST", set+"/add", formIDs(ids[1])); rec.Code != http.StatusForbidden {
		t.Fatalf("a viewer added to it: %d", rec.Code)
	}
	if strings.Contains(vi.do("GET", "/", nil).Body.String(), option) {
		t.Error("the add form offers a viewer a set they can't change")
	}
	body := vi.do("GET", photo, nil).Body.String()
	mustContain(t, "a viewer's photo page", body, `<a href="`+set+`"`)
	if strings.Contains(body, `title="&#39;s set"`) || strings.Contains(body, `action="`+set+`/`) {
		t.Error("a viewer's photo page: a set of no one's, or buttons to change it")
	}

	// an admin: changes it, and the forms offer it
	list = admin.do("GET", "/sets", nil).Body.String()
	mustContain(t, "an admin's sets", list, "Old picks", "From before accounts")
	if strings.Contains(list, "Others' private sets") {
		t.Error("an admin's list calls it another's private set")
	}
	mustContain(t, "an admin on the set's page", admin.do("GET", set, nil).Body.String(), "Change this set", "archivis sets give")
	mustContain(t, "an admin's add form", admin.do("GET", "/", nil).Body.String(), option)
	mustContain(t, "an admin's photo page", admin.do("GET", fmt.Sprintf("/photo/%d", ids[1]), nil).Body.String(), `action="`+set+`/add"`)
	f := formIDs(ids[1])
	f.Set("set", chosen(t, cat, old))
	if rec := admin.do("POST", "/sets/add", f); rec.Code != http.StatusSeeOther {
		t.Fatalf("an admin added to it: %d", rec.Code)
	}
	if x, _ := cat.Store.Set(old); x.Count != 2 {
		t.Fatalf("after the admin added: %d photos", x.Count)
	}
}
