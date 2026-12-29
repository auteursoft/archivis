package indexer

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"syscall"
	"testing"
	"time"

	"github.com/auteursoft/archivis/internal/store"
)

// flagMoveFixture is a catalogue of files under root (an indexed folder),
// with slow-storage and delete locations set: files maps a path below root
// to its content.
type flagMoveFixture struct {
	t                 *testing.T
	st                *store.Store
	root, cold, trash string
	ids               map[string]int64
}

func newFlagMoveFixture(t *testing.T, files map[string]string) *flagMoveFixture {
	t.Helper()
	base := realTempDir(t)
	f := &flagMoveFixture{t: t, root: filepath.Join(base, "Archive1"), cold: filepath.Join(base, "cold"),
		trash: filepath.Join(base, "trash"), ids: map[string]int64{}}
	st, err := store.Open(filepath.Join(base, "c.db"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { st.Close() })
	f.st = st
	for _, d := range []string{f.root, f.cold, f.trash} {
		if err := os.MkdirAll(d, 0o755); err != nil {
			t.Fatal(err)
		}
	}
	if err := st.RecordRoots([]string{f.root}); err != nil {
		t.Fatal(err)
	}
	var rs []*store.Result
	var rels []string
	for rel, body := range files {
		p := filepath.Join(f.root, filepath.FromSlash(rel))
		if err := os.MkdirAll(filepath.Dir(p), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(p, []byte(body), 0o644); err != nil {
			t.Fatal(err)
		}
		if isSidecar(p) {
			continue // beside a photo, not catalogued
		}
		fi, _ := os.Stat(p)
		fp, err := Fingerprint(p, fi.Size())
		if err != nil {
			t.Fatal(err)
		}
		rs = append(rs, &store.Result{Photo: store.Photo{Path: p, Size: fi.Size(), MTime: fi.ModTime().Unix(), Fingerprint: fp, Version: store.SchemaVersion}})
		rels = append(rels, rel)
	}
	if err := st.Save(rs); err != nil {
		t.Fatal(err)
	}
	for i, r := range rs {
		f.ids[rels[i]] = r.Photo.ID
	}
	for flag, d := range map[int]string{store.FlagSlow: f.cold, store.FlagDelete: f.trash} {
		if _, err := SetFlagDir(st, flag, d, true); err != nil {
			t.Fatal(err)
		}
	}
	return f
}

// realTempDir is a temporary folder with symbolic links followed, as a
// location is saved (macOS's is behind one).
func realTempDir(t *testing.T) string {
	t.Helper()
	d, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	return d
}

// otherDisk makes moves between different folders fail as they do between
// disks, so that files are copied: only names in one folder can be linked
// or renamed.
func otherDisk(t *testing.T) {
	t.Helper()
	oldLink, oldRename := linkFile, renameFile
	t.Cleanup(func() { linkFile, renameFile = oldLink, oldRename })
	linkFile = func(a, b string) error {
		if filepath.Dir(a) != filepath.Dir(b) {
			return &os.LinkError{Op: "link", Old: a, New: b, Err: syscall.EXDEV}
		}
		return oldLink(a, b)
	}
	renameFile = func(a, b string) error {
		if filepath.Dir(a) != filepath.Dir(b) {
			return &os.LinkError{Op: "rename", Old: a, New: b, Err: syscall.EXDEV}
		}
		return oldRename(a, b)
	}
}

// noHardLinks makes linking fail as on a disk without hard links (exFAT).
func noHardLinks(t *testing.T) {
	t.Helper()
	old := linkFile
	t.Cleanup(func() { linkFile = old })
	linkFile = func(a, b string) error { return &os.LinkError{Op: "link", Old: a, New: b, Err: syscall.EPERM} }
}

// order is the catalogued files flagged flag, as paths below root, in the
// order they are moved.
func (f *flagMoveFixture) order(flag int) []string {
	f.t.Helper()
	ps, err := f.st.Decided(flag)
	if err != nil {
		f.t.Fatal(err)
	}
	var out []string
	for _, p := range ps {
		rel, _ := filepath.Rel(f.root, p.Path)
		out = append(out, filepath.ToSlash(rel))
	}
	return out
}

func (f *flagMoveFixture) src(rel string) string {
	return filepath.Join(f.root, filepath.FromSlash(rel))
}

// stoppedMove leaves rel as a run cut short leaves a file: at its
// destination, noted as being moved, the catalogue not yet told. It
// returns the destination.
func (f *flagMoveFixture) stoppedMove(rel string, flag int) string {
	f.t.Helper()
	dst := filepath.Join(f.st.FlagDir(flag), "Archive1", filepath.FromSlash(rel))
	os.MkdirAll(filepath.Dir(dst), 0o755)
	if err := os.Rename(f.src(rel), dst); err != nil {
		f.t.Fatal(err)
	}
	if err := f.st.StartMove(f.ids[rel], flag, f.src(rel), dst); err != nil {
		f.t.Fatal(err)
	}
	return dst
}

func (f *flagMoveFixture) movesStarted() []store.MoveStarted {
	f.t.Helper()
	ms, err := f.st.MovesStarted()
	if err != nil {
		f.t.Fatal(err)
	}
	return ms
}

func (f *flagMoveFixture) flag(rel string, flag int) {
	f.t.Helper()
	if err := f.st.SetFlag(0, f.ids[rel], flag); err != nil {
		f.t.Fatal(err)
	}
}

func (f *flagMoveFixture) apply(o FlagApplyOptions) FlagApply {
	f.t.Helper()
	a, err := ApplyFlags(context.Background(), f.st, o)
	if err != nil {
		f.t.Fatal(err)
	}
	return a
}

func (f *flagMoveFixture) path(id int64) string {
	ps, err := f.st.Photos([]int64{id})
	if err != nil || len(ps) != 1 {
		return ""
	}
	return ps[0].Path
}

// Decided photos move, their folders kept under the location: a
// slow-storage photo stays catalogued at its new path, a deleted one leaves
// the catalogue; a kept or unflagged one stays; a dry run changes nothing.
func TestApplyFlagsMoves(t *testing.T) {
	f := newFlagMoveFixture(t, map[string]string{
		"2024/trip/a.jpg": "aaa", "2024/trip/b.jpg": "bbbb", "2024/c.jpg": "ccccc", "d.jpg": "dddddd",
	})
	f.flag("2024/trip/a.jpg", store.FlagSlow)
	f.flag("2024/trip/b.jpg", store.FlagDelete)
	f.flag("2024/c.jpg", store.FlagKeep)
	src := func(rel string) string { return filepath.Join(f.root, filepath.FromSlash(rel)) }
	coldA := filepath.Join(f.cold, "Archive1", "2024", "trip", "a.jpg")
	trashB := filepath.Join(f.trash, "Archive1", "2024", "trip", "b.jpg")

	var log strings.Builder
	dry := f.apply(FlagApplyOptions{DryRun: true, Log: &log})
	if len(dry.Slow) != 1 || len(dry.Deleted) != 1 || !exists(src("2024/trip/a.jpg")) || exists(coldA) || exists(trashB) || f.path(f.ids["2024/trip/b.jpg"]) == "" {
		t.Fatalf("dry run: %+v", dry)
	}
	if !strings.Contains(log.String(), "would move "+src("2024/trip/a.jpg")+" -> "+coldA) {
		t.Fatalf("dry-run log: %s", log.String())
	}

	a := f.apply(FlagApplyOptions{})
	if !reflect.DeepEqual(a.Slow, []string{src("2024/trip/a.jpg")}) || !reflect.DeepEqual(a.Deleted, []string{src("2024/trip/b.jpg")}) || len(a.Skipped)+len(a.Failed)+len(a.NotReady) != 0 {
		t.Fatalf("%+v", a)
	}
	if exists(src("2024/trip/a.jpg")) || exists(src("2024/trip/b.jpg")) || !exists(coldA) || !exists(trashB) {
		t.Fatal("files are not where they should be")
	}
	if b, _ := os.ReadFile(coldA); string(b) != "aaa" {
		t.Fatalf("moved file holds %q", b)
	}
	if got := f.path(f.ids["2024/trip/a.jpg"]); got != coldA {
		t.Fatalf("the slow-storage photo is catalogued at %q, want %q", got, coldA)
	}
	if got := f.path(f.ids["2024/trip/b.jpg"]); got != "" {
		t.Fatalf("the deleted photo is still catalogued, at %q", got)
	}
	if !exists(src("2024/c.jpg")) || !exists(src("d.jpg")) || f.path(f.ids["2024/c.jpg"]) != src("2024/c.jpg") {
		t.Fatal("a kept or unflagged photo moved")
	}
	moves, total, _ := f.st.FlagMoves(10, 0)
	if total != 2 || moves[1].To != coldA || moves[0].To != trashB {
		t.Fatalf("log: %+v", moves)
	}
	// nothing left to do; the moved photo's flag is spent
	if again := f.apply(FlagApplyOptions{}); !again.Nothing() {
		t.Fatalf("second run: %+v", again)
	}
	// --only
	f.flag("2024/c.jpg", store.FlagDelete)
	f.flag("d.jpg", store.FlagSlow)
	if only := f.apply(FlagApplyOptions{Only: store.FlagSlow}); len(only.Slow) != 1 || len(only.Deleted) != 0 || !exists(src("2024/c.jpg")) {
		t.Fatalf("only slow: %+v", only)
	}
}

// Nothing moves to a location whose marker is missing (a drive not
// mounted leaves an empty folder), or that is not set; the other location
// still gets its files.
func TestApplyFlagsNeedsTheMarker(t *testing.T) {
	f := newFlagMoveFixture(t, map[string]string{"a.jpg": "aaa", "b.jpg": "bbbb"})
	f.flag("a.jpg", store.FlagSlow)
	f.flag("b.jpg", store.FlagDelete)
	if err := os.Remove(filepath.Join(f.cold, StorageMarker)); err != nil {
		t.Fatal(err)
	}
	a := f.apply(FlagApplyOptions{})
	if len(a.Slow) != 0 || len(a.Deleted) != 1 || len(a.NotReady) != 1 || !strings.Contains(a.NotReady[0], "drive not mounted?") || !strings.Contains(a.NotReady[0], "1 photos wait for slow storage") {
		t.Fatalf("%+v", a)
	}
	if !exists(filepath.Join(f.root, "a.jpg")) {
		t.Fatal("a file moved to a location without its marker")
	}
	if ents, _ := os.ReadDir(f.cold); len(ents) != 0 {
		t.Fatalf("the unmarked location was written to: %v", ents)
	}
	if err := f.st.SetFlagLocation(store.FlagSlow, store.FlagLocation{}); err != nil {
		t.Fatal(err)
	}
	if a := f.apply(FlagApplyOptions{}); len(a.NotReady) != 1 || !strings.Contains(a.NotReady[0], "no location is set") || !strings.Contains(a.NotReady[0], "set-cold") {
		t.Fatalf("unset: %+v", a)
	}
}

// A file is left alone, with the reason, when it changed since it was
// indexed, something is already at its destination, it is gone, or it is
// inside a photo app's library.
func TestApplyFlagsSkips(t *testing.T) {
	f := newFlagMoveFixture(t, map[string]string{
		"changed.jpg": "111", "taken.jpg": "2222", "gone.jpg": "33333",
		"Lib.photoslibrary/originals/A/in.jpg": "444444", "ok.jpg": "5555555",
	})
	for rel := range f.ids {
		f.flag(rel, store.FlagSlow)
	}
	src := func(rel string) string { return filepath.Join(f.root, filepath.FromSlash(rel)) }
	if err := os.WriteFile(src("changed.jpg"), []byte("edited since"), 0o644); err != nil {
		t.Fatal(err)
	}
	at := filepath.Join(f.cold, "Archive1", "taken.jpg")
	os.MkdirAll(filepath.Dir(at), 0o755)
	if err := os.WriteFile(at, []byte("someone else's"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.Remove(src("gone.jpg")); err != nil {
		t.Fatal(err)
	}
	a := f.apply(FlagApplyOptions{})
	if !reflect.DeepEqual(a.Slow, []string{src("ok.jpg")}) || len(a.Failed) != 0 {
		t.Fatalf("%+v", a)
	}
	why := map[string]string{}
	for _, s := range a.Skipped {
		why[filepath.Base(s.Path)] = s.Why
	}
	for name, want := range map[string]string{
		"changed.jpg": "changed since it was indexed", "taken.jpg": "something is already at " + at,
		"gone.jpg": "is not there", "in.jpg": "photo app's library",
	} {
		if !strings.Contains(why[name], want) {
			t.Errorf("%s: %q, want it to say %q", name, why[name], want)
		}
	}
	if b, _ := os.ReadFile(at); string(b) != "someone else's" {
		t.Fatal("a file at the destination was overwritten")
	}
	for _, rel := range []string{"changed.jpg", "taken.jpg", "Lib.photoslibrary/originals/A/in.jpg"} {
		if !exists(src(rel)) || f.path(f.ids[rel]) != src(rel) {
			t.Errorf("%s moved, or its catalogue entry changed", rel)
		}
	}
}

// Between disks the file is copied, the copy checked, and only then the
// original removed: a copy that turns out different is discarded and the
// original stays.
func TestApplyFlagsBetweenDisks(t *testing.T) {
	otherDisk(t)

	f := newFlagMoveFixture(t, map[string]string{"x/a.jpg": strings.Repeat("a", 5000)})
	f.flag("x/a.jpg", store.FlagSlow)
	src := filepath.Join(f.root, "x", "a.jpg")
	mtime := time.Unix(1_700_000_000, 0)
	os.Chtimes(src, mtime, mtime)
	f.st.DB.Exec(`UPDATE photos SET mtime = ? WHERE path = ?`, mtime.Unix(), src)
	dst := filepath.Join(f.cold, "Archive1", "x", "a.jpg")
	a := f.apply(FlagApplyOptions{})
	if len(a.Slow) != 1 || len(a.Failed) != 0 {
		t.Fatalf("%+v", a)
	}
	fi, err := os.Stat(dst)
	if err != nil || exists(src) || fi.Size() != 5000 || fi.ModTime().Unix() != mtime.Unix() {
		t.Fatalf("after the copy: %v %v", fi, err)
	}
	if left := working(dst); len(left) != 0 {
		t.Fatalf("the working copy was left behind: %v", left)
	}
	ps, _ := f.st.Photos([]int64{f.ids["x/a.jpg"]})
	if ps[0].Path != dst || ps[0].MTime != mtime.Unix() {
		t.Fatalf("catalogue: %+v", ps[0])
	}
}

func TestCopyVerifiedNeverReplaces(t *testing.T) {
	dir := t.TempDir()
	src, dst := filepath.Join(dir, "a"), filepath.Join(dir, "b")
	os.WriteFile(src, []byte("new"), 0o644)
	os.WriteFile(dst, []byte("old"), 0o644)
	if _, _, err := copyVerified(src, dst, nil); !errors.Is(err, errExists) {
		t.Fatal("copied over an existing file")
	}
	if b, _ := os.ReadFile(dst); string(b) != "old" {
		t.Fatalf("the existing file now holds %q", b)
	}
	if left := working(dst); len(left) != 0 {
		t.Fatalf("the working copy was left behind: %v", left)
	}
	if err := moveFile(src, dst, nil); !errors.Is(err, errExists) || !exists(src) {
		t.Fatal("moved over an existing file, or lost the original")
	}
	if b, _ := os.ReadFile(dst); string(b) != "old" {
		t.Fatalf("the existing file now holds %q", b)
	}
}

// A run stopped after moving a file but before saying so is finished by
// the next: the catalogue catches up, and the file is not "missing".
func TestApplyFlagsFinishesAnInterruptedMove(t *testing.T) {
	f := newFlagMoveFixture(t, map[string]string{"a.jpg": "aaa", "b.jpg": "bbbb", "stays.jpg": "c"})
	f.flag("a.jpg", store.FlagSlow)
	f.flag("b.jpg", store.FlagDelete)
	f.stoppedMove("a.jpg", store.FlagSlow) // moved, not recorded
	f.stoppedMove("b.jpg", store.FlagDelete)
	a := f.apply(FlagApplyOptions{})
	if a.Finished != 2 || len(a.Skipped)+len(a.Failed) != 0 || len(f.movesStarted()) != 0 {
		t.Fatalf("%+v; moves still noted: %v", a, f.movesStarted())
	}
	if got := f.path(f.ids["a.jpg"]); got != filepath.Join(f.cold, "Archive1", "a.jpg") {
		t.Fatalf("slow-storage photo catalogued at %q", got)
	}
	if f.path(f.ids["b.jpg"]) != "" {
		t.Fatal("the deleted photo is still catalogued")
	}
}

// Sidecars go along: one named after the whole file, and one named after
// the stem unless another photo there shares it (then both keep a copy).
func TestApplyFlagsTakesSidecars(t *testing.T) {
	f := newFlagMoveFixture(t, map[string]string{
		"s/a.nef": "raw", "s/a.nef.xmp": "x1", "s/a.xmp": "x2", "s/a.AAE": "x3",
		"s/b.nef": "raw2", "s/b.jpg": "jpeg", "s/b.xmp": "shared", "s/c.nef": "raw3", "s/c.xmp": "other",
	})
	f.flag("s/a.nef", store.FlagSlow)
	f.flag("s/b.nef", store.FlagSlow)
	a := f.apply(FlagApplyOptions{})
	if len(a.Slow) != 2 || a.Sidecars != 4 {
		t.Fatalf("%+v", a)
	}
	src := func(n string) string { return filepath.Join(f.root, "s", n) }
	dst := func(n string) string { return filepath.Join(f.cold, "Archive1", "s", n) }
	for _, n := range []string{"a.nef", "a.nef.xmp", "a.xmp", "a.AAE", "b.nef", "b.xmp"} {
		if !exists(dst(n)) {
			t.Errorf("%s was not taken along", n)
		}
	}
	for _, n := range []string{"a.nef.xmp", "a.xmp", "a.AAE"} {
		if exists(src(n)) {
			t.Errorf("%s was left behind", n)
		}
	}
	for _, n := range []string{"b.jpg", "b.xmp", "c.nef", "c.xmp"} { // b.xmp is b.jpg's too: copied, not moved
		if !exists(src(n)) {
			t.Errorf("%s was taken away", n)
		}
	}
	if exists(dst("c.xmp")) {
		t.Error("another photo's sidecar was taken")
	}
}

// What a person gave a deleted photo passes to an identical photo still
// catalogued, as when pruning.
func TestApplyFlagsDeleteKeepsLabelsOnTwin(t *testing.T) {
	f := newFlagMoveFixture(t, map[string]string{"a/copy.jpg": "same bytes", "b/copy.jpg": "same bytes"})
	del, twin := f.ids["a/copy.jpg"], f.ids["b/copy.jpg"]
	f.flag("a/copy.jpg", store.FlagDelete)
	if err := f.st.SetStar(0, del, true); err != nil {
		t.Fatal(err)
	}
	if _, err := f.st.DB.Exec(`INSERT INTO aesthetic_feedback (photo_id, rater, rating, created_at) VALUES (?, 'me', 8, 1)`, del); err != nil {
		t.Skipf("feedback table differs: %v", err)
	}
	a := f.apply(FlagApplyOptions{})
	if len(a.Deleted) != 1 || a.StarsMoved != 1 || a.RatingsMoved != 1 {
		t.Fatalf("%+v", a)
	}
	if on, _ := f.st.Starred(0, []int64{twin}); !on[twin] {
		t.Fatal("the star was lost")
	}
	var n sql.NullInt64
	f.st.DB.QueryRow(`SELECT COUNT(*) FROM aesthetic_feedback WHERE photo_id = ?`, twin).Scan(&n)
	if n.Int64 != 1 {
		t.Fatal("the rating was lost")
	}
}

func TestFlagDest(t *testing.T) {
	sep := string(filepath.Separator)
	j := func(parts ...string) string { return sep + filepath.Join(parts...) }
	roots := []string{j("vol", "Archive1"), j("vol", "Archive1", "sub"), j("a", "Photos"), j("b", "photos")}
	for _, c := range []struct{ path, want string }{
		{j("vol", "Archive1", "2024", "x.jpg"), j("cold", "Archive1", "2024", "x.jpg")},
		{j("vol", "Archive1", "sub", "y.jpg"), j("cold", "sub", "y.jpg")}, // the deepest indexed folder
		{j("a", "Photos", "z.jpg"), j("cold", "a", "Photos", "z.jpg")},    // two folders share the name: whole path
		{j("b", "photos", "z.jpg"), j("cold", "b", "photos", "z.jpg")},
		{j("elsewhere", "q.jpg"), j("cold", "elsewhere", "q.jpg")}, // under no indexed folder
	} {
		if got := FlagDest(j("cold"), c.path, roots); got != c.want {
			t.Errorf("%s -> %s, want %s", c.path, got, c.want)
		}
	}
	// from slow storage to the delete location: the layout it has there
	for _, c := range []struct{ path, want string }{
		{j("cold", "Archive1", "2024", "x.jpg"), j("trash", "Archive1", "2024", "x.jpg")},
		{j("cold", "a", "Photos", "z.jpg"), j("trash", "a", "Photos", "z.jpg")},
		{j("vol", "Archive1", "2024", "x.jpg"), j("trash", "Archive1", "2024", "x.jpg")}, // not in slow storage
	} {
		if got := FlagDest(j("trash"), c.path, roots, "", j("cold")+sep); got != c.want {
			t.Errorf("%s -> %s, want %s", c.path, got, c.want)
		}
	}
}

// A location must exist, be apart from the indexed folders and from the
// other location; setting it leaves the marker.
func TestSetFlagDir(t *testing.T) {
	base := realTempDir(t)
	st, err := store.Open(filepath.Join(base, "c.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer st.Close()
	root := filepath.Join(base, "pics")
	for _, d := range []string{root, filepath.Join(root, "inside"), filepath.Join(base, "cold"), filepath.Join(base, "cold", "trash"), filepath.Join(base, "trash")} {
		os.MkdirAll(d, 0o755)
	}
	st.RecordRoots([]string{root})
	for name, dir := range map[string]string{
		"missing": filepath.Join(base, "nope"), "inside an indexed folder": filepath.Join(root, "inside"),
		"the indexed folder": root, "holding the indexed folder": base,
	} {
		if _, err := SetFlagDir(st, store.FlagSlow, dir, true); err == nil {
			t.Errorf("%s (%s) was accepted", name, dir)
		}
	}
	if st.FlagDir(store.FlagSlow) != "" {
		t.Fatal("a refused folder was saved")
	}
	got, err := SetFlagDir(st, store.FlagSlow, filepath.Join(base, "cold")+string(filepath.Separator), true)
	loc := st.FlagLocation(store.FlagSlow)
	if err != nil || got != filepath.Join(base, "cold") || loc.Dir != got || loc.Token == "" || FlagDirProblem(st, loc) != nil {
		t.Fatalf("%q %v %+v %v", got, err, loc, FlagDirProblem(st, loc))
	}
	if _, err := SetFlagDir(st, store.FlagDelete, filepath.Join(base, "cold", "trash"), true); err == nil {
		t.Error("the delete location was accepted inside slow storage")
	}
	if _, err := SetFlagDir(st, store.FlagDelete, filepath.Join(base, "trash"), true); err != nil {
		t.Fatal(err)
	}
	if err := FlagDirProblem(st, store.FlagLocation{Dir: filepath.Join(base, "pics"), Token: loc.Token, SystemDisk: true}); err == nil || !strings.Contains(err.Error(), StorageMarker) {
		t.Fatalf("a folder without the marker: %v", err)
	}
	if err := FlagDirProblem(st, store.FlagLocation{}); err == nil {
		t.Fatal("no location checked out")
	}
	// the marker must be the one left when the location was set: one from
	// another location (another drive at the same mount point) is not
	other := st.FlagLocation(store.FlagDelete)
	if err := FlagDirProblem(st, store.FlagLocation{Dir: other.Dir, Token: loc.Token, SystemDisk: true}); err == nil || !strings.Contains(err.Error(), "not the one left") {
		t.Fatalf("another location's marker: %v", err)
	}
	// set again with its marker there: the same storage, unchanged, and
	// it keeps its marker
	if _, err := SetFlagDir(st, store.FlagSlow, got, true); err != nil {
		t.Fatal(err)
	}
	if again := st.FlagLocation(store.FlagSlow); again != loc || FlagDirProblem(st, again) != nil {
		t.Fatalf("set again: %+v, was %+v; %v", again, loc, FlagDirProblem(st, again))
	}
	if ms, _ := filepath.Glob(filepath.Join(got, ".archivis-*")); len(ms) != 1 {
		t.Fatalf("setting it again left files there: %v", ms)
	}
	// a marker the catalogue doesn't know (from another catalogue, or a
	// copy of the other location's) is replaced
	for _, token := range []string{strings.Repeat("0", 32), other.Token} {
		os.WriteFile(filepath.Join(got, StorageMarker), []byte(markerText+"token: "+token+"\n"), 0o644)
		if _, err := SetFlagDir(st, store.FlagSlow, got, true); err != nil {
			t.Fatal(err)
		}
		if now := st.FlagLocation(store.FlagSlow); now.Token == token || now.Token == loc.Token || FlagDirProblem(st, now) != nil {
			t.Fatalf("an unknown marker kept: %+v; %v", now, FlagDirProblem(st, now))
		}
	}
	// set again without it (another drive at that mount point): a new
	// marker, and the old one no longer checks out
	was := st.FlagLocation(store.FlagSlow)
	os.Remove(filepath.Join(got, StorageMarker))
	if _, err := SetFlagDir(st, store.FlagSlow, got, true); err != nil {
		t.Fatal(err)
	}
	if again := st.FlagLocation(store.FlagSlow); again.Token == was.Token || FlagDirProblem(st, again) != nil || FlagDirProblem(st, was) == nil {
		t.Fatalf("set again: %+v %v %v", again, FlagDirProblem(st, again), FlagDirProblem(st, was))
	}
	if ls, _ := st.StorageLocations(store.FlagSlow); len(ls) != 1 {
		t.Fatalf("one folder, one location: %+v", ls)
	}
}

// A location is judged by where it really is: a link that leads into an
// indexed folder is refused, one that leads elsewhere is saved as the
// folder it leads to, and a location later swapped for a link is not used.
func TestSetFlagDirFollowsLinks(t *testing.T) {
	base := realTempDir(t)
	st, err := store.Open(filepath.Join(base, "c.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer st.Close()
	root, real := filepath.Join(base, "pics"), filepath.Join(base, "real")
	for _, d := range []string{filepath.Join(root, "2024"), real, filepath.Join(base, "links")} {
		os.MkdirAll(d, 0o755)
	}
	st.RecordRoots([]string{root})
	into, out, holds := filepath.Join(base, "links", "into"), filepath.Join(base, "links", "out"), filepath.Join(base, "links", "holds")
	if err := os.Symlink(filepath.Join(root, "2024"), into); err != nil {
		t.Skipf("no symbolic links here: %v", err)
	}
	os.Symlink(real, out)
	os.Symlink(base, holds)
	if _, err := SetFlagDir(st, store.FlagSlow, into, true); err == nil || !strings.Contains(err.Error(), "inside the indexed folder") {
		t.Fatalf("a link into an indexed folder: %v", err)
	}
	if exists(filepath.Join(root, "2024", StorageMarker)) {
		t.Fatal("the indexed folder was given a marker")
	}
	if _, err := SetFlagDir(st, store.FlagSlow, holds, true); err == nil || !strings.Contains(err.Error(), "holds the indexed folder") {
		t.Fatalf("a link to a folder holding an indexed one: %v", err)
	}
	got, err := SetFlagDir(st, store.FlagSlow, out, true)
	if err != nil || got != real || st.FlagDir(store.FlagSlow) != real {
		t.Fatalf("a link elsewhere: %q %v, saved %q; want %q", got, err, st.FlagDir(store.FlagSlow), real)
	}
	// the other location may not be the same folder by another name
	if _, err := SetFlagDir(st, store.FlagDelete, out, true); err == nil {
		t.Fatal("both locations were given one folder")
	}
	// an indexed folder that is itself a link
	linked := filepath.Join(base, "links", "pics2")
	target := filepath.Join(base, "target")
	os.MkdirAll(filepath.Join(target, "sub"), 0o755)
	os.Symlink(target, linked)
	st.RecordRoots([]string{linked})
	if _, err := SetFlagDir(st, store.FlagDelete, filepath.Join(target, "sub"), true); err == nil {
		t.Fatal("a folder inside what an indexed link leads to was accepted")
	}
	// the location is replaced by a link to an indexed folder
	loc := st.FlagLocation(store.FlagSlow)
	if err := FlagDirProblem(st, loc); err != nil {
		t.Fatal(err)
	}
	os.Rename(real, real+".away")
	if err := os.Symlink(filepath.Join(root, "2024"), real); err != nil {
		t.Fatal(err)
	}
	os.WriteFile(filepath.Join(root, "2024", StorageMarker), []byte("token: "+loc.Token+"\n"), 0o644)
	if err := FlagDirProblem(st, loc); err == nil || !strings.Contains(err.Error(), "leads elsewhere") {
		t.Fatalf("a location swapped for a link: %v", err)
	}
}

// disks lays out which disk each folder is on, for the test: those under
// one of ext are apart from everything else.
func disks(t *testing.T, ext ...string) func(...string) {
	t.Helper()
	old := deviceOf
	t.Cleanup(func() { deviceOf = old })
	set := func(ext ...string) {
		deviceOf = func(p string) (uint64, bool) {
			for i, e := range ext {
				if store.InDir(p, e) {
					return uint64(i + 2), true
				}
			}
			return 1, true
		}
	}
	set(ext...)
	return set
}

// A folder on the system's own disk is what a drive that is not mounted
// leaves at its mount point: it is not taken for a location unless the
// operator says it belongs there, and a location that turns up on the
// system's disk later is not used.
func TestFlagDirOnTheSystemDisk(t *testing.T) {
	f := newFlagMoveFixture(t, map[string]string{"a.jpg": "aaa"})
	base := filepath.Dir(f.root)
	drive := filepath.Join(base, "drive")
	mnt := filepath.Join(drive, "cold")
	os.MkdirAll(mnt, 0o755)
	mounted := disks(t) // the drive is not mounted: its folder is on the system's disk
	if _, err := SetFlagDir(f.st, store.FlagSlow, mnt, false); err == nil || !strings.Contains(err.Error(), "--on-system-disk") {
		t.Fatalf("a folder on the system's disk: %v", err)
	}
	if exists(filepath.Join(mnt, StorageMarker)) || f.st.FlagDir(store.FlagSlow) == mnt {
		t.Fatal("the refused folder was given a marker, or saved")
	}
	mounted(drive)
	if _, err := SetFlagDir(f.st, store.FlagSlow, mnt, false); err != nil {
		t.Fatalf("a folder on another disk: %v", err)
	}
	loc := f.st.FlagLocation(store.FlagSlow)
	if loc.SystemDisk || FlagDirProblem(f.st, loc) != nil {
		t.Fatalf("%+v %v", loc, FlagDirProblem(f.st, loc))
	}
	// the drive goes away, and its mount point (here with a marker, as if
	// one had been left there) is on the system's disk again
	mounted()
	if err := FlagDirProblem(f.st, loc); err == nil || !strings.Contains(err.Error(), "drive not mounted?") {
		t.Fatalf("the location on the system's disk: %v", err)
	}
	f.flag("a.jpg", store.FlagSlow)
	if a := f.apply(FlagApplyOptions{}); len(a.Slow) != 0 || len(a.NotReady) != 1 || !exists(f.src("a.jpg")) {
		t.Fatalf("%+v", a)
	}
	// said to belong there, it is used
	if _, err := SetFlagDir(f.st, store.FlagSlow, mnt, true); err != nil {
		t.Fatal(err)
	}
	if a := f.apply(FlagApplyOptions{}); len(a.Slow) != 1 || len(a.NotReady) != 0 || !exists(filepath.Join(mnt, "Archive1", "a.jpg")) {
		t.Fatalf("on the system's disk, as said: %+v", a)
	}
}

// during runs fn once, when the first file is about to get its new name:
// what another program, or an admin, does while a run is under way.
func during(t *testing.T, fn func(from, to string)) {
	t.Helper()
	old := linkFile
	t.Cleanup(func() { linkFile = old })
	done := false
	linkFile = func(a, b string) error {
		if !done {
			done = true
			fn(a, b)
		}
		return old(a, b)
	}
}

// The decision is checked again before each file and as the catalogue is
// updated: a flag an admin changes during the run moves nothing, and a
// file already moved for it is put back.
func TestApplyFlagsRechecksTheDecision(t *testing.T) {
	for _, flag := range []int{store.FlagSlow, store.FlagDelete} {
		t.Run(store.FlagName(flag), func(t *testing.T) {
			f := newFlagMoveFixture(t, map[string]string{"a.jpg": "aaa", "b.jpg": "bbbb", "c.jpg": "ccccc", "d.jpg": "dddddd"})
			for rel := range f.ids {
				f.flag(rel, flag)
			}
			o := f.order(flag)
			moving, next, stopped, last := o[0], o[1], o[2], o[3]
			loc := f.st.FlagDir(flag)
			dst := func(rel string) string { return filepath.Join(loc, "Archive1", rel) }
			// an earlier run moved one file and was stopped before saying so
			f.stoppedMove(stopped, flag)
			during(t, func(_, _ string) {
				f.flag(moving, store.FlagKeep) // the file being moved right now
				f.flag(next, store.FlagNone)   // one whose turn has not come
				f.flag(stopped, store.FlagKeep)
			})
			a := f.apply(FlagApplyOptions{})
			moved := append(a.Slow, a.Deleted...)
			if !reflect.DeepEqual(moved, []string{f.src(last)}) || len(a.Failed) != 0 || a.Finished != 0 || len(a.Skipped) != 3 {
				t.Fatalf("%+v", a)
			}
			for _, rel := range []string{moving, next, stopped} {
				if !exists(f.src(rel)) || exists(dst(rel)) {
					t.Errorf("%s is not where it was", rel)
				}
				if f.path(f.ids[rel]) != f.src(rel) {
					t.Errorf("%s: catalogued at %q", rel, f.path(f.ids[rel]))
				}
			}
			why := map[string]string{}
			for _, s := range a.Skipped {
				why[s.Path] = s.Why
			}
			for rel, want := range map[string]string{
				moving:  "its flag changed while it was being moved; the file was put back",
				next:    "its flag changed while files were being moved",
				stopped: "its flag changed while files were being moved; an earlier run, stopped in the middle, had moved the file; the file was put back",
			} {
				if why[f.src(rel)] != want {
					t.Errorf("%s: %q, want %q", rel, why[f.src(rel)], want)
				}
			}
			if _, total, _ := f.st.FlagMoves(10, 0); total != 1 {
				t.Errorf("%d moves logged, want 1", total)
			}
		})
	}
}

// The location is checked again before each file: once its marker is
// gone, or is another's (the drive went away, or another took its place),
// the rest waits.
func TestApplyFlagsRechecksTheLocation(t *testing.T) {
	for name, spoil := range map[string]func(marker string){
		"marker gone":    func(m string) { os.Remove(m) },
		"another marker": func(m string) { os.WriteFile(m, []byte(markerText+"token: 00000000000000000000000000000000\n"), 0o644) },
	} {
		t.Run(name, func(t *testing.T) {
			f := newFlagMoveFixture(t, map[string]string{"a.jpg": "aaa", "b.jpg": "bbbb", "c.jpg": "ccccc"})
			for rel := range f.ids {
				f.flag(rel, store.FlagSlow)
			}
			o := f.order(store.FlagSlow)
			during(t, func(_, _ string) { spoil(filepath.Join(f.cold, StorageMarker)) })
			a := f.apply(FlagApplyOptions{})
			if !reflect.DeepEqual(a.Slow, []string{f.src(o[0])}) || len(a.NotReady) != 1 || !strings.Contains(a.NotReady[0], "2 photos still wait for slow storage") {
				t.Fatalf("%+v", a)
			}
			for _, rel := range o[1:] {
				if !exists(f.src(rel)) || f.path(f.ids[rel]) != f.src(rel) {
					t.Errorf("%s moved after the location stopped being ready", rel)
				}
			}
		})
	}
}

// A file that changes between the check and the move is not moved: it is
// checked again under its new name (and, copied, against the catalogue's
// fingerprint), and stays where it was.
func TestApplyFlagsFileChangesDuringTheMove(t *testing.T) {
	edit := func(t *testing.T, p string) {
		t.Helper()
		if err := os.WriteFile(p, []byte("edited just now, and longer"), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	sameSizeAndTime := func(t *testing.T, p string) { // other content, nothing else to tell by
		t.Helper()
		fi, _ := os.Stat(p)
		if err := os.WriteFile(p, []byte(strings.Repeat("z", int(fi.Size()))), 0o644); err != nil {
			t.Fatal(err)
		}
		os.Chtimes(p, fi.ModTime(), fi.ModTime())
	}
	for name, c := range map[string]struct {
		disk   func(*testing.T)
		change func(*testing.T, string)
		holds  string
	}{
		"one disk":                    {func(*testing.T) {}, edit, "edited just now, and longer"},
		"one disk without hard links": {noHardLinks, edit, "edited just now, and longer"},
		"another disk":                {otherDisk, edit, "edited just now, and longer"},
		"another disk, same size":     {otherDisk, sameSizeAndTime, "zzzzzz"},
	} {
		t.Run(name, func(t *testing.T) {
			f := newFlagMoveFixture(t, map[string]string{"a.jpg": "aaaaaa"})
			f.flag("a.jpg", store.FlagSlow)
			src, dst := f.src("a.jpg"), filepath.Join(f.cold, "Archive1", "a.jpg")
			c.disk(t)
			// as the move begins: after the file was checked
			inner := renameFile
			t.Cleanup(func() { renameFile = inner })
			changed := false
			change := func() {
				if !changed {
					changed = true
					c.change(t, src)
				}
			}
			renameFile = func(a, b string) error { change(); return inner(a, b) }
			during(t, func(_, _ string) { change() })
			a := f.apply(FlagApplyOptions{})
			if len(a.Slow) != 0 || len(a.Failed) != 0 || len(a.Skipped) != 1 || !strings.Contains(a.Skipped[0].Why, "changed since it was indexed") {
				t.Fatalf("%+v", a)
			}
			if b, _ := os.ReadFile(src); string(b) != c.holds {
				t.Fatalf("the file holds %q, want %q", b, c.holds)
			}
			if exists(dst) || len(working(dst)) != 0 || f.path(f.ids["a.jpg"]) != src {
				t.Fatalf("something was left at the destination, or the catalogue changed (%q)", f.path(f.ids["a.jpg"]))
			}
			if ms := f.movesStarted(); len(ms) != 0 { // the file is where it was: no move is under way
				t.Fatalf("a move is still noted: %+v", ms)
			}
		})
	}
}

// Nothing at a destination is replaced, however late it appears: a file
// another program puts there between the check and the move stays, and
// the photo stays where it was.
func TestApplyFlagsNeverReplaces(t *testing.T) {
	for name, disk := range map[string]func(*testing.T){
		"one disk":                    func(*testing.T) {},
		"one disk without hard links": noHardLinks,
		"another disk":                otherDisk,
	} {
		t.Run(name, func(t *testing.T) {
			f := newFlagMoveFixture(t, map[string]string{"a.jpg": "aaaaaa", "b.jpg": "bbb"})
			f.flag("a.jpg", store.FlagSlow)
			src, dst := f.src("a.jpg"), filepath.Join(f.cold, "Archive1", "a.jpg")
			disk(t)
			// the last moment: as the file (or its checked copy) is given
			// its name at the destination
			inner := linkFile
			t.Cleanup(func() { linkFile = inner })
			linkFile = func(a, b string) error {
				if b == dst && !exists(dst) {
					if err := os.WriteFile(dst, []byte("someone else's"), 0o644); err != nil {
						t.Fatal(err)
					}
				}
				return inner(a, b)
			}
			a := f.apply(FlagApplyOptions{})
			if len(a.Slow) != 0 || len(a.Failed) != 0 || len(a.Skipped) != 1 || !strings.Contains(a.Skipped[0].Why, "something is already at "+dst) {
				t.Fatalf("%+v", a)
			}
			if b, _ := os.ReadFile(dst); string(b) != "someone else's" {
				t.Fatalf("the file at the destination now holds %q", b)
			}
			if b, _ := os.ReadFile(src); string(b) != "aaaaaa" || f.path(f.ids["a.jpg"]) != src || len(working(dst)) != 0 {
				t.Fatalf("the photo: %q, catalogued at %q", b, f.path(f.ids["a.jpg"]))
			}
			// and with nothing in the way, this kind of disk moves it
			linkFile = inner
			f.flag("b.jpg", store.FlagSlow)
			os.Remove(dst)
			a = f.apply(FlagApplyOptions{})
			if len(a.Slow) != 2 || len(a.Skipped)+len(a.Failed) != 0 {
				t.Fatalf("unhindered: %+v", a)
			}
			for _, n := range []string{"a.jpg", "b.jpg"} {
				at := filepath.Join(f.cold, "Archive1", n)
				if exists(f.src(n)) || !exists(at) || f.path(f.ids[n]) != at {
					t.Errorf("%s was not moved", n)
				}
			}
			if ents, _ := os.ReadDir(filepath.Join(f.cold, "Archive1")); len(ents) != 2 {
				t.Errorf("left behind at the destination: %v", ents)
			}
		})
	}
}

// A run stopped when the file had its new name and still its old one is
// finished by the next; an empty file at the destination is left for the
// operator, not written over.
func TestApplyFlagsAfterAStoppedLink(t *testing.T) {
	f := newFlagMoveFixture(t, map[string]string{"a.jpg": "aaa", "b.jpg": "bbbb"})
	f.flag("a.jpg", store.FlagSlow)
	f.flag("b.jpg", store.FlagSlow)
	dst := func(n string) string { return filepath.Join(f.cold, "Archive1", n) }
	os.MkdirAll(filepath.Dir(dst("a.jpg")), 0o755)
	if err := os.Link(f.src("a.jpg"), dst("a.jpg")); err != nil {
		t.Skipf("no hard links here: %v", err)
	}
	if err := f.st.StartMove(f.ids["a.jpg"], store.FlagSlow, f.src("a.jpg"), dst("a.jpg")); err != nil {
		t.Fatal(err)
	}
	os.WriteFile(dst("b.jpg"), nil, 0o600)
	a := f.apply(FlagApplyOptions{})
	if !reflect.DeepEqual(a.Slow, []string{f.src("a.jpg")}) || len(a.Skipped) != 1 || !strings.Contains(a.Skipped[0].Why, "an empty file is already at") {
		t.Fatalf("%+v", a)
	}
	if exists(f.src("a.jpg")) || !exists(dst("a.jpg")) || f.path(f.ids["a.jpg"]) != dst("a.jpg") {
		t.Fatal("the stopped move was not finished")
	}
	if fi, _ := os.Stat(dst("b.jpg")); fi == nil || fi.Size() != 0 || !exists(f.src("b.jpg")) {
		t.Fatal("the empty file was written over, or the photo moved")
	}
}

// working lists the working copies left beside dst.
func working(dst string) []string {
	m, _ := filepath.Glob(dst + workingSuffix + "*")
	return m
}

// The catalogue is updated only for the very file the move left at the
// destination: if something else has taken its place since (or it is
// gone), nothing is recorded.
func TestRecordMoveChecksTheFile(t *testing.T) {
	for name, spoil := range map[string]func(dst string){
		"replaced": func(dst string) {
			os.Remove(dst)
			os.WriteFile(dst, []byte("something else entirely"), 0o644)
		},
		"gone": func(dst string) { os.Remove(dst) },
	} {
		t.Run(name, func(t *testing.T) {
			f := newFlagMoveFixture(t, map[string]string{"a.jpg": "aaaaaa"})
			f.flag("a.jpg", store.FlagSlow)
			ps, _ := f.st.Decided(store.FlagSlow)
			p := ps[0]
			dst := filepath.Join(f.cold, "Archive1", "a.jpg")
			want := &expect{Size: p.Size, MTime: p.MTime, Fingerprint: p.Fingerprint}
			if err := moveFile(p.Path, dst, want); err != nil || want.at == nil {
				t.Fatalf("move: %v %v", err, want.at)
			}
			spoil(dst)
			var a FlagApply
			if err := recordMove(f.st, store.FlagSlow, p, dst, want.at, nil, &a); !errors.Is(err, errNotOurs) {
				t.Fatalf("recorded a move to a file that is not the one moved: %v", err)
			}
			if f.path(f.ids["a.jpg"]) != p.Path {
				t.Fatalf("the catalogue now has %q", f.path(f.ids["a.jpg"]))
			}
			if _, total, _ := f.st.FlagMoves(10, 0); total != 0 {
				t.Fatal("a move was logged")
			}
		})
	}
	// untouched, it is recorded
	f := newFlagMoveFixture(t, map[string]string{"a.jpg": "aaaaaa"})
	f.flag("a.jpg", store.FlagSlow)
	if a := f.apply(FlagApplyOptions{}); len(a.Slow) != 1 || len(a.Failed) != 0 {
		t.Fatalf("%+v", a)
	}
}

// Between disks, the original is removed only while the checked copy is
// still at the destination: if another program replaces the copy first,
// the original stays, the catalogue is not changed, and what the other
// program put there is left alone.
func TestApplyFlagsCopyReplacedBeforeTheOriginalGoes(t *testing.T) {
	f := newFlagMoveFixture(t, map[string]string{"a.jpg": "aaaaaa"})
	f.flag("a.jpg", store.FlagSlow)
	src, dst := f.src("a.jpg"), filepath.Join(f.cold, "Archive1", "a.jpg")
	otherDisk(t)
	inner := linkFile
	t.Cleanup(func() { linkFile = inner })
	linkFile = func(a, b string) error {
		err := inner(a, b)
		if b == dst && err == nil { // the copy has its name: now another program replaces it
			os.Remove(dst)
			os.WriteFile(dst, []byte("someone else's"), 0o644)
		}
		return err
	}
	a := f.apply(FlagApplyOptions{})
	if len(a.Slow) != 0 || len(a.Failed) != 1 || !strings.Contains(a.Failed[0].Why, "changed or replaced by another program; the original stays") {
		t.Fatalf("%+v", a)
	}
	if b, _ := os.ReadFile(src); string(b) != "aaaaaa" || f.path(f.ids["a.jpg"]) != src {
		t.Fatalf("the original holds %q, catalogued at %q", b, f.path(f.ids["a.jpg"]))
	}
	if b, _ := os.ReadFile(dst); string(b) != "someone else's" {
		t.Fatalf("the other program's file now holds %q", b)
	}
}

// A copy's working file has a name of its own: a file or folder that
// happens to be named like one is not removed to make room.
func TestCopyLeavesOtherFilesAlone(t *testing.T) {
	f := newFlagMoveFixture(t, map[string]string{"a.jpg": "aaaaaa"})
	f.flag("a.jpg", store.FlagSlow)
	dst := filepath.Join(f.cold, "Archive1", "a.jpg")
	otherDisk(t)
	os.MkdirAll(filepath.Dir(dst), 0o755)
	theirs, dir := dst+".archivis-moving", dst+".archivis-moving-1"
	os.WriteFile(theirs, []byte("not Archivis's"), 0o644)
	os.Mkdir(dir, 0o755)
	a := f.apply(FlagApplyOptions{})
	if len(a.Slow) != 1 || len(a.Failed)+len(a.Skipped) != 0 || !exists(dst) {
		t.Fatalf("%+v", a)
	}
	if b, _ := os.ReadFile(theirs); string(b) != "not Archivis's" {
		t.Fatalf("a file named like a working copy was removed or changed: %q", b)
	}
	if fi, err := os.Stat(dir); err != nil || !fi.IsDir() {
		t.Fatal("a folder named like a working copy was removed")
	}
	if left := working(dst); len(left) != 1 || left[0] != dir {
		t.Fatalf("working copies left: %v", left)
	}
}

// A location is checked against the folders indexed now: one that a
// folder indexed later holds is not used.
func TestFlagDirRootsAddedLater(t *testing.T) {
	f := newFlagMoveFixture(t, map[string]string{"a.jpg": "aaa"})
	f.flag("a.jpg", store.FlagSlow)
	loc := f.st.FlagLocation(store.FlagSlow)
	if err := FlagDirProblem(f.st, loc); err != nil {
		t.Fatal(err)
	}
	extra := filepath.Join(filepath.Dir(f.root), "more")
	os.MkdirAll(extra, 0o755)
	inside, err := SetFlagDir(f.st, store.FlagDelete, extra, true)
	if err != nil {
		t.Fatal(err)
	}
	// the delete location's folder becomes an indexed one; slow storage
	// gets an indexed folder inside it
	sub := filepath.Join(f.cold, "sub")
	os.MkdirAll(sub, 0o755)
	if err := f.st.RecordRoots([]string{inside, sub}); err != nil {
		t.Fatal(err)
	}
	if err := FlagDirProblem(f.st, f.st.FlagLocation(store.FlagDelete)); err == nil || !strings.Contains(err.Error(), "is inside the indexed folder "+inside) {
		t.Fatalf("a location that is now an indexed folder: %v", err)
	}
	if err := FlagDirProblem(f.st, loc); err == nil || !strings.Contains(err.Error(), "holds the indexed folder "+sub) {
		t.Fatalf("a location that now holds an indexed folder: %v", err)
	}
	a := f.apply(FlagApplyOptions{})
	if len(a.Slow) != 0 || len(a.NotReady) != 1 || !exists(f.src("a.jpg")) {
		t.Fatalf("%+v", a)
	}
}

// A photo in slow storage that is then flagged for deletion keeps, in the
// delete location, the layout it has in slow storage: not the whole path
// of the slow-storage folder.
func TestApplyFlagsDeleteFromSlowStorage(t *testing.T) {
	f := newFlagMoveFixture(t, map[string]string{"2024/trip/a.jpg": "aaa", "2024/trip/a.xmp": "x"})
	f.flag("2024/trip/a.jpg", store.FlagSlow)
	if a := f.apply(FlagApplyOptions{}); len(a.Slow) != 1 {
		t.Fatalf("%+v", a)
	}
	inCold := filepath.Join(f.cold, "Archive1", "2024", "trip", "a.jpg")
	f.flag("2024/trip/a.jpg", store.FlagDelete)
	a := f.apply(FlagApplyOptions{})
	if !reflect.DeepEqual(a.Deleted, []string{inCold}) || len(a.Skipped)+len(a.Failed) != 0 {
		t.Fatalf("%+v", a)
	}
	want := filepath.Join(f.trash, "Archive1", "2024", "trip", "a.jpg")
	if !exists(want) || exists(inCold) || !exists(strings.TrimSuffix(want, ".jpg")+".xmp") {
		t.Fatalf("the file is not at %s", want)
	}
	if ents, _ := os.ReadDir(f.trash); len(ents) != 2 { // the marker and Archive1
		t.Fatalf("the delete location holds %v", ents)
	}
	if f.path(f.ids["2024/trip/a.jpg"]) != "" {
		t.Fatal("the deleted photo is still catalogued")
	}
}

// Finishing a stopped link checks the file too: one that changed just
// then keeps both its names and is left for the next index.
func TestApplyFlagsStoppedLinkOfAChangedFile(t *testing.T) {
	f := newFlagMoveFixture(t, map[string]string{"a.jpg": "aaa"})
	f.flag("a.jpg", store.FlagSlow)
	src, dst := f.src("a.jpg"), filepath.Join(f.cold, "Archive1", "a.jpg")
	os.MkdirAll(filepath.Dir(dst), 0o755)
	if err := os.Link(src, dst); err != nil {
		t.Skipf("no hard links here: %v", err)
	}
	if err := f.st.StartMove(f.ids["a.jpg"], store.FlagSlow, src, dst); err != nil {
		t.Fatal(err)
	}
	during(t, func(_, _ string) { os.WriteFile(src, []byte("edited just now"), 0o644) })
	a := f.apply(FlagApplyOptions{})
	if len(a.Slow) != 0 || len(a.Failed) != 0 || len(a.Skipped) != 1 || !strings.Contains(a.Skipped[0].Why, "changed since it was indexed") {
		t.Fatalf("%+v", a)
	}
	if !exists(src) || !exists(dst) || f.path(f.ids["a.jpg"]) != src {
		t.Fatalf("the file lost a name, or the catalogue changed (%q)", f.path(f.ids["a.jpg"]))
	}
	// the second name is still there, so the note of the move is too:
	// without it a later run would not know the name for its own
	if ms := f.movesStarted(); len(ms) != 1 {
		t.Fatalf("the move is no longer noted: %+v", ms)
	}
}

// A file that can't be put back after its flag changed is missing from
// where the catalogue has it: that is a failure, not a file left alone, so
// that the run reports it and nothing is pruned.
func TestApplyFlagsPutBackFails(t *testing.T) {
	f := newFlagMoveFixture(t, map[string]string{"a.jpg": "aaa", "b.jpg": "bbbb"})
	for rel := range f.ids {
		f.flag(rel, store.FlagSlow)
	}
	o := f.order(store.FlagSlow)
	moving, stopped := o[0], o[1]
	dst := func(rel string) string { return filepath.Join(f.cold, "Archive1", rel) }
	f.stoppedMove(stopped, store.FlagSlow) // an earlier run, stopped
	inner := linkFile
	t.Cleanup(func() { linkFile = inner })
	first := true
	linkFile = func(a, b string) error {
		if first { // while the first file is moved, both flags change
			first = false
			f.flag(moving, store.FlagKeep)
			f.flag(stopped, store.FlagKeep)
		}
		if b == f.src(moving) || b == f.src(stopped) { // as each is put back, its old place is taken
			os.WriteFile(b, []byte("in the way"), 0o644)
		}
		return inner(a, b)
	}
	a := f.apply(FlagApplyOptions{})
	if len(a.Slow) != 0 || len(a.Skipped) != 0 || len(a.Failed) != 2 {
		t.Fatalf("%+v", a)
	}
	for _, x := range a.Failed {
		if !strings.Contains(x.Why, "could not be put back") || !strings.Contains(x.Why, "its flag changed") {
			t.Errorf("%s: %q", x.Path, x.Why)
		}
	}
	for _, rel := range []string{moving, stopped} {
		if !exists(dst(rel)) || f.path(f.ids[rel]) != f.src(rel) {
			t.Errorf("%s: not at the destination, or the catalogue changed", rel)
		}
		if b, _ := os.ReadFile(f.src(rel)); string(b) != "in the way" {
			t.Errorf("%s: what was in the way now holds %q", rel, b)
		}
	}
}

// The same for a file found changed under its new name, on a disk where
// it has to be moved back: if it can't be, that is a failure.
func TestApplyFlagsChangedFileCannotGoBack(t *testing.T) {
	f := newFlagMoveFixture(t, map[string]string{"a.jpg": "aaaaaa"})
	f.flag("a.jpg", store.FlagSlow)
	src, dst := f.src("a.jpg"), filepath.Join(f.cold, "Archive1", "a.jpg")
	noHardLinks(t)
	inner := renameFile
	t.Cleanup(func() { renameFile = inner })
	renameFile = func(a, b string) error {
		if a != src {
			return inner(a, b)
		}
		os.WriteFile(src, []byte("edited just now, and longer"), 0o644) // changed after it was checked
		err := inner(a, b)
		os.WriteFile(src, []byte("in the way"), 0o644) // and its old place is taken at once
		return err
	}
	a := f.apply(FlagApplyOptions{})
	if len(a.Slow) != 0 || len(a.Skipped) != 0 || len(a.Failed) != 1 || !strings.Contains(a.Failed[0].Why, "could not be put back") {
		t.Fatalf("%+v", a)
	}
	if b, _ := os.ReadFile(dst); string(b) != "edited just now, and longer" {
		t.Fatalf("the file at the destination holds %q", b)
	}
	if b, _ := os.ReadFile(src); string(b) != "in the way" || f.path(f.ids["a.jpg"]) != src {
		t.Fatalf("what was in the way holds %q; catalogued at %q", b, f.path(f.ids["a.jpg"]))
	}
}

// A file at the destination is taken for the photo's only if a move of it
// was started and cut short. An identical file that is simply there, with
// the photo's own file missing, is someone's copy: nothing is recorded.
func TestApplyFlagsDoesNotClaimAnIdenticalFile(t *testing.T) {
	for _, flag := range []int{store.FlagSlow, store.FlagDelete} {
		t.Run(store.FlagName(flag), func(t *testing.T) {
			f := newFlagMoveFixture(t, map[string]string{"a.jpg": "aaa", "stays.jpg": "c"})
			f.flag("a.jpg", flag)
			dst := filepath.Join(f.st.FlagDir(flag), "Archive1", "a.jpg")
			os.MkdirAll(filepath.Dir(dst), 0o755)
			os.WriteFile(dst, []byte("aaa"), 0o644) // the same bytes, put there by someone
			os.Remove(f.src("a.jpg"))
			a := f.apply(FlagApplyOptions{})
			if a.Finished != 0 || len(a.Slow)+len(a.Deleted) != 0 || len(a.Skipped) != 1 || !strings.Contains(a.Skipped[0].Why, "its file is not there") {
				t.Fatalf("%+v", a)
			}
			if f.path(f.ids["a.jpg"]) != f.src("a.jpg") || !exists(dst) {
				t.Fatalf("catalogued at %q", f.path(f.ids["a.jpg"]))
			}
			if _, total, _ := f.st.FlagMoves(10, 0); total != 0 {
				t.Fatal("a move was logged")
			}
		})
	}
}

// A run cut short between moving a file and telling the catalogue leaves
// a note of the move, by which the next run finishes it.
func TestApplyFlagsNotesTheMoveFirst(t *testing.T) {
	f := newFlagMoveFixture(t, map[string]string{"a.jpg": "aaa", "stays.jpg": "c"})
	f.flag("a.jpg", store.FlagSlow)
	src, dst := f.src("a.jpg"), filepath.Join(f.cold, "Archive1", "a.jpg")
	inner := linkFile
	linkFile = func(a, b string) error { // the run dies once the file has moved
		if err := inner(a, b); err != nil {
			return err
		}
		os.Remove(a)
		panic("cut short")
	}
	func() {
		defer func() { linkFile = inner; recover() }()
		ApplyFlags(context.Background(), f.st, FlagApplyOptions{})
	}()
	if exists(src) || !exists(dst) || f.path(f.ids["a.jpg"]) != src {
		t.Fatal("the run was not cut short where the test means it to be")
	}
	if ms := f.movesStarted(); len(ms) != 1 || ms[0] != (store.MoveStarted{Photo: f.ids["a.jpg"], Kind: store.FlagSlow, From: src, To: dst, Token: f.st.FlagLocation(store.FlagSlow).Token}) {
		t.Fatalf("moves noted: %+v", ms)
	}
	a := f.apply(FlagApplyOptions{})
	if a.Finished != 1 || len(a.Slow) != 1 || f.path(f.ids["a.jpg"]) != dst || len(f.movesStarted()) != 0 {
		t.Fatalf("%+v; catalogued at %q; noted: %v", a, f.path(f.ids["a.jpg"]), f.movesStarted())
	}
	// a move that does not happen leaves no note
	f.flag("stays.jpg", store.FlagSlow)
	os.WriteFile(f.src("stays.jpg"), []byte("edited since"), 0o644)
	if a := f.apply(FlagApplyOptions{}); len(a.Skipped) != 1 || len(f.movesStarted()) != 0 {
		t.Fatalf("%+v; noted: %v", a, f.movesStarted())
	}
}

// With the photo's drive not there (its folder gone, or an empty mount
// point), a missing file says nothing: a stopped move is neither finished
// nor (its flag changed since) undone, as its original may still be on
// that drive. It stays noted, and counts as a failure until it is settled.
func TestApplyFlagsStoppedMoveWithTheDriveAway(t *testing.T) {
	for name, away := range map[string]func(f *flagMoveFixture){
		"folder gone": func(f *flagMoveFixture) { os.Rename(f.root, f.root+".away") },
		"empty mount point": func(f *flagMoveFixture) {
			os.Rename(f.root, f.root+".away")
			os.Mkdir(f.root, 0o755)
		},
	} {
		for _, reflag := range []int{0, store.FlagKeep} {
			t.Run(fmt.Sprintf("%s, then flagged %d", name, reflag), func(t *testing.T) {
				f := newFlagMoveFixture(t, map[string]string{"a.jpg": "aaa", "stays.jpg": "c"})
				f.flag("a.jpg", store.FlagSlow)
				dst := f.stoppedMove("a.jpg", store.FlagSlow)
				if reflag != 0 {
					f.flag("a.jpg", reflag)
				}
				away(f)
				a := f.apply(FlagApplyOptions{})
				if a.Finished != 0 || len(a.Slow) != 0 || len(a.Skipped) != 0 || len(a.Failed) != 1 || !strings.Contains(a.Failed[0].Why, "an earlier run was stopped while moving it to "+dst+", and its own folder is not there") {
					t.Fatalf("%+v", a)
				}
				if f.path(f.ids["a.jpg"]) != f.src("a.jpg") || !exists(dst) || len(f.movesStarted()) != 1 {
					t.Fatalf("catalogued at %q; noted: %v", f.path(f.ids["a.jpg"]), f.movesStarted())
				}
			})
		}
	}
}

// A move that was cut short, of a photo whose flag has changed since, is
// undone: the file is put back. Where it can't be, the photo is listed as
// failed, since its file is not where the catalogue has it.
func TestApplyFlagsUndoesAStoppedMoveNoLongerWanted(t *testing.T) {
	setup := func(t *testing.T) (*flagMoveFixture, string) {
		f := newFlagMoveFixture(t, map[string]string{"a.jpg": "aaa", "stays.jpg": "c"})
		f.flag("a.jpg", store.FlagDelete)
		dst := f.stoppedMove("a.jpg", store.FlagDelete)
		f.flag("a.jpg", store.FlagKeep) // decided otherwise before the next run
		return f, dst
	}
	t.Run("put back", func(t *testing.T) {
		f, dst := setup(t)
		a := f.apply(FlagApplyOptions{})
		if len(a.Failed) != 0 || len(a.Skipped) != 1 || !strings.Contains(a.Skipped[0].Why, "its flag changed after an earlier run was stopped while moving it; the file was put back") {
			t.Fatalf("%+v", a)
		}
		if b, _ := os.ReadFile(f.src("a.jpg")); string(b) != "aaa" || exists(dst) || len(f.movesStarted()) != 0 {
			t.Fatalf("the file holds %q; noted: %v", b, f.movesStarted())
		}
		if again := f.apply(FlagApplyOptions{}); !again.Nothing() {
			t.Fatalf("second run: %+v", again)
		}
	})
	t.Run("its place is taken", func(t *testing.T) {
		f, dst := setup(t)
		inner := linkFile
		t.Cleanup(func() { linkFile = inner })
		linkFile = func(a, b string) error {
			if b == f.src("a.jpg") {
				os.WriteFile(b, []byte("in the way"), 0o644)
			}
			return inner(a, b)
		}
		a := f.apply(FlagApplyOptions{})
		if len(a.Skipped) != 0 || len(a.Failed) != 1 || !strings.Contains(a.Failed[0].Why, "could not be put back") || !exists(dst) {
			t.Fatalf("%+v", a)
		}
	})
	t.Run("the location is not ready", func(t *testing.T) {
		f, dst := setup(t)
		os.Remove(filepath.Join(f.trash, StorageMarker))
		a := f.apply(FlagApplyOptions{})
		if len(a.Skipped) != 0 || len(a.Failed) != 1 || !strings.Contains(a.Failed[0].Why, "it may be at "+dst) || len(f.movesStarted()) != 1 {
			t.Fatalf("%+v; noted: %v", a, f.movesStarted())
		}
	})
	t.Run("a dry run undoes nothing", func(t *testing.T) {
		f, dst := setup(t)
		if a := f.apply(FlagApplyOptions{DryRun: true}); !a.Nothing() || !exists(dst) || len(f.movesStarted()) != 1 {
			t.Fatalf("%+v", a)
		}
	})
}

// Folders below a location are real folders: a symbolic link among them
// (which could lead into an indexed folder) is not followed, and nothing
// is made or moved through it.
func TestApplyFlagsNoLinksBelowTheLocation(t *testing.T) {
	for name, link := range map[string]string{"the top folder": "Archive1", "a folder further down": "Archive1/2024"} {
		t.Run(name, func(t *testing.T) {
			f := newFlagMoveFixture(t, map[string]string{"2024/trip/a.jpg": "aaa", "other/b.jpg": "bbbb"})
			f.flag("2024/trip/a.jpg", store.FlagSlow)
			elsewhere := filepath.Join(f.root, "other") // an indexed folder
			at := filepath.Join(f.cold, filepath.FromSlash(link))
			os.MkdirAll(filepath.Dir(at), 0o755)
			if err := os.Symlink(elsewhere, at); err != nil {
				t.Skipf("no symbolic links here: %v", err)
			}
			for _, dry := range []bool{true, false} {
				a := f.apply(FlagApplyOptions{DryRun: dry})
				if len(a.Slow) != 0 || len(a.Failed) != 1 || !strings.Contains(a.Failed[0].Why, at+" is a link or a file, not a folder") {
					t.Fatalf("dry run %v: %+v", dry, a)
				}
			}
			if !exists(f.src("2024/trip/a.jpg")) || f.path(f.ids["2024/trip/a.jpg"]) != f.src("2024/trip/a.jpg") {
				t.Fatal("the photo moved")
			}
			if ents, _ := os.ReadDir(elsewhere); len(ents) != 1 {
				t.Fatalf("the folder the link leads to now holds %v", ents)
			}
			if len(f.movesStarted()) != 0 {
				t.Fatalf("a move was noted: %v", f.movesStarted())
			}
		})
	}
}

// A hard link to a photo's file that happens to be at its destination is
// not the trace of a stopped move unless that move was noted: the photo
// stays, with both its names, and nothing is recorded.
func TestApplyFlagsDoesNotClaimALinkOfTheFile(t *testing.T) {
	f := newFlagMoveFixture(t, map[string]string{"a.jpg": "aaa"})
	f.flag("a.jpg", store.FlagSlow)
	src, dst := f.src("a.jpg"), filepath.Join(f.cold, "Archive1", "a.jpg")
	os.MkdirAll(filepath.Dir(dst), 0o755)
	if err := os.Link(src, dst); err != nil {
		t.Skipf("no hard links here: %v", err)
	}
	a := f.apply(FlagApplyOptions{})
	if len(a.Slow) != 0 || len(a.Failed) != 0 || len(a.Skipped) != 1 || !strings.Contains(a.Skipped[0].Why, "is already another name of this very file") {
		t.Fatalf("%+v", a)
	}
	if !exists(src) || !exists(dst) || f.path(f.ids["a.jpg"]) != src {
		t.Fatalf("a name was removed, or the catalogue changed (%q)", f.path(f.ids["a.jpg"]))
	}
	if _, total, _ := f.st.FlagMoves(10, 0); total != 0 {
		t.Fatal("a move was logged")
	}
}

// A move that was cut short and whose file is then in neither place (gone
// from the destination, or changed there) stays noted and counts as a
// failure on every run, whether the photo is still flagged or not: were it
// forgotten, the photo would be pruned as a deleted file's. Once the file
// is back, the note goes.
func TestApplyFlagsLostMoveStaysAFailure(t *testing.T) {
	cases := map[string]struct {
		lose   func(dst string)
		reflag int // the flag given after the stop (0: left as it was)
	}{
		"gone, still flagged":       {func(dst string) { os.Remove(dst) }, 0},
		"changed, still flagged":    {func(dst string) { os.WriteFile(dst, []byte("something else"), 0o644) }, 0},
		"gone, no longer flagged":   {func(dst string) { os.Remove(dst) }, store.FlagKeep},
		"changed, flagged for else": {func(dst string) { os.WriteFile(dst, []byte("something else"), 0o644) }, store.FlagKeep},
	}
	for name, c := range cases {
		// put back with the date it was catalogued with, or with a new
		// one (copied back), which the next index reads again
		for _, newDate := range []bool{false, true} {
			name := name
			if newDate {
				name += ", put back with a new date"
			}
			t.Run(name, func(t *testing.T) {
				f := newFlagMoveFixture(t, map[string]string{"a.jpg": "aaa", "stays.jpg": "c"})
				f.flag("a.jpg", store.FlagSlow)
				dst := f.stoppedMove("a.jpg", store.FlagSlow)
				c.lose(dst)
				if c.reflag != 0 {
					f.flag("a.jpg", c.reflag)
				}
				for run := 1; run <= 2; run++ {
					a := f.apply(FlagApplyOptions{})
					if len(a.Slow) != 0 || len(a.Skipped) != 0 || len(a.Failed) != 1 || !strings.Contains(a.Failed[0].Why, "its file is neither in its folder nor, as it was catalogued, at "+dst) {
						t.Fatalf("run %d: %+v", run, a)
					}
					if len(f.movesStarted()) != 1 || f.path(f.ids["a.jpg"]) != f.src("a.jpg") {
						t.Fatalf("run %d: noted %v, catalogued at %q", run, f.movesStarted(), f.path(f.ids["a.jpg"]))
					}
				}
				// the operator puts the file back: settled
				os.Remove(dst)
				if err := os.WriteFile(f.src("a.jpg"), []byte("aaa"), 0o644); err != nil {
					t.Fatal(err)
				}
				ps, err := f.st.Photos([]int64{f.ids["a.jpg"]})
				if err != nil || len(ps) != 1 {
					t.Fatal(ps, err)
				}
				at := time.Unix(ps[0].MTime, 0)
				if newDate {
					at = at.Add(time.Hour)
				}
				if err := os.Chtimes(f.src("a.jpg"), at, at); err != nil {
					t.Fatal(err)
				}
				// a dry run changes nothing, the note included
				f.apply(FlagApplyOptions{DryRun: true})
				if len(f.movesStarted()) != 1 {
					t.Fatalf("a dry run settled the note")
				}
				a := f.apply(FlagApplyOptions{})
				if len(a.Failed) != 0 {
					t.Fatalf("with the file back: %+v", a)
				}
				if len(f.movesStarted()) != 0 {
					t.Fatalf("still noted: %v", f.movesStarted())
				}
				// still flagged: moved now, or, with a new date, once the
				// next index has read it again
				if moved := len(a.Slow) == 1; moved != (c.reflag == 0 && !newDate) {
					t.Fatalf("moved %v: %+v", moved, a)
				}
				if c.reflag == 0 && newDate && (len(a.Skipped) != 1 || !strings.Contains(a.Skipped[0].Why, "changed since it was indexed")) {
					t.Fatalf("not said: %+v", a)
				}
			})
		}
	}
}

// What is at a lost move's catalogued path must be the file for its note to
// go: a folder or a link there is not, and the note stays (so that nothing
// takes the photo for deleted).
func TestApplyFlagsLostMoveNotSettledByAFolderOrLink(t *testing.T) {
	for _, kind := range []string{"folder", "link"} {
		t.Run(kind, func(t *testing.T) {
			f := newFlagMoveFixture(t, map[string]string{"a.jpg": "aaa", "stays.jpg": "c"})
			f.flag("a.jpg", store.FlagSlow)
			dst := f.stoppedMove("a.jpg", store.FlagSlow)
			os.Remove(dst)
			if kind == "folder" {
				if err := os.Mkdir(f.src("a.jpg"), 0o755); err != nil {
					t.Fatal(err)
				}
			} else if err := os.Symlink(f.src("stays.jpg"), f.src("a.jpg")); err != nil {
				t.Skipf("no symlinks here: %v", err)
			}
			a := f.apply(FlagApplyOptions{})
			if len(a.Slow) != 0 || len(f.movesStarted()) != 1 {
				t.Fatalf("%+v; noted %v", a, f.movesStarted())
			}
		})
	}
}

// A run stopped between giving a file its new name and taking away the
// old one, of a photo whose flag has changed since: the new name goes,
// the file keeps the old, and the note is settled.
func TestApplyFlagsUndoesAStoppedLink(t *testing.T) {
	f := newFlagMoveFixture(t, map[string]string{"a.jpg": "aaa"})
	f.flag("a.jpg", store.FlagSlow)
	src, dst := f.src("a.jpg"), filepath.Join(f.cold, "Archive1", "a.jpg")
	os.MkdirAll(filepath.Dir(dst), 0o755)
	if err := os.Link(src, dst); err != nil {
		t.Skipf("no hard links here: %v", err)
	}
	if err := f.st.StartMove(f.ids["a.jpg"], store.FlagSlow, src, dst); err != nil {
		t.Fatal(err)
	}
	f.flag("a.jpg", store.FlagKeep)
	if a := f.apply(FlagApplyOptions{}); len(a.Failed) != 0 || len(a.Slow) != 0 {
		t.Fatalf("%+v", a)
	}
	if b, _ := os.ReadFile(src); string(b) != "aaa" || exists(dst) || len(f.movesStarted()) != 0 {
		t.Fatalf("the file holds %q; left at the destination: %v; noted: %v", b, exists(dst), f.movesStarted())
	}
	// a name there that is not this file's is left alone
	f = newFlagMoveFixture(t, map[string]string{"a.jpg": "aaa"})
	f.flag("a.jpg", store.FlagSlow)
	src, dst = f.src("a.jpg"), filepath.Join(f.cold, "Archive1", "a.jpg")
	os.MkdirAll(filepath.Dir(dst), 0o755)
	os.WriteFile(dst, []byte("zzz"), 0o644)
	f.st.StartMove(f.ids["a.jpg"], store.FlagSlow, src, dst)
	f.flag("a.jpg", store.FlagKeep)
	f.apply(FlagApplyOptions{})
	if !exists(dst) || !exists(src) {
		t.Fatal("another file at the destination was removed")
	}
}

// What a move cleans up after itself, it removes only while it is still
// what the move made: a file another program has put under that name in
// the meantime is left alone.
func TestMoveCleansUpOnlyItsOwn(t *testing.T) {
	theirs := func(p string) {
		os.Remove(p)
		os.WriteFile(p, []byte("someone else's"), 0o644)
	}
	check := func(t *testing.T, p string) {
		t.Helper()
		if b, _ := os.ReadFile(p); string(b) != "someone else's" {
			t.Fatalf("the other program's file at %s now holds %q", p, b)
		}
	}
	setup := func(t *testing.T) (f *flagMoveFixture, src, dst string) {
		f = newFlagMoveFixture(t, map[string]string{"a.jpg": "aaaaaa"})
		f.flag("a.jpg", store.FlagSlow)
		return f, f.src("a.jpg"), filepath.Join(f.cold, "Archive1", "a.jpg")
	}
	// after is called once the copy has its final name
	copied := func(t *testing.T, dst string, after func()) {
		otherDisk(t)
		inner := linkFile
		t.Cleanup(func() { linkFile = inner })
		linkFile = func(a, b string) error {
			err := inner(a, b)
			if b == dst && err == nil {
				after()
			}
			return err
		}
	}
	t.Run("the original changed after the copy", func(t *testing.T) {
		f, src, dst := setup(t)
		copied(t, dst, func() {
			os.WriteFile(src, []byte("edited just now, and longer"), 0o644)
			theirs(dst)
		})
		a := f.apply(FlagApplyOptions{})
		if len(a.Slow) != 0 || len(a.Skipped) != 1 || !strings.Contains(a.Skipped[0].Why, "changed since it was indexed") {
			t.Fatalf("%+v", a)
		}
		check(t, dst)
	})
	t.Run("the original can't be removed", func(t *testing.T) {
		f, src, dst := setup(t)
		copied(t, dst, func() {})
		old := removeFile
		t.Cleanup(func() { removeFile = old })
		removeFile = func(p string) error {
			theirs(dst)
			return &os.PathError{Op: "remove", Path: p, Err: syscall.EACCES}
		}
		a := f.apply(FlagApplyOptions{})
		if len(a.Slow) != 0 || len(a.Failed) != 1 || !strings.Contains(a.Failed[0].Why, "the original could not be removed") || !exists(src) {
			t.Fatalf("%+v", a)
		}
		check(t, dst)
		// and its own copy does go
		f, src, dst = setup(t)
		removeFile = func(p string) error { return &os.PathError{Op: "remove", Path: p, Err: syscall.EACCES} }
		if a := f.apply(FlagApplyOptions{}); len(a.Failed) != 1 || exists(dst) || !exists(src) {
			t.Fatalf("%+v; copy left: %v", a, exists(dst))
		}
	})
	t.Run("the new name of a file that turns out changed", func(t *testing.T) {
		_, src, dst := setup(t)
		os.MkdirAll(filepath.Dir(dst), 0o755)
		if err := os.Link(src, dst); err != nil {
			t.Skipf("no hard links here: %v", err)
		}
		os.Remove(dst)
		err := putAt(src, dst, func(to string) error {
			theirs(to)
			return errChanged
		})
		if !errors.Is(err, errChanged) || !exists(src) {
			t.Fatalf("%v", err)
		}
		check(t, dst)
		// and its own link does go
		os.Remove(dst)
		if err := putAt(src, dst, func(string) error { return errChanged }); !errors.Is(err, errChanged) || exists(dst) || !exists(src) {
			t.Fatalf("%v; link left: %v", err, exists(dst))
		}
	})
}

// stoppedCopy leaves rel as a run between drives leaves a file when it is
// cut short after the copy has its name and before the original is
// removed: at both places, noted as being moved. It returns the two.
func (f *flagMoveFixture) stoppedCopy(rel string, flag int) (src, dst string) {
	f.t.Helper()
	src = f.src(rel)
	dst = filepath.Join(f.st.FlagDir(flag), "Archive1", filepath.FromSlash(rel))
	os.MkdirAll(filepath.Dir(dst), 0o755)
	b, err := os.ReadFile(src)
	if err != nil {
		f.t.Fatal(err)
	}
	if err := os.WriteFile(dst, b, 0o644); err != nil {
		f.t.Fatal(err)
	}
	if err := f.st.StartMove(f.ids[rel], flag, src, dst); err != nil {
		f.t.Fatal(err)
	}
	return src, dst
}

// A move between drives that was cut short after the copy was in place
// and before the original was removed leaves the file in both places. The
// next run settles it: still flagged, the move is made again and recorded;
// no longer flagged, the copy goes. Only the noted copy of the file as
// catalogued is ever removed.
func TestApplyFlagsAfterAStoppedCopy(t *testing.T) {
	t.Run("still flagged", func(t *testing.T) {
		f := newFlagMoveFixture(t, map[string]string{"a.jpg": "aaaaaa"})
		f.flag("a.jpg", store.FlagSlow)
		src, dst := f.stoppedCopy("a.jpg", store.FlagSlow)
		if dry := f.apply(FlagApplyOptions{DryRun: true}); len(dry.Slow) != 1 || len(dry.Skipped) != 0 || !exists(src) || !exists(dst) {
			t.Fatalf("dry run: %+v", dry)
		}
		otherDisk(t)
		a := f.apply(FlagApplyOptions{})
		if !reflect.DeepEqual(a.Slow, []string{src}) || len(a.Skipped) != 0 || len(a.Failed) != 0 {
			t.Fatalf("%+v", a)
		}
		if b, _ := os.ReadFile(dst); string(b) != "aaaaaa" || exists(src) || f.path(f.ids["a.jpg"]) != dst || len(f.movesStarted()) != 0 {
			t.Fatalf("the destination holds %q; original left: %v; catalogued at %q; noted: %v", b, exists(src), f.path(f.ids["a.jpg"]), f.movesStarted())
		}
	})
	t.Run("no longer flagged", func(t *testing.T) {
		f := newFlagMoveFixture(t, map[string]string{"a.jpg": "aaaaaa"})
		f.flag("a.jpg", store.FlagDelete)
		src, dst := f.stoppedCopy("a.jpg", store.FlagDelete)
		f.flag("a.jpg", store.FlagKeep)
		if a := f.apply(FlagApplyOptions{}); len(a.Failed) != 0 || len(a.Deleted) != 0 {
			t.Fatalf("%+v", a)
		}
		if b, _ := os.ReadFile(src); string(b) != "aaaaaa" || exists(dst) || len(f.movesStarted()) != 0 || f.path(f.ids["a.jpg"]) != src {
			t.Fatalf("the original holds %q; copy left: %v; noted: %v", b, exists(dst), f.movesStarted())
		}
	})
	t.Run("the flag changes during the next run", func(t *testing.T) {
		f := newFlagMoveFixture(t, map[string]string{"a.jpg": "aaaaaa", "b.jpg": "bbbb"})
		f.flag("a.jpg", store.FlagSlow)
		f.flag("b.jpg", store.FlagSlow)
		o := f.order(store.FlagSlow)
		first, second := o[0], o[1]
		src, dst := f.stoppedCopy(second, store.FlagSlow)
		during(t, func(_, _ string) { f.flag(second, store.FlagKeep) }) // as the first is moved
		if a := f.apply(FlagApplyOptions{}); !reflect.DeepEqual(a.Slow, []string{f.src(first)}) || len(a.Failed) != 0 {
			t.Fatalf("%+v", a)
		}
		// the copy is still noted, so the next run knows it and removes it
		if ms := f.movesStarted(); len(ms) != 1 || !exists(src) {
			t.Fatalf("noted: %+v", ms)
		}
		if a := f.apply(FlagApplyOptions{}); len(a.Failed) != 0 {
			t.Fatalf("%+v", a)
		}
		if exists(dst) || !exists(src) || len(f.movesStarted()) != 0 {
			t.Fatalf("copy left: %v; original: %v; noted: %v", exists(dst), exists(src), f.movesStarted())
		}
	})
	// what is not the noted copy of the file as catalogued stays
	for name, c := range map[string]struct {
		spoil  func(f *flagMoveFixture, src, dst string)
		reflag int
		why    string
	}{
		"no note, still flagged":                       {func(f *flagMoveFixture, _, _ string) { f.st.EndMove(f.ids["a.jpg"]) }, 0, "something is already at"},
		"another file there, still flagged":            {func(_ *flagMoveFixture, _, dst string) { os.WriteFile(dst, []byte("zzzzzz"), 0o644) }, 0, "something is already at"},
		"another file there, no longer flagged":        {func(_ *flagMoveFixture, _, dst string) { os.WriteFile(dst, []byte("zzzzzz"), 0o644) }, store.FlagKeep, "is not a copy of it as it is now"},
		"the original edited since, no longer flagged": {func(_ *flagMoveFixture, src, _ string) { os.WriteFile(src, []byte("edited since, and longer"), 0o644) }, store.FlagKeep, "is not a copy of it as it is now"},
	} {
		t.Run(name, func(t *testing.T) {
			f := newFlagMoveFixture(t, map[string]string{"a.jpg": "aaaaaa"})
			f.flag("a.jpg", store.FlagSlow)
			src, dst := f.stoppedCopy("a.jpg", store.FlagSlow)
			c.spoil(f, src, dst)
			if c.reflag != 0 {
				f.flag("a.jpg", c.reflag)
			}
			was, _ := os.ReadFile(dst)
			if dry := f.apply(FlagApplyOptions{DryRun: true}); len(dry.Slow) != 0 {
				t.Fatalf("a dry run would move it: %+v", dry)
			}
			a := f.apply(FlagApplyOptions{})
			if len(a.Slow) != 0 || len(a.Failed) != 0 || len(a.Skipped) != 1 || !strings.Contains(a.Skipped[0].Why, c.why) {
				t.Fatalf("%+v", a)
			}
			if now, _ := os.ReadFile(dst); string(now) != string(was) || !exists(src) || f.path(f.ids["a.jpg"]) != src {
				t.Fatalf("the destination held %q and now holds %q; original there: %v", was, now, exists(src))
			}
		})
	}
}

// A move cut short leaves a note of where the file was going. While what it
// left there is still there, the note stays, even when the photo is now to
// go somewhere else: forgotten, or replaced by the note of a new move, that
// file would no longer be known for this photo's.
func TestApplyFlagsKeepsTheNoteOfAStoppedMoveElsewhere(t *testing.T) {
	// a.jpg was being moved to slow storage, and a second name of it made
	// there, when the run was stopped
	setup := func(t *testing.T) (*flagMoveFixture, string) {
		f := newFlagMoveFixture(t, map[string]string{"a.jpg": "aaa"})
		f.flag("a.jpg", store.FlagSlow)
		src, left := f.src("a.jpg"), filepath.Join(f.cold, "Archive1", "a.jpg")
		os.MkdirAll(filepath.Dir(left), 0o755)
		if err := os.Link(src, left); err != nil {
			t.Skipf("no hard links here: %v", err)
		}
		if err := f.st.StartMove(f.ids["a.jpg"], store.FlagSlow, src, left); err != nil {
			t.Fatal(err)
		}
		return f, left
	}
	t.Run("now flagged for deletion, and what was left can't be removed", func(t *testing.T) {
		f, left := setup(t)
		f.flag("a.jpg", store.FlagDelete)
		old := removeLeft
		t.Cleanup(func() { removeLeft = old })
		removeLeft = func(p string) error { return &os.PathError{Op: "remove", Path: p, Err: syscall.EACCES} }
		a := f.apply(FlagApplyOptions{})
		if len(a.Failed) != 1 || !strings.Contains(a.Failed[0].Why, "can't be removed") || len(a.Deleted) != 0 {
			t.Fatalf("%+v", a)
		}
		if ms := f.movesStarted(); len(ms) != 1 || ms[0].To != left || !exists(f.src("a.jpg")) || !exists(left) {
			t.Fatalf("noted: %+v; the file there: %v", ms, exists(f.src("a.jpg")))
		}
		// once it can be removed, the next run settles it and then deletes
		removeLeft = old
		a = f.apply(FlagApplyOptions{})
		if len(a.Failed) != 0 || len(a.Deleted) != 1 || exists(left) || len(f.movesStarted()) != 0 {
			t.Fatalf("next run: %+v; noted: %v", a, f.movesStarted())
		}
	})
	t.Run("still for slow storage, which has moved", func(t *testing.T) {
		f, left := setup(t)
		moved := filepath.Join(filepath.Dir(f.cold), "cold2")
		os.MkdirAll(moved, 0o755)
		if _, err := SetFlagDir(f.st, store.FlagSlow, moved, true); err != nil {
			t.Fatal(err)
		}
		a := f.apply(FlagApplyOptions{})
		if len(a.Failed) != 1 || !strings.Contains(a.Failed[0].Why, "which is no longer where it goes") || len(a.Slow) != 0 {
			t.Fatalf("%+v", a)
		}
		if ms := f.movesStarted(); len(ms) != 1 || ms[0].To != left || f.path(f.ids["a.jpg"]) != f.src("a.jpg") {
			t.Fatalf("noted: %+v; catalogued at %s", ms, f.path(f.ids["a.jpg"]))
		}
		if d := f.apply(FlagApplyOptions{DryRun: true}); len(d.Failed) != 1 || len(d.Slow) != 0 {
			t.Fatalf("dry run: %+v", d)
		}
	})
	t.Run("what was left is not this file's", func(t *testing.T) {
		// undoing leaves it alone, says so, and forgets the move: the
		// photo goes where it now should, in the same run
		f := newFlagMoveFixture(t, map[string]string{"a.jpg": "aaa"})
		f.flag("a.jpg", store.FlagSlow)
		left := filepath.Join(f.cold, "Archive1", "a.jpg")
		os.MkdirAll(filepath.Dir(left), 0o755)
		os.WriteFile(left, []byte("zzz"), 0o644)
		f.st.StartMove(f.ids["a.jpg"], store.FlagSlow, f.src("a.jpg"), left)
		f.flag("a.jpg", store.FlagDelete)
		a := f.apply(FlagApplyOptions{})
		if len(a.Skipped) != 1 || !strings.Contains(a.Skipped[0].Why, "remove it yourself") || len(a.Deleted) != 1 || !exists(left) {
			t.Fatalf("%+v", a)
		}
	})
	t.Run("a dry run says so", func(t *testing.T) {
		f, _ := setup(t)
		f.flag("a.jpg", store.FlagDelete)
		a := f.apply(FlagApplyOptions{DryRun: true})
		if len(a.Skipped) != 1 || !strings.Contains(a.Skipped[0].Why, "which a run first deals with") || len(a.Deleted) != 0 {
			t.Fatalf("%+v", a)
		}
	})
}

// A stopped move's note goes only once what it left where it was going is
// known gone: a lookup there that fails otherwise than "not there" (no
// access, an I/O error) keeps it, so the file left can still be told for
// this photo's when it can be seen again.
func TestApplyFlagsKeepsTheNoteWhileItsDestinationCantBeSeen(t *testing.T) {
	// what the stopped run left: a copy at left, the original still in
	// place; the folder it is in is then made unreadable as a folder (a
	// file in its place), so a lookup of left fails, but not as "not there"
	setup := func(t *testing.T, flag int) (*flagMoveFixture, string, func()) {
		f := newFlagMoveFixture(t, map[string]string{"a.jpg": "aaa", "b.jpg": "b"})
		f.flag("a.jpg", flag)
		left := filepath.Join(f.st.FlagDir(flag), "Archive1", "a.jpg")
		os.MkdirAll(filepath.Dir(left), 0o755)
		b, _ := os.ReadFile(f.src("a.jpg"))
		os.WriteFile(left, b, 0o644)
		if err := f.st.StartMove(f.ids["a.jpg"], flag, f.src("a.jpg"), left); err != nil {
			t.Fatal(err)
		}
		hide := func() {
			// a lookup of left fails as one without access, or an I/O
			// error, does (not as "not there")
			old := lstatFile
			t.Cleanup(func() { lstatFile = old })
			lstatFile = func(p string) (os.FileInfo, error) {
				if p == left {
					return nil, &os.PathError{Op: "lstat", Path: p, Err: syscall.EIO}
				}
				return old(p)
			}
		}
		return f, left, hide
	}
	t.Run("still flagged, its file changed since", func(t *testing.T) {
		f, left, hide := setup(t, store.FlagSlow)
		later := time.Now().Add(time.Hour)
		os.Chtimes(f.src("a.jpg"), later, later) // not moved now: the next index reads it again
		hide()
		f.apply(FlagApplyOptions{})
		if ms := f.movesStarted(); len(ms) != 1 || ms[0].To != left {
			t.Fatalf("the note went while %s could not be seen: %+v", left, ms)
		}
	})
	t.Run("flagged the other way since", func(t *testing.T) {
		f, left, hide := setup(t, store.FlagSlow)
		f.flag("a.jpg", store.FlagDelete)
		hide()
		a := f.apply(FlagApplyOptions{})
		if ms := f.movesStarted(); len(ms) != 1 || ms[0].To != left || len(a.Deleted) != 0 {
			t.Fatalf("the note went while %s could not be seen: %+v; %+v", left, ms, a)
		}
	})
	// its drive not mounted: the folder it is mounted on is there, and
	// empty, so nothing is found at left, but that says nothing of what is
	// on the drive
	unmount := func(t *testing.T, dir string) {
		if err := os.Rename(dir, dir+".drive"); err != nil {
			t.Fatal(err)
		}
		os.Mkdir(dir, 0o755)
	}
	t.Run("drive not mounted, flagged the other way since", func(t *testing.T) {
		f, left, _ := setup(t, store.FlagSlow)
		f.flag("a.jpg", store.FlagDelete)
		unmount(t, f.st.FlagDir(store.FlagSlow))
		a := f.apply(FlagApplyOptions{})
		if ms := f.movesStarted(); len(ms) != 1 || ms[0].To != left || len(a.Deleted) != 0 {
			t.Fatalf("the note went while %s's drive was not mounted: %+v; %+v", left, ms, a)
		}
	})
	t.Run("drive not mounted, its location changed since", func(t *testing.T) {
		f, left, _ := setup(t, store.FlagSlow)
		old := f.st.FlagDir(store.FlagSlow)
		now := filepath.Join(filepath.Dir(old), "cold2")
		os.Mkdir(now, 0o755)
		if _, err := SetFlagDir(f.st, store.FlagSlow, now, true); err != nil {
			t.Fatal(err)
		}
		unmount(t, old)
		a := f.apply(FlagApplyOptions{})
		if ms := f.movesStarted(); len(ms) != 1 || ms[0].To != left || len(a.Slow) != 0 {
			t.Fatalf("the note went while %s's drive was not mounted: %+v; %+v", left, ms, a)
		}
	})
}

// What a stopped move left is known gone only where the location it was
// going to is the one there now, reached through real folders; and the
// photo counts as back in its place only as a file.
func TestApplyFlagsStoppedMoveKnownGone(t *testing.T) {
	// a.jpg was being moved to slow storage when the run was stopped,
	// having copied it (left); it has been flagged for deletion since
	setup := func(t *testing.T) (*flagMoveFixture, string) {
		f := newFlagMoveFixture(t, map[string]string{"a.jpg": "aaa", "b.jpg": "b"})
		f.flag("a.jpg", store.FlagSlow)
		_, left := f.stoppedCopy("a.jpg", store.FlagSlow)
		f.flag("a.jpg", store.FlagDelete)
		return f, left
	}
	stays := func(t *testing.T, f *flagMoveFixture, left, why string) {
		t.Helper()
		a := f.apply(FlagApplyOptions{})
		if ms := f.movesStarted(); len(ms) != 1 || ms[0].To != left || len(a.Deleted) != 0 {
			t.Fatalf("the note went, or the photo: %+v; %+v", ms, a)
		}
		if len(a.Failed) == 0 || !strings.Contains(a.Failed[0].Why, why) {
			t.Fatalf("not said (%q): %+v", why, a)
		}
	}
	goes := func(t *testing.T, f *flagMoveFixture) {
		t.Helper()
		if a := f.apply(FlagApplyOptions{}); len(a.Deleted) != 1 || len(a.Failed) != 0 || len(f.movesStarted()) != 0 {
			t.Fatalf("not settled: %+v; noted %+v", a, f.movesStarted())
		}
	}
	t.Run("a folder where the photo was", func(t *testing.T) {
		f, left := setup(t)
		os.Remove(left)
		os.Remove(f.src("a.jpg"))
		os.Mkdir(f.src("a.jpg"), 0o755)
		stays(t, f, left, "neither in its folder nor")
	})
	t.Run("another drive in the location's place", func(t *testing.T) {
		f, left := setup(t)
		os.Rename(f.cold, f.cold+".drive") // taken away, and a new one set
		os.Mkdir(f.cold, 0o755)
		if _, err := SetFlagDir(f.st, store.FlagSlow, f.cold, true); err != nil {
			t.Fatal(err)
		}
		stays(t, f, left, "another location is at")
		// the first drive back: what is on it is dealt with
		os.Rename(f.cold, f.cold+".new")
		os.Rename(f.cold+".drive", f.cold)
		goes(t, f)
		if exists(left) {
			t.Fatal("the copy stayed")
		}
	})
	t.Run("the same location set again", func(t *testing.T) {
		f, left := setup(t)
		os.Remove(left)
		if _, err := SetFlagDir(f.st, store.FlagSlow, f.cold, true); err != nil {
			t.Fatal(err)
		}
		goes(t, f) // the same storage, though its marker is new
	})
	for _, table := range []string{"storage_locations", "flag_moving"} {
		t.Run("the same location set again, after a try that failed to save to "+table, func(t *testing.T) {
			f, left := setup(t)
			os.Remove(left)
			for _, on := range []string{"INSERT", "UPDATE"} {
				if _, err := f.st.DB.Exec(`CREATE TRIGGER full_` + on + ` BEFORE ` + on + ` ON ` + table + ` BEGIN SELECT RAISE(ABORT, 'disk full'); END`); err != nil {
					t.Fatal(err)
				}
			}
			_, err := SetFlagDir(f.st, store.FlagSlow, f.cold, true)
			if table == "storage_locations" && err == nil {
				t.Fatal("the save did not fail: the test tests nothing")
			}
			f.st.DB.Exec(`DROP TRIGGER full_INSERT`)
			f.st.DB.Exec(`DROP TRIGGER full_UPDATE`)
			if _, err := SetFlagDir(f.st, store.FlagSlow, f.cold, true); err != nil {
				t.Fatal(err)
			}
			goes(t, f)
		})
	}
	t.Run("its location set for the other kind of move", func(t *testing.T) {
		f := newFlagMoveFixture(t, map[string]string{"a.jpg": "aaa", "b.jpg": "b"})
		f.flag("a.jpg", store.FlagDelete)
		_, left := f.stoppedCopy("a.jpg", store.FlagDelete)
		f.flag("a.jpg", store.FlagSlow)
		trash := f.st.FlagLocation(store.FlagDelete)
		// a copy of its marker elsewhere is not it, while it is in use
		dir := filepath.Dir(f.cold)
		for _, d := range []string{"cold2", "trash2"} {
			os.Mkdir(filepath.Join(dir, d), 0o755)
		}
		b, _ := os.ReadFile(filepath.Join(f.trash, StorageMarker))
		os.WriteFile(filepath.Join(dir, "cold2", StorageMarker), b, 0o644)
		if _, err := SetFlagDir(f.st, store.FlagSlow, filepath.Join(dir, "cold2"), true); err != nil || f.st.FlagLocation(store.FlagSlow).Token == trash.Token {
			t.Fatalf("two locations with one marker: %v", err)
		}
		// deleted files go elsewhere now, and it is for slow storage: the
		// same folder, so what is in it can still be told
		if _, err := SetFlagDir(f.st, store.FlagDelete, filepath.Join(dir, "trash2"), true); err != nil {
			t.Fatal(err)
		}
		if _, err := SetFlagDir(f.st, store.FlagSlow, f.trash, true); err != nil {
			t.Fatal(err)
		}
		if a := f.apply(FlagApplyOptions{}); len(a.Slow) != 1 || len(a.Failed) != 0 || len(f.movesStarted()) != 0 || f.path(f.ids["a.jpg"]) != left {
			t.Fatalf("not settled and moved: %+v; noted %+v", a, f.movesStarted())
		}
	})
	t.Run("a link in the way", func(t *testing.T) {
		f, left := setup(t)
		dir, elsewhere := filepath.Dir(left), filepath.Join(filepath.Dir(f.cold), "elsewhere")
		os.Mkdir(elsewhere, 0o755)
		os.Rename(dir, dir+".kept")
		if err := os.Symlink(elsewhere, dir); err != nil {
			t.Skipf("no symbolic links here: %v", err)
		}
		stays(t, f, left, "is a link")
	})
	t.Run("stopped before its folder was made", func(t *testing.T) {
		f, left := setup(t)
		os.RemoveAll(filepath.Dir(left))
		goes(t, f)
	})
	t.Run("noted before notes had the location's token", func(t *testing.T) {
		f, left := setup(t)
		os.Remove(left)
		f.st.DB.Exec(`UPDATE flag_moving SET token = ''`)
		goes(t, f)
	})
	t.Run("there again between two looks", func(t *testing.T) {
		f, left := setup(t)
		old := lstatFile
		t.Cleanup(func() { lstatFile = old })
		n := 0
		lstatFile = func(p string) (os.FileInfo, error) {
			if p == left {
				if n++; n <= 2 {
					return nil, &os.PathError{Op: "lstat", Path: p, Err: syscall.EIO}
				}
			}
			return old(p)
		}
		stays(t, f, left, "can't be checked now")
	})
}

// A file like the photo's, at the same place in another location (another
// drive where the first one was), is not what the stopped run left: it is
// not removed, not put back in the photo's place, not taken for the photo
// moved.
func TestApplyFlagsStoppedMoveNotAnotherDrivesFile(t *testing.T) {
	// a.jpg was being moved to slow storage; its drive was then swapped
	// for another, set in its place, with a copy of a.jpg of its own
	setup := func(t *testing.T) (*flagMoveFixture, string) {
		f := newFlagMoveFixture(t, map[string]string{"a.jpg": "aaa", "b.jpg": "b"})
		f.flag("a.jpg", store.FlagSlow)
		_, left := f.stoppedCopy("a.jpg", store.FlagSlow)
		fi, _ := os.Stat(f.src("a.jpg"))
		os.Rename(f.cold, f.cold+".drive")
		os.MkdirAll(filepath.Dir(left), 0o755)
		os.WriteFile(left, []byte("aaa"), 0o644)
		os.Chtimes(left, fi.ModTime(), fi.ModTime())
		if _, err := SetFlagDir(f.st, store.FlagSlow, f.cold, true); err != nil {
			t.Fatal(err)
		}
		return f, left
	}
	kept := func(t *testing.T, f *flagMoveFixture, left string, a FlagApply) {
		t.Helper()
		if ms := f.movesStarted(); !exists(left) || len(ms) != 1 || ms[0].To != left || f.path(f.ids["a.jpg"]) != f.src("a.jpg") {
			t.Fatalf("its file there: %v; noted %+v; catalogued at %s; %+v", exists(left), ms, f.path(f.ids["a.jpg"]), a)
		}
	}
	t.Run("flagged the other way, the photo in its place", func(t *testing.T) {
		f, left := setup(t)
		f.flag("a.jpg", store.FlagDelete)
		a := f.apply(FlagApplyOptions{})
		kept(t, f, left, a)
		if !exists(f.src("a.jpg")) || len(a.Failed) == 0 || !strings.Contains(a.Failed[0].Why, "another location is at") {
			t.Fatalf("%+v", a)
		}
	})
	t.Run("flagged the other way, the photo gone from its place", func(t *testing.T) {
		f, left := setup(t)
		f.flag("a.jpg", store.FlagDelete)
		os.Remove(f.src("a.jpg"))
		a := f.apply(FlagApplyOptions{})
		kept(t, f, left, a)
		if exists(f.src("a.jpg")) || len(a.Failed) == 0 || !strings.Contains(a.Failed[0].Why, "another location is at") {
			t.Fatalf("the other drive's file put in its place: %+v", a)
		}
	})
	t.Run("still flagged, the photo gone from its place", func(t *testing.T) {
		f, left := setup(t)
		os.Remove(f.src("a.jpg"))
		a := f.apply(FlagApplyOptions{})
		kept(t, f, left, a)
		if a.Finished != 0 || len(a.Failed) != 1 || !strings.Contains(a.Failed[0].Why, "another location is at") || strings.Contains(a.Failed[0].Why, "prune") {
			t.Fatalf("the other drive's file taken for the photo: %+v", a)
		}
		// the first drive back: the move is finished
		os.Rename(f.cold, f.cold+".new")
		os.Rename(f.cold+".drive", f.cold)
		if _, err := SetFlagDir(f.st, store.FlagSlow, f.cold, true); err != nil {
			t.Fatal(err)
		}
		if a := f.apply(FlagApplyOptions{}); a.Finished != 1 || f.path(f.ids["a.jpg"]) != left {
			t.Fatalf("not finished: %+v", a)
		}
	})
	t.Run("still flagged, the photo in its place", func(t *testing.T) {
		f, left := setup(t)
		a := f.apply(FlagApplyOptions{})
		kept(t, f, left, a)
		// with nothing at its place there, it moves to the new drive
		os.Remove(left)
		if a := f.apply(FlagApplyOptions{}); len(a.Slow) != 1 || f.path(f.ids["a.jpg"]) != left || len(f.movesStarted()) != 0 {
			t.Fatalf("not moved to the new drive: %+v", a)
		}
	})
}

// A photo already in slow storage that is flagged for slow storage again
// is where it was asked to be: nothing is moved, nothing is made below
// the location for it, and the run says it is there already and clears
// its flags, which are done (a dry run only says so).
func TestFlagSlowAgainInSlowStorage(t *testing.T) {
	f := newFlagMoveFixture(t, map[string]string{"2024/a.jpg": "aaa"})
	if _, err := SetFlagDir(f.st, store.FlagSlow, f.cold, true); err != nil {
		t.Fatal(err)
	}
	f.flag("2024/a.jpg", store.FlagSlow)
	if a := f.apply(FlagApplyOptions{}); len(a.Slow) != 1 || len(a.Failed) != 0 {
		t.Fatalf("the first move: %+v", a)
	}
	id := f.ids["2024/a.jpg"]
	at := f.path(id)
	if !store.InDir(at, f.cold) {
		t.Fatalf("not in slow storage: %s", at)
	}
	before := treeOf(t, f.cold)
	_, logged, err := f.st.FlagMoves(10, 0)
	if err != nil {
		t.Fatal(err)
	}
	f.flag("2024/a.jpg", store.FlagSlow)
	for _, o := range []FlagApplyOptions{{DryRun: true}, {}} {
		a := f.apply(o)
		if len(a.Slow) != 0 || len(a.Failed) != 0 || a.Finished != 0 {
			t.Fatalf("flagged again (dry run %v): %+v", o.DryRun, a)
		}
		if got := f.path(id); got != at {
			t.Fatalf("flagged again (dry run %v): catalogued at %s, was at %s", o.DryRun, got, at)
		}
		if after := treeOf(t, f.cold); !reflect.DeepEqual(after, before) {
			t.Fatalf("flagged again (dry run %v): the location changed:\n%v\nwas\n%v", o.DryRun, after, before)
		}
		// it is where its flag says: the decision is done, not left
		// waiting for every run to come
		if len(a.Skipped) != 0 || len(a.Done) != 1 || a.Done[0] != at {
			t.Fatalf("flagged again (dry run %v): left %+v, done %v", o.DryRun, a.Skipped, a.Done)
		}
		if a.Nothing() {
			t.Fatalf("flagged again (dry run %v): nothing to say", o.DryRun)
		}
		still, err := f.st.StillDecided(id, store.FlagSlow)
		if err != nil {
			t.Fatal(err)
		}
		if still != o.DryRun {
			t.Fatalf("flagged again (dry run %v): still decided: %v", o.DryRun, still)
		}
	}
	if _, n, err := f.st.FlagMoves(10, 0); err != nil || n != logged {
		t.Fatalf("%d moves logged, were %d (%v): nothing was moved", n, logged, err)
	}
	if a := f.apply(FlagApplyOptions{}); !a.Nothing() {
		t.Fatalf("the next run: %+v", a)
	}
}

// A photo in slow storage whose flag changed before the run got to it
// keeps its flags, and so does one with a move cut short still noted.
func TestFlagSlowAgainInSlowStorageKeepsOtherFlags(t *testing.T) {
	f := newFlagMoveFixture(t, map[string]string{"2024/a.jpg": "aaa"})
	if _, err := SetFlagDir(f.st, store.FlagSlow, f.cold, true); err != nil {
		t.Fatal(err)
	}
	f.flag("2024/a.jpg", store.FlagSlow)
	if a := f.apply(FlagApplyOptions{}); len(a.Slow) != 1 || len(a.Failed) != 0 {
		t.Fatalf("the first move: %+v", a)
	}
	id := f.ids["2024/a.jpg"]
	at := f.path(id)
	f.flag("2024/a.jpg", store.FlagKeep)
	if a := f.apply(FlagApplyOptions{}); !a.Nothing() {
		t.Fatalf("flagged keep: %+v", a)
	}
	if still, err := f.st.StillDecided(id, store.FlagKeep); err != nil || !still {
		t.Fatalf("flagged keep: still decided %v (%v)", still, err)
	}
	// the store's own check: only a photo still decided for slow storage,
	// still at that path
	if err := f.st.SlowAlready(id, at); err != store.ErrNotDecided {
		t.Fatalf("flagged keep: %v, want ErrNotDecided", err)
	}
	f.flag("2024/a.jpg", store.FlagSlow)
	if err := f.st.SlowAlready(id, at+".elsewhere"); err == nil {
		t.Fatal("a photo catalogued somewhere else was taken for done")
	}
	if still, err := f.st.StillDecided(id, store.FlagSlow); err != nil || !still {
		t.Fatalf("after the refusals: still decided %v (%v)", still, err)
	}
	if err := f.st.SlowAlready(id, at); err != nil {
		t.Fatal(err)
	}
	if still, err := f.st.StillDecided(id, store.FlagSlow); err != nil || still {
		t.Fatalf("done: still decided %v (%v)", still, err)
	}
}

// treeOf lists every file and folder below dir.
func treeOf(t *testing.T, dir string) []string {
	t.Helper()
	var out []string
	err := filepath.WalkDir(dir, func(p string, d os.DirEntry, err error) error {
		if err != nil {
			return err
		}
		out = append(out, p)
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
	return out
}
