package store

import (
	"fmt"
	"path/filepath"
	"reflect"
	"testing"
)

// Candidates are the photos with faces named by hand, and those Archivis
// wrote a sidecar for before (to take names out); auto-labels don't count.
func TestSidecarCandidates(t *testing.T) {
	st, err := Open(filepath.Join(t.TempDir(), "s.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer st.Close()
	var rs []*Result
	for i := 0; i < 4; i++ {
		p := fmt.Sprintf("/sc/%d.jpg", i)
		r := &Result{Photo: Photo{Path: p, Size: 1, MTime: 1, Fingerprint: p, Width: 400, Height: 300, Version: SchemaVersion}}
		for j := 0; j < 2; j++ {
			r.Faces = append(r.Faces, Face{Ordinal: j, X1: 0.1 * float64(j+1), Y1: 0.2, X2: 0.1*float64(j+1) + 0.05, Y2: 0.3, Embedding: []byte{1, 2}})
		}
		rs = append(rs, r)
	}
	if err := st.Save(rs); err != nil {
		t.Fatal(err)
	}
	faces := func(i int) []int64 {
		fs, _ := st.FacesForPhoto(rs[i].Photo.ID)
		var ids []int64
		for _, f := range fs {
			ids = append(ids, f.ID)
		}
		return ids
	}
	if _, err := st.LabelFaces("Ada", faces(0)); err != nil { // both of 0's faces
		t.Fatal(err)
	}
	bob, _ := st.EnsurePerson("Bob")
	if err := st.AssignFaces(bob, faces(1)[:1], "auto", map[int64]float32{faces(1)[0]: 0.9}); err != nil {
		t.Fatal(err)
	}
	if _, err := st.LabelFaces("Bob", faces(2)[1:]); err != nil {
		t.Fatal(err)
	}
	if err := st.RecordSidecar(rs[3].Photo.ID, "/sc/3.jpg.xmp", "d3", []string{"Cy"}); err != nil {
		t.Fatal(err)
	}
	cs, err := st.SidecarCandidates(0, 10)
	if err != nil {
		t.Fatal(err)
	}
	var got []string
	for _, c := range cs {
		var names []string
		for _, f := range c.Faces {
			names = append(names, fmt.Sprintf("%s@%.2f", f.Name, f.X1))
		}
		got = append(got, fmt.Sprintf("%s %dx%d %v %s/%s", c.Path, c.Width, c.Height, names, c.Sidecar, c.Digest))
	}
	want := []string{"/sc/0.jpg 400x300 [Ada@0.10 Ada@0.20] /", "/sc/2.jpg 400x300 [Bob@0.20] /", "/sc/3.jpg 400x300 [] /sc/3.jpg.xmp/d3"}
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("\n got %q\nwant %q", got, want)
	}
	if cs, _ := st.SidecarCandidates(rs[0].Photo.ID, 1); len(cs) != 1 || cs[0].ID != rs[2].Photo.ID {
		t.Fatalf("after the first, one: %+v", cs)
	}

	// recorded, replaced, read back, forgotten
	if err := st.RecordSidecar(rs[0].Photo.ID, "/sc/0.jpg.xmp", "d0", []string{"Ada"}); err != nil {
		t.Fatal(err)
	}
	if err := st.RecordSidecar(rs[0].Photo.ID, "/sc/0.jpg.xmp", "d0b", []string{"Ada", "Eve"}); err != nil {
		t.Fatal(err)
	}
	w, err := st.SidecarOf(rs[0].Photo.ID)
	if err != nil || w.Sidecar != "/sc/0.jpg.xmp" || !reflect.DeepEqual(w.Names, []string{"Ada", "Eve"}) || w.At == 0 {
		t.Fatalf("%+v %v", w, err)
	}
	if n, _ := st.SidecarsWritten(); n != 2 {
		t.Fatalf("written %d", n)
	}
	// every name kept, the file's: recorded (not tried again), but Archivis
	// wrote nothing there
	st.RecordSidecar(rs[2].Photo.ID, "/sc/2.jpg.xmp", "d2", nil)
	if n, _ := st.SidecarsWritten(); n != 2 {
		t.Fatalf("counted one Archivis wrote nothing into: %d", n)
	}
	st.RecordSidecar(rs[3].Photo.ID, "", "", nil)
	if w, err := st.SidecarOf(rs[3].Photo.ID); w != nil || err != nil {
		t.Fatalf("forgotten: %+v %v", w, err)
	}
	if err := st.RecordSidecar(99999, "/x.xmp", "d", nil); err != nil {
		t.Fatal(err)
	}
	if n, _ := st.SidecarsWritten(); n != 1 {
		t.Fatalf("recorded for a missing photo, or not forgotten: %d", n)
	}
	// a photo that goes takes its record with it
	st.DB.Exec(`DELETE FROM photos WHERE id = ?`, rs[0].Photo.ID)
	if n, _ := st.SidecarsWritten(); n != 0 {
		t.Fatalf("left behind: %d", n)
	}
}
