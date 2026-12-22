package xmp

import (
	"bytes"
	"encoding/binary"
	"io"
)

// xmpAPP1 starts a JPEG APP1 segment holding an XMP packet.
const xmpAPP1 = "http://ns.adobe.com/xap/1.0/\x00"

// locate reads the embedded XMP packet where a format keeps it, so as not
// to scan megabytes of image data for one: a JPEG's APP1 segments, before
// its image data, and the IFD0 of a TIFF or TIFF-based raw file (CR2, NEF,
// ARW, DNG, ORF, RW2, PEF: tag 700). known is false for other formats (and
// for a JPEG or TIFF too damaged to follow), which are scanned instead.
func locate(r io.ReaderAt) (packet []byte, known bool, err error) {
	var head [8]byte
	n, err := r.ReadAt(head[:], 0)
	if n < len(head) {
		if err == io.EOF {
			err = nil
		}
		return nil, false, err
	}
	switch {
	case head[0] == 0xFF && head[1] == 0xD8:
		return jpegXMP(r)
	case string(head[:2]) == "II" || string(head[:2]) == "MM":
		return tiffXMP(r, head)
	}
	return nil, false, nil
}

// jpegXMP walks a JPEG's segments up to its image data.
func jpegXMP(r io.ReaderAt) ([]byte, bool, error) {
	pos := int64(2)
	for range 4096 {
		var m [4]byte
		if n, _ := r.ReadAt(m[:], pos); n < 2 || m[0] != 0xFF {
			return nil, false, nil // damaged: scan
		}
		switch marker := m[1]; {
		case marker == 0xFF: // fill byte
			pos++
			continue
		case marker == 0xDA || marker == 0xD9: // image data, or the end: no XMP
			return nil, true, nil
		case marker == 0x01 || (marker >= 0xD0 && marker <= 0xD7): // no length
			pos += 2
			continue
		}
		length := int64(binary.BigEndian.Uint16(m[2:]))
		if length < 2 {
			return nil, false, nil
		}
		if m[1] == 0xE1 && length-2 > int64(len(xmpAPP1)) {
			seg := make([]byte, length-2)
			if _, err := r.ReadAt(seg, pos+4); err != nil {
				return nil, false, nil
			}
			if bytes.HasPrefix(seg, []byte(xmpAPP1)) {
				return trimPacket(seg[len(xmpAPP1):]), true, nil
			}
		}
		pos += 2 + length
	}
	return nil, false, nil
}

// tiffXMP reads tag 700 (XMP) of IFD0. known is false only if IFD0 can't be
// followed.
func tiffXMP(r io.ReaderAt, head [8]byte) ([]byte, bool, error) {
	var bo binary.ByteOrder = binary.LittleEndian
	if head[0] == 'M' {
		bo = binary.BigEndian
	}
	// 42, or the magics of ORF (IIRO, MMOR) and RW2
	if magic := bo.Uint16(head[2:4]); magic != 42 && magic != 0x4F52 && magic != 0x5352 && magic != 0x55 {
		return nil, false, nil
	}
	off := int64(bo.Uint32(head[4:8]))
	var nb [2]byte
	if _, err := r.ReadAt(nb[:], off); err != nil {
		return nil, false, nil
	}
	count := int(bo.Uint16(nb[:]))
	if count == 0 || count > 1000 {
		return nil, false, nil
	}
	entries := make([]byte, count*12)
	if _, err := r.ReadAt(entries, off+2); err != nil {
		return nil, false, nil
	}
	for i := 0; i < count; i++ {
		e := entries[i*12 : i*12+12]
		if bo.Uint16(e[0:2]) != 700 {
			continue
		}
		// the file says where its XMP is: one that can't be used there is
		// none, not a reason to look through the image data, where what
		// is like a packet is not one. It is bytes (BYTE or UNDEFINED, or
		// from some programs ASCII or SBYTE), so size is in bytes
		typ, size := bo.Uint16(e[2:4]), int64(bo.Uint32(e[4:8]))
		if (typ != 1 && typ != 2 && typ != 6 && typ != 7) || size <= 4 || size > MaxScan {
			return nil, true, nil
		}
		b := make([]byte, size)
		switch _, err := r.ReadAt(b, int64(bo.Uint32(e[8:12]))); {
		case err == io.EOF: // the file is cut short
			return nil, true, nil
		case err != nil: // not known to have none
			return nil, true, err
		}
		return trimPacket(bytes.TrimRight(b, "\x00")), true, nil
	}
	return nil, true, nil
}

// trimPacket keeps the x:xmpmeta element of a packet, if it has one.
func trimPacket(b []byte) []byte {
	if p, _ := FindPacket(bytes.NewReader(b), int64(len(b))); p != nil {
		return p
	}
	return b
}
