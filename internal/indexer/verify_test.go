package indexer

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"sort"
	"strings"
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
	// the next run, a while later: those checked or tried longest ago come
	// first (here the three checked, then the four tried and still
	// unchecked); a limit counts photos read, so those four, which can't
	// be, are all tried again
	f.st.DB.Exec(`UPDATE fixity SET checked_at = checked_at - 100`)
	f.st.DB.Exec(`UPDATE fixity_tries SET tried_at = tried_at - 50`)
	res, err = Verify(context.Background(), f.st, VerifyOptions{Limit: 5})
	if err != nil || res.Checked != 3 || res.Missing+res.Changed != 4 {
		t.Fatalf("second run: %+v %v", res, err)
	}
	// a deadline already past checks nothing
	if res, _ := Verify(context.Background(), f.st, VerifyOptions{Deadline: time.Now().Add(-time.Second)}); res.Checked != 0 {
		t.Fatalf("past the deadline: %+v", res)
	}
	// below a folder only (a while later again: what was tried this second
	// waits for the next run)
	f.st.DB.Exec(`UPDATE fixity_tries SET tried_at = tried_at - 10`)
	if res, _ := Verify(context.Background(), f.st, VerifyOptions{Dir: filepath.Join(f.root, "away")}); res.Checked != 0 || res.Missing != 2 {
		t.Fatalf("below away: %+v", res)
	}
}

// Photos catalogued with the earlier, size-and-edges fingerprint are
// compared with it (which is no check of their whole content).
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
	if err != nil || res.Edges != 1 || res.OK != 0 || len(res.Corrupt) != 0 {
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

// Photos that can't be checked (not there, edited since, unreadable) are
// tried, and go to the end of the queue like those checked: a drive left
// unplugged doesn't hold every run to the same photos while the rest are
// never checked.
func TestVerifyQueueMovesPastWhatCantBeChecked(t *testing.T) {
	f := newFlagMoveFixture(t, map[string]string{"0a.jpg": "aaaa", "0b.jpg": "bbbb", "0c.jpg": "cccc", "x.jpg": "xxxx", "y.jpg": "yyyy"})
	// the first three in the queue (the lowest ids) are not there
	gone := []string{}
	for _, rel := range []string{"0a.jpg", "0b.jpg", "0c.jpg"} {
		if f.ids[rel] > f.ids["x.jpg"] || f.ids[rel] > f.ids["y.jpg"] {
			t.Skip("ids not in the order assumed")
		}
		os.Remove(f.src(rel))
		gone = append(gone, rel)
	}
	// they don't count toward the limit (it counts photos read), so the
	// first run goes on to the two that are there
	res, err := Verify(context.Background(), f.st, VerifyOptions{Limit: 3})
	if err != nil || res.Missing != 3 || res.Checked != 2 || res.OK != 2 {
		t.Fatalf("first run checked %+v %v: the missing photos held the queue", res, err)
	}
	// and a while later the next starts with one that is there
	f.st.DB.Exec(`UPDATE fixity SET checked_at = checked_at - 100`)
	f.st.DB.Exec(`UPDATE fixity_tries SET tried_at = tried_at - 50`)
	if res, err := Verify(context.Background(), f.st, VerifyOptions{Limit: 1}); err != nil || res.Checked != 1 || res.Missing != 0 {
		t.Fatalf("second run: %+v %v", res, err)
	}
	for _, rel := range gone {
		if at, _, _ := f.st.FixityOf(f.ids[rel]); at != 0 {
			t.Errorf("%s, not there, recorded as checked", rel)
		}
	}
}

// A file that changes while it is read is edited, not corrupted.
func TestVerifyFileChangedWhileRead(t *testing.T) {
	f := newFlagMoveFixture(t, map[string]string{"a.jpg": "aaaa"})
	old := fingerprintOf
	t.Cleanup(func() { fingerprintOf = old })
	fingerprintOf = func(path string, size int64, want string) (string, error) {
		os.WriteFile(path, []byte("an edit, saved now"), 0o644)
		return old(path, size, want)
	}
	res, err := Verify(context.Background(), f.st, VerifyOptions{})
	if err != nil || len(res.Corrupt) != 0 || res.Changed != 1 {
		t.Fatalf("%+v %v", res, err)
	}
	if at, _, _ := f.st.FixityOf(f.ids["a.jpg"]); at != 0 {
		t.Fatal("recorded as checked")
	}
}

// rewrite gives the file other content, its date kept (as a failing drive
// does, or a tool that keeps dates).
func rewrite(t *testing.T, path, body string) {
	t.Helper()
	fi, err := os.Stat(path)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, []byte(body), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.Chtimes(path, fi.ModTime(), fi.ModTime()); err != nil {
		t.Fatal(err)
	}
}

// indexAgain catalogues the file at path as the index does when it reads it
// again (forced, or its date touched): with what it holds now.
func indexAgain(t *testing.T, st *store.Store, path string) int64 {
	t.Helper()
	fi, err := os.Stat(path)
	if err != nil {
		t.Fatal(err)
	}
	fp, err := Fingerprint(path, fi.Size())
	if err != nil {
		t.Fatal(err)
	}
	r := &store.Result{Photo: store.Photo{Path: path, Size: fi.Size(), MTime: fi.ModTime().Unix(), Fingerprint: fp, Version: store.SchemaVersion}}
	if err := st.Save([]*store.Result{r}); err != nil {
		t.Fatal(err)
	}
	return r.Photo.ID
}

// verifyLater is Verify of everything a while after the last run (a run
// does not check again what was checked in its own second).
func verifyLater(t *testing.T, st *store.Store) (VerifyResult, error) {
	t.Helper()
	for _, q := range []string{`UPDATE fixity SET checked_at = checked_at - 100`, `UPDATE fixity_tries SET tried_at = tried_at - 100`} {
		if _, err := st.DB.Exec(q); err != nil {
			t.Fatal(err)
		}
	}
	return Verify(context.Background(), st, VerifyOptions{})
}

// A corrupted photo stays corrupted when the index reads its file again
// (forced, its date touched, its folder renamed) and catalogues it with
// what it holds now: verify does not then find it "as catalogued". Only the
// content first catalogued, back in the file, clears it.
func TestVerifyFailureStaysWhenIndexedAgain(t *testing.T) {
	f := newFlagMoveFixture(t, map[string]string{"ok.jpg": "aaaa", "rot.jpg": "bbbb"})
	p := f.src("rot.jpg")
	id := f.ids["rot.jpg"]
	rewrite(t, p, "BBBB")
	corrupt := func(when, path string, id int64) {
		t.Helper()
		res, err := verifyLater(t, f.st)
		if err != nil || res.Checked != 2 || res.OK != 1 || len(res.Corrupt) != 1 || res.Corrupt[0].Path != path {
			t.Fatalf("%s: %+v %v", when, res, err)
		}
		if at, ok, _ := f.st.FixityOf(id); at == 0 || ok {
			t.Fatalf("%s: recorded %d %v, want a failure", when, at, ok)
		}
	}
	corrupt("found", p, id)
	indexAgain(t, f.st, p)
	if at, ok, _ := f.st.FixityOf(id); at == 0 || ok {
		t.Fatalf("indexed again: recorded %d %v, want a failure", at, ok)
	}
	corrupt("indexed again", p, id)
	corrupt("and checked once more", p, id)
	// its folder renamed: catalogued anew under the new name, the old pruned
	moved := filepath.Join(f.root, "moved", "rot.jpg")
	os.MkdirAll(filepath.Dir(moved), 0o755)
	if err := os.Rename(p, moved); err != nil {
		t.Fatal(err)
	}
	p, id = moved, indexAgain(t, f.st, moved)
	if id == f.ids["rot.jpg"] {
		t.Fatal("the renamed file kept its row")
	}
	f.st.DB.Exec(`DELETE FROM photos WHERE id = ?`, f.ids["rot.jpg"])
	corrupt("renamed", p, id)
	// it goes on changing, and is indexed again
	rewrite(t, p, "XXXX")
	corrupt("changed again", p, id)
	indexAgain(t, f.st, p)
	corrupt("changed and indexed again", p, id)
	// restored from a backup, its date as it was
	rewrite(t, p, "bbbb")
	for _, when := range []string{"restored", "restored, checked again"} {
		res, err := verifyLater(t, f.st)
		if err != nil || res.OK != 2 || len(res.Corrupt) != 0 {
			t.Fatalf("%s: %+v %v", when, res, err)
		}
		if at, ok, _ := f.st.FixityOf(id); at == 0 || !ok {
			t.Fatalf("%s: recorded %d %v, want a check that passed", when, at, ok)
		}
	}
	indexAgain(t, f.st, p)
	if res, err := verifyLater(t, f.st); err != nil || res.OK != 2 || len(res.Corrupt) != 0 {
		t.Fatalf("restored and indexed again: %+v %v", res, err)
	}
	if fs, _ := f.st.FixityFailures(10); len(fs) != 0 {
		t.Fatalf("failures left: %+v", fs)
	}
}

// A photo catalogued with the earlier size-and-edges fingerprint, found
// corrupted, stays so when indexed again (with a whole-content fingerprint,
// as the index gives), and is cleared when its content is back.
func TestVerifyLegacyFailureStaysWhenIndexedAgain(t *testing.T) {
	f := newFlagMoveFixture(t, map[string]string{"old.jpg": "aaaa"})
	p, id := f.src("old.jpg"), f.ids["old.jpg"]
	legacy, err := LegacyFingerprint(p, 4)
	if err != nil {
		t.Fatal(err)
	}
	f.st.DB.Exec(`UPDATE photos SET fingerprint = ? WHERE id = ?`, legacy, id)
	rewrite(t, p, "AAAA")
	if res, err := verifyLater(t, f.st); err != nil || len(res.Corrupt) != 1 {
		t.Fatalf("%+v %v", res, err)
	}
	indexAgain(t, f.st, p)
	if res, err := verifyLater(t, f.st); err != nil || len(res.Corrupt) != 1 {
		t.Fatalf("indexed again: %+v %v", res, err)
	}
	rewrite(t, p, "aaaa")
	if res, err := verifyLater(t, f.st); err != nil || len(res.Corrupt) != 0 {
		t.Fatalf("restored: %+v %v", res, err)
	}
	if at, ok, _ := f.st.FixityOf(id); at == 0 || !ok {
		t.Fatalf("restored: recorded %d %v", at, ok)
	}
}

// The owner accepts a photo found changed (edited on purpose with its date
// kept): only once it is catalogued with what it holds, and then it is
// checked against that from there on.
func TestVerifyAccept(t *testing.T) {
	f := newFlagMoveFixture(t, map[string]string{"edit.jpg": "aaaa", "ok.jpg": "bbbb"})
	p, id := f.src("edit.jpg"), f.ids["edit.jpg"]
	if err := Accept(f.st, p); err == nil {
		t.Fatal("accepted a photo never found changed")
	}
	rewrite(t, p, "AAAA")
	if res, err := verifyLater(t, f.st); err != nil || len(res.Corrupt) != 1 {
		t.Fatalf("%+v %v", res, err)
	}
	if err := Accept(f.st, p); err == nil || !strings.Contains(err.Error(), "index") {
		t.Fatalf("accepted while catalogued with its earlier content: %v", err)
	}
	if at, ok, _ := f.st.FixityOf(id); at == 0 || ok {
		t.Fatal("a refusal cleared the failure")
	}
	indexAgain(t, f.st, p)
	if _, ok, _ := f.st.FixityOf(id); ok {
		t.Fatal("indexing it again cleared the failure")
	}
	if err := Accept(f.st, p); err != nil {
		t.Fatal(err)
	}
	if at, ok, _ := f.st.FixityOf(id); at == 0 || !ok {
		t.Fatalf("accepted: recorded %d %v", at, ok)
	}
	for range 2 {
		if res, err := verifyLater(t, f.st); err != nil || res.OK != 2 || len(res.Corrupt) != 0 {
			t.Fatalf("after accepting: %+v %v", res, err)
		}
	}
	// what is accepted is that content: changed again, it is corrupted
	rewrite(t, p, "ZZZZ")
	if res, err := verifyLater(t, f.st); err != nil || len(res.Corrupt) != 1 {
		t.Fatalf("changed after accepting: %+v %v", res, err)
	}
	if err := Accept(f.st, filepath.Join(f.root, "none.jpg")); err == nil {
		t.Fatal("accepted a file not catalogued")
	}
}

// A corrupted photo restored from a backup is cleared by the next run,
// however few photos it checks: failures are checked first.
func TestVerifyChecksFailuresFirst(t *testing.T) {
	f := newFlagMoveFixture(t, map[string]string{"a.jpg": "aaaa", "b.jpg": "bbbb", "c.jpg": "cccc", "rot.jpg": "rrrr"})
	if res, err := Verify(context.Background(), f.st, VerifyOptions{}); err != nil || res.OK != 4 {
		t.Fatalf("%+v %v", res, err)
	}
	f.st.DB.Exec(`UPDATE fixity SET checked_at = checked_at - 1000`)
	p, id := f.src("rot.jpg"), f.ids["rot.jpg"]
	rewrite(t, p, "RRRR")
	if res, err := Verify(context.Background(), f.st, VerifyOptions{}); err != nil || len(res.Corrupt) != 1 {
		t.Fatalf("%+v %v", res, err)
	}
	rewrite(t, p, "rrrr") // restored; the next night's run has time for one photo
	f.st.DB.Exec(`UPDATE fixity SET checked_at = checked_at - 100`)
	res, err := Verify(context.Background(), f.st, VerifyOptions{Limit: 1})
	if err != nil || res.Checked != 1 {
		t.Fatalf("%+v %v", res, err)
	}
	if at, ok, _ := f.st.FixityOf(id); at == 0 || !ok {
		t.Fatal("the restored photo is still recorded as corrupted: the run checked another")
	}
}

// A photo catalogued with the earlier size-and-edges fingerprint can only
// be compared by those: damage in the middle of its file does not show, so
// a match is not a check of its content, and is counted apart.
func TestVerifyLegacyMatchIsEdgesOnly(t *testing.T) {
	body := make([]byte, 300<<10)
	for i := range body {
		body[i] = byte(i)
	}
	f := newFlagMoveFixture(t, map[string]string{"old.jpg": string(body), "new.jpg": "aaaa"})
	p, id := f.src("old.jpg"), f.ids["old.jpg"]
	legacy, err := LegacyFingerprint(p, int64(len(body)))
	if err != nil {
		t.Fatal(err)
	}
	f.st.DB.Exec(`UPDATE photos SET fingerprint = ? WHERE id = ?`, legacy, id)
	body[150<<10] ^= 0xff // rot the edges don't cover
	rewrite(t, p, string(body))
	res, err := Verify(context.Background(), f.st, VerifyOptions{})
	if err != nil || res.Checked != 1 || res.OK != 1 || res.Edges != 1 || len(res.Corrupt) != 0 {
		t.Fatalf("%+v %v: a match of size and edges counted as a check of the content", res, err)
	}
	s, err := f.st.FixityStatusOf("")
	if err != nil || s.Checked != 1 || s.Edges != 1 || s.Checked7 != 1 || s.Failed != 0 {
		t.Fatalf("status %+v %v: a match of size and edges counted as checked", s, err)
	}
	if x, err := f.st.Fixity(id); err != nil || x.At == 0 || !x.OK || !x.Edges {
		t.Fatalf("recorded %+v %v", x, err)
	}
	if x, _ := f.st.Fixity(f.ids["new.jpg"]); x.At == 0 || !x.OK || x.Edges {
		t.Fatalf("the photo with a whole-content fingerprint: %+v", x)
	}
	// it takes its turn in the queue like a photo checked
	if q, _ := f.st.VerifyQueue("", 1<<40, store.ToVerify{}, 10); len(q) != 2 || q[0].Key == 0 || q[1].Key == 0 {
		t.Fatalf("queue: %+v", q)
	}
	// damage its edges cover is found
	body[0] ^= 0xff
	rewrite(t, p, string(body))
	if res, err := verifyLater(t, f.st); err != nil || len(res.Corrupt) != 1 || res.Edges != 0 || res.Checked != 2 {
		t.Fatalf("its first bytes damaged: %+v %v", res, err)
	}
	if s, _ := f.st.FixityStatusOf(""); s.Failed != 1 || s.Edges != 0 || s.Checked != 2 {
		t.Fatalf("status with the failure: %+v", s)
	}
}

// A file that is there, with its size and date as catalogued, and can't be
// read (a failing drive) is a failure, recorded: not a photo passed over.
func TestVerifyReadErrorIsAFailure(t *testing.T) {
	f := newFlagMoveFixture(t, map[string]string{"a.jpg": "aaaa", "bad.jpg": "bbbb", "went.jpg": "cccc"})
	bad, went := f.src("bad.jpg"), f.src("went.jpg")
	old := fingerprintOf
	t.Cleanup(func() { fingerprintOf = old })
	fingerprintOf = func(path string, size int64, want string) (string, error) {
		switch path {
		case bad:
			return "", errors.New("read " + path + ": input/output error")
		case went: // its drive unplugged while it was read
			os.Remove(path)
			return "", errors.New("read " + path + ": input/output error")
		}
		return old(path, size, want)
	}
	res, err := Verify(context.Background(), f.st, VerifyOptions{})
	if at, ok, _ := f.st.FixityOf(f.ids["bad.jpg"]); at == 0 || ok {
		t.Fatalf("the file that can't be read: recorded %d %v, want a failure", at, ok)
	}
	if err != nil || res.Checked != 1 || res.OK != 1 || res.Missing != 1 || len(res.ReadErrors) != 1 || res.ReadErrors[0].Path != bad || res.Failed() != 1 || len(res.Unreadable) != 0 {
		t.Fatalf("%+v %v", res, err)
	}
	if at, _, _ := f.st.FixityOf(f.ids["went.jpg"]); at != 0 {
		t.Fatal("a file gone while it was read is recorded as checked")
	}
	if x, err := f.st.Fixity(f.ids["bad.jpg"]); err != nil || x.OK || !strings.Contains(x.Error, "input/output error") {
		t.Fatalf("recorded %+v %v", x, err)
	}
	if x, _ := f.st.Fixity(f.ids["a.jpg"]); !x.OK || x.Error != "" {
		t.Fatalf("the photo read: %+v", x)
	}
	// not a photo checked, nor one whose content changed
	s, err := f.st.FixityStatusOf("")
	if err != nil || s.Checked != 1 || s.Unread != 1 || s.Failed != 0 || s.Checked7 != 1 {
		t.Fatalf("status %+v %v", s, err)
	}
	if fs, _ := f.st.FixityFailures(10); len(fs) != 1 || fs[0].Path != bad || !strings.Contains(fs[0].Error, "input/output error") {
		t.Fatalf("failures: %+v", fs)
	}
	// tried again first in the next run; read, it is a photo checked
	if q, _ := f.st.VerifyQueue("", 1<<40, store.ToVerify{}, 10); len(q) != 3 || q[0].ID != f.ids["bad.jpg"] || q[0].Key != 0 {
		t.Fatalf("queue: %+v", q)
	}
	fingerprintOf = old
	if res, err := verifyLater(t, f.st); err != nil || res.OK != 2 || res.Failed() != 0 {
		t.Fatalf("readable again: %+v %v", res, err)
	}
	if x, _ := f.st.Fixity(f.ids["bad.jpg"]); !x.OK || x.Error != "" {
		t.Fatalf("readable again: %+v", x)
	}
	if fs, _ := f.st.FixityFailures(10); len(fs) != 0 {
		t.Fatalf("failures left: %+v", fs)
	}
}

// A limit counts the photos read: those that can't be reached (a drive not
// mounted) don't use it up, so a run doesn't spend its whole limit on them
// and check nothing. A run still ends when the queue does.
func TestVerifyLimitCountsPhotosRead(t *testing.T) {
	files := map[string]string{}
	for _, n := range []string{"a", "b", "c", "d", "e", "f", "g"} {
		files[n+".jpg"] = n + n + n + n
	}
	f := newFlagMoveFixture(t, files)
	// the four first in the queue (the lowest ids) are not there
	var rels []string
	for rel := range files {
		rels = append(rels, rel)
	}
	sort.Slice(rels, func(i, j int) bool { return f.ids[rels[i]] < f.ids[rels[j]] })
	for _, rel := range rels[:4] {
		os.Remove(f.src(rel))
	}
	res, err := Verify(context.Background(), f.st, VerifyOptions{Limit: 2})
	if err != nil || res.Checked != 2 || res.OK != 2 || res.Missing != 4 {
		t.Fatalf("the photos not there used the limit up: %+v %v", res, err)
	}
	// a while later: the one never checked, and the one checked longest ago
	f.st.DB.Exec(`UPDATE fixity SET checked_at = checked_at - 100`)
	f.st.DB.Exec(`UPDATE fixity_tries SET tried_at = tried_at - 50`)
	if res, err := Verify(context.Background(), f.st, VerifyOptions{Limit: 2}); err != nil || res.Checked != 2 {
		t.Fatalf("second run: %+v %v", res, err)
	}
	for _, rel := range rels[4:] {
		if at, ok, _ := f.st.FixityOf(f.ids[rel]); at == 0 || !ok {
			t.Errorf("%s not checked after two runs", rel)
		}
	}
	// more allowed than can be read: the run ends with the queue
	if res, err := verifyLater(t, f.st); err != nil || res.Checked != 3 || res.Missing != 4 {
		t.Fatalf("no limit: %+v %v", res, err)
	}
	f.st.DB.Exec(`UPDATE fixity SET checked_at = checked_at - 100`)
	f.st.DB.Exec(`UPDATE fixity_tries SET tried_at = tried_at - 100`)
	if res, err := Verify(context.Background(), f.st, VerifyOptions{Limit: 10}); err != nil || res.Checked != 3 || res.Missing != 4 {
		t.Fatalf("a limit above what can be read: %+v %v", res, err)
	}
}

// An index can run while verify does. A photo the index catalogued again
// while verify was reading its file (here: found moved, its record at a new
// path) gets no result from that read, and is not put to the end of the
// queue: the next run checks it as it is catalogued now.
func TestVerifyRecordsNothingForAPhotoIndexedMeanwhile(t *testing.T) {
	f := newFlagMoveFixture(t, map[string]string{"a.jpg": "aaaa", "b.jpg": "bbbb"})
	id := f.ids["a.jpg"]
	moved := f.src("moved.jpg")
	old := fingerprintOf
	t.Cleanup(func() { fingerprintOf = old })
	fingerprintOf = func(path string, size int64, want string) (string, error) {
		if path == f.src("a.jpg") {
			// the index, meanwhile: a copy of the file found elsewhere,
			// and the photo's record moved to it
			fi, _ := os.Stat(path)
			os.WriteFile(moved, []byte("aaaa"), 0o644)
			os.Chtimes(moved, fi.ModTime(), fi.ModTime())
			if err := f.st.MovePath(id, moved, fi.ModTime().Unix()); err != nil {
				t.Error(err)
			}
		}
		return old(path, size, want)
	}
	res, err := Verify(context.Background(), f.st, VerifyOptions{})
	if err != nil || res.Checked != 1 || res.OK != 1 || len(res.Corrupt) != 0 || res.Changed != 1 {
		t.Fatalf("%+v %v", res, err)
	}
	if at, _, _ := f.st.FixityOf(id); at != 0 {
		t.Fatal("a photo catalogued again during the read was recorded as checked")
	}
	var tries int
	f.st.DB.QueryRow(`SELECT COUNT(*) FROM fixity_tries WHERE photo_id = ?`, id).Scan(&tries)
	if tries != 0 {
		t.Fatal("it was put to the end of the queue")
	}
	fingerprintOf = old
	if res, err := verifyLater(t, f.st); err != nil || res.Checked != 2 || res.OK != 2 {
		t.Fatalf("the next run: %+v %v", res, err)
	}
	if at, ok, _ := f.st.FixityOf(id); at == 0 || !ok {
		t.Fatal("not checked at its new path by the next run")
	}
}

// A limit below the size of a batch of the queue leaves no photo out: the
// queue is listed anew by each run, those checked longest ago (or never)
// first, so runs of three go through seven photos before any is checked a
// second time.
func TestVerifyLimitedRunsReachEveryPhoto(t *testing.T) {
	files := map[string]string{}
	for _, n := range []string{"1", "2", "3", "4", "5", "6", "7"} {
		files[n+".jpg"] = "photo " + n
	}
	f := newFlagMoveFixture(t, files)
	seen := map[int64]int{}
	for run := 1; run <= 3; run++ {
		res, err := Verify(context.Background(), f.st, VerifyOptions{Limit: 3})
		want := 3
		if run == 3 {
			want = 1 // the last one never checked; then the limit goes on to those checked first
		}
		if err != nil || res.Checked != 3 || res.OK != 3 {
			t.Fatalf("run %d: %+v %v", run, res, err)
		}
		fresh := 0
		for _, id := range f.ids {
			at, ok, _ := f.st.FixityOf(id)
			if at != 0 && ok && seen[id] == 0 {
				seen[id] = run
				fresh++
			}
		}
		if fresh != want {
			t.Fatalf("run %d checked %d photos for the first time, want %d (so far %v)", run, fresh, want, seen)
		}
		// a while passes between runs
		f.st.DB.Exec(`UPDATE fixity SET checked_at = checked_at - 100`)
	}
	if len(seen) != len(f.ids) {
		t.Fatalf("after three runs of three, checked %d of %d", len(seen), len(f.ids))
	}
}

// A file overwritten with the content of another photo, its date kept, is
// corrupted; the other photo, whose own content that is, is not: not while
// it has yet to be checked itself, not when it is, and not after the damaged
// file is indexed again as it is.
func TestVerifyCorruptedIntoAnotherPhotosContent(t *testing.T) {
	f := newFlagMoveFixture(t, map[string]string{"x/a.jpg": "aaaa", "y/b.jpg": "bbbb"})
	a, b := f.src("x/a.jpg"), f.src("y/b.jpg")
	// catalogued as the index does, b with a date of its own
	fi, _ := os.Stat(b)
	other := fi.ModTime().Add(-48 * time.Hour)
	os.Chtimes(b, other, other)
	ida, idb := indexAgain(t, f.st, a), indexAgain(t, f.st, b)
	rewrite(t, a, "bbbb")
	// a's folder alone is checked first: b has no check of its own yet
	res, err := Verify(context.Background(), f.st, VerifyOptions{Dir: filepath.Dir(a)})
	if err != nil || len(res.Corrupt) != 1 || res.Corrupt[0].Path != a {
		t.Fatalf("%+v %v", res, err)
	}
	if at, ok, _ := f.st.FixityOf(idb); at != 0 || ok {
		t.Fatalf("the photo whose content it is, not yet checked, reads checked at %d, ok %v", at, ok)
	}
	if fs, _ := f.st.FixityFailures(10); len(fs) != 1 || fs[0].ID != ida {
		t.Fatalf("failures: %+v", fs)
	}
	res, err = verifyLater(t, f.st)
	if err != nil || len(res.Corrupt) != 1 || res.Corrupt[0].Path != a || res.OK != 1 {
		t.Fatalf("everything checked: %+v %v", res, err)
	}
	if at, ok, _ := f.st.FixityOf(idb); at == 0 || !ok {
		t.Fatalf("the photo whose content it is: %d %v", at, ok)
	}
	indexAgain(t, f.st, a) // forced: catalogued with b's content
	res, err = verifyLater(t, f.st)
	if err != nil || len(res.Corrupt) != 1 || res.Corrupt[0].Path != a || res.OK != 1 {
		t.Fatalf("after the damaged file was indexed again: %+v %v", res, err)
	}
	if at, ok, _ := f.st.FixityOf(ida); at == 0 || ok {
		t.Fatalf("the damaged one: %d %v", at, ok)
	}
	// accepted, the damaged one is sound, and the other still is
	if err := Accept(f.st, a); err != nil {
		t.Fatal(err)
	}
	if res, err := verifyLater(t, f.st); err != nil || len(res.Corrupt) != 0 || res.OK != 2 {
		t.Fatalf("after accepting it: %+v %v", res, err)
	}
}

// A file corrupted into exactly the content of another photo whose file has
// the same date: the other photo is still not a failure (the marker is of
// the corrupted file by its name too).
func TestVerifyCorruptedIntoAnotherPhotosContentOfTheSameDate(t *testing.T) {
	f := newFlagMoveFixture(t, map[string]string{"x/a.jpg": "aaaa", "y/b.jpg": "bbbb"})
	a, b := f.src("x/a.jpg"), f.src("y/b.jpg")
	fi, _ := os.Stat(a)
	os.Chtimes(b, fi.ModTime(), fi.ModTime())
	ida, idb := indexAgain(t, f.st, a), indexAgain(t, f.st, b)
	rewrite(t, a, "bbbb")
	res, err := Verify(context.Background(), f.st, VerifyOptions{Dir: filepath.Dir(a)})
	if err != nil || len(res.Corrupt) != 1 || res.Corrupt[0].Path != a {
		t.Fatalf("%+v %v", res, err)
	}
	if at, ok, _ := f.st.FixityOf(idb); at != 0 || ok {
		t.Fatalf("the photo whose content it is, with the same date, not yet checked, reads checked at %d, ok %v", at, ok)
	}
	if fs, _ := f.st.FixityFailures(10); len(fs) != 1 || fs[0].ID != ida {
		t.Fatalf("failures: %+v", fs)
	}
	indexAgain(t, f.st, a) // forced: catalogued with b's content
	if fs, _ := f.st.FixityFailures(10); len(fs) != 1 || fs[0].ID != ida {
		t.Fatalf("failures once the damaged file was indexed again: %+v", fs)
	}
	res, err = verifyLater(t, f.st)
	if err != nil || len(res.Corrupt) != 1 || res.Corrupt[0].Path != a || res.OK != 1 {
		t.Fatalf("everything checked: %+v %v", res, err)
	}
}
