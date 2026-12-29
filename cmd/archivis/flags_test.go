package main

import (
	"bytes"
	"context"
	"errors"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"

	"github.com/auteursoft/archivis/internal/indexer"
	"github.com/auteursoft/archivis/internal/store"
)

// flagsCatalogue is a data directory with one indexed folder holding two
// catalogued files, a.jpg and b.jpg.
func flagsCatalogue(t *testing.T) (g *globals, root string, ids map[string]int64) {
	t.Helper()
	data := t.TempDir()
	t.Setenv("ARCHIVIS_DATA", data)
	root = filepath.Join(t.TempDir(), "Archive1")
	os.MkdirAll(root, 0o755)
	st, err := store.Open(indexer.Layout{Dir: data}.DB())
	if err != nil {
		t.Fatal(err)
	}
	defer st.Close()
	st.RecordRoots([]string{root})
	ids = map[string]int64{}
	var rs []*store.Result
	for _, n := range []string{"a.jpg", "b.jpg"} {
		p := filepath.Join(root, n)
		os.WriteFile(p, []byte("photo "+n), 0o644)
		fi, _ := os.Stat(p)
		fp, _ := indexer.Fingerprint(p, fi.Size())
		rs = append(rs, &store.Result{Photo: store.Photo{Path: p, Size: fi.Size(), MTime: fi.ModTime().Unix(), Fingerprint: fp, Version: store.SchemaVersion}})
	}
	if err := st.Save(rs); err != nil {
		t.Fatal(err)
	}
	for _, r := range rs {
		ids[filepath.Base(r.Photo.Path)] = r.Photo.ID
	}
	return &globals{data: data}, root, ids
}

func withStore(t *testing.T, g *globals, fn func(st *store.Store)) {
	t.Helper()
	st, err := store.Open(indexer.Layout{Dir: g.data}.DB())
	if err != nil {
		t.Fatal(err)
	}
	defer st.Close()
	fn(st)
}

// The operator sets the two locations (refused inside an indexed folder),
// and flags apply moves what was decided; a dry run moves nothing.
func TestFlagsCommand(t *testing.T) {
	g, root, ids := flagsCatalogue(t)
	base, err := filepath.EvalSymlinks(t.TempDir()) // as a location is saved: links followed
	if err != nil {
		t.Fatal(err)
	}
	cold, trash := filepath.Join(base, "cold"), filepath.Join(base, "trash")
	os.MkdirAll(cold, 0o755)
	os.MkdirAll(trash, 0o755)
	os.MkdirAll(filepath.Join(root, "sub"), 0o755)

	if err := runFlags(g, []string{"set-cold", filepath.Join(root, "sub")}); err == nil || !strings.Contains(err.Error(), "inside the indexed folder") {
		t.Fatalf("a location inside an indexed folder: %v", err)
	}
	if err := runFlags(g, []string{"set-cold", filepath.Join(base, "missing")}); err == nil {
		t.Fatal("a missing folder was accepted")
	}
	// the test's folders are on the disk the catalogue is on: where disks
	// can be told apart, that takes saying so
	if runtime.GOOS != "windows" {
		if err := runFlags(g, []string{"set-cold", cold}); err == nil || !strings.Contains(err.Error(), "--on-system-disk") {
			t.Fatalf("a folder on the system's disk: %v", err)
		}
		if _, err := os.Lstat(filepath.Join(cold, indexer.StorageMarker)); err == nil {
			t.Fatal("the refused folder was given a marker")
		}
	}
	if err := runFlags(g, []string{"set-cold", "--on-system-disk", cold}); err != nil {
		t.Fatal(err)
	}
	withStore(t, g, func(st *store.Store) {
		st.SetFlag(0, ids["a.jpg"], store.FlagSlow)
		st.SetFlag(0, ids["b.jpg"], store.FlagDelete)
		var out bytes.Buffer
		if err := flagsStatus(st, &out); err != nil {
			t.Fatal(err)
		}
		for _, want := range []string{"to slow storage: 1 photos decided", "to delete:       1 photos decided", "slow storage: " + cold + ", ready", "delete location: not set (archivis flags set-delete FOLDER)"} {
			if !strings.Contains(out.String(), want) {
				t.Errorf("status lacks %q:\n%s", want, out.String())
			}
		}
	})
	// the delete location is not set: apply moves the rest and says so
	if err := runFlags(g, []string{"apply"}); err == nil {
		t.Fatal("apply reported success with photos waiting for a location that is not set")
	}
	if _, err := os.Stat(filepath.Join(cold, "Archive1", "a.jpg")); err != nil {
		t.Fatalf("a.jpg was not moved to slow storage: %v", err)
	}
	if _, err := os.Stat(filepath.Join(root, "b.jpg")); err != nil {
		t.Fatal("b.jpg moved with no delete location set")
	}
	if err := runFlags(g, []string{"set-delete", trash, "--on-system-disk"}); err != nil {
		t.Fatal(err)
	}
	if err := runFlags(g, []string{"apply", "--dry-run"}); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(filepath.Join(root, "b.jpg")); err != nil {
		t.Fatal("a dry run moved b.jpg")
	}
	if err := runFlags(g, []string{"apply", "--only", "delete"}); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(filepath.Join(trash, "Archive1", "b.jpg")); err != nil {
		t.Fatalf("b.jpg was not moved to the delete location: %v", err)
	}
	withStore(t, g, func(st *store.Store) {
		if n := st.Count(false); n != 1 {
			t.Fatalf("%d photos catalogued, want 1 (the slow-storage one)", n)
		}
	})
	if err := runFlags(g, []string{"apply", "--only", "burn"}); err == nil {
		t.Fatal("--only burn was accepted")
	}
	if err := runFlags(g, []string{"nonsense"}); err == nil {
		t.Fatal("an unknown subcommand was accepted")
	}
}

// What the nightly run logs: nothing when nothing waits; the moves; and an
// error line when a location is not ready.
func TestApplyFlagsReport(t *testing.T) {
	g, root, ids := flagsCatalogue(t)
	cold := filepath.Join(t.TempDir(), "cold")
	os.MkdirAll(cold, 0o755)
	withStore(t, g, func(st *store.Store) {
		var log bytes.Buffer
		if !applyFlags(context.Background(), st, indexer.FlagApplyOptions{}, &log) || log.Len() != 0 {
			t.Fatalf("nothing flagged: %q", log.String())
		}
		st.SetFlag(0, ids["a.jpg"], store.FlagSlow)
		if applyFlags(context.Background(), st, indexer.FlagApplyOptions{}, &log) {
			t.Fatal("reported success with no location set")
		}
		if got := log.String(); !strings.Contains(got, "error: flags: 1 photos wait for slow storage, but no location is set (archivis flags set-cold FOLDER)") {
			t.Fatalf("log: %q", got)
		}
		if _, err := indexer.SetFlagDir(st, store.FlagSlow, cold, true); err != nil {
			t.Fatal(err)
		}
		st.SetFlag(0, ids["b.jpg"], store.FlagSlow)
		os.WriteFile(filepath.Join(root, "b.jpg"), []byte("edited meanwhile"), 0o644)
		log.Reset()
		if !applyFlags(context.Background(), st, indexer.FlagApplyOptions{}, &log) {
			t.Fatalf("a skipped file counted as a failure: %q", log.String())
		}
		got := log.String()
		if !strings.Contains(got, "flags: moved 1 photos to slow storage and 0 to the delete location") ||
			!strings.Contains(got, "flags: left 1 photos:") || !strings.Contains(got, "b.jpg: its file changed since it was indexed") {
			t.Fatalf("log: %q", got)
		}
		// flagged for slow storage when it is there already: said once,
		// and the flag is done
		st.SetFlag(0, ids["a.jpg"], store.FlagSlow)
		for _, c := range []struct {
			o    indexer.FlagApplyOptions
			want string
		}{
			{indexer.FlagApplyOptions{DryRun: true}, "flags: 1 photos are already in slow storage: would clear their flags\n"},
			{indexer.FlagApplyOptions{Only: store.FlagSlow}, "flags: 1 photos are already in slow storage: cleared their flags\n"},
			{indexer.FlagApplyOptions{Only: store.FlagSlow}, ""},
		} {
			log.Reset()
			if !applyFlags(context.Background(), st, c.o, &log) {
				t.Fatalf("a photo already in slow storage counted as a failure: %q", log.String())
			}
			got := log.String()
			if i := strings.Index(got, "flags: left"); i >= 0 {
				got = got[:i] // b.jpg, as before
			}
			if got != c.want {
				t.Fatalf("log (dry run %v): %q, want %q", c.o.DryRun, got, c.want)
			}
		}
	})
}

// index --apply-flags --prune: when the flags could not all be applied,
// nothing is pruned that night. A file that was moved but could not be
// recorded is missing from its folder, and must not be taken for deleted.
func TestFlagsFailureHoldsPrune(t *testing.T) {
	g, root, ids := flagsCatalogue(t)
	withStore(t, g, func(st *store.Store) {
		st.SetFlag(0, ids["a.jpg"], store.FlagSlow) // no location set: applying fails
		if err := os.Remove(filepath.Join(root, "b.jpg")); err != nil {
			t.Fatal(err)
		}
		pj := &pruneJob{folders: []string{root}}
		var log bytes.Buffer
		flagsThenCleanUp(context.Background(), st, true, pj, &log)
		if n := st.Count(false); n != 2 {
			t.Fatalf("%d photos catalogued after a failed apply, want 2 (nothing pruned):\n%s", n, log.String())
		}
		for _, want := range []string{"error: flags: 1 photos wait for slow storage", "error: not removing deleted photos", "the flagged files could not all be moved"} {
			if !strings.Contains(log.String(), want) {
				t.Errorf("log lacks %q:\n%s", want, log.String())
			}
		}
		// without --apply-flags (or once the flags apply), prune runs
		log.Reset()
		flagsThenCleanUp(context.Background(), st, false, pj, &log)
		if n := st.Count(false); n != 1 || !strings.Contains(log.String(), "pruned: removed 1 deleted photos") {
			t.Fatalf("%d photos catalogued, want 1:\n%s", n, log.String())
		}
	})
}

// A flagged file that could not be moved, or put back, counts against the
// run: applyFlags reports failure whenever anything is listed as failed.
func TestApplyFlagsReportsFailedMoves(t *testing.T) {
	g, root, ids := flagsCatalogue(t)
	base, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	cold := filepath.Join(base, "cold")
	os.MkdirAll(cold, 0o755)
	withStore(t, g, func(st *store.Store) {
		if _, err := indexer.SetFlagDir(st, store.FlagSlow, cold, true); err != nil {
			t.Fatal(err)
		}
		st.SetFlag(0, ids["a.jpg"], store.FlagSlow)
		// the destination's folder can't be made: a link to nowhere has its name
		if err := os.Symlink(filepath.Join(base, "nowhere"), filepath.Join(cold, "Archive1")); err != nil {
			t.Skipf("no symbolic links here: %v", err)
		}
		var log bytes.Buffer
		if applyFlags(context.Background(), st, indexer.FlagApplyOptions{}, &log) {
			t.Fatalf("a failed move was reported as success: %q", log.String())
		}
		if !strings.Contains(log.String(), "error: flags: could not move 1 photos") {
			t.Fatalf("log: %q", log.String())
		}
		if _, err := os.Stat(filepath.Join(root, "a.jpg")); err != nil {
			t.Fatal("the file is gone")
		}
	})
}

// A location is not changed while an index or an apply run holds the
// catalogue's lock: that run has checked the location it is moving files
// to, and goes on using it.
func TestSettingALocationWaitsForARun(t *testing.T) {
	g, _, _ := flagsCatalogue(t)
	base, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	for sub, name := range map[string]string{"set-cold": "cold", "set-delete": "trash"} {
		dir := filepath.Join(base, name)
		os.MkdirAll(dir, 0o755)
		unlock, err := indexer.LockIndex(g.data)
		if err != nil {
			t.Fatal(err)
		}
		err = runFlags(g, []string{sub, "--on-system-disk", dir})
		unlock()
		if !errors.Is(err, indexer.ErrIndexRunning) {
			t.Fatalf("%s during a run: %v", sub, err)
		}
		if _, err := os.Lstat(filepath.Join(dir, indexer.StorageMarker)); err == nil {
			t.Fatalf("%s left a marker during a run", sub)
		}
		withStore(t, g, func(st *store.Store) {
			if l := st.FlagLocation(store.FlagSlow).Dir + st.FlagLocation(store.FlagDelete).Dir; l != "" {
				t.Fatalf("%s changed a location during a run: %q", sub, l)
			}
		})
	}
	// status and a dry run read only: they need no lock
	unlock, err := indexer.LockIndex(g.data)
	if err != nil {
		t.Fatal(err)
	}
	defer unlock()
	for _, args := range [][]string{{"status"}, {"apply", "--dry-run"}} {
		if err := runFlags(g, args); errors.Is(err, indexer.ErrIndexRunning) {
			t.Fatalf("flags %v wanted the lock", args)
		}
	}
}
