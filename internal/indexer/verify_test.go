package indexer

import (
	"context"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/auteursoft/archivis/internal/store"
)

// Verify reads photos again: content as catalogued is recorded as checked;
// content changed with size and date unchanged is corruption, recorded and
// listed; a file edited since (size or date changed) and a missing one are
// not failures; photos whose folder is gone are skipped without stalling
// the rest; the next run starts with those checked longest ago.
func TestVerify(t *testing.T) {
	f := newFlagMoveFixture(t, map[string]string{"ok.jpg": "aaaa", "rot.jpg": "bbbb", "edited.jpg": "cccc", "gone.jpg": "dddd",
		"away/1.jpg": "eeee", "away/2.jpg": "ffff", "z.jpg": "gggg"})
	// rot: same size and date, other content
	rot := f.src("rot.jpg")
	fi, _ := os.Stat(rot)
	os.WriteFile(rot, []byte("BBBB"), 0o644)
	os.Chtimes(rot, fi.ModTime(), fi.ModTime())
	os.WriteFile(f.src("edited.jpg"), []byte("edited, longer"), 0o644)
	os.Remove(f.src("gone.jpg"))
	os.RemoveAll(filepath.Join(f.root, "away"))
	res, err := Verify(context.Background(), f.st, VerifyOptions{})
	if err != nil {
		t.Fatal(err)
	}
	if res.Checked != 3 || res.OK != 2 || len(res.Corrupt) != 1 || res.Corrupt[0].Path != rot || res.Changed != 1 || res.Missing != 3 {
		t.Fatalf("%+v", res)
	}
	if at, ok, _ := f.st.FixityOf(f.ids["ok.jpg"]); at == 0 || !ok {
		t.Fatal("ok.jpg not recorded as checked")
	}
	if at, ok, _ := f.st.FixityOf(f.ids["rot.jpg"]); at == 0 || ok {
		t.Fatal("rot.jpg not recorded as corrupt")
	}
	if at, _, _ := f.st.FixityOf(f.ids["edited.jpg"]); at != 0 {
		t.Fatal("an edited file was recorded as checked")
	}
	// the next run, a while later: those never checked come first (and
	// still can't be), then the oldest checks; a limit counts photos
	// looked at
	f.st.DB.Exec(`UPDATE fixity SET checked_at = checked_at - 100`)
	res, err = Verify(context.Background(), f.st, VerifyOptions{Limit: 5})
	if err != nil || res.Missing+res.Changed != 4 || res.Checked != 1 {
		t.Fatalf("second run: %+v %v", res, err)
	}
	// a deadline already past checks nothing
	if res, _ := Verify(context.Background(), f.st, VerifyOptions{Deadline: time.Now().Add(-time.Second)}); res.Checked != 0 {
		t.Fatalf("past the deadline: %+v", res)
	}
	// below a folder only
	if res, _ := Verify(context.Background(), f.st, VerifyOptions{Dir: filepath.Join(f.root, "away")}); res.Checked != 0 || res.Missing != 2 {
		t.Fatalf("below away: %+v", res)
	}
}

// Photos catalogued with the earlier, size-and-edges fingerprint are
// checked with it.
func TestVerifyLegacyFingerprint(t *testing.T) {
	f := newFlagMoveFixture(t, map[string]string{"old.jpg": "aaaa"})
	p := f.src("old.jpg")
	fi, _ := os.Stat(p)
	legacy, err := LegacyFingerprint(p, fi.Size())
	if err != nil || len(legacy) != 24 {
		t.Fatalf("%q %v", legacy, err)
	}
	f.st.DB.Exec(`UPDATE photos SET fingerprint = ? WHERE id = ?`, legacy, f.ids["old.jpg"])
	res, err := Verify(context.Background(), f.st, VerifyOptions{})
	if err != nil || res.OK != 1 || len(res.Corrupt) != 0 {
		t.Fatalf("%+v %v", res, err)
	}
	_ = store.FlagSlow
}

// A link to a file is catalogued as the file it leads to (the index follows
// it), and is checked as that file.
func TestVerifyFollowsLinksToFiles(t *testing.T) {
	f := newFlagMoveFixture(t, map[string]string{"a.jpg": "aaaa"})
	target := filepath.Join(filepath.Dir(f.root), "elsewhere.jpg")
	os.WriteFile(target, []byte("linked"), 0o644)
	link := filepath.Join(f.root, "link.jpg")
	if err := os.Symlink(target, link); err != nil {
		t.Skipf("no symbolic links here: %v", err)
	}
	fi, _ := os.Stat(link)
	fp, err := Fingerprint(link, fi.Size())
	if err != nil {
		t.Fatal(err)
	}
	r := &store.Result{Photo: store.Photo{Path: link, Size: fi.Size(), MTime: fi.ModTime().Unix(), Fingerprint: fp, Version: store.SchemaVersion}}
	if err := f.st.Save([]*store.Result{r}); err != nil {
		t.Fatal(err)
	}
	res, err := Verify(context.Background(), f.st, VerifyOptions{})
	if err != nil || res.Checked != 2 || res.OK != 2 || res.Changed != 0 {
		t.Fatalf("%+v %v", res, err)
	}
	if at, ok, _ := f.st.FixityOf(r.Photo.ID); at == 0 || !ok {
		t.Fatal("the linked photo was not recorded as checked")
	}
}
