package store

import (
	"errors"
	"os"
	"path/filepath"
	"reflect"
	"sort"
	"testing"
)

func setNames(xs []Set) []string {
	var out []string
	for _, x := range xs {
		out = append(out, x.Name)
	}
	return out
}

// A set holds photos from anywhere; adding twice counts once; the filter
// lists its photos; deleting a photo takes it out; the cover is the best.
func TestSets(t *testing.T) {
	st, ps := flagFixture(t, 4) // overall 0..3
	alice := mustUser(t, st, "alice", RoleEditor)
	id, err := st.CreateSet(alice, "  Trip   to Rome ")
	if err != nil {
		t.Fatal(err)
	}
	if _, err := st.CreateSet(alice, "trip TO rome"); !errors.Is(err, ErrSetExists) {
		t.Fatalf("a second set of one name: %v", err)
	}
	if _, err := st.CreateSet(alice, "   "); err == nil {
		t.Fatal("a set without a name")
	}
	n, err := st.AddToSet(id, alice, []int64{ps[0].ID, ps[2].ID, ps[2].ID, 999999})
	if err != nil || n != 2 {
		t.Fatalf("added %d: %v", n, err)
	}
	if n, _ := st.AddToSet(id, alice, []int64{ps[0].ID}); n != 0 {
		t.Fatal("added a photo twice")
	}
	x, err := st.Set(id)
	if err != nil || x.Name != "Trip to Rome" || x.Count != 2 || x.CoverID != ps[2].ID || x.Cover != ps[2].Fingerprint || x.OwnerName != "alice" || x.Shared {
		t.Fatalf("%+v %v", x, err)
	}
	got, total, _, err := st.BrowsePage(Filter{Set: id, Limit: 10, Sort: "overall"})
	if err != nil || total != 2 || len(got) != 2 || got[0].ID != ps[2].ID {
		t.Fatalf("filter: %d %v %v", total, got, err)
	}
	if in, _ := st.InSet(id, []int64{ps[0].ID, ps[1].ID}); !in[ps[0].ID] || in[ps[1].ID] {
		t.Fatalf("in set: %v", in)
	}
	if n, _ := st.RemoveFromSet(id, []int64{ps[0].ID, ps[1].ID}); n != 1 {
		t.Fatalf("removed %d", n)
	}
	if _, err := st.DB.Exec(`DELETE FROM photos WHERE id = ?`, ps[2].ID); err != nil {
		t.Fatal(err)
	}
	if x, _ := st.Set(id); x.Count != 0 || x.CoverID != 0 {
		t.Fatalf("after its photos went: %+v", x)
	}
	if err := st.RenameSet(id, "Rome"); err != nil {
		t.Fatal(err)
	}
	if x, _ := st.SetByName(alice, "ROME"); x == nil || x.ID != id {
		t.Fatalf("by name: %+v", x)
	}
	if err := st.DeleteSet(id); err != nil {
		t.Fatal(err)
	}
	if x, _ := st.Set(id); x != nil {
		t.Fatal("deleted set still there")
	}
	if _, err := st.AddToSet(id, alice, []int64{ps[1].ID}); err == nil {
		t.Fatal("added to a deleted set")
	}
}

// Who sees and changes which sets: the owner theirs; everyone the shared
// ones; admins all; without accounts, everyone all.
func TestSetVisibility(t *testing.T) {
	st, ps := flagFixture(t, 2)
	alice := mustUser(t, st, "alice", RoleEditor)
	bob := mustUser(t, st, "bob", RoleViewer)
	root := mustUser(t, st, "root", RoleAdmin)
	priv, _ := st.CreateSet(alice, "private")
	shared, _ := st.CreateSet(alice, "shared")
	st.ShareSet(shared, true)
	mine, _ := st.CreateSet(bob, "bob's")
	st.AddToSet(priv, alice, []int64{ps[0].ID})
	st.AddToSet(shared, alice, []int64{ps[0].ID})
	A := SetViewer{User: alice, Accounts: true}
	B := SetViewer{User: bob, Accounts: true}
	R := SetViewer{User: root, Admin: true, Accounts: true}
	N := SetViewer{}
	check := func(v SetViewer, want ...string) {
		t.Helper()
		got, err := st.VisibleSets(v)
		if err != nil {
			t.Fatal(err)
		}
		names := setNames(got)
		sort.Strings(names)
		sort.Strings(want)
		if !reflect.DeepEqual(names, want) {
			t.Fatalf("%+v sees %v, want %v", v, names, want)
		}
		// their own first
		seenOther := false
		for _, x := range got {
			if x.Owner != v.User {
				seenOther = true
			} else if seenOther && v.Accounts {
				t.Fatalf("%+v: an own set after another's: %v", v, setNames(got))
			}
		}
	}
	check(A, "private", "shared")
	check(B, "bob's", "shared")
	check(R, "bob's", "private", "shared")
	check(N, "bob's", "private", "shared")
	get := func(id int64) *Set {
		x, err := st.Set(id)
		if err != nil {
			t.Fatal(err)
		}
		return x
	}
	for _, c := range []struct {
		v         SetViewer
		id        int64
		see, edit bool
	}{
		{A, priv, true, true}, {A, shared, true, true}, {A, mine, false, false},
		{B, priv, false, false}, {B, shared, true, false}, {B, mine, true, true},
		{R, priv, true, true}, {R, mine, true, true},
		{N, priv, true, true}, {N, mine, true, true},
	} {
		x := get(c.id)
		if c.v.CanSee(x) != c.see || c.v.CanEdit(x) != c.edit {
			t.Errorf("%+v on %q: see %v edit %v, want %v %v", c.v, x.Name, c.v.CanSee(x), c.v.CanEdit(x), c.see, c.edit)
		}
	}
	if (SetViewer{}).CanSee(nil) {
		t.Fatal("a missing set is seen")
	}
	if own, _ := st.OwnSets(B); len(own) != 1 || own[0].ID != mine {
		t.Fatalf("bob's own: %v", setNames(own))
	}
	if own, _ := st.OwnSets(N); len(own) != 3 {
		t.Fatalf("without accounts every set is everyone's: %v", setNames(own))
	}
	if with, _ := st.SetsWithPhoto(ps[0].ID, B); len(with) != 1 || with[0].ID != shared {
		t.Fatalf("bob sees the photo in %v", setNames(with))
	}
	if with, _ := st.SetsWithPhoto(ps[0].ID, R); len(with) != 2 {
		t.Fatalf("root sees the photo in %v", setNames(with))
	}
}

// A photo that leaves the catalogue for an identical one passes its place
// in sets to it, and a missing copy in a set is not pruned silently.
func TestSetsPassToTwin(t *testing.T) {
	dir := t.TempDir()
	st, err := Open(filepath.Join(dir, "t.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer st.Close()
	gone, kept := filepath.Join(dir, "a", "x.jpg"), filepath.Join(dir, "b", "x.jpg")
	os.MkdirAll(filepath.Dir(kept), 0o755)
	os.WriteFile(kept, []byte("x"), 0o644)
	os.MkdirAll(filepath.Dir(gone), 0o755)
	os.WriteFile(filepath.Join(filepath.Dir(gone), "other.jpg"), []byte("y"), 0o644)
	fp := "0123456789abcdef0123456789abcdef"
	rs := []*Result{
		{Photo: Photo{Path: gone, Size: 1, MTime: 1, Fingerprint: fp, Version: SchemaVersion}},
		{Photo: Photo{Path: kept, Size: 1, MTime: 1, Fingerprint: fp, Version: SchemaVersion}},
		{Photo: Photo{Path: filepath.Join(filepath.Dir(gone), "other.jpg"), Size: 1, MTime: 1, Fingerprint: "o", Version: SchemaVersion}},
	}
	if err := st.Save(rs); err != nil {
		t.Fatal(err)
	}
	id, _ := st.CreateSet(0, "picks")
	st.AddToSet(id, 0, []int64{rs[0].Photo.ID})
	if !st.personal(gone) {
		t.Fatal("a photo in a set does not count as given something by a person")
	}
	if _, err := st.Prune([]string{dir}, false, false); err != nil {
		t.Fatal(err)
	}
	if in, _ := st.InSet(id, []int64{rs[1].Photo.ID}); !in[rs[1].Photo.ID] {
		t.Fatal("the set lost the photo instead of passing it to its twin")
	}
}

// Set names are one in any case as Unicode has it (as account names are):
// SQLite's NOCASE folds ASCII only.
func TestSetNamesUnicode(t *testing.T) {
	st, _ := flagFixture(t, 1)
	alice := mustUser(t, st, "alice", RoleEditor)
	if _, err := st.CreateSet(alice, "Ärzte"); err != nil {
		t.Fatal(err)
	}
	for _, same := range []string{"ärzte", "ÄRZTE"} {
		if _, err := st.CreateSet(alice, same); !errors.Is(err, ErrSetExists) {
			t.Errorf("%s: %v", same, err)
		}
	}
	if _, err := st.CreateSet(alice, "Straße"); err != nil {
		t.Fatal(err)
	}
	if _, err := st.CreateSet(alice, "STRASSE"); !errors.Is(err, ErrSetExists) {
		t.Errorf("STRASSE: %v", err)
	}
	if x, err := st.SetByName(alice, "ärzte"); err != nil || x == nil || x.Name != "Ärzte" {
		t.Fatalf("by name: %+v %v", x, err)
	}
	other, _ := st.CreateSet(alice, "Other")
	if err := st.RenameSet(other, "äRZTE"); err == nil {
		t.Fatal("renamed onto another set's name")
	}
	bob := mustUser(t, st, "bob", RoleEditor)
	if _, err := st.CreateSet(bob, "ärzte"); err != nil {
		t.Fatalf("another account's set of that name: %v", err)
	}
}

// Sets made before names had their key get it when the catalogue opens.
func TestSetKeysFilledIn(t *testing.T) {
	path := filepath.Join(t.TempDir(), "k.db")
	st, err := Open(path)
	if err != nil {
		t.Fatal(err)
	}
	for _, q := range []string{`DROP INDEX sets_owner_key`, `ALTER TABLE sets DROP COLUMN name_key`,
		`INSERT INTO sets (owner_id, name, created_at, updated_at) VALUES (1, 'Ärzte', 1, 1), (2, 'ärzte', 1, 1)`} {
		if _, err := st.DB.Exec(q); err != nil {
			t.Fatal(q, err)
		}
	}
	st.Close()
	if st, err = Open(path); err != nil {
		t.Fatal(err)
	}
	defer st.Close()
	if x, _ := st.SetByName(1, "ÄRZTE"); x == nil || x.Name != "Ärzte" {
		t.Fatalf("by name: %+v", x)
	}
	if _, err := st.CreateSet(1, "ärzte"); !errors.Is(err, ErrSetExists) {
		t.Fatalf("not unique: %v", err)
	}
}
