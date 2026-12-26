package xmp

import (
	"bytes"
	"encoding/xml"
	"errors"
	"fmt"
	"io"
	"strings"
)

// A sidecar is edited as a tree that keeps it as it was written: prefixes,
// attributes in their order, comments, processing instructions (the
// xpacket wrapper) and whitespace. Only what Archivis changes is changed.

// xitem is a piece of an XMP document: *xel, or xtext, xcomment, xproc.
type xitem interface{}

type (
	xtext    string
	xcomment string
	xproc    struct{ target, inst string }
)

// xel is an element: its prefixed name and attributes as written, with
// the namespaces they stand for.
type xel struct {
	prefix, local, space string
	attrs                []xattr
	kids                 []xitem
	parent               *xel
	changed              bool // (the document) changed since it was read
}

// touch marks e's document changed.
func (e *xel) touch() {
	n := e
	for n.parent != nil {
		n = n.parent
	}
	n.changed = true
}

type xattr struct {
	prefix, local, space, value string
}

const (
	nsXmlns    = "xmlns"
	nsArchivis = "https://github.com/auteursoft/archivis/ns/1.0/"
	nsStDim    = "http://ns.adobe.com/xap/1.0/sType/Dimensions#"
)

// parseDoc parses an XMP document (a sidecar). It must be UTF-8, and one
// XML document: a single element, with nothing but space, comments and
// processing instructions around it (the decoder itself lets a second
// element and stray text pass, and they would be written back as they
// were). As for a packet that is read, one of more elements than maxNodes
// or nested deeper than maxDepth is refused: the walks over the tree would
// take memory and time without end.
func parseDoc(b []byte) (*xel, error) {
	d := xml.NewDecoder(bytes.NewReader(b))
	doc := &xel{} // holds the top-level items
	cur := doc
	nodes, depth, roots := 0, 0, 0
	for {
		t, err := d.RawToken()
		if err == io.EOF {
			break
		}
		if err != nil {
			return nil, err
		}
		switch t := t.(type) {
		case xml.StartElement:
			if cur == doc {
				if roots++; roots > 1 {
					return nil, fmt.Errorf("it has a second element, <%s>, after its first: it is not one XML document", qname(t.Name.Space, t.Name.Local))
				}
			}
			if nodes++; nodes > maxNodes {
				return nil, fmt.Errorf("it has more than %d elements", maxNodes)
			}
			if depth++; depth > maxDepth {
				return nil, fmt.Errorf("its elements are nested more than %d deep", maxDepth)
			}
			e := &xel{prefix: t.Name.Space, local: t.Name.Local, parent: cur}
			for _, a := range t.Attr {
				e.attrs = append(e.attrs, xattr{prefix: a.Name.Space, local: a.Name.Local, value: a.Value})
			}
			cur.kids = append(cur.kids, e)
			cur = e
			// resolve once its own declarations are known
			e.space = e.lookup(e.prefix)
			for i := range e.attrs {
				a := &e.attrs[i]
				switch {
				case a.prefix == nsXmlns || (a.prefix == "" && a.local == nsXmlns):
					a.space = nsXmlns
				case a.prefix == "xml":
					a.space = nsXML
				case a.prefix != "":
					a.space = e.lookup(a.prefix)
				}
			}
		case xml.EndElement:
			if cur == doc || t.Name.Space != cur.prefix || t.Name.Local != cur.local {
				return nil, fmt.Errorf("unexpected </%s>", qname(t.Name.Space, t.Name.Local))
			}
			cur = cur.parent
			depth--
		case xml.CharData:
			// a byte order mark may open the file
			if cur == doc && strings.Trim(string(t), " \t\r\n\ufeff") != "" {
				return nil, errors.New("it has text outside its element: it is not one XML document")
			}
			cur.kids = append(cur.kids, xtext(t))
		case xml.Comment:
			cur.kids = append(cur.kids, xcomment(t))
		case xml.ProcInst:
			if t.Target == "xml" {
				if enc := procAttr(string(t.Inst), "encoding"); enc != "" && !strings.EqualFold(enc, "utf-8") {
					return nil, fmt.Errorf("encoded in %s, not UTF-8", enc)
				}
			}
			cur.kids = append(cur.kids, xproc{t.Target, string(t.Inst)})
		case xml.Directive:
			return nil, errors.New("has a DOCTYPE or other directive")
		}
	}
	if cur != doc {
		return nil, fmt.Errorf("<%s> not closed", qname(cur.prefix, cur.local))
	}
	return doc, nil
}

func procAttr(inst, name string) string {
	i := strings.Index(inst, name+"=")
	if i < 0 || i+len(name)+2 > len(inst) {
		return ""
	}
	rest := inst[i+len(name)+1:]
	q := rest[0]
	if j := strings.IndexByte(rest[1:], q); j >= 0 {
		return rest[1 : 1+j]
	}
	return ""
}

func qname(prefix, local string) string {
	if prefix == "" {
		return local
	}
	return prefix + ":" + local
}

// lookup is the namespace a prefix stands for here ("" for none).
func (e *xel) lookup(prefix string) string {
	if prefix == "xml" {
		return nsXML
	}
	for n := e; n != nil; n = n.parent {
		for _, a := range n.attrs {
			if (prefix == "" && a.prefix == "" && a.local == nsXmlns) || (prefix != "" && a.prefix == nsXmlns && a.local == prefix) {
				return a.value
			}
		}
	}
	return ""
}

// prefixFor is a prefix that stands for space here, declaring preferred
// (or preferred1, preferred2… if that stands for something else) on e if
// none does.
func (e *xel) prefixFor(space, preferred string) string {
	seen := map[string]bool{}
	for n := e; n != nil; n = n.parent {
		for _, a := range n.attrs {
			if a.prefix == nsXmlns && !seen[a.local] {
				seen[a.local] = true
				if a.value == space && e.lookup(a.local) == space {
					return a.local
				}
			}
		}
	}
	p := preferred
	for i := 1; e.lookup(p) != ""; i++ {
		p = fmt.Sprintf("%s%d", preferred, i)
	}
	e.attrs = append(e.attrs, xattr{prefix: nsXmlns, local: p, space: nsXmlns, value: space})
	e.touch()
	return p
}

func (e *xel) is(space, local string) bool { return e.space == space && e.local == local }

func (e *xel) attr(space, local string) (string, bool) {
	for _, a := range e.attrs {
		if a.space == space && a.local == local {
			return a.value, true
		}
	}
	return "", false
}

// elems are e's child elements.
func (e *xel) elems() []*xel {
	var out []*xel
	for _, k := range e.kids {
		if c, ok := k.(*xel); ok {
			out = append(out, c)
		}
	}
	return out
}

func (e *xel) child(space, local string) *xel {
	for _, c := range e.elems() {
		if c.is(space, local) {
			return c
		}
	}
	return nil
}

// text is e's text (its character data, children aside).
func (e *xel) text() string {
	var b strings.Builder
	for _, k := range e.kids {
		if t, ok := k.(xtext); ok {
			b.WriteString(string(t))
		}
	}
	return strings.TrimSpace(b.String())
}

func (e *xel) find(fn func(*xel) bool) *xel {
	for _, c := range e.elems() {
		if fn(c) {
			return c
		}
		if f := c.find(fn); f != nil {
			return f
		}
	}
	return nil
}

// depth is how many elements e is inside.
func (e *xel) depth() int {
	d := 0
	for n := e.parent; n != nil && n.parent != nil; n = n.parent {
		d++
	}
	return d
}

// add appends c to e's children on a line of its own, indented one space
// a level as Adobe's tools write.
func (e *xel) add(c *xel) {
	e.touch()
	c.parent = e
	ind := "\n" + strings.Repeat(" ", e.depth()+1)
	// the whitespace before e's end tag stays last
	var tail xitem
	if n := len(e.kids); n > 0 {
		if t, ok := e.kids[n-1].(xtext); ok && strings.TrimSpace(string(t)) == "" {
			tail = t
			e.kids = e.kids[:n-1]
		}
	}
	if tail == nil {
		tail = xtext("\n" + strings.Repeat(" ", e.depth()))
	}
	e.kids = append(e.kids, xtext(ind), c, tail)
	c.indentKids()
}

// insertBefore puts c on its own line before e's child before (last if
// before is nil).
func (e *xel) insertBefore(c *xel, before *xel) {
	if before == nil {
		e.add(c)
		return
	}
	for i, k := range e.kids {
		if k == xitem(before) {
			e.touch()
			c.parent = e
			ind := xtext("\n" + strings.Repeat(" ", e.depth()+1))
			e.kids = append(e.kids[:i], append([]xitem{c, ind}, e.kids[i:]...)...)
			c.indentKids()
			return
		}
	}
	e.add(c)
}

// indentKids lays out a new element's children (each on its own line),
// and resolves the namespaces of it and them now they are in place.
func (c *xel) indentKids() {
	if c.space == "" {
		c.space = c.lookup(c.prefix)
	}
	els := c.elems()
	if len(els) == 0 {
		return
	}
	var kids []xitem
	for _, k := range c.kids {
		if t, ok := k.(xtext); ok && strings.TrimSpace(string(t)) == "" {
			continue
		}
		if el, ok := k.(*xel); ok {
			kids = append(kids, xtext("\n"+strings.Repeat(" ", c.depth()+1)))
			el.parent = c
			kids = append(kids, el)
			el.indentKids()
			continue
		}
		kids = append(kids, k)
	}
	c.kids = append(kids, xtext("\n"+strings.Repeat(" ", c.depth())))
}

// remove takes c out of e, with the whitespace before it.
func (e *xel) remove(c *xel) {
	for i, k := range e.kids {
		if k != xitem(c) {
			continue
		}
		from := i
		if i > 0 {
			if t, ok := e.kids[i-1].(xtext); ok && strings.TrimSpace(string(t)) == "" {
				from = i - 1
			}
		}
		e.kids = append(e.kids[:from], e.kids[i+1:]...)
		e.touch()
		return
	}
}

// newEl makes an element named by prefix (already declared where it goes).
func newEl(prefix, local string, attrs []xattr, kids ...xitem) *xel {
	e := &xel{prefix: prefix, local: local, attrs: attrs, kids: kids}
	for _, k := range kids {
		if c, ok := k.(*xel); ok {
			c.parent = e
		}
	}
	return e
}

// serialize writes the document back.
func (e *xel) serialize() []byte {
	var b bytes.Buffer
	for _, k := range e.kids {
		writeItem(&b, k)
	}
	return b.Bytes()
}

func writeItem(b *bytes.Buffer, k xitem) {
	switch k := k.(type) {
	case xtext:
		b.WriteString(escape(string(k), false))
	case xcomment:
		b.WriteString("<!--" + string(k) + "-->")
	case xproc:
		b.WriteString("<?" + k.target)
		if k.inst != "" {
			b.WriteString(" " + k.inst)
		}
		b.WriteString("?>")
	case *xel:
		b.WriteString("<" + qname(k.prefix, k.local))
		for _, a := range k.attrs {
			b.WriteString(" " + qname(a.prefix, a.local) + `="` + escape(a.value, true) + `"`)
		}
		if len(k.kids) == 0 {
			b.WriteString("/>")
			return
		}
		b.WriteString(">")
		for _, c := range k.kids {
			writeItem(b, c)
		}
		b.WriteString("</" + qname(k.prefix, k.local) + ">")
	}
}

// escape escapes text for XML, and in attributes the characters that
// would otherwise be read back as spaces.
func escape(s string, attr bool) string {
	var b strings.Builder
	for _, r := range s {
		switch {
		case r == '&':
			b.WriteString("&amp;")
		case r == '<':
			b.WriteString("&lt;")
		case r == '>':
			b.WriteString("&gt;")
		case attr && r == '"':
			b.WriteString("&quot;")
		case attr && r == '\n':
			b.WriteString("&#xA;")
		case attr && r == '\r':
			b.WriteString("&#xD;")
		case attr && r == '\t':
			b.WriteString("&#x9;")
		case !attr && r == '\r':
			b.WriteString("&#xD;")
		default:
			b.WriteRune(r)
		}
	}
	return b.String()
}

// xmlSafe drops what XML 1.0 can't hold (control characters, unpaired
// surrogates), for text Archivis writes.
func xmlSafe(s string) string {
	return strings.Map(func(r rune) rune {
		switch {
		case r == '\t' || r == '\n' || r == '\r':
			return ' '
		case r < 0x20, r == 0xFFFE, r == 0xFFFF:
			return -1
		case r >= 0xD800 && r <= 0xDFFF:
			return -1
		}
		return r
	}, s)
}
