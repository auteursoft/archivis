package indexer

import (
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"syscall"
	"time"

	"github.com/auteursoft/archivis/internal/store"
)

// Moving flagged files: the photos the deciders flagged for slow storage or
// for deletion (store.Decided) are moved to the location the operator set
// for each (archivis flags set-cold / set-delete). "Delete" erases nothing:
// the file goes to the delete location, which the operator empties.

// StorageMarker is the file a location holds once the operator has set it.
// Nothing is moved to a location without it: a drive that is not mounted
// leaves its mount point an empty folder on the system disk, which files
// must not be moved into.
const StorageMarker = ".archivis-storage"

// CheckFlagDir reports why nothing can be moved to dir, or nil.
func CheckFlagDir(dir string) error {
	if dir == "" {
		return errors.New("no location is set")
	}
	st, err := os.Stat(dir)
	switch {
	case err != nil && os.IsNotExist(err):
		return fmt.Errorf("%s is not there (drive not mounted?)", dir)
	case err != nil:
		return fmt.Errorf("%s can't be read: %v", dir, err)
	case !st.IsDir():
		return fmt.Errorf("%s is not a folder", dir)
	}
	if _, err := os.Lstat(filepath.Join(dir, StorageMarker)); err != nil {
		return fmt.Errorf("%s has no %s file (drive not mounted? else set the location again)", dir, StorageMarker)
	}
	return nil
}

// SetFlagDir makes dir the location for flag (store.FlagSlow or
// store.FlagDelete): an existing, writable folder that is not inside an
// indexed folder, does not hold one, and is apart from the other location
// (an index run would catalogue the moved files again, or one location's
// files would land in the other). It leaves the marker file there.
func SetFlagDir(st *store.Store, flag int, dir string) (string, error) {
	abs, err := filepath.Abs(dir)
	if err != nil {
		return "", err
	}
	abs = store.TrimDir(abs)
	fi, err := os.Stat(abs)
	switch {
	case err != nil:
		return "", fmt.Errorf("%s: %w (create the folder first; is the drive mounted?)", abs, err)
	case !fi.IsDir():
		return "", fmt.Errorf("%s is not a folder", abs)
	}
	roots, err := st.Roots()
	if err != nil {
		return "", err
	}
	for _, r := range roots {
		if store.InDir(abs, r) {
			return "", fmt.Errorf("%s is inside the indexed folder %s: indexing would catalogue the moved files again; choose a folder outside it", abs, r)
		}
		if store.InDir(r, abs) {
			return "", fmt.Errorf("%s holds the indexed folder %s; choose a folder apart from it", abs, r)
		}
	}
	other := store.FlagSlow
	if flag == store.FlagSlow {
		other = store.FlagDelete
	}
	if o := st.FlagDir(other); o != "" && (store.InDir(abs, o) || store.InDir(o, abs)) {
		return "", fmt.Errorf("%s and the other location, %s, must be apart", abs, o)
	}
	marker := filepath.Join(abs, StorageMarker)
	if err := os.WriteFile(marker, []byte("Archivis moves flagged photos here. Without this file it moves nothing (the drive may not be mounted).\n"), 0o644); err != nil {
		return "", fmt.Errorf("%s is not writable: %w", abs, err)
	}
	return abs, st.SetFlagDir(flag, abs)
}

// FlagDest is where a photo at path goes under location loc: below the
// name of the indexed folder (root) that holds it, with its path under
// that folder kept. A photo under no root, or under a root whose name
// another root shares, keeps its whole path below loc.
func FlagDest(loc, path string, roots []string) string {
	best := ""
	for _, r := range roots {
		if store.InDir(path, r) && path != r && len(r) > len(best) {
			best = r
		}
	}
	if best != "" && best != "/" {
		name := filepath.Base(best)
		shared := false
		for _, r := range roots {
			if r != best && strings.EqualFold(filepath.Base(r), name) {
				shared = true
			}
		}
		if !shared && name != "" && name != "." && name != string(filepath.Separator) {
			return filepath.Join(loc, name, strings.TrimLeft(path[len(best):], `/\`))
		}
	}
	whole := strings.TrimPrefix(path, filepath.VolumeName(path))
	return filepath.Join(loc, strings.TrimLeft(whole, `/\`))
}

// SkippedMove is a decided photo that was not moved, and why.
type SkippedMove struct{ Path, Why string }

// FlagApply reports what ApplyFlags did (or, in a dry run, would do).
type FlagApply struct {
	Slow, Deleted []string // the files moved (their old paths), by kind
	Finished      int      // moves an earlier run was stopped in the middle of, completed
	Skipped       []SkippedMove
	Failed        []SkippedMove
	NotReady      []string // a location with photos waiting that nothing can be moved to, and why
	// what a person gave deleted photos, passed to an identical photo
	// still catalogued
	LabelsMoved, RatingsMoved, StarsMoved int
	Sidecars                              int // sidecar files moved or copied along
}

// Nothing reports whether there was nothing to do or say.
func (a FlagApply) Nothing() bool {
	return len(a.Slow)+len(a.Deleted)+a.Finished+len(a.Skipped)+len(a.Failed)+len(a.NotReady) == 0
}

// FlagApplyOptions say what ApplyFlags does.
type FlagApplyOptions struct {
	DryRun bool
	Only   int       // store.FlagSlow or store.FlagDelete alone; 0: both
	Log    io.Writer // a line per file moved (or that would be); may be nil
}

// renameFile moves a file within one disk (a variable so tests can make it
// fail as a move between disks does).
var renameFile = os.Rename

// ApplyFlags moves the files of the photos decided for slow storage and
// for deletion to their locations. A slow-storage photo stays catalogued,
// at its new path; a deleted one leaves the catalogue. A file is moved
// only if it is still the one catalogued (size and modification time) and
// nothing is at its destination; a file inside a photo app's library is
// never moved. One file's failure does not stop the others. Callers hold
// the index lock.
func ApplyFlags(ctx context.Context, st *store.Store, o FlagApplyOptions) (FlagApply, error) {
	var a FlagApply
	logf := func(format string, args ...any) {
		if o.Log != nil {
			fmt.Fprintf(o.Log, format, args...)
		}
	}
	roots, err := st.Roots()
	if err != nil {
		return a, err
	}
	dirs := map[string]*dirNames{}
	for _, flag := range []int{store.FlagSlow, store.FlagDelete} {
		if o.Only != 0 && o.Only != flag {
			continue
		}
		photos, err := st.Decided(flag)
		if err != nil {
			return a, err
		}
		if len(photos) == 0 {
			continue
		}
		what := map[int]string{store.FlagSlow: "slow storage", store.FlagDelete: "the delete location"}[flag]
		loc := st.FlagDir(flag)
		if err := CheckFlagDir(loc); err != nil {
			set := map[int]string{store.FlagSlow: "set-cold", store.FlagDelete: "set-delete"}[flag]
			a.NotReady = append(a.NotReady, fmt.Sprintf("%d photos wait for %s, but %v (archivis flags %s FOLDER)", len(photos), what, err, set))
			continue
		}
		for _, p := range photos {
			if err := ctx.Err(); err != nil {
				return a, err
			}
			dest := FlagDest(loc, p.Path, roots)
			why, finish := checkMove(p, loc, dest)
			switch {
			case why != "":
				a.Skipped = append(a.Skipped, SkippedMove{p.Path, why})
				continue
			case o.DryRun:
				logf("would move %s -> %s\n", p.Path, dest)
			case finish:
				// an earlier run moved the file and was stopped before it
				// could say so
			default:
				if err := moveFile(p.Path, dest); err != nil {
					a.Failed = append(a.Failed, SkippedMove{p.Path, err.Error()})
					continue
				}
			}
			if !o.DryRun {
				if err := recordMove(st, flag, p, dest, &a); err != nil {
					msg := fmt.Sprintf("moved to %s, but the catalogue could not be updated: %v", dest, err)
					if !finish {
						if back := moveFile(dest, p.Path); back != nil {
							msg += fmt.Sprintf("; moving it back failed too: %v", back)
						} else {
							msg = fmt.Sprintf("the catalogue could not be updated (%v); the file was put back", err)
						}
					}
					a.Failed = append(a.Failed, SkippedMove{p.Path, msg})
					continue
				}
				a.Sidecars += moveSidecars(p.Path, dest, dirs, logf)
				if finish {
					a.Finished++
					logf("finished an interrupted move: %s -> %s\n", p.Path, dest)
				} else {
					logf("moved %s -> %s\n", p.Path, dest)
				}
			}
			if flag == store.FlagSlow {
				a.Slow = append(a.Slow, p.Path)
			} else {
				a.Deleted = append(a.Deleted, p.Path)
			}
		}
	}
	return a, nil
}

// checkMove says why the photo's file can't be moved to dest ("" if it
// can), or that an earlier, interrupted run already moved it there
// (finish): the file is gone from its path and dest holds that very file.
func checkMove(p store.DecidedPhoto, loc, dest string) (why string, finish bool) {
	if store.InAppLibrary(p.Path) {
		return "it is inside a photo app's library, which only the app may change: remove it there", false
	}
	if store.InDir(p.Path, loc) {
		return "it is already in that location", false
	}
	di, derr := os.Lstat(dest)
	fi, err := os.Lstat(p.Path)
	switch {
	case err != nil && os.IsNotExist(err):
		if derr == nil && di.Mode().IsRegular() && di.Size() == p.Size {
			if fp, err := Fingerprint(dest, di.Size()); err == nil && fp == p.Fingerprint {
				return "", true
			}
		}
		return "its file is not there (drive not mounted, or moved?)", false
	case err != nil:
		return fmt.Sprintf("its file can't be read: %v", err), false
	case !fi.Mode().IsRegular():
		return "it is not a regular file (a link?)", false
	case fi.Size() != p.Size || fi.ModTime().Unix() != p.MTime:
		return "its file changed since it was indexed; the next index reads it again", false
	}
	if derr == nil {
		return fmt.Sprintf("something is already at %s", dest), false
	}
	if !os.IsNotExist(derr) {
		return fmt.Sprintf("%s can't be checked: %v", dest, derr), false
	}
	return "", false
}

// recordMove updates the catalogue for a file now at dest.
func recordMove(st *store.Store, flag int, p store.DecidedPhoto, dest string, a *FlagApply) error {
	if flag == store.FlagSlow {
		fi, err := os.Stat(dest)
		if err != nil {
			return err
		}
		return st.MovedToSlow(p.ID, p.Path, dest, fi.ModTime().Unix(), p.By)
	}
	res, err := st.MovedToDelete(p.ID, p.Path, dest, p.By)
	a.LabelsMoved += res.LabelsMoved
	a.RatingsMoved += res.RatingsMoved
	a.StarsMoved += res.StarsMoved
	return err
}

// moveFile moves src to dst, creating dst's folder, never onto an existing
// file. Between disks it copies, checks the copy against the original
// (size and content) and only then removes the original; a copy that
// can't be completed or checked is removed and the original stays.
func moveFile(src, dst string) error {
	if err := os.MkdirAll(filepath.Dir(dst), 0o755); err != nil {
		return err
	}
	if _, err := os.Lstat(dst); err == nil {
		return fmt.Errorf("something is already at %s", dst)
	}
	rerr := renameFile(src, dst)
	if rerr == nil {
		return nil
	}
	// most likely another disk (EXDEV; Windows and network drives report
	// it in other ways): copy instead. If that fails too, say both.
	if err := copyVerified(src, dst); err != nil {
		if errors.Is(rerr, syscall.EXDEV) {
			return err
		}
		return fmt.Errorf("%v; copying instead: %w", rerr, err)
	}
	if err := os.Remove(src); err != nil {
		os.Remove(dst) // one copy only: the original, where the catalogue has it
		return fmt.Errorf("copied, but the original could not be removed: %w", err)
	}
	return nil
}

// copyVerified copies src to dst (which must not exist), keeping its
// modification time, and checks the copy is the same size and content.
func copyVerified(src, dst string) (err error) {
	in, err := os.Open(src)
	if err != nil {
		return err
	}
	defer in.Close()
	fi, err := in.Stat()
	if err != nil {
		return err
	}
	tmp := dst + ".archivis-moving"
	out, err := os.OpenFile(tmp, os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0o644)
	if err != nil {
		return err
	}
	defer func() {
		if err != nil {
			out.Close()
			os.Remove(tmp)
		}
	}()
	if _, err = io.Copy(out, in); err != nil {
		return err
	}
	if err = out.Sync(); err != nil {
		return err
	}
	if err = out.Close(); err != nil {
		return err
	}
	if err = os.Chtimes(tmp, time.Now(), fi.ModTime()); err != nil {
		return err
	}
	a, err := Fingerprint(src, fi.Size())
	if err != nil {
		return err
	}
	b, err := Fingerprint(tmp, fi.Size())
	if err != nil {
		return err
	}
	ti, err := os.Stat(tmp)
	if err != nil {
		return err
	}
	if a != b || ti.Size() != fi.Size() {
		err = fmt.Errorf("the copy at %s differs from the original", tmp)
		return err
	}
	// into place without replacing anything: a hard link fails if dst
	// exists; where the disk has no hard links, rename after a last check
	if lerr := os.Link(tmp, dst); lerr == nil {
		os.Remove(tmp)
		return nil
	} else if os.IsExist(lerr) {
		err = fmt.Errorf("something is already at %s", dst)
		return err
	}
	if _, serr := os.Lstat(dst); serr == nil {
		err = fmt.Errorf("something is already at %s", dst)
		return err
	}
	err = os.Rename(tmp, dst)
	return err
}

// dirNames is a folder's file names, read once per run.
type dirNames struct{ names map[string]bool }

func namesIn(dir string, cache map[string]*dirNames) *dirNames {
	if d := cache[dir]; d != nil {
		return d
	}
	d := &dirNames{names: map[string]bool{}}
	if ents, err := os.ReadDir(dir); err == nil {
		for _, e := range ents {
			if !e.IsDir() {
				d.names[e.Name()] = true
			}
		}
	}
	cache[dir] = d
	return d
}

// sidecarExts are the files editors keep beside a photo: XMP metadata and
// Apple's edit instructions.
var sidecarExts = []string{".xmp", ".aae"}

func isSidecar(name string) bool {
	ext := strings.ToLower(filepath.Ext(name))
	for _, s := range sidecarExts {
		if ext == s {
			return true
		}
	}
	return false
}

// moveSidecars takes a moved photo's sidecar files along, and returns how
// many: those named after the whole file (a.NEF.xmp) move; those named
// after its stem (a.xmp, a.AAE) move too unless another file there shares
// the stem (a.JPG beside a.NEF), in which case they are copied, so both
// keep them. Nothing is overwritten; a failure is logged, not fatal: the
// photo itself has moved.
func moveSidecars(src, dst string, cache map[string]*dirNames, logf func(string, ...any)) int {
	dir, base := filepath.Dir(src), filepath.Base(src)
	d := namesIn(dir, cache)
	delete(d.names, base) // the photo has gone
	stem := strings.TrimSuffix(base, filepath.Ext(base))
	dstem := strings.TrimSuffix(dst, filepath.Ext(dst))
	var names []string
	for n := range d.names {
		names = append(names, n)
	}
	sort.Strings(names)
	shared := false // another file, not a sidecar, has the stem
	for _, n := range names {
		if !isSidecar(n) && strings.EqualFold(strings.TrimSuffix(n, filepath.Ext(n)), stem) {
			shared = true
		}
	}
	moved := 0
	for _, n := range names {
		if !isSidecar(n) {
			continue
		}
		ext := filepath.Ext(n)
		rest := strings.TrimSuffix(n, ext)
		var to string
		copyOnly := false
		switch {
		case strings.EqualFold(rest, base): // a.NEF.xmp
			to = dst + ext
		case strings.EqualFold(rest, stem): // a.xmp
			to, copyOnly = dstem+ext, shared
		default:
			continue
		}
		from := filepath.Join(dir, n)
		var err error
		if copyOnly {
			if _, serr := os.Lstat(to); serr == nil {
				err = fmt.Errorf("something is already at %s", to)
			} else {
				err = copyVerified(from, to)
			}
		} else if err = moveFile(from, to); err == nil {
			delete(d.names, n)
		}
		if err != nil {
			logf("warning: sidecar %s was not taken along: %v\n", from, err)
			continue
		}
		moved++
	}
	return moved
}
