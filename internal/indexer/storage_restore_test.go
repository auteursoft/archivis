package indexer

import (
	"bytes"
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/auteursoft/archivis/internal/store"
)

// Storage (collections relocated, locations set again where their drive is
// now) with restore and verify: what a relocation re-points, the records
// of deleted photos and of the moves made must follow, and a file that is
// not the photo relocated onto it is verify's to report.

// movedRows checks that every delete in the Moved list still stands for its
// deleted photo, as the Flags page looks each up, and returns the rows.
func (f *flagMoveFixture) movedRows() []store.FlagMove {
	f.t.Helper()
	moves, _, err := f.st.FlagMoves(50, 0)
	if err != nil {
		f.t.Fatal(err)
	}
	for _, m := range moves {
		if m.Kind != store.FlagDelete {
			continue
		}
		if d, err := f.st.DeletedAt(m.From, m.To, m.At); err != nil || d == nil {
			f.t.Fatalf("the Moved row %s -> %s no longer finds its deleted photo: %+v %v", m.From, m.To, d, err)
		}
	}
	return moves
}

// relocateRoot moves the collection's folder to another drive's mount
// point, and relocates the collection there. It returns the new folder.
func (f *flagMoveFixture) relocateRoot() string {
	f.t.Helper()
	moved := filepath.Join(filepath.Dir(f.root), "Volumes", "Archive1")
	if err := os.MkdirAll(filepath.Dir(moved), 0o755); err != nil {
		f.t.Fatal(err)
	}
	if err := os.Rename(f.root, moved); err != nil {
		f.t.Fatal(err)
	}
	if _, err := RelocateCollection(f.st, f.root, moved, "", false); err != nil {
		f.t.Fatal(err)
	}
	return moved
}

// remount moves a storage location's folder to another mount point, and
// sets the location there again, by its marker. It returns the new folder.
func (f *flagMoveFixture) remount(flag int, dir, name string) string {
	f.t.Helper()
	now := filepath.Join(filepath.Dir(dir), "Volumes", name)
	if err := os.MkdirAll(filepath.Dir(now), 0o755); err != nil {
		f.t.Fatal(err)
	}
	if err := os.Rename(dir, now); err != nil {
		f.t.Fatal(err)
	}
	if c, err := SetStorage(f.st, flag, now, true); err != nil || !c.Relocated {
		f.t.Fatalf("%+v %v", c, err)
	}
	return now
}

// A collection relocated after a photo of it was deleted: the photo is
// restored into the collection where it is now, not where it was, and the
// Moved list still knows its row.
func TestRelocatedCollectionThenRestore(t *testing.T) {
	f := newFlagMoveFixture(t, map[string]string{"2024/a.jpg": "aaaa", "b.jpg": "bb"})
	id, gone := f.deleteAndAsk("2024/a.jpg")
	moved := f.relocateRoot()
	back := filepath.Join(moved, "2024", "a.jpg")
	if d, _ := f.st.DeletedPhoto(id); d.Path != back {
		t.Fatalf("recorded to go back to %s, and its collection is at %s now", d.Path, moved)
	}
	if rows := f.movedRows(); len(rows) != 1 || rows[0].From != back {
		t.Fatalf("the Moved list: %+v", rows)
	}
	a := f.apply(FlagApplyOptions{})
	if len(a.Restores.Restored) != 1 || len(a.Restores.Failed)+len(a.Restores.Waiting) != 0 {
		t.Fatalf("not restored after the collection moved: %+v", a.Restores)
	}
	if b, _ := os.ReadFile(back); string(b) != "aaaa" || exists(gone) || exists(f.src("2024/a.jpg")) {
		t.Fatalf("the file is not back in the collection where it is now (%q there)", b)
	}
	// catalogued again, it has what people gave it
	if fb, _ := f.st.PhotoFeedback(catalogueAgain(t, f.st, back), "ann"); fb == nil || fb.Rating.Float64 != 9 {
		t.Fatalf("rating: %+v", fb)
	}
}

// The delete location's drive mounted elsewhere (set again there, by its
// marker): its deleted photos are known where they are now, and restored
// from there.
func TestRelocatedDeleteLocationThenRestore(t *testing.T) {
	f := newFlagMoveFixture(t, map[string]string{"2024/a.jpg": "aaaa", "b.jpg": "bb"})
	id, gone := f.deleteAndAsk("2024/a.jpg")
	remounted := f.remount(store.FlagDelete, f.trash, "Trash")
	now := filepath.Join(remounted, "Archive1", "2024", "a.jpg")
	if d, _ := f.st.DeletedPhoto(id); d.DeletedPath != now {
		t.Fatalf("its deleted copy is recorded at %s, was %s, is at %s", d.DeletedPath, gone, now)
	}
	if rows := f.movedRows(); len(rows) != 1 || rows[0].To != now {
		t.Fatalf("the Moved list: %+v", rows)
	}
	a := f.apply(FlagApplyOptions{})
	if len(a.Restores.Restored) != 1 || len(a.Restores.Failed)+len(a.Restores.Waiting) != 0 {
		t.Fatalf("not restored after the delete location moved: %+v", a.Restores)
	}
	if b, _ := os.ReadFile(f.src("2024/a.jpg")); string(b) != "aaaa" || exists(now) {
		t.Fatalf("the file is not back (%q there)", b)
	}
}

// The delete location's drive mounted elsewhere: a deleted copy that is
// still in it is not taken for gone (and what people gave its photo
// forgotten), and one removed from it is found gone where it is now.
func TestRelocatedDeleteLocationKeepsItsDeletedPhotos(t *testing.T) {
	f := newFlagMoveFixture(t, map[string]string{"2024/a.jpg": "aaaa", "2024/c.jpg": "cc", "b.jpg": "bb"})
	for _, rel := range []string{"2024/a.jpg", "2024/c.jpg"} {
		f.flag(rel, store.FlagDelete)
	}
	if a := f.apply(FlagApplyOptions{}); len(a.Deleted) != 2 {
		t.Fatalf("%+v", a)
	}
	remounted := f.remount(store.FlagDelete, f.trash, "Trash")
	// one of the two is removed from the delete location
	if err := os.Remove(filepath.Join(remounted, "Archive1", "2024", "c.jpg")); err != nil {
		t.Fatal(err)
	}
	if a := f.apply(FlagApplyOptions{}); a.Forgotten != 0 {
		t.Fatalf("%+v", a)
	}
	ds, err := f.st.AllDeleted()
	if err != nil || len(ds) != 2 {
		t.Fatalf("%v %v", ds, err)
	}
	for _, d := range ds {
		gone := filepath.Base(d.Path) == "c.jpg"
		if !store.InDir(d.DeletedPath, remounted) || (d.GoneAt != 0) != gone {
			t.Fatalf("%s: its copy is recorded at %s, gone at %d (removed: %v)", d.Path, d.DeletedPath, d.GoneAt, gone)
		}
	}
}

// Slow storage's drive mounted elsewhere, after a photo was deleted from
// it: the record of where it was moved from follows, so its row in the
// Moved list still stands for it, and it is restored to its collection.
func TestRelocatedSlowStorageThenRestore(t *testing.T) {
	f := newFlagMoveFixture(t, map[string]string{"2024/a.jpg": "aaaa", "2024/c.jpg": "cc", "b.jpg": "bb"})
	f.flag("2024/a.jpg", store.FlagSlow)
	if a := f.apply(FlagApplyOptions{}); len(a.Slow) != 1 {
		t.Fatalf("%+v", a)
	}
	f.flag("2024/a.jpg", store.FlagDelete)
	if a := f.apply(FlagApplyOptions{}); len(a.Deleted) != 1 {
		t.Fatalf("deleting from slow storage: %+v", a)
	}
	remounted := f.remount(store.FlagSlow, f.cold, "Cold")
	was := filepath.Join(remounted, "Archive1", "2024", "a.jpg")
	rows := f.movedRows()
	if len(rows) != 2 || rows[0].Kind != store.FlagDelete || rows[0].From != was || rows[1].To != was {
		t.Fatalf("the Moved list after slow storage moved (it was at %s): %+v", was, rows)
	}
	ds, _, _ := f.st.DeletedPhotos(10, 0)
	if len(ds) != 1 || ds[0].Path != f.src("2024/a.jpg") {
		t.Fatalf("goes back to %+v", ds)
	}
	if err := f.st.RequestRestore(ds[0].ID, "root"); err != nil {
		t.Fatal(err)
	}
	a := f.apply(FlagApplyOptions{})
	if len(a.Restores.Restored) != 1 || len(a.Restores.Failed)+len(a.Restores.Waiting) != 0 {
		t.Fatalf("%+v", a.Restores)
	}
	if b, _ := os.ReadFile(f.src("2024/a.jpg")); string(b) != "aaaa" {
		t.Fatalf("not back in its collection: %q", b)
	}
}

// A collection relocated while one of its photos is in slow storage: where
// that photo was moved from follows the collection, so that deleted from
// slow storage and restored, it goes back into the collection where it is
// now.
func TestRelocatedCollectionThenRestoreFromSlowStorage(t *testing.T) {
	f := newFlagMoveFixture(t, map[string]string{"2024/a.jpg": "aaaa", "2024/c.jpg": "cc", "b.jpg": "bb"})
	f.flag("2024/a.jpg", store.FlagSlow)
	if a := f.apply(FlagApplyOptions{}); len(a.Slow) != 1 {
		t.Fatalf("%+v", a)
	}
	moved := f.relocateRoot()
	back := filepath.Join(moved, "2024", "a.jpg")
	f.flag("2024/a.jpg", store.FlagDelete)
	if a := f.apply(FlagApplyOptions{}); len(a.Deleted) != 1 {
		t.Fatalf("deleting from slow storage: %+v", a)
	}
	ds, _, _ := f.st.DeletedPhotos(10, 0)
	if len(ds) != 1 || ds[0].Path != back {
		t.Fatalf("goes back to %+v, and its collection is at %s now", ds, moved)
	}
	if err := f.st.RequestRestore(ds[0].ID, "root"); err != nil {
		t.Fatal(err)
	}
	a := f.apply(FlagApplyOptions{})
	if len(a.Restores.Restored) != 1 || len(a.Restores.Failed)+len(a.Restores.Waiting) != 0 {
		t.Fatalf("%+v", a.Restores)
	}
	if b, _ := os.ReadFile(back); string(b) != "aaaa" {
		t.Fatalf("not back in its collection: %q", b)
	}
}

// A photo in a slow-storage location used before (slow storage has been
// set to another folder since), deleted from there and restored, goes back
// to the collection it came from.
func TestRestoreFromAPastSlowStorageLocation(t *testing.T) {
	f := newFlagMoveFixture(t, map[string]string{"2024/a.jpg": "aaaa", "2024/c.jpg": "cc", "b.jpg": "bb"})
	f.flag("2024/a.jpg", store.FlagSlow)
	if a := f.apply(FlagApplyOptions{}); len(a.Slow) != 1 {
		t.Fatalf("%+v", a)
	}
	newer := filepath.Join(filepath.Dir(f.cold), "cold2")
	if err := os.MkdirAll(newer, 0o755); err != nil {
		t.Fatal(err)
	}
	if _, err := SetStorage(f.st, store.FlagSlow, newer, true); err != nil {
		t.Fatal(err)
	}
	if loc := f.st.FlagLocation(store.FlagSlow); loc.Dir != newer {
		t.Fatalf("slow storage is %s", loc.Dir)
	}
	f.flag("2024/a.jpg", store.FlagDelete)
	if a := f.apply(FlagApplyOptions{}); len(a.Deleted) != 1 {
		t.Fatalf("deleting from the past location: %+v", a)
	}
	ds, _, _ := f.st.DeletedPhotos(10, 0)
	if len(ds) != 1 || ds[0].Path != f.src("2024/a.jpg") {
		t.Fatalf("goes back to %+v", ds)
	}
	if err := f.st.RequestRestore(ds[0].ID, "root"); err != nil {
		t.Fatal(err)
	}
	a := f.apply(FlagApplyOptions{})
	if len(a.Restores.Restored) != 1 || len(a.Restores.Failed)+len(a.Restores.Waiting) != 0 {
		t.Fatalf("%+v", a.Restores)
	}
	if b, _ := os.ReadFile(f.src("2024/a.jpg")); string(b) != "aaaa" {
		t.Fatalf("not back in its collection: %q", b)
	}
}

// A delete location used before, its drive mounted elsewhere and taken over
// there as slow storage (it is the same storage, by its marker): the
// deleted photos in it are known where they are now, so that made the
// delete location again, it gives them back.
func TestDeleteLocationTakenOverElsewhereThenRestore(t *testing.T) {
	f := newFlagMoveFixture(t, map[string]string{"2024/a.jpg": "aaaa", "b.jpg": "bb"})
	id, _ := f.deleteAndAsk("2024/a.jpg")
	trash2 := filepath.Join(filepath.Dir(f.trash), "trash2")
	if err := os.MkdirAll(trash2, 0o755); err != nil {
		t.Fatal(err)
	}
	if _, err := SetStorage(f.st, store.FlagDelete, trash2, true); err != nil {
		t.Fatal(err)
	}
	now := filepath.Join(filepath.Dir(f.trash), "Volumes", "Trash")
	if err := os.MkdirAll(filepath.Dir(now), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.Rename(f.trash, now); err != nil {
		t.Fatal(err)
	}
	if c, err := SetStorage(f.st, store.FlagSlow, now, true); err != nil || c.Dir != now {
		t.Fatalf("%+v %v", c, err)
	}
	kept := filepath.Join(now, "Archive1", "2024", "a.jpg")
	if d, _ := f.st.DeletedPhoto(id); d.DeletedPath != kept {
		t.Fatalf("its deleted copy is recorded at %s, is at %s", d.DeletedPath, kept)
	}
	f.movedRows()
	// slow storage goes back where it was, and this is the delete
	// location again
	if _, err := SetStorage(f.st, store.FlagSlow, f.cold, true); err != nil {
		t.Fatal(err)
	}
	if c, err := SetStorage(f.st, store.FlagDelete, now, true); err != nil || c.Dir != now {
		t.Fatalf("%+v %v", c, err)
	}
	a := f.apply(FlagApplyOptions{})
	if len(a.Restores.Restored) != 1 || len(a.Restores.Failed)+len(a.Restores.Waiting) != 0 {
		t.Fatalf("not restored: %+v", a.Restores)
	}
	if b, _ := os.ReadFile(f.src("2024/a.jpg")); string(b) != "aaaa" || exists(kept) {
		t.Fatalf("the file is not back (%q there)", b)
	}
}

// A move to the delete location that was cut short, the location then
// retired, its drive mounted elsewhere and taken over there as slow
// storage: the note of the move follows the storage, so the next run
// looks for the file where it is now. No longer flagged, it is put back.
func TestStoppedMoveFollowsALocationTakenOverElsewhere(t *testing.T) {
	f := newFlagMoveFixture(t, map[string]string{"a.jpg": "aaaa", "b.jpg": "bb"})
	f.flag("a.jpg", store.FlagDelete)
	f.stoppedMove("a.jpg", store.FlagDelete)
	trash2 := filepath.Join(filepath.Dir(f.trash), "trash2")
	if err := os.MkdirAll(trash2, 0o755); err != nil {
		t.Fatal(err)
	}
	if _, err := SetStorage(f.st, store.FlagDelete, trash2, true); err != nil {
		t.Fatal(err)
	}
	now := filepath.Join(filepath.Dir(f.trash), "Volumes", "Trash")
	if err := os.MkdirAll(filepath.Dir(now), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.Rename(f.trash, now); err != nil {
		t.Fatal(err)
	}
	if c, err := SetStorage(f.st, store.FlagSlow, now, true); err != nil || c.Dir != now {
		t.Fatalf("%+v %v", c, err)
	}
	left := filepath.Join(now, "Archive1", "a.jpg")
	if ms := f.movesStarted(); len(ms) != 1 || ms[0].From != f.src("a.jpg") || ms[0].To != left {
		t.Errorf("the move is noted as %+v: its file is at %s", ms, left)
	}
	f.flag("a.jpg", store.FlagKeep)
	a := f.apply(FlagApplyOptions{})
	if len(a.Failed) != 0 || len(a.Deleted) != 0 {
		t.Fatalf("%+v", a)
	}
	if b, _ := os.ReadFile(f.src("a.jpg")); string(b) != "aaaa" || exists(left) || len(f.movesStarted()) != 0 || f.path(f.ids["a.jpg"]) != f.src("a.jpg") {
		t.Fatalf("the file is not back (%q there); left in the storage: %v; noted: %v", b, exists(left), f.movesStarted())
	}
}

// A collection relocated to a copy in which one file is damaged (other
// content, same size): the photo keeps its record where it was, and the
// damaged file, catalogued as it is, is what verify reports: it is not
// the content of the photo relocated there. Accepted, it is checked
// against what it holds.
func TestRelocatedCopyDamagedIsFoundByVerify(t *testing.T) {
	r := newRelocated(t)
	r.index(Config{})
	damaged := filepath.Join(r.to, "b.jpg")
	if log := r.log.String(); !strings.Contains(log, "archivis verify") {
		t.Fatalf("the index does not say that verify reports the file:\n%s", log)
	}
	res, err := Verify(context.Background(), r.st, VerifyOptions{})
	if err != nil {
		t.Fatal(err)
	}
	if len(res.Corrupt) != 1 || res.Corrupt[0].Path != damaged {
		t.Fatalf("verify after a relocation onto a damaged copy: corrupt %+v (%+v)", res.Corrupt, res)
	}
	k, _ := r.st.Lookup(damaged)
	if at, ok, err := r.st.FixityOf(k.ID); err != nil || at == 0 || ok {
		t.Fatalf("the damaged copy's check: at %d ok %v %v", at, ok, err)
	}
	// a and c, the same in the copy, are sound, and so is b where it was
	for _, n := range []string{"a.jpg", "b.jpg", "c.jpg"} {
		if at, ok, err := r.st.FixityOf(r.ids[n]); err != nil || at == 0 || !ok {
			t.Fatalf("%s: at %d ok %v %v", n, at, ok, err)
		}
	}
	// a later index leaves it reported
	r.index(Config{})
	if res, err := Verify(context.Background(), r.st, VerifyOptions{}); err != nil || len(res.Corrupt) != 1 || res.Corrupt[0].Path != damaged {
		t.Fatalf("after another index: %+v %v", res, err)
	}
	// it is as the owner wants it: accepted, it is sound from here on
	if err := Accept(r.st, damaged); err != nil {
		t.Fatal(err)
	}
	if res, err := Verify(context.Background(), r.st, VerifyOptions{}); err != nil || len(res.Corrupt) != 0 {
		t.Fatalf("after accepting it: %+v %v", res, err)
	}
}

// A photo verify found corrupted, its collection's drive mounted elsewhere
// since and the collection relocated there: the damaged file is not the
// photo catalogued, so it is catalogued anew, and verify goes on reporting
// it where it is now.
func TestCorruptPhotoStillReportedAfterItsCollectionMoved(t *testing.T) {
	base := realTempDir(t)
	old, to := filepath.Join(base, "Drive1", "Archive"), filepath.Join(base, "Drive2", "Archive")
	jpg, err := os.ReadFile("../imageio/testdata/coffee.jpg")
	if err != nil {
		t.Fatal(err)
	}
	for _, d := range []string{old, filepath.Dir(to)} {
		if err := os.MkdirAll(d, 0o755); err != nil {
			t.Fatal(err)
		}
	}
	for _, n := range []string{"a.jpg", "b.jpg", "c.jpg"} {
		if err := os.WriteFile(filepath.Join(old, n), append(bytes.Clone(jpg), n[0]), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	st, err := store.Open(filepath.Join(base, "c.db"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { st.Close() })
	if err := st.RecordRoots([]string{old}); err != nil {
		t.Fatal(err)
	}
	var log bytes.Buffer
	index := func() {
		t.Helper()
		roots, err := st.Roots()
		if err != nil {
			t.Fatal(err)
		}
		ix := New(Config{Roots: roots, Workers: 1, Progress: &log}, st, &Engines{}, Layout{Dir: t.TempDir()})
		if err := ix.Run(context.Background()); err != nil {
			t.Fatal(err)
		}
	}
	index()
	// a.jpg is damaged, its size and date kept, and verify finds it
	p := filepath.Join(old, "a.jpg")
	fi, _ := os.Stat(p)
	if err := os.WriteFile(p, append(bytes.Clone(jpg), 'X'), 0o644); err != nil {
		t.Fatal(err)
	}
	os.Chtimes(p, fi.ModTime(), fi.ModTime())
	if res, err := Verify(context.Background(), st, VerifyOptions{}); err != nil || len(res.Corrupt) != 1 || res.Corrupt[0].Path != p {
		t.Fatalf("%+v %v", res, err)
	}
	// the drive is mounted elsewhere
	if err := os.Rename(old, to); err != nil {
		t.Fatal(err)
	}
	if n, err := RelocateCollection(st, old, to, "", true); err != nil || n != 3 {
		t.Fatalf("relocating: %d %v", n, err)
	}
	index()
	now := filepath.Join(to, "a.jpg")
	res, err := Verify(context.Background(), st, VerifyOptions{})
	if err != nil {
		t.Fatal(err)
	}
	if len(res.Corrupt) != 1 || res.Corrupt[0].Path != now {
		t.Fatalf("the damaged file is no longer reported where it is now: corrupt %+v (%+v)\n%s", res.Corrupt, res, log.String())
	}
}

// The file found in a relocated photo's place is another catalogued photo,
// moved there (its own file gone from where it was): that content is the
// other photo's, not damage, and verify does not report it.
func TestRelocatedOntoAPhotoMovedThereIsNotCorruption(t *testing.T) {
	r := newRelocated(t)
	found := filepath.Join(r.to, "b.jpg")
	fi, err := os.Stat(found)
	if err != nil {
		t.Fatal(err)
	}
	fp, _ := Fingerprint(found, fi.Size())
	was := filepath.Join(filepath.Dir(r.old), "Elsewhere", "x.jpg")
	q := &store.Result{Photo: store.Photo{Path: was, Size: fi.Size(), MTime: fi.ModTime().Unix(), Fingerprint: fp, Version: store.SchemaVersion}}
	if err := r.st.Save([]*store.Result{q}); err != nil {
		t.Fatal(err)
	}
	if ix := r.index(Config{}); ix.Stats.Moved.Load() != 1 {
		t.Fatalf("moved %d\n%s", ix.Stats.Moved.Load(), r.log.String())
	}
	if p := r.photo(q.Photo.ID); p.Path != found {
		t.Fatalf("the photo moved there is catalogued at %s", p.Path)
	}
	if b := r.photo(r.ids["b.jpg"]); b.Path != filepath.Join(r.old, "b.jpg") {
		t.Fatalf("the relocated photo is catalogued at %s", b.Path)
	}
	if log := r.log.String(); strings.Contains(log, "archivis verify") {
		t.Fatalf("the index says verify reports a photo that is as catalogued:\n%s", log)
	}
	if res, err := Verify(context.Background(), r.st, VerifyOptions{}); err != nil || len(res.Corrupt) != 0 {
		t.Fatalf("%+v %v", res, err)
	}
	if at, ok, err := r.st.FixityOf(q.Photo.ID); err != nil || at == 0 || !ok {
		t.Fatalf("the photo moved there: checked at %d, ok %v %v", at, ok, err)
	}
}
