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
