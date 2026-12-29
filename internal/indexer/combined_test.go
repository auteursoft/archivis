package indexer

import (
	"bytes"
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/auteursoft/archivis/internal/store"
)

// What goes wrong only with the features together: a collection relocated
// (the Storage page) whose photos have sidecars Archivis wrote names into,
// or metadata read from their sidecars.

// combined is a collection of photos at old, each with two faces, catalogued
// as an index leaves them (by their size, date and content), which is then
// moved or copied to the folder to and relocated there.
type combined struct {
	t       *testing.T
	st      *store.Store
	old, to string
	ids     map[string]int64
	log     bytes.Buffer
}

func newCombined(t *testing.T, names ...string) *combined {
	t.Helper()
	base := realTempDir(t)
	r := &combined{t: t, old: filepath.Join(base, "Drive1", "Archive"), to: filepath.Join(base, "Drive2", "Archive"), ids: map[string]int64{}}
	jpg, err := os.ReadFile("../imageio/testdata/coffee.jpg")
	if err != nil {
		t.Fatal(err)
	}
	st, err := store.Open(filepath.Join(base, "c.db"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { st.Close() })
	r.st = st
	var rs []*store.Result
	for i, n := range names {
		p := filepath.Join(r.old, filepath.FromSlash(n))
		if err := os.MkdirAll(filepath.Dir(p), 0o755); err != nil {
			t.Fatal(err)
		}
		// each its own picture, of the same size
		if err := os.WriteFile(p, append(bytes.Clone(jpg), byte('a'+i)), 0o644); err != nil {
			t.Fatal(err)
		}
		fi, _ := os.Stat(p)
		fp, err := Fingerprint(p, fi.Size())
		if err != nil {
			t.Fatal(err)
		}
		res := &store.Result{Photo: store.Photo{Path: p, Size: fi.Size(), MTime: fi.ModTime().Unix(), Fingerprint: fp, Width: 300, Height: 400, Version: store.SchemaVersion}}
		res.Faces = []store.Face{{Ordinal: 0, X1: 0.5, Y1: 0.1, X2: 0.8, Y2: 0.3, Embedding: []byte{1}}, {Ordinal: 1, X1: 0.1, Y1: 0.6, X2: 0.2, Y2: 0.7, Embedding: []byte{1}}}
		rs = append(rs, res)
	}
	if err := st.Save(rs); err != nil {
		t.Fatal(err)
	}
	for i, res := range rs {
		r.ids[names[i]] = res.Photo.ID
	}
	if err := st.RecordRoots([]string{r.old}); err != nil {
		t.Fatal(err)
	}
	return r
}

// label names the photo's first face by hand.
func (r *combined) label(name, person string) {
	r.t.Helper()
	fs, err := r.st.FacesForPhoto(r.ids[name])
	if err != nil || len(fs) == 0 {
		r.t.Fatalf("the faces of %s: %v", name, err)
	}
	if _, err := r.st.LabelFaces(person, []int64{fs[0].ID}); err != nil {
		r.t.Fatal(err)
	}
}

func (r *combined) write(o SidecarOptions) SidecarResult {
	r.t.Helper()
	res, err := WriteSidecars(context.Background(), r.st, o)
	if err != nil {
		r.t.Fatal(err)
	}
	return res
}

// index runs an index of the collections, as the nightly job does.
func (r *combined) index() *Indexer {
	r.t.Helper()
	roots, err := r.st.Roots()
	if err != nil {
		r.t.Fatal(err)
	}
	ix := New(Config{Roots: roots, Workers: 1, Progress: &r.log}, r.st, &Engines{}, Layout{Dir: r.t.TempDir()})
	if err := ix.Run(context.Background()); err != nil {
		r.t.Fatal(err)
	}
	return ix
}

// moveTo moves the collection's folder to the new place, with all that is
// in it, and relocates the collection there.
func (r *combined) moveTo() {
	r.t.Helper()
	if err := os.MkdirAll(filepath.Dir(r.to), 0o755); err != nil {
		r.t.Fatal(err)
	}
	if err := os.Rename(r.old, r.to); err != nil {
		r.t.Fatal(err)
	}
	r.relocate(false)
}

// copyTo copies the collection's files to the new place, the photos with
// their dates and the sidecars (if any are copied) dated an hour later,
// and relocates the collection there; the old files stay. The photos named
// in other are other pictures there, of the same size.
func (r *combined) copyTo(sidecars bool, other ...string) {
	r.t.Helper()
	es, err := os.ReadDir(r.old)
	if err != nil {
		r.t.Fatal(err)
	}
	if err := os.MkdirAll(r.to, 0o755); err != nil {
		r.t.Fatal(err)
	}
	for _, e := range es {
		n := e.Name()
		if isSidecarName(n) && !sidecars {
			continue
		}
		b, err := os.ReadFile(filepath.Join(r.old, n))
		if err != nil {
			r.t.Fatal(err)
		}
		fi, _ := e.Info()
		at := fi.ModTime()
		if isSidecarName(n) {
			at = at.Add(time.Hour)
		}
		for _, o := range other {
			if o == n {
				b[len(b)-1] = 'X'
			}
		}
		if err := os.WriteFile(filepath.Join(r.to, n), b, 0o644); err != nil {
			r.t.Fatal(err)
		}
		os.Chtimes(filepath.Join(r.to, n), at, at)
	}
	r.relocate(len(other) > 0)
}

func (r *combined) relocate(force bool) {
	r.t.Helper()
	if n, err := RelocateCollection(r.st, r.old, r.to, "", force); err != nil || int(n) != len(r.ids) {
		r.t.Fatalf("relocating: %d photos, %v", n, err)
	}
}

// written is what is recorded as written into the photo's sidecar.
func (r *combined) written(name string) store.SidecarWritten {
	r.t.Helper()
	w, err := r.st.SidecarOf(r.ids[name])
	if err != nil {
		r.t.Fatal(err)
	}
	if w == nil {
		return store.SidecarWritten{}
	}
	return *w
}

// writtenLongAgo dates what is recorded as written, so that a record made
// anew is told from one that stands.
func (r *combined) writtenLongAgo() {
	r.t.Helper()
	if _, err := r.st.DB.Exec(`UPDATE sidecar_state SET written_at = 1000`); err != nil {
		r.t.Fatal(err)
	}
}

// The sidecars Archivis wrote names into follow a relocated collection: the
// one beside each photo at the new place is known as the one written, at
// once (the photo's page says where the names are) and at the next write,
// which leaves it as it is; and a remove takes the names out of it.
func TestRelocatedCollectionKeepsItsWrittenSidecars(t *testing.T) {
	rig := func(t *testing.T) *combined {
		r := newCombined(t, "a.jpg", "b.jpg")
		r.label("a.jpg", "Ada")
		r.label("b.jpg", "Bob")
		if res := r.write(SidecarOptions{}); len(res.Written) != 2 {
			t.Fatalf("%+v", res)
		}
		r.writtenLongAgo()
		return r
	}
	// what the next write must find and leave: nothing to write, and the
	// record as it was, at the new place
	settled := func(t *testing.T, r *combined) {
		t.Helper()
		side := filepath.Join(r.to, "a.jpg.xmp")
		was := read(t, side)
		fi, _ := os.Stat(side)
		if res := r.write(SidecarOptions{}); len(res.Written) != 0 || res.Unchanged != 2 || len(res.Failed)+len(res.Skipped)+len(res.Kept) != 0 {
			t.Errorf("the write after the relocation: %+v, want both up to date", res)
		}
		if now, _ := os.Stat(side); read(t, side) != was || !now.ModTime().Equal(fi.ModTime()) {
			t.Fatal("the sidecar was written again")
		}
		if w := r.written("a.jpg"); w.Sidecar != side || w.At != 1000 || len(w.Names) != 1 || w.Names[0] != "Ada" {
			t.Fatalf("recorded as written: %+v, want %s as it was written then", w, side)
		}
	}
	t.Run("moved", func(t *testing.T) {
		r := rig(t)
		r.moveTo()
		// the photo's page, before any index or write
		if w, want := r.written("a.jpg"), filepath.Join(r.to, "a.jpg.xmp"); w.Sidecar != want {
			t.Errorf("after the relocation the names are recorded as written into %s, want %s", w.Sidecar, want)
		}
		if ix := r.index(); ix.Stats.Gaps.Load() != 0 {
			t.Fatalf("gaps: %s", r.log.String())
		}
		settled(t, r)
		if res := r.write(SidecarOptions{Remove: true}); len(res.Written) != 2 || len(res.Failed) != 0 {
			t.Fatalf("remove: %+v", res)
		}
		if n, _ := r.st.SidecarsWritten(); n != 0 || regular(filepath.Join(r.to, "a.jpg.xmp")) || regular(filepath.Join(r.to, "b.jpg.xmp")) {
			t.Fatalf("after the remove %d are still recorded, or a sidecar Archivis made is still there", n)
		}
	})
	t.Run("copied, with other dates", func(t *testing.T) {
		r := rig(t)
		r.copyTo(true)
		r.index()
		settled(t, r)
		// a remove is of the sidecars beside the photos: the old folder's
		// are not the catalogue's any more
		if res := r.write(SidecarOptions{Remove: true}); len(res.Written) != 2 || len(res.Failed) != 0 {
			t.Fatalf("remove: %+v", res)
		}
		if n, _ := r.st.SidecarsWritten(); n != 0 || regular(filepath.Join(r.to, "a.jpg.xmp")) || !strings.Contains(read(t, filepath.Join(r.old, "a.jpg.xmp")), "Ada") {
			t.Fatalf("after the remove %d are still recorded, the new sidecar is still there, or the old folder's was changed", n)
		}
	})
	t.Run("a remove with no write between", func(t *testing.T) {
		r := rig(t)
		r.moveTo()
		r.index()
		if res := r.write(SidecarOptions{Remove: true}); len(res.Written) != 2 || len(res.Failed) != 0 {
			t.Fatalf("remove: %+v", res)
		}
		if n, _ := r.st.SidecarsWritten(); n != 0 || regular(filepath.Join(r.to, "a.jpg.xmp")) || regular(filepath.Join(r.to, "b.jpg.xmp")) {
			t.Fatalf("after the remove %d are still recorded, or a sidecar Archivis made is still there", n)
		}
	})
	// Ada was written into a.xmp, which another program made, while a.jpg
	// was the only photo of its name; a.png is beside it at the new place.
	// Each one's names go into its own sidecar then, and Ada is taken out
	// of the one they share, as in a collection that never moved.
	t.Run("into a sidecar another photo shares now", func(t *testing.T) {
		r := newCombined(t, "a.jpg", "a.png")
		shared := filepath.Join(r.old, "a.xmp")
		if err := os.WriteFile(shared, []byte(theirSidecar), 0o644); err != nil {
			t.Fatal(err)
		}
		away := filepath.Join(t.TempDir(), "a.png")
		if err := os.Rename(filepath.Join(r.old, "a.png"), away); err != nil {
			t.Fatal(err)
		}
		r.label("a.jpg", "Ada")
		if res := r.write(SidecarOptions{}); len(res.Written) != 1 || res.Written[0] != shared {
			t.Fatalf("the only photo of its name: %+v", res)
		}
		if err := os.Rename(away, filepath.Join(r.old, "a.png")); err != nil {
			t.Fatal(err)
		}
		r.moveTo()
		r.index()
		if res := r.write(SidecarOptions{}); len(res.Failed) != 0 || len(res.Left) != 0 {
			t.Fatalf("%+v", res)
		}
		if own := read(t, filepath.Join(r.to, "a.jpg.xmp")); !strings.Contains(own, "<mwg-rs:Name>Ada</mwg-rs:Name>") {
			t.Fatalf("a.jpg's own sidecar:\n%s", own)
		}
		if got := read(t, filepath.Join(r.to, "a.xmp")); strings.Contains(got, "Ada") || !strings.Contains(got, `xmp:Rating="5"`) {
			t.Fatalf("Ada is still in the sidecar the two photos share, where no remove will find it:\n%s", got)
		}
	})
}

// Photos in slow storage keep the sidecars Archivis wrote (they are moved
// there with the photos), so a slow-storage location set again where its
// drive is now takes what is recorded as written along too.
func TestStorageSetAgainKeepsItsWrittenSidecars(t *testing.T) {
	r := newCombined(t, "a.jpg", "b.jpg")
	cold := filepath.Join(filepath.Dir(filepath.Dir(r.old)), "cold")
	if err := os.MkdirAll(cold, 0o755); err != nil {
		t.Fatal(err)
	}
	if _, err := SetFlagDir(r.st, store.FlagSlow, cold, true); err != nil {
		t.Fatal(err)
	}
	r.label("a.jpg", "Ada")
	if res := r.write(SidecarOptions{}); len(res.Written) != 1 {
		t.Fatalf("%+v", res)
	}
	if err := r.st.SetFlag(0, r.ids["a.jpg"], store.FlagSlow); err != nil {
		t.Fatal(err)
	}
	if a, err := ApplyFlags(context.Background(), r.st, FlagApplyOptions{}); err != nil || len(a.Slow) != 1 || a.Sidecars != 1 {
		t.Fatalf("%+v %v", a, err)
	}
	// the next write finds the sidecar that went along
	inCold := filepath.Join(cold, "Archive", "a.jpg.xmp")
	if res := r.write(SidecarOptions{}); len(res.Written) != 0 || len(res.Failed) != 0 || r.written("a.jpg").Sidecar != inCold {
		t.Fatalf("in slow storage: %+v, recorded %+v", res, r.written("a.jpg"))
	}
	r.writtenLongAgo()
	remounted := filepath.Join(filepath.Dir(cold), "Volumes", "ColdDrive")
	os.MkdirAll(filepath.Dir(remounted), 0o755)
	if err := os.Rename(cold, remounted); err != nil {
		t.Fatal(err)
	}
	if c, err := SetStorage(r.st, store.FlagSlow, remounted, true); err != nil || !c.Relocated || c.Photos != 1 {
		t.Fatalf("%+v %v", c, err)
	}
	side := filepath.Join(remounted, "Archive", "a.jpg.xmp")
	if w := r.written("a.jpg"); w.Sidecar != side {
		t.Errorf("after the location was set again the names are recorded as written into %s, want %s", w.Sidecar, side)
	}
	fi, _ := os.Stat(side)
	if res := r.write(SidecarOptions{}); len(res.Written) != 0 || res.Unchanged != 1 {
		t.Errorf("the write after: %+v, want it up to date", res)
	}
	if now, _ := os.Stat(side); !now.ModTime().Equal(fi.ModTime()) {
		t.Fatal("the sidecar was written again")
	}
	if w := r.written("a.jpg"); w.Sidecar != side || w.At != 1000 {
		t.Fatalf("recorded as written: %+v, want %s as it was written then", w, side)
	}
	if res := r.write(SidecarOptions{Remove: true}); len(res.Written) != 1 || regular(side) {
		t.Fatalf("remove: %+v", res)
	}
}

// A relocated photo that turns out not to be the file at its new path goes
// back to where it was relocated from, and what is recorded as written into
// its sidecar goes back with it: the sidecar beside the other picture is
// not this photo's.
func TestRelocatedOntoOtherContentKeepsItsWrittenSidecar(t *testing.T) {
	r := newCombined(t, "a.jpg", "b.jpg")
	r.label("a.jpg", "Ada")
	r.label("b.jpg", "Bob")
	if res := r.write(SidecarOptions{}); len(res.Written) != 2 {
		t.Fatalf("%+v", res)
	}
	r.writtenLongAgo()
	r.copyTo(true, "b.jpg")
	if ix := r.index(); ix.Stats.Gaps.Load() != 1 {
		t.Fatalf("gaps %d, want 1:\n%s", ix.Stats.Gaps.Load(), r.log.String())
	}
	oldB := filepath.Join(r.old, "b.jpg")
	if k, _ := r.st.Lookup(oldB); k == nil || k.ID != r.ids["b.jpg"] {
		t.Fatalf("b.jpg did not go back to %s", oldB)
	}
	if w := r.written("b.jpg"); w.Sidecar != oldB+".xmp" || w.At != 1000 {
		t.Fatalf("the photo that went back is recorded as written into %s (at %d), want %s as it was", w.Sidecar, w.At, oldB+".xmp")
	}
	if w, want := r.written("a.jpg"), filepath.Join(r.to, "a.jpg.xmp"); w.Sidecar != want {
		t.Fatalf("a.jpg is recorded as written into %s, want %s", w.Sidecar, want)
	}
	fi, _ := os.Stat(oldB + ".xmp")
	if res := r.write(SidecarOptions{}); len(res.Written) != 0 || res.Unchanged != 2 {
		t.Fatalf("the write after: %+v", res)
	}
	if now, _ := os.Stat(oldB + ".xmp"); !now.ModTime().Equal(fi.ModTime()) {
		t.Fatal("the sidecar of the photo that went back was written again")
	}
}

// meta is what was read of the photo's own metadata.
func (r *combined) meta(name string) store.FileMeta {
	r.t.Helper()
	m, err := r.st.FileMetaOf(r.ids[name])
	if err != nil {
		r.t.Fatal(err)
	}
	if m == nil {
		return store.FileMeta{}
	}
	return *m
}

// What a photo's metadata was read from is recorded by the sidecars' whole
// paths (photo_meta's sidecar, and sidecars with their sizes and dates),
// and a relocation leaves those as they were. The index that confirms each
// relocated photo reads its metadata once more, from the sidecars beside
// it at the new place, and the index after that finds nothing to read: no
// sidecar at the old path is named for good, and none is read on every run.
func TestRelocatedCollectionReadsItsSidecarsAgainOnce(t *testing.T) {
	day := time.Now().Add(-24 * time.Hour)
	rig := func(t *testing.T) *combined {
		r := newCombined(t, "a.jpg", "b.jpg", "c.jpg")
		write(t, filepath.Join(r.old, "a.jpg.xmp"), []byte(packet("Its own", "one")), day)
		write(t, filepath.Join(r.old, "b.jpg.xmp"), []byte(packet("Bee")), day)
		write(t, filepath.Join(r.old, "c.xmp"), []byte(packet("Shared")), day) // c.jpg has none of its own
		if ix := r.index(); ix.Stats.Meta.Load() != 3 {
			t.Fatalf("read the sidecars of %d photos, want 3", ix.Stats.Meta.Load())
		}
		if ix := r.index(); ix.Stats.Meta.Load() != 0 {
			t.Fatalf("read %d again before any relocation", ix.Stats.Meta.Load())
		}
		if m := r.meta("a.jpg"); m.Sidecar != filepath.Join(r.old, "a.jpg.xmp") || !strings.HasPrefix(m.Sidecars, r.old) {
			t.Fatalf("recorded as read from %q (%q)", m.Sidecar, m.Sidecars)
		}
		return r
	}
	// at reports whether the photo's metadata is recorded as read from the
	// sidecar side, and no other
	at := func(m store.FileMeta, side string) bool {
		return m.Sidecar == side && strings.HasPrefix(m.Sidecars, side+"\t") && strings.Count(m.Sidecars, "\n") == 1
	}
	t.Run("moved", func(t *testing.T) {
		r := rig(t)
		r.moveTo()
		// until an index has run, what was read stands, as read at the old place
		if m := r.meta("a.jpg"); m.Title != "Its own" || !at(m, filepath.Join(r.old, "a.jpg.xmp")) {
			t.Fatalf("after the relocation: %+v", m)
		}
		ix := r.index()
		if ix.Stats.Gaps.Load() != 0 || ix.Stats.Queued.Load() != 3 || ix.Stats.Indexed.Load() != 0 {
			t.Fatalf("the index after: %d gaps, %d read, %d analysed\n%s", ix.Stats.Gaps.Load(), ix.Stats.Queued.Load(), ix.Stats.Indexed.Load(), r.log.String())
		}
		for name, side := range map[string]string{"a.jpg": "a.jpg.xmp", "b.jpg": "b.jpg.xmp", "c.jpg": "c.xmp"} {
			if m := r.meta(name); !at(m, filepath.Join(r.to, side)) || m.Title == "" {
				t.Errorf("%s is recorded as read from %q (%q), title %q; want %s", name, m.Sidecar, m.Sidecars, m.Title, filepath.Join(r.to, side))
			}
		}
		var n int
		if r.st.DB.QueryRow(`SELECT COUNT(*) FROM photo_keywords WHERE key = 'one'`).Scan(&n); n != 1 {
			t.Errorf("the keyword is on %d photos, want 1", n)
		}
		// settled: the next index reads nothing
		if ix := r.index(); ix.Stats.Queued.Load() != 0 || ix.Stats.Meta.Load() != 0 || ix.Stats.Unchanged.Load() != 3 {
			t.Fatalf("the second index after read %d photos and %d sidecars again", ix.Stats.Queued.Load(), ix.Stats.Meta.Load())
		}
	})
	// b.jpg is another picture at the new place: the photo goes back, with
	// what was read of it where it was; what the sidecar beside the other
	// picture says is that new photo's
	t.Run("onto another picture", func(t *testing.T) {
		r := rig(t)
		r.copyTo(true, "b.jpg")
		write(t, filepath.Join(r.to, "b.jpg.xmp"), []byte(packet("Not bee")), day)
		if ix := r.index(); ix.Stats.Gaps.Load() != 1 {
			t.Fatalf("gaps %d, want 1:\n%s", ix.Stats.Gaps.Load(), r.log.String())
		}
		if m := r.meta("b.jpg"); m.Title != "Bee" || !at(m, filepath.Join(r.old, "b.jpg.xmp")) {
			t.Fatalf("the photo that went back: %+v", m)
		}
		k, err := r.st.Lookup(filepath.Join(r.to, "b.jpg"))
		if err != nil || k == nil || k.ID == r.ids["b.jpg"] || k.Sidecar != filepath.Join(r.to, "b.jpg.xmp") {
			t.Fatalf("the picture found there: %+v %v", k, err)
		}
		if m, _ := r.st.FileMetaOf(k.ID); m == nil || m.Title != "Not bee" {
			t.Fatalf("the picture found there says %+v", m)
		}
		if ix := r.index(); ix.Stats.Queued.Load() != 0 || ix.Stats.Meta.Load() != 0 {
			t.Fatalf("the second index after read %d photos and %d sidecars again", ix.Stats.Queued.Load(), ix.Stats.Meta.Load())
		}
	})
}

// sidecarsIn lists the sidecars in dir, by name.
func sidecarsIn(t *testing.T, dir string) []string {
	t.Helper()
	es, err := os.ReadDir(dir)
	if err != nil {
		t.Fatal(err)
	}
	var out []string
	for _, e := range es {
		if isSidecarName(e.Name()) {
			out = append(out, e.Name())
		}
	}
	return out
}

// Until an index has confirmed that the file at a relocated photo's new
// path is the photo, no sidecar is written beside it, and what Archivis
// wrote for it before is neither taken out nor forgotten: the file may be
// another picture, and the photo may yet go back to where it was. The index
// confirms it (or sends it back), and the write or remove after that goes
// ahead.
func TestSidecarsWaitForARelocatedPhotoToBeConfirmed(t *testing.T) {
	waits := func(t *testing.T, res SidecarResult) {
		t.Helper()
		if len(res.Written) != 0 || len(res.Failed) != 0 || len(res.Skipped) != 2 || !strings.Contains(res.Skipped[0].Why, "relocated") {
			t.Fatalf("before any index: %+v, want both photos left until they are confirmed", res)
		}
	}
	// the photos were copied without sidecars, and b.jpg is another picture
	// at the new place: Bob's name must not go beside it
	t.Run("a write", func(t *testing.T) {
		r := newCombined(t, "a.jpg", "b.jpg")
		r.label("a.jpg", "Ada")
		r.label("b.jpg", "Bob")
		r.copyTo(false, "b.jpg")
		for _, dry := range []bool{true, false} {
			waits(t, r.write(SidecarOptions{DryRun: dry}))
		}
		if got := sidecarsIn(t, r.to); len(got) != 0 {
			t.Fatalf("written beside photos not yet confirmed: %v", got)
		}
		// nor is what the file there says taken for the photo's
		if m, _ := r.st.FileMetaOf(r.ids["b.jpg"]); m != nil {
			t.Fatalf("the metadata of the file at the new path was recorded: %+v", m)
		}
		if ix := r.index(); ix.Stats.Gaps.Load() != 1 {
			t.Fatalf("gaps %d, want 1:\n%s", ix.Stats.Gaps.Load(), r.log.String())
		}
		if res := r.write(SidecarOptions{}); len(res.Written) != 2 || len(res.Skipped) != 0 {
			t.Fatalf("once confirmed: %+v", res)
		}
		if a := read(t, filepath.Join(r.to, "a.jpg.xmp")); !strings.Contains(a, "<mwg-rs:Name>Ada</mwg-rs:Name>") {
			t.Fatalf("the confirmed photo's sidecar:\n%s", a)
		}
		// the photo that went back has its name beside it there, and the
		// other picture has none
		if b := read(t, filepath.Join(r.old, "b.jpg.xmp")); !strings.Contains(b, "<mwg-rs:Name>Bob</mwg-rs:Name>") || regular(filepath.Join(r.to, "b.jpg.xmp")) {
			t.Fatalf("Bob's name is not beside his photo alone:\n%s", b)
		}
	})
	// the sidecars written before were copied along: a remove before the
	// index leaves them, and what is recorded, so that the remove after it
	// still finds the one beside the photo that went back
	t.Run("a remove", func(t *testing.T) {
		r := newCombined(t, "a.jpg", "b.jpg")
		r.label("a.jpg", "Ada")
		r.label("b.jpg", "Bob")
		if res := r.write(SidecarOptions{}); len(res.Written) != 2 {
			t.Fatalf("%+v", res)
		}
		r.copyTo(true, "b.jpg")
		for _, dry := range []bool{true, false} {
			waits(t, r.write(SidecarOptions{Remove: true, DryRun: dry}))
		}
		if n, _ := r.st.SidecarsWritten(); n != 2 || !strings.Contains(read(t, filepath.Join(r.to, "a.jpg.xmp")), "Ada") {
			t.Fatalf("%d still recorded as written, want 2, and the sidecars as they were", n)
		}
		r.index()
		if res := r.write(SidecarOptions{Remove: true}); len(res.Written) != 2 || len(res.Skipped) != 0 || len(res.Failed) != 0 {
			t.Fatalf("the remove once confirmed: %+v", res)
		}
		if n, _ := r.st.SidecarsWritten(); n != 0 || regular(filepath.Join(r.to, "a.jpg.xmp")) || regular(filepath.Join(r.old, "b.jpg.xmp")) {
			t.Fatalf("after the remove %d are recorded, or a sidecar beside a photo still holds Archivis's names", n)
		}
	})
}

// archivis meta backfill does not read a relocated photo that no index has
// confirmed yet: what the file at its new path says may be another
// picture's. It was kept from it only by the file's date not being the 0
// such a photo is catalogued with, so a file dated 1970 was read. The index
// that confirms the photo reads it; one that went back is the backfill's
// again, where it is.
func TestBackfillMetaWaitsForARelocatedPhotoToBeConfirmed(t *testing.T) {
	day := time.Now().Add(-24 * time.Hour)
	for name, epoch := range map[string]bool{"copied with their dates": false, "files dated 1970": true} {
		t.Run(name, func(t *testing.T) {
			r := newCombined(t, "a.jpg", "b.jpg")
			write(t, filepath.Join(r.old, "a.jpg.xmp"), []byte(packet("Its own")), day)
			write(t, filepath.Join(r.old, "b.jpg.xmp"), []byte(packet("Bee")), day)
			r.copyTo(true, "b.jpg")
			write(t, filepath.Join(r.to, "b.jpg.xmp"), []byte(packet("Not bee")), day)
			if epoch {
				for _, n := range []string{"a.jpg", "b.jpg"} {
					if err := os.Chtimes(filepath.Join(r.to, n), time.Unix(0, 0), time.Unix(0, 0)); err != nil {
						t.Fatal(err)
					}
				}
			}
			b, err := BackfillMetaStats(context.Background(), r.st, time.Time{})
			if err != nil || b.Read != 0 || b.Left != 2 || b.Unconfirmed != 2 || !strings.Contains(b.First, "relocated") {
				t.Fatalf("before any index: %+v %v, want nothing read, and both said to wait for the index", b, err)
			}
			if m := r.meta("b.jpg"); m.Title != "" || m.Sidecar != "" {
				t.Fatalf("what the other picture's sidecar says was recorded for the photo: %+v", m)
			}
			if ix := r.index(); ix.Stats.Gaps.Load() != 1 {
				t.Fatalf("gaps %d, want 1:\n%s", ix.Stats.Gaps.Load(), r.log.String())
			}
			if m := r.meta("a.jpg"); m.Title != "Its own" || m.Sidecar != filepath.Join(r.to, "a.jpg.xmp") {
				t.Fatalf("the confirmed photo: %+v", m)
			}
			// the photo that went back is outside any collection: read
			// where it is, by the backfill
			if b, err := BackfillMetaStats(context.Background(), r.st, time.Time{}); err != nil || b.Read != 1 || b.Left != 0 {
				t.Fatalf("once confirmed: %+v %v", b, err)
			}
			if m := r.meta("b.jpg"); m.Title != "Bee" || m.Sidecar != filepath.Join(r.old, "b.jpg.xmp") {
				t.Fatalf("the photo that went back: %+v", m)
			}
		})
	}
}
