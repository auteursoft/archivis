package main

import (
	"bytes"
	"encoding/binary"
	"io"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/auteursoft/archivis/internal/indexer"
	"github.com/auteursoft/archivis/internal/store"
)

// metaStdout runs fn and returns what it printed.
func metaStdout(t *testing.T, fn func() error) (string, error) {
	t.Helper()
	r, w, err := os.Pipe()
	if err != nil {
		t.Fatal(err)
	}
	old := os.Stdout
	os.Stdout = w
	done := make(chan []byte)
	go func() { b, _ := io.ReadAll(r); done <- b }()
	err = fn()
	w.Close()
	os.Stdout = old
	return string(<-done), err
}

func xmpJPEG(packet string) []byte {
	var b bytes.Buffer
	b.Write([]byte{0xFF, 0xD8, 0xFF, 0xE1})
	payload := append([]byte("http://ns.adobe.com/xap/1.0/\x00"), packet...)
	binary.Write(&b, binary.BigEndian, uint16(len(payload)+2))
	b.Write(payload)
	b.Write([]byte{0xFF, 0xD9})
	return b.Bytes()
}

const sidecar = `<x:xmpmeta xmlns:x="adobe:ns:meta/"><rdf:RDF xmlns:rdf="http://www.w3.org/1999/02/22-rdf-syntax-ns#">
<rdf:Description xmlns:xmp="http://ns.adobe.com/xap/1.0/" xmlns:dc="http://purl.org/dc/elements/1.1/"
  xmlns:photoshop="http://ns.adobe.com/photoshop/1.0/" xmp:Rating="5" photoshop:City="Paris">
 <dc:title><rdf:Alt><rdf:li xml:lang="x-default">March</rdf:li></rdf:Alt></dc:title>
 <dc:subject><rdf:Bag><rdf:li>protest</rdf:li><rdf:li>Paris</rdf:li></rdf:Bag></dc:subject>
</rdf:Description></rdf:RDF></x:xmpmeta>`

func TestMetaCommand(t *testing.T) {
	data, dir := t.TempDir(), t.TempDir()
	g := &globals{data: data}
	a, b, c := filepath.Join(dir, "a.jpg"), filepath.Join(dir, "b.jpg"), filepath.Join(dir, "c.jpg")
	os.WriteFile(a, xmpJPEG(strings.Replace(sidecar, "March", "Embedded", 1)), 0o644)
	os.WriteFile(filepath.Join(dir, "a.xmp"), []byte(sidecar), 0o644)
	os.WriteFile(b, xmpJPEG(""), 0o644)
	os.WriteFile(c, xmpJPEG(strings.Replace(sidecar, "protest", "night", 1)), 0o644)

	out, err := metaStdout(t, func() error { return runMeta(g, []string{"--data", data, "show", a}) })
	if err != nil {
		t.Fatal(err)
	}
	for _, want := range []string{"title     March\n", "keywords  protest, Paris\n", "rating    5\n", "place     Paris\n", "from      embedded XMP, a.xmp\n"} {
		if !strings.Contains(out, want) {
			t.Errorf("show: missing %q in\n%s", want, out)
		}
	}
	if out, _ := metaStdout(t, func() error { return runMeta(g, []string{"--data", data, "show", b}) }); out != "the file says nothing about itself\n" {
		t.Errorf("show, nothing: %q", out)
	}
	if _, err := metaStdout(t, func() error { return runMeta(g, []string{"--data", data, "show", filepath.Join(dir, "none.jpg")}) }); err == nil {
		t.Error("show: a missing file")
	}

	// photos catalogued before: none read until backfill
	st, err := store.Open(indexer.Layout{Dir: data}.DB())
	if err != nil {
		t.Fatal(err)
	}
	var rs []*store.Result
	for _, p := range []string{a, b, c, filepath.Join(dir, "gone.jpg")} {
		size, mtime := int64(1), int64(1)
		if fi, err := os.Stat(p); err == nil { // as the index catalogues them
			size, mtime = fi.Size(), fi.ModTime().Unix()
		}
		rs = append(rs, &store.Result{Photo: store.Photo{Path: p, Size: size, MTime: mtime, Fingerprint: p, Version: store.SchemaVersion}})
	}
	if err := st.Save(rs); err != nil {
		t.Fatal(err)
	}
	st.Close()
	if out, _ := metaStdout(t, func() error { return runMeta(g, []string{"--data", data, "keywords"}) }); !strings.Contains(out, "no keywords read") {
		t.Errorf("keywords before backfill: %q", out)
	}
	// what could not be read is counted and said, with the first of them
	gone := filepath.Join(dir, "gone.jpg")
	left := "; 1 files not found; 1 left\nthe first not read: " + gone + ": it is not there (a drive not mounted, or the file deleted)\n"
	out, err = metaStdout(t, func() error { return runMeta(g, []string{"--data", data, "backfill", "--for", "1h"}) })
	if err != nil || out != "read the metadata of 3 photos"+left {
		t.Fatalf("backfill: %q %v", out, err)
	}
	if out, err := metaStdout(t, func() error { return runMeta(g, []string{"--data", data, "backfill"}) }); out != "read the metadata of 0 photos"+left || err != nil {
		t.Errorf("backfill again: %q %v", out, err)
	}
	// with nothing left, nothing more is said
	os.WriteFile(gone, xmpJPEG(""), 0o644)
	st, err = store.Open(indexer.Layout{Dir: data}.DB())
	if err != nil {
		t.Fatal(err)
	}
	fi, _ := os.Stat(gone)
	if _, err := st.DB.Exec(`UPDATE photos SET size = ?, mtime = ? WHERE path = ?`, fi.Size(), fi.ModTime().Unix(), gone); err != nil {
		t.Fatal(err)
	}
	st.Close()
	if out, err := metaStdout(t, func() error { return runMeta(g, []string{"--data", data, "backfill"}) }); out != "read the metadata of 1 photos\n" || err != nil {
		t.Errorf("backfill, the file back: %q %v", out, err)
	}
	if out, _ := metaStdout(t, func() error { return runMeta(g, []string{"--data", data, "backfill"}) }); out != "read the metadata of 0 photos\n" {
		t.Errorf("backfill, all read: %q", out)
	}
	out, _ = metaStdout(t, func() error { return runMeta(g, []string{"--data", data, "keywords"}) })
	if out != "      2  Paris\n      1  night\n      1  protest\n" {
		t.Errorf("keywords:\n%s", out)
	}

	list := func(args ...string) string {
		t.Helper()
		out, err := metaStdout(t, func() error { return runList(g, append([]string{"--data", data, "--format", "paths"}, args...)) })
		if err != nil {
			t.Fatal(err)
		}
		return out
	}
	if got := list("--keyword", "paris"); got != a+"\n"+c+"\n" && got != c+"\n"+a+"\n" {
		t.Errorf("--keyword paris: %q", got)
	}
	if got := list("--words", "march protest"); got != a+"\n" {
		t.Errorf("--words: %q", got)
	}
	if got := list("--keyword", "night", "--words", "embedded"); got != "" {
		t.Errorf("--keyword night --words embedded: %q", got)
	}
	if _, err := metaStdout(t, func() error { return runMeta(g, []string{"--data", data, "frobnicate"}) }); err == nil || !strings.Contains(err.Error(), "usage") {
		t.Errorf("unknown: %v", err)
	}
}

// A file marked rejected (a rating of -1 in XMP) is shown as rejected, as
// the photo page shows it, not as the number that stands for it.
func TestMetaShowSaysRejected(t *testing.T) {
	var b bytes.Buffer
	no, three := -1, 3
	printFileMeta(&b, &store.FileMeta{Title: "March", Rating: &no})
	if out := b.String(); !strings.Contains(out, "rating    rejected\n") || strings.Contains(out, "-1") {
		t.Fatalf("a rejected file:\n%s", out)
	}
	b.Reset()
	printFileMeta(&b, &store.FileMeta{Title: "March", Rating: &three})
	if out := b.String(); !strings.Contains(out, "rating    3\n") {
		t.Fatalf("a rated file:\n%s", out)
	}
}
