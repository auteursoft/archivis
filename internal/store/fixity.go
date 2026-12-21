package store

import (
	"strings"
	"time"
)

// Fixity: archivis verify reads photos' files again and compares their
// content with the fingerprint they were catalogued with. A file whose size
// and date are unchanged but whose content differs has been corrupted on
// disk (or altered without its date changing): only a backup can bring it
// back, and it should be known before the backup ages out.

// ToVerify is a photo to check, with its place in the queue (Key: when it
// was last checked with its content, or tried and could not be, whichever
// is later; 0 for never; then ID).
type ToVerify struct {
	ID          int64
	Path        string
	Size, MTime int64
	Fingerprint string
	Key         int64
}

// VerifyQueue lists up to limit photos to check (below dir, if given) that
// were last checked before the time before (a run's start: those it has
// checked are not listed again), after the place after (the last one of
// the previous batch; the zero value for the start): those never checked
// with their current content (nor tried) first, then those checked or
// tried longest ago. A photo that can't be checked (on a drive not
// mounted, say) is tried and goes to the end, so it doesn't hold every run.
func (s *Store) VerifyQueue(dir string, before int64, after ToVerify, limit int) ([]ToVerify, error) {
	const key = `MAX(CASE WHEN x.fingerprint = p.fingerprint THEN x.checked_at ELSE 0 END,
		CASE WHEN t.fingerprint = p.fingerprint THEN t.tried_at ELSE 0 END)`
	where, args := []string{"(" + key + ", p.id) > (?, ?)", key + " < ?"}, []any{after.Key, after.ID, before}
	if dir != "" {
		var parts []string
		for _, r := range dirRanges(dir) {
			parts = append(parts, "(p.path >= ? AND p.path < ?)")
			args = append(args, r[0], r[1])
		}
		where = append(where, "("+strings.Join(parts, " OR ")+")")
	}
	rows, err := s.DB.Query(`SELECT p.id, p.path, p.size, p.mtime, p.fingerprint, `+key+` FROM photos p
		LEFT JOIN fixity x ON x.photo_id = p.id LEFT JOIN fixity_tries t ON t.photo_id = p.id
		WHERE `+strings.Join(where, " AND ")+`
		ORDER BY `+key+`, p.id LIMIT ?`, append(args, limit)...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []ToVerify
	for rows.Next() {
		var v ToVerify
		if err := rows.Scan(&v.ID, &v.Path, &v.Size, &v.MTime, &v.Fingerprint, &v.Key); err != nil {
			return nil, err
		}
		out = append(out, v)
	}
	return out, rows.Err()
}

// RecordFixity records a check of the photo id, catalogued with
// fingerprint: its content matched (got "") or did not (got: what it is
// now).
func (s *Store) RecordFixity(id int64, fingerprint, got string) error {
	_, err := s.DB.Exec(`INSERT OR REPLACE INTO fixity (photo_id, fingerprint, checked_at, ok, got) SELECT id, ?, ?, ?, ? FROM photos WHERE id = ?`,
		fingerprint, time.Now().Unix(), got == "", got, id)
	return err
}

// TriedFixity records that verify tried the photo id and could not check it
// (not there, edited since, unreadable): it stays unchecked, and goes to the
// end of the queue while it is catalogued with the content it has now
// (indexed again with new content, that is never checked, and goes first).
func (s *Store) TriedFixity(id int64) error {
	_, err := s.DB.Exec(`INSERT OR REPLACE INTO fixity_tries (photo_id, tried_at, fingerprint) SELECT id, ?, fingerprint FROM photos WHERE id = ?`, time.Now().Unix(), id)
	return err
}

// FixityOf is a photo's last check: when, and whether its content matched
// (checked 0: never checked with its current content).
func (s *Store) FixityOf(id int64) (checked int64, ok bool, err error) {
	err = s.DB.QueryRow(`SELECT x.checked_at, x.ok FROM fixity x JOIN photos p ON p.id = x.photo_id
		WHERE x.photo_id = ? AND x.fingerprint = p.fingerprint`, id).Scan(&checked, &ok)
	if err != nil && strings.Contains(err.Error(), "no rows") {
		return 0, false, nil
	}
	return checked, ok, err
}

// FixityFailure is a photo whose content no longer matches.
type FixityFailure struct {
	ID        int64
	Path      string
	CheckedAt int64
}

// FixityFailures lists the photos whose last check found their content
// changed (with size and date as catalogued).
func (s *Store) FixityFailures(limit int) ([]FixityFailure, error) {
	return s.FixityFailuresUnder("", limit)
}

// FixityFailuresUnder is FixityFailures of the photos below dir ("" for
// all): chosen below it before the limit, not among the latest of all.
func (s *Store) FixityFailuresUnder(dir string, limit int) ([]FixityFailure, error) {
	where, args := "", []any{}
	if dir != "" {
		var parts []string
		for _, r := range dirRanges(dir) {
			parts = append(parts, "(p.path >= ? AND p.path < ?)")
			args = append(args, r[0], r[1])
		}
		where = " AND (" + strings.Join(parts, " OR ") + ")"
	}
	rows, err := s.DB.Query(`SELECT p.id, p.path, x.checked_at FROM fixity x JOIN photos p ON p.id = x.photo_id
		WHERE x.ok = 0 AND x.fingerprint = p.fingerprint`+where+` ORDER BY x.checked_at DESC, p.id LIMIT ?`, append(args, limit)...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []FixityFailure
	for rows.Next() {
		var f FixityFailure
		if err := rows.Scan(&f.ID, &f.Path, &f.CheckedAt); err != nil {
			return nil, err
		}
		out = append(out, f)
	}
	return out, rows.Err()
}

// FixityStatus is how much of the catalogue (below a folder) has been
// checked.
type FixityStatus struct {
	Photos   int   // catalogued
	Checked  int   // checked with their current content
	Since    int64 // the oldest of those checks (0: none)
	Failed   int   // whose content no longer matches
	OneCopy  int   // with no other copy of their content catalogued (as CopiesOf)
	Checked7 int   // checked in the last 7 days
}

// FixityStatusOf counts photos below dir ("" for all).
func (s *Store) FixityStatusOf(dir string) (FixityStatus, error) {
	var st FixityStatus
	where, args := "", []any{time.Now().Add(-7 * 24 * time.Hour).Unix()}
	if dir != "" {
		var parts []string
		for _, r := range dirRanges(dir) {
			parts = append(parts, "(p.path >= ? AND p.path < ?)")
			args = append(args, r[0], r[1])
		}
		where = "WHERE " + strings.Join(parts, " OR ")
	}
	err := s.DB.QueryRow(`SELECT COUNT(*),
		COALESCE(SUM(x.fingerprint = p.fingerprint), 0),
		COALESCE(MIN(CASE WHEN x.fingerprint = p.fingerprint THEN x.checked_at END), 0),
		COALESCE(SUM(x.fingerprint = p.fingerprint AND x.ok = 0), 0),
		COALESCE(SUM(length(p.fingerprint) != 32 OR NOT EXISTS (SELECT 1 FROM photos q WHERE q.fingerprint = p.fingerprint AND q.id != p.id)), 0),
		COALESCE(SUM(x.fingerprint = p.fingerprint AND x.checked_at >= ?1), 0)
		FROM photos p LEFT JOIN fixity x ON x.photo_id = p.id `+where, args...).
		Scan(&st.Photos, &st.Checked, &st.Since, &st.Failed, &st.OneCopy, &st.Checked7)
	return st, err
}

// CopiesOf lists the other photos with the same content as the photo id:
// by a whole-content fingerprint (an old size-and-edges one, 24 digits,
// can be shared by other pictures, so shows no copy).
func (s *Store) CopiesOf(id int64) ([]string, error) {
	return s.strings(`SELECT q.path FROM photos p JOIN photos q ON q.fingerprint = p.fingerprint AND q.id != p.id
		WHERE p.id = ? AND length(p.fingerprint) = 32 ORDER BY q.path`, id)
}
