package web

import (
	"html"
	"net/http"
	"net/http/httptest"
	"os"
	"regexp"
	"strings"
	"testing"

	"github.com/auteursoft/archivis/internal/store"
)

// These tests hold DEPLOY.md to what the web interface does today: its
// filters and sort options, what each role may do, what a request that is
// not signed in gets, and the sections the pages send people to.

// deploy reads DEPLOY.md, with any line ends.
func deploy(t *testing.T) string {
	t.Helper()
	b, err := os.ReadFile("../../DEPLOY.md")
	if err != nil {
		t.Fatal(err)
	}
	return strings.ReplaceAll(string(b), "\r\n", "\n")
}

// deploySection is the guide's text under a heading, up to the next
// heading of the same or a higher level (a line of a code block is none).
func deploySection(t *testing.T, heading string) string {
	t.Helper()
	level := len(heading) - len(strings.TrimLeft(heading, "#"))
	var out []string
	in, code := false, false
	for _, l := range strings.Split(deploy(t), "\n") {
		if strings.HasPrefix(strings.TrimSpace(l), "```") {
			code = !code
		}
		if !code && strings.HasPrefix(l, "#") {
			n := len(l) - len(strings.TrimLeft(l, "#"))
			if in && n <= level {
				break
			}
			if l == heading {
				in = true
				continue
			}
		}
		if in {
			out = append(out, l)
		}
	}
	if !in {
		t.Fatalf("DEPLOY.md has no heading %q", heading)
	}
	return strings.Join(out, "\n")
}

// paragraph is the paragraph of text that starts with these words, on one
// line.
func paragraph(t *testing.T, text, start string) string {
	t.Helper()
	i := strings.Index(text, start)
	if i < 0 {
		t.Fatalf("DEPLOY.md has no paragraph starting %q", start)
	}
	p := text[i:]
	if j := strings.Index(p, "\n\n"); j >= 0 {
		p = p[:j]
	}
	return strings.Join(strings.Fields(p), " ")
}

// The guide names every filter under Advanced and every option of the
// Sort menu, as the form has them: read from the pages themselves, so a
// filter or sort added to the form is added to the guide.
func TestGuideNamesEveryFilterAndSort(t *testing.T) {
	s, cat, _ := newTestServer(t)
	if _, err := cat.Store.AddProfile("Photojournalism", "root"); err != nil {
		t.Fatal(err)
	}
	h := s.Handler()
	page := func(path string) string {
		req := httptest.NewRequest(http.MethodGet, path, nil)
		req.Host = "127.0.0.1:8088"
		rec := httptest.NewRecorder()
		h.ServeHTTP(rec, req)
		if rec.Code != http.StatusOK {
			t.Fatalf("%s: %d", path, rec.Code)
		}
		return rec.Body.String()
	}
	albums := deploySection(t, "### Albums")
	filters := paragraph(t, albums, "**The filters under Advanced**")
	sorts := paragraph(t, albums, "**The Sort menu**")

	photos := page("/")
	adv := regexp.MustCompile(`(?s)<details class="advanced".*?</details>`).FindString(photos)
	if adv == "" {
		t.Fatal("the Photos page has no Advanced part")
	}
	labels := regexp.MustCompile(`(?s)<label[^>]*>\s*(?:<input[^>]*>\s*)?([^<]+?)\s*<`).FindAllStringSubmatch(adv, -1)
	if len(labels) < 15 {
		t.Fatalf("found %d filters under Advanced", len(labels))
	}
	for _, m := range labels {
		name := strings.TrimSpace(strings.TrimRight(html.UnescapeString(m[1]), "≥≤ "))
		if !strings.Contains(filters, "**"+name+"**") {
			t.Errorf("the guide's list of filters does not name %q: %s", name, filters)
		}
	}

	n, profiles := 0, 0
	for _, body := range []string{photos, page("/albums")} {
		sel := regexp.MustCompile(`(?s)<select name="sort">.*?</select>`).FindString(body)
		for _, m := range regexp.MustCompile(`<option[^>]*>([^<]+)</option>`).FindAllStringSubmatch(sel, -1) {
			n++
			label := html.UnescapeString(strings.TrimSpace(m[1]))
			if label == "Most aesthetic (Photojournalism)" {
				profiles++
				label = "Most aesthetic (its name)" // a profile's choice, whatever it is called
			}
			if !strings.Contains(sorts, "**"+label+"**") {
				t.Errorf("the guide's list of sort options does not name %q: %s", label, sorts)
			}
		}
	}
	if n < 20 || profiles != 2 {
		t.Fatalf("found %d sort options on Photos and Albums, %d of them a profile's", n, profiles)
	}
}

// The guide's table of roles says what each role may do as the server
// decides it: each thing is in the row of the least role that may do it,
// and in no row of a lesser one.
func TestGuideRolesTable(t *testing.T) {
	accounts := deploySection(t, "## Accounts")
	rows := map[string]string{}
	for _, m := range regexp.MustCompile(`(?m)^\| (viewer|editor|admin) +\| (.+) \|$`).FindAllStringSubmatch(accounts, -1) {
		rows[m[1]] = m[2]
	}
	if len(rows) != 3 {
		t.Fatalf("the guide's roles table has rows for %d roles", len(rows))
	}
	order := []string{store.RoleViewer, store.RoleEditor, store.RoleAdmin}
	for _, c := range []struct {
		method, path, words string
	}{
		{"GET", "/", "browse"},
		{"POST", "/query", "search by photo"},
		{"POST", "/api/photo/7/aesthetic", "rate photos"},
		{"POST", "/api/star/7", "star"},
		{"POST", "/api/flag/7", "flag photos"},
		{"POST", "/sets/new", "sets"},
		{"POST", "/api/assign", "name people"},
		{"POST", "/api/unassign", "fix face labels"},
		{"POST", "/api/person/3/rename", "rename"},
		{"POST", "/api/person/3/delete", "delete people"},
		{"POST", "/api/match", "match faces again"},
		{"GET", "/original/7", "download originals"},
		{"GET", "/admin/users", "manage accounts"},
		{"POST", "/admin/invite", "invite people"},
		{"GET", "/admin/flags", "decide flags"},
		{"GET", "/admin/settings", "Settings"},
		{"GET", "/admin/models", "Models"},
		{"GET", "/admin/storage", "Storage"},
		{"POST", "/admin/albums/name", "name albums"},
	} {
		need := requiredRole(httptest.NewRequest(c.method, c.path, nil))
		for _, role := range order {
			has := strings.Contains(rows[role], c.words)
			if role == need && !has {
				t.Errorf("%s %s needs %s, and the guide's row for %s does not say %q: %s", c.method, c.path, need, role, c.words, rows[role])
			}
			if role != need && has {
				t.Errorf("%s %s needs %s, and the guide's row for %s says %q: %s", c.method, c.path, need, role, c.words, rows[role])
			}
		}
	}
}

// The guide has people check with curl that a password is required before
// a proxy publishes the site. It names the answers curl really gets: with
// accounts, a request that is no browser's page load is answered 401, not
// sent to the sign-in page.
func TestGuideNamesWhatCurlGets(t *testing.T) {
	curl := func(h http.Handler) int {
		req := httptest.NewRequest(http.MethodGet, "/", nil)
		req.Host = "127.0.0.1:8088"
		req.Header.Set("Accept", "*/*") // as curl sends
		rec := httptest.NewRecorder()
		h.ServeHTTP(rec, req)
		return rec.Code
	}
	open, _, _ := newTestServer(t)
	if got := curl(open.Handler()); got != http.StatusOK {
		t.Fatalf("with no password and no accounts curl gets %d", got)
	}
	shared, _, _ := newTestServer(t)
	shared.Auth = "ann:pw"
	withAccounts, _, _ := accountsServer(t)
	got := map[int]bool{curl(shared.Handler()): true, curl(withAccounts.Handler()): true}
	if !got[http.StatusUnauthorized] || len(got) != 1 {
		t.Fatalf("with a shared password and with accounts curl gets %v", got)
	}
	devices := deploySection(t, "## Using it from other devices")
	checks := 0
	for _, l := range strings.Split(devices, "\n") {
		if !strings.Contains(l, "http_code") && !strings.Contains(l, "`401`") {
			continue
		}
		checks++
		if strings.Contains(l, "303") {
			t.Errorf("the guide says curl may print 303, and it gets 401 with accounts too: %s", strings.TrimSpace(l))
		}
	}
	if checks < 4 {
		t.Fatalf("found %d lines on the curl check in the guide", checks)
	}
}

// A page that sends people to a section of DEPLOY.md names a heading the
// guide has.
func TestPagesNameSectionsTheGuideHas(t *testing.T) {
	doc := deploy(t)
	files, err := templateFS.ReadDir("templates")
	if err != nil {
		t.Fatal(err)
	}
	n := 0
	for _, f := range files {
		b, err := templateFS.ReadFile("templates/" + f.Name())
		if err != nil {
			t.Fatal(err)
		}
		for _, m := range regexp.MustCompile(`DEPLOY\.md, “([^”]+)”`).FindAllStringSubmatch(string(b), -1) {
			n++
			if !regexp.MustCompile(`(?m)^#{2,4} (\d+\. )?` + regexp.QuoteMeta(m[1]) + `$`).MatchString(doc) {
				t.Errorf("%s sends people to DEPLOY.md, “%s”, and the guide has no such heading", f.Name(), m[1])
			}
		}
	}
	if n == 0 {
		t.Fatal("no page names a section of DEPLOY.md: the test checks nothing")
	}
}
