//go:build browser

package web

// Tests in real browsers. The other tests read the pages' markup, the
// stylesheet and the script as text; what a person meets is those three at
// work in a browser: whether Advanced opens and the form wraps within a
// narrow screen, whether the help opens when the pointer is on its marker,
// where the focus goes, what the browser hands a screen reader. These tests
// open the app's own pages in Chrome, Firefox or Safari and use the filter
// form (TestBrowserFilters…) and its two helps (TestBrowserHelp…) with a
// keyboard, a mouse and a finger (the last in Chrome's emulation of a
// phone).
//
// The pages are served by the web handler itself over a catalogue in a
// temporary folder (newTestServer), as in the other tests of this package:
// no models and no ONNX Runtime are needed to show them.
//
//	ARCHIVIS_BROWSER=chrome  go test -tags browser -run TestBrowser -v ./internal/web/
//	ARCHIVIS_BROWSER=firefox go test -tags browser -run TestBrowser -v ./internal/web/
//	ARCHIVIS_BROWSER=safari  go test -tags browser -run TestBrowser -v ./internal/web/
//
// The browser and its driver (chromedriver, geckodriver, safaridriver) have
// to be installed; Safari wants `sudo safaridriver --enable` once. Without
// the build tag none of this is compiled, so `go test ./...` needs no
// browser. CI runs all three (the browsers job).
//
// What they cannot tell: what a screen reader says aloud, a phone's own
// browser, a real touch screen.

import (
	"encoding/json"
	"fmt"
	"net/http/httptest"
	"os"
	"strings"
	"testing"
	"time"
)

// browserPage is the app in a browser, for one test.
type browserPage struct {
	t       *testing.T
	w       *webdriver
	browser string // chrome, firefox or safari
	site    string
	tabMods []string // what is held with Tab to move the focus to the next thing
}

type sessionKind int

const (
	desktop   sessionKind = iota
	noScripts             // scripts switched off in the browser
	phone                 // a phone's screen and a finger, as Chrome emulates them
)

// underTest is the browser these tests were asked to run in.
func underTest(t *testing.T) string {
	t.Helper()
	b := os.Getenv("ARCHIVIS_BROWSER")
	if b == "" {
		t.Skip("ARCHIVIS_BROWSER is not set (chrome, firefox or safari)")
	}
	return b
}

// capabilities asks the driver for the browser, without a window where the
// browser can do without one.
func capabilities(t *testing.T, browser string, kind sessionKind) map[string]any {
	t.Helper()
	switch browser {
	case "chrome":
		opts := map[string]any{"args": []string{"--headless=new", "--window-size=1280,900", "--no-sandbox", "--disable-gpu", "--disable-dev-shm-usage"}}
		switch kind {
		case noScripts:
			opts["prefs"] = map[string]any{"profile.managed_default_content_settings.javascript": 2}
		case phone:
			opts["mobileEmulation"] = map[string]any{"deviceMetrics": map[string]any{"width": 390, "height": 844, "pixelRatio": 3, "touch": true, "mobile": true}}
		}
		return map[string]any{"browserName": "chrome", "goog:chromeOptions": opts}
	case "firefox":
		opts := map[string]any{"args": []string{"-headless"}}
		if kind == noScripts {
			opts["prefs"] = map[string]any{"javascript.enabled": false}
		}
		if kind == phone {
			t.Skip("a phone's screen and touch are emulated in Chrome alone")
		}
		return map[string]any{"browserName": "firefox", "moz:firefoxOptions": opts}
	case "safari":
		if kind != desktop {
			t.Skip("Safari's driver can neither switch scripts off nor touch")
		}
		return map[string]any{"browserName": "safari"}
	}
	t.Fatalf("ARCHIVIS_BROWSER is %q: chrome, firefox or safari", browser)
	return nil
}

// openBrowser serves the app (a few photos, nobody signed in) and opens the
// browser under test on it.
func openBrowser(t *testing.T, kind sessionKind) *browserPage {
	t.Helper()
	browser := underTest(t)
	caps := capabilities(t, browser, kind)
	s, cat, _ := newTestServer(t)
	starPhotos(t, cat, 3)
	srv := httptest.NewServer(s.Handler())
	t.Cleanup(srv.Close)
	w := newSession(t, startDriver(t, browser), caps)
	t.Logf("browser: %s %s", w.Browser, w.Version)
	if browser != "chrome" {
		// Chrome was told a size as it started
		if err := w.resize(1280, 900); err != nil {
			t.Logf("could not size the window: %v", err)
		}
	}
	return &browserPage{t: t, w: w, browser: browser, site: srv.URL}
}

// A help in the page: the marker and the text it opens.
type helpIn struct {
	name       string // for messages
	id         string
	mark, text elem
	links      []elem
}

func (p *browserPage) must(err error) {
	p.t.Helper()
	if err != nil {
		p.t.Fatal(err)
	}
}

// load opens the Photos page afresh and finds a help in it.
func (p *browserPage) load(id string) *helpIn {
	p.t.Helper()
	p.must(p.w.get(p.site + "/"))
	h := &helpIn{name: id, id: id}
	var err error
	h.mark, err = p.w.find(`.helpmark[aria-controls="` + id + `"]`)
	p.must(err)
	h.text, err = p.w.find("#" + id)
	p.must(err)
	h.links, err = p.w.findAll("#" + id + " a")
	p.must(err)
	if len(h.links) == 0 {
		p.t.Fatalf("%s has no link", id)
	}
	return h
}

// shown reports whether the help's text is on the screen.
func (p *browserPage) shown(h *helpIn) bool {
	p.t.Helper()
	d, err := p.w.style(h.text, "display")
	p.must(err)
	return d != "none"
}

// said is what the marker tells assistive technology about the text:
// "true" (open), "false" (closed) or "" (nothing: no script has run).
func (p *browserPage) said(h *helpIn) string {
	p.t.Helper()
	s, _, err := p.w.attr(h.mark, "aria-expanded")
	p.must(err)
	return s
}

// describe says where things stand, for a failure's message.
func (p *browserPage) describe(h *helpIn) string {
	at := "nothing"
	if a, err := p.w.active(); err == nil {
		switch {
		case a == h.mark:
			at = "the marker"
		default:
			at = "something else"
			for i, l := range h.links {
				if a == l {
					at = fmt.Sprintf("link %d of the text", i+1)
				}
			}
			if html, ok, _ := p.w.prop(a, "outerHTML"); ok && at == "something else" {
				at = fmt.Sprintf("%.90s", html)
			}
		}
	}
	return fmt.Sprintf("text shown %v, aria-expanded %q, focus on %s", p.shown(h), p.said(h), at)
}

// eventually waits a moment for the browser to get there: it handles what
// was done to it on its own time.
func (p *browserPage) eventually(ok func() bool) bool {
	for deadline := time.Now().Add(3 * time.Second); ; time.Sleep(50 * time.Millisecond) {
		if ok() {
			return true
		}
		if time.Now().After(deadline) {
			return false
		}
	}
}

// expect checks that the text is open or closed and that the marker says
// the same.
func (p *browserPage) expect(h *helpIn, after string, open bool) {
	p.t.Helper()
	want := "false"
	if open {
		want = "true"
	}
	if !p.eventually(func() bool { return p.shown(h) == open && p.said(h) == want }) {
		p.t.Errorf("%s, %s: want the text shown %v and aria-expanded %q; %s", h.name, after, open, want, p.describe(h))
	}
}

// expectFocus checks where the focus is.
func (p *browserPage) expectFocus(h *helpIn, after string, on elem, what string) {
	p.t.Helper()
	if !p.eventually(func() bool { a, err := p.w.active(); return err == nil && a == on }) {
		p.t.Errorf("%s, %s: the focus is not on %s; %s", h.name, after, what, p.describe(h))
	}
}

// tab moves the focus on by one, as the Tab key does.
func (p *browserPage) tab() {
	p.t.Helper()
	p.must(p.w.press(keyTab, p.tabMods...))
}

// tabTo presses Tab until the focus is on the element. If it never gets
// there, it says where the focus went instead.
func (p *browserPage) tabTo(e elem) bool {
	p.t.Helper()
	var went []string
	for i := 0; i < 80; i++ {
		p.tab()
		a, err := p.w.active()
		if err == nil && a == e {
			return true
		}
		if len(went) < 14 {
			at := fmt.Sprint(err)
			if err == nil {
				html, _, _ := p.w.prop(a, "outerHTML")
				at = fmt.Sprintf("%.60s", strings.Join(strings.Fields(html), " "))
			}
			if len(went) == 0 || went[len(went)-1] != at {
				went = append(went, at)
			}
		}
	}
	p.t.Logf("Tab went to: %s", strings.Join(went, " | "))
	return false
}

// findTab loads the page and moves the focus onto a help's marker with Tab
// alone, which reaches it in every browser: it is in the Tab order by its
// tabindex.
//
// From there on Safari differs. As it comes, Safari's Tab goes to form
// fields and to what has a tabindex, and passes every link on every site;
// Option-Tab goes to links too (or Tab alone, with its setting "Press Tab
// to highlight each item on a webpage"). So in Safari the steps that
// follow move on with Option-Tab, as someone using Safari from the
// keyboard does to reach a link.
func (p *browserPage) findTab(id string) *helpIn {
	p.t.Helper()
	p.tabMods = nil
	h := p.load(id)
	if !p.tabTo(h.mark) {
		p.t.Fatalf("%s: Tab alone never reaches the marker", id)
	}
	if p.browser == "safari" {
		p.tabMods = []string{keyAlt}
	}
	return h
}

// outside is a part of the page that does nothing when pressed and that no
// help's text covers: the counts in the header.
func (p *browserPage) outside() elem {
	p.t.Helper()
	e, err := p.w.find("header .stats")
	p.must(err)
	return e
}

// reach moves the pointer onto the marker and from there to a part of the
// open text the way a hand does: down into the text first, then across. (A
// straight line from the marker to a link can cut the corner outside both,
// and the text closes when the pointer is on neither.)
func (p *browserPage) reach(h *helpIn, part elem) {
	p.t.Helper()
	p.must(p.w.hover(h.mark, 0, 0))
	if !p.eventually(func() bool { return p.shown(h) }) {
		p.t.Fatalf("%s: the text does not show with the pointer on the marker; %s", h.name, p.describe(h))
	}
	m, err := p.w.rect(h.mark)
	p.must(err)
	x, err := p.w.rect(h.text)
	p.must(err)
	// the spot of the text right under the marker's middle
	dx := int(m.X + m.Width/2 - (x.X + x.Width/2))
	dy := int(6 - x.Height/2)
	p.must(p.w.hover(h.text, dx, dy))
	p.must(p.w.hover(part, 0, 0))
}

// The filter form's Advanced, which holds every filter: what it is in the
// page for one test.
type advancedIn struct {
	details, summary elem
	field            elem // one of the filters under it
}

func (p *browserPage) loadAdvanced(query string) *advancedIn {
	p.t.Helper()
	p.must(p.w.get(p.site + "/" + query))
	a := &advancedIn{}
	var err error
	a.details, err = p.w.find("form.filters details.advanced")
	p.must(err)
	a.summary, err = p.w.find("form.filters details.advanced > summary")
	p.must(err)
	a.field, err = p.w.find(`form.filters details.advanced [name="min_overall"]`)
	p.must(err)
	return a
}

// seen asks the browser whether an element is rendered: what is under a
// closed Advanced is in the page but not on the screen.
func (p *browserPage) seen(e elem) bool {
	p.t.Helper()
	v, err := p.w.script("return arguments[0].checkVisibility()", ref(e))
	p.must(err)
	return string(v) == "true"
}

// expectAdvanced checks that Advanced is open or closed: as the browser
// has it, by whether a filter under it is on the screen, and by the arrow
// the stylesheet draws on it.
func (p *browserPage) expectAdvanced(a *advancedIn, after string, open bool) {
	p.t.Helper()
	arrow := "▸"
	if open {
		arrow = "▾"
	}
	var is string
	var seen bool
	var drawn string
	ok := p.eventually(func() bool {
		is, _, _ = p.w.prop(a.details, "open")
		seen = p.seen(a.field)
		v, err := p.w.script("return getComputedStyle(arguments[0], '::after').content", ref(a.summary))
		p.must(err)
		drawn = string(v)
		return is == fmt.Sprint(open) && seen == open && strings.Contains(drawn, arrow)
	})
	if !ok {
		p.t.Errorf("Advanced, %s: want it open %v with the arrow %s; the browser says open %s, a filter under it is on the screen %v, the arrow drawn is %s", after, open, arrow, is, seen, drawn)
	}
}

// fits checks that the filter form is within the screen's width: the page
// no wider than the screen, and every control of the form that is on the
// screen wholly within it.
func (p *browserPage) fits(when string) {
	p.t.Helper()
	v, err := p.w.script(`
		const w = window.innerWidth, out = [];
		for (const e of document.querySelectorAll("form.filters select, form.filters input, form.filters button, form.filters summary, form.filters a, form.filters .helpmark")) {
			if (!e.checkVisibility()) continue;
			const r = e.getBoundingClientRect();
			if (r.width === 0 && r.height === 0) continue;
			if (r.left < -0.5 || r.right > w + 0.5) out.push((e.name || e.textContent.trim().slice(0, 20) || e.tagName) + " from " + Math.round(r.left) + " to " + Math.round(r.right));
		}
		return [w, document.documentElement.scrollWidth, out.join("; ")];`)
	p.must(err)
	var got []any
	if err := json.Unmarshal(v, &got); err != nil || len(got) != 3 {
		p.t.Fatalf("the form's measures: %s (%v)", v, err)
	}
	screen, _ := got[0].(float64)
	page, _ := got[1].(float64)
	if screen > 800 {
		p.t.Fatalf("this screen is not narrow: %.0f wide", screen)
	}
	if page > screen+0.5 {
		p.t.Errorf("the filter form, %s: the page is %.0f wide on a screen %.0f wide", when, page, screen)
	}
	if out, _ := got[2].(string); out != "" {
		p.t.Errorf("the filter form, %s: on a screen %.0f wide these run off it: %s", when, screen, out)
	}
}

// The filter form in a browser: Sort shows, the filters are under Advanced
// and off the screen until it is opened; a click on Advanced opens and
// closes it, and so do Enter and Space with the focus on it; with a filter
// set it is open by itself and says how many are set; and it has the one
// arrow the stylesheet draws, the browser's own being hidden.
func TestBrowserFiltersAdvanced(t *testing.T) {
	p := openBrowser(t, desktop)
	a := p.loadAdvanced("")
	sort, err := p.w.find(`form.filters select[name="sort"]`)
	p.must(err)
	if !p.seen(sort) {
		t.Error("Sort is not on the screen")
	}
	p.expectAdvanced(a, "the page just loaded", false)
	if label, err := p.w.text(a.summary); err != nil || !strings.HasPrefix(strings.TrimSpace(label), "Advanced") || strings.Contains(label, "set") {
		t.Errorf("with no filter set Advanced reads %q (%v)", label, err)
	}
	// the browser's own marker is hidden, or there would be two arrows
	v, err := p.w.script("const s = arguments[0]; return [getComputedStyle(s).listStyleType, getComputedStyle(s).display, getComputedStyle(s, '::-webkit-details-marker').display]", ref(a.summary))
	p.must(err)
	var styles []string
	if err := json.Unmarshal(v, &styles); err != nil || len(styles) != 3 {
		t.Fatalf("the summary's styles: %s (%v)", v, err)
	}
	if styles[0] != "none" {
		t.Errorf("Advanced keeps the browser's own marker: list-style-type is %q", styles[0])
	}
	if p.browser == "safari" {
		// Safari draws its marker as a part of its own, whatever the list style
		switch styles[2] {
		case "none":
		case styles[1], "":
			t.Logf("Safari does not tell its marker's style apart from the summary's (%q): that Advanced shows one arrow there stays for a person to see", styles[2])
		default:
			t.Errorf("Safari's own marker on Advanced is displayed %q: there are two arrows", styles[2])
		}
	}
	// the mouse
	p.must(p.w.click(a.summary, 0, 0))
	p.expectAdvanced(a, "a click on it", true)
	p.must(p.w.click(a.summary, 0, 0))
	p.expectAdvanced(a, "a second click on it", false)
	// the keyboard
	a = p.loadAdvanced("")
	ways := [][]string{nil}
	if p.browser == "safari" {
		ways = append(ways, []string{keyAlt})
	}
	reached := false
	for _, mods := range ways {
		p.tabMods = mods
		a = p.loadAdvanced("")
		if reached = p.tabTo(a.summary); reached {
			break
		}
	}
	if !reached {
		t.Fatal("Tab never reaches Advanced")
	}
	p.must(p.w.press(keyEnter))
	p.expectAdvanced(a, "Enter with the focus on it", true)
	if on, err := p.w.active(); err != nil || on != a.summary {
		t.Errorf("after Enter the focus is not on Advanced (%v)", err)
	}
	p.must(p.w.press(keySpace))
	p.expectAdvanced(a, "Space with the focus on it", false)
	p.must(p.w.press(keySpace))
	p.expectAdvanced(a, "Space again", true)
	// under it, the next Tab is on its first filter
	p.tab()
	if on, err := p.w.active(); err != nil || on != a.field {
		html := ""
		if err == nil {
			html, _, _ = p.w.prop(on, "outerHTML")
		}
		t.Errorf("Tab from the open Advanced is not on its first filter but on %.90s (%v)", html, err)
	}
	// a filter at work is never hidden
	a = p.loadAdvanced("?min_focus=0.7&camera=D810")
	p.expectAdvanced(a, "a page with two filters set", true)
	if label, err := p.w.text(a.summary); err != nil || !strings.Contains(label, "2 set") {
		t.Errorf("with two filters set Advanced reads %q (%v)", label, err)
	}
	focus, err := p.w.find(`form.filters select[name="min_focus"]`)
	p.must(err)
	if v, _, err := p.w.prop(focus, "value"); err != nil || v != "0.7" {
		t.Errorf("the Focus filter shows %q (%v), want 0.7", v, err)
	}
	p.must(p.w.click(a.summary, 0, 0))
	p.expectAdvanced(a, "a click on it while filters are set", false)
}

// In a narrow window, in every browser, the filter form wraps within the
// window's width, with Advanced closed and open.
func TestBrowserFiltersNarrowWindow(t *testing.T) {
	p := openBrowser(t, desktop)
	p.must(p.w.resize(600, 900))
	a := p.loadAdvanced("")
	p.fits("in a narrow window with Advanced closed")
	p.must(p.w.click(a.summary, 0, 0))
	p.expectAdvanced(a, "a click on it in a narrow window", true)
	p.fits("in a narrow window with Advanced open")
}

// On a phone's screen with a finger (Chrome's emulation of both): the
// filter form wraps within the screen's width, a tap on Advanced opens it
// and a second tap closes it.
func TestBrowserFiltersTouch(t *testing.T) {
	p := openBrowser(t, phone)
	a := p.loadAdvanced("")
	p.fits("on a phone's screen with Advanced closed")
	p.must(p.w.tap(a.summary, 0, 0))
	p.expectAdvanced(a, "a tap on it", true)
	p.fits("on a phone's screen with Advanced open")
	p.must(p.w.tap(a.summary, 0, 0))
	p.expectAdvanced(a, "a second tap on it", false)
}

// The helps (beside Sort, and for the badges) used from the keyboard: Tab
// reaches the marker and the text opens; Escape, Space and Enter close and
// open it and the marker says which; closing it leaves the focus on the
// marker; Tab goes on into the text's links and out of it; a link leads to
// its section of the Scores page.
func TestBrowserHelpKeyboard(t *testing.T) {
	for _, id := range []string{"sort-help", "badge-help"} {
		t.Run(id, func(t *testing.T) { helpKeyboard(t, id) })
	}
}

// helpKeyboard uses one help from the keyboard, in a browser of its own:
// its last step leaves the page by a link, and the next help starts as a
// person's visit does, on a page just opened.
func helpKeyboard(t *testing.T, id string) {
	p := openBrowser(t, desktop)
	h := p.findTab(id)
	p.expect(h, "Tab onto the marker", true)
	p.must(p.w.press(keyEscape))
	p.expect(h, "Escape", false)
	p.expectFocus(h, "Escape", h.mark, "the marker")
	p.must(p.w.press(keySpace))
	p.expect(h, "Space on the closed marker", true)
	p.must(p.w.press(keySpace))
	p.expect(h, "Space on the open marker", false)
	p.expectFocus(h, "Space on the open marker", h.mark, "the marker")
	p.must(p.w.press(keyEnter))
	p.expect(h, "Enter on the closed marker", true)
	// into the text
	p.tab()
	p.expectFocus(h, "Tab from the open marker", h.links[0], "the first link of the text")
	p.expect(h, "Tab from the open marker", true)
	p.must(p.w.press(keyEscape))
	p.expect(h, "Escape on a link of the text", false)
	p.expectFocus(h, "Escape on a link of the text", h.mark, "the marker")
	// through it and out
	p.must(p.w.press(keyEnter))
	p.expect(h, "Enter again", true)
	// the focus is on the marker: one Tab for each link ends on the last
	for range h.links {
		p.tab()
	}
	p.expectFocus(h, "Tab to the last link", h.links[len(h.links)-1], "the last link of the text")
	p.expect(h, "Tab to the last link", true)
	p.tab()
	p.expect(h, "Tab out of the text", false)
	// a link leads to its section
	h = p.findTab(id)
	p.tab()
	p.expectFocus(h, "Tab from the marker", h.links[0], "the first link of the text")
	href, _, err := p.w.attr(h.links[0], "href")
	p.must(err)
	p.must(p.w.press(keyEnter))
	var at string
	if !p.eventually(func() bool { at, _ = p.w.url(); return strings.HasSuffix(at, href) }) {
		t.Fatalf("%s: Enter on the first link (%s) led to %s", id, href, at)
	}
	// (the address changes before the new page is there to look in)
	section := `[id="` + href[strings.Index(href, "#")+1:] + `"]`
	if !p.eventually(func() bool { _, err = p.w.find(section); return err == nil }) {
		t.Errorf("%s: the page %s has no such section: %v", id, href, err)
	}
}

// The helps used with a mouse: the text shows while the pointer is on the
// marker or on the text (so its links can be reached), a click keeps it
// open when the pointer leaves, a click elsewhere or a second click closes
// it, and the marker says which.
func TestBrowserHelpMouse(t *testing.T) {
	p := openBrowser(t, desktop)
	for _, id := range []string{"sort-help", "badge-help"} {
		h := p.load(id)
		out := p.outside()
		if p.shown(h) {
			t.Errorf("%s shows before anything was done; %s", id, p.describe(h))
		}
		p.must(p.w.hover(h.mark, 0, 0))
		p.expect(h, "the pointer on the marker", true)
		p.reach(h, h.links[0])
		p.expect(h, "the pointer moved onto a link of the text", true)
		p.must(p.w.hover(out, 0, 0))
		p.expect(h, "the pointer moved away", false)
		// a click keeps it
		p.must(p.w.click(h.mark, 0, 0))
		p.expect(h, "a click on the marker", true)
		p.must(p.w.hover(out, 0, 0))
		p.expect(h, "a click on the marker, then the pointer moved away", true)
		p.must(p.w.click(out, 0, 0))
		p.expect(h, "a click elsewhere", false)
		// a second click closes it under the pointer
		p.must(p.w.click(h.mark, 0, 0))
		p.expect(h, "a click on the marker again", true)
		p.must(p.w.click(h.mark, 0, 0))
		p.expect(h, "a second click with the pointer still on the marker", false)
		p.must(p.w.hover(out, 0, 0))
		p.must(p.w.hover(h.mark, 0, 0))
		p.expect(h, "the pointer away and back on the marker", true)
		// a link in the text can be clicked
		href, _, err := p.w.attr(h.links[0], "href")
		p.must(err)
		p.reach(h, h.links[0])
		p.must(p.w.click(h.links[0], 0, 0))
		var at string
		if !p.eventually(func() bool { at, _ = p.w.url(); return strings.HasSuffix(at, href) }) {
			t.Errorf("%s: a click on the first link (%s) led to %s", id, href, at)
		}
	}
}

// A click elsewhere that leaves the focus where it was (a script's click
// stands in for it: a real mouse click moves the focus away first, a tap
// on some touch screens does not) closes the help and puts the focus on
// its marker, not on a link that no longer shows.
func TestBrowserHelpClosedFromOutside(t *testing.T) {
	p := openBrowser(t, desktop)
	for _, id := range []string{"sort-help", "badge-help"} {
		h := p.load(id)
		out := p.outside()
		p.must(p.w.click(h.mark, 0, 0))
		p.expect(h, "a click on the marker", true)
		_, err := p.w.script("arguments[0].focus()", ref(h.links[0]))
		p.must(err)
		p.expectFocus(h, "a script put the focus on the first link", h.links[0], "that link")
		p.expect(h, "the focus on a link of the text", true)
		_, err = p.w.script("arguments[0].click()", ref(out))
		p.must(err)
		p.expect(h, "a click elsewhere with the focus still on a link", false)
		p.expectFocus(h, "a click elsewhere with the focus still on a link", h.mark, "the marker")
		// and it opens again on the next visit
		p.must(p.w.click(out, 0, 0))
		p.expect(h, "a real click elsewhere", false)
		p.must(p.w.hover(h.mark, 0, 0))
		p.expect(h, "the pointer back on the marker", true)
	}
}

// What the browser hands a screen reader for each help: a button with the
// help's name that controls a group of the same name. (Whether it is open
// is aria-expanded, which the other tests follow at every step.) What a
// screen reader then says is its own doing and is not tested here.
func TestBrowserHelpNames(t *testing.T) {
	p := openBrowser(t, desktop)
	named := func(id, what string, e elem, wantRole, wantName string) {
		t.Helper()
		role, err := p.w.role(e)
		if unsupported(err) {
			t.Skipf("this browser's driver does not tell computed roles: %v", err)
		}
		p.must(err)
		if role != wantRole {
			t.Errorf("%s: the %s's role is %q, want %q", id, what, role, wantRole)
		}
		name, err := p.w.label(e)
		if unsupported(err) {
			t.Skipf("this browser's driver does not tell computed names: %v", err)
		}
		p.must(err)
		if name != wantName {
			t.Errorf("%s: the %s's name is %q, want %q", id, what, name, wantName)
		}
	}
	for _, c := range []struct{ id, name string }{{"sort-help", "What the sort options mean"}, {"badge-help", "What the badges on photos mean"}} {
		h := p.load(c.id)
		if !p.eventually(func() bool { return p.said(h) == "false" }) {
			t.Errorf("%s: on a page just loaded the marker says aria-expanded %q, want false", c.id, p.said(h))
		}
		named(c.id, "marker", h.mark, "button", c.name)
		if ctl, _, err := p.w.attr(h.mark, "aria-controls"); err != nil || ctl != c.id {
			t.Errorf("%s: the marker controls %q (%v)", c.id, ctl, err)
		}
		// the text is handed on only while it shows
		p.must(p.w.click(h.mark, 0, 0))
		p.expect(h, "a click on the marker", true)
		named(c.id, "text", h.text, "group", c.name)
	}
}

// With scripts switched off the helps still work by the stylesheet: the
// text shows while the pointer is on the marker and while the marker or a
// link in the text has the focus, and the links lead on.
func TestBrowserHelpWithoutScripts(t *testing.T) {
	p := openBrowser(t, noScripts)
	for _, id := range []string{"sort-help", "badge-help"} {
		h := p.load(id)
		// the script would have said closed by now
		time.Sleep(300 * time.Millisecond)
		if s := p.said(h); s != "" {
			t.Fatalf("scripts are not off in this browser: the marker of %s says aria-expanded %q", id, s)
		}
		shown := func(after string, want bool) {
			t.Helper()
			if !p.eventually(func() bool { return p.shown(h) == want }) {
				t.Errorf("%s without scripts, %s: want the text shown %v; %s", id, after, want, p.describe(h))
			}
		}
		out := p.outside()
		shown("nothing done", false)
		p.must(p.w.hover(h.mark, 0, 0))
		shown("the pointer on the marker", true)
		p.reach(h, h.links[0])
		shown("the pointer moved onto a link of the text", true)
		p.must(p.w.hover(out, 0, 0))
		shown("the pointer moved away", false)
		if !p.tabTo(h.mark) {
			t.Fatalf("%s without scripts: Tab never reaches the marker", id)
		}
		shown("Tab onto the marker", true)
		p.tab()
		p.expectFocus(h, "Tab from the marker, without scripts", h.links[0], "the first link of the text")
		shown("Tab onto the first link", true)
		for range h.links {
			p.tab()
		}
		shown("Tab out of the text", false)
		href, _, err := p.w.attr(h.links[0], "href")
		p.must(err)
		p.must(p.w.hover(out, 0, 0))
		p.reach(h, h.links[0])
		p.must(p.w.click(h.links[0], 0, 0))
		var at string
		if !p.eventually(func() bool { at, _ = p.w.url(); return strings.HasSuffix(at, href) }) {
			t.Errorf("%s without scripts: a click on the first link (%s) led to %s", id, href, at)
		}
	}
}

// within checks where a help's open text lies on a narrow screen: all of it
// within the screen's width, right under its marker's line, and the page no
// wider than the screen for it.
func (p *browserPage) within(h *helpIn) {
	p.t.Helper()
	v, err := p.w.script("return [window.innerWidth, document.documentElement.scrollWidth]")
	p.must(err)
	var widths []float64
	if err := json.Unmarshal(v, &widths); err != nil || len(widths) != 2 {
		p.t.Fatalf("the screen's width: %s (%v)", v, err)
	}
	screen, page := widths[0], widths[1]
	if screen > 800 {
		p.t.Fatalf("this screen is not narrow: %.0f wide", screen)
	}
	x, err := p.w.rect(h.text)
	p.must(err)
	m, err := p.w.rect(h.mark)
	p.must(err)
	if x.X < 0 || x.X+x.Width > screen+0.5 {
		p.t.Errorf("%s: the text runs from %.0f to %.0f on a screen %.0f wide", h.name, x.X, x.X+x.Width, screen)
	}
	if page > screen+0.5 {
		p.t.Errorf("%s: with the text open the page is %.0f wide on a screen %.0f wide", h.name, page, screen)
	}
	if gap := x.Y - (m.Y + m.Height); gap < -2 || gap > 12 {
		p.t.Errorf("%s: the text starts %.0f below its marker's foot (marker %.0f to %.0f, text from %.0f)", h.name, gap, m.Y, m.Y+m.Height, x.Y)
	}
	if x.Width < 200 {
		p.t.Errorf("%s: the text is %.0f wide: too narrow to read", h.name, x.Width)
	}
}

// In a narrow window (every browser lays the page out as it would on a
// narrow screen) the text takes the form's width under its marker: beside
// the marker it would run off a phone's screen. The pointer can still go
// from the marker onto the text and to its links.
func TestBrowserHelpNarrowWindow(t *testing.T) {
	p := openBrowser(t, desktop)
	p.must(p.w.resize(600, 900))
	for _, id := range []string{"sort-help", "badge-help"} {
		h := p.load(id)
		form, err := p.w.find("form.filters")
		p.must(err)
		p.must(p.w.click(h.mark, 0, 0))
		p.expect(h, "a click on the marker in a narrow window", true)
		p.within(h)
		f, err := p.w.rect(form)
		p.must(err)
		x, err := p.w.rect(h.text)
		p.must(err)
		if x.X < f.X || x.X-f.X > 20 || f.X+f.Width-(x.X+x.Width) > 20 || x.X+x.Width > f.X+f.Width {
			t.Errorf("%s: the text runs from %.0f to %.0f in a form from %.0f to %.0f: it does not take the form's width", id, x.X, x.X+x.Width, f.X, f.X+f.Width)
		}
		p.must(p.w.click(p.outside(), 0, 0))
		p.expect(h, "a click elsewhere", false)
		p.must(p.w.hover(h.mark, 0, 0))
		p.expect(h, "the pointer on the marker", true)
		p.reach(h, h.links[0])
		p.expect(h, "the pointer moved onto a link of the text", true)
	}
}

// On a phone's screen, with a finger (as Chrome emulates both): a tap on
// the marker opens the text, all of it within the screen's width; a second
// tap closes it, and so does a tap elsewhere; a link in it can be tapped.
func TestBrowserHelpTouch(t *testing.T) {
	p := openBrowser(t, phone)
	for _, id := range []string{"sort-help", "badge-help"} {
		h := p.load(id)
		out := p.outside()
		p.must(p.w.tap(h.mark, 0, 0))
		p.expect(h, "a tap on the marker", true)
		p.within(h)
		p.must(p.w.tap(h.mark, 0, 0))
		p.expect(h, "a second tap on the marker", false)
		p.must(p.w.tap(h.mark, 0, 0))
		p.expect(h, "a third tap on the marker", true)
		p.must(p.w.tap(out, 0, 0))
		p.expect(h, "a tap elsewhere", false)
		p.must(p.w.tap(h.mark, 0, 0))
		p.expect(h, "a tap on the marker again", true)
		href, _, err := p.w.attr(h.links[0], "href")
		p.must(err)
		p.must(p.w.tap(h.links[0], 0, 0))
		var at string
		if !p.eventually(func() bool { at, _ = p.w.url(); return strings.HasSuffix(at, href) }) {
			t.Errorf("%s: a tap on the first link (%s) led to %s", id, href, at)
		}
	}
}
