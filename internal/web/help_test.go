package web

import (
	"fmt"
	"html"
	"os"
	"os/exec"
	"regexp"
	"strings"
	"testing"

	"github.com/auteursoft/archivis/internal/store"
)

// helpBlock returns the help text with that id in a page, and the marker
// that opens it.
func helpBlock(t *testing.T, what, body, id string) (marker, text string) {
	t.Helper()
	// a marker that controls a named group: the text has links to follow, so
	// it is no tooltip (which may hold nothing to press)
	m := regexp.MustCompile(`(?s)<span class="help[^"]*">\s*(<span class="helpmark"[^>]*aria-controls="` + id + `"[^>]*>.*?</span>)\s*<span class="helptext" id="` + id + `" role="group" aria-label="([^"]+)">(.*?)</span>\s*</span>`).FindStringSubmatch(body)
	if m == nil {
		t.Fatalf("%s: no help %q with a marker that opens it", what, id)
	}
	if !strings.Contains(m[1], `aria-label="`+m[2]+`"`) {
		t.Errorf("%s: the help %q and its marker are not named the same: %s", what, id, m[1])
	}
	if strings.Contains(m[1], "aria-describedby") || strings.Contains(m[1], "aria-expanded") {
		t.Errorf("%s: the marker of %q describes itself by its text, or says without the script whether it is open: %s", what, id, m[1])
	}
	return m[1], m[3]
}

// guideAnchors are the ids the Scores page gives its sections.
func guideAnchors(t *testing.T, s *Server) map[string]bool {
	t.Helper()
	out := map[string]bool{}
	for _, m := range regexp.MustCompile(`<h2 id="([^"]+)"`).FindAllStringSubmatch(get(t, s.Handler(), "/guide"), -1) {
		out[m[1]] = true
	}
	return out
}

// checkHelpLinks fails for a link in a help text that does not lead to a
// section of the Scores page.
func checkHelpLinks(t *testing.T, what, text string, anchors map[string]bool) int {
	t.Helper()
	links := regexp.MustCompile(`href="([^"]*)"`).FindAllStringSubmatch(text, -1)
	for _, l := range links {
		page, anchor, _ := strings.Cut(l[1], "#")
		if page != "/guide" || !anchors[anchor] {
			t.Errorf("%s: a link to %s, which is no section of the Scores page (%v)", what, l[1], anchors)
		}
	}
	return len(links)
}

// Beside Sort a help marker explains every option of the menu in one line
// each, linking to the Scores page's section for it. It opens on hover,
// tap and keyboard focus: it can take the focus, and its text is not a
// title attribute.
func TestSortHelpExplainsEveryOption(t *testing.T) {
	s, _, _ := newTestServer(t)
	h := s.Handler()
	anchors := guideAnchors(t, s)
	for _, want := range []string{"overall", "technical", "aesthetic", "focus"} {
		if !anchors[want] {
			t.Fatalf("the Scores page has no section %q to link to: %v", want, anchors)
		}
	}
	body := get(t, h, "/")
	marker, text := helpBlock(t, "the Photos page", body, "sort-help")
	for _, attr := range []string{`tabindex="0"`, `role="button"`, `aria-label="What the sort options mean"`} {
		if !strings.Contains(marker, attr) {
			t.Errorf("the marker lacks %s: %s", attr, marker)
		}
	}
	if strings.Contains(marker, "title=") {
		t.Errorf("the marker explains by a title attribute alone: %s", marker)
	}
	// the marker is beside Sort, before Advanced, and not inside Sort's label
	sel := strings.Index(body, `name="sort"`)
	label := sel + strings.Index(body[sel:], `</label>`)
	at := strings.Index(body, `aria-controls="sort-help"`)
	if adv := strings.Index(body, `<details class="advanced"`); !(label < at && at < adv) {
		t.Errorf("the marker is at %d; Sort's label ends at %d, Advanced starts at %d", at, label, adv)
	}
	// one line for each option of the menu, by the name the menu gives it
	menu := body[sel : sel+strings.Index(body[sel:], `</select>`)]
	options := regexp.MustCompile(`<option value="[^"]*"[^>]*>([^<]+)</option>`).FindAllStringSubmatch(menu, -1)
	if len(options) != 9 {
		t.Fatalf("the Sort menu has %d options", len(options))
	}
	lines := regexp.MustCompile(`(?s)<li>(.*?)</li>`).FindAllStringSubmatch(text, -1)
	if len(lines) != len(options) {
		t.Fatalf("%d lines of help for %d options:\n%s", len(lines), len(options), text)
	}
	for i, o := range options {
		line := lines[i][1]
		if !strings.HasPrefix(strings.TrimSpace(line), "<b>"+o[1]+"</b>") {
			t.Errorf("line %d of the help is not about %q: %s", i+1, html.UnescapeString(o[1]), line)
		}
		if plain := strings.TrimSpace(regexp.MustCompile(`<[^>]+>`).ReplaceAllString(line, "")); len(plain) < len(o[1])+15 {
			t.Errorf("the help for %q says nothing: %q", o[1], plain)
		}
	}
	if n := checkHelpLinks(t, "sort help", text, anchors); n < 5 {
		t.Errorf("the sort help links to %d sections of the Scores page", n)
	}
	for _, want := range []string{`href="/guide#overall"`, `href="/guide#technical"`, `href="/guide#aesthetic"`, `href="/guide#focus"`, `href="/guide#colourfulness"`} {
		if !strings.Contains(text, want) {
			t.Errorf("the sort help lacks a link %s", want)
		}
	}
	// an option only some pages have is explained where it is offered
	if strings.Contains(text, "Albums in their order") {
		t.Error("the Photos page explains an option only the album list has")
	}
	_, albums := helpBlock(t, "the album list", get(t, h, "/albums"), "sort-help")
	if !strings.Contains(albums, "<b>Albums in their order</b>") {
		t.Errorf("the album list does not explain its own option:\n%s", albums)
	}
}

// The menu and its help are one list: the options as before, and Best
// match first on a search.
func TestSortChoices(t *testing.T) {
	plain := sortChoices(false, false, nil)
	var values []string
	for _, c := range plain {
		values = append(values, c.Value)
		if c.Label == "" || c.Help == "" {
			t.Errorf("%q has no name or no help: %+v", c.Value, c)
		}
	}
	if got := strings.Join(values, " "); got != "overall technical aesthetic sharpness colorful newest oldest faces worst" {
		t.Fatalf("the options: %s", got)
	}
	if search := sortChoices(true, false, nil); len(search) != 10 || search[0].Value != "relevance" || search[0].Label != "Best match" {
		t.Fatalf("on a search: %+v", search)
	}
	if list := sortChoices(false, true, nil); len(list) != 10 || list[0].Value != "" || list[0].Label != "Albums in their order" {
		t.Fatalf("on the album list: %+v", list)
	}
}

// warned catalogues photos that carry each badge, and one that carries
// none.
func warned(t *testing.T, s *Server, st *store.Store) {
	t.Helper()
	fine := store.Photo{FocusScore: 0.8, ExposureScore: 0.9, ColorScore: 0.8}
	var rs []*store.Result
	for i, edit := range []func(p *store.Photo){
		func(p *store.Photo) {},
		func(p *store.Photo) { p.FocusScore = 0.29 },
		func(p *store.Photo) { p.ExposureScore = 0.49 },
		func(p *store.Photo) { p.ColorScore = 0.09 },
		func(p *store.Photo) { p.Blockiness = 1.6 },
		func(p *store.Photo) { p.ColorScore, p.Monochrome = 0.05, true },
	} {
		p := fine
		p.Path, p.Size, p.MTime, p.Fingerprint, p.Version = fmt.Sprintf("/w/%d.jpg", i), 1, 1, fmt.Sprintf("w%d", i), store.SchemaVersion
		edit(&p)
		rs = append(rs, &store.Result{Photo: p})
	}
	if err := st.Save(rs); err != nil {
		t.Fatal(err)
	}
}

// The badges on photo cards (soft, exposure, cast, JPEG, and the number)
// are explained by a help marker in the form, one line each with what
// sets it off, linking to the Scores page. Cards carry them as before.
func TestBadgeHelp(t *testing.T) {
	s, cat, _ := newTestServer(t)
	warned(t, s, cat.Store)
	body := get(t, s.Handler(), "/?sort=path")
	for badge, n := range map[string]int{"soft": 1, "exposure": 1, "cast": 1, "JPEG": 1} {
		if got := len(regexp.MustCompile(`<i title="[^"]+">`+badge+`</i>`).FindAllString(body, -1)); got != n {
			t.Errorf("%d cards carry the badge %s, want %d", got, badge, n)
		}
	}
	mustContain(t, "cards", body, `<i title="out of focus or blurred">soft</i>`, `<i title="badly over- or under-exposed">exposure</i>`,
		`<i title="strong colour cast">cast</i>`, `<i title="heavy JPEG compression">JPEG</i>`)
	marker, text := helpBlock(t, "the Photos page", body, "badge-help")
	for _, attr := range []string{`tabindex="0"`, `role="button"`, `aria-label="What the badges on photos mean"`} {
		if !strings.Contains(marker, attr) {
			t.Errorf("the marker lacks %s: %s", attr, marker)
		}
	}
	lines := regexp.MustCompile(`(?s)<li>(.*?)</li>`).FindAllStringSubmatch(text, -1)
	if len(lines) != 5 {
		t.Fatalf("%d lines of help for the number and four badges:\n%s", len(lines), text)
	}
	for i, want := range [][]string{
		{"overall score", `href="/guide#overall"`},
		{"<b>soft</b>", "30%", "out of focus or blurred", `href="/guide#focus"`},
		{"<b>exposure</b>", "50%", "over- or under-exposed", `href="/guide#exposure"`},
		{"<b>cast</b>", "10%", "colour cast", `href="/guide#colour"`},
		{"<b>JPEG</b>", "compression", `href="/guide#technical"`},
	} {
		for _, w := range want {
			if !strings.Contains(lines[i][1], w) {
				t.Errorf("line %d of the badge help lacks %q: %s", i+1, w, lines[i][1])
			}
		}
	}
	if n := checkHelpLinks(t, "badge help", text, guideAnchors(t, s)); n != 5 {
		t.Errorf("the badge help links to %d sections of the Scores page", n)
	}
}

// A card's badges are those the help describes, at the limits it gives.
func TestWarningsAtTheLimitsTheHelpGives(t *testing.T) {
	fine := store.Photo{FocusScore: 0.3, ExposureScore: 0.5, ColorScore: 0.1, Blockiness: 1.5}
	if w := warnings(fine); len(w) != 0 {
		t.Fatalf("a photo at every limit carries %+v", w)
	}
	for name, edit := range map[string]func(p *store.Photo){
		"soft":     func(p *store.Photo) { p.FocusScore = 0.299 },
		"exposure": func(p *store.Photo) { p.ExposureScore = 0.499 },
		"cast":     func(p *store.Photo) { p.ColorScore = 0.099 },
		"JPEG":     func(p *store.Photo) { p.Blockiness = 1.501 },
	} {
		p := fine
		edit(&p)
		if w := warnings(p); len(w) != 1 || w[0].Label != name || w[0].Title == "" {
			t.Errorf("just past the limit for %s: %+v", name, w)
		}
	}
	mono := fine
	mono.ColorScore, mono.Monochrome = 0, true
	if w := warnings(mono); len(w) != 0 {
		t.Fatalf("a black and white photo carries %+v", w)
	}
	all := store.Photo{}
	all.Blockiness = 9
	var got []string
	for _, w := range warnings(all) {
		got = append(got, w.Label)
	}
	if strings.Join(got, " ") != "soft exposure cast JPEG" {
		t.Fatalf("every badge, in the cards' order: %v", got)
	}
}

// Every page with the filter form has both helps, once.
func TestHelpOnEveryPageWithTheForm(t *testing.T) {
	s, cat, _ := newTestServer(t)
	starPhotos(t, cat, 3)
	id, err := cat.Store.CreateSet(0, "Book")
	if err != nil {
		t.Fatal(err)
	}
	groupNow(t, cat)
	h := s.Handler()
	for _, path := range []string{"/", "/albums", "/bursts", "/duplicates", fmt.Sprintf("/set/%d", id)} {
		body := get(t, h, path)
		for _, id := range []string{"sort-help", "badge-help"} {
			helpBlock(t, path, body, id)
			if n := strings.Count(body, `id="`+id+`"`); n != 1 {
				t.Errorf("%s has the help %s %d times", path, id, n)
			}
		}
	}
}

// Every option that sorts by a measurement links to the section of the
// Scores page that says what is measured; the two by date need none.
func TestEverySortByAMeasurementLinksToItsSection(t *testing.T) {
	s, _, _ := newTestServer(t)
	anchors := guideAnchors(t, s)
	for _, c := range sortChoices(true, true, []store.Profile{{Name: "photojournalism", Title: "Photojournalism"}}) {
		switch c.Value {
		case "relevance", "", "newest", "oldest":
			if c.Anchor != "" {
				t.Errorf("%q links to #%s", c.Label, c.Anchor)
			}
		default:
			if !anchors[c.Anchor] {
				t.Errorf("%q links to no section of the Scores page (%q)", c.Label, c.Anchor)
			}
		}
	}
	// colourfulness has a section of its own: the colour section is about casts
	guide := get(t, s.Handler(), "/guide")
	at := strings.Index(guide, `<h2 id="colourfulness">`)
	if at < 0 {
		t.Fatal("the Scores page has no section on colourfulness")
	}
	section := guide[at : at+strings.Index(guide[at+10:], "<h2")+10]
	for _, want := range []string{"Most colourful", "vivid", "no part of the"} {
		if !strings.Contains(section, want) {
			t.Errorf("the section on colourfulness lacks %q:\n%s", want, section)
		}
	}
}

// The help is a disclosure: the script says on the marker whether its text
// is open (aria-expanded), and Escape or a second press closes it with the
// focus left on the marker, which the stylesheet's .shut allows.
func TestHelpIsADisclosure(t *testing.T) {
	js, err := staticFS.ReadFile("static/app.js")
	if err != nil {
		t.Fatal(err)
	}
	from := strings.Index(string(js), "// help markers")
	if from < 0 {
		t.Fatal("the help script is not where it was")
	}
	script := string(js)[from:]
	for _, want := range []string{`setAttribute("aria-expanded"`, `classList.add("shut")`, `mark.focus()`} {
		if !strings.Contains(script, want) {
			t.Errorf("the help script lacks %s", want)
		}
	}
	css, err := staticFS.ReadFile("static/app.css")
	if err != nil {
		t.Fatal(err)
	}
	s, _, _ := newTestServer(t)
	show := strings.Index(string(css), ".help.open .helptext { display: block; }")
	shut := strings.Index(string(css), ".help.shut .helptext { display: none; }")
	if show < 0 || shut < show {
		t.Errorf("the stylesheet does not let a shut help stay shut while it has the focus (show at %d, shut at %d)", show, shut)
	}
	for _, page := range []string{"/", "/guide"} {
		if body := get(t, s.Handler(), page); strings.Contains(body, `role="tooltip"`) {
			t.Errorf("%s has a tooltip", page)
		}
	}
}

// On a narrow screen the help's text takes the form's width under its
// marker's line. Beside the marker, as on a wide screen, the Sort help ran
// off a phone's screen (seen in Chrome's emulation of one). The rules come
// after the ones they change, since a media query adds no weight.
func TestHelpFitsANarrowScreen(t *testing.T) {
	b, err := staticFS.ReadFile("static/app.css")
	if err != nil {
		t.Fatal(err)
	}
	// (a Windows checkout can end the stylesheet's lines its own way)
	css := strings.ReplaceAll(string(b), "\r\n", "\n")
	wide := strings.Index(css, ".help.badges .helptext { left: auto; right: 0; }")
	at := strings.Index(css, "@media (max-width: 800px) {\n  .filters { position: relative; }")
	if wide < 0 || at < wide {
		t.Fatalf("no rules for a narrow screen after the wide screen's (wide at %d, narrow at %d)", wide, at)
	}
	narrow := css[at:]
	narrow = narrow[:strings.Index(narrow, "\n}")]
	for _, want := range []string{
		// the text is placed in the form, not beside the marker
		".filters { position: relative; }",
		".help { position: static; display: block; }",
		// under the marker's line (where it would be in the flow), the form's width
		".helptext, .help.badges .helptext { top: auto; left: 12px; right: 12px; width: auto; }",
		// no room under the marker that is neither marker nor text
		".helpmark { vertical-align: top; }",
	} {
		if !strings.Contains(narrow, want) {
			t.Errorf("the narrow screen's rules lack %s:\n%s", want, narrow)
		}
	}
}

// The help's script, run against a stand-in page (testdata/help_script.js):
// hover, keyboard focus, Enter, Space, Escape, a tap, a second tap under
// the pointer and a click elsewhere each leave the text open or closed as
// they should, with aria-expanded and the focus to match. It needs node,
// and is skipped where there is none.
func TestHelpScript(t *testing.T) {
	node, err := exec.LookPath("node")
	if err != nil {
		t.Skip("node is not installed: the help script's states are not checked")
	}
	out, err := exec.Command(node, "testdata/help_script.js", "static/app.js").CombinedOutput()
	if err != nil {
		t.Fatalf("the help script: %v\n%s", err, out)
	}
}

// The guide's paragraph on the help says which lines link to the Scores
// page as the code has it: the options with nothing measured to explain
// are named as linking nowhere, and it does not say that every line links.
func TestDeployHelpSaysWhichLinesLink(t *testing.T) {
	b, err := os.ReadFile("../../DEPLOY.md")
	if err != nil {
		t.Fatal(err)
	}
	doc := strings.ReplaceAll(string(b), "\r\n", "\n")
	i := strings.Index(doc, "**Help where the words appear.**")
	if i < 0 {
		t.Fatal("DEPLOY.md has no paragraph on the help")
	}
	para := doc[i:]
	if j := strings.Index(para, "\n\n"); j >= 0 {
		para = para[:j]
	}
	para = strings.Join(strings.Fields(para), " ")
	if strings.Contains(para, "Each line links") {
		t.Errorf("the guide says every line links: %s", para)
	}
	k := strings.Index(para, "link nowhere")
	if k < 0 {
		t.Fatalf("the guide does not say which lines link nowhere: %s", para)
	}
	sentence := para[strings.LastIndex(para[:k], ". ")+1 : k]
	linked := 0
	for _, c := range append(sortChoices(true, true, []store.Profile{{Name: "photojournalism", Title: "Photojournalism"}}), sortChoices(false, false, nil)...) {
		named := strings.Contains(sentence, c.Label)
		if c.Anchor == "" && !named {
			t.Errorf("%q links nowhere, and the guide does not say so: %s", c.Label, sentence)
		}
		if c.Anchor != "" {
			linked++
			if named {
				t.Errorf("%q links to the Scores page, and the guide says it links nowhere: %s", c.Label, sentence)
			}
		}
	}
	if linked == 0 {
		t.Fatal("no option links: the test checks nothing")
	}
}
