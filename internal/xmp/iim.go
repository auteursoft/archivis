package xmp

import (
	"bufio"
	"bytes"
	"encoding/binary"
	"io"
	"strings"
	"unicode/utf8"
)

// ReadIIM reads the IPTC-IIM record a JPEG carries in its Photoshop (APP13)
// segment: what older tools and Photo Mechanic write, often beside XMP.
// Data that ends early (a file cut short) is read as far as it goes; a read
// that fails is an error, not a JPEG without the record.
func ReadIIM(r io.Reader) (Meta, error) {
	var m Meta
	br := bufio.NewReader(r)
	var soi [2]byte
	if _, err := io.ReadFull(br, soi[:]); err != nil && !ended(err) {
		return m, err
	} else if err != nil || soi != [2]byte{0xFF, 0xD8} {
		return m, ErrNotJPEG
	}
	// failed is nil for an error that is the data's end
	failed := func(err error) error {
		if ended(err) {
			return nil
		}
		return err
	}
	for {
		b, err := br.ReadByte()
		if err != nil {
			return m, failed(err)
		}
		if b != 0xFF {
			continue
		}
		marker, err := br.ReadByte()
		if err != nil {
			return m, failed(err)
		}
		switch {
		case marker == 0xFF || marker == 0x00 || (marker >= 0xD0 && marker <= 0xD7):
			continue
		case marker == 0xDA || marker == 0xD9: // image data: no more metadata
			return m, nil
		}
		var lb [2]byte
		if _, err := io.ReadFull(br, lb[:]); err != nil {
			return m, failed(err)
		}
		n := int(binary.BigEndian.Uint16(lb[:])) - 2
		if n < 0 {
			return m, nil
		}
		if marker != 0xED {
			if _, err := br.Discard(n); err != nil {
				return m, failed(err)
			}
			continue
		}
		seg := make([]byte, n)
		if _, err := io.ReadFull(br, seg); err != nil {
			return m, failed(err)
		}
		if iim := photoshopIPTC(seg); iim != nil {
			parseIIM(iim, &m)
		}
	}
}

// ended reports whether a read error is the end of the data, not a failure
// to read it.
func ended(err error) bool { return err == io.EOF || err == io.ErrUnexpectedEOF }

// photoshopIPTC is the IPTC-NAA resource (0x0404) of a Photoshop APP13
// segment, or nil.
func photoshopIPTC(seg []byte) []byte {
	const hdr = "Photoshop 3.0\x00"
	if !bytes.HasPrefix(seg, []byte(hdr)) {
		return nil
	}
	b := seg[len(hdr):]
	for len(b) >= 12 && string(b[:4]) == "8BIM" {
		id := binary.BigEndian.Uint16(b[4:6])
		nl := int(b[6])
		off := 7 + nl
		if off%2 == 1 {
			off++
		}
		if len(b) < off+4 {
			return nil
		}
		size := int(binary.BigEndian.Uint32(b[off : off+4]))
		off += 4
		if size < 0 || len(b) < off+size {
			return nil
		}
		if id == 0x0404 {
			return b[off : off+size]
		}
		off += size
		if off%2 == 1 {
			off++
		}
		if off > len(b) {
			return nil
		}
		b = b[off:]
	}
	return nil
}

// parseIIM reads the datasets of record 2 that describe the photo.
func parseIIM(b []byte, m *Meta) {
	utf8Declared := false
	type ds struct {
		rec, num byte
		val      []byte
	}
	var all []ds
	for len(b) >= 5 && b[0] == 0x1C {
		rec, num := b[1], b[2]
		size := int(binary.BigEndian.Uint16(b[3:5]))
		off := 5
		if size&0x8000 != 0 { // extended length
			n := size & 0x7FFF
			if n > 4 || len(b) < 5+n {
				return
			}
			size = 0
			for _, x := range b[5 : 5+n] {
				size = size<<8 | int(x)
			}
			off += n
		}
		if len(b) < off+size {
			return
		}
		all = append(all, ds{rec, num, b[off : off+size]})
		if rec == 1 && num == 90 && bytes.Equal(b[off:off+size], []byte("\x1b%G")) {
			utf8Declared = true
		}
		b = b[off+size:]
	}
	text := func(v []byte) string {
		if utf8Declared || utf8.Valid(v) {
			return strings.TrimSpace(string(v))
		}
		r := make([]rune, len(v)) // Latin-1
		for i, c := range v {
			r[i] = rune(c)
		}
		return strings.TrimSpace(string(r))
	}
	for _, d := range all {
		if d.rec != 2 {
			continue
		}
		v := text(d.val)
		if v == "" {
			continue
		}
		switch d.num {
		case 5:
			m.Title = v
		case 25:
			m.Keywords = append(m.Keywords, v)
		case 80:
			m.Creator = append(m.Creator, v)
		case 90:
			m.City = v
		case 92:
			m.Location = v
		case 95:
			m.State = v
		case 101:
			m.Country = v
		case 105:
			m.Headline = v
		case 120:
			m.Caption = v
		}
	}
	m.Keywords = dedupe(m.Keywords)
}
