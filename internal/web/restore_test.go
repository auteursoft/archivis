package web

import (
	"fmt"
	"net/http"
	"net/url"
	"strings"
	"testing"

	"github.com/auteursoft/archivis/internal/indexer"
	"github.com/auteursoft/archivis/internal/store"
)

// A deleted photo on the Moved list can be restored by an admin, and the
// restore taken back; the list says how far it has got.
func TestRestoreFromMovedList(t *testing.T) {
	s, cat, root := accountsServer(t)
	ids := starPhotos(t, cat, 2)
	cat.Store.SetFlag(root.ID, ids[0], store.FlagDelete) // an admin's flag decides
	ps, _ := cat.Store.Photos([]int64{ids[0]})
	if _, err := cat.Store.MovedToDelete(ids[0], ps[0].Path, "/trash"+ps[0].Path, "root"); err != nil {
		t.Fatal(err)
	}
	ds, _, _ := cat.Store.DeletedPhotos(10, 0)
	id := fmt.Sprint(ds[0].ID)
	admin := &browser{t: t, h: s.Handler()}
	admin.login("root", testPassword)
	page := admin.do("GET", "/admin/flags?list=moved", nil).Body.String()
	mustContain(t, "moved list", page, `action="/admin/flags/restore"`, `name="id" value="`+id+`"`, "can be restored")
	ed, _ := signIn(t, s, cat, "ed", store.RoleEditor)
	if rec := ed.do("POST", "/admin/flags/restore", url.Values{"id": {id}}); rec.Code != http.StatusForbidden {
		t.Fatalf("an editor asked for a restore: %d", rec.Code)
	}
	if rec := admin.do("POST", "/admin/flags/restore", url.Values{"id": {id}}); rec.Code != http.StatusSeeOther {
		t.Fatalf("restore: %d %s", rec.Code, rec.Body)
	}
	if p, _ := cat.Store.PendingRestores(); len(p) != 1 || p[0].RestoreRequestedBy != "root" {
		t.Fatalf("pending: %+v", p)
	}
	mustContain(t, "asked", admin.do("GET", "/admin/flags?list=moved", nil).Body.String(), "restore asked by root", `action="/admin/flags/unrestore"`)
	if rec := admin.do("POST", "/admin/flags/restore", url.Values{"id": {id}}); rec.Code != http.StatusBadRequest {
		t.Fatalf("asked twice: %d", rec.Code)
	}
	// not while an index run, which may be moving it back now, holds the
	// lock: taking it back then could not stop the move
	unlock, err := indexer.LockIndex(cat.Layout.Dir)
	if err != nil {
		t.Fatal(err)
	}
	if rec := admin.do("POST", "/admin/flags/unrestore", url.Values{"id": {id}}); rec.Code != http.StatusConflict || !strings.Contains(rec.Body.String(), "index run") {
		t.Fatalf("taken back during a run: %d %s", rec.Code, rec.Body)
	}
	if p, _ := cat.Store.PendingRestores(); len(p) != 1 {
		t.Fatal("taken back during a run")
	}
	unlock()
	admin.do("POST", "/admin/flags/unrestore", url.Values{"id": {id}})
	if p, _ := cat.Store.PendingRestores(); len(p) != 0 {
		t.Fatal("not taken back")
	}
	if rec := admin.do("POST", "/admin/flags/burn", url.Values{"id": {id}}); rec.Code != http.StatusNotFound {
		t.Fatalf("an unknown action: %d", rec.Code)
	}
	if strings.Contains(admin.do("GET", "/admin/flags?list=moved", nil).Body.String(), "restore asked") {
		t.Fatal("still shown as asked")
	}
}

// A photo deleted from slow storage (its record says where it goes back
// to, its collection, not where it was moved from) can be restored from
// the Moved list as well.
func TestRestoreFromMovedListAfterSlowStorage(t *testing.T) {
	s, cat, root := accountsServer(t)
	ids := starPhotos(t, cat, 2)
	cat.Store.SetFlag(root.ID, ids[0], store.FlagDelete)
	ps, _ := cat.Store.Photos([]int64{ids[0]})
	slow := ps[0].Path // catalogued in slow storage when deleted
	if _, err := cat.Store.MovedToDeleteFrom(ids[0], slow, "/collection/a.jpg", "/trash"+slow, "root"); err != nil {
		t.Fatal(err)
	}
	ds, _, _ := cat.Store.DeletedPhotos(10, 0)
	if len(ds) != 1 || ds[0].Path != "/collection/a.jpg" {
		t.Fatalf("%+v", ds)
	}
	admin := &browser{t: t, h: s.Handler()}
	admin.login("root", testPassword)
	page := admin.do("GET", "/admin/flags?list=moved", nil).Body.String()
	mustContain(t, "moved list", page, `action="/admin/flags/restore"`, `name="id" value="`+fmt.Sprint(ds[0].ID)+`"`)
}

// The Moved list says what a restore brings back with the photo, its place
// in the sets it was in among it.
func TestMovedListSaysSetsComeBack(t *testing.T) {
	s, cat, root := accountsServer(t)
	ids := starPhotos(t, cat, 2)
	for _, name := range []string{"Book picks", "Trip"} {
		set, err := cat.Store.CreateSet(root.ID, name)
		if err != nil {
			t.Fatal(err)
		}
		if _, err := cat.Store.AddToSet(set, root.ID, ids); err != nil {
			t.Fatal(err)
		}
	}
	cat.Store.SetFlag(root.ID, ids[0], store.FlagDelete)
	ps, _ := cat.Store.Photos([]int64{ids[0]})
	if _, err := cat.Store.MovedToDelete(ids[0], ps[0].Path, "/trash"+ps[0].Path, "root"); err != nil {
		t.Fatal(err)
	}
	admin := &browser{t: t, h: s.Handler()}
	admin.login("root", testPassword)
	mustContain(t, "moved list", admin.do("GET", "/admin/flags?list=moved", nil).Body.String(),
		"0 stars and its place in 2 sets", "the names, ratings, stars and places in sets it had")
}

// A photo restored with a named face not found again reads so on the Moved
// list: its name is still to come.
func TestMovedListSaysNamesAreToCome(t *testing.T) {
	s, cat, root := accountsServer(t)
	ids := starPhotos(t, cat, 2)
	cat.Store.SetFlag(root.ID, ids[0], store.FlagDelete)
	ps, _ := cat.Store.Photos([]int64{ids[0]})
	if _, err := cat.Store.MovedToDelete(ids[0], ps[0].Path, "/trash"+ps[0].Path, "root"); err != nil {
		t.Fatal(err)
	}
	if _, err := cat.Store.DB.Exec(`UPDATE deleted_photos SET restored_at = 5, restored_photo = ?,
		names_pending = '[{"X1":0.1,"Y1":0.1,"X2":0.3,"Y2":0.4,"Person":"Ada"}]'`, ids[1]); err != nil {
		t.Fatal(err)
	}
	admin := &browser{t: t, h: s.Handler()}
	admin.login("root", testPassword)
	mustContain(t, "moved list", admin.do("GET", "/admin/flags?list=moved", nil).Body.String(), "restored; 1 named faces not found again yet")
}

// The Moved list says whose names a restored photo was not given back.
func TestMovedListSaysNamesNotGivenBack(t *testing.T) {
	s, cat, root := accountsServer(t)
	ids := starPhotos(t, cat, 2)
	cat.Store.SetFlag(root.ID, ids[0], store.FlagDelete)
	ps, _ := cat.Store.Photos([]int64{ids[0]})
	if _, err := cat.Store.MovedToDelete(ids[0], ps[0].Path, "/trash"+ps[0].Path, "root"); err != nil {
		t.Fatal(err)
	}
	if _, err := cat.Store.DB.Exec(`UPDATE deleted_photos SET restored_at = 5, names_lost = '["Ada","Bo"]'`); err != nil {
		t.Fatal(err)
	}
	admin := &browser{t: t, h: s.Handler()}
	admin.login("root", testPassword)
	mustContain(t, "moved list", admin.do("GET", "/admin/flags?list=moved", nil).Body.String(), "not named again (the person was removed after it was deleted): Ada, Bo<")
}
