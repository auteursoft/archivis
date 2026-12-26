package main

import (
	"bytes"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"reflect"
	"sort"
	"strings"
	"testing"

	"github.com/auteursoft/archivis/internal/indexer"
	"github.com/auteursoft/archivis/internal/store"
)

// index without folders indexes the collections; with none recorded it
// says how to add them. --only takes one collection.
func TestIndexWithoutFolders(t *testing.T) {
	data := t.TempDir()
	g := &globals{data: data}
	if err := runIndex(g, nil); err == nil || !strings.Contains(err.Error(), "no collections yet") {
		t.Fatalf("no catalogue: %v", err)
	}
	if _, err := os.Stat(indexer.Layout{Dir: data}.DB()); err == nil {
		t.Fatal("a catalogue was created just to look")
	}
	g2, root, _ := flagsCatalogue(t)
	rs, err := recordedCollections(g2.data)
	if err != nil || len(rs) != 1 || rs[0] != root {
		t.Fatalf("collections: %v %v", rs, err)
	}
	if err := runIndex(g2, []string{"--only", filepath.Join(root, "elsewhere")}); err == nil || !strings.Contains(err.Error(), "is not a collection") {
		t.Fatalf("--only a folder that is not one: %v", err)
	}
	if err := runIndex(g2, []string{"--only", root, root}); err == nil || !strings.Contains(err.Error(), "--only takes one collection") {
		t.Fatalf("--only with folders: %v", err)
	}
	if c, err := recordedCollection(g2.data, root+string(filepath.Separator)); err != nil || c != root {
		t.Fatalf("%q %v", c, err)
	}
}

// roots relocate checks, can be a dry run, and re-points; roots add
// refuses a folder inside a collection.
// Stopping indexing a collection waits for an index run, which would record
// it again as it ends.
func TestRootsRemoveNotDuringAnIndex(t *testing.T) {
	g, root, _ := flagsCatalogue(t)
	unlock, err := indexer.LockIndex(g.data)
	if err != nil {
		t.Fatal(err)
	}
	if err := runRoots(g, []string{"remove", root}); !errors.Is(err, indexer.ErrIndexRunning) {
		t.Fatalf("during a run: %v", err)
	}
	unlock()
	withStore(t, g, func(st *store.Store) {
		if roots, _ := st.Roots(); len(roots) != 1 {
			t.Fatalf("removed during a run: %v", roots)
		}
	})
	if err := runRoots(g, []string{"remove", root}); err != nil {
		t.Fatal(err)
	}
	withStore(t, g, func(st *store.Store) {
		if roots, _ := st.Roots(); len(roots) != 0 {
			t.Fatalf("not removed: %v", roots)
		}
	})
}

// Adding a collection waits for an index run too, as setting a location
// does: the two are checked against each other, and a location set while
// a folder is being added could leave one inside the other.
func TestRootsAddNotDuringAnIndex(t *testing.T) {
	g, root, _ := flagsCatalogue(t)
	added := filepath.Join(filepath.Dir(root), "Archive2")
	os.MkdirAll(added, 0o755)
	unlock, err := indexer.LockIndex(g.data)
	if err != nil {
		t.Fatal(err)
	}
	err = runRoots(g, []string{"add", added})
	if !errors.Is(err, indexer.ErrIndexRunning) || !strings.Contains(err.Error(), "run it when the index has finished") {
		t.Fatalf("during a run: %v", err)
	}
	unlock()
	withStore(t, g, func(st *store.Store) {
		if roots, _ := st.Roots(); !reflect.DeepEqual(roots, []string{root}) {
			t.Fatalf("added during a run: %v", roots)
		}
	})
	if err := runRoots(g, []string{"add", added}); err != nil {
		t.Fatal(err)
	}
	withStore(t, g, func(st *store.Store) {
		if roots, _ := st.Roots(); !reflect.DeepEqual(roots, []string{root, added}) {
			t.Fatalf("not added: %v", roots)
		}
	})
}

func TestRootsRelocate(t *testing.T) {
	g, root, ids := flagsCatalogue(t)
	moved := filepath.Join(filepath.Dir(root), "Moved")
	if err := os.Rename(root, moved); err != nil {
		t.Fatal(err)
	}
	if err := runRoots(g, []string{"relocate", "--dry-run", root, moved}); err != nil {
		t.Fatal(err)
	}
	withStore(t, g, func(st *store.Store) {
		if ps, _ := st.Photos([]int64{ids["a.jpg"]}); ps[0].Path != filepath.Join(root, "a.jpg") {
			t.Fatal("a dry run moved the collection")
		}
	})
	if err := runRoots(g, []string{"relocate", root, moved}); err != nil {
		t.Fatal(err)
	}
	withStore(t, g, func(st *store.Store) {
		if ps, _ := st.Photos([]int64{ids["a.jpg"]}); ps[0].Path != filepath.Join(moved, "a.jpg") {
			t.Fatalf("catalogued at %s", ps[0].Path)
		}
		// only a sample was read: the next index reads each one, and does
		// not take it for unchanged by its size and date
		for _, name := range []string{"a.jpg", "b.jpg"} {
			if k, err := st.Lookup(filepath.Join(moved, name)); err != nil || k == nil || k.MTime != 0 {
				t.Fatalf("%s is not to be confirmed by the next index: %+v %v", name, k, err)
			}
		}
	})
	empty := filepath.Join(filepath.Dir(root), "Empty")
	os.MkdirAll(empty, 0o755)
	if err := runRoots(g, []string{"relocate", moved, empty}); err == nil || !strings.Contains(err.Error(), "only 0 of 2") {
		t.Fatalf("to a folder without the files: %v", err)
	}
	if err := runRoots(g, []string{"relocate", "--force", moved, empty}); err != nil {
		t.Fatal(err)
	}
	os.MkdirAll(filepath.Join(empty, "sub"), 0o755)
	if err := runRoots(g, []string{"add", filepath.Join(empty, "sub")}); err == nil || !strings.Contains(err.Error(), "one inside the other") {
		t.Fatalf("inside a collection: %v", err)
	}
	unlock, err := indexer.LockIndex(g.data)
	if err != nil {
		t.Fatal(err)
	}
	defer unlock()
	if err := runRoots(g, []string{"relocate", empty, moved}); err == nil || !strings.Contains(err.Error(), "already running") {
		t.Fatalf("during an index run: %v", err)
	}
}

// flags locations lists the locations, current and past; set-cold says
// when it re-points the same storage or keeps the one before; forget drops
// an empty past location.
func TestFlagsLocations(t *testing.T) {
	g, _, _ := flagsCatalogue(t)
	base, _ := filepath.EvalSymlinks(t.TempDir())
	cold, cold2 := filepath.Join(base, "cold"), filepath.Join(base, "cold2")
	os.MkdirAll(cold, 0o755)
	os.MkdirAll(cold2, 0o755)
	withStore(t, g, func(st *store.Store) {
		c, err := indexer.SetStorage(st, store.FlagSlow, cold, true)
		if err != nil {
			t.Fatal(err)
		}
		if got := storageChangeText("slow storage", c); got != "slow storage is "+cold {
			t.Fatalf("%q", got)
		}
		c, _ = indexer.SetStorage(st, store.FlagSlow, cold2, true)
		if got := storageChangeText("slow storage", c); !strings.Contains(got, cold+" stays known as one used before") {
			t.Fatalf("%q", got)
		}
		var out bytes.Buffer
		if err := flagsLocations(st, &out); err != nil {
			t.Fatal(err)
		}
		for _, want := range []string{cold2 + " (current", cold + " (used before; 0 photos"} {
			if !strings.Contains(out.String(), want) {
				t.Errorf("lacks %q:\n%s", want, out.String())
			}
		}
	})
	moved := filepath.Join(base, "remounted")
	os.Rename(cold, moved)
	withStore(t, g, func(st *store.Store) {
		c, err := indexer.SetStorage(st, store.FlagSlow, moved, true)
		if err != nil {
			t.Fatal(err)
		}
		if got := storageChangeText("slow storage", c); !strings.Contains(got, "the same storage as "+cold) {
			t.Fatalf("%q", got)
		}
	})
	if err := runFlags(g, []string{"forget", cold2}); err != nil {
		t.Fatal(err)
	}
	if err := runFlags(g, []string{"forget", moved}); err == nil {
		t.Fatal("forgot the current location")
	}
	if err := runFlags(g, []string{"forget", filepath.Join(base, "nope")}); err == nil || !strings.Contains(err.Error(), "not a location") {
		t.Fatalf("an unknown folder: %v", err)
	}
}

// A location set through a link is saved as the folder the link leads to:
// flags forget finds it by the link too, as it was set. One whose drive is
// not mounted is found by its path as listed.
func TestFlagsForgetThroughALink(t *testing.T) {
	g, _, _ := flagsCatalogue(t)
	base, _ := filepath.EvalSymlinks(t.TempDir())
	real, link := filepath.Join(base, "Volumes", "Cold"), filepath.Join(base, "cold")
	gone, now := filepath.Join(base, "cold2"), filepath.Join(base, "cold3")
	for _, d := range []string{real, gone, now} {
		os.MkdirAll(d, 0o755)
	}
	if err := os.Symlink(real, link); err != nil {
		t.Skipf("no links here: %v", err)
	}
	for _, d := range []string{link, gone, now} {
		if err := runFlags(g, []string{"set-cold", "--on-system-disk", d}); err != nil {
			t.Fatal(err)
		}
	}
	dirs := func() []string {
		var out []string
		withStore(t, g, func(st *store.Store) {
			ls, err := st.StorageLocations(store.FlagSlow)
			if err != nil {
				t.Fatal(err)
			}
			for _, l := range ls {
				out = append(out, l.Dir)
			}
		})
		sort.Strings(out)
		return out
	}
	if got := dirs(); !reflect.DeepEqual(got, []string{real, gone, now}) {
		t.Fatalf("locations: %v", got)
	}
	if err := runFlags(g, []string{"forget", link}); err != nil {
		t.Fatalf("forgetting a location by the link it was set through: %v", err)
	}
	// its drive not mounted: nothing is there to follow
	if err := os.RemoveAll(gone); err != nil {
		t.Fatal(err)
	}
	if err := runFlags(g, []string{"forget", gone}); err != nil {
		t.Fatalf("forgetting a location that is not there now: %v", err)
	}
	if got := dirs(); !reflect.DeepEqual(got, []string{now}) {
		t.Fatalf("locations left: %v", got)
	}
}

// Index now runs index --only COLLECTION with no other options: it
// catalogues what the last run without --only did, by the options that
// run recorded (--exclude, --min-bytes), and no folder that run excluded.
// An option given with --only counts for that run, and nothing a run with
// --only was given is recorded.
func TestIndexOnlyUsesTheLastRunsOptions(t *testing.T) {
	old := loadEngines
	loadEngines = func(*globals, need, int) (*indexer.Engines, error) { return &indexer.Engines{}, nil }
	t.Cleanup(func() { loadEngines = old })
	jpg, err := os.ReadFile(filepath.Join("..", "..", "internal", "imageio", "testdata", "coffee.jpg"))
	if err != nil {
		t.Fatal(err)
	}
	data := t.TempDir()
	t.Setenv("ARCHIVIS_DATA", data)
	base, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	root := filepath.Join(base, "Archive1")
	keep, excluded, small := filepath.Join(root, "a.jpg"), filepath.Join(root, "Lightroom Backups", "b.jpg"), filepath.Join(root, "small.jpg")
	os.MkdirAll(filepath.Dir(excluded), 0o755)
	big := append(bytes.Clone(jpg), make([]byte, 100<<10)...) // over the job's --min-bytes
	for p, b := range map[string][]byte{keep: big, excluded: append(bytes.Clone(big), 'b'), small: jpg} {
		if err := os.WriteFile(p, b, 0o644); err != nil {
			t.Fatal(err)
		}
	}
	if int64(len(jpg)) < 4096 || len(jpg) >= len(big) {
		t.Fatalf("the test image is %d bytes: not between the default --min-bytes and the job's", len(jpg))
	}
	g := &globals{data: data}
	catalogued := func() []string {
		t.Helper()
		var got []string
		withStore(t, g, func(st *store.Store) {
			for _, p := range []string{keep, excluded, small} {
				if k, err := st.Lookup(p); err != nil {
					t.Fatal(err)
				} else if k != nil {
					got = append(got, filepath.Base(p))
				}
			}
		})
		return got
	}
	// the nightly job
	job := []string{"--exclude", "Lightroom Backups", "--min-bytes", fmt.Sprint(len(big)), "--no-match", root}
	if err := runIndex(g, job); err != nil {
		t.Fatal(err)
	}
	if got := catalogued(); !reflect.DeepEqual(got, []string{"a.jpg"}) {
		t.Fatalf("the job catalogued %v", got)
	}
	var recorded string
	withStore(t, g, func(st *store.Store) { recorded = st.GetMeta(store.MetaIndexOptions) })
	// Index now
	if err := runIndex(g, []string{"--only", root}); err != nil {
		t.Fatal(err)
	}
	if got := catalogued(); !reflect.DeepEqual(got, []string{"a.jpg"}) {
		t.Fatalf("index --only catalogued %v: what the job excludes, or skips for its size, was catalogued", got)
	}
	// an option given with --only counts, for that run; the others stay the job's
	if err := runIndex(g, []string{"--only", root, "--min-bytes", "4096"}); err != nil {
		t.Fatal(err)
	}
	if got := catalogued(); !reflect.DeepEqual(got, []string{"a.jpg", "small.jpg"}) {
		t.Fatalf("index --only --min-bytes 4096 catalogued %v", got)
	}
	withStore(t, g, func(st *store.Store) {
		if now := st.GetMeta(store.MetaIndexOptions); now != recorded || recorded == "" {
			t.Fatalf("a run with --only recorded its options: %q, was %q", now, recorded)
		}
	})
	if err := runIndex(g, []string{"--only", root, "--exclude", "nothing here"}); err != nil {
		t.Fatal(err)
	}
	if got := catalogued(); !reflect.DeepEqual(got, []string{"a.jpg", "b.jpg", "small.jpg"}) {
		t.Fatalf("index --only --exclude (another) catalogued %v", got)
	}
}

// Each option not given with --only is the last run's; one given stays.
func TestIndexOptionsFill(t *testing.T) {
	last := indexOptions{Exclude: []string{"Lightroom Backups", "*.tmp"}, MinBytes: 100000, NoFaces: true}
	o := indexOptions{MinBytes: 4096}
	used := o.fill(last, nil)
	if !reflect.DeepEqual(o, last) {
		t.Fatalf("nothing given: %+v", o)
	}
	if got := strings.Join(used, " "); got != `--exclude "Lightroom Backups" --exclude "*.tmp" --min-bytes 100000 --no-faces` {
		t.Fatalf("said: %s", got)
	}
	o = indexOptions{Exclude: []string{"raw"}, MinBytes: 4096, NoMatch: true}
	o.fill(last, map[string]bool{"exclude": true, "min-bytes": true, "no-faces": true, "no-match": true})
	if !reflect.DeepEqual(o, indexOptions{Exclude: []string{"raw"}, MinBytes: 4096, NoMatch: true}) {
		t.Fatalf("all given: %+v", o)
	}
}

// index --only looks its collection up before it takes the index lock. One
// the Storage page stops indexing in between (it can't once the run holds
// the lock) is not recorded again by the run, and is not indexed.
func TestIndexOnlyDoesNotAddBackACollectionRemoved(t *testing.T) {
	g, root, _ := flagsCatalogue(t)
	// removed once the run has looked it up: here as the engines load, the
	// first step after that a test can stand in
	old := loadEngines
	loadEngines = func(*globals, need, int) (*indexer.Engines, error) {
		withStore(t, g, func(st *store.Store) {
			if ok, err := st.RemoveRoot(root); err != nil || !ok {
				t.Errorf("removing the collection: %v %v", ok, err)
			}
		})
		return &indexer.Engines{}, nil
	}
	t.Cleanup(func() { loadEngines = old })
	err := runIndex(g, []string{"--only", root})
	withStore(t, g, func(st *store.Store) {
		if roots, _ := st.Roots(); len(roots) != 0 {
			t.Errorf("the run recorded the collection again: %v", roots)
		}
	})
	if err == nil || !strings.Contains(err.Error(), "no longer a collection") {
		t.Fatalf("the run went on with a folder that is no longer a collection: %v", err)
	}
}

// A run whose collections are all on drives not mounted ends before it
// takes the index lock. A collection the Storage page stops indexing once
// the run has looked it up is not recorded again by it, with --only or
// without folders: only folders given to a run are recorded then.
func TestIndexOfflineDoesNotAddBackACollectionRemoved(t *testing.T) {
	for _, c := range []struct {
		name string
		args func(root string) []string
	}{
		{"--only", func(root string) []string { return []string{"--only", root} }},
		{"without folders", func(string) []string { return nil }},
	} {
		t.Run(c.name, func(t *testing.T) {
			g, root, _ := flagsCatalogue(t)
			if err := os.RemoveAll(root); err != nil { // its drive is not mounted
				t.Fatal(err)
			}
			// removed once the run has looked it up: here as it looks at
			// its folders, the first step after that a test can stand in
			old := folderProblem
			folderProblem = func(dir string) string {
				withStore(t, g, func(st *store.Store) {
					if ok, err := st.RemoveRoot(root); err != nil || !ok {
						t.Errorf("removing the collection: %v %v", ok, err)
					}
				})
				return old(dir)
			}
			t.Cleanup(func() { folderProblem = old })
			err := runIndex(g, c.args(root))
			if err == nil || !strings.Contains(err.Error(), "none of the folders to index exist") {
				t.Fatalf("a run with its drive not mounted: %v", err)
			}
			withStore(t, g, func(st *store.Store) {
				if roots, _ := st.Roots(); len(roots) != 0 {
					t.Errorf("the run recorded the collection again: %v", roots)
				}
			})
		})
	}
}

// An empty folder name on a command line (an unset variable in a job, say)
// is refused: it is not the folder the command runs in.
func TestNoFolderIsNotTheWorkingDirectory(t *testing.T) {
	old := loadEngines
	loadEngines = func(*globals, need, int) (*indexer.Engines, error) { return &indexer.Engines{}, nil }
	t.Cleanup(func() { loadEngines = old })
	g, root, _ := flagsCatalogue(t)
	cwd := filepath.Join(filepath.Dir(root), "cwd")
	past := filepath.Join(filepath.Dir(root), "past")
	for _, d := range []string{cwd, past} {
		os.MkdirAll(d, 0o755)
	}
	t.Chdir(past)
	// a delete location used before, to run "flags forget" in
	for _, d := range []string{past, filepath.Join(filepath.Dir(root), "trash")} {
		os.MkdirAll(d, 0o755)
		if err := runFlags(g, []string{"set-delete", "--on-system-disk", d}); err != nil {
			t.Fatal(err)
		}
	}
	if err := runFlags(g, []string{"forget", ""}); err == nil {
		t.Error("flags forget with an empty folder name was accepted")
	}
	withStore(t, g, func(st *store.Store) {
		if ls, _ := st.StorageLocations(0); len(ls) != 2 {
			t.Errorf("flags forget: the location in the working directory was forgotten: %+v", ls)
		}
	})
	t.Chdir(cwd)
	here, err := os.Getwd() // as the program would record it
	if err != nil {
		t.Fatal(err)
	}
	for _, c := range []struct {
		name string
		is   bool // the working directory is a collection
		run  func() error
	}{
		{"index", false, func() error { return runIndex(g, []string{"--no-match", root, ""}) }},
		{"index, alone", false, func() error { return runIndex(g, []string{""}) }},
		{"roots add", false, func() error { return runRoots(g, []string{"add", ""}) }},
		{"roots remove", true, func() error { return runRoots(g, []string{"remove", ""}) }},
		{"roots name", true, func() error { return runRoots(g, []string{"name", "", "Here"}) }},
		{"roots relocate", false, func() error { return runRoots(g, []string{"relocate", root, ""}) }},
		{"flags set-cold", false, func() error { return runFlags(g, []string{"set-cold", "--on-system-disk", ""}) }},
		{"flags set-delete", false, func() error { return runFlags(g, []string{"set-delete", "--on-system-disk", ""}) }},
		{"prune", true, func() error { return runPrune(g, []string{"--all-missing", ""}) }},
	} {
		want := []string{root}
		if c.is {
			want = []string{root, here}
			sort.Strings(want)
			withStore(t, g, func(st *store.Store) {
				st.RecordRoots([]string{here})
				// a photo catalogued there whose file is gone: prune's to remove
				st.Save([]*store.Result{{Photo: store.Photo{Path: filepath.Join(here, "gone.jpg"), Size: 1, MTime: 1, Fingerprint: "g", Version: store.SchemaVersion}}})
			})
		}
		if err := c.run(); err == nil {
			t.Errorf("%s with an empty folder name was accepted", c.name)
		}
		withStore(t, g, func(st *store.Store) {
			roots, _ := st.Roots()
			names, _ := st.AlbumNames()
			if !reflect.DeepEqual(roots, want) || len(names) != 0 {
				t.Errorf("%s: collections %v (want %v), names %v", c.name, roots, want, names)
			}
			if c.is {
				if k, _ := st.Lookup(filepath.Join(here, "gone.jpg")); k == nil {
					t.Errorf("%s: a photo catalogued in the working directory was pruned", c.name)
				}
			}
			if st.FlagDir(store.FlagSlow) != "" || st.FlagDir(store.FlagDelete) == here {
				t.Errorf("%s: a location was set in the working directory", c.name)
			}
			st.RemoveRoot(here)
			st.SetAlbumName(here, "")
			st.DB.Exec(`DELETE FROM photos WHERE path = ?`, filepath.Join(here, "gone.jpg"))
		})
		if ms, _ := filepath.Glob(filepath.Join(cwd, ".archivis-*")); len(ms) != 0 {
			t.Errorf("%s: the working directory was given a marker", c.name)
		}
	}
}

// A run without folders looks the collections up before it takes the index
// lock, too. One the Storage page (or roots remove) stops indexing in
// between is not indexed, and the run does not record it again: such a run
// follows the list of collections, and records nothing.
func TestIndexWithoutFoldersDoesNotAddBackACollectionRemoved(t *testing.T) {
	g, root, _ := flagsCatalogue(t)
	old := loadEngines
	loadEngines = func(*globals, need, int) (*indexer.Engines, error) {
		withStore(t, g, func(st *store.Store) {
			if ok, err := st.RemoveRoot(root); err != nil || !ok {
				t.Errorf("removing the collection: %v %v", ok, err)
			}
		})
		return &indexer.Engines{}, nil
	}
	t.Cleanup(func() { loadEngines = old })
	err := runIndex(g, nil)
	withStore(t, g, func(st *store.Store) {
		if roots, _ := st.Roots(); len(roots) != 0 {
			t.Errorf("the run recorded the collection again: %v", roots)
		}
	})
	if err == nil || !strings.Contains(err.Error(), "no longer") {
		t.Fatalf("the run went on with a folder that is no longer a collection: %v", err)
	}
}

// What is left of a run's collections once the list is read again under
// the lock: those still listed, in their order; one added since waits for
// the next run.
func TestStillCollections(t *testing.T) {
	for _, c := range []struct{ had, now, want []string }{
		{[]string{"/a", "/b"}, []string{"/a", "/b"}, []string{"/a", "/b"}},
		{[]string{"/a", "/b"}, []string{"/b", "/c"}, []string{"/b"}},
		{[]string{"/a"}, nil, nil},
	} {
		if got := stillCollections(c.had, c.now); !reflect.DeepEqual(got, c.want) {
			t.Errorf("%v of %v: %v, want %v", c.had, c.now, got, c.want)
		}
	}
}

// roots add is the first command on a new data folder: it makes the
// folder, as an index run does, before it takes the lock kept in it.
func TestRootsAddOnANewDataFolder(t *testing.T) {
	data := filepath.Join(t.TempDir(), "new", "archivis")
	root := filepath.Join(t.TempDir(), "Archive1")
	if err := os.MkdirAll(root, 0o755); err != nil {
		t.Fatal(err)
	}
	t.Setenv("ARCHIVIS_DATA", data)
	g := &globals{data: data}
	if err := runRoots(g, []string{"add", root}); err != nil {
		t.Fatalf("roots add on a new data folder: %v", err)
	}
	if g.data != data {
		t.Fatalf("the command ran on %s, not on %s", g.data, data)
	}
	withStore(t, g, func(st *store.Store) {
		if roots, _ := st.Roots(); len(roots) != 1 {
			t.Fatalf("collections: %v", roots)
		}
	})
}

// Setting a storage location on a new data folder makes the folder too,
// before it takes the lock kept in it.
func TestFlagsSetOnANewDataFolder(t *testing.T) {
	data := filepath.Join(t.TempDir(), "new", "archivis")
	cold := filepath.Join(t.TempDir(), "cold")
	if err := os.MkdirAll(cold, 0o755); err != nil {
		t.Fatal(err)
	}
	t.Setenv("ARCHIVIS_DATA", data)
	g := &globals{data: data}
	if err := runFlags(g, []string{"set-cold", "--on-system-disk", cold}); err != nil {
		t.Fatalf("flags set-cold on a new data folder: %v", err)
	}
	if g.data != data {
		t.Fatalf("the command ran on %s, not on %s", g.data, data)
	}
	withStore(t, g, func(st *store.Store) {
		if st.FlagDir(store.FlagSlow) == "" {
			t.Fatal("no slow storage set")
		}
	})
}
