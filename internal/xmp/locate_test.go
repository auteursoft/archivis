package xmp

import (
	"bytes"
	"encoding/binary"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"syscall"
	"testing"
)

// countingReader counts the bytes read through it.
type countingReader struct {
	r *bytes.Reader
	n int64
}

func (c *countingReader) ReadAt(p []byte, off int64) (int, error) {
	n, err := c.r.ReadAt(p, off)
	c.n += int64(n)
	return n, err
}

// decoy looks like a packet, in image data where none can be.
const decoy = `<x:xmpmeta xmlns:x="adobe:ns:meta/"><rdf:RDF xmlns:rdf="http://www.w3.org/1999/02/22-rdf-syntax-ns#">
<rdf:Description xmlns:dc="http://purl.org/dc/elements/1.1/" dc:format="decoy"><dc:title><rdf:Alt><rdf:li>decoy</rdf:li></rdf:Alt></dc:title>
</rdf:Description></rdf:RDF></x:xmpmeta>`

// jpegSegments builds a JPEG: SOI, the segments, then image data (with a
// packet-like decoy in it) and EOI.
func jpegSegments(segs ...[]byte) []byte {
	var b bytes.Buffer
	b.Write([]byte{0xFF, 0xD8})
	for _, s := range segs {
		b.Write(s)
	}
	b.Write([]byte{0xFF, 0xDA, 0, 2})
	b.Write(bytes.Repeat([]byte{0x55}, 3<<20))
	b.WriteString(decoy)
	b.Write([]byte{0xFF, 0xD9})
	return b.Bytes()
}

func segment(marker byte, payload []byte) []byte {
	var b bytes.Buffer
	b.Write([]byte{0xFF, marker})
	binary.Write(&b, binary.BigEndian, uint16(len(payload)+2))
	b.Write(payload)
	return b.Bytes()
}

// tiffWith builds a TIFF-style raw file with IFD0's entries, then far
// along (past image data) the bytes the last entry points at.
func tiffWith(bo binary.ByteOrder, tag, typ uint16, value []byte) []byte {
	var b bytes.Buffer
	if bo == binary.LittleEndian {
		b.WriteString("II")
	} else {
		b.WriteString("MM")
	}
	binary.Write(&b, bo, uint16(42))
	binary.Write(&b, bo, uint32(8))
	binary.Write(&b, bo, uint16(2)) // two entries: width, then tag
	binary.Write(&b, bo, []uint16{256, 3})
	binary.Write(&b, bo, uint32(1))
	binary.Write(&b, bo, uint32(4000))
	valueAt := uint32(8 + 2 + 2*12 + 4 + 3<<20)
	binary.Write(&b, bo, []uint16{tag, typ})
	binary.Write(&b, bo, uint32(len(value)))
	binary.Write(&b, bo, valueAt)
	binary.Write(&b, bo, uint32(0))
	b.Write(bytes.Repeat([]byte{0}, 3<<20-len(decoy)))
	b.WriteString(decoy) // in the image data, not where IFD0 says
	b.Write(value)
	return b.Bytes()
}

func TestLocate(t *testing.T) {
	exif := segment(0xE1, append([]byte("Exif\x00\x00"), bytes.Repeat([]byte{1}, 2000)...))
	withXMP := segment(0xE1, append([]byte(xmpAPP1), lightroom...))
	for _, c := range []struct {
		name  string
		file  []byte
		want  string // a substring of the packet; "" none
		known bool
	}{
		{"JPEG, XMP after EXIF", jpegSegments(segment(0xE0, []byte("JFIF\x00")), exif, withXMP), "Place de la République", true},
		{"JPEG, fill bytes", jpegSegments([]byte{0xFF, 0xFF}, withXMP), "Place de la République", true},
		{"JPEG without XMP: the decoy is not read", jpegSegments(exif), "", true},
		{"damaged JPEG", append([]byte{0xFF, 0xD8, 0x00, 0x00, 0, 0, 0, 0}, lightroom...), "", false},
		{"TIFF raw (II)", tiffWith(binary.LittleEndian, 700, 7, []byte(lightroom)), "Place de la République", true},
		{"TIFF raw (MM)", tiffWith(binary.BigEndian, 700, 1, []byte(darktable)), "night", true},
		{"TIFF raw without XMP", tiffWith(binary.LittleEndian, 305, 2, []byte("Camera 1.0\x00")), "", true},
		{"TIFF, XMP as text", tiffWith(binary.LittleEndian, 700, 2, []byte(lightroom+"\x00")), "Place de la République", true},
		{"TIFF, XMP of an odd type: the decoy is not read", tiffWith(binary.LittleEndian, 700, 3, []byte(lightroom)), "", true},
		{"TIFF, XMP too large: the decoy is not read", tiffWith(binary.LittleEndian, 700, 1, make([]byte, MaxScan+1)), "", true},
		{"TIFF cut short before its XMP: the decoy is not read", tiffWith(binary.LittleEndian, 700, 1, []byte(lightroom))[:3<<20+100], "", true},
		{"PNG", append([]byte("\x89PNG\r\n\x1a\n"), lightroom...), "", false},
		{"tiny", []byte{0xFF, 0xD8}, "", false},
	} {
		cr := &countingReader{r: bytes.NewReader(c.file)}
		p, known, err := locate(cr)
		if err != nil || known != c.known || (c.want == "") != (p == nil) || !strings.Contains(string(p), c.want) {
			t.Errorf("%s: known %v, %v, packet %.80q", c.name, known, err, p)
			continue
		}
		if strings.Contains(string(p), "decoy") {
			t.Errorf("%s: read the decoy", c.name)
		}
		if p != nil && (!bytes.HasPrefix(p, []byte("<x:xmpmeta")) || !bytes.HasSuffix(p, []byte("</x:xmpmeta>"))) {
			t.Errorf("%s: packet not trimmed: %.40q…", c.name, p)
		}
		if known && cr.n > 64<<10 {
			t.Errorf("%s: read %d bytes", c.name, cr.n)
		}
	}
}

// Read finds a raw file's XMP in IFD0, and scans formats it does not know
// (or a damaged JPEG) as before.
func TestReadLocatesOrScans(t *testing.T) {
	dir := t.TempDir()
	raw := filepath.Join(dir, "DSC_1.NEF")
	os.WriteFile(raw, tiffWith(binary.BigEndian, 700, 7, []byte(lightroom)), 0o644)
	m, _, err := Read(raw)
	if err != nil || m.Title != "Place de la République" || len(m.Sources) != 1 || m.Sources[0] != "embedded XMP" {
		t.Fatalf("raw: %+v %v", m, err)
	}
	png := filepath.Join(dir, "a.png")
	os.WriteFile(png, append([]byte("\x89PNG\r\n\x1a\n"), darktable...), 0o644)
	if m, _, _ := Read(png); m.Rating == nil || *m.Rating != -1 {
		t.Fatalf("png (scanned): %+v", m)
	}
	bad := filepath.Join(dir, "bad.jpg")
	os.WriteFile(bad, append([]byte{0xFF, 0xD8, 0x00, 0x00, 0, 0, 0, 0}, darktable...), 0o644)
	if m, _, _ := Read(bad); m.Rating == nil || *m.Rating != -1 {
		t.Fatalf("damaged jpeg (scanned): %+v", m)
	}
	clean := filepath.Join(dir, "clean.jpg")
	os.WriteFile(clean, jpegSegments(), 0o644)
	if m, _, _ := Read(clean); !m.Empty() {
		t.Fatalf("a JPEG without XMP read the decoy: %+v", m)
	}
}

// failingReader fails reads at or past from, as a bad sector does.
type failingReader struct {
	r    *bytes.Reader
	from int64
}

func (f *failingReader) ReadAt(p []byte, off int64) (int, error) {
	if off >= f.from {
		return 0, syscall.EIO
	}
	return f.r.ReadAt(p, off)
}

// A raw file whose image data holds something like a packet, and whose own
// XMP can't be used, has no embedded XMP; one whose XMP can't be read now
// is an error, so that what was read before is kept.
func TestReadNotFromImageData(t *testing.T) {
	odd := filepath.Join(t.TempDir(), "DSC_2.NEF")
	os.WriteFile(odd, tiffWith(binary.BigEndian, 700, 3, []byte(lightroom)), 0o644)
	if m, _, err := Read(odd); err != nil || !m.Empty() {
		t.Fatalf("read the image data as metadata: %+v %v", m, err)
	}
	b := tiffWith(binary.LittleEndian, 700, 1, []byte(lightroom))
	if p, _, err := locate(&failingReader{bytes.NewReader(b), 3 << 20}); !errors.Is(err, syscall.EIO) || p != nil {
		t.Fatalf("an XMP that can't be read: %.40q, %v", p, err)
	}
}
