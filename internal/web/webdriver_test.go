//go:build browser

package web

// A small WebDriver client for the tests in real browsers (browser_test.go).
// Every browser ships a driver that speaks the same protocol over HTTP
// (https://www.w3.org/TR/webdriver2/): chromedriver for Chrome, geckodriver
// for Firefox, safaridriver for Safari. Speaking it with net/http keeps the
// module free of a dependency that would only serve these tests.

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

// elementKey is the name under which the protocol hands out an element.
const elementKey = "element-6066-11e4-a52e-4f735466cecf"

// Keys the protocol gives code points of their own.
const (
	keyTab    = "\uE004"
	keyEnter  = "\uE006" // the Return key of the main block
	keyShift  = "\uE008"
	keyAlt    = "\uE00A"
	keyEscape = "\uE00C"
	keySpace  = " "
)

// wdError is an error the driver answered with.
type wdError struct {
	Status  int
	Code    string `json:"error"`
	Message string `json:"message"`
}

func (e *wdError) Error() string {
	return fmt.Sprintf("webdriver: %s (%d): %s", e.Code, e.Status, strings.SplitN(e.Message, "\n", 2)[0])
}

// unsupported reports whether err says the driver does not know a command.
func unsupported(err error) bool {
	var e *wdError
	return errors.As(err, &e) && (e.Code == "unknown command" || e.Code == "unsupported operation" || e.Code == "unknown method")
}

// webdriver is one session of one browser.
type webdriver struct {
	base    string // the driver's address
	session string
	Browser string // as the browser names itself
	Version string
	client  *http.Client
}

type elem string

// call sends one command and returns what the driver put under "value".
func (w *webdriver) call(method, path string, body any) (json.RawMessage, error) {
	var rd io.Reader
	if body != nil {
		b, err := json.Marshal(body)
		if err != nil {
			return nil, err
		}
		rd = bytes.NewReader(b)
	} else if method == http.MethodPost {
		rd = strings.NewReader("{}") // a POST carries an object, also an empty one
	}
	req, err := http.NewRequest(method, w.base+path, rd)
	if err != nil {
		return nil, err
	}
	if rd != nil {
		req.Header.Set("Content-Type", "application/json; charset=utf-8")
	}
	res, err := w.client.Do(req)
	if err != nil {
		return nil, err
	}
	defer res.Body.Close()
	raw, err := io.ReadAll(res.Body)
	if err != nil {
		return nil, err
	}
	var env struct {
		Value json.RawMessage `json:"value"`
	}
	if err := json.Unmarshal(raw, &env); err != nil {
		return nil, fmt.Errorf("webdriver: %s %s answered %d with no JSON: %.200s", method, path, res.StatusCode, raw)
	}
	if res.StatusCode >= 400 {
		e := &wdError{Status: res.StatusCode}
		if json.Unmarshal(env.Value, e) != nil || e.Code == "" {
			e.Code, e.Message = "error", string(raw)
		}
		return nil, e
	}
	return env.Value, nil
}

// in is the path of a command of this session.
func (w *webdriver) in(path string) string { return "/session/" + w.session + path }

// open starts a session with the capabilities given (always matched).
func (w *webdriver) open(caps map[string]any) error {
	v, err := w.call(http.MethodPost, "/session", map[string]any{"capabilities": map[string]any{"alwaysMatch": caps}})
	if err != nil {
		return err
	}
	var s struct {
		SessionID    string `json:"sessionId"`
		Capabilities struct {
			BrowserName    string `json:"browserName"`
			BrowserVersion string `json:"browserVersion"`
		} `json:"capabilities"`
	}
	if err := json.Unmarshal(v, &s); err != nil || s.SessionID == "" {
		return fmt.Errorf("webdriver: no session in %.200s (%v)", v, err)
	}
	w.session, w.Browser, w.Version = s.SessionID, s.Capabilities.BrowserName, s.Capabilities.BrowserVersion
	return nil
}

// quit ends the session.
func (w *webdriver) quit() {
	if w.session != "" {
		w.call(http.MethodDelete, "/session/"+w.session, nil)
		w.session = ""
	}
}

func (w *webdriver) get(url string) error {
	_, err := w.call(http.MethodPost, w.in("/url"), map[string]string{"url": url})
	return err
}

func (w *webdriver) url() (string, error) {
	v, err := w.call(http.MethodGet, w.in("/url"), nil)
	if err != nil {
		return "", err
	}
	var s string
	return s, json.Unmarshal(v, &s)
}

func elemOf(v json.RawMessage) (elem, error) {
	var m map[string]string
	if err := json.Unmarshal(v, &m); err != nil || m[elementKey] == "" {
		return "", fmt.Errorf("webdriver: no element in %.200s", v)
	}
	return elem(m[elementKey]), nil
}

// find returns the first element a CSS selector matches.
func (w *webdriver) find(css string) (elem, error) {
	v, err := w.call(http.MethodPost, w.in("/element"), map[string]string{"using": "css selector", "value": css})
	if err != nil {
		return "", fmt.Errorf("%s: %w", css, err)
	}
	return elemOf(v)
}

// findAll returns every element a CSS selector matches, in the page's order.
func (w *webdriver) findAll(css string) ([]elem, error) {
	v, err := w.call(http.MethodPost, w.in("/elements"), map[string]string{"using": "css selector", "value": css})
	if err != nil {
		return nil, fmt.Errorf("%s: %w", css, err)
	}
	var ms []json.RawMessage
	if err := json.Unmarshal(v, &ms); err != nil {
		return nil, err
	}
	var es []elem
	for _, m := range ms {
		e, err := elemOf(m)
		if err != nil {
			return nil, err
		}
		es = append(es, e)
	}
	return es, nil
}

// active returns the element that has the focus.
func (w *webdriver) active() (elem, error) {
	v, err := w.call(http.MethodGet, w.in("/element/active"), nil)
	if err != nil {
		return "", err
	}
	return elemOf(v)
}

// str reads a command's answer that is a string or null (ok false).
func (w *webdriver) str(path string) (s string, ok bool, err error) {
	v, err := w.call(http.MethodGet, w.in(path), nil)
	if err != nil {
		return "", false, err
	}
	if string(bytes.TrimSpace(v)) == "null" {
		return "", false, nil
	}
	if err := json.Unmarshal(v, &s); err != nil {
		// a property can be a number or a boolean: as written
		return string(v), true, nil
	}
	return s, true, nil
}

// attr reads an attribute as the page's markup has it now (ok false: not set).
func (w *webdriver) attr(e elem, name string) (string, bool, error) {
	return w.str("/element/" + string(e) + "/attribute/" + name)
}

// prop reads a property of the element's object in the page.
func (w *webdriver) prop(e elem, name string) (string, bool, error) {
	return w.str("/element/" + string(e) + "/property/" + name)
}

// style reads a computed style.
func (w *webdriver) style(e elem, property string) (string, error) {
	s, _, err := w.str("/element/" + string(e) + "/css/" + property)
	return s, err
}

// role and label read what the browser computed for assistive technology:
// the role it gives the element and its accessible name.
func (w *webdriver) role(e elem) (string, error) {
	s, _, err := w.str("/element/" + string(e) + "/computedrole")
	return s, err
}

func (w *webdriver) label(e elem) (string, error) {
	s, _, err := w.str("/element/" + string(e) + "/computedlabel")
	return s, err
}

type box struct{ X, Y, Width, Height float64 }

// rect is where the element is on the page.
func (w *webdriver) rect(e elem) (box, error) {
	v, err := w.call(http.MethodGet, w.in("/element/"+string(e)+"/rect"), nil)
	if err != nil {
		return box{}, err
	}
	var b box
	return b, json.Unmarshal(v, &b)
}

// ref hands an element to a script as one of its arguments.
func ref(e elem) map[string]string { return map[string]string{elementKey: string(e)} }

// text is the element's text as the page shows it.
func (w *webdriver) text(e elem) (string, error) {
	s, _, err := w.str("/element/" + string(e) + "/text")
	return s, err
}

// script runs a script in the page and returns its answer as JSON.
func (w *webdriver) script(src string, args ...any) (json.RawMessage, error) {
	if args == nil {
		args = []any{}
	}
	return w.call(http.MethodPost, w.in("/execute/sync"), map[string]any{"script": src, "args": args})
}

// resize sets the window's size.
func (w *webdriver) resize(width, height int) error {
	_, err := w.call(http.MethodPost, w.in("/window/rect"), map[string]int{"width": width, "height": height})
	return err
}

// actions performs input sources' actions. The sources stay as they are
// left for the next call: the mouse where it was moved to, so that its next
// move starts from there, as a hand's does. (Letting go of everything
// between calls would put it back in the window's corner, and the way from
// there to the next place crosses the page.) Every key and button pressed
// here is let go in the same call.
func (w *webdriver) actions(sources ...map[string]any) error {
	_, err := w.call(http.MethodPost, w.in("/actions"), map[string]any{"actions": sources})
	return err
}

// press presses a key with the modifiers held, as a person at a keyboard.
func (w *webdriver) press(key string, mods ...string) error {
	var acts []map[string]any
	for _, m := range mods {
		acts = append(acts, map[string]any{"type": "keyDown", "value": m})
	}
	acts = append(acts, map[string]any{"type": "keyDown", "value": key}, map[string]any{"type": "keyUp", "value": key})
	for i := len(mods) - 1; i >= 0; i-- {
		acts = append(acts, map[string]any{"type": "keyUp", "value": mods[i]})
	}
	return w.actions(map[string]any{"type": "key", "id": "keyboard", "actions": acts})
}

// pointer builds a pointer's actions: a move onto the element (dx, dy from
// its middle), then what follows.
func pointer(kind string, e elem, dx, dy int, then ...map[string]any) map[string]any {
	acts := []map[string]any{{"type": "pointerMove", "duration": 100, "origin": map[string]string{elementKey: string(e)}, "x": dx, "y": dy}}
	acts = append(acts, then...)
	return map[string]any{"type": "pointer", "id": kind, "parameters": map[string]string{"pointerType": kind}, "actions": acts}
}

var (
	pointerDown = map[string]any{"type": "pointerDown", "button": 0}
	pointerUp   = map[string]any{"type": "pointerUp", "button": 0}
	pause       = map[string]any{"type": "pause", "duration": 60}
)

// hover moves the mouse onto the element (dx, dy from its middle).
func (w *webdriver) hover(e elem, dx, dy int) error {
	return w.actions(pointer("mouse", e, dx, dy))
}

// click moves the mouse onto the element and clicks, leaving it there.
func (w *webdriver) click(e elem, dx, dy int) error {
	return w.actions(pointer("mouse", e, dx, dy, pointerDown, pause, pointerUp))
}

// tap touches the element with a finger and lifts it.
func (w *webdriver) tap(e elem, dx, dy int) error {
	return w.actions(pointer("touch", e, dx, dy, pointerDown, pause, pointerUp))
}

// driverFor says which program drives a browser and how to give it a port.
func driverFor(browser string) (program string, args func(port int) []string, err error) {
	look := func(name, dirEnv string) string {
		if dir := os.Getenv(dirEnv); dirEnv != "" && dir != "" {
			if p := filepath.Join(dir, name); fileExists(p) {
				return p
			}
		}
		if p, err := exec.LookPath(name); err == nil {
			return p
		}
		return ""
	}
	switch browser {
	case "chrome":
		// GitHub's runners say where theirs is in CHROMEWEBDRIVER
		program = look("chromedriver", "CHROMEWEBDRIVER")
		args = func(port int) []string { return []string{fmt.Sprintf("--port=%d", port)} }
	case "firefox":
		program = look("geckodriver", "GECKOWEBDRIVER")
		args = func(port int) []string { return []string{"--port", fmt.Sprint(port)} }
	case "safari":
		program = look("safaridriver", "")
		args = func(port int) []string { return []string{"-p", fmt.Sprint(port)} }
	default:
		return "", nil, fmt.Errorf("ARCHIVIS_BROWSER is %q: chrome, firefox or safari", browser)
	}
	if program == "" {
		return "", nil, fmt.Errorf("no driver for %s on this machine", browser)
	}
	return program, args, nil
}

func fileExists(p string) bool {
	st, err := os.Stat(p)
	return err == nil && !st.IsDir()
}

// startDriver runs the browser's driver for the length of the test and
// returns its address.
func startDriver(t *testing.T, browser string) string {
	t.Helper()
	program, args, err := driverFor(browser)
	if err != nil {
		t.Fatal(err)
	}
	l, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	port := l.Addr().(*net.TCPAddr).Port
	l.Close()
	var out bytes.Buffer
	cmd := exec.Command(program, args(port)...)
	cmd.Stdout, cmd.Stderr = &out, &out
	if err := cmd.Start(); err != nil {
		t.Fatalf("%s: %v", program, err)
	}
	t.Cleanup(func() {
		cmd.Process.Kill()
		cmd.Wait()
		if t.Failed() {
			t.Logf("%s said:\n%s", filepath.Base(program), tail(out.String(), 4000))
		}
	})
	base := fmt.Sprintf("http://127.0.0.1:%d", port)
	client := &http.Client{Timeout: 2 * time.Second}
	for deadline := time.Now().Add(30 * time.Second); ; {
		res, err := client.Get(base + "/status")
		if err == nil {
			res.Body.Close()
			return base
		}
		if time.Now().After(deadline) {
			t.Fatalf("%s did not answer on port %d: %v\n%s", program, port, err, tail(out.String(), 2000))
		}
		time.Sleep(200 * time.Millisecond)
	}
}

func tail(s string, n int) string {
	if len(s) > n {
		return "…" + s[len(s)-n:]
	}
	return s
}

// newSession opens a browser at the driver's address; the test closes it.
func newSession(t *testing.T, base string, caps map[string]any) *webdriver {
	t.Helper()
	w := &webdriver{base: base, client: &http.Client{Timeout: 90 * time.Second}}
	var err error
	// a driver that has just let a session go can refuse the next for a moment
	for try := 0; try < 3; try++ {
		if err = w.open(caps); err == nil {
			break
		}
		time.Sleep(2 * time.Second)
	}
	if err != nil {
		t.Fatalf("no browser: %v", err)
	}
	t.Cleanup(w.quit)
	return w
}
