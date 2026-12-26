package store

import (
	"context"
	"path/filepath"
	"testing"
)

func TestInAppCache(t *testing.T) {
	for p, want := range map[string]bool{
		"/Pictures/Weddings.cocatalog/Originals/2024/IMG_1.CR3":              false,
		"/Pictures/Weddings.cocatalog/Cache/Thumbnails/IMG_1.jpg":            true,
		"/Sessions/Smith/Capture/CaptureOne/Cache/Proxies/IMG_2.jpg":         true,
		"/Sessions/Smith/Capture/IMG_2.CR3":                                  false,
		"/Pictures/iPhoto Library.photolibrary/Thumbnails/2012/IMG_3.jpg":    true,
		"/Pictures/iPhoto Library.photolibrary/Masters/2012/IMG_3.jpg":       false,
		"/Pictures/Aperture Library.aplibrary/Previews/IMG_4.jpg":            true,
		"/Pictures/Photos Library.photoslibrary/resources/derivatives/A.jpg": true,
		"/Pictures/Photos Library.photoslibrary/originals/A/A.heic":          false,
		`C:\Pictures\Weddings.cocatalog\Cache\Thumbnails\IMG_1.jpg`:          true,
		"/Volumes/Archive/trip/resources/beach.jpg":                          false,
		"/Volumes/Archive/Previews/beach.jpg":                                false, // an ordinary folder of that name
	} {
		if got := InAppCache(p); got != want {
			t.Errorf("%s: %v, want %v", p, got, want)
		}
	}
}

// App copies catalogued before the walker skipped them go: their hand-given
// face names and ratings move to the photo they copy (the same hash, or
// alike and taken in the same second by the same camera). A copy with no
// twin goes too, unless it holds hand-named faces or ratings, or it is in a
// Photos library (perhaps the photo's only copy). Photos are left alone; a
// second run changes nothing; once nothing is kept, later runs do nothing.
func TestCleanAppCaches(t *testing.T) {
	st, err := Open(filepath.Join(t.TempDir(), "c.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer st.Close()
	face := Face{X1: .1, Y1: .1, X2: .3, Y2: .4, Score: .9, Embedding: []byte{1}}
	mk := func(path string, hash uint64, at int64, faces ...Face) *Result {
		return &Result{Photo: Photo{Path: path, Size: 1, MTime: 1, Fingerprint: path, PHash: hash, TakenAt: at, CameraModel: "Z 8",
			FaceCount: len(faces), Version: SchemaVersion}, Faces: faces}
	}
	orig := mk("/Shoots/Weddings.cocatalog/Originals/2024/IMG_1.NEF", 0xF0F0, 1_700_000_000, face)
	thumb := mk("/Shoots/Weddings.cocatalog/Cache/Thumbnails/IMG_1.jpg", 0xF0F0^0b111, 1_700_000_000, face) // resized: a few bits off, same second
	proxy := mk("/Sessions/Smith/Capture/CaptureOne/Cache/Proxies/IMG_9.jpg", 0x1234, 0)                    // no twin, nothing personal
	named := mk("/Pictures/iPhoto Library.photolibrary/Thumbnails/IMG_5.jpg", 0x5555, 0, face)              // no twin, a hand-named face
	google := mk("/Volumes/super_40/Google Photos/2023/IMG_7.jpg", 0xABCD, 0)
	derivative := mk("/Pictures/Photos Library.photoslibrary/resources/derivatives/A/AAAA_1_105_c.jpeg", 0xABCD, 0) // twin in Google Photos
	only := mk("/Pictures/Photos Library.photoslibrary/resources/derivatives/B/BBBB_1_105_c.jpeg", 0x7777, 0)       // perhaps the only copy
	if err := st.Save([]*Result{orig, thumb, proxy, named, google, derivative, only}); err != nil {
		t.Fatal(err)
	}
	if _, err := st.LabelFaces("Ada", []int64{thumb.Faces[0].ID}); err != nil {
		t.Fatal(err)
	}
	if _, err := st.LabelFaces("Bo", []int64{named.Faces[0].ID}); err != nil {
		t.Fatal(err)
	}
	st.DB.Exec(`INSERT INTO aesthetic_feedback (photo_id, rater, rating, created_at) VALUES (?, 'sean', 8, 1)`, thumb.Photo.ID)

	res, err := st.CleanAppCaches(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	if res != (AppCacheCleanup{Removed: 3, LabelsMoved: 1, FeedbackMoved: 1, Kept: 2}) {
		t.Fatalf("cleanup: %+v", res)
	}
	exists := func(r *Result) bool {
		var n int
		st.DB.QueryRow(`SELECT COUNT(*) FROM photos WHERE id = ?`, r.Photo.ID).Scan(&n)
		return n == 1
	}
	for _, c := range []struct {
		r    *Result
		want bool
	}{{orig, true}, {thumb, false}, {proxy, false}, {named, true}, {google, true}, {derivative, false}, {only, true}} {
		if exists(c.r) != c.want {
			t.Errorf("%s: exists %v, want %v", c.r.Photo.Path, !c.want, c.want)
		}
	}
	var src string
	st.DB.QueryRow(`SELECT COALESCE(person_source, '') FROM faces WHERE id = ?`, orig.Faces[0].ID).Scan(&src)
	if src != "manual" {
		t.Fatal("the thumbnail's hand-given name did not move to the original")
	}
	var fb int
	st.DB.QueryRow(`SELECT COUNT(*) FROM aesthetic_feedback WHERE photo_id = ?`, orig.Photo.ID).Scan(&fb)
	if fb != 1 {
		t.Fatal("the thumbnail's rating did not move to the original")
	}
	if again, _ := st.CleanAppCaches(context.Background()); again.Removed != 0 || again.Kept != 2 {
		t.Fatalf("second run: %+v", again)
	}
	// once nothing is kept, the cleanup is done for good
	st.DB.Exec(`DELETE FROM photos WHERE id IN (?, ?)`, named.Photo.ID, only.Photo.ID)
	if r, _ := st.CleanAppCaches(context.Background()); r != (AppCacheCleanup{}) || st.GetMeta(appCacheCleanupKey) != "1" {
		t.Fatalf("clean catalogue: %+v, done %q", r, st.GetMeta(appCacheCleanupKey))
	}
}

// The twin must be safe to merge into: a copy whose hand-given names can't
// all move (the twin has no matching face) stays; photos with no camera
// named are matched by identical hash only; among the frames a camera took
// around the copy's second, the closest-looking (then the closest in time)
// is its twin, and two equally close ones are no twin at all.
func TestAppCacheTwinsAreSafe(t *testing.T) {
	st, err := Open(filepath.Join(t.TempDir(), "c.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer st.Close()
	face := Face{X1: .1, Y1: .1, X2: .3, Y2: .4, Score: .9, Embedding: []byte{1}}
	mk := func(path, cam string, hash uint64, at int64, faces ...Face) *Result {
		return &Result{Photo: Photo{Path: path, Size: 1, MTime: 1, Fingerprint: path, PHash: hash, TakenAt: at, CameraModel: cam,
			FaceCount: len(faces), Version: SchemaVersion}, Faces: faces}
	}
	const t0 = 1_700_000_000
	noFaces := mk("/Shoots/A.cocatalog/Originals/IMG_1.NEF", "Z 8", 0x0F0F, t0)             // indexed without faces
	named := mk("/Shoots/A.cocatalog/Cache/Thumbnails/IMG_1.jpg", "Z 8", 0x0F0F, t0, face)  // its name can't move
	camless := mk("/Scans/scan_1.jpg", "", 0xF000, t0)                                      // no camera named
	camlessCopy := mk("/Shoots/A.cocatalog/Cache/Thumbnails/scan.jpg", "", 0xF000^0b11, t0) // near it, but no camera: no twin
	farFrame := mk("/Shoots/B.cocatalog/Originals/IMG_2.NEF", "Z 9", 0xAA00^0x3FF, t0+9)    // a second off, 10 bits off, saved first
	nearFrame := mk("/Shoots/B.cocatalog/Originals/IMG_3.NEF", "Z 9", 0xAA00^0b11, t0+10)   // same second, 2 bits off: the original
	burstCopy := mk("/Shoots/B.cocatalog/Cache/Previews/IMG_3.jpg", "Z 9", 0xAA00, t0+10)
	tieA := mk("/Shoots/C.cocatalog/Originals/IMG_4.NEF", "Z 6", 0x5500^0b1, t0+20)
	tieB := mk("/Shoots/C.cocatalog/Originals/IMG_5.NEF", "Z 6", 0x5500^0b10, t0+20)
	tieCopy := mk("/Shoots/C.cocatalog/Cache/Previews/IMG_4.jpg", "Z 6", 0x5500, t0+20)
	if err := st.Save([]*Result{noFaces, named, camless, camlessCopy, farFrame, nearFrame, burstCopy, tieA, tieB, tieCopy}); err != nil {
		t.Fatal(err)
	}
	if _, err := st.LabelFaces("Ada", []int64{named.Faces[0].ID}); err != nil {
		t.Fatal(err)
	}
	for _, r := range []*Result{camlessCopy, burstCopy, tieCopy} { // rated: kept unless a twin takes the rating
		st.DB.Exec(`INSERT INTO aesthetic_feedback (photo_id, rater, rating, created_at) VALUES (?, 'sean', 8, 1)`, r.Photo.ID)
	}
	res, err := st.CleanAppCaches(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	exists := func(r *Result) bool {
		var n int
		st.DB.QueryRow(`SELECT COUNT(*) FROM photos WHERE id = ?`, r.Photo.ID).Scan(&n)
		return n == 1
	}
	if !exists(named) {
		t.Error("a copy whose hand-given name had no face to move to was removed")
	}
	if !exists(camlessCopy) {
		t.Error("a camera-less copy was merged into a camera-less photo by a near hash")
	}
	if exists(burstCopy) {
		t.Error("the burst frame's preview was kept")
	}
	var on int64
	st.DB.QueryRow(`SELECT photo_id FROM aesthetic_feedback WHERE rater = 'sean' AND photo_id IN (?, ?)`, farFrame.Photo.ID, nearFrame.Photo.ID).Scan(&on)
	if on != nearFrame.Photo.ID {
		t.Errorf("the preview's rating moved to photo %d, want the nearest frame %d", on, nearFrame.Photo.ID)
	}
	if !exists(tieCopy) {
		t.Error("a copy with two equally close frames was merged into one of them")
	}
	if res.Kept != 3 || res.Removed != 1 {
		t.Errorf("cleanup: %+v, want 3 kept, 1 removed", res)
	}
}

// The camera is matched field by field: make "Canon" with no model is not
// model "Canon" with no make, and a copy with no model has no near twin.
func TestAppCacheTwinCameraFields(t *testing.T) {
	st, err := Open(filepath.Join(t.TempDir(), "c.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer st.Close()
	mk := func(path, make, model string, hash uint64) *Result {
		return &Result{Photo: Photo{Path: path, Size: 1, MTime: 1, Fingerprint: path, PHash: hash, TakenAt: 1_700_000_000,
			CameraMake: make, CameraModel: model, Version: SchemaVersion}}
	}
	other := mk("/Shoots/IMG_1.jpg", "", "Canon", 0x0F0F)
	copy := mk("/Shoots/A.cocatalog/Cache/Previews/IMG_1.jpg", "Canon", "", 0x0F0F^0b11)
	if err := st.Save([]*Result{other, copy}); err != nil {
		t.Fatal(err)
	}
	st.DB.Exec(`INSERT INTO aesthetic_feedback (photo_id, rater, rating, created_at) VALUES (?, 'sean', 8, 1)`, copy.Photo.ID)
	if _, err := st.CleanAppCaches(context.Background()); err != nil {
		t.Fatal(err)
	}
	var n int
	st.DB.QueryRow(`SELECT COUNT(*) FROM aesthetic_feedback WHERE photo_id = ?`, other.Photo.ID).Scan(&n)
	if n != 0 {
		t.Fatal("a copy from make Canon was merged into a photo from model Canon")
	}
	st.DB.QueryRow(`SELECT COUNT(*) FROM photos WHERE id = ?`, copy.Photo.ID).Scan(&n)
	if n != 1 {
		t.Fatal("the rated copy with no twin was removed")
	}
}

// Several photos with the copy's exact hash are a twin only when exactly
// one of them was taken by the copy's camera in its second; otherwise the
// copy is ambiguous, and kept if it holds anything of the user's.
func TestAppCacheExactHashAmbiguity(t *testing.T) {
	st, err := Open(filepath.Join(t.TempDir(), "c.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer st.Close()
	const t0 = 1_700_000_000
	mk := func(path, model string, hash uint64, at int64) *Result {
		return &Result{Photo: Photo{Path: path, Size: 1, MTime: 1, Fingerprint: path, PHash: hash, TakenAt: at, CameraModel: model, Version: SchemaVersion}}
	}
	early := mk("/Shoots/A/IMG_1.NEF", "Z 8", 0x0F0F, t0-30) // the same hash, saved first, another moment
	real := mk("/Shoots/A/IMG_2.NEF", "Z 8", 0x0F0F, t0)
	copy := mk("/Shoots/A.cocatalog/Cache/Previews/IMG_2.jpg", "Z 8", 0x0F0F, t0)
	twinA := mk("/Shoots/B/IMG_3.NEF", "Z 9", 0x5555, t0)
	twinB := mk("/Shoots/B/IMG_4.NEF", "Z 9", 0x5555, t0)
	unsure := mk("/Shoots/B.cocatalog/Cache/Previews/IMG_3.jpg", "Z 9", 0x5555, t0)
	if err := st.Save([]*Result{early, real, copy, twinA, twinB, unsure}); err != nil {
		t.Fatal(err)
	}
	for _, r := range []*Result{copy, unsure} {
		st.DB.Exec(`INSERT INTO aesthetic_feedback (photo_id, rater, rating, created_at) VALUES (?, 'sean', 8, 1)`, r.Photo.ID)
	}
	if _, err := st.CleanAppCaches(context.Background()); err != nil {
		t.Fatal(err)
	}
	var on int64
	st.DB.QueryRow(`SELECT photo_id FROM aesthetic_feedback WHERE photo_id IN (?, ?)`, early.Photo.ID, real.Photo.ID).Scan(&on)
	if on != real.Photo.ID {
		t.Fatalf("the copy's rating moved to %d, want the frame of its own second %d", on, real.Photo.ID)
	}
	var n int
	st.DB.QueryRow(`SELECT COUNT(*) FROM photos WHERE id = ?`, unsure.Photo.ID).Scan(&n)
	if n != 1 {
		t.Fatal("a rated copy with two identical candidates in its second was merged")
	}
}

// A star given to an app's copy moves to its twin with the copy, as given
// (whose it is, and when). A twin its account starred already keeps the
// star it has, and gets no second one; the stars of two accounts both
// arrive.
func TestCleanAppCachesMovesStars(t *testing.T) {
	st, err := Open(filepath.Join(t.TempDir(), "c.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer st.Close()
	mk := func(path string, hash uint64) *Result {
		return &Result{Photo: Photo{Path: path, Size: 1, MTime: 1, Fingerprint: path, PHash: hash, Version: SchemaVersion}}
	}
	twin1, copy1 := mk("/Shoots/A.cocatalog/Originals/IMG_1.NEF", 0x1111), mk("/Shoots/A.cocatalog/Cache/Thumbnails/IMG_1.jpg", 0x1111)
	twin2, copy2 := mk("/Volumes/Archive/2024/IMG_2.jpg", 0x2222), mk("/Pictures/iPhoto Library.photolibrary/Thumbnails/IMG_2.jpg", 0x2222) // both starred by ann
	twin3, copy3 := mk("/Volumes/Archive/2024/IMG_3.jpg", 0x3333), mk("/Sessions/Smith/Capture/CaptureOne/Cache/Proxies/IMG_3.jpg", 0x3333) // the copy starred by two
	if err := st.Save([]*Result{twin1, copy1, twin2, copy2, twin3, copy3}); err != nil {
		t.Fatal(err)
	}
	const ann, bob = 7, 8
	for _, s := range []struct {
		user int64
		on   *Result
		at   int64
	}{{ann, copy1, 1000}, {ann, twin2, 500}, {ann, copy2, 2000}, {ann, copy3, 3000}, {bob, copy3, 4000}} {
		if _, err := st.DB.Exec(`INSERT INTO stars (user_id, photo_id, at) VALUES (?, ?, ?)`, s.user, s.on.Photo.ID, s.at); err != nil {
			t.Fatal(err)
		}
	}
	res, err := st.CleanAppCaches(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	// three stars moved: the one the twin had already is not counted
	if res != (AppCacheCleanup{Removed: 3, StarsMoved: 3}) {
		t.Errorf("cleanup: %+v, want all 3 copies removed and 3 stars moved", res)
	}
	for _, c := range []struct {
		what string
		on   *Result
		want string
	}{
		{"the copy's star", twin1, "map[7:1000]"},
		{"a star on both", twin2, "map[7:500]"}, // the twin's own star stays as it was
		{"two accounts' stars", twin3, "map[7:3000 8:4000]"},
	} {
		if got := starsOn(t, st, c.on.Photo.ID); got != c.want {
			t.Errorf("%s: the twin's stars are %s, want %s", c.what, got, c.want)
		}
	}
	if n, _ := st.StarCount(ann); n != 3 {
		t.Errorf("ann has %d stars, want 3: one on each twin", n)
	}
}

// A star is something a person gave a copy, as a name or a rating is: a
// copy with a star and no twin to take it stays, star and all, and is
// looked at again next time.
func TestCleanAppCachesKeepsStarredCopy(t *testing.T) {
	st, err := Open(filepath.Join(t.TempDir(), "c.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer st.Close()
	proxy := &Result{Photo: Photo{Path: "/Sessions/Smith/Capture/CaptureOne/Cache/Proxies/IMG_9.jpg", Size: 1, MTime: 1,
		Fingerprint: "proxy", PHash: 0x1234, Version: SchemaVersion}} // no twin, not in a Photos library
	if err := st.Save([]*Result{proxy}); err != nil {
		t.Fatal(err)
	}
	if _, err := st.DB.Exec(`INSERT INTO stars (user_id, photo_id, at) VALUES (7, ?, 1000)`, proxy.Photo.ID); err != nil {
		t.Fatal(err)
	}
	for _, run := range []string{"first run", "second run"} {
		res, err := st.CleanAppCaches(context.Background())
		if err != nil {
			t.Fatal(err)
		}
		if res != (AppCacheCleanup{Kept: 1}) {
			t.Errorf("%s: %+v, want the starred copy kept", run, res)
		}
		if got := starsOn(t, st, proxy.Photo.ID); got != "map[7:1000]" {
			t.Fatalf("%s: the copy's stars are %s, want map[7:1000]", run, got)
		}
	}
}

// A copy kept because a hand-given name on it found no face on its twin
// keeps its star too: the star moves when the copy goes, so the photo is
// not starred twice meanwhile.
func TestCleanAppCachesKeptCopyKeepsStar(t *testing.T) {
	st, err := Open(filepath.Join(t.TempDir(), "c.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer st.Close()
	face := Face{X1: .1, Y1: .1, X2: .3, Y2: .4, Score: .9, Embedding: []byte{1}}
	twin := &Result{Photo: Photo{Path: "/Shoots/A.cocatalog/Originals/IMG_1.NEF", Size: 1, MTime: 1, Fingerprint: "twin", PHash: 0x0F0F, Version: SchemaVersion}} // indexed without faces
	named := &Result{Photo: Photo{Path: "/Shoots/A.cocatalog/Cache/Thumbnails/IMG_1.jpg", Size: 1, MTime: 1, Fingerprint: "named", PHash: 0x0F0F,
		FaceCount: 1, Version: SchemaVersion}, Faces: []Face{face}}
	if err := st.Save([]*Result{twin, named}); err != nil {
		t.Fatal(err)
	}
	if _, err := st.LabelFaces("Ada", []int64{named.Faces[0].ID}); err != nil {
		t.Fatal(err)
	}
	if _, err := st.DB.Exec(`INSERT INTO stars (user_id, photo_id, at) VALUES (7, ?, 1000)`, named.Photo.ID); err != nil {
		t.Fatal(err)
	}
	res, err := st.CleanAppCaches(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	if res != (AppCacheCleanup{Kept: 1}) {
		t.Fatalf("cleanup: %+v, want the copy kept for its name, and no star moved", res)
	}
	if on, off := starsOn(t, st, named.Photo.ID), starsOn(t, st, twin.Photo.ID); on != "map[7:1000]" || off != "map[]" {
		t.Errorf("stars on the kept copy %s, on its twin %s; want map[7:1000] and map[]", on, off)
	}
}

// A copy that stays (its hand-given name found no face on its twin) keeps
// its place in a set to itself: the twin is not put in the set beside it.
// Once the copy can go, its place goes to the twin.
func TestAppCacheKeptCopyKeepsItsSetPlace(t *testing.T) {
	st, err := Open(filepath.Join(t.TempDir(), "c.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer st.Close()
	face := Face{X1: .1, Y1: .1, X2: .3, Y2: .4, Score: .9, Embedding: []byte{1}}
	mk := func(path string, faces ...Face) *Result {
		return &Result{Photo: Photo{Path: path, Size: 1, MTime: 1, Fingerprint: path, PHash: 0x0F0F, TakenAt: 1_700_000_000, CameraModel: "Z 8",
			FaceCount: len(faces), Version: SchemaVersion}, Faces: faces}
	}
	twin := mk("/Shoots/A.cocatalog/Originals/IMG_1.NEF")               // indexed without faces
	named := mk("/Shoots/A.cocatalog/Cache/Thumbnails/IMG_1.jpg", face) // its name can't move
	if err := st.Save([]*Result{twin, named}); err != nil {
		t.Fatal(err)
	}
	if _, err := st.LabelFaces("Ada", []int64{named.Faces[0].ID}); err != nil {
		t.Fatal(err)
	}
	set, err := st.CreateSet(0, "Picks")
	if err != nil {
		t.Fatal(err)
	}
	if _, err := st.AddToSet(set, 0, []int64{named.Photo.ID}); err != nil {
		t.Fatal(err)
	}
	both := []int64{twin.Photo.ID, named.Photo.ID}
	if res, err := st.CleanAppCaches(context.Background()); err != nil || res.Kept != 1 || res.Removed != 0 {
		t.Fatalf("cleanup: %+v, %v", res, err)
	}
	in, err := st.InSet(set, both)
	if err != nil {
		t.Fatal(err)
	}
	if !in[named.Photo.ID] || in[twin.Photo.ID] {
		t.Fatalf("with the copy kept, the set holds the copy: %v, its twin: %v; want only the copy", in[named.Photo.ID], in[twin.Photo.ID])
	}
	// the twin's faces are found: the name moves, the copy goes, and its
	// place in the set with it
	if _, err := st.DB.Exec(`INSERT INTO faces (photo_id, ordinal, x1, y1, x2, y2, score, embedding) VALUES (?, 0, ?, ?, ?, ?, ?, ?)`,
		twin.Photo.ID, face.X1, face.Y1, face.X2, face.Y2, face.Score, face.Embedding); err != nil {
		t.Fatal(err)
	}
	if res, err := st.CleanAppCaches(context.Background()); err != nil || res.Removed != 1 {
		t.Fatalf("second cleanup: %+v, %v", res, err)
	}
	if in, _ := st.InSet(set, both); !in[twin.Photo.ID] || in[named.Photo.ID] {
		t.Fatalf("with the copy gone, the set holds its twin: %v", in[twin.Photo.ID])
	}
}
