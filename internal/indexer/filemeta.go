package indexer

import (
	"context"
	"os"
	"strings"
	"time"

	"github.com/auteursoft/archivis/internal/store"
	"github.com/auteursoft/archivis/internal/xmp"
)

// What files say about themselves (XMP, IPTC-IIM, sidecars) is read when a
// photo is indexed, copied or moved; again when its sidecar changes; and
// for photos catalogued before, by BackfillMeta.

// ReadFileMeta reads a photo file's metadata.
func ReadFileMeta(path string) (*store.FileMeta, error) {
	m, sides, err := xmp.ReadFiles(path)
	if err != nil {
		return nil, err
	}
	fm := &store.FileMeta{Title: m.Title, Caption: m.Caption, Headline: m.Headline, Keywords: m.Keywords, Rating: m.Rating,
		Label: m.Label, Creator: strings.Join(m.Creator, ", "), Place: m.Place(), Sources: m.Sources, ReadAt: time.Now().Unix()}
	for _, r := range m.People {
		fm.People = append(fm.People, store.FileRegion{Name: r.Name, X: r.X, Y: r.Y, W: r.W, H: r.H})
	}
	// all it read (each as the very file read: one saved over it since
	// looks changed next time), to tell when any changes; the photo's own
	// (else the shared one) as its sidecar
	fm.Sidecars = xmp.Signature(sides)
	if n := len(sides); n > 0 {
		s := sides[n-1]
		fm.Sidecar, fm.SidecarSize, fm.SidecarMTime = s.Path, s.Info.Size(), s.Info.ModTime().UnixNano()
	}
	return fm, nil
}

// readMeta is ReadFileMeta, logging a failure (the photo is indexed
// without it, and what was read before is kept).
func (ix *Indexer) readMeta(path string) *store.FileMeta {
	m, err := ReadFileMeta(path)
	if err != nil {
		ix.logf("\nwarning: reading the metadata of %s: %v\n", path, err)
		return nil
	}
	return m
}

// metaStale reports whether an unchanged photo's metadata is to be read
// again: one of its sidecars (the shared NAME.xmp, its own NAME.EXT.xmp)
// appeared, changed or went. A photo with no sidecar whose metadata was
// never read is BackfillMeta's: looking into every unchanged file would
// read terabytes on the first run. One read before its sidecars were all
// recorded (Sidecars "") is read again once.
func metaStale(path string, k *store.Known) bool {
	fs, err := xmp.SidecarFiles(path)
	if err != nil {
		return true // read again: that fails, and keeps what was read before
	}
	now := xmp.Signature(fs)
	if now == "" {
		return k.MetaRead && (k.Sidecars != "" || k.Sidecar != "")
	}
	return !k.MetaRead || now != k.Sidecars
}

// BackfillMeta reads the metadata of photos catalogued before it was read,
// until deadline (zero: all), and returns how many it read. Photos whose
// files are not there now are left for another run.
func BackfillMeta(ctx context.Context, st *store.Store, deadline time.Time) (int, error) {
	n := 0
	after := int64(0)
	for {
		batch, err := st.MetaUnread(after, 200)
		if err != nil || len(batch) == 0 {
			return n, err
		}
		for _, b := range batch {
			if ctx.Err() != nil || (!deadline.IsZero() && time.Now().After(deadline)) {
				return n, ctx.Err()
			}
			after = b.ID
			m, err := ReadFileMeta(b.Path)
			// only while the file is (still, once read) the one catalogued:
			// one changed since is the index's to read again
			if err != nil || !stillCatalogued(b) {
				continue // not there, unreadable, or changed: another run
			}
			if err := st.SetFileMeta(b.ID, m); err != nil {
				return n, err
			}
			n++
		}
	}
}

// stillCatalogued reports whether the file at a photo's path is still the one
// catalogued: a regular file of its size and date.
func stillCatalogued(b store.MetaToRead) bool {
	fi, err := os.Stat(b.Path)
	return err == nil && fi.Mode().IsRegular() && fi.Size() == b.Size && fi.ModTime().Unix() == b.MTime
}
