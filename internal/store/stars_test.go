package store

import (
	"context"
	"errors"
	"fmt"
	"path/filepath"
	"testing"
)

// Each account's stars are its own; starring twice or unstarring an
// unstarred photo changes nothing; a deleted photo leaves every list; the
// Starred filter lists and counts one account's stars.
func TestStars(t *testing.T) {
	st, err := Open(filepath.Join(t.TempDir(), "s.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer st.Close()
	var rs []*Result
	for i := 0; i < 4; i++ {
		p := fmt.Sprintf("/s/%d.jpg", i)
		rs = append(rs, &Result{Photo: Photo{Path: p, Size: 1, MTime: 1, Fingerprint: p, Overall: float64(i), Version: SchemaVersion}})
	}
	if err := st.Save(rs); err != nil {
		t.Fatal(err)
	}
	id := func(i int) int64 { return rs[i].Photo.ID }
	const ann, bob = 7, 8
	for _, x := range []struct {
		user  int64
		photo int
	}{{ann, 0}, {ann, 1}, {ann, 1}, {bob, 2}, {0, 3}} {
		if err := st.SetStar(x.user, id(x.photo), true); err != nil {
			t.Fatal(err)
		}
	}
	if err := st.SetStar(ann, 999999, true); !errors.Is(err, ErrNoPhoto) {
		t.Fatalf("starring a missing photo: %v", err)
	}
	if err := st.SetStar(bob, id(0), false); err != nil { // never starred
		t.Fatal(err)
	}
	count := func(user int64) int {
		n, err := st.StarCount(user)
		if err != nil {
			t.Fatal(err)
		}
		return n
	}
	if count(ann) != 2 || count(bob) != 1 || count(0) != 1 {
		t.Fatalf("counts: ann %d, bob %d, shared %d", count(ann), count(bob), count(0))
	}
	got, err := st.Starred(ann, []int64{id(0), id(1), id(2), id(3)})
	if err != nil || len(got) != 2 || !got[id(0)] || !got[id(1)] {
		t.Fatalf("ann's stars: %v %v", got, err)
	}
	f := Filter{Starred: true, StarredBy: ann, Limit: 10}
	if n, _ := st.FilterCount(f); n != 2 {
		t.Fatalf("ann's starred count: %d", n)
	}
	if ps, _, _, _ := st.BrowsePage(Filter{Starred: true, StarredBy: bob, Limit: 10}); len(ps) != 1 || ps[0].ID != id(2) {
		t.Fatalf("bob's starred page: %+v", ps)
	}
	if !f.Narrows() {
		t.Fatal("the starred filter should narrow")
	}
	// unstar, and a deleted photo leaves the lists
	if err := st.SetStar(ann, id(0), false); err != nil {
		t.Fatal(err)
	}
	if _, err := st.DB.Exec(`DELETE FROM photos WHERE id = ?`, id(1)); err != nil {
		t.Fatal(err)
	}
	if count(ann) != 0 {
		t.Fatalf("ann still has %d stars", count(ann))
	}
}

// Starred only on Bursts and Duplicates finds the groups from the starred
// photos, like a person or tag filter: complete, never a partial walk.
func TestStarredGroupPages(t *testing.T) {
	st, err := Open(filepath.Join(t.TempDir(), "g.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer st.Close()
	defer func(n int) { maxGroupWalk = n }(maxGroupWalk)
	maxGroupWalk = 1
	var rs []*Result
	at := int64(1_700_000_000)
	for b := 0; b < 3; b++ {
		for i := 0; i < 3; i++ {
			p := fmt.Sprintf("/b%d/%d.jpg", b, i)
			rs = append(rs, &Result{Photo: Photo{Path: p, Size: 1, MTime: 1, Fingerprint: p, CameraModel: "Z 8", TakenAt: at + int64(i),
				PHash: uint64(1 + 10*b + i), Overall: float64(90 - 10*b - i), Version: SchemaVersion}})
		}
		at += 1000
	}
	if err := st.Save(rs); err != nil {
		t.Fatal(err)
	}
	if _, err := st.RebuildGroups(context.Background(), GroupOptions{Gap: 3, Hamming: 0}); err != nil {
		t.Fatal(err)
	}
	if err := st.SetStar(5, rs[7].Photo.ID, true); err != nil { // in the third, lowest-ranked burst
		t.Fatal(err)
	}
	gs, info, err := st.GroupPage(GroupBurst, Filter{Starred: true, StarredBy: 5, Limit: 10}, 3, false)
	if err != nil {
		t.Fatal(err)
	}
	if info.Partial || len(gs) != 1 || gs[0].ID != rs[6].Photo.ID || len(gs[0].Members) != 1 || gs[0].Members[0].ID != rs[7].Photo.ID {
		t.Fatalf("starred bursts: %+v, partial %v; want the third burst with its starred frame", gs, info.Partial)
	}
}

// Unstarring a photo that does not exist is ErrNoPhoto, as starring is;
// unstarring an existing photo never starred is fine.
func TestUnstarMissingPhoto(t *testing.T) {
	st, err := Open(filepath.Join(t.TempDir(), "u.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer st.Close()
	if err := st.SetStar(1, 424242, false); !errors.Is(err, ErrNoPhoto) {
		t.Fatalf("unstarring a missing photo: %v", err)
	}
	p := "/u.jpg"
	r := &Result{Photo: Photo{Path: p, Size: 1, MTime: 1, Fingerprint: p, Version: SchemaVersion}}
	if err := st.Save([]*Result{r}); err != nil {
		t.Fatal(err)
	}
	if err := st.SetStar(1, r.Photo.ID, false); err != nil {
		t.Fatalf("unstarring a photo never starred: %v", err)
	}
}

// A star is something a person gave a photo: the nightly clean-ups hand a
// removed copy's stars to the photo it copies (each account's own), keep a
// cache copy with no twin that is starred, and leave a star on a copy that
// stays for another reason where it is.
func TestCleanupsKeepStars(t *testing.T) {
	st, err := Open(filepath.Join(t.TempDir(), "c.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer st.Close()
	face := Face{X1: .1, Y1: .1, X2: .3, Y2: .4, Score: .9, Embedding: []byte{1}}
	mk := func(path string, hash uint64, at int64, faces ...Face) *Result {
		return &Result{Photo: Photo{Path: path, Size: 1, MTime: 1, Fingerprint: path, PHash: hash, TakenAt: at,
			CameraModel: "Z 8", FaceCount: len(faces), Version: SchemaVersion}, Faces: faces}
	}
	lib := "/Users/sean/Pictures/Photos Library.photoslibrary"
	const u1 = "AAAA1111-0000-4000-8000-000000000001"
	orig := mk("/Shoots/Weddings.cocatalog/Originals/2024/IMG_1.NEF", 0xF0F0, 1_700_000_000)
	thumb := mk("/Shoots/Weddings.cocatalog/Cache/Thumbnails/IMG_1.jpg", 0xF0F0^0b111, 1_700_000_000)
	proxy := mk("/Sessions/Smith/Capture/CaptureOne/Cache/Proxies/IMG_9.jpg", 0x1234, 0) // no twin
	plain := mk("/Sessions/Smith/Capture/CaptureOne/Cache/Proxies/IMG_8.jpg", 0x4321, 0) // no twin, no star
	noFaces := mk("/Shoots/A.cocatalog/Originals/IMG_2.NEF", 0x0F0F, 1_700_000_100)
	named := mk("/Shoots/A.cocatalog/Cache/Thumbnails/IMG_2.jpg", 0x0F0F, 1_700_000_100, face) // its name can't move: it stays
	libOrig := mk(lib+"/originals/A/"+u1+".heic", 0x9999, 0)
	libCopy := mk(lib+"/resources/derivatives/A/"+u1+"_1_105_c.jpeg", 0x9999, 0)
	if err := st.Save([]*Result{orig, thumb, proxy, plain, noFaces, named, libOrig, libCopy}); err != nil {
		t.Fatal(err)
	}
	if _, err := st.LabelFaces("Ada", []int64{named.Faces[0].ID}); err != nil {
		t.Fatal(err)
	}
	alice, bob := mustUser(t, st, "alice", RoleEditor), mustUser(t, st, "bob", RoleViewer)
	star := func(user int64, rs ...*Result) {
		t.Helper()
		for _, r := range rs {
			if err := st.SetStar(user, r.Photo.ID, true); err != nil {
				t.Fatal(err)
			}
		}
	}
	star(alice, thumb, proxy, named, libCopy)
	star(bob, thumb, orig, libCopy) // bob starred the copy and the photo it copies
	if _, err := st.CleanPhotosLibraries(context.Background()); err != nil {
		t.Fatal(err)
	}
	if _, err := st.CleanAppCaches(context.Background()); err != nil {
		t.Fatal(err)
	}
	all := []*Result{orig, thumb, proxy, plain, noFaces, named, libOrig, libCopy}
	var ids []int64
	for _, r := range all {
		ids = append(ids, r.Photo.ID)
	}
	exists := func(r *Result) bool {
		var n int
		st.DB.QueryRow(`SELECT COUNT(*) FROM photos WHERE id = ?`, r.Photo.ID).Scan(&n)
		return n == 1
	}
	for _, c := range []struct {
		name string
		r    *Result
		want bool
	}{{"the cache copy with a twin", thumb, false}, {"the starred cache copy with no twin", proxy, true},
		{"the cache copy with no twin and no star", plain, false}, {"the copy whose name can't move", named, true},
		{"the library copy", libCopy, false}} {
		if exists(c.r) != c.want {
			t.Errorf("%s: catalogued %v, want %v", c.name, !c.want, c.want)
		}
	}
	for _, u := range []struct {
		name string
		id   int64
		want []*Result
	}{{"alice", alice, []*Result{orig, proxy, named, libOrig}}, {"bob", bob, []*Result{orig, libOrig}}} {
		got, err := st.Starred(u.id, ids)
		if err != nil {
			t.Fatal(err)
		}
		want := map[int64]bool{}
		for _, r := range u.want {
			want[r.Photo.ID] = true
		}
		for _, r := range all {
			if got[r.Photo.ID] != want[r.Photo.ID] {
				t.Errorf("%s: %s starred %v, want %v", u.name, r.Photo.Path, got[r.Photo.ID], want[r.Photo.ID])
			}
		}
	}
}
