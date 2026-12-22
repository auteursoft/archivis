package indexer

import (
	"context"
	"database/sql"
	"os"
	"strings"
	"testing"
	"time"

	"github.com/auteursoft/archivis/internal/store"
)

// Restore and verify together: a photo verify found corrupted is still that
// photo, deleted and restored.

// catalogueAgain catalogues the file at path as the index does (its size,
// date and content), and returns the photo's id.
func catalogueAgain(t *testing.T, st *store.Store, path string) int64 {
	t.Helper()
	fi, err := os.Stat(path)
	if err != nil {
		t.Fatal(err)
	}
	fp, _ := Fingerprint(path, fi.Size())
	r := &store.Result{Photo: store.Photo{Path: path, Size: fi.Size(), MTime: fi.ModTime().Unix(), Fingerprint: fp, Version: store.SchemaVersion}}
	if err := st.Save([]*store.Result{r}); err != nil {
		t.Fatal(err)
	}
	return r.Photo.ID
}

// corruptThenDelete catalogues rel as the index does, damages its file with
// its size and date kept, has verify find it, rates it, and deletes it. It
// returns the file's path and its deleted photo, a restore asked for.
func (f *flagMoveFixture) corruptThenDelete(rel, damaged string) (string, *store.DeletedPhoto) {
	f.t.Helper()
	p := f.src(rel)
	id := catalogueAgain(f.t, f.st, p)
	fi, _ := os.Stat(p)
	if err := os.WriteFile(p, []byte(damaged), 0o644); err != nil {
		f.t.Fatal(err)
	}
	os.Chtimes(p, fi.ModTime(), fi.ModTime())
	if res, err := Verify(context.Background(), f.st, VerifyOptions{}); err != nil || len(res.Corrupt) != 1 || res.Corrupt[0].Path != p {
		f.t.Fatalf("%+v %v", res, err)
	}
	if _, err := f.st.AddFeedback(store.Feedback{PhotoID: id, Rater: "ann", Rating: sql.NullFloat64{Float64: 8, Valid: true}}); err != nil {
		f.t.Fatal(err)
	}
	if err := f.st.SetFlag(0, id, store.FlagDelete); err != nil {
		f.t.Fatal(err)
	}
	a := f.apply(FlagApplyOptions{})
	ds, _, _ := f.st.DeletedPhotos(10, 0)
	if len(a.Deleted) != 1 || len(ds) != 1 {
		f.t.Fatalf("deleting the corrupted photo: %+v, %d kept", a, len(ds))
	}
	if err := f.st.RequestRestore(ds[0].ID, "root"); err != nil {
		f.t.Fatal(err)
	}
	return p, &ds[0]
}

// A photo verify found corrupted can still be deleted, and restored: it
// comes back as the file it is, with what it was given, still reported.
func TestCorruptPhotoDeletedCanBeRestored(t *testing.T) {
	f := newFlagMoveFixture(t, map[string]string{"2024/a.jpg": "aaaa", "2024/c.jpg": "cc", "b.jpg": "bb"})
	p, _ := f.corruptThenDelete("2024/a.jpg", "aXaa")
	a := f.apply(FlagApplyOptions{})
	if len(a.Restores.Restored) != 1 || len(a.Restores.Failed)+len(a.Restores.Waiting) != 0 {
		t.Fatalf("restoring it: %+v", a.Restores)
	}
	if b, _ := os.ReadFile(p); string(b) != "aXaa" {
		t.Fatalf("back as %q", b)
	}
	// catalogued again as it is, it has what it was given, and verify
	// still reports it
	back := catalogueAgain(t, f.st, p)
	if fb, _ := f.st.PhotoFeedback(back, "ann"); fb == nil || fb.Rating.Float64 != 8 {
		t.Fatalf("rating: %+v", fb)
	}
	if res, err := Verify(context.Background(), f.st, VerifyOptions{}); err != nil || len(res.Corrupt) != 1 || res.Corrupt[0].Path != p {
		t.Fatalf("verify after the restore: %+v %v", res, err)
	}
}

// The content a check found is the deleted photo's only in its own file: a
// deleted copy holding other content, or content found in another file, is
// not moved back.
func TestCorruptPhotoRestoreNeedsItsOwnFilesFailure(t *testing.T) {
	f := newFlagMoveFixture(t, map[string]string{"2024/a.jpg": "aaaa", "2024/c.jpg": "cc", "b.jpg": "bb"})
	p, d := f.corruptThenDelete("2024/a.jpg", "aXaa")
	// the failure is known of a file of another name only
	if res, err := f.st.DB.Exec(`UPDATE fixity_rot SET name = 'other.jpg'`); err != nil {
		t.Fatal(err)
	} else if n, _ := res.RowsAffected(); n != 1 {
		t.Fatalf("%d failures marked", n)
	}
	a := f.apply(FlagApplyOptions{})
	if len(a.Restores.Restored) != 0 || len(a.Restores.Failed) != 1 || !strings.Contains(a.Restores.Failed[0].Why, "catalogued") {
		t.Fatalf("content found in another file took the deleted copy back: %+v", a.Restores)
	}
	if exists(p) || !exists(d.DeletedPath) {
		t.Fatal("the deleted copy was moved")
	}
	// its own again, but the copy changed once more since: not that either
	if _, err := f.st.DB.Exec(`UPDATE fixity_rot SET name = 'a.jpg'`); err != nil {
		t.Fatal(err)
	}
	di, _ := os.Stat(d.DeletedPath)
	if err := os.WriteFile(d.DeletedPath, []byte("aYaa"), 0o644); err != nil {
		t.Fatal(err)
	}
	os.Chtimes(d.DeletedPath, di.ModTime(), di.ModTime())
	a = f.apply(FlagApplyOptions{})
	if len(a.Restores.Restored) != 0 || len(a.Restores.Failed) != 1 {
		t.Fatalf("content no check found took the deleted copy back: %+v", a.Restores)
	}
	if exists(p) || !exists(d.DeletedPath) {
		t.Fatal("the deleted copy was moved")
	}
}

// Catalogued again at its place, the corrupted file is the deleted photo
// only with the content a check found in that file: other content of the
// same size and date there is a new photo.
func TestCorruptPhotoReturningIsKnownByItsFailure(t *testing.T) {
	f := newFlagMoveFixture(t, map[string]string{"2024/a.jpg": "aaaa", "2024/c.jpg": "cc", "b.jpg": "bb"})
	p, d := f.corruptThenDelete("2024/a.jpg", "aXaa")
	// put back by hand, with other content of the same size and date
	if err := os.MkdirAll(f.src("2024"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(p, []byte("aZaa"), 0o644); err != nil {
		t.Fatal(err)
	}
	when := time.Unix(d.MTime, 0)
	os.Chtimes(p, when, when)
	other := catalogueAgain(t, f.st, p)
	if fb, _ := f.st.PhotoFeedback(other, "ann"); fb != nil {
		t.Fatalf("another file at its place was given the deleted photo's rating: %+v", fb)
	}
	if k, _ := f.st.DeletedPhoto(d.ID); k == nil || k.RestoredAt != 0 {
		t.Fatalf("the deleted photo was used up by another file: %+v", k)
	}
}

// A delete location that keeps dates coarsely gives the file back with
// another date: it is still the deleted photo, by the content a check found
// in its file, and verify still reports it under its new date.
func TestCorruptPhotoRestoredWithAnotherDateIsStillReported(t *testing.T) {
	f := newFlagMoveFixture(t, map[string]string{"2024/a.jpg": "aaaa", "2024/c.jpg": "cc", "b.jpg": "bb"})
	p, d := f.corruptThenDelete("2024/a.jpg", "aXaa")
	shifted := time.Unix(d.MTime+1, 0)
	if err := os.Chtimes(d.DeletedPath, shifted, shifted); err != nil {
		t.Fatal(err)
	}
	a := f.apply(FlagApplyOptions{})
	if len(a.Restores.Restored) != 1 || len(a.Restores.Failed)+len(a.Restores.Waiting) != 0 {
		t.Fatalf("restoring it: %+v", a.Restores)
	}
	back := catalogueAgain(t, f.st, p)
	if fb, _ := f.st.PhotoFeedback(back, "ann"); fb == nil || fb.Rating.Float64 != 8 {
		t.Fatalf("rating: %+v", fb)
	}
	if k, _ := f.st.DeletedPhoto(d.ID); k == nil || k.RestoredAt == 0 {
		t.Fatalf("not marked restored: %+v", k)
	}
	if res, err := Verify(context.Background(), f.st, VerifyOptions{}); err != nil || len(res.Corrupt) != 1 || res.Corrupt[0].Path != p {
		t.Fatalf("verify after the restore: %+v %v", res, err)
	}
}

// Put back by hand, its deleted copy gone, the corrupted file is taken for
// the photo as a restore would move it: it is the file a check found.
func TestCorruptPhotoPutBackByHandIsRestored(t *testing.T) {
	f := newFlagMoveFixture(t, map[string]string{"2024/a.jpg": "aaaa", "2024/c.jpg": "cc", "b.jpg": "bb"})
	p, d := f.corruptThenDelete("2024/a.jpg", "aXaa")
	if err := os.Rename(d.DeletedPath, p); err != nil {
		t.Fatal(err)
	}
	a := f.apply(FlagApplyOptions{})
	if len(a.Restores.Restored) != 1 || len(a.Restores.Failed)+len(a.Restores.Waiting) != 0 {
		t.Fatalf("put back by hand: %+v", a.Restores)
	}
	if fb, _ := f.st.PhotoFeedback(catalogueAgain(t, f.st, p), "ann"); fb == nil || fb.Rating.Float64 != 8 {
		t.Fatalf("rating: %+v", fb)
	}
}
