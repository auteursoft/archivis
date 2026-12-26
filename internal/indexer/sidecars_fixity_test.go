package indexer

import (
	"context"
	"os"
	"testing"
)

// Sidecars written beside photos never make a photo look changed or
// corrupted to verify: only the photos' own files are read.
func TestVerifyAfterSidecarsWritten(t *testing.T) {
	r := newSidecarRig(t, map[string]string{"plain.jpg": "../imageio/testdata/astronaut.jpg"}, 300, 400)
	// catalogued with its real size, date and content, as the index does
	p := r.path("plain.jpg")
	fi, _ := os.Stat(p)
	fp, _ := Fingerprint(p, fi.Size())
	if _, err := r.st.DB.Exec(`UPDATE photos SET size = ?, mtime = ?, fingerprint = ? WHERE id = ?`, fi.Size(), fi.ModTime().Unix(), fp, r.ids["plain.jpg"]); err != nil {
		t.Fatal(err)
	}
	r.label("plain.jpg", "Bob", 1)
	if res := r.write(SidecarOptions{}); len(res.Written) != 1 || !regular(p+".xmp") {
		t.Fatalf("%+v", res)
	}
	res, err := Verify(context.Background(), r.st, VerifyOptions{})
	if err != nil || res.Checked != 1 || res.OK != 1 || len(res.Corrupt)+res.Changed+res.Missing+len(res.Unreadable) != 0 {
		t.Fatalf("after a sidecar was written: %+v %v", res, err)
	}
}
