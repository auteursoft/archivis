package indexer

import (
	"context"
	"errors"
	"fmt"
	"math"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"syscall"
	"testing"
	"time"

	"github.com/auteursoft/archivis/internal/imageio"
	"github.com/auteursoft/archivis/internal/store"
	"github.com/auteursoft/archivis/internal/xmp"
)

// toStored undoes imageio.Orient: a pixel marked on a photo as stored,
// found where Orient shows it, is turned back to where it was.
func TestToStoredUndoesOrient(t *testing.T) {
	const w, h, px, py = 40, 30, 5, 7
	m := imageio.NewRGB(w, h)
	m.Pix[(py*w+px)*3] = 255
	for o := 1; o <= 8; o++ {
		out := imageio.Orient(m, o)
		sx, sy := -1, -1
		for y := 0; y < out.H; y++ {
			for x := 0; x < out.W; x++ {
				if out.Pix[(y*out.W+x)*3] == 255 {
					sx, sy = x, y
				}
			}
		}
		shown := xmp.Box{X: float64(sx) / float64(out.W), Y: float64(sy) / float64(out.H), W: 1 / float64(out.W), H: 1 / float64(out.H)}
		got := toStored(shown, o)
		want := xmp.Box{X: px / float64(w), Y: py / float64(h), W: 1.0 / w, H: 1.0 / h}
		for _, d := range []float64{got.X - want.X, got.Y - want.Y, got.W - want.W, got.H - want.H} {
			if math.Abs(d) > 1e-9 {
				t.Errorf("orientation %d: %+v, want %+v", o, got, want)
				break
			}
		}
	}
}

func TestSidecarFor(t *testing.T) {
	dir := t.TempDir()
	touch := func(names ...string) {
		for _, n := range names {
			os.WriteFile(filepath.Join(dir, n), []byte("x"), 0o644)
		}
	}
	touch("A.CR2", "B.JPG", "C.CR2", "C.JPG", "D.JPG", "D.JPG.xmp", "E.jpg", "E.xmp", "F.jpg", "F.NEF", "F.xmp",
		"G.CR2", "G.DNG", "H[1].jpg", "H[1].NEF", "I.heic", "I.XMP", "J.JPG", "j.jpg.xmp", "K.jpg", "k.cr2",
		"L.jpg", "L.png", "L.xmp", "M.NEF", "M.NEF.jpg", "M.NEF.xmp", "N.NEF", "N.NEF.dng", "O.tif", "O.HEIC", "O.XMP",
		"P.jpg", "P.txt", "P.xmp", "Q.CR2", "Q.xmp", "Q.jpg", "Q.png")
	// a disk that finds a file under any case (macOS, Windows) finds
	// j.jpg.xmp as J.JPG.xmp, as the reader does; another does not
	jSidecar := "J.JPG.xmp"
	if _, err := os.Lstat(filepath.Join(dir, "j.JPG.XMP")); err == nil {
		jSidecar = "j.jpg.xmp"
	}
	for photo, want := range map[string]string{
		"A.CR2":    "A.xmp",        // a raw file: NAME.xmp, as Lightroom names it
		"B.JPG":    "B.JPG.xmp",    // others: NAME.EXT.xmp
		"C.CR2":    "C.xmp",        // the raw file of a pair has NAME.xmp
		"C.JPG":    "C.JPG.xmp",    // and its JPEG leaves it be
		"D.JPG":    "D.JPG.xmp",    // the one it has
		"E.jpg":    "E.xmp",        // the one it has
		"F.jpg":    "F.jpg.xmp",    // not the raw file's
		"F.NEF":    "F.xmp",        // its own
		"G.CR2":    "G.CR2.xmp",    // two raw files can't share one
		"H[1].jpg": "H[1].jpg.xmp", // a name with brackets still sees its pair
		"I.heic":   "I.XMP",        // by its name on disk
		"J.JPG":    jSidecar,       // as the reader finds it: in any case where the disk finds it so
		"K.jpg":    "K.jpg.xmp",    // a raw file of its name in another case
		// one sidecar is never two photos': NAME.xmp is not written for
		// either of two that would share it
		"L.jpg":     "L.jpg.xmp",
		"L.png":     "L.png.xmp",
		"O.tif":     "O.tif.xmp",
		"O.HEIC":    "O.HEIC.xmp",
		"M.NEF":     "M.NEF.xmp",     // its own
		"M.NEF.jpg": "M.NEF.jpg.xmp", // M.NEF.xmp is the raw file's own, not this one's NAME.xmp
		"N.NEF":     "N.xmp",
		"N.NEF.dng": "N.NEF.dng.xmp", // a raw file's NAME.xmp would be N.NEF's own
		"P.jpg":     "P.xmp",         // a file that is no photo shares nothing
		"Q.CR2":     "Q.xmp",         // the one raw file of its name has NAME.xmp, whatever else has the name
		"Q.jpg":     "Q.jpg.xmp",
		"Q.png":     "Q.png.xmp",
	} {
		var f folder
		if got := sidecarFor(filepath.Join(dir, photo), &f); got != filepath.Join(dir, want) {
			t.Errorf("%s: %s, want %s", photo, filepath.Base(got), want)
		}
	}
}

type sidecarRig struct {
	t    *testing.T
	st   *store.Store
	root string
	ids  map[string]int64
}

// newSidecarRig catalogues files (copied from testdata) with two faces
// each, as shown on a photo of the given size.
func newSidecarRig(t *testing.T, files map[string]string, w, h int) *sidecarRig {
	st, err := store.Open(filepath.Join(t.TempDir(), "c.db"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { st.Close() })
	r := &sidecarRig{t: t, st: st, root: t.TempDir(), ids: map[string]int64{}}
	var rs []*store.Result
	for name, src := range files {
		p := filepath.Join(r.root, filepath.FromSlash(name))
		os.MkdirAll(filepath.Dir(p), 0o755)
		if b, err := os.ReadFile(src); err == nil {
			os.WriteFile(p, b, 0o644)
		}
		res := &store.Result{Photo: store.Photo{Path: p, Size: 1, MTime: 1, Fingerprint: p, Width: w, Height: h, Version: store.SchemaVersion}}
		res.Faces = []store.Face{{Ordinal: 0, X1: 0.5, Y1: 0.1, X2: 0.8, Y2: 0.3, Embedding: []byte{1}}, {Ordinal: 1, X1: 0.1, Y1: 0.6, X2: 0.2, Y2: 0.7, Embedding: []byte{1}}}
		rs = append(rs, res)
	}
	if err := st.Save(rs); err != nil {
		t.Fatal(err)
	}
	for _, res := range rs {
		rel, _ := filepath.Rel(r.root, res.Photo.Path)
		r.ids[filepath.ToSlash(rel)] = res.Photo.ID
	}
	return r
}

func (r *sidecarRig) faces(name string) []int64 {
	fs, _ := r.st.FacesForPhoto(r.ids[name])
	var ids []int64
	for _, f := range fs {
		ids = append(ids, f.ID)
	}
	return ids
}

func (r *sidecarRig) label(name, person string, face int) {
	r.t.Helper()
	if _, err := r.st.LabelFaces(person, r.faces(name)[face:face+1]); err != nil {
		r.t.Fatal(err)
	}
}

func (r *sidecarRig) write(o SidecarOptions) SidecarResult {
	r.t.Helper()
	res, err := WriteSidecars(context.Background(), r.st, o)
	if err != nil {
		r.t.Fatal(err)
	}
	return res
}

// readLater reads the photo's metadata as the next index does, a while
// after its sidecar was written: its date can be trusted by then.
func (r *sidecarRig) readLater(name string) {
	r.t.Helper()
	was := now
	now = func() time.Time { return time.Now().Add(time.Minute) }
	defer func() { now = was }()
	m, err := ReadFileMeta(r.path(name))
	if err != nil {
		r.t.Fatal(err)
	}
	if err := r.st.SetFileMeta(r.ids[name], m); err != nil {
		r.t.Fatal(err)
	}
}

func (r *sidecarRig) path(name string) string { return filepath.Join(r.root, filepath.FromSlash(name)) }

func read(t *testing.T, p string) string {
	t.Helper()
	b, err := os.ReadFile(p)
	if err != nil {
		t.Fatal(err)
	}
	return string(b)
}

func TestWriteSidecars(t *testing.T) {
	r := newSidecarRig(t, map[string]string{"turned.jpg": "../imageio/testdata/orient6.jpg", "plain.jpg": "../imageio/testdata/astronaut.jpg",
		"auto.jpg": "../imageio/testdata/coffee.jpg"}, 300, 400)
	r.label("turned.jpg", "Ada", 0)
	r.label("plain.jpg", "Bob", 1)
	bob, _ := r.st.EnsurePerson("Bob")
	r.st.AssignFaces(bob, r.faces("auto.jpg")[:1], "auto", nil) // a guess: not written

	// a dry run writes and records nothing
	res := r.write(SidecarOptions{DryRun: true})
	if len(res.Written) != 2 || regular(r.path("turned.jpg.xmp")) {
		t.Fatalf("dry: %+v", res)
	}
	if n, _ := r.st.SidecarsWritten(); n != 0 {
		t.Fatal("a dry run recorded")
	}

	res = r.write(SidecarOptions{})
	if len(res.Written) != 2 || res.Unchanged != 0 || len(res.Failed) != 0 || len(res.Skipped) != 0 {
		t.Fatalf("%+v", res)
	}
	turned := read(t, r.path("turned.jpg.xmp"))
	// orient6.jpg is turned a quarter: the face (0.5,0.1)-(0.8,0.3) as shown
	// is (0.1,0.2)-(0.3,0.5) as stored, on the stored 400x300
	for _, want := range []string{"<mwg-rs:Name>Ada</mwg-rs:Name>", `stArea:x="0.2" stArea:y="0.35" stArea:w="0.2" stArea:h="0.3"`, `stDim:w="400" stDim:h="300"`, "<rdf:li>Ada</rdf:li>"} {
		if !strings.Contains(turned, want) {
			t.Errorf("turned.jpg.xmp lacks %q:\n%s", want, turned)
		}
	}
	if plain := read(t, r.path("plain.jpg.xmp")); !strings.Contains(plain, "<mwg-rs:Name>Bob</mwg-rs:Name>") || !strings.Contains(plain, `stArea:x="0.15" stArea:y="0.65"`) || !strings.Contains(plain, `stDim:w="300" stDim:h="400"`) {
		t.Errorf("plain.jpg.xmp:\n%s", plain)
	}
	if regular(r.path("auto.jpg.xmp")) {
		t.Error("an auto-label written")
	}
	w, _ := r.st.SidecarOf(r.ids["turned.jpg"])
	if w == nil || w.Sidecar != r.path("turned.jpg.xmp") || len(w.Names) != 1 || w.Names[0] != "Ada" {
		t.Fatalf("recorded %+v", w)
	}
	// what the file says is noted with the sidecar as it is now: the next
	// index reads it once more (just written, its date is not yet to be
	// trusted), and then no more; Archivis's names aren't the file's
	r.readLater("turned.jpg")
	k, _ := r.st.Lookup(r.path("turned.jpg"))
	if metaStale(r.path("turned.jpg"), k) {
		t.Fatal("every index would read the sidecar again")
	}
	if m, _ := r.st.FileMetaOf(r.ids["turned.jpg"]); m == nil || !m.Empty() {
		t.Fatalf("Archivis's names read as the file's: %+v", m)
	}

	// unchanged names: nothing written
	fi, _ := os.Stat(r.path("turned.jpg.xmp"))
	if res := r.write(SidecarOptions{}); len(res.Written) != 0 || res.Unchanged != 2 {
		t.Fatalf("again: %+v", res)
	}
	if fi2, _ := os.Stat(r.path("turned.jpg.xmp")); !fi2.ModTime().Equal(fi.ModTime()) {
		t.Fatal("rewritten unchanged")
	}

	// renamed, and a second face named: written again
	id, _ := r.st.EnsurePerson("Ada")
	if err := r.st.RenamePerson(id, "Ada Lovelace"); err != nil {
		t.Fatal(err)
	}
	r.label("turned.jpg", "Bob", 1)
	if res := r.write(SidecarOptions{}); len(res.Written) != 1 {
		t.Fatalf("renamed: %+v", res)
	}
	turned = read(t, r.path("turned.jpg.xmp"))
	if !strings.Contains(turned, "<mwg-rs:Name>Ada Lovelace</mwg-rs:Name>") || !strings.Contains(turned, "<mwg-rs:Name>Bob</mwg-rs:Name>") || strings.Contains(turned, "<rdf:li>Ada</rdf:li>") {
		t.Fatalf("renamed:\n%s", turned)
	}

	// unnamed in Archivis: its names go, and the sidecar it made with them
	if err := r.st.UnassignFaces(r.faces("plain.jpg")); err != nil {
		t.Fatal(err)
	}
	if res := r.write(SidecarOptions{}); len(res.Written) != 1 || regular(r.path("plain.jpg.xmp")) {
		t.Fatalf("unnamed: %+v, sidecar there %v", res, regular(r.path("plain.jpg.xmp")))
	}
	if w, _ := r.st.SidecarOf(r.ids["plain.jpg"]); w != nil {
		t.Fatalf("still recorded: %+v", w)
	}

	// remove takes every name out
	if res := r.write(SidecarOptions{Remove: true}); len(res.Written) != 1 || regular(r.path("turned.jpg.xmp")) {
		t.Fatalf("remove: %+v", res)
	}
	if n, _ := r.st.SidecarsWritten(); n != 0 {
		t.Fatalf("%d still recorded", n)
	}
}

// A sidecar someone else wrote is kept, names and all; where it names the
// face already, its name stands, and the photo is not written again.
func TestWriteSidecarsKeepsTheirs(t *testing.T) {
	r := newSidecarRig(t, map[string]string{"a.jpg": "../imageio/testdata/astronaut.jpg"}, 300, 400)
	theirs := `<x:xmpmeta xmlns:x="adobe:ns:meta/"><rdf:RDF xmlns:rdf="http://www.w3.org/1999/02/22-rdf-syntax-ns#">
<rdf:Description rdf:about="" xmlns:dc="http://purl.org/dc/elements/1.1/" xmlns:mwg-rs="http://www.metadataworkinggroup.com/schemas/regions/" xmlns:stArea="http://ns.adobe.com/xmp/sType/Area#">
 <dc:title><rdf:Alt><rdf:li xml:lang="x-default">Moon</rdf:li></rdf:Alt></dc:title>
 <mwg-rs:Regions rdf:parseType="Resource"><mwg-rs:RegionList><rdf:Bag><rdf:li rdf:parseType="Resource"><mwg-rs:Name>Buzz</mwg-rs:Name><mwg-rs:Type>Face</mwg-rs:Type>
  <mwg-rs:Area stArea:x="0.65" stArea:y="0.2" stArea:w="0.3" stArea:h="0.2" stArea:unit="normalized"/></rdf:li></rdf:Bag></mwg-rs:RegionList></mwg-rs:Regions>
</rdf:Description></rdf:RDF></x:xmpmeta>`
	side := r.path("a.xmp")
	os.WriteFile(side, []byte(theirs), 0o600)
	r.label("a.jpg", "Neil", 0) // Buzz's face, says the file
	res := r.write(SidecarOptions{})
	if len(res.Written) != 0 || len(res.Kept) != 1 || !strings.Contains(res.Kept[0].Why, `"Neil" is not written: a.xmp names that face`) {
		t.Fatalf("%+v", res)
	}
	if read(t, side) != theirs {
		t.Fatal("their sidecar changed")
	}
	r.label("a.jpg", "Mike", 1)
	if res := r.write(SidecarOptions{}); len(res.Written) != 1 {
		t.Fatalf("%+v", res)
	}
	after := read(t, side)
	if !strings.Contains(after, "<mwg-rs:Name>Mike</mwg-rs:Name>") || !strings.Contains(after, "<mwg-rs:Name>Buzz</mwg-rs:Name>") || strings.Contains(after, "Neil") {
		t.Fatalf("%s", after)
	}
	if fi, _ := os.Stat(side); runtime.GOOS != "windows" && fi.Mode().Perm() != 0o600 { // Windows has no such permissions
		t.Fatalf("permissions %v", fi.Mode().Perm())
	}
	if m, _ := r.st.FileMetaOf(r.ids["a.jpg"]); m == nil || m.Title != "Moon" || len(m.People) != 1 || m.People[0].Name != "Buzz" {
		t.Fatalf("what the file says: %+v", m)
	}
	// remove leaves their sidecar as it was
	if res := r.write(SidecarOptions{Remove: true}); len(res.Written) != 1 || read(t, side) == after {
		t.Fatalf("%+v", res)
	}
	if got := read(t, side); strings.Contains(got, "Mike") || !strings.Contains(got, "Buzz") || !regular(side) {
		t.Fatalf("%s", got)
	}
}

// Photos whose files are not there, are inside an app's library, or have
// a sidecar Archivis can't read or is not a file, are left alone and said.
func TestWriteSidecarsLeavesAlone(t *testing.T) {
	r := newSidecarRig(t, map[string]string{"gone.jpg": "nowhere.jpg", "Lib.photoslibrary/originals/x.jpg": "../imageio/testdata/astronaut.jpg",
		"bad.jpg": "../imageio/testdata/astronaut.jpg", "link.jpg": "../imageio/testdata/astronaut.jpg", "late.jpg": "../imageio/testdata/astronaut.jpg"}, 300, 400)
	for name := range r.ids {
		r.label(name, "Ada", 0)
	}
	os.WriteFile(r.path("bad.jpg.xmp"), []byte("<not xml"), 0o644)
	if err := os.Symlink(r.path("bad.jpg.xmp"), r.path("link.jpg.xmp")); err != nil {
		t.Skipf("no symlinks: %v", err)
	}
	if res := r.write(SidecarOptions{Deadline: time.Now().Add(-time.Second)}); len(res.Written)+res.Unchanged+len(res.Skipped)+len(res.Failed) != 0 {
		t.Fatalf("past its deadline: %+v", res)
	}
	res := r.write(SidecarOptions{})
	why := map[string]string{}
	for _, n := range append(res.Skipped, res.Failed...) {
		rel, _ := filepath.Rel(r.root, n.Path)
		why[filepath.ToSlash(rel)] = n.Why
	}
	for name, want := range map[string]string{"gone.jpg": "its file is not there", "Lib.photoslibrary/originals/x.jpg": "inside a photo app's library",
		"bad.jpg": "can't be read as XMP", "link.jpg": "not a regular file"} {
		if !strings.Contains(why[name], want) {
			t.Errorf("%s: %q, want %q", name, why[name], want)
		}
	}
	if len(res.Skipped) != 2 || len(res.Failed) != 2 || len(res.Written) != 1 {
		t.Fatalf("%+v", res)
	}
	if read(t, r.path("bad.jpg.xmp")) != "<not xml" || regular(r.path("gone.jpg.xmp")) || regular(r.path("Lib.photoslibrary/originals/x.jpg.xmp")) {
		t.Fatal("touched what it left alone")
	}
	// a failed photo is tried again next time
	if res := r.write(SidecarOptions{}); len(res.Failed) != 2 {
		t.Fatalf("again: %+v", res)
	}
}

// A sidecar that changes, or appears, between reading and writing is not
// written over.
func TestWriteOverRefusesAChangedFile(t *testing.T) {
	dir := t.TempDir()
	p := filepath.Join(dir, "a.xmp")
	os.WriteFile(p, []byte("old"), 0o644)
	was, _ := os.Stat(p)
	os.WriteFile(p, []byte("theirs, newer"), 0o644)
	if err := writeOver(p, []byte("mine"), was, []byte("old"), 0o644); err == nil || read(t, p) != "theirs, newer" {
		t.Fatalf("%v %q", err, read(t, p))
	}
	// changed with its size and date kept, as an editor or a sync can
	r := filepath.Join(dir, "r.xmp")
	os.WriteFile(r, []byte("abc"), 0o644)
	rWas, _ := os.Stat(r)
	os.WriteFile(r, []byte("xyz"), 0o644)
	os.Chtimes(r, rWas.ModTime(), rWas.ModTime())
	if err := writeOver(r, []byte("mine"), rWas, []byte("abc"), 0o644); err == nil || read(t, r) != "xyz" {
		t.Fatalf("same size and date, other bytes: %v %q", err, read(t, r))
	}
	if err := removeAsRead(r, rWas, []byte("abc")); err == nil || read(t, r) != "xyz" {
		t.Fatalf("removed though changed: %v", err)
	}
	if err := removeAsRead(r, rWas, []byte("xyz")); err != nil || regular(r) {
		t.Fatalf("not removed as read: %v", err)
	}
	q := filepath.Join(dir, "b.xmp")
	os.WriteFile(q, []byte("appeared"), 0o644)
	if err := writeOver(q, []byte("mine"), nil, nil, 0o644); err == nil || read(t, q) != "appeared" {
		t.Fatalf("%v", err)
	}
	if err := writeOver(filepath.Join(dir, "c.xmp"), []byte("mine"), nil, nil, 0o644); err != nil || read(t, filepath.Join(dir, "c.xmp")) != "mine" {
		t.Fatal(err)
	}
	if left, _ := filepath.Glob(filepath.Join(dir, ".*archivis*")); len(left) != 0 {
		t.Fatalf("left behind: %v", left)
	}
}

// A photo whose orientation isn't known is written as shown, with the shown
// dimensions; one turned a quarter has its stored dimensions swapped.
func TestSidecarNames(t *testing.T) {
	c := store.SidecarPhoto{Width: 300, Height: 400, Faces: []store.SidecarFace{{Name: "Ada", X1: 0.5, Y1: 0.1, X2: 0.8, Y2: 0.3}}}
	n, d := sidecarNames(c, 6, false)
	if n.Stored != n.Shown || n.Faces[0].Stored != n.Faces[0].Shown || d == "" {
		t.Fatalf("not known: %+v", n)
	}
	n6, d6 := sidecarNames(c, 6, true)
	if n6.Stored != [2]int{400, 300} || n6.Faces[0].Stored == n6.Faces[0].Shown || d6 == d {
		t.Fatalf("turned: %+v", n6)
	}
	if _, d := sidecarNames(store.SidecarPhoto{Width: 1, Height: 1}, 1, true); d != "" {
		t.Fatal("no faces, a digest")
	}
	// the digest follows a face as exactly as it is written (to a
	// millionth of the photo): one moved by less than a ten-thousandth is
	// written again
	moved := c
	moved.Faces = []store.SidecarFace{{Name: "Ada", X1: 0.50004, Y1: 0.1, X2: 0.8, Y2: 0.3}}
	nm, dm := sidecarNames(moved, 6, false)
	if nm.Faces[0].Stored == n.Faces[0].Stored || dm == d {
		t.Fatalf("a face moved a little has the digest it had: %s", dm)
	}
}

// Naming someone in the JPEG of a raw and JPEG pair writes the JPEG's own
// sidecar, and what the raw file's (shared) sidecar says still shows for
// the JPEG.
func TestWriteSidecarsKeepsThePairsDescription(t *testing.T) {
	r := newSidecarRig(t, map[string]string{"IMG_0001.JPG": "../imageio/testdata/astronaut.jpg"}, 300, 400)
	os.WriteFile(r.path("IMG_0001.CR2"), []byte("raw"), 0o644)
	shared := `<x:xmpmeta xmlns:x="adobe:ns:meta/"><rdf:RDF xmlns:rdf="http://www.w3.org/1999/02/22-rdf-syntax-ns#">
<rdf:Description rdf:about="" xmlns:dc="http://purl.org/dc/elements/1.1/"><dc:title><rdf:Alt><rdf:li xml:lang="x-default">Moon walk</rdf:li></rdf:Alt></dc:title>
<dc:subject><rdf:Bag><rdf:li>space</rdf:li></rdf:Bag></dc:subject></rdf:Description></rdf:RDF></x:xmpmeta>`
	os.WriteFile(r.path("IMG_0001.xmp"), []byte(shared), 0o644)
	r.label("IMG_0001.JPG", "Buzz", 0)
	if res := r.write(SidecarOptions{}); len(res.Written) != 1 || res.Written[0] != r.path("IMG_0001.JPG.xmp") {
		t.Fatalf("%+v", res)
	}
	if read(t, r.path("IMG_0001.xmp")) != shared {
		t.Fatal("the raw file's sidecar changed")
	}
	m, _ := r.st.FileMetaOf(r.ids["IMG_0001.JPG"])
	if m == nil || m.Title != "Moon walk" || len(m.Keywords) != 1 || m.Keywords[0] != "space" {
		t.Fatalf("what the shared sidecar says is gone: %+v", m)
	}
	r.readLater("IMG_0001.JPG")
	k, _ := r.st.Lookup(r.path("IMG_0001.JPG"))
	if metaStale(r.path("IMG_0001.JPG"), k) {
		t.Fatal("every index would read it again")
	}
	if m, _ := r.st.FileMetaOf(r.ids["IMG_0001.JPG"]); m == nil || m.Title != "Moon walk" {
		t.Fatalf("read again, what the shared sidecar says is gone: %+v", m)
	}
}

// A sidecar written before, and since deleted or left behind (the photo
// moved), is not taken for up to date because the names are as they were:
// they are written again beside the photo, and what is recorded follows.
func TestWriteSidecarsWhenTheSidecarHasGone(t *testing.T) {
	r := newSidecarRig(t, map[string]string{"a.jpg": "../imageio/testdata/astronaut.jpg"}, 300, 400)
	r.label("a.jpg", "Ada", 0)
	if res := r.write(SidecarOptions{}); len(res.Written) != 1 {
		t.Fatalf("%+v", res)
	}
	if res := r.write(SidecarOptions{}); res.Unchanged != 1 || len(res.Written) != 0 {
		t.Fatalf("again: %+v", res)
	}
	os.Remove(r.path("a.jpg.xmp"))
	if res := r.write(SidecarOptions{}); len(res.Written) != 1 || res.Unchanged != 0 || !strings.Contains(read(t, r.path("a.jpg.xmp")), "Ada") {
		t.Fatalf("deleted: %+v", res)
	}
	// the photo moved to another folder, its sidecar left where it was
	moved := r.path("sub/a.jpg")
	os.MkdirAll(filepath.Dir(moved), 0o755)
	os.Rename(r.path("a.jpg"), moved)
	if _, err := r.st.DB.Exec(`UPDATE photos SET path = ? WHERE id = ?`, moved, r.ids["a.jpg"]); err != nil {
		t.Fatal(err)
	}
	if res := r.write(SidecarOptions{}); len(res.Written) != 1 || res.Unchanged != 0 || !strings.Contains(read(t, moved+".xmp"), "Ada") {
		t.Fatalf("moved: %+v", res)
	}
	if w, _ := r.st.SidecarOf(r.ids["a.jpg"]); w == nil || w.Sidecar != moved+".xmp" {
		t.Fatalf("recorded %+v", w)
	}
	// renamed in its folder, its sidecar keeping the old name
	renamed := r.path("sub/b.jpg")
	os.Rename(moved, renamed)
	r.st.DB.Exec(`UPDATE photos SET path = ? WHERE id = ?`, renamed, r.ids["a.jpg"])
	if res := r.write(SidecarOptions{}); len(res.Written) != 1 || !strings.Contains(read(t, renamed+".xmp"), "Ada") {
		t.Fatalf("renamed: %+v", res)
	}
}

// Another program's sidecar is never written over or removed, even when it
// is saved just as Archivis writes: what another program saved stays.
func TestWriteSidecarsNeverOverAnotherSave(t *testing.T) {
	theirs := `<x:xmpmeta xmlns:x="adobe:ns:meta/"><rdf:RDF xmlns:rdf="http://www.w3.org/1999/02/22-rdf-syntax-ns#"><rdf:Description rdf:about="" xmlns:xmp="http://ns.adobe.com/xap/1.0/" xmp:Rating="5"/></rdf:RDF></x:xmpmeta>`
	save := func(t *testing.T, p string) {
		// as an editor saves: a new file put in its place
		tmp := p + ".editor"
		os.WriteFile(tmp, []byte(theirs), 0o644)
		os.Rename(tmp, p)
	}
	hook := func(t *testing.T, fn func(string)) {
		t.Cleanup(func() { sidecarReplacing = nil })
		sidecarReplacing = func(p string) { sidecarReplacing = nil; fn(p) }
	}
	t.Run("a new sidecar, one saved meanwhile", func(t *testing.T) {
		r := newSidecarRig(t, map[string]string{"a.jpg": "../imageio/testdata/astronaut.jpg"}, 300, 400)
		r.label("a.jpg", "Ada", 0)
		hook(t, func(p string) { save(t, p) })
		res := r.write(SidecarOptions{})
		if got := read(t, r.path("a.jpg.xmp")); got != theirs {
			t.Fatalf("written over what another program saved: %+v\n%s", res, got)
		}
		if len(res.Failed) != 1 {
			t.Fatalf("%+v", res)
		}
	})
	t.Run("a new sidecar, no hard links on that disk", func(t *testing.T) {
		r := newSidecarRig(t, map[string]string{"a.jpg": "../imageio/testdata/astronaut.jpg"}, 300, 400)
		r.label("a.jpg", "Ada", 0)
		old := linkFile
		t.Cleanup(func() { linkFile = old })
		linkFile = func(a, b string) error { return &os.LinkError{Op: "link", Old: a, New: b, Err: syscall.EPERM} }
		if res := r.write(SidecarOptions{}); len(res.Written) != 1 || !strings.Contains(read(t, r.path("a.jpg.xmp")), "Ada") {
			t.Fatalf("%+v", res)
		}
		r.label("a.jpg", "Bob", 1)
		hook(t, func(p string) { save(t, p) })
		r.write(SidecarOptions{})
		if got := read(t, r.path("a.jpg.xmp")); got != theirs {
			t.Fatalf("written over what another program saved:\n%s", got)
		}
	})
	t.Run("a new sidecar, no hard links, one saved meanwhile", func(t *testing.T) {
		r := newSidecarRig(t, map[string]string{"a.jpg": "../imageio/testdata/astronaut.jpg"}, 300, 400)
		r.label("a.jpg", "Ada", 0)
		old := linkFile
		t.Cleanup(func() { linkFile = old })
		linkFile = func(a, b string) error { return &os.LinkError{Op: "link", Old: a, New: b, Err: syscall.EPERM} }
		hook(t, func(p string) { save(t, p) })
		if res := r.write(SidecarOptions{}); len(res.Failed) != 1 {
			t.Fatalf("%+v", res)
		}
		if got := read(t, r.path("a.jpg.xmp")); got != theirs {
			t.Fatalf("written over what another program saved:\n%s", got)
		}
	})
	t.Run("saved over meanwhile, and again as it is put back", func(t *testing.T) {
		r := newSidecarRig(t, map[string]string{"a.jpg": "../imageio/testdata/astronaut.jpg"}, 300, 400)
		r.label("a.jpg", "Ada", 0)
		r.write(SidecarOptions{})
		r.label("a.jpg", "Bob", 1)
		newest := strings.Replace(theirs, `"5"`, `"4"`, 1)
		t.Cleanup(func() { sidecarReplacing = nil })
		n := 0
		sidecarReplacing = func(p string) {
			n++
			switch n {
			case 1:
				save(t, p)
			case 2: // as it is put back, another save
				os.WriteFile(p, []byte(newest), 0o644)
				sidecarReplacing = nil
			}
		}
		res := r.write(SidecarOptions{})
		if len(res.Failed) != 1 || !strings.Contains(res.Failed[0].Why, "kept as") {
			t.Fatalf("%+v", res)
		}
		if got := read(t, r.path("a.jpg.xmp")); got != newest {
			t.Fatalf("the newest save was written over:\n%s", got)
		}
		ms, _ := filepath.Glob(filepath.Join(filepath.Dir(r.path("a.jpg")), ".a.jpg.xmp"+asideMark+"*"))
		if len(ms) != 1 || read(t, ms[0]) != theirs {
			t.Fatalf("the save before it was not kept: %v", ms)
		}
	})
	t.Run("one written before, saved over meanwhile", func(t *testing.T) {
		r := newSidecarRig(t, map[string]string{"a.jpg": "../imageio/testdata/astronaut.jpg"}, 300, 400)
		r.label("a.jpg", "Ada", 0)
		r.write(SidecarOptions{})
		r.label("a.jpg", "Bob", 1)
		hook(t, func(p string) { save(t, p) })
		if res := r.write(SidecarOptions{}); len(res.Failed) != 1 {
			t.Fatalf("%+v", res)
		}
		if got := read(t, r.path("a.jpg.xmp")); got != theirs {
			t.Fatalf("written over what another program saved:\n%s", got)
		}
	})
	t.Run("one emptied, saved over meanwhile", func(t *testing.T) {
		r := newSidecarRig(t, map[string]string{"a.jpg": "../imageio/testdata/astronaut.jpg"}, 300, 400)
		r.label("a.jpg", "Ada", 0)
		r.write(SidecarOptions{})
		r.st.UnassignFaces(r.faces("a.jpg")[:1])
		hook(t, func(p string) { save(t, p) })
		if res := r.write(SidecarOptions{}); len(res.Failed) != 1 {
			t.Fatalf("%+v", res)
		}
		if got := read(t, r.path("a.jpg.xmp")); got != theirs {
			t.Fatalf("removed what another program saved:\n%s", got)
		}
	})
}

// A new sidecar is no more open than its photo: one only its owner may read
// gives no one else the names written beside it.
func TestWriteSidecarsAsOpenAsThePhoto(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("permission bits are not Windows'")
	}
	r := newSidecarRig(t, map[string]string{"a.jpg": "../imageio/testdata/astronaut.jpg", "b.jpg": "../imageio/testdata/coffee.jpg"}, 300, 400)
	r.label("a.jpg", "Ada", 0)
	r.label("b.jpg", "Bob", 0)
	os.Chmod(r.path("a.jpg"), 0o600)
	os.Chmod(r.path("b.jpg"), 0o640)
	r.write(SidecarOptions{})
	for p, want := range map[string]os.FileMode{"a.jpg.xmp": 0o600, "b.jpg.xmp": 0o640} {
		if fi, err := os.Stat(r.path(p)); err != nil || fi.Mode().Perm() != want {
			t.Errorf("%s: %v, want %v (%v)", p, fi.Mode().Perm(), want, err)
		}
	}
}

// A sidecar left aside by a write cut short (power lost between moving it
// aside and putting the new one in place) is put back by the next write,
// and written into: nothing it held is lost.
func TestWriteSidecarsPutsBackOneLeftAside(t *testing.T) {
	r := newSidecarRig(t, map[string]string{"a.jpg": "../imageio/testdata/astronaut.jpg"}, 300, 400)
	r.label("a.jpg", "Ada", 0)
	theirs := `<x:xmpmeta xmlns:x="adobe:ns:meta/"><rdf:RDF xmlns:rdf="http://www.w3.org/1999/02/22-rdf-syntax-ns#"><rdf:Description rdf:about="" xmlns:xmp="http://ns.adobe.com/xap/1.0/" xmp:Rating="5"/></rdf:RDF></x:xmpmeta>`
	left := filepath.Join(filepath.Dir(r.path("a.jpg")), ".a.jpg.xmp"+asideMark+"12345")
	os.WriteFile(left, []byte(theirs), 0o644)
	if res := r.write(SidecarOptions{}); len(res.Written) != 1 {
		t.Fatalf("%+v", res)
	}
	got := read(t, r.path("a.jpg.xmp"))
	if !strings.Contains(got, `xmp:Rating="5"`) || !strings.Contains(got, "Ada") || regular(left) {
		t.Fatalf("left aside: %v\n%s", regular(left), got)
	}
}

// A dry run changes nothing, in the catalogue or on disk, also where a
// write or remove settles what it finds: a sidecar gone since it was
// written, one left aside by a write cut short.
func TestSidecarsDryRunChangesNothing(t *testing.T) {
	t.Run("remove, the sidecar gone since", func(t *testing.T) {
		r := newSidecarRig(t, map[string]string{"a.jpg": "../imageio/testdata/astronaut.jpg"}, 300, 400)
		r.label("a.jpg", "Ada", 0)
		r.write(SidecarOptions{})
		side := r.path("a.jpg.xmp")
		os.Remove(side)
		r.write(SidecarOptions{Remove: true, DryRun: true})
		if w, _ := r.st.SidecarOf(r.ids["a.jpg"]); w == nil || w.Sidecar != side {
			t.Fatalf("a dry run dropped the record of %s: %+v", side, w)
		}
		r.write(SidecarOptions{Remove: true})
		if w, _ := r.st.SidecarOf(r.ids["a.jpg"]); w != nil && w.Sidecar != "" {
			t.Fatalf("still recorded after a remove: %+v", w)
		}
	})
	t.Run("one left aside", func(t *testing.T) {
		r := newSidecarRig(t, map[string]string{"a.jpg": "../imageio/testdata/astronaut.jpg"}, 300, 400)
		r.label("a.jpg", "Ada", 0)
		r.write(SidecarOptions{})
		side := r.path("a.jpg.xmp")
		left := filepath.Join(filepath.Dir(side), ".a.jpg.xmp"+asideMark+"12345")
		if err := os.Rename(side, left); err != nil {
			t.Fatal(err)
		}
		// Archivis's names are in it: a remove takes them out, and a dry
		// run says so, with the file still where it is
		if res := r.write(SidecarOptions{Remove: true, DryRun: true}); len(res.Written) != 1 || res.Written[0] != side {
			t.Fatalf("a dry run does not say what a remove would do: %+v", res)
		}
		if regular(side) || !regular(left) {
			t.Fatalf("a dry run put it back: in place %v, aside %v", regular(side), regular(left))
		}
		if w, _ := r.st.SidecarOf(r.ids["a.jpg"]); w == nil || w.Sidecar != side {
			t.Fatalf("a dry run dropped the record: %+v", w)
		}
	})
}

// A face region Archivis wrote, whose name was corrected in another tool
// (Ada to Ada Lovelace), is the file's from then on: a remove, and the next
// write, keep it.
func TestWriteSidecarsKeepsANameCorrectedElsewhere(t *testing.T) {
	correct := func(t *testing.T, side string) {
		b := read(t, side)
		if !strings.Contains(b, "<mwg-rs:Name>Ada</mwg-rs:Name>") {
			t.Fatalf("no Ada in\n%s", b)
		}
		os.WriteFile(side, []byte(strings.Replace(b, "<mwg-rs:Name>Ada</mwg-rs:Name>", "<mwg-rs:Name>Ada Lovelace</mwg-rs:Name>", 1)), 0o644)
	}
	t.Run("remove", func(t *testing.T) {
		r := newSidecarRig(t, map[string]string{"a.jpg": "../imageio/testdata/astronaut.jpg"}, 300, 400)
		r.label("a.jpg", "Ada", 0)
		r.write(SidecarOptions{})
		side := r.path("a.jpg.xmp")
		correct(t, side)
		r.write(SidecarOptions{Remove: true})
		if !regular(side) || !strings.Contains(read(t, side), "<mwg-rs:Name>Ada Lovelace</mwg-rs:Name>") {
			t.Fatalf("the corrected name was taken out: there %v", regular(side))
		}
		if got := read(t, side); strings.Contains(got, "Written") || strings.Contains(got, "<rdf:li>Ada</rdf:li>") {
			t.Fatalf("Archivis's mark or keyword stayed:\n%s", got)
		}
	})
	t.Run("the next write", func(t *testing.T) {
		r := newSidecarRig(t, map[string]string{"a.jpg": "../imageio/testdata/astronaut.jpg"}, 300, 400)
		r.label("a.jpg", "Ada", 0)
		r.write(SidecarOptions{})
		side := r.path("a.jpg.xmp")
		correct(t, side)
		r.label("a.jpg", "Bob", 1)
		res := r.write(SidecarOptions{})
		got := read(t, side)
		if !strings.Contains(got, "<mwg-rs:Name>Ada Lovelace</mwg-rs:Name>") || !strings.Contains(got, "<mwg-rs:Name>Bob</mwg-rs:Name>") || strings.Contains(got, "<mwg-rs:Name>Ada</mwg-rs:Name>") {
			t.Fatalf("%+v\n%s", res, got)
		}
		if len(res.Kept) != 1 || !strings.Contains(res.Kept[0].Why, `"Ada" is not written`) {
			t.Fatalf("%+v", res)
		}
		if w, _ := r.st.SidecarOf(r.ids["a.jpg"]); w == nil || len(w.Names) != 1 || w.Names[0] != "Bob" {
			t.Fatalf("recorded %+v", w)
		}
	})
}

// theirSidecar is a sidecar another program wrote, with a rating.
const theirSidecar = `<x:xmpmeta xmlns:x="adobe:ns:meta/"><rdf:RDF xmlns:rdf="http://www.w3.org/1999/02/22-rdf-syntax-ns#"><rdf:Description rdf:about="" xmlns:xmp="http://ns.adobe.com/xap/1.0/" xmp:Rating="5"/></rdf:RDF></x:xmpmeta>`

// hidden lists the hidden files Archivis left in dir (asides, temporary
// files), by name.
func hidden(t *testing.T, dir string) []string {
	t.Helper()
	es, err := os.ReadDir(dir)
	if err != nil {
		t.Fatal(err)
	}
	var out []string
	for _, e := range es {
		if strings.HasPrefix(e.Name(), ".") && strings.Contains(e.Name(), ".archivis-") {
			out = append(out, e.Name())
		}
	}
	return out
}

// A sidecar left aside by a write cut short is found wherever it is, and
// whichever of the photo's sidecars it was: in a folder whose name has
// brackets, as a JPEG's NAME.xmp, a raw file's NAME.EXT.xmp, or .XMP. (It
// was looked for only under the name a new sidecar would get, by a pattern
// the folder's own name could break: a new sidecar was then written beside
// the one left hidden.)
func TestWriteSidecarsFindsTheOneLeftAside(t *testing.T) {
	for name, c := range map[string]struct{ photo, sidecar string }{
		"a folder with brackets":     {"2019 [selects]/a.jpg", "a.jpg.xmp"},
		"a JPEG's NAME.xmp":          {"b.jpg", "b.xmp"},
		"a raw file's NAME.EXT.xmp":  {"c.NEF", "c.NEF.xmp"},
		"in capitals":                {"d.jpg", "d.jpg.XMP"},
		"a raw file's NAME.XMP":      {"e.NEF", "e.XMP"},
		"brackets in the photo name": {"f[1].jpg", "f[1].xmp"},
	} {
		t.Run(name, func(t *testing.T) {
			r := newSidecarRig(t, map[string]string{c.photo: "../imageio/testdata/astronaut.jpg"}, 300, 400)
			r.label(c.photo, "Ada", 0)
			dir := filepath.Dir(r.path(c.photo))
			left := filepath.Join(dir, "."+c.sidecar+asideMark+"12345")
			if err := os.WriteFile(left, []byte(theirSidecar), 0o644); err != nil {
				t.Fatal(err)
			}
			side := filepath.Join(dir, c.sidecar)
			// a dry run says where it would be written, and changes nothing
			if res := r.write(SidecarOptions{DryRun: true}); len(res.Written) != 1 || res.Written[0] != side || !regular(left) || regular(side) {
				t.Fatalf("dry: %+v (aside %v, in place %v)", res, regular(left), regular(side))
			}
			res := r.write(SidecarOptions{})
			if len(res.Written) != 1 || res.Written[0] != side || len(res.Failed) != 0 {
				t.Fatalf("%+v", res)
			}
			got := read(t, side)
			if !strings.Contains(got, `xmp:Rating="5"`) || !strings.Contains(got, "<mwg-rs:Name>Ada</mwg-rs:Name>") {
				t.Fatalf("not put back and written into:\n%s", got)
			}
			es, _ := os.ReadDir(dir)
			for _, e := range es {
				if n := e.Name(); n != filepath.Base(r.path(c.photo)) && n != c.sidecar {
					t.Errorf("%s is in the folder too", n)
				}
			}
		})
	}
}

// renameNoReplace never renames over a file.
func TestRenameNoReplace(t *testing.T) {
	dir := t.TempDir()
	a, b, c := filepath.Join(dir, "a"), filepath.Join(dir, "b"), filepath.Join(dir, "c")
	os.WriteFile(a, []byte("a"), 0o644)
	os.WriteFile(b, []byte("b"), 0o644)
	err := renameNoReplace(a, b)
	if err == errNoRenameExcl {
		t.Skip("no rename that never replaces here")
	}
	if !os.IsExist(err) || read(t, a) != "a" || read(t, b) != "b" {
		t.Fatalf("over a file: %v", err)
	}
	if err := renameNoReplace(a, c); err != nil || read(t, c) != "a" || regular(a) {
		t.Fatalf("to a free name: %v", err)
	}
}

// On a disk without hard links, a sidecar is put in place whole, by a
// rename that never replaces a file: it is not written at its name, where
// power lost would leave half of it and the owner's hidden beside it. Only
// where there is no such rename is it written there.
func TestWriteSidecarsNoHardLinks(t *testing.T) {
	inPlace := func(t *testing.T) *int {
		n := new(int)
		old := writeInPlace
		t.Cleanup(func() { writeInPlace = old })
		writeInPlace = func(p string, b []byte, m os.FileMode) error { *n++; return old(p, b, m) }
		return n
	}
	t.Run("renamed into place", func(t *testing.T) {
		probe := t.TempDir()
		os.WriteFile(filepath.Join(probe, "a"), nil, 0o644)
		if renameNoReplace(filepath.Join(probe, "a"), filepath.Join(probe, "b")) == errNoRenameExcl {
			t.Skip("no rename that never replaces here")
		}
		r := newSidecarRig(t, map[string]string{"a.jpg": "../imageio/testdata/astronaut.jpg"}, 300, 400)
		r.label("a.jpg", "Ada", 0)
		noHardLinks(t)
		n := inPlace(t)
		side := r.path("a.jpg.xmp")
		if res := r.write(SidecarOptions{}); len(res.Written) != 1 || !strings.Contains(read(t, side), "Ada") {
			t.Fatalf("a new one: %+v", res)
		}
		r.label("a.jpg", "Bob", 1)
		if res := r.write(SidecarOptions{}); len(res.Written) != 1 || !strings.Contains(read(t, side), "Bob") {
			t.Fatalf("one there: %+v", res)
		}
		// one left aside is put back the same way
		r.label("a.jpg", "Bob", 0)
		left := filepath.Join(filepath.Dir(side), ".a.jpg.xmp"+asideMark+"12345")
		if err := os.Rename(side, left); err != nil {
			t.Fatal(err)
		}
		if res := r.write(SidecarOptions{}); len(res.Written) != 1 || strings.Contains(read(t, side), "Ada") {
			t.Fatalf("one left aside: %+v", res)
		}
		if *n != 0 {
			t.Fatalf("written in place %d times", *n)
		}
		if h := hidden(t, filepath.Dir(side)); len(h) != 0 {
			t.Fatalf("left behind: %v", h)
		}
	})
	t.Run("no such rename either", func(t *testing.T) {
		r := newSidecarRig(t, map[string]string{"a.jpg": "../imageio/testdata/astronaut.jpg"}, 300, 400)
		r.label("a.jpg", "Ada", 0)
		noHardLinks(t)
		old := renameExcl
		t.Cleanup(func() { renameExcl = old })
		renameExcl = func(a, b string) error { return errNoRenameExcl }
		n := inPlace(t)
		side := r.path("a.jpg.xmp")
		if res := r.write(SidecarOptions{}); len(res.Written) != 1 || !strings.Contains(read(t, side), "Ada") || *n != 1 {
			t.Fatalf("%+v, written in place %d times", res, *n)
		}
		// and never over what another program saved meanwhile
		r.label("a.jpg", "Bob", 1)
		t.Cleanup(func() { sidecarReplacing = nil })
		sidecarReplacing = func(p string) {
			sidecarReplacing = nil
			os.WriteFile(p+".editor", []byte(theirSidecar), 0o644)
			os.Rename(p+".editor", p)
		}
		if res := r.write(SidecarOptions{}); len(res.Failed) != 1 || read(t, side) != theirSidecar {
			t.Fatalf("%+v\n%s", res, read(t, side))
		}
	})
}

// A write cut short on a disk without hard links (the new sidecar was
// written at its name) leaves an empty file, or half of one, at the
// sidecar's name, and the owner's sidecar aside. The next write puts the
// owner's back first, and writes into it; half a file is kept under another
// hidden name, an empty one goes; and the log says so.
func TestWriteSidecarsAfterAWriteCutShortInPlace(t *testing.T) {
	rig := func(t *testing.T, wreck, aside string) (r *sidecarRig, side, left string) {
		r = newSidecarRig(t, map[string]string{"a.jpg": "../imageio/testdata/astronaut.jpg"}, 300, 400)
		r.label("a.jpg", "Ada", 0)
		side = r.path("a.jpg.xmp")
		left = filepath.Join(filepath.Dir(side), ".a.jpg.xmp"+asideMark+"12345")
		if err := os.WriteFile(left, []byte(aside), 0o644); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(side, []byte(wreck), 0o644); err != nil {
			t.Fatal(err)
		}
		return
	}
	half := theirSidecar[:len(theirSidecar)/2]
	logged := func(log *strings.Builder) SidecarOptions {
		return SidecarOptions{Logf: func(f string, a ...any) { fmt.Fprintf(log, f, a...) }}
	}
	t.Run("an empty file at its name", func(t *testing.T) {
		r, side, left := rig(t, "", theirSidecar)
		if res := r.write(SidecarOptions{DryRun: true}); len(res.Written) != 1 || read(t, side) != "" || read(t, left) != theirSidecar {
			t.Fatalf("dry: %+v", res)
		}
		var log strings.Builder
		res := r.write(logged(&log))
		got := read(t, side)
		if len(res.Written) != 1 || len(res.Failed) != 0 || !strings.Contains(got, `xmp:Rating="5"`) || !strings.Contains(got, "<mwg-rs:Name>Ada</mwg-rs:Name>") {
			t.Fatalf("%+v\n%s", res, got)
		}
		if h := hidden(t, filepath.Dir(side)); len(h) != 0 {
			t.Fatalf("left behind: %v", h)
		}
		if !strings.Contains(log.String(), "put "+side+" back") {
			t.Fatalf("not said:\n%s", log.String())
		}
	})
	t.Run("half a file at its name", func(t *testing.T) {
		r, side, left := rig(t, half, theirSidecar)
		if res := r.write(SidecarOptions{DryRun: true}); len(res.Written) != 1 || read(t, side) != half || read(t, left) != theirSidecar {
			t.Fatalf("dry: %+v", res)
		}
		var log strings.Builder
		res := r.write(logged(&log))
		got := read(t, side)
		if len(res.Written) != 1 || len(res.Failed) != 0 || !strings.Contains(got, `xmp:Rating="5"`) || !strings.Contains(got, "<mwg-rs:Name>Ada</mwg-rs:Name>") {
			t.Fatalf("%+v\n%s", res, got)
		}
		h := hidden(t, filepath.Dir(side))
		if len(h) != 1 || !strings.HasPrefix(h[0], ".a.jpg.xmp"+cutMark) || read(t, filepath.Join(filepath.Dir(side), h[0])) != half {
			t.Fatalf("the half file is not kept aside: %v", h)
		}
		if !strings.Contains(log.String(), "put "+side+" back") || !strings.Contains(log.String(), h[0]) {
			t.Fatalf("not said:\n%s", log.String())
		}
	})
	t.Run("the one aside can't be read either", func(t *testing.T) {
		r, side, left := rig(t, half, "<not xml")
		res := r.write(SidecarOptions{})
		if len(res.Failed) != 1 || !strings.Contains(res.Failed[0].Why, "can't be read as XMP") || read(t, side) != half || read(t, left) != "<not xml" {
			t.Fatalf("%+v", res)
		}
	})
	t.Run("a sidecar that can be read is not taken for one cut short", func(t *testing.T) {
		newer := strings.Replace(theirSidecar, `"5"`, `"3"`, 1)
		r, side, left := rig(t, newer, theirSidecar)
		res := r.write(SidecarOptions{})
		if got := read(t, side); len(res.Written) != 1 || !strings.Contains(got, `xmp:Rating="3"`) || read(t, left) != theirSidecar {
			t.Fatalf("%+v\n%s", res, got)
		}
	})
	t.Run("saved by another program just then", func(t *testing.T) {
		r, side, left := rig(t, half, theirSidecar)
		newer := strings.Replace(theirSidecar, `"5"`, `"3"`, 1)
		t.Cleanup(func() { sidecarReplacing = nil })
		sidecarReplacing = func(p string) {
			sidecarReplacing = nil
			os.WriteFile(p+".editor", []byte(newer), 0o644)
			os.Rename(p+".editor", p)
		}
		res := r.write(SidecarOptions{})
		if len(res.Failed) != 1 || read(t, side) != newer || read(t, left) != theirSidecar {
			t.Fatalf("what another program saved is not at its name: %+v", res)
		}
	})
}

// An empty sidecar is not taken for none: another program may have just
// made it, and be about to write it. It is left alone that run, and said;
// the names are written once it holds something.
func TestWriteSidecarsLeavesAnEmptySidecar(t *testing.T) {
	r := newSidecarRig(t, map[string]string{"a.jpg": "../imageio/testdata/astronaut.jpg"}, 300, 400)
	r.label("a.jpg", "Ada", 0)
	side := r.path("a.jpg.xmp")
	if err := os.WriteFile(side, nil, 0o644); err != nil {
		t.Fatal(err)
	}
	for _, o := range []SidecarOptions{{DryRun: true}, {}} {
		res := r.write(o)
		if len(res.Written) != 0 || len(res.Failed) != 0 || len(res.Skipped) != 1 || !strings.Contains(res.Skipped[0].Why, "is empty") {
			t.Fatalf("dry %v: %+v", o.DryRun, res)
		}
		if read(t, side) != "" {
			t.Fatalf("dry %v: written into:\n%s", o.DryRun, read(t, side))
		}
		if h := hidden(t, filepath.Dir(side)); len(h) != 0 {
			t.Fatalf("dry %v: left behind: %v", o.DryRun, h)
		}
		if w, _ := r.st.SidecarOf(r.ids["a.jpg"]); w != nil {
			t.Fatalf("dry %v: recorded as written: %+v", o.DryRun, w)
		}
	}
	// the other program has written it: the names go in
	os.WriteFile(side, []byte(theirSidecar), 0o644)
	if res := r.write(SidecarOptions{}); len(res.Written) != 1 || len(res.Skipped) != 0 {
		t.Fatalf("%+v", res)
	}
	if got := read(t, side); !strings.Contains(got, `xmp:Rating="5"`) || !strings.Contains(got, "<mwg-rs:Name>Ada</mwg-rs:Name>") {
		t.Fatalf("%s", got)
	}
}

// A new sidecar can always be written by its owner, whatever the photo's
// permissions (a read-only photo gave a read-only sidecar), and is still no
// more open to others than the photo. A sidecar that is read-only is not
// rewritten or removed: it is left as it is, and said.
func TestWriteSidecarsReadOnly(t *testing.T) {
	t.Run("a read-only photo", func(t *testing.T) {
		r := newSidecarRig(t, map[string]string{"a.jpg": "../imageio/testdata/astronaut.jpg", "b.jpg": "../imageio/testdata/coffee.jpg",
			"c.jpg": "../imageio/testdata/orient6.jpg"}, 300, 400)
		want := map[string]os.FileMode{"a.jpg": 0o444, "b.jpg": 0o400, "c.jpg": 0o440}
		for name, mode := range want {
			r.label(name, "Ada", 0)
			if err := os.Chmod(r.path(name), mode); err != nil {
				t.Fatal(err)
			}
			t.Cleanup(func() { os.Chmod(r.path(name), 0o644) })
		}
		if res := r.write(SidecarOptions{}); len(res.Written) != 3 {
			t.Fatalf("%+v", res)
		}
		for name, mode := range want {
			fi, err := os.Stat(r.path(name + ".xmp"))
			if err != nil {
				t.Fatal(err)
			}
			if fi.Mode().Perm()&0o200 == 0 {
				t.Errorf("%s.xmp can't be written by its owner: %v", name, fi.Mode().Perm())
			}
			if runtime.GOOS != "windows" && fi.Mode().Perm() != mode|0o200 { // Windows has no such permissions
				t.Errorf("%s.xmp: %v, want %v", name, fi.Mode().Perm(), mode|0o200)
			}
		}
		// and so can be written again
		r.label("a.jpg", "Bob", 1)
		if res := r.write(SidecarOptions{}); len(res.Written) != 1 || len(res.Skipped) != 0 || !strings.Contains(read(t, r.path("a.jpg.xmp")), "Bob") {
			t.Fatalf("again: %+v", res)
		}
	})
	t.Run("a read-only sidecar", func(t *testing.T) {
		r := newSidecarRig(t, map[string]string{"a.jpg": "../imageio/testdata/astronaut.jpg", "b.jpg": "../imageio/testdata/coffee.jpg"}, 300, 400)
		r.label("a.jpg", "Ada", 0)
		r.label("b.jpg", "Bob", 0)
		theirs, mine := r.path("a.jpg.xmp"), r.path("b.jpg.xmp")
		os.WriteFile(theirs, []byte(theirSidecar), 0o644)
		lock := func(p string) {
			t.Helper()
			if err := os.Chmod(p, 0o444); err != nil {
				t.Fatal(err)
			}
			t.Cleanup(func() { os.Chmod(p, 0o644) })
		}
		lock(theirs)
		for _, o := range []SidecarOptions{{DryRun: true}, {}} {
			res := r.write(o)
			if len(res.Written) != 1 || res.Written[0] != mine || len(res.Skipped) != 1 || !strings.Contains(res.Skipped[0].Why, "read-only") || len(res.Failed) != 0 {
				t.Fatalf("dry %v: %+v", o.DryRun, res)
			}
			if read(t, theirs) != theirSidecar {
				t.Fatalf("dry %v: a read-only sidecar was rewritten", o.DryRun)
			}
		}
		if fi, _ := os.Stat(theirs); fi.Mode().Perm()&0o200 != 0 {
			t.Fatalf("its permissions changed: %v", fi.Mode().Perm())
		}
		// one Archivis made, made read-only since, is not emptied and
		// removed either
		lock(mine)
		was := read(t, mine)
		res := r.write(SidecarOptions{Remove: true})
		if len(res.Written) != 0 || len(res.Skipped) != 1 || read(t, mine) != was {
			t.Fatalf("remove: %+v", res)
		}
		// writable again, each is written
		os.Chmod(theirs, 0o644)
		os.Chmod(mine, 0o644)
		if res := r.write(SidecarOptions{}); len(res.Written) != 1 || !strings.Contains(read(t, theirs), "<mwg-rs:Name>Ada</mwg-rs:Name>") {
			t.Fatalf("writable again: %+v", res)
		}
	})
}

// Only a sidecar is put back as the sidecar: of the hidden files beside a
// photo, an empty one (the placeholder of a name, left by a move aside cut
// short) and one that can't be read as XMP are not. And what Archivis left
// in a folder more than a day ago and nothing needs is removed when the
// folder is next visited, and said: its temporary files, and such empty
// placeholders. A file that holds something and is not its temporary file
// is never removed.
func TestWriteSidecarsHiddenLeftovers(t *testing.T) {
	logged := func(log *strings.Builder, dry bool) SidecarOptions {
		return SidecarOptions{DryRun: dry, Logf: func(f string, a ...any) { fmt.Fprintf(log, f, a...) }}
	}
	old := func(t *testing.T, p string) {
		t.Helper()
		then := time.Now().Add(-25 * time.Hour)
		if err := os.Chtimes(p, then, then); err != nil {
			t.Fatal(err)
		}
	}
	t.Run("an empty placeholder is not the sidecar", func(t *testing.T) {
		r := newSidecarRig(t, map[string]string{"a.jpg": "../imageio/testdata/astronaut.jpg"}, 300, 400)
		r.label("a.jpg", "Ada", 0)
		side := r.path("a.jpg.xmp")
		placeholder := filepath.Join(filepath.Dir(side), ".a.jpg.xmp"+asideMark+"12345")
		if err := os.WriteFile(placeholder, nil, 0o600); err != nil {
			t.Fatal(err)
		}
		res := r.write(SidecarOptions{})
		if len(res.Written) != 1 || len(res.Skipped) != 0 || len(res.Failed) != 0 || !strings.Contains(read(t, side), "<mwg-rs:Name>Ada</mwg-rs:Name>") {
			t.Fatalf("%+v", res)
		}
		if fi, _ := os.Stat(side); runtime.GOOS != "windows" && fi.Mode().Perm() != 0o644 { // the photo's, not the placeholder's
			t.Fatalf("permissions %v", fi.Mode().Perm())
		}
		// made a moment ago, it may be in use: it stays for now
		if !regular(placeholder) {
			t.Fatal("a placeholder just made was removed")
		}
		old(t, placeholder)
		var log strings.Builder
		if res := r.write(logged(&log, true)); res.Unchanged != 1 || !regular(placeholder) {
			t.Fatalf("dry: %+v, there %v", res, regular(placeholder))
		}
		log.Reset()
		if res := r.write(logged(&log, false)); res.Unchanged != 1 || regular(placeholder) || !strings.Contains(log.String(), filepath.Base(placeholder)) {
			t.Fatalf("a day on: %+v, there %v, said:\n%s", res, regular(placeholder), log.String())
		}
	})
	t.Run("one that can't be read as XMP is not put back", func(t *testing.T) {
		r := newSidecarRig(t, map[string]string{"a.jpg": "../imageio/testdata/astronaut.jpg"}, 300, 400)
		r.label("a.jpg", "Ada", 0)
		side := r.path("a.jpg.xmp")
		stray := filepath.Join(filepath.Dir(side), ".a.jpg.xmp"+asideMark+"12345")
		os.WriteFile(stray, []byte("<not xml"), 0o644)
		old(t, stray)
		var log strings.Builder
		res := r.write(logged(&log, false))
		if len(res.Written) != 1 || len(res.Failed) != 0 || !strings.Contains(read(t, side), "<mwg-rs:Name>Ada</mwg-rs:Name>") {
			t.Fatalf("%+v", res)
		}
		if read(t, stray) != "<not xml" || !strings.Contains(log.String(), filepath.Base(stray)) {
			t.Fatalf("it is not kept where it was, or not said:\n%s", log.String())
		}
	})
	t.Run("temporary files", func(t *testing.T) {
		r := newSidecarRig(t, map[string]string{"a.jpg": "../imageio/testdata/astronaut.jpg"}, 300, 400)
		r.label("a.jpg", "Ada", 0)
		r.write(SidecarOptions{})
		dir := filepath.Dir(r.path("a.jpg"))
		keep := map[string]string{
			".a.jpg.xmp.archivis-111":            "a temporary file just made",
			".a.jpg.xmp" + asideMark + "222":     theirSidecar, // a sidecar kept aside: never removed
			".a.jpg.xmp" + cutMark + "333":       "half a file kept",
			".b.txt.archivis-444":                "not a sidecar's",
			".a.jpg.xmp.archivis-moving-555":     "another's",
			".a.jpg.xmp.swp":                     "an editor's",
			"a.jpg.xmp.archivis-666":             "not hidden",
			".archivis-storage":                  "",
			".a.jpg.xmp" + asideMark + "777.bak": "",
		}
		gone := map[string]string{
			".a.jpg.xmp.archivis-888":        "a temporary file left by a write cut short",
			".a.jpg.XMP.archivis-999":        "",
			".a.jpg.xmp" + asideMark + "121": "",
			".a.jpg.xmp" + cutMark + "131":   "",
		}
		for name, b := range keep {
			os.WriteFile(filepath.Join(dir, name), []byte(b), 0o600)
			if name != ".a.jpg.xmp.archivis-111" {
				old(t, filepath.Join(dir, name))
			}
		}
		for name, b := range gone {
			os.WriteFile(filepath.Join(dir, name), []byte(b), 0o600)
			old(t, filepath.Join(dir, name))
		}
		var log strings.Builder
		r.write(logged(&log, true))
		for name := range gone {
			if !regular(filepath.Join(dir, name)) {
				t.Fatalf("a dry run removed %s", name)
			}
		}
		log.Reset()
		// the photo's names are as written: its folder is visited all the same
		if res := r.write(logged(&log, false)); res.Unchanged != 1 || len(res.Failed) != 0 {
			t.Fatalf("%+v", res)
		}
		for name := range gone {
			if regular(filepath.Join(dir, name)) || !strings.Contains(log.String(), name) {
				t.Errorf("%s: still there %v, said:\n%s", name, regular(filepath.Join(dir, name)), log.String())
			}
		}
		for name, b := range keep {
			if got, err := os.ReadFile(filepath.Join(dir, name)); err != nil || string(got) != b {
				t.Errorf("%s was removed or changed: %v", name, err)
			}
		}
	})
}

// A sidecar another program saved since Archivis wrote it (its size or date
// are not those Archivis left) is looked into, though the names given in
// Archivis are as they were: if Archivis's names are no longer in it, they
// are written again, and what is recorded as written (the photo's page
// shows it) follows what is there. If they still are, it is left as the
// other program saved it.
func TestWriteSidecarsAfterAnotherProgramSavedIt(t *testing.T) {
	rig := func(t *testing.T) (*sidecarRig, string) {
		r := newSidecarRig(t, map[string]string{"a.jpg": "../imageio/testdata/astronaut.jpg"}, 300, 400)
		r.label("a.jpg", "Ada", 0)
		if res := r.write(SidecarOptions{}); len(res.Written) != 1 {
			t.Fatalf("%+v", res)
		}
		if res := r.write(SidecarOptions{}); res.Unchanged != 1 || len(res.Written) != 0 {
			t.Fatalf("again: %+v", res)
		}
		return r, r.path("a.jpg.xmp")
	}
	// save puts b in the sidecar's place, as an editor does, a while later
	save := func(t *testing.T, side, b string) {
		t.Helper()
		if err := os.WriteFile(side+".editor", []byte(b), 0o644); err != nil {
			t.Fatal(err)
		}
		later := time.Now().Add(3 * time.Second)
		os.Chtimes(side+".editor", later, later)
		if err := os.Rename(side+".editor", side); err != nil {
			t.Fatal(err)
		}
	}
	t.Run("without Archivis's names", func(t *testing.T) {
		r, side := rig(t)
		save(t, side, theirSidecar)
		if res := r.write(SidecarOptions{DryRun: true}); len(res.Written) != 1 || read(t, side) != theirSidecar {
			t.Fatalf("dry: %+v", res)
		}
		res := r.write(SidecarOptions{})
		got := read(t, side)
		if len(res.Written) != 1 || !strings.Contains(got, `xmp:Rating="5"`) || !strings.Contains(got, "<mwg-rs:Name>Ada</mwg-rs:Name>") {
			t.Fatalf("the names are not written again: %+v\n%s", res, got)
		}
		if res := r.write(SidecarOptions{}); res.Unchanged != 1 || len(res.Written) != 0 || read(t, side) != got {
			t.Fatalf("again: %+v", res)
		}
	})
	t.Run("naming the face itself", func(t *testing.T) {
		r, side := rig(t)
		// the same region, the mark and Archivis's keyword gone
		b := read(t, side)
		from, to := strings.Index(b, "<mwg-rs:Extensions"), strings.Index(b, "</mwg-rs:Extensions>")
		b = b[:from] + b[to+len("</mwg-rs:Extensions>"):]
		from, to = strings.Index(b, "<archivis:Keywords>"), strings.Index(b, "</archivis:Keywords>")
		b = b[:from] + b[to+len("</archivis:Keywords>"):]
		save(t, side, b)
		res := r.write(SidecarOptions{})
		if len(res.Written) != 0 || len(res.Failed) != 0 || read(t, side) != b {
			t.Fatalf("%+v\n%s", res, read(t, side))
		}
		if w, _ := r.st.SidecarOf(r.ids["a.jpg"]); w == nil || len(w.Names) != 0 {
			t.Fatalf("still recorded as written by Archivis: %+v", w)
		}
	})
	t.Run("with the names still in it", func(t *testing.T) {
		r, side := rig(t)
		// as another tool writes it back: laid out its own way, a rating added
		b := strings.Replace(read(t, side), `<rdf:Description rdf:about=""`, `<rdf:Description   rdf:about=""  xmlns:xmp="http://ns.adobe.com/xap/1.0/" xmp:Rating="4"`, 1)
		b = strings.Replace(b, "<mwg-rs:Type>Face</mwg-rs:Type>\n", "<mwg-rs:Type>Face</mwg-rs:Type>", 1)
		if !strings.Contains(b, `xmp:Rating="4"`) {
			t.Fatalf("not changed:\n%s", b)
		}
		save(t, side, b)
		r.st.DB.Exec(`UPDATE sidecar_state SET written_at = 5`)
		for i := 0; i < 2; i++ {
			if res := r.write(SidecarOptions{}); res.Unchanged != 1 || len(res.Written) != 0 || read(t, side) != b {
				t.Fatalf("run %d: rewritten though the names are in it: %+v\n%s", i, res, read(t, side))
			}
		}
		// nothing was written: when it was written stands
		if w, _ := r.st.SidecarOf(r.ids["a.jpg"]); w == nil || len(w.Names) != 1 || w.Names[0] != "Ada" || w.At != 5 {
			t.Fatalf("recorded %+v", w)
		}
	})
	// swap puts b in the sidecar's place with the size and the date the
	// sidecar had, as a program that restores a file's date does (or one
	// that saves in the same moment, on a disk that keeps dates to the
	// second): b is filled out to the size with spaces
	swap := func(t *testing.T, side, b string) string {
		t.Helper()
		fi, err := os.Stat(side)
		if err != nil {
			t.Fatal(err)
		}
		if int64(len(b)) > fi.Size() {
			t.Fatalf("%d bytes do not fit in the %d of the sidecar", len(b), fi.Size())
		}
		b += strings.Repeat(" ", int(fi.Size())-len(b))
		if err := os.WriteFile(side, []byte(b), 0o644); err != nil {
			t.Fatal(err)
		}
		if err := os.Chtimes(side, fi.ModTime(), fi.ModTime()); err != nil {
			t.Fatal(err)
		}
		if now, err := os.Stat(side); err != nil || now.Size() != fi.Size() || !now.ModTime().Equal(fi.ModTime()) {
			t.Fatalf("the sidecar's size and date are not as they were: %v %v", now, err)
		}
		return b
	}
	t.Run("without Archivis's names, its size and date kept", func(t *testing.T) {
		r, side := rig(t)
		swap(t, side, theirSidecar)
		res := r.write(SidecarOptions{})
		got := read(t, side)
		if len(res.Written) != 1 || !strings.Contains(got, `xmp:Rating="5"`) || !strings.Contains(got, "<mwg-rs:Name>Ada</mwg-rs:Name>") {
			t.Fatalf("the names are not written again into a sidecar replaced with its size and date kept: %+v\n%s", res, got)
		}
		if res := r.write(SidecarOptions{}); res.Unchanged != 1 || len(res.Written) != 0 {
			t.Fatalf("the run after: %+v", res)
		}
	})
	t.Run("with the names still in it, its size and date kept", func(t *testing.T) {
		r, side := rig(t)
		// the same bytes but for one: a space where a line ended
		was := read(t, side)
		b := strings.Replace(was, "<mwg-rs:Type>Face</mwg-rs:Type>\n", "<mwg-rs:Type>Face</mwg-rs:Type> ", 1)
		if b == was || len(b) != len(was) {
			t.Fatalf("not changed, or not the same size:\n%s", b)
		}
		swap(t, side, b)
		r.st.DB.Exec(`UPDATE sidecar_state SET written_at = 5`)
		for i := 0; i < 2; i++ {
			if res := r.write(SidecarOptions{}); res.Unchanged != 1 || len(res.Written) != 0 || read(t, side) != b {
				t.Fatalf("run %d: rewritten though the names are in it: %+v\n%s", i, res, read(t, side))
			}
		}
		if w, _ := r.st.SidecarOf(r.ids["a.jpg"]); w == nil || len(w.Names) != 1 || w.Names[0] != "Ada" || w.At != 5 {
			t.Fatalf("recorded %+v", w)
		}
		// it is known as that program left it from then on: replaced again
		// the same way, without the names, it is looked into again
		swap(t, side, theirSidecar)
		if res := r.write(SidecarOptions{}); len(res.Written) != 1 || !strings.Contains(read(t, side), "<mwg-rs:Name>Ada</mwg-rs:Name>") {
			t.Fatalf("replaced again without the names: %+v\n%s", res, read(t, side))
		}
	})
	t.Run("a catalogue from before the content was recorded", func(t *testing.T) {
		r, side := rig(t)
		if _, err := r.st.DB.Exec(`UPDATE sidecar_state SET content = '', written_at = 5`); err != nil {
			t.Fatal(err)
		}
		was := read(t, side)
		if res := r.write(SidecarOptions{}); res.Unchanged != 1 || len(res.Written) != 0 || read(t, side) != was {
			t.Fatalf("%+v", res)
		}
		var content string
		var at int64
		if err := r.st.DB.QueryRow(`SELECT content, written_at FROM sidecar_state`).Scan(&content, &at); err != nil || content == "" || at != 5 {
			t.Fatalf("its content is not recorded now, or when it was written is not kept: %q %d %v", content, at, err)
		}
		swap(t, side, theirSidecar)
		if res := r.write(SidecarOptions{}); len(res.Written) != 1 || !strings.Contains(read(t, side), "<mwg-rs:Name>Ada</mwg-rs:Name>") {
			t.Fatalf("replaced without the names: %+v", res)
		}
	})
	t.Run("a catalogue from before the size and date were recorded", func(t *testing.T) {
		r, side := rig(t)
		if _, err := r.st.DB.Exec(`UPDATE sidecar_state SET size = 0, mtime = 0, written_at = 5`); err != nil {
			t.Fatal(err)
		}
		was := read(t, side)
		if res := r.write(SidecarOptions{}); res.Unchanged != 1 || len(res.Written) != 0 || read(t, side) != was {
			t.Fatalf("%+v", res)
		}
		var size, at int64
		if err := r.st.DB.QueryRow(`SELECT size, written_at FROM sidecar_state`).Scan(&size, &at); err != nil || size != int64(len(was)) || at != 5 {
			t.Fatalf("its size is not recorded now, or when it was written is not kept: %d %d %v", size, at, err)
		}
		save(t, side, theirSidecar)
		if res := r.write(SidecarOptions{}); len(res.Written) != 1 || !strings.Contains(read(t, side), "<mwg-rs:Name>Ada</mwg-rs:Name>") {
			t.Fatalf("saved without the names: %+v", res)
		}
	})
}

// fakeNEF is a file read as a raw file's (by its name) that holds a JPEG.
const fakeNEF = "../imageio/testdata/coffee.jpg"

// hide takes a catalogued photo's file out of its folder, and returns a
// function that puts it back.
func (r *sidecarRig) hide(name string) func() {
	r.t.Helper()
	away := filepath.Join(r.t.TempDir(), "away")
	if err := os.Rename(r.path(name), away); err != nil {
		r.t.Fatal(err)
	}
	return func() {
		r.t.Helper()
		if err := os.Rename(away, r.path(name)); err != nil {
			r.t.Fatal(err)
		}
	}
}

// Two photos never share a sidecar Archivis writes: where two photos of one
// name (a.jpg and a.png; a raw file and the JPEG exported as NAME.NEF.jpg)
// would both write NAME.xmp, each one's names go into its own NAME.EXT.xmp,
// so neither's write takes out the other's.
func TestWriteSidecarsTwoPhotosOfOneName(t *testing.T) {
	t.Run("a.jpg and a.png", func(t *testing.T) {
		r := newSidecarRig(t, map[string]string{"a.jpg": "../imageio/testdata/astronaut.jpg", "a.png": "../imageio/testdata/coffee.jpg"}, 300, 400)
		os.WriteFile(r.path("a.xmp"), []byte(theirSidecar), 0o644)
		r.label("a.jpg", "Ada", 0)
		r.label("a.png", "Bob", 0)
		for i := 0; i < 2; i++ { // a second run changes nothing
			res := r.write(SidecarOptions{})
			if (i == 0 && len(res.Written) != 2) || (i == 1 && res.Unchanged != 2) || len(res.Failed) != 0 {
				t.Fatalf("run %d: %+v", i, res)
			}
			if jpg, png := read(t, r.path("a.jpg.xmp")), read(t, r.path("a.png.xmp")); !strings.Contains(jpg, "<mwg-rs:Name>Ada</mwg-rs:Name>") || strings.Contains(jpg, "Bob") ||
				!strings.Contains(png, "<mwg-rs:Name>Bob</mwg-rs:Name>") || strings.Contains(png, "Ada") {
				t.Fatalf("run %d:\n%s\n%s", i, jpg, png)
			}
			if read(t, r.path("a.xmp")) != theirSidecar {
				t.Fatalf("run %d: the shared sidecar was written:\n%s", i, read(t, r.path("a.xmp")))
			}
		}
	})
	t.Run("a raw file and its export", func(t *testing.T) {
		r := newSidecarRig(t, map[string]string{"X.NEF": fakeNEF, "X.NEF.jpg": "../imageio/testdata/astronaut.jpg"}, 300, 400)
		os.WriteFile(r.path("X.NEF.xmp"), []byte(theirSidecar), 0o644)
		r.label("X.NEF", "Ada", 0)
		r.label("X.NEF.jpg", "Bob", 0)
		for i := 0; i < 2; i++ {
			res := r.write(SidecarOptions{})
			if (i == 0 && len(res.Written) != 2) || (i == 1 && res.Unchanged != 2) || len(res.Failed) != 0 {
				t.Fatalf("run %d: %+v", i, res)
			}
			raw, jpg := read(t, r.path("X.NEF.xmp")), read(t, r.path("X.NEF.jpg.xmp"))
			if !strings.Contains(raw, "<mwg-rs:Name>Ada</mwg-rs:Name>") || strings.Contains(raw, "Bob") || !strings.Contains(raw, `xmp:Rating="5"`) ||
				!strings.Contains(jpg, "<mwg-rs:Name>Bob</mwg-rs:Name>") || strings.Contains(jpg, "Ada") {
				t.Fatalf("run %d:\n%s\n%s", i, raw, jpg)
			}
		}
	})
}

// A photo whose names Archivis wrote into NAME.xmp while it was the only
// photo of that name, and which now shares the name with another, has its
// names moved to its own sidecar: taken out of the shared one where they
// can be told to be this photo's (they are recorded as written for it, and
// for no other photo), left there and said where they can't.
func TestWriteSidecarsOutOfASharedSidecar(t *testing.T) {
	// a.jpg's Ada written into a.xmp, then a.png is there too
	rig := func(t *testing.T) (*sidecarRig, string) {
		r := newSidecarRig(t, map[string]string{"a.jpg": "../imageio/testdata/astronaut.jpg", "a.png": "../imageio/testdata/coffee.jpg"}, 300, 400)
		shared := r.path("a.xmp")
		os.WriteFile(shared, []byte(theirSidecar), 0o644)
		back := r.hide("a.png")
		r.label("a.jpg", "Ada", 0)
		if res := r.write(SidecarOptions{}); len(res.Written) != 1 || res.Written[0] != shared || !strings.Contains(read(t, shared), "<mwg-rs:Name>Ada</mwg-rs:Name>") {
			t.Fatalf("the only photo of its name: %+v", res)
		}
		back()
		return r, shared
	}
	theirsAlone := func(t *testing.T, shared string) {
		t.Helper()
		if got := read(t, shared); !strings.Contains(got, `xmp:Rating="5"`) || strings.Contains(got, "Ada") || strings.Contains(got, "Bob") || strings.Contains(got, "archivis") {
			t.Fatalf("the shared sidecar:\n%s", got)
		}
	}
	t.Run("moved to its own", func(t *testing.T) {
		r, shared := rig(t)
		r.label("a.png", "Bob", 0)
		was := read(t, shared)
		if res := r.write(SidecarOptions{DryRun: true}); len(res.Failed) != 0 || read(t, shared) != was || regular(r.path("a.jpg.xmp")) || regular(r.path("a.png.xmp")) {
			t.Fatalf("dry: %+v", res)
		}
		if w, _ := r.st.SidecarOf(r.ids["a.jpg"]); w == nil || w.Sidecar != shared {
			t.Fatalf("dry: recorded %+v", w)
		}
		res := r.write(SidecarOptions{})
		if len(res.Failed) != 0 || len(res.Left) != 0 {
			t.Fatalf("%+v", res)
		}
		theirsAlone(t, shared)
		if jpg, png := read(t, r.path("a.jpg.xmp")), read(t, r.path("a.png.xmp")); !strings.Contains(jpg, "<mwg-rs:Name>Ada</mwg-rs:Name>") || strings.Contains(jpg, "Bob") ||
			!strings.Contains(png, "<mwg-rs:Name>Bob</mwg-rs:Name>") || strings.Contains(png, "Ada") {
			t.Fatalf("%s\n%s", jpg, png)
		}
		if w, _ := r.st.SidecarOf(r.ids["a.jpg"]); w == nil || w.Sidecar != r.path("a.jpg.xmp") || len(w.Names) != 1 {
			t.Fatalf("recorded %+v", w)
		}
		if res := r.write(SidecarOptions{}); res.Unchanged != 2 || len(res.Written) != 0 {
			t.Fatalf("again: %+v", res)
		}
	})
	t.Run("a remove", func(t *testing.T) {
		r, shared := rig(t)
		if res := r.write(SidecarOptions{Remove: true}); len(res.Failed) != 0 {
			t.Fatalf("%+v", res)
		}
		theirsAlone(t, shared)
		if n, _ := r.st.SidecarsWritten(); n != 0 || regular(r.path("a.jpg.xmp")) {
			t.Fatalf("%d still recorded", n)
		}
	})
	t.Run("whose name it is can't be told", func(t *testing.T) {
		r, shared := rig(t)
		// as before Archivis kept two photos apart: both recorded as having
		// written Ada into the one sidecar
		if err := r.st.RecordSidecar(r.ids["a.png"], shared, "before", []string{"Ada"}); err != nil {
			t.Fatal(err)
		}
		r.label("a.png", "Ada", 0)
		res := r.write(SidecarOptions{})
		if len(res.Failed) != 0 || len(res.Left) != 1 || !strings.Contains(res.Left[0].Why, "Ada") || !strings.Contains(res.Left[0].Why, "a.xmp") {
			t.Fatalf("%+v", res)
		}
		// the first to come left it; for the second it is the only one
		// recorded there, and its own
		theirsAlone(t, shared)
		for _, own := range []string{"a.jpg.xmp", "a.png.xmp"} {
			if !strings.Contains(read(t, r.path(own)), "<mwg-rs:Name>Ada</mwg-rs:Name>") {
				t.Fatalf("%s lacks the name", own)
			}
		}
	})
	t.Run("the other photo's are left in it", func(t *testing.T) {
		r, shared := rig(t)
		// both photos' names in the one sidecar, each recorded as its own
		faces := []xmp.Face{{Name: "Ada", Stored: xmp.Box{X: 0.5, Y: 0.1, W: 0.3, H: 0.2}}, {Name: "Bob", Stored: xmp.Box{X: 0.1, Y: 0.6, W: 0.1, H: 0.1}}}
		both, _, err := xmp.Merge([]byte(theirSidecar), xmp.Names{Faces: faces, Stored: [2]int{300, 400}, Shown: [2]int{300, 400}})
		if err != nil {
			t.Fatal(err)
		}
		os.WriteFile(shared, both, 0o644)
		if err := r.st.RecordSidecar(r.ids["a.png"], shared, "before", []string{"Bob"}); err != nil {
			t.Fatal(err)
		}
		r.label("a.png", "Bob", 0)
		// as each is taken out, the other's is still there, and marked
		var seen []string
		res := r.write(SidecarOptions{Logf: func(string, ...any) {
			if b, err := os.ReadFile(shared); err == nil {
				seen = append(seen, string(b))
			}
		}})
		if len(res.Failed) != 0 || len(res.Left) != 0 {
			t.Fatalf("%+v", res)
		}
		one := false
		for _, b := range seen {
			ada, bob := strings.Contains(b, "<mwg-rs:Name>Ada</mwg-rs:Name>"), strings.Contains(b, "<mwg-rs:Name>Bob</mwg-rs:Name>")
			if ada != bob {
				one = true
				if !strings.Contains(b, "<archivis:Written>True</archivis:Written>") || strings.Count(b, "<rdf:li>Ada</rdf:li>")+strings.Count(b, "<rdf:li>Bob</rdf:li>") != 2 {
					t.Fatalf("the other photo's name lost its mark or its keyword:\n%s", b)
				}
			}
		}
		if !one {
			t.Fatalf("never one without the other: %d looks", len(seen))
		}
		theirsAlone(t, shared)
		if jpg, png := read(t, r.path("a.jpg.xmp")), read(t, r.path("a.png.xmp")); !strings.Contains(jpg, "<mwg-rs:Name>Ada</mwg-rs:Name>") || strings.Contains(jpg, "Bob") ||
			!strings.Contains(png, "<mwg-rs:Name>Bob</mwg-rs:Name>") || strings.Contains(png, "Ada") {
			t.Fatalf("%s\n%s", jpg, png)
		}
	})
}

// A sidecar's size is looked at before it is read. One that grows past what
// Archivis reads between the two is not loaded whole: it is left alone, as
// one that large to begin with.
func TestWriteSidecarsNeverReadsPastTheLimit(t *testing.T) {
	r := newSidecarRig(t, map[string]string{"a.jpg": "../imageio/testdata/astronaut.jpg"}, 300, 400)
	r.label("a.jpg", "Ada", 0)
	side := r.path("a.jpg.xmp")
	if err := os.WriteFile(side, []byte(xmp.NewSidecar), 0o644); err != nil {
		t.Fatal(err)
	}
	grew := 0
	sidecarSized = func(p string) {
		if p == side {
			grew++
			if err := os.Truncate(side, xmp.MaxSidecar+1); err != nil {
				t.Error(err)
			}
		}
	}
	t.Cleanup(func() { sidecarSized = nil })
	res := r.write(SidecarOptions{})
	if grew == 0 || len(res.Written) != 0 || len(res.Failed) != 1 || !strings.Contains(res.Failed[0].Why, "over 16 MB") {
		t.Fatalf("grown %d times: %+v, want it left alone as over 16 MB", grew, res)
	}
	sidecarSized = nil
	if b, err := readSidecarFile(side); !errors.Is(err, errSidecarTooLarge) || len(b) != 0 {
		t.Fatalf("read %d bytes of a sidecar over the limit: %v", len(b), err)
	}
	if err := os.WriteFile(side, []byte(xmp.NewSidecar), 0o644); err != nil {
		t.Fatal(err)
	}
	if b, err := readSidecarFile(side); err != nil || string(b) != xmp.NewSidecar {
		t.Fatalf("a sidecar within the limit: %d bytes, %v", len(b), err)
	}
}
