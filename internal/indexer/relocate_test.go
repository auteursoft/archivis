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

// relocated is a collection of three photos (a.jpg, b.jpg, c.jpg), indexed
// at old and then relocated to a copy of it at to, where b.jpg is another
// picture of the same size: a and b are starred, and b is flagged for
// deletion. The files at old are still there.
type relocated struct {
	t       *testing.T
	st      *store.Store
	old, to string
	trash   string
	ids     map[string]int64
	log     bytes.Buffer
}

func newRelocated(t *testing.T) *relocated {
	t.Helper()
	base := realTempDir(t)
	r := &relocated{t: t, old: filepath.Join(base, "Drive1", "Archive"), to: filepath.Join(base, "Drive2", "Archive"),
		trash: filepath.Join(base, "trash"), ids: map[string]int64{}}
	jpg, err := os.ReadFile("../imageio/testdata/coffee.jpg")
	if err != nil {
		t.Fatal(err)
	}
	for _, d := range []string{r.old, r.to, r.trash} {
		if err := os.MkdirAll(d, 0o755); err != nil {
			t.Fatal(err)
		}
	}
	names := []string{"a.jpg", "b.jpg", "c.jpg"}
	for _, n := range names {
		if err := os.WriteFile(filepath.Join(r.old, n), append(bytes.Clone(jpg), n[0]), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	st, err := store.Open(filepath.Join(base, "c.db"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { st.Close() })
	r.st = st
	if err := st.RecordRoots([]string{r.old}); err != nil {
		t.Fatal(err)
	}
	if ix := r.index(Config{}); ix.Stats.Indexed.Load() != 3 {
		t.Fatalf("indexed %d, want 3", ix.Stats.Indexed.Load())
	}
	for _, n := range names {
		k, err := st.Lookup(filepath.Join(r.old, n))
		if err != nil || k == nil {
			t.Fatalf("%s: %+v %v", n, k, err)
		}
		r.ids[n] = k.ID
	}
	for _, n := range []string{"a.jpg", "b.jpg"} {
		if err := st.SetStar(0, r.ids[n], true); err != nil {
			t.Fatal(err)
		}
	}
	if err := st.SetFlag(0, r.ids["b.jpg"], store.FlagDelete); err != nil {
		t.Fatal(err)
	}
	if _, err := SetFlagDir(st, store.FlagDelete, r.trash, true); err != nil {
		t.Fatal(err)
	}
	// the copy: b.jpg is another picture there, of the same size
	for _, n := range names {
		b := append(bytes.Clone(jpg), n[0])
		if n == "b.jpg" {
			b[len(b)-1] = 'X'
		}
		if err := os.WriteFile(filepath.Join(r.to, n), b, 0o644); err != nil {
			t.Fatal(err)
		}
	}
	if n, err := RelocateCollection(st, r.old, r.to, "", true); err != nil || n != 3 {
		t.Fatalf("relocating: %d %v", n, err)
	}
	return r
}

// index runs an index of the collections, as the nightly job does.
func (r *relocated) index(cfg Config) *Indexer {
	r.t.Helper()
	roots, err := r.st.Roots()
	if err != nil {
		r.t.Fatal(err)
	}
	cfg.Roots, cfg.Workers, cfg.Progress = roots, 1, &r.log
	ix := New(cfg, r.st, &Engines{}, Layout{Dir: r.t.TempDir()})
	if err := ix.Run(context.Background()); err != nil {
		r.t.Fatal(err)
	}
	return ix
}

func (r *relocated) photo(id int64) store.Photo {
	r.t.Helper()
	ps, err := r.st.Photos([]int64{id})
	if err != nil || len(ps) != 1 {
		r.t.Fatalf("photo %d: %v %v", id, ps, err)
	}
	return ps[0]
}

func (r *relocated) starred(id int64) bool {
	r.t.Helper()
	s, err := r.st.Starred(0, []int64{id})
	if err != nil {
		r.t.Fatal(err)
	}
	return s[id]
}

func (r *relocated) flagOf(id int64) int {
	r.t.Helper()
	f, err := r.st.Flags(0, []int64{id})
	if err != nil {
		r.t.Fatal(err)
	}
	return f[id]
}

// keptApart checks what an index after the relocation must leave: the
// photo b where it was relocated from, as it was, with its star and its
// flag; the other picture found at b's new path catalogued as a new photo,
// with neither; a and c confirmed where they are now; and a gap counted,
// with both paths said.
func (r *relocated) keptApart(ix *Indexer) {
	r.t.Helper()
	t := r.t
	oldB, newB := filepath.Join(r.old, "b.jpg"), filepath.Join(r.to, "b.jpg")
	b := r.photo(r.ids["b.jpg"])
	fi, _ := os.Stat(oldB)
	fp, _ := Fingerprint(oldB, fi.Size())
	if b.Path != oldB || b.Fingerprint != fp || b.MTime != fi.ModTime().Unix() {
		t.Fatalf("the photo relocated onto another picture is catalogued at %s (fingerprint %s, date %d), want %s as it was (%s, %d)",
			b.Path, b.Fingerprint, b.MTime, oldB, fp, fi.ModTime().Unix())
	}
	if !r.starred(b.ID) || r.flagOf(b.ID) != store.FlagDelete {
		t.Fatalf("it lost what it was given: starred %v, flag %d", r.starred(b.ID), r.flagOf(b.ID))
	}
	k, err := r.st.Lookup(newB)
	if err != nil || k == nil || k.ID == b.ID {
		t.Fatalf("the picture found at %s is not catalogued as a new photo: %+v %v", newB, k, err)
	}
	if r.starred(k.ID) || r.flagOf(k.ID) != store.FlagNone {
		t.Fatalf("the new photo took over a star or a flag: starred %v, flag %d", r.starred(k.ID), r.flagOf(k.ID))
	}
	for _, n := range []string{"a.jpg", "c.jpg"} {
		p := r.photo(r.ids[n])
		fi, _ := os.Stat(filepath.Join(r.to, n))
		if p.Path != filepath.Join(r.to, n) || p.MTime != fi.ModTime().Unix() {
			t.Fatalf("%s was not confirmed where it is now: %s, date %d", n, p.Path, p.MTime)
		}
	}
	if !r.starred(r.ids["a.jpg"]) {
		t.Fatal("a.jpg lost its star")
	}
	if g := ix.Stats.Gaps.Load(); g != 1 {
		t.Fatalf("gaps %d, want 1 (index --prune must wait)", g)
	}
	if log := r.log.String(); !strings.Contains(log, newB) || !strings.Contains(log, oldB) || !strings.Contains(log, "outside any collection") {
		t.Fatalf("the log does not say both paths, and that the photo is outside any collection:\n%s", log)
	}
}

// A relocated photo whose file at the new path is another picture is never
// saved over: it goes back to where it was relocated from, with what
// people gave it, and the picture found is a new photo. So a flag given to
// the one never moves the other.
func TestRelocatedOntoOtherContentKeepsItsRecord(t *testing.T) {
	r := newRelocated(t)
	r.keptApart(r.index(Config{}))
	// the flag moves the picture it was given to, not the one found
	a, err := ApplyFlags(context.Background(), r.st, FlagApplyOptions{})
	if err != nil {
		t.Fatal(err)
	}
	if !exists(filepath.Join(r.to, "b.jpg")) {
		t.Fatalf("the picture that was never flagged was moved: %+v", a)
	}
	if len(a.Deleted) != 1 || a.Deleted[0] != filepath.Join(r.old, "b.jpg") || exists(filepath.Join(r.old, "b.jpg")) {
		t.Fatalf("the flagged picture, still at its old path, was not the one moved: %+v", a)
	}
	// and nothing more happens on later runs
	r.log.Reset()
	if ix := r.index(Config{}); ix.Stats.Gaps.Load() != 0 || ix.Stats.Indexed.Load() != 0 {
		t.Fatalf("the next run: gaps %d, analysed %d\n%s", ix.Stats.Gaps.Load(), ix.Stats.Indexed.Load(), r.log.String())
	}
}

// index --force analyses every file again, and still never saves over a
// relocated photo that is another picture; one that is the same picture is
// analysed again in place, and confirmed.
func TestRelocatedOntoOtherContentKeepsItsRecordForced(t *testing.T) {
	r := newRelocated(t)
	ix := r.index(Config{Force: true})
	r.keptApart(ix)
	if ix.Stats.Indexed.Load() != 3 {
		t.Fatalf("analysed %d, want all 3 again", ix.Stats.Indexed.Load())
	}
	r.log.Reset()
	if ix := r.index(Config{}); ix.Stats.Gaps.Load() != 0 || ix.Stats.Indexed.Load() != 0 {
		t.Fatalf("the next run: gaps %d, analysed %d\n%s", ix.Stats.Gaps.Load(), ix.Stats.Indexed.Load(), r.log.String())
	}
}

// Where the photo was relocated from is catalogued again (another record
// has its old path): it can't go back, so it stays, unchanged, without its
// flags or the note of a move, and the picture found is not catalogued. A
// gap, every run, until someone settles it.
func TestRelocatedOntoOtherContentOldPathTaken(t *testing.T) {
	r := newRelocated(t)
	oldB, newB := filepath.Join(r.old, "b.jpg"), filepath.Join(r.to, "b.jpg")
	before := r.photo(r.ids["b.jpg"])
	if err := r.st.Save([]*store.Result{{Photo: store.Photo{Path: oldB, Size: 1, MTime: 1, Fingerprint: "other", Version: store.SchemaVersion}}}); err != nil {
		t.Fatal(err)
	}
	if err := r.st.StartMove(before.ID, store.FlagDelete, newB, filepath.Join(r.trash, "Archive", "b.jpg")); err != nil {
		t.Fatal(err)
	}
	for run := 1; run <= 2; run++ {
		r.log.Reset()
		ix := r.index(Config{})
		b := r.photo(before.ID)
		if b.Path != newB || b.Fingerprint != before.Fingerprint {
			t.Fatalf("run %d: the record is at %s with fingerprint %s, want it left at %s with %s", run, b.Path, b.Fingerprint, newB, before.Fingerprint)
		}
		if !r.starred(b.ID) {
			t.Fatalf("run %d: it lost its star", run)
		}
		if f := r.flagOf(b.ID); f != store.FlagNone {
			t.Fatalf("run %d: it kept the flag %d, which could move the picture found there", run, f)
		}
		if ms, _ := r.st.MovesStarted(); len(ms) != 0 {
			t.Fatalf("run %d: the note of a move stayed: %+v", run, ms)
		}
		if g := ix.Stats.Gaps.Load(); g != 1 {
			t.Fatalf("run %d: gaps %d, want 1", run, g)
		}
		if log := r.log.String(); !strings.Contains(log, newB) || !strings.Contains(log, oldB) {
			t.Fatalf("run %d: the log does not say both paths:\n%s", run, log)
		}
	}
	if a, err := ApplyFlags(context.Background(), r.st, FlagApplyOptions{}); err != nil || len(a.Deleted) != 0 || !exists(newB) {
		t.Fatalf("a file was moved: %+v %v", a, err)
	}
}

// A photo relocated by a version that did not record where from (its date
// 0, as that version left it) is treated the same when it can't be
// confirmed: never saved over, its flags removed.
func TestRelocatedBeforeOldPathsWereRecorded(t *testing.T) {
	r := newRelocated(t)
	newB := filepath.Join(r.to, "b.jpg")
	before := r.photo(r.ids["b.jpg"])
	if _, err := r.st.DB.Exec(`UPDATE photo_relocated SET old_path = ''`); err != nil {
		t.Fatal(err)
	}
	ix := r.index(Config{})
	b := r.photo(before.ID)
	if b.Path != newB || b.Fingerprint != before.Fingerprint || !r.starred(b.ID) || r.flagOf(b.ID) != store.FlagNone {
		t.Fatalf("%+v, starred %v, flag %d", b, r.starred(b.ID), r.flagOf(b.ID))
	}
	if ix.Stats.Gaps.Load() != 1 {
		t.Fatalf("gaps %d, want 1", ix.Stats.Gaps.Load())
	}
	// a and c, the same files, are confirmed all the same
	for _, n := range []string{"a.jpg", "c.jpg"} {
		if k, _ := r.st.Lookup(filepath.Join(r.to, n)); k == nil || k.ID != r.ids[n] || k.Unconfirmed {
			t.Fatalf("%s: %+v", n, k)
		}
	}
}

// A relocated photo whose file is renamed in the copy: the picture now at
// its path is not it, and the photo is found by its content at the new
// name, where its record follows, as a moved file's does.
func TestRelocatedAndRenamedIsFoundByContent(t *testing.T) {
	r := newRelocated(t)
	// a.jpg's picture is at moved.jpg in the copy
	renamed := filepath.Join(r.to, "moved.jpg")
	if err := os.Rename(filepath.Join(r.to, "a.jpg"), renamed); err != nil {
		t.Fatal(err)
	}
	if err := os.RemoveAll(r.old); err != nil { // the old drive is gone
		t.Fatal(err)
	}
	r.index(Config{})
	if a := r.photo(r.ids["a.jpg"]); a.Path != renamed || !r.starred(a.ID) {
		t.Fatalf("a.jpg's record is at %s (starred %v), want it at %s with its star", a.Path, r.starred(a.ID), renamed)
	}
	if k, _ := r.st.Lookup(renamed); k == nil || k.Unconfirmed {
		t.Fatalf("found by its content, it is still to be confirmed: %+v", k)
	}
}

// legacyRelocated is a collection of photos catalogued before whole files
// were read (by their size and their first and last 64 KiB), each file
// long enough to have a middle those leave out, and starred.
type legacyRelocated struct {
	t       *testing.T
	st      *store.Store
	old, to string
	ids     map[string]int64
	log     bytes.Buffer
}

func newLegacyRelocated(t *testing.T, names ...string) *legacyRelocated {
	t.Helper()
	base := realTempDir(t)
	r := &legacyRelocated{t: t, old: filepath.Join(base, "Drive1", "Archive"), to: filepath.Join(base, "Drive2", "Archive"), ids: map[string]int64{}}
	jpg, err := os.ReadFile("../imageio/testdata/coffee.jpg")
	if err != nil {
		t.Fatal(err)
	}
	for _, d := range []string{r.old, filepath.Dir(r.to)} {
		if err := os.MkdirAll(d, 0o755); err != nil {
			t.Fatal(err)
		}
	}
	for _, n := range names {
		b := append(append(bytes.Clone(jpg), make([]byte, 100_000)...), n[0])
		if err := os.WriteFile(filepath.Join(r.old, n), b, 0o644); err != nil {
			t.Fatal(err)
		}
	}
	st, err := store.Open(filepath.Join(base, "c.db"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { st.Close() })
	r.st = st
	if err := st.RecordRoots([]string{r.old}); err != nil {
		t.Fatal(err)
	}
	r.index()
	for _, n := range names {
		p := filepath.Join(r.old, n)
		k, err := st.Lookup(p)
		if err != nil || k == nil {
			t.Fatalf("%s: %+v %v", n, k, err)
		}
		r.ids[n] = k.ID
		lfp, err := LegacyFingerprint(p, k.Size)
		if err != nil {
			t.Fatal(err)
		}
		if _, err := st.DB.Exec(`UPDATE photos SET fingerprint = ? WHERE id = ?`, lfp, k.ID); err != nil {
			t.Fatal(err)
		}
		if err := st.SetStar(0, k.ID, true); err != nil {
			t.Fatal(err)
		}
	}
	return r
}

func (r *legacyRelocated) index() *Indexer {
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

// copyTo copies the file n to the new folder with another date, as a copy
// that does not keep dates leaves it; with changed, a byte in its middle
// (which the earlier fingerprint does not cover) is another.
func (r *legacyRelocated) copyTo(n string, changed bool) {
	r.t.Helper()
	b, err := os.ReadFile(filepath.Join(r.old, n))
	if err != nil {
		r.t.Fatal(err)
	}
	if changed {
		b[120_000] ^= 0xff
	}
	p := filepath.Join(r.to, n)
	if err := os.MkdirAll(r.to, 0o755); err != nil {
		r.t.Fatal(err)
	}
	if err := os.WriteFile(p, b, 0o644); err != nil {
		r.t.Fatal(err)
	}
	fi, _ := os.Stat(filepath.Join(r.old, n))
	later := fi.ModTime().Add(time.Hour)
	if err := os.Chtimes(p, later, later); err != nil {
		r.t.Fatal(err)
	}
}

// where says where the photo first catalogued as n is now, whether it has
// its star, and whether another photo is catalogued at n in the new folder.
func (r *legacyRelocated) where(n string) (path string, starred, anew bool) {
	r.t.Helper()
	ps, err := r.st.Photos([]int64{r.ids[n]})
	if err != nil || len(ps) != 1 {
		r.t.Fatalf("%s: %v %v", n, ps, err)
	}
	s, err := r.st.Starred(0, []int64{r.ids[n]})
	if err != nil {
		r.t.Fatal(err)
	}
	k, err := r.st.Lookup(filepath.Join(r.to, n))
	if err != nil {
		r.t.Fatal(err)
	}
	return ps[0].Path, s[r.ids[n]], k != nil && k.ID != r.ids[n]
}

// A relocated photo catalogued before whole files were read is not
// confirmed by its size and edges alone: a file in the copy changed in its
// middle is another picture, and does not take the photo's star. One the
// same byte for byte as the file still at the old path is confirmed, and so
// is one that can be compared with nothing, as a moved file is.
func TestRelocatedLegacyPhotoIsNotConfirmedByItsEdges(t *testing.T) {
	r := newLegacyRelocated(t, "a.jpg", "b.jpg", "c.jpg")
	r.copyTo("a.jpg", false)
	r.copyTo("b.jpg", true)
	r.copyTo("c.jpg", false)
	if n, err := RelocateCollection(r.st, r.old, r.to, "", false); err != nil || n != 3 {
		t.Fatalf("relocating: %d %v", n, err)
	}
	// c's file is no longer at the old path to compare with
	if err := os.Remove(filepath.Join(r.old, "c.jpg")); err != nil {
		t.Fatal(err)
	}
	r.log.Reset()
	ix := r.index()
	if path, starred, anew := r.where("b.jpg"); path != filepath.Join(r.old, "b.jpg") || !starred || !anew {
		t.Fatalf("the photo relocated onto a file changed in its middle is at %s (starred %v; the file found a new photo: %v), want it back at the old path with its star\n%s",
			path, starred, anew, r.log.String())
	}
	if k, _ := r.st.Lookup(filepath.Join(r.to, "b.jpg")); k == nil || len(k.Fingerprint) != 32 {
		t.Fatalf("the file found: %+v", k)
	} else if s, _ := r.st.Starred(0, []int64{k.ID}); s[k.ID] {
		t.Fatal("the file found took the photo's star")
	}
	if path, starred, anew := r.where("a.jpg"); path != filepath.Join(r.to, "a.jpg") || !starred || anew {
		t.Fatalf("the photo whose copy is the same as the file at the old path is at %s (starred %v, a new photo there: %v)", path, starred, anew)
	}
	if k, _ := r.st.Lookup(filepath.Join(r.to, "a.jpg")); k == nil || k.Unconfirmed {
		t.Fatalf("a.jpg is not confirmed: %+v", k)
	}
	// as a moved file catalogued so is taken for its photo: sending the
	// record back to a path with no file would leave its star to be pruned
	if path, starred, anew := r.where("c.jpg"); path != filepath.Join(r.to, "c.jpg") || !starred || anew {
		t.Fatalf("the photo whose copy can be compared with nothing is at %s (starred %v; the file found a new photo: %v), want it kept where it was relocated\n%s",
			path, starred, anew, r.log.String())
	}
	if k, _ := r.st.Lookup(filepath.Join(r.to, "c.jpg")); k == nil || k.Unconfirmed {
		t.Fatalf("c.jpg is not confirmed: %+v", k)
	}
	if g := ix.Stats.Gaps.Load(); g != 1 {
		t.Fatalf("gaps %d, want 1\n%s", g, r.log.String())
	}
	if log := r.log.String(); !strings.Contains(log, "is not the same as the file still at "+filepath.Join(r.old, "b.jpg")) || strings.Contains(log, "archivis verify") {
		t.Fatalf("the log should say that b.jpg is not the same as the file at the old path, and nothing of verify:\n%s", log)
	}
	// nothing more happens on later runs
	if ix := r.index(); ix.Stats.Gaps.Load() != 0 || ix.Stats.Indexed.Load() != 0 {
		t.Fatalf("the next run: gaps %d, analysed %d", ix.Stats.Gaps.Load(), ix.Stats.Indexed.Load())
	}
}

// The usual relocation, a drive mounted elsewhere: the files have the
// dates the photos were catalogued with, and photos catalogued before whole
// files were read are confirmed by them, as unchanged files are every run.
func TestRelocatedLegacyPhotoIsConfirmedByItsDate(t *testing.T) {
	r := newLegacyRelocated(t, "a.jpg", "b.jpg")
	if err := os.Rename(r.old, r.to); err != nil {
		t.Fatal(err)
	}
	if n, err := RelocateCollection(r.st, r.old, r.to, "", false); err != nil || n != 2 {
		t.Fatalf("relocating: %d %v", n, err)
	}
	r.log.Reset()
	ix := r.index()
	for _, n := range []string{"a.jpg", "b.jpg"} {
		if path, starred, anew := r.where(n); path != filepath.Join(r.to, n) || !starred || anew {
			t.Fatalf("%s is at %s (starred %v, a new photo there: %v)\n%s", n, path, starred, anew, r.log.String())
		}
		if k, _ := r.st.Lookup(filepath.Join(r.to, n)); k == nil || k.Unconfirmed {
			t.Fatalf("%s is not confirmed: %+v", n, k)
		}
	}
	if ix.Stats.Gaps.Load() != 0 || ix.Stats.Indexed.Load() != 0 {
		t.Fatalf("gaps %d, analysed %d\n%s", ix.Stats.Gaps.Load(), ix.Stats.Indexed.Load(), r.log.String())
	}
}

// A photo relocated by a version that did not note where from, and
// catalogued before whole files were read: its size and edges are all
// there is to know it by, and nowhere is noted for it to go back to. It is
// confirmed by them, as it was, and keeps what it was given.
func TestRelocatedLegacyPhotoNotNotedIsConfirmed(t *testing.T) {
	r := newLegacyRelocated(t, "a.jpg")
	r.copyTo("a.jpg", false)
	if n, err := RelocateCollection(r.st, r.old, r.to, "", false); err != nil || n != 1 {
		t.Fatalf("relocating: %d %v", n, err)
	}
	if _, err := r.st.DB.Exec(`UPDATE photo_relocated SET old_path = '', old_mtime = 0`); err != nil {
		t.Fatal(err)
	}
	r.log.Reset()
	ix := r.index()
	if path, starred, anew := r.where("a.jpg"); path != filepath.Join(r.to, "a.jpg") || !starred || anew {
		t.Fatalf("a.jpg is at %s (starred %v, a new photo there: %v)\n%s", path, starred, anew, r.log.String())
	}
	if k, _ := r.st.Lookup(filepath.Join(r.to, "a.jpg")); k == nil || k.Unconfirmed {
		t.Fatalf("a.jpg is not confirmed: %+v\n%s", k, r.log.String())
	}
	if ix.Stats.Gaps.Load() != 0 || ix.Stats.Indexed.Load() != 0 {
		t.Fatalf("gaps %d, analysed %d\n%s", ix.Stats.Gaps.Load(), ix.Stats.Indexed.Load(), r.log.String())
	}
	// and on the next run it is a file like any other
	if ix := r.index(); ix.Stats.Gaps.Load() != 0 || ix.Stats.Indexed.Load() != 0 {
		t.Fatalf("the next run: gaps %d, analysed %d", ix.Stats.Gaps.Load(), ix.Stats.Indexed.Load())
	}
}
