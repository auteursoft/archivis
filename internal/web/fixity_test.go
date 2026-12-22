package web

import (
	"fmt"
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
