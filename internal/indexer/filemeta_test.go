package indexer

import (
	"bytes"
	"context"
	"encoding/binary"
	"os"
	"path/filepath"
	"reflect"
	"runtime"
	"strings"
	"testing"
	"time"

	"github.com/auteursoft/archivis/internal/store"
	"github.com/auteursoft/archivis/internal/xmp"
)

// withXMP puts an XMP packet (APP1) at the front of a JPEG.
func withXMP(t *testing.T, src string, packet string) []byte {
	t.Helper()
	b, err := os.ReadFile(src)
	if err != nil || len(b) < 2 || b[0] != 0xFF || b[1] != 0xD8 {
		t.Fatalf("%s: %v", src, err)
	}
	payload := append([]byte("http://ns.adobe.com/xap/1.0/\x00"), packet...)
	var out bytes.Buffer
	out.Write(b[:2])
	out.Write([]byte{0xFF, 0xE1})
	binary.Write(&out, binary.BigEndian, uint16(len(payload)+2))
	out.Write(payload)
	out.Write(b[2:])
	return out.Bytes()
}

func packet(title string, keywords ...string) string {
	var kw strings.Builder
	for _, k := range keywords {
		kw.WriteString("<rdf:li>" + k + "</rdf:li>")
	}
	return `<x:xmpmeta xmlns:x="adobe:ns:meta/"><rdf:RDF xmlns:rdf="http://www.w3.org/1999/02/22-rdf-syntax-ns#">
<rdf:Description xmlns:xmp="http://ns.adobe.com/xap/1.0/" xmlns:dc="http://purl.org/dc/elements/1.1/" xmp:Rating="3">
 <dc:title><rdf:Alt><rdf:li xml:lang="x-default">` + title + `</rdf:li></rdf:Alt></dc:title>
 <dc:subject><rdf:Bag>` + kw.String() + `</rdf:Bag></dc:subject>
</rdf:Description></rdf:RDF></x:xmpmeta>`
}

type metaRig struct {
	t      *testing.T
	root   string
	st     *store.Store
	layout Layout
}

func newMetaRig(t *testing.T) *metaRig {
	st, err := store.Open(filepath.Join(t.TempDir(), "c.db"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { st.Close() })
	return &metaRig{t: t, root: t.TempDir(), st: st, layout: Layout{Dir: t.TempDir()}}
}

func (r *metaRig) run() *Indexer {
	r.t.Helper()
	ix := New(Config{Roots: []string{r.root}, Workers: 1}, r.st, &Engines{}, r.layout)
	if err := ix.Run(context.Background()); err != nil {
		r.t.Fatal(err)
	}
	return ix
}

func (r *metaRig) id(p string) int64 {
	r.t.Helper()
	k, err := r.st.Lookup(p)
	if err != nil || k == nil {
		r.t.Fatalf("%s not catalogued: %v", p, err)
	}
	return k.ID
}

func (r *metaRig) meta(p string) *store.FileMeta {
	r.t.Helper()
	m, err := r.st.FileMetaOf(r.id(p))
	if err != nil {
		r.t.Fatal(err)
	}
	return m
}

func (r *metaRig) keywordPhotos(k string) (int, error) {
	var n int
	err := r.st.DB.QueryRow(`SELECT COUNT(*) FROM photo_keywords WHERE keyword = ?`, k).Scan(&n)
	return n, err
}

// write writes a file and dates it (sidecars written within a second of
// each other would otherwise look alike but for their size).
func write(t *testing.T, p string, b []byte, at time.Time) {
	t.Helper()
	os.MkdirAll(filepath.Dir(p), 0o755)
	if err := os.WriteFile(p, b, 0o644); err != nil {
		t.Fatal(err)
	}
	os.Chtimes(p, at, at)
}

func TestIndexReadsFileMeta(t *testing.T) {
	r := newMetaRig(t)
	day := time.Date(2020, 5, 1, 12, 0, 0, 0, time.UTC)
	a := filepath.Join(r.root, "a.jpg")
	b := filepath.Join(r.root, "b.jpg")
	write(t, a, withXMP(t, "../imageio/testdata/astronaut.jpg", packet("Moon walk", "space", "NASA")), day)
	coffee, _ := os.ReadFile("../imageio/testdata/coffee.jpg")
	write(t, b, coffee, day)

	// new photos: read as they are analysed; one that says nothing is
	// recorded as read, so neither the walker nor backfill reads it again
	ix := r.run()
	if ix.Stats.Indexed.Load() != 2 {
		t.Fatalf("indexed %d", ix.Stats.Indexed.Load())
	}
	m := r.meta(a)
	if m == nil || m.Title != "Moon walk" || !reflect.DeepEqual(m.Keywords, []string{"space", "NASA"}) || m.Rating == nil || *m.Rating != 3 ||
		!reflect.DeepEqual(m.Sources, []string{"embedded XMP"}) || m.Sidecar != "" {
		t.Fatalf("a.jpg: %+v", m)
	}
	if m := r.meta(b); m == nil || !m.Empty() {
		t.Fatalf("b.jpg read as %+v", m)
	}
	if left, _ := r.st.MetaUnread(0, 10); len(left) != 0 {
		t.Fatalf("left unread: %+v", left)
	}

	// nothing changed: nothing read again
	if ix := r.run(); ix.Stats.Meta.Load() != 0 || ix.Stats.Unchanged.Load() != 2 {
		t.Fatalf("unchanged run read %d", ix.Stats.Meta.Load())
	}

	// a sidecar appears beside an unchanged photo: read again, not analysed
	side := filepath.Join(r.root, "b.xmp")
	write(t, side, []byte(packet("Coffee", "cup")), day.Add(time.Hour))
	var progress strings.Builder
	ix = New(Config{Roots: []string{r.root}, Workers: 1, Progress: &progress}, r.st, &Engines{}, r.layout)
	if err := ix.Run(context.Background()); err != nil {
		t.Fatal(err)
	}
	if ix.Stats.Meta.Load() != 1 || ix.Stats.Indexed.Load() != 0 {
		t.Fatalf("sidecar added: meta %d indexed %d", ix.Stats.Meta.Load(), ix.Stats.Indexed.Load())
	}
	if !strings.Contains(progress.String(), "| unchanged 2 | sidecars read 1 |") {
		t.Fatalf("progress: %q", progress.String())
	}
	m = r.meta(b)
	if m.Title != "Coffee" || m.Sidecar != side || m.SidecarSize == 0 || m.SidecarMTime != day.Add(time.Hour).UnixNano() {
		t.Fatalf("with its sidecar: %+v", m)
	}
	if ix := r.run(); ix.Stats.Meta.Load() != 0 {
		t.Fatalf("an unchanged sidecar read again (%d)", ix.Stats.Meta.Load())
	}

	// the sidecar changes (same size, new date)
	write(t, side, []byte(packet("Kaffee", "cup")), day.Add(2*time.Hour))
	if ix := r.run(); ix.Stats.Meta.Load() != 1 || r.meta(b).Title != "Kaffee" {
		t.Fatalf("sidecar changed: meta %d, %+v", ix.Stats.Meta.Load(), r.meta(b))
	}
	// changed again within the second, the same size: read again
	write(t, side, []byte(packet("Koffie", "cup")), day.Add(2*time.Hour+300*time.Millisecond))
	if ix := r.run(); ix.Stats.Meta.Load() != 1 || r.meta(b).Title != "Koffie" {
		t.Fatalf("sidecar changed within a second: meta %d, %+v", ix.Stats.Meta.Load(), r.meta(b))
	}
	// one that can't be read (being written, or damaged) keeps what was read
	write(t, side, []byte(packet("Koffie", "cup")[:40]), day.Add(3*time.Hour))
	if ix := r.run(); ix.Stats.Meta.Load() != 0 || r.meta(b).Title != "Koffie" {
		t.Fatalf("a bad sidecar: meta %d, %+v", ix.Stats.Meta.Load(), r.meta(b))
	}
	// put right, it is read again
	write(t, side, []byte(packet("Koffie", "cup")), day.Add(4*time.Hour))
	if ix := r.run(); ix.Stats.Meta.Load() != 1 || r.meta(b).Title != "Koffie" {
		t.Fatalf("the sidecar put right: meta %d, %+v", ix.Stats.Meta.Load(), r.meta(b))
	}
	// the photo's own NAME.EXT.xmp is read over the shared NAME.xmp: its
	// title wins; the shared one's keywords stay, its own having none
	write(t, b+".xmp", []byte(packet("Espresso")), day.Add(2*time.Hour))
	if ix := r.run(); ix.Stats.Meta.Load() != 1 || r.meta(b).Title != "Espresso" || r.meta(b).Sidecar != b+".xmp" ||
		!reflect.DeepEqual(r.meta(b).Keywords, []string{"cup"}) {
		t.Fatalf("its own sidecar: meta %d, %+v", ix.Stats.Meta.Load(), r.meta(b))
	}
	// the sidecars go: what they said goes with them
	os.Remove(side)
	os.Remove(b + ".xmp")
	if ix := r.run(); ix.Stats.Meta.Load() != 1 || !r.meta(b).Empty() || r.meta(b).Sidecar != "" {
		t.Fatalf("sidecar removed: meta %d, %+v", ix.Stats.Meta.Load(), r.meta(b))
	}
	if n, _ := r.keywordPhotos("cup"); n != 0 {
		t.Fatalf("the sidecar's keyword stayed on %d photos", n)
	}

	// a copy is read as it is catalogued
	c := filepath.Join(r.root, "c.jpg")
	ab, _ := os.ReadFile(a)
	write(t, c, ab, day)
	if ix := r.run(); ix.Stats.Copied.Load() != 1 || r.meta(c) == nil || r.meta(c).Title != "Moon walk" {
		t.Fatalf("copy: copied %d, %+v", ix.Stats.Copied.Load(), r.meta(c))
	}

	// a move is read at its new place, with the sidecar it has there
	id := r.id(a)
	moved := filepath.Join(r.root, "sub", "a.jpg")
	os.MkdirAll(filepath.Dir(moved), 0o755)
	if err := os.Rename(a, moved); err != nil {
		t.Fatal(err)
	}
	write(t, filepath.Join(r.root, "sub", "a.xmp"), []byte(packet("Moon walk, 1969", "Apollo")), day)
	ix = r.run()
	if ix.Stats.Moved.Load() != 1 || r.id(moved) != id {
		t.Fatalf("moved %d, id %d (was %d)", ix.Stats.Moved.Load(), r.id(moved), id)
	}
	if m := r.meta(moved); m.Title != "Moon walk, 1969" || !reflect.DeepEqual(m.Keywords, []string{"Apollo"}) {
		t.Fatalf("after the move: %+v", m)
	}
}

// Photos catalogued before metadata was read: the walker leaves those with
// no sidecar to BackfillMeta, which reads them in id order until its
// deadline and skips files that are not there.
func TestBackfillMeta(t *testing.T) {
	r := newMetaRig(t)
	day := time.Date(2020, 5, 1, 12, 0, 0, 0, time.UTC)
	a := filepath.Join(r.root, "a.jpg")
	b := filepath.Join(r.root, "b.jpg")
	g := filepath.Join(r.root, "0gone.jpg") // first, so a backfill stopping at it would miss the rest
	write(t, a, withXMP(t, "../imageio/testdata/astronaut.jpg", packet("Moon walk", "space")), day)
	coffee, _ := os.ReadFile("../imageio/testdata/coffee.jpg")
	write(t, b, coffee, day)
	orient, _ := os.ReadFile("../imageio/testdata/orient6.jpg")
	write(t, g, orient, day)
	r.run()
	if _, err := r.st.DB.Exec(`DELETE FROM photo_meta; DELETE FROM photo_keywords`); err != nil {
		t.Fatal(err)
	}
	os.Remove(g)

	if ix := r.run(); ix.Stats.Meta.Load() != 0 {
		t.Fatalf("the walker read %d photos without sidecars", ix.Stats.Meta.Load())
	}
	if n, err := BackfillMeta(context.Background(), r.st, time.Now().Add(-time.Second)); n != 0 || err != nil {
		t.Fatalf("past its deadline: read %d, %v", n, err)
	}
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	if n, _ := BackfillMeta(ctx, r.st, time.Time{}); n != 0 {
		t.Fatalf("cancelled: read %d", n)
	}
	n, err := BackfillMeta(context.Background(), r.st, time.Time{})
	if n != 2 || err != nil {
		t.Fatalf("read %d, %v", n, err)
	}
	if m := r.meta(a); m == nil || m.Title != "Moon walk" {
		t.Fatalf("a.jpg: %+v", m)
	}
	if m := r.meta(b); m == nil || !m.Empty() {
		t.Fatalf("b.jpg: %+v", m)
	}
	if n, _ := r.keywordPhotos("space"); n != 1 {
		t.Fatalf("keyword on %d photos", n)
	}
	left, _ := r.st.MetaUnread(0, 10)
	if len(left) != 1 || left[0].Path != g {
		t.Fatalf("left unread: %+v", left)
	}
	if n, _ := BackfillMeta(context.Background(), r.st, time.Time{}); n != 0 {
		t.Fatalf("read again: %d", n)
	}

	// a never-read photo with a sidecar is the walker's
	if _, err := r.st.DB.Exec(`DELETE FROM photo_meta WHERE photo_id = ?`, r.id(b)); err != nil {
		t.Fatal(err)
	}
	write(t, filepath.Join(r.root, "b.xmp"), []byte(packet("Coffee")), day)
	if ix := r.run(); ix.Stats.Meta.Load() != 1 || r.meta(b).Title != "Coffee" {
		t.Fatalf("sidecar, never read: meta %d, %+v", ix.Stats.Meta.Load(), r.meta(b))
	}
}

func TestMetaStale(t *testing.T) {
	dir := t.TempDir()
	p := filepath.Join(dir, "x.jpg")
	at := time.Date(2021, 1, 1, 0, 0, 0, 0, time.UTC)
	if metaStale(p, &store.Known{}) {
		t.Fatal("never read, no sidecar: backfill's")
	}
	if metaStale(p, &store.Known{MetaRead: true}) {
		t.Fatal("read, no sidecar then or now")
	}
	if !metaStale(p, &store.Known{MetaRead: true, Sidecars: "x.xmp\t5\t1\n"}) {
		t.Fatal("its sidecar went")
	}
	if !metaStale(p, &store.Known{MetaRead: true, Sidecar: filepath.Join(dir, "x.xmp")}) {
		t.Fatal("its sidecar went (read before all were recorded)")
	}
	write(t, filepath.Join(dir, "x.xmp"), []byte("12345"), at)
	fs, _ := xmp.SidecarFiles(p)
	sig := xmp.Signature(fs)
	if metaStale(p, &store.Known{MetaRead: true, Sidecars: sig}) {
		t.Fatal("the same sidecar")
	}
	for name, k := range map[string]store.Known{
		"never read":               {Sidecars: sig},
		"read before all recorded": {MetaRead: true, Sidecar: filepath.Join(dir, "x.xmp")},
		"another size or date":     {MetaRead: true, Sidecars: strings.Replace(sig, "\t5\t", "\t6\t", 1)},
	} {
		if !metaStale(p, &k) {
			t.Errorf("%s: not read again", name)
		}
	}
	// its own sidecar appears beside the shared one; then the shared one
	// changes, within the second
	write(t, p+".xmp", []byte("own"), at)
	if !metaStale(p, &store.Known{MetaRead: true, Sidecars: sig}) {
		t.Fatal("its own sidecar appeared")
	}
	fs, _ = xmp.SidecarFiles(p)
	both := xmp.Signature(fs)
	write(t, filepath.Join(dir, "x.xmp"), []byte("54321"), at.Add(300*time.Millisecond))
	if !metaStale(p, &store.Known{MetaRead: true, Sidecars: both}) {
		t.Fatal("the shared sidecar changed under its own")
	}
}

// A JPEG beside its raw file reads the shared NAME.xmp under its own
// NAME.JPG.xmp, and is read again when either changes.
func TestIndexReadsPairSidecars(t *testing.T) {
	r := newMetaRig(t)
	day := time.Date(2020, 5, 1, 12, 0, 0, 0, time.UTC)
	jpg := filepath.Join(r.root, "IMG_0001.JPG")
	coffee, _ := os.ReadFile("../imageio/testdata/coffee.jpg")
	write(t, jpg, coffee, day)
	shared := filepath.Join(r.root, "IMG_0001.xmp")
	write(t, shared, []byte(packet("Cafe de Flore", "Paris")), day)
	r.run()
	if m := r.meta(jpg); m.Title != "Cafe de Flore" {
		t.Fatalf("the shared sidecar: %+v", m)
	}
	// its own sidecar appears holding Archivis's names only
	own, _, err := xmp.Merge(nil, xmp.Names{Faces: []xmp.Face{{Name: "Ada", Stored: xmp.Box{X: .1, Y: .1, W: .2, H: .2}}}, Stored: [2]int{400, 300}, Shown: [2]int{400, 300}})
	if err != nil {
		t.Fatal(err)
	}
	write(t, jpg+".xmp", own, day.Add(time.Hour))
	if ix := r.run(); ix.Stats.Meta.Load() != 1 || r.meta(jpg).Title != "Cafe de Flore" {
		t.Fatalf("with its own sidecar: meta %d, %+v", ix.Stats.Meta.Load(), r.meta(jpg))
	}
	// the shared one is edited (in Lightroom, say): read again
	write(t, shared, []byte(packet("Café de Flore, Paris", "Paris")), day.Add(2*time.Hour))
	if ix := r.run(); ix.Stats.Meta.Load() != 1 || r.meta(jpg).Title != "Café de Flore, Paris" {
		t.Fatalf("the shared sidecar edited: meta %d, %+v", ix.Stats.Meta.Load(), r.meta(jpg))
	}
	if ix := r.run(); ix.Stats.Meta.Load() != 0 {
		t.Fatalf("read again unchanged: %d", ix.Stats.Meta.Load())
	}
}

// Backfill reads a photo's metadata only while its file is the one
// catalogued (same size and date): one changed since waits for the index,
// which reads it again with the rest of the photo.
func TestBackfillMetaOnlyTheCataloguedFile(t *testing.T) {
	r := newMetaRig(t)
	day := time.Date(2020, 5, 1, 12, 0, 0, 0, time.UTC)
	a := filepath.Join(r.root, "a.jpg")
	coffee, _ := os.ReadFile("../imageio/testdata/coffee.jpg")
	write(t, a, coffee, day)
	r.run()
	if _, err := r.st.DB.Exec(`DELETE FROM photo_meta; DELETE FROM photo_keywords`); err != nil {
		t.Fatal(err)
	}
	astro := withXMP(t, "../imageio/testdata/astronaut.jpg", packet("Moon walk", "space"))
	for what, put := range map[string]func(){
		"another picture, another date": func() { write(t, a, astro, day.Add(time.Hour)) },
		"another picture, its date":     func() { write(t, a, astro, day) },
		"its bytes, another date":       func() { write(t, a, coffee, day.Add(time.Hour)) },
	} {
		put()
		if n, err := BackfillMeta(context.Background(), r.st, time.Time{}); n != 0 || err != nil {
			t.Fatalf("%s: read %d, %v", what, n, err)
		}
		if m := r.meta(a); m != nil {
			t.Fatalf("%s: recorded for it: %+v", what, m)
		}
	}
	write(t, a, coffee, day) // as catalogued again
	if n, _ := BackfillMeta(context.Background(), r.st, time.Time{}); n != 1 || r.meta(a) == nil {
		t.Fatal("the catalogued file was not read")
	}
}

// The size and date noted for a sidecar are those of the file whose content
// was read: one saved over it meanwhile (an editor saving just then) looks
// changed next time, and is read again, rather than its old content passing
// for current.
func TestReadFileMetaNotesTheSidecarRead(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("Windows doesn't let a file open for reading be replaced: this can't happen there")
	}
	dir := t.TempDir()
	photo := filepath.Join(dir, "a.jpg")
	b, _ := os.ReadFile("../imageio/testdata/coffee.jpg")
	os.WriteFile(photo, b, 0o644)
	side := filepath.Join(dir, "a.jpg.xmp")
	first := packet("First")
	os.WriteFile(side, []byte(first), 0o644)
	t.Cleanup(func() { xmp.SidecarRead = nil })
	xmp.SidecarRead = func(p string) {
		xmp.SidecarRead = nil
		next := filepath.Join(dir, "next.xmp")
		os.WriteFile(next, []byte(packet("Second, saved over it with a longer title")), 0o644)
		os.Rename(next, p) // as an editor saves: a new file put in its place
	}
	m, err := ReadFileMeta(photo)
	if err != nil || m.Title != "First" {
		t.Fatalf("%+v %v", m, err)
	}
	if m.SidecarSize != int64(len(first)) {
		t.Fatalf("noted size %d, but %d bytes were read", m.SidecarSize, len(first))
	}
	k := &store.Known{MetaRead: true, Sidecar: m.Sidecar, SidecarSize: m.SidecarSize, SidecarMTime: m.SidecarMTime, Sidecars: m.Sidecars}
	if !metaStale(photo, k) {
		t.Fatal("the sidecar saved meanwhile would not be read")
	}
}

// A sidecar whose lookup fails (other than "not there") is not taken for
// none: reading fails, so what was read before is kept, and it is read
// again next time.
func TestSidecarThatCantBeLookedUp(t *testing.T) {
	dir := t.TempDir()
	photo := filepath.Join(dir, "a.jpg")
	b, _ := os.ReadFile("../imageio/testdata/coffee.jpg")
	os.WriteFile(photo, b, 0o644)
	side := filepath.Join(dir, "a.jpg.xmp")
	if err := os.Symlink(side, side); err != nil { // a loop: looking it up fails
		t.Skipf("no symbolic links here: %v", err)
	}
	if _, err := ReadFileMeta(photo); err == nil {
		t.Fatal("read as if it had no sidecar")
	}
	if !metaStale(photo, &store.Known{MetaRead: true, Sidecar: side, SidecarSize: 10, SidecarMTime: 1}) {
		t.Fatal("not read again")
	}
}

// A sidecar saved again in place within the second or two its disk dates
// files to, the same size, has the date and size of the one read. So one
// read that soon after it was saved has no date noted: the next run reads
// it once more, and, its date by then settled, notes it and reads no more.
func TestSidecarSavedAgainWithinItsDate(t *testing.T) {
	r := newMetaRig(t)
	day := time.Date(2020, 5, 1, 12, 0, 0, 0, time.UTC)
	b := filepath.Join(r.root, "b.jpg")
	coffee, _ := os.ReadFile("../imageio/testdata/coffee.jpg")
	write(t, b, coffee, day)
	side := filepath.Join(r.root, "b.xmp")
	saved := day.Add(time.Hour)
	t.Cleanup(func() { now = time.Now })
	now = func() time.Time { return saved.Add(time.Second) }

	write(t, side, []byte(packet("First")), saved)
	r.run()
	if m := r.meta(b); m == nil || m.Title != "First" || m.Sidecar != side {
		t.Fatalf("%+v", m)
	}
	write(t, side, []byte(packet("Again")), saved) // the same size and date
	if ix := r.run(); ix.Stats.Meta.Load() != 1 || r.meta(b).Title != "Again" {
		t.Fatalf("saved again within its date: meta %d, %+v", ix.Stats.Meta.Load(), r.meta(b))
	}
	// not for ever: once its date is two seconds old it is read, noted, and left
	now = func() time.Time { return saved.Add(2 * time.Second) }
	if ix := r.run(); ix.Stats.Meta.Load() != 1 || r.meta(b).SidecarMTime != saved.UnixNano() {
		t.Fatalf("settled: meta %d, %+v", ix.Stats.Meta.Load(), r.meta(b))
	}
	if ix := r.run(); ix.Stats.Meta.Load() != 0 || r.meta(b).Title != "Again" {
		t.Fatalf("read again for ever: meta %d, %+v", ix.Stats.Meta.Load(), r.meta(b))
	}

	// a date ahead of the clock: within the two seconds it is as new; further
	// (a clock set wrong) it is a date like another, or it would be read on
	// every run
	for ahead, want := range map[time.Duration]int64{time.Second: 0, time.Hour: saved.Add(2*time.Second + time.Hour).UnixNano()} {
		write(t, side, []byte(packet("Ahead")), saved.Add(2*time.Second+ahead))
		m, err := ReadFileMeta(b)
		if err != nil || m.Title != "Ahead" || m.SidecarMTime != want || m.SidecarSize == 0 {
			t.Fatalf("dated %v ahead: %+v %v", ahead, m, err)
		}
	}
}

// Backfill says what it could not read: how many photos' files were not
// there, could not be read, or had changed, how many are left, and the
// first of them with its reason.
func TestBackfillMetaSaysWhatItLeft(t *testing.T) {
	r := newMetaRig(t)
	day := time.Date(2020, 5, 1, 12, 0, 0, 0, time.UTC)
	a := filepath.Join(r.root, "a.jpg")
	bad := filepath.Join(r.root, "bad.jpg")
	changed := filepath.Join(r.root, "changed.jpg")
	gone := filepath.Join(r.root, "gone.jpg")
	coffee, _ := os.ReadFile("../imageio/testdata/coffee.jpg")
	orient, _ := os.ReadFile("../imageio/testdata/orient6.jpg")
	write(t, a, withXMP(t, "../imageio/testdata/astronaut.jpg", packet("Moon walk", "space")), day)
	write(t, bad, coffee, day)
	write(t, changed, orient, day)
	write(t, gone, withXMP(t, "../imageio/testdata/coffee.jpg", packet("Gone")), day)
	r.run()
	if _, err := r.st.DB.Exec(`DELETE FROM photo_meta; DELETE FROM photo_keywords`); err != nil {
		t.Fatal(err)
	}
	if n, err := r.st.MetaUnreadCount(); n != 4 || err != nil {
		t.Fatalf("unread: %d %v", n, err)
	}
	write(t, filepath.Join(r.root, "bad.xmp"), []byte(packet("Cut short")[:40]), day)
	write(t, changed, orient, day.Add(time.Hour))
	os.Remove(gone)

	// stopped before it began: all are left, none is said to be unreadable
	b, err := BackfillMetaStats(context.Background(), r.st, time.Now().Add(-time.Second))
	if err != nil || b != (MetaBackfill{Left: 4}) || b.String() != "read the metadata of 0 photos; 4 left" {
		t.Fatalf("past its deadline: %+v %v", b, err)
	}
	b, err = BackfillMetaStats(context.Background(), r.st, time.Time{})
	if err != nil || b.Read != 1 || b.Missing != 1 || b.Failed != 1 || b.Changed != 1 || b.Left != 3 {
		t.Fatalf("%+v %v", b, err)
	}
	if want := "read the metadata of 1 photos; 1 files not found; 1 could not be read; 1 files changed since they were catalogued (the next index reads them); 3 left"; b.String() != want {
		t.Fatalf("%q", b.String())
	}
	// the first in the catalogue's order, with its own reason
	first, why := bad, "bad.xmp can't be read as XMP"
	for p, w := range map[string]string{changed: "it changed since it was catalogued", gone: "it is not there"} {
		if r.id(p) < r.id(first) {
			first, why = p, w
		}
	}
	if !strings.HasPrefix(b.First, first+": ") || !strings.Contains(b.First, why) {
		t.Fatalf("the first: %q, want %s (%s)", b.First, first, why)
	}
	if m := r.meta(a); m == nil || m.Title != "Moon walk" {
		t.Fatalf("a.jpg: %+v", m)
	}
	// nothing left: nothing more to say
	os.Remove(filepath.Join(r.root, "bad.xmp"))
	write(t, changed, orient, day)
	write(t, gone, withXMP(t, "../imageio/testdata/coffee.jpg", packet("Gone")), day)
	b, err = BackfillMetaStats(context.Background(), r.st, time.Time{})
	if err != nil || b != (MetaBackfill{Read: 3}) || b.String() != "read the metadata of 3 photos" {
		t.Fatalf("all there again: %+v %v", b, err)
	}
	if n, err := BackfillMeta(context.Background(), r.st, time.Time{}); n != 0 || err != nil {
		t.Fatalf("again: %d %v", n, err)
	}
}

// A photo found unchanged whose sidecar changed has only its metadata read
// again. If its file is replaced between the walk and that read, what is
// read is the other file's: it is not recorded for this photo, whose record
// the next index run replaces. Still the file the walk saw, it is recorded.
func TestMetaOnlyNotForAFileReplacedMeanwhile(t *testing.T) {
	r := newMetaRig(t)
	day := time.Date(2020, 5, 1, 12, 0, 0, 0, time.UTC)
	a := filepath.Join(r.root, "a.jpg")
	write(t, a, withXMP(t, "../imageio/testdata/coffee.jpg", packet("Coffee", "drink")), day)
	ix := r.run()
	id := r.id(a)
	seen, err := os.Stat(a)
	if err != nil {
		t.Fatal(err)
	}
	// still the file the walk saw: read
	if o := ix.process(job{path: a, info: seen, metaOnly: true, id: id}); o.err != nil || o.metaFor != id || o.meta == nil || o.meta.Title != "Coffee" {
		t.Fatalf("unchanged: %+v (meta %+v)", o, o.meta)
	}
	astro := withXMP(t, "../imageio/testdata/astronaut.jpg", packet("Moon walk", "space"))
	for what, put := range map[string]func(){
		"another picture, another date": func() { write(t, a, astro, day.Add(time.Hour)) },
		"another picture, its date":     func() { write(t, a, astro, day) },
		"gone":                          func() { os.Remove(a) },
	} {
		put()
		if o := ix.process(job{path: a, info: seen, metaOnly: true, id: id}); o.err != nil || o.metaFor != id || o.meta != nil {
			t.Fatalf("%s: metadata read for the photo: %+v (meta %+v)", what, o, o.meta)
		}
	}
	if m := r.meta(a); m == nil || m.Title != "Coffee" {
		t.Fatalf("the photo's recorded metadata: %+v", m)
	}
}

// A sidecar that no longer holds XMP (damaged, or something else written in
// its place) is not read as one that says nothing: what was read before is
// kept, and it is read again once it is XMP again.
func TestDamagedSidecarKeepsWhatWasRead(t *testing.T) {
	r := newMetaRig(t)
	day := time.Date(2020, 5, 1, 12, 0, 0, 0, time.UTC)
	a := filepath.Join(r.root, "a.jpg")
	coffee, _ := os.ReadFile("../imageio/testdata/coffee.jpg")
	write(t, a, coffee, day)
	write(t, a+".xmp", []byte(packet("Coffee", "drink")), day)
	r.run()
	if m := r.meta(a); m == nil || m.Title != "Coffee" {
		t.Fatalf("read at first: %+v", m)
	}
	for what, b := range map[string]string{"text": "garbage, a longer line of it", "other XML": `<settings><theme>dark</theme></settings>`} {
		write(t, a+".xmp", []byte(b), day.Add(time.Hour))
		r.run()
		if m := r.meta(a); m == nil || m.Title != "Coffee" || len(m.Keywords) != 1 {
			t.Fatalf("%s in the sidecar's place: recorded %+v", what, m)
		}
	}
	write(t, a+".xmp", []byte(packet("Espresso", "drink")), day.Add(2*time.Hour))
	r.run()
	if m := r.meta(a); m == nil || m.Title != "Espresso" {
		t.Fatalf("XMP again: %+v", m)
	}
}
