package indexer

import (
	"context"
	"crypto/rand"
	"encoding/hex"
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

// StorageMarker is the file a location holds once the operator has set it,
// with a token the catalogue remembers. Nothing is moved to a location
// whose marker is missing or holds another token: a drive that is not
// mounted leaves its mount point an empty folder on the system disk, which
// files must not be moved into.
const StorageMarker = ".archivis-storage"

const markerText = "Archivis moves flagged photos here. Without this file it moves nothing (the drive may not be mounted).\n"

// deviceOf is the disk a path is on (a variable so tests can lay out disks).
var deviceOf = deviceID

// onSystemDisk reports whether dir is on a disk the system uses: the one
// holding the top folder, the home folder or the catalogue. That is where a
// mount point is when its drive is not mounted. It names the folder dir
// shares the disk with; where disks can't be told apart, nothing is.
func onSystemDisk(st *store.Store, dir string) (string, bool) {
	dev, ok := deviceOf(dir)
	if !ok {
		return "", false
	}
	system := []string{string(filepath.Separator)}
	if home, err := os.UserHomeDir(); err == nil && home != "" {
		system = append(system, home)
	}
	if f := st.File(); f != "" {
		system = append(system, filepath.Dir(f))
	}
	for _, sys := range system {
		if d, ok := deviceOf(sys); ok && d == dev {
			return sys, true
		}
	}
	return "", false
}

// markerToken reads the token in dir's marker file.
func markerToken(dir string) (string, error) {
	p := filepath.Join(dir, StorageMarker)
	fi, err := os.Lstat(p)
	if err != nil {
		return "", err
	}
	if !fi.Mode().IsRegular() || fi.Size() > 4096 {
		return "", errors.New("not a marker file")
	}
	b, err := os.ReadFile(p)
	if err != nil {
		return "", err
	}
	for _, line := range strings.Split(string(b), "\n") {
		if t, ok := strings.CutPrefix(strings.TrimSpace(line), "token: "); ok {
			return t, nil
		}
	}
	return "", errors.New("no token")
}

// FlagDirProblem reports why nothing can be moved to a location, or nil:
// it must be set, be the folder it was when set (not a link elsewhere),
// hold the marker file with the token the catalogue has, be apart from the
// folders indexed now, and not have turned up on the system disk.
func FlagDirProblem(st *store.Store, l store.FlagLocation) error {
	dir := l.Dir
	if dir == "" {
		return errors.New("no location is set")
	}
	fi, err := os.Stat(dir)
	switch {
	case err != nil && os.IsNotExist(err):
		return fmt.Errorf("%s is not there (drive not mounted?)", dir)
	case err != nil:
		return fmt.Errorf("%s can't be read: %v", dir, err)
	case !fi.IsDir():
		return fmt.Errorf("%s is not a folder", dir)
	}
	if real, err := filepath.EvalSymlinks(dir); err != nil {
		return fmt.Errorf("%s can't be read: %v", dir, err)
	} else if real != dir {
		return fmt.Errorf("%s now leads elsewhere (%s): set the location again", dir, real)
	}
	switch token, err := markerToken(dir); {
	case err != nil:
		return fmt.Errorf("%s has no %s file (drive not mounted? else set the location again)", dir, StorageMarker)
	case l.Token == "" || token != l.Token:
		return fmt.Errorf("the %s file in %s is not the one left when the location was set (another drive, or a copy? set the location again)", StorageMarker, dir)
	}
	// the indexed folders now, not those of when the location was set: one
	// added since may hold it
	roots, err := st.Roots()
	if err != nil {
		return err
	}
	for _, r := range roots {
		for _, rr := range []string{r, resolved(r)} {
			if store.InDir(dir, rr) {
				return fmt.Errorf("%s is inside the indexed folder %s: indexing would catalogue the moved files again (index another folder, or set the location elsewhere)", dir, r)
			}
			if store.InDir(rr, dir) {
				return fmt.Errorf("%s holds the indexed folder %s (set the location elsewhere)", dir, r)
			}
		}
	}
	if !l.SystemDisk {
		if sys, on := onSystemDisk(st, dir); on {
			return fmt.Errorf("%s is on the same disk as %s (drive not mounted? if it belongs there, set the location again with --on-system-disk)", dir, sys)
		}
	}
	return nil
}

// resolved is p with symbolic links followed. Where p is not there now (a
// drive not mounted, a folder yet to be made), those of the deepest folder
// above it that is there are: a link there leads where p will be.
func resolved(p string) string {
	below := ""
	for d := p; ; {
		if r, err := filepath.EvalSymlinks(d); err == nil {
			return store.TrimDir(filepath.Join(r, below))
		}
		up := filepath.Dir(d)
		if up == d {
			return p
		}
		d, below = up, filepath.Join(filepath.Base(d), below)
	}
}

// overlap reports whether one of the folders is, or is inside, the other,
// as named or with links followed.
func overlap(a, b string) bool {
	for _, x := range []string{a, resolved(a)} {
		for _, y := range []string{b, resolved(b)} {
			if store.InDir(x, y) || store.InDir(y, x) {
				return true
			}
		}
	}
	return false
}

// SetFlagDir makes dir the location for flag (see SetStorage) and returns
// the folder as saved, with links followed.
func SetFlagDir(st *store.Store, flag int, dir string, systemDisk bool) (string, error) {
	c, err := SetStorage(st, flag, dir, systemDisk)
	return c.Dir, err
}

// StorageChange says what SetStorage did.
type StorageChange struct {
	Dir string // the location now, links followed
	// Relocated: dir holds the marker of a location already known (the
	// same storage, moved or mounted elsewhere): From is where it was, and
	// Photos the photos re-pointed from there to dir.
	Relocated bool
	From      string
	Photos    int64
	// Previous is the location current before, kept as a past one (its
	// photos stay where they are), if dir is another.
	Previous string
}

// SetStorage makes dir the current location for flag (store.FlagSlow or
// store.FlagDelete). dir must be an existing, writable folder that, with
// symbolic links followed, is not inside an indexed folder, does not hold
// one, and is apart from every other location, current or past (an index
// run would catalogue the moved files again, or one location's files would
// land in another's). A folder on the system's own disk is refused unless
// systemDisk says it belongs there: the mount point of a drive that is not
// mounted is such a folder.
//
// If dir holds the marker of a location of that kind the catalogue knows,
// it is that storage, moved or mounted at dir: the location is re-pointed,
// with the photos catalogued in it, and becomes the current one. If it
// holds the marker of a location that was the other kind's, and is no
// longer in use, it is that storage too, taken over for this kind (unless
// photos are still catalogued in it); the other kind's location in use is
// refused. Otherwise dir becomes a new location, with a marker of its own
// (markLocation), and the one current before is kept as a past location:
// its photos stay catalogued where they are, in slow storage. A folder
// that was a location of this kind, is not it by its marker, and has
// photos catalogued in it is refused (another drive at its mount point),
// unless the marker is only missing and those photos are there. Callers
// hold the index lock.
//
// A folder that holds catalogued photos, or is inside a folder holding
// some, is refused too (a collection no longer indexed keeps its photos
// catalogued), except slow storage's own, which holds the photos moved
// there.
func SetStorage(st *store.Store, flag int, dir string, systemDisk bool) (StorageChange, error) {
	var c StorageChange
	if strings.TrimSpace(dir) == "" { // not the folder the program runs in
		return c, errors.New("no folder given")
	}
	named, err := filepath.Abs(dir)
	if err != nil {
		return c, err
	}
	named = store.TrimDir(named)
	fi, err := os.Stat(named)
	switch {
	case err != nil:
		return c, fmt.Errorf("%s: %w (create the folder first; is the drive mounted?)", named, err)
	case !fi.IsDir():
		return c, fmt.Errorf("%s is not a folder", named)
	}
	abs, err := filepath.EvalSymlinks(named)
	if err != nil {
		return c, err
	}
	abs = store.TrimDir(abs)
	is := abs
	if abs != named {
		is = fmt.Sprintf("%s (which %s leads to)", abs, named)
	}
	roots, err := st.Roots()
	if err != nil {
		return c, err
	}
	for _, r := range roots {
		for _, d := range []string{named, abs} {
			for _, rr := range []string{r, resolved(r)} {
				if store.InDir(d, rr) {
					return c, fmt.Errorf("%s is inside the indexed folder %s: indexing would catalogue the moved files again; choose a folder outside it", is, r)
				}
				if store.InDir(rr, d) {
					return c, fmt.Errorf("%s holds the indexed folder %s; choose a folder apart from it", is, r)
				}
			}
		}
	}
	locs, err := st.StorageLocations(0)
	if err != nil {
		return c, err
	}
	// the storage dir already is, by its marker: match, a location of this
	// kind (the same storage, here or moved); taken, one that was the
	// other kind's and is no longer in use, taken over for this kind. The
	// marker of the other kind's location in use is that location's if dir
	// is its folder; elsewhere it is a copy of it, which is replaced, only
	// while that location still has its marker where it is (else dir is
	// that storage, moved here, and is refused for this kind)
	var match, taken *store.StorageLocation
	here, merr := markerToken(abs) // the marker dir holds now, if any
	if token := here; merr == nil && token != "" {
		for i, l := range locs {
			switch {
			case l.Token != token:
			case l.Kind == flag:
				match = &locs[i]
			case !l.Current:
				taken = &locs[i]
			case overlap(abs, l.Dir) || overlap(named, l.Dir):
				return c, fmt.Errorf("%s holds the marker of the %s location (%s): choose another folder", is, kindName(l.Kind), l.Dir)
			default:
				// elsewhere, a copy of it only while that location still
				// has its own: else this is that storage, moved here
				if at, err := markerToken(l.Dir); err != nil || at != token {
					return c, fmt.Errorf("%s holds the marker of the %s location, which is no longer at %s: it is that storage, moved or mounted here. Set it as the %s location (what is catalogued in it follows), or choose another folder", is, kindName(l.Kind), l.Dir, kindName(l.Kind))
				}
			}
		}
	}
	if match != nil {
		taken = nil
	}
	// a location of this kind the catalogue has in this folder, which the
	// folder is not by its marker: another drive may be there now. While
	// photos are catalogued in it, it is not replaced (they would count as
	// being in whatever drive is there), unless they are found there: the
	// same storage, its marker lost
	for _, l := range locs {
		if l.Kind != flag || l.Dir != abs || (match != nil && match.ID == l.ID) {
			continue
		}
		n, err := st.CountUnder(abs)
		if err != nil {
			return c, err
		}
		if n == 0 {
			continue
		}
		why := "its " + StorageMarker + " file is another's"
		if merr != nil {
			there, err := holdsItsPhotos(st, abs)
			if err != nil {
				return c, err
			}
			if there {
				continue
			}
			why = "it has no " + StorageMarker + " file, and those photos are not in it"
		}
		set := map[int]string{store.FlagSlow: "set-cold", store.FlagDelete: "set-delete"}[flag]
		return c, fmt.Errorf("%d photos are catalogued in %s, in the %s storage set there before, and what is there now is not that storage (%s): another drive? Mount that storage elsewhere and set it there first (archivis flags %s FOLDER, or the Storage page): its photos follow it, and this folder can then be set. If it is gone for good, remove its photos from the catalogue first (archivis prune --all-missing %s)",
			n, is, kindName(flag), why, set, abs)
	}
	for _, l := range locs {
		// the location that dir is by its marker (match, taken) needs
		// no folder apart from itself: dir may be its own folder, as
		// recorded or where a link there leads now, or one right away
		// from it, its storage moved. A folder inside the one it was in,
		// or holding it, is not where its storage moved to (the marker
		// copied there, say): what is recorded of its files would be
		// re-pointed into a folder they are not in
		its := (match != nil && l.ID == match.ID) || (taken != nil && l.ID == taken.ID)
		if (its && (l.Dir == abs || l.Dir == named || resolved(l.Dir) == abs)) || (l.Kind == flag && l.Dir == abs) {
			continue // the location dir is, or was in this folder
		}
		if overlap(abs, l.Dir) || overlap(named, l.Dir) {
			what := "the " + kindName(l.Kind) + " location"
			if !l.Current {
				what = "a " + kindName(l.Kind) + " location used before"
			}
			return c, fmt.Errorf("%s and %s, %s, must be apart", is, what, l.Dir)
		}
	}
	// photos catalogued there that are in no collection now (one no longer
	// indexed keeps its photos) are not moved files: the folder holding
	// them, or one inside a folder that holds some, is no location. Slow
	// storage's own folder holds the photos moved to it
	own := false
	for _, l := range locs {
		own = own || (l.Kind == store.FlagSlow && l.Dir == abs)
	}
	for i, d := range []string{abs, named} {
		if i > 0 && d == abs {
			break
		}
		if !own {
			n, err := st.CountUnder(d)
			if err != nil {
				return c, err
			}
			if n > 0 {
				return c, fmt.Errorf("%d photos are catalogued in %s (a collection no longer indexed keeps its photos): it can't be a location, where they would pass for moved files, and be erased when the delete location is emptied. Choose a folder apart from them", n, is)
			}
		}
		for up := store.ParentDir(d); up != ""; up = store.ParentDir(up) {
			in, err := st.HoldsPhoto(up)
			if err != nil {
				return c, err
			}
			if in {
				return c, fmt.Errorf("%s is inside %s, where photos are catalogued (a collection no longer indexed keeps its photos): choose a folder apart from them", is, up)
			}
		}
	}
	if sys, on := onSystemDisk(st, abs); on && !systemDisk {
		return c, fmt.Errorf("%s is on the same disk as %s. If it is meant to be a folder on another drive, that drive is not mounted; if it belongs on this disk, say so with --on-system-disk", is, sys)
	}
	prev := st.FlagDir(flag)
	if match != nil {
		if err := writable(abs); err != nil {
			return c, err
		}
		n, err := st.RelocateStorage(match.ID, abs, systemDisk)
		if err != nil {
			return c, err
		}
		c = StorageChange{Dir: abs, Relocated: match.Dir != abs, From: match.Dir, Photos: n}
		if !c.Relocated {
			c.From = ""
		}
		if prev != "" && prev != abs && prev != match.Dir {
			c.Previous = prev
		}
		return c, nil
	}
	if taken != nil {
		if err := writable(abs); err != nil {
			return c, err
		}
		if err := st.TakeOverStorage(taken.ID, flag, abs, systemDisk); err != nil {
			return c, err
		}
		c.Dir = abs
		if prev != "" && prev != abs {
			c.Previous = prev
		}
		return c, nil
	}
	token, err := markLocation(st, flag, abs)
	if err != nil {
		return c, err
	}
	if err := st.SetFlagLocation(flag, store.FlagLocation{Dir: abs, Token: token, SystemDisk: systemDisk}); err != nil {
		return c, err
	}
	c.Dir = abs
	if prev != "" && prev != abs {
		c.Previous = prev
	}
	return c, nil
}

// holdsItsPhotos reports whether the photos catalogued below dir are
// there: of a sample of them, the share a relocation asks for (MinFound)
// found as files of the catalogued sizes.
func holdsItsPhotos(st *store.Store, dir string) (bool, error) {
	sample, err := st.SampleUnder(dir, 200)
	if err != nil {
		return false, err
	}
	found := 0
	for _, s := range sample {
		if fi, err := os.Lstat(s.Path); err == nil && fi.Mode().IsRegular() && fi.Size() == s.Size {
			found++
		}
	}
	return found > 0 && float64(found) >= MinFound*float64(len(sample)), nil
}

func kindName(flag int) string {
	if flag == store.FlagSlow {
		return "slow-storage"
	}
	return "delete"
}

// markLocation leaves the marker file in dir, a location for flag being
// set, and returns the token in it. A marker the catalogue knows is kept:
// that of the location for flag now, or of one a stopped move was to (for
// either flag). It is the same storage, and what the move left there can
// still be told. Any other is replaced by one with a new token, a copy of
// the other location's among them.
func markLocation(st *store.Store, flag int, dir string) (string, error) {
	ms, err := st.MovesStarted()
	if err != nil {
		return "", err
	}
	if token, err := markerToken(dir); err == nil && token != "" {
		known := token == st.FlagLocation(flag).Token
		for _, m := range ms {
			known = known || m.Token == token
		}
		for _, other := range []int{store.FlagSlow, store.FlagDelete} {
			known = known && (other == flag || token != st.FlagLocation(other).Token)
		}
		if known {
			return token, writable(dir)
		}
	}
	var raw [16]byte
	if _, err := rand.Read(raw[:]); err != nil {
		return "", err
	}
	token := hex.EncodeToString(raw[:])
	marker := filepath.Join(dir, StorageMarker)
	if err := os.Remove(marker); err != nil && !os.IsNotExist(err) { // an earlier one (never written through: it may be a link)
		return "", fmt.Errorf("%s is not writable: %w", dir, err)
	}
	f, err := os.OpenFile(marker, os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0o644)
	if err != nil {
		return "", fmt.Errorf("%s is not writable: %w", dir, err)
	}
	_, err = f.WriteString(markerText + "token: " + token + "\n")
	if cerr := f.Close(); err == nil {
		err = cerr
	}
	if err != nil {
		return "", fmt.Errorf("%s is not writable: %w", dir, err)
	}
	return token, nil
}

// writable checks that files can still be made in dir, a location whose
// marker is kept (nothing is left there).
func writable(dir string) error {
	probe, err := os.CreateTemp(dir, ".archivis-*")
	if err != nil {
		return fmt.Errorf("%s is not writable: %w", dir, err)
	}
	probe.Close()
	return os.Remove(probe.Name())
}

// FlagDest is where a photo at path goes under location loc: below the
// name of the indexed folder (root) that holds it, with its path under
// that folder kept. A photo under no root, or under a root whose name
// another root shares, keeps its whole path below loc. A photo already in
// another location (moved, one of which may hold it: slow storage, when it
// is then flagged for deletion) keeps the path it has below that one,
// which is the layout it was given there.
func FlagDest(loc, path string, roots []string, moved ...string) string {
	for _, m := range moved {
		if m != "" && path != m && store.InDir(path, m) {
			return filepath.Join(loc, strings.TrimLeft(path[len(store.TrimDir(m)):], `/\`))
		}
	}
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
	// photos decided for slow storage that are in it already: nothing to
	// move, and their flags are cleared as done (or would be)
	Done     []string
	Skipped  []SkippedMove
	Failed   []SkippedMove
	NotReady []string // a location with photos waiting that nothing can be moved to, and why
	// what a person gave deleted photos, passed to an identical photo
	// still catalogued
	LabelsMoved, RatingsMoved, StarsMoved int
	Sidecars                              int // sidecar files moved or copied along
	// photos moved back from the delete location (restores asked for),
	// and restores not done yet: reported, but they hold nothing up
	Restores RestoreResult
	// deleted photos whose file left the delete location (the folder
	// emptied) longer than store.KeepDeleted ago: what people gave them
	// is no longer kept
	Forgotten int
}

// Nothing reports whether there was nothing to do or say.
func (a FlagApply) Nothing() bool {
	r := a.Restores
	return len(a.Slow)+len(a.Deleted)+a.Finished+len(a.Done)+len(a.Skipped)+len(a.Failed)+len(a.NotReady)+len(r.Restored)+len(r.Failed)+len(r.Waiting)+a.Forgotten == 0
}

// FlagApplyOptions say what ApplyFlags does.
type FlagApplyOptions struct {
	DryRun bool
	Only   int       // store.FlagSlow or store.FlagDelete alone; 0: both
	Log    io.Writer // a line per file moved (or that would be); may be nil
}

// linkFile and renameFile are how a file gets a new name on its own disk
// (variables so tests can make them fail as another disk, or one without
// hard links, does, or act while a move is under way).
var (
	linkFile   = os.Link
	renameFile = os.Rename
	removeFile = os.Remove // the original, once its copy is in place
	removeLeft = os.Remove // what a stopped move left at its destination
)

// ApplyFlags moves the files of the photos decided for slow storage and
// for deletion to their locations. A slow-storage photo stays catalogued,
// at its new path; a deleted one leaves the catalogue. A file is moved
// only if it is still the one catalogued (size and modification time,
// checked before the move and again on the moved file) and nothing is at
// its destination, which is never replaced; a file inside a photo app's
// library is never moved. Before each file the location is checked again
// (its marker, and that its drive is still there), and so is the decision,
// which is checked once more as the catalogue is updated: a file whose
// flag changed meanwhile is put back. One file's failure does not stop the
// others. Callers hold the index lock.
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
	// moves an earlier run started and did not finish
	started := map[int64]store.MoveStarted{}
	ms, err := st.MovesStarted()
	if err != nil {
		return a, err
	}
	for _, m := range ms {
		started[m.Photo] = m
	}
	if !o.DryRun {
		if err := undoStoppedMoves(st, ms, roots, &a, logf); err != nil {
			return a, err
		}
		// the notes undoing settled are gone; those it could not, stay
		if ms, err = st.MovesStarted(); err != nil {
			return a, err
		}
		clear(started)
		for _, m := range ms {
			started[m.Photo] = m
		}
	}
	// restores first: a photo asked back is not moved anywhere else. They
	// are the delete location's work: --only cold leaves them waiting
	if o.Only == 0 || o.Only == store.FlagDelete {
		if a.Restores, err = ApplyRestores(st, o.DryRun, logf); err != nil {
			return a, err
		}
	}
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
		set := map[int]string{store.FlagSlow: "set-cold", store.FlagDelete: "set-delete"}[flag]
		loc := st.FlagLocation(flag)
		// the other locations, current and past: a photo in one keeps its
		// layout
		var others []string
		locDirs, err := st.StorageDirs()
		if err != nil {
			return a, err
		}
		for _, d := range locDirs {
			if d != loc.Dir {
				others = append(others, d)
			}
		}
		for i, p := range photos {
			if err := ctx.Err(); err != nil {
				return a, err
			}
			// before every file, not once: the drive can go away, or the
			// folder be swapped, while a long run is under way
			if err := FlagDirProblem(st, loc); err != nil {
				wait := "wait"
				if i > 0 {
					wait = "still wait"
				}
				a.NotReady = append(a.NotReady, fmt.Sprintf("%d photos %s for %s, but %v (archivis flags %s FOLDER)", len(photos)-i, wait, what, err, set))
				break
			}
			dest := FlagDest(loc.Dir, p.Path, roots, others...)
			// only through real folders: a link below the location could
			// lead anywhere, an indexed folder included
			if err := folderUnder(loc.Dir, filepath.Dir(dest), false); err != nil {
				a.Failed = append(a.Failed, SkippedMove{p.Path, err.Error()})
				continue
			}
			// a file found at dest is this photo's only if a move of it
			// to there was started (and cut short), to the location that
			// is there now (not another drive set in its place), and its
			// own folder is there to show the file has gone from it
			m, was := started[p.ID]
			ours := was && m.Kind == flag && m.From == p.Path && m.To == dest && (m.Token == "" || m.Token == loc.Token) && sourceFolderThere(p.Path, roots)
			if was && !ours && m.From == p.Path && m.To != dest && exists(p.Path) && !knownGone(m) {
				// a stopped move of it to somewhere else (as the other
				// kind of move, or before its location changed) left
				// something there that is still there. Its note stays,
				// so that a later run can still tell that file for this
				// photo's, and no new move starts until it is settled
				switch {
				case m.Kind != flag && !o.DryRun:
					// said already, by undoStoppedMoves
				case m.Kind != flag:
					a.Skipped = append(a.Skipped, SkippedMove{p.Path, fmt.Sprintf("an earlier run was stopped while moving it to %s, which a run first deals with", m.To)})
				default:
					a.Failed = append(a.Failed, SkippedMove{p.Path, fmt.Sprintf("an earlier run was stopped while moving it to %s, which is no longer where it goes, and what that run left there is still there, or can't be checked now (a drive not mounted?): look at it, and remove it yourself", m.To)})
				}
				continue
			}
			// whatever happens next, the note of a move goes once the
			// file is (still, or again) where the catalogue has it (a
			// file, not a folder or a link), and what a stopped run left
			// where the note says (a second name of the file, or a copy)
			// is known gone: while it is there, or can't be seen, that
			// waits for the next run, which knows it by the note
			settle := func() {
				if fi, err := os.Lstat(p.Path); err == nil && fi.Mode().IsRegular() && (!was || knownGone(m)) {
					st.EndMove(p.ID)
				}
			}
			why, finish, at := checkMove(p, loc.Dir, dest, ours)
			if why != "" {
				if was && m.Kind == flag && m.From == p.Path && !exists(p.Path) {
					// a move of it was cut short and can't be finished:
					// its file is in neither place. A failure, and the
					// note stays, so that nothing takes it for deleted
					a.Failed = append(a.Failed, SkippedMove{p.Path, "an earlier run was stopped while moving it" + lostMove(m, roots)})
					continue
				}
				// not moved now (its file put back with a new date, say,
				// which the next index reads again), but back in place
				if !o.DryRun {
					settle()
				}
				// flagged for slow storage, and in it already: there is
				// nothing to move, so the decision is done. Left set,
				// its flag would wait for every run to come. Not while a
				// move of it that was cut short is still to be settled
				if fi, err := os.Lstat(p.Path); flag == store.FlagSlow && store.InDir(p.Path, loc.Dir) && err == nil && fi.Mode().IsRegular() && (!was || knownGone(m)) {
					if o.DryRun {
						logf("%s is already in slow storage: would clear its flags\n", p.Path)
					} else if err := st.SlowAlready(p.ID, p.Path); errors.Is(err, store.ErrNotDecided) {
						a.Skipped = append(a.Skipped, SkippedMove{p.Path, "its flag changed while files were being moved"})
						continue
					} else if err != nil {
						a.Failed = append(a.Failed, SkippedMove{p.Path, err.Error()})
						continue
					} else {
						logf("%s is already in slow storage: cleared its flags\n", p.Path)
					}
					a.Done = append(a.Done, p.Path)
					continue
				}
				a.Skipped = append(a.Skipped, SkippedMove{p.Path, why})
				continue
			}
			// the list was read when the run began: is this still decided?
			still, err := st.StillDecided(p.ID, flag)
			if err != nil {
				return a, err
			}
			if !still {
				why, back := "its flag changed while files were being moved", true
				if finish && !o.DryRun {
					var said string
					said, back = putBack(dest, p.Path, "; an earlier run, stopped in the middle, had moved the file")
					why += said
				}
				if back {
					a.Skipped = append(a.Skipped, SkippedMove{p.Path, why})
				} else {
					// the file is not where the catalogue has it: a
					// failure, so that nothing takes it for deleted
					a.Failed = append(a.Failed, SkippedMove{p.Path, why})
				}
				if !o.DryRun {
					settle()
				}
				continue
			}
			switch {
			case o.DryRun:
				logf("would move %s -> %s\n", p.Path, dest)
			case finish:
				// an earlier run moved the file and was stopped before it
				// could say so
			default:
				if err := folderUnder(loc.Dir, filepath.Dir(dest), true); err != nil {
					a.Failed = append(a.Failed, SkippedMove{p.Path, err.Error()})
					continue
				}
				// noted first: if this run is cut short, the next knows
				// the file at dest for this photo's
				if err := st.StartMove(p.ID, flag, p.Path, dest); err != nil {
					return a, err
				}
				// the copy an earlier run made, and was stopped before
				// it removed the original: the move is made again
				if ours && stoppedCopy(p.Path, dest, p.Size, p.MTime, p.Fingerprint) {
					if err := os.Remove(dest); err != nil {
						a.Failed = append(a.Failed, SkippedMove{p.Path, fmt.Sprintf("the copy a stopped run left at %s can't be removed to move the file again: %v", dest, err)})
						continue
					}
					logf("moving %s again: an earlier run was stopped after copying it\n", p.Path)
				}
				want := &expect{Size: p.Size, MTime: p.MTime, Fingerprint: p.Fingerprint}
				err := moveFile(p.Path, dest, want)
				at = want.at
				switch {
				case errors.Is(err, errContent):
					a.Skipped = append(a.Skipped, SkippedMove{p.Path, "its file changed since it was indexed, though its size and date did not, so the next index does not read it again: archivis index --force on its folder does"})
				case errors.Is(err, errChanged):
					a.Skipped = append(a.Skipped, SkippedMove{p.Path, "its file changed since it was indexed; the next index reads it again"})
				case errors.Is(err, errExists):
					a.Skipped = append(a.Skipped, SkippedMove{p.Path, err.Error()})
				case err != nil:
					a.Failed = append(a.Failed, SkippedMove{p.Path, err.Error()})
				}
				if err != nil {
					settle()
					continue
				}
			}
			if !o.DryRun {
				err := recordMove(st, flag, p, dest, at, roots, &a)
				switch {
				case errors.Is(err, errNotOurs):
					// what is at dest is not what was moved: nothing to
					// record, and nothing of ours to put back
					a.Failed = append(a.Failed, SkippedMove{p.Path, fmt.Sprintf("moved to %s, but %v; the catalogue was not changed", dest, err)})
					settle()
					continue
				case errors.Is(err, store.ErrNotDecided):
					said, back := putBack(dest, p.Path, "")
					why := "its flag changed while it was being moved" + said
					if back {
						a.Skipped = append(a.Skipped, SkippedMove{p.Path, why})
					} else {
						a.Failed = append(a.Failed, SkippedMove{p.Path, why}) // as above
					}
					settle()
					continue
				case err != nil:
					msg := fmt.Sprintf("moved to %s, but the catalogue could not be updated: %v", dest, err)
					if !finish {
						if back := moveFile(dest, p.Path, nil); back != nil {
							msg += fmt.Sprintf("; moving it back failed too: %v", back)
						} else {
							msg = fmt.Sprintf("the catalogue could not be updated (%v); the file was put back", err)
						}
					}
					a.Failed = append(a.Failed, SkippedMove{p.Path, msg})
					settle()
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
	if !o.DryRun && (o.Only == 0 || o.Only == store.FlagDelete) {
		if a.Forgotten, err = ForgetGoneDeleted(st, time.Now()); err != nil {
			return a, err
		}
	}
	return a, nil
}

// ForgetGoneDeleted notes when each deleted photo's file is found gone from
// the delete location (the folder emptied), and forgets what people gave
// those gone longer than store.KeepDeleted: until then a copy put back by
// hand still gets it back. Only while the location is ready (a drive not
// mounted is not an emptied folder: it is looked at again after each file
// not found, since a drive can go away during the run), and only for files
// in it now (a past
// location's can't be told, and none of its photos is forgotten while that
// is so); a restore under way is never forgotten, nor a
// photo whose file can't be looked for now (a lookup that fails otherwise
// than "not there", or a link in the place of one of its folders), though
// it was found gone before. It returns how many
// were forgotten.
func ForgetGoneDeleted(st *store.Store, now time.Time) (int, error) {
	loc := st.FlagLocation(store.FlagDelete)
	if loc.Dir == "" || FlagDirProblem(st, loc) != nil {
		return 0, nil
	}
	ds, err := st.AllDeleted()
	if err != nil {
		return 0, err
	}
	// found gone before, and now it can't be told whether they still are:
	// kept, however long ago that was
	var hold []int64
	for _, d := range ds {
		if !store.InDir(d.DeletedPath, loc.Dir) {
			// in a location used before, which can't be looked at: one
			// found gone while it was the location may be back there
			if d.GoneAt != 0 {
				hold = append(hold, d.ID)
			}
			continue
		}
		// looked for through real folders only: what a link put in a
		// folder's place leads to says nothing of the deleted copy
		err := folderUnder(loc.Dir, filepath.Dir(d.DeletedPath), false)
		if err == nil {
			_, err = lstatDeleted(d.DeletedPath)
		}
		// not there: only if the location still is. Its drive unplugged
		// since the run began leaves every file "not there"; nothing more
		// can be told in this run, and nothing is forgotten in it
		if os.IsNotExist(err) && FlagDirProblem(st, loc) != nil {
			return 0, nil
		}
		switch {
		case err == nil && d.GoneAt != 0:
			err = st.SetDeletedGone(d.ID, 0) // back again
		case os.IsNotExist(err) && d.GoneAt == 0:
			err = st.SetDeletedGone(d.ID, now.Unix())
		case err != nil && !os.IsNotExist(err):
			// no access, an I/O error, a folder replaced by a file or a
			// link: the lookup tells nothing
			if d.GoneAt != 0 {
				hold = append(hold, d.ID)
			}
			err = nil
		default:
			err = nil // as it was
		}
		if err != nil {
			return 0, err
		}
	}
	return st.ForgetDeletedGoneBefore(now.Add(-store.KeepDeleted).Unix(), hold...)
}

// sourceFolderThere reports whether the folder a photo's file was in can
// be seen: it exists, and the indexed folder holding it is not empty. If
// not (a drive that is not mounted), the file being absent says nothing
// about where it is.
func sourceFolderThere(path string, roots []string) bool {
	if fi, err := os.Stat(filepath.Dir(path)); err != nil || !fi.IsDir() {
		return false
	}
	for _, r := range roots {
		if store.InDir(path, r) {
			if ents, err := os.ReadDir(r); err != nil || len(ents) == 0 {
				return false
			}
		}
	}
	return true
}

// folderUnder checks that dir, below the location loc, is reached through
// real folders only, making the missing ones if create: a symbolic link
// (or a file) on the way is refused, since what is moved through it would
// land wherever it leads.
func folderUnder(loc, dir string, create bool) error {
	rel, err := filepath.Rel(loc, dir)
	if err != nil || rel == ".." || strings.HasPrefix(rel, ".."+string(filepath.Separator)) {
		return fmt.Errorf("%s is not under %s", dir, loc)
	}
	if rel == "." {
		return nil
	}
	cur := loc
	for _, part := range strings.Split(rel, string(filepath.Separator)) {
		cur = filepath.Join(cur, part)
		fi, err := os.Lstat(cur)
		if err != nil && os.IsNotExist(err) {
			if !create {
				return nil // nothing below it exists either
			}
			if err := os.Mkdir(cur, 0o755); err != nil && !os.IsExist(err) {
				return err
			}
			fi, err = os.Lstat(cur)
		}
		if err != nil {
			return err
		}
		if !fi.IsDir() || fi.Mode()&(os.ModeSymlink|os.ModeIrregular) != 0 {
			return fmt.Errorf("%s is a link or a file, not a folder: nothing is moved through it (remove it)", cur)
		}
	}
	return nil
}

// undoStoppedMoves deals with the moves an earlier run started and did
// not finish whose photo is no longer flagged that way (those still
// decided are finished by the run itself). If the file is where the
// catalogue has it, the note just goes. If it is at the destination
// instead, it is put back; where that can't be done (the location is not
// ready, or its old place is taken) the photo is listed as failed: its
// file is not where the catalogue has it, and must not be taken for
// deleted.
func undoStoppedMoves(st *store.Store, ms []store.MoveStarted, roots []string, a *FlagApply, logf func(string, ...any)) error {
	for _, m := range ms {
		ps, err := st.Photos([]int64{m.Photo})
		if err != nil {
			return err
		}
		if len(ps) != 1 || ps[0].Path != m.From {
			st.EndMove(m.Photo) // the photo has gone, or is elsewhere: nothing to undo
			continue
		}
		p := ps[0]
		still, err := st.StillDecided(m.Photo, m.Kind)
		if err != nil {
			return err
		}
		if still {
			continue
		}
		if fi, err := lstatFile(m.From); err == nil && fi.Mode().IsRegular() {
			// where the catalogue has it (a file, not a folder or a link
			// in its place). What the stopped run left at its destination
			// goes: the second name it gave the file, or its copy of it,
			// the original being still as catalogued
			switch there, unknown := leftAt(m); {
			case unknown != "":
				// can't be told now (no access, an I/O error, a drive not
				// mounted): the note stays until it can
				a.Failed = append(a.Failed, SkippedMove{m.From, fmt.Sprintf("its flag changed after an earlier run was stopped while moving it; what that run left at %s can't be checked now (%s): it is looked at again next time", m.To, unknown)})
				continue
			case !there:
			case sameFile(m.From, m.To), stoppedCopy(m.From, m.To, p.Size, p.MTime, p.Fingerprint):
				if err := removeLeft(m.To); err != nil {
					a.Failed = append(a.Failed, SkippedMove{m.From, fmt.Sprintf("its flag changed after an earlier run was stopped while moving it; what that run left at %s can't be removed: %v", m.To, err)})
					continue
				}
				logf("removed %s, left by a move that was stopped and is no longer wanted\n", m.To)
			default:
				// not known for that run's copy of the file as it is
				// now: left alone, and said
				a.Skipped = append(a.Skipped, SkippedMove{m.From, fmt.Sprintf("its flag changed after an earlier run was stopped while moving it; the file is where it was, and what is at %s is not a copy of it as it is now: look at it, and remove it yourself", m.To)})
			}
			st.EndMove(m.Photo)
			continue
		}
		why := "its flag changed after an earlier run was stopped while moving it"
		if !sourceFolderThere(m.From, roots) {
			// its drive is not there: nothing can be told yet
			a.Failed = append(a.Failed, SkippedMove{m.From, why + lostMove(m, roots)})
			continue
		}
		if err := FlagDirProblem(st, st.FlagLocation(m.Kind)); err != nil {
			a.Failed = append(a.Failed, SkippedMove{m.From, fmt.Sprintf("%s; it may be at %s, but %v", why, m.To, err)})
			continue
		}
		if _, unknown := leftAt(m); unknown != "" {
			a.Failed = append(a.Failed, SkippedMove{m.From, why + lostMove(m, roots)})
			continue
		}
		di, err := os.Lstat(m.To)
		if err != nil || !di.Mode().IsRegular() || di.Size() != p.Size || !matchesFingerprint(m.To, di.Size(), p.Fingerprint) {
			// not at the destination either. The note stays and the
			// photo fails until someone settles it: forgotten, its
			// entry would be pruned as a deleted file's
			a.Failed = append(a.Failed, SkippedMove{m.From, why + lostMove(m, roots)})
			continue
		}
		said, back := putBack(m.To, m.From, "")
		if !back {
			a.Failed = append(a.Failed, SkippedMove{m.From, why + said})
			continue
		}
		st.EndMove(m.Photo)
		a.Skipped = append(a.Skipped, SkippedMove{m.From, why + said})
		logf("put back %s <- %s\n", m.From, m.To)
	}
	return nil
}

// lostMove says where the file of a move that was cut short, and can be
// neither finished nor undone, is not, and what to do.
func lostMove(m store.MoveStarted, roots []string) string {
	if !sourceFolderThere(m.From, roots) {
		return fmt.Sprintf(" to %s, and its own folder is not there, or is empty, now (a drive not mounted?): it waits for the folder, or move the file back from there yourself", m.To)
	}
	if _, unknown := leftAt(m); unknown != "" {
		return fmt.Sprintf(" to %s, and its file is not in its folder: it may be there, but that can't be checked now (%s)", m.To, unknown)
	}
	return fmt.Sprintf(", and its file is neither in its folder nor, as it was catalogued, at %s: put it back, or if it is gone run archivis prune on its folder", m.To)
}

func exists(path string) bool { _, err := lstatFile(path); return err == nil }

// leftAt looks for what a stopped move left where it was going, and
// reports whether something is there, or why that can't be told.
//
// It counts only while the location the move was to is there, found by its
// marker file in a folder above (one is there whenever anything is moved to
// a location). With its drive not mounted, the folder it is mounted on is
// there, empty; with another drive in its place, what is found is not what
// the move left, however alike; and a link in the way leads elsewhere. A
// lookup that fails otherwise than "not there" (no access, an I/O error)
// tells nothing either. (A folder missing on the way is no doubt: a run
// stopped before it made it.)
func leftAt(m store.MoveStarted) (there bool, unknown string) {
	dir := filepath.Dir(m.To)
	loc, token := dir, ""
	for {
		var err error
		if token, err = markerToken(loc); err == nil {
			break
		}
		up := filepath.Dir(loc)
		if up == loc {
			return false, "the marker file of the location it is in is not there: a drive not mounted?"
		}
		loc = up
	}
	if m.Token != "" && token != m.Token {
		return false, "another location is at " + loc + " now: another drive in its place?"
	}
	if err := folderUnder(loc, dir, false); err != nil {
		return false, err.Error()
	}
	switch _, err := lstatFile(m.To); {
	case err == nil:
		return true, ""
	case os.IsNotExist(err):
		return false, ""
	default:
		return false, err.Error()
	}
}

// knownGone reports whether nothing is left where a stopped move was going.
func knownGone(m store.MoveStarted) bool {
	there, unknown := leftAt(m)
	return !there && unknown == ""
}

// lstatFile is os.Lstat (a variable so tests can make a lookup fail as one
// without access, or an I/O error, does).
var lstatFile = os.Lstat

// sameFile reports whether a and b are two names of one file.
func sameFile(a, b string) bool {
	ai, aerr := os.Lstat(a)
	bi, berr := os.Lstat(b)
	return aerr == nil && berr == nil && os.SameFile(ai, bi)
}

// isStill reports whether the file at path is the one was describes: the
// same file, size and time.
func isStill(path string, was os.FileInfo) bool {
	now, err := os.Lstat(path)
	return err == nil && was != nil && os.SameFile(was, now) && now.Size() == was.Size() && now.ModTime().Equal(was.ModTime())
}

// stoppedCopy reports whether dest holds the copy a run made of the file
// at path and was stopped before it removed the original: a regular file
// of its own, with the catalogued size and content, while the original is
// still as catalogued too (size, time and content). Callers have the note
// of that move; with it, such a copy can be removed and nothing is lost.
func stoppedCopy(path, dest string, size, mtime int64, fingerprint string) bool {
	fi, err := os.Lstat(path)
	di, derr := os.Lstat(dest)
	if err != nil || derr != nil || os.SameFile(fi, di) || !fi.Mode().IsRegular() || !di.Mode().IsRegular() {
		return false
	}
	if fi.Size() != size || fi.ModTime().Unix() != mtime || di.Size() != size {
		return false
	}
	return matchesFingerprint(dest, size, fingerprint) && matchesFingerprint(path, size, fingerprint)
}

// putBack moves a file whose move is no longer wanted from dest back to
// path, and says so (after: what led to it being at dest). It reports
// whether the file is back: if not, it is missing from where the catalogue
// has it, which callers count as a failure.
func putBack(dest, path, after string) (said string, ok bool) {
	if err := moveFile(dest, path, nil); err != nil {
		return fmt.Sprintf("%s; it is at %s and could not be put back: %v", after, dest, err), false
	}
	return after + "; the file was put back", true
}

// matchesFingerprint reports whether the file's content has the catalogue's
// fingerprint want (of either kind the catalogue holds).
func matchesFingerprint(path string, size int64, want string) bool {
	var got string
	var err error
	if len(want) == 24 { // from before whole-content fingerprints
		got, err = LegacyFingerprint(path, size)
	} else {
		got, err = Fingerprint(path, size)
	}
	return err == nil && got == want
}

// checkMove says why the photo's file can't be moved to dest ("" if it
// can), or that an earlier, interrupted run already moved it there
// (finish): the file is gone from its path and dest holds that very file,
// which at describes. That is believed only with ours: a move of this
// photo to dest was noted as started and not as finished. Without it, a
// file at dest is someone's copy, however alike, and the photo's own file
// is just missing.
func checkMove(p store.DecidedPhoto, loc, dest string, ours bool) (why string, finish bool, at os.FileInfo) {
	why, finish = canMove(p, loc, dest, ours)
	if finish {
		at, _ = os.Lstat(dest)
	}
	return why, finish, at
}

func canMove(p store.DecidedPhoto, loc, dest string, ours bool) (why string, finish bool) {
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
		if ours && derr == nil && di.Mode().IsRegular() && di.Size() == p.Size && matchesFingerprint(dest, di.Size(), p.Fingerprint) {
			return "", true
		}
		return "its file is not there (drive not mounted, or moved?)", false
	case err != nil:
		return fmt.Sprintf("its file can't be read: %v", err), false
	case !fi.Mode().IsRegular():
		return "it is not a regular file (a link?)", false
	case fi.Size() != p.Size || fi.ModTime().Unix() != p.MTime:
		return "its file changed since it was indexed; the next index reads it again", false
	}
	switch {
	case derr == nil && os.SameFile(fi, di) && ours:
		// a run stopped between giving the file its new name and taking
		// away the old one: the move finishes that
	case derr == nil && ours && stoppedCopy(p.Path, dest, p.Size, p.MTime, p.Fingerprint):
		// a run stopped after copying the file there and before removing
		// the original: the copy goes and the move is made again
	case derr == nil && os.SameFile(fi, di):
		return fmt.Sprintf("%s is already another name of this very file (a hard link), and not one a move by Archivis left: remove it", dest), false
	case derr == nil && di.Mode().IsRegular() && di.Size() == 0:
		return fmt.Sprintf("an empty file is already at %s (left by a move that was stopped? remove it)", dest), false
	case derr == nil:
		return fmt.Sprintf("something is already at %s", dest), false
	case !os.IsNotExist(derr):
		return fmt.Sprintf("%s can't be checked: %v", dest, derr), false
	}
	return "", false
}

// errNotOurs: what is at a destination is not the file that was moved
// there.
var errNotOurs = errors.New("what is there now is not the file that was moved (another program changed or replaced it?)")

// recordMove updates the catalogue for a file now at dest, where the move
// left it as at: first it checks that dest still is that very file (the
// same file, size and time), so the catalogue is never pointed at
// something else that has taken its place since.
func recordMove(st *store.Store, flag int, p store.DecidedPhoto, dest string, at os.FileInfo, roots []string, a *FlagApply) error {
	fi, err := os.Lstat(dest)
	if err != nil || at == nil || !fi.Mode().IsRegular() || !os.SameFile(at, fi) || fi.Size() != p.Size || !fi.ModTime().Equal(at.ModTime()) {
		return errNotOurs
	}
	if flag == store.FlagSlow {
		return st.MovedToSlow(p.ID, p.Path, dest, fi.ModTime().Unix(), p.By)
	}
	// one in slow storage goes back, if restored, to the collection it
	// came from (slow storage is never indexed)
	back, err := slowOrigin(st, p.Path, roots)
	if err != nil {
		return err
	}
	res, err := st.MovedToDeleteFrom(p.ID, p.Path, back, dest, p.By)
	a.LabelsMoved += res.LabelsMoved
	a.RatingsMoved += res.RatingsMoved
	a.StarsMoved += res.StarsMoved
	return err
}

// expect is the file a move is for, as catalogued.
type expect struct {
	Size, MTime int64
	Fingerprint string
	at          os.FileInfo // the file as it was checked under its new name
}

var (
	// errChanged: the file is not, or no longer, the one catalogued.
	errChanged = errors.New("the file changed while it was being moved")
	// errContent is an errChanged: the file has the size and date
	// catalogued, but not the content. The index, which goes by size and
	// date, does not read such a file again by itself.
	errContent = fmt.Errorf("its content is not what was catalogued: %w", errChanged)
	// errExists: the destination is taken.
	errExists = errors.New("something is already there")
	// errStranded: the file was given its new name, turned out not to be
	// the one expected, and could not be given its old name back.
	errStranded = errors.New("the file is not where the catalogue has it")
)

func taken(path string) error { return fmt.Errorf("something is already at %s (%w)", path, errExists) }

// unchanged checks the file at path is still the one catalogued.
func (e *expect) unchanged(path string) error {
	fi, err := os.Lstat(path)
	if err != nil {
		return err
	}
	if !fi.Mode().IsRegular() || fi.Size() != e.Size || fi.ModTime().Unix() != e.MTime {
		return errChanged
	}
	e.at = fi
	return nil
}

// unlink takes away the name link, if it is still another name of the
// file at keep: what another program has put there since is not ours to
// remove.
func unlink(link, keep string) {
	if sameFile(link, keep) {
		os.Remove(link)
	}
}

// putAt gives the file at from the name to, on the same disk, and never
// replaces what is at to: there is no moment at which a file another
// program puts there can be lost. With hard links it is link, then unlink:
// the link fails if to exists. A disk without them gets an empty file made
// at to, which fails if to exists, and from is renamed onto that file of
// ours (checked to be ours still, and empty, right before). check, if
// given, must pass on the file under its new name, else it keeps its old
// one. An error that is not errExists or errChanged leaves from as it was:
// the caller may copy instead.
func putAt(from, to string, check func(string) error) error {
	err := linkFile(from, to)
	if err == nil {
		if check != nil {
			if cerr := check(to); cerr != nil {
				unlink(to, from) // the new name only: from still has the file
				return cerr
			}
		}
		if rerr := os.Remove(from); rerr != nil {
			unlink(to, from)
			return rerr
		}
		return nil
	}
	if os.IsExist(err) {
		// both names for one file: a run was stopped between link and
		// unlink. Finish it.
		a, aerr := os.Lstat(from)
		b, berr := os.Lstat(to)
		if aerr == nil && berr == nil && os.SameFile(a, b) {
			if check != nil {
				if cerr := check(to); cerr != nil {
					return cerr // both names stay: it is not the file expected
				}
			}
			return os.Remove(from)
		}
		return taken(to)
	}
	if errors.Is(err, syscall.EXDEV) {
		return err // another disk
	}
	// no hard links here (or another disk, said some other way)
	f, cerr := os.OpenFile(to, os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0o600)
	if cerr != nil {
		if os.IsExist(cerr) {
			return taken(to)
		}
		return cerr
	}
	mine, serr := f.Stat()
	f.Close()
	ours := func() bool {
		now, err := os.Lstat(to)
		return serr == nil && err == nil && os.SameFile(mine, now) && now.Mode().IsRegular() && now.Size() == 0
	}
	if !ours() {
		return taken(to)
	}
	if rerr := renameFile(from, to); rerr != nil {
		if ours() {
			os.Remove(to)
		}
		return rerr
	}
	if check != nil {
		if cerr := check(to); cerr != nil {
			if back := putAt(to, from, nil); back != nil {
				// not errChanged to callers: the file is not where it was
				return fmt.Errorf("%v; it is at %s and could not be put back (%v): %w", cerr, to, back, errStranded)
			}
			return cerr
		}
	}
	return nil
}

// moveFile moves src to dst, creating dst's folder, never onto an existing
// file (see putAt). With want, the file moved must be the one catalogued:
// errChanged if it is not, and it stays (or is put back) at src. Between
// disks it copies, checks the copy against the original and the catalogue
// (size and content) and only then removes the original; a copy that can't
// be completed or checked is removed and the original stays.
func moveFile(src, dst string, want *expect) error {
	if err := os.MkdirAll(filepath.Dir(dst), 0o755); err != nil {
		return err
	}
	var check func(string) error
	if want != nil {
		check = want.unchanged
	}
	merr := putAt(src, dst, check)
	if merr == nil || errors.Is(merr, errExists) || errors.Is(merr, errChanged) || errors.Is(merr, errStranded) {
		return merr // moved, or not to be moved: copying is no answer
	}
	// most likely another disk (EXDEV; Windows and network drives report
	// it in other ways): copy instead. If that fails too, say both.
	was, placed, err := copyVerified(src, dst, want)
	if err != nil {
		if errors.Is(merr, syscall.EXDEV) || errors.Is(err, errExists) || errors.Is(err, errChanged) {
			return err
		}
		return fmt.Errorf("%v; copying instead: %w", merr, err)
	}
	// the original goes only if it is still the file that was copied
	// the copy is removed again only while it is still the copy: what
	// another program has put at dst since is not ours to remove
	dropCopy := func() {
		if isStill(dst, placed) {
			os.Remove(dst)
		}
	}
	if !isStill(src, was) {
		dropCopy() // of what the file was
		return errChanged
	}
	// and only while the copy is still there, as it was checked
	if !isStill(dst, placed) {
		return fmt.Errorf("the copy at %s was changed or replaced by another program; the original stays", dst)
	}
	if err := removeFile(src); err != nil {
		dropCopy() // one copy only: the original, where the catalogue has it
		return fmt.Errorf("copied, but the original could not be removed: %w", err)
	}
	return nil
}

// workingSuffix marks the working copy of a file being copied to a
// location; a random part follows it.
const workingSuffix = ".archivis-moving-"

// copyVerified copies src to dst, keeping its modification time, and
// checks the copy is the same size and content as the original and, with
// want, as the catalogue has it. dst is never replaced (see putAt). It
// returns the original as it was when read, and the copy as it was
// checked.
func copyVerified(src, dst string, want *expect) (was, placed os.FileInfo, err error) {
	li, err := os.Lstat(src)
	if err != nil {
		return nil, nil, err
	}
	in, err := os.Open(src)
	if err != nil {
		return nil, nil, err
	}
	defer in.Close()
	fi, err := in.Stat()
	if err != nil {
		return nil, nil, err
	}
	if !fi.Mode().IsRegular() || !os.SameFile(li, fi) { // a link put in its place
		return nil, nil, errChanged
	}
	if want != nil && (fi.Size() != want.Size || fi.ModTime().Unix() != want.MTime) {
		return nil, nil, errChanged
	}
	// a working copy under a name of its own, made exclusively: nothing
	// that is there is ever removed to make room for it, not even what a
	// stopped run left (it stays, named ….archivis-moving-…)
	out, err := os.CreateTemp(filepath.Dir(dst), filepath.Base(dst)+workingSuffix+"*")
	if err != nil {
		return nil, nil, err
	}
	tmp := out.Name()
	defer func() {
		if err != nil {
			out.Close()
			os.Remove(tmp) // made by this call
		}
	}()
	if _, err = io.Copy(out, in); err != nil {
		return nil, nil, err
	}
	if err = out.Sync(); err != nil {
		return nil, nil, err
	}
	if err = out.Close(); err != nil {
		return nil, nil, err
	}
	if err = os.Chtimes(tmp, time.Now(), fi.ModTime()); err != nil {
		return nil, nil, err
	}
	os.Chmod(tmp, fi.Mode().Perm()) // as the original, where the disk has permissions
	a, err := Fingerprint(src, fi.Size())
	if err != nil {
		return nil, nil, err
	}
	b, err := Fingerprint(tmp, fi.Size())
	if err != nil {
		return nil, nil, err
	}
	// described through an open file, so that it can be told to be the
	// same file once it has its final name (Windows asks by name otherwise)
	tf, err := os.Open(tmp)
	if err != nil {
		return nil, nil, err
	}
	ti, err := tf.Stat()
	tf.Close()
	if err != nil {
		return nil, nil, err
	}
	if a != b || ti.Size() != fi.Size() {
		err = fmt.Errorf("the copy at %s differs from the original", tmp)
		return nil, nil, err
	}
	if want != nil && want.Fingerprint != "" && b != want.Fingerprint && !(len(want.Fingerprint) == 24 && matchesFingerprint(tmp, ti.Size(), want.Fingerprint)) {
		err = errContent // same size and time as catalogued, other content
		return nil, nil, err
	}
	if err = putAt(tmp, dst, nil); err != nil {
		return nil, nil, err
	}
	if want != nil {
		want.at = ti
	}
	return fi, ti, nil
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
			_, _, err = copyVerified(from, to, nil)
		} else if err = moveFile(from, to, nil); err == nil {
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
