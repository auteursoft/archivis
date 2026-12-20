package imageio

import (
	"errors"
	"io"
	"os"
)

// ReadOrientation reads a photo's Exif orientation (1 to 8) without
// decoding it: from a JPEG's Exif, the IFD0 of a TIFF-based raw file, or a
// CR3's metadata. A file of one of these kinds with no orientation recorded
// is upright (1). known is false for other kinds (HEIC, PNG, RAF, …), whose
// orientation is not read here.
func ReadOrientation(path string) (o int, known bool, err error) {
	f, err := os.Open(path)
	if err != nil {
		return 0, false, err
	}
	defer f.Close()
	st, err := f.Stat()
	if err != nil {
		return 0, false, err
	}
	size := st.Size()
	var head [16]byte
	if n, err := f.ReadAt(head[:], 0); n < len(head) {
		if errors.Is(err, io.EOF) {
			err = nil
		}
		return 0, false, err
	}
	var m Meta
	switch {
	case head[0] == 0xFF && head[1] == 0xD8:
		parseJPEGExif(f, 0, &m)
	case string(head[4:8]) == "ftyp" && string(head[8:12]) == "crx ":
		parseCR3Meta(f, size, &m)
	case string(head[:2]) == "II" || string(head[:2]) == "MM":
		t, ifd0, err := newTIFFReader(f, 0, size)
		if err != nil {
			return 0, false, nil
		}
		parseTIFFMeta(t, ifd0, &m)
	default:
		return 0, false, nil
	}
	if m.Orientation < 1 || m.Orientation > 8 {
		return 1, true, nil
	}
	return m.Orientation, true, nil
}
