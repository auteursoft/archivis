// The help markers' script (static/app.js), run against a stand-in page:
// node help_script.js path/to/app.js. TestHelpScript runs it where node is
// installed. It exits non-zero at the first state that is wrong.
const fs = require("fs");
const assert = require("assert");
const src = fs.readFileSync(process.argv[2], "utf8");
const block = src.slice(src.indexOf("// help markers"), src.lastIndexOf("})();"));
const timers = [];
const setTimeout = (fn) => timers.push(fn);
const flush = () => { while (timers.length) timers.shift()(); };
function node(name) {
  const cls = new Set();
  return { name, attrs: {}, listeners: {}, hover: false, kids: [],
    classList: { add: (...c) => c.forEach((x) => cls.add(x)), remove: (...c) => c.forEach((x) => cls.delete(x)), contains: (c) => cls.has(c) },
    addEventListener(n, fn) { (this.listeners[n] = this.listeners[n] || []).push(fn); },
    fire(n, e = {}) { (this.listeners[n] || []).forEach((fn) => fn(Object.assign({ preventDefault() {} }, e))); },
    setAttribute(k, v) { this.attrs[k] = v; },
    contains(x) { return x === this || this.kids.includes(x); },
    matches(sel) { return sel === ":hover" ? this.hover : sel === ":focus-within" ? this.contains(document.activeElement) : false; },
    focus() { const was = document.activeElement; document.activeElement = this; if (this.parent && !this.parent.contains(was)) this.parent.fire("focusin"); },
    blur() { if (document.activeElement !== this) return; document.activeElement = null; this.parent.fire("focusout", { relatedTarget: null }); },
  };
}
const document = { activeElement: null, listeners: {}, addEventListener(n, fn) { this.listeners[n] = fn; } };
const h = node("help"), mark = node("mark"), link = node("link"), other = node("other");
h.kids = [mark, link]; mark.parent = h; link.parent = h;
h.querySelector = () => mark;
document.querySelectorAll = (s) => (s === ".help" ? [h] : []);
new Function("document", "setTimeout", block)(document, setTimeout);
const open = () => mark.attrs["aria-expanded"];
const moveFocus = (to) => { const was = document.activeElement; document.activeElement = to; if (h.contains(was) && !h.contains(to)) h.fire("focusout", { relatedTarget: to }); if (h.contains(to) && !h.contains(was)) h.fire("focusin"); flush(); };
assert.equal(open(), "false", "closed at first");
// hover
h.hover = true; h.fire("mouseenter"); assert.equal(open(), "true", "open on hover");
h.hover = false; h.fire("mouseleave"); assert.equal(open(), "false", "closed when the pointer leaves");
// keyboard focus opens; Escape closes and the focus stays on the marker
moveFocus(mark); assert.equal(open(), "true", "open on focus");
h.fire("keydown", { key: "Escape" });
assert.equal(open(), "false", "Escape closes"); assert.equal(document.activeElement, mark, "the focus stays on the marker");
assert.ok(h.classList.contains("shut"));
// Enter opens it again, and closes it
mark.fire("keydown", { key: "Enter" }); assert.equal(open(), "true", "Enter opens"); assert.ok(!h.classList.contains("shut"));
mark.fire("keydown", { key: " " }); assert.equal(open(), "false", "Space closes"); assert.equal(document.activeElement, mark);
// Escape from a link inside: closed, the focus back on the marker
mark.fire("keydown", { key: "Enter" }); document.activeElement = link;
h.fire("keydown", { key: "Escape" }); assert.equal(open(), "false"); assert.equal(document.activeElement, mark, "the focus comes back to the marker");
// the focus moving on leaves it ready to open on the next visit
moveFocus(other); assert.ok(!h.classList.contains("shut") && !h.classList.contains("open")); assert.equal(open(), "false");
moveFocus(mark); assert.equal(open(), "true", "open on the next visit");
moveFocus(other);
// a tap or click pins it open; a click elsewhere closes it
mark.fire("click"); assert.equal(open(), "true", "a click opens"); assert.ok(h.classList.contains("open"));
document.listeners.click({ target: link }); assert.equal(open(), "true", "a click inside keeps it");
document.listeners.click({ target: other }); assert.equal(open(), "false", "a click elsewhere closes");
// a second click closes
mark.fire("click"); assert.equal(open(), "true"); mark.fire("click"); flush(); assert.equal(open(), "false", "a second click closes");
moveFocus(other);
// a second click or tap closes it also with the pointer still over it (a
// touch screen keeps "hovering" after a tap), until the pointer comes back
h.hover = true; h.fire("mouseenter"); assert.equal(open(), "true");
mark.fire("click"); assert.equal(open(), "true", "pinned open");
mark.fire("click"); flush();
assert.equal(open(), "false", "a second click closes it under the pointer"); assert.ok(h.classList.contains("shut"));
mark.fire("click"); assert.equal(open(), "true", "a third tap opens it again");
mark.fire("click"); flush(); assert.equal(open(), "false");
h.hover = false; h.fire("mouseleave"); h.hover = true; h.fire("mouseenter");
assert.equal(open(), "true", "the pointer coming back opens it");
h.hover = false; h.fire("mouseleave"); assert.equal(open(), "false");
// a click elsewhere closes it even if the focus stays on the marker
document.activeElement = mark; h.fire("focusin"); assert.equal(open(), "true");
document.listeners.click({ target: other });
assert.equal(open(), "false", "a click elsewhere closes it while the marker has the focus");
moveFocus(other); assert.ok(!h.classList.contains("shut"), "ready for the next visit");
moveFocus(mark); assert.equal(open(), "true"); moveFocus(other);
// a click elsewhere while a link of the text has the focus (a click that
// does not move the focus, as on some touch screens): closed, and the
// focus is on the marker, not left on a link that no longer shows
mark.fire("click"); assert.equal(open(), "true"); document.activeElement = link;
document.listeners.click({ target: other });
assert.equal(open(), "false", "a click elsewhere closes it while a link has the focus");
assert.equal(document.activeElement, mark, "the focus comes back to the marker from a link that closed");
assert.ok(h.classList.contains("shut") && !h.classList.contains("open"));
moveFocus(other); assert.ok(!h.classList.contains("shut"), "ready for the next visit");
moveFocus(mark); assert.equal(open(), "true"); moveFocus(other);
// and when only the pointer is over it, a click elsewhere changes nothing
h.hover = true; h.fire("mouseenter"); document.listeners.click({ target: other }); assert.equal(open(), "true");
h.hover = false; h.fire("mouseleave");
console.log("help script: ok");
