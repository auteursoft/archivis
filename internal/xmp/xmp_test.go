package xmp

import (
	"bytes"
	"encoding/binary"
	"encoding/xml"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"
	"time"
)

// A Lightroom-style sidecar: properties as attributes and as elements, an
// Alt with languages, a Bag with a repeat, MWG face regions (a pet's left
// out).
const lightroom = `<?xpacket begin="" id="W5M0MpCehiHzreSzNTczkc9d"?>
<x:xmpmeta xmlns:x="adobe:ns:meta/" x:xmptk="Adobe XMP Core 7.0">
 <rdf:RDF xmlns:rdf="http://www.w3.org/1999/02/22-rdf-syntax-ns#">
  <rdf:Description rdf:about=""
    xmlns:xmp="http://ns.adobe.com/xap/1.0/"
    xmlns:dc="http://purl.org/dc/elements/1.1/"
    xmlns:photoshop="http://ns.adobe.com/photoshop/1.0/"
    xmlns:Iptc4xmpCore="http://iptc.org/std/Iptc4xmpCore/1.0/xmlns/"
    xmlns:mwg-rs="http://www.metadataworkinggroup.com/schemas/regions/"
    xmlns:stArea="http://ns.adobe.com/xmp/sType/Area#"
    xmp:Rating="4" xmp:Label="Red" photoshop:City="Paris" photoshop:Country="France" photoshop:Headline="March">
   <dc:title><rdf:Alt><rdf:li xml:lang="x-default">Place de la République</rdf:li></rdf:Alt></dc:title>
   <dc:description><rdf:Alt><rdf:li xml:lang="fr">Manif</rdf:li><rdf:li xml:lang="x-default">Protesters march</rdf:li></rdf:Alt></dc:description>
   <dc:subject><rdf:Bag><rdf:li>protest</rdf:li><rdf:li>Paris</rdf:li><rdf:li>Protest</rdf:li></rdf:Bag></dc:subject>
   <dc:creator><rdf:Seq><rdf:li>Jo Photographer</rdf:li></rdf:Seq></dc:creator>
   <Iptc4xmpCore:Location>République</Iptc4xmpCore:Location>
   <mwg-rs:Regions rdf:parseType="Resource">
    <mwg-rs:RegionList><rdf:Bag>
      <rdf:li rdf:parseType="Resource"><mwg-rs:Name>Ada Lovelace</mwg-rs:Name><mwg-rs:Type>Face</mwg-rs:Type>
        <mwg-rs:Area stArea:x="0.5" stArea:y="0.4" stArea:w="0.2" stArea:h="0.3" stArea:unit="normalized"/></rdf:li>
      <rdf:li><rdf:Description mwg-rs:Name="Rex" mwg-rs:Type="Pet"><mwg-rs:Area stArea:x="0.1" stArea:y="0.1" stArea:w="0.1" stArea:h="0.1" stArea:unit="normalized"/></rdf:Description></rdf:li>
    </rdf:Bag></mwg-rs:RegionList>
   </mwg-rs:Regions>
  </rdf:Description>
 </rdf:RDF>
</x:xmpmeta>
<?xpacket end="w"?>`

// darktable and digiKam write simple properties as elements.
const darktable = `<x:xmpmeta xmlns:x="adobe:ns:meta/"><rdf:RDF xmlns:rdf="http://www.w3.org/1999/02/22-rdf-syntax-ns#">
<rdf:Description xmlns:xmp="http://ns.adobe.com/xap/1.0/" xmlns:dc="http://purl.org/dc/elements/1.1/">
 <xmp:Rating>-1</xmp:Rating>
 <dc:subject><rdf:Seq><rdf:li>night</rdf:li></rdf:Seq></dc:subject>
</rdf:Description></rdf:RDF></x:xmpmeta>`

func TestParsePacket(t *testing.T) {
	m, err := ParsePacket([]byte(lightroom))
	if err != nil {
		t.Fatal(err)
	}
	if m.Title != "Place de la République" || m.Caption != "Protesters march" || m.Headline != "March" || m.Label != "Red" ||
		m.Rating == nil || *m.Rating != 4 || m.City != "Paris" || m.Country != "France" || m.Location != "République" {
		t.Fatalf("%+v", m)
	}
	if !reflect.DeepEqual(m.Keywords, []string{"protest", "Paris"}) || !reflect.DeepEqual(m.Creator, []string{"Jo Photographer"}) {
		t.Fatalf("keywords %v creator %v", m.Keywords, m.Creator)
	}
	if len(m.People) != 1 || m.People[0].Name != "Ada Lovelace" || !near(m.People[0].X, 0.4) || !near(m.People[0].Y, 0.25) || !near(m.People[0].W, 0.2) {
		t.Fatalf("people %+v", m.People)
	}
	if m.Place() != "République, Paris, France" {
		t.Fatalf("place %q", m.Place())
	}
	d, err := ParsePacket([]byte(darktable))
	if err != nil || d.Rating == nil || *d.Rating != -1 || !reflect.DeepEqual(d.Keywords, []string{"night"}) {
		t.Fatalf("darktable: %+v %v", d, err)
	}
	for _, bad := range []string{`xmp:Rating="9"`, `xmp:Rating="x"`} {
		p := strings.Replace(darktable, `<rdf:Description `, `<rdf:Description `+bad+` `, 1)
		p = strings.Replace(p, `<xmp:Rating>-1</xmp:Rating>`, ``, 1)
		if m, _ := ParsePacket([]byte(p)); m.Rating != nil {
			t.Errorf("%s gave rating %d", bad, *m.Rating)
		}
	}
	if m, err := ParsePacket([]byte("<x:xmpmeta>not closed")); err == nil && !m.Empty() {
		t.Fatalf("garbage: %+v", m)
	}
}

func near(a, b float64) bool { return a-b < 1e-9 && b-a < 1e-9 }

// jpegWith builds a JPEG with an XMP packet (APP1) and an IPTC-IIM record
// (APP13), then image data.
func jpegWith(packet string, iim []byte) []byte {
	var b bytes.Buffer
	b.Write([]byte{0xFF, 0xD8})
	seg := func(marker byte, payload []byte) {
		b.Write([]byte{0xFF, marker})
		binary.Write(&b, binary.BigEndian, uint16(len(payload)+2))
		b.Write(payload)
	}
	seg(0xE0, []byte("JFIF\x00\x01\x02\x00\x00\x01\x00\x01\x00\x00"))
	if packet != "" {
		seg(0xE1, append([]byte("http://ns.adobe.com/xap/1.0/\x00"), packet...))
	}
	if iim != nil {
		var ps bytes.Buffer
		ps.WriteString("Photoshop 3.0\x00")
		ps.WriteString("8BIM")
		binary.Write(&ps, binary.BigEndian, uint16(0x0404))
		ps.Write([]byte{0, 0}) // empty name, padded
		binary.Write(&ps, binary.BigEndian, uint32(len(iim)))
		ps.Write(iim)
		if len(iim)%2 == 1 {
			ps.WriteByte(0)
		}
		seg(0xED, ps.Bytes())
	}
	b.Write([]byte{0xFF, 0xDA, 0, 2})
	b.Write(bytes.Repeat([]byte{0x55}, 100))
	b.Write([]byte{0xFF, 0xD9})
	return b.Bytes()
}

func iimRecord(fields ...[]byte) []byte {
	var b bytes.Buffer
	for i := 0; i+1 < len(fields); i += 2 {
		b.Write([]byte{0x1C, fields[i][0], fields[i][1]})
		binary.Write(&b, binary.BigEndian, uint16(len(fields[i+1])))
		b.Write(fields[i+1])
	}
	return b.Bytes()
}

// IPTC-IIM: caption, keywords, city, creator; Latin-1 when not UTF-8.
func TestReadIIM(t *testing.T) {
	rec := iimRecord([]byte{2, 120}, []byte("Caf\xe9 terrace"), []byte{2, 25}, []byte("street"), []byte{2, 25}, []byte("caf\xe9"),
		[]byte{2, 90}, []byte("Lyon"), []byte{2, 80}, []byte("A. Reporter"), []byte{2, 105}, []byte("Morning"))
	m, err := ReadIIM(bytes.NewReader(jpegWith("", rec)))
	if err != nil {
		t.Fatal(err)
	}
	if m.Caption != "Café terrace" || !reflect.DeepEqual(m.Keywords, []string{"street", "café"}) || m.City != "Lyon" ||
		!reflect.DeepEqual(m.Creator, []string{"A. Reporter"}) || m.Headline != "Morning" {
		t.Fatalf("%+v", m)
	}
	// declared UTF-8
	utf := append(iimRecord([]byte{1, 90}, []byte("\x1b%G")), iimRecord([]byte{2, 120}, []byte("Zoë"))...)
	if m, _ := ReadIIM(bytes.NewReader(jpegWith("", utf))); m.Caption != "Zoë" {
		t.Fatalf("utf-8: %q", m.Caption)
	}
	if _, err := ReadIIM(strings.NewReader("not a jpeg")); err == nil {
		t.Fatal("not a JPEG was read")
	}
}

// FindPacket finds a packet anywhere in the scanned range, across chunk
// boundaries, and not beyond the range.
func TestFindPacket(t *testing.T) {
	for _, at := range []int{0, 10, 256<<10 - 5, 256 << 10, 1 << 20} {
		b := append(bytes.Repeat([]byte{0}, at), darktable...)
		b = append(b, bytes.Repeat([]byte{1}, 1000)...)
		p, err := FindPacket(bytes.NewReader(b), MaxScan)
		if err != nil || string(p) != darktable {
			t.Errorf("at %d: %q %v", at, p, err)
		}
	}
	b := append(bytes.Repeat([]byte{0}, 2000), darktable...)
	if p, _ := FindPacket(bytes.NewReader(b), 1000); p != nil {
		t.Error("found a packet beyond the range")
	}
	if p, _ := FindPacket(strings.NewReader("no packet here"), MaxScan); p != nil {
		t.Error("found a packet in nothing")
	}
}

// Read: embedded XMP first, IPTC filling what it lacks, the sidecar over
// both; which sidecar; nothing at all is not an error.
func TestRead(t *testing.T) {
	dir := t.TempDir()
	photo := filepath.Join(dir, "IMG_1.jpg")
	embedded := strings.Replace(darktable, `<xmp:Rating>-1</xmp:Rating>`, `<xmp:Rating>2</xmp:Rating>`, 1)
	rec := iimRecord([]byte{2, 120}, []byte("From IPTC"), []byte{2, 25}, []byte("iptc-only"))
	os.WriteFile(photo, jpegWith(embedded, rec), 0o644)
	m, side, err := Read(photo)
	if err != nil || side != "" {
		t.Fatalf("%v %q", err, side)
	}
	if *m.Rating != 2 || !reflect.DeepEqual(m.Keywords, []string{"night"}) || m.Caption != "From IPTC" || !reflect.DeepEqual(m.Sources, []string{"embedded XMP", "IPTC"}) {
		t.Fatalf("embedded+IPTC: %+v", m)
	}
	// a Lightroom sidecar (NAME.xmp) wins where it says something
	os.WriteFile(filepath.Join(dir, "IMG_1.xmp"), []byte(lightroom), 0o644)
	m, side, _ = Read(photo)
	if side != filepath.Join(dir, "IMG_1.xmp") || *m.Rating != 4 || m.Caption != "Protesters march" || m.Keywords[0] != "protest" || m.Sources[len(m.Sources)-1] != "IMG_1.xmp" {
		t.Fatalf("with a sidecar: %+v %q", m, side)
	}
	// NAME.EXT.xmp is preferred to NAME.xmp
	os.WriteFile(photo+".xmp", []byte(darktable), 0o644)
	if _, side, _ = Read(photo); side != photo+".xmp" {
		t.Fatalf("sidecar %q", side)
	}
	plain := filepath.Join(dir, "plain.png")
	os.WriteFile(plain, []byte("\x89PNG\r\n\x1a\nnothing"), 0o644)
	if m, side, err := Read(plain); err != nil || !m.Empty() || side != "" {
		t.Fatalf("nothing: %+v %q %v", m, side, err)
	}
	if _, _, err := Read(filepath.Join(dir, "missing.jpg")); err == nil {
		t.Fatal("a missing file")
	}
}

// Areas that are not finite numbers are no areas: the name stays.
func TestRegionsNotFinite(t *testing.T) {
	for _, area := range []string{`stArea:x="NaN" stArea:y="0.5" stArea:w="0.1" stArea:h="0.1"`, `stArea:x="0.5" stArea:y="0.5" stArea:w="Inf" stArea:h="0.1"`,
		`stArea:x="-Inf" stArea:y="0.5" stArea:w="0.1" stArea:h="0.1"`, `stArea:x="0.5" stArea:y="1e400" stArea:w="0.1" stArea:h="0.1"`} {
		p := strings.Replace(lightroom, `stArea:x="0.5" stArea:y="0.4" stArea:w="0.2" stArea:h="0.3"`, area, 1)
		m, err := ParsePacket([]byte(p))
		if err != nil || len(m.People) != 1 || m.People[0] != (Region{Name: "Ada Lovelace"}) {
			t.Errorf("%s: %+v %v", area, m.People, err)
		}
	}
}

// A sidecar that is there but can't be read as XMP (being written, or
// damaged) is an error, not a file that says nothing: what was read before
// is kept.
func TestReadBadSidecar(t *testing.T) {
	dir := t.TempDir()
	photo := filepath.Join(dir, "a.jpg")
	os.WriteFile(photo, jpegWith(darktable, nil), 0o644)
	os.WriteFile(filepath.Join(dir, "a.xmp"), []byte(lightroom[:len(lightroom)/2]), 0o644)
	if _, side, err := Read(photo); err == nil || side != filepath.Join(dir, "a.xmp") || !strings.Contains(err.Error(), "a.xmp") {
		t.Fatalf("%q %v", side, err)
	}
}

// A sidecar too large to read is an error, not taken for no sidecar: what
// was read before is kept, and the photo stays to be read again.
func TestReadOversizedSidecar(t *testing.T) {
	dir := t.TempDir()
	photo := filepath.Join(dir, "a.jpg")
	os.WriteFile(photo, jpegWith(darktable, nil), 0o644)
	big := filepath.Join(dir, "a.xmp")
	f, _ := os.Create(big)
	f.Truncate(MaxSidecar + 1)
	f.Close()
	if s, _, _ := Sidecar(photo); s != big {
		t.Fatalf("not found: %q", s)
	}
	if _, side, err := Read(photo); err == nil || side != big || !strings.Contains(err.Error(), "too large") {
		t.Fatalf("%q %v", side, err)
	}
}

// within fails the test if fn takes longer than d (fn is then left running:
// the test says so at once rather than hang).
func within(t *testing.T, d time.Duration, what string, fn func()) {
	t.Helper()
	done := make(chan struct{})
	go func() { fn(); close(done) }()
	select {
	case <-done:
	case <-time.After(d):
		t.Fatalf("%s took more than %v", what, d)
	}
}

// Region lists nested in the regions of region lists are not walked again
// for every list and every region above them (which took the cube of their
// number: minutes for a packet of a few hundred kilobytes): a list's regions
// are the items of its own Bag or Seq, and a list within a region is no
// part of that region.
func TestRegionsNestedLists(t *testing.T) {
	const n = 3000
	root := &node{}
	at := root
	for i := 0; i < n; i++ {
		list := &node{name: xml.Name{Space: nsMWGRS, Local: "RegionList"}}
		bag := &node{name: xml.Name{Space: nsRDF, Local: "Bag"}}
		li := &node{name: xml.Name{Space: nsRDF, Local: "li"}, attrs: []xml.Attr{{Name: xml.Name{Space: nsMWGRS, Local: "Name"}, Value: fmt.Sprint("person ", i)}}}
		at.children = append(at.children, list)
		list.children = append(list.children, bag)
		bag.children = append(bag.children, li)
		at = li
	}
	var got []Region
	within(t, 10*time.Second, fmt.Sprint("reading ", n, " nested region lists"), func() { got = regions(root) })
	if len(got) != 1 || got[0] != (Region{Name: "person 0"}) {
		t.Fatalf("%d regions, the first %+v", len(got), got[:min(len(got), 1)])
	}

	// as a packet: one nested deeper than any real packet is refused
	p := `<x:xmpmeta xmlns:x="adobe:ns:meta/"><rdf:RDF xmlns:rdf="http://www.w3.org/1999/02/22-rdf-syntax-ns#"><rdf:Description xmlns:mwg-rs="http://www.metadataworkinggroup.com/schemas/regions/">` +
		strings.Repeat(`<mwg-rs:RegionList><rdf:Bag><rdf:li mwg-rs:Name="x">`, n) + strings.Repeat(`</rdf:li></rdf:Bag></mwg-rs:RegionList>`, n) + `</rdf:Description></rdf:RDF></x:xmpmeta>`
	var err error
	within(t, 10*time.Second, fmt.Sprint("reading a packet of ", n, " nested region lists"), func() { _, err = ParsePacket([]byte(p)) })
	if err == nil || !strings.Contains(err.Error(), "nested") {
		t.Fatalf("a packet nested %d deep: %v", 3*n, err)
	}
}

// A region's list is read where the schema puts it: the items of the
// RegionList's Bag or Seq. A list in a region (or an item deeper in) names
// nobody.
func TestRegionsOfTheListOnly(t *testing.T) {
	inner := `<mwg-rs:Extensions rdf:parseType="Resource"><mwg-rs:RegionList><rdf:Bag>
	   <rdf:li rdf:parseType="Resource"><mwg-rs:Name>Nested Person</mwg-rs:Name><mwg-rs:Type>Face</mwg-rs:Type></rdf:li>
	  </rdf:Bag></mwg-rs:RegionList></mwg-rs:Extensions>`
	p := strings.Replace(lightroom, `<mwg-rs:Name>Ada Lovelace</mwg-rs:Name>`, `<mwg-rs:Name>Ada Lovelace</mwg-rs:Name>`+inner, 1)
	m, err := ParsePacket([]byte(p))
	if err != nil || len(m.People) != 1 || m.People[0].Name != "Ada Lovelace" || !near(m.People[0].X, 0.4) || !near(m.People[0].W, 0.2) {
		t.Fatalf("%+v %v", m.People, err)
	}
	// a Seq is a list as a Bag is
	seq := strings.NewReplacer(`<mwg-rs:RegionList><rdf:Bag>`, `<mwg-rs:RegionList><rdf:Seq>`, `</rdf:Bag></mwg-rs:RegionList>`, `</rdf:Seq></mwg-rs:RegionList>`).Replace(lightroom)
	if m, err := ParsePacket([]byte(seq)); err != nil || len(m.People) != 1 || m.People[0].Name != "Ada Lovelace" {
		t.Fatalf("a Seq: %+v %v", m.People, err)
	}
}

// A packet of more elements than any real one has, or nested deeper, is an
// error rather than memory without end (a 15 MB sidecar of empty elements
// took 1.4 GB): at the limits it is read.
func TestParsePacketLimits(t *testing.T) {
	head := `<x:xmpmeta xmlns:x="adobe:ns:meta/"><rdf:RDF xmlns:rdf="http://www.w3.org/1999/02/22-rdf-syntax-ns#"><rdf:Description xmlns:dc="http://purl.org/dc/elements/1.1/" dc:format="kept">`
	tail := `</rdf:Description></rdf:RDF></x:xmpmeta>`
	const wrap = 3 // the elements of head
	if _, err := ParsePacket([]byte(head + strings.Repeat("<a/>", maxNodes-wrap) + tail)); err != nil {
		t.Fatalf("%d elements: %v", maxNodes, err)
	}
	if _, err := ParsePacket([]byte(head + strings.Repeat("<a/>", maxNodes-wrap+1) + tail)); err == nil || !strings.Contains(err.Error(), "elements") {
		t.Fatalf("%d elements: %v", maxNodes+1, err)
	}
	if _, err := ParsePacket([]byte(head + strings.Repeat("<a>", maxDepth-wrap) + strings.Repeat("</a>", maxDepth-wrap) + tail)); err != nil {
		t.Fatalf("nested %d deep: %v", maxDepth, err)
	}
	if _, err := ParsePacket([]byte(head + strings.Repeat("<a>", maxDepth-wrap+1) + strings.Repeat("</a>", maxDepth-wrap+1) + tail)); err == nil || !strings.Contains(err.Error(), "nested") {
		t.Fatalf("nested %d deep: %v", maxDepth+1, err)
	}
	// never closed: as deep
	if _, err := ParsePacket([]byte(strings.Repeat("<a>", maxDepth+1))); err == nil {
		t.Fatal("elements never closed were read")
	}

	// such a sidecar is an error that names it, not a photo that says nothing
	dir := t.TempDir()
	photo := filepath.Join(dir, "a.jpg")
	os.WriteFile(photo, jpegWith(darktable, nil), 0o644)
	os.WriteFile(filepath.Join(dir, "a.xmp"), []byte(strings.Repeat("<a/>", maxNodes+1)), 0o644)
	if _, side, err := Read(photo); err == nil || side != filepath.Join(dir, "a.xmp") || !strings.Contains(err.Error(), "a.xmp") || !strings.Contains(err.Error(), "elements") {
		t.Fatalf("%q %v", side, err)
	}
}

// A photo whose name is so long that NAME.EXT.xmp can be no file's name has
// no such sidecar: looking for one fails, but not as a lookup that could
// not be made, so the photo's metadata is read, and its NAME.xmp found.
func TestSidecarOfALongName(t *testing.T) {
	dir := t.TempDir()
	stem := filepath.Join(dir, strings.Repeat("n", 248))
	photo := stem + ".jpg" // 252 long: with .xmp, longer than the 255 a name may be
	if err := os.WriteFile(photo, jpegWith(darktable, nil), 0o644); err != nil {
		t.Skipf("no names this long here: %v", err)
	}
	if _, err := os.Stat(photo + ".xmp"); err == nil || os.IsNotExist(err) {
		t.Skipf("a name of 256 is not too long here: %v", err)
	}
	if side, fi, err := Sidecar(photo); side != "" || fi != nil || err != nil {
		t.Fatalf("no sidecar: %q %v", side, err)
	}
	m, side, err := Read(photo)
	if err != nil || side != "" || m.Rating == nil || *m.Rating != -1 {
		t.Fatalf("%+v %q %v", m, side, err)
	}
	if err := os.WriteFile(stem+".xmp", []byte(lightroom), 0o644); err != nil {
		t.Fatal(err)
	}
	if m, side, err := Read(photo); err != nil || side != stem+".xmp" || m.Title != "Place de la République" {
		t.Fatalf("with its NAME.xmp: %+v %q %v", m, side, err)
	}
}

// failingFile is a photo file whose reading from the start fails after
// limit bytes (reading at a place does not).
type failingFile struct {
	*bytes.Reader
	limit int64
	err   error
}

func (f *failingFile) Read(p []byte) (int, error) {
	at, _ := f.Reader.Seek(0, io.SeekCurrent)
	if at >= f.limit {
		return 0, f.err
	}
	return f.Reader.Read(p[:min(int64(len(p)), f.limit-at)])
}

// A reader that fails while a JPEG's IPTC-IIM is looked for is an error, not
// a JPEG that has none (which would be saved as read). Where the data just
// ends (a file cut short) what was read stands.
func TestReadIIMReadError(t *testing.T) {
	rec := iimRecord([]byte{2, 120}, []byte("A caption"), []byte{2, 25}, []byte("street"))
	b := jpegWith("", rec)
	image := int64(bytes.Index(b, []byte{0xFF, 0xDA})) + 2 // from here no more is read
	boom := errors.New("input/output error")
	for cut := int64(0); cut <= int64(len(b)); cut++ {
		m, err := ReadIIM(&failingFile{bytes.NewReader(b), cut, boom})
		switch {
		case cut < image && !errors.Is(err, boom):
			t.Fatalf("failing after %d bytes: %+v %v", cut, m, err)
		case cut >= image && (err != nil || m.Caption != "A caption"):
			t.Fatalf("failing after %d bytes, in the image: %+v %v", cut, m, err)
		}
		// cut short there: no error, and no JPEG at all under two bytes
		m, err = ReadIIM(bytes.NewReader(b[:cut]))
		if cut < 2 && !errors.Is(err, ErrNotJPEG) || cut >= 2 && err != nil || cut >= image && m.Caption != "A caption" {
			t.Fatalf("cut short at %d: %+v %v", cut, m, err)
		}
	}

	// so the photo's metadata is not read at all, rather than read as empty
	xmpOnly := jpegWith(darktable, rec)
	if m, err := embedded(&failingFile{bytes.NewReader(xmpOnly), 20, boom}, true); !errors.Is(err, boom) {
		t.Fatalf("a JPEG whose reading fails: %+v %v", m, err)
	}
	if m, err := embedded(bytes.NewReader(xmpOnly), true); err != nil || m.Caption != "A caption" || m.Rating == nil {
		t.Fatalf("a JPEG read whole: %+v %v", m, err)
	}
	// what is not a JPEG under a JPEG's name has no IPTC-IIM: no error
	if m, err := embedded(strings.NewReader("\x89PNG\r\n\x1a\nnothing"), true); err != nil || !m.Empty() {
		t.Fatalf("not a JPEG: %+v %v", m, err)
	}
}

// What a photo says of itself is in the descriptions of rdf:RDF. A
// description within a property is of something else (a place shown, an
// ingredient of a composite) and gives the photo no title, creator or place,
// also where the photo's own says none.
func TestParsePacketOwnDescriptionsOnly(t *testing.T) {
	p := `<x:xmpmeta xmlns:x="adobe:ns:meta/"><rdf:RDF xmlns:rdf="http://www.w3.org/1999/02/22-rdf-syntax-ns#">
<rdf:Description rdf:about="" xmlns:xmp="http://ns.adobe.com/xap/1.0/" xmlns:dc="http://purl.org/dc/elements/1.1/"
  xmlns:photoshop="http://ns.adobe.com/photoshop/1.0/" xmlns:Iptc4xmpCore="http://iptc.org/std/Iptc4xmpCore/1.0/xmlns/"
  xmlns:Iptc4xmpExt="http://iptc.org/std/Iptc4xmpExt/2008-02-29/" xmlns:xmpMM="http://ns.adobe.com/xap/1.0/mm/" xmp:Rating="3">
 <dc:subject><rdf:Bag><rdf:li>own</rdf:li></rdf:Bag></dc:subject>
 <Iptc4xmpExt:LocationShown><rdf:Bag>
  <rdf:li><rdf:Description photoshop:City="Shown City" photoshop:State="Shown State" Iptc4xmpCore:Location="Shown Spot" Iptc4xmpExt:Sublocation="Shown Sublocation"/></rdf:li>
 </rdf:Bag></Iptc4xmpExt:LocationShown>
 <xmpMM:Pantry><rdf:Bag><rdf:li>
  <rdf:Description xmp:Label="Blue" photoshop:Headline="Ingredient headline" photoshop:Country="Ingredientland">
   <dc:title><rdf:Alt><rdf:li xml:lang="x-default">Ingredient title</rdf:li></rdf:Alt></dc:title>
   <dc:description><rdf:Alt><rdf:li xml:lang="x-default">Ingredient caption</rdf:li></rdf:Alt></dc:description>
   <dc:creator><rdf:Seq><rdf:li>Someone Else</rdf:li></rdf:Seq></dc:creator>
   <dc:subject><rdf:Bag><rdf:li>theirs</rdf:li></rdf:Bag></dc:subject>
  </rdf:Description>
 </rdf:li></rdf:Bag></xmpMM:Pantry>
</rdf:Description>
<rdf:Description rdf:about="" xmlns:photoshop="http://ns.adobe.com/photoshop/1.0/" photoshop:Country="France"/>
</rdf:RDF></x:xmpmeta>`
	m, err := ParsePacket([]byte(p))
	if err != nil {
		t.Fatal(err)
	}
	if m.Title != "" || m.Caption != "" || m.Headline != "" || m.Label != "" || len(m.Creator) != 0 || m.Location != "" || m.City != "" || m.State != "" {
		t.Errorf("taken from within a property: %+v", m)
	}
	// its own, in whichever of its descriptions
	if m.Rating == nil || *m.Rating != 3 || !reflect.DeepEqual(m.Keywords, []string{"own"}) || m.Country != "France" || m.Place() != "France" {
		t.Errorf("its own: %+v", m)
	}
	// a packet that is rdf:RDF alone is read as one in x:xmpmeta
	bare := p[strings.Index(p, "<rdf:RDF"):strings.Index(p, "</x:xmpmeta>")]
	if b, err := ParsePacket([]byte(bare)); err != nil || !reflect.DeepEqual(b, m) {
		t.Errorf("rdf:RDF alone: %+v %v", b, err)
	}
}

// An Alt of very many x-default items is read in time that grows with their
// number, not its square (three megabytes of them took most of a minute, a
// sidecar's sixteen would take the night): and in the order it was.
func TestValuesManyDefaults(t *testing.T) {
	const n = 200000
	p := `<x:xmpmeta xmlns:x="adobe:ns:meta/"><rdf:RDF xmlns:rdf="http://www.w3.org/1999/02/22-rdf-syntax-ns#"><rdf:Description xmlns:dc="http://purl.org/dc/elements/1.1/"><dc:title><rdf:Alt>` +
		strings.Repeat(`<rdf:li xml:lang="x-default">a</rdf:li>`, n) + `<rdf:li xml:lang="x-default">the last</rdf:li></rdf:Alt></dc:title></rdf:Description></rdf:RDF></x:xmpmeta>`
	var m Meta
	var err error
	within(t, 10*time.Second, fmt.Sprint("reading an Alt of ", n, " x-default items"), func() { m, err = ParsePacket([]byte(p)) })
	if err != nil || m.Title != "the last" {
		t.Fatalf("%q %v", m.Title, err)
	}

	root, err := parseTree([]byte(`<dc:title xmlns:dc="http://purl.org/dc/elements/1.1/" xmlns:rdf="http://www.w3.org/1999/02/22-rdf-syntax-ns#"><rdf:Alt>
	 <rdf:li xml:lang="fr">fr</rdf:li><rdf:li xml:lang="x-default">first default</rdf:li><rdf:li xml:lang="en">en</rdf:li><rdf:li xml:lang="x-default">second default</rdf:li><rdf:li> </rdf:li>
	</rdf:Alt></dc:title>`))
	if err != nil {
		t.Fatal(err)
	}
	if got := values(root.children[0]); !reflect.DeepEqual(got, []string{"second default", "first default", "fr", "en"}) {
		t.Fatalf("%q", got)
	}
}

// Only an XMP packet is read as one: text or other XML in a sidecar's place
// (a damaged file, one half written, something else of that name) is an
// error, not a packet that says nothing, so that what was read before is
// kept. A bare rdf:RDF, as some tools write, is a packet.
func TestParsePacketNeedsAnXMPRoot(t *testing.T) {
	for what, b := range map[string]string{
		"text":                     "garbage",
		"nothing":                  "",
		"other XML":                `<foo/>`,
		"a web page":               `<html><body><p>Not found</p></body></html>`,
		"RDF of another namespace": `<rdf:RDF xmlns:rdf="http://example.com/rdf#"><rdf:Description/></rdf:RDF>`,
	} {
		if m, err := ParsePacket([]byte(b)); err == nil {
			t.Errorf("%s: read as a packet: %+v", what, m)
		}
	}
	const rdf = `<rdf:RDF xmlns:rdf="http://www.w3.org/1999/02/22-rdf-syntax-ns#"><rdf:Description xmlns:xmp="http://ns.adobe.com/xap/1.0/" xmp:Label="Red"/></rdf:RDF>`
	for what, b := range map[string]string{
		"an empty xmpmeta":   `<x:xmpmeta xmlns:x="adobe:ns:meta/"/>`,
		"a bare RDF":         rdf,
		"an xmpmeta":         `<x:xmpmeta xmlns:x="adobe:ns:meta/">` + rdf + `</x:xmpmeta>`,
		"in an xpacket wrap": "<?xpacket begin=\"\" id=\"W5M0MpCehiHzreSzNTczkc9d\"?>\n<x:xmpmeta xmlns:x=\"adobe:ns:meta/\">" + rdf + "</x:xmpmeta>\n<?xpacket end=\"w\"?>",
	} {
		m, err := ParsePacket([]byte(b))
		if err != nil {
			t.Errorf("%s: %v", what, err)
		} else if what != "an empty xmpmeta" && m.Label != "Red" {
			t.Errorf("%s: read %+v", what, m)
		}
	}
}
