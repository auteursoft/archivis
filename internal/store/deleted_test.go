package store

import (
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"
)

// deletedFixture is a catalogue with one photo given a named face, a
// rating and a star, decided for deletion and recorded as moved to the
// delete location.
func deletedFixture(t *testing.T) (*Store, Photo, int64) {
	t.Helper()
	st, err := Open(filepath.Join(t.TempDir(), "d.db"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { st.Close() })
	r := &Result{Photo: Photo{Path: "/pics/a.jpg", Size: 10, MTime: 100, Fingerprint: "0123456789abcdef0123456789abcdef", Version: SchemaVersion, FaceCount: 2},
		Faces: []Face{{X1: .1, Y1: .1, X2: .3, Y2: .4, Score: .9, Embedding: make([]byte, 1024)}, {Ordinal: 1, X1: .6, Y1: .1, X2: .8, Y2: .4, Score: .9, Embedding: make([]byte, 1024)}}}
	if err := st.Save([]*Result{r}); err != nil {
		t.Fatal(err)
	}
	p := r.Photo
	if _, err := st.LabelFaces("Ada", []int64{r.Faces[0].ID}); err != nil {
		t.Fatal(err)
	}
	if _, err := st.AddFeedback(Feedback{PhotoID: p.ID, Rater: "ann", Rating: sql.NullFloat64{Float64: 8, Valid: true}}); err != nil {
		t.Fatal(err)
	}
	if err := st.SetStar(7, p.ID, true); err != nil {
		t.Fatal(err)
	}
	if err := st.SetFlag(0, p.ID, FlagDelete); err != nil {
		t.Fatal(err)
	}
	if _, err := st.MovedToDelete(p.ID, p.Path, "/trash/pics/a.jpg", "root"); err != nil {
		t.Fatal(err)
	}
	ds, _, err := st.DeletedPhotos(10, 0)
	if err != nil || len(ds) != 1 {
		t.Fatalf("%v %v", ds, err)
	}
	return st, p, ds[0].ID
}

// What people gave a deleted photo is kept; a restore is asked for once,
// can be taken back, and once the file is back and catalogued again (at
// its path, as moved back) the names, ratings and stars return, once.
func TestDeletedPhotoComesBack(t *testing.T) {
	st, p, id := deletedFixture(t)
	d, _ := st.DeletedPhoto(id)
	g := d.Given
	if d.Path != p.Path || d.DeletedPath != "/trash/pics/a.jpg" || d.Decided != "root" || d.State() != "deleted" ||
		len(g.Faces) != 1 || g.Faces[0].Person != "Ada" || len(g.Feedback) != 1 || *g.Feedback[0].Rating != 8 || len(g.Stars) != 1 || g.Stars[0].User != 7 {
		t.Fatalf("kept: %+v", d)
	}
	if n := st.Count(false); n != 0 {
		t.Fatal("the photo is still catalogued")
	}
	if err := st.RequestRestore(id, "root"); err != nil {
		t.Fatal(err)
	}
	if err := st.RequestRestore(id, "root"); !errors.Is(err, ErrNotRestorable) {
		t.Fatalf("asked twice: %v", err)
	}
	if err := st.RequestRestore(999, "root"); err == nil {
		t.Fatal("asked for a photo never deleted")
	}
	st.CancelRestore(id)
	if ps, _ := st.PendingRestores(); len(ps) != 0 {
		t.Fatalf("pending after taking back: %+v", ps)
	}
	st.RequestRestore(id, "root")
	if ps, _ := st.PendingRestores(); len(ps) != 1 || ps[0].RestoreRequestedBy != "root" {
		t.Fatalf("pending: %+v", ps)
	}
	if err := st.MovedBack(id, "root"); err != nil {
		t.Fatal(err)
	}
	if ps, _ := st.PendingRestores(); len(ps) != 0 {
		t.Fatal("still pending once moved back")
	}
	if ms, _, _ := st.FlagMoves(10, 0); len(ms) != 2 || ms[0].Kind != MoveRestored || ms[0].From != "/trash/pics/a.jpg" || ms[0].To != p.Path {
		t.Fatalf("moves: %+v", ms)
	}
	// catalogued again, as the index finds it: faces found anew
	again := &Result{Photo: Photo{Path: p.Path, Size: 10, MTime: 100, Fingerprint: p.Fingerprint, Version: SchemaVersion, FaceCount: 2},
		Faces: []Face{{X1: .11, Y1: .1, X2: .31, Y2: .41, Score: .9, Embedding: make([]byte, 1024)}, {Ordinal: 1, X1: .6, Y1: .1, X2: .8, Y2: .4, Score: .9, Embedding: make([]byte, 1024)}}}
	if err := st.Save([]*Result{again}); err != nil {
		t.Fatal(err)
	}
	fs, _ := st.FacesForPhoto(again.Photo.ID)
	ada, _ := st.PersonByName("Ada")
	if !fs[0].PersonID.Valid || fs[0].PersonID.Int64 != ada.ID || fs[0].PersonSource.String != "manual" || fs[1].PersonID.Valid {
		t.Fatalf("faces: %+v", fs)
	}
	if fb, _ := st.PhotoFeedback(again.Photo.ID, "ann"); fb == nil || fb.Rating.Float64 != 8 {
		t.Fatalf("rating: %+v", fb)
	}
	if s, _ := st.Starred(7, []int64{again.Photo.ID}); !s[again.Photo.ID] {
		t.Fatal("star not back")
	}
	if d, _ := st.DeletedPhoto(id); d.State() != "restored" {
		t.Fatalf("state: %s", d.State())
	}
	// once only: a copy catalogued later gets nothing
	copyR := &Result{Photo: Photo{Path: "/elsewhere/a.jpg", Size: 10, MTime: 100, Fingerprint: p.Fingerprint, Version: SchemaVersion}}
	st.Save([]*Result{copyR})
	if fb, _ := st.PhotoFeedback(copyR.Photo.ID, "ann"); fb != nil {
		t.Fatal("given twice")
	}
}

// A deleted photo copied back by hand, anywhere, is known by its content.
func TestDeletedPhotoCopiedBackByHand(t *testing.T) {
	st, p, id := deletedFixture(t)
	r := &Result{Photo: Photo{Path: "/other/a copy.jpg", Size: 10, MTime: 555, Fingerprint: p.Fingerprint, Version: SchemaVersion}}
	if err := st.Save([]*Result{r}); err != nil {
		t.Fatal(err)
	}
	if fb, _ := st.PhotoFeedback(r.Photo.ID, "ann"); fb == nil {
		t.Fatal("the rating did not come back")
	}
	if d, _ := st.DeletedPhoto(id); d.RestoredAt == 0 {
		t.Fatal("not marked restored")
	}
	// a different photo at the old path is not taken for it
	st2, p2, _ := deletedFixture(t)
	other := &Result{Photo: Photo{Path: p2.Path, Size: 11, MTime: 100, Fingerprint: "ffffffffffffffffffffffffffffffff", Version: SchemaVersion}}
	st2.Save([]*Result{other})
	if fb, _ := st2.PhotoFeedback(other.Photo.ID, "ann"); fb != nil {
		t.Fatal("another file at the old path took the deleted photo's rating")
	}
}

// Only a whole-content fingerprint shows a file anywhere is the deleted
// one: an old size-and-edges fingerprint can be shared by other pictures.
func TestDeletedReturningNotByLegacyFingerprint(t *testing.T) {
	st, err := Open(filepath.Join(t.TempDir(), "l.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer st.Close()
	const legacy = "0123456789abcdef01234567" // 24: size and edges only
	r := &Result{Photo: Photo{Path: "/pics/old.jpg", Size: 10, MTime: 100, Fingerprint: legacy, Version: SchemaVersion}}
	if err := st.Save([]*Result{r}); err != nil {
		t.Fatal(err)
	}
	st.SetFlag(0, r.Photo.ID, FlagDelete)
	if _, err := st.MovedToDelete(r.Photo.ID, "/pics/old.jpg", "/trash/old.jpg", "root"); err != nil {
		t.Fatal(err)
	}
	other := &Result{Photo: Photo{Path: "/elsewhere/other.jpg", Size: 10, MTime: 555, Fingerprint: legacy, Version: SchemaVersion}}
	if err := st.Save([]*Result{other}); err != nil {
		t.Fatal(err)
	}
	ds, _, _ := st.DeletedPhotos(10, 0)
	if len(ds) != 1 || ds[0].RestoredAt != 0 {
		t.Fatalf("another picture with the old fingerprint took the deleted one's place: %+v", ds)
	}
}

// Another file put at a deleted photo's old path, with its size and date,
// is not taken for it when both have a whole-content fingerprint and they
// differ; with an old size-and-edges fingerprint, size and date are all
// there is to go by.
func TestDeletedReturningNotByAFileOfTheSameSize(t *testing.T) {
	st, p, id := deletedFixture(t)
	other := &Result{Photo: Photo{Path: p.Path, Size: p.Size, MTime: p.MTime, Fingerprint: "ffffffffffffffffffffffffffffffff", Version: SchemaVersion}}
	if err := st.Save([]*Result{other}); err != nil {
		t.Fatal(err)
	}
	if d, _ := st.DeletedPhoto(id); d == nil || d.RestoredAt != 0 {
		t.Fatalf("another file of the same size and date took the deleted photo's place: %+v", d)
	}
	if n, _ := st.StarCount(7); n != 0 {
		t.Fatalf("its star went to another picture: %d", n)
	}
	// the same, but the deleted photo's fingerprint is an old one
	st.DB.Exec(`UPDATE deleted_photos SET fingerprint = '0123456789abcdef01234567' WHERE id = ?`, id)
	st.DB.Exec(`DELETE FROM photos WHERE id = ?`, other.Photo.ID)
	again := &Result{Photo: Photo{Path: p.Path, Size: p.Size, MTime: p.MTime, Fingerprint: "eeeeeeeeeeeeeeeeeeeeeeeeeeeeeeee", Version: SchemaVersion}}
	if err := st.Save([]*Result{again}); err != nil {
		t.Fatal(err)
	}
	if d, _ := st.DeletedPhoto(id); d == nil || d.RestoredAt == 0 {
		t.Fatalf("an old fingerprint: not matched by path, size and date: %+v", d)
	}
}

// Taking back a restore says when there is nothing to take back.
func TestCancelRestoreSaysWhy(t *testing.T) {
	st, _, id := deletedFixture(t)
	if err := st.CancelRestore(999); err == nil || !strings.Contains(err.Error(), "no deleted photo 999") {
		t.Fatalf("an unknown one: %v", err)
	}
	if err := st.CancelRestore(id); !errors.Is(err, ErrNoRestoreAsked) {
		t.Fatalf("none asked for: %v", err)
	}
	st.RequestRestore(id, "root")
	if err := st.CancelRestore(id); err != nil {
		t.Fatalf("asked for: %v", err)
	}
	if d, _ := st.DeletedPhoto(id); d.RestoreRequestedAt != 0 {
		t.Fatal("not taken back")
	}
	st.RequestRestore(id, "root")
	st.DB.Exec(`UPDATE deleted_photos SET moved_back_at = 1 WHERE id = ?`, id)
	if err := st.CancelRestore(id); !errors.Is(err, ErrNotRestorable) {
		t.Fatalf("moved back already: %v", err)
	}
}

// fakeRows gives n rows, then stops with err.
type fakeRows struct {
	n      int
	err    error
	closed bool
}

func (r *fakeRows) Next() bool   { r.n--; return r.n >= 0 }
func (r *fakeRows) Err() error   { return r.err }
func (r *fakeRows) Close() error { r.closed = true; return nil }

// Rows stopped partway by an error are an error: what a deleted photo was
// given is kept whole, or the delete is not recorded.
func TestEachRowStoppedPartway(t *testing.T) {
	r := &fakeRows{n: 2, err: errors.New("disk I/O error")}
	seen := 0
	if err := eachRow(r, func() error { seen++; return nil }); err == nil || seen != 2 || !r.closed {
		t.Fatalf("err %v, %d rows, closed %v", err, seen, r.closed)
	}
	r = &fakeRows{n: 3}
	if err := eachRow(r, func() error { return nil }); err != nil || !r.closed {
		t.Fatalf("err %v, closed %v", err, r.closed)
	}
}

// A Moved row finds its deleted photo by where it was moved from, also
// for one recorded before that was kept (found by its path then).
func TestDeletedAtByWhereItWasMovedFrom(t *testing.T) {
	st, p, id := deletedFixture(t)
	if d, err := st.DeletedAt(p.Path, "/trash/pics/a.jpg", moveAt(t, st)); err != nil || d == nil || d.ID != id {
		t.Fatalf("%+v %v", d, err)
	}
	if d, _ := st.DeletedAt("/elsewhere/a.jpg", "/trash/pics/a.jpg", moveAt(t, st)); d != nil {
		t.Fatalf("found for another move: %+v", d)
	}
	st.DB.Exec(`UPDATE deleted_photos SET moved_from = ''`) // recorded before
	if d, err := st.DeletedAt(p.Path, "/trash/pics/a.jpg", moveAt(t, st)); err != nil || d == nil || d.ID != id {
		t.Fatalf("recorded before, not found: %+v %v", d, err)
	}
}

// moveAt is when the latest delete move was logged.
func moveAt(t *testing.T, st *Store) int64 {
	t.Helper()
	ms, _, err := st.FlagMoves(50, 0)
	if err != nil {
		t.Fatal(err)
	}
	for _, m := range ms {
		if m.Kind == FlagDelete {
			return m.At
		}
	}
	t.Fatal("no delete move logged")
	return 0
}

// A photo deleted, restored and deleted again to the same place has two
// Moved rows of the same paths: each stands for its own record, so the
// older row shows a photo restored, and its button never acts on the
// record of the later delete. Once the older record is forgotten, its row
// stands for none.
func TestDeletedAtIsTheMovesOwnRecord(t *testing.T) {
	st, p, first := deletedFixture(t)
	// the first delete was a while ago
	for _, q := range []string{`UPDATE deleted_photos SET deleted_at = deleted_at - 1000`, `UPDATE flag_moves SET at = at - 1000`} {
		if _, err := st.DB.Exec(q); err != nil {
			t.Fatal(err)
		}
	}
	st.RequestRestore(first, "root")
	if err := st.MovedBack(first, "root"); err != nil {
		t.Fatal(err)
	}
	again := &Result{Photo: Photo{Path: p.Path, Size: 10, MTime: 100, Fingerprint: p.Fingerprint, Version: SchemaVersion}}
	if err := st.Save([]*Result{again}); err != nil {
		t.Fatal(err)
	}
	// (catalogued without its faces: the name given is still to come)
	if d, _ := st.DeletedPhoto(first); !strings.HasPrefix(d.State(), "restored") {
		t.Fatalf("state: %s", d.State())
	}
	// deleted again, to the same place
	st.SetFlag(0, again.Photo.ID, FlagDelete)
	if _, err := st.MovedToDelete(again.Photo.ID, p.Path, "/trash/pics/a.jpg", "root"); err != nil {
		t.Fatal(err)
	}
	ms, _, err := st.FlagMoves(10, 0)
	if err != nil {
		t.Fatal(err)
	}
	var dels []FlagMove // newest first
	for _, m := range ms {
		if m.Kind == FlagDelete {
			dels = append(dels, m)
		}
	}
	if len(dels) != 2 || dels[0].From != dels[1].From || dels[0].To != dels[1].To {
		t.Fatalf("moves: %+v", ms)
	}
	newer, err := st.DeletedAt(dels[0].From, dels[0].To, dels[0].At)
	if err != nil || newer == nil || newer.ID == first || newer.State() != "deleted" {
		t.Fatalf("the later move's record: %+v %v", newer, err)
	}
	older, err := st.DeletedAt(dels[1].From, dels[1].To, dels[1].At)
	if err != nil || older == nil || older.ID != first || !strings.HasPrefix(older.State(), "restored") {
		t.Fatalf("the earlier move's row stands for %+v (%v), want its own record, restored", older, err)
	}
	// the earlier record forgotten: its row stands for none, not for the later one
	if _, err := st.DB.Exec(`DELETE FROM deleted_photos WHERE id = ?`, first); err != nil {
		t.Fatal(err)
	}
	if d, err := st.DeletedAt(dels[1].From, dels[1].To, dels[1].At); err != nil || d != nil {
		t.Fatalf("the earlier move's row, its record forgotten, stands for %+v (%v)", d, err)
	}
	// a record written a second off its move (the clock ticked between
	// the two, in a catalogue from before they shared one time) is found
	if _, err := st.DB.Exec(`UPDATE deleted_photos SET deleted_at = deleted_at - 1 WHERE id = ?`, newer.ID); err != nil {
		t.Fatal(err)
	}
	if d, _ := st.DeletedAt(dels[0].From, dels[0].To, dels[0].At); d == nil || d.ID != newer.ID {
		t.Fatalf("a second apart: %+v", d)
	}
}

// A deleted photo's file put back by hand over the file of another photo
// catalogued at its path since: the index finds the content changed at a
// path it knows, and the deleted photo it is comes back there with what it
// was given. Any other new content at that path is not it.
func TestDeletedPhotoComesBackOverAnotherAtItsPath(t *testing.T) {
	st, p, id := deletedFixture(t)
	// another picture catalogued at the path since
	other := &Result{Photo: Photo{Path: p.Path, Size: 20, MTime: 200, Fingerprint: "ffffffffffffffffffffffffffffffff", Version: SchemaVersion}}
	if err := st.Save([]*Result{other}); err != nil {
		t.Fatal(err)
	}
	if d, _ := st.DeletedPhoto(id); d.State() != "deleted" {
		t.Fatalf("state: %s", d.State())
	}
	// an edit of that picture is not the deleted photo
	edit := &Result{Photo: Photo{Path: p.Path, Size: 21, MTime: 201, Fingerprint: "eeeeeeeeeeeeeeeeeeeeeeeeeeeeeeee", Version: SchemaVersion}}
	if err := st.Save([]*Result{edit}); err != nil {
		t.Fatal(err)
	}
	if d, _ := st.DeletedPhoto(id); d.State() != "deleted" {
		t.Fatalf("after an edit of the other picture: %s", d.State())
	}
	if fb, _ := st.PhotoFeedback(edit.Photo.ID, "ann"); fb != nil {
		t.Fatal("the other picture got the deleted photo's rating")
	}
	// the deleted file copied back over it, as it was
	back := &Result{Photo: Photo{Path: p.Path, Size: 10, MTime: 100, Fingerprint: p.Fingerprint, Version: SchemaVersion, FaceCount: 2},
		Faces: []Face{faceAt(0, .1, .1, .3, .4), faceAt(1, .6, .1, .8, .4)}}
	if err := st.Save([]*Result{back}); err != nil {
		t.Fatal(err)
	}
	if back.Photo.ID != other.Photo.ID {
		t.Fatalf("a new record %d, want the path's own %d", back.Photo.ID, other.Photo.ID)
	}
	if d, _ := st.DeletedPhoto(id); d.State() != "restored" {
		t.Fatalf("the deleted photo, back at its path over another: %s", d.State())
	}
	if fb, _ := st.PhotoFeedback(back.Photo.ID, "ann"); fb == nil || fb.Rating.Float64 != 8 {
		t.Fatalf("rating: %+v", fb)
	}
	if s, _ := st.Starred(7, []int64{back.Photo.ID}); !s[back.Photo.ID] {
		t.Fatal("star not back")
	}
	if got := namedIn(t, st, back.Photo.ID); len(got) != 2 || got[0] != "Ada" || got[1] != "" {
		t.Fatalf("names: %v", got)
	}
	// once: catalogued again as it is, nothing is given twice
	if err := st.Save([]*Result{{Photo: Photo{Path: p.Path, Size: 10, MTime: 100, Fingerprint: p.Fingerprint, Version: SchemaVersion}}}); err != nil {
		t.Fatal(err)
	}
	var n int
	st.DB.QueryRow(`SELECT COUNT(*) FROM aesthetic_feedback WHERE photo_id = ? AND rater = 'ann'`, back.Photo.ID).Scan(&n)
	if n != 1 {
		t.Fatalf("ann's rating is there %d times", n)
	}
}

// faceAt is a face found at a box.
func faceAt(ordinal int, x1, y1, x2, y2 float64) Face {
	return Face{Ordinal: ordinal, X1: x1, Y1: y1, X2: x2, Y2: y2, Score: .9, Embedding: make([]byte, 1024)}
}

// namedIn lists who the photo's faces are named, by hand ("" for a face
// with no name).
func namedIn(t *testing.T, st *Store, photo int64) []string {
	t.Helper()
	fs, err := st.FacesForPhoto(photo)
	if err != nil {
		t.Fatal(err)
	}
	var out []string
	for _, f := range fs {
		name := ""
		if f.PersonID.Valid && f.PersonSource.String == "manual" {
			if p, _ := st.Person(f.PersonID.Int64); p != nil {
				name = p.Name
			}
		}
		out = append(out, name)
	}
	return out
}

// A deleted photo catalogued again with its named face not found (an index
// without faces, or a face the analysis missed) is restored, but the name
// is kept and still to come: a later index of the photo that finds the
// face names it.
func TestDeletedPhotoNamesWaitForTheirFaces(t *testing.T) {
	// the deleted photo back at its path, catalogued with faces
	back := func(t *testing.T, faces ...Face) (*Store, Photo, int64, *Result) {
		st, p, id := deletedFixture(t)
		r := &Result{Photo: Photo{Path: p.Path, Size: p.Size, MTime: p.MTime, Fingerprint: p.Fingerprint, Version: SchemaVersion}, Faces: faces}
		if err := st.Save([]*Result{r}); err != nil {
			t.Fatal(err)
		}
		return st, p, id, r
	}
	again := func(t *testing.T, st *Store, p Photo, faces ...Face) *Result {
		t.Helper()
		r := &Result{Photo: Photo{Path: p.Path, Size: p.Size, MTime: p.MTime, Fingerprint: p.Fingerprint, Version: SchemaVersion}, Faces: faces}
		if err := st.Save([]*Result{r}); err != nil {
			t.Fatal(err)
		}
		return r
	}
	waiting := func(t *testing.T, st *Store, id int64, want int) {
		t.Helper()
		d, err := st.DeletedPhoto(id)
		state := "restored"
		if want > 0 {
			state = "restored, names to come"
		}
		if err != nil || d == nil || len(d.NamesPending) != want || d.State() != state {
			t.Fatalf("want %d names to come: %+v %v", want, d, err)
		}
	}
	t.Run("catalogued without faces", func(t *testing.T) {
		st, p, id, r := back(t)
		waiting(t, st, id, 1)
		if fb, _ := st.PhotoFeedback(r.Photo.ID, "ann"); fb == nil {
			t.Fatal("the rating waits too")
		}
		again(t, st, p) // still none
		waiting(t, st, id, 1)
		r2 := again(t, st, p, faceAt(0, .11, .1, .31, .41), faceAt(1, .6, .1, .8, .4))
		if r2.Photo.ID != r.Photo.ID {
			t.Fatal("catalogued anew")
		}
		if got := namedIn(t, st, r.Photo.ID); len(got) != 2 || got[0] != "Ada" || got[1] != "" {
			t.Fatalf("named: %q", got)
		}
		waiting(t, st, id, 0)
	})
	t.Run("the face was not found again", func(t *testing.T) {
		st, p, id, r := back(t, faceAt(0, .6, .1, .8, .4))
		if got := namedIn(t, st, r.Photo.ID); len(got) != 1 || got[0] != "" {
			t.Fatalf("named: %q", got)
		}
		waiting(t, st, id, 1)
		again(t, st, p, faceAt(0, .6, .1, .8, .4), faceAt(1, .1, .1, .3, .4))
		if got := namedIn(t, st, r.Photo.ID); len(got) != 2 || got[0] != "" || got[1] != "Ada" {
			t.Fatalf("named: %q", got)
		}
		waiting(t, st, id, 0)
	})
	t.Run("kept while the photo is catalogued", func(t *testing.T) {
		st, _, id, r := back(t)
		st.SetDeletedGone(id, 1) // its file left the delete location long ago
		if n, err := st.ForgetDeletedGoneBefore(1 << 40); err != nil || n != 0 {
			t.Fatalf("forgotten with a name to come: %d %v", n, err)
		}
		// the photo goes: nothing waits for the name, and another photo
		// given its number must not get it
		if _, err := st.DB.Exec(`DELETE FROM photos WHERE id = ?`, r.Photo.ID); err != nil {
			t.Fatal(err)
		}
		waiting(t, st, id, 0)
		other := &Result{Photo: Photo{Path: "/pics/other.jpg", Size: 5, MTime: 5, Fingerprint: "ffffffffffffffffffffffffffffffff", Version: SchemaVersion},
			Faces: []Face{faceAt(0, .1, .1, .3, .4)}}
		for i := 0; i < 2; i++ { // catalogued, and indexed again
			if err := st.Save([]*Result{other}); err != nil {
				t.Fatal(err)
			}
		}
		if got := namedIn(t, st, other.Photo.ID); len(got) != 1 || got[0] != "" {
			t.Fatalf("another photo's face named: %q", got)
		}
		if n, _ := st.ForgetDeletedGoneBefore(1 << 40); n != 1 {
			t.Fatalf("forgot %d", n)
		}
	})
	t.Run("deleted again while it waits", func(t *testing.T) {
		st, p, id, r := back(t)
		st.SetFlag(0, r.Photo.ID, FlagDelete)
		if _, err := st.MovedToDelete(r.Photo.ID, p.Path, "/trash/pics/a.jpg", "root"); err != nil {
			t.Fatal(err)
		}
		ds, _, _ := st.DeletedPhotos(10, 0)
		if len(ds) != 2 || ds[0].ID == id || len(ds[0].Given.Faces) != 1 || ds[0].Given.Faces[0].Person != "Ada" {
			t.Fatalf("the name to come was not kept with the new record: %+v", ds)
		}
		waiting(t, st, id, 0)
	})
}

// A catalogue from before names could wait (no names_pending) opens, and
// its deleted photos restore as before.
func TestOpenUpgradesDeletedPhotos(t *testing.T) {
	path := filepath.Join(t.TempDir(), "old.db")
	db, err := sql.Open("sqlite3", path)
	if err != nil {
		t.Fatal(err)
	}
	_, err = db.Exec(`CREATE TABLE deleted_photos (
		id INTEGER PRIMARY KEY, fingerprint TEXT NOT NULL, size INTEGER NOT NULL, mtime INTEGER NOT NULL,
		path TEXT NOT NULL, deleted_path TEXT NOT NULL, given TEXT NOT NULL, deleted_at INTEGER NOT NULL,
		decided TEXT NOT NULL DEFAULT '', restore_requested_at INTEGER NOT NULL DEFAULT 0,
		restore_requested_by TEXT NOT NULL DEFAULT '', moved_back_at INTEGER NOT NULL DEFAULT 0,
		restored_at INTEGER NOT NULL DEFAULT 0, gone_at INTEGER NOT NULL DEFAULT 0, moved_from TEXT NOT NULL DEFAULT '');
		INSERT INTO deleted_photos (fingerprint, size, mtime, path, deleted_path, given, deleted_at)
		VALUES ('0123456789abcdef0123456789abcdef', 10, 100, '/pics/a.jpg', '/trash/a.jpg', '{"faces":[{"X1":0.1,"Y1":0.1,"X2":0.3,"Y2":0.4,"Person":"Ada"}]}', 5);`)
	db.Close()
	if err != nil {
		t.Fatal(err)
	}
	st, err := Open(path)
	if err != nil {
		t.Fatalf("a catalogue of before must open: %v", err)
	}
	defer st.Close()
	d, err := st.DeletedPhoto(1)
	if err != nil || d == nil || d.State() != "deleted" || len(d.Given.Faces) != 1 {
		t.Fatalf("%+v %v", d, err)
	}
	if _, err := st.EnsurePerson("Ada"); err != nil { // its name was kept without the person's number
		t.Fatal(err)
	}
	r := &Result{Photo: Photo{Path: "/pics/a.jpg", Size: 10, MTime: 100, Fingerprint: d.Fingerprint, Version: SchemaVersion}}
	if err := st.Save([]*Result{r}); err != nil {
		t.Fatal(err)
	}
	if d, _ := st.DeletedPhoto(1); d.State() != "restored, names to come" || len(d.NamesLost) != 0 {
		t.Fatalf("state %s: %+v", d.State(), d)
	}
}

// twoDeleted is a catalogue whose photos, at the paths given, all with one
// content and rated 1, 2, … by ann, were deleted in that order; it returns
// their deleted photos' ids.
func twoDeleted(t *testing.T, paths ...string) (*Store, []int64) {
	t.Helper()
	st, err := Open(filepath.Join(t.TempDir(), "two.db"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { st.Close() })
	var rs []*Result
	for i, path := range paths {
		rs = append(rs, &Result{Photo: Photo{Path: path, Size: 10, MTime: int64(100 + i), Fingerprint: sameContent, Version: SchemaVersion}})
	}
	if err := st.Save(rs); err != nil {
		t.Fatal(err)
	}
	var ids []int64
	for i, r := range rs {
		if _, err := st.AddFeedback(Feedback{PhotoID: r.Photo.ID, Rater: "ann", Rating: sql.NullFloat64{Float64: float64(i + 1), Valid: true}}); err != nil {
			t.Fatal(err)
		}
		st.SetFlag(0, r.Photo.ID, FlagDelete)
		if _, err := st.MovedToDelete(r.Photo.ID, r.Photo.Path, "/trash"+r.Photo.Path, "root"); err != nil {
			t.Fatal(err)
		}
		ds, _, _ := st.DeletedPhotos(1, 0)
		ids = append(ids, ds[0].ID)
	}
	return st, ids
}

const sameContent = "0123456789abcdef0123456789abcdef"

// Of two identical photos deleted, the one moved back takes its own record
// (its path, size and date), not the other's, which is only like it: that
// one's file is still deleted, and can still be asked back.
func TestDeletedReturningTakesItsOwnRecord(t *testing.T) {
	st, ids := twoDeleted(t, "/pics/a1.jpg", "/pics/a2.jpg")
	if err := st.RequestRestore(ids[0], "root"); err != nil {
		t.Fatal(err)
	}
	if err := st.MovedBack(ids[0], "root"); err != nil {
		t.Fatal(err)
	}
	r := &Result{Photo: Photo{Path: "/pics/a1.jpg", Size: 10, MTime: 100, Fingerprint: sameContent, Version: SchemaVersion}}
	if err := st.Save([]*Result{r}); err != nil {
		t.Fatal(err)
	}
	if d, _ := st.DeletedPhoto(ids[0]); d.State() != "restored" {
		t.Fatalf("its own record: %s", d.State())
	}
	if d, _ := st.DeletedPhoto(ids[1]); d.State() != "deleted" {
		t.Fatalf("the other's record, whose file is still deleted: %s", d.State())
	}
	if fb, _ := st.PhotoFeedback(r.Photo.ID, "ann"); fb == nil || fb.Rating.Float64 != 1 {
		t.Fatalf("it has the other's rating: %+v", fb)
	}
	if err := st.RequestRestore(ids[1], "root"); err != nil {
		t.Fatalf("the other can't be asked back: %v", err)
	}
}

// duplicateDeleted is a catalogue of two identical photos, files that are
// there, of which a, rated 8 by ann, was deleted: its rating passed to its
// twin b, as a prune passes it. It returns a and its deleted photo's id.
func duplicateDeleted(t *testing.T) (*Store, Photo, int64) {
	t.Helper()
	return duplicateDeletedAfter(t, nil)
}

// duplicateDeletedAfter is duplicateDeleted, with first done to a once ann
// has rated it, before it is deleted.
func duplicateDeletedAfter(t *testing.T, first func(st *Store, a Photo)) (*Store, Photo, int64) {
	t.Helper()
	dir := t.TempDir()
	st, err := Open(filepath.Join(dir, "dup.db"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { st.Close() })
	var rs []*Result
	for i, name := range []string{"a.jpg", "b.jpg"} {
		path := filepath.Join(dir, name)
		if err := os.WriteFile(path, []byte("same"), 0o644); err != nil {
			t.Fatal(err)
		}
		rs = append(rs, &Result{Photo: Photo{Path: path, Size: 4, MTime: int64(100 + i), Fingerprint: sameContent, Version: SchemaVersion}})
	}
	if err := st.Save(rs); err != nil {
		t.Fatal(err)
	}
	a := rs[0].Photo
	if _, err := st.AddFeedback(Feedback{PhotoID: a.ID, Rater: "ann", Rating: sql.NullFloat64{Float64: 8, Valid: true}}); err != nil {
		t.Fatal(err)
	}
	if first != nil {
		first(st, a)
	}
	st.SetFlag(0, a.ID, FlagDelete)
	if res, err := st.MovedToDelete(a.ID, a.Path, filepath.Join(dir, "trash", "a.jpg"), "root"); err != nil || res.RatingsMoved != 1 {
		t.Fatalf("%+v %v", res, err)
	}
	ds, _, _ := st.DeletedPhotos(1, 0)
	return st, a, ds[0].ID
}

// ratingsBy counts the judgements a rater has in the catalogue.
func ratingsBy(t *testing.T, st *Store, rater string) int {
	t.Helper()
	var n int
	if err := st.DB.QueryRow(`SELECT COUNT(*) FROM aesthetic_feedback WHERE rater = ?`, rater).Scan(&n); err != nil {
		t.Fatal(err)
	}
	return n
}

// A deleted photo is known elsewhere by its content only while nothing else
// says where it is: not while a restore of it is asked for or its file was
// moved back (it is expected at its own path), and not while an identical
// photo is catalogued (another copy tells nothing). And what its twin was
// passed when it was deleted is not given a second time.
func TestDeletedReturningNotByAnyIdenticalCopy(t *testing.T) {
	another := func(t *testing.T, st *Store) *Result {
		t.Helper()
		r := &Result{Photo: Photo{Path: "/elsewhere/c.jpg", Size: 4, MTime: 555, Fingerprint: sameContent, Version: SchemaVersion}}
		if err := st.Save([]*Result{r}); err != nil {
			t.Fatal(err)
		}
		return r
	}
	state := func(t *testing.T, st *Store, id int64, want string) {
		t.Helper()
		if d, err := st.DeletedPhoto(id); err != nil || d == nil || d.State() != want {
			t.Fatalf("want %s: %+v %v", want, d, err)
		}
	}
	t.Run("a third copy while a restore is asked for", func(t *testing.T) {
		st, _, id := duplicateDeleted(t)
		if err := st.RequestRestore(id, "root"); err != nil {
			t.Fatal(err)
		}
		another(t, st)
		state(t, st, id, "restore asked") // its file is still to be moved back
		if n := ratingsBy(t, st, "ann"); n != 1 {
			t.Fatalf("ann has %d ratings", n)
		}
	})
	t.Run("a third copy while its twin is catalogued", func(t *testing.T) {
		st, _, id := duplicateDeleted(t)
		another(t, st)
		state(t, st, id, "deleted")
		if n := ratingsBy(t, st, "ann"); n != 1 {
			t.Fatalf("ann has %d ratings", n)
		}
	})
	t.Run("the duplicate restored", func(t *testing.T) {
		st, a, id := duplicateDeleted(t)
		st.RequestRestore(id, "root")
		if err := st.MovedBack(id, "root"); err != nil {
			t.Fatal(err)
		}
		r := &Result{Photo: Photo{Path: a.Path, Size: a.Size, MTime: a.MTime, Fingerprint: sameContent, Version: SchemaVersion}}
		if err := st.Save([]*Result{r}); err != nil {
			t.Fatal(err)
		}
		state(t, st, id, "restored")
		if n := ratingsBy(t, st, "ann"); n != 1 { // its twin has it
			t.Fatalf("ann has %d ratings", n)
		}
	})
	t.Run("a copy elsewhere while a restore is asked for", func(t *testing.T) {
		st, _, id := deletedFixture(t) // no twin
		st.RequestRestore(id, "root")
		r := &Result{Photo: Photo{Path: "/elsewhere/c.jpg", Size: 10, MTime: 555, Fingerprint: sameContent, Version: SchemaVersion}}
		if err := st.Save([]*Result{r}); err != nil {
			t.Fatal(err)
		}
		state(t, st, id, "restore asked")
		if n := ratingsBy(t, st, "ann"); n != 0 {
			t.Fatalf("ann has %d ratings", n)
		}
	})
	t.Run("moved back with another date", func(t *testing.T) {
		st, p, id := deletedFixture(t)
		st.RequestRestore(id, "root")
		st.MovedBack(id, "root")
		r := &Result{Photo: Photo{Path: p.Path, Size: p.Size, MTime: p.MTime + 1, Fingerprint: p.Fingerprint, Version: SchemaVersion}}
		if err := st.Save([]*Result{r}); err != nil {
			t.Fatal(err)
		}
		state(t, st, id, "restored, names to come")
		if n := ratingsBy(t, st, "ann"); n != 1 {
			t.Fatalf("ann has %d ratings", n)
		}
	})
}

// A name comes back to its person, whoever they are called now, and not to
// a person made anew: one renamed since is not doubled, one removed since
// does not come back (the face stays unnamed, and the record says so).
func TestDeletedPhotoNamesGoToTheirPerson(t *testing.T) {
	// the deleted photo back at its path, its faces found again
	restore := func(t *testing.T, st *Store, p Photo) *Result {
		t.Helper()
		r := &Result{Photo: Photo{Path: p.Path, Size: p.Size, MTime: p.MTime, Fingerprint: p.Fingerprint, Version: SchemaVersion},
			Faces: []Face{faceAt(0, .1, .1, .3, .4), faceAt(1, .6, .1, .8, .4)}}
		if err := st.Save([]*Result{r}); err != nil {
			t.Fatal(err)
		}
		return r
	}
	people := func(t *testing.T, st *Store) []string {
		t.Helper()
		ps, err := st.People()
		if err != nil {
			t.Fatal(err)
		}
		var out []string
		for _, p := range ps {
			out = append(out, p.Name)
		}
		return out
	}
	// left unnamed: no face named, nobody made, and the record and the
	// result say whose name it was
	unnamed := func(t *testing.T, st *Store, id int64, r *Result, others ...string) {
		t.Helper()
		if got := namedIn(t, st, r.Photo.ID); len(got) != 2 || got[0] != "" || got[1] != "" {
			t.Fatalf("named: %q", got)
		}
		if got := people(t, st); len(got) != len(others) || (len(got) == 1 && got[0] != others[0]) {
			t.Fatalf("people: %q", got)
		}
		d, _ := st.DeletedPhoto(id)
		if d.State() != "restored" || len(d.NamesLost) != 1 || d.NamesLost[0] != "Ada" || len(r.NamesLost) != 1 || r.NamesLost[0] != "Ada" {
			t.Fatalf("not said: %+v; %q", d, r.NamesLost)
		}
	}
	t.Run("renamed since", func(t *testing.T) {
		st, p, id := deletedFixture(t)
		ada, _ := st.PersonByName("Ada")
		if err := st.RenamePerson(ada.ID, "Ada Lovelace"); err != nil {
			t.Fatal(err)
		}
		r := restore(t, st, p)
		if got := namedIn(t, st, r.Photo.ID); got[0] != "Ada Lovelace" || got[1] != "" {
			t.Fatalf("named: %q", got)
		}
		if got := people(t, st); len(got) != 1 {
			t.Fatalf("people: %q", got)
		}
		if d, _ := st.DeletedPhoto(id); d.State() != "restored" || len(d.NamesLost) != 0 || len(r.NamesLost) != 0 {
			t.Fatalf("%+v", d)
		}
	})
	t.Run("removed since", func(t *testing.T) {
		st, p, id := deletedFixture(t)
		ada, _ := st.PersonByName("Ada")
		if err := st.DeletePerson(ada.ID); err != nil {
			t.Fatal(err)
		}
		unnamed(t, st, id, restore(t, st, p))
	})
	// removed, and another person made at once: that one gets the id the
	// removed one had (the highest is given out again), within the same
	// second. It is another person, and takes no name of the one removed
	t.Run("removed, and another made in the same second with its id", func(t *testing.T) {
		st, p, id := deletedFixture(t)
		ada, _ := st.PersonByName("Ada")
		var since int64
		st.DB.QueryRow(`SELECT created_at FROM people WHERE id = ?`, ada.ID).Scan(&since)
		if err := st.DeletePerson(ada.ID); err != nil {
			t.Fatal(err)
		}
		bea, err := st.EnsurePerson("Bea")
		if err != nil {
			t.Fatal(err)
		}
		// (the same second, whenever the test runs)
		if _, err := st.DB.Exec(`UPDATE people SET created_at = ? WHERE id = ?`, since, bea); err != nil {
			t.Fatal(err)
		}
		if bea != ada.ID {
			t.Skipf("the new person got id %d, not the removed one's %d", bea, ada.ID)
		}
		unnamed(t, st, id, restore(t, st, p), "Bea")
	})
	// a record kept before people had a token of their own goes by the id
	// and when the person was made, as it did
	t.Run("kept before people had tokens", func(t *testing.T) {
		st, p, id := deletedFixture(t)
		var given string
		st.DB.QueryRow(`SELECT given FROM deleted_photos WHERE id = ?`, id).Scan(&given)
		var g Given
		if err := json.Unmarshal([]byte(given), &g); err != nil || len(g.Faces) != 1 || g.Faces[0].PersonToken == "" {
			t.Fatalf("kept without the person's token: %s %v", given, err)
		}
		g.Faces[0].PersonToken = ""
		b, _ := json.Marshal(g)
		st.DB.Exec(`UPDATE deleted_photos SET given = ? WHERE id = ?`, string(b), id)
		r := restore(t, st, p)
		if got := namedIn(t, st, r.Photo.ID); got[0] != "Ada" {
			t.Fatalf("named: %q", got)
		}
	})
	t.Run("removed since, and their number given to another", func(t *testing.T) {
		st, p, id := deletedFixture(t)
		ada, _ := st.PersonByName("Ada")
		st.DeletePerson(ada.ID)
		bob, err := st.EnsurePerson("Bob")
		if err != nil {
			t.Fatal(err)
		}
		if bob != ada.ID {
			t.Skipf("the number was not given again (%d, %d)", ada.ID, bob)
		}
		st.DB.Exec(`UPDATE people SET created_at = created_at + 60 WHERE id = ?`, bob) // not in the same second
		unnamed(t, st, id, restore(t, st, p), "Bob")
	})
	t.Run("removed while the name waited for its face", func(t *testing.T) {
		st, p, id := deletedFixture(t)
		none := &Result{Photo: Photo{Path: p.Path, Size: p.Size, MTime: p.MTime, Fingerprint: p.Fingerprint, Version: SchemaVersion}}
		if err := st.Save([]*Result{none}); err != nil {
			t.Fatal(err)
		}
		ada, _ := st.PersonByName("Ada")
		st.DeletePerson(ada.ID)
		unnamed(t, st, id, restore(t, st, p))
	})
	// kept before the person's number was (by name alone): the person of
	// that name, if there is one; nobody is made
	const byName = `{"faces":[{"X1":0.1,"Y1":0.1,"X2":0.3,"Y2":0.4,"Person":"Ada"}]}`
	t.Run("kept by name, the person there", func(t *testing.T) {
		st, p, id := deletedFixture(t)
		st.DB.Exec(`UPDATE deleted_photos SET given = ? WHERE id = ?`, byName, id)
		r := restore(t, st, p)
		if got := namedIn(t, st, r.Photo.ID); got[0] != "Ada" || got[1] != "" {
			t.Fatalf("named: %q", got)
		}
	})
	t.Run("kept by name, the person renamed", func(t *testing.T) {
		st, p, id := deletedFixture(t)
		st.DB.Exec(`UPDATE deleted_photos SET given = ? WHERE id = ?`, byName, id)
		ada, _ := st.PersonByName("Ada")
		st.RenamePerson(ada.ID, "Ada Lovelace")
		unnamed(t, st, id, restore(t, st, p), "Ada Lovelace")
	})
}

// People made before each had a token of their own get one when the
// catalogue is opened, each their own; one made since has it at once.
func TestOpenGivesPeopleTheirTokens(t *testing.T) {
	path := filepath.Join(t.TempDir(), "p.db")
	st, err := Open(path)
	if err != nil {
		t.Fatal(err)
	}
	for _, n := range []string{"Ada", "Bea", "Cy"} {
		if _, err := st.EnsurePerson(n); err != nil {
			t.Fatal(err)
		}
	}
	tokens := func() map[string]bool {
		t.Helper()
		rows, err := st.DB.Query(`SELECT token FROM people`)
		if err != nil {
			t.Fatal(err)
		}
		defer rows.Close()
		out := map[string]bool{}
		for rows.Next() {
			var tok string
			rows.Scan(&tok)
			out[tok] = true
		}
		return out
	}
	if got := tokens(); len(got) != 3 || got[""] {
		t.Fatalf("people just made: %v", got)
	}
	if _, err := st.DB.Exec(`UPDATE people SET token = ''`); err != nil { // as before
		t.Fatal(err)
	}
	st.Close()
	if st, err = Open(path); err != nil {
		t.Fatal(err)
	}
	defer st.Close()
	if got := tokens(); len(got) != 3 || got[""] {
		t.Fatalf("after opening the earlier catalogue: %v", got)
	}
}

// The flags people gave a deleted photo are kept, each with its day, and
// come back with it, except those for deletion: restoring the photo takes
// that decision back.
func TestDeletedPhotoFlagsComeBack(t *testing.T) {
	st, p, id := deletedFixture(t) // user 0 flagged it for deletion, which was done
	d, _ := st.DeletedPhoto(id)
	if len(d.Given.Flags) != 1 || d.Given.Flags[0].User != 0 || d.Given.Flags[0].Flag != FlagDelete {
		t.Fatalf("kept: %+v", d.Given.Flags)
	}
	// a second photo, flagged by several people
	r := &Result{Photo: Photo{Path: "/pics/b.jpg", Size: 11, MTime: 101, Fingerprint: "abcdefabcdefabcdefabcdefabcdef01", Version: SchemaVersion}}
	if err := st.Save([]*Result{r}); err != nil {
		t.Fatal(err)
	}
	for user, flag := range map[int64]int{0: FlagDelete, 5: FlagKeep, 6: FlagSlow, 7: FlagDelete} {
		if err := st.SetFlag(user, r.Photo.ID, flag); err != nil {
			t.Fatal(err)
		}
	}
	st.DB.Exec(`UPDATE flags SET at = 1000 + user_id WHERE photo_id = ?`, r.Photo.ID)
	if _, err := st.MovedToDelete(r.Photo.ID, r.Photo.Path, "/trash/pics/b.jpg", "root"); err != nil {
		t.Fatal(err)
	}
	back := &Result{Photo: Photo{Path: "/pics/b.jpg", Size: 11, MTime: 101, Fingerprint: r.Photo.Fingerprint, Version: SchemaVersion}}
	if err := st.Save([]*Result{back}); err != nil {
		t.Fatal(err)
	}
	rows, err := st.DB.Query(`SELECT user_id, flag, at FROM flags WHERE photo_id = ? ORDER BY user_id`, back.Photo.ID)
	if err != nil {
		t.Fatal(err)
	}
	defer rows.Close()
	var got [][3]int64
	for rows.Next() {
		var u, fl, at int64
		rows.Scan(&u, &fl, &at)
		got = append(got, [3]int64{u, fl, at})
	}
	if len(got) != 2 || got[0] != [3]int64{5, FlagKeep, 1005} || got[1] != [3]int64{6, FlagSlow, 1006} {
		t.Fatalf("flags back: %v, want those of 5 (keep) and 6 (slow storage), as they were", got)
	}
	// a flag given since it came back is not replaced by one kept
	_ = p
}

// The deleted photo's file back at its path and a copy of it elsewhere,
// catalogued in one batch: the file at its path is the photo, whichever the
// index finished first. The copy is one more identical photo.
func TestDeletedReturningAtItsPathBeforeACopyInTheSameBatch(t *testing.T) {
	for _, copyFirst := range []bool{true, false} {
		st, p, id := deletedFixture(t)
		cp := &Result{Photo: Photo{Path: "/other/a copy.jpg", Size: 10, MTime: 555, Fingerprint: p.Fingerprint, Version: SchemaVersion}}
		at := &Result{Photo: Photo{Path: p.Path, Size: 10, MTime: 777, Fingerprint: p.Fingerprint, Version: SchemaVersion}}
		batch := []*Result{at, cp}
		if copyFirst {
			batch = []*Result{cp, at}
		}
		if err := st.Save(batch); err != nil {
			t.Fatal(err)
		}
		if copyFirst && (batch[0] != cp || batch[1] != at) {
			t.Fatal("the batch handed in was reordered")
		}
		if fb, _ := st.PhotoFeedback(at.Photo.ID, "ann"); fb == nil {
			t.Fatalf("copy first %v: the rating did not come back to the file at its path", copyFirst)
		}
		if fb, _ := st.PhotoFeedback(cp.Photo.ID, "ann"); fb != nil {
			t.Fatalf("copy first %v: the copy took the deleted photo's rating", copyFirst)
		}
		var onto int64
		if err := st.DB.QueryRow(`SELECT COUNT(*) FROM stars WHERE photo_id = ?`, at.Photo.ID).Scan(&onto); err != nil || onto != 1 {
			t.Fatalf("copy first %v: %d stars on the file at its path (%v)", copyFirst, onto, err)
		}
		if d, _ := st.DeletedPhoto(id); d.RestoredAt == 0 {
			t.Fatal("not marked restored")
		}
	}
}

// setPlaces lists the photo's places in sets, by set: the set, who put the
// photo there, and when.
func setPlaces(t *testing.T, st *Store, photo int64) [][3]int64 {
	t.Helper()
	rows, err := st.DB.Query(`SELECT set_id, added_by, added_at FROM set_photos WHERE photo_id = ? ORDER BY set_id`, photo)
	if err != nil {
		t.Fatal(err)
	}
	defer rows.Close()
	var out [][3]int64
	for rows.Next() {
		var p [3]int64
		if err := rows.Scan(&p[0], &p[1], &p[2]); err != nil {
			t.Fatal(err)
		}
		out = append(out, p)
	}
	if err := rows.Err(); err != nil {
		t.Fatal(err)
	}
	return out
}

// deletedInSets is a catalogue with one photo that people gave nothing but
// a place in each of the sets named: put there by account 7 at 1000 (the
// first), by account 8 at 1001 (the second), and so on; each set was last
// changed at 50. The photo was then decided for deletion and recorded as
// moved to the delete location. It returns the photo, its deleted photo's
// id and the sets' ids.
func deletedInSets(t *testing.T, names ...string) (*Store, Photo, int64, []int64) {
	t.Helper()
	st, err := Open(filepath.Join(t.TempDir(), "s.db"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { st.Close() })
	r := &Result{Photo: Photo{Path: "/pics/a.jpg", Size: 10, MTime: 100, Fingerprint: "0123456789abcdef0123456789abcdef", Version: SchemaVersion}}
	if err := st.Save([]*Result{r}); err != nil {
		t.Fatal(err)
	}
	p := r.Photo
	var sets []int64
	for i, name := range names {
		set, err := st.CreateSet(0, name)
		if err != nil {
			t.Fatal(err)
		}
		if n, err := st.AddToSet(set, int64(7+i), []int64{p.ID}); err != nil || n != 1 {
			t.Fatalf("%d %v", n, err)
		}
		if _, err := st.DB.Exec(`UPDATE set_photos SET added_at = ? WHERE set_id = ?`, 1000+i, set); err != nil {
			t.Fatal(err)
		}
		sets = append(sets, set)
	}
	if _, err := st.DB.Exec(`UPDATE sets SET updated_at = 50`); err != nil {
		t.Fatal(err)
	}
	if err := st.SetFlag(0, p.ID, FlagDelete); err != nil {
		t.Fatal(err)
	}
	if _, err := st.MovedToDelete(p.ID, p.Path, "/trash/pics/a.jpg", "root"); err != nil {
		t.Fatal(err)
	}
	ds, _, err := st.DeletedPhotos(10, 0)
	if err != nil || len(ds) != 1 {
		t.Fatalf("%v %v", ds, err)
	}
	return st, p, ds[0].ID, sets
}

// A deleted photo's places in sets are kept, each with who put it there
// and when, and come back with it as they were. A photo given nothing else
// was still given something. Coming back is no change someone made to the
// set: when it was last changed stays.
func TestDeletedPhotoSetsComeBack(t *testing.T) {
	st, p, id, sets := deletedInSets(t, "Book picks", "Trip")
	want := [][3]int64{{sets[0], 7, 1000}, {sets[1], 8, 1001}}
	var given string
	if err := st.DB.QueryRow(`SELECT given FROM deleted_photos WHERE id = ?`, id).Scan(&given); err != nil {
		t.Fatal(err)
	}
	var kept struct {
		Sets []struct{ Set, By, At int64 } `json:"sets"`
	}
	if err := json.Unmarshal([]byte(given), &kept); err != nil {
		t.Fatal(err)
	}
	var got [][3]int64
	for _, s := range kept.Sets {
		got = append(got, [3]int64{s.Set, s.By, s.At})
	}
	if !reflect.DeepEqual(got, want) {
		t.Errorf("kept of its sets: %v (%s), want %v", got, given, want)
	}
	d, err := st.DeletedPhoto(id)
	if err != nil {
		t.Fatal(err)
	}
	if d.Given.Empty() {
		t.Error("a photo in two sets is taken to have been given nothing")
	}
	if in, _ := st.InSet(sets[0], []int64{p.ID}); len(in) != 0 {
		t.Fatalf("deleted, it is still in a set: %v", in)
	}
	// catalogued again at its path, as moved back
	back := &Result{Photo: Photo{Path: p.Path, Size: 10, MTime: 100, Fingerprint: p.Fingerprint, Version: SchemaVersion}}
	if err := st.Save([]*Result{back}); err != nil {
		t.Fatal(err)
	}
	if got := setPlaces(t, st, back.Photo.ID); !reflect.DeepEqual(got, want) {
		t.Fatalf("its places in sets, back: %v, want %v (set, who put it there, when)", got, want)
	}
	if d, _ := st.DeletedPhoto(id); d.State() != "restored" {
		t.Fatalf("state: %s", d.State())
	}
	for _, set := range sets {
		if s, _ := st.Set(set); s == nil || s.Count != 1 || s.UpdatedAt != 50 {
			t.Fatalf("the set after its photo came back: %+v, want one photo and last changed at 50", s)
		}
	}
}

// A set deleted while its photo was is not made again, and is no error:
// the photo comes back into the sets still there. A set made since, of the
// same name, is another set, and does not get the photo.
func TestDeletedPhotoNotBackInADeletedSet(t *testing.T) {
	st, p, id, sets := deletedInSets(t, "Book picks", "Trip")
	if err := st.DeleteSet(sets[1]); err != nil {
		t.Fatal(err)
	}
	since, err := st.CreateSet(0, "Trip")
	if err != nil || since == sets[1] {
		t.Fatalf("%d %v", since, err)
	}
	back := &Result{Photo: Photo{Path: p.Path, Size: 10, MTime: 100, Fingerprint: p.Fingerprint, Version: SchemaVersion}}
	if err := st.Save([]*Result{back}); err != nil {
		t.Fatalf("back, a set of its having been deleted: %v", err)
	}
	if got, want := setPlaces(t, st, back.Photo.ID), [][3]int64{{sets[0], 7, 1000}}; !reflect.DeepEqual(got, want) {
		t.Fatalf("its places in sets, back: %v, want %v", got, want)
	}
	if d, _ := st.DeletedPhoto(id); d.State() != "restored" {
		t.Fatalf("state: %s", d.State())
	}
}

// A deleted photo's file put back over another photo catalogued at its
// path since, which someone has put in one of its sets: the place there
// stands as it is, and the photo's other places come back.
func TestDeletedPhotoSetsComeBackBesideAPlaceItHas(t *testing.T) {
	st, p, _, sets := deletedInSets(t, "Book picks", "Trip")
	other := &Result{Photo: Photo{Path: p.Path, Size: 20, MTime: 200, Fingerprint: "ffffffffffffffffffffffffffffffff", Version: SchemaVersion}}
	if err := st.Save([]*Result{other}); err != nil {
		t.Fatal(err)
	}
	if _, err := st.AddToSet(sets[0], 9, []int64{other.Photo.ID}); err != nil {
		t.Fatal(err)
	}
	if _, err := st.DB.Exec(`UPDATE set_photos SET added_at = 2000 WHERE photo_id = ?`, other.Photo.ID); err != nil {
		t.Fatal(err)
	}
	back := &Result{Photo: Photo{Path: p.Path, Size: 10, MTime: 100, Fingerprint: p.Fingerprint, Version: SchemaVersion}}
	if err := st.Save([]*Result{back}); err != nil {
		t.Fatal(err)
	}
	if back.Photo.ID != other.Photo.ID {
		t.Fatalf("a new record %d, want the path's own %d", back.Photo.ID, other.Photo.ID)
	}
	if got, want := setPlaces(t, st, back.Photo.ID), [][3]int64{{sets[0], 9, 2000}, {sets[1], 8, 1001}}; !reflect.DeepEqual(got, want) {
		t.Fatalf("its places in sets, back: %v, want %v", got, want)
	}
}

// decision is an admin's decision as the catalogue records it: who made it
// and when (nobody and 0: none was made).
type decision struct {
	by string
	at int64
}

// leftOut says, for each rater's judgement of the photo, the decision to
// leave it out of training (none: it counts).
func leftOut(t *testing.T, st *Store, photo int64) map[string]decision {
	t.Helper()
	rows, err := st.DB.Query(`SELECT rater, excluded_at, excluded_by FROM aesthetic_feedback WHERE photo_id = ?`, photo)
	if err != nil {
		t.Fatal(err)
	}
	defer rows.Close()
	out := map[string]decision{}
	for rows.Next() {
		var rater string
		var l decision
		if err := rows.Scan(&rater, &l.at, &l.by); err != nil {
			t.Fatal(err)
		}
		out[rater] = l
	}
	return out
}

// A judgement an admin left out of training stays left out when its photo
// is deleted and catalogued again, with when it was left out and by whom;
// a judgement that counted still counts.
func TestDeletedPhotoJudgementLeftOutStaysOut(t *testing.T) {
	// a photo ann rated and bea rated, bea's judgement left out by root at
	// 12345, deleted; it returns the photo as it is catalogued again
	judged := func(t *testing.T) (*Store, *Result, int64) {
		t.Helper()
		st, err := Open(filepath.Join(t.TempDir(), "out.db"))
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { st.Close() })
		r := &Result{Photo: Photo{Path: "/pics/j.jpg", Size: 10, MTime: 100, Fingerprint: sameContent, Version: SchemaVersion, CLIP: make([]byte, 1024)}}
		if err := st.Save([]*Result{r}); err != nil {
			t.Fatal(err)
		}
		var out int64
		for rater, rating := range map[string]float64{"ann": 8, "bea": 2} {
			id, err := st.AddFeedback(Feedback{PhotoID: r.Photo.ID, Rater: rater, Rating: sql.NullFloat64{Float64: rating, Valid: true}})
			if err != nil {
				t.Fatal(err)
			}
			if rater == "bea" {
				out = id
			}
		}
		if n, err := st.ExcludeFeedback([]int64{out}, "root"); err != nil || n != 1 {
			t.Fatalf("left out %d: %v", n, err)
		}
		if _, err := st.DB.Exec(`UPDATE aesthetic_feedback SET excluded_at = 12345 WHERE id = ?`, out); err != nil {
			t.Fatal(err)
		}
		st.SetFlag(0, r.Photo.ID, FlagDelete)
		if _, err := st.MovedToDelete(r.Photo.ID, r.Photo.Path, "/trash/pics/j.jpg", "root"); err != nil {
			t.Fatal(err)
		}
		ds, _, err := st.DeletedPhotos(10, 0)
		if err != nil || len(ds) != 1 {
			t.Fatalf("%v %v", ds, err)
		}
		p := r.Photo
		p.ID = 0
		return st, &Result{Photo: p}, ds[0].ID
	}
	t.Run("deleted and catalogued again", func(t *testing.T) {
		st, again, _ := judged(t)
		if err := st.Save([]*Result{again}); err != nil {
			t.Fatal(err)
		}
		got := leftOut(t, st, again.Photo.ID)
		if len(got) != 2 || got["ann"] != (decision{}) {
			t.Fatalf("judgements back: %+v, want ann's counted", got)
		}
		if got["bea"] != (decision{"root", 12345}) {
			t.Fatalf("the judgement left out came back as %+v, want left out by root at 12345", got["bea"])
		}
		// as training and the list of those left out see them
		if fb, _, err := st.LatestFeedback(""); err != nil || len(fb) != 1 || fb[0].Rater != "ann" {
			t.Fatalf("in training: %+v %v", fb, err)
		}
		if ex, err := st.ExcludedFeedback(10); err != nil || len(ex) != 1 || ex[0].Rater != "bea" || ex[0].ExcludedBy != "root" || ex[0].ExcludedAt != 12345 {
			t.Fatalf("left out: %+v %v", ex, err)
		}
	})
	// a record kept before it said which judgements were left out: they
	// come back as they did, counted
	t.Run("kept before judgements left out were", func(t *testing.T) {
		st, again, id := judged(t)
		const before = `{"feedback":[{"Rater":"ann","Rating":8,"Shown":0,"CreatedAt":50},{"Rater":"bea","Rating":2,"Shown":0,"CreatedAt":60}]}`
		if _, err := st.DB.Exec(`UPDATE deleted_photos SET given = ? WHERE id = ?`, before, id); err != nil {
			t.Fatal(err)
		}
		if err := st.Save([]*Result{again}); err != nil {
			t.Fatal(err)
		}
		if got := leftOut(t, st, again.Photo.ID); len(got) != 2 || got["ann"] != (decision{}) || got["bea"] != (decision{}) {
			t.Fatalf("judgements back: %+v", got)
		}
		if d, err := st.DeletedPhoto(id); err != nil || d.State() != "restored" {
			t.Fatalf("%+v %v", d, err)
		}
	})
	// passed to an identical photo when its own was deleted: the judgement
	// goes as it is, left out, and the restore gives it no second time
	t.Run("passed to an identical photo", func(t *testing.T) {
		st, a, id := duplicateDeletedAfter(t, func(st *Store, a Photo) {
			fb, err := st.PhotoFeedback(a.ID, "ann")
			if err != nil || fb == nil {
				t.Fatal(fb, err)
			}
			if n, err := st.ExcludeFeedback([]int64{fb.ID}, "root"); err != nil || n != 1 {
				t.Fatalf("left out %d: %v", n, err)
			}
			st.DB.Exec(`UPDATE aesthetic_feedback SET excluded_at = 12345 WHERE id = ?`, fb.ID)
		})
		var twin int64
		if err := st.DB.QueryRow(`SELECT id FROM photos WHERE fingerprint = ?`, sameContent).Scan(&twin); err != nil {
			t.Fatal(err)
		}
		if got := leftOut(t, st, twin); len(got) != 1 || got["ann"] != (decision{"root", 12345}) {
			t.Fatalf("passed to its twin as %+v, want left out by root at 12345", got)
		}
		st.RequestRestore(id, "root")
		if err := st.MovedBack(id, "root"); err != nil {
			t.Fatal(err)
		}
		r := &Result{Photo: Photo{Path: a.Path, Size: a.Size, MTime: a.MTime, Fingerprint: sameContent, Version: SchemaVersion}}
		if err := st.Save([]*Result{r}); err != nil {
			t.Fatal(err)
		}
		if n := ratingsBy(t, st, "ann"); n != 1 {
			t.Fatalf("ann has %d ratings", n)
		}
		if got := leftOut(t, st, twin); got["ann"] != (decision{"root", 12345}) {
			t.Fatalf("its twin's, after the restore: %+v", got)
		}
	})
}

// keptDeleted is a catalogue with one photo of two faces named by hand,
// Ada's looked at by an admin and kept as Ada (by root, at 12345), Bea's
// not looked at, deleted. It returns the photo, its deleted photo's id and
// Ada.
func keptDeleted(t *testing.T) (*Store, Photo, int64, int64) {
	t.Helper()
	st, err := Open(filepath.Join(t.TempDir(), "kept.db"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { st.Close() })
	r := &Result{Photo: Photo{Path: "/pics/k.jpg", Size: 10, MTime: 100, Fingerprint: sameContent, Version: SchemaVersion, FaceCount: 2},
		Faces: []Face{faceAt(0, .1, .1, .3, .4), faceAt(1, .6, .1, .8, .4)}}
	if err := st.Save([]*Result{r}); err != nil {
		t.Fatal(err)
	}
	ada, err := st.LabelFaces("Ada", []int64{r.Faces[0].ID})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := st.LabelFaces("Bea", []int64{r.Faces[1].ID}); err != nil {
		t.Fatal(err)
	}
	if err := st.KeepLabel(r.Faces[0].ID, ada, "root"); err != nil {
		t.Fatal(err)
	}
	if _, err := st.DB.Exec(`UPDATE label_reviews SET at = 12345`); err != nil {
		t.Fatal(err)
	}
	st.SetFlag(0, r.Photo.ID, FlagDelete)
	if _, err := st.MovedToDelete(r.Photo.ID, r.Photo.Path, "/trash/pics/k.jpg", "root"); err != nil {
		t.Fatal(err)
	}
	ds, _, err := st.DeletedPhotos(10, 0)
	if err != nil || len(ds) != 1 {
		t.Fatalf("%v %v", ds, err)
	}
	if kept, _ := st.KeptLabels(); len(kept) != 0 {
		t.Fatalf("kept, of a photo deleted: %v", kept)
	}
	return st, r.Photo, ds[0].ID, ada
}

// keptFaces lists the faces kept as they are named (label_reviews), as
// "face as person by who at when".
func keptFaces(t *testing.T, st *Store) []string {
	t.Helper()
	rows, err := st.DB.Query(`SELECT 'face ' || face_id || ' as ' || person_id || ' by ' || by || ' at ' || at FROM label_reviews ORDER BY face_id`)
	if err != nil {
		t.Fatal(err)
	}
	defer rows.Close()
	var out []string
	for rows.Next() {
		var s string
		if err := rows.Scan(&s); err != nil {
			t.Fatal(err)
		}
		out = append(out, s)
	}
	return out
}

// A named face an admin looked at and kept stays kept when its photo is
// deleted and comes back: the face found again, at once or by a later
// index, is kept as the person it is named, by whom it was and when, and
// so is not listed as suspect again. A face nobody looked at is not kept,
// nor is one whose name does not come back.
func TestDeletedPhotoKeptFacesStayKept(t *testing.T) {
	// the photo catalogued (again) at its path, with those faces
	save := func(t *testing.T, st *Store, p Photo, faces ...Face) *Result {
		t.Helper()
		r := &Result{Photo: Photo{Path: p.Path, Size: p.Size, MTime: p.MTime, Fingerprint: p.Fingerprint, Version: SchemaVersion}, Faces: faces}
		if err := st.Save([]*Result{r}); err != nil {
			t.Fatal(err)
		}
		return r
	}
	both := func() []Face { return []Face{faceAt(0, .11, .1, .31, .41), faceAt(1, .6, .1, .8, .4)} }
	// only Ada's face is kept, as Ada, as it was
	onlyAdas := func(t *testing.T, st *Store, r *Result, ada int64) {
		t.Helper()
		if got := namedIn(t, st, r.Photo.ID); len(got) != 2 || got[0] != "Ada" || got[1] != "Bea" {
			t.Fatalf("named: %q", got)
		}
		want := fmt.Sprintf("face %d as %d by root at 12345", r.Faces[0].ID, ada)
		if got := keptFaces(t, st); len(got) != 1 || got[0] != want {
			t.Fatalf("kept: %q, want only %q", got, want)
		}
		// what the list of suspect names leaves out
		if kept, err := st.KeptLabels(); err != nil || len(kept) != 1 || kept[r.Faces[0].ID] != ada {
			t.Fatalf("kept: %v %v", kept, err)
		}
	}
	t.Run("its faces found at once", func(t *testing.T) {
		st, p, id, ada := keptDeleted(t)
		r := save(t, st, p, both()...)
		onlyAdas(t, st, r, ada)
		if d, _ := st.DeletedPhoto(id); d.State() != "restored" {
			t.Fatalf("state: %s", d.State())
		}
		// and through an index of it after that, as any kept face
		onlyAdas(t, st, save(t, st, p, both()...), ada)
	})
	t.Run("its faces found by a later index", func(t *testing.T) {
		st, p, id, ada := keptDeleted(t)
		save(t, st, p) // catalogued without faces
		if d, _ := st.DeletedPhoto(id); d.State() != "restored, names to come" || len(d.NamesPending) != 2 {
			t.Fatalf("%+v", d)
		}
		if got := keptFaces(t, st); len(got) != 0 {
			t.Fatalf("kept, with no face: %q", got)
		}
		// Bea's face found first, then Ada's
		r := save(t, st, p, faceAt(0, .6, .1, .8, .4))
		if got := keptFaces(t, st); len(got) != 0 {
			t.Fatalf("Bea's face was not kept, yet: %q", got)
		}
		if got := namedIn(t, st, r.Photo.ID); len(got) != 1 || got[0] != "Bea" {
			t.Fatalf("named: %q", got)
		}
		onlyAdas(t, st, save(t, st, p, both()...), ada)
		if d, _ := st.DeletedPhoto(id); d.State() != "restored" {
			t.Fatalf("state: %s", d.State())
		}
	})
	t.Run("deleted again while the name waits", func(t *testing.T) {
		st, p, _, ada := keptDeleted(t)
		r := save(t, st, p)
		st.SetFlag(0, r.Photo.ID, FlagDelete)
		if _, err := st.MovedToDelete(r.Photo.ID, p.Path, "/trash/pics/k.jpg", "root"); err != nil {
			t.Fatal(err)
		}
		onlyAdas(t, st, save(t, st, p, both()...), ada)
	})
	t.Run("deleted again once kept again", func(t *testing.T) {
		st, p, _, ada := keptDeleted(t)
		r := save(t, st, p, both()...)
		st.SetFlag(0, r.Photo.ID, FlagDelete)
		if _, err := st.MovedToDelete(r.Photo.ID, p.Path, "/trash/pics/k.jpg", "root"); err != nil {
			t.Fatal(err)
		}
		onlyAdas(t, st, save(t, st, p, both()...), ada)
	})
	t.Run("put back over another photo at its path", func(t *testing.T) {
		st, p, id, ada := keptDeleted(t)
		other := &Result{Photo: Photo{Path: p.Path, Size: 20, MTime: 200, Fingerprint: "ffffffffffffffffffffffffffffffff", Version: SchemaVersion}}
		if err := st.Save([]*Result{other}); err != nil {
			t.Fatal(err)
		}
		r := save(t, st, p, both()...)
		if r.Photo.ID != other.Photo.ID {
			t.Fatalf("a new record %d, want the path's own %d", r.Photo.ID, other.Photo.ID)
		}
		onlyAdas(t, st, r, ada)
		if d, _ := st.DeletedPhoto(id); d.State() != "restored" {
			t.Fatalf("state: %s", d.State())
		}
	})
	t.Run("the person renamed since", func(t *testing.T) {
		st, p, _, ada := keptDeleted(t)
		if err := st.RenamePerson(ada, "Ada Lovelace"); err != nil {
			t.Fatal(err)
		}
		r := save(t, st, p, both()...)
		want := fmt.Sprintf("face %d as %d by root at 12345", r.Faces[0].ID, ada)
		if got := keptFaces(t, st); len(got) != 1 || got[0] != want {
			t.Fatalf("kept: %q, want only %q", got, want)
		}
	})
	// the name does not come back, so there is no face to keep as that
	// person
	t.Run("the person removed since", func(t *testing.T) {
		st, p, id, ada := keptDeleted(t)
		if err := st.DeletePerson(ada); err != nil {
			t.Fatal(err)
		}
		r := save(t, st, p, both()...)
		if got := namedIn(t, st, r.Photo.ID); len(got) != 2 || got[0] != "" || got[1] != "Bea" {
			t.Fatalf("named: %q", got)
		}
		if got := keptFaces(t, st); len(got) != 0 {
			t.Fatalf("kept as a person removed: %q", got)
		}
		if d, _ := st.DeletedPhoto(id); d.State() != "restored" || len(d.NamesLost) != 1 || d.NamesLost[0] != "Ada" {
			t.Fatalf("%+v", d)
		}
	})
	t.Run("the person removed while the name waited", func(t *testing.T) {
		st, p, _, ada := keptDeleted(t)
		save(t, st, p)
		if err := st.DeletePerson(ada); err != nil {
			t.Fatal(err)
		}
		r := save(t, st, p, both()...)
		if got := namedIn(t, st, r.Photo.ID); len(got) != 2 || got[0] != "" || got[1] != "Bea" {
			t.Fatalf("named: %q", got)
		}
		if got := keptFaces(t, st); len(got) != 0 {
			t.Fatalf("kept as a person removed: %q", got)
		}
	})
	// the face is found a little off at first (its name waits), and someone
	// names it Cy by hand; found where it was, it is Cy's still, and what
	// was decided of it as Ada does not hold for it as Cy
	t.Run("named by hand since", func(t *testing.T) {
		st, p, id, _ := keptDeleted(t)
		r := save(t, st, p, faceAt(0, .2, .1, .4, .4))
		if got := namedIn(t, st, r.Photo.ID); len(got) != 1 || got[0] != "" {
			t.Fatalf("named: %q", got)
		}
		if _, err := st.LabelFaces("Cy", []int64{r.Faces[0].ID}); err != nil {
			t.Fatal(err)
		}
		r = save(t, st, p, faceAt(0, .14, .1, .34, .4))
		if got := namedIn(t, st, r.Photo.ID); len(got) != 1 || got[0] != "Cy" {
			t.Fatalf("named: %q", got)
		}
		if got := keptFaces(t, st); len(got) != 0 {
			t.Fatalf("kept, though named by hand since: %q", got)
		}
		if d, _ := st.DeletedPhoto(id); len(d.NamesPending) != 1 || d.NamesPending[0].Person != "Bea" {
			t.Fatalf("still to come: %+v", d.NamesPending)
		}
	})
	// a record kept before it said which faces were kept: the names come
	// back as they did
	t.Run("kept before faces kept were", func(t *testing.T) {
		st, p, id, _ := keptDeleted(t)
		const before = `{"faces":[{"X1":0.1,"Y1":0.1,"X2":0.3,"Y2":0.4,"Person":"Ada"},{"X1":0.6,"Y1":0.1,"X2":0.8,"Y2":0.4,"Person":"Bea"}]}`
		if _, err := st.DB.Exec(`UPDATE deleted_photos SET given = ? WHERE id = ?`, before, id); err != nil {
			t.Fatal(err)
		}
		r := save(t, st, p, both()...)
		if got := namedIn(t, st, r.Photo.ID); len(got) != 2 || got[0] != "Ada" || got[1] != "Bea" {
			t.Fatalf("named: %q", got)
		}
		if got := keptFaces(t, st); len(got) != 0 {
			t.Fatalf("kept: %q", got)
		}
	})
}
