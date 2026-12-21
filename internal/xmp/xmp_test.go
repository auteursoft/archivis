package xmp

import (
	"bytes"
	"encoding/binary"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"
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
