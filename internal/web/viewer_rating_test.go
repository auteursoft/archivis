package web

import (
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/auteursoft/archivis/internal/store"
)

// A viewer account can rate photos and judge the aesthetic score: the
// judgement is the account's own, as a star or a flag is, and is kept
// under its name. It still cannot do what editors do: name people, fix
// face labels, refresh the index or open originals.
func TestViewersCanRate(t *testing.T) {
	s, cat, _ := accountsServer(t)
	ids := starPhotos(t, cat, 2)
	if _, err := cat.Store.DB.Exec(`UPDATE photos SET aesthetic = 6.2 WHERE id = ?`, ids[0]); err != nil {
		t.Fatal(err)
	}
	vi, _ := signIn(t, s, cat, "vi", store.RoleViewer)
	ed, _ := signIn(t, s, cat, "ed", store.RoleEditor)
	rate := func(b *browser, id int64, body string) int {
		return b.api(fmt.Sprintf("/api/photo/%d/aesthetic", id), body).Code
	}
	if c := rate(vi, ids[0], `{"rating": 8}`); c != http.StatusOK {
		t.Fatalf("a viewer could not rate: %d", c)
	}
	if c := rate(vi, ids[0], `{"verdict": "low"}`); c != http.StatusOK {
		t.Fatalf("a viewer could not judge the score: %d", c)
	}
	if c := rate(ed, ids[0], `{"rating": 3}`); c != http.StatusOK {
		t.Fatalf("an editor could not rate: %d", c)
	}
	// each judgement under its own account's name
	for name, want := range map[string]string{"vi": "low", "ed": ""} {
		fb, err := cat.Store.PhotoFeedback(ids[0], name)
		if err != nil || fb == nil || fb.Verdict != want || (name == "ed" && fb.Rating.Float64 != 3) {
			t.Fatalf("%s's judgement: %+v %v", name, fb, err)
		}
	}
	// what any rater is held to, a viewer is too
	if c := rate(vi, ids[0], `{"rating": 11}`); c == http.StatusOK {
		t.Fatal("a rating of 11 was accepted")
	}
	if c := rate(vi, 999999, `{"rating": 5}`); c != http.StatusNotFound {
		t.Fatalf("rating a missing photo: %d", c)
	}
	// signed out: no rating
	anon := &browser{t: t, h: s.Handler()}
	if c := rate(anon, ids[0], `{"rating": 5}`); c == http.StatusOK {
		t.Fatal("rated without signing in")
	}
	// the rest of what editors do stays theirs
	for _, path := range []string{"/api/assign", "/api/unassign", "/api/person/1/rename", "/api/person/1/delete", "/api/match", "/api/refresh",
		fmt.Sprintf("/api/photo/%d/aesthetic/x", ids[0]), fmt.Sprintf("/api/photo/%d/other", ids[0]), fmt.Sprintf("/api/photo/%d", ids[0]), "/api/photo/x/aesthetic/../../refresh", "/api/person/1/aesthetic", "/api/photo//aesthetic"} {
		if rec := vi.api(path, "{}"); rec.Code != http.StatusForbidden {
			t.Errorf("a viewer's POST %s: %d, want 403", path, rec.Code)
		}
	}
	// and only sending a judgement opens: any other way of writing to
	// the same address is an editor's, as for every other address
	send := func(b *browser, method string) int {
		req := httptest.NewRequest(method, fmt.Sprintf("/api/photo/%d/aesthetic", ids[0]), strings.NewReader(`{"rating": 5}`))
		req.Host = "photos.example"
		req.Header.Set("Content-Type", "application/json")
		req.Header.Set("Sec-Fetch-Site", "same-origin")
		req.AddCookie(b.cookie)
		rec := httptest.NewRecorder()
		b.h.ServeHTTP(rec, req)
		return rec.Code
	}
	for _, method := range []string{http.MethodPut, http.MethodPatch, http.MethodDelete} {
		if c := send(vi, method); c != http.StatusForbidden {
			t.Errorf("a viewer's %s to the rating address: %d, want 403", method, c)
		}
		if c := send(ed, method); c != http.StatusMethodNotAllowed {
			t.Errorf("an editor's %s to the rating address: %d, want 405", method, c)
		}
	}
	if c := send(vi, http.MethodPost); c != http.StatusOK {
		t.Errorf("a viewer's POST sent the same way: %d", c)
	}
	if rec := vi.do("GET", fmt.Sprintf("/original/%d", ids[0]), nil); rec.Code != http.StatusForbidden {
		t.Errorf("a viewer's original: %d", rec.Code)
	}
	// the Users page says so where an admin picks a role
	root := &browser{t: t, h: s.Handler()}
	root.login("root", testPassword)
	mustContain(t, "the Users page", root.do("GET", "/admin/users", nil).Body.String(),
		"<b>viewer</b> browses, searches and rates photos", "<b>editor</b> also names people and downloads originals")
}

// A viewer's photo page shows the rating form and what they said; the
// other controls stay hidden on it, as on every page a viewer sees.
func TestViewersSeeTheRatingForm(t *testing.T) {
	s, cat, _ := accountsServer(t)
	ids := starPhotos(t, cat, 1)
	vi, _ := signIn(t, s, cat, "vi", store.RoleViewer)
	if c := vi.api(fmt.Sprintf("/api/photo/%d/aesthetic", ids[0]), `{"rating": 8}`).Code; c != http.StatusOK {
		t.Fatalf("rating: %d", c)
	}
	body := vi.do("GET", fmt.Sprintf("/photo/%d", ids[0]), nil).Body.String()
	mustContain(t, "a viewer's photo page", body, `class="readonly"`, `<form class="aesthetic-feedback"`, `data-rating="10"`, "You said: 8 / 10.")
	css, err := staticFS.ReadFile("static/app.css")
	if err != nil {
		t.Fatal(err)
	}
	hidden := ""
	for _, line := range strings.Split(string(css), "\n") {
		if strings.HasPrefix(line, ".readonly ") && strings.Contains(line, "display: none") {
			hidden += line
		}
	}
	if hidden == "" {
		t.Fatal("the stylesheet hides nothing from viewers")
	}
	if strings.Contains(hidden, ".aesthetic-feedback") {
		t.Errorf("the stylesheet hides the rating form from viewers: %s", hidden)
	}
	// what editors do is still hidden from them
	for _, want := range []string{".readonly .assignbar", ".readonly [data-action]", ".readonly input.pick", ".readonly .inline-assign"} {
		if !strings.Contains(hidden, want) {
			t.Errorf("the stylesheet no longer hides %s from viewers", want)
		}
	}
}
