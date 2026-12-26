package imageio

import (
	"os"
	"path/filepath"
	"testing"
)

func TestReadOrientation(t *testing.T) {
	for _, c := range []struct {
		file  string
		o     int
		known bool
	}{
		{"testdata/orient6.jpg", 6, true},
		{"testdata/astronaut.jpg", 1, true},
		{"testdata/astro_224_bicubic.png", 0, false},
	} {
		o, known, err := ReadOrientation(c.file)
		if err != nil || o != c.o || known != c.known {
			t.Errorf("%s: %d %v %v", c.file, o, known, err)
		}
	}
	tiny := filepath.Join(t.TempDir(), "tiny.jpg")
	os.WriteFile(tiny, []byte{0xFF, 0xD8}, 0o644)
	if _, known, err := ReadOrientation(tiny); known || err != nil {
		t.Errorf("tiny: %v %v", known, err)
	}
	if _, _, err := ReadOrientation(filepath.Join(t.TempDir(), "none.jpg")); err == nil {
		t.Error("a missing file")
	}
}
