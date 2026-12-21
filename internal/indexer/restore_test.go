package indexer

import (
	"database/sql"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/auteursoft/archivis/internal/store"
)

// deleteAndAsk deletes rel (decided, applied) and asks for it back; it
// returns the deleted photo's id and where the file went.
func (f *flagMoveFixture) deleteAndAsk(rel string) (int64, string) {
	f.t.Helper()
	if _, err := f.st.AddFeedback(store.Feedback{PhotoID: f.ids[rel], Rater: "ann", Rating: sql.NullFloat64{Float64: 9, Valid: true}}); err != nil {
		f.t.Fatal(err)
	}
	f.flag(rel, store.FlagDelete)
	if a := f.apply(FlagApplyOptions{}); len(a.Deleted) != 1 {
		f.t.Fatalf("%+v", a)
	}
	ds, _, err := f.st.DeletedPhotos(10, 0)
	if err != nil || len(ds) == 0 {
		f.t.Fatalf("%v %v", ds, err)
	}
	if err := f.st.RequestRestore(ds[0].ID, "root"); err != nil {
		f.t.Fatal(err)
	}
	return ds[0].ID, ds[0].DeletedPath
}

// A photo asked back is moved back where it was by the next flags apply,
// checked as every move is; catalogued again (as the index does, with the
// file's size, date and content), it has its rating back.
func TestRestoreMovesBack(t *testing.T) {
	f := newFlagMoveFixture(t, map[string]string{"2024/a.jpg": "aaaa", "b.jpg": "bb"})
	id, gone := f.deleteAndAsk("2024/a.jpg")
	src := f.src("2024/a.jpg")
	os.Remove(filepath.Dir(src)) // its folder went too
	if dry := f.apply(FlagApplyOptions{DryRun: true}); len(dry.Restores.Restored) != 1 || exists(src) {
		t.Fatalf("dry run: %+v", dry.Restores)
	}
	a := f.apply(FlagApplyOptions{})
	if len(a.Restores.Restored) != 1 || len(a.Restores.Failed) != 0 {
		t.Fatalf("%+v", a.Restores)
	}
	if b, _ := os.ReadFile(src); string(b) != "aaaa" || exists(gone) {
		t.Fatalf("the file holds %q; still in the delete location: %v", b, exists(gone))
	}
	d, _ := f.st.DeletedPhoto(id)
	if d.State() != "moved back" {
		t.Fatalf("state %s", d.State())
	}
	// the index catalogues it again
	fi, _ := os.Stat(src)
	fp, _ := Fingerprint(src, fi.Size())
	r := &store.Result{Photo: store.Photo{Path: src, Size: fi.Size(), MTime: fi.ModTime().Unix(), Fingerprint: fp, Version: store.SchemaVersion}}
	if err := f.st.Save([]*store.Result{r}); err != nil {
		t.Fatal(err)
	}
	if fb, _ := f.st.PhotoFeedback(r.Photo.ID, "ann"); fb == nil || fb.Rating.Float64 != 9 {
		t.Fatalf("rating: %+v", fb)
	}
	if again := f.apply(FlagApplyOptions{}); !again.Nothing() {
		t.Fatalf("second run: %+v", again)
	}
}

// A restore that can't be done now stays asked for, and says why: its
// place is taken, its collection's drive is not there, its file is gone
// from the delete location. One put back by hand counts as moved back.
func TestRestoreWhenItCannot(t *testing.T) {
	t.Run("its place is taken", func(t *testing.T) {
		f := newFlagMoveFixture(t, map[string]string{"a.jpg": "aaaa", "b.jpg": "bb"})
		_, gone := f.deleteAndAsk("a.jpg")
		os.WriteFile(f.src("a.jpg"), []byte("another"), 0o644)
		a := f.apply(FlagApplyOptions{})
		if len(a.Restores.Failed) != 1 || !strings.Contains(a.Restores.Failed[0].Why, "something is already at") || !exists(gone) {
			t.Fatalf("%+v", a.Restores)
		}
		if b, _ := os.ReadFile(f.src("a.jpg")); string(b) != "another" {
			t.Fatal("what was there was replaced")
		}
		if ps, _ := f.st.PendingRestores(); len(ps) != 1 {
			t.Fatal("no longer asked for")
		}
	})
	t.Run("its drive is not there", func(t *testing.T) {
		f := newFlagMoveFixture(t, map[string]string{"a.jpg": "aaaa", "b.jpg": "bb"})
		_, gone := f.deleteAndAsk("a.jpg")
		os.Rename(f.root, f.root+".away")
		os.Mkdir(f.root, 0o755) // an empty mount point
		a := f.apply(FlagApplyOptions{})
		if len(a.Restores.Waiting) != 1 || !strings.Contains(a.Restores.Waiting[0].Why, "is empty") || !exists(gone) {
			t.Fatalf("%+v", a.Restores)
		}
		if exists(f.src("a.jpg")) {
			t.Fatal("moved into an empty mount point")
		}
	})
	t.Run("the delete location was emptied", func(t *testing.T) {
		f := newFlagMoveFixture(t, map[string]string{"a.jpg": "aaaa", "b.jpg": "bb"})
		_, gone := f.deleteAndAsk("a.jpg")
		os.Remove(gone)
		a := f.apply(FlagApplyOptions{})
		if len(a.Restores.Failed) != 1 || !strings.Contains(a.Restores.Failed[0].Why, "no longer at") {
			t.Fatalf("%+v", a.Restores)
		}
	})
	t.Run("put back by hand", func(t *testing.T) {
		f := newFlagMoveFixture(t, map[string]string{"a.jpg": "aaaa", "b.jpg": "bb"})
		id, gone := f.deleteAndAsk("a.jpg")
		if err := os.Rename(gone, f.src("a.jpg")); err != nil {
			t.Fatal(err)
		}
		a := f.apply(FlagApplyOptions{})
		if len(a.Restores.Restored) != 1 {
			t.Fatalf("%+v", a.Restores)
		}
		if d, _ := f.st.DeletedPhoto(id); d.State() != "moved back" {
			t.Fatalf("state %s", d.State())
		}
	})
	t.Run("the file in the delete location changed", func(t *testing.T) {
		f := newFlagMoveFixture(t, map[string]string{"a.jpg": "aaaa", "b.jpg": "bb"})
		_, gone := f.deleteAndAsk("a.jpg")
		os.WriteFile(gone, []byte("edited"), 0o644)
		a := f.apply(FlagApplyOptions{})
		if len(a.Restores.Failed) != 1 || exists(f.src("a.jpg")) {
			t.Fatalf("%+v", a.Restores)
		}
	})
	// none of these hold the nightly prune: a restore is not a flag move
	f := newFlagMoveFixture(t, map[string]string{"a.jpg": "aaaa", "b.jpg": "bb"})
	f.deleteAndAsk("a.jpg")
	os.WriteFile(f.src("a.jpg"), []byte("another"), 0o644)
	if a := f.apply(FlagApplyOptions{}); len(a.Failed) != 0 || len(a.NotReady) != 0 {
		t.Fatalf("a failed restore counts as a failed flag move: %+v", a)
	}
}

// A restore goes only through real folders: a folder below the collection
// replaced by a link (which could lead anywhere) is refused, and nothing is
// put where it leads.
func TestRestoreRefusesALinkedFolder(t *testing.T) {
	f := newFlagMoveFixture(t, map[string]string{"2024/a.jpg": "aaaa", "b.jpg": "bb"})
	_, gone := f.deleteAndAsk("2024/a.jpg")
	outside := t.TempDir()
	folder := filepath.Dir(f.src("2024/a.jpg"))
	os.RemoveAll(folder)
	if err := os.Symlink(outside, folder); err != nil {
		t.Skipf("no symlinks here: %v", err)
	}
	a := f.apply(FlagApplyOptions{})
	if len(a.Restores.Failed) != 1 || !strings.Contains(a.Restores.Failed[0].Why, "is a link or a file, not a folder") {
		t.Fatalf("%+v", a.Restores)
	}
	if left, _ := os.ReadDir(outside); len(left) != 0 || !exists(gone) {
		t.Fatalf("restored through the link: %v; still in the delete location: %v", left, exists(gone))
	}
}

// A file in the delete location that is not the one deleted, though it has
// its size and date, is not restored (the names kept would go to another
// picture).
func TestRestoreRefusesOtherContent(t *testing.T) {
	f := newFlagMoveFixture(t, map[string]string{"a.jpg": "aaaa", "b.jpg": "bb"})
	id, gone := f.deleteAndAsk("a.jpg")
	fi, _ := os.Stat(gone)
	os.WriteFile(gone, []byte("zzzz"), 0o644)
	os.Chtimes(gone, fi.ModTime(), fi.ModTime())
	a := f.apply(FlagApplyOptions{})
	if len(a.Restores.Failed) != 1 || !strings.Contains(a.Restores.Failed[0].Why, "is not the one deleted") || exists(f.src("a.jpg")) {
		t.Fatalf("%+v", a.Restores)
	}
	if d, _ := f.st.DeletedPhoto(id); d.State() != "restore asked" {
		t.Fatalf("state %s", d.State())
	}
}
