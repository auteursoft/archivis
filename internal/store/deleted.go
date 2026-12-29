package store

import (
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"time"
)

// Deleting a photo (flags: moving it to the delete location) takes it out
// of the catalogue, and with it what people gave it. That is kept here, so
// that restoring the file brings it back: the names of faces (with their
// boxes, to find them again, and an admin's decision to keep one as it is
// named), ratings and verdicts (left out of training or not), stars, flags,
// places in sets.

// Given is what people gave a photo.
type Given struct {
	Faces    []GivenFace     `json:"faces,omitempty"`
	Feedback []GivenFeedback `json:"feedback,omitempty"`
	Stars    []GivenStar     `json:"stars,omitempty"`
	Flags    []GivenFlag     `json:"flags,omitempty"`
	Sets     []GivenSet      `json:"sets,omitempty"`
}

// GivenFace is a face named by hand: its box, and the person, who may be
// called otherwise by the time the photo is restored. PersonToken is the
// person's own token, which no other person ever has: it says who it is,
// with PersonID to find them. An id can be given again once its person is
// removed, even within the second, so the id and PersonSince (when the
// person was made) say who only in what was kept before tokens were; and
// in what was kept before those, the name alone does.
type GivenFace struct {
	X1, Y1, X2, Y2 float64
	Person         string
	PersonID       int64  `json:",omitempty"`
	PersonSince    int64  `json:",omitempty"`
	PersonToken    string `json:",omitempty"`
	// an admin looked at the face and kept it as this person (KeepLabel):
	// who, and when (nobody and 0: it was not looked at)
	KeptBy string `json:",omitempty"`
	KeptAt int64  `json:",omitempty"`
}

// kept reports whether the face was kept as the person it is named.
func (gf GivenFace) kept() bool { return gf.KeptBy != "" || gf.KeptAt != 0 }

// GivenFeedback is a judgement of the aesthetic score.
type GivenFeedback struct {
	Rater     string
	Rating    *float64 `json:",omitempty"`
	Verdict   string   `json:",omitempty"`
	Shown     float64
	Models    string `json:",omitempty"`
	CreatedAt int64
	// left out of training by an admin (0: it counts), and by whom
	ExcludedAt int64  `json:",omitempty"`
	ExcludedBy string `json:",omitempty"`
	// the aesthetic profile it was given for ("": the general taste)
	Profile string `json:",omitempty"`
}

// GivenStar is an account's star.
type GivenStar struct{ User, At int64 }

// GivenFlag is an account's flag on the photo when it was deleted, those
// for deletion among them: kept as they were, though a flag for deletion
// does not come back with the photo (restoring it takes that decision
// back, and the next flags apply would delete it again).
type GivenFlag struct {
	User int64
	Flag int
	At   int64
}

// GivenSet is the photo's place in a set: who put it there, and when.
type GivenSet struct{ Set, By, At int64 }

// Empty reports whether nothing was given.
func (g Given) Empty() bool { return len(g.Faces)+len(g.Feedback)+len(g.Stars)+len(g.Sets) == 0 }

// DeletedPhoto is a photo moved to the delete location, with what people
// gave it, and how far a restore of it has got.
type DeletedPhoto struct {
	ID          int64
	Fingerprint string
	Size, MTime int64
	Path        string // where it was catalogued, and goes back to
	DeletedPath string // where it was moved
	Given       Given
	DeletedAt   int64
	Decided     string // who decided it
	// a restore asked for (and by whom), the file moved back, and what
	// was kept put back on it
	RestoreRequestedAt int64
	RestoreRequestedBy string
	MovedBackAt        int64
	RestoredAt         int64
	// named faces not found again when it was catalogued again: they are
	// named once an index of the photo finds them
	NamesPending []GivenFace
	// names not given back, their faces left unnamed: the person was
	// removed after the photo was deleted
	NamesLost []string
	// when its file was first found gone from the delete location (the
	// folder emptied), 0 while it is there: kept KeepDeleted from then
	GoneAt int64
}

// State says where a deleted photo stands, in a word.
func (d DeletedPhoto) State() string {
	switch {
	case d.RestoredAt != 0 && len(d.NamesPending) > 0:
		return "restored, names to come"
	case d.RestoredAt != 0:
		return "restored"
	case d.MovedBackAt != 0:
		return "moved back"
	case d.RestoreRequestedAt != 0:
		return "restore asked"
	}
	return "deleted"
}

// keepDeleted records the photo id, about to be deleted for good from the
// catalogue having been moved to to, with what people gave it.
func keepDeleted(tx *sql.Tx, id int64, back, to, decided string, at int64) error {
	var fp, path string
	var size, mtime int64
	if err := tx.QueryRow(`SELECT fingerprint, size, mtime, path FROM photos WHERE id = ?`, id).Scan(&fp, &size, &mtime, &path); err != nil {
		return err
	}
	from := path
	if back != "" {
		path = back // where a restore puts it, and the index finds it again
	}
	var g Given
	// with the decision to keep it as that person, which goes with the face
	rows, err := tx.Query(`SELECT f.x1, f.y1, f.x2, f.y2, p.name, p.id, p.created_at, p.token, COALESCE(r.by, ''), COALESCE(r.at, 0)
		FROM faces f JOIN people p ON p.id = f.person_id
		LEFT JOIN label_reviews r ON r.face_id = f.id AND r.person_id = f.person_id
		WHERE f.photo_id = ? AND f.person_source = 'manual' ORDER BY f.ordinal`, id)
	if err != nil {
		return err
	}
	if err := eachRow(rows, func() error {
		var f GivenFace
		if err := rows.Scan(&f.X1, &f.Y1, &f.X2, &f.Y2, &f.Person, &f.PersonID, &f.PersonSince, &f.PersonToken, &f.KeptBy, &f.KeptAt); err != nil {
			return err
		}
		g.Faces = append(g.Faces, f)
		return nil
	}); err != nil {
		return err
	}
	// names still to come to it from an earlier delete and restore go on
	// waiting with this record
	rows, err = tx.Query(`SELECT names_pending FROM deleted_photos WHERE restored_photo = ? AND names_pending != '' ORDER BY id`, id)
	if err != nil {
		return err
	}
	if err := eachRow(rows, func() error {
		var pending string
		if err := rows.Scan(&pending); err != nil {
			return err
		}
		var fs []GivenFace
		if err := json.Unmarshal([]byte(pending), &fs); err != nil {
			return err
		}
		g.Faces = append(g.Faces, fs...)
		return nil
	}); err != nil {
		return err
	}
	rows, err = tx.Query(`SELECT rater, rating, COALESCE(verdict, ''), COALESCE(shown, 0), COALESCE(models, ''), created_at,
		excluded_at, excluded_by, profile FROM aesthetic_feedback WHERE photo_id = ? ORDER BY id`, id)
	if err != nil {
		return err
	}
	if err := eachRow(rows, func() error {
		var f GivenFeedback
		var rating sql.NullFloat64
		if err := rows.Scan(&f.Rater, &rating, &f.Verdict, &f.Shown, &f.Models, &f.CreatedAt, &f.ExcludedAt, &f.ExcludedBy, &f.Profile); err != nil {
			return err
		}
		if rating.Valid {
			v := rating.Float64
			f.Rating = &v
		}
		g.Feedback = append(g.Feedback, f)
		return nil
	}); err != nil {
		return err
	}
	rows, err = tx.Query(`SELECT user_id, at FROM stars WHERE photo_id = ? ORDER BY user_id`, id)
	if err != nil {
		return err
	}
	if err := eachRow(rows, func() error {
		var st GivenStar
		if err := rows.Scan(&st.User, &st.At); err != nil {
			return err
		}
		g.Stars = append(g.Stars, st)
		return nil
	}); err != nil {
		return err
	}
	rows, err = tx.Query(`SELECT user_id, flag, at FROM flags WHERE photo_id = ? ORDER BY user_id`, id)
	if err != nil {
		return err
	}
	if err := eachRow(rows, func() error {
		var f GivenFlag
		if err := rows.Scan(&f.User, &f.Flag, &f.At); err != nil {
			return err
		}
		g.Flags = append(g.Flags, f)
		return nil
	}); err != nil {
		return err
	}
	rows, err = tx.Query(`SELECT set_id, added_by, added_at FROM set_photos WHERE photo_id = ? ORDER BY set_id`, id)
	if err != nil {
		return err
	}
	if err := eachRow(rows, func() error {
		var s GivenSet
		if err := rows.Scan(&s.Set, &s.By, &s.At); err != nil {
			return err
		}
		g.Sets = append(g.Sets, s)
		return nil
	}); err != nil {
		return err
	}
	b, err := json.Marshal(g)
	if err != nil {
		return err
	}
	_, err = tx.Exec(`INSERT INTO deleted_photos (fingerprint, size, mtime, path, deleted_path, given, deleted_at, decided, moved_from)
		VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?)`, fp, size, mtime, path, to, string(b), at, decided, from)
	return err
}

const deletedCols = `id, fingerprint, size, mtime, path, deleted_path, given, deleted_at, decided,
	restore_requested_at, restore_requested_by, moved_back_at, restored_at, gone_at, names_pending, names_lost`

func scanDeleted(sc interface{ Scan(...any) error }) (*DeletedPhoto, error) {
	var d DeletedPhoto
	var given, pending, lost string
	if err := sc.Scan(&d.ID, &d.Fingerprint, &d.Size, &d.MTime, &d.Path, &d.DeletedPath, &given, &d.DeletedAt, &d.Decided,
		&d.RestoreRequestedAt, &d.RestoreRequestedBy, &d.MovedBackAt, &d.RestoredAt, &d.GoneAt, &pending, &lost); err != nil {
		return nil, err
	}
	if lost != "" {
		if err := json.Unmarshal([]byte(lost), &d.NamesLost); err != nil {
			return nil, fmt.Errorf("deleted photo %d: %w", d.ID, err)
		}
	}
	if err := json.Unmarshal([]byte(given), &d.Given); err != nil {
		return nil, fmt.Errorf("deleted photo %d: %w", d.ID, err)
	}
	if pending != "" {
		if err := json.Unmarshal([]byte(pending), &d.NamesPending); err != nil {
			return nil, fmt.Errorf("deleted photo %d: %w", d.ID, err)
		}
	}
	return &d, nil
}

// deletedReturning is the deleted photo p is, coming back (nil if none):
// at its old path with its size and date (moved back as a restore does),
// or anywhere with its content (copied back by hand), which only a
// whole-content fingerprint shows (an old size-and-edges one, 24 digits,
// can be shared by other pictures). Elsewhere than at its old path, content
// tells only while nothing else says where the photo is: not while a
// restore of it is asked for or its file was moved back (it is expected at
// its path, and another copy must not use the restore up), and not while
// an identical photo is catalogued (one more copy of that is not the
// deleted one coming back). At its old path, when both have a
// whole-content fingerprint, they must match too: another file of the same
// size and date put there is not it. But the content a check found in the
// photo's own file before it was deleted, corrupted (fixity_rot), is it,
// whatever date the file has now: it is restored as the file it is. Of
// several (identical photos, each
// deleted), the one deleted from this path comes first, and one moved back
// before one that was not: another's record is only like it, and its file
// is still deleted. Then the latest deleted.
func deletedReturning(tx *sql.Tx, p *Photo) (*DeletedPhoto, error) {
	d, err := scanDeleted(tx.QueryRow(`SELECT `+deletedCols+` FROM deleted_photos
		WHERE restored_at = 0 AND (
			(path = ? AND size = ? AND (
				(mtime = ? AND (fingerprint = ? OR length(fingerprint) != 32 OR length(?) != 32))
				OR EXISTS (SELECT 1 FROM fixity_rot r WHERE r.got = ? AND r.fingerprint = deleted_photos.fingerprint
					AND r.mtime IN (0, deleted_photos.mtime) AND r.name IN ('', ?))))
			OR (fingerprint = ? AND length(?) = 32 AND (path = ? OR (restore_requested_at = 0 AND moved_back_at = 0
				AND NOT EXISTS (SELECT 1 FROM photos WHERE fingerprint = ?)))))
		ORDER BY path = ? DESC, moved_back_at > 0 DESC, deleted_at DESC, id DESC LIMIT 1`,
		p.Path, p.Size, p.MTime, p.Fingerprint, p.Fingerprint, p.Fingerprint, rotName(p.Path),
		p.Fingerprint, p.Fingerprint, p.Path, p.Fingerprint, p.Path))
	if errors.Is(err, sql.ErrNoRows) {
		return nil, nil
	}
	return d, err
}

// deletedPathsFirst is a batch to catalogue in the order to take it in:
// the results at a path a photo was deleted from, not restored yet, before
// the others. A deleted photo is known anywhere by its content, so a copy
// of it elsewhere, catalogued before the file put back at its path, would
// be given what was kept and leave that file with nothing; index workers
// finish in any order. The batch handed in is left as it is.
func deletedPathsFirst(tx *sql.Tx, results []*Result) ([]*Result, error) {
	var any bool
	if len(results) < 2 {
		return results, nil
	}
	if err := tx.QueryRow(`SELECT EXISTS (SELECT 1 FROM deleted_photos WHERE restored_at = 0)`).Scan(&any); err != nil || !any {
		return results, err
	}
	at, err := tx.Prepare(`SELECT EXISTS (SELECT 1 FROM deleted_photos WHERE restored_at = 0 AND path = ?)`)
	if err != nil {
		return nil, err
	}
	defer at.Close()
	first, rest := make([]*Result, 0, len(results)), make([]*Result, 0, len(results))
	for _, r := range results {
		var own bool
		if err := at.QueryRow(r.Photo.Path).Scan(&own); err != nil {
			return nil, err
		}
		if own {
			first = append(first, r)
		} else {
			rest = append(rest, r)
		}
	}
	return append(first, rest...), nil
}

// nameFaces gives the faces found again (by their boxes) the names they
// had: a face of the new analysis overlapping a named one by more than half
// takes its name, by hand. It returns the named faces not found again,
// whose names are still to come (namePending). A face someone has named by
// hand since keeps that name, and the one kept for it is let go. A name
// goes to its person as they are now, renamed or not; nobody is made: the
// names of people removed since are returned as lost, their faces left
// unnamed. A face named here that an admin had kept as that person
// (KeepLabel) is kept still: kept returns those decisions by the faces'
// place in faces, for Save to write once the faces have their rows
// (preserveLabels). A decision goes with its name only: a name that waits,
// is lost or is let go takes it along.
func (g Given) nameFaces(tx *sql.Tx, faces []Face) (unnamed []GivenFace, kept map[int]labelReview, lost []string, err error) {
	mine := map[int]bool{} // faces named here
	kept = map[int]labelReview{}
	for _, gf := range g.Faces {
		id, err := gf.person(tx)
		if err != nil {
			return nil, nil, nil, err
		}
		if id == 0 {
			lost = append(lost, gf.Person)
			continue
		}
		o := Face{X1: gf.X1, Y1: gf.Y1, X2: gf.X2, Y2: gf.Y2}
		best, bestIoU := -1, 0.5
		for i := range faces {
			if v := iou(&o, &faces[i]); v > bestIoU {
				best, bestIoU = i, v
			}
		}
		if best < 0 || mine[best] {
			unnamed = append(unnamed, gf) // not found, or its face took another of these names
			continue
		}
		if faces[best].PersonID.Valid && faces[best].PersonSource.String == "manual" {
			continue
		}
		faces[best].PersonID = sql.NullInt64{Int64: id, Valid: true}
		faces[best].PersonSource = sql.NullString{String: "manual", Valid: true}
		faces[best].PersonSim = sql.NullFloat64{}
		mine[best] = true
		if gf.kept() {
			kept[best] = labelReview{gf.KeptBy, gf.KeptAt}
		}
	}
	return unnamed, kept, lost, nil
}

// namePending names the faces of the photo id, analysed again, that were
// named by hand before it was deleted and not found when it came back
// (waits lists what is still to come to a photo). What is still not found
// goes on waiting. It returns the decisions to keep the faces it named as
// they are named, and the names lost (nameFaces).
func namePending(tx *sql.Tx, waits *sql.Stmt, id int64, faces []Face) (kept map[int]labelReview, lost []string, err error) {
	rows, err := waits.Query(id)
	if err != nil {
		return nil, nil, err
	}
	pending := map[int64]string{}
	if err := eachRow(rows, func() error {
		var did int64
		var names string
		if err := rows.Scan(&did, &names); err != nil {
			return err
		}
		pending[did] = names
		return nil
	}); err != nil {
		return nil, nil, err
	}
	kept = map[int]labelReview{}
	for did, names := range pending {
		var g Given
		if err := json.Unmarshal([]byte(names), &g.Faces); err != nil {
			return nil, nil, fmt.Errorf("deleted photo %d: %w", did, err)
		}
		unnamed, k, gone, err := g.nameFaces(tx, faces)
		if err != nil {
			return nil, nil, err
		}
		if err := setNamesPending(tx, did, id, unnamed); err != nil {
			return nil, nil, err
		}
		if err := addNamesLost(tx, did, gone); err != nil {
			return nil, nil, err
		}
		maps.Copy(kept, k) // each names faces no other has named
		lost = append(lost, gone...)
	}
	return kept, lost, nil
}

// addNamesLost adds to the names the deleted photo did was not given back,
// their people having been removed.
func addNamesLost(tx *sql.Tx, did int64, lost []string) error {
	if len(lost) == 0 {
		return nil
	}
	var was string
	if err := tx.QueryRow(`SELECT names_lost FROM deleted_photos WHERE id = ?`, did).Scan(&was); err != nil {
		return err
	}
	var all []string
	if was != "" {
		if err := json.Unmarshal([]byte(was), &all); err != nil {
			return fmt.Errorf("deleted photo %d: %w", did, err)
		}
	}
	b, err := json.Marshal(append(all, lost...))
	if err != nil {
		return err
	}
	_, err = tx.Exec(`UPDATE deleted_photos SET names_lost = ? WHERE id = ?`, string(b), did)
	return err
}

// setNamesPending records the named faces of the deleted photo did still
// to come to the photo it was restored as (none: nothing waits any more).
func setNamesPending(tx *sql.Tx, did, photo int64, unnamed []GivenFace) error {
	names := ""
	if len(unnamed) > 0 {
		b, err := json.Marshal(unnamed)
		if err != nil {
			return err
		}
		names = string(b)
	} else {
		photo = 0
	}
	_, err := tx.Exec(`UPDATE deleted_photos SET names_pending = ?, restored_photo = ? WHERE id = ?`, names, photo, did)
	return err
}

// person is the id of the person the face was named, as they are now: the
// one with the token kept, whatever they are called; for a face kept
// before people had tokens, the one with the id kept, made when that one
// was; for a name kept without an id, the one called that. 0 if there is
// none: removed, merged into another, or (without an id) renamed.
func (gf GivenFace) person(tx *sql.Tx) (int64, error) {
	var id int64
	var err error
	switch {
	case gf.PersonToken != "":
		err = tx.QueryRow(`SELECT id FROM people WHERE id = ? AND token = ?`, gf.PersonID, gf.PersonToken).Scan(&id)
	case gf.PersonID != 0:
		err = tx.QueryRow(`SELECT id FROM people WHERE id = ? AND created_at = ?`, gf.PersonID, gf.PersonSince).Scan(&id)
	default:
		err = tx.QueryRow(`SELECT id FROM people WHERE name = ?`, gf.Person).Scan(&id)
	}
	if errors.Is(err, sql.ErrNoRows) {
		return 0, nil
	}
	return id, err
}

// restoreOnto gives the photo id (the deleted photo, catalogued again) the
// ratings (those left out of training, left out still), stars and flags it
// had (none for deletion) and its places in the sets still there, and marks
// it restored; unnamed are its named
// faces not found again, whose names are still to come to it, lost the
// names of people removed since. A judgement another, identical catalogued
// photo holds (the twin it passed to when the photo was deleted; a
// whole-content fingerprint shows it identical) is not given a second
// time.
func (d *DeletedPhoto) restoreOnto(tx *sql.Tx, id int64, unnamed []GivenFace, lost []string) error {
	for _, f := range d.Given.Feedback {
		var rating sql.NullFloat64
		if f.Rating != nil {
			rating = sql.NullFloat64{Float64: *f.Rating, Valid: true}
		}
		// left out of training as it was: it does not come back counted.
		// It comes back for the profile it was given for, also one removed
		// since (it counts again if a profile of that name is added)
		if _, err := tx.Exec(`INSERT INTO aesthetic_feedback (photo_id, rater, rating, verdict, shown, models, created_at, excluded_at, excluded_by, profile)
			SELECT ?, ?, ?, ?, ?, ?, ?, ?, ?, ? WHERE NOT EXISTS (
				SELECT 1 FROM aesthetic_feedback f JOIN photos p ON p.id = f.photo_id
				WHERE p.id != ? AND p.fingerprint = (SELECT fingerprint FROM photos WHERE id = ?) AND length(p.fingerprint) = 32
					AND f.rater = ? AND f.profile = ? AND f.rating IS ? AND COALESCE(f.verdict, '') = ? AND f.created_at = ?)`,
			id, f.Rater, rating, nullStr(f.Verdict), f.Shown, nullStr(f.Models), f.CreatedAt, f.ExcludedAt, f.ExcludedBy, f.Profile,
			id, id, f.Rater, f.Profile, rating, f.Verdict, f.CreatedAt); err != nil {
			return err
		}
	}
	for _, st := range d.Given.Stars {
		if _, err := tx.Exec(`INSERT OR IGNORE INTO stars (user_id, photo_id, at) VALUES (?, ?, ?)`, st.User, id, st.At); err != nil {
			return err
		}
	}
	// its flags, but none for deletion (see GivenFlag); one given since it
	// came back stands
	for _, f := range d.Given.Flags {
		if f.Flag == FlagDelete {
			continue
		}
		if _, err := tx.Exec(`INSERT OR IGNORE INTO flags (user_id, photo_id, flag, at) VALUES (?, ?, ?, ?)`, f.User, id, f.Flag, f.At); err != nil {
			return err
		}
	}
	// its places in sets, as they were. A set deleted since is not made
	// again (an id is never given out twice, so one found is that set); a
	// place it has there already stands. As when it left, the set is not
	// marked changed: nobody changed it
	for _, s := range d.Given.Sets {
		if _, err := tx.Exec(`INSERT OR IGNORE INTO set_photos (set_id, photo_id, added_by, added_at)
			SELECT id, ?, ?, ? FROM sets WHERE id = ?`, id, s.By, s.At, s.Set); err != nil {
			return err
		}
	}
	if err := setNamesPending(tx, d.ID, id, unnamed); err != nil {
		return err
	}
	if err := addNamesLost(tx, d.ID, lost); err != nil {
		return err
	}
	_, err := tx.Exec(`UPDATE deleted_photos SET restored_at = ? WHERE id = ?`, time.Now().Unix(), d.ID)
	return err
}

// DeletedPhotos lists the photos moved to the delete location, the latest
// first, and how many there are.
func (s *Store) DeletedPhotos(limit, offset int) ([]DeletedPhoto, int, error) {
	var total int
	if err := s.DB.QueryRow(`SELECT COUNT(*) FROM deleted_photos`).Scan(&total); err != nil {
		return nil, 0, err
	}
	rows, err := s.DB.Query(`SELECT `+deletedCols+` FROM deleted_photos ORDER BY deleted_at DESC, id DESC LIMIT ? OFFSET ?`, limit, offset)
	if err != nil {
		return nil, 0, err
	}
	defer rows.Close()
	var out []DeletedPhoto
	for rows.Next() {
		d, err := scanDeleted(rows)
		if err != nil {
			return nil, 0, err
		}
		out = append(out, *d)
	}
	return out, total, rows.Err()
}

// DeletedPhoto is one, by id (nil if there is none).
func (s *Store) DeletedPhoto(id int64) (*DeletedPhoto, error) {
	d, err := scanDeleted(s.DB.QueryRow(`SELECT `+deletedCols+` FROM deleted_photos WHERE id = ?`, id))
	if errors.Is(err, sql.ErrNoRows) {
		return nil, nil
	}
	return d, err
}

// DeletedAt is the deleted photo moved from path to the delete location at
// to, by the move logged at at (nil if none, or if its record has been
// forgotten since): what a Moved row stands for. A photo deleted, restored
// and deleted again to the same place has a row for each delete, and each
// stands for its own record: the one written with the move, at the same
// time (within a second, for those written before the two shared a clock
// reading).
func (s *Store) DeletedAt(path, to string, at int64) (*DeletedPhoto, error) {
	// by where it was moved from: for one deleted from slow storage, that
	// is not where it goes back to
	d, err := scanDeleted(s.DB.QueryRow(`SELECT `+deletedCols+` FROM deleted_photos
		WHERE deleted_path = ? AND (moved_from = ? OR (moved_from = '' AND path = ?))
			AND deleted_at BETWEEN ? - 1 AND ? + 1
		ORDER BY ABS(deleted_at - ?), id DESC LIMIT 1`, to, path, path, at, at, at))
	if errors.Is(err, sql.ErrNoRows) {
		return nil, nil
	}
	return d, err
}

// ErrNotRestorable: the photo was restored, or its restore is under way.
var ErrNotRestorable = errors.New("it is restored, or being restored, already")

// RequestRestore asks for the deleted photo id to be moved back, by by:
// the next flags apply (or nightly index with --apply-flags) moves it.
func (s *Store) RequestRestore(id int64, by string) error {
	r, err := s.DB.Exec(`UPDATE deleted_photos SET restore_requested_at = ?, restore_requested_by = ?
		WHERE id = ? AND restore_requested_at = 0 AND moved_back_at = 0 AND restored_at = 0`, time.Now().Unix(), by, id)
	if err != nil {
		return err
	}
	if n, _ := r.RowsAffected(); n == 0 {
		if d, err := s.DeletedPhoto(id); err != nil {
			return err
		} else if d == nil {
			return fmt.Errorf("no deleted photo %d", id)
		}
		return ErrNotRestorable
	}
	return nil
}

// ErrNoRestoreAsked: there is no restore of it to take back.
var ErrNoRestoreAsked = errors.New("no restore of it was asked for")

// CancelRestore takes back a restore asked for and not yet done, and says
// why when there is none: no such deleted photo, none asked for
// (ErrNoRestoreAsked), or its file moved back already (ErrNotRestorable).
func (s *Store) CancelRestore(id int64) error {
	r, err := s.DB.Exec(`UPDATE deleted_photos SET restore_requested_at = 0, restore_requested_by = ''
		WHERE id = ? AND restore_requested_at > 0 AND moved_back_at = 0 AND restored_at = 0`, id)
	if err != nil {
		return err
	}
	if n, _ := r.RowsAffected(); n == 0 {
		d, err := s.DeletedPhoto(id)
		switch {
		case err != nil:
			return err
		case d == nil:
			return fmt.Errorf("no deleted photo %d", id)
		case d.MovedBackAt != 0 || d.RestoredAt != 0:
			return ErrNotRestorable
		}
		return ErrNoRestoreAsked
	}
	return nil
}

// PendingRestores lists the restores asked for whose files are not moved
// back yet, the earliest asked first.
func (s *Store) PendingRestores() ([]DeletedPhoto, error) {
	rows, err := s.DB.Query(`SELECT ` + deletedCols + ` FROM deleted_photos
		WHERE restore_requested_at > 0 AND moved_back_at = 0 AND restored_at = 0 ORDER BY restore_requested_at, id`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []DeletedPhoto
	for rows.Next() {
		d, err := scanDeleted(rows)
		if err != nil {
			return nil, err
		}
		out = append(out, *d)
	}
	return out, rows.Err()
}

// MovedBack records that the deleted photo's file is back at its path (the
// next index run catalogues it, with what was kept), and logs the move.
func (s *Store) MovedBack(id int64, by string) error {
	tx, err := s.DB.Begin()
	if err != nil {
		return err
	}
	defer tx.Rollback()
	var path, deleted string
	if err := tx.QueryRow(`SELECT path, deleted_path FROM deleted_photos WHERE id = ?`, id).Scan(&path, &deleted); err != nil {
		return err
	}
	if _, err := tx.Exec(`UPDATE deleted_photos SET moved_back_at = ? WHERE id = ?`, time.Now().Unix(), id); err != nil {
		return err
	}
	if err := logMove(tx, MoveRestored, deleted, path, by); err != nil {
		return err
	}
	return tx.Commit()
}

// KeepDeleted is how long what people gave a deleted photo is kept once its
// file has gone from the delete location (the folder emptied): a copy put
// back by hand in that time still gets it back.
const KeepDeleted = 90 * 24 * time.Hour

// AllDeleted lists every deleted photo kept, the first deleted first.
func (s *Store) AllDeleted() ([]DeletedPhoto, error) {
	rows, err := s.DB.Query(`SELECT ` + deletedCols + ` FROM deleted_photos ORDER BY id`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []DeletedPhoto
	for rows.Next() {
		d, err := scanDeleted(rows)
		if err != nil {
			return nil, err
		}
		out = append(out, *d)
	}
	return out, rows.Err()
}

// SetDeletedGone records when the deleted photo id's file was found gone
// from the delete location (0: it is there).
func (s *Store) SetDeletedGone(id, at int64) error {
	_, err := s.DB.Exec(`UPDATE deleted_photos SET gone_at = ? WHERE id = ?`, at, id)
	return err
}

// ForgetDeletedGoneBefore forgets the deleted photos whose file was found
// gone before the time given, and returns how many. One with a restore
// under way (asked back, or moved back and not catalogued again yet) is
// kept, and so is one restored with names still to come, while its photo
// is catalogued. Those of hold are kept too: whether their files are still
// gone could not be told just now.
func (s *Store) ForgetDeletedGoneBefore(before int64, hold ...int64) (int, error) {
	const which = `gone_at > 0 AND gone_at < ? AND names_pending = ''
		AND (restored_at > 0 OR (restore_requested_at = 0 AND moved_back_at = 0))`
	if len(hold) == 0 {
		r, err := s.DB.Exec(`DELETE FROM deleted_photos WHERE `+which, before)
		if err != nil {
			return 0, err
		}
		n, _ := r.RowsAffected()
		return int(n), nil
	}
	tx, err := s.DB.Begin()
	if err != nil {
		return 0, err
	}
	defer tx.Rollback()
	rows, err := tx.Query(`SELECT id FROM deleted_photos WHERE `+which, before)
	if err != nil {
		return 0, err
	}
	held := make(map[int64]bool, len(hold))
	for _, id := range hold {
		held[id] = true
	}
	var ids []int64
	if err := eachRow(rows, func() error {
		var id int64
		if err := rows.Scan(&id); err != nil {
			return err
		}
		if !held[id] {
			ids = append(ids, id)
		}
		return nil
	}); err != nil {
		return 0, err
	}
	for _, id := range ids {
		if _, err := tx.Exec(`DELETE FROM deleted_photos WHERE id = ?`, id); err != nil {
			return 0, err
		}
	}
	return len(ids), tx.Commit()
}

// rowIter is what eachRow needs of *sql.Rows.
type rowIter interface {
	Next() bool
	Err() error
	Close() error
}

// eachRow calls scan for each row of rows, then closes them. An error
// that stops the rows partway (an I/O error, say) is returned as scan's
// is: what was read before it is not all there is.
func eachRow(rows rowIter, scan func() error) error {
	defer rows.Close()
	for rows.Next() {
		if err := scan(); err != nil {
			return err
		}
	}
	return rows.Err()
}
