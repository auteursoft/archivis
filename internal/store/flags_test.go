package store

import (
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"reflect"
	"sort"
	"testing"
	"time"
)

func flagFixture(t *testing.T, n int) (*Store, []Photo) {
	t.Helper()
	st, err := Open(filepath.Join(t.TempDir(), "f.db"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { st.Close() })
	var rs []*Result
	for i := 0; i < n; i++ {
		p := fmt.Sprintf("/f/%d.jpg", i)
		rs = append(rs, &Result{Photo: Photo{Path: p, Size: 1, MTime: 1, Fingerprint: p, Overall: float64(i), Version: SchemaVersion}})
	}
	if err := st.Save(rs); err != nil {
		t.Fatal(err)
	}
	var ps []Photo
	for _, r := range rs {
		ps = append(ps, r.Photo)
	}
	return st, ps
}

func mustUser(t *testing.T, st *Store, name, role string) int64 {
	t.Helper()
	u, err := st.CreateUser(name, role, "x")
	if err != nil {
		t.Fatal(err)
	}
	return u.ID
}

func reviewIDs(t *testing.T, st *Store, kind string) []int64 {
	t.Helper()
	items, total, err := st.ReviewPage(kind, 100, 0)
	if err != nil {
		t.Fatal(err)
	}
	if total != len(items) {
		t.Fatalf("%s: total %d, %d items", kind, total, len(items))
	}
	var ids []int64
	for _, it := range items {
		ids = append(ids, it.Photo.ID)
	}
	sort.Slice(ids, func(i, j int) bool { return ids[i] < ids[j] })
	return ids
}

// Each account's flags are its own; setting replaces; clearing removes; a
// missing photo is ErrNoPhoto; the filter lists one account's flags.
func TestFlagsPerAccount(t *testing.T) {
	st, ps := flagFixture(t, 4)
	const ann, bob = 7, 8
	set := func(user int64, i, flag int) {
		t.Helper()
		if err := st.SetFlag(user, ps[i].ID, flag); err != nil {
			t.Fatal(err)
		}
	}
	set(ann, 0, FlagDelete)
	set(ann, 1, FlagSlow)
	set(ann, 1, FlagKeep) // replaces
	set(bob, 0, FlagKeep)
	set(bob, 2, FlagSlow)
	set(bob, 2, FlagNone) // cleared
	set(bob, 3, FlagNone) // never set: nothing
	if err := st.SetFlag(ann, 999999, FlagKeep); !errors.Is(err, ErrNoPhoto) {
		t.Fatalf("flagging a missing photo: %v", err)
	}
	if err := st.SetFlag(ann, 999999, FlagNone); !errors.Is(err, ErrNoPhoto) {
		t.Fatalf("clearing a missing photo's flag: %v", err)
	}
	if err := st.SetFlag(ann, ps[0].ID, 9); err == nil {
		t.Fatal("an unknown flag was accepted")
	}
	ids := []int64{ps[0].ID, ps[1].ID, ps[2].ID, ps[3].ID}
	got, err := st.Flags(ann, ids)
	if err != nil || !reflect.DeepEqual(got, map[int64]int{ps[0].ID: FlagDelete, ps[1].ID: FlagKeep}) {
		t.Fatalf("ann's flags: %v %v", got, err)
	}
	got, err = st.Flags(bob, ids)
	if err != nil || !reflect.DeepEqual(got, map[int64]int{ps[0].ID: FlagKeep}) {
		t.Fatalf("bob's flags: %v %v", got, err)
	}
	// the filter
	for _, c := range []struct {
		flag string
		by   int64
		want int
	}{{"any", ann, 2}, {"delete", ann, 1}, {"keep", ann, 1}, {"slow", ann, 0}, {"none", ann, 2}, {"any", bob, 1}, {"none", 0, 4}, {"", ann, 4}} {
		n, err := st.FilterCount(Filter{Flag: c.flag, FlagBy: c.by})
		if err != nil || n != c.want {
			t.Errorf("filter %q by %d: %d photos (%v), want %d", c.flag, c.by, n, err, c.want)
		}
	}
	// a deleted photo leaves every list
	if _, err := st.DB.Exec(`DELETE FROM photos WHERE id = ?`, ps[0].ID); err != nil {
		t.Fatal(err)
	}
	if got, _ := st.Flags(ann, ids); len(got) != 1 {
		t.Fatalf("after deleting the photo: %v", got)
	}
}

// Without accounts, the shared list decides. With accounts, only the
// active admins' flags do: others' are suggestions to decide, admins who
// disagree are a conflict, and a disabled admin no longer counts.
func TestFlagDecisions(t *testing.T) {
	st, ps := flagFixture(t, 6)
	id := func(i int) int64 { return ps[i].ID }
	// no accounts: the shared list decides
	for i, f := range []int{FlagSlow, FlagDelete, FlagKeep} {
		if err := st.SetFlag(0, id(i), f); err != nil {
			t.Fatal(err)
		}
	}
	if got := reviewIDs(t, st, ReviewSlow); !reflect.DeepEqual(got, []int64{id(0)}) {
		t.Fatalf("no accounts, slow: %v", got)
	}
	if got := reviewIDs(t, st, ReviewTodo); len(got) != 0 {
		t.Fatalf("no accounts, to decide: %v", got)
	}
	d, err := st.Decided(FlagDelete)
	if err != nil || len(d) != 1 || d[0].ID != id(1) || d[0].Path != ps[1].Path || d[0].By != "" {
		t.Fatalf("no accounts, decided delete: %+v %v", d, err)
	}

	// accounts: the shared list's flags become suggestions
	amy, al := mustUser(t, st, "amy", RoleAdmin), mustUser(t, st, "al", RoleAdmin)
	ed, vi := mustUser(t, st, "ed", RoleEditor), mustUser(t, st, "vi", RoleViewer)
	if got := reviewIDs(t, st, ReviewTodo); !reflect.DeepEqual(got, []int64{id(0), id(1), id(2)}) {
		t.Fatalf("with accounts, the old shared flags to decide: %v", got)
	}
	if d, _ := st.Decided(FlagDelete); len(d) != 0 {
		t.Fatalf("a non-admin's flag decided: %+v", d)
	}
	set := func(user int64, i, flag int) {
		t.Helper()
		if err := st.SetFlag(user, id(i), flag); err != nil {
			t.Fatal(err)
		}
	}
	set(ed, 3, FlagDelete) // a suggestion
	set(vi, 3, FlagKeep)   // another, on the same photo
	set(amy, 0, FlagSlow)  // accepted
	set(amy, 4, FlagDelete)
	set(al, 4, FlagDelete) // both admins agree
	set(amy, 5, FlagDelete)
	set(al, 5, FlagKeep) // they disagree
	want := map[string][]int64{
		ReviewTodo: {id(1), id(2), id(3)}, ReviewSlow: {id(0)}, ReviewDelete: {id(4)},
		ReviewKeep: nil, ReviewConflict: {id(5)},
	}
	for kind, w := range want {
		if got := reviewIDs(t, st, kind); !reflect.DeepEqual(got, w) {
			t.Errorf("%s: %v, want %v", kind, got, w)
		}
	}
	counts, err := st.ReviewCounts()
	if err != nil || counts[ReviewTodo] != 3 || counts[ReviewSlow] != 1 || counts[ReviewDelete] != 1 || counts[ReviewConflict] != 1 || counts[ReviewKeep] != 0 {
		t.Fatalf("counts %v %v", counts, err)
	}
	d, err = st.Decided(FlagDelete)
	if err != nil || len(d) != 1 || d[0].ID != id(4) || d[0].By != "al, amy" {
		t.Fatalf("decided delete: %+v %v", d, err)
	}
	// who flagged what, deciders first
	items, _, err := st.ReviewPage(ReviewTodo, 100, 0)
	if err != nil {
		t.Fatal(err)
	}
	for _, it := range items {
		if it.Photo.ID != id(3) {
			continue
		}
		if len(it.Flags) != 2 || it.Flags[0].User != "ed" || it.Flags[0].Flag != FlagDelete || it.Flags[1].User != "vi" || it.Flags[0].Decider {
			t.Fatalf("flags on the suggested photo: %+v", it.Flags)
		}
	}
	items, _, _ = st.ReviewPage(ReviewSlow, 100, 0)
	if fs := items[0].Flags; len(fs) != 2 || !fs[0].Decider || fs[0].User != "amy" || fs[1].Decider {
		t.Fatalf("flags on the accepted photo: %+v", fs)
	}
	// a disabled admin no longer decides: the conflict is settled, the
	// agreed photo stays decided
	if err := st.SetDisabled(al, true); err != nil {
		t.Fatal(err)
	}
	if got := reviewIDs(t, st, ReviewConflict); len(got) != 0 {
		t.Fatalf("conflict with a disabled admin: %v", got)
	}
	if got := reviewIDs(t, st, ReviewDelete); !reflect.DeepEqual(got, []int64{id(4), id(5)}) {
		t.Fatalf("delete after disabling al: %v", got)
	}
}

// Moving to slow storage keeps the photo, at its new path, and clears its
// flags; moving to the delete location removes it, handing what a person
// gave it to an identical photo still there; both are logged.
func TestFlagMoves(t *testing.T) {
	st, err := Open(filepath.Join(t.TempDir(), "m.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer st.Close()
	dir := t.TempDir()
	twin := filepath.Join(dir, "twin.jpg")
	if err := os.WriteFile(twin, []byte("x"), 0o644); err != nil {
		t.Fatal(err)
	}
	const fp = "0123456789abcdef0123456789abcdef"
	rs := []*Result{
		{Photo: Photo{Path: "/a/cold.jpg", Size: 1, MTime: 1, Fingerprint: "c", Version: SchemaVersion}},
		{Photo: Photo{Path: "/a/del.jpg", Size: 1, MTime: 1, Fingerprint: fp, Version: SchemaVersion}},
		{Photo: Photo{Path: twin, Size: 1, MTime: 1, Fingerprint: fp, Version: SchemaVersion}},
	}
	if err := st.Save(rs); err != nil {
		t.Fatal(err)
	}
	cold, del, tw := rs[0].Photo.ID, rs[1].Photo.ID, rs[2].Photo.ID
	st.SetFlag(0, cold, FlagSlow)
	st.SetFlag(5, cold, FlagKeep)
	st.SetFlag(0, del, FlagDelete)
	st.SetStar(0, del, true)

	if err := st.MovedToSlow(cold, "/elsewhere.jpg", "/cold/a/cold.jpg", 9, "amy"); err == nil {
		t.Fatal("moved a photo that is not at the path given")
	}
	// a flag changed while the file was being moved: nothing is recorded
	st.SetFlag(0, cold, FlagKeep)
	if err := st.MovedToSlow(cold, "/a/cold.jpg", "/cold/a/cold.jpg", 9, "amy"); !errors.Is(err, ErrNotDecided) {
		t.Fatalf("a photo no longer flagged for slow storage was recorded as moved: %v", err)
	}
	if got, _ := st.Photos([]int64{cold}); len(got) != 1 || got[0].Path != "/a/cold.jpg" {
		t.Fatalf("the catalogue changed all the same: %+v", got)
	}
	if ok, err := st.StillDecided(cold, FlagSlow); ok || err != nil {
		t.Fatalf("still decided: %v %v", ok, err)
	}
	st.SetFlag(0, cold, FlagSlow)
	if ok, err := st.StillDecided(cold, FlagSlow); !ok || err != nil {
		t.Fatalf("decided again: %v %v", ok, err)
	}
	if err := st.MovedToSlow(cold, "/a/cold.jpg", "/cold/a/cold.jpg", 9, "amy"); err != nil {
		t.Fatal(err)
	}
	got, _ := st.Photos([]int64{cold})
	if len(got) != 1 || got[0].Path != "/cold/a/cold.jpg" || got[0].MTime != 9 {
		t.Fatalf("after the move to slow storage: %+v", got)
	}
	var n int
	st.DB.QueryRow(`SELECT COUNT(*) FROM flags WHERE photo_id = ?`, cold).Scan(&n)
	if n != 0 {
		t.Fatalf("%d flags left on the moved photo", n)
	}

	if _, err := st.MovedToDelete(del, "/wrong.jpg", "/trash/a/del.jpg", ""); err == nil {
		t.Fatal("removed a photo that is not at the path given")
	}
	st.SetFlag(0, del, FlagNone)
	if _, err := st.MovedToDelete(del, "/a/del.jpg", "/trash/a/del.jpg", ""); !errors.Is(err, ErrNotDecided) {
		t.Fatalf("a photo no longer flagged for deletion was removed: %v", err)
	}
	if got, _ := st.Photos([]int64{del}); len(got) != 1 {
		t.Fatal("the photo left the catalogue all the same")
	}
	if total := func() int { _, n, _ := st.FlagMoves(10, 0); return n }(); total != 1 {
		t.Fatalf("%d moves logged, want 1", total)
	}
	st.SetFlag(0, del, FlagDelete)
	res, err := st.MovedToDelete(del, "/a/del.jpg", "/trash/a/del.jpg", "")
	if err != nil || res.StarsMoved != 1 {
		t.Fatalf("%+v %v", res, err)
	}
	if got, _ := st.Photos([]int64{del}); len(got) != 0 {
		t.Fatal("the deleted photo is still catalogued")
	}
	if on, _ := st.Starred(0, []int64{tw}); !on[tw] {
		t.Fatal("the star did not pass to the identical photo")
	}
	moves, total, err := st.FlagMoves(10, 0)
	if err != nil || total != 2 || len(moves) != 2 {
		t.Fatalf("%v %d %v", moves, total, err)
	}
	if m := moves[0]; m.Kind != FlagDelete || m.From != "/a/del.jpg" || m.To != "/trash/a/del.jpg" {
		t.Fatalf("newest move: %+v", m)
	}
	if m := moves[1]; m.Kind != FlagSlow || m.From != "/a/cold.jpg" || m.To != "/cold/a/cold.jpg" || m.Decided != "amy" {
		t.Fatalf("first move: %+v", m)
	}
}

// Accepting takes the flag the others suggest, for photos that still wait:
// not where the suggestions differ, and never over a flag an admin (the
// accepting one included) has set meanwhile.
func TestAcceptSuggestions(t *testing.T) {
	st, ps := flagFixture(t, 6)
	amy, bo := mustUser(t, st, "amy", RoleAdmin), mustUser(t, st, "bo", RoleAdmin)
	vi, ed := mustUser(t, st, "vi", RoleViewer), mustUser(t, st, "ed", RoleEditor)
	id := func(i int) int64 { return ps[i].ID }
	st.SetFlag(vi, id(0), FlagDelete) // agreed: accepted
	st.SetFlag(ed, id(0), FlagDelete)
	st.SetFlag(vi, id(1), FlagDelete) // they differ
	st.SetFlag(ed, id(1), FlagKeep)
	st.SetFlag(vi, id(2), FlagDelete) // amy chose Keep after the page was shown
	st.SetFlag(amy, id(2), FlagKeep)
	st.SetFlag(vi, id(3), FlagSlow) // the other admin decided meanwhile
	st.SetFlag(bo, id(3), FlagDelete)
	st.SetFlag(vi, id(4), FlagSlow) // accepted
	// id(5): nobody flagged it
	n, err := st.AcceptSuggestions(amy, []int64{id(0), id(1), id(2), id(3), id(4), id(5), 9999})
	if err != nil || n != 2 {
		t.Fatalf("accepted %d, %v; want 2", n, err)
	}
	got, _ := st.Flags(amy, []int64{id(0), id(1), id(2), id(3), id(4), id(5)})
	want := map[int64]int{id(0): FlagDelete, id(2): FlagKeep, id(4): FlagSlow}
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("amy's flags: %v, want %v", got, want)
	}
	if got, _ := st.Flags(bo, []int64{id(3)}); got[id(3)] != FlagDelete {
		t.Fatalf("the other admin's flag changed: %v", got)
	}
	// nothing left to accept
	if n, err := st.AcceptSuggestions(amy, []int64{id(0), id(1), id(2), id(3), id(4)}); err != nil || n != 0 {
		t.Fatalf("second time: %d %v", n, err)
	}
}

// Who decides is read in the transaction that records a move: an admin
// disabled while the move waited for its turn at the catalogue no longer
// counts, and the move is not recorded.
func TestMoveRecordedByTheDecidersOfTheMoment(t *testing.T) {
	for _, flag := range []int{FlagSlow, FlagDelete} {
		t.Run(FlagName(flag), func(t *testing.T) {
			st, ps := flagFixture(t, 1)
			amy := mustUser(t, st, "amy", RoleAdmin)
			mustUser(t, st, "bo", RoleAdmin)
			id, path := ps[0].ID, ps[0].Path
			st.SetFlag(amy, id, flag)
			if ok, _ := st.StillDecided(id, flag); !ok {
				t.Fatal("not decided to begin with")
			}
			// another writer holds the catalogue: the move waits for it
			tx, err := st.DB.Begin()
			if err != nil {
				t.Fatal(err)
			}
			done := make(chan error, 1)
			go func() {
				if flag == FlagSlow {
					done <- st.MovedToSlow(id, path, "/cold"+path, 1, "amy")
				} else {
					_, err := st.MovedToDelete(id, path, "/trash"+path, "amy")
					done <- err
				}
			}()
			time.Sleep(300 * time.Millisecond) // long enough for it to be waiting
			if _, err := tx.Exec(`UPDATE users SET disabled_at = 1 WHERE id = ?`, amy); err != nil {
				t.Fatal(err)
			}
			if err := tx.Commit(); err != nil {
				t.Fatal(err)
			}
			if err := <-done; !errors.Is(err, ErrNotDecided) {
				t.Fatalf("a move was recorded on a disabled admin's flag: %v", err)
			}
			if got, _ := st.Photos([]int64{id}); len(got) != 1 || got[0].Path != path {
				t.Fatalf("the catalogue changed: %+v", got)
			}
		})
	}
}

func TestFlagNamesAndDirs(t *testing.T) {
	for f, n := range map[int]string{FlagKeep: "keep", FlagSlow: "slow", FlagDelete: "delete"} {
		if FlagName(f) != n || FlagByName(n) != f {
			t.Errorf("flag %d %q: %q %d", f, n, FlagName(f), FlagByName(n))
		}
	}
	if FlagByName("") != FlagNone || FlagByName("burn") != FlagNone || FlagName(7) != "" {
		t.Error("unknown names or flags")
	}
	st, _ := flagFixture(t, 1)
	if st.FlagDir(FlagSlow) != "" || st.FlagDir(FlagDelete) != "" {
		t.Fatal("locations set on a new catalogue")
	}
	if err := st.SetFlagLocation(FlagSlow, FlagLocation{Dir: "/cold", Token: "abc"}); err != nil {
		t.Fatal(err)
	}
	if err := st.SetFlagLocation(FlagDelete, FlagLocation{Dir: "/trash", Token: "def", SystemDisk: true}); err != nil {
		t.Fatal(err)
	}
	if st.FlagDir(FlagSlow) != "/cold" || st.FlagDir(FlagDelete) != "/trash" || st.FlagDir(FlagKeep) != "" {
		t.Fatalf("locations: %q %q", st.FlagDir(FlagSlow), st.FlagDir(FlagDelete))
	}
	if got := st.FlagLocation(FlagSlow); got != (FlagLocation{Dir: "/cold", Token: "abc"}) {
		t.Fatalf("slow storage: %+v", got)
	}
	if got := st.FlagLocation(FlagDelete); got != (FlagLocation{Dir: "/trash", Token: "def", SystemDisk: true}) {
		t.Fatalf("delete location: %+v", got)
	}
	if err := st.SetFlagLocation(FlagDelete, FlagLocation{}); err != nil || st.FlagLocation(FlagDelete) != (FlagLocation{}) {
		t.Fatalf("unset: %v %+v", err, st.FlagLocation(FlagDelete))
	}
	if err := st.SetFlagLocation(FlagKeep, FlagLocation{Dir: "/x"}); err == nil {
		t.Fatal("Keep was given a location")
	}
}
