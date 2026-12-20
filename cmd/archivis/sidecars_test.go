package main

import (
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/auteursoft/archivis/internal/indexer"
	"github.com/auteursoft/archivis/internal/store"
)

func TestSidecarsCommand(t *testing.T) {
	data, dir := t.TempDir(), t.TempDir()
	g := &globals{data: data}
	photo := filepath.Join(dir, "a.jpg")
	b, _ := os.ReadFile("../../internal/imageio/testdata/astronaut.jpg")
	os.WriteFile(photo, b, 0o644)
	st, err := store.Open(indexer.Layout{Dir: data}.DB())
	if err != nil {
		t.Fatal(err)
	}
	r := &store.Result{Photo: store.Photo{Path: photo, Size: 1, MTime: 1, Fingerprint: "f", Width: 400, Height: 300, Version: store.SchemaVersion},
		Faces: []store.Face{{X1: 0.1, Y1: 0.1, X2: 0.3, Y2: 0.4, Embedding: []byte{1}}}}
	if err := st.Save([]*store.Result{r}); err != nil {
		t.Fatal(err)
	}
	fs, _ := st.FacesForPhoto(r.Photo.ID)
	st.LabelFaces("Ada", []int64{fs[0].ID})
	st.Close()
	run := func(args ...string) (string, error) {
		return metaStdout(t, func() error { return runSidecars(g, append([]string{"--data", data}, args...)) })
	}
	side := photo + ".xmp"

	if out, err := run(); err != nil || !strings.Contains(out, "writing sidecars is off") || !strings.Contains(out, "0 photos' sidecars") {
		t.Fatalf("status: %q %v", out, err)
	}
	if _, err := run("write"); err == nil || !strings.Contains(err.Error(), "off") {
		t.Fatalf("write while off: %v", err)
	}
	if out, err := run("write", "--dry-run"); err != nil || !strings.Contains(out, "would write "+side+": Ada") || !strings.Contains(out, "would write 1,") || regular(side) {
		t.Fatalf("dry: %q %v", out, err)
	}
	withStore(t, g, func(st *store.Store) {
		v := st.GetSettings()
		v.WriteSidecars = true
		st.SetSettings(v)
	})
	if out, err := run("write"); err != nil || !strings.Contains(out, "wrote 1,") || !regular(side) {
		t.Fatalf("write: %q %v", out, err)
	}
	if out, _ := run("status"); !strings.Contains(out, "is on") || !strings.Contains(out, "1 photos' sidecars") {
		t.Fatalf("status: %q", out)
	}
	if _, err := run("remove"); err == nil || !strings.Contains(err.Error(), "turn it off first") {
		t.Fatalf("remove while on: %v", err)
	}
	withStore(t, g, func(st *store.Store) {
		v := st.GetSettings()
		v.WriteSidecars = false
		st.SetSettings(v)
	})
	if out, err := run("remove"); err != nil || regular(side) || !strings.Contains(out, "removed "+side) || !strings.Contains(out, "sidecars: took Archivis's names out of 1,") {
		t.Fatalf("remove: %q %v, sidecar there %v", out, err, regular(side))
	}
	if _, err := run("frob"); err == nil || !strings.Contains(err.Error(), "usage") {
		t.Fatalf("frob: %v", err)
	}
	// a sidecar that can't be written fails the command
	os.WriteFile(side, []byte("<not xml"), 0o644)
	if out, err := run("write", "--dry-run"); err == nil || !strings.Contains(out, "can't be read as XMP") {
		t.Fatalf("failed: %q %v", out, err)
	}
}

// Each index writes the sidecars whose names changed, once the setting is
// on, and says so; off, it writes nothing.
func TestSidecarsAfterIndex(t *testing.T) {
	dir := t.TempDir()
	photo := filepath.Join(dir, "a.jpg")
	b, _ := os.ReadFile("../../internal/imageio/testdata/astronaut.jpg")
	os.WriteFile(photo, b, 0o644)
	st, err := store.Open(filepath.Join(t.TempDir(), "c.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer st.Close()
	r := &store.Result{Photo: store.Photo{Path: photo, Size: 1, MTime: 1, Fingerprint: "f", Width: 400, Height: 300, Version: store.SchemaVersion},
		Faces: []store.Face{{X1: 0.1, Y1: 0.1, X2: 0.3, Y2: 0.4, Embedding: []byte{1}}}}
	st.Save([]*store.Result{r})
	fs, _ := st.FacesForPhoto(r.Photo.ID)
	st.LabelFaces("Ada", []int64{fs[0].ID})
	var log strings.Builder
	sidecarsAfterIndex(context.Background(), st, &log)
	if log.Len() != 0 || regular(photo+".xmp") {
		t.Fatalf("off: %q", log.String())
	}
	v := st.GetSettings()
	v.WriteSidecars = true
	st.SetSettings(v)
	sidecarsAfterIndex(context.Background(), st, &log)
	if !regular(photo+".xmp") || !strings.Contains(log.String(), "wrote "+photo+".xmp: Ada") || !strings.Contains(log.String(), "sidecars: wrote 1, 0 already up to date") {
		t.Fatalf("on: %q", log.String())
	}
}

func regular(p string) bool {
	fi, err := os.Lstat(p)
	return err == nil && fi.Mode().IsRegular()
}
