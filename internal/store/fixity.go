package store

import (
	"database/sql"
	"errors"
	"strings"
	"time"
)

// Fixity: archivis verify reads photos' files again and compares their
// content with the fingerprint they were catalogued with. A file whose size
// and date are unchanged but whose content differs has been corrupted on
// disk (or altered without its date changing): only a backup can bring it
// back, and it should be known before the backup ages out.
//
// A failure stays when the index reads the corrupted file again (forced, its
// date touched, its folder renamed) and catalogues the photo with the
// fingerprint of what the file holds now: content found in place of what was
// catalogued is remembered apart from the photo's check (fixity_rot), with
// the file it was found in (its photo's record, its name and its date),
// and that file's photo is failed until a check finds the content first
// catalogued again (restored from a backup), or its owner accepts it. It
// is the file that is marked, not the content: another photo properly
// catalogued with the same content is not a failure, whatever its date.

// How a photo p stands, in SQL, where its own check is joined as x (LEFT
// JOIN fixity x ON x.photo_id = p.id).
const (
	// r, of fixity_rot, is about p's file. Its content was found in place
	// of what p's own check x was of, by a check of p (or one from before
	// the record was kept): the file catalogued again as it is, forced or
	// its date touched. Or it was found in a file of p's name and date
	// (rotSameFile), by a check of p, or of a record that is no longer
	// that file's (the folder renamed, the file catalogued anew), or from
	// before the record was kept. A marker whose own record is still
	// there is about that record's photo alone.
	rotOfP = `r.got = p.fingerprint AND (
		(r.fingerprint = x.fingerprint AND r.photo_id IN (0, p.id))
		OR (` + rotSameFile + ` AND (r.photo_id IN (0, p.id) OR NOT EXISTS (
			SELECT 1 FROM photos rp WHERE rp.id = r.photo_id AND (r.name = '' OR ` + rotNameOfRP + `)))))`
	// r was found in a file with p's date and name (0 and '': in rows kept
	// before these were, any)
	rotSameFile = `(r.mtime = p.mtime OR r.mtime = 0) AND (r.name = '' OR ` + rotNameOfP + `)`
	// r.name is the name of p's (rp's) file: what follows the last
	// separator of its path, either kind (see rotName)
	rotNameOfP  = `substr(p.path, -length(r.name) - 1) IN ('/' || r.name, char(92) || r.name)`
	rotNameOfRP = `substr(rp.path, -length(r.name) - 1) IN ('/' || r.name, char(92) || r.name)`
	// p is catalogued with content found, in its file, in place of what
	// was catalogued
	fixityRot = `EXISTS (SELECT 1 FROM fixity_rot r WHERE ` + rotOfP + `)`
	// x is a check of the content p should have: what p is catalogued
	// with, or, where that was found in place of other content in p's own
	// file (rotOfP: another file's marker says nothing of p), that
	fixityMine = `(x.fingerprint = p.fingerprint OR EXISTS (SELECT 1 FROM fixity_rot r WHERE r.fingerprint = x.fingerprint AND ` + rotOfP + `))`
	// p's content was checked, and failed (a check of its own decides)
	fixityChecked = `(` + fixityMine + ` OR ` + fixityRot + `)`
	fixityFailed  = `(CASE WHEN ` + fixityMine + ` THEN x.ok = 0 ELSE ` + fixityRot + ` END)`
	// the check that passed compared size and edges only: p is catalogued
	// with the earlier fingerprint (24 digits), which is of no more
	fixityEdges = `COALESCE(` + fixityMine + ` AND x.ok AND length(x.fingerprint) = 24, 0)`
	// the check that failed could not read the file (it found no other
	// content): no check of its content either
	fixityUnread = `COALESCE(` + fixityMine + ` AND x.ok = 0 AND x.error != '', 0)`
	// when (NULL: never)
	fixityAt = `(CASE WHEN ` + fixityMine + ` THEN x.checked_at ELSE (SELECT MIN(r.found_at) FROM fixity_rot r WHERE ` + rotOfP + `) END)`
)

// rotName is the name a file is marked by (fixity_rot.name): what follows
// the last separator of its path, of either kind, on any system (so that
// the catalogue's SQL can tell it the same way).
func rotName(path string) string {
	return path[strings.LastIndexAny(path, `/\`)+1:]
}

// noteRot remembers that got was found in place of fingerprint in the file
// of the photo id, catalogued at path with the date mtime.
func noteRot(tx *sql.Tx, got, fingerprint string, at int64, id int64, path string, mtime int64) error {
	_, err := tx.Exec(`INSERT OR IGNORE INTO fixity_rot (got, fingerprint, found_at, mtime, name, photo_id) VALUES (?, ?, ?, ?, ?, ?)`,
		got, fingerprint, at, mtime, rotName(path), id)
	return err
}

// NoteRot remembers that the content got (a whole-content fingerprint) was
// found in the file at path, dated mtime, in place of fingerprint, what its
// photo was catalogued with: found otherwise than by a check, as when a
// relocated collection's file is not the photo relocated there. That file
// has no record yet, so it is marked by its name and date alone: the photo
// it is catalogued as, with got, is a failure until it is accepted, or a
// check finds fingerprint in it again. Nothing is noted of a got that is
// not of whole content.
func (s *Store) NoteRot(got, fingerprint, path string, mtime int64) error {
	if len(got) != 32 || got == fingerprint || fingerprint == "" {
		return nil
	}
	tx, err := s.DB.Begin()
	if err != nil {
		return err
	}
	defer tx.Rollback()
	if err := noteRot(tx, got, fingerprint, time.Now().Unix(), 0, path, mtime); err != nil {
		return err
	}
	return tx.Commit()
}

// A failed check that found other content, of a photo with no marker that
// is its own: none made for its record, and none from before records were
// kept (which stands for any file). Another photo's marker for the same
// two contents is not this one's. fixityCarry gives each such photo its
// marker, as far as the check tells: its record, and its date as catalogued.
const (
	fixityUncarried = ` FROM fixity x WHERE x.ok = 0 AND length(x.got) = 32 AND x.got != x.fingerprint
		AND NOT EXISTS (SELECT 1 FROM fixity_rot r WHERE r.got = x.got AND r.fingerprint = x.fingerprint AND r.photo_id IN (0, x.photo_id))`
	fixityCarry = `INSERT OR IGNORE INTO fixity_rot (got, fingerprint, found_at, mtime, photo_id)
		SELECT x.got, x.fingerprint, x.checked_at, COALESCE((SELECT p.mtime FROM photos p WHERE p.id = x.photo_id), 0), x.photo_id` + fixityUncarried
)

// ToVerify is a photo to check, with its place in the queue (Key: when it
// was last checked with its content, or tried and could not be, whichever
// is later; 0 for never, and for one whose check failed; then ID).
type ToVerify struct {
	ID          int64
	Path        string
	Size, MTime int64
	Fingerprint string
	Key         int64
	// Rot: it is catalogued with content found in place of what was
	// catalogued (RotOf says what), and has not been accepted so: reading
	// that content again is no check that passed
	Rot bool
}

// VerifyQueue lists up to limit photos to check (below dir, if given) that
// were last checked before the time before (a run's start: those it has
// checked are not listed again), after the place after (the last one of
// the previous batch; the zero value for the start): those never checked
// with their current content (nor tried) first, and with them those whose
// check failed (in every run: one restored from a backup is cleared by the
// next, not a whole round later), then those checked or tried longest ago.
// A photo that can't be checked (on a drive not mounted, say) is tried and
// goes to the end, so it doesn't hold every run.
func (s *Store) VerifyQueue(dir string, before int64, after ToVerify, limit int) ([]ToVerify, error) {
	const key = `(CASE WHEN ` + fixityFailed + ` THEN 0 ELSE MAX(CASE WHEN ` + fixityMine + ` THEN x.checked_at ELSE 0 END,
		CASE WHEN t.fingerprint = p.fingerprint THEN t.tried_at ELSE 0 END) END)`
	const rot = fixityRot + ` AND NOT COALESCE(x.fingerprint = p.fingerprint AND x.ok, 0)`
	where, args := []string{"(" + key + ", p.id) > (?, ?)", key + " < ?"}, []any{after.Key, after.ID, before}
	if dir != "" {
		var parts []string
		for _, r := range dirRanges(dir) {
			parts = append(parts, "(p.path >= ? AND p.path < ?)")
			args = append(args, r[0], r[1])
		}
		where = append(where, "("+strings.Join(parts, " OR ")+")")
	}
	rows, err := s.DB.Query(`SELECT p.id, p.path, p.size, p.mtime, p.fingerprint, `+key+`, `+rot+` FROM photos p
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
		if err := rows.Scan(&v.ID, &v.Path, &v.Size, &v.MTime, &v.Fingerprint, &v.Key, &v.Rot); err != nil {
			return nil, err
		}
		out = append(out, v)
	}
	return out, rows.Err()
}

// RecordFixity records a check of the photo id, which should have the
// content fingerprint (what it is catalogued with, or what it was first
// catalogued with where the catalogue now holds corrupted content): it
// matched (got "") or did not (got: the whole-content fingerprint of what
// the file holds now, which is remembered as found in place of it).
func (s *Store) RecordFixity(id int64, fingerprint, got string) error {
	tx, err := s.DB.Begin()
	if err != nil {
		return err
	}
	defer tx.Rollback()
	now := time.Now().Unix()
	if _, err := tx.Exec(`INSERT OR REPLACE INTO fixity (photo_id, fingerprint, checked_at, ok, got) SELECT id, ?, ?, ?, ? FROM photos WHERE id = ?`,
		fingerprint, now, got == "", got, id); err != nil {
		return err
	}
	if len(got) == 32 && got != fingerprint {
		// of the photo's file, as catalogued
		var path string
		var mtime int64
		switch err := tx.QueryRow(`SELECT path, mtime FROM photos WHERE id = ?`, id).Scan(&path, &mtime); {
		case errors.Is(err, sql.ErrNoRows):
		case err != nil:
			return err
		default:
			if err := noteRot(tx, got, fingerprint, now, id, path, mtime); err != nil {
				return err
			}
		}
	}
	return tx.Commit()
}

// RecordUnreadable records a check of the photo id, catalogued with
// fingerprint, that could not read its file though it was there with its
// size and date as catalogued (why: the error): a failure of its own kind.
func (s *Store) RecordUnreadable(id int64, fingerprint, why string) error {
	if why == "" {
		why = "it can't be read"
	}
	_, err := s.DB.Exec(`INSERT OR REPLACE INTO fixity (photo_id, fingerprint, checked_at, ok, got, error) SELECT id, ?, ?, 0, '', ? FROM photos WHERE id = ?`,
		fingerprint, time.Now().Unix(), why, id)
	return err
}

// asListed is the condition under which a photo is still catalogued as
// v was listed for a check (VerifyQueue): the same record, at the same
// path, with the same size, date and content. Its arguments: asListedArgs.
const asListed = `id = ? AND path = ? AND size = ? AND mtime = ? AND fingerprint = ?`

func (v ToVerify) asListedArgs() []any {
	return []any{v.ID, v.Path, v.Size, v.MTime, v.Fingerprint}
}

// RecordChecked is RecordFixity for a check verify made of v's file, which
// may have taken a while, with an index running meanwhile: the result is
// recorded only while the photo is still catalogued as v was listed (still:
// whether it was). One indexed again or moved since gets nothing from a
// read of what it was, and is checked as it is now by a later run. What was
// found in place of the content (got) is remembered either way: a photo
// catalogued with that meanwhile is the corrupted file indexed again, not a
// check that passed.
func (s *Store) RecordChecked(v ToVerify, fingerprint, got string) (still bool, err error) {
	tx, err := s.DB.Begin()
	if err != nil {
		return false, err
	}
	defer tx.Rollback()
	now := time.Now().Unix()
	r, err := tx.Exec(`INSERT OR REPLACE INTO fixity (photo_id, fingerprint, checked_at, ok, got) SELECT id, ?, ?, ?, ? FROM photos WHERE `+asListed,
		append([]any{fingerprint, now, got == "", got}, v.asListedArgs()...)...)
	if err != nil {
		return false, err
	}
	n, _ := r.RowsAffected()
	if len(got) == 32 && got != fingerprint {
		if err := noteRot(tx, got, fingerprint, now, v.ID, v.Path, v.MTime); err != nil {
			return false, err
		}
	}
	return n > 0, tx.Commit()
}

// RecordUnreadableAs is RecordUnreadable for v, recorded only while the
// photo is still catalogued as v was listed (see RecordChecked).
func (s *Store) RecordUnreadableAs(v ToVerify, why string) (still bool, err error) {
	if why == "" {
		why = "it can't be read"
	}
	r, err := s.DB.Exec(`INSERT OR REPLACE INTO fixity (photo_id, fingerprint, checked_at, ok, got, error) SELECT id, fingerprint, ?, 0, '', ? FROM photos WHERE `+asListed,
		append([]any{time.Now().Unix(), why}, v.asListedArgs()...)...)
	if err != nil {
		return false, err
	}
	n, _ := r.RowsAffected()
	return n > 0, nil
}

// TriedFixityAs is TriedFixity for v, recorded only while the photo is
// still catalogued as v was listed: one indexed again since, with new
// content, is not put to the end of the queue by a try of the old.
func (s *Store) TriedFixityAs(v ToVerify) (still bool, err error) {
	r, err := s.DB.Exec(`INSERT OR REPLACE INTO fixity_tries (photo_id, tried_at, fingerprint) SELECT id, ?, fingerprint FROM photos WHERE `+asListed,
		append([]any{time.Now().Unix()}, v.asListedArgs()...)...)
	if err != nil {
		return false, err
	}
	n, _ := r.RowsAffected()
	return n > 0, nil
}

// rotOfFile, of fixity_rot r, is about the file that was catalogued with
// the date and name given (its arguments: the date, the name, see rotName):
// as rotSameFile, for a file whose record is gone.
const rotOfFile = `r.mtime IN (0, ?) AND r.name IN ('', ?)`

// rotFollows gives the photo p, the deleted photo d catalogued again with
// content a check found in d's file in place of what d was catalogued
// with, that failure as its own: found when it first was, in the file as
// it is now (a drive that keeps dates coarsely gives it back with another
// date). Nothing is noted when no check found it.
func rotFollows(tx *sql.Tx, d *DeletedPhoto, p *Photo) error {
	_, err := tx.Exec(`INSERT OR IGNORE INTO fixity_rot (got, fingerprint, found_at, mtime, name, photo_id)
		SELECT r.got, r.fingerprint, MIN(r.found_at), ?, ?, ? FROM fixity_rot r
		WHERE r.got = ? AND r.fingerprint = ? AND `+rotOfFile+` GROUP BY r.got, r.fingerprint`,
		p.MTime, rotName(p.Path), p.ID, p.Fingerprint, d.Fingerprint, d.MTime, rotName(d.Path))
	return err
}

// RotInFile reports whether a check found the content got in place of
// fingerprint in the file that was catalogued at path with the date mtime:
// the file itself, by its name and date, not the content alone (a marker
// from before these were kept stands for any file).
func (s *Store) RotInFile(got, fingerprint, path string, mtime int64) (bool, error) {
	var is bool
	err := s.DB.QueryRow(`SELECT EXISTS (SELECT 1 FROM fixity_rot r WHERE r.got = ? AND r.fingerprint = ? AND `+rotOfFile+`)`,
		got, fingerprint, mtime, rotName(path)).Scan(&is)
	return is, err
}

// RotOf lists what the content got was found in place of, in any file:
// the fingerprints photos were catalogued with when a check found got in
// their files.
func (s *Store) RotOf(got string) ([]string, error) {
	return s.strings(`SELECT fingerprint FROM fixity_rot WHERE got = ? GROUP BY fingerprint ORDER BY MIN(found_at), fingerprint`, got)
}

// RotOfListed lists what the content v is catalogued with was found in
// place of, in v's own file (see rotOfP): empty for a photo properly
// catalogued with content that was found, in another file, in place of
// that one's.
func (s *Store) RotOfListed(v ToVerify) ([]string, error) {
	return s.strings(`SELECT r.fingerprint FROM photos p LEFT JOIN fixity x ON x.photo_id = p.id JOIN fixity_rot r ON `+rotOfP+`
		WHERE p.id = ? AND p.fingerprint = ? GROUP BY r.fingerprint ORDER BY MIN(r.found_at), r.fingerprint`, v.ID, v.Fingerprint)
}

// RotAgain records that v's file, catalogued with content itself found in
// place of what was catalogued, now holds got: got stands in place of the
// same content, in that file.
func (s *Store) RotAgain(v ToVerify, got string) error {
	if len(got) != 32 {
		return nil
	}
	tx, err := s.DB.Begin()
	if err != nil {
		return err
	}
	defer tx.Rollback()
	// the photo as it is catalogued now, if still with that content
	rows, err := tx.Query(`SELECT DISTINCT p.path, p.mtime, r.fingerprint FROM photos p LEFT JOIN fixity x ON x.photo_id = p.id JOIN fixity_rot r ON `+rotOfP+`
		WHERE p.id = ? AND p.fingerprint = ? AND r.fingerprint != ?`, v.ID, v.Fingerprint, got)
	if err != nil {
		return err
	}
	type was struct {
		path, fingerprint string
		mtime             int64
	}
	var all []was
	for rows.Next() {
		var w was
		if err := rows.Scan(&w.path, &w.mtime, &w.fingerprint); err != nil {
			rows.Close()
			return err
		}
		all = append(all, w)
	}
	if err := rows.Close(); err != nil {
		return err
	}
	now := time.Now().Unix()
	for _, w := range all {
		if err := noteRot(tx, got, w.fingerprint, now, v.ID, w.path, w.mtime); err != nil {
			return err
		}
	}
	return tx.Commit()
}

// ErrNotAsAccepted: the photo is no longer catalogued with the content
// that was to be accepted (the index catalogued it again meanwhile).
var ErrNotAsAccepted = errors.New("the photo is no longer catalogued with the content read: it was indexed again meanwhile, so nothing is accepted (try again)")

// AcceptFixity records that the photo id's owner accepts the content it is
// catalogued with, fingerprint, read again just now: it is checked, and
// that content is no longer held to be corruption of its file (of another
// file found with the same content, it still is). Only while
// the photo is still catalogued with it: else ErrNotAsAccepted, and
// nothing changes.
func (s *Store) AcceptFixity(id int64, fingerprint string) error {
	tx, err := s.DB.Begin()
	if err != nil {
		return err
	}
	defer tx.Rollback()
	var one int
	switch err := tx.QueryRow(`SELECT 1 FROM photos WHERE id = ? AND fingerprint = ?`, id, fingerprint).Scan(&one); {
	case errors.Is(err, sql.ErrNoRows):
		return ErrNotAsAccepted
	case err != nil:
		return err
	}
	// what marks this photo's file, and no other's (before its own check
	// is replaced, which is part of what says so)
	if _, err := tx.Exec(`DELETE FROM fixity_rot WHERE (got, fingerprint, mtime, name, photo_id) IN (
		SELECT r.got, r.fingerprint, r.mtime, r.name, r.photo_id FROM photos p LEFT JOIN fixity x ON x.photo_id = p.id JOIN fixity_rot r ON `+rotOfP+`
		WHERE p.id = ?)`, id); err != nil {
		return err
	}
	if _, err := tx.Exec(`INSERT OR REPLACE INTO fixity (photo_id, fingerprint, checked_at, ok, got) SELECT id, fingerprint, ?, 1, '' FROM photos WHERE id = ? AND fingerprint = ?`,
		time.Now().Unix(), id, fingerprint); err != nil {
		return err
	}
	// a marker from before records were kept stood for every file failed
	// that way, and went with this one: the others, whose own checks still
	// say so, get markers of their own
	if _, err := tx.Exec(fixityCarry); err != nil {
		return err
	}
	return tx.Commit()
}

// TriedFixity records that verify tried the photo id and could not check it
// (not there, edited since, unreadable): it stays unchecked, and goes to the
// end of the queue while it is catalogued with the content it has now
// (indexed again with new content, that is never checked, and goes first).
func (s *Store) TriedFixity(id int64) error {
	_, err := s.DB.Exec(`INSERT OR REPLACE INTO fixity_tries (photo_id, tried_at, fingerprint) SELECT id, ?, fingerprint FROM photos WHERE id = ?`, time.Now().Unix(), id)
	return err
}

// Fixity is what the last check of a photo found.
type Fixity struct {
	At int64 // when (0: never checked with its current content)
	OK bool  // what was compared was as catalogued
	// Edges: only its size and first and last 64 KiB were compared (it is
	// catalogued with the earlier fingerprint, which is of no more): damage
	// elsewhere in the file would not show, so this is no check of its content
	Edges bool
	// Error: the file was there and could not be read (why): a failure,
	// with nothing compared
	Error string
}

// Fixity is the photo id's last check.
func (s *Store) Fixity(id int64) (Fixity, error) {
	var f Fixity
	err := s.DB.QueryRow(`SELECT COALESCE(`+fixityAt+`, 0), COALESCE(`+fixityChecked+` AND NOT `+fixityFailed+`, 0), `+fixityEdges+`,
		CASE WHEN `+fixityUnread+` THEN x.error ELSE '' END
		FROM photos p LEFT JOIN fixity x ON x.photo_id = p.id WHERE p.id = ?`, id).Scan(&f.At, &f.OK, &f.Edges, &f.Error)
	if err != nil && strings.Contains(err.Error(), "no rows") {
		return Fixity{}, nil
	}
	return f, err
}

// FixityOf is a photo's last check: when, and whether what was compared
// matched (checked 0: never checked with its current content). Fixity says
// more.
func (s *Store) FixityOf(id int64) (checked int64, ok bool, err error) {
	f, err := s.Fixity(id)
	return f.At, f.OK, err
}

// FixityFailure is a photo whose content no longer matches, or whose file
// could not be read (Error: why).
type FixityFailure struct {
	ID        int64
	Path      string
	CheckedAt int64
	Error     string
}

// FixityFailures lists the photos whose last check found their content
// changed (with size and date as catalogued), or could not read them.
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
	rows, err := s.DB.Query(`SELECT p.id, p.path, `+fixityAt+`, CASE WHEN `+fixityUnread+` THEN x.error ELSE '' END FROM photos p LEFT JOIN fixity x ON x.photo_id = p.id
		WHERE `+fixityFailed+where+` ORDER BY 3 DESC, p.id LIMIT ?`, append(args, limit)...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []FixityFailure
	for rows.Next() {
		var f FixityFailure
		if err := rows.Scan(&f.ID, &f.Path, &f.CheckedAt, &f.Error); err != nil {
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
	Edges    int   // compared by size and edges only (Fixity.Edges): not in Checked
	Since    int64 // the oldest of those checks (0: none)
	Failed   int   // whose content no longer matches
	Unread   int   // whose file was there and could not be read: not in Checked or Failed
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
		COALESCE(SUM(`+fixityChecked+` AND NOT `+fixityEdges+` AND NOT `+fixityUnread+`), 0),
		COALESCE(SUM(`+fixityEdges+`), 0),
		COALESCE(MIN(CASE WHEN NOT `+fixityEdges+` AND NOT `+fixityUnread+` THEN `+fixityAt+` END), 0),
		COALESCE(SUM(`+fixityFailed+` AND NOT `+fixityUnread+`), 0),
		COALESCE(SUM(`+fixityUnread+`), 0),
		COALESCE(SUM(length(p.fingerprint) != 32 OR NOT EXISTS (SELECT 1 FROM photos q WHERE q.fingerprint = p.fingerprint AND q.id != p.id)), 0),
		COALESCE(SUM(NOT `+fixityEdges+` AND NOT `+fixityUnread+` AND `+fixityAt+` >= ?1), 0)
		FROM photos p LEFT JOIN fixity x ON x.photo_id = p.id `+where, args...).
		Scan(&st.Photos, &st.Checked, &st.Edges, &st.Since, &st.Failed, &st.Unread, &st.OneCopy, &st.Checked7)
	return st, err
}

// CopiesOf lists the other photos with the same content as the photo id:
// by a whole-content fingerprint (an old size-and-edges one, 24 digits,
// can be shared by other pictures, so shows no copy).
func (s *Store) CopiesOf(id int64) ([]string, error) {
	return s.strings(`SELECT q.path FROM photos p JOIN photos q ON q.fingerprint = p.fingerprint AND q.id != p.id
		WHERE p.id = ? AND length(p.fingerprint) = 32 ORDER BY q.path`, id)
}
