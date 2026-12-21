// Package xmp reads the descriptive metadata photographers' tools leave in
// and beside photos: XMP (embedded, or in a sidecar file) and IPTC-IIM.
// It reads what Lightroom, Capture One, Photo Mechanic, digiKam, darktable
// and Apple Photos write: title, caption, headline, keywords, rating,
// colour label, creator, place, and named face regions (the Metadata
// Working Group's region schema). It writes only Archivis's own names, and
// only into sidecars (write.go), and reads past them: they are not what
// the file says.
package xmp

import (
	"bytes"
	"encoding/xml"
	"errors"
	"fmt"
	"io"
	"math"
	"os"
	"path/filepath"
	"strconv"
	"strings"
)

// Meta is a photo's descriptive metadata.
type Meta struct {
	Title, Caption, Headline string
	Keywords                 []string
	Rating                   *int // -1 (rejected) to 5; nil: none
	Label                    string
	Creator                  []string
	Location, City, State    string
	Country                  string
	People                   []Region // named faces
	// Sources says where it came from: "embedded XMP", "IPTC", and the
	// sidecar's name.
	Sources []string
}

// Region is a named area of the photo (a face), normalised 0..1 from the
// top left.
type Region struct {
	Name       string
	X, Y, W, H float64
}

// Empty reports whether nothing was found.
func (m Meta) Empty() bool {
	return m.Title == "" && m.Caption == "" && m.Headline == "" && len(m.Keywords) == 0 && m.Rating == nil &&
		m.Label == "" && len(m.Creator) == 0 && m.Location == "" && m.City == "" && m.State == "" && m.Country == "" && len(m.People) == 0
}

// Place is the place in one line, most specific first.
func (m Meta) Place() string {
	var parts []string
	for _, p := range []string{m.Location, m.City, m.State, m.Country} {
		if p != "" {
			parts = append(parts, p)
		}
	}
	return strings.Join(parts, ", ")
}

// over fills m's empty fields from o (fill), or replaces them with o's
// non-empty ones (!fill).
func (m *Meta) over(o Meta, fill bool) {
	str := func(dst *string, src string) {
		if src != "" && (!fill || *dst == "") {
			*dst = src
		}
	}
	str(&m.Title, o.Title)
	str(&m.Caption, o.Caption)
	str(&m.Headline, o.Headline)
	str(&m.Label, o.Label)
	str(&m.Location, o.Location)
	str(&m.City, o.City)
	str(&m.State, o.State)
	str(&m.Country, o.Country)
	if len(o.Keywords) > 0 && (!fill || len(m.Keywords) == 0) {
		m.Keywords = o.Keywords
	}
	if len(o.Creator) > 0 && (!fill || len(m.Creator) == 0) {
		m.Creator = o.Creator
	}
	if o.Rating != nil && (!fill || m.Rating == nil) {
		m.Rating = o.Rating
	}
	if len(o.People) > 0 && (!fill || len(m.People) == 0) {
		m.People = o.People
	}
}

// Namespaces of the properties read.
const (
	nsRDF       = "http://www.w3.org/1999/02/22-rdf-syntax-ns#"
	nsDC        = "http://purl.org/dc/elements/1.1/"
	nsXMP       = "http://ns.adobe.com/xap/1.0/"
	nsPhotoshop = "http://ns.adobe.com/photoshop/1.0/"
	nsIptcCore  = "http://iptc.org/std/Iptc4xmpCore/1.0/xmlns/"
	nsIptcExt   = "http://iptc.org/std/Iptc4xmpExt/2008-02-29/"
	nsMWGRS     = "http://www.metadataworkinggroup.com/schemas/regions/"
	nsArea      = "http://ns.adobe.com/xmp/sType/Area#"
	nsXML       = "http://www.w3.org/XML/1998/namespace"
)

// node is an element of an XMP packet.
type node struct {
	name     xml.Name
	attrs    []xml.Attr
	children []*node
	text     strings.Builder
}

func (n *node) is(space, local string) bool { return n.name.Space == space && n.name.Local == local }

func (n *node) attr(space, local string) (string, bool) {
	for _, a := range n.attrs {
		if a.Name.Space == space && a.Name.Local == local {
			return a.Value, true
		}
	}
	return "", false
}

// parseTree parses XML into a tree of nodes.
func parseTree(b []byte) (*node, error) {
	d := xml.NewDecoder(bytes.NewReader(b))
	d.Strict = false
	d.CharsetReader = func(_ string, r io.Reader) (io.Reader, error) { return r, nil }
	root := &node{}
	stack := []*node{root}
	for {
		t, err := d.Token()
		if err == io.EOF {
			break
		}
		if err != nil {
			return nil, err
		}
		switch t := t.(type) {
		case xml.StartElement:
			n := &node{name: t.Name, attrs: append([]xml.Attr(nil), t.Attr...)}
			top := stack[len(stack)-1]
			top.children = append(top.children, n)
			stack = append(stack, n)
		case xml.EndElement:
			if len(stack) > 1 {
				stack = stack[:len(stack)-1]
			}
		case xml.CharData:
			stack[len(stack)-1].text.Write(t)
		}
	}
	return root, nil
}

func walk(n *node, fn func(*node)) {
	fn(n)
	for _, c := range n.children {
		walk(c, fn)
	}
}

// values is a property's values: the items of an rdf:Bag, rdf:Seq or
// rdf:Alt (an Alt's x-default first), else its text.
func values(n *node) []string {
	for _, c := range n.children {
		if c.is(nsRDF, "Bag") || c.is(nsRDF, "Seq") || c.is(nsRDF, "Alt") {
			var out []string
			for _, li := range c.children {
				if !li.is(nsRDF, "li") {
					continue
				}
				v := strings.TrimSpace(li.text.String())
				if v == "" {
					continue
				}
				if lang, _ := li.attr(nsXML, "lang"); c.is(nsRDF, "Alt") && lang == "x-default" {
					out = append([]string{v}, out...)
				} else {
					out = append(out, v)
				}
			}
			return out
		}
	}
	if v := strings.TrimSpace(n.text.String()); v != "" {
		return []string{v}
	}
	return nil
}

// props gathers the simple properties of every rdf:Description: as its
// attributes, and as its child elements.
func props(root *node) map[xml.Name][]string {
	out := map[xml.Name][]string{}
	walk(root, func(n *node) {
		if !n.is(nsRDF, "Description") {
			return
		}
		for _, a := range n.attrs {
			if a.Name.Space != nsRDF && a.Name.Space != "xmlns" && a.Name.Space != "" && strings.TrimSpace(a.Value) != "" {
				if _, seen := out[a.Name]; !seen {
					out[a.Name] = []string{strings.TrimSpace(a.Value)}
				}
			}
		}
		for _, c := range n.children {
			if _, seen := out[c.name]; seen {
				continue
			}
			if v := values(c); len(v) > 0 {
				out[c.name] = v
			}
		}
	})
	return out
}

// ParsePacket reads the metadata in an XMP packet.
func ParsePacket(b []byte) (Meta, error) {
	var m Meta
	root, err := parseTree(b)
	if err != nil {
		return m, err
	}
	p := props(root)
	first := func(space, local string) string {
		if v := p[xml.Name{Space: space, Local: local}]; len(v) > 0 {
			return v[0]
		}
		return ""
	}
	m.Title = first(nsDC, "title")
	m.Caption = first(nsDC, "description")
	m.Headline = first(nsPhotoshop, "Headline")
	// keywords Archivis added (write.go) are its own, not the file's
	var kw []string
	for _, k := range p[xml.Name{Space: nsDC, Local: "subject"}] {
		if !containsFold(p[xml.Name{Space: nsArchivis, Local: "Keywords"}], k) {
			kw = append(kw, k)
		}
	}
	m.Keywords = dedupe(kw)
	m.Creator = p[xml.Name{Space: nsDC, Local: "creator"}]
	m.Label = first(nsXMP, "Label")
	if r := first(nsXMP, "Rating"); r != "" {
		if f, err := strconv.ParseFloat(r, 64); err == nil && f >= -1 && f <= 5 {
			v := int(math.Round(f))
			m.Rating = &v
		}
	}
	m.Location = first(nsIptcCore, "Location")
	if m.Location == "" {
		m.Location = first(nsIptcExt, "Sublocation")
	}
	m.City = first(nsPhotoshop, "City")
	m.State = first(nsPhotoshop, "State")
	m.Country = first(nsPhotoshop, "Country")
	m.People = regions(root)
	return m, nil
}

// regions reads the Metadata Working Group's named face regions.
func regions(root *node) []Region {
	var out []Region
	walk(root, func(n *node) {
		if !n.is(nsMWGRS, "RegionList") {
			return
		}
		walk(n, func(li *node) {
			if !li.is(nsRDF, "li") {
				return
			}
			f := map[xml.Name]string{}
			walk(li, func(x *node) {
				for _, a := range x.attrs {
					f[a.Name] = a.Value
				}
				if len(x.children) == 0 {
					if v := strings.TrimSpace(x.text.String()); v != "" {
						f[x.name] = v
					}
				}
			})
			name := f[xml.Name{Space: nsMWGRS, Local: "Name"}]
			typ := f[xml.Name{Space: nsMWGRS, Local: "Type"}]
			if name == "" || (typ != "" && typ != "Face") || f[xml.Name{Space: nsArchivis, Local: "Written"}] == "True" {
				return // not a named face, or one Archivis wrote
			}
			num := func(k string) float64 {
				v, _ := strconv.ParseFloat(f[xml.Name{Space: nsArea, Local: k}], 64)
				return v
			}
			x, y, w, h := num("x"), num("y"), num("w"), num("h")
			finite := !math.IsNaN(x+y+w+h) && !math.IsInf(x+y+w+h, 0) && !math.IsInf(x, 0) && !math.IsInf(y, 0)
			if unit := f[xml.Name{Space: nsArea, Local: "unit"}]; (unit != "" && unit != "normalized") || !finite || w <= 0 || h <= 0 {
				out = append(out, Region{Name: name}) // a name without a usable area
				return
			}
			// the area's x and y are its centre
			out = append(out, Region{Name: name, X: clamp(x - w/2), Y: clamp(y - h/2), W: w, H: h})
		})
	})
	return out
}

func clamp(v float64) float64 { return math.Min(math.Max(v, 0), 1) }

func dedupe(vs []string) []string {
	seen := map[string]bool{}
	var out []string
	for _, v := range vs {
		k := strings.ToLower(v)
		if v != "" && !seen[k] {
			seen[k] = true
			out = append(out, v)
		}
	}
	return out
}

// MaxScan is how far into a file an embedded XMP packet is looked for, in
// formats where locate cannot go straight to it.
const MaxScan = 4 << 20

// FindPacket returns the first XMP packet in the first max bytes of r (nil
// if there is none). XMP packets are made to be found by scanning, in any
// format: JPEG, TIFF and raw files, HEIC, PNG.
func FindPacket(r io.Reader, max int64) ([]byte, error) {
	const chunk = 256 << 10
	start, end := []byte("<x:xmpmeta"), []byte("</x:xmpmeta>")
	var buf []byte
	read := int64(0)
	tmp := make([]byte, chunk)
	for read < max {
		n, err := r.Read(tmp[:min(int64(chunk), max-read)])
		buf = append(buf, tmp[:n]...)
		read += int64(n)
		if i := bytes.Index(buf, start); i >= 0 {
			if j := bytes.Index(buf[i:], end); j >= 0 {
				return buf[i : i+j+len(end)], nil
			}
		} else if len(buf) > len(start) {
			buf = buf[len(buf)-len(start):] // keep only what a start could straddle
		}
		if err == io.EOF {
			return nil, nil
		}
		if err != nil {
			return nil, err
		}
	}
	return nil, nil
}

// Sidecars are the sidecar files a photo may have, in the order they are
// preferred: NAME.EXT.xmp (darktable, digiKam) and NAME.xmp (Lightroom,
// Capture One, Photo Mechanic), either case.
func Sidecars(path string) []string {
	stem := strings.TrimSuffix(path, filepath.Ext(path))
	return []string{path + ".xmp", path + ".XMP", stem + ".xmp", stem + ".XMP"}
}

// MaxSidecar is the largest sidecar read (a real one is a few kilobytes):
// a larger one is an error, not taken for no sidecar.
const MaxSidecar = 16 << 20

// SidecarFile is a sidecar beside a photo.
type SidecarFile struct {
	Path string
	Info os.FileInfo
}

// sidecarFile is the first of names that is a sidecar (nil for none). A
// lookup that fails otherwise than "not there" (no access, a link loop, an
// I/O error) is an error: it is not known to be none.
func sidecarFile(names ...string) (*SidecarFile, error) {
	for _, s := range names {
		fi, err := os.Stat(s)
		switch {
		case err == nil && fi.Mode().IsRegular():
			return &SidecarFile{s, fi}, nil
		case err != nil && !os.IsNotExist(err):
			return nil, fmt.Errorf("its sidecar %s can't be looked at: %w", filepath.Base(s), err)
		}
	}
	return nil, nil
}

// SidecarFiles are the sidecars a photo has, in the order they are read:
// the one shared by every photo of its name (NAME.xmp, which Lightroom,
// Capture One and Photo Mechanic keep for a raw file, and the JPEG shot
// with it shares), then the photo's own (NAME.EXT.xmp, as digiKam,
// darktable and Archivis write it), which says what it says over it.
func SidecarFiles(path string) ([]SidecarFile, error) {
	stem := strings.TrimSuffix(path, filepath.Ext(path))
	shared, err := sidecarFile(stem+".xmp", stem+".XMP")
	if err != nil {
		return nil, err
	}
	own, err := sidecarFile(path+".xmp", path+".XMP")
	if err != nil {
		return nil, err
	}
	var out []SidecarFile
	if shared != nil && (own == nil || !os.SameFile(shared.Info, own.Info)) {
		out = append(out, *shared)
	}
	if own != nil {
		out = append(out, *own)
	}
	return out, nil
}

// Signature is what changes when any of a photo's sidecars does, or one
// comes or goes: each one's name, size and date (to the nanosecond: a
// sidecar can be saved twice, the same size, within a second). "" for
// none.
func Signature(fs []SidecarFile) string {
	var b strings.Builder
	for _, f := range fs {
		fmt.Fprintf(&b, "%s\t%d\t%d\n", f.Path, f.Info.Size(), f.Info.ModTime().UnixNano())
	}
	return b.String()
}

// Sidecar is the sidecar a photo has now, its own before the shared one
// ("" for none), with its file info (see SidecarFiles for the error).
func Sidecar(path string) (string, os.FileInfo, error) {
	fs, err := SidecarFiles(path)
	if err != nil || len(fs) == 0 {
		return "", nil, err
	}
	return fs[len(fs)-1].Path, fs[len(fs)-1].Info, nil
}

// SidecarRead, if set, is called once a sidecar's bytes are read (tests use
// it to change the file just then).
var SidecarRead func(path string)

// readSidecar reads a sidecar, refusing one larger than MaxSidecar (even if
// it grew since it was found), and returns the file info of the very file
// read (not of one saved over it since).
func readSidecar(side string) ([]byte, os.FileInfo, error) {
	f, err := os.Open(side)
	if err != nil {
		return nil, nil, err
	}
	defer f.Close()
	fi, err := f.Stat()
	if err != nil {
		return nil, nil, err
	}
	b, err := io.ReadAll(io.LimitReader(f, MaxSidecar+1))
	if SidecarRead != nil {
		SidecarRead(side)
	}
	if err == nil && len(b) > MaxSidecar {
		err = fmt.Errorf("it is too large (more than %d MB) to be a sidecar Archivis reads", MaxSidecar>>20)
	}
	return b, fi, err
}

// Read reads a photo's metadata: its embedded XMP, its IPTC-IIM (JPEG) to
// fill what XMP lacks, then its sidecars over both (SidecarFiles), as the Metadata Working
// Group's guidelines order them for sidecars written by raw editors. It
// returns the photo's sidecar (its own, else the shared one; "" for none).
// A photo with none of these has
// empty metadata, not an error.
func Read(path string) (Meta, string, error) {
	m, fs, err := ReadFiles(path)
	if len(fs) == 0 {
		return m, "", err
	}
	return m, fs[len(fs)-1].Path, err
}

// ReadFiles is Read, with the sidecars it read (SidecarFiles: the shared
// one first), so that a change to any of them can be told (Signature).
func ReadFiles(path string) (Meta, []SidecarFile, error) {
	var m Meta
	f, err := os.Open(path)
	if err != nil {
		return m, nil, err
	}
	defer f.Close()
	packet, known, err := locate(f)
	if err == nil && !known {
		packet, err = FindPacket(f, MaxScan)
	}
	if err != nil {
		return m, nil, err
	}
	if packet != nil {
		if pm, err := ParsePacket(packet); err == nil {
			m.over(pm, false)
			m.Sources = append(m.Sources, "embedded XMP")
		}
	}
	if isJPEG(path) {
		if _, err := f.Seek(0, io.SeekStart); err == nil {
			if im, err := ReadIIM(f); err == nil && !im.Empty() {
				m.over(im, true)
				m.Sources = append(m.Sources, "IPTC")
			}
		}
	}
	// its sidecars: the shared one, then its own over it. One that is there
	// but can't be read as XMP (being written, or damaged, or too large),
	// or whose lookup fails, is an error, so that what was read before is
	// kept. Each is returned as the very file read (its file info taken
	// from the file opened), so one saved over it since looks changed
	fs, err := SidecarFiles(path)
	if err != nil {
		return m, nil, err
	}
	for i, sf := range fs {
		b, info, err := readSidecar(sf.Path)
		if err != nil {
			return m, fs, fmt.Errorf("its sidecar %s can't be read: %w", filepath.Base(sf.Path), err)
		}
		fs[i].Info = info
		sm, err := ParsePacket(b)
		if err != nil {
			return m, fs, fmt.Errorf("its sidecar %s can't be read as XMP: %w", filepath.Base(sf.Path), err)
		}
		// one holding Archivis's own names alone is not where anything
		// the file says came from
		if !sm.Empty() {
			m.over(sm, false)
			m.Sources = append(m.Sources, filepath.Base(sf.Path))
		}
	}
	return m, fs, nil
}

func isJPEG(path string) bool {
	switch strings.ToLower(filepath.Ext(path)) {
	case ".jpg", ".jpeg", ".jpe":
		return true
	}
	return false
}

// ErrNotJPEG: the file is not a JPEG.
var ErrNotJPEG = errors.New("not a JPEG")
