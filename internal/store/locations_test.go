package store

import (
	"errors"
	"fmt"
	"path/filepath"
	"reflect"
	"sort"
	"strings"
	"testing"
)

// pathStore is a catalogue holding photos at the given paths.
func pathStore(t *testing.T, paths ...string) *Store {
	t.Helper()
	st, err := Open(filepath.Join(t.TempDir(), "p.db"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { st.Close() })
	var rs []*Result
	for i, p := range paths {
		fp := fmt.Sprintf("fp%d", i)
		rs = append(rs, &Result{Photo: Photo{Path: p, Size: int64(10 + i), MTime: 1, Fingerprint: fp, Version: SchemaVersion}})
	}
	if err := st.Save(rs); err != nil {
		t.Fatal(err)
	}
	return st
}

func allPaths(t *testing.T, st *Store) []string {
	t.Helper()
	ps, err := st.strings(`SELECT path FROM photos ORDER BY path`)
	if err != nil {
		t.Fatal(err)
	}
	return ps
}

// Each kind has one current location; setting another folder keeps the one
// before as a past location, whose photos are still in slow storage;
// setting a folder already known updates it; the zero value unsets.
func TestStorageLocations(t *testing.T) {
	st := pathStore(t, "/cold/a/1.jpg", "/cold2/b/2.jpg", "/pics/3.jpg")
	if err := st.SetFlagLocation(FlagSlow, FlagLocation{Dir: "/cold", Token: "t1"}); err != nil {
		t.Fatal(err)
	}
	if err := st.SetFlagLocation(FlagDelete, FlagLocation{Dir: "/trash", Token: "t2", SystemDisk: true}); err != nil {
		t.Fatal(err)
	}
	if err := st.SetFlagLocation(FlagSlow, FlagLocation{Dir: "/cold2", Token: "t3"}); err != nil {
		t.Fatal(err)
	}
	if got := st.FlagLocation(FlagSlow); got != (FlagLocation{Dir: "/cold2", Token: "t3"}) {
		t.Fatalf("current slow storage: %+v", got)
	}
	ls, err := st.StorageLocations(FlagSlow)
	if err != nil || len(ls) != 2 || !ls[0].Current || ls[0].Dir != "/cold2" || ls[1].Current || ls[1].Dir != "/cold" || ls[1].RetiredAt == 0 {
		t.Fatalf("slow-storage locations: %+v %v", ls, err)
	}
	for p, want := range map[string]bool{"/cold/a/1.jpg": true, "/cold2/b/2.jpg": true, "/pics/3.jpg": false, "/cold3/x.jpg": false, "/trash/y.jpg": false} {
		if st.InSlowStorage(p) != want {
			t.Errorf("InSlowStorage(%s) = %v", p, !want)
		}
	}
	// back to a known folder, with a new marker: the same location, current
	if err := st.SetFlagLocation(FlagSlow, FlagLocation{Dir: "/cold", Token: "t4", SystemDisk: true}); err != nil {
		t.Fatal(err)
	}
	ls, _ = st.StorageLocations(FlagSlow)
	if len(ls) != 2 || ls[0].Dir != "/cold" || ls[0].Token != "t4" || !ls[0].SystemDisk || ls[0].RetiredAt != 0 || ls[1].Current {
		t.Fatalf("after going back: %+v", ls)
	}
	if dirs, _ := st.StorageDirs(); !reflect.DeepEqual(dirs, []string{"/cold", "/cold2", "/trash"}) {
		t.Fatalf("dirs: %v", dirs)
	}
	if err := st.SetFlagLocation(FlagDelete, FlagLocation{}); err != nil || st.FlagDir(FlagDelete) != "" {
		t.Fatalf("unset: %v %q", err, st.FlagDir(FlagDelete))
	}
	if ls, _ := st.StorageLocations(FlagDelete); len(ls) != 1 || ls[0].Current {
		t.Fatalf("an unset location is kept as one used before: %+v", ls)
	}
	if all, _ := st.StorageLocations(0); len(all) != 3 {
		t.Fatalf("all: %+v", all)
	}
}

// Locations saved by earlier versions (in meta) become the current ones,
// once.
func TestMigrateFlagLocations(t *testing.T) {
	file := filepath.Join(t.TempDir(), "m.db")
	st, err := Open(file)
	if err != nil {
		t.Fatal(err)
	}
	for k, v := range map[string]string{"flags_cold_dir": "/cold", "flags_cold_token": "abc", "flags_cold_system": "1", "flags_delete_dir": "/trash", "flags_delete_token": "def"} {
		st.SetMeta(k, v)
	}
	st.Close()
	for i := 0; i < 2; i++ {
		st, err = Open(file)
		if err != nil {
			t.Fatal(err)
		}
		if got := st.FlagLocation(FlagSlow); got != (FlagLocation{Dir: "/cold", Token: "abc", SystemDisk: true}) {
			t.Fatalf("open %d: slow storage %+v", i, got)
		}
		if got := st.FlagLocation(FlagDelete); got != (FlagLocation{Dir: "/trash", Token: "def"}) {
			t.Fatalf("open %d: delete %+v", i, got)
		}
		if ls, _ := st.StorageLocations(0); len(ls) != 2 {
			t.Fatalf("open %d: %+v", i, ls)
		}
		if st.GetMeta("flags_cold_dir") != "" {
			t.Fatal("the old keys stay")
		}
		st.Close()
	}
}

// RelocatePrefix moves everything below a folder, and nothing beside it
// (a sibling sharing the name's start), refuses to land on photos already
// catalogued, and marks Albums for working out again.
func TestRelocatePrefix(t *testing.T) {
	st := pathStore(t, "/vol/pics/a.jpg", "/vol/pics/2024/été/b.jpg", "/vol/pics2/c.jpg", "/vol/picsx.jpg", "/other/d.jpg")
	for _, r := range []string{"/vol/pics", "/vol/pics2"} { // as given: RecordRoots would make them absolute for this system
		st.DB.Exec(`INSERT INTO roots (path, added_at) VALUES (?, 1)`, r)
	}
	st.SetAlbumName("/vol/pics", "Archive")
	st.RecordError("/vol/pics/bad.jpg", 1, 1, "broken")
	st.StartMove(1, FlagSlow, "/vol/pics/a.jpg", "/cold/pics/a.jpg")
	dirty := st.GetMeta("folders_dirty")
	n, err := st.RelocatePrefix("/vol/pics/", "/mnt/new")
	if err != nil || n != 2 {
		t.Fatalf("relocated %d: %v", n, err)
	}
	want := []string{"/mnt/new/2024/été/b.jpg", "/mnt/new/a.jpg", "/other/d.jpg", "/vol/pics2/c.jpg", "/vol/picsx.jpg"}
	if got := allPaths(t, st); !reflect.DeepEqual(got, want) {
		t.Fatalf("paths: %v", got)
	}
	roots, _ := st.Roots()
	sort.Strings(roots)
	if !reflect.DeepEqual(roots, []string{"/mnt/new", "/vol/pics2"}) {
		t.Fatalf("roots: %v", roots)
	}
	if names, _ := st.AlbumNames(); names["/mnt/new"] != "Archive" {
		t.Fatalf("the name stays with the collection: %v", names)
	}
	if ok, _ := st.ErrorFor("/mnt/new/bad.jpg", 1, 1); !ok {
		t.Fatal("the failed file was not re-pointed")
	}
	if ms, _ := st.MovesStarted(); len(ms) != 1 || ms[0].From != "/mnt/new/a.jpg" || ms[0].To != "/cold/pics/a.jpg" {
		t.Fatalf("move notes: %+v", ms)
	}
	if st.GetMeta("folders_dirty") == dirty {
		t.Fatal("Albums was not marked for working out again")
	}
	// onto photos already there
	if _, err := st.RelocatePrefix("/vol/pics2", "/other"); !errors.Is(err, ErrPathsTaken) {
		t.Fatalf("onto catalogued photos: %v", err)
	}
	for _, bad := range [][2]string{{"/mnt/new", "/mnt/new/sub"}, {"/mnt/new", "/mnt"}, {"/", "/x"}, {"/mnt/new", ""}} {
		if _, err := st.RelocatePrefix(bad[0], bad[1]); err == nil {
			t.Errorf("%q -> %q was accepted", bad[0], bad[1])
		}
	}
	if got := allPaths(t, st); !reflect.DeepEqual(got, want) {
		t.Fatalf("a refused relocation changed paths: %v", got)
	}
}

// Windows paths: either separator below the folder.
func TestRelocatePrefixWindowsPaths(t *testing.T) {
	st := pathStore(t, `D:\Photos\a.jpg`, `D:\Photos/b.jpg`, `D:\Photos2\c.jpg`)
	if n, err := st.RelocatePrefix(`D:\Photos`, `E:\Archive`); err != nil || n != 2 {
		t.Fatalf("%d %v", n, err)
	}
	if got := allPaths(t, st); !reflect.DeepEqual(got, []string{`D:\Photos2\c.jpg`, `E:\Archive/b.jpg`, `E:\Archive\a.jpg`}) {
		t.Fatalf("paths: %v", got)
	}
}

// A location re-pointed to where its files now are takes its photos along
// and becomes current; a past location is forgotten only once empty.
func TestRelocateAndForgetStorage(t *testing.T) {
	st := pathStore(t, "/cold/A/1.jpg", "/cold/A/2.jpg", "/pics/3.jpg")
	st.SetFlagLocation(FlagSlow, FlagLocation{Dir: "/cold", Token: "t1"})
	st.SetFlagLocation(FlagSlow, FlagLocation{Dir: "/cold2", Token: "t2"})
	ls, _ := st.StorageLocations(FlagSlow)
	old := ls[1]
	if err := st.ForgetStorageLocation(old.ID); err == nil {
		t.Fatal("forgot a location holding photos")
	}
	if err := st.ForgetStorageLocation(ls[0].ID); err == nil {
		t.Fatal("forgot the current location")
	}
	n, err := st.RelocateStorage(old.ID, "/Volumes/Big/cold", true)
	if err != nil || n != 2 {
		t.Fatalf("%d %v", n, err)
	}
	if got := st.FlagLocation(FlagSlow); got != (FlagLocation{Dir: "/Volumes/Big/cold", Token: "t1", SystemDisk: true}) {
		t.Fatalf("current: %+v", got)
	}
	if got := allPaths(t, st); !reflect.DeepEqual(got, []string{"/Volumes/Big/cold/A/1.jpg", "/Volumes/Big/cold/A/2.jpg", "/pics/3.jpg"}) {
		t.Fatalf("paths: %v", got)
	}
	if c, _ := st.CountUnder("/Volumes/Big/cold"); c != 2 {
		t.Fatalf("count: %d", c)
	}
	// /cold2 is now a past location, empty
	ls, _ = st.StorageLocations(FlagSlow)
	if len(ls) != 2 || ls[1].Dir != "/cold2" {
		t.Fatalf("%+v", ls)
	}
	if err := st.ForgetStorageLocation(ls[1].ID); err != nil {
		t.Fatal(err)
	}
	if ls, _ := st.StorageLocations(FlagSlow); len(ls) != 1 {
		t.Fatalf("after forgetting: %+v", ls)
	}
}

// A past location taken over for the other kind is one location, of that
// kind and current; one in use, or slow storage still holding catalogued
// photos, is not taken over.
func TestTakeOverStorage(t *testing.T) {
	st := pathStore(t, "/cold/A/1.jpg", "/pics/3.jpg")
	st.SetFlagLocation(FlagSlow, FlagLocation{Dir: "/cold", Token: "c1"})
	st.SetFlagLocation(FlagDelete, FlagLocation{Dir: "/trash", Token: "t1"})
	ds, _ := st.StorageLocations(FlagDelete)
	trash := ds[0]
	if err := st.TakeOverStorage(trash.ID, FlagSlow, "/trash", true); err == nil {
		t.Fatal("took over the delete location in use")
	}
	st.SetFlagLocation(FlagDelete, FlagLocation{Dir: "/trash2", Token: "t2"})
	if err := st.TakeOverStorage(trash.ID, FlagDelete, "/trash", true); err == nil {
		t.Fatal("took over a location for the kind it has")
	}
	// a slow-storage location already at that folder gives way: one
	// folder, one location
	st.SetFlagLocation(FlagSlow, FlagLocation{Dir: "/trash", Token: "x"})
	st.SetFlagLocation(FlagSlow, FlagLocation{Dir: "/cold", Token: "c1"})
	if err := st.TakeOverStorage(trash.ID, FlagSlow, "/trash", true); err != nil {
		t.Fatal(err)
	}
	if got := st.FlagLocation(FlagSlow); got != (FlagLocation{Dir: "/trash", Token: "t1", SystemDisk: true}) {
		t.Fatalf("slow storage now: %+v", got)
	}
	ss, _ := st.StorageLocations(FlagSlow)
	if len(ss) != 2 || ss[0].ID != trash.ID || !ss[0].Current || ss[1].Dir != "/cold" || ss[1].Current {
		t.Fatalf("slow storage: %+v", ss)
	}
	if ds, _ := st.StorageLocations(FlagDelete); len(ds) != 1 || ds[0].Dir != "/trash2" || !ds[0].Current {
		t.Fatalf("delete: %+v", ds)
	}
	// /cold, a past slow-storage location with a photo catalogued in it,
	// can't become the delete location
	cold := ss[1]
	if err := st.TakeOverStorage(cold.ID, FlagDelete, "/cold", false); err == nil || !strings.Contains(err.Error(), "catalogued") {
		t.Fatalf("slow storage holding photos taken over: %v", err)
	}
	if !st.InSlowStorage("/cold/A/1.jpg") || st.FlagDir(FlagDelete) != "/trash2" {
		t.Fatal("refused, yet changed")
	}
	// nor while a stopped move to slow storage may have left a file in it
	if _, err := st.DB.Exec(`DELETE FROM photos WHERE path = '/cold/A/1.jpg'`); err != nil {
		t.Fatal(err)
	}
	if err := st.StartMove(photoAt(t, st, "/pics/3.jpg"), FlagSlow, "/pics/3.jpg", "/cold/pics/3.jpg"); err != nil {
		t.Fatal(err)
	}
	if err := st.TakeOverStorage(cold.ID, FlagDelete, "/cold", false); err == nil || !strings.Contains(err.Error(), "stopped") {
		t.Fatalf("slow storage a stopped move was to taken over: %v", err)
	}
	if err := st.EndMove(photoAt(t, st, "/pics/3.jpg")); err != nil {
		t.Fatal(err)
	}
	// emptied of catalogued photos, it can
	if err := st.TakeOverStorage(cold.ID, FlagDelete, "/cold", false); err != nil {
		t.Fatal(err)
	}
	if got := st.FlagLocation(FlagDelete); got != (FlagLocation{Dir: "/cold", Token: "c1"}) {
		t.Fatalf("delete now: %+v", got)
	}
}

// A location found where its drive is now, set again there or (one used
// before) taken over there for the other kind, takes with it the moves to
// it that were cut short: each is noted where its file may be now. Where
// the photo is catalogued does not change, and a move to another location
// stays as it is.
func TestStorageElsewhereTakesItsStoppedMoves(t *testing.T) {
	st := pathStore(t, "/pics/1.jpg", "/pics/2.jpg")
	st.SetFlagLocation(FlagDelete, FlagLocation{Dir: "/trash", Token: "t1"})
	ds, _ := st.StorageLocations(FlagDelete)
	trash := ds[0]
	if err := st.StartMove(photoAt(t, st, "/pics/1.jpg"), FlagDelete, "/pics/1.jpg", "/trash/pics/1.jpg"); err != nil {
		t.Fatal(err)
	}
	st.SetFlagLocation(FlagDelete, FlagLocation{Dir: "/trash2", Token: "t2"})
	if err := st.StartMove(photoAt(t, st, "/pics/2.jpg"), FlagDelete, "/pics/2.jpg", "/trash2/pics/2.jpg"); err != nil {
		t.Fatal(err)
	}
	noted := func(to1, to2 string) {
		t.Helper()
		ms, err := st.MovesStarted()
		want := []MoveStarted{
			{Photo: photoAt(t, st, "/pics/1.jpg"), Kind: FlagDelete, From: "/pics/1.jpg", To: to1, Token: "t1"},
			{Photo: photoAt(t, st, "/pics/2.jpg"), Kind: FlagDelete, From: "/pics/2.jpg", To: to2, Token: "t2"},
		}
		if err != nil || !reflect.DeepEqual(ms, want) {
			t.Fatalf("moves noted: %+v %v, want %+v", ms, err, want)
		}
	}
	// the one in use, set again where it is mounted now
	ds, _ = st.StorageLocations(FlagDelete)
	if _, err := st.RelocateStorage(ds[0].ID, "/mnt/trash2", false); err != nil {
		t.Fatal(err)
	}
	noted("/trash/pics/1.jpg", "/mnt/trash2/pics/2.jpg")
	// the one used before, taken over as slow storage where it is now
	if err := st.TakeOverStorage(trash.ID, FlagSlow, "/mnt/trash", false); err != nil {
		t.Fatal(err)
	}
	noted("/mnt/trash/pics/1.jpg", "/mnt/trash2/pics/2.jpg")
}

// CountUnder and SampleUnder see the photos below a folder only.
func TestCountAndSampleUnder(t *testing.T) {
	st := pathStore(t, "/a/1.jpg", "/a/b/2.jpg", "/a2/3.jpg", "/ab.jpg")
	if n, _ := st.CountUnder("/a"); n != 2 {
		t.Fatalf("count: %d", n)
	}
	if n, _ := st.CountUnder("/"); n != 4 {
		t.Fatalf("count below /: %d", n)
	}
	s, err := st.SampleUnder("/a/", 10)
	if err != nil || len(s) != 2 {
		t.Fatalf("%v %v", s, err)
	}
	if s, _ := st.SampleUnder("/", 3); len(s) != 3 {
		t.Fatalf("sample of 3: %v", s)
	}
}

// A collection typed with composed letters finds photos whose paths macOS
// stored decomposed, and the other way round.
func TestRelocatePrefixEitherSpelling(t *testing.T) {
	composed, decomposed := "/Volumes/Caf\u00e9", "/Volumes/Cafe\u0301"
	st := pathStore(t, decomposed+"/a.jpg", composed+"/b.jpg")
	if n, _ := st.CountUnder(composed); n != 2 {
		t.Fatalf("count: %d", n)
	}
	if n, err := st.RelocatePrefix(composed, "/Volumes/New"); err != nil || n != 2 {
		t.Fatalf("%d %v", n, err)
	}
	if got := allPaths(t, st); !reflect.DeepEqual(got, []string{"/Volumes/New/a.jpg", "/Volumes/New/b.jpg"}) {
		t.Fatalf("paths: %v", got)
	}
}

// photoAt is the id of the photo catalogued at path.
func photoAt(t *testing.T, st *Store, path string) int64 {
	t.Helper()
	k, err := st.Lookup(path)
	if err != nil || k == nil {
		t.Fatalf("no photo at %s: %v", path, err)
	}
	return k.ID
}

// relocatedFrom is where a photo to be confirmed was relocated from, with
// its date there (ok false: it is not waiting to be confirmed).
func relocatedFrom(t *testing.T, st *Store, id int64) (old string, mtime int64, ok bool) {
	t.Helper()
	err := st.DB.QueryRow(`SELECT old_path, old_mtime FROM photo_relocated WHERE photo_id = ?`, id).Scan(&old, &mtime)
	return old, mtime, err == nil
}

// A relocated photo is left to be confirmed, with where it was and its date
// there noted; relocated again first, it keeps what was noted; relocated
// back, it is as it was. Photos beside the folder are not touched.
func TestRelocatePrefixNotesWhereFrom(t *testing.T) {
	st := pathStore(t, "/vol/pics/a.jpg", "/vol/pics/2024/b.jpg", "/other/d.jpg")
	st.DB.Exec(`UPDATE photos SET mtime = 100 + id`)
	if _, err := st.RelocatePrefix("/vol/pics", "/mnt/new"); err != nil {
		t.Fatal(err)
	}
	k, err := st.Lookup("/mnt/new/a.jpg")
	if err != nil || k == nil || !k.Unconfirmed || k.MTime != 0 {
		t.Fatalf("relocated: %+v %v", k, err)
	}
	if old, mtime, ok := relocatedFrom(t, st, k.ID); !ok || old != "/vol/pics/a.jpg" || mtime != 100+k.ID {
		t.Fatalf("noted: %q %d %v", old, mtime, ok)
	}
	if d, _ := st.Lookup("/other/d.jpg"); d == nil || d.Unconfirmed || d.MTime != 100+d.ID {
		t.Fatalf("a photo beside the folder: %+v", d)
	}
	if _, err := st.RelocatePrefix("/mnt/new", "/mnt/newer"); err != nil {
		t.Fatal(err)
	}
	if old, mtime, ok := relocatedFrom(t, st, k.ID); !ok || old != "/vol/pics/a.jpg" || mtime != 100+k.ID {
		t.Fatalf("relocated twice, noted: %q %d %v", old, mtime, ok)
	}
	if _, err := st.RelocatePrefix("/mnt/newer", "/vol/pics"); err != nil {
		t.Fatal(err)
	}
	for _, p := range []string{"/vol/pics/a.jpg", "/vol/pics/2024/b.jpg"} {
		if b, _ := st.Lookup(p); b == nil || b.Unconfirmed || b.MTime != 100+b.ID {
			t.Fatalf("%s, relocated back, is not as it was: %+v", p, b)
		}
	}
}

// A relocated photo that is not the file at its new path goes back where
// it was, as it was, with the note of a move; where another photo is
// catalogued now, or where from was never noted, it stays to be confirmed,
// without its flags or the note of a move.
func TestReturnRelocated(t *testing.T) {
	st := pathStore(t, "/vol/pics/a.jpg", "/vol/pics/b.jpg", "/vol/pics/c.jpg")
	st.DB.Exec(`UPDATE photos SET mtime = 100 + id`)
	id := map[string]int64{}
	for _, n := range []string{"a", "b", "c"} {
		k, _ := st.Lookup("/vol/pics/" + n + ".jpg")
		id[n] = k.ID
		if err := st.SetFlag(0, k.ID, FlagDelete); err != nil {
			t.Fatal(err)
		}
		if err := st.SetStar(0, k.ID, true); err != nil {
			t.Fatal(err)
		}
		st.StartMove(k.ID, FlagDelete, "/vol/pics/"+n+".jpg", "/trash/pics/"+n+".jpg")
	}
	if _, err := st.RelocatePrefix("/vol/pics", "/mnt/new"); err != nil {
		t.Fatal(err)
	}
	// b's old path is catalogued again; where c was is not known
	savePaths(t, st, map[string]float64{"/vol/pics/b.jpg": 1})
	st.DB.Exec(`UPDATE photo_relocated SET old_path = '' WHERE photo_id = ?`, id["c"])
	dirty := st.GetMeta("folders_dirty")

	r, err := st.ReturnRelocated(id["a"])
	if err != nil || r != (Returned{At: "/mnt/new/a.jpg", Back: "/vol/pics/a.jpg"}) {
		t.Fatalf("a: %+v %v", r, err)
	}
	if k, _ := st.Lookup("/vol/pics/a.jpg"); k == nil || k.ID != id["a"] || k.Unconfirmed || k.MTime != 100+k.ID {
		t.Fatalf("a is not back as it was: %+v", k)
	}
	if st.GetMeta("folders_dirty") == dirty {
		t.Fatal("Albums was not marked for working out again")
	}
	r, err = st.ReturnRelocated(id["b"])
	if err != nil || r != (Returned{At: "/mnt/new/b.jpg", Taken: "/vol/pics/b.jpg"}) {
		t.Fatalf("b: %+v %v", r, err)
	}
	r, err = st.ReturnRelocated(id["c"])
	if err != nil || r != (Returned{At: "/mnt/new/c.jpg"}) {
		t.Fatalf("c: %+v %v", r, err)
	}
	for _, n := range []string{"b", "c"} {
		if k, _ := st.Lookup("/mnt/new/" + n + ".jpg"); k == nil || k.ID != id[n] || !k.Unconfirmed {
			t.Fatalf("%s did not stay, to be confirmed: %+v", n, k)
		}
	}
	flags, _ := st.Flags(0, []int64{id["a"], id["b"], id["c"]})
	if !reflect.DeepEqual(flags, map[int64]int{id["a"]: FlagDelete}) {
		t.Fatalf("flags: %v, want only a's kept", flags)
	}
	if stars, _ := st.Starred(0, []int64{id["a"], id["b"], id["c"]}); len(stars) != 3 {
		t.Fatalf("stars: %v, want all kept", stars)
	}
	ms, _ := st.MovesStarted()
	if len(ms) != 1 || ms[0].Photo != id["a"] || ms[0].From != "/vol/pics/a.jpg" || ms[0].To != "/trash/pics/a.jpg" {
		t.Fatalf("move notes: %+v, want a's alone, from where it is again", ms)
	}
	// one that is not waiting to be confirmed is left alone
	if _, err := st.ReturnRelocated(id["a"]); err == nil {
		t.Fatal("a photo not relocated was returned")
	}
}

// Save never replaces a relocated photo still to be confirmed with other
// content (nor passes its hand-named faces on to it); its own content
// confirms it. A file found by its content at another path does too.
func TestSaveNeverReplacesAnUnconfirmedPhoto(t *testing.T) {
	st := pathStore(t, "/vol/pics/a.jpg", "/vol/pics/b.jpg")
	a, _ := st.Lookup("/vol/pics/a.jpg")
	who, err := st.EnsurePerson("Ada")
	if err != nil {
		t.Fatal(err)
	}
	if _, err := st.DB.Exec(`INSERT INTO faces (photo_id, ordinal, x1, y1, x2, y2, embedding, person_id, person_source) VALUES (?, 0, 0.1, 0.1, 0.5, 0.5, x'00', ?, 'manual')`, a.ID, who); err != nil {
		t.Fatal(err)
	}
	if _, err := st.RelocatePrefix("/vol/pics", "/mnt/new"); err != nil {
		t.Fatal(err)
	}
	other := &Result{Photo: Photo{Path: "/mnt/new/a.jpg", Size: a.Size, MTime: 5, Fingerprint: "another", Version: SchemaVersion},
		Faces: []Face{{X1: 0.1, Y1: 0.1, X2: 0.5, Y2: 0.5, Embedding: []byte{0}}}}
	if err := st.Save([]*Result{other}); !errors.Is(err, ErrUnconfirmed) {
		t.Fatalf("other content saved over a photo to be confirmed: %v", err)
	}
	if other.Faces[0].PersonID.Valid {
		t.Fatal("the hand-given name passed to the other picture's face")
	}
	if k, _ := st.Lookup("/mnt/new/a.jpg"); k == nil || k.ID != a.ID || k.Fingerprint != a.Fingerprint || !k.Unconfirmed {
		t.Fatalf("the photo changed: %+v", k)
	}
	same := &Result{Photo: Photo{Path: "/mnt/new/a.jpg", Size: a.Size, MTime: 5, Fingerprint: a.Fingerprint, Version: SchemaVersion}}
	if err := st.Save([]*Result{same}); err != nil {
		t.Fatal(err)
	}
	if k, _ := st.Lookup("/mnt/new/a.jpg"); k == nil || k.ID != a.ID || k.Unconfirmed || k.MTime != 5 {
		t.Fatalf("its own content did not confirm it: %+v", k)
	}
	b, _ := st.Lookup("/mnt/new/b.jpg")
	if err := st.MovePath(b.ID, "/mnt/new/renamed.jpg", 7); err != nil {
		t.Fatal(err)
	}
	if k, _ := st.Lookup("/mnt/new/renamed.jpg"); k == nil || k.ID != b.ID || k.Unconfirmed {
		t.Fatalf("found by its content elsewhere, it is still to be confirmed: %+v", k)
	}
}

// A catalogue from before relocated photos were noted (every catalogue a
// released version made) can hold photos whose files are dated 1970, a
// date of 0. Opening it does not take them for relocated photos still to
// be confirmed: a date says nothing of where a photo came from, and such
// a photo would lose its flags when its file changed, and never be pruned.
func TestOpenDoesNotTakeADateOfZeroForARelocation(t *testing.T) {
	file := filepath.Join(t.TempDir(), "old.db")
	st, err := Open(file)
	if err != nil {
		t.Fatal(err)
	}
	savePaths(t, st, map[string]float64{"/mnt/new/a.jpg": 1, "/mnt/new/b.jpg": 1})
	for _, q := range []string{`UPDATE photos SET mtime = 0 WHERE path = '/mnt/new/a.jpg'`, `DROP TABLE photo_relocated`} {
		if _, err := st.DB.Exec(q); err != nil {
			t.Fatal(err)
		}
	}
	st.Close()
	for i := 0; i < 2; i++ {
		st, err = Open(file)
		if err != nil {
			t.Fatal(err)
		}
		a, _ := st.Lookup("/mnt/new/a.jpg")
		b, _ := st.Lookup("/mnt/new/b.jpg")
		if a == nil || a.Unconfirmed || b == nil || b.Unconfirmed {
			t.Fatalf("open %d: a %+v, b %+v", i, a, b)
		}
		var n int
		if err := st.DB.QueryRow(`SELECT COUNT(*) FROM photo_relocated`).Scan(&n); err != nil || n != 0 {
			t.Fatalf("open %d: %d photos noted as relocated, %v", i, n, err)
		}
		st.Close()
	}
}

// A folder holds a photo only if one is catalogued in it, not below it.
func TestHoldsPhoto(t *testing.T) {
	st := pathStore(t, "/pics/2024/trip/a.jpg", "/pics/b.jpg", "/top.jpg", `D:\Photos\2024\c.jpg`, `D:\Photos/d.jpg`, `/odd/back\slash.jpg`)
	for dir, want := range map[string]bool{
		"/pics/2024/trip": true, "/pics/2024": false, "/pics": true, "/pics/": true, "/": true, "/pic": false,
		"/pics/2024/trip/sub": false, "/odd": true,
		`D:\Photos\2024`: true, `D:\Photos`: true, `D:`: false, `D:\Photo`: false,
	} {
		if got, err := st.HoldsPhoto(dir); err != nil || got != want {
			t.Errorf("HoldsPhoto(%q) = %v, %v; want %v", dir, got, err, want)
		}
	}
}

// A location used before is not forgotten while a deleted photo's file is
// recorded in it, a deleted photo would be restored into it, or a move cut
// short was to or from it: a restore, or the next run, goes by the
// location, and by where its drive is mounted when it is set again.
func TestForgetStorageKeepsWhatRestoresNeed(t *testing.T) {
	st := pathStore(t, "/pics/1.jpg", "/pics/2.jpg")
	for _, l := range []struct {
		kind       int
		dir, token string
	}{{FlagDelete, "/trash", "t1"}, {FlagDelete, "/trash2", "t2"}, {FlagSlow, "/cold", "c1"}, {FlagSlow, "/cold2", "c2"}} {
		if err := st.SetFlagLocation(l.kind, FlagLocation{Dir: l.dir, Token: l.token}); err != nil {
			t.Fatal(err)
		}
	}
	past := func(kind int) StorageLocation {
		t.Helper()
		ls, err := st.StorageLocations(kind)
		if err != nil || len(ls) != 2 || ls[1].Current {
			t.Fatalf("locations: %+v %v", ls, err)
		}
		return ls[1]
	}
	exec := func(q string, args ...any) {
		t.Helper()
		if _, err := st.DB.Exec(q, args...); err != nil {
			t.Fatal(err)
		}
	}
	held := func(dir string, want int) {
		t.Helper()
		if n, err := st.HeldUnder(dir); err != nil || n != want {
			t.Fatalf("held in %s: %d %v, want %d", dir, n, err, want)
		}
	}
	trash, cold := past(FlagDelete), past(FlagSlow)
	if trash.Dir != "/trash" || cold.Dir != "/cold" {
		t.Fatalf("past locations: %s %s", trash.Dir, cold.Dir)
	}
	held("/trash", 0)

	// a deleted photo's file is in the delete location used before
	exec(`INSERT INTO deleted_photos (id, fingerprint, size, mtime, path, deleted_path, given, deleted_at)
		VALUES (1, 'f1', 1, 1, '/pics/gone.jpg', '/trash/gone.jpg', '{}', 1)`)
	held("/trash", 1)
	held("/trash2", 0)
	held("/tras", 0)
	if err := st.ForgetStorageLocation(trash.ID); err == nil {
		t.Fatal("forgot a location a deleted photo's file is in")
	}
	// moved back, awaiting the index: its file is no longer there
	exec(`UPDATE deleted_photos SET moved_back_at = 5 WHERE id = 1`)
	held("/trash", 0)
	// its file gone, or the photo restored: nothing to find there
	exec(`UPDATE deleted_photos SET moved_back_at = 0, gone_at = 5 WHERE id = 1`)
	held("/trash", 0)
	exec(`UPDATE deleted_photos SET gone_at = 0, restored_at = 5 WHERE id = 1`)
	held("/trash", 0)

	// one deleted from slow storage goes back there when restored
	exec(`INSERT INTO deleted_photos (id, fingerprint, size, mtime, path, deleted_path, given, deleted_at, moved_from)
		VALUES (2, 'f2', 1, 1, '/pics/old.jpg', '/trash2/old.jpg', '{}', 1, '/cold/old.jpg')`)
	held("/cold", 1)
	if err := st.ForgetStorageLocation(cold.ID); err == nil {
		t.Fatal("forgot slow storage a deleted photo goes back to")
	}
	exec(`UPDATE deleted_photos SET moved_back_at = 5 WHERE id = 2`) // back in /cold, until the index sees it
	held("/cold", 1)
	exec(`UPDATE deleted_photos SET restored_at = 6 WHERE id = 2`)
	held("/cold", 0)

	// a move cut short: to the location, or from it
	var id int64
	if err := st.DB.QueryRow(`SELECT id FROM photos WHERE path = '/pics/1.jpg'`).Scan(&id); err != nil {
		t.Fatal(err)
	}
	exec(`INSERT INTO flag_moving (photo_id, kind, from_path, to_path, at) VALUES (?, ?, '/pics/1.jpg', '/trash/1.jpg', 1)`, id, FlagDelete)
	held("/trash", 1)
	if err := st.ForgetStorageLocation(trash.ID); err == nil {
		t.Fatal("forgot a location a move cut short was going to")
	}
	exec(`UPDATE flag_moving SET from_path = '/cold/1.jpg', to_path = '/trash2/1.jpg'`)
	held("/trash", 0)
	held("/cold", 1)
	if err := st.ForgetStorageLocation(cold.ID); err == nil {
		t.Fatal("forgot a location a move cut short was from")
	}
	exec(`DELETE FROM flag_moving`)

	// with nothing left to find in them, both are forgotten
	for _, l := range []StorageLocation{trash, cold} {
		if err := st.ForgetStorageLocation(l.ID); err != nil {
			t.Fatalf("forgetting %s: %v", l.Dir, err)
		}
	}
}

// Taking a location over where it now is re-points what is recorded of
// its files. A folder inside it, or holding it, is not somewhere it can
// have moved to: refused, with nothing re-pointed.
func TestTakeOverStorageRefusesANestedFolder(t *testing.T) {
	st := pathStore(t, "/pics/1.jpg")
	st.SetFlagLocation(FlagDelete, FlagLocation{Dir: "/outer/trash", Token: "t1"})
	st.SetFlagLocation(FlagDelete, FlagLocation{Dir: "/trash2", Token: "t2"})
	ls, _ := st.StorageLocations(FlagDelete)
	if len(ls) != 2 || ls[1].Dir != "/outer/trash" || ls[1].Current {
		t.Fatalf("locations: %+v", ls)
	}
	if _, err := st.DB.Exec(`INSERT INTO deleted_photos (fingerprint, size, mtime, path, deleted_path, given, deleted_at)
		VALUES ('f1', 1, 1, '/pics/gone.jpg', '/outer/trash/gone.jpg', '{}', 1)`); err != nil {
		t.Fatal(err)
	}
	for _, dir := range []string{"/outer/trash/sub", "/outer", "/"} {
		if err := st.TakeOverStorage(ls[1].ID, FlagSlow, dir, false); err == nil {
			t.Errorf("taken over at %s", dir)
		}
		var at string
		if err := st.DB.QueryRow(`SELECT deleted_path FROM deleted_photos`).Scan(&at); err != nil || at != "/outer/trash/gone.jpg" {
			t.Fatalf("at %s: the deleted photo's file is recorded at %s (%v)", dir, at, err)
		}
		if after, _ := st.StorageLocations(FlagDelete); !reflect.DeepEqual(after, ls) {
			t.Fatalf("at %s: the locations changed: %+v", dir, after)
		}
	}
	// where it is, and elsewhere, as before
	if err := st.TakeOverStorage(ls[1].ID, FlagSlow, "/mnt/cold", false); err != nil {
		t.Fatal(err)
	}
	var at string
	if err := st.DB.QueryRow(`SELECT deleted_path FROM deleted_photos`).Scan(&at); err != nil || at != "/mnt/cold/gone.jpg" {
		t.Fatalf("moved elsewhere: recorded at %s (%v)", at, err)
	}
}
