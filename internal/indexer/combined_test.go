package indexer

import (
	"bytes"
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/auteursoft/archivis/internal/store"
)

// What goes wrong only with the features together: a collection relocated
// (the Storage page) whose photos have metadata read from their sidecars.

// sidecarNamed reports whether a file's name is an XMP sidecar's.
func sidecarNamed(name string) bool {
	return strings.EqualFold(filepath.Ext(name), ".xmp")
}

// combined is a collection of photos at old, each with two faces, catalogued
// as an index leaves them (by their size, date and content), which is then
// moved or copied to the folder to and relocated there.
type combined struct {
	t       *testing.T
	st      *store.Store
	old, to string
	ids     map[string]int64
	log     bytes.Buffer
}

func newCombined(t *testing.T, names ...string) *combined {
	t.Helper()
	base := realTempDir(t)
	r := &combined{t: t, old: filepath.Join(base, "Drive1", "Archive"), to: filepath.Join(base, "Drive2", "Archive"), ids: map[string]int64{}}
	jpg, err := os.ReadFile("../imageio/testdata/coffee.jpg")
	if err != nil {
		t.Fatal(err)
	}
	st, err := store.Open(filepath.Join(base, "c.db"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { st.Close() })
	r.st = st
	var rs []*store.Result
	for i, n := range names {
		p := filepath.Join(r.old, filepath.FromSlash(n))
		if err := os.MkdirAll(filepath.Dir(p), 0o755); err != nil {
			t.Fatal(err)
		}
		// each its own picture, of the same size
		if err := os.WriteFile(p, append(bytes.Clone(jpg), byte('a'+i)), 0o644); err != nil {
			t.Fatal(err)
		}
		fi, _ := os.Stat(p)
		fp, err := Fingerprint(p, fi.Size())
		if err != nil {
			t.Fatal(err)
		}
		res := &store.Result{Photo: store.Photo{Path: p, Size: fi.Size(), MTime: fi.ModTime().Unix(), Fingerprint: fp, Width: 300, Height: 400, Version: store.SchemaVersion}}
		res.Faces = []store.Face{{Ordinal: 0, X1: 0.5, Y1: 0.1, X2: 0.8, Y2: 0.3, Embedding: []byte{1}}, {Ordinal: 1, X1: 0.1, Y1: 0.6, X2: 0.2, Y2: 0.7, Embedding: []byte{1}}}
		rs = append(rs, res)
	}
	if err := st.Save(rs); err != nil {
		t.Fatal(err)
	}
	for i, res := range rs {
		r.ids[names[i]] = res.Photo.ID
	}
	if err := st.RecordRoots([]string{r.old}); err != nil {
		t.Fatal(err)
	}
	return r
}

// label names the photo's first face by hand.
// index runs an index of the collections, as the nightly job does.
func (r *combined) index() *Indexer {
	r.t.Helper()
	roots, err := r.st.Roots()
	if err != nil {
		r.t.Fatal(err)
	}
	ix := New(Config{Roots: roots, Workers: 1, Progress: &r.log}, r.st, &Engines{}, Layout{Dir: r.t.TempDir()})
	if err := ix.Run(context.Background()); err != nil {
		r.t.Fatal(err)
	}
	return ix
}

// moveTo moves the collection's folder to the new place, with all that is
// in it, and relocates the collection there.
func (r *combined) moveTo() {
	r.t.Helper()
	if err := os.MkdirAll(filepath.Dir(r.to), 0o755); err != nil {
		r.t.Fatal(err)
	}
	if err := os.Rename(r.old, r.to); err != nil {
		r.t.Fatal(err)
	}
	r.relocate(false)
}

// copyTo copies the collection's files to the new place, the photos with
// their dates and the sidecars (if any are copied) dated an hour later,
// and relocates the collection there; the old files stay. The photos named
// in other are other pictures there, of the same size.
func (r *combined) copyTo(sidecars bool, other ...string) {
	r.t.Helper()
	es, err := os.ReadDir(r.old)
	if err != nil {
		r.t.Fatal(err)
	}
	if err := os.MkdirAll(r.to, 0o755); err != nil {
		r.t.Fatal(err)
	}
	for _, e := range es {
		n := e.Name()
		if sidecarNamed(n) && !sidecars {
			continue
		}
		b, err := os.ReadFile(filepath.Join(r.old, n))
		if err != nil {
			r.t.Fatal(err)
		}
		fi, _ := e.Info()
		at := fi.ModTime()
		if sidecarNamed(n) {
			at = at.Add(time.Hour)
		}
		for _, o := range other {
			if o == n {
				b[len(b)-1] = 'X'
			}
		}
		if err := os.WriteFile(filepath.Join(r.to, n), b, 0o644); err != nil {
			r.t.Fatal(err)
		}
		os.Chtimes(filepath.Join(r.to, n), at, at)
	}
	r.relocate(len(other) > 0)
}

func (r *combined) relocate(force bool) {
	r.t.Helper()
	if n, err := RelocateCollection(r.st, r.old, r.to, "", force); err != nil || int(n) != len(r.ids) {
		r.t.Fatalf("relocating: %d photos, %v", n, err)
	}
}

// meta is what was read of the photo's own metadata.
func (r *combined) meta(name string) store.FileMeta {
	r.t.Helper()
	m, err := r.st.FileMetaOf(r.ids[name])
	if err != nil {
		r.t.Fatal(err)
	}
	if m == nil {
		return store.FileMeta{}
	}
	return *m
}

// What a photo's metadata was read from is recorded by the sidecars' whole
// path (photo_meta's sidecar, with its size and date), and a relocation leaves those as they were. The index that confirms each
// relocated photo reads its metadata once more, from the sidecars beside
// it at the new place, and the index after that finds nothing to read: no
// sidecar at the old path is named for good, and none is read on every run.
func TestRelocatedCollectionReadsItsSidecarsAgainOnce(t *testing.T) {
	day := time.Now().Add(-24 * time.Hour)
	rig := func(t *testing.T) *combined {
		r := newCombined(t, "a.jpg", "b.jpg", "c.jpg")
		write(t, filepath.Join(r.old, "a.jpg.xmp"), []byte(packet("Its own", "one")), day)
		write(t, filepath.Join(r.old, "b.jpg.xmp"), []byte(packet("Bee")), day)
		write(t, filepath.Join(r.old, "c.xmp"), []byte(packet("Shared")), day) // c.jpg has none of its own
		if ix := r.index(); ix.Stats.Meta.Load() != 3 {
			t.Fatalf("read the sidecars of %d photos, want 3", ix.Stats.Meta.Load())
		}
		if ix := r.index(); ix.Stats.Meta.Load() != 0 {
			t.Fatalf("read %d again before any relocation", ix.Stats.Meta.Load())
		}
		if m := r.meta("a.jpg"); m.Sidecar != filepath.Join(r.old, "a.jpg.xmp") {
			t.Fatalf("recorded as read from %q", m.Sidecar)
		}
		return r
	}
	// at reports whether the photo's metadata is recorded as read from the
	// sidecar side, and no other
	at := func(m store.FileMeta, side string) bool {
		return m.Sidecar == side
	}
	t.Run("moved", func(t *testing.T) {
		r := rig(t)
		r.moveTo()
		// until an index has run, what was read stands, as read at the old place
		if m := r.meta("a.jpg"); m.Title != "Its own" || !at(m, filepath.Join(r.old, "a.jpg.xmp")) {
			t.Fatalf("after the relocation: %+v", m)
		}
		ix := r.index()
		if ix.Stats.Gaps.Load() != 0 || ix.Stats.Queued.Load() != 3 || ix.Stats.Indexed.Load() != 0 {
			t.Fatalf("the index after: %d gaps, %d read, %d analysed\n%s", ix.Stats.Gaps.Load(), ix.Stats.Queued.Load(), ix.Stats.Indexed.Load(), r.log.String())
		}
		for name, side := range map[string]string{"a.jpg": "a.jpg.xmp", "b.jpg": "b.jpg.xmp", "c.jpg": "c.xmp"} {
			if m := r.meta(name); !at(m, filepath.Join(r.to, side)) || m.Title == "" {
				t.Errorf("%s is recorded as read from %q, title %q; want %s", name, m.Sidecar, m.Title, filepath.Join(r.to, side))
			}
		}
		var n int
		if r.st.DB.QueryRow(`SELECT COUNT(*) FROM photo_keywords WHERE key = 'one'`).Scan(&n); n != 1 {
			t.Errorf("the keyword is on %d photos, want 1", n)
		}
		// settled: the next index reads nothing
		if ix := r.index(); ix.Stats.Queued.Load() != 0 || ix.Stats.Meta.Load() != 0 || ix.Stats.Unchanged.Load() != 3 {
			t.Fatalf("the second index after read %d photos and %d sidecars again", ix.Stats.Queued.Load(), ix.Stats.Meta.Load())
		}
	})
	// b.jpg is another picture at the new place: the photo goes back, with
	// what was read of it where it was; what the sidecar beside the other
	// picture says is that new photo's
	t.Run("onto another picture", func(t *testing.T) {
		r := rig(t)
		r.copyTo(true, "b.jpg")
		write(t, filepath.Join(r.to, "b.jpg.xmp"), []byte(packet("Not bee")), day)
		if ix := r.index(); ix.Stats.Gaps.Load() != 1 {
			t.Fatalf("gaps %d, want 1:\n%s", ix.Stats.Gaps.Load(), r.log.String())
		}
		if m := r.meta("b.jpg"); m.Title != "Bee" || !at(m, filepath.Join(r.old, "b.jpg.xmp")) {
			t.Fatalf("the photo that went back: %+v", m)
		}
		k, err := r.st.Lookup(filepath.Join(r.to, "b.jpg"))
		if err != nil || k == nil || k.ID == r.ids["b.jpg"] || k.Sidecar != filepath.Join(r.to, "b.jpg.xmp") {
			t.Fatalf("the picture found there: %+v %v", k, err)
		}
		if m, _ := r.st.FileMetaOf(k.ID); m == nil || m.Title != "Not bee" {
			t.Fatalf("the picture found there says %+v", m)
		}
		if ix := r.index(); ix.Stats.Queued.Load() != 0 || ix.Stats.Meta.Load() != 0 {
			t.Fatalf("the second index after read %d photos and %d sidecars again", ix.Stats.Queued.Load(), ix.Stats.Meta.Load())
		}
	})
}

// sidecarsIn lists the sidecars in dir, by name.
// archivis meta backfill does not read a relocated photo that no index has
// confirmed yet: what the file at its new path says may be another
// picture's. It was kept from it only by the file's date not being the 0
// such a photo is catalogued with, so a file dated 1970 was read. The index
// that confirms the photo reads it; one that went back is the backfill's
// again, where it is.
func TestBackfillMetaWaitsForARelocatedPhotoToBeConfirmed(t *testing.T) {
	day := time.Now().Add(-24 * time.Hour)
	for name, epoch := range map[string]bool{"copied with their dates": false, "files dated 1970": true} {
		t.Run(name, func(t *testing.T) {
			r := newCombined(t, "a.jpg", "b.jpg")
			write(t, filepath.Join(r.old, "a.jpg.xmp"), []byte(packet("Its own")), day)
			write(t, filepath.Join(r.old, "b.jpg.xmp"), []byte(packet("Bee")), day)
			r.copyTo(true, "b.jpg")
			write(t, filepath.Join(r.to, "b.jpg.xmp"), []byte(packet("Not bee")), day)
			if epoch {
				for _, n := range []string{"a.jpg", "b.jpg"} {
					if err := os.Chtimes(filepath.Join(r.to, n), time.Unix(0, 0), time.Unix(0, 0)); err != nil {
						t.Fatal(err)
					}
				}
			}
			b, err := BackfillMetaStats(context.Background(), r.st, time.Time{})
			if err != nil || b.Read != 0 || b.Left != 2 || b.Unconfirmed != 2 || !strings.Contains(b.First, "relocated") {
				t.Fatalf("before any index: %+v %v, want nothing read, and both said to wait for the index", b, err)
			}
			if m := r.meta("b.jpg"); m.Title != "" || m.Sidecar != "" {
				t.Fatalf("what the other picture's sidecar says was recorded for the photo: %+v", m)
			}
			if ix := r.index(); ix.Stats.Gaps.Load() != 1 {
				t.Fatalf("gaps %d, want 1:\n%s", ix.Stats.Gaps.Load(), r.log.String())
			}
			if m := r.meta("a.jpg"); m.Title != "Its own" || m.Sidecar != filepath.Join(r.to, "a.jpg.xmp") {
				t.Fatalf("the confirmed photo: %+v", m)
			}
			// the photo that went back is outside any collection: read
			// where it is, by the backfill
			if b, err := BackfillMetaStats(context.Background(), r.st, time.Time{}); err != nil || b.Read != 1 || b.Left != 0 {
				t.Fatalf("once confirmed: %+v %v", b, err)
			}
			if m := r.meta("b.jpg"); m.Title != "Bee" || m.Sidecar != filepath.Join(r.old, "b.jpg.xmp") {
				t.Fatalf("the photo that went back: %+v", m)
			}
		})
	}
}
