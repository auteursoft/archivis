package indexer

import (
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strings"

	"github.com/auteursoft/archivis/internal/store"
	"golang.org/x/text/unicode/norm"
)

// Collections are the folders indexed (the catalogue's roots): an index
// run without folders indexes them all, and Albums starts from them.

// FolderProblem says why a folder to index can't be trusted to show which
// of its files were deleted, or "" if it can. A drive that isn't mounted
// leaves its folder gone, or an empty mount point; one the service may not
// read (no Full Disk Access) can't be listed. A folder that is a link is
// judged by the folder it points to, which the indexer walks.
func FolderProblem(dir string) string {
	st, err := os.Stat(dir)
	switch {
	case err != nil && os.IsNotExist(err):
		return "is not there (drive not mounted?)"
	case err != nil:
		return fmt.Sprintf("can't be read: %v", err)
	case !st.IsDir():
		return "is not a folder"
	}
	f, err := os.Open(dir)
	if err != nil {
		return fmt.Sprintf("can't be read: %v (Full Disk Access?)", err)
	}
	defer f.Close()
	names, err := f.Readdirnames(1)
	if len(names) == 0 {
		if err != nil && err != io.EOF {
			return fmt.Sprintf("can't be read: %v (Full Disk Access?)", err)
		}
		return "is empty (drive not mounted?)"
	}
	return ""
}

// collectionPath is dir as a collection is recorded: absolute, without a
// trailing separator.
func collectionPath(dir string) (string, error) {
	if strings.TrimSpace(dir) == "" {
		return "", errors.New("no folder given")
	}
	abs, err := filepath.Abs(dir)
	if err != nil {
		return "", err
	}
	// before trimming: on Windows, D:\ trimmed is D:, which means the
	// current folder on that drive
	if filepath.Dir(abs) == abs {
		return "", fmt.Errorf("%s is the top of a disk: choose the folder your photos are in", abs)
	}
	return store.TrimDir(abs), nil
}

// apartFromCollection checks that dir may be a collection: a folder (that
// exists now, with mustExist) that is not the top of a disk, as named or
// with links followed, that neither holds nor is inside another collection
// (but except) or a storage location, current or past, and is apart from
// the catalogue's data folder.
func apartFromCollection(st *store.Store, dir, dataDir, except string, mustExist bool) error {
	fi, err := os.Stat(dir)
	switch {
	case err != nil && (mustExist || !os.IsNotExist(err)):
		return fmt.Errorf("%s: %w (is the drive mounted?)", dir, err)
	case err == nil && !fi.IsDir():
		return fmt.Errorf("%s is not a folder", dir)
	}
	if dir == string(filepath.Separator) || filepath.Dir(dir) == dir {
		return fmt.Errorf("%s is the top of a disk: choose the folder your photos are in", dir)
	}
	// nor a link to one: the indexer walks the folder it leads to (not
	// trimmed, as in collectionPath)
	if to, err := filepath.EvalSymlinks(dir); err == nil && filepath.Dir(to) == to {
		return fmt.Errorf("%s leads to %s, the top of a disk: choose the folder your photos are in", dir, to)
	}
	roots, err := st.Roots()
	if err != nil {
		return err
	}
	for _, r := range roots {
		if r == except {
			continue
		}
		if r == dir {
			return fmt.Errorf("%s is already a collection", dir)
		}
		if overlap(dir, r) {
			return fmt.Errorf("%s and the collection %s are one inside the other: index one of them", dir, r)
		}
	}
	locs, err := st.StorageDirs()
	if err != nil {
		return err
	}
	for _, l := range locs {
		if overlap(dir, l) {
			return fmt.Errorf("%s and the storage location %s are one inside the other: indexing would catalogue moved files again", dir, l)
		}
	}
	if dataDir != "" {
		// as given to --data, which may be relative to where the command
		// runs (./catalogue): dir is absolute, and is compared with where
		// that is
		if abs, err := filepath.Abs(dataDir); err == nil {
			dataDir = abs
		}
		if overlap(dir, dataDir) {
			return fmt.Errorf("%s and Archivis's data folder %s are one inside the other", dir, dataDir)
		}
	}
	return nil
}

// AddCollection records dir as a collection, to be indexed by the next
// run that indexes them all (see apartFromCollection for what is refused;
// with mustExist, a folder that is not there now is too), and returns it
// as recorded.
func AddCollection(st *store.Store, dir, dataDir string, mustExist bool) (string, error) {
	p, err := collectionPath(dir)
	if err != nil {
		return "", err
	}
	if err := apartFromCollection(st, p, dataDir, "", mustExist); err != nil {
		return "", err
	}
	return p, st.RecordRoots([]string{p})
}

// RelocatePlan is what relocating a collection would do, checked against
// the disk.
type RelocatePlan struct {
	Old, New string
	Photos   int // catalogued below Old
	Taken    int // catalogued below New already
	// a sample of Old's photos looked for below New (same size)
	Sampled, Found int
	Missing        []string // some of those not found there, as they would be
	// some of those found, checked by content: the same file, or another
	// one of its size
	ContentChecked, ContentSame int
}

// MinFound is the share of sampled photos that must be found below the new
// folder for a relocation to go ahead without being forced.
const MinFound = 0.8

// PlanRelocation checks moving the collection old to new: old must be a
// collection, new an existing folder apart from the other collections, the
// storage locations and the data folder; and a sample of old's photos is
// looked for below new.
func PlanRelocation(st *store.Store, old, new, dataDir string) (RelocatePlan, error) {
	var p RelocatePlan
	o, err := collectionPath(old)
	if err != nil {
		return p, err
	}
	n, err := collectionPath(new)
	if err != nil {
		return p, err
	}
	p.Old, p.New = o, n
	roots, err := st.Roots()
	if err != nil {
		return p, err
	}
	known := false
	for _, r := range roots {
		known = known || r == o
	}
	if !known {
		return p, fmt.Errorf("%s is not a collection (see archivis roots list)", o)
	}
	if o == n {
		return p, fmt.Errorf("%s is where the collection is already", o)
	}
	// one inside the other, as named or as the folders are on disk (a link
	// may name either): its photos would be catalogued over files of its
	// own. The same folder by another name is not refused.
	ro, rn := resolved(o), resolved(n)
	if nested(o, n) || (ro != rn && nested(ro, rn)) {
		return p, fmt.Errorf("%s and %s are one inside the other: a collection can't be moved into itself", o, n)
	}
	if err := apartFromCollection(st, n, dataDir, o, true); err != nil {
		return p, err
	}
	if p.Photos, err = st.CountUnder(o); err != nil {
		return p, err
	}
	if p.Taken, err = st.CountUnder(n); err != nil {
		return p, err
	}
	sample, err := st.SampleUnder(o, 200)
	if err != nil {
		return p, err
	}
	for _, s := range sample {
		p.Sampled++
		there := n + below(s.Path, o)
		if fi, err := os.Stat(there); err == nil && fi.Mode().IsRegular() && fi.Size() == s.Size {
			p.Found++
			// a few by content too: a folder of other files of the same
			// sizes (a copy that went its own way) is not the collection
			if p.ContentChecked < ContentSample {
				p.ContentChecked++
				if fp, err := fingerprintAs(there, s.Size, s.Fingerprint); err == nil && fp == s.Fingerprint {
					p.ContentSame++
				}
			}
		} else if len(p.Missing) < 5 {
			p.Missing = append(p.Missing, there)
		}
	}
	return p, nil
}

// fingerprintAs is the file's fingerprint of the kind as is (whole content,
// or the earlier size-and-edges kind).
func fingerprintAs(path string, size int64, as string) (string, error) {
	if len(as) == 24 {
		return LegacyFingerprint(path, size)
	}
	return Fingerprint(path, size)
}

// ContentSample is how many of the sampled photos found below the new
// folder are also read, to check their content.
const ContentSample = 20

// nested reports whether one folder is inside the other (not the same).
func nested(a, b string) bool {
	return a != b && (store.InDir(a, b) || store.InDir(b, a))
}

// below is the part of path below dir, whichever spelling of dir's
// accented letters path has (macOS may store names decomposed).
func below(path, dir string) string {
	for _, d := range []string{dir, norm.NFC.String(dir), norm.NFD.String(dir)} {
		if strings.HasPrefix(path, d) {
			return path[len(d):]
		}
	}
	return path[min(len(dir), len(path)):]
}

// Problem says why the relocation can't go ahead (nil if it can): photos
// are already catalogued below the new folder, or (unless force) too few
// of the sampled photos are there.
func (p RelocatePlan) Problem(force bool) error {
	if p.Taken > 0 {
		return fmt.Errorf("%d photos are already catalogued below %s (indexed there already?): the collection can't be moved onto them", p.Taken, p.New)
	}
	if !force && p.Sampled > 0 && float64(p.Found) < MinFound*float64(p.Sampled) {
		return fmt.Errorf("only %d of %d photos checked are below %s with the same size (is it the right folder, and are the files copied?)", p.Found, p.Sampled, p.New)
	}
	if !force && p.ContentSame < p.ContentChecked {
		return fmt.Errorf("%d of %d photos read below %s have the same size but other content: those are other files, not this collection's (a copy that has changed since?)", p.ContentChecked-p.ContentSame, p.ContentChecked, p.New)
	}
	return nil
}

// RelocateCollection re-points the collection old, and its photos, to new
// (see PlanRelocation and Problem), and returns how many photos it
// re-pointed. Callers hold the index lock.
func RelocateCollection(st *store.Store, old, new, dataDir string, force bool) (int64, error) {
	p, err := PlanRelocation(st, old, new, dataDir)
	if err != nil {
		return 0, err
	}
	if err := p.Problem(force); err != nil {
		return 0, err
	}
	// each photo is confirmed by its content at the next index (a sample
	// can't tell for every file); one that is not the file there goes back
	return st.RelocatePrefix(p.Old, p.New)
}
