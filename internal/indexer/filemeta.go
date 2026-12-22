package indexer

import (
	"context"
	"os"
	"strings"
	"time"

	"github.com/auteursoft/archivis/internal/store"
	"github.com/auteursoft/archivis/internal/xmp"
)

// now is the time (tests set it).
var now = time.Now

// What files say about themselves (XMP, IPTC-IIM, sidecars) is read when a
// photo is indexed, copied or moved; again when its sidecar changes; and
// for photos catalogued before, by BackfillMeta.

// settle is how long after its date a sidecar could still be saved again
// with that same date: disks date files to a second or two (FAT), so one
// saved again in place that soon, the same size, looks like the one read.
const settle = 2 * time.Second

// ReadFileMeta reads a photo file's metadata.
func ReadFileMeta(path string) (*store.FileMeta, error) {
	at := now() // before it is read: a save after this is the one to notice
	m, side, info, err := xmp.ReadInfo(path)
	if err != nil {
		return nil, err
	}
	fm := &store.FileMeta{Title: m.Title, Caption: m.Caption, Headline: m.Headline, Keywords: m.Keywords, Rating: m.Rating,
		Label: m.Label, Creator: strings.Join(m.Creator, ", "), Place: m.Place(), Sources: m.Sources, ReadAt: at.Unix()}
	for _, r := range m.People {
		fm.People = append(fm.People, store.FileRegion{Name: r.Name, X: r.X, Y: r.Y, W: r.W, H: r.H})
	}
	if side != "" && info != nil {
		// of the file read, not of one saved over it since: that one
		// looks changed next time, and is read again
		fm.Sidecar, fm.SidecarSize, fm.SidecarMTime = side, info.Size(), info.ModTime().UnixNano()
		// read within settle of its date, it gets no date: so it looks
		// changed next time and is read once more, then with its date. One
		// dated further ahead of the clock keeps its date, or it would be
		// read on every run
		if d := at.Sub(info.ModTime()); d > -settle && d < settle {
			fm.SidecarMTime = 0
		}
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
// again: its sidecar appeared, changed, went, or is another file. A photo
// with no sidecar whose metadata was never read is BackfillMeta's: looking
// into every unchanged file would read terabytes on the first run.
func metaStale(path string, k *store.Known) bool {
	side, fi, err := xmp.Sidecar(path)
	if err != nil {
		return true // read again: that fails, and keeps what was read before
	}
	if side == "" {
		return k.MetaRead && k.Sidecar != ""
	}
	// to the nanosecond: a sidecar can be saved twice, the same size,
	// within a second
	return !k.MetaRead || side != k.Sidecar || fi.Size() != k.SidecarSize || fi.ModTime().UnixNano() != k.SidecarMTime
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
