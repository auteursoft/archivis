package main

import (
	"context"
	"io"
	"os"
	"path/filepath"
	"strings"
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
