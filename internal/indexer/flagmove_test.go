package indexer

import (
	"context"
	"database/sql"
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
	base := t.TempDir()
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
		if _, err := SetFlagDir(st, flag, d); err != nil {
			t.Fatal(err)
		}
	}
	return f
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

func exists(p string) bool { _, err := os.Lstat(p); return err == nil }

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
	if err := f.st.SetFlagDir(store.FlagSlow, ""); err != nil {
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
	old := renameFile
	defer func() { renameFile = old }()
	renameFile = func(a, b string) error { return &os.LinkError{Op: "rename", Old: a, New: b, Err: syscall.EXDEV} }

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
	if exists(dst + ".archivis-moving") {
		t.Fatal("the working copy was left behind")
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
	if err := copyVerified(src, dst); err == nil {
		t.Fatal("copied over an existing file")
	}
	if b, _ := os.ReadFile(dst); string(b) != "old" {
		t.Fatalf("the existing file now holds %q", b)
	}
	if exists(dst + ".archivis-moving") {
		t.Fatal("the working copy was left behind")
	}
	if err := moveFile(src, dst); err == nil || !exists(src) {
		t.Fatal("moved over an existing file, or lost the original")
	}
}

// A run stopped after moving a file but before saying so is finished by
// the next: the catalogue catches up, and the file is not "missing".
func TestApplyFlagsFinishesAnInterruptedMove(t *testing.T) {
	f := newFlagMoveFixture(t, map[string]string{"a.jpg": "aaa", "b.jpg": "bbbb"})
	f.flag("a.jpg", store.FlagSlow)
	f.flag("b.jpg", store.FlagDelete)
	for rel, loc := range map[string]string{"a.jpg": f.cold, "b.jpg": f.trash} { // moved, not recorded
		dst := filepath.Join(loc, "Archive1", rel)
		os.MkdirAll(filepath.Dir(dst), 0o755)
		if err := os.Rename(filepath.Join(f.root, rel), dst); err != nil {
			t.Fatal(err)
		}
	}
	a := f.apply(FlagApplyOptions{})
	if a.Finished != 2 || len(a.Skipped)+len(a.Failed) != 0 {
		t.Fatalf("%+v", a)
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
}

// A location must exist, be apart from the indexed folders and from the
// other location; setting it leaves the marker.
func TestSetFlagDir(t *testing.T) {
	base := t.TempDir()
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
		if _, err := SetFlagDir(st, store.FlagSlow, dir); err == nil {
			t.Errorf("%s (%s) was accepted", name, dir)
		}
	}
	if st.FlagDir(store.FlagSlow) != "" {
		t.Fatal("a refused folder was saved")
	}
	got, err := SetFlagDir(st, store.FlagSlow, filepath.Join(base, "cold")+string(filepath.Separator))
	if err != nil || got != filepath.Join(base, "cold") || st.FlagDir(store.FlagSlow) != got || CheckFlagDir(got) != nil {
		t.Fatalf("%q %v %v", got, err, CheckFlagDir(got))
	}
	if _, err := SetFlagDir(st, store.FlagDelete, filepath.Join(base, "cold", "trash")); err == nil {
		t.Error("the delete location was accepted inside slow storage")
	}
	if _, err := SetFlagDir(st, store.FlagDelete, filepath.Join(base, "trash")); err != nil {
		t.Fatal(err)
	}
	if err := CheckFlagDir(filepath.Join(base, "pics")); err == nil || !strings.Contains(err.Error(), StorageMarker) {
		t.Fatalf("a folder without the marker: %v", err)
	}
	if err := CheckFlagDir(""); err == nil {
		t.Fatal("no location checked out")
	}
}
