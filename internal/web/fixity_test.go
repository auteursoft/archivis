package web

import (
	"fmt"
	"html"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/auteursoft/archivis/internal/store"
)

// The photo page says how many copies of a photo are catalogued and
// whether its content was checked; the Copies filter narrows pages.
func TestPhotoPageCopiesAndChecks(t *testing.T) {
	s, cat, _ := newTestServer(t)
	var rs []*store.Result
	same, alone := strings.Repeat("5", 32), strings.Repeat("a", 32) // whole-content fingerprints
	for i, fp := range []string{same, same, alone} {
		rs = append(rs, &store.Result{Photo: store.Photo{Path: fmt.Sprintf("/fx/%d.jpg", i), Size: 1, MTime: 1, Fingerprint: fp, Version: store.SchemaVersion}})
	}
	if err := cat.Store.Save(rs); err != nil {
		t.Fatal(err)
	}
	b := &browser{t: t, h: s.Handler()}
	page := b.do("GET", fmt.Sprintf("/photo/%d", rs[0].Photo.ID), nil).Body.String()
	mustContain(t, "a photo with a copy", page, "1 more with the same content", "/fx/1.jpg", "has not been checked since it was indexed")
	cat.Store.RecordFixity(rs[2].Photo.ID, alone, "changed")
	page = b.do("GET", fmt.Sprintf("/photo/%d", rs[2].Photo.ID), nil).Body.String()
	mustContain(t, "a photo alone, corrupted", page, "no other copy catalogued", "its content changed on disk")
	one := b.do("GET", "/?copies=one&source=all", nil).Body.String()
	if !strings.Contains(one, `<h1 class="summary">1 photos`) || !strings.Contains(one, `value="one" selected`) {
		t.Fatal("the Copies filter did not narrow the page")
	}
	if all := b.do("GET", "/?copies=bogus&source=all", nil).Body.String(); !strings.Contains(all, `<h1 class="summary">3 photos`) {
		t.Fatal("an unknown copies value narrowed the page")
	}
}

// A photo catalogued with the earlier size-and-edges fingerprint, compared
// by it, is not shown as "content as catalogued".
func TestPhotoPageEdgesOnlyCheck(t *testing.T) {
	s, cat, _ := newTestServer(t)
	legacy := strings.Repeat("e", 24)
	r := &store.Result{Photo: store.Photo{Path: "/fx/old.jpg", Size: 1, MTime: 1, Fingerprint: legacy, Version: store.SchemaVersion}}
	if err := cat.Store.Save([]*store.Result{r}); err != nil {
		t.Fatal(err)
	}
	if err := cat.Store.RecordFixity(r.Photo.ID, legacy, ""); err != nil {
		t.Fatal(err)
	}
	b := &browser{t: t, h: s.Handler()}
	page := b.do("GET", fmt.Sprintf("/photo/%d", r.Photo.ID), nil).Body.String()
	mustContain(t, "a photo compared by its edges", page, "only its size and its first and last 64 KiB")
	if strings.Contains(page, "content as catalogued") {
		t.Fatal("shown as a check of its content")
	}
}

// A photo whose file was there and could not be read says so on its page.
func TestPhotoPageUnreadable(t *testing.T) {
	s, cat, _ := newTestServer(t)
	fp := strings.Repeat("7", 32)
	r := &store.Result{Photo: store.Photo{Path: "/fx/bad.jpg", Size: 1, MTime: 1, Fingerprint: fp, Version: store.SchemaVersion}}
	if err := cat.Store.Save([]*store.Result{r}); err != nil {
		t.Fatal(err)
	}
	if err := cat.Store.RecordUnreadable(r.Photo.ID, fp, "input/output error"); err != nil {
		t.Fatal(err)
	}
	b := &browser{t: t, h: s.Handler()}
	page := b.do("GET", fmt.Sprintf("/photo/%d", r.Photo.ID), nil).Body.String()
	mustContain(t, "a photo that could not be read", page, "could not be read", "input/output error")
	if strings.Contains(page, "its content changed on disk") || strings.Contains(page, "content as catalogued") {
		t.Fatal("shown as checked, or as changed")
	}
}

// A symbolic or hard link to a photo's file is catalogued as a photo with
// the same content, and is no other copy of it: the photo's page does not
// count or list it as one. A copy in another file is one.
func TestPhotoPageLinksAreNotCopies(t *testing.T) {
	s, cat, _ := newTestServer(t)
	dir := t.TempDir()
	file, copied := filepath.Join(dir, "a.jpg"), filepath.Join(dir, "copy.jpg")
	for _, p := range []string{file, copied} {
		if err := os.WriteFile(p, []byte("one content"), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	paths := []string{file, copied}
	var links []string
	if soft := filepath.Join(dir, "soft.jpg"); os.Symlink(file, soft) == nil {
		links = append(links, soft)
	}
	if hard := filepath.Join(dir, "hard.jpg"); os.Link(file, hard) == nil {
		links = append(links, hard)
	}
	if len(links) == 0 {
		t.Skip("no links here")
	}
	fp := strings.Repeat("c", 32)
	var rs []*store.Result
	for _, p := range append(paths, links...) {
		rs = append(rs, &store.Result{Photo: store.Photo{Path: p, Size: 11, MTime: 1, Fingerprint: fp, Version: store.SchemaVersion}})
	}
	if err := cat.Store.Save(rs); err != nil {
		t.Fatal(err)
	}
	b := &browser{t: t, h: s.Handler()}
	page := b.do("GET", fmt.Sprintf("/photo/%d", rs[0].Photo.ID), nil).Body.String()
	mustContain(t, "a photo with a copy and links", page, "1 more with the same content", html.EscapeString(copied),
		"of this same file", html.EscapeString(links[0]))
	// seen from a link: the file's other names are no copies either
	page = b.do("GET", fmt.Sprintf("/photo/%d", rs[2].Photo.ID), nil).Body.String()
	mustContain(t, "a link to a photo with a copy", page, "1 more with the same content", html.EscapeString(copied))
	// with the copy gone from the catalogue, only names of one file are left
	if _, err := cat.Store.DB.Exec(`DELETE FROM photos WHERE id = ?`, rs[1].Photo.ID); err != nil {
		t.Fatal(err)
	}
	page = b.do("GET", fmt.Sprintf("/photo/%d", rs[0].Photo.ID), nil).Body.String()
	mustContain(t, "a photo with links only", page, "no other copy catalogued")
	if strings.Contains(page, "more with the same content") {
		t.Fatal("a link counted as a copy")
	}
}
