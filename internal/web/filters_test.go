package web

import (
	"fmt"
	"regexp"
	"strings"
	"testing"
)

// advanced returns the filter form's Advanced part of a page: its opening
// tag, its summary's text and everything inside it; and where it starts in
// the page.
func advanced(t *testing.T, what, body string) (open bool, summary, inside string, at int) {
	t.Helper()
	at = strings.Index(body, `<details class="advanced"`)
	if at < 0 {
		t.Fatalf("%s: the filter form has no Advanced part", what)
	}
	end := strings.Index(body[at:], `</details>`)
	if end < 0 {
		t.Fatalf("%s: the Advanced part does not end", what)
	}
	inside = body[at : at+end]
	tag := inside[:strings.Index(inside, ">")+1]
	m := regexp.MustCompile(`(?s)<summary[^>]*>(.*?)</summary>`).FindStringSubmatch(inside)
	if m == nil {
		t.Fatalf("%s: the Advanced part has no summary to press", what)
	}
	text := regexp.MustCompile(`<[^>]+>`).ReplaceAllString(m[1], "")
	return strings.Contains(tag, " open"), strings.Join(strings.Fields(text), " "), inside, at
}

// The filter form shows Sort alone, with the filters under Advanced, which
// is closed while no filter is set.
func TestFiltersShowSortAlone(t *testing.T) {
	s, _, _ := newTestServer(t)
	h := s.Handler()
	body := get(t, h, "/")
	open, summary, inside, at := advanced(t, "the Photos page", body)
	if open {
		t.Error("Advanced is open though no filter is set")
	}
	if summary != "Advanced" {
		t.Errorf("the summary reads %q with no filter set", summary)
	}
	form := strings.Index(body, `<form class="filters"`)
	sort := strings.Index(body, `name="sort"`)
	apply := strings.Index(body, `>Apply</button>`)
	if !(form >= 0 && form < sort && sort < at && at+len(inside) < apply) {
		t.Fatalf("order in the form: form %d, sort %d, Advanced %d to %d, Apply %d", form, sort, at, at+len(inside), apply)
	}
	if strings.Contains(inside, `name="sort"`) {
		t.Error("Sort is under Advanced")
	}
	for _, name := range []string{"min_overall", "min_focus", "min_exposure", "max_cast", "max_jpeg", "min_aesthetic", "faces", "person", "tag",
		"starred", "flag", "mono", "source", "copies", "year_from", "year_to", "camera", "path", "words", "keyword"} {
		field := `name="` + name + `"`
		if !strings.Contains(inside, field) {
			t.Errorf("%s is not under Advanced", name)
		}
		if strings.Count(body, field) != 1 {
			t.Errorf("%s is in the page %d times", name, strings.Count(body, field))
		}
	}
	// a sort is no filter: choosing one leaves Advanced closed
	if open, summary, _, _ := advanced(t, "sorted", get(t, h, "/?sort=newest")); open || summary != "Advanced" {
		t.Errorf("sorted by newest: open %v, %q", open, summary)
	}
	// nor is what a form sends for a filter left as it was
	if open, summary, _, _ := advanced(t, "an empty form sent", get(t, h, "/?sort=overall&min_overall=&min_focus=&faces=&person=&tag=&flag=&mono=&source=&copies=&year_from=&year_to=&camera=&path=&words=&keyword=")); open || summary != "Advanced" {
		t.Errorf("the form sent with nothing set: open %v, %q", open, summary)
	}
}

// With a filter set, Advanced is open, so a filter at work is never
// hidden, and says how many are set.
func TestFiltersOpenWhenAFilterIsSet(t *testing.T) {
	s, _, _ := newTestServer(t)
	h := s.Handler()
	for _, c := range []struct {
		query, summary string
	}{
		{"min_focus=0.7", "Advanced 1 set"},
		{"min_focus=0.7&camera=D810&sort=newest", "Advanced 2 set"},
		{"starred=1", "Advanced 1 set"},                   // the Starred page
		{"flag=any", "Advanced 1 set"},                    // the Flagged page
		{"year_from=2019&year_to=2021", "Advanced 1 set"}, // Years is one filter
		{"year_to=2021", "Advanced 1 set"},
		{"year=2020", "Advanced 1 set"}, // an older link's single year shows in Years
		{"source=memes", "Advanced 1 set"},
		{"source=bogus", "Advanced"}, // not a choice: the page shows what it shows without it
		{"min_overall=70&min_focus=0.7&min_exposure=0.5&max_cast=3&max_jpeg=1.5&min_aesthetic=6&faces=1&person=1&tag=x&starred=1&flag=keep&mono=only&source=all&copies=one&year_from=2020&camera=a&path=b&words=c&keyword=d", "Advanced 19 set"}, // every one
		{"camera=+", "Advanced"}, // blank
	} {
		open, summary, _, _ := advanced(t, c.query, get(t, h, "/?"+c.query))
		if open != (c.summary != "Advanced") || summary != c.summary {
			t.Errorf("?%s: open %v, summary %q, want %q", c.query, open, summary, c.summary)
		}
	}
}

// Every page with the filter form has it the same way.
func TestFiltersCollapsedOnEveryPage(t *testing.T) {
	s, cat, _ := newTestServer(t)
	starPhotos(t, cat, 3)
	id, err := cat.Store.CreateSet(0, "Book")
	if err != nil {
		t.Fatal(err)
	}
	groupNow(t, cat)
	h := s.Handler()
	set := fmt.Sprintf("/set/%d", id)
	for _, path := range []string{"/", "/albums", "/bursts", "/duplicates", set} {
		body := get(t, h, path)
		if n := strings.Count(body, `<form class="filters"`); n != 1 {
			t.Errorf("%s has %d filter forms", path, n)
			continue
		}
		if open, summary, _, _ := advanced(t, path, body); open || summary != "Advanced" {
			t.Errorf("%s with no filter set: open %v, %q", path, open, summary)
		}
		sep := "?"
		if strings.Contains(path, "?") {
			sep = "&"
		}
		if open, summary, _, _ := advanced(t, path, get(t, h, path+sep+"min_focus=0.7&mono=only")); !open || summary != "Advanced 2 set" {
			t.Errorf("%s with two filters set: open %v, %q", path, open, summary)
		}
	}
	// a set shows memes and screenshots unless asked not to: that it does is
	// no filter set, and asking it not to is one
	if open, summary, _, _ := advanced(t, "a set, memes left out", get(t, h, set+"?source=")); !open || summary != "Advanced 1 set" {
		t.Errorf("a set with memes left out: open %v, %q", open, summary)
	}
	if open, summary, _, _ := advanced(t, "a set, everything asked for", get(t, h, set+"?source=all")); open || summary != "Advanced" {
		t.Errorf("a set with everything asked for, as it shows anyway: open %v, %q", open, summary)
	}
}

// filtersSet counts the filters a form shows as set.
func TestFiltersSetCounts(t *testing.T) {
	for _, c := range []struct {
		params map[string]string
		want   int
	}{
		{nil, 0},
		{map[string]string{"sort": "newest", "action": "/", "q": "dog", "dir": "/a", "page": "3", "reset": "/"}, 0},
		{map[string]string{"min_focus": "0.7"}, 1},
		{map[string]string{"min_focus": " "}, 0},
		{map[string]string{"year_from": "2019", "year_to": "2020", "path": "x"}, 2},
		{map[string]string{"source": "all", "source_default": "all"}, 0},
		{map[string]string{"source": "", "source_default": "all"}, 1},
		{map[string]string{"source": "camera", "source_default": "all"}, 1},
		{map[string]string{"source": "all"}, 1},
		// a source the form does not offer is read as its first choice
		{map[string]string{"source": "bogus"}, 0},
		{map[string]string{"source": "bogus", "source_default": "all"}, 1},
		{map[string]string{"source": "camera"}, 1},
		{map[string]string{"source": "memes"}, 1},
		{map[string]string{"source": "saved"}, 1},
	} {
		if got := filtersSet(c.params); got != c.want {
			t.Errorf("filtersSet(%v) = %d, want %d", c.params, got, c.want)
		}
	}
}

// Advanced draws its own arrow, so the browser's is hidden: Safari shows
// its marker whatever the summary's display, and there would be two.
func TestAdvancedHasOneArrow(t *testing.T) {
	css, err := staticFS.ReadFile("static/app.css")
	if err != nil {
		t.Fatal(err)
	}
	for _, want := range []string{
		`.filters .advanced summary::after { content: " ▸"; }`,
		`.filters .advanced summary::-webkit-details-marker { display: none; }`,
		`.filters .advanced summary { list-style: none;`,
	} {
		if !strings.Contains(string(css), want) {
			t.Errorf("the stylesheet lacks %s", want)
		}
	}
}
