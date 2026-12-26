package store

import (
	"context"
	"encoding/json"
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

// Sets made before names had keys could differ only in a non-ASCII case
// (SQLite's NOCASE knows A-Z only): both are kept, the later one renamed, and
// the catalogue still opens.
func TestSetKeysThatCollide(t *testing.T) {
	path := filepath.Join(t.TempDir(), "k.db")
	st, err := Open(path)
	if err != nil {
		t.Fatal(err)
	}
	for _, q := range []string{`DROP INDEX sets_owner_key`, `ALTER TABLE sets DROP COLUMN name_key`,
		`INSERT INTO sets (owner_id, name, created_at, updated_at) VALUES (1, 'Ärzte', 1, 1), (1, 'ärzte', 2, 2),
			(1, 'ÄRZTE (2)', 3, 3), (2, 'ärzte', 4, 4)`} {
		if _, err := st.DB.Exec(q); err != nil {
			t.Fatal(q, err)
		}
	}
	st.Close()
	if st, err = Open(path); err != nil {
		t.Fatalf("a catalogue with colliding set names does not open: %v", err)
	}
	defer st.Close()
	var names []string
	rows, _ := st.DB.Query(`SELECT name FROM sets ORDER BY id`)
	for rows.Next() {
		var n string
		rows.Scan(&n)
		names = append(names, n)
	}
	rows.Close()
	if want := []string{"Ärzte", "ärzte (3)", "ÄRZTE (2)", "ärzte"}; !reflect.DeepEqual(names, want) {
		t.Fatalf("names %q, want %q", names, want)
	}
}

// What a person put in a set stays there when the nightly clean-up removes an
// app's cached copy or a Photos library's derivative: its place goes to the
// photo it copies, and a copy with no twin that is in a set is kept.
func TestCleanupsKeepSetPlaces(t *testing.T) {
	st, err := Open(filepath.Join(t.TempDir(), "c.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer st.Close()
	mk := func(path string, hash uint64, at int64) *Result {
		return &Result{Photo: Photo{Path: path, Size: 1, MTime: 1, Fingerprint: path, PHash: hash, TakenAt: at,
			CameraModel: "Z 8", Version: SchemaVersion}}
	}
	lib := "/Users/sean/Pictures/Photos Library.photoslibrary"
	const u1 = "AAAA1111-0000-4000-8000-000000000001"
	orig := mk("/Shoots/Weddings.cocatalog/Originals/2024/IMG_1.NEF", 0xF0F0, 1_700_000_000)
	thumb := mk("/Shoots/Weddings.cocatalog/Cache/Thumbnails/IMG_1.jpg", 0xF0F0^0b111, 1_700_000_000)
	proxy := mk("/Sessions/Smith/Capture/CaptureOne/Cache/Proxies/IMG_9.jpg", 0x1234, 0) // no twin
	libOrig := mk(lib+"/originals/A/"+u1+".heic", 0x9999, 0)
	libCopy := mk(lib+"/resources/derivatives/A/"+u1+"_1_105_c.jpeg", 0x9999, 0)
	if err := st.Save([]*Result{orig, thumb, proxy, libOrig, libCopy}); err != nil {
		t.Fatal(err)
	}
	set, err := st.CreateSet(1, "Picks")
	if err != nil {
		t.Fatal(err)
	}
	if _, err := st.AddToSet(set, 1, []int64{thumb.Photo.ID, proxy.Photo.ID, libCopy.Photo.ID}); err != nil {
		t.Fatal(err)
	}
	if _, err := st.CleanPhotosLibraries(context.Background()); err != nil {
		t.Fatal(err)
	}
	if _, err := st.CleanAppCaches(context.Background()); err != nil {
		t.Fatal(err)
	}
	in, err := st.InSet(set, []int64{orig.Photo.ID, thumb.Photo.ID, proxy.Photo.ID, libOrig.Photo.ID, libCopy.Photo.ID})
	if err != nil {
		t.Fatal(err)
	}
	for _, c := range []struct {
		name string
		r    *Result
		want bool
	}{{"the cache copy's twin", orig, true}, {"the removed cache copy", thumb, false},
		{"the cache copy with no twin", proxy, true}, {"the library original", libOrig, true},
		{"the removed library copy", libCopy, false}} {
		if in[c.r.Photo.ID] != c.want {
			t.Errorf("%s: in the set %v, want %v", c.name, in[c.r.Photo.ID], c.want)
		}
	}
}

// A set that already has its key keeps its name; one still without, whose
// key it would take, is the one renamed.
func TestSetKeysKeptBeforeFilled(t *testing.T) {
	path := filepath.Join(t.TempDir(), "k.db")
	st, err := Open(path)
	if err != nil {
		t.Fatal(err)
	}
	for _, q := range []string{`DROP INDEX sets_owner_key`,
		`INSERT INTO sets (owner_id, name, name_key, created_at, updated_at) VALUES (1, 'ärzte', '', 1, 1), (1, 'Ärzte', 'ärzte', 2, 2)`} {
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
		t.Fatalf("the set with its key: %+v", x)
	}
	if x, _ := st.SetByName(1, "ärzte (2)"); x == nil {
		t.Fatal("the set without its key was not renamed")
	}
}

// A deleted set's id is never given to a set made later: a page still open
// on the deleted one (its forms carry the id) can't change the new one.
func TestSetIDsNotReused(t *testing.T) {
	st, err := Open(filepath.Join(t.TempDir(), "s.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer st.Close()
	st.CreateSet(1, "First")
	last, _ := st.CreateSet(1, "Last")
	if err := st.DeleteSet(last); err != nil {
		t.Fatal(err)
	}
	if next, _ := st.CreateSet(1, "Next"); next == last {
		t.Fatalf("the deleted set's id %d was given to the next", last)
	}
}

// A sets table made before ids were never reused is rebuilt once, keeping
// every set and its photos.
func TestSetIDsNotReusedInAnOldCatalogue(t *testing.T) {
	path := filepath.Join(t.TempDir(), "s.db")
	st, err := Open(path)
	if err != nil {
		t.Fatal(err)
	}
	r := &Result{Photo: Photo{Path: "/p/a.jpg", Size: 1, MTime: 1, Fingerprint: "f", Version: SchemaVersion}}
	if err := st.Save([]*Result{r}); err != nil {
		t.Fatal(err)
	}
	for _, q := range []string{`DROP TABLE set_photos`, `DROP TABLE sets`,
		`CREATE TABLE sets (id INTEGER PRIMARY KEY, owner_id INTEGER NOT NULL, name TEXT NOT NULL, shared INTEGER NOT NULL DEFAULT 0,
			created_at INTEGER NOT NULL, updated_at INTEGER NOT NULL, name_key TEXT NOT NULL DEFAULT '')`,
		`CREATE TABLE set_photos (set_id INTEGER NOT NULL REFERENCES sets(id) ON DELETE CASCADE, photo_id INTEGER NOT NULL REFERENCES photos(id) ON DELETE CASCADE,
			added_by INTEGER NOT NULL DEFAULT 0, added_at INTEGER NOT NULL, PRIMARY KEY (set_id, photo_id)) WITHOUT ROWID`,
		`INSERT INTO sets (id, owner_id, name, created_at, updated_at, name_key) VALUES (1, 1, 'Kept', 1, 1, 'kept'), (2, 1, 'Gone', 1, 1, 'gone')`,
		`DELETE FROM sets WHERE id = 2`,
	} {
		if _, err := st.DB.Exec(q); err != nil {
			t.Fatal(q, err)
		}
	}
	if _, err := st.DB.Exec(`INSERT INTO set_photos (set_id, photo_id, added_at) VALUES (1, ?, 1)`, r.Photo.ID); err != nil {
		t.Fatal(err)
	}
	st.Close()
	if st, err = Open(path); err != nil {
		t.Fatal(err)
	}
	defer st.Close()
	if x, _ := st.SetByName(1, "kept"); x == nil || x.Count != 1 {
		t.Fatalf("the set or its photos were lost: %+v", x)
	}
	// one deleted from now on is never given out again (nor is set 2,
	// deleted before the rebuild: TestSetIDsDeletedBeforeTheRebuildNotReused)
	a, _ := st.CreateSet(1, "A")
	st.DeleteSet(a)
	if b, _ := st.CreateSet(1, "B"); b == a {
		t.Fatalf("id %d given out again after the rebuild", a)
	}
	if err := st.DeleteSet(1); err != nil {
		t.Fatal(err)
	}
	var left int
	st.DB.QueryRow(`SELECT COUNT(*) FROM set_photos`).Scan(&left)
	if left != 0 {
		t.Fatal("a deleted set's photos stayed (no cascade after the rebuild)")
	}
}

// A set made before the first account (no account's, owner 0) is not
// stranded once there are accounts: everyone sees it, as a shared one;
// admins change it, and it is among the sets they add photos to; no one
// else's own.
func TestSetsFromBeforeAccounts(t *testing.T) {
	st, ps := flagFixture(t, 1)
	old, err := st.CreateSet(0, "Old")
	if err != nil {
		t.Fatal(err)
	}
	if _, err := st.AddToSet(old, 0, []int64{ps[0].ID}); err != nil {
		t.Fatal(err)
	}
	alice := mustUser(t, st, "alice", RoleEditor)
	root := mustUser(t, st, "root", RoleAdmin)
	A := SetViewer{User: alice, Accounts: true}
	R := SetViewer{User: root, Admin: true, Accounts: true}
	x, err := st.Set(old)
	if err != nil || x == nil {
		t.Fatal(x, err)
	}
	has := func(xs []Set, err error) bool {
		t.Helper()
		if err != nil {
			t.Fatal(err)
		}
		for _, x := range xs {
			if x.ID == old {
				return true
			}
		}
		return false
	}
	for _, c := range []struct {
		name            string
		v               SetViewer
		see, edit, adds bool
	}{{"an account", A, true, false, false}, {"an admin", R, true, true, true},
		{"no account, with accounts", SetViewer{Accounts: true}, true, false, false}} {
		if c.v.CanSee(x) != c.see || c.v.CanEdit(x) != c.edit {
			t.Errorf("%s: sees it %v, changes it %v; want %v, %v", c.name, c.v.CanSee(x), c.v.CanEdit(x), c.see, c.edit)
		}
		if got := has(st.VisibleSets(c.v)); got != c.see {
			t.Errorf("%s: listed %v, want %v", c.name, got, c.see)
		}
		if got := has(st.SetsWithPhoto(ps[0].ID, c.v)); got != c.see {
			t.Errorf("%s: listed with its photo %v, want %v", c.name, got, c.see)
		}
		if got := has(st.OwnSets(c.v)); got != c.adds {
			t.Errorf("%s: among the sets to add to %v, want %v", c.name, got, c.adds)
		}
	}
}

// The rebuild can't know which ids an old catalogue gave to sets deleted
// since (they were above the highest that is left), so it starts new ids
// well above: a page still open on such a set can't change a new one.
// It does so once: opening the catalogue again leaves the ids alone.
func TestSetIDsDeletedBeforeTheRebuildNotReused(t *testing.T) {
	for _, c := range []struct {
		name string
		rows string // the sets the old catalogue has left
		gone int64  // an id it gave out and deleted
	}{{"with sets left", `INSERT INTO sets (id, owner_id, name, created_at, updated_at, name_key) VALUES (1, 1, 'Kept', 1, 1, 'kept')`, 2},
		{"with none left", ``, 1}} {
		t.Run(c.name, func(t *testing.T) {
			path := filepath.Join(t.TempDir(), "s.db")
			st, err := Open(path)
			if err != nil {
				t.Fatal(err)
			}
			for _, q := range []string{`DROP TABLE set_photos`, `DROP TABLE sets`,
				`CREATE TABLE sets (id INTEGER PRIMARY KEY, owner_id INTEGER NOT NULL, name TEXT NOT NULL, shared INTEGER NOT NULL DEFAULT 0,
					created_at INTEGER NOT NULL, updated_at INTEGER NOT NULL, name_key TEXT NOT NULL DEFAULT '')`,
				`CREATE TABLE set_photos (set_id INTEGER NOT NULL REFERENCES sets(id) ON DELETE CASCADE, photo_id INTEGER NOT NULL REFERENCES photos(id) ON DELETE CASCADE,
					added_by INTEGER NOT NULL DEFAULT 0, added_at INTEGER NOT NULL, PRIMARY KEY (set_id, photo_id)) WITHOUT ROWID`,
				c.rows,
			} {
				if _, err := st.DB.Exec(q); err != nil {
					t.Fatal(q, err)
				}
			}
			st.Close()
			if st, err = Open(path); err != nil {
				t.Fatal(err)
			}
			a, err := st.CreateSet(1, "A")
			if err != nil {
				t.Fatal(err)
			}
			if a <= c.gone+100 {
				t.Fatalf("the first set after the rebuild got id %d: the old catalogue gave out %d, and more for all it knows", a, c.gone)
			}
			st.Close()
			if st, err = Open(path); err != nil {
				t.Fatal(err)
			}
			defer st.Close()
			if b, _ := st.CreateSet(1, "B"); b != a+1 {
				t.Fatalf("opened again, the next set got id %d after %d: the ids were moved again", b, a)
			}
		})
	}
}

// putInSet puts the photo in the set as the account by did at at.
func putInSet(t *testing.T, st *Store, set, by, at, photo int64) {
	t.Helper()
	if n, err := st.AddToSet(set, by, []int64{photo}); err != nil || n != 1 {
		t.Fatalf("%d %v", n, err)
	}
	if _, err := st.DB.Exec(`UPDATE set_photos SET added_at = ? WHERE set_id = ? AND photo_id = ?`, at, set, photo); err != nil {
		t.Fatal(err)
	}
}

// A place in a set passed to an identical photo when its own is pruned is
// as it was: put there by the same account, at the same time. In a set
// the identical photo is in already, its own place stands.
func TestSetPlacePassedToTwinIsAsItWas(t *testing.T) {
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
	picks, _ := st.CreateSet(0, "picks")
	both, _ := st.CreateSet(0, "both")
	putInSet(t, st, picks, 7, 1000, rs[0].Photo.ID)
	putInSet(t, st, both, 7, 1001, rs[0].Photo.ID)
	putInSet(t, st, both, 9, 2000, rs[1].Photo.ID)
	if _, err := st.Prune([]string{dir}, false, false); err != nil {
		t.Fatal(err)
	}
	if got := setPlaces(t, st, rs[0].Photo.ID); len(got) != 0 {
		t.Fatalf("the pruned photo is still in sets: %v", got)
	}
	if got, want := setPlaces(t, st, rs[1].Photo.ID), [][3]int64{{picks, 7, 1000}, {both, 9, 2000}}; !reflect.DeepEqual(got, want) {
		t.Fatalf("the identical photo's places in sets: %v, want %v (set, who put it there, when)", got, want)
	}
}

// A place in a set that a clean-up passes from a copy to the photo it
// copies is as it was: put there by the same account, at the same time. In
// a set the photo is in already, its own place stands.
func TestCleanupsPassSetPlacesAsTheyWere(t *testing.T) {
	st, err := Open(filepath.Join(t.TempDir(), "c.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer st.Close()
	mk := func(path string, hash uint64, at int64) *Result {
		return &Result{Photo: Photo{Path: path, Size: 1, MTime: 1, Fingerprint: path, PHash: hash, TakenAt: at,
			CameraModel: "Z 8", Version: SchemaVersion}}
	}
	lib := "/Users/sean/Pictures/Photos Library.photoslibrary"
	const u1 = "AAAA1111-0000-4000-8000-000000000001"
	orig := mk("/Shoots/Weddings.cocatalog/Originals/2024/IMG_1.NEF", 0xF0F0, 1_700_000_000)
	thumb := mk("/Shoots/Weddings.cocatalog/Cache/Thumbnails/IMG_1.jpg", 0xF0F0^0b111, 1_700_000_000)
	libOrig := mk(lib+"/originals/A/"+u1+".heic", 0x9999, 0)
	libCopy := mk(lib+"/resources/derivatives/A/"+u1+"_1_105_c.jpeg", 0x9999, 0)
	if err := st.Save([]*Result{orig, thumb, libOrig, libCopy}); err != nil {
		t.Fatal(err)
	}
	picks, _ := st.CreateSet(1, "Picks")
	both, _ := st.CreateSet(1, "Both")
	for _, c := range []struct{ copy, of *Result }{{thumb, orig}, {libCopy, libOrig}} {
		putInSet(t, st, picks, 7, 1000, c.copy.Photo.ID)
		putInSet(t, st, both, 7, 1001, c.copy.Photo.ID)
		putInSet(t, st, both, 9, 2000, c.of.Photo.ID)
	}
	if res, err := st.CleanPhotosLibraries(context.Background()); err != nil || res.Removed != 1 {
		t.Fatalf("%+v %v", res, err)
	}
	if res, err := st.CleanAppCaches(context.Background()); err != nil || res.Removed != 1 {
		t.Fatalf("%+v %v", res, err)
	}
	want := [][3]int64{{picks, 7, 1000}, {both, 9, 2000}}
	for _, c := range []struct {
		name string
		r    *Result
		want [][3]int64
	}{{"the cache copy's twin", orig, want}, {"the removed cache copy", thumb, nil},
		{"the library original", libOrig, want}, {"the removed library copy", libCopy, nil}} {
		if got := setPlaces(t, st, c.r.Photo.ID); !reflect.DeepEqual(got, c.want) {
			t.Errorf("%s: its places in sets %v, want %v (set, who put it there, when)", c.name, got, c.want)
		}
	}
}

// A set's page takes the Photos page's filters, so the keyword and words
// the files carry narrow a set too, and never reach outside it.
func TestSetFiltersByWhatFilesSay(t *testing.T) {
	st, ps := flagFixture(t, 4)
	alice := mustUser(t, st, "alice", RoleEditor)
	id, err := st.CreateSet(alice, "Rome")
	if err != nil {
		t.Fatal(err)
	}
	if _, err := st.AddToSet(id, alice, []int64{ps[0].ID, ps[1].ID}); err != nil {
		t.Fatal(err)
	}
	for i, m := range []*FileMeta{
		{Keywords: []string{"Forum"}, Caption: "morning light"},
		{Keywords: []string{"Tiber"}},
		{Keywords: []string{"Forum"}, Caption: "morning light"}, // not in the set
	} {
		if err := st.SetFileMeta(ps[i].ID, m); err != nil {
			t.Fatal(err)
		}
	}
	for _, c := range []struct {
		f    Filter
		want []int64
	}{
		{Filter{Set: id}, []int64{ps[0].ID, ps[1].ID}},
		{Filter{Set: id, Keyword: "forum"}, []int64{ps[0].ID}},
		{Filter{Set: id, Words: "morning"}, []int64{ps[0].ID}},
		{Filter{Set: id, Keyword: "tiber", Words: "morning"}, nil},
		{Filter{Keyword: "forum"}, []int64{ps[0].ID, ps[2].ID}},
	} {
		f := c.f
		f.Limit, f.Sort = 100, "path"
		got, _, err := st.Browse(f)
		if err != nil {
			t.Fatal(err)
		}
		ids := map[int64]bool{}
		for _, p := range got {
			ids[p.ID] = true
		}
		if len(ids) != len(c.want) {
			t.Fatalf("%+v: %d photos, want %d", c.f, len(ids), len(c.want))
		}
		for _, w := range c.want {
			if !ids[w] {
				t.Fatalf("%+v: photo %d is missing", c.f, w)
			}
		}
		if n, err := st.FilterCount(f); err != nil || n != len(c.want) {
			t.Fatalf("%+v: count %d, want %d (%v)", c.f, n, len(c.want), err)
		}
	}
}

// A deleted photo's record names the sets it was in by their ids, and a
// restore puts it back in the set of that id. So an id found there was given
// out, though its set may be gone since and its id far above every set left:
// the rebuild starts new ids above it too, or a set made since would get the
// restored photo. A record that can't be read stops nothing.
func TestSetIDsInDeletedPhotosRecordsNotReused(t *testing.T) {
	path := filepath.Join(t.TempDir(), "s.db")
	st, err := Open(path)
	if err != nil {
		t.Fatal(err)
	}
	const gone = 4321 // deleted before the rebuild, with a deleted photo once in it
	given, err := json.Marshal(Given{Sets: []GivenSet{{Set: 1, By: 7, At: 1}, {Set: gone, By: 7, At: 1}}})
	if err != nil {
		t.Fatal(err)
	}
	for _, q := range []string{`DROP TABLE set_photos`, `DROP TABLE sets`,
		`CREATE TABLE sets (id INTEGER PRIMARY KEY, owner_id INTEGER NOT NULL, name TEXT NOT NULL, shared INTEGER NOT NULL DEFAULT 0,
			created_at INTEGER NOT NULL, updated_at INTEGER NOT NULL, name_key TEXT NOT NULL DEFAULT '')`,
		`CREATE TABLE set_photos (set_id INTEGER NOT NULL REFERENCES sets(id) ON DELETE CASCADE, photo_id INTEGER NOT NULL REFERENCES photos(id) ON DELETE CASCADE,
			added_by INTEGER NOT NULL DEFAULT 0, added_at INTEGER NOT NULL, PRIMARY KEY (set_id, photo_id)) WITHOUT ROWID`,
		`INSERT INTO sets (id, owner_id, name, created_at, updated_at, name_key) VALUES (1, 1, 'Kept', 1, 1, 'kept')`,
		`INSERT INTO deleted_photos (fingerprint, size, mtime, path, deleted_path, given, deleted_at) VALUES ('f', 1, 1, '/p/a.jpg', '/del/a.jpg', '` + string(given) + `', 1)`,
		`INSERT INTO deleted_photos (fingerprint, size, mtime, path, deleted_path, given, deleted_at) VALUES ('g', 1, 1, '/p/b.jpg', '/del/b.jpg', 'not a record', 1)`,
	} {
		if _, err := st.DB.Exec(q); err != nil {
			t.Fatal(q, err)
		}
	}
	st.Close()
	if st, err = Open(path); err != nil {
		t.Fatal(err)
	}
	defer st.Close()
	a, err := st.CreateSet(1, "A")
	if err != nil {
		t.Fatal(err)
	}
	if a <= gone {
		t.Fatalf("the first set made after the rebuild is %d: a photo restored into set %d could land in it", a, gone)
	}
}
