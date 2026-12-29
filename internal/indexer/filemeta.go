package indexer

import (
	"context"
	"errors"
	"fmt"
	"io/fs"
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
	m, sides, err := xmp.ReadFiles(path)
	if err != nil {
		return nil, err
	}
	fm := &store.FileMeta{Title: m.Title, Caption: m.Caption, Headline: m.Headline, Keywords: m.Keywords, Rating: m.Rating,
		Label: m.Label, Creator: strings.Join(m.Creator, ", "), Place: m.Place(), Sources: m.Sources, ReadAt: at.Unix()}
	for _, r := range m.People {
		fm.People = append(fm.People, store.FileRegion{Name: r.Name, X: r.X, Y: r.Y, W: r.W, H: r.H})
	}
	// all it read (each as the very file read: one saved over it since
	// looks changed next time), to tell when any changes; the photo's own
	// (else the shared one) as its sidecar. One read within settle of its
	// date gets no date: so it looks changed next time and is read once
	// more, then with its date. One dated further ahead of the clock keeps
	// its date, or it would be read on every run
	date := func(s xmp.SidecarFile) int64 {
		if d := at.Sub(s.Info.ModTime()); d > -settle && d < settle {
			return 0
		}
		return s.Info.ModTime().UnixNano()
	}
	fm.Sidecars = xmp.SignatureDated(sides, date)
	if n := len(sides); n > 0 {
		s := sides[n-1]
		fm.Sidecar, fm.SidecarSize, fm.SidecarMTime = s.Path, s.Info.Size(), date(s)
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
	sig := xmp.Signature(fs)
	if sig == "" {
		return k.MetaRead && (k.Sidecars != "" || k.Sidecar != "")
	}
	return !k.MetaRead || sig != k.Sidecars
}

// MetaBackfill is what a BackfillMeta run did.
type MetaBackfill struct {
	Read    int    // photos whose metadata was read and saved
	Missing int    // files not there (a drive not mounted, or deleted)
	Failed  int    // files, or their sidecars, that could not be read
	Changed int    // files changed since they were catalogued (the next index reads them)
	Left    int    // photos still unread afterwards: those, and any the run stopped before
	First   string // the first photo not read, and why ("" for none)

	// relocated photos no index has confirmed yet (the next index reads them)
	Unconfirmed int
}

func (b MetaBackfill) String() string {
	s := fmt.Sprintf("read the metadata of %d photos", b.Read)
	if b.Missing > 0 {
		s += fmt.Sprintf("; %d files not found", b.Missing)
	}
	if b.Failed > 0 {
		s += fmt.Sprintf("; %d could not be read", b.Failed)
	}
	if b.Changed > 0 {
		s += fmt.Sprintf("; %d files changed since they were catalogued (the next index reads them)", b.Changed)
	}
	if b.Unconfirmed > 0 {
		s += fmt.Sprintf("; %d relocated and not yet confirmed (the next index reads them)", b.Unconfirmed)
	}
	if b.Left > 0 {
		s += fmt.Sprintf("; %d left", b.Left)
	}
	return s
}

// BackfillMeta reads the metadata of photos catalogued before it was read,
// until deadline (zero: all), and returns how many it read. Photos whose
// files are not there now are left for another run.
func BackfillMeta(ctx context.Context, st *store.Store, deadline time.Time) (int, error) {
	b, err := BackfillMetaStats(ctx, st, deadline)
	return b.Read, err
}

// BackfillMetaStats is BackfillMeta, saying also what it could not read:
// how many photos, why, and the first of them.
func BackfillMetaStats(ctx context.Context, st *store.Store, deadline time.Time) (MetaBackfill, error) {
	var b MetaBackfill
	err := backfillMeta(ctx, st, deadline, &b)
	if left, cerr := st.MetaUnreadCount(); cerr == nil {
		b.Left = left
	} else if err == nil {
		err = cerr
	}
	return b, err
}

func backfillMeta(ctx context.Context, st *store.Store, deadline time.Time, b *MetaBackfill) error {
	after := int64(0)
	for {
		batch, err := st.MetaUnread(after, 200)
		if err != nil || len(batch) == 0 {
			return err
		}
		for _, p := range batch {
			if ctx.Err() != nil || (!deadline.IsZero() && time.Now().After(deadline)) {
				return ctx.Err()
			}
			after = p.ID
			// the file at a relocated photo's path may be another picture
			// (its date alone, 0 until confirmed, does not keep it out: a
			// file can be dated 1970)
			if k, err := st.Lookup(p.Path); err != nil {
				return err
			} else if k != nil && k.Unconfirmed {
				b.Unconfirmed++
				if b.First == "" {
					b.First = p.Path + ": its collection was relocated, and no index has yet confirmed that the file there is this photo (the next index reads it)"
				}
				continue
			}
			m, err := ReadFileMeta(p.Path)
			if err == nil {
				// only while the file is (still, once read) the one
				// catalogued: one changed since is the index's to read again
				err = catalogued(p)
			}
			if err == nil {
				if err := st.SetFileMeta(p.ID, m); err != nil {
					return err
				}
				b.Read++
				continue
			}
			// not there, unreadable, or changed: another run
			var pe *fs.PathError
			why := err.Error()
			switch {
			case errors.Is(err, errFileChanged):
				b.Changed++
				why = "it changed since it was catalogued (the next index reads it)"
			case errors.Is(err, fs.ErrNotExist) && errors.As(err, &pe) && pe.Path == p.Path:
				b.Missing++
				why = "it is not there (a drive not mounted, or the file deleted)"
			default:
				b.Failed++
			}
			if b.First == "" {
				b.First = p.Path + ": " + why
			}
		}
	}
}

// catalogued is nil while the file at a photo's path is still the one
// catalogued: a regular file of its size and date.
func catalogued(p store.MetaToRead) error {
	fi, err := os.Stat(p.Path)
	if err != nil {
		return err
	}
	if !fi.Mode().IsRegular() || fi.Size() != p.Size || fi.ModTime().Unix() != p.MTime {
		return errFileChanged
	}
	return nil
}
