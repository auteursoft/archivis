package indexer

import (
	"errors"
	"os"
	"path/filepath"
	"reflect"
	"runtime"
	"strings"
	"testing"

	"github.com/auteursoft/archivis/internal/store"
)

// A collection must be a folder apart from the other collections, the
// storage locations (current or past) and the data folder.
func TestAddCollection(t *testing.T) {
	f := newFlagMoveFixture(t, map[string]string{"a.jpg": "aaa"})
	base := filepath.Dir(f.root)
	data := filepath.Join(base, "data")
	newOne := filepath.Join(base, "Archive2")
	for _, d := range []string{data, newOne, filepath.Join(base, "old-cold"), filepath.Join(f.root, "sub")} {
		os.MkdirAll(d, 0o755)
	}
	// a past slow-storage location
	if _, err := SetFlagDir(f.st, store.FlagSlow, filepath.Join(base, "old-cold"), true); err != nil {
		t.Fatal(err)
	}
	if _, err := SetFlagDir(f.st, store.FlagSlow, f.cold, true); err != nil {
		t.Fatal(err)
	}
	for name, c := range map[string]struct {
		dir  string
		want string
	}{
		"missing":               {filepath.Join(base, "nope"), "no such file"},
		"a file":                {filepath.Join(f.root, "a.jpg"), "not a folder"},
		"already one":           {f.root, "already a collection"},
		"inside one":            {filepath.Join(f.root, "sub"), "one inside the other"},
		"holding one":           {base, "one inside the other"},
		"inside slow storage":   {f.cold, "storage location"},
		"a past location":       {filepath.Join(base, "old-cold"), "storage location"},
		"the data folder":       {data, "data folder"},
		"the top of a disk":     {string(filepath.Separator), "top of a disk"},
		"no folder":             {"  ", "no folder"},
		"inside the delete one": {f.trash, "storage location"},
	} {
		_, err := AddCollection(f.st, c.dir, data, true)
		if c.want == "no such file" && errors.Is(err, os.ErrNotExist) { // worded otherwise on Windows
			continue
		}
		if err == nil || !strings.Contains(err.Error(), c.want) {
			t.Errorf("%s (%s): %v, want %q", name, c.dir, err, c.want)
		}
	}
	got, err := AddCollection(f.st, newOne+string(filepath.Separator), data, true)
	if err != nil || got != newOne {
		t.Fatalf("%q %v", got, err)
	}
	roots, _ := f.st.Roots()
	if !reflect.DeepEqual(roots, []string{f.root, newOne}) {
		t.Fatalf("roots: %v", roots)
	}
	// a drive not mounted now, from the command line
	if got, err := AddCollection(f.st, filepath.Join(base, "Offline"), data, false); err != nil || got != filepath.Join(base, "Offline") {
		t.Fatalf("offline: %q %v", got, err)
	}
}

// A folder that is not there now (a drive not mounted, added from the
// command line) is checked by where it will be: below a link into a
// collection, a storage location or the data folder, it would be inside
// that once it is there, and is refused. So is a folder that would hold a
// collection that is not there now, recorded through a link.
func TestAddCollectionChecksAMissingFolderByTheFoldersAboveIt(t *testing.T) {
	f := newFlagMoveFixture(t, map[string]string{"a.jpg": "aaa"})
	base := filepath.Dir(f.root)
	data, plain := filepath.Join(base, "data"), filepath.Join(base, "plain")
	for _, d := range []string{data, plain, filepath.Join(f.root, "sub")} {
		os.MkdirAll(d, 0o755)
	}
	links := map[string]string{"to-collection": filepath.Join(f.root, "sub"), "to-cold": f.cold, "to-data": data, "to-plain": plain}
	for name, to := range links {
		if err := os.Symlink(to, filepath.Join(base, name)); err != nil {
			t.Skipf("no links here: %v", err)
		}
	}
	for name, c := range map[string]struct {
		dir  string
		want string
	}{
		"below a link into a collection":    {filepath.Join(base, "to-collection", "new"), "one inside the other"},
		"deeper below it":                   {filepath.Join(base, "to-collection", "new", "2025"), "one inside the other"},
		"below a link into slow storage":    {filepath.Join(base, "to-cold", "new"), "storage location"},
		"below a link into the data folder": {filepath.Join(base, "to-data", "new"), "data folder"},
	} {
		got, err := AddCollection(f.st, c.dir, data, false)
		if err == nil || !strings.Contains(err.Error(), c.want) {
			t.Errorf("%s (%s): %q %v, want %q", name, c.dir, got, err, c.want)
		}
	}
	if roots, _ := f.st.Roots(); !reflect.DeepEqual(roots, []string{f.root}) {
		t.Fatalf("recorded as a collection: %v", roots)
	}
	// a folder not there below a link to a folder apart from them all is
	// a collection, as one below a plain folder is
	offline := filepath.Join(base, "to-plain", "Offline")
	if got, err := AddCollection(f.st, offline, data, false); err != nil || got != offline {
		t.Fatalf("below a link to a folder apart: %q %v", got, err)
	}
	// and what would hold it where the link leads is refused: the
	// collection is not there to be followed, the link above it is
	if got, err := AddCollection(f.st, plain, data, true); err == nil || !strings.Contains(err.Error(), "one inside the other") {
		t.Errorf("a folder holding a collection not there now, recorded through a link: %q %v", got, err)
	}
}

// A link to the top of a disk is the top of a disk: as a collection, the
// indexer would walk the whole system through it. It is refused for what it
// leads to, whichever disk the data folder is on.
func TestAddCollectionRefusesALinkToTheTopOfADisk(t *testing.T) {
	base := realTempDir(t)
	st, err := store.Open(filepath.Join(base, "c.db"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { st.Close() })
	link := filepath.Join(base, "photos")
	if err := os.Symlink(filepath.VolumeName(base)+string(filepath.Separator), link); err != nil {
		t.Skipf("no links here: %v", err)
	}
	data := filepath.Join(base, "data")
	os.MkdirAll(data, 0o755)
	for name, dataDir := range map[string]string{"the data folder on another disk": "", "the data folder on that disk": data} {
		got, err := AddCollection(st, link, dataDir, true)
		if err == nil || !strings.Contains(err.Error(), "top of a disk") {
			t.Errorf("%s: a link to the top of a disk as a collection: %q %v, want it refused as the top of a disk", name, got, err)
		}
	}
	if roots, _ := st.Roots(); len(roots) != 0 {
		t.Fatalf("recorded as a collection: %v", roots)
	}
	// a link to a folder is a collection as before
	photos := filepath.Join(base, "Archive")
	os.MkdirAll(photos, 0o755)
	linked := filepath.Join(base, "linked")
	if err := os.Symlink(photos, linked); err != nil {
		t.Fatal(err)
	}
	if got, err := AddCollection(st, linked, data, true); err != nil || got != linked {
		t.Fatalf("a link to a folder: %q %v", got, err)
	}
}

// Relocating a collection: the new folder must hold its files (a sample is
// checked, unless forced) and no catalogued photos; then every photo is
// re-pointed, with what was given it.
func TestRelocateCollection(t *testing.T) {
	f := newFlagMoveFixture(t, map[string]string{"a.jpg": "aaa", "2024/b.jpg": "bbbb", "2024/c.jpg": "ccccc"})
	f.flag("a.jpg", store.FlagKeep)
	base := filepath.Dir(f.root)
	moved := filepath.Join(base, "NewDrive", "Archive1")
	os.MkdirAll(filepath.Dir(moved), 0o755)
	if err := os.Rename(f.root, moved); err != nil {
		t.Fatal(err)
	}
	p, err := PlanRelocation(f.st, f.root, moved, "")
	if err != nil {
		t.Fatal(err)
	}
	if p.Photos != 3 || p.Sampled != 3 || p.Found != 3 || p.Taken != 0 || p.Problem(false) != nil {
		t.Fatalf("plan: %+v %v", p, p.Problem(false))
	}
	n, err := RelocateCollection(f.st, f.root, moved, "", false)
	if err != nil || n != 3 {
		t.Fatalf("%d %v", n, err)
	}
	for rel, id := range f.ids {
		if got := f.path(id); got != filepath.Join(moved, filepath.FromSlash(rel)) {
			t.Errorf("%s is catalogued at %s", rel, got)
		}
	}
	if fl, _ := f.st.Flags(0, []int64{f.ids["a.jpg"]}); fl[f.ids["a.jpg"]] != store.FlagKeep {
		t.Fatalf("the flag did not follow: %v", fl)
	}
	if roots, _ := f.st.Roots(); !reflect.DeepEqual(roots, []string{moved}) {
		t.Fatalf("roots: %v", roots)
	}
	// the files are not at the new folder: refused unless forced
	empty := filepath.Join(base, "Empty")
	os.MkdirAll(empty, 0o755)
	p, err = PlanRelocation(f.st, moved, empty, "")
	if err != nil || p.Found != 0 || len(p.Missing) != 3 {
		t.Fatalf("plan: %+v %v", p, err)
	}
	if _, err := RelocateCollection(f.st, moved, empty, "", false); err == nil || !strings.Contains(err.Error(), "only 0 of 3") {
		t.Fatalf("an empty folder: %v", err)
	}
	if f.path(f.ids["a.jpg"]) != filepath.Join(moved, "a.jpg") {
		t.Fatal("a refused relocation changed paths")
	}
	if n, err := RelocateCollection(f.st, moved, empty, "", true); err != nil || n != 3 {
		t.Fatalf("forced: %d %v", n, err)
	}
	// not a collection; onto another collection; a missing folder
	if _, err := PlanRelocation(f.st, moved, empty, ""); err == nil || !strings.Contains(err.Error(), "not a collection") {
		t.Fatalf("not a collection: %v", err)
	}
	other := filepath.Join(base, "Other")
	os.MkdirAll(other, 0o755)
	f.st.RecordRoots([]string{other})
	if _, err := PlanRelocation(f.st, empty, other, ""); err == nil || !strings.Contains(err.Error(), "already a collection") {
		t.Fatalf("onto another collection: %v", err)
	}
	if _, err := PlanRelocation(f.st, empty, filepath.Join(base, "nope"), ""); err == nil {
		t.Fatal("a missing folder was accepted")
	}
}

// A slow-storage drive mounted elsewhere (its marker with it) is the same
// location: setting it re-points the location and the photos in it.
func TestSetStorageRepointsTheSameStorage(t *testing.T) {
	f := newFlagMoveFixture(t, map[string]string{"a.jpg": "aaa", "b.jpg": "bbbb"})
	f.flag("a.jpg", store.FlagSlow)
	if a := f.apply(FlagApplyOptions{}); len(a.Slow) != 1 {
		t.Fatalf("%+v", a)
	}
	remounted := filepath.Join(filepath.Dir(f.cold), "Volumes", "ColdDrive")
	os.MkdirAll(filepath.Dir(remounted), 0o755)
	if err := os.Rename(f.cold, remounted); err != nil {
		t.Fatal(err)
	}
	if err := FlagDirProblem(f.st, f.st.FlagLocation(store.FlagSlow)); err == nil {
		t.Fatal("the old path still checks out")
	}
	token := f.st.FlagLocation(store.FlagSlow).Token
	c, err := SetStorage(f.st, store.FlagSlow, remounted, true)
	if err != nil {
		t.Fatal(err)
	}
	if !c.Relocated || c.From != f.cold || c.Photos != 1 || c.Previous != "" || c.Dir != remounted {
		t.Fatalf("%+v", c)
	}
	loc := f.st.FlagLocation(store.FlagSlow)
	if loc.Dir != remounted || loc.Token != token || FlagDirProblem(f.st, loc) != nil {
		t.Fatalf("%+v %v", loc, FlagDirProblem(f.st, loc))
	}
	want := filepath.Join(remounted, "Archive1", "a.jpg")
	if got := f.path(f.ids["a.jpg"]); got != want || !exists(got) || !f.st.InSlowStorage(got) {
		t.Fatalf("catalogued at %s, want %s", got, want)
	}
	if ls, _ := f.st.StorageLocations(store.FlagSlow); len(ls) != 1 {
		t.Fatalf("still one location: %+v", ls)
	}
	// and moves go there now
	f.flag("b.jpg", store.FlagSlow)
	if a := f.apply(FlagApplyOptions{}); len(a.Slow) != 1 || !exists(filepath.Join(remounted, "Archive1", "b.jpg")) {
		t.Fatalf("%+v", a)
	}
	// the delete location's marker is not this kind's
	if _, err := SetStorage(f.st, store.FlagSlow, f.trash, true); err == nil || !strings.Contains(err.Error(), "marker of the delete location") {
		t.Fatalf("another kind's marker: %v", err)
	}
}

// A new folder (a new drive) becomes where moves go; the location before
// stays known, its photos where they are and still in slow storage, and
// one of them flagged for deletion keeps its layout.
func TestSetStorageSwitchesToANewFolder(t *testing.T) {
	f := newFlagMoveFixture(t, map[string]string{"a.jpg": "aaa", "b.jpg": "bbbb"})
	f.flag("a.jpg", store.FlagSlow)
	f.apply(FlagApplyOptions{})
	inOld := filepath.Join(f.cold, "Archive1", "a.jpg")
	fresh := filepath.Join(filepath.Dir(f.cold), "cold2")
	os.MkdirAll(fresh, 0o755)
	c, err := SetStorage(f.st, store.FlagSlow, fresh, true)
	if err != nil {
		t.Fatal(err)
	}
	if c.Relocated || c.Previous != f.cold || c.Dir != fresh {
		t.Fatalf("%+v", c)
	}
	if f.path(f.ids["a.jpg"]) != inOld || !f.st.InSlowStorage(inOld) {
		t.Fatal("the photo in the location before moved, or lost its badge")
	}
	ls, _ := f.st.StorageLocations(store.FlagSlow)
	if len(ls) != 2 || ls[0].Dir != fresh || !ls[0].Current || ls[1].Dir != f.cold || ls[1].Current {
		t.Fatalf("%+v", ls)
	}
	f.flag("b.jpg", store.FlagSlow)
	if a := f.apply(FlagApplyOptions{}); len(a.Slow) != 1 || !exists(filepath.Join(fresh, "Archive1", "b.jpg")) {
		t.Fatalf("%+v", a)
	}
	f.flag("a.jpg", store.FlagDelete)
	if a := f.apply(FlagApplyOptions{}); len(a.Deleted) != 1 || !exists(filepath.Join(f.trash, "Archive1", "a.jpg")) {
		t.Fatalf("deleting from the location before: %+v", a)
	}
	// a folder inside a location used before is refused
	inside := filepath.Join(f.cold, "more")
	os.MkdirAll(inside, 0o755)
	if _, err := SetStorage(f.st, store.FlagSlow, inside, true); err == nil || !strings.Contains(err.Error(), "used before") {
		t.Fatalf("inside a past location: %v", err)
	}
	// back to the first drive: its marker makes it the same location again
	c, err = SetStorage(f.st, store.FlagSlow, f.cold, true)
	if err != nil || c.Relocated || c.Previous != fresh || f.st.FlagDir(store.FlagSlow) != f.cold {
		t.Fatalf("back: %+v %v", c, err)
	}
	if ls, _ := f.st.StorageLocations(store.FlagSlow); len(ls) != 2 {
		t.Fatalf("back: %+v", ls)
	}
}

// A folder that was the delete location, and is no longer, can become slow
// storage (and the other way round): it is the same storage, taken over
// with its marker, one location and not two; while it is still the other
// kind's current location it is refused.
func TestSetStorageTakesOverAPastLocationOfTheOtherKind(t *testing.T) {
	f := newFlagMoveFixture(t, map[string]string{"a.jpg": "aaa"})
	trash := f.st.FlagLocation(store.FlagDelete)
	if _, err := SetStorage(f.st, store.FlagSlow, f.trash, true); err == nil || !strings.Contains(err.Error(), "marker of the delete location") {
		t.Fatalf("the delete location in use: %v", err)
	}
	trash2 := filepath.Join(filepath.Dir(f.trash), "trash2")
	os.MkdirAll(trash2, 0o755)
	if _, err := SetStorage(f.st, store.FlagDelete, trash2, true); err != nil {
		t.Fatal(err)
	}
	c, err := SetStorage(f.st, store.FlagSlow, f.trash, true)
	if err != nil {
		t.Fatal(err)
	}
	if c.Dir != f.trash || c.Relocated || c.Previous != f.cold {
		t.Fatalf("%+v", c)
	}
	if loc := f.st.FlagLocation(store.FlagSlow); loc.Dir != f.trash || loc.Token != trash.Token || FlagDirProblem(f.st, loc) != nil {
		t.Fatalf("not taken over with its marker: %+v, was %+v; %v", loc, trash, FlagDirProblem(f.st, loc))
	}
	if ms, _ := filepath.Glob(filepath.Join(f.trash, ".archivis-*")); len(ms) != 1 {
		t.Fatalf("taking it over left files there: %v", ms)
	}
	ds, _ := f.st.StorageLocations(store.FlagDelete)
	if len(ds) != 1 || ds[0].Dir != trash2 || !ds[0].Current {
		t.Fatalf("still a delete location: %+v", ds)
	}
	ss, _ := f.st.StorageLocations(store.FlagSlow)
	if len(ss) != 2 || ss[0].Dir != f.trash || !ss[0].Current || ss[1].Dir != f.cold || ss[1].Current {
		t.Fatalf("slow storage: %+v", ss)
	}
	// and moves go there
	f.flag("a.jpg", store.FlagSlow)
	if a := f.apply(FlagApplyOptions{}); len(a.Slow) != 1 || !exists(filepath.Join(f.trash, "Archive1", "a.jpg")) {
		t.Fatalf("%+v", a)
	}
	// a slow-storage location used before, its photos still catalogued in
	// it, can't become the delete location: they are not deleted
	if _, err := SetStorage(f.st, store.FlagSlow, f.cold, true); err != nil {
		t.Fatal(err)
	}
	if _, err := SetStorage(f.st, store.FlagDelete, f.trash, true); err == nil || !strings.Contains(err.Error(), "catalogued") {
		t.Fatalf("slow storage holding photos, as the delete location: %v", err)
	}
	if loc := f.st.FlagLocation(store.FlagDelete); loc.Dir != trash2 {
		t.Fatalf("the delete location changed: %+v", loc)
	}
	if got := f.path(f.ids["a.jpg"]); !f.st.InSlowStorage(got) {
		t.Fatalf("%s no longer in slow storage", got)
	}
}

// The other kind's location in use, mounted elsewhere (its marker with it,
// and no longer where the catalogue has it), is not a copy of it: set for
// this kind, it is refused, its marker left as it is, so the drive holding
// slow storage never becomes the delete location by one wrong choice. Set
// for its own kind it is re-pointed, as ever.
func TestSetStorageRefusesTheOtherKindsStorageMovedHere(t *testing.T) {
	f := newFlagMoveFixture(t, map[string]string{"a.jpg": "aaa"})
	f.flag("a.jpg", store.FlagSlow)
	if a := f.apply(FlagApplyOptions{}); len(a.Slow) != 1 {
		t.Fatalf("%+v", a)
	}
	cold := f.st.FlagLocation(store.FlagSlow)
	remounted := f.cold + " 1"
	if err := os.Rename(f.cold, remounted); err != nil {
		t.Fatal(err)
	}
	trash := f.st.FlagLocation(store.FlagDelete)
	if _, err := SetStorage(f.st, store.FlagDelete, remounted, true); err == nil || !strings.Contains(err.Error(), "marker of the slow-storage location") {
		t.Fatalf("slow storage, mounted elsewhere, set as the delete location: %v", err)
	}
	if token, err := markerToken(remounted); err != nil || token != cold.Token {
		t.Fatalf("its marker was replaced: %q %v", token, err)
	}
	if now := f.st.FlagLocation(store.FlagDelete); now != trash {
		t.Fatalf("the delete location changed: %+v", now)
	}
	c, err := SetStorage(f.st, store.FlagSlow, remounted, true)
	if err != nil || !c.Relocated || c.Photos != 1 {
		t.Fatalf("set for its own kind: %+v %v", c, err)
	}
	if got := f.path(f.ids["a.jpg"]); got != filepath.Join(remounted, "Archive1", "a.jpg") {
		t.Fatalf("catalogued at %s", got)
	}
}

// Slow storage used before that a stopped move may have left a photo's
// file in (the catalogue not yet told) can't become the delete location:
// that file is not a deleted one.
func TestSetStorageKeepsSlowStorageAStoppedMoveWasTo(t *testing.T) {
	f := newFlagMoveFixture(t, map[string]string{"a.jpg": "aaa"})
	f.flag("a.jpg", store.FlagSlow)
	left := f.stoppedMove("a.jpg", store.FlagSlow)
	cold2 := filepath.Join(filepath.Dir(f.cold), "cold2")
	os.MkdirAll(cold2, 0o755)
	if _, err := SetStorage(f.st, store.FlagSlow, cold2, true); err != nil {
		t.Fatal(err)
	}
	trash := f.st.FlagLocation(store.FlagDelete)
	if _, err := SetStorage(f.st, store.FlagDelete, f.cold, true); err == nil || !strings.Contains(err.Error(), "stopped") {
		t.Fatalf("slow storage a stopped move was to, as the delete location: %v", err)
	}
	if now := f.st.FlagLocation(store.FlagDelete); now != trash || !exists(left) {
		t.Fatalf("the delete location changed: %+v", now)
	}
	if ss, _ := f.st.StorageLocations(store.FlagSlow); len(ss) != 2 {
		t.Fatalf("slow storage: %+v", ss)
	}
}

// A location set again by its marker (the same storage) is still checked
// to be writable, as a new one is.
func TestSetStorageAgainChecksItIsWritable(t *testing.T) {
	if runtime.GOOS == "windows" || os.Geteuid() == 0 {
		t.Skip("folders can't be made read-only for this user here")
	}
	f := newFlagMoveFixture(t, map[string]string{"a.jpg": "aaa"})
	os.Chmod(f.cold, 0o555)
	t.Cleanup(func() { os.Chmod(f.cold, 0o755) })
	if _, err := SetStorage(f.st, store.FlagSlow, f.cold, true); err == nil || !strings.Contains(err.Error(), "not writable") {
		t.Fatalf("a read-only location set again: %v", err)
	}
}

// The sample is looked for below the new folder whichever spelling the
// catalogue has for the old one's accented letters.
func TestBelowEitherSpelling(t *testing.T) {
	for _, c := range [][3]string{
		{"/Volumes/Cafe\u0301/2024/a.jpg", "/Volumes/Caf\u00e9", "/2024/a.jpg"},
		{"/Volumes/Caf\u00e9/a.jpg", "/Volumes/Cafe\u0301", "/a.jpg"},
		{"/pics/a.jpg", "/pics", "/a.jpg"},
	} {
		if got := below(c[0], c[1]); got != c[2] {
			t.Errorf("below(%q, %q) = %q, want %q", c[0], c[1], got, c[2])
		}
	}
}

// A collection can't be moved to a folder inside itself, or around it, as the
// folders are on disk: a link may name either one (its photos would be
// catalogued over files of its own). The same folder by another name may.
func TestRelocationNotIntoItself(t *testing.T) {
	f := newFlagMoveFixture(t, map[string]string{"a.jpg": "aaa", "sub/b.jpg": "bbbb"})
	base := filepath.Dir(f.root)
	alias := filepath.Join(base, "alias")
	if err := os.Symlink(f.root, alias); err != nil {
		t.Skipf("no symbolic links here: %v", err)
	}
	if _, err := f.st.RemoveRoot(f.root); err != nil {
		t.Fatal(err)
	}
	if err := f.st.RecordRoots([]string{alias}); err != nil {
		t.Fatal(err)
	}
	for _, to := range []string{filepath.Join(f.root, "sub"), filepath.Join(alias, "sub"), base} {
		if _, err := PlanRelocation(f.st, alias, to, ""); err == nil || !strings.Contains(err.Error(), "one inside the other") {
			t.Errorf("%s to %s: %v", alias, to, err)
		}
		if _, err := RelocateCollection(f.st, alias, to, "", true); err == nil {
			t.Errorf("%s to %s, forced: relocated", alias, to)
		}
	}
	if _, err := PlanRelocation(f.st, alias, f.root, ""); err != nil {
		t.Errorf("to the folder the link leads to: %v", err)
	}
}

// Paths, sizes and dates prove little: a folder at the new path with other
// files of the same sizes (a copy that went its own way, say) is refused
// unless forced, by a sample checked by content; and every photo relocated
// is confirmed by its content when it is next indexed, so none keeps
// another file's record for long.
func TestRelocationChecksContent(t *testing.T) {
	f := newFlagMoveFixture(t, map[string]string{"a.jpg": "aaaa", "b.jpg": "bbbb"})
	base := filepath.Dir(f.root)
	other := filepath.Join(base, "Other", "Archive1")
	os.MkdirAll(other, 0o755)
	for _, rel := range []string{"a.jpg", "b.jpg"} {
		fi, _ := os.Stat(f.src(rel))
		p := filepath.Join(other, rel)
		os.WriteFile(p, []byte("zzzz"), 0o644) // the same size, other content
		os.Chtimes(p, fi.ModTime(), fi.ModTime())
	}
	p, err := PlanRelocation(f.st, f.root, other, "")
	if err != nil || p.Found != 2 || p.ContentChecked != 2 || p.ContentSame != 0 {
		t.Fatalf("plan: %+v %v", p, err)
	}
	if err := p.Problem(false); err == nil || !strings.Contains(err.Error(), "content") {
		t.Fatalf("refused? %v", err)
	}
	if _, err := RelocateCollection(f.st, f.root, other, "", false); err == nil {
		t.Fatal("relocated onto other files")
	}
	// forced: relocated, but not taken for the same files
	if _, err := RelocateCollection(f.st, f.root, other, "", true); err != nil {
		t.Fatal(err)
	}
	k, _ := f.st.Lookup(filepath.Join(other, "a.jpg"))
	fi, _ := os.Stat(filepath.Join(other, "a.jpg"))
	if k == nil || k.MTime == fi.ModTime().Unix() {
		t.Fatalf("relocated photos still look unchanged to the index: %+v", k)
	}
}

// Another drive at the folder of slow storage that still holds catalogued
// photos (a full drive swapped for an empty one at the same mount point)
// is not that storage: set, it is refused, nothing is written to it, and
// the location keeps its marker's token, so its photos are not taken to be
// in the new drive. The old drive, set where it is mounted now, is
// re-pointed with its photos; then the folder can be set, a new location.
func TestSetStorageRefusesAnotherDriveAtAFolderHoldingPhotos(t *testing.T) {
	f := newFlagMoveFixture(t, map[string]string{"a.jpg": "aaa", "b.jpg": "bbbb"})
	f.flag("a.jpg", store.FlagSlow)
	if a := f.apply(FlagApplyOptions{}); len(a.Slow) != 1 {
		t.Fatalf("%+v", a)
	}
	was := f.st.FlagLocation(store.FlagSlow)
	full := f.cold + "-full" // the full drive, mounted elsewhere now
	if err := os.Rename(f.cold, full); err != nil {
		t.Fatal(err)
	}
	for name, marker := range map[string]string{"an empty drive": "", "a drive with another marker": markerText + "token: " + strings.Repeat("0", 32) + "\n"} {
		os.RemoveAll(f.cold)
		os.MkdirAll(f.cold, 0o755)
		if marker != "" {
			os.WriteFile(filepath.Join(f.cold, StorageMarker), []byte(marker), 0o644)
		}
		_, err := SetStorage(f.st, store.FlagSlow, f.cold, true)
		if err == nil || !strings.Contains(err.Error(), "1 photos are catalogued") || !strings.Contains(err.Error(), "set it there first") {
			t.Fatalf("%s at the folder of slow storage holding photos: %v", name, err)
		}
		if now := f.st.FlagLocation(store.FlagSlow); now != was {
			t.Fatalf("%s: the location changed: %+v, was %+v", name, now, was)
		}
		if got, _ := os.ReadFile(filepath.Join(f.cold, StorageMarker)); string(got) != marker {
			t.Fatalf("%s: a marker was written to it: %q", name, got)
		}
		if ls, _ := f.st.StorageLocations(store.FlagSlow); len(ls) != 1 {
			t.Fatalf("%s: %+v", name, ls)
		}
	}
	os.RemoveAll(f.cold)
	os.MkdirAll(f.cold, 0o755)
	// the full drive where it is now: the same storage, by its marker
	c, err := SetStorage(f.st, store.FlagSlow, full, true)
	if err != nil || !c.Relocated || c.Photos != 1 {
		t.Fatalf("the full drive, set where it is now: %+v %v", c, err)
	}
	// and the new drive, a new location: the full one stays known
	c, err = SetStorage(f.st, store.FlagSlow, f.cold, true)
	if err != nil || c.Relocated || c.Previous != full {
		t.Fatalf("the new drive: %+v %v", c, err)
	}
	ls, _ := f.st.StorageLocations(store.FlagSlow)
	if len(ls) != 2 || ls[0].Dir != f.cold || !ls[0].Current || ls[0].Token == was.Token || ls[1].Dir != full || ls[1].Token != was.Token {
		t.Fatalf("%+v", ls)
	}
	if got := f.path(f.ids["a.jpg"]); got != filepath.Join(full, "Archive1", "a.jpg") || !f.st.InSlowStorage(got) {
		t.Fatalf("the photo in the full drive is catalogued at %s", got)
	}
	if n, _ := f.st.CountUnder(f.cold); n != 0 {
		t.Fatalf("%d photos count as being in the new drive", n)
	}
}

// The same storage with its marker file lost (its catalogued photos are
// there) can still be set again: it gets a new marker, as a location
// without photos does.
func TestSetStorageAgainAfterItsMarkerWasLost(t *testing.T) {
	f := newFlagMoveFixture(t, map[string]string{"a.jpg": "aaa"})
	f.flag("a.jpg", store.FlagSlow)
	if a := f.apply(FlagApplyOptions{}); len(a.Slow) != 1 {
		t.Fatalf("%+v", a)
	}
	was := f.st.FlagLocation(store.FlagSlow)
	if err := os.Remove(filepath.Join(f.cold, StorageMarker)); err != nil {
		t.Fatal(err)
	}
	if _, err := SetStorage(f.st, store.FlagSlow, f.cold, true); err != nil {
		t.Fatalf("its photos are there: %v", err)
	}
	now := f.st.FlagLocation(store.FlagSlow)
	if now.Dir != f.cold || now.Token == was.Token || FlagDirProblem(f.st, now) != nil {
		t.Fatalf("%+v, was %+v; %v", now, was, FlagDirProblem(f.st, now))
	}
	if ls, _ := f.st.StorageLocations(store.FlagSlow); len(ls) != 1 {
		t.Fatalf("%+v", ls)
	}
}

// No folder name is not the working directory: a location set with an
// empty name is refused, and nothing is written where the program runs.
func TestSetStorageRefusesNoFolder(t *testing.T) {
	f := newFlagMoveFixture(t, map[string]string{"a.jpg": "aaa"})
	cwd := filepath.Join(filepath.Dir(f.root), "cwd")
	os.MkdirAll(cwd, 0o755)
	t.Chdir(cwd)
	was := f.st.FlagLocation(store.FlagDelete)
	for _, dir := range []string{"", "  "} {
		for _, flag := range []int{store.FlagSlow, store.FlagDelete} {
			if _, err := SetStorage(f.st, flag, dir, true); err == nil || !strings.Contains(err.Error(), "no folder") {
				t.Fatalf("%q as the %s location: %v", dir, kindName(flag), err)
			}
		}
	}
	if exists(filepath.Join(cwd, StorageMarker)) {
		t.Fatal("the working directory was given a marker")
	}
	if now := f.st.FlagLocation(store.FlagDelete); now != was {
		t.Fatalf("the delete location changed: %+v", now)
	}
	if _, err := AddCollection(f.st, "", "", false); err == nil || !strings.Contains(err.Error(), "no folder") {
		t.Fatalf("no folder as a collection: %v", err)
	}
	if _, err := PlanRelocation(f.st, f.root, "", ""); err == nil || !strings.Contains(err.Error(), "no folder") {
		t.Fatalf("a collection moved to no folder: %v", err)
	}
}

// A collection no longer indexed still has its photos catalogued: its
// folder, or one in it, can't become a location (emptying the delete
// location would erase them; in slow storage they would pass for moved
// there). A slow-storage location holding the photos moved to it can
// still be set again.
func TestSetStorageRefusesAFolderOfCataloguedPhotos(t *testing.T) {
	f := newFlagMoveFixture(t, map[string]string{"a.jpg": "aaa", "2024/trip/b.jpg": "bbbb", "c.jpg": "ccccc"})
	f.flag("c.jpg", store.FlagSlow)
	if a := f.apply(FlagApplyOptions{}); len(a.Slow) != 1 {
		t.Fatalf("%+v", a)
	}
	if ok, err := f.st.RemoveRoot(f.root); !ok || err != nil { // Stop indexing
		t.Fatal(err)
	}
	empty := filepath.Join(f.root, "empty")
	inTrip := filepath.Join(f.root, "2024", "trip", "sub")
	for _, d := range []string{empty, inTrip} {
		os.MkdirAll(d, 0o755)
	}
	was := map[int]store.FlagLocation{store.FlagSlow: f.st.FlagLocation(store.FlagSlow), store.FlagDelete: f.st.FlagLocation(store.FlagDelete)}
	for name, dir := range map[string]string{
		"the folder":                    f.root,
		"a folder of it holding photos": filepath.Join(f.root, "2024"),
		"a folder in it":                empty,
		"a folder deeper in it":         inTrip,
	} {
		for _, flag := range []int{store.FlagSlow, store.FlagDelete} {
			if _, err := SetStorage(f.st, flag, dir, true); err == nil || !strings.Contains(err.Error(), "catalogued") {
				t.Errorf("%s of a collection no longer indexed, as the %s location: %v", name, kindName(flag), err)
			}
			if now := f.st.FlagLocation(flag); now != was[flag] {
				t.Fatalf("%s: the %s location changed: %+v", name, kindName(flag), now)
			}
		}
		if exists(filepath.Join(dir, StorageMarker)) {
			t.Errorf("%s was given a marker", name)
		}
	}
	// slow storage with its own photos in it, set again; and a folder
	// beside the photos, with none above it
	if _, err := SetStorage(f.st, store.FlagSlow, f.cold, true); err != nil {
		t.Fatalf("slow storage holding its photos, set again: %v", err)
	}
	beside := filepath.Join(filepath.Dir(f.root), "beside")
	os.MkdirAll(beside, 0o755)
	if _, err := SetStorage(f.st, store.FlagDelete, beside, true); err != nil {
		t.Fatalf("a folder beside the photos: %v", err)
	}
}

// A folder reached through a link is checked where it leads: with a link
// to a collection, to a storage location or to the data folder, a folder
// named through the link is as much inside it as one named directly.
func TestAddCollectionThroughALinkToAProtectedFolder(t *testing.T) {
	f := newFlagMoveFixture(t, map[string]string{"a.jpg": "aaa"})
	base := filepath.Dir(f.root)
	data := filepath.Join(base, "data")
	for _, d := range []string{filepath.Join(data, "sub"), filepath.Join(f.root, "sub"), filepath.Join(f.cold, "sub")} {
		if err := os.MkdirAll(d, 0o755); err != nil {
			t.Fatal(err)
		}
	}
	if _, err := SetFlagDir(f.st, store.FlagSlow, f.cold, true); err != nil {
		t.Fatal(err)
	}
	for name, to := range map[string]string{"alias": f.root, "alias-cold": f.cold, "alias-data": data} {
		if err := os.Symlink(to, filepath.Join(base, name)); err != nil {
			t.Skipf("no links here: %v", err)
		}
	}
	for dir, want := range map[string]string{
		filepath.Join(base, "alias"):             "one inside the other",
		filepath.Join(base, "alias", "sub"):      "one inside the other",
		filepath.Join(base, "alias-cold"):        "storage location",
		filepath.Join(base, "alias-cold", "sub"): "storage location",
		filepath.Join(base, "alias-data"):        "data folder",
		filepath.Join(base, "alias-data", "sub"): "data folder",
	} {
		if _, err := AddCollection(f.st, dir, data, true); err == nil || !strings.Contains(err.Error(), want) {
			t.Errorf("%s: %v, want an error with %q", dir, err, want)
		}
	}
	if roots, _ := f.st.Roots(); len(roots) != 1 {
		t.Fatalf("collections: %v", roots)
	}
}

// The data folder may be given relative to where the command runs
// (--data ./catalogue): a folder inside it is refused all the same, as a
// collection and as where a collection is relocated to.
func TestAddCollectionWithARelativeDataFolder(t *testing.T) {
	f := newFlagMoveFixture(t, map[string]string{"a.jpg": "aaa"})
	base := filepath.Dir(f.root)
	inside := filepath.Join(base, "catalogue", "photos")
	if err := os.MkdirAll(inside, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(inside, "a.jpg"), []byte("aaa"), 0o644); err != nil {
		t.Fatal(err)
	}
	t.Chdir(base)
	for _, data := range []string{"catalogue", "./catalogue", filepath.Join(".", "catalogue") + string(filepath.Separator)} {
		if _, err := AddCollection(f.st, inside, data, true); err == nil || !strings.Contains(err.Error(), "data folder") {
			t.Errorf("--data %s: adding a folder inside it: %v", data, err)
		}
		if _, err := RelocateCollection(f.st, f.root, inside, data, true); err == nil || !strings.Contains(err.Error(), "data folder") {
			t.Errorf("--data %s: relocating a collection into it: %v", data, err)
		}
	}
	if roots, _ := f.st.Roots(); len(roots) != 1 || roots[0] != f.root {
		t.Fatalf("collections: %v", roots)
	}
}

// A location used before is taken over for the other kind where it is, or
// where its storage was moved to: not in a folder inside it or holding
// it. With its marker copied into one, that folder is refused like any
// folder not apart from a location, and what is recorded of the files in
// the location (a deleted photo's file, here) is left as it is.
func TestSetStorageRefusesAFolderNestedWithTheLocationItWouldTakeOver(t *testing.T) {
	f := newFlagMoveFixture(t, map[string]string{"a.jpg": "aaa"})
	base := filepath.Dir(f.trash)
	// the delete location was base/outer/trash, and is no longer
	old := filepath.Join(base, "outer", "trash")
	sub := filepath.Join(old, "sub")
	for _, d := range []string{sub, filepath.Join(base, "trash2")} {
		if err := os.MkdirAll(d, 0o755); err != nil {
			t.Fatal(err)
		}
	}
	for _, d := range []string{old, filepath.Join(base, "trash2")} {
		if _, err := SetStorage(f.st, store.FlagDelete, d, true); err != nil {
			t.Fatal(err)
		}
	}
	file := filepath.Join(old, "Archive1", "gone.jpg")
	if _, err := f.st.DB.Exec(`INSERT INTO deleted_photos (fingerprint, size, mtime, path, deleted_path, given, deleted_at)
		VALUES ('f1', 1, 1, '/pics/gone.jpg', ?, '{}', 1)`, file); err != nil {
		t.Fatal(err)
	}
	marker, err := os.ReadFile(filepath.Join(old, StorageMarker))
	if err != nil {
		t.Fatal(err)
	}
	before, _ := f.st.StorageLocations(0)
	for name, dir := range map[string]string{"a folder inside it": sub, "the folder holding it": filepath.Dir(old)} {
		copied := filepath.Join(dir, StorageMarker)
		if err := os.WriteFile(copied, marker, 0o644); err != nil {
			t.Fatal(err)
		}
		for _, flag := range []int{store.FlagSlow, store.FlagDelete} {
			if _, err := SetStorage(f.st, flag, dir, true); err == nil || !(strings.Contains(err.Error(), "must be apart") || strings.Contains(err.Error(), "one inside the other")) {
				t.Errorf("%s, with its marker, as the %s location: %v", name, kindName(flag), err)
			}
		}
		os.Remove(copied)
		if after, _ := f.st.StorageLocations(0); !reflect.DeepEqual(after, before) {
			t.Fatalf("%s: the locations changed:\n%+v\nwere\n%+v", name, after, before)
		}
		var at string
		if err := f.st.DB.QueryRow(`SELECT deleted_path FROM deleted_photos`).Scan(&at); err != nil || at != file {
			t.Fatalf("%s: the deleted photo's file is recorded at %s, was at %s (%v)", name, at, file, err)
		}
	}
}

// The storage of a location used before, moved, with a link left where it
// was: set where it is now, it is that location still (the link leads to
// the same folder, not to one nested with it).
func TestSetStorageTakesOverALocationMovedBehindALink(t *testing.T) {
	f := newFlagMoveFixture(t, map[string]string{"a.jpg": "aaa"})
	base := filepath.Dir(f.trash)
	old, moved := filepath.Join(base, "old-trash"), filepath.Join(base, "moved", "trash")
	for _, d := range []string{old, filepath.Join(base, "trash2"), filepath.Dir(moved)} {
		if err := os.MkdirAll(d, 0o755); err != nil {
			t.Fatal(err)
		}
	}
	for _, d := range []string{old, filepath.Join(base, "trash2")} {
		if _, err := SetStorage(f.st, store.FlagDelete, d, true); err != nil {
			t.Fatal(err)
		}
	}
	if err := os.Rename(old, moved); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(moved, old); err != nil {
		t.Skipf("no links here: %v", err)
	}
	c, err := SetStorage(f.st, store.FlagSlow, moved, true)
	if err != nil {
		t.Fatalf("set where its storage is now: %v", err)
	}
	if loc := f.st.FlagLocation(store.FlagSlow); c.Dir != moved || loc.Dir != moved {
		t.Fatalf("%+v, slow storage at %s", c, loc.Dir)
	}
	ds, _ := f.st.StorageLocations(store.FlagDelete)
	for _, d := range ds {
		if d.Dir == old || d.Dir == moved {
			t.Fatalf("still a delete location: %+v", d)
		}
	}
}
