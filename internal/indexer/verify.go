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
// bring it back.

// VerifyOptions say what Verify checks.
type VerifyOptions struct {
	Dir      string    // only below this folder ("" for all)
	Limit    int       // at most this many photos (0: all)
	Deadline time.Time // stop starting new checks after this (zero: none)
	Progress io.Writer // a line per failure, and progress; may be nil
}

// VerifyProblem is a photo a check found wrong.
type VerifyProblem struct{ Path, Why string }

// VerifyResult says what Verify found.
type VerifyResult struct {
	Checked, OK int
	Corrupt     []VerifyProblem // content changed with size and date as catalogued
	Changed     int             // edited since indexed (the next index reads them)
	Missing     int             // not there (deleted, or a drive not mounted)
	Unreadable  []VerifyProblem
}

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
	for done := 0; done < limit; {
		batch, err := st.VerifyQueue(o.Dir, start, after, min(500, limit-done))
		if err != nil {
			return res, err
		}
		if len(batch) == 0 {
			break
		}
		after = batch[len(batch)-1]
		for _, v := range batch {
			if ctx.Err() != nil || (!o.Deadline.IsZero() && time.Now().After(o.Deadline)) {
				return res, ctx.Err()
			}
			done++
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
			ok := false
			var got string
			if absentDir(v.Path, absent) {
				res.Missing++
			} else if _, ok = same(); ok {
				var err error
				got, err = fingerprintOf(v.Path, v.Size, v.Fingerprint)
				if err != nil {
					res.Unreadable = append(res.Unreadable, VerifyProblem{v.Path, err.Error()})
					ok = false
				} else {
					_, ok = same()
				}
			}
			if !ok {
				if err := st.TriedFixity(v.ID); err != nil {
					return res, err
				}
				continue
			}
			res.Checked++
			if got == v.Fingerprint {
				res.OK++
				got = ""
			} else {
				res.Corrupt = append(res.Corrupt, VerifyProblem{v.Path, "its content is not what was catalogued, though its size and date are: restore it from a backup"})
				logf("CORRUPT: %s\n", v.Path)
			}
			if err := st.RecordFixity(v.ID, v.Fingerprint, got); err != nil {
				return res, err
			}
		}
	}
	return res, nil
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
