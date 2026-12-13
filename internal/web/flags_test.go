package web

import (
	"encoding/json"
	"fmt"
	"html"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/auteursoft/archivis/internal/auth"
	"github.com/auteursoft/archivis/internal/catalog"
	"github.com/auteursoft/archivis/internal/indexer"
	"github.com/auteursoft/archivis/internal/store"
)

func signIn(t *testing.T, s *Server, cat *catalog.Catalog, name, role string) (*browser, int64) {
	t.Helper()
	hash, err := auth.HashPassword(testPassword)
	if err != nil {
		t.Fatal(err)
	}
	u, err := cat.Store.CreateUser(name, role, hash)
	if err != nil {
		t.Fatal(err)
	}
	b := &browser{t: t, h: s.Handler()}
	if rec := b.login(name, testPassword); rec.Code != http.StatusSeeOther {
		t.Fatalf("signing in %s: %d", name, rec.Code)
	}
	return b, u.ID
}

func flagsOf(t *testing.T, b *browser, ids []int64) map[string]string {
	t.Helper()
	var q []string
	for _, id := range ids {
		q = append(q, fmt.Sprint(id))
	}
	rec := b.do("GET", "/api/flags?ids="+strings.Join(q, ","), nil)
	if rec.Code != 200 {
		t.Fatalf("GET /api/flags: %d %s", rec.Code, rec.Body)
	}
	var out struct{ Flags map[string]string }
	if err := json.Unmarshal(rec.Body.Bytes(), &out); err != nil {
		t.Fatal(err)
	}
	return out.Flags
}

// Each account sets, changes and clears its own flags, viewers too; the
// "My flag" filter and the Flagged page list them; pages carry the buttons.
func TestFlagAPI(t *testing.T) {
	s, cat, _ := accountsServer(t)
	ids := starPhotos(t, cat, 3)
	vi, _ := signIn(t, s, cat, "vi", store.RoleViewer)
	ed, _ := signIn(t, s, cat, "ed", store.RoleEditor)
	flag := func(b *browser, id int64, f string) int {
		return b.api(fmt.Sprintf("/api/flag/%d", id), `{"flag":"`+f+`"}`).Code
	}
	if c := flag(vi, ids[0], "delete"); c != 200 {
		t.Fatalf("a viewer could not flag: %d", c)
	}
	flag(vi, ids[1], "slow")
	flag(vi, ids[1], "keep") // changes it
	flag(ed, ids[0], "keep")
	flag(ed, ids[2], "slow")
	flag(ed, ids[2], "") // cleared
	if c := flag(vi, ids[0], "burn"); c == 200 {
		t.Fatal("an unknown flag was accepted")
	}
	if c := flag(vi, 999999, "keep"); c != http.StatusNotFound {
		t.Fatalf("flagging a missing photo: %d", c)
	}
	if got := flagsOf(t, vi, ids); len(got) != 2 || got[fmt.Sprint(ids[0])] != "delete" || got[fmt.Sprint(ids[1])] != "keep" {
		t.Fatalf("vi's flags: %v", got)
	}
	if got := flagsOf(t, ed, ids); len(got) != 1 || got[fmt.Sprint(ids[0])] != "keep" {
		t.Fatalf("ed's flags: %v", got)
	}
	anon := &browser{t: t, h: s.Handler()}
	if rec := anon.api(fmt.Sprintf("/api/flag/%d", ids[0]), `{"flag":"keep"}`); rec.Code == 200 {
		t.Fatal("flagged without signing in")
	}
	// the filter, and the Flagged page
	body := vi.do("GET", "/?flag=delete", nil).Body.String()
	if !strings.Contains(body, "/st/0.jpg") || strings.Contains(body, "/st/1.jpg") {
		t.Fatal("My flag: delete does not list vi's delete flag alone")
	}
	body = vi.do("GET", "/?flag=any", nil).Body.String()
	mustContain(t, "flagged page", body, "Flagged photos", "/st/0.jpg", "/st/1.jpg", `<option value="any" selected>flagged</option>`,
		fmt.Sprintf(`class="triage" data-flag="%d"`, ids[0]), `data-set="keep"`, `data-set="slow"`, `data-set="delete"`, `href="/?flag=any" class="on"`)
	if strings.Contains(body, "/st/2.jpg") {
		t.Fatal("the Flagged page lists a photo vi did not flag")
	}
	if body = vi.do("GET", "/?flag=none", nil).Body.String(); !strings.Contains(body, "/st/2.jpg") || strings.Contains(body, "/st/0.jpg") {
		t.Fatal("My flag: not flagged")
	}
	// the photo page has the buttons, with keys
	body = vi.do("GET", fmt.Sprintf("/photo/%d", ids[0]), nil).Body.String()
	mustContain(t, "photo page", body, fmt.Sprintf(`class="triage words" data-flag="%d" data-keys="1"`, ids[0]), "An admin decides whether it happens.")
	// the review page is the admins'
	if rec := vi.do("GET", "/admin/flags", nil); rec.Code != http.StatusForbidden {
		t.Fatalf("a viewer opened the review page: %d", rec.Code)
	}
	if rec := ed.do("GET", "/admin/flags", nil); rec.Code != http.StatusForbidden {
		t.Fatalf("an editor opened the review page: %d", rec.Code)
	}
	if strings.Contains(body, `href="/admin/flags"`) {
		t.Fatal("a viewer is shown the Flags link")
	}
}

// The admins' review page: what others flagged waits to be decided, with
// who flagged what; Accept gives agreed suggestions the admin's own flag;
// decided photos wait to be moved; moves are listed; the locations show.
func TestFlagReview(t *testing.T) {
	s, cat, _ := accountsServer(t)
	st := cat.Store
	ids := starPhotos(t, cat, 5)
	admin := &browser{t: t, h: s.Handler()}
	if rec := admin.login("root", testPassword); rec.Code != http.StatusSeeOther {
		t.Fatal("admin sign-in")
	}
	vi, _ := signIn(t, s, cat, "vi", store.RoleViewer)
	ed, _ := signIn(t, s, cat, "ed", store.RoleEditor)
	flag := func(b *browser, id int64, f string) {
		t.Helper()
		if c := b.api(fmt.Sprintf("/api/flag/%d", id), `{"flag":"`+f+`"}`).Code; c != 200 {
			t.Fatalf("flag: %d", c)
		}
	}
	flag(vi, ids[0], "delete")
	flag(ed, ids[0], "delete") // both suggest delete
	flag(vi, ids[1], "slow")
	flag(ed, ids[1], "keep") // they differ: no suggestion to accept
	flag(ed, ids[2], "slow")
	flag(admin, ids[3], "slow") // decided

	page := func(q string) string {
		t.Helper()
		rec := admin.do("GET", "/admin/flags"+q, nil)
		if rec.Code != 200 {
			t.Fatalf("GET /admin/flags%s: %d %s", q, rec.Code, rec.Body)
		}
		return html.UnescapeString(rec.Body.String())
	}
	body := page("")
	mustContain(t, "review", body,
		`aria-current="page">To decide <small>3</small>`, `>Slow storage <small>1</small>`, `>Delete <small>0</small>`,
		"/st/0.jpg", "/st/1.jpg", "/st/2.jpg", "<b>vi</b>: delete", "<b>ed</b>: delete", "<b>ed</b>: keep", "<b>vi</b>: slow storage",
		"Accept the 2 suggestions on this page", // photos 0 and 2; photo 1's differ
		"Slow storage</th><td><b class=\"bad\">not set</b>", "archivis flags set-cold FOLDER", "Waiting to be moved</th><td>1 photos",
		`href="/admin/flags" class="on"`)
	if strings.Contains(body, "/st/3.jpg") {
		t.Fatal("a decided photo waits to be decided")
	}
	// accept: photos 0 and 2 get the admin's flag; photo 1 stays
	form := url.Values{"id": {fmt.Sprint(ids[0]), fmt.Sprint(ids[1]), fmt.Sprint(ids[2]), fmt.Sprint(ids[4])}}
	rec := admin.do("POST", "/admin/flags/accept", form)
	if rec.Code != http.StatusSeeOther || !strings.Contains(rec.Header().Get("Location"), "accepted=2") {
		t.Fatalf("accept: %d %s", rec.Code, rec.Header().Get("Location"))
	}
	if got := flagsOf(t, admin, ids); got[fmt.Sprint(ids[0])] != "delete" || got[fmt.Sprint(ids[2])] != "slow" || got[fmt.Sprint(ids[1])] != "" || got[fmt.Sprint(ids[4])] != "" {
		t.Fatalf("admin's flags after accepting: %v", got)
	}
	if rec := vi.do("POST", "/admin/flags/accept", form); rec.Code != http.StatusForbidden {
		t.Fatalf("a viewer accepted suggestions: %d", rec.Code)
	}
	body = page("?list=todo&accepted=2")
	mustContain(t, "after accepting", body, "Accepted 2 suggestions.", `>To decide <small>1</small>`, `>Delete <small>1</small>`, `>Slow storage <small>2</small>`, "/st/1.jpg")
	if strings.Contains(body, "Accept the") {
		t.Fatal("Accept offered with nothing agreed left")
	}
	body = page("?list=slow")
	mustContain(t, "slow list", body, "/st/2.jpg", "/st/3.jpg", `<li class="decider"><b>root</b>: slow storage</li>`)
	// a second admin who disagrees: a conflict, not moved
	al, _ := signIn(t, s, cat, "al", store.RoleAdmin)
	flag(al, ids[3], "delete")
	body = page("?list=conflict")
	mustContain(t, "conflict", body, `>Admins disagree <small>1</small>`, "/st/3.jpg", "<b>al</b>: delete", "<b>root</b>: slow storage")

	// locations and the Moved tab
	base, err := filepath.EvalSymlinks(t.TempDir()) // as the location is saved: links followed
	if err != nil {
		t.Fatal(err)
	}
	cold := filepath.Join(base, "cold")
	os.MkdirAll(cold, 0o755)
	if _, err := indexer.SetFlagDir(st, store.FlagSlow, cold, true); err != nil {
		t.Fatal(err)
	}
	flag(admin, ids[4], "slow")
	if err := st.MovedToSlow(ids[4], "/st/4.jpg", filepath.Join(cold, "st", "4.jpg"), 1, "root"); err != nil {
		t.Fatal(err)
	}
	body = page("?list=moved")
	mustContain(t, "moved", body, `aria-current="page">Moved <small>1</small>`, "/st/4.jpg", filepath.Join(cold, "st", "4.jpg"), "slow storage", "<code>"+cold+"</code> <span class=\"good\">ready</span>")
	os.Remove(filepath.Join(cold, indexer.StorageMarker))
	mustContain(t, "location without its marker", page(""), "not ready", "drive not mounted?")
	// the moved photo's page says where it is
	mustContain(t, "photo in slow storage", admin.do("GET", fmt.Sprintf("/photo/%d", ids[4]), nil).Body.String(), "in slow storage", "As an admin, yours decides")
}

// Without accounts there is one shared list, it decides, and everyone
// reaches the review page.
func TestFlagsWithoutAccounts(t *testing.T) {
	s, cat, _ := newTestServer(t)
	ids := starPhotos(t, cat, 2)
	b := &browser{t: t, h: s.Handler()}
	if c := b.api(fmt.Sprintf("/api/flag/%d", ids[0]), `{"flag":"delete"}`).Code; c != 200 {
		t.Fatalf("flag: %d", c)
	}
	rec := b.do("GET", "/admin/flags", nil)
	if rec.Code != 200 {
		t.Fatalf("review page without accounts: %d", rec.Code)
	}
	body := html.UnescapeString(rec.Body.String())
	mustContain(t, "review without accounts", body, `>To decide <small>0</small>`, `aria-current="page">Delete <small>1</small>`, "/st/0.jpg", "one shared list")
	mustContain(t, "nav without accounts", b.do("GET", "/people", nil).Body.String(), `href="/admin/flags"`)
	if d, _ := cat.Store.Decided(store.FlagDelete); len(d) != 1 {
		t.Fatalf("the shared list's flag did not decide: %v", d)
	}
}
