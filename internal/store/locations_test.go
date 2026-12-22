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
