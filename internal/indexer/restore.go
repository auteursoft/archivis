package indexer

import (
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"

	"github.com/auteursoft/archivis/internal/store"
)

// Restoring photos from the delete location: a restore is asked for in the
// web interface (Flags, Moved) or with archivis flags restore; the server
// moves the file back to where it was catalogued, checked as every flagged
// move is, with the sidecars that went with it, and the next index run
// catalogues it again with what people had given it (store.DeletedPhoto).

// RestoreResult says what ApplyRestores did.
type RestoreResult struct {
	Restored []string      // files moved back, by their path
	Failed   []SkippedMove // restores that could not be done (still asked for)
	Waiting  []SkippedMove // restores waiting for a drive (still asked for)
	Sidecars int           // sidecar files moved back with them
}

// ApplyRestores moves back the files of the restores asked for. A file goes
// back only to where it was catalogued, inside a collection that is there
// now (not the empty mount point of a drive that is not, the collection's
// or one below it), never onto anything, and not to a path another photo
// is catalogued at; a file found back there already (moved by hand) counts
// as moved back. Its sidecars in the delete location go back beside it, as
// they went (moveSidecars: none onto one that is there). Restores that
// can't be done stay asked for. Callers hold the index lock.
func ApplyRestores(st *store.Store, dryRun bool, logf func(string, ...any)) (RestoreResult, error) {
	var res RestoreResult
	pending, err := st.PendingRestores()
	if err != nil || len(pending) == 0 {
		return res, err
	}
	roots, err := st.Roots()
	if err != nil {
		return res, err
	}
	dirs := map[string]*dirNames{}
	for _, d := range pending {
		root := ""
		for _, r := range roots {
			if store.InDir(d.Path, r) && len(r) > len(root) {
				root = r
			}
		}
		if root == "" {
			// by hand only with the restore taken back: while one is asked
			// for, the photo is expected at its path (store: deletedReturning)
			why := "its folder is no longer in a collection: add the collection again (Storage page, or archivis roots add), or take the restore back and copy the file into a collection yourself"
			if said := fromSlowStorage(st, d); said != "" {
				why = said
			}
			res.Failed = append(res.Failed, SkippedMove{d.Path, why})
			continue
		}
		if why := notThere(root); why != "" {
			res.Waiting = append(res.Waiting, SkippedMove{d.Path, fmt.Sprintf("its collection %s %s", root, why)})
			continue
		}
		// only through real folders: one below the collection replaced by
		// a link could lead anywhere
		if err := folderUnder(root, filepath.Dir(d.Path), false); err != nil {
			res.Failed = append(res.Failed, SkippedMove{d.Path, err.Error()})
			continue
		}
		// nor into an unplugged drive's mount point below the collection,
		// or folders made below one: a collection can hold several drives,
		// and one not mounted leaves its mount point there, an empty
		// folder. The photo's own folder, or the nearest above it that
		// exists, is taken for one when it is empty (or can't be read)
		// though the catalogue holds photos below it: their files would be
		// there. A folder the delete itself left empty holds none, and the
		// photo goes back into it
		if near := nearestFolder(root, filepath.Dir(d.Path)); near != root {
			if why := notThere(near); why != "" {
				held, err := st.PhotosUnder(near)
				if err != nil {
					return res, err
				}
				if held {
					res.Waiting = append(res.Waiting, SkippedMove{d.Path, fmt.Sprintf("the folder %s %s, though photos are catalogued in it", near, why)})
					continue
				}
			}
		}
		want := &expect{Size: d.Size, MTime: d.MTime, Fingerprint: d.Fingerprint}
		if fi, err := os.Lstat(d.Path); err == nil {
			// back already (by hand), or something else is there. Back
			// only once the deleted copy is known gone: the delete
			// location ready, and the file not there (a lookup that fails
			// otherwise, or a drive not there, tells nothing)
			// a fingerprint from before whole files were read (its size
			// and first and last 64 KiB) is believed only with the date
			// the file had when deleted, as a move back believes it
			like := fi.Mode().IsRegular() && fi.Size() == d.Size && matchesFingerprint(d.Path, d.Size, d.Fingerprint)
			// or what a check found in its file, corrupted, before it was
			// deleted: put back as it is, it is that file
			if !like && fi.Mode().IsRegular() && fi.Size() == d.Size {
				got, err := corruptedAs(st, d.Path, d)
				if err != nil {
					return res, err
				}
				like = got != ""
			}
			if like && len(d.Fingerprint) == 24 && fi.ModTime().Unix() != d.MTime {
				res.Failed = append(res.Failed, SkippedMove{d.Path, "something like it is back at its place, but with another date: it was catalogued before Archivis read whole files, so only its date can show it is the file deleted. Put it back with its date kept (move it, or copy it with its date)"})
				continue
			}
			if like {
				// its place in the delete location, where its copy is
				// looked for and its sidecars are taken from, is reached
				// through real folders only: a link there leads elsewhere
				if loc := st.FlagLocation(store.FlagDelete); loc.Dir != "" && store.InDir(d.DeletedPath, loc.Dir) {
					if err := folderUnder(loc.Dir, filepath.Dir(d.DeletedPath), false); err != nil {
						res.Failed = append(res.Failed, SkippedMove{d.Path, "it is back at its place, but " + err.Error()})
						continue
					}
				}
				if why, wait := deletedCopyGone(st, d.DeletedPath); why != "" {
					if wait {
						res.Waiting = append(res.Waiting, SkippedMove{d.Path, "it is back at its place, but " + why})
					} else {
						res.Failed = append(res.Failed, SkippedMove{d.Path, "it is back at its place, but " + why})
					}
					continue
				}
				if !dryRun {
					if err := st.MovedBack(d.ID, d.RestoreRequestedBy); err != nil {
						return res, err
					}
					res.Sidecars += moveSidecars(d.DeletedPath, d.Path, dirs, logf)
				}
				res.Restored = append(res.Restored, d.Path)
				continue
			}
			res.Failed = append(res.Failed, SkippedMove{d.Path, fmt.Sprintf("something is already at %s: move it away, or take the restore back and copy the file from %s elsewhere yourself", d.Path, d.DeletedPath)})
			continue
		}
		// nothing is at its place, but another photo may be catalogued
		// there, its file away: put there, this file would be taken for
		// that photo's, changed, and get its stars and names
		if k, err := st.Lookup(d.Path); err != nil {
			return res, err
		} else if k != nil {
			res.Failed = append(res.Failed, SkippedMove{d.Path, fmt.Sprintf("another photo is catalogued at %s now, and its file is not there: put that file back, or if it is gone run archivis prune on its folder; then this one is moved back", d.Path)})
			continue
		}
		// only from the delete location itself, through real folders: a
		// folder there replaced by a link leads to a file that is not the
		// deleted copy, whatever it holds, and one used before can't be
		// checked (its marker is not the one the catalogue has)
		loc := st.FlagLocation(store.FlagDelete)
		if loc.Dir == "" || !store.InDir(d.DeletedPath, loc.Dir) {
			res.Waiting = append(res.Waiting, SkippedMove{d.Path, fmt.Sprintf("its deleted copy at %s is in a delete location used before, which can't be checked: set that folder as the delete location again (Settings, or archivis flags dir), and it is moved back", d.DeletedPath)})
			continue
		}
		if err := FlagDirProblem(st, loc); err != nil {
			res.Waiting = append(res.Waiting, SkippedMove{d.Path, fmt.Sprintf("the delete location is not ready: %v", err)})
			continue
		}
		if err := folderUnder(loc.Dir, filepath.Dir(d.DeletedPath), false); err != nil {
			res.Failed = append(res.Failed, SkippedMove{d.Path, err.Error()})
			continue
		}
		di, err := os.Lstat(d.DeletedPath)
		if err == nil && !di.Mode().IsRegular() {
			res.Failed = append(res.Failed, SkippedMove{d.Path, fmt.Sprintf("%s is a link or a folder, not the file that was deleted: nothing is moved back through it (remove it)", d.DeletedPath)})
			continue
		}
		if err != nil {
			why := fmt.Sprintf("it is no longer at %s (the delete location emptied?)", d.DeletedPath)
			if _, derr := os.Stat(filepath.Dir(d.DeletedPath)); derr != nil {
				res.Waiting = append(res.Waiting, SkippedMove{d.Path, why + "; or its drive is not mounted"})
				continue
			}
			res.Failed = append(res.Failed, SkippedMove{d.Path, why})
			continue
		}
		// the deleted file, by its content, not only its size and date:
		// what was kept of it goes with it
		if !matchesFingerprint(d.DeletedPath, d.Size, d.Fingerprint) {
			// unless it holds what a check found in the photo's own file,
			// corrupted, before it was deleted: it is that file still, and
			// goes back as it is (verify goes on reporting it)
			got, err := corruptedAs(st, d.DeletedPath, d)
			if err != nil {
				return res, err
			}
			if got == "" {
				res.Failed = append(res.Failed, SkippedMove{d.Path, notAsCatalogued(d)})
				continue
			}
			want.Fingerprint = got
		}
		// a whole-content fingerprint says it is the file, whatever date
		// it has there (a drive that keeps dates coarsely shifts it): the
		// move expects the date it had before its content was read. An
		// old fingerprint (size and edges) still needs the date kept
		if len(d.Fingerprint) == 32 {
			want.MTime = di.ModTime().Unix()
		}
		if dryRun {
			logf("would move back %s -> %s\n", d.DeletedPath, d.Path)
			res.Restored = append(res.Restored, d.Path)
			continue
		}
		err = moveFile(d.DeletedPath, d.Path, want)
		switch {
		case errors.Is(err, errChanged):
			res.Failed = append(res.Failed, SkippedMove{d.Path, fmt.Sprintf("the file at %s is not the one deleted (changed since?)", d.DeletedPath)})
			continue
		case err != nil:
			res.Failed = append(res.Failed, SkippedMove{d.Path, err.Error()})
			continue
		}
		if err := st.MovedBack(d.ID, d.RestoreRequestedBy); err != nil {
			return res, err
		}
		res.Sidecars += moveSidecars(d.DeletedPath, d.Path, dirs, logf)
		logf("moved back %s -> %s\n", d.DeletedPath, d.Path)
		res.Restored = append(res.Restored, d.Path)
	}
	return res, nil
}

// corruptedAs is the content of the file at path when it is what a check
// (archivis verify) found in the deleted photo d's own file, in place of
// what d was catalogued with, before it was deleted: "" when it is not, or
// can't be read. Only a whole-content fingerprint tells.
func corruptedAs(st *store.Store, path string, d store.DeletedPhoto) (string, error) {
	if len(d.Fingerprint) != 32 {
		return "", nil
	}
	got, err := Fingerprint(path, d.Size)
	if err != nil {
		return "", nil
	}
	if is, err := st.RotInFile(got, d.Fingerprint, d.Path, d.MTime); err != nil || !is {
		return "", err
	}
	return got, nil
}

// notAsCatalogued says why a deleted photo whose file does not have the
// content it was catalogued with is not moved back, and what can be done.
// It may be the very file deleted: one changed with its size and date kept
// is moved to the delete location as it is (on one disk, files are not
// read to be moved). What was kept goes with the content catalogued, so
// by hand the file comes back as a new photo; with a fingerprint from
// before whole files were read, a file at its old place with its size and
// date would be taken for the photo, so it needs another name.
func notAsCatalogued(d store.DeletedPhoto) string {
	how := ""
	if len(d.Fingerprint) != 32 {
		how = " under another name"
	}
	return fmt.Sprintf("the file at %s does not have the content the photo was catalogued with (it was changed, before it was deleted or since), so it is not moved back. If you want it, take the restore back and copy it back yourself%s: it is then catalogued as a new photo, without what the deleted one had been given",
		d.DeletedPath, how)
}

// nearestFolder is dir, below the collection root, or the nearest folder
// above it that exists (root if none below it does).
func nearestFolder(root, dir string) string {
	for dir != root && store.InDir(dir, root) {
		if _, err := os.Lstat(dir); err == nil {
			return dir
		}
		dir = filepath.Dir(dir)
	}
	return root
}

// notThere says why a collection's folder, or one below it, may not be
// there to restore into (gone, or empty as a mount point is with its drive
// not mounted), or "".
func notThere(dir string) string {
	fi, err := os.Stat(dir)
	if err != nil || !fi.IsDir() {
		return "is not there (drive not mounted?)"
	}
	ents, err := os.ReadDir(dir)
	if err != nil {
		return fmt.Sprintf("can't be read: %v", err)
	}
	if len(ents) == 0 {
		return "is empty (drive not mounted?)"
	}
	return ""
}

// lstatDeleted is os.Lstat (a variable so tests can make a lookup fail as
// one without access, or an I/O error, does, on any system).
var lstatDeleted = os.Lstat

// deletedCopyGone says why a deleted photo's copy in the delete location is
// not known to be gone ("" if it is): with wait, because that can't be
// told now (the location not ready, or a lookup failing otherwise than
// "not there"); else because it is still there.
func deletedCopyGone(st *store.Store, deleted string) (why string, wait bool) {
	loc := st.FlagLocation(store.FlagDelete)
	if loc.Dir == "" || !store.InDir(deleted, loc.Dir) {
		return fmt.Sprintf("its deleted copy at %s is in a delete location used before, which can't be checked", deleted), true
	}
	if err := FlagDirProblem(st, loc); err != nil {
		return fmt.Sprintf("whether its deleted copy at %s is gone can't be told: %v", deleted, err), true
	}
	switch _, err := lstatDeleted(deleted); {
	case err == nil:
		return fmt.Sprintf("its deleted copy is still at %s, so nothing is moved: the next index gives the one at its place what it had, and the copy in the delete location is yours to remove (or remove the one put back, and it is moved back)", deleted), false
	case os.IsNotExist(err):
		// not there: only if the location still is (its drive may have
		// gone away since it was looked at)
		if err := FlagDirProblem(st, loc); err != nil {
			return fmt.Sprintf("whether its deleted copy at %s is gone can't be told: %v", deleted, err), true
		}
		return "", false
	default:
		return fmt.Sprintf("its deleted copy at %s can't be checked: %v", deleted, err), true
	}
}

// slowOrigin is where a photo not in a collection now (one in slow storage)
// goes back to when it is restored: where it was catalogued when it was
// moved there, as recorded then. The collections may have changed since
// (one of the same name added, its own removed), so the layout below the
// location is asked only where no move was recorded (homeOf). "" for a
// photo in a collection, or if it can't be told.
func slowOrigin(st *store.Store, path string, roots []string) (string, error) {
	for _, r := range roots {
		if store.InDir(path, r) {
			return "", nil
		}
	}
	from, err := st.MovedToSlowFrom(path)
	if err != nil || from != "" {
		return from, err
	}
	return homeOf(path, st.FlagDir(store.FlagSlow), roots), nil
}

// fromSlowStorage says why a deleted photo that goes back to a path in slow
// storage can't be restored, and what to do ("" for any other path): it
// was deleted from there, and where it came from could not be told then.
// Slow storage is never indexed, so adding it as a collection is no advice.
func fromSlowStorage(st *store.Store, d store.DeletedPhoto) string {
	from, _ := st.MovedToSlowFrom(d.Path)
	if slow := st.FlagDir(store.FlagSlow); from == "" && (slow == "" || !store.InDir(d.Path, slow)) {
		return ""
	}
	why := "it was deleted from slow storage, and is not moved back there (slow storage is never indexed); the collection it came from could not be told"
	to := "into a collection"
	if from != "" {
		why = "it was deleted from slow storage, and is not moved back there (slow storage is never indexed)"
		to = fmt.Sprintf("to %s, where it came from, or into another collection", from)
	}
	why += fmt.Sprintf(": take this restore back, and copy it from %s %s yourself", d.DeletedPath, to)
	if len(d.Fingerprint) == 32 {
		why += " (the index knows it by its content, and gives it back what it had been given, unless an identical photo is catalogued already)"
	}
	return why
}

// homeOf is the collection path a photo in slow storage was moved from, as
// FlagDest laid it out below the location (the collection's name, then
// its path below it; or its whole path): where it goes back to when it is
// restored, since slow storage is never indexed. Only a path that FlagDest
// would lay out as this very one now, inside a collection, is given; "" if
// path is not in slow storage, or that can't be told.
func homeOf(path, slow string, roots []string) string {
	if slow == "" || path == slow || !store.InDir(path, slow) {
		return ""
	}
	rel := strings.TrimLeft(path[len(store.TrimDir(slow)):], `/\`)
	first, rest, _ := strings.Cut(filepath.ToSlash(rel), "/")
	var tries []string
	for _, r := range roots {
		if strings.EqualFold(filepath.Base(r), first) && rest != "" {
			tries = append(tries, filepath.Join(r, filepath.FromSlash(rest)))
		}
		// its whole path kept (no collection held it by a name of its own)
		tries = append(tries, filepath.Join(filepath.VolumeName(r)+string(filepath.Separator), rel))
	}
	for _, home := range tries {
		for _, r := range roots {
			if store.InDir(home, r) && home != r && FlagDest(slow, home, roots) == path {
				return home
			}
		}
	}
	return ""
}
