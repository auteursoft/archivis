package indexer

import (
	"context"
	"fmt"
	"io"
	"os"
	"time"

	"github.com/auteursoft/archivis/internal/store"
)

// Verifying photos: reading each file again and comparing its content with
// the fingerprint it was catalogued with. A file edited since (its size or
// date changed) is the next index's to read again, not a failure; a file
// whose size and date are as catalogued but whose content is not has been
// corrupted (or altered without its date changing), and only a backup can
// bring it back; so has one that is there and can't be read. It stays corrupted when the index reads it again and
// catalogues what it holds now: until its content is back, or its owner
// accepts what it holds (Accept).

// VerifyOptions say what Verify checks.
type VerifyOptions struct {
	Dir      string    // only below this folder ("" for all)
	Limit    int       // read at most this many photos (0: all); those that can't be reached don't count
	Deadline time.Time // stop starting new checks after this (zero: none)
	Progress io.Writer // a line per failure, and progress; may be nil
}

// VerifyProblem is a photo a check found wrong.
type VerifyProblem struct{ Path, Why string }

// VerifyResult says what Verify found.
type VerifyResult struct {
	Checked, OK int
	// Edges: photos catalogued with the earlier size-and-edges fingerprint
	// whose size and first and last 64 KiB are as catalogued. Damage
	// elsewhere in the file does not show, so they are not in Checked.
	Edges      int
	Corrupt    []VerifyProblem // content changed with size and date as catalogued
	Changed    int             // edited since indexed (the next index reads them)
	Missing    int             // not there (deleted, or a drive not mounted)
	Unreadable []VerifyProblem // could not be looked at (tried again another time)
	// ReadErrors: there, with size and date as catalogued, and could not be
	// read (a failing drive): failures, recorded
	ReadErrors []VerifyProblem
}

// Failed says how many photos the run found corrupted or could not read.
func (r VerifyResult) Failed() int { return len(r.Corrupt) + len(r.ReadErrors) }

// Verify checks the photos checked longest ago (or never), oldest first,
// recording each result. Photos below a folder that is not there (a drive
// not mounted) are skipped quickly.
func Verify(ctx context.Context, st *store.Store, o VerifyOptions) (VerifyResult, error) {
	var res VerifyResult
	limit := o.Limit
	if limit <= 0 {
		limit = 1 << 30
	}
	logf := func(format string, a ...any) {
		if o.Progress != nil {
			fmt.Fprintf(o.Progress, format, a...)
		}
	}
	absent := map[string]bool{} // folders found not there, this run
	// a cursor through the queue: photos checked go to its end, and so do
	// those that can't be checked (missing, a drive not mounted, edited
	// since, unreadable), tried and still unchecked: else a drive left
	// unplugged would hold every run to the same photos
	var after store.ToVerify
	start := time.Now().Unix()
	// read counts the photos whose files were read, for the limit: one
	// that isn't there, or was edited, costs a look and is passed (else a
	// drive not mounted, its photos first in the queue, would use a run's
	// limit up). The run ends with the queue at the latest.
	for read := 0; read < limit; {
		batch, err := st.VerifyQueue(o.Dir, start, after, 500)
		if err != nil {
			return res, err
		}
		if len(batch) == 0 {
			break
		}
		after = batch[len(batch)-1]
		for _, v := range batch {
			if read >= limit {
				break
			}
			if ctx.Err() != nil || (!o.Deadline.IsZero() && time.Now().After(o.Deadline)) {
				return res, ctx.Err()
			}
			// still the file catalogued: its size and date, before and
			// after reading it (one edited meanwhile is not corrupted)
			same := func() (string, bool) {
				fi, err := os.Stat(v.Path) // not Lstat: the index follows a link to a file
				switch {
				case err != nil && os.IsNotExist(err):
					res.Missing++
				case err != nil:
					res.Unreadable = append(res.Unreadable, VerifyProblem{v.Path, err.Error()})
				case !fi.Mode().IsRegular() || fi.Size() != v.Size || fi.ModTime().Unix() != v.MTime:
					res.Changed++
				default:
					return "", true
				}
				return "", false
			}
			// a photo catalogued with corrupted content (indexed again
			// since it was found): what that was found in place of
			var was []string
			if v.Rot {
				var err error
				if was, err = st.RotOf(v.Fingerprint); err != nil {
					return res, err
				}
			}
			ok := false
			var got, want string
			var readErr error
			if absentDir(v.Path, absent) {
				res.Missing++
			} else if _, ok = same(); ok {
				read++
				got, want, readErr = contentOf(v, was)
				// still there and as catalogued, after reading or failing
				// to: else it is gone or edited meanwhile (a drive
				// unplugged, say), not a file that can't be read
				if _, ok = same(); !ok {
					readErr = nil
				}
			}
			if readErr != nil {
				res.ReadErrors = append(res.ReadErrors, VerifyProblem{v.Path, readErr.Error()})
				logf("CAN'T BE READ: %s: %v\n", v.Path, readErr)
				if _, err := st.RecordUnreadableAs(v, readErr.Error()); err != nil {
					return res, err
				}
				continue
			}
			if !ok {
				if _, err := st.TriedFixityAs(v); err != nil {
					return res, err
				}
				continue
			}
			// an index may run meanwhile: a file as catalogued is recorded
			// so only while its photo is still catalogued as it was listed
			// (else it counts as changed: the next run checks it as it is
			// catalogued then)
			passed := func() error {
				still, err := st.RecordChecked(v, want, "")
				if err == nil && !still {
					res.Changed++
				}
				if err != nil || !still {
					return err
				}
				if len(want) == 24 {
					// size and edges only: recorded with that
					// fingerprint, which says how little was compared
					res.Edges++
				} else {
					res.Checked++
					res.OK++
				}
				return nil
			}
			var err error
			switch {
			case got == want:
				err = passed()
			case v.Rot:
				// the failure stands as recorded: the catalogue holding
				// the fingerprint of what the file holds is no check
				res.Checked++
				res.Corrupt = append(res.Corrupt, VerifyProblem{v.Path, "it was found corrupted, and indexed again as it is: restore it from a backup (or, if you changed it yourself, archivis verify accept)"})
				logf("CORRUPT: %s\n", v.Path)
				if got != v.Fingerprint {
					err = st.RotAgain(v.Fingerprint, got)
				}
			default:
				res.Checked++
				res.Corrupt = append(res.Corrupt, VerifyProblem{v.Path, "its content is not what was catalogued, though its size and date are: restore it from a backup"})
				logf("CORRUPT: %s\n", v.Path)
				// said and remembered whatever the index did meanwhile: the
				// file held other content with its size and date unchanged
				_, err = st.RecordChecked(v, want, got)
			}
			if err != nil {
				return res, err
			}
		}
	}
	return res, nil
}

// contentOf reads the file of v. want is the fingerprint of what it should
// hold: the one v is catalogued with, or, where that is of corrupted content
// (found in place of was), the one of was the file holds again ("" if none:
// it is still corrupted). got is the fingerprint of what it holds: want, or
// else that of its whole content, as the index would catalogue it.
func contentOf(v store.ToVerify, was []string) (got, want string, err error) {
	if got, err = fingerprintOf(v.Path, v.Size, v.Fingerprint); err != nil {
		return "", "", err
	}
	if !v.Rot {
		if got != v.Fingerprint && len(v.Fingerprint) == 24 {
			got, err = fingerprintOf(v.Path, v.Size, "")
		}
		return got, v.Fingerprint, err
	}
	for _, w := range was {
		g := got
		if len(w) == 24 {
			if g, err = fingerprintOf(v.Path, v.Size, w); err != nil {
				return "", "", err
			}
		}
		if g == w {
			return w, w, nil
		}
	}
	return got, "", nil
}

// Accept is the owner's word that the photo at path, found corrupted, holds
// what they want (changed on purpose, its date kept). It is refused unless
// the file holds what the photo is catalogued with now (indexed again since
// it changed); the photo is then checked against that from here on.
func Accept(st *store.Store, path string) error {
	k, err := st.Lookup(path)
	if err != nil {
		return err
	}
	if k == nil {
		return fmt.Errorf("%s is not catalogued", path)
	}
	ph, err := st.Photo(k.ID)
	if err != nil {
		return err
	}
	if at, ok, err := st.FixityOf(k.ID); err != nil {
		return err
	} else if at == 0 || ok {
		return fmt.Errorf("%s is not recorded as corrupted", path)
	}
	same := func() error {
		fi, err := os.Stat(path)
		if err != nil {
			return err
		}
		if !fi.Mode().IsRegular() || fi.Size() != ph.Size || fi.ModTime().Unix() != ph.MTime {
			return fmt.Errorf("%s has changed since it was indexed (its size or date): the next index reads it, and it is checked anew", path)
		}
		return nil
	}
	if err := same(); err != nil {
		return err
	}
	got, err := fingerprintOf(path, ph.Size, ph.Fingerprint)
	if err != nil {
		return err
	}
	if err := same(); err != nil {
		return err
	}
	if got != ph.Fingerprint {
		return fmt.Errorf("%s is still catalogued with the content it had before: index its folder again first (archivis index --force %s), then accept it", path, store.ParentDir(path))
	}
	return st.AcceptFixity(k.ID, ph.Fingerprint)
}

// fingerprintOf is fingerprintLike (a variable so tests can change the file
// while it is read).
var fingerprintOf = fingerprintLike

// fingerprintLike is the file's fingerprint of the kind want is (whole
// content, or the earlier size-and-edges kind).
func fingerprintLike(path string, size int64, want string) (string, error) {
	if len(want) == 24 {
		return LegacyFingerprint(path, size)
	}
	return Fingerprint(path, size)
}

// absentDir reports whether the folder holding path is not there; once
// found so, the folder (and those below it) are skipped for the run.
func absentDir(path string, absent map[string]bool) bool {
	for d := store.ParentDir(path); d != ""; d = store.ParentDir(d) {
		if v, seen := absent[d]; seen {
			return v
		}
		if d == "/" {
			break
		}
	}
	dir := store.ParentDir(path)
	_, err := os.Stat(dir)
	gone := err != nil && os.IsNotExist(err)
	absent[dir] = gone
	return gone
}
