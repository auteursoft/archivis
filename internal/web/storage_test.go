package web

import (
	"fmt"
	"net/http"
	"net/url"
	"os"
	"os/exec"
	"path/filepath"
	"reflect"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/auteursoft/archivis/internal/catalog"
	"github.com/auteursoft/archivis/internal/indexer"
	"github.com/auteursoft/archivis/internal/store"
)

// storageFolders makes a collection holding two catalogued photos, and
// returns it with a folder to use elsewhere.
func storageFolders(t *testing.T, cat *catalog.Catalog) (root, base string) {
	t.Helper()
	base, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	root = filepath.Join(base, "Archive1")
	os.MkdirAll(root, 0o755)
	var rs []*store.Result
	for i, n := range []string{"a.jpg", "b.jpg"} {
		p := filepath.Join(root, n)
		os.WriteFile(p, []byte(strings.Repeat("x", 10+i)), 0o644)
		fp, err := indexer.Fingerprint(p, int64(10+i)) // as the index catalogues it
		if err != nil {
			t.Fatal(err)
		}
		rs = append(rs, &store.Result{Photo: store.Photo{Path: p, Size: int64(10 + i), MTime: 1, Fingerprint: fp, Version: store.SchemaVersion}})
	}
	if err := cat.Store.Save(rs); err != nil {
		t.Fatal(err)
	}
	cat.Store.RecordRoots([]string{root})
	return root, base
}

// Without accounts, anyone the server admits sees the page, but only a
// request from this machine (not through a proxy), or past --auth, may
// change a path.
func TestStorageWithoutAccounts(t *testing.T) {
	s, cat, _ := newTestServer(t)
	root, base := storageFolders(t, cat)
	other := filepath.Join(base, "Archive2")
	os.MkdirAll(other, 0o755)
	remote := &browser{t: t, h: s.Handler()} // httptest's address: another machine
	page := remote.do("GET", "/admin/storage", nil)
	mustContain(t, "storage", page.Body.String(), root, "You can look, but not change anything here", "Slow storage", "Delete location")
	if strings.Contains(page.Body.String(), `action="/admin/storage/collection/add"`) {
		t.Fatal("the forms are shown to a request that may not use them")
	}
	add := url.Values{"dir": {other}}
	if rec := remote.do("POST", "/admin/storage/collection/add", add); rec.Code != http.StatusForbidden {
		t.Fatalf("from another machine: %d", rec.Code)
	}
	proxied := &browser{t: t, h: s.Handler(), remote: "127.0.0.1:5555", host: "localhost:8088", hdr: map[string]string{"X-Forwarded-For": "203.0.113.9"}}
	if rec := proxied.do("POST", "/admin/storage/collection/add", add); rec.Code != http.StatusForbidden {
		t.Fatalf("through a proxy on this machine: %d", rec.Code)
	}
	if roots, _ := cat.Store.Roots(); len(roots) != 1 {
		t.Fatalf("a refused request added a collection: %v", roots)
	}
	// from this machine, but under another site's name: a page of that
	// site, its name made to resolve here, sends such requests through a
	// visitor's browser (its Origin is its own, so that check passes)
	for _, from := range []string{"127.0.0.1:5555", "[::1]:5555"} {
		rebound := &browser{t: t, h: s.Handler(), remote: from, host: "photos.example:8088"}
		if rec := rebound.do("POST", "/admin/storage/collection/add", add); rec.Code != http.StatusForbidden {
			t.Fatalf("from %s under another site's name: %d", from, rec.Code)
		}
		if strings.Contains(rebound.do("GET", "/admin/storage", nil).Body.String(), `action="/admin/storage/collection/add"`) {
			t.Fatalf("from %s under another site's name: the forms are shown", from)
		}
	}
	if roots, _ := cat.Store.Roots(); len(roots) != 1 {
		t.Fatalf("a refused request added a collection: %v", roots)
	}
	local := &browser{t: t, h: s.Handler(), remote: "127.0.0.1:5555", host: "localhost:8088"}
	if rec := local.do("POST", "/admin/storage/collection/add", add); rec.Code != http.StatusSeeOther {
		t.Fatalf("from this machine: %d %s", rec.Code, rec.Body)
	}
	if roots, _ := cat.Store.Roots(); len(roots) != 2 {
		t.Fatalf("roots: %v", roots)
	}
	// past the shared password, from anywhere
	s.Auth = "u:p"
	authed := &browser{t: t, h: s.Handler(), hdr: map[string]string{"Authorization": "Basic dTpw"}}
	if rec := authed.do("POST", "/admin/storage/collection/remove", url.Values{"dir": {other}}); rec.Code != http.StatusSeeOther {
		t.Fatalf("past --auth: %d %s", rec.Code, rec.Body)
	}
	if roots, _ := cat.Store.Roots(); len(roots) != 1 {
		t.Fatalf("roots: %v", roots)
	}
}

// With accounts, the page is for admins, from anywhere.
func TestStorageIsForAdmins(t *testing.T) {
	s, cat, _ := accountsServer(t)
	_, base := storageFolders(t, cat)
	ed, _ := signIn(t, s, cat, "ed", store.RoleEditor)
	if rec := ed.do("GET", "/admin/storage", nil); rec.Code != http.StatusForbidden {
		t.Fatalf("an editor saw the page: %d", rec.Code)
	}
	other := filepath.Join(base, "Archive2")
	os.MkdirAll(other, 0o755)
	if rec := ed.do("POST", "/admin/storage/collection/add", url.Values{"dir": {other}}); rec.Code != http.StatusForbidden {
		t.Fatalf("an editor added a collection: %d", rec.Code)
	}
	admin := &browser{t: t, h: s.Handler()}
	admin.login("root", testPassword)
	if rec := admin.do("POST", "/admin/storage/collection/add", url.Values{"dir": {other}}); rec.Code != http.StatusSeeOther {
		t.Fatalf("an admin could not add a collection: %d %s", rec.Code, rec.Body)
	}
	rec := admin.do("GET", "/admin/storage?done=added&what="+url.QueryEscape(other), nil)
	mustContain(t, "storage", rec.Body.String(), "Added <code>"+other+"</code>", `action="/admin/storage/collection/add"`)
	// a bad folder is said, and changes nothing
	if rec := admin.do("POST", "/admin/storage/collection/add", url.Values{"dir": {filepath.Join(base, "nope")}}); rec.Code != http.StatusBadRequest || !strings.Contains(rec.Body.String(), "is the drive mounted") {
		t.Fatalf("a missing folder: %d", rec.Code)
	}
}

// Adding a collection waits for an index run, as setting a location does:
// the two are checked against each other, and a location set while a
// folder is being added could leave one inside the other. The page says a
// run is under way; once it has finished, the folder is added.
func TestStorageAddNotDuringAnIndex(t *testing.T) {
	s, cat, _ := newTestServer(t)
	root, base := storageFolders(t, cat)
	other := filepath.Join(base, "Archive2")
	os.MkdirAll(other, 0o755)
	local := &browser{t: t, h: s.Handler(), remote: "127.0.0.1:5555", host: "localhost:8088"}
	add := url.Values{"dir": {other}}
	unlock, err := indexer.LockIndex(cat.Layout.Dir)
	if err != nil {
		t.Fatal(err)
	}
	rec := local.do("POST", "/admin/storage/collection/add", add)
	unlock()
	if rec.Code != http.StatusBadRequest || !strings.Contains(rec.Body.String(), "already running") || !strings.Contains(rec.Body.String(), "try again when it has finished") {
		t.Fatalf("added during an index run: %d", rec.Code)
	}
	if roots, _ := cat.Store.Roots(); !reflect.DeepEqual(roots, []string{root}) {
		t.Fatalf("added during an index run: %v", roots)
	}
	if rec := local.do("POST", "/admin/storage/collection/add", add); rec.Code != http.StatusSeeOther {
		t.Fatalf("add: %d %s", rec.Code, rec.Body)
	}
	if roots, _ := cat.Store.Roots(); !reflect.DeepEqual(roots, []string{root, other}) {
		t.Fatalf("roots: %v", roots)
	}
}

// Moving a collection is checked first, and done once confirmed: its
// photos are re-pointed; the name, the stop and the locations work too.
func TestStorageRelocateAndLocations(t *testing.T) {
	s, cat, _ := newTestServer(t)
	root, base := storageFolders(t, cat)
	local := &browser{t: t, h: s.Handler(), remote: "[::1]:5555", host: "[::1]:8088"}
	moved := filepath.Join(base, "NewDrive")
	if err := os.Rename(root, moved); err != nil {
		t.Fatal(err)
	}
	check := url.Values{"dir": {root}, "to": {moved}}
	rec := local.do("POST", "/admin/storage/collection/relocate", check)
	if rec.Code != 200 {
		t.Fatalf("check: %d %s", rec.Code, rec.Body)
	}
	mustContain(t, "check", rec.Body.String(), "Move a collection", "2 of 2 photos picked at random", `name="confirm" value="1"`)
	if roots, _ := cat.Store.Roots(); roots[0] != root {
		t.Fatal("checking moved the collection")
	}
	check.Set("confirm", "1")
	if rec := local.do("POST", "/admin/storage/collection/relocate", check); rec.Code != http.StatusSeeOther {
		t.Fatalf("confirm: %d %s", rec.Code, rec.Body)
	}
	if n, _ := cat.Store.CountUnder(moved); n != 2 {
		t.Fatalf("%d photos re-pointed", n)
	}
	// to a folder without the files: said, and forcing is offered
	empty := filepath.Join(base, "Empty")
	os.MkdirAll(empty, 0o755)
	rec = local.do("POST", "/admin/storage/collection/relocate", url.Values{"dir": {moved}, "to": {empty}, "confirm": {"1"}})
	mustContain(t, "short sample", rec.Body.String(), "only 0 of 2", `name="force"`, "catalogued as new photos", "do not take over")
	if n, _ := cat.Store.CountUnder(moved); n != 2 {
		t.Fatal("a refused relocation changed paths")
	}
	if rec := local.do("POST", "/admin/storage/collection/name", url.Values{"dir": {moved}, "name": {"Big drive"}}); rec.Code != http.StatusSeeOther {
		t.Fatalf("name: %d", rec.Code)
	}
	if names, _ := cat.Store.AlbumNames(); names[moved] != "Big drive" {
		t.Fatalf("names: %v", names)
	}
	// slow storage: set, then a new drive (the one before stays known)
	cold, cold2 := filepath.Join(base, "cold"), filepath.Join(base, "cold2")
	os.MkdirAll(cold, 0o755)
	os.MkdirAll(cold2, 0o755)
	for _, dir := range []string{cold, cold2} {
		if rec := local.do("POST", "/admin/storage/location/set", url.Values{"kind": {"cold"}, "dir": {dir}, "system": {"1"}}); rec.Code != http.StatusSeeOther {
			t.Fatalf("set %s: %d %s", dir, rec.Code, rec.Body)
		}
	}
	if cat.Store.FlagDir(store.FlagSlow) != cold2 {
		t.Fatalf("slow storage: %s", cat.Store.FlagDir(store.FlagSlow))
	}
	page := local.do("GET", "/admin/storage", nil).Body.String()
	mustContain(t, "locations", page, cold2, "Used before", cold, "Forget")
	ls, _ := cat.Store.StorageLocations(store.FlagSlow)
	// not while an index or flag-move run holds the lock
	unlock, err := indexer.LockIndex(cat.Layout.Dir)
	if err != nil {
		t.Fatal(err)
	}
	rec = local.do("POST", "/admin/storage/location/forget", url.Values{"id": {fmt.Sprint(ls[1].ID)}})
	unlock()
	if after, _ := cat.Store.StorageLocations(store.FlagSlow); rec.Code != http.StatusBadRequest || len(after) != 2 {
		t.Fatalf("forgot during an index run: %d, %d locations left", rec.Code, len(after))
	}
	if rec := local.do("POST", "/admin/storage/location/forget", url.Values{"id": {fmt.Sprint(ls[1].ID)}}); rec.Code != http.StatusSeeOther {
		t.Fatalf("forget: %d", rec.Code)
	}
	if ls, _ := cat.Store.StorageLocations(store.FlagSlow); len(ls) != 1 {
		t.Fatalf("after forgetting: %+v", ls)
	}
	// no folder name is refused: it is not the folder the server runs in
	for _, form := range []struct {
		path string
		v    url.Values
	}{
		{"/admin/storage/location/set", url.Values{"kind": {"delete"}, "dir": {""}, "system": {"1"}}},
		{"/admin/storage/collection/add", url.Values{"dir": {" "}}},
		{"/admin/storage/collection/relocate", url.Values{"dir": {moved}, "to": {""}}},
	} {
		if rec := local.do("POST", form.path, form.v); rec.Code != http.StatusBadRequest || !strings.Contains(rec.Body.String(), "no folder given") {
			t.Fatalf("%s with no folder: %d", form.path, rec.Code)
		}
	}
	if cat.Store.FlagDir(store.FlagDelete) != "" {
		t.Fatalf("the delete location was set to %s", cat.Store.FlagDir(store.FlagDelete))
	}
	// a location inside a collection is refused, with the reason
	rec = local.do("POST", "/admin/storage/location/set", url.Values{"kind": {"delete"}, "dir": {moved}, "system": {"1"}})
	if rec.Code != http.StatusBadRequest || !strings.Contains(rec.Body.String(), "indexed folder") {
		t.Fatalf("inside a collection: %d", rec.Code)
	}
	// not while an index runs
	unlock, err = indexer.LockIndex(cat.Layout.Dir)
	if err != nil {
		t.Fatal(err)
	}
	rec = local.do("POST", "/admin/storage/location/set", url.Values{"kind": {"cold"}, "dir": {cold}, "system": {"1"}})
	unlock()
	if rec.Code != http.StatusBadRequest || !strings.Contains(rec.Body.String(), "already running") {
		t.Fatalf("during an index run: %d", rec.Code)
	}
	if cat.Store.FlagDir(store.FlagSlow) != cold2 {
		t.Fatal("a location was set during an index run")
	}
	// not during an index run, which would record it again as it ends
	unlock, err = indexer.LockIndex(cat.Layout.Dir)
	if err != nil {
		t.Fatal(err)
	}
	rec = local.do("POST", "/admin/storage/collection/remove", url.Values{"dir": {moved}})
	unlock()
	if rec.Code != http.StatusBadRequest || !strings.Contains(rec.Body.String(), "already running") {
		t.Fatalf("removed during an index run: %d", rec.Code)
	}
	if roots, _ := cat.Store.Roots(); len(roots) != 1 {
		t.Fatalf("removed during an index run: %v", roots)
	}
	if rec := local.do("POST", "/admin/storage/collection/remove", url.Values{"dir": {moved}}); rec.Code != http.StatusSeeOther {
		t.Fatalf("remove: %d", rec.Code)
	}
	if roots, _ := cat.Store.Roots(); len(roots) != 0 {
		t.Fatalf("roots: %v", roots)
	}
	if n, _ := cat.Store.CountUnder(moved); n != 2 {
		t.Fatal("stopping indexing removed photos")
	}
}

// TestHelperIndexProcess stands in for archivis index in the Index now test.
func TestHelperIndexProcess(t *testing.T) {
	if os.Getenv("ARCHIVIS_HELPER_INDEX") != "1" {
		return
	}
	if wait := os.Getenv("ARCHIVIS_HELPER_WAIT"); wait != "" { // until the test says
		for deadline := time.Now().Add(20 * time.Second); time.Now().Before(deadline); time.Sleep(10 * time.Millisecond) {
			if _, err := os.Stat(wait); err == nil {
				break
			}
		}
	}
	fmt.Printf("indexing %s\rindexed 5 photos\n", os.Args[len(os.Args)-1])
	if os.Getenv("ARCHIVIS_HELPER_FAIL") == "1" {
		os.Exit(3)
	}
	os.Exit(0)
}

// Index now runs the index command for a collection in the background,
// shows its log, and allows one run at a time; only collections can be
// indexed.
func TestIndexNow(t *testing.T) {
	s, cat, _ := newTestServer(t)
	root, base := storageFolders(t, cat)
	local := &browser{t: t, h: s.Handler(), remote: "127.0.0.1:5555", host: "127.0.0.1:8088"}
	if strings.Contains(local.do("GET", "/admin/storage", nil).Body.String(), "Index now") {
		t.Fatal("Index now offered without a command")
	}
	var ran []string
	s.IndexCommand = func(dir string) *exec.Cmd {
		ran = append(ran, dir)
		cmd := exec.Command(os.Args[0], "-test.run=^TestHelperIndexProcess$", "--", dir)
		cmd.Env = append(os.Environ(), "ARCHIVIS_HELPER_INDEX=1")
		return cmd
	}
	if rec := local.do("POST", "/admin/storage/collection/index", url.Values{"dir": {base}}); rec.Code != http.StatusBadRequest {
		t.Fatalf("a folder that is not a collection: %d", rec.Code)
	}
	if rec := local.do("POST", "/admin/storage/collection/index", url.Values{"dir": {root}}); rec.Code != http.StatusSeeOther {
		t.Fatalf("index now: %d %s", rec.Code, rec.Body)
	}
	deadline := time.Now().Add(20 * time.Second)
	for {
		s.imu.Lock()
		done := !s.indexRun.Running
		s.imu.Unlock()
		if done || time.Now().After(deadline) {
			break
		}
		time.Sleep(20 * time.Millisecond)
	}
	page := local.do("GET", "/admin/storage", nil).Body.String()
	mustContain(t, "after the run", page, "Indexed <code>"+root+"</code>", "indexed 5 photos")
	if strings.Contains(page, "it stopped") || len(ran) != 1 || ran[0] != root {
		t.Fatalf("ran %v", ran)
	}
	// one at a time
	s.imu.Lock()
	s.indexRun.Running = true
	s.imu.Unlock()
	if rec := local.do("POST", "/admin/storage/collection/index", url.Values{"dir": {root}}); rec.Code != http.StatusBadRequest || !strings.Contains(rec.Body.String(), "is being indexed") {
		t.Fatalf("a second run: %d", rec.Code)
	}
	if len(ran) != 1 {
		t.Fatal("a second run started")
	}
	s.imu.Lock()
	s.indexRun.Running = false
	s.imu.Unlock()
	// a run that fails says so
	s.IndexCommand = func(dir string) *exec.Cmd {
		cmd := exec.Command(os.Args[0], "-test.run=^TestHelperIndexProcess$", "--", dir)
		cmd.Env = append(os.Environ(), "ARCHIVIS_HELPER_INDEX=1", "ARCHIVIS_HELPER_FAIL=1")
		return cmd
	}
	local.do("POST", "/admin/storage/collection/index", url.Values{"dir": {root}})
	for deadline := time.Now().Add(20 * time.Second); time.Now().Before(deadline); time.Sleep(20 * time.Millisecond) {
		s.imu.Lock()
		done := !s.indexRun.Running
		s.imu.Unlock()
		if done {
			break
		}
	}
	mustContain(t, "a failed run", local.do("GET", "/admin/storage", nil).Body.String(), "it stopped (exit status 3)")
}

// A full index run given its own folders makes the page warn that it
// overrides the list.
func TestStorageWarnsOfNamedFolders(t *testing.T) {
	s, cat, _ := newTestServer(t)
	storageFolders(t, cat)
	b := &browser{t: t, h: s.Handler()}
	if strings.Contains(b.do("GET", "/admin/storage", nil).Body.String(), "was given its own list") {
		t.Fatal("warned without reason")
	}
	cat.Store.SetMeta(store.MetaIndexNamedFolders, "/Volumes/A\n/Volumes/B")
	mustContain(t, "warning", b.do("GET", "/admin/storage", nil).Body.String(), "was given its own list of folders", "<code>/Volumes/B</code>")
}

// A run that ends once the server is shutting down loads nothing more into
// the catalogue (which is about to close): its work is background work,
// and shutting down has stopped taking any.
func TestIndexNowEndingAtShutdown(t *testing.T) {
	s, cat, _ := newTestServer(t)
	root, _ := storageFolders(t, cat)
	local := &browser{t: t, h: s.Handler(), remote: "127.0.0.1:5555", host: "127.0.0.1:8088"}
	release := filepath.Join(t.TempDir(), "release")
	s.IndexCommand = func(dir string) *exec.Cmd {
		cmd := exec.Command(os.Args[0], "-test.run=^TestHelperIndexProcess$", "--", dir)
		cmd.Env = append(os.Environ(), "ARCHIVIS_HELPER_INDEX=1", "ARCHIVIS_HELPER_WAIT="+release)
		return cmd
	}
	if rec := local.do("POST", "/admin/storage/collection/index", url.Values{"dir": {root}}); rec.Code != http.StatusSeeOther {
		t.Fatalf("index now: %d %s", rec.Code, rec.Body)
	}
	s.stopBackground()
	os.WriteFile(release, nil, 0o644)
	for deadline := time.Now().Add(20 * time.Second); ; time.Sleep(20 * time.Millisecond) {
		s.imu.Lock()
		done := !s.indexRun.Running
		s.imu.Unlock()
		if done {
			break
		}
		if time.Now().After(deadline) {
			t.Fatal("the run never ended")
		}
	}
	if n := s.indexLoads.Load(); n != 0 {
		t.Fatalf("loaded into the catalogue %d times while shutting down", n)
	}
	if s.goBackground(func() { t.Error("background work started while shutting down") }) {
		t.Fatal("background work taken while shutting down")
	}
}

// A request is from this machine only if it comes from a loopback address,
// through no proxy, and names the machine as localhost or by a loopback
// address: any other name may be another site's, made to resolve here.
func TestFromThisMachine(t *testing.T) {
	for _, c := range []struct {
		remote, host string
		hdr          string
		want         bool
	}{
		{"127.0.0.1:5555", "localhost:8088", "", true},
		{"127.0.0.1:5555", "LocalHost", "", true},
		{"127.0.0.1:5555", "127.0.0.1:8088", "", true},
		{"[::1]:5555", "[::1]:8088", "", true},
		{"[::1]:5555", "[::1]", "", true},
		{"[::1]:5555", "127.0.0.1", "", true},
		{"127.0.0.1:5555", "photos.example:8088", "", false},
		{"[::1]:5555", "evil.example", "", false},
		{"127.0.0.1:5555", "localhost.evil.example:8088", "", false},
		{"127.0.0.1:5555", "192.168.1.20:8088", "", false},
		{"127.0.0.1:5555", "", "", false},
		{"192.168.1.20:5555", "localhost:8088", "", false},
		{"127.0.0.1:5555", "localhost:8088", "X-Forwarded-For", false},
		{"127.0.0.1:5555", "localhost:8088", "Forwarded", false},
		{"127.0.0.1:5555", "localhost:8088", "X-Real-IP", false},
	} {
		r, _ := http.NewRequest("POST", "/admin/storage/collection/add", nil)
		r.RemoteAddr, r.Host = c.remote, c.host
		if c.hdr != "" {
			r.Header.Set(c.hdr, "203.0.113.9")
		}
		if got := fromThisMachine(r); got != c.want {
			t.Errorf("from %s, Host %q, %s: %v, want %v", c.remote, c.host, c.hdr, got, c.want)
		}
	}
}

// The page offers Forget for a location used before only when nothing is
// left to find in it, and says what is: a deleted photo's file there is
// needed for a restore.
func TestStorageForgetKeepsDeletedPhotosFiles(t *testing.T) {
	s, cat, _ := newTestServer(t)
	_, base := storageFolders(t, cat)
	local := &browser{t: t, h: s.Handler(), remote: "127.0.0.1:5555", host: "localhost:8088"}
	trash, trash2 := filepath.Join(base, "trash"), filepath.Join(base, "trash2")
	for _, dir := range []string{trash, trash2} {
		os.MkdirAll(dir, 0o755)
		if rec := local.do("POST", "/admin/storage/location/set", url.Values{"kind": {"delete"}, "dir": {dir}, "system": {"1"}}); rec.Code != http.StatusSeeOther {
			t.Fatalf("set %s: %d %s", dir, rec.Code, rec.Body)
		}
	}
	ls, _ := cat.Store.StorageLocations(store.FlagDelete)
	if len(ls) != 2 || ls[1].Dir != trash {
		t.Fatalf("locations: %+v", ls)
	}
	if _, err := cat.Store.DB.Exec(`INSERT INTO deleted_photos (fingerprint, size, mtime, path, deleted_path, given, deleted_at)
		VALUES ('f1', 1, 1, '/pics/gone.jpg', ?, '{}', 1)`, filepath.Join(trash, "gone.jpg")); err != nil {
		t.Fatal(err)
	}
	forget := `action="/admin/storage/location/forget"`
	page := local.do("GET", "/admin/storage", nil).Body.String()
	mustContain(t, "a location with a deleted photo's file", page, trash, "1 deleted photo")
	if strings.Contains(page, forget) {
		t.Error("the page offers to forget a location a deleted photo's file is in")
	}
	rec := local.do("POST", "/admin/storage/location/forget", url.Values{"id": {fmt.Sprint(ls[1].ID)}})
	if after, _ := cat.Store.StorageLocations(store.FlagDelete); rec.Code != http.StatusBadRequest || len(after) != 2 {
		t.Fatalf("forgot it: %d, %d locations left", rec.Code, len(after))
	}
	if _, err := cat.Store.DB.Exec(`UPDATE deleted_photos SET restored_at = 2`); err != nil {
		t.Fatal(err)
	}
	mustContain(t, "once the photo is restored", local.do("GET", "/admin/storage", nil).Body.String(), forget)
}

// Naming a collection says so only if it was named. One relocated or
// removed once the page had found it (its row is no longer there to
// change, as here, where the change is passed over) is reported, not
// called named.
func TestStorageNameThatChangedNothing(t *testing.T) {
	s, cat, _ := newTestServer(t)
	root, _ := storageFolders(t, cat)
	local := &browser{t: t, h: s.Handler(), remote: "127.0.0.1:5555", host: "localhost:8088"}
	if _, err := cat.Store.DB.Exec(`CREATE TRIGGER passed_over BEFORE UPDATE ON roots BEGIN SELECT RAISE(IGNORE); END`); err != nil {
		t.Fatal(err)
	}
	rec := local.do("POST", "/admin/storage/collection/name", url.Values{"dir": {root}, "name": {"Big drive"}})
	if rec.Code != http.StatusBadRequest {
		t.Fatalf("a name that changed nothing: %d %s", rec.Code, rec.Header().Get("Location"))
	}
	mustContain(t, "what the page says", rec.Body.String(), "no longer a collection")
	if _, err := cat.Store.DB.Exec(`DROP TRIGGER passed_over`); err != nil {
		t.Fatal(err)
	}
	if rec := local.do("POST", "/admin/storage/collection/name", url.Values{"dir": {root}, "name": {"Big drive"}}); rec.Code != http.StatusSeeOther {
		t.Fatalf("naming it: %d", rec.Code)
	}
	if names, _ := cat.Store.AlbumNames(); names[root] != "Big drive" {
		t.Fatalf("names: %v", names)
	}
}

// The page finds the collection before it waits for the index lock. One
// moved (or removed) by then is not reported as removed: the removal
// changed nothing, and moved, its photos are still indexed where it is.
func TestStorageRemoveThatChangedNothing(t *testing.T) {
	s, cat, _ := newTestServer(t)
	root, _ := storageFolders(t, cat)
	local := &browser{t: t, h: s.Handler(), remote: "127.0.0.1:5555", host: "localhost:8088"}
	if _, err := cat.Store.DB.Exec(`CREATE TRIGGER passed_over BEFORE DELETE ON roots BEGIN SELECT RAISE(IGNORE); END`); err != nil {
		t.Fatal(err)
	}
	rec := local.do("POST", "/admin/storage/collection/remove", url.Values{"dir": {root}})
	if rec.Code != http.StatusBadRequest {
		t.Fatalf("a removal that changed nothing: %d %s", rec.Code, rec.Header().Get("Location"))
	}
	mustContain(t, "what the page says", rec.Body.String(), "no longer a collection")
	if _, err := cat.Store.DB.Exec(`DROP TRIGGER passed_over`); err != nil {
		t.Fatal(err)
	}
	if rec := local.do("POST", "/admin/storage/collection/remove", url.Values{"dir": {root}}); rec.Code != http.StatusSeeOther {
		t.Fatalf("removing it: %d", rec.Code)
	}
	if roots, _ := cat.Store.Roots(); slices.Contains(roots, root) {
		t.Fatalf("still a collection: %v", roots)
	}
}
