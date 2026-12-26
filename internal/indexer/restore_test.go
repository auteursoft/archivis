package indexer

import (
	"context"
	"database/sql"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"syscall"
	"testing"
	"time"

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
	if len(a.Restores.Failed) != 1 || !strings.Contains(a.Restores.Failed[0].Why, "does not have the content") || exists(f.src("a.jpg")) {
		t.Fatalf("%+v", a.Restores)
	}
	if d, _ := f.st.DeletedPhoto(id); d.State() != "restore asked" {
		t.Fatalf("state %s", d.State())
	}
}

// A restore is work for the delete location: flags apply --only cold leaves
// it waiting, --only delete does it.
func TestRestoreOnlyWithTheDeleteLocation(t *testing.T) {
	f := newFlagMoveFixture(t, map[string]string{"a.jpg": "aaaa", "b.jpg": "bb"})
	f.deleteAndAsk("a.jpg")
	if a := f.apply(FlagApplyOptions{Only: store.FlagSlow}); len(a.Restores.Restored) != 0 || exists(f.src("a.jpg")) {
		t.Fatalf("--only cold restored: %+v", a.Restores)
	}
	if a := f.apply(FlagApplyOptions{Only: store.FlagDelete}); len(a.Restores.Restored) != 1 || !exists(f.src("a.jpg")) {
		t.Fatalf("--only delete: %+v", a.Restores)
	}
}

// What people gave a deleted photo is kept while its file is in the delete
// location, and for store.KeepDeleted after it was found gone from there
// (the folder emptied); then it is forgotten, by flags apply. Not while the
// location is not ready, nor while a restore is under way.
func TestForgetGoneDeleted(t *testing.T) {
	f := newFlagMoveFixture(t, map[string]string{"a.jpg": "aaaa", "b.jpg": "bb", "c.jpg": "ccc", "d.jpg": "d"})
	ids := map[string]int64{}
	for _, rel := range []string{"a.jpg", "b.jpg", "c.jpg"} {
		f.flag(rel, store.FlagDelete)
	}
	if a := f.apply(FlagApplyOptions{}); len(a.Deleted) != 3 {
		t.Fatalf("%+v", a)
	}
	ds, _, _ := f.st.DeletedPhotos(10, 0)
	for _, d := range ds {
		ids[filepath.Base(d.Path)] = d.ID
	}
	gone := func(rel string) {
		d, _ := f.st.DeletedPhoto(ids[rel])
		os.Remove(d.DeletedPath)
	}
	gone("a.jpg")                             // emptied
	gone("c.jpg")                             // emptied, but asked back
	f.st.RequestRestore(ids["c.jpg"], "root") // (b.jpg's file stays)
	now := time.Now()
	marker := filepath.Join(f.trash, StorageMarker)
	keep, _ := os.ReadFile(marker)
	os.Remove(marker) // not ready: nothing is told, or forgotten
	if n, err := ForgetGoneDeleted(f.st, now.Add(2*store.KeepDeleted)); err != nil || n != 0 {
		t.Fatalf("location not ready: %d %v", n, err)
	}
	if d, _ := f.st.DeletedPhoto(ids["a.jpg"]); d.GoneAt != 0 {
		t.Fatal("found gone while the location was not ready")
	}
	os.WriteFile(marker, keep, 0o644)
	if n, err := ForgetGoneDeleted(f.st, now); err != nil || n != 0 {
		t.Fatalf("just found gone: %d %v", n, err)
	}
	if d, _ := f.st.DeletedPhoto(ids["a.jpg"]); d.GoneAt != now.Unix() {
		t.Fatalf("gone at %d", d.GoneAt)
	}
	if n, _ := ForgetGoneDeleted(f.st, now.Add(store.KeepDeleted-time.Hour)); n != 0 {
		t.Fatal("forgotten too soon")
	}
	if n, _ := ForgetGoneDeleted(f.st, now.Add(store.KeepDeleted+time.Hour)); n != 1 {
		t.Fatalf("forgot %d", n)
	}
	for rel, want := range map[string]bool{"a.jpg": false, "b.jpg": true, "c.jpg": true} {
		if d, _ := f.st.DeletedPhoto(ids[rel]); (d != nil) != want {
			t.Errorf("%s kept: %v", rel, d != nil)
		}
	}
	// a file back in the delete location is not gone; flags apply forgets
	// (not with --only cold, nor in a dry run)
	f.st.CancelRestore(ids["c.jpg"])
	f.st.SetDeletedGone(ids["b.jpg"], now.Add(-2*store.KeepDeleted).Unix())
	f.st.SetDeletedGone(ids["c.jpg"], now.Add(-2*store.KeepDeleted).Unix())
	for _, o := range []FlagApplyOptions{{Only: store.FlagSlow}, {DryRun: true}} {
		if a := f.apply(o); a.Forgotten != 0 {
			t.Fatalf("%+v forgot: %+v", o, a)
		}
	}
	if a := f.apply(FlagApplyOptions{}); a.Forgotten != 1 {
		t.Fatalf("apply: %+v", a)
	}
	if d, _ := f.st.DeletedPhoto(ids["b.jpg"]); d == nil || d.GoneAt != 0 {
		t.Fatalf("b.jpg, whose file is there: %+v", d)
	}
	if d, _ := f.st.DeletedPhoto(ids["c.jpg"]); d != nil {
		t.Fatal("c.jpg, gone long ago and no longer asked back, kept")
	}
	// a file in a delete location used before is not told gone: that
	// drive may be what is missing
	trash2 := filepath.Join(filepath.Dir(f.trash), "trash2")
	os.MkdirAll(trash2, 0o755)
	if _, err := SetFlagDir(f.st, store.FlagDelete, trash2, true); err != nil {
		t.Fatal(err)
	}
	gone("b.jpg")
	ForgetGoneDeleted(f.st, now)
	if d, _ := f.st.DeletedPhoto(ids["b.jpg"]); d == nil || d.GoneAt != 0 {
		t.Fatalf("in the location used before: %+v", d)
	}
}

// A photo deleted from slow storage goes back to its collection, where it
// came from (slow storage is never indexed, so it could not be catalogued
// again there): the layout below the location says where.
func TestRestoreFromSlowStorage(t *testing.T) {
	f := newFlagMoveFixture(t, map[string]string{"2024/a.jpg": "aaaa", "b.jpg": "bb"})
	f.flag("2024/a.jpg", store.FlagSlow)
	if a := f.apply(FlagApplyOptions{}); len(a.Slow) != 1 {
		t.Fatalf("%+v", a)
	}
	f.st.AddFeedback(store.Feedback{PhotoID: f.ids["2024/a.jpg"], Rater: "ann", Rating: sql.NullFloat64{Float64: 7, Valid: true}})
	f.flag("2024/a.jpg", store.FlagDelete)
	if a := f.apply(FlagApplyOptions{}); len(a.Deleted) != 1 {
		t.Fatalf("%+v", a)
	}
	ds, _, _ := f.st.DeletedPhotos(10, 0)
	if len(ds) != 1 || ds[0].Path != f.src("2024/a.jpg") {
		t.Fatalf("goes back to %+v", ds)
	}
	f.st.RequestRestore(ds[0].ID, "root")
	a := f.apply(FlagApplyOptions{})
	if len(a.Restores.Restored) != 1 || len(a.Restores.Failed) != 0 {
		t.Fatalf("%+v", a.Restores)
	}
	if b, _ := os.ReadFile(f.src("2024/a.jpg")); string(b) != "aaaa" {
		t.Fatalf("not back in its collection: %q", b)
	}
	// where slow storage's layout can't be told back (no collection by
	// that name now), it says so, as before
	if got := homeOf(filepath.Join(f.cold, "Elsewhere", "x.jpg"), f.cold, []string{f.root}); got != "" {
		t.Fatalf("a folder no collection is named: %q", got)
	}
}

// A photo found back at its place counts as moved back only once the
// deleted copy is known gone: not when the delete location can't be read
// there, nor while it is not ready.
func TestRestorePutBackNeedsTheDeletedCopyGone(t *testing.T) {
	setup := func(t *testing.T) (*flagMoveFixture, int64, string) {
		f := newFlagMoveFixture(t, map[string]string{"a.jpg": "aaaa", "b.jpg": "bb"})
		id, gone := f.deleteAndAsk("a.jpg")
		// a copy put back by hand, as it was
		b, _ := os.ReadFile(gone)
		fi, _ := os.Stat(gone)
		os.WriteFile(f.src("a.jpg"), b, 0o644)
		os.Chtimes(f.src("a.jpg"), fi.ModTime(), fi.ModTime())
		return f, id, gone
	}
	t.Run("can't be read there", func(t *testing.T) {
		f, id, gone := setup(t)
		os.Remove(gone)
		// a lookup there fails, but not as "not there": no access, or an
		// I/O error
		old := lstatDeleted
		t.Cleanup(func() { lstatDeleted = old })
		lstatDeleted = func(p string) (os.FileInfo, error) {
			if p == gone {
				return nil, &os.PathError{Op: "lstat", Path: p, Err: syscall.EIO}
			}
			return old(p)
		}
		a := f.apply(FlagApplyOptions{})
		if len(a.Restores.Restored) != 0 {
			t.Fatalf("taken for moved back: %+v", a.Restores)
		}
		if d, _ := f.st.DeletedPhoto(id); d.State() == "moved back" {
			t.Fatal("recorded as moved back")
		}
	})
	t.Run("in a delete location used before", func(t *testing.T) {
		f, id, gone := setup(t)
		os.Remove(gone)
		trash2 := filepath.Join(filepath.Dir(f.trash), "trash2")
		os.MkdirAll(trash2, 0o755)
		if _, err := SetFlagDir(f.st, store.FlagDelete, trash2, true); err != nil {
			t.Fatal(err)
		}
		if a := f.apply(FlagApplyOptions{}); len(a.Restores.Restored) != 0 || len(a.Restores.Waiting) != 1 {
			t.Fatalf("taken for moved back: %+v", a.Restores)
		}
		if d, _ := f.st.DeletedPhoto(id); d.State() == "moved back" {
			t.Fatal("recorded as moved back")
		}
	})
	t.Run("the deleted copy is still there", func(t *testing.T) {
		f, id, _ := setup(t)
		if a := f.apply(FlagApplyOptions{}); len(a.Restores.Failed) != 1 || !strings.Contains(a.Restores.Failed[0].Why, "still at") {
			t.Fatalf("%+v", a.Restores)
		}
		if d, _ := f.st.DeletedPhoto(id); d.State() == "moved back" {
			t.Fatal("recorded as moved back")
		}
	})
	t.Run("the location is not ready", func(t *testing.T) {
		f, id, gone := setup(t)
		os.Remove(gone)
		os.Remove(filepath.Join(f.trash, StorageMarker))
		if a := f.apply(FlagApplyOptions{}); len(a.Restores.Restored) != 0 {
			t.Fatalf("taken for moved back: %+v", a.Restores)
		}
		if d, _ := f.st.DeletedPhoto(id); d.State() == "moved back" {
			t.Fatal("recorded as moved back")
		}
	})
}

// homeOf undoes FlagDest's layout, and only where FlagDest would lay the
// path out as that very one now.
func TestHomeOf(t *testing.T) {
	sep := string(filepath.Separator)
	a, b := filepath.Join(sep, "A", "Archive1"), filepath.Join(sep, "B", "Archive1")
	other := filepath.Join(sep, "C", "Shoots")
	cold := filepath.Join(sep, "cold")
	for _, c := range []struct {
		path  string
		roots []string
		want  string
	}{
		{filepath.Join(cold, "Shoots", "2024", "x.jpg"), []string{other}, filepath.Join(other, "2024", "x.jpg")},
		{filepath.Join(cold, "Archive1", "x.jpg"), []string{a}, filepath.Join(a, "x.jpg")},
		// two collections of one name: laid out by their whole paths
		{FlagDest(cold, filepath.Join(b, "x.jpg"), []string{a, b}), []string{a, b}, filepath.Join(b, "x.jpg")},
		// laid out by name before a second collection of that name came:
		// which one can't be told
		{filepath.Join(cold, "Archive1", "x.jpg"), []string{a, b}, ""},
		{filepath.Join(cold, "Elsewhere", "x.jpg"), []string{a}, ""},
		{filepath.Join(sep, "Archive1", "x.jpg"), []string{a}, ""}, // not in slow storage
	} {
		if got := homeOf(c.path, cold, c.roots); got != c.want {
			t.Errorf("homeOf(%s) = %q, want %q", c.path, got, c.want)
		}
	}
}

// A photo deleted while catalogued with a fingerprint from before whole
// files were read (its size and first and last 64 KiB only) is believed
// put back by hand only with the date it had when deleted, as a move back
// believes it: an edit in the middle shows in nothing else recorded.
func TestRestoreOldFingerprintNeedsTheDate(t *testing.T) {
	big := strings.Repeat("a", 300<<10)
	setup := func(t *testing.T) (*flagMoveFixture, int64, string) {
		f := newFlagMoveFixture(t, map[string]string{"a.jpg": big, "b.jpg": "bb"})
		id, gone := f.deleteAndAsk("a.jpg")
		old, err := LegacyFingerprint(gone, int64(len(big)))
		if err != nil {
			t.Fatal(err)
		}
		if _, err := f.st.DB.Exec(`UPDATE deleted_photos SET fingerprint = ? WHERE id = ?`, old, id); err != nil {
			t.Fatal(err)
		}
		return f, id, gone
	}
	t.Run("put back by hand, edited in the middle", func(t *testing.T) {
		f, id, gone := setup(t)
		b := []byte(big)
		b[len(b)/2] = 'z' // same size, same first and last 64 KiB
		os.Remove(gone)
		os.WriteFile(f.src("a.jpg"), b, 0o644)
		later := time.Now().Add(time.Hour)
		os.Chtimes(f.src("a.jpg"), later, later)
		a := f.apply(FlagApplyOptions{})
		if len(a.Restores.Restored) != 0 || len(a.Restores.Failed) != 1 {
			t.Fatalf("an edited file taken for the deleted one: %+v", a.Restores)
		}
		if d, _ := f.st.DeletedPhoto(id); d.State() != "restore asked" {
			t.Fatalf("state %s", d.State())
		}
	})
	t.Run("put back by hand as it was", func(t *testing.T) {
		f, id, gone := setup(t)
		if err := os.Rename(gone, f.src("a.jpg")); err != nil {
			t.Fatal(err)
		}
		if a := f.apply(FlagApplyOptions{}); len(a.Restores.Restored) != 1 {
			t.Fatalf("%+v", a.Restores)
		}
		if d, _ := f.st.DeletedPhoto(id); d.State() != "moved back" {
			t.Fatalf("state %s", d.State())
		}
	})
	t.Run("moved back, edited in the middle", func(t *testing.T) {
		f, _, gone := setup(t)
		b := []byte(big)
		b[len(b)/2] = 'z'
		os.WriteFile(gone, b, 0o644)
		later := time.Now().Add(time.Hour) // edited after it was deleted
		os.Chtimes(gone, later, later)
		if a := f.apply(FlagApplyOptions{}); len(a.Restores.Restored) != 0 || exists(f.src("a.jpg")) {
			t.Fatalf("an edited file moved back: %+v", a.Restores)
		}
	})
}

// A deleted photo's sidecars went to the delete location with it, and come
// back with it: when the server moves it back, and when it is found put
// back by hand. A dry run moves none.
func TestRestoreBringsSidecarsBack(t *testing.T) {
	files := map[string]string{"2024/a.jpg": "aaaa", "2024/a.xmp": "x1", "2024/a.jpg.xmp": "x2", "2024/a.AAE": "x3", "2024/c.jpg": "cc", "b.jpg": "bb"}
	sidecars := []string{"2024/a.xmp", "2024/a.jpg.xmp", "2024/a.AAE"}
	check := func(t *testing.T, f *flagMoveFixture, gone string, back bool) {
		t.Helper()
		for _, rel := range sidecars {
			there := filepath.Join(filepath.Dir(gone), filepath.Base(rel))
			if exists(f.src(rel)) != back || exists(there) == back {
				t.Errorf("%s: back in the collection: %v; in the delete location: %v", rel, exists(f.src(rel)), exists(there))
			}
		}
	}
	t.Run("moved back", func(t *testing.T) {
		f := newFlagMoveFixture(t, files)
		_, gone := f.deleteAndAsk("2024/a.jpg")
		check(t, f, gone, false)
		if dry := f.apply(FlagApplyOptions{DryRun: true}); len(dry.Restores.Restored) != 1 || dry.Restores.Sidecars != 0 {
			t.Fatalf("dry run: %+v", dry.Restores)
		}
		check(t, f, gone, false)
		a := f.apply(FlagApplyOptions{})
		if len(a.Restores.Restored) != 1 || a.Restores.Sidecars != 3 {
			t.Fatalf("%+v", a.Restores)
		}
		check(t, f, gone, true)
		if b, _ := os.ReadFile(f.src("2024/a.jpg.xmp")); string(b) != "x2" {
			t.Fatalf("a.jpg.xmp holds %q", b)
		}
	})
	t.Run("put back by hand", func(t *testing.T) {
		f := newFlagMoveFixture(t, files)
		_, gone := f.deleteAndAsk("2024/a.jpg")
		if err := os.Rename(gone, f.src("2024/a.jpg")); err != nil {
			t.Fatal(err)
		}
		if dry := f.apply(FlagApplyOptions{DryRun: true}); len(dry.Restores.Restored) != 1 || dry.Restores.Sidecars != 0 {
			t.Fatalf("dry run: %+v", dry.Restores)
		}
		check(t, f, gone, false)
		a := f.apply(FlagApplyOptions{})
		if len(a.Restores.Restored) != 1 || a.Restores.Sidecars != 3 {
			t.Fatalf("%+v", a.Restores)
		}
		check(t, f, gone, true)
	})
	// a sidecar is never put onto one that is there
	f := newFlagMoveFixture(t, files)
	_, gone := f.deleteAndAsk("2024/a.jpg")
	os.WriteFile(f.src("2024/a.xmp"), []byte("newer"), 0o644)
	if a := f.apply(FlagApplyOptions{}); len(a.Restores.Restored) != 1 || a.Restores.Sidecars != 2 {
		t.Fatalf("%+v", a.Restores)
	}
	if b, _ := os.ReadFile(f.src("2024/a.xmp")); string(b) != "newer" || !exists(filepath.Join(filepath.Dir(gone), "a.xmp")) {
		t.Fatalf("a.xmp holds %q; the deleted one still in the delete location: %v", b, exists(filepath.Join(filepath.Dir(gone), "a.xmp")))
	}
}

// A photo deleted from slow storage goes back where it was when it moved
// there, as recorded then (the Moved list), not where slow storage's layout
// seems to say now: collections can have come and gone since.
func TestRestoreFromSlowStorageByWhereItCameFrom(t *testing.T) {
	// a.jpg in slow storage, and another collection also called Archive1
	setup := func(t *testing.T) (*flagMoveFixture, string) {
		f := newFlagMoveFixture(t, map[string]string{"2024/a.jpg": "aaaa", "2024/c.jpg": "cc", "b.jpg": "bb"})
		f.flag("2024/a.jpg", store.FlagSlow)
		if a := f.apply(FlagApplyOptions{}); len(a.Slow) != 1 {
			t.Fatalf("%+v", a)
		}
		other := filepath.Join(realTempDir(t), "Archive1")
		if err := os.MkdirAll(other, 0o755); err != nil {
			t.Fatal(err)
		}
		os.WriteFile(filepath.Join(other, "z.jpg"), []byte("zz"), 0o644)
		return f, other
	}
	del := func(t *testing.T, f *flagMoveFixture) store.DeletedPhoto {
		t.Helper()
		f.flag("2024/a.jpg", store.FlagDelete)
		if a := f.apply(FlagApplyOptions{}); len(a.Deleted) != 1 {
			t.Fatalf("%+v", a)
		}
		ds, _, _ := f.st.DeletedPhotos(10, 0)
		if len(ds) != 1 {
			t.Fatalf("%+v", ds)
		}
		if err := f.st.RequestRestore(ds[0].ID, "root"); err != nil {
			t.Fatal(err)
		}
		return ds[0]
	}
	t.Run("a second collection of its name was added", func(t *testing.T) {
		f, other := setup(t)
		f.st.RecordRoots([]string{other})
		if d := del(t, f); d.Path != f.src("2024/a.jpg") {
			t.Fatalf("goes back to %s", d.Path)
		}
		a := f.apply(FlagApplyOptions{})
		if len(a.Restores.Restored) != 1 || !exists(f.src("2024/a.jpg")) || exists(filepath.Join(other, "2024", "a.jpg")) {
			t.Fatalf("%+v", a.Restores)
		}
	})
	t.Run("its collection was removed, another of its name added", func(t *testing.T) {
		f, other := setup(t)
		f.st.RemoveRoot(f.root)
		f.st.RecordRoots([]string{other})
		d := del(t, f)
		if d.Path != f.src("2024/a.jpg") {
			t.Fatalf("goes back to %s", d.Path)
		}
		a := f.apply(FlagApplyOptions{})
		if len(a.Restores.Restored) != 0 || len(a.Restores.Failed) != 1 || !strings.Contains(a.Restores.Failed[0].Why, "no longer in a collection") {
			t.Fatalf("%+v", a.Restores)
		}
		if exists(filepath.Join(other, "2024", "a.jpg")) || !exists(d.DeletedPath) {
			t.Fatal("restored into a collection it was never in")
		}
	})
	t.Run("where it came from was not recorded: the layout says", func(t *testing.T) {
		f, _ := setup(t)
		f.st.DB.Exec(`DELETE FROM flag_moves`)
		if d := del(t, f); d.Path != f.src("2024/a.jpg") {
			t.Fatalf("goes back to %s", d.Path)
		}
	})
	t.Run("where it came from can't be told", func(t *testing.T) {
		f, other := setup(t)
		f.st.RecordRoots([]string{other})
		f.st.DB.Exec(`DELETE FROM flag_moves`)
		d := del(t, f)
		if !store.InDir(d.Path, f.cold) {
			t.Fatalf("goes back to %s", d.Path)
		}
		a := f.apply(FlagApplyOptions{})
		if len(a.Restores.Restored) != 0 || len(a.Restores.Failed) != 1 {
			t.Fatalf("%+v", a.Restores)
		}
		// adding slow storage as a collection is no advice
		if why := a.Restores.Failed[0].Why; strings.Contains(why, "add the collection again") || !strings.Contains(why, "slow storage") || !strings.Contains(why, d.DeletedPath) {
			t.Fatalf("says: %s", why)
		}
	})
}

// lockedLog collects what an index run says (its progress is written from
// more than one goroutine).
type lockedLog struct {
	mu sync.Mutex
	b  strings.Builder
}

func (l *lockedLog) Write(p []byte) (int, error) {
	l.mu.Lock()
	defer l.mu.Unlock()
	return l.b.Write(p)
}

func (l *lockedLog) String() string {
	l.mu.Lock()
	defer l.mu.Unlock()
	return l.b.String()
}

// The index says when a photo comes back without a name it had: the person
// was removed after it was deleted, and is not made again.
func TestIndexSaysWhichNamesAreNotGivenBack(t *testing.T) {
	root := t.TempDir()
	a := filepath.Join(root, "a.jpg")
	writeJPEG(t, a, 640, 480)
	st, err := store.Open(filepath.Join(t.TempDir(), "c.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer st.Close()
	layout := Layout{Dir: t.TempDir()}
	run := func() string {
		var log lockedLog
		ix := New(Config{Roots: []string{root}, Workers: 1, MinBytes: 1, Progress: &log}, st, &Engines{}, layout)
		if err := ix.Run(context.Background()); err != nil {
			t.Fatal(err)
		}
		return log.String()
	}
	run()
	k, err := st.Lookup(a)
	if err != nil || k == nil {
		t.Fatalf("not catalogued: %v", err)
	}
	// a face of it, named by hand; then the photo is deleted (its file put
	// back, as a restore leaves it) and the person removed
	r, err := st.DB.Exec(`INSERT INTO faces (photo_id, ordinal, x1, y1, x2, y2, score, width_px, sharpness, yaw, embedding)
		VALUES (?, 0, .1, .1, .3, .4, .9, 50, 1, 0, ?)`, k.ID, make([]byte, 1024))
	if err != nil {
		t.Fatal(err)
	}
	face, _ := r.LastInsertId()
	ada, err := st.LabelFaces("Ada", []int64{face})
	if err != nil {
		t.Fatal(err)
	}
	st.SetFlag(0, k.ID, store.FlagDelete)
	if _, err := st.MovedToDelete(k.ID, a, filepath.Join(t.TempDir(), "a.jpg"), "root"); err != nil {
		t.Fatal(err)
	}
	if err := st.DeletePerson(ada); err != nil {
		t.Fatal(err)
	}
	said := run()
	if !strings.Contains(said, a) || !strings.Contains(said, "Ada") || !strings.Contains(said, "left unnamed") {
		t.Fatalf("the index said:\n%s", said)
	}
	if ps, _ := st.People(); len(ps) != 0 {
		t.Fatalf("made again: %+v", ps)
	}
	if ds, _, _ := st.DeletedPhotos(1, 0); len(ds) != 1 || ds[0].State() != "restored" || len(ds[0].NamesLost) != 1 {
		t.Fatalf("%+v", ds)
	}
}

// A photo catalogued with a whole-content fingerprint is known by its
// content: its deleted copy's date having shifted (a delete drive that
// keeps dates coarsely, as FAT does) does not stop the restore, on the
// same disk or between disks, and catalogued again it has what it had.
func TestRestoreByContentWhateverTheDate(t *testing.T) {
	for _, between := range []bool{false, true} {
		name := "on one disk"
		if between {
			name = "between disks"
		}
		t.Run(name, func(t *testing.T) {
			f := newFlagMoveFixture(t, map[string]string{"a.jpg": "aaaa", "b.jpg": "bb"})
			id, gone := f.deleteAndAsk("a.jpg")
			fi, err := os.Stat(gone)
			if err != nil {
				t.Fatal(err)
			}
			shifted := fi.ModTime().Add(-2 * time.Second)
			if err := os.Chtimes(gone, shifted, shifted); err != nil {
				t.Fatal(err)
			}
			if between {
				otherDisk(t)
			}
			src := f.src("a.jpg")
			a := f.apply(FlagApplyOptions{})
			if len(a.Restores.Restored) != 1 || !exists(src) || exists(gone) {
				t.Fatalf("%+v", a.Restores)
			}
			fi, _ = os.Stat(src)
			fp, _ := Fingerprint(src, fi.Size())
			r := &store.Result{Photo: store.Photo{Path: src, Size: fi.Size(), MTime: fi.ModTime().Unix(), Fingerprint: fp, Version: store.SchemaVersion}}
			if err := f.st.Save([]*store.Result{r}); err != nil {
				t.Fatal(err)
			}
			if fb, _ := f.st.PhotoFeedback(r.Photo.ID, "ann"); fb == nil || fb.Rating.Float64 != 9 {
				t.Fatalf("rating: %+v", fb)
			}
			if d, _ := f.st.DeletedPhoto(id); d.State() != "restored" {
				t.Fatalf("state %s", d.State())
			}
		})
	}
}

// A collection can hold several drives' mount points. With one of them
// unplugged, its mount point is an empty folder below a collection that is
// there: nothing is restored into it, or into folders made below it. The
// restore waits, and is done once the drive is back.
func TestRestoreNotIntoAnEmptyFolderBelowTheCollection(t *testing.T) {
	f := newFlagMoveFixture(t, map[string]string{"DriveA/2024/a.jpg": "aaaa", "DriveA/2024/c.jpg": "cc", "b.jpg": "bb"})
	id, gone := f.deleteAndAsk("DriveA/2024/a.jpg")
	src := f.src("DriveA/2024/a.jpg")
	drive, away := f.src("DriveA"), f.root+".DriveA"
	if err := os.Rename(drive, away); err != nil { // unplugged
		t.Fatal(err)
	}
	if err := os.Mkdir(drive, 0o755); err != nil { // its mount point stays
		t.Fatal(err)
	}
	for _, o := range []FlagApplyOptions{{DryRun: true}, {}} {
		a := f.apply(o)
		if len(a.Restores.Restored) != 0 || len(a.Restores.Waiting) != 1 || !strings.Contains(a.Restores.Waiting[0].Why, drive+" is empty") {
			t.Fatalf("%+v: %+v", o, a.Restores)
		}
		if ents, _ := os.ReadDir(drive); len(ents) != 0 || !exists(gone) {
			t.Fatalf("%+v: restored into an empty mount point: %v", o, ents)
		}
	}
	if d, _ := f.st.DeletedPhoto(id); d.State() != "restore asked" {
		t.Fatalf("state %s", d.State())
	}
	// plugged in again
	if err := os.Remove(drive); err != nil {
		t.Fatal(err)
	}
	if err := os.Rename(away, drive); err != nil {
		t.Fatal(err)
	}
	if a := f.apply(FlagApplyOptions{}); len(a.Restores.Restored) != 1 || !exists(src) {
		t.Fatalf("%+v", a.Restores)
	}
}

// An empty folder is taken for a drive's mount point only when the
// catalogue holds photos below it: their files would be there if the drive
// were. A folder the delete itself left empty holds none, so the photo that
// was the only file in it goes straight back; and a folder that is gone is
// made again.
func TestRestoreIntoTheFolderItsDeleteLeftEmpty(t *testing.T) {
	f := newFlagMoveFixture(t, map[string]string{"2024/trip/a.jpg": "aaaa", "b.jpg": "bb"})
	_, gone := f.deleteAndAsk("2024/trip/a.jpg")
	src := f.src("2024/trip/a.jpg")
	if ents, _ := os.ReadDir(filepath.Dir(src)); len(ents) != 0 {
		t.Fatalf("its folder is not empty: %v", ents)
	}
	if a := f.apply(FlagApplyOptions{DryRun: true}); len(a.Restores.Restored) != 1 || len(a.Restores.Waiting) != 0 || exists(src) {
		t.Fatalf("dry run: %+v", a.Restores)
	}
	if a := f.apply(FlagApplyOptions{}); len(a.Restores.Restored) != 1 || len(a.Restores.Waiting) != 0 || !exists(src) || exists(gone) {
		t.Fatalf("%+v", a.Restores)
	}
}

// With its folders gone too, they are made again below the collection.
func TestRestoreMakesItsFoldersAgain(t *testing.T) {
	f := newFlagMoveFixture(t, map[string]string{"2024/trip/a.jpg": "aaaa", "b.jpg": "bb"})
	f.deleteAndAsk("2024/trip/a.jpg")
	src := f.src("2024/trip/a.jpg")
	os.Remove(filepath.Dir(src))
	os.Remove(filepath.Dir(filepath.Dir(src)))
	if a := f.apply(FlagApplyOptions{}); len(a.Restores.Restored) != 1 || !exists(src) {
		t.Fatalf("%+v", a.Restores)
	}
}

// Two photos deleted from one folder leave it empty with nothing catalogued
// below it: each goes back.
func TestRestoreBothPhotosOfAFolder(t *testing.T) {
	f := newFlagMoveFixture(t, map[string]string{"2024/a.jpg": "aaaa", "2024/c.jpg": "cc", "b.jpg": "bb"})
	f.flag("2024/a.jpg", store.FlagDelete)
	f.flag("2024/c.jpg", store.FlagDelete)
	if a := f.apply(FlagApplyOptions{}); len(a.Deleted) != 2 {
		t.Fatalf("%+v", a)
	}
	ds, _, err := f.st.DeletedPhotos(10, 0)
	if err != nil || len(ds) != 2 {
		t.Fatalf("%v %v", ds, err)
	}
	for _, d := range ds {
		if err := f.st.RequestRestore(d.ID, "root"); err != nil {
			t.Fatal(err)
		}
	}
	if a := f.apply(FlagApplyOptions{}); len(a.Restores.Restored) != 2 || !exists(f.src("2024/a.jpg")) || !exists(f.src("2024/c.jpg")) {
		t.Fatalf("%+v", a.Restores)
	}
}

// A photo is not moved back to a path where another photo is catalogued
// now, though that one's file is away: the index would take the file for
// that photo's, changed, and it would get that photo's stars and names.
// The restore stays asked for until the path is free.
func TestRestoreNotOntoAPathCataloguedForAnotherPhoto(t *testing.T) {
	f := newFlagMoveFixture(t, map[string]string{"a.jpg": "aaaa", "b.jpg": "bb"})
	id, gone := f.deleteAndAsk("a.jpg")
	src := f.src("a.jpg")
	newer := &store.Result{Photo: store.Photo{Path: src, Size: 5, MTime: 5, Fingerprint: "ffffffffffffffffffffffffffffffff", Version: store.SchemaVersion}}
	if err := f.st.Save([]*store.Result{newer}); err != nil {
		t.Fatal(err)
	}
	if err := f.st.SetStar(7, newer.Photo.ID, true); err != nil {
		t.Fatal(err)
	}
	for _, o := range []FlagApplyOptions{{DryRun: true}, {}} {
		a := f.apply(o)
		if len(a.Restores.Restored) != 0 || len(a.Restores.Failed) != 1 || !strings.Contains(a.Restores.Failed[0].Why, "another photo is catalogued at "+src) {
			t.Fatalf("%+v: %+v", o, a.Restores)
		}
		if exists(src) || !exists(gone) {
			t.Fatalf("%+v: moved back onto another photo's path", o)
		}
	}
	if d, _ := f.st.DeletedPhoto(id); d.State() != "restore asked" {
		t.Fatalf("state %s", d.State())
	}
	// that photo pruned (its file is gone), the path is free
	if _, err := f.st.DB.Exec(`DELETE FROM photos WHERE id = ?`, newer.Photo.ID); err != nil {
		t.Fatal(err)
	}
	if a := f.apply(FlagApplyOptions{}); len(a.Restores.Restored) != 1 || !exists(src) {
		t.Fatalf("%+v", a.Restores)
	}
}

// sameSizeAndDate gives the file other content, its size and date kept: a
// change the catalogue does not see.
func sameSizeAndDate(t *testing.T, path, content string) {
	t.Helper()
	fi, err := os.Stat(path)
	if err != nil || fi.Size() != int64(len(content)) {
		t.Fatalf("%v %v", fi, err)
	}
	if err := os.WriteFile(path, []byte(content), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.Chtimes(path, fi.ModTime(), fi.ModTime()); err != nil {
		t.Fatal(err)
	}
}

// A photo whose file was no longer what was catalogued when it was deleted
// (changed, its size and date kept) is not moved back, as its content is
// not the photo's: the restore says so, and what can be done, which is to
// take the restore back and copy the file back by hand. It is then a new
// photo.
func TestRestoreOfAFileThatWasNotAsCatalogued(t *testing.T) {
	f := newFlagMoveFixture(t, map[string]string{"a.jpg": "aaaa", "b.jpg": "bb"})
	src := f.src("a.jpg")
	sameSizeAndDate(t, src, "zzzz")
	id, gone := f.deleteAndAsk("a.jpg") // on one disk: moved without its content being read
	a := f.apply(FlagApplyOptions{})
	if len(a.Restores.Restored) != 0 || len(a.Restores.Failed) != 1 || exists(src) || !exists(gone) {
		t.Fatalf("%+v", a.Restores)
	}
	why := a.Restores.Failed[0].Why
	for _, want := range []string{"does not have the content", "before it was deleted", "take the restore back", "copy it back yourself:", "new photo"} {
		if !strings.Contains(why, want) {
			t.Errorf("says nothing of %q: %s", want, why)
		}
	}
	for _, not := range []string{"is not the one deleted", "next index"} {
		if strings.Contains(why, not) {
			t.Errorf("says %q: %s", not, why)
		}
	}
	// as it says
	if err := f.st.CancelRestore(id); err != nil {
		t.Fatal(err)
	}
	if err := os.Rename(gone, src); err != nil {
		t.Fatal(err)
	}
	fi, _ := os.Stat(src)
	fp, _ := Fingerprint(src, fi.Size())
	r := &store.Result{Photo: store.Photo{Path: src, Size: fi.Size(), MTime: fi.ModTime().Unix(), Fingerprint: fp, Version: store.SchemaVersion}}
	if err := f.st.Save([]*store.Result{r}); err != nil {
		t.Fatal(err)
	}
	if fb, _ := f.st.PhotoFeedback(r.Photo.ID, "ann"); fb != nil {
		t.Fatalf("another picture has the deleted photo's rating: %+v", fb)
	}
	if d, _ := f.st.DeletedPhoto(id); d.State() != "deleted" {
		t.Fatalf("state %s", d.State())
	}
}

// Such a file is found out before it is moved only where it is copied
// (between disks). It then stays, and the message does not promise that
// the next index reads it again: with its size and date as catalogued, only
// an index with --force does.
func TestApplyFlagsSaysWhatReadsAChangedFileAgain(t *testing.T) {
	f := newFlagMoveFixture(t, map[string]string{"a.jpg": "aaaa", "b.jpg": "bb"})
	src := f.src("a.jpg")
	sameSizeAndDate(t, src, "zzzz")
	otherDisk(t)
	f.flag("a.jpg", store.FlagDelete)
	a := f.apply(FlagApplyOptions{})
	if len(a.Deleted) != 0 || len(a.Failed) != 0 || len(a.Skipped) != 1 || !exists(src) {
		t.Fatalf("%+v", a)
	}
	why := a.Skipped[0].Why
	if strings.Contains(why, "the next index reads it again") || !strings.Contains(why, "changed since it was indexed") || !strings.Contains(why, "index --force") {
		t.Fatalf("says: %s", why)
	}
	// a file whose size or date changed is read again by the next index
	f2 := newFlagMoveFixture(t, map[string]string{"a.jpg": "aaaa", "b.jpg": "bb"})
	os.WriteFile(f2.src("a.jpg"), []byte("longer now"), 0o644)
	f2.flag("a.jpg", store.FlagDelete)
	if a := f2.apply(FlagApplyOptions{}); len(a.Skipped) != 1 || !strings.Contains(a.Skipped[0].Why, "the next index reads it again") {
		t.Fatalf("%+v", a)
	}
}

// A deleted photo's record is forgotten only when its file is known gone:
// a lookup in the delete location that fails otherwise than "not there"
// (no access, an I/O error) tells nothing, however long ago the file was
// first found gone. The record is kept until the lookup answers.
func TestForgetGoneDeletedNotWhenTheLookupFails(t *testing.T) {
	f := newFlagMoveFixture(t, map[string]string{"a.jpg": "aaaa", "b.jpg": "bb"})
	id, gone := f.deleteAndAsk("a.jpg")
	if err := f.st.CancelRestore(id); err != nil {
		t.Fatal(err)
	}
	if err := os.Remove(gone); err != nil {
		t.Fatal(err)
	}
	now := time.Now()
	if n, err := ForgetGoneDeleted(f.st, now); err != nil || n != 0 {
		t.Fatalf("%d %v", n, err)
	}
	if d, _ := f.st.DeletedPhoto(id); d == nil || d.GoneAt != now.Unix() {
		t.Fatalf("not found gone: %+v", d)
	}
	old := lstatDeleted
	t.Cleanup(func() { lstatDeleted = old })
	lstatDeleted = func(p string) (os.FileInfo, error) {
		if p == gone {
			return nil, &os.PathError{Op: "lstat", Path: p, Err: syscall.EIO}
		}
		return old(p)
	}
	later := now.Add(store.KeepDeleted + time.Hour)
	if n, err := ForgetGoneDeleted(f.st, later); err != nil || n != 0 {
		t.Fatalf("forgotten though the lookup failed: %d %v", n, err)
	}
	if d, _ := f.st.DeletedPhoto(id); d == nil || d.GoneAt != now.Unix() {
		t.Fatalf("its record after a lookup that failed: %+v", d)
	}
	// and flags apply, which forgets, keeps it too
	if a := f.apply(FlagApplyOptions{}); a.Forgotten != 0 {
		t.Fatalf("%+v", a)
	}
	lstatDeleted = old
	if n, err := ForgetGoneDeleted(f.st, later); err != nil || n != 1 {
		t.Fatalf("once the lookup answers: %d %v", n, err)
	}
}

// A photo is moved back only from the delete location itself, through real
// folders: with a folder there replaced by a link, the file it leads to is
// not the deleted copy, whatever its content, and is left where it is.
func TestRestoreNotThroughALinkInTheDeleteLocation(t *testing.T) {
	f := newFlagMoveFixture(t, map[string]string{"2024/a.jpg": "aaaa", "2024/c.jpg": "cc", "b.jpg": "bb"})
	_, gone := f.deleteAndAsk("2024/a.jpg")
	outside := realTempDir(t)
	fi, _ := os.Stat(gone)
	theirs := filepath.Join(outside, "a.jpg")
	os.WriteFile(theirs, []byte("aaaa"), 0o644)
	os.Chtimes(theirs, fi.ModTime(), fi.ModTime())
	folder := filepath.Dir(gone)
	if err := os.RemoveAll(folder); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(outside, folder); err != nil {
		t.Skipf("no symlinks here: %v", err)
	}
	for _, o := range []FlagApplyOptions{{DryRun: true}, {}} {
		a := f.apply(o)
		if len(a.Restores.Restored) != 0 || len(a.Restores.Failed) != 1 || !strings.Contains(a.Restores.Failed[0].Why, "is a link or a file, not a folder") {
			t.Fatalf("%+v: %+v", o, a.Restores)
		}
		if !exists(theirs) || exists(f.src("2024/a.jpg")) {
			t.Fatalf("%+v: a file outside the delete location was moved", o)
		}
	}
	// the deleted copy itself replaced by a link is not it either
	os.Remove(folder)
	os.MkdirAll(folder, 0o755)
	if err := os.Symlink(theirs, gone); err != nil {
		t.Fatal(err)
	}
	a := f.apply(FlagApplyOptions{})
	if len(a.Restores.Restored) != 0 || len(a.Restores.Failed) != 1 || !exists(theirs) || exists(f.src("2024/a.jpg")) {
		t.Fatalf("through a link in place of the file: %+v", a.Restores)
	}
}

// Nor from a delete location used before, which can't be checked (its
// marker is not the one the catalogue has): the restore waits until that
// folder is the delete location again.
func TestRestoreWaitsForADeleteLocationUsedBefore(t *testing.T) {
	f := newFlagMoveFixture(t, map[string]string{"2024/a.jpg": "aaaa", "2024/c.jpg": "cc", "b.jpg": "bb"})
	_, gone := f.deleteAndAsk("2024/a.jpg")
	trash2 := filepath.Join(filepath.Dir(f.trash), "trash2")
	os.MkdirAll(trash2, 0o755)
	if _, err := SetFlagDir(f.st, store.FlagDelete, trash2, true); err != nil {
		t.Fatal(err)
	}
	a := f.apply(FlagApplyOptions{})
	if len(a.Restores.Restored) != 0 || len(a.Restores.Waiting) != 1 || !strings.Contains(a.Restores.Waiting[0].Why, "delete location used before") || !exists(gone) {
		t.Fatalf("%+v", a.Restores)
	}
	if _, err := SetFlagDir(f.st, store.FlagDelete, f.trash, true); err != nil {
		t.Fatal(err)
	}
	if a := f.apply(FlagApplyOptions{}); len(a.Restores.Restored) != 1 || !exists(f.src("2024/a.jpg")) {
		t.Fatalf("with the location set again: %+v", a.Restores)
	}
}

// A restore is asked for, and the file is also put back by hand while its
// deleted copy is still in the delete location. Flags apply moves nothing
// and does not call it moved back (two copies: which goes is the owner's
// to say). The index, which catalogues the file at its place, is what
// gives it back what it had, as for any file put back by hand; the request
// is then done, and the copy left in the delete location is not touched.
func TestRestoreAskedAndPutBackByHandWithTheCopyStillThere(t *testing.T) {
	f := newFlagMoveFixture(t, map[string]string{"a.jpg": "aaaa", "b.jpg": "bb"})
	id, gone := f.deleteAndAsk("a.jpg")
	b, _ := os.ReadFile(gone)
	fi, _ := os.Stat(gone)
	p := f.src("a.jpg")
	os.WriteFile(p, b, 0o644)
	os.Chtimes(p, fi.ModTime(), fi.ModTime())
	a := f.apply(FlagApplyOptions{})
	if len(a.Restores.Failed) != 1 || !strings.Contains(a.Restores.Failed[0].Why, "still at") || !strings.Contains(a.Restores.Failed[0].Why, "next index") {
		t.Fatalf("%+v", a.Restores)
	}
	if d, _ := f.st.DeletedPhoto(id); d.State() != "restore asked" {
		t.Fatalf("state: %s", d.State())
	}
	// the index catalogues it at its place
	fp, _ := Fingerprint(p, fi.Size())
	r := &store.Result{Photo: store.Photo{Path: p, Size: fi.Size(), MTime: fi.ModTime().Unix(), Fingerprint: fp, Version: store.SchemaVersion}}
	if err := f.st.Save([]*store.Result{r}); err != nil {
		t.Fatal(err)
	}
	if d, _ := f.st.DeletedPhoto(id); d.State() != "restored" {
		t.Fatalf("state once catalogued again: %s", d.State())
	}
	if fb, _ := f.st.PhotoFeedback(r.Photo.ID, "ann"); fb == nil || fb.Rating.Float64 != 9 {
		t.Fatalf("rating: %+v", fb)
	}
	a = f.apply(FlagApplyOptions{})
	if len(a.Restores.Failed)+len(a.Restores.Waiting)+len(a.Restores.Restored) != 0 {
		t.Fatalf("after it was catalogued: %+v", a.Restores)
	}
	if !exists(gone) || !exists(p) {
		t.Fatal("a copy was removed")
	}
}

// A deleted photo found gone, whose delete location is then set elsewhere,
// is not forgotten while that is so: its old location can't be looked at,
// and the file may be back there. Set again, the location is looked at,
// and what is still gone is forgotten.
func TestForgetGoneDeletedNotInALocationUsedBefore(t *testing.T) {
	f := newFlagMoveFixture(t, map[string]string{"a.jpg": "aaaa", "b.jpg": "bb"})
	id, gone := f.deleteAndAsk("a.jpg")
	f.st.CancelRestore(id)
	os.Remove(gone)
	now := time.Now()
	if n, err := ForgetGoneDeleted(f.st, now); err != nil || n != 0 {
		t.Fatalf("%d %v", n, err)
	}
	if d, _ := f.st.DeletedPhoto(id); d == nil || d.GoneAt == 0 {
		t.Fatalf("not found gone: %+v", d)
	}
	trash2 := filepath.Join(filepath.Dir(f.trash), "trash2")
	os.MkdirAll(trash2, 0o755)
	if _, err := SetFlagDir(f.st, store.FlagDelete, trash2, true); err != nil {
		t.Fatal(err)
	}
	later := now.Add(store.KeepDeleted + time.Hour)
	if n, err := ForgetGoneDeleted(f.st, later); err != nil || n != 0 {
		t.Fatalf("forgotten while its location is one used before: %d %v", n, err)
	}
	if a := f.apply(FlagApplyOptions{}); a.Forgotten != 0 {
		t.Fatalf("%+v", a)
	}
	if d, _ := f.st.DeletedPhoto(id); d == nil {
		t.Fatal("its record is gone")
	}
	if _, err := SetFlagDir(f.st, store.FlagDelete, f.trash, true); err != nil {
		t.Fatal(err)
	}
	if n, err := ForgetGoneDeleted(f.st, later); err != nil || n != 1 {
		t.Fatalf("with its location set again: %d %v", n, err)
	}
}

// A photo put back by hand, its deleted copy gone: its sidecars in the
// delete location come back beside it, but only through real folders. With
// its folder there replaced by a link, nothing the link leads to is moved,
// and the restore stays asked for.
func TestRestorePutBackTakesNoSidecarsThroughALink(t *testing.T) {
	f := newFlagMoveFixture(t, map[string]string{"2024/a.jpg": "aaaa", "2024/c.jpg": "cc", "b.jpg": "bb"})
	id, gone := f.deleteAndAsk("2024/a.jpg")
	// put back by hand, as it was, and the deleted copy removed
	b, _ := os.ReadFile(gone)
	fi, _ := os.Stat(gone)
	p := f.src("2024/a.jpg")
	os.WriteFile(p, b, 0o644)
	os.Chtimes(p, fi.ModTime(), fi.ModTime())
	// its folder in the delete location replaced by a link to another
	// folder, which holds someone's a.xmp
	outside := realTempDir(t)
	theirs := filepath.Join(outside, "a.xmp")
	os.WriteFile(theirs, []byte("<x/>"), 0o644)
	folder := filepath.Dir(gone)
	if err := os.RemoveAll(folder); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(outside, folder); err != nil {
		t.Skipf("no symlinks here: %v", err)
	}
	a := f.apply(FlagApplyOptions{})
	if !exists(theirs) || exists(f.src("2024/a.xmp")) {
		t.Fatalf("a file the link leads to was moved: %+v", a.Restores)
	}
	if len(a.Restores.Restored) != 0 || len(a.Restores.Failed) != 1 || !strings.Contains(a.Restores.Failed[0].Why, "is a link or a file, not a folder") {
		t.Fatalf("%+v", a.Restores)
	}
	if d, _ := f.st.DeletedPhoto(id); d.State() != "restore asked" {
		t.Fatalf("state: %s", d.State())
	}
	// the link removed, it counts as moved back
	os.Remove(folder)
	if a := f.apply(FlagApplyOptions{}); len(a.Restores.Restored) != 1 {
		t.Fatalf("with the link gone: %+v", a.Restores)
	}
}

// A restored photo has the flags people gave it, but not the flags for
// deletion: restoring it is that decision taken back, and with them it
// would be deleted again by the next flags apply.
func TestRestoredPhotoIsNotDeletedAgain(t *testing.T) {
	f := newFlagMoveFixture(t, map[string]string{"2024/a.jpg": "aaaa", "2024/c.jpg": "cc", "b.jpg": "bb"})
	if err := f.st.SetFlag(5, f.ids["2024/a.jpg"], store.FlagKeep); err != nil { // someone who does not decide
		t.Fatal(err)
	}
	f.deleteAndAsk("2024/a.jpg")
	if a := f.apply(FlagApplyOptions{}); len(a.Restores.Restored) != 1 {
		t.Fatalf("%+v", a.Restores)
	}
	p := f.src("2024/a.jpg")
	fi, _ := os.Stat(p)
	fp, _ := Fingerprint(p, fi.Size())
	r := &store.Result{Photo: store.Photo{Path: p, Size: fi.Size(), MTime: fi.ModTime().Unix(), Fingerprint: fp, Version: store.SchemaVersion}}
	if err := f.st.Save([]*store.Result{r}); err != nil {
		t.Fatal(err)
	}
	if got, _ := f.st.Flags(5, []int64{r.Photo.ID}); got[r.Photo.ID] != store.FlagKeep {
		t.Fatalf("the flag someone gave it is not back: %v", got)
	}
	if got, _ := f.st.Flags(0, []int64{r.Photo.ID}); got[r.Photo.ID] != store.FlagNone {
		t.Fatalf("the flag for deletion is back: %v", got)
	}
	if a := f.apply(FlagApplyOptions{}); len(a.Deleted) != 0 || !exists(p) {
		t.Fatalf("the restored photo was deleted again: %+v", a)
	}
}

// A deleted photo's folder in the delete location replaced by a link: what
// the link leads to says nothing of the deleted copy. It is not found gone
// (the folder linked to does not hold it), one found gone before is not
// found back (the folder linked to holds a file of its name), and nothing
// is forgotten while that is so.
func TestForgetGoneDeletedLooksThroughNoLink(t *testing.T) {
	f := newFlagMoveFixture(t, map[string]string{"2024/a.jpg": "aaaa", "2024/c.jpg": "cc", "b.jpg": "bb"})
	id, gone := f.deleteAndAsk("2024/a.jpg")
	f.st.CancelRestore(id)
	folder := filepath.Dir(gone)
	kept := folder + ".kept"
	if err := os.Rename(folder, kept); err != nil {
		t.Fatal(err)
	}
	outside := realTempDir(t)
	if err := os.Symlink(outside, folder); err != nil {
		t.Skipf("no symlinks here: %v", err)
	}
	now := time.Now()
	if n, err := ForgetGoneDeleted(f.st, now); err != nil || n != 0 {
		t.Fatalf("%d %v", n, err)
	}
	if d, _ := f.st.DeletedPhoto(id); d == nil || d.GoneAt != 0 {
		t.Fatalf("found gone through a link: %+v", d)
	}
	later := now.Add(store.KeepDeleted + time.Hour)
	if n, err := ForgetGoneDeleted(f.st, later); err != nil || n != 0 {
		t.Fatalf("forgotten on what a link leads to: %d %v", n, err)
	}
	// the real folder back, its file removed: found gone
	os.Remove(folder)
	os.Rename(kept, folder)
	os.Remove(gone)
	if n, err := ForgetGoneDeleted(f.st, now); err != nil || n != 0 {
		t.Fatalf("%d %v", n, err)
	}
	if d, _ := f.st.DeletedPhoto(id); d == nil || d.GoneAt == 0 {
		t.Fatalf("not found gone: %+v", d)
	}
	// the folder replaced by a link again, to one holding a file of its
	// name: not found back, and held however long ago it was found gone
	os.RemoveAll(folder)
	os.WriteFile(filepath.Join(outside, filepath.Base(gone)), []byte("zzzz"), 0o644)
	if err := os.Symlink(outside, folder); err != nil {
		t.Fatal(err)
	}
	if n, err := ForgetGoneDeleted(f.st, later); err != nil || n != 0 {
		t.Fatalf("forgotten while its folder is a link: %d %v", n, err)
	}
	if d, _ := f.st.DeletedPhoto(id); d == nil || d.GoneAt == 0 {
		t.Fatalf("found back through a link, or forgotten: %+v", d)
	}
	// the link removed: gone, and long enough ago
	os.Remove(folder)
	if n, err := ForgetGoneDeleted(f.st, later); err != nil || n != 1 {
		t.Fatalf("with the link gone: %d %v", n, err)
	}
}

// The delete location's drive unplugged while the deleted photos are looked
// for (it was ready when the run began): a file not found then is not
// known gone. Nothing is found gone, and nothing found gone before is
// forgotten, until a run in which the location is still there afterwards.
func TestForgetGoneDeletedNotWhenTheLocationGoesAwayMeanwhile(t *testing.T) {
	f := newFlagMoveFixture(t, map[string]string{"a.jpg": "aaaa", "b.jpg": "bb", "c.jpg": "cccc"})
	ida, gonea := f.deleteAndAsk("a.jpg")
	if err := f.st.CancelRestore(ida); err != nil {
		t.Fatal(err)
	}
	// a's file is gone from the delete location, and found gone
	if err := os.Remove(gonea); err != nil {
		t.Fatal(err)
	}
	now := time.Now()
	if n, err := ForgetGoneDeleted(f.st, now); err != nil || n != 0 {
		t.Fatalf("%d %v", n, err)
	}
	// c is deleted too, and its file is still there
	f.flag("c.jpg", store.FlagDelete)
	if a := f.apply(FlagApplyOptions{}); len(a.Deleted) != 1 {
		t.Fatalf("%+v", a)
	}
	ds, _, _ := f.st.DeletedPhotos(10, 0)
	if len(ds) != 2 {
		t.Fatalf("%d deleted photos", len(ds))
	}
	var idc int64
	for _, d := range ds {
		if d.ID != ida {
			idc = d.ID
		}
	}
	// the drive goes away at the first lookup: every file reads as not there
	marker := filepath.Join(f.trash, StorageMarker)
	token, err := os.ReadFile(marker)
	if err != nil {
		t.Fatal(err)
	}
	old := lstatDeleted
	t.Cleanup(func() { lstatDeleted = old })
	lstatDeleted = func(p string) (os.FileInfo, error) {
		os.Remove(marker)
		return nil, &os.PathError{Op: "lstat", Path: p, Err: syscall.ENOENT}
	}
	later := now.Add(store.KeepDeleted + time.Hour)
	if n, err := ForgetGoneDeleted(f.st, later); err != nil || n != 0 {
		t.Fatalf("forgotten though the location went away: %d %v", n, err)
	}
	if d, _ := f.st.DeletedPhoto(idc); d == nil || d.GoneAt != 0 {
		t.Fatalf("a file on an unplugged drive was found gone: %+v", d)
	}
	if d, _ := f.st.DeletedPhoto(ida); d == nil || d.GoneAt != now.Unix() {
		t.Fatalf("the one found gone before: %+v", d)
	}
	// the drive back: what is gone is forgotten, what is there is not
	lstatDeleted = old
	if err := os.WriteFile(marker, token, 0o644); err != nil {
		t.Fatal(err)
	}
	if n, err := ForgetGoneDeleted(f.st, later); err != nil || n != 1 {
		t.Fatalf("with the location back: %d %v", n, err)
	}
	if d, _ := f.st.DeletedPhoto(idc); d == nil || d.GoneAt != 0 {
		t.Fatalf("the file still there: %+v", d)
	}
}

// A file put back by hand is taken for the photo only once its deleted copy
// is known gone: not when the delete location goes away just as the copy is
// looked for.
func TestRestorePutBackNotWhenTheLocationGoesAwayMeanwhile(t *testing.T) {
	f := newFlagMoveFixture(t, map[string]string{"a.jpg": "aaaa", "b.jpg": "bb"})
	_, gone := f.deleteAndAsk("a.jpg")
	if err := os.WriteFile(f.src("a.jpg"), []byte("aaaa"), 0o644); err != nil {
		t.Fatal(err)
	}
	marker := filepath.Join(f.trash, StorageMarker)
	old := lstatDeleted
	t.Cleanup(func() { lstatDeleted = old })
	lstatDeleted = func(p string) (os.FileInfo, error) {
		if p == gone {
			os.Remove(marker)
			return nil, &os.PathError{Op: "lstat", Path: p, Err: syscall.ENOENT}
		}
		return old(p)
	}
	res, err := ApplyRestores(f.st, false, func(string, ...any) {})
	if err != nil {
		t.Fatal(err)
	}
	if len(res.Restored) != 0 || len(res.Waiting) != 1 {
		t.Fatalf("taken as restored though the location went away: %+v", res)
	}
}

// A photo in a set, deleted and restored, is in its set again once it is
// catalogued again, put there by whoever put it there; the set's other
// photo stays.
func TestSetsKeptThroughDeleteAndRestore(t *testing.T) {
	f := newFlagMoveFixture(t, map[string]string{"2024/a.jpg": "aaaa", "b.jpg": "bb"})
	set, err := f.st.CreateSet(0, "Book picks")
	if err != nil {
		t.Fatal(err)
	}
	if _, err := f.st.AddToSet(set, 7, []int64{f.ids["2024/a.jpg"], f.ids["b.jpg"]}); err != nil {
		t.Fatal(err)
	}
	f.deleteAndAsk("2024/a.jpg")
	if s, _ := f.st.Set(set); s == nil || s.Count != 1 {
		t.Fatalf("the set while its photo is deleted: %+v", s)
	}
	if a := f.apply(FlagApplyOptions{}); len(a.Restores.Restored) != 1 {
		t.Fatalf("%+v", a.Restores)
	}
	back := catalogueAgain(t, f.st, f.src("2024/a.jpg"))
	in, err := f.st.InSet(set, []int64{back, f.ids["b.jpg"]})
	if err != nil || !in[f.ids["b.jpg"]] {
		t.Fatalf("%v %v", in, err)
	}
	if !in[back] {
		t.Fatal("restored, the photo is no longer in its set")
	}
	var by int64
	if err := f.st.DB.QueryRow(`SELECT added_by FROM set_photos WHERE set_id = ? AND photo_id = ?`, set, back).Scan(&by); err != nil || by != 7 {
		t.Fatalf("back in its set as put there by account %d, want 7 (%v)", by, err)
	}
}

// A judgement an admin left out of training stays left out when its photo
// is deleted, restored and catalogued again; one that counted still counts.
func TestJudgementLeftOutStaysOutThroughDeleteAndRestore(t *testing.T) {
	f := newFlagMoveFixture(t, map[string]string{"2024/a.jpg": "aaaa", "2024/c.jpg": "cc", "b.jpg": "bb"})
	out, err := f.st.AddFeedback(store.Feedback{PhotoID: f.ids["2024/a.jpg"], Rater: "bea", Rating: sql.NullFloat64{Float64: 2, Valid: true}})
	if err != nil {
		t.Fatal(err)
	}
	if n, err := f.st.ExcludeFeedback([]int64{out}, "root"); err != nil || n != 1 {
		t.Fatalf("%d %v", n, err)
	}
	var at int64
	if err := f.st.DB.QueryRow(`SELECT excluded_at FROM aesthetic_feedback WHERE id = ?`, out).Scan(&at); err != nil || at == 0 {
		t.Fatalf("%d %v", at, err)
	}
	f.deleteAndAsk("2024/a.jpg") // adds ann's rating, which counts
	if a := f.apply(FlagApplyOptions{}); len(a.Restores.Restored) != 1 {
		t.Fatalf("%+v", a.Restores)
	}
	back := catalogueAgain(t, f.st, f.src("2024/a.jpg"))
	rows, err := f.st.DB.Query(`SELECT rater, excluded_at, excluded_by FROM aesthetic_feedback WHERE photo_id = ? ORDER BY rater`, back)
	if err != nil {
		t.Fatal(err)
	}
	defer rows.Close()
	got := map[string][2]any{}
	for rows.Next() {
		var rater, by string
		var when int64
		if err := rows.Scan(&rater, &when, &by); err != nil {
			t.Fatal(err)
		}
		got[rater] = [2]any{when, by}
	}
	if len(got) != 2 || got["ann"] != [2]any{int64(0), ""} {
		t.Fatalf("judgements back: %v", got)
	}
	if got["bea"] != [2]any{at, "root"} {
		t.Fatalf("the judgement left out came back counted: %v (left out at %d by root)", got["bea"], at)
	}
}
