package indexer

import (
	"os"
	"path/filepath"
	"testing"

	"github.com/auteursoft/archivis/internal/store"
)

// Storage (collections relocated, locations set again where their drive is
// now) and restore together: what a relocation re-points, the records of
// deleted photos and of the moves made must follow.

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
