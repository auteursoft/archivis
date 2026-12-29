//go:build browser

package web

import (
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
)

// The client speaks the protocol as the drivers expect it: checked against
// a stand-in driver, so that a slip here does not read as a browser's fault.
func TestWebDriverClient(t *testing.T) {
	type sent struct {
		method, path string
		body         map[string]any
	}
	var got []sent
	answer := map[string]string{
		"POST /session":                                      `{"value":{"sessionId":"s1","capabilities":{"browserName":"firefox","browserVersion":"155.0"}}}`,
		"POST /session/s1/url":                               `{"value":null}`,
		"GET /session/s1/url":                                `{"value":"http://127.0.0.1:1/guide#overall"}`,
		"POST /session/s1/element":                           `{"value":{"` + elementKey + `":"e1"}}`,
		"POST /session/s1/elements":                          `{"value":[{"` + elementKey + `":"e1"},{"` + elementKey + `":"e2"}]}`,
		"GET /session/s1/element/active":                     `{"value":{"` + elementKey + `":"e2"}}`,
		"GET /session/s1/element/e1/attribute/aria-expanded": `{"value":"true"}`,
		"GET /session/s1/element/e1/attribute/hidden":        `{"value":null}`,
		"GET /session/s1/element/e1/css/display":             `{"value":"none"}`,
		"GET /session/s1/element/e1/computedrole":            `{"value":"button"}`,
		"GET /session/s1/element/e1/rect":                    `{"value":{"x":10.5,"y":20,"width":300,"height":40}}`,
		"POST /session/s1/actions":                           `{"value":null}`,
		"DELETE /session/s1/actions":                         `{"value":null}`,
		"POST /session/s1/execute/sync":                      `{"value":[390,390]}`,
		"DELETE /session/s1":                                 `{"value":null}`,
	}
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		s := sent{method: r.Method, path: r.URL.Path}
		if b, _ := io.ReadAll(r.Body); len(b) > 0 {
			if err := json.Unmarshal(b, &s.body); err != nil {
				t.Errorf("%s %s: the body is no JSON object: %s", r.Method, r.URL.Path, b)
			}
		} else if r.Method == http.MethodPost {
			t.Errorf("POST %s carried no body: drivers refuse that", r.URL.Path)
		}
		got = append(got, s)
		w.Header().Set("Content-Type", "application/json")
		a, ok := answer[r.Method+" "+r.URL.Path]
		if !ok {
			w.WriteHeader(http.StatusNotFound)
			io.WriteString(w, `{"value":{"error":"unknown command","message":"no such command\nat line 2","stacktrace":""}}`)
			return
		}
		io.WriteString(w, a)
	}))
	defer srv.Close()
	w := &webdriver{base: srv.URL, client: srv.Client()}
	check := func(err error) {
		t.Helper()
		if err != nil {
			t.Fatal(err)
		}
	}
	last := func() sent { return got[len(got)-1] }

	check(w.open(map[string]any{"browserName": "firefox"}))
	if w.session != "s1" || w.Browser != "firefox" || w.Version != "155.0" {
		t.Fatalf("the session: %+v", w)
	}
	if caps := last().body["capabilities"].(map[string]any)["alwaysMatch"].(map[string]any); caps["browserName"] != "firefox" {
		t.Errorf("the capabilities asked for: %v", last().body)
	}
	check(w.get("http://127.0.0.1:1/"))
	if last().body["url"] != "http://127.0.0.1:1/" {
		t.Errorf("the address sent: %v", last().body)
	}
	if u, err := w.url(); err != nil || !strings.HasSuffix(u, "/guide#overall") {
		t.Errorf("the address read: %q %v", u, err)
	}
	e, err := w.find(".helpmark")
	check(err)
	if e != "e1" || last().body["using"] != "css selector" || last().body["value"] != ".helpmark" {
		t.Errorf("find: %q, sent %v", e, last().body)
	}
	if es, err := w.findAll("a"); err != nil || len(es) != 2 || es[1] != "e2" {
		t.Errorf("findAll: %v %v", es, err)
	}
	if a, err := w.active(); err != nil || a != "e2" {
		t.Errorf("active: %q %v", a, err)
	}
	if v, ok, err := w.attr(e, "aria-expanded"); err != nil || !ok || v != "true" {
		t.Errorf("an attribute: %q %v %v", v, ok, err)
	}
	if v, ok, err := w.attr(e, "hidden"); err != nil || ok || v != "" {
		t.Errorf("an attribute that is not set: %q %v %v", v, ok, err)
	}
	if v, err := w.style(e, "display"); err != nil || v != "none" {
		t.Errorf("a style: %q %v", v, err)
	}
	if v, err := w.role(e); err != nil || v != "button" {
		t.Errorf("the role: %q %v", v, err)
	}
	if r, err := w.rect(e); err != nil || r != (box{10.5, 20, 300, 40}) {
		t.Errorf("the rect: %+v %v", r, err)
	}
	if v, err := w.script("return 1"); err != nil || string(v) != "[390,390]" {
		t.Errorf("a script: %s %v", v, err)
	} else if args, ok := last().body["args"].([]any); !ok || len(args) != 0 {
		t.Errorf("a script with no arguments sent args %v: drivers want a list", last().body["args"])
	}
	// a command the driver does not know
	if _, err := w.label(e); !unsupported(err) || strings.Contains(err.Error(), "line 2") {
		t.Errorf("an unknown command: %v", err)
	}
	var we *wdError
	if _, err := w.label(e); !errors.As(err, &we) || we.Status != http.StatusNotFound {
		t.Errorf("an unknown command's error: %v", err)
	}

	// Option-Tab: Option goes down first and comes up last
	check(w.press(keyTab, keyAlt))
	if n := len(got); got[n-1].method != http.MethodDelete || got[n-1].path != "/session/s1/actions" || got[n-2].path != "/session/s1/actions" {
		t.Fatalf("actions are performed, then let go: %+v", got[n-2:])
	}
	src := got[len(got)-2].body["actions"].([]any)[0].(map[string]any)
	var keys []string
	for _, a := range src["actions"].([]any) {
		m := a.(map[string]any)
		keys = append(keys, m["type"].(string)+" "+m["value"].(string))
	}
	if src["type"] != "key" || strings.Join(keys, ", ") != "keyDown "+keyAlt+", keyDown "+keyTab+", keyUp "+keyTab+", keyUp "+keyAlt {
		t.Errorf("Option-Tab was sent as %v: %v", src["type"], keys)
	}
	// a click: onto the element, down, up, with a mouse
	check(w.click(e, 3, -4))
	src = got[len(got)-2].body["actions"].([]any)[0].(map[string]any)
	acts := src["actions"].([]any)
	move := acts[0].(map[string]any)
	if src["type"] != "pointer" || src["parameters"].(map[string]any)["pointerType"] != "mouse" || len(acts) != 4 ||
		move["type"] != "pointerMove" || move["origin"].(map[string]any)[elementKey] != "e1" || move["x"] != 3.0 || move["y"] != -4.0 ||
		acts[1].(map[string]any)["type"] != "pointerDown" || acts[3].(map[string]any)["type"] != "pointerUp" {
		t.Errorf("a click was sent as %v", src)
	}
	check(w.tap(e, 0, 0))
	if src = got[len(got)-2].body["actions"].([]any)[0].(map[string]any); src["parameters"].(map[string]any)["pointerType"] != "touch" {
		t.Errorf("a tap was sent as %v", src)
	}
	w.quit()
	if last().method != http.MethodDelete || last().path != "/session/s1" || w.session != "" {
		t.Errorf("quit: %+v", last())
	}
}
