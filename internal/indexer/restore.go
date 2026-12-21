package indexer

import (
	"errors"
	"fmt"
	"os"
	"path/filepath"

	"github.com/auteursoft/archivis/internal/store"
)

// Restoring photos from the delete location: a restore is asked for in the
// web interface (Flags, Moved) or with archivis flags restore; the server
// moves the file back to where it was catalogued, checked as every flagged
// move is, and the next index run catalogues it again with what people had
// given it (store.DeletedPhoto).

// RestoreResult says what ApplyRestores did.
type RestoreResult struct {
	Restored []string      // files moved back, by their path
	Failed   []SkippedMove // restores that could not be done (still asked for)
	Waiting  []SkippedMove // restores waiting for a drive (still asked for)
}

// ApplyRestores moves back the files of the restores asked for. A file goes
// back only to where it was catalogued, inside a collection that is there
// now (not the empty mount point of a drive that is not), and never onto
// anything; a file found back there already (moved by hand) counts as
// moved back. Restores that can't be done stay asked for. Callers hold the
// index lock.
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
	for _, d := range pending {
		root := ""
		for _, r := range roots {
			if store.InDir(d.Path, r) && len(r) > len(root) {
				root = r
			}
		}
		if root == "" {
			res.Failed = append(res.Failed, SkippedMove{d.Path, "its folder is no longer in a collection: add the collection again (Storage page, or archivis roots add), or copy the file back yourself"})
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
		want := &expect{Size: d.Size, MTime: d.MTime, Fingerprint: d.Fingerprint}
		if fi, err := os.Lstat(d.Path); err == nil {
			// back already (by hand), or something else is there
			if _, gone := os.Lstat(d.DeletedPath); gone != nil && fi.Mode().IsRegular() && fi.Size() == d.Size && matchesFingerprint(d.Path, d.Size, d.Fingerprint) {
				if !dryRun {
					if err := st.MovedBack(d.ID, d.RestoreRequestedBy); err != nil {
						return res, err
					}
				}
				res.Restored = append(res.Restored, d.Path)
				continue
			}
			res.Failed = append(res.Failed, SkippedMove{d.Path, fmt.Sprintf("something is already at %s: move it away, or copy the file from %s yourself", d.Path, d.DeletedPath)})
			continue
		}
		if _, err := os.Lstat(d.DeletedPath); err != nil {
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
			res.Failed = append(res.Failed, SkippedMove{d.Path, fmt.Sprintf("the file at %s is not the one deleted (changed since?)", d.DeletedPath)})
			continue
		}
		if dryRun {
			logf("would move back %s -> %s\n", d.DeletedPath, d.Path)
			res.Restored = append(res.Restored, d.Path)
			continue
		}
		err := moveFile(d.DeletedPath, d.Path, want)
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
		logf("moved back %s -> %s\n", d.DeletedPath, d.Path)
		res.Restored = append(res.Restored, d.Path)
	}
	return res, nil
}

// notThere says why a collection's folder can't be restored into (gone, or
// an empty mount point: a drive not mounted), or "".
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
