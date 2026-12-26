package xmp

import (
	"errors"
	"math"
	"slices"
	"strconv"
	"strings"
)

// Archivis writes the people named in it into sidecars (nothing else, and
// never into a photo itself): as Metadata Working Group face regions, which
// Lightroom, digiKam and others read, and as keywords, which nearly every
// tool shows. Its own are marked (an Extensions field in each region, and
// an archivis:Keywords list of the keywords it added), so that it replaces
// only what it wrote and leaves the rest of the sidecar as it was. A marked
// region whose name is not one Archivis wrote (corrected in another tool
// since) is the file's own: it loses the mark and is kept.

// Names is what Archivis writes into a photo's sidecar.
type Names struct {
	Faces []Face
	// Stored and Shown are the photo's dimensions as stored and as shown
	// (its Exif orientation applied): equal when the orientation is not
	// known. Areas are written on the photo as stored, as the MWG
	// guidelines say, or as shown where the sidecar's regions already are.
	Stored, Shown [2]int
	// Wrote are the names Archivis recorded writing into this photo's
	// sidecar before. A marked region is Archivis's to replace or take out
	// only under one of these names, or one written now.
	Wrote []string
	// Shared: the sidecar is one other photos wrote their names into too.
	// Marked regions under other names than Wrote's, and the keywords
	// added with them, are another photo's: left as they are, mark and
	// all. (Set to take one photo's names out of such a sidecar: nothing
	// is written into one.)
	Shared bool
}

// Face is a named face, with its area on the photo as stored and as shown.
type Face struct {
	Name          string
	Stored, Shown Box
}

// Box is an area normalised 0..1, from the top left.
type Box struct{ X, Y, W, H float64 }

// Wrote says what Merge wrote.
type Wrote struct {
	Faces []string // names written as face regions
	// Kept: names not written because the sidecar names that person, or
	// that face (as someone else), already: the file's name stands
	Kept     []string
	Keywords []string // names Archivis has in the keywords, as it added them
}

// NewSidecar is the sidecar Merge starts from when a photo has none.
const NewSidecar = "<?xpacket begin=\"\ufeff\" id=\"W5M0MpCehiHzreSzNTczkc9d\"?>\n" +
	"<x:xmpmeta xmlns:x=\"adobe:ns:meta/\" x:xmptk=\"Archivis\">\n" +
	" <rdf:RDF xmlns:rdf=\"http://www.w3.org/1999/02/22-rdf-syntax-ns#\">\n" +
	"  <rdf:Description rdf:about=\"\"/>\n" +
	" </rdf:RDF>\n" +
	"</x:xmpmeta>\n" +
	"<?xpacket end=\"w\"?>\n"

// parseSidecar parses a sidecar Merge can write into: XML it can keep as it
// is, with an rdf:RDF in it.
func parseSidecar(sidecar []byte) (doc, rdf *xel, err error) {
	if doc, err = parseDoc(sidecar); err != nil {
		return nil, nil, err
	}
	if rdf = doc.find(func(e *xel) bool { return e.is(nsRDF, "RDF") }); rdf == nil {
		return nil, nil, errors.New("no rdf:RDF in it")
	}
	return doc, rdf, nil
}

// Check says why a sidecar can't be read as XMP, as Merge reads it (nil:
// it can). An empty one can't: it is no sidecar, though Merge starts a new
// one from nothing.
func Check(sidecar []byte) error {
	if len(strings.TrimSpace(string(sidecar))) == 0 {
		return errors.New("it is empty")
	}
	_, _, err := parseSidecar(sidecar)
	return err
}

// Merge writes n into a sidecar (nil or empty: a new one) and returns it.
func Merge(sidecar []byte, n Names) ([]byte, Wrote, error) {
	var w Wrote
	if len(strings.TrimSpace(string(sidecar))) == 0 {
		sidecar = []byte(NewSidecar)
	}
	doc, rdf, err := parseSidecar(sidecar)
	if err != nil {
		return nil, w, err
	}
	var descs []*xel
	for _, c := range rdf.elems() {
		if c.is(nsRDF, "Description") {
			descs = append(descs, c)
		}
	}
	if len(descs) == 0 {
		d := newEl(rdf.prefix, "Description", []xattr{{prefix: rdf.prefix, local: "about", space: nsRDF}})
		rdf.add(d)
		descs = []*xel{d}
	}
	// Archivis wrote here before (its namespace is declared): what it
	// declared and no longer uses goes
	before := doc.find(func(e *xel) bool {
		for _, a := range e.attrs {
			if a.space == nsXmlns && a.value == nsArchivis {
				return true
			}
		}
		return false
	}) != nil
	written, others := mergeRegions(descs, n, &w)
	// in a sidecar other photos wrote into too, only this photo's keywords
	// go: those under its names, and no other photo's region's
	var mayTake func(string) bool
	if n.Shared {
		mayTake = func(v string) bool { return containsFold(n.Wrote, v) && !containsFold(others, v) }
	}
	mergeKeywords(descs, written, mayTake, &w)
	if before {
		dropUnused(doc, nsArchivis, nsMWGRS, nsArea, nsStDim)
	}
	if !doc.changed {
		return sidecar, w, nil // as it was, byte for byte
	}
	return doc.serialize(), w, nil
}

// dropUnused takes out declarations of these namespaces that nothing in
// the document uses (left when Archivis's names are taken out).
func dropUnused(doc *xel, spaces ...string) {
	used := map[[2]string]bool{}
	var mark func(*xel)
	mark = func(e *xel) {
		used[[2]string{e.prefix, e.space}] = true
		for _, a := range e.attrs {
			if a.space != nsXmlns {
				used[[2]string{a.prefix, a.space}] = true
			}
		}
		for _, c := range e.elems() {
			mark(c)
		}
	}
	mark(doc)
	var drop func(*xel)
	drop = func(e *xel) {
		kept := e.attrs[:0]
		for _, a := range e.attrs {
			if a.prefix == nsXmlns && containsFold(spaces, a.value) && !used[[2]string{a.local, a.value}] {
				e.touch()
				continue
			}
			kept = append(kept, a)
		}
		e.attrs = kept
		for _, c := range e.elems() {
			drop(c)
		}
	}
	drop(doc)
}

// region is a face region found in a sidecar.
type region struct {
	el   *xel
	name string
	typ  string
	area *Box // top left; nil: none usable
	ours bool
}

// structOf is the element holding a struct's fields: the element itself
// (rdf:parseType="Resource", or fields as children) or its rdf:Description.
func structOf(e *xel) *xel {
	if d := e.child(nsRDF, "Description"); d != nil {
		return d
	}
	return e
}

// field is a struct's simple field, as an attribute or a child element.
func field(s *xel, space, local string) string {
	if v, ok := s.attr(space, local); ok {
		return strings.TrimSpace(v)
	}
	if c := s.child(space, local); c != nil {
		return c.text()
	}
	return ""
}

// marked reports whether e is, or carries, Archivis's mark on a region it
// wrote: the Written field, as an element (as Archivis writes it) or as an
// attribute (as another tool may write it back). The reader takes both
// (readRegionItem).
func marked(e *xel) bool {
	if e.is(nsArchivis, "Written") && e.text() == "True" {
		return true
	}
	v, _ := e.attr(nsArchivis, "Written")
	return v == "True"
}

// unmark takes Archivis's mark off a region (it is the file's own now), and
// the Extensions field that held nothing else.
func unmark(e *xel) {
	kept := e.attrs[:0]
	for _, a := range e.attrs {
		if a.space == nsArchivis && a.local == "Written" && a.value == "True" {
			e.touch()
			continue
		}
		kept = append(kept, a)
	}
	e.attrs = kept
	for _, c := range e.elems() {
		if marked(c) && c.is(nsArchivis, "Written") {
			e.remove(c)
			continue
		}
		unmark(c)
		if c.is(nsMWGRS, "Extensions") && hollow(c) {
			e.remove(c)
		}
	}
}

// hollow reports whether a struct says nothing: no field, as an attribute
// or an element (an empty rdf:Description aside).
func hollow(e *xel) bool {
	for _, a := range e.attrs {
		if a.space != nsXmlns && a.space != nsRDF {
			return false
		}
	}
	return onlyKids(e, func(c *xel) bool { return c.is(nsRDF, "Description") && hollow(c) })
}

// setField sets a struct's simple field where it is, as an attribute or as
// a child element, and leaves whatever else the struct and the field hold.
// One not there is added as the struct's fields are written: asKid, as an
// element.
func setField(s *xel, prefix, space, local, value string, asKid bool) {
	for i := range s.attrs {
		if a := &s.attrs[i]; a.space == space && a.local == local {
			if strings.TrimSpace(a.value) != value {
				a.value = value
				s.touch()
			}
			return
		}
	}
	c := s.child(space, local)
	switch {
	case c == nil && asKid:
		s.add(newEl(prefix, local, nil, xtext(value)))
	case c == nil:
		s.attrs = append(s.attrs, xattr{prefix: prefix, local: local, space: space, value: value})
		s.touch()
	case c.text() != value:
		// the value in place of its text, a comment beside it kept
		var kids []xitem
		set := false
		for _, k := range c.kids {
			if _, t := k.(xtext); !t {
				kids = append(kids, k)
			} else if !set {
				kids, set = append(kids, xtext(value)), true
			}
		}
		if !set {
			kids = append(kids, xtext(value))
		}
		c.kids = kids
		c.touch()
	}
}

// spent reports whether a Regions holds nothing but what Archivis writes
// around its regions, however another tool laid it out since: a list with
// nothing in it, and the dimensions alone. Anything else (a comment, another
// attribute, element or text) is the file's own, and the Regions stays for
// it.
func spent(regions *xel) bool {
	none := func(*xel) bool { return false }
	return onlyAttrs(regions, nsRDF, "parseType") && onlyKids(regions, func(c *xel) bool {
		switch {
		case c.is(nsRDF, "Description"):
			return spent(c)
		case c.is(nsMWGRS, "AppliedToDimensions"):
			return justDims(c)
		case c.is(nsMWGRS, "RegionList"):
			return onlyAttrs(c, "", "") && onlyKids(c, func(l *xel) bool {
				return (l.is(nsRDF, "Bag") || l.is(nsRDF, "Seq")) && onlyAttrs(l, "", "") && onlyKids(l, none)
			})
		}
		return false
	})
}

// justDims reports whether a dimensions struct holds its width, height and
// unit, as attributes or as elements, and nothing else.
func justDims(e *xel) bool {
	dim := func(space, local string) bool {
		return space == nsStDim && (local == "w" || local == "h" || local == "unit")
	}
	for _, a := range e.attrs {
		if a.space != nsXmlns && !(a.space == nsRDF && a.local == "parseType") && !dim(a.space, a.local) {
			return false
		}
	}
	return onlyKids(e, func(c *xel) bool {
		if c.is(nsRDF, "Description") {
			return justDims(c)
		}
		if !dim(c.space, c.local) || !onlyAttrs(c, "", "") {
			return false
		}
		for _, k := range c.kids { // its value, and no more
			if _, t := k.(xtext); !t && !blankItem(k) {
				return false
			}
		}
		return true
	})
}

func readRegion(li *xel) region {
	s := structOf(li)
	r := region{el: li, name: field(s, nsMWGRS, "Name"), typ: field(s, nsMWGRS, "Type")}
	r.ours = marked(li) || li.find(marked) != nil
	if a := s.child(nsMWGRS, "Area"); a != nil {
		as := structOf(a)
		num := func(k string) float64 { v, _ := strconv.ParseFloat(field(as, nsArea, k), 64); return v }
		x, y, wd, ht := num("x"), num("y"), num("w"), num("h")
		if unit := field(as, nsArea, "unit"); (unit == "" || unit == "normalized") && wd > 0 && ht > 0 {
			r.area = &Box{x - wd/2, y - ht/2, wd, ht}
		}
	}
	return r
}

func dims(e *xel) (int, int) {
	s := structOf(e)
	wd, _ := strconv.Atoi(field(s, nsStDim, "w"))
	ht, _ := strconv.Atoi(field(s, nsStDim, "h"))
	return wd, ht
}

func iou(a, b Box) float64 {
	x1, y1 := math.Max(a.X, b.X), math.Max(a.Y, b.Y)
	x2, y2 := math.Min(a.X+a.W, b.X+b.W), math.Min(a.Y+a.H, b.Y+b.H)
	if x2 <= x1 || y2 <= y1 {
		return 0
	}
	in := (x2 - x1) * (y2 - y1)
	return in / (a.W*a.H + b.W*b.H - in)
}

func num(v float64) string {
	return strconv.FormatFloat(math.Round(v*1e6)/1e6, 'f', -1, 64)
}

// declare is a prefix for space usable at where, declared on at (a
// Description) if it can be.
func declare(at, where *xel, space, preferred string) string {
	p := at.prefixFor(space, preferred)
	if where.lookup(p) != space {
		p = where.prefixFor(space, preferred)
	}
	return p
}

func landscape(d [2]int) int {
	switch {
	case d[0] > d[1]:
		return 1
	case d[0] < d[1]:
		return -1
	}
	return 0
}

// mergeRegions replaces Archivis's face regions and returns the names it
// wrote, and those of the marked regions it left as another photo's
// (Names.Shared).
func mergeRegions(descs []*xel, n Names, w *Wrote) (written, others []string) {
	var regions, desc *xel
	for _, d := range descs {
		if r := d.child(nsMWGRS, "Regions"); r != nil {
			regions, desc = r, d
			break
		}
	}
	var theirs []region
	var bag, info *xel
	mine := map[string]bool{} // the names written now
	for _, f := range n.Faces {
		mine[strings.TrimSpace(xmlSafe(f.Name))] = true
	}
	if regions != nil {
		info = structOf(regions)
		if list := info.child(nsMWGRS, "RegionList"); list != nil {
			bag = list.child(nsRDF, "Bag")
			if bag == nil {
				bag = list.child(nsRDF, "Seq")
			}
		}
		if bag != nil {
			for _, li := range bag.elems() {
				if !li.is(nsRDF, "li") {
					continue
				}
				r := readRegion(li)
				if r.ours && (mine[r.name] || slices.Contains(n.Wrote, r.name)) {
					bag.remove(li)
					continue
				}
				if r.ours && n.Shared {
					others = append(others, r.name)
					continue
				}
				if r.ours {
					// its name is not one Archivis wrote: someone corrected
					// it since, and it is the file's own now
					unmark(li)
					r.ours = false
				}
				theirs = append(theirs, r)
			}
		}
	}
	// the frame: as stored, unless the sidecar's regions were measured on
	// the photo as shown (their dimensions have its shape, not the stored)
	shown := false
	var applied *xel
	if info != nil {
		applied = info.child(nsMWGRS, "AppliedToDimensions")
	}
	if applied != nil && len(theirs) > 0 {
		aw, ah := dims(applied)
		if l := landscape([2]int{aw, ah}); l != 0 && l == landscape(n.Shown) && l != landscape(n.Stored) {
			shown = true
		}
	}
	var faces []Face
	var names []string
	for _, f := range n.Faces {
		name := strings.TrimSpace(xmlSafe(f.Name))
		if name == "" {
			continue
		}
		box := f.Stored
		if shown {
			box = f.Shown
		}
		f.Name, f.Stored = name, box
		kept := false
		for _, t := range theirs {
			if t.typ != "" && t.typ != "Face" {
				continue
			}
			if strings.EqualFold(t.name, name) || (t.name != "" && t.area != nil && iou(*t.area, box) > 0.3) {
				kept = true
				break
			}
		}
		if kept {
			w.Kept = append(w.Kept, name)
			continue
		}
		faces = append(faces, f)
		names = append(names, name)
	}
	w.Faces = names
	if len(faces) == 0 {
		// what else the regions hold is the file's: they go only when
		// nothing but what Archivis writes around its own is left
		if regions != nil && spent(regions) {
			regions.parent.remove(regions)
		}
		return names, others
	}
	if regions == nil {
		desc = descs[0]
		p := declare(desc, desc, nsMWGRS, "mwg-rs")
		rdf := declare(desc, desc, nsRDF, "rdf")
		regions = newEl(p, "Regions", []xattr{{prefix: rdf, local: "parseType", space: nsRDF, value: "Resource"}},
			newEl(p, "RegionList", nil, newEl(rdf, "Bag", nil)))
		desc.add(regions)
		info = regions
		bag = regions.child(nsMWGRS, "RegionList").child(nsRDF, "Bag")
	} else if bag == nil {
		p := declare(desc, info, nsMWGRS, "mwg-rs")
		rdf := declare(desc, info, nsRDF, "rdf")
		info.add(newEl(p, "RegionList", nil, newEl(rdf, "Bag", nil)))
		bag = info.child(nsMWGRS, "RegionList").child(nsRDF, "Bag")
	}
	p := declare(desc, bag, nsMWGRS, "mwg-rs")
	rdf := declare(desc, bag, nsRDF, "rdf")
	area := declare(desc, bag, nsArea, "stArea")
	own := declare(desc, bag, nsArchivis, "archivis")
	// the dimensions areas are measured on: Archivis's, unless the
	// sidecar's own regions name theirs
	if len(theirs) == 0 && n.Stored[0] > 0 && n.Stored[1] > 0 {
		dim := declare(desc, info, nsStDim, "stDim")
		attrs := []xattr{{prefix: dim, local: "w", space: nsStDim, value: strconv.Itoa(n.Stored[0])},
			{prefix: dim, local: "h", space: nsStDim, value: strconv.Itoa(n.Stored[1])},
			{prefix: dim, local: "unit", space: nsStDim, value: "pixel"}}
		if applied != nil {
			// only its dimensions change, where they are written: what
			// else it holds is the file's
			st := structOf(applied)
			dim = declare(desc, st, nsStDim, dim)
			_, kids := st.attr(nsRDF, "parseType") // fields are elements
			for _, c := range st.elems() {
				kids = kids || c.space == nsStDim
			}
			for _, a := range attrs {
				setField(st, dim, nsStDim, a.local, a.value, kids)
			}
		} else {
			// before the list, as Lightroom writes it
			info.insertBefore(newEl(declare(desc, info, nsMWGRS, "mwg-rs"), "AppliedToDimensions", attrs), info.child(nsMWGRS, "RegionList"))
		}
	}
	for _, f := range faces {
		b := f.Stored
		li := newEl(rdf, "li", []xattr{{prefix: rdf, local: "parseType", space: nsRDF, value: "Resource"}},
			newEl(p, "Type", nil, xtext("Face")),
			newEl(p, "Name", nil, xtext(f.Name)),
			newEl(p, "Area", []xattr{
				{prefix: area, local: "x", space: nsArea, value: num(b.X + b.W/2)},
				{prefix: area, local: "y", space: nsArea, value: num(b.Y + b.H/2)},
				{prefix: area, local: "w", space: nsArea, value: num(b.W)},
				{prefix: area, local: "h", space: nsArea, value: num(b.H)},
				{prefix: area, local: "unit", space: nsArea, value: "normalized"}}),
			newEl(p, "Extensions", []xattr{{prefix: rdf, local: "parseType", space: nsRDF, value: "Resource"}},
				newEl(own, "Written", nil, xtext("True"))))
		bag.add(li)
	}
	return names, others
}

func containsFold(vs []string, v string) bool {
	for _, x := range vs {
		if strings.EqualFold(x, v) {
			return true
		}
	}
	return false
}

// countFold is how many of vs are v, in any case.
func countFold(vs []string, v string) int {
	n := 0
	for _, x := range vs {
		if strings.EqualFold(x, v) {
			n++
		}
	}
	return n
}

// listOf is a property's rdf:Bag or rdf:Seq.
func listOf(e *xel) *xel {
	if e == nil {
		return nil
	}
	if b := e.child(nsRDF, "Bag"); b != nil {
		return b
	}
	return e.child(nsRDF, "Seq")
}

func listValues(l *xel) []string {
	var out []string
	if l == nil {
		return nil
	}
	for _, li := range l.elems() {
		if li.is(nsRDF, "li") {
			out = append(out, li.text())
		}
	}
	return out
}

// mergeKeywords puts the names written into the keywords (dc:subject), and
// takes out those Archivis added before and no longer writes: all of them,
// or, given mayTake, only those it allows (the others stay as they are,
// Archivis's still).
func mergeKeywords(descs []*xel, wanted []string, mayTake func(string) bool, w *Wrote) {
	var subject, added *xel
	for _, d := range descs {
		if subject == nil {
			subject = d.child(nsDC, "subject")
		}
		if added == nil {
			added = d.child(nsArchivis, "Keywords")
		}
	}
	before := listValues(listOf(added))
	bag := listOf(subject)
	// a keywords property written as plain text, not a list, is left alone
	plain := subject != nil && bag == nil && subject.text() != ""
	var present, stay []string
	if bag != nil {
		// of a keyword Archivis added, as many go as it added (one): the
		// same keyword there once more was put there by another tool since
		var took []string
		for _, li := range bag.elems() {
			if !li.is(nsRDF, "li") {
				continue
			}
			v := li.text()
			old := containsFold(before, v) && !containsFold(wanted, v) // Archivis's, no longer written
			if old && (mayTake == nil || mayTake(v)) {
				if countFold(took, v) < countFold(before, v) {
					took = append(took, v)
					bag.remove(li)
					continue
				}
				present = append(present, v) // the file's own
				continue
			}
			if present = append(present, v); old {
				stay = append(stay, v)
			}
		}
	}
	var mine []string
	for _, name := range wanted {
		if containsFold(mine, name) {
			continue
		}
		if containsFold(present, name) {
			if containsFold(before, name) {
				mine = append(mine, name) // added before, still wanted
			}
			continue // the file's own keyword
		}
		if plain {
			continue
		}
		if bag == nil {
			d := descs[0]
			if subject == nil {
				subject = newEl(declare(d, d, nsDC, "dc"), "subject", nil)
				d.add(subject)
			}
			bag = newEl(declare(d, subject, nsRDF, "rdf"), "Bag", nil)
			subject.add(bag)
		}
		d := descs[0]
		bag.add(newEl(declare(d, bag, nsRDF, "rdf"), "li", nil, xtext(name)))
		present = append(present, name)
		mine = append(mine, name)
	}
	// what else the keywords hold (a comment, another tool's attribute or
	// element) is the file's: they go only when nothing at all is left
	none := func(*xel) bool { return false }
	if bag != nil && onlyAttrs(bag, "", "") && onlyKids(bag, none) &&
		onlyAttrs(subject, "", "") && onlyKids(subject, func(c *xel) bool { return c == bag }) {
		subject.parent.remove(subject)
	}
	for _, name := range stay {
		if !containsFold(mine, name) {
			mine = append(mine, name)
		}
	}
	w.Keywords = mine
	if len(mine) == 0 {
		if added != nil {
			added.parent.remove(added)
		}
		return
	}
	d := descs[0]
	if added == nil {
		added = newEl(declare(d, d, nsArchivis, "archivis"), "Keywords", nil)
		d.add(added)
	}
	list := listOf(added)
	if list == nil {
		list = newEl(declare(d, added, nsRDF, "rdf"), "Bag", nil)
		added.add(list)
	}
	for _, li := range list.elems() {
		list.remove(li)
	}
	for _, name := range mine {
		list.add(newEl(declare(d, list, nsRDF, "rdf"), "li", nil, xtext(name)))
	}
}

// Ours reads what of Archivis's is in a sidecar: the names of the face
// regions that carry its mark, and the keywords it added that are still
// among the keywords.
func Ours(sidecar []byte) (faces, keywords []string, err error) {
	doc, rdf, err := parseSidecar(sidecar)
	if err != nil {
		return nil, nil, err
	}
	doc.find(func(e *xel) bool {
		if e.is(nsMWGRS, "RegionList") {
			if l := listOf(e); l != nil {
				for _, li := range l.elems() {
					if r := readRegion(li); li.is(nsRDF, "li") && r.ours {
						faces = append(faces, r.name)
					}
				}
			}
		}
		return false
	})
	// the keywords, found as mergeKeywords finds them
	var subject, added *xel
	for _, d := range rdf.elems() {
		if !d.is(nsRDF, "Description") {
			continue
		}
		if subject == nil {
			subject = d.child(nsDC, "subject")
		}
		if added == nil {
			added = d.child(nsArchivis, "Keywords")
		}
	}
	among := listValues(listOf(subject))
	for _, k := range listValues(listOf(added)) {
		if containsFold(among, k) {
			keywords = append(keywords, k)
		}
	}
	return faces, keywords, nil
}

// Bare reports whether a sidecar Archivis made says nothing (its names all
// taken out again), so that it can go: nothing in it but what Archivis
// writes (the xpacket wrapper, the meta and RDF elements, empty
// Descriptions, namespace declarations) and whitespace. A comment, another
// instruction, an attribute, text or an element is something a person or
// another tool added, and keeps it.
func Bare(sidecar []byte) bool {
	doc, err := parseDoc(sidecar)
	if err != nil {
		return false
	}
	var meta *xel
	for _, k := range doc.kids {
		switch k := k.(type) {
		case *xel:
			if meta != nil || !k.is("adobe:ns:meta/", "xmpmeta") {
				return false
			}
			meta = k
		case xproc:
			if k.target != "xpacket" && k.target != "xml" {
				return false
			}
		default:
			if !blankItem(k) {
				return false
			}
		}
	}
	if meta == nil || !onlyAttrs(meta, "adobe:ns:meta/", "xmptk") {
		return false
	}
	if tk, _ := meta.attr("adobe:ns:meta/", "xmptk"); tk != "Archivis" {
		return false
	}
	var rdf *xel
	if !onlyKids(meta, func(e *xel) bool {
		ok := rdf == nil && e.is(nsRDF, "RDF")
		rdf = e
		return ok
	}) || rdf == nil || !onlyAttrs(rdf, "", "") {
		return false
	}
	return onlyKids(rdf, func(d *xel) bool {
		return d.is(nsRDF, "Description") && onlyAttrs(d, nsRDF, "about") && onlyKids(d, func(*xel) bool { return false })
	})
}

// blankItem reports whether k is whitespace, or an empty comment.
func blankItem(k xitem) bool {
	switch k := k.(type) {
	case xtext:
		return strings.TrimSpace(string(k)) == ""
	case xcomment:
		return strings.TrimSpace(string(k)) == ""
	}
	return false
}

// onlyKids reports whether e holds nothing but blank items and elements ok
// accepts.
func onlyKids(e *xel, ok func(*xel) bool) bool {
	for _, k := range e.kids {
		if c, el := k.(*xel); el {
			if !ok(c) {
				return false
			}
		} else if !blankItem(k) {
			return false
		}
	}
	return true
}

// onlyAttrs reports whether e's attributes are namespace declarations and,
// if local is given, that one attribute.
func onlyAttrs(e *xel, space, local string) bool {
	for _, a := range e.attrs {
		if a.space != nsXmlns && !(local != "" && a.space == space && a.local == local) {
			return false
		}
	}
	return true
}
