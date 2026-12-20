package web

import (
	"fmt"
	"strings"
	"testing"

	"github.com/auteursoft/archivis/internal/store"
)

func intp(v int) *int { return &v }

// The photo page shows what the file says about itself, with where it was
// read; keywords link to their photos; a rejected file says so; a file
// that says nothing, or was not read, shows no section.
func TestPhotoPageShowsFileMeta(t *testing.T) {
	s, cat, _ := newTestServer(t)
	h := s.Handler()
	ids := starPhotos(t, cat, 4)
	if err := cat.Store.SetFileMeta(ids[0], &store.FileMeta{Title: "Moon walk", Headline: "Apollo 11", Caption: "Buzz <Aldrin>",
		Keywords: []string{"space", "Sea of Tranquility"}, Rating: intp(4), Label: "Red", Place: "Moon", Creator: "Neil Armstrong",
		People: []store.FileRegion{{Name: "Buzz Aldrin"}, {Name: "Neil"}}, Sources: []string{"embedded XMP", "0.xmp"}}); err != nil {
		t.Fatal(err)
	}
	cat.Store.SetFileMeta(ids[1], &store.FileMeta{Rating: intp(-1), Sources: []string{"IPTC"}})
	cat.Store.SetFileMeta(ids[2], &store.FileMeta{Sources: nil})

	body := get(t, h, fmt.Sprintf("/photo/%d", ids[0]))
	if i, j := strings.Index(body, "<h2>From the file</h2>"), strings.Index(body, "<h2>Quality</h2>"); i < 0 || j < i {
		t.Error("what the file says comes first, before the quality measures")
	}
	mustContain(t, "photo", body, "<h2>From the file</h2>", "<td>Moon walk</td>", "<td>Apollo 11</td>", "Buzz &lt;Aldrin&gt;",
		`<a href="/?keyword=space">space</a>`, `<a href="/?keyword=Sea%20of%20Tranquility">Sea of Tranquility</a>`,
		`title="4 of 5" aria-hidden="true">★★★★☆</span><span class="visually-hidden">4 of 5</span>`, "<td>Red</td>", "<td>Moon</td>", "<td>Neil Armstrong</td>", "<td>Buzz Aldrin, Neil</td>",
		"(from embedded XMP, 0.xmp)", "never changes what it says")
	body = get(t, h, fmt.Sprintf("/photo/%d", ids[1]))
	mustContain(t, "rejected photo", body, "<th>Rating</th><td>rejected</td>", "(from IPTC)")
	for _, id := range ids[2:] {
		if body := get(t, h, fmt.Sprintf("/photo/%d", id)); strings.Contains(body, "From the file") {
			t.Errorf("photo %d: a section for a file that says nothing", id)
		}
	}
}

// Words and Keyword filter the photo pages and stay in the form; the form
// offers the keywords files carry.
func TestKeywordAndWordsFilterPages(t *testing.T) {
	s, cat, _ := newTestServer(t)
	h := s.Handler()
	ids := starPhotos(t, cat, 3)
	cat.Store.SetFileMeta(ids[0], &store.FileMeta{Title: "March in Paris", Keywords: []string{"Paris", "protest"}})
	cat.Store.SetFileMeta(ids[1], &store.FileMeta{Caption: "Lyon at night", Keywords: []string{"paris"}})

	count := func(path string) string {
		body := get(t, h, path)
		i := strings.Index(body, `<h1 class="summary">`)
		if i < 0 {
			t.Fatalf("%s: no summary", path)
		}
		rest := body[i+len(`<h1 class="summary">`):]
		return rest[:strings.Index(rest, " ")]
	}
	for path, want := range map[string]string{
		"/":                             "3",
		"/?keyword=PARIS":               "2",
		"/?keyword=protest":             "1",
		"/?words=lyon":                  "1",
		"/?words=paris+march":           "1",
		"/?words=nowhere":               "0",
		"/?keyword=paris&words=night":   "1",
		"/?words=%25":                   "0",
		"/?keyword=%20protest%20&sort=": "1",
	} {
		if got := count(path); got != want {
			t.Errorf("%s: %s photos, want %s", path, got, want)
		}
	}
	body := get(t, h, "/?words=lyon&keyword=paris")
	mustContain(t, "form", body, `name="words" value="lyon"`, `name="keyword" value="paris"`, `list="keywords"`,
		`<datalist id="keywords">`, `<option value="Paris">Paris (2)</option>`, `<option value="protest">protest (1)</option>`)
}
