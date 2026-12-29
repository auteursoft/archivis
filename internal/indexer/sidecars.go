package indexer

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"maps"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/auteursoft/archivis/internal/imageio"
	"github.com/auteursoft/archivis/internal/store"
	"github.com/auteursoft/archivis/internal/xmp"
)

// With the sidecars setting on, the names given to faces in Archivis (by
// hand: auto-labels are guesses) are written into each photo's XMP
// sidecar, as face regions and keywords (xmp.Merge), so that other tools,
// and whoever has the photos after Archivis, see who is in them. The photos
// themselves are never written. A sidecar is written again only when the
// names in it change in Archivis.

// SidecarOptions say how WriteSidecars runs.
type SidecarOptions struct {
	DryRun   bool      // say what would be written, and write nothing
	Remove   bool      // take Archivis's names out of every sidecar it wrote
	Deadline time.Time // stop then (zero: when done)
	Logf     func(string, ...any)
}

// SidecarNote is a photo left alone, or a name not written, and why.
type SidecarNote struct{ Path, Why string }

// SidecarResult says what WriteSidecars did.
type SidecarResult struct {
	Written   []string // the sidecars written (or, dry, to be written)
	Unchanged int      // photos whose sidecar already holds their names
	// names not written because the sidecar names that face or person
	// already, otherwise: the file's name stands
	Kept    []SidecarNote
	Skipped []SidecarNote // not written now, and why (its file not there, …)
	Failed  []SidecarNote
	// names Archivis wrote before into a sidecar two photos share, left in
	// it: whose they are can't be told
	Left []SidecarNote
}

// folder lists a folder's files, once for the photos in it, which
// WriteSidecars meets one after another.
type folder struct {
	dir   string
	names []string
	read  bool
	// back: sidecars left aside that a write would put back first, each
	// with where it is now. A dry run, which puts nothing back, sees them
	// where they would be.
	back  map[string]string
	swept map[string]bool // the folders swept this run
}

func (f *folder) list(dir string) []string {
	if !f.read || f.dir != dir {
		f.dir, f.names, f.read = dir, nil, true
		if es, err := os.ReadDir(dir); err == nil {
			for _, e := range es {
				f.names = append(f.names, e.Name())
			}
		}
	}
	return f.names
}

// forget drops the listing (a file was made in it).
func (f *folder) forget() { f.read = false }

// leftoverAge is how old what Archivis left in a folder must be before it
// is removed: nothing of a run under way is that old.
const leftoverAge = 24 * time.Hour

// isSidecarName reports whether name is a sidecar's (it ends in .xmp).
func isSidecarName(name string) bool { return strings.EqualFold(filepath.Ext(name), ".xmp") }

// leftover says what the file called name, of size bytes, is, if it is
// something Archivis left beside a sidecar that nothing needs ("" if not):
// the temporary file it wrote a new sidecar to (.SIDECAR.archivis-NNN), or
// the empty placeholder of a hidden name it was about to move a file to. A
// file moved aside that holds something is never one: it is the owner's.
func leftover(name string, size int64) string {
	for _, mark := range []string{asideMark, cutMark} {
		if of := hiddenOf(name, mark); of != "" {
			if size == 0 && isSidecarName(of) {
				return "an empty file left by a write cut short"
			}
			return ""
		}
	}
	if of := hiddenOf(name, tempMark); isSidecarName(of) {
		return "a temporary file left by a write cut short"
	}
	return ""
}

// sweep removes from dir, once a run, what Archivis left there more than a
// day ago and nothing needs (leftover), and says so. A dry run says what
// would be removed.
func (f *folder) sweep(dir string, dry bool, logf func(string, ...any)) {
	if f.swept[dir] {
		return
	}
	if f.swept == nil {
		f.swept = map[string]bool{}
	}
	f.swept[dir] = true
	for _, n := range f.list(dir) {
		if !strings.HasPrefix(n, ".") || !strings.Contains(n, tempMark) {
			continue
		}
		p := filepath.Join(dir, n)
		fi, err := os.Lstat(p)
		if err != nil || !fi.Mode().IsRegular() || now().Sub(fi.ModTime()) < leftoverAge {
			continue
		}
		what := leftover(n, fi.Size())
		if what == "" {
			continue
		}
		if dry {
			logf("would remove %s: %s\n", p, what)
		} else if err := os.Remove(p); err == nil {
			f.forget()
			logf("removed %s: %s\n", p, what)
		}
	}
}

// mayShare reports whether the photo at path may have its names in NAME.xmp,
// the sidecar every photo of its name shares (as the reader reads it): only
// if no other photo's names would go there too, for one sidecar is never
// written for two photos (the second's write would take out the first's
// names). So not if NAME.xmp is another photo's own NAME.EXT.xmp (X.NEF.xmp,
// for X.NEF.jpg beside X.NEF); nor if another photo in the folder has the
// name (a.jpg and a.png): except that the one raw file among them has
// NAME.xmp, as Lightroom, Capture One and Photo Mechanic keep it, and the
// others leave it to that file.
func mayShare(path string, f *folder) bool {
	dir, base := filepath.Dir(path), filepath.Base(path)
	stem := strings.TrimSuffix(base, filepath.Ext(base))
	fold, raw := foldsCase(path), imageio.IsRawPath(path)
	for _, n := range f.list(dir) {
		if n == base || (fold && strings.EqualFold(n, base)) || !imageio.IsImagePath(n) {
			continue
		}
		if strings.EqualFold(n, stem) {
			return false // NAME.xmp is that photo's own
		}
		if strings.EqualFold(strings.TrimSuffix(n, filepath.Ext(n)), stem) && (!raw || imageio.IsRawPath(n)) {
			return false
		}
	}
	return true
}

// writes reports whether side, a sidecar beside the photo at path, is one
// Archivis writes the photo's names into: its own NAME.EXT.xmp, or NAME.xmp
// where the photo may have it (mayShare).
func writes(side, path string, f *folder) bool {
	return strings.EqualFold(filepath.Base(side), filepath.Base(path)+".xmp") || mayShare(path, f)
}

// sidecarFor is the sidecar to write a photo's names into: the one it has,
// found as the reader finds it (xmp.Sidecars: NAME.EXT.xmp, else NAME.xmp,
// as named), by the name it has on disk (macOS and Windows find a file
// under any case: writing keeps its own name); else a new NAME.xmp for a
// raw file (as Lightroom, Capture One and Photo Mechanic name them) and
// NAME.EXT.xmp for others (as digiKam and darktable do). NAME.xmp is only
// for a photo that may have it (mayShare): a JPEG beside a raw file of the
// same name leaves it to the raw file, and two other photos of one name
// each have their own NAME.EXT.xmp.
func sidecarFor(path string, f *folder) string {
	dir, base := filepath.Dir(path), filepath.Base(path)
	names := f.list(dir)
	// the sidecar called want, if the disk finds one by that name, by
	// the name it has
	fold := foldsCase(path)
	onDisk := func(want string) string {
		fi, err := os.Lstat(filepath.Join(dir, want))
		if err != nil {
			// one a write would put back first is as good as there
			for side := range f.back {
				if n := filepath.Base(side); filepath.Dir(side) == dir && (n == want || (fold && strings.EqualFold(n, want))) {
					return side
				}
			}
			return ""
		}
		for _, n := range names {
			if n == want {
				return filepath.Join(dir, n)
			}
		}
		for _, n := range names {
			if g, err := os.Lstat(filepath.Join(dir, n)); err == nil && strings.EqualFold(n, want) && os.SameFile(fi, g) {
				return filepath.Join(dir, n)
			}
		}
		return filepath.Join(dir, want)
	}
	for _, s := range []string{base + ".xmp", base + ".XMP"} {
		if own := onDisk(s); own != "" {
			return own
		}
	}
	stem := strings.TrimSuffix(base, filepath.Ext(base))
	if !mayShare(path, f) {
		return path + ".xmp"
	}
	for _, s := range []string{stem + ".xmp", stem + ".XMP"} {
		if shared := onDisk(s); shared != "" {
			return shared
		}
	}
	if imageio.IsRawPath(path) {
		return filepath.Join(dir, stem+".xmp")
	}
	return path + ".xmp"
}

// toStored turns a box on the photo as shown back onto the photo as stored,
// undoing Exif orientation o (imageio.Orient's turns).
func toStored(b xmp.Box, o int) xmp.Box {
	x1, y1, x2, y2 := b.X, b.Y, b.X+b.W, b.Y+b.H
	f := func(x, y float64) (float64, float64) {
		switch o {
		case 2:
			return 1 - x, y
		case 3:
			return 1 - x, 1 - y
		case 4:
			return x, 1 - y
		case 5:
			return y, x
		case 6:
			return y, 1 - x
		case 7:
			return 1 - y, 1 - x
		case 8:
			return 1 - y, x
		}
		return x, y
	}
	ax, ay := f(x1, y1)
	bx, by := f(x2, y2)
	return xmp.Box{X: min(ax, bx), Y: min(ay, by), W: max(ax, bx) - min(ax, bx), H: max(ay, by) - min(ay, by)}
}

// exact is v in the fewest digits that give v back.
func exact(v float64) string { return strconv.FormatFloat(v, 'g', -1, 64) }

// sidecarNames is what Archivis would write for a photo, and its digest.
func sidecarNames(c store.SidecarPhoto, o int, known bool) (xmp.Names, string) {
	n := xmp.Names{Shown: [2]int{c.Width, c.Height}, Stored: [2]int{c.Width, c.Height}}
	if !known {
		o = 1 // not known: written as shown, with the shown dimensions
	}
	if o >= 5 {
		n.Stored = [2]int{c.Height, c.Width}
	}
	h := sha256.New()
	fmt.Fprintf(h, "%d %d %d\n", o, c.Width, c.Height)
	for _, f := range c.Faces {
		shown := xmp.Box{X: f.X1, Y: f.Y1, W: f.X2 - f.X1, H: f.Y2 - f.Y1}
		n.Faces = append(n.Faces, xmp.Face{Name: f.Name, Shown: shown, Stored: toStored(shown, o)})
		// the face as it is, not rounded: rounded more coarsely than the
		// area is written, a face moved a little kept its digest, and its
		// sidecar the area before
		fmt.Fprintf(h, "%s\t%s %s %s %s\n", f.Name, exact(f.X1), exact(f.Y1), exact(f.X2), exact(f.Y2))
	}
	if len(c.Faces) == 0 {
		return n, ""
	}
	return n, hex.EncodeToString(h.Sum(nil))[:32]
}

// WriteSidecars writes the names given in Archivis into the sidecars of
// the photos whose names changed since it last wrote them.
func WriteSidecars(ctx context.Context, st *store.Store, o SidecarOptions) (SidecarResult, error) {
	var res SidecarResult
	logf := o.Logf
	if logf == nil {
		logf = func(string, ...any) {}
	}
	after := int64(0)
	var f folder
	for {
		batch, err := st.SidecarCandidates(after, 200)
		if err != nil || len(batch) == 0 {
			return res, err
		}
		for _, c := range batch {
			after = c.ID
			if err := ctx.Err(); err != nil {
				return res, err
			}
			if !o.Deadline.IsZero() && time.Now().After(o.Deadline) {
				return res, nil
			}
			if o.Remove {
				if c.Sidecar == "" {
					continue
				}
				c.Faces = nil
			}
			if err := writeSidecar(st, c, &f, o.DryRun, &res, logf); err != nil {
				return res, err
			}
		}
	}
}

// writeSidecar writes one photo's sidecar. Its error is the catalogue's;
// a photo's own trouble is noted in res.
func writeSidecar(st *store.Store, c store.SidecarPhoto, f *folder, dry bool, res *SidecarResult, logf func(string, ...any)) error {
	note := func(to *[]SidecarNote, why string, args ...any) {
		*to = append(*to, SidecarNote{c.Path, fmt.Sprintf(why, args...)})
	}
	if store.InAppLibrary(c.Path) {
		note(&res.Skipped, "it is inside a photo app's library, which only the app may change")
		return nil
	}
	// the file at a relocated photo's path may be another picture, and the
	// photo may go back to where it was, with what was written for it
	if c.Unconfirmed {
		note(&res.Skipped, "its collection was relocated, and no index has yet confirmed that the file there is this photo: left alone until one has")
		return nil
	}
	ori, known, err := imageio.ReadOrientation(c.Path)
	if err != nil {
		if errors.Is(err, fs.ErrNotExist) {
			note(&res.Skipped, "its file is not there (drive not mounted, or moved?): written when it is")
		} else {
			note(&res.Failed, "its file can't be read: %v", err)
		}
		return nil
	}
	f.sweep(filepath.Dir(c.Path), dry, logf)
	names, digest := sidecarNames(c, ori, known)
	names.Wrote = c.Names
	// up to date: the names as written, in a sidecar still there beside
	// the photo (not deleted since, nor left behind as the photo moved),
	// and as Archivis left it. One another program saved since (its size,
	// date or bytes are not those noted at the write) is looked into:
	// Archivis's names may no longer be in it
	recorded := c.Sidecar != "" && regular(c.Sidecar) && besidePhoto(c.Sidecar, c.Path) && writes(c.Sidecar, c.Path, f)
	same := digest == c.Digest && (c.Digest == "" || recorded)
	if same && (c.Digest == "" || asLeft(c)) {
		res.Unchanged++
		return nil
	}
	// a sidecar of the photo left aside by a write cut short is put back
	// first, whichever of its sidecars it was: the choice of the one to
	// write follows from what is there. A dry run changes nothing: it sees
	// it where it would be, and reads it where it is
	var cut map[string]cutShort
	var stay []string
	f.back, cut, stay = leftAside(c.Path, c.Sidecar, f)
	for _, s := range stay {
		logf("%s\n", s)
	}
	for _, side := range slices.Sorted(maps.Keys(f.back)) {
		aside := f.back[side]
		if dry {
			logf("would put %s back: a write cut short had left it as %s\n", side, filepath.Base(aside))
			continue
		}
		said := ""
		if wreck, there := cut[side]; there {
			// what the write cut short left at its name goes out of the way
			f.forget()
			kept, err := clearCutShort(side, wreck)
			if err != nil {
				note(&res.Failed, "%s, left aside as %s by a write cut short, is not put back now: what is at its name can't be moved out of its way (%v)", side, filepath.Base(aside), err)
				return nil
			}
			if said = "; the empty file left at its name is gone"; kept != "" {
				said = fmt.Sprintf("; what was left at its name, which can't be read as XMP, is kept as %s", filepath.Base(kept))
			}
		}
		if putAside(aside, side) {
			f.forget()
			logf("put %s back: a write cut short had left it as %s%s\n", side, filepath.Base(aside), said)
		}
	}
	if !dry {
		f.back = nil
	}
	// the one written before, if it is there (or would be put back), and
	// still this photo's to write. One it shares with another photo now
	// (NAME.xmp, written while it was the only photo of its name) is not:
	// its names are taken out of it, and go into a sidecar of its own
	side := c.Sidecar
	if side != "" && besidePhoto(side, c.Path) && regular(side) && !writes(side, c.Path, f) {
		if ok, err := takeOutOfShared(st, c, side, f, dry, res, logf); err != nil || !ok {
			return err
		}
		side = ""
	}
	if side == "" || !besidePhoto(side, c.Path) || !(regular(side) || f.back[side] != "") || !writes(side, c.Path, f) {
		side = sidecarFor(c.Path, f)
	}
	var before []byte
	var was os.FileInfo
	from := side // where it is read
	if aside := f.back[side]; aside != "" {
		from = aside
	}
	if fi, err := os.Lstat(from); err == nil {
		if !fi.Mode().IsRegular() {
			note(&res.Failed, "%s is not a regular file (a link?): left alone", side)
			return nil
		}
		if fi.Size() > xmp.MaxSidecar {
			note(&res.Failed, "%s is over 16 MB: left alone", side)
			return nil
		}
		if before, err = readSidecarFile(from); errors.Is(err, errSidecarTooLarge) {
			note(&res.Failed, "%s is over 16 MB: left alone", side)
			return nil
		} else if err != nil {
			note(&res.Failed, "its sidecar %s can't be read: %v", side, err)
			return nil
		}
		// an empty one is not none: another program may have just made
		// it, and be about to write it
		if len(bytes.TrimSpace(before)) == 0 {
			note(&res.Skipped, "its sidecar %s is empty (another program may be writing it just now): left alone, and written once it holds something", side)
			return nil
		}
		was = fi
	} else if len(names.Faces) == 0 {
		// nothing to take out of a sidecar that has gone
		if dry {
			return nil
		}
		return st.RecordSidecar(c.ID, "", "", nil)
	}
	after, w, err := xmp.Merge(before, names)
	if err != nil {
		note(&res.Failed, "its sidecar %s can't be read as XMP (%v): left alone", side, err)
		return nil
	}
	for _, k := range w.Kept {
		note(&res.Kept, "%q is not written: %s names that face, or that person, already", k, filepath.Base(side))
	}
	gone := len(names.Faces) == 0 && xmp.Bare(after) // one Archivis made, emptied
	changed := string(after) != string(before)
	if same && changed {
		// the names are as written, and another program saved the sidecar
		// since: if what Archivis wrote is in it still (laid out that
		// program's way), it is left as that program saved it
		if faces, keywords, err := xmp.Ours(before); err == nil && sameNames(faces, w.Faces) && sameNames(keywords, w.Keywords) {
			changed, after = false, before
		}
	}
	if changed || gone {
		// whoever made a sidecar read-only wants it as it is
		if was != nil && readOnly(was) {
			note(&res.Skipped, "its sidecar %s is read-only: left as it is", side)
			return nil
		}
		if dry {
			res.Written = append(res.Written, side)
			if len(w.Faces) == 0 {
				logf("would take Archivis's names out of %s\n", side)
			} else {
				logf("would write %s: %s\n", side, strings.Join(w.Faces, ", "))
			}
			return nil
		}
		f.forget() // whatever comes of it, the folder may not be as listed
		if gone {
			if err := removeAsRead(side, was, before); err != nil {
				note(&res.Failed, "%s, which Archivis made and now holds nothing, can't be removed: %v", side, err)
				return nil
			}
			logf("removed %s: Archivis made it, and it holds nothing now\n", side)
		} else if err := writeOver(side, after, was, before, photoMode(c.Path)); err != nil {
			note(&res.Failed, "%s can't be written: %v", side, err)
			return nil
		} else if len(w.Faces) == 0 {
			logf("took Archivis's names out of %s\n", side)
		} else {
			logf("wrote %s: %s\n", side, strings.Join(w.Faces, ", "))
		}
		res.Written = append(res.Written, side)
	} else {
		if same {
			res.Unchanged++
		}
		if dry {
			return nil
		}
	}
	if len(names.Faces) == 0 {
		side = ""
	}
	// recorded, with when: unless nothing was written and what is in the
	// sidecar is what is recorded (the record stands, with its date)
	if changed || gone || !same || !slices.Equal(w.Faces, c.Names) {
		if err := st.RecordSidecar(c.ID, side, digest, w.Faces); err != nil {
			return err
		}
	}
	// its size, date and content as it is left, if it is still the file
	// left (no other program has saved it in this moment): while they are
	// its, the photo is up to date
	if fi, err := os.Lstat(side); side != "" && err == nil && asRead(side, fi, after) == nil {
		if err := st.SidecarLeftAs(c.ID, fi.Size(), fi.ModTime().UnixNano(), sidecarSum(after)); err != nil {
			return err
		}
	}
	// what the file says is unchanged (Archivis's names are not read as
	// the file's), but its sidecar's size and date are: noted, so the next
	// index reads it once more at most (a sidecar this new has no date to
	// trust yet: ReadFileMeta) and not on every run
	if m, err := ReadFileMeta(c.Path); err == nil {
		return st.SetFileMeta(c.ID, m)
	}
	return nil
}

// takeOutOfShared takes a photo's names out of shared, the NAME.xmp Archivis
// wrote them into while the photo was the only one of its name, and which
// another photo shares now: those that can be told to be this photo's (they
// are recorded as written for it, and for no other photo). A name another
// photo is recorded as having written there too is left in it, and noted;
// what another photo wrote stays, mark and all. It reports whether the
// photo's names can go into its own sidecar now (if not, why is noted, and
// it is tried again next time).
func takeOutOfShared(st *store.Store, c store.SidecarPhoto, shared string, f *folder, dry bool, res *SidecarResult, logf func(string, ...any)) (bool, error) {
	note := func(to *[]SidecarNote, why string, args ...any) {
		*to = append(*to, SidecarNote{c.Path, fmt.Sprintf(why, args...)})
	}
	others, err := st.SidecarSharers(shared, c.ID)
	if err != nil {
		return false, err
	}
	fi, err := os.Lstat(shared)
	if err != nil || !fi.Mode().IsRegular() {
		return true, nil // gone meanwhile
	}
	if fi.Size() > xmp.MaxSidecar {
		note(&res.Failed, "%s, which another photo shares now, is over 16 MB: left alone", shared)
		return false, nil
	}
	before, err := readSidecarFile(shared)
	if errors.Is(err, errSidecarTooLarge) {
		note(&res.Failed, "%s, which another photo shares now, is over 16 MB: left alone", shared)
		return false, nil
	}
	if err != nil {
		note(&res.Failed, "%s, which another photo shares now, can't be read: %v", shared, err)
		return false, nil
	}
	if len(bytes.TrimSpace(before)) == 0 {
		return true, nil // nothing in it
	}
	in, _, err := xmp.Ours(before)
	if err != nil {
		note(&res.Failed, "%s, which another photo shares now, can't be read as XMP (%v): left alone", shared, err)
		return false, nil
	}
	var take, took, left []string
	for _, n := range c.Names {
		switch {
		case !slices.Contains(others, n):
			if take = append(take, n); slices.Contains(in, n) {
				took = append(took, n)
			}
		case slices.Contains(in, n):
			left = append(left, n)
		}
	}
	what := strings.Join(took, ", ")
	if what == "" {
		what = "this photo's keywords"
	}
	if len(left) > 0 {
		note(&res.Left, "%s, written into %s before, is left in it: another photo shares that sidecar now and is recorded as having written the name too, so whose it is can't be told", strings.Join(left, ", "), filepath.Base(shared))
	}
	after, _, err := xmp.Merge(before, xmp.Names{Wrote: take, Shared: true})
	if err != nil {
		note(&res.Failed, "%s, which another photo shares now, can't be read as XMP (%v): left alone", shared, err)
		return false, nil
	}
	if string(after) == string(before) {
		return true, nil // nothing of this photo's in it
	}
	if readOnly(fi) {
		note(&res.Left, "%s, written into %s before, is left in it: another photo shares that sidecar now, and it is read-only", what, filepath.Base(shared))
		return true, nil
	}
	if dry {
		logf("would take %s out of %s: another photo shares it now, and each one's names go into its own sidecar\n", what, shared)
		return true, nil
	}
	f.forget()
	if xmp.Bare(after) { // one Archivis made, emptied
		err = removeAsRead(shared, fi, before)
	} else {
		err = writeOver(shared, after, fi, before, 0)
	}
	if err != nil {
		note(&res.Failed, "%s, which another photo shares now, can't be written: %v", shared, err)
		return false, nil
	}
	logf("took %s out of %s: another photo shares it now, and each one's names go into its own sidecar\n", what, shared)
	return true, nil
}

// asLeft reports whether the photo's recorded sidecar is as Archivis left
// it: no other program has saved it since. Its size and date as noted then
// are not enough: a program can put other bytes there and keep both (one
// that restores a file's date, or saves in the same moment on a disk that
// keeps dates to the second), and Archivis's names would be gone with
// nothing to show it. So the file, a few kilobytes, is read and its hash
// compared, as the photo beside it is opened for its orientation on every
// run. One whose hash was not noted is not known to be as left.
func asLeft(c store.SidecarPhoto) bool {
	fi, err := os.Lstat(c.Sidecar)
	if err != nil || c.Size <= 0 || fi.Size() != c.Size || fi.ModTime().UnixNano() != c.MTime || c.Content == "" {
		return false
	}
	b, err := readSidecarFile(c.Sidecar)
	return err == nil && sidecarSum(b) == c.Content
}

// errSidecarTooLarge: a sidecar larger than Archivis reads.
var errSidecarTooLarge = errors.New("it is over 16 MB")

// sidecarSized, if set, is called once a sidecar's size has been looked at
// and before it is read (tests grow the file just then).
var sidecarSized func(path string)

// readSidecarFile reads a sidecar whole, but never more of it than
// Archivis reads of one: a file that grew since its size was looked at is
// refused (errSidecarTooLarge), not loaded.
func readSidecarFile(path string) ([]byte, error) {
	if sidecarSized != nil {
		sidecarSized(path)
	}
	f, err := os.Open(path)
	if err != nil {
		return nil, err
	}
	defer f.Close()
	b, err := io.ReadAll(io.LimitReader(f, xmp.MaxSidecar+1))
	if err != nil {
		return nil, err
	}
	if len(b) > xmp.MaxSidecar {
		return nil, errSidecarTooLarge
	}
	return b, nil
}

// sidecarSum is the hash of a sidecar's bytes noted with its size and date.
func sidecarSum(b []byte) string {
	sum := sha256.Sum256(b)
	return hex.EncodeToString(sum[:])
}

// sameNames reports whether a and b are the same names, in any order.
func sameNames(a, b []string) bool {
	a, b = slices.Sorted(slices.Values(a)), slices.Sorted(slices.Values(b))
	return slices.Equal(a, b)
}

// errChangedMeanwhile: a sidecar changed between being read and written.
var errChangedMeanwhile = errors.New("it changed meanwhile: written next time")

// asRead checks that path is still the file read (was, read): the same
// size, date and bytes (an editor or a sync can keep the first two).
func asRead(path string, was os.FileInfo, read []byte) error {
	now, err := os.Lstat(path)
	if err != nil || !now.Mode().IsRegular() || now.Size() != was.Size() || !now.ModTime().Equal(was.ModTime()) {
		return errChangedMeanwhile
	}
	if b, err := readSidecarFile(path); err != nil || !bytes.Equal(b, read) {
		return errChangedMeanwhile
	}
	return nil
}

// sidecarReplacing, if set, is called just before a sidecar is replaced,
// written or removed (tests use it to save another program's edit then).
var sidecarReplacing func(path string)

func replacing(path string) {
	if sidecarReplacing != nil {
		sidecarReplacing(path)
	}
}

// removeAsRead removes path if it is still the file read (was, read). It is
// moved aside first and checked there, so another program's save at the
// same moment is put back, never removed.
func removeAsRead(path string, was os.FileInfo, read []byte) error {
	if err := asRead(path, was, read); err != nil {
		return err
	}
	replacing(path)
	aside, err := moveAside(path)
	if err != nil {
		return errChangedMeanwhile
	}
	if err := asRead(aside, was, read); err != nil {
		return keepAside(aside, path)
	}
	return os.Remove(aside)
}

// errAppeared: a sidecar was made where Archivis was writing a new one.
var errAppeared = errors.New("a sidecar appeared there meanwhile: written next time")

// writeOver writes b as path, never over another program's file. A new one
// (was nil: none was there) is put in place only where nothing is (a hard
// link to a file written beside it; on a disk without hard links that file
// renamed, by a rename that never replaces; or, where there is no such
// rename, made there anew: publish), with mode. One that is there is moved
// aside first, and checked there to be the file read (was, read); the new
// one is then put in its place as a new one is, and the old one goes. If the one moved aside
// changed since it was read, it is put back (or, if its place has been
// taken meanwhile, kept beside it), and nothing is written.
//
// What can't be avoided: for a moment between the two, the sidecar is not
// there (a program reading it just then finds none); and a write cut short
// just then (power lost) leaves it aside, under a hidden name, which the
// next write puts back first (leftAside).
func writeOver(path string, b []byte, was os.FileInfo, read []byte, mode fs.FileMode) error {
	if was != nil {
		mode = was.Mode().Perm()
	}
	tmp, err := os.CreateTemp(filepath.Dir(path), "."+filepath.Base(path)+tempMark+"*")
	if err != nil {
		return err
	}
	name := tmp.Name()
	defer os.Remove(name) // its link at path, if made, stays
	if _, err := tmp.Write(b); err != nil {
		tmp.Close()
		return err
	}
	if err := tmp.Sync(); err != nil {
		tmp.Close()
		return err
	}
	if err := tmp.Close(); err != nil {
		return err
	}
	if err := os.Chmod(name, mode); err != nil {
		return err
	}
	if was == nil {
		replacing(path)
		return publish(name, path, b, mode)
	}
	if err := asRead(path, was, read); err != nil {
		return err
	}
	replacing(path)
	aside, err := moveAside(path)
	if err != nil {
		return errChangedMeanwhile
	}
	if err := asRead(aside, was, read); err != nil {
		return keepAside(aside, path)
	}
	if err := publish(name, path, b, mode); err != nil {
		return fmt.Errorf("%w (the one there before is kept as %s)", err, aside)
	}
	return os.Remove(aside)
}

// renameExcl renames a file only if nothing has its new name, and
// writeInPlace makes a file holding b only where nothing is (variables so
// tests can make the first fail as a disk without it does, and see when the
// second is used).
var (
	renameExcl   = renameNoReplace
	writeInPlace = createExcl
)

// publish puts the file written at tmp (holding b) in place at path, only
// if nothing is there: as a hard link (made at once, never over a file);
// or, on a disk without hard links, by a rename that never replaces a file
// (the file itself, whole, so power lost then leaves no half of it at the
// sidecar's name); or, where there is no such rename either, as a file made
// there anew.
func publish(tmp, path string, b []byte, mode fs.FileMode) error {
	err := linkFile(tmp, path)
	if err != nil && !os.IsExist(err) {
		// no hard links there
		if err = renameExcl(tmp, path); errors.Is(err, errNoRenameExcl) {
			err = writeInPlace(path, b, mode)
		}
	}
	if os.IsExist(err) {
		return errAppeared
	}
	return err
}

// createExcl makes path holding b, only if nothing is there; one left half
// written is removed (if it is still the one made here).
func createExcl(path string, b []byte, mode fs.FileMode) error {
	f, err := os.OpenFile(path, os.O_WRONLY|os.O_CREATE|os.O_EXCL, mode)
	if err != nil {
		return err
	}
	mine, serr := f.Stat()
	_, err = f.Write(b)
	if err == nil {
		err = f.Sync()
	}
	if cerr := f.Close(); err == nil {
		err = cerr
	}
	if err != nil {
		if now, lerr := os.Lstat(path); lerr == nil && serr == nil && os.SameFile(now, mine) {
			os.Remove(path)
		}
	}
	return err
}

// moveAside moves path to a hidden name beside it, and returns that name.
func moveAside(path string) (string, error) { return moveAsideAs(path, asideMark) }

// moveAsideAs moves path to a hidden name beside it with mark in it.
func moveAsideAs(path, mark string) (string, error) {
	f, err := os.CreateTemp(filepath.Dir(path), "."+filepath.Base(path)+mark+"*")
	if err != nil {
		return "", err
	}
	aside := f.Name()
	f.Close()
	if err := renameFile(path, aside); err != nil {
		os.Remove(aside)
		return "", err
	}
	return aside, nil
}

// asideMark is in the name a sidecar is moved aside to while it is
// replaced or removed.
const asideMark = ".archivis-old-"

// cutMark is in the name given to what a write cut short left at a
// sidecar's name (half a file), when the sidecar is put back there.
const cutMark = ".archivis-cut-short-"

// keepAside puts a file moved aside back at path, as it was, only if
// nothing has been put there since; otherwise it stays aside, and the error
// says where.
func keepAside(aside, path string) error {
	replacing(path)
	if putAside(aside, path) {
		return errChangedMeanwhile
	}
	return fmt.Errorf("%w; it is kept as %s", errChangedMeanwhile, aside)
}

// putAside puts aside back at path (never over a file), and reports whether
// it did.
func putAside(aside, path string) bool {
	err := linkFile(aside, path)
	if err == nil {
		os.Remove(aside)
		return true
	}
	if os.IsExist(err) {
		return false
	}
	// no hard links: renamed back, by a rename that never replaces a file
	if err = renameExcl(aside, path); err == nil {
		return true
	} else if !errors.Is(err, errNoRenameExcl) {
		return false
	}
	// nor such a rename: a copy made anew, with the date it had
	fi, ferr := os.Stat(aside)
	b, rerr := readSidecarFile(aside)
	if ferr != nil || rerr != nil || writeInPlace(path, b, fi.Mode().Perm()) != nil {
		return false
	}
	os.Chtimes(path, fi.ModTime(), fi.ModTime())
	os.Remove(aside)
	return true
}

// tempMark is in the name of the file a new sidecar is written to, before
// it is put in place.
const tempMark = ".archivis-"

// hiddenOf is the name of the file that the hidden file called name was
// made for, with mark in its name ("" if name is not such a file's:
// .NAME, mark, digits).
func hiddenOf(name, mark string) string {
	i := strings.LastIndex(name, mark)
	if i < 2 || name[0] != '.' {
		return ""
	}
	digits := name[i+len(mark):]
	if digits == "" || strings.Trim(digits, "0123456789") != "" {
		return ""
	}
	return name[1:i]
}

// asideOf is the name of the sidecar that the file called name was moved
// aside from ("" if name is not such a file's: .SIDECAR.archivis-old-NNN).
func asideOf(name string) string { return hiddenOf(name, asideMark) }

// cutOf is the name of the sidecar at whose name the file called name was
// left by a write cut short ("" if name is not such a file's).
func cutOf(name string) string { return hiddenOf(name, cutMark) }

// cutShort is what a write cut short left at a sidecar's name, as read.
type cutShort struct {
	was  os.FileInfo
	read []byte
}

// leftAside finds the sidecars of the photo at path that a write cut short
// (power lost between moving a sidecar aside and putting the new one in
// place) left aside: each with where it is now. They are looked for in the
// folder's listing, by name (a pattern would be broken by brackets in the
// folder's or the photo's name), under every name a sidecar of the photo
// has (xmp.Sidecars, and the one recorded as written), not only the one a
// new sidecar would get. One is left out if there is more than one such
// file, so that it can't be told which it was; if it is no sidecar itself
// (it can't be read as XMP; an empty one, the placeholder of a name, is not
// counted at all); or if there is something at its name: unless that is
// what the write cut short left there, on a disk where the new sidecar is
// written at its name (cut), an empty file or one that can't be read as
// XMP. Those left out stay where they are, and kept says so.
func leftAside(path, recorded string, f *folder) (back map[string]string, cut map[string]cutShort, kept []string) {
	dir := filepath.Dir(path)
	fold := foldsCase(path)
	wanted := xmp.Sidecars(path)
	if recorded != "" && besidePhoto(recorded, path) {
		wanted = append(wanted, recorded)
	}
	found := map[string][]string{}
	for _, n := range f.list(dir) {
		of := asideOf(n)
		if of == "" || !slices.ContainsFunc(wanted, func(w string) bool {
			wn := filepath.Base(w)
			return of == wn || (fold && strings.EqualFold(of, wn))
		}) {
			continue
		}
		// an empty one is the placeholder of a name, not a sidecar
		if fi, err := os.Lstat(filepath.Join(dir, n)); err == nil && fi.Mode().IsRegular() && fi.Size() > 0 {
			found[of] = append(found[of], n)
		}
	}
	back, cut = map[string]string{}, map[string]cutShort{}
	for _, of := range slices.Sorted(maps.Keys(found)) {
		asides := found[of]
		side, aside := filepath.Join(dir, of), filepath.Join(dir, asides[0])
		stays := func(why string) {
			kept = append(kept, fmt.Sprintf("%s is kept beside %s, and not put back: %s", strings.Join(asides, ", "), side, why))
		}
		if len(asides) != 1 {
			stays("which of them was the sidecar can't be told")
			continue
		}
		fi, err := os.Lstat(side)
		there := !os.IsNotExist(err)
		var b []byte
		if there {
			if err != nil || !fi.Mode().IsRegular() || fi.Size() > xmp.MaxSidecar {
				stays("what is at its name is no file Archivis can read")
				continue
			}
			if b, err = readSidecarFile(side); err != nil || xmp.Check(b) == nil {
				stays("a sidecar is at its name, and this is one from before")
				continue
			}
		}
		// only a sidecar is put back as the sidecar
		if afi, err := os.Lstat(aside); err != nil || afi.Size() > xmp.MaxSidecar {
			stays("it can't be read")
			continue
		}
		if a, err := readSidecarFile(aside); err != nil || xmp.Check(a) != nil {
			stays("it can't be read as XMP")
			continue
		}
		if back[side] = aside; there {
			cut[side] = cutShort{fi, b}
		}
	}
	return back, cut, kept
}

// clearCutShort moves what a write cut short left at a sidecar's name
// (c, as read) out of the way of the sidecar to put back: to another hidden
// name, which it returns, or, empty, away (""). If it is not the file read
// (another program saved a sidecar there just then), it is put back.
func clearCutShort(side string, c cutShort) (string, error) {
	if err := asRead(side, c.was, c.read); err != nil {
		return "", err
	}
	replacing(side)
	moved, err := moveAsideAs(side, cutMark)
	if err != nil {
		return "", errChangedMeanwhile
	}
	if err := asRead(moved, c.was, c.read); err != nil {
		return "", keepAside(moved, side)
	}
	if len(c.read) == 0 {
		return "", os.Remove(moved)
	}
	return moved, nil
}

// foldsCase reports whether the disk finds the file at path under its name
// in another case too, as macOS and Windows do.
func foldsCase(path string) bool {
	dir, base := filepath.Dir(path), filepath.Base(path)
	other := strings.ToUpper(base)
	if other == base {
		other = strings.ToLower(base)
	}
	if other == base {
		return false
	}
	a, err := os.Lstat(path)
	if err != nil {
		return false
	}
	b, err := os.Lstat(filepath.Join(dir, other))
	return err == nil && os.SameFile(a, b)
}

// photoMode is the mode a new sidecar of the photo at path gets: its own
// read and write bits, so the names beside a photo are no more open than
// the photo (0600 if it can't be told), and always its owner's to write: a
// read-only photo's sidecar must not be one Archivis can't change again.
func photoMode(path string) fs.FileMode {
	if fi, err := os.Stat(path); err == nil {
		return fi.Mode().Perm()&0o666 | 0o200
	}
	return 0o600
}

// readOnly reports whether a file is one its owner may not write.
func readOnly(fi os.FileInfo) bool { return fi.Mode().Perm()&0o200 == 0 }

// besidePhoto reports whether side is in the photo's folder under one of
// the names a sidecar of it has (NAME.EXT.xmp, NAME.xmp, in either case).
func besidePhoto(side, path string) bool {
	if filepath.Dir(side) != filepath.Dir(path) {
		return false
	}
	base, n := filepath.Base(path), filepath.Base(side)
	stem := strings.TrimSuffix(base, filepath.Ext(base))
	return strings.EqualFold(n, base+".xmp") || strings.EqualFold(n, stem+".xmp")
}

func regular(p string) bool {
	fi, err := os.Lstat(p)
	return err == nil && fi.Mode().IsRegular()
}
