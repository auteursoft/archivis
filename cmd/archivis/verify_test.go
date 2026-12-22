package main

import (
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/auteursoft/archivis/internal/indexer"
	"github.com/auteursoft/archivis/internal/store"
)

// verifyOut runs fn and returns what it printed.
func verifyOut(t *testing.T, fn func() error) (string, error) {
	t.Helper()
	r, w, err := os.Pipe()
	if err != nil {
		t.Fatal(err)
	}
	old := os.Stdout
	os.Stdout = w
	done := make(chan string)
	go func() { b, _ := io.ReadAll(r); done <- string(b) }()
	err = fn()
	w.Close()
	os.Stdout = old
	return <-done, err
}

// verify reads photos again, fails when one is corrupted, and verify status
// lists it with how many photos have no other copy.
func TestVerifyCommand(t *testing.T) {
	g, root, _ := flagsCatalogue(t)
	out, err := verifyOut(t, func() error { return runVerify(g, nil) })
	if err != nil || !strings.Contains(out, "verify: 2 photos read again, 2 as catalogued") {
		t.Fatalf("%v\n%s", err, out)
	}
	withStore(t, g, func(st *store.Store) { // a while later
		st.DB.Exec(`UPDATE fixity SET checked_at = checked_at - 100`)
	})
	p := filepath.Join(root, "a.jpg")
	fi, _ := os.Stat(p)
	b, _ := os.ReadFile(p)
	b[0] ^= 0xff
	os.WriteFile(p, b, 0o644)
	os.Chtimes(p, fi.ModTime(), fi.ModTime())
	out, err = verifyOut(t, func() error { return runVerify(g, []string{"--all"}) })
	if err == nil || !strings.Contains(out, "error: verify: "+p) {
		t.Fatalf("a corrupted photo: %v\n%s", err, out)
	}
	out, err = verifyOut(t, func() error { return runVerify(g, []string{"status"}) })
	if err != nil || !strings.Contains(out, "2 photos; 2 checked") || !strings.Contains(out, "CORRUPT  "+p) || !strings.Contains(out, "2 photos have no other copy") || !strings.Contains(out, "1 photo's content was found changed") {
		t.Fatalf("status: %v\n%s", err, out)
	}
	if out, _ := verifyOut(t, func() error { return runVerify(g, []string{"status", "--collection", filepath.Join(root, "sub")}) }); strings.Contains(out, "CORRUPT") {
		t.Fatalf("status of another folder lists it:\n%s", out)
	}
	if err := runVerify(g, []string{"nonsense"}); err == nil {
		t.Fatal("an unknown argument")
	}
}

// index --verify fails the run when checking could not be done or recorded
// (so a nightly job shows it), but not when the run was stopped or its time
// ran out.
func TestVerifyAfterIndex(t *testing.T) {
	g, _, _ := flagsCatalogue(t)
	st, err := store.Open(indexer.Layout{Dir: g.data}.DB())
	if err != nil {
		t.Fatal(err)
	}
	if err := verifyAfterIndex(context.Background(), st, time.Minute, io.Discard); err != nil {
		t.Fatalf("a run that worked: %v", err)
	}
	st.Close() // every query now fails
	var out strings.Builder
	if err := verifyAfterIndex(context.Background(), st, time.Minute, &out); err == nil || !strings.Contains(out.String(), "verify stopped") {
		t.Fatalf("a run that failed: %v\n%s", err, out.String())
	}
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	if err := verifyAfterIndex(ctx, st, time.Minute, io.Discard); err != nil {
		t.Fatalf("a run stopped: %v", err)
	}
}

// A corrupted photo indexed again as it is stays corrupted in verify and in
// verify status; verify accept clears it, once the catalogue holds what the
// file does, and not before.
func TestVerifyAcceptCommand(t *testing.T) {
	g, root, _ := flagsCatalogue(t)
	p := filepath.Join(root, "a.jpg")
	fi, _ := os.Stat(p)
	os.WriteFile(p, []byte("PHOTO a.jpg"), 0o644)
	os.Chtimes(p, fi.ModTime(), fi.ModTime())
	if _, err := verifyOut(t, func() error { return runVerify(g, nil) }); err == nil {
		t.Fatal("a corrupted photo passed")
	}
	if out, err := verifyOut(t, func() error { return runVerify(g, []string{"accept", p}) }); err == nil || !strings.Contains(out, "index --force") {
		t.Fatalf("accepted before it was indexed again: %v\n%s", err, out)
	}
	withStore(t, g, func(st *store.Store) { // index --force, a while later
		fp, _ := indexer.Fingerprint(p, fi.Size())
		if err := st.Save([]*store.Result{{Photo: store.Photo{Path: p, Size: fi.Size(), MTime: fi.ModTime().Unix(), Fingerprint: fp, Version: store.SchemaVersion}}}); err != nil {
			t.Fatal(err)
		}
		st.DB.Exec(`UPDATE fixity SET checked_at = checked_at - 100`)
	})
	out, err := verifyOut(t, func() error { return runVerify(g, nil) })
	if err == nil || !strings.Contains(out, "error: verify: "+p) {
		t.Fatalf("indexed again, it passed: %v\n%s", err, out)
	}
	if out, _ := verifyOut(t, func() error { return runVerify(g, []string{"status"}) }); !strings.Contains(out, "CORRUPT  "+p) {
		t.Fatalf("status after indexing again:\n%s", out)
	}
	if _, err := verifyOut(t, func() error { return runVerify(g, []string{"accept"}) }); err == nil {
		t.Fatal("accept without a photo")
	}
	out, err = verifyOut(t, func() error { return runVerify(g, []string{"accept", p}) })
	if err != nil || !strings.Contains(out, p) {
		t.Fatalf("accept: %v\n%s", err, out)
	}
	if out, _ := verifyOut(t, func() error { return runVerify(g, []string{"status"}) }); !strings.Contains(out, "no photo's content was found changed") {
		t.Fatalf("status after accepting:\n%s", out)
	}
	if _, err := verifyOut(t, func() error { return runVerify(g, []string{"accept", p}) }); err == nil {
		t.Fatal("accepted a photo not corrupted")
	}
}

// A photo catalogued with the earlier size-and-edges fingerprint is not
// reported as read again and as catalogued, by verify or by verify status:
// it is counted apart, with what that means.
func TestVerifyCommandEdgesOnly(t *testing.T) {
	g, root, ids := flagsCatalogue(t)
	p := filepath.Join(root, "a.jpg")
	fi, _ := os.Stat(p)
	legacy, err := indexer.LegacyFingerprint(p, fi.Size())
	if err != nil {
		t.Fatal(err)
	}
	withStore(t, g, func(st *store.Store) {
		st.DB.Exec(`UPDATE photos SET fingerprint = ? WHERE id = ?`, legacy, ids["a.jpg"])
	})
	out, err := verifyOut(t, func() error { return runVerify(g, nil) })
	if err != nil || !strings.Contains(out, "verify: 1 photos read again, 1 as catalogued") || !strings.Contains(out, "1 compared by size and edges only") {
		t.Fatalf("%v\n%s", err, out)
	}
	out, err = verifyOut(t, func() error { return runVerify(g, []string{"status"}) })
	if err != nil || !strings.Contains(out, "2 photos; 1 checked") || !strings.Contains(out, "1 more compared by size and edges only") {
		t.Fatalf("status: %v\n%s", err, out)
	}
}

// A photo that is there and can't be read is an error in what verify
// prints, fails the command, and is listed by verify status as its own
// kind of failure.
func TestVerifyCommandReadError(t *testing.T) {
	g, root, ids := flagsCatalogue(t)
	p := filepath.Join(root, "a.jpg")
	res := indexer.VerifyResult{Checked: 1, OK: 1, ReadErrors: []indexer.VerifyProblem{{Path: p, Why: "input/output error"}}}
	var out strings.Builder
	reportVerify(&out, res, nil)
	if !strings.Contains(out.String(), "error: verify: "+p) || !strings.Contains(out.String(), "input/output error") || strings.Contains(out.String(), "warning") {
		t.Fatalf("reported:\n%s", out.String())
	}
	if err := verifyFailed(res); err == nil || !strings.Contains(err.Error(), "1 photo could not be read") {
		t.Fatalf("a run with a photo not read ends with %v", err)
	}
	res.Corrupt = []indexer.VerifyProblem{{Path: p, Why: "changed"}, {Path: p, Why: "changed"}}
	if err := verifyFailed(res); err == nil || !strings.Contains(err.Error(), "2 photos are corrupted") || !strings.Contains(err.Error(), "1 photo could not be read") {
		t.Fatalf("a run with both ends with %v", err)
	}
	if err := verifyFailed(indexer.VerifyResult{Checked: 1, OK: 1, Changed: 1, Missing: 1, Unreadable: res.ReadErrors}); err != nil {
		t.Fatalf("a run with nothing wrong ends with %v", err)
	}
	withStore(t, g, func(st *store.Store) {
		ph, _ := st.Photo(ids["a.jpg"])
		if err := st.RecordUnreadable(ph.ID, ph.Fingerprint, "input/output error"); err != nil {
			t.Fatal(err)
		}
	})
	status, err := verifyOut(t, func() error { return runVerify(g, []string{"status"}) })
	if err != nil || !strings.Contains(status, "2 photos; 0 checked") || !strings.Contains(status, "no photo's content was found changed") ||
		!strings.Contains(status, "1 photo was there and could not be read") || !strings.Contains(status, "UNREADABLE  "+p) || !strings.Contains(status, "input/output error") || strings.Contains(status, "CORRUPT") {
		t.Fatalf("status: %v\n%s", err, status)
	}
}

// End to end, where a file can be made unreadable (not as root, nor on
// Windows): verify fails, and says which photo.
func TestVerifyCommandUnreadableFile(t *testing.T) {
	g, root, _ := flagsCatalogue(t)
	p := filepath.Join(root, "a.jpg")
	fi, _ := os.Stat(p)
	if err := os.Chmod(p, 0); err != nil {
		t.Skip(err)
	}
	t.Cleanup(func() { os.Chmod(p, 0o644) })
	os.Chtimes(p, fi.ModTime(), fi.ModTime())
	if f, err := os.Open(p); err == nil {
		f.Close()
		t.Skip("files can't be made unreadable here (running as root, or on Windows)")
	}
	out, err := verifyOut(t, func() error { return runVerify(g, nil) })
	if err == nil || !strings.Contains(err.Error(), "could not be read") || !strings.Contains(out, "error: verify: "+p) {
		t.Fatalf("%v\n%s", err, out)
	}
}

// index --verify fails the run when it finds a photo corrupted (so a
// nightly job shows it), after reporting it.
func TestVerifyAfterIndexFailsOnCorruption(t *testing.T) {
	g, root, _ := flagsCatalogue(t)
	p := filepath.Join(root, "a.jpg")
	fi, _ := os.Stat(p)
	os.WriteFile(p, []byte("PHOTO a.jpg"), 0o644)
	os.Chtimes(p, fi.ModTime(), fi.ModTime())
	st, err := store.Open(indexer.Layout{Dir: g.data}.DB())
	if err != nil {
		t.Fatal(err)
	}
	defer st.Close()
	var out strings.Builder
	err = verifyAfterIndex(context.Background(), st, time.Minute, &out)
	if err == nil || !strings.Contains(err.Error(), "1 photo is corrupted") || !strings.Contains(out.String(), "error: verify: "+p) {
		t.Fatalf("a run that found a corrupted photo ended with %v\n%s", err, out.String())
	}
}

// verify --for checks for that long, not only the default 1000 photos; a
// --limit given with it still holds.
func TestVerifyForHasNoDefaultLimit(t *testing.T) {
	g, root, _ := flagsCatalogue(t)
	withStore(t, g, func(st *store.Store) {
		var rs []*store.Result
		for i := range 1003 {
			p := filepath.Join(root, fmt.Sprintf("n%04d.jpg", i))
			if err := os.WriteFile(p, []byte(fmt.Sprintf("photo %d", i)), 0o644); err != nil {
				t.Fatal(err)
			}
			fi, _ := os.Stat(p)
			fp, _ := indexer.Fingerprint(p, fi.Size())
			rs = append(rs, &store.Result{Photo: store.Photo{Path: p, Size: fi.Size(), MTime: fi.ModTime().Unix(), Fingerprint: fp, Version: store.SchemaVersion}})
		}
		if err := st.Save(rs); err != nil {
			t.Fatal(err)
		}
	})
	out, err := verifyOut(t, func() error { return runVerify(g, []string{"--for", "10m", "--limit", "3"}) })
	if err != nil || !strings.Contains(out, "verify: 3 photos read again") {
		t.Fatalf("--for with --limit 3: %v\n%s", err, out)
	}
	withStore(t, g, func(st *store.Store) { // a while later
		st.DB.Exec(`UPDATE fixity SET checked_at = checked_at - 100`)
	})
	out, err = verifyOut(t, func() error { return runVerify(g, []string{"--for", "10m"}) })
	if err != nil || !strings.Contains(out, "verify: 1005 photos read again") {
		t.Fatalf("--for stopped at the default limit: %v\n%s", err, out)
	}
}

// A folder with nothing catalogued below it (mistyped, say) is an error,
// for verify and for verify status: not "0 photos read again".
func TestVerifyCollectionWithNoPhotos(t *testing.T) {
	g, root, _ := flagsCatalogue(t)
	typo := filepath.Join(filepath.Dir(root), "Archive")
	for _, args := range [][]string{{"--collection", typo}, {"--all", "--collection", typo}, {"status", "--collection", typo}} {
		out, err := verifyOut(t, func() error { return runVerify(g, args) })
		if err == nil || !strings.Contains(err.Error(), "no photos are catalogued below "+typo) {
			t.Fatalf("%v: %v\n%s", args, err, out)
		}
	}
	for _, args := range [][]string{{"--collection", root}, {"status", "--collection", root}} {
		if out, err := verifyOut(t, func() error { return runVerify(g, args) }); err != nil {
			t.Fatalf("%v: %v\n%s", args, err, out)
		}
	}
}

// index --verify gives up the index lock before it checks files: another
// index run can start while it reads them (a long pass would hold the
// nightly index off), and the groups are worked out after it, as before.
func TestIndexVerifyRunsWithoutTheIndexLock(t *testing.T) {
	dir := t.TempDir()
	unlock, err := indexer.LockIndex(dir)
	if err != nil {
		t.Fatal(err)
	}
	release := sync.OnceFunc(unlock)
	defer release()
	var order []string
	wantErr := errors.New("a corrupted photo")
	got := checkThenRegroup(context.Background(), release, func() error {
		order = append(order, "verify")
		u, err := indexer.LockIndex(dir)
		if err != nil {
			t.Errorf("the index lock is still held while files are checked: %v", err)
			return wantErr
		}
		u()
		return wantErr
	}, func() { order = append(order, "regroup") })
	if got != wantErr {
		t.Fatalf("the check's error: %v", got)
	}
	if strings.Join(order, " ") != "verify regroup" {
		t.Fatalf("order: %v", order)
	}
	// with no check asked for, the lock goes before the groups all the same
	unlock2, err := indexer.LockIndex(dir)
	if err != nil {
		t.Fatal(err)
	}
	release2 := sync.OnceFunc(unlock2)
	defer release2()
	regrouped := false
	if err := checkThenRegroup(context.Background(), release2, nil, func() {
		regrouped = true
		u, err := indexer.LockIndex(dir)
		if err != nil {
			t.Errorf("the index lock is held while regrouping: %v", err)
			return
		}
		u()
	}); err != nil || !regrouped {
		t.Fatalf("%v %v", err, regrouped)
	}
	// a run that was stopped does neither, and keeps its lock to the end
	unlock3, err := indexer.LockIndex(dir)
	if err != nil {
		t.Fatal(err)
	}
	defer unlock3()
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	if err := checkThenRegroup(ctx, func() { t.Error("a stopped run released its lock early") }, func() error { t.Error("a stopped run checked files"); return nil }, func() { t.Error("a stopped run regrouped") }); err != nil {
		t.Fatal(err)
	}
}
