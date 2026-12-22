package main

import (
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/auteursoft/archivis/internal/indexer"
	"github.com/auteursoft/archivis/internal/store"
)

// flags deleted lists what was deleted, with what was kept (the sets it was
// in among it); flags restore asks for it back and --cancel takes that back.
func TestFlagsRestoreCommand(t *testing.T) {
	g, root, ids := flagsCatalogue(t)
	withStore(t, g, func(st *store.Store) {
		set, err := st.CreateSet(0, "Book picks")
		if err != nil {
			t.Fatal(err)
		}
		if _, err := st.AddToSet(set, 0, []int64{ids["a.jpg"], ids["b.jpg"]}); err != nil {
			t.Fatal(err)
		}
		st.SetFlag(0, ids["a.jpg"], store.FlagDelete)
		if _, err := st.MovedToDelete(ids["a.jpg"], filepath.Join(root, "a.jpg"), "/trash/a.jpg", "root"); err != nil {
			t.Fatal(err)
		}
	})
	out, err := captureStdout(t, func() error { return runFlags(g, []string{"deleted"}) })
	if err != nil || !strings.Contains(out, filepath.Join(root, "a.jpg")+" -> /trash/a.jpg") || !strings.Contains(out, "0 named faces, 0 judgements, 0 stars, 1 sets; deleted") {
		t.Fatalf("%v\n%s", err, out)
	}
	var id int64
	withStore(t, g, func(st *store.Store) {
		ds, _, _ := st.DeletedPhotos(1, 0)
		id = ds[0].ID
	})
	if out, err := captureStdout(t, func() error { return runFlags(g, []string{"restore", fmt.Sprint(id)}) }); err != nil || !strings.Contains(out, "moves them back") {
		t.Fatalf("%v %s", err, out)
	}
	if err := runFlags(g, []string{"restore", fmt.Sprint(id)}); err == nil {
		t.Fatal("asked twice")
	}
	if out, _ := captureStdout(t, func() error { return runFlags(g, []string{"deleted"}) }); !strings.Contains(out, "restore asked") {
		t.Fatalf("%s", out)
	}
	unlock, err := indexer.LockIndex(g.data)
	if err != nil {
		t.Fatal(err)
	}
	if err := runFlags(g, []string{"restore", "--cancel", fmt.Sprint(id)}); !errors.Is(err, indexer.ErrIndexRunning) {
		t.Fatalf("taken back during a run: %v", err)
	}
	unlock()
	captureStdout(t, func() error { return runFlags(g, []string{"restore", "--cancel", fmt.Sprint(id)}) })
	withStore(t, g, func(st *store.Store) {
		if p, _ := st.PendingRestores(); len(p) != 0 {
			t.Fatal("not taken back")
		}
	})
	if err := runFlags(g, []string{"restore", "x"}); err == nil {
		t.Fatal("a restore of nothing")
	}
}

// captureStdout runs fn and returns what it printed.
func captureStdout(t *testing.T, fn func() error) (string, error) {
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

// The report of restores says how many sidecars came back with the photos.
func TestReportRestoresCountsSidecars(t *testing.T) {
	var b strings.Builder
	reportRestores(&b, indexer.RestoreResult{Restored: []string{"/pics/a.jpg"}, Sidecars: 2}, false)
	if !strings.Contains(b.String(), "moved 1 photos back from the delete location, with 2 sidecar files (") {
		t.Fatal(b.String())
	}
	b.Reset()
	reportRestores(&b, indexer.RestoreResult{Restored: []string{"/pics/a.jpg"}}, false)
	if strings.Contains(b.String(), "sidecar") {
		t.Fatal(b.String())
	}
}

// In a dry run nothing was moved back, and the report says what would be.
func TestReportRestoresOfADryRun(t *testing.T) {
	var b strings.Builder
	reportRestores(&b, indexer.RestoreResult{Restored: []string{"/pics/a.jpg"}, Sidecars: 2}, true)
	got := b.String()
	if !strings.Contains(got, "flags: would move 1 photos back from the delete location") || strings.Contains(got, "flags: moved") {
		t.Fatalf("a dry run reads as done: %s", got)
	}
}

// flags deleted says whose names a restored photo was not given back.
func TestFlagsDeletedSaysNamesNotGivenBack(t *testing.T) {
	g, root, ids := flagsCatalogue(t)
	withStore(t, g, func(st *store.Store) {
		st.SetFlag(0, ids["a.jpg"], store.FlagDelete)
		if _, err := st.MovedToDelete(ids["a.jpg"], filepath.Join(root, "a.jpg"), "/trash/a.jpg", "root"); err != nil {
			t.Fatal(err)
		}
		if _, err := st.DB.Exec(`UPDATE deleted_photos SET restored_at = 5, names_lost = '["Ada","Bo"]'`); err != nil {
			t.Fatal(err)
		}
	})
	out, err := captureStdout(t, func() error { return runFlags(g, []string{"deleted"}) })
	if err != nil || !strings.Contains(out, "; restored\n") || !strings.Contains(out, "not named again (the person was removed after it was deleted): Ada, Bo\n") {
		t.Fatalf("%v\n%s", err, out)
	}
}
