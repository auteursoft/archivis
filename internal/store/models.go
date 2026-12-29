package store

import (
	"database/sql"
	"errors"
	"fmt"
	"time"
)

// Feedback that models learn from, and what an admin may do about the
// part that pulls them the wrong way: leave a judgement, or every
// judgement of a rater, out of training (kept on record, and restorable);
// keep a named face that looked unlike the person's others.

// ErrFeedbackChanged is returned when a judgement to leave out is no longer
// the one that counts for its rater and photo, or one to take back is no
// longer left out: its rater has judged the photo again since.
var ErrFeedbackChanged = errors.New("judged again since")

// ErrFeedbackProfile is returned when a judgement to leave out of a
// taste's training, or to take back into it, was given for another taste.
var ErrFeedbackProfile = errors.New("given for another taste")

// FeedbackProfileError is an ErrFeedbackProfile: the judgement ID was given
// for Profile, not for In, the taste whose training was to change.
type FeedbackProfileError struct {
	ID          int64
	Profile, In string
}

func (e *FeedbackProfileError) Error() string {
	return fmt.Sprintf("%v: judgement %d was given for %s, not %s", ErrFeedbackProfile, e.ID, tasteWord(e.Profile), tasteWord(e.In))
}

// Is makes errors.Is(err, ErrFeedbackProfile) hold.
func (e *FeedbackProfileError) Is(target error) bool { return target == ErrFeedbackProfile }

// tasteWord names a profile in an error ("": the general taste).
func tasteWord(profile string) string {
	if profile == "" {
		return "the general taste"
	}
	return "the profile " + profile
}

// feedbackCounts returns the judgement that counts for a rater and photo
// in a profile now (as LatestProfileFeedback takes it); 0 when every one
// is left out.
func feedbackCounts(tx *sql.Tx, photo int64, rater, profile string) (int64, error) {
	var counts int64
	err := tx.QueryRow(`SELECT COALESCE(
		(SELECT MAX(id) FROM aesthetic_feedback WHERE photo_id = ? AND rater = ? AND profile = ? AND rating IS NOT NULL AND excluded_at = 0),
		(SELECT MAX(id) FROM aesthetic_feedback WHERE photo_id = ? AND rater = ? AND profile = ? AND excluded_at = 0), 0)`,
		photo, rater, profile, photo, rater, profile).Scan(&counts)
	return counts, err
}

// ExcludeFeedback leaves the judgements ids (each, its rater's every
// judgement of that photo so far) out of training, as decided by by. It
// returns how many judgements (rater and photo) it left out; ids that are
// left out already, or are no judgement, count for nothing.
//
// Each id must be the judgement that counts for its rater and photo now
// (as LatestFeedback takes it). The list it was picked from may be hours
// old: if the rater has judged the photo again since, the new judgement is
// not the one that was looked at. Then nothing is left out, of any id, and
// the error is an ErrFeedbackChanged.
//
// They are the general taste's judgements: see ExcludeProfileFeedback.
func (s *Store) ExcludeFeedback(ids []int64, by string) (int, error) {
	return s.ExcludeProfileFeedback("", ids, by)
}

// ExcludeProfileFeedback is ExcludeFeedback for the judgements given for a
// profile ("": the general taste). An id of a judgement given for another
// taste is not what was looked at either: then nothing is left out, of
// any id, and the error is an ErrFeedbackProfile.
func (s *Store) ExcludeProfileFeedback(in string, ids []int64, by string) (int, error) {
	tx, err := s.DB.Begin()
	if err != nil {
		return 0, err
	}
	defer tx.Rollback()
	at := time.Now().Unix()
	n := 0
	for _, id := range ids {
		var photo, excluded int64
		var rater, profile string
		err := tx.QueryRow(`SELECT photo_id, rater, excluded_at, profile FROM aesthetic_feedback WHERE id = ?`, id).Scan(&photo, &rater, &excluded, &profile)
		if errors.Is(err, sql.ErrNoRows) || (err == nil && excluded > 0) {
			continue
		}
		if err != nil {
			return 0, err
		}
		if profile != in {
			return 0, &FeedbackProfileError{ID: id, Profile: profile, In: in}
		}
		counts, err := feedbackCounts(tx, photo, rater, profile)
		if err != nil {
			return 0, err
		}
		if counts != id {
			return 0, fmt.Errorf("%w: judgement %d is no longer the one that counts for %s and photo %d (that is %d)", ErrFeedbackChanged, id, rater, photo, counts)
		}
		if _, err := tx.Exec(`UPDATE aesthetic_feedback SET excluded_at = ?, excluded_by = ? WHERE photo_id = ? AND rater = ? AND profile = ?`, at, by, photo, rater, profile); err != nil {
			return 0, err
		}
		n++
	}
	return n, tx.Commit()
}

// IncludeFeedback takes those judgements (each, its rater's every
// judgement of that photo) back into training. It returns how many
// judgements (rater and photo) it took back; ids that are not left out,
// or are no judgement, count for nothing.
//
// Each id must be of a rater and photo still left out whole. The list it
// was picked from may be hours old, as may an id kept from a command: if
// the rater has judged the photo again since, that judgement counts (see
// leftOutSQL), and taking the old ones back would let an old rating count
// before a newer verdict. Then nothing is taken back, of any id, and the
// error is an ErrFeedbackChanged.
//
// They are the general taste's judgements: see IncludeProfileFeedback.
func (s *Store) IncludeFeedback(ids []int64) (int, error) {
	return s.IncludeProfileFeedback("", ids)
}

// IncludeProfileFeedback is IncludeFeedback for the judgements given for a
// profile ("": the general taste). An id of a judgement given for another
// taste takes nothing back, of any id: the error is an ErrFeedbackProfile.
func (s *Store) IncludeProfileFeedback(in string, ids []int64) (int, error) {
	tx, err := s.DB.Begin()
	if err != nil {
		return 0, err
	}
	defer tx.Rollback()
	n := 0
	for _, id := range ids {
		var photo, excluded int64
		var rater, profile string
		err := tx.QueryRow(`SELECT photo_id, rater, excluded_at, profile FROM aesthetic_feedback WHERE id = ?`, id).Scan(&photo, &rater, &excluded, &profile)
		if errors.Is(err, sql.ErrNoRows) || (err == nil && excluded == 0) {
			continue
		}
		if err != nil {
			return 0, err
		}
		if profile != in {
			return 0, &FeedbackProfileError{ID: id, Profile: profile, In: in}
		}
		counts, err := feedbackCounts(tx, photo, rater, profile)
		if err != nil {
			return 0, err
		}
		if counts != 0 {
			return 0, fmt.Errorf("%w: judgement %d is no longer left out: %s has judged photo %d again, and that judgement (%d) counts", ErrFeedbackChanged, id, rater, photo, counts)
		}
		if _, err := tx.Exec(`UPDATE aesthetic_feedback SET excluded_at = 0, excluded_by = '' WHERE photo_id = ? AND rater = ? AND profile = ?`, photo, rater, profile); err != nil {
			return 0, err
		}
		n++
	}
	return n, tx.Commit()
}

// leftOutSQL is true of a judgement f left out of training whose rater has
// not judged the photo again since: a judgement given after one was left
// out counts in training, and the pair is then not left out any more.
// A rater's judgements of a photo for another profile are that profile's:
// they neither count here nor make this one stale.
const leftOutSQL = `f.excluded_at > 0 AND NOT EXISTS (SELECT 1 FROM aesthetic_feedback g
	WHERE g.photo_id = f.photo_id AND g.rater = f.rater AND g.profile = f.profile AND g.excluded_at = 0)`

// ExcludedFeedback lists the judgements left out of the general taste's
// training (see ExcludedProfileFeedback).
func (s *Store) ExcludedFeedback(limit int) ([]Feedback, error) {
	return s.ExcludedProfileFeedback("", limit)
}

// ExcludedProfileFeedback lists the judgements left out of a profile's
// training ("": the general taste's): each rater's judgement of each photo
// that counted when it was left out (their latest rating, or without one
// their latest verdict), newest left out first. A photo its rater has
// judged again since is not listed: that judgement counts.
func (s *Store) ExcludedProfileFeedback(profile string, limit int) ([]Feedback, error) {
	rows, err := s.DB.Query(`SELECT f.id, f.photo_id, f.rater, f.rating, COALESCE(f.verdict, ''), COALESCE(f.shown, 0),
		COALESCE(f.models, ''), f.created_at, f.excluded_at, f.excluded_by, f.profile
		FROM aesthetic_feedback f WHERE f.profile = ? AND `+leftOutSQL+` AND f.id = COALESCE(
			(SELECT MAX(g.id) FROM aesthetic_feedback g
				WHERE g.photo_id = f.photo_id AND g.rater = f.rater AND g.profile = f.profile AND g.rating IS NOT NULL),
			(SELECT MAX(g.id) FROM aesthetic_feedback g
				WHERE g.photo_id = f.photo_id AND g.rater = f.rater AND g.profile = f.profile))
		ORDER BY f.excluded_at DESC, f.id DESC LIMIT ?`, profile, limit)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []Feedback
	for rows.Next() {
		var f Feedback
		if err := rows.Scan(&f.ID, &f.PhotoID, &f.Rater, &f.Rating, &f.Verdict, &f.Shown, &f.Models, &f.CreatedAt, &f.ExcludedAt, &f.ExcludedBy, &f.Profile); err != nil {
			return nil, err
		}
		out = append(out, f)
	}
	return out, rows.Err()
}

// ExcludedRater is a rater whose judgements are all left out of training.
type ExcludedRater struct {
	Rater, By string
	At        int64
}

// ExcludeRater leaves every judgement of rater out of the general taste's
// training.
func (s *Store) ExcludeRater(rater, by string) error { return s.ExcludeProfileRater("", rater, by) }

// IncludeRater takes a rater's judgements back into the general taste's
// training (those left out one by one stay out).
func (s *Store) IncludeRater(rater string) error { return s.IncludeProfileRater("", rater) }

// ExcludedRaters lists the raters left out of the general taste's training.
func (s *Store) ExcludedRaters() ([]ExcludedRater, error) { return s.ExcludedProfileRaters("") }

// ExcludeProfileRater leaves every judgement rater gave for a profile out
// of that profile's training ("": the general taste's). What they gave for
// other profiles counts there as before.
func (s *Store) ExcludeProfileRater(profile, rater, by string) error {
	_, err := s.DB.Exec(`INSERT OR REPLACE INTO feedback_excluded_raters (profile, rater, by, at) VALUES (?, ?, ?, ?)`, profile, rater, by, time.Now().Unix())
	return err
}

// IncludeProfileRater takes a rater's judgements back into a profile's
// training (those left out one by one stay out).
func (s *Store) IncludeProfileRater(profile, rater string) error {
	_, err := s.DB.Exec(`DELETE FROM feedback_excluded_raters WHERE profile = ? AND rater = ?`, profile, rater)
	return err
}

// ExcludedProfileRaters lists the raters left out of a profile's training.
func (s *Store) ExcludedProfileRaters(profile string) ([]ExcludedRater, error) {
	rows, err := s.DB.Query(`SELECT rater, by, at FROM feedback_excluded_raters WHERE profile = ? ORDER BY at DESC, rater`, profile)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []ExcludedRater
	for rows.Next() {
		var r ExcludedRater
		if err := rows.Scan(&r.Rater, &r.By, &r.At); err != nil {
			return nil, err
		}
		out = append(out, r)
	}
	return out, rows.Err()
}

// FacePlace says where a face is: its photo's content (the fingerprint)
// and its box there. A face's number does not say which face it is: a
// photo indexed again has its faces saved anew, and a number given up
// goes to the next face saved.
type FacePlace struct {
	Fingerprint    string
	X1, Y1, X2, Y2 float64
}

// Place is where the face is, in a photo with that fingerprint.
func (f Face) Place(fingerprint string) FacePlace {
	return FacePlace{fingerprint, f.X1, f.Y1, f.X2, f.Y2}
}

// atPlaceSQL is true of a face (a row of faces) at a FacePlace (args).
const atPlaceSQL = `photo_id IN (SELECT id FROM photos WHERE fingerprint = ?) AND x1 = ? AND y1 = ? AND x2 = ? AND y2 = ?`

func (p FacePlace) args() []any {
	return []any{p.Fingerprint, p.X1, p.Y1, p.X2, p.Y2}
}

// RelabelFace takes the name off a face (to 0), or names it the person to
// by hand, but only while it is still named the person was, and still the
// face at: the caller decided on what it saw, and the face may have been
// named someone else since, or its number be another face's. It reports
// whether it was.
func (s *Store) RelabelFace(faceID, was, to int64, at FacePlace) (bool, error) {
	var res sql.Result
	var err error
	seen := append([]any{faceID, was}, at.args()...)
	if to == 0 {
		res, err = s.DB.Exec(`UPDATE faces SET person_id = NULL, person_source = NULL, person_sim = NULL WHERE id = ? AND person_id = ? AND `+atPlaceSQL, seen...)
	} else {
		res, err = s.DB.Exec(`UPDATE faces SET person_id = ?, person_source = 'manual', person_sim = NULL WHERE id = ? AND person_id = ? AND `+atPlaceSQL, append([]any{to}, seen...)...)
	}
	if err != nil {
		return false, err
	}
	n, _ := res.RowsAffected()
	return n > 0, nil
}

// KeepLabel records that a named face was looked at and kept as the person
// it is named: it is not listed as suspect again while it stays so.
func (s *Store) KeepLabel(faceID, personID int64, by string) error {
	_, err := s.DB.Exec(`INSERT OR REPLACE INTO label_reviews (face_id, person_id, by, at)
		SELECT id, ?, ?, ? FROM faces WHERE id = ? AND person_id = ?`, personID, by, time.Now().Unix(), faceID, personID)
	return err
}

// KeepLabelAt is KeepLabel for a face someone saw at a place a while ago
// (RelabelFace): it keeps the face only while it is still the face there,
// named so, and reports whether it was.
func (s *Store) KeepLabelAt(faceID, personID int64, at FacePlace, by string) (bool, error) {
	res, err := s.DB.Exec(`INSERT OR REPLACE INTO label_reviews (face_id, person_id, by, at)
		SELECT id, ?, ?, ? FROM faces WHERE id = ? AND person_id = ? AND `+atPlaceSQL,
		append([]any{personID, by, time.Now().Unix(), faceID, personID}, at.args()...)...)
	if err != nil {
		return false, err
	}
	n, _ := res.RowsAffected()
	return n > 0, nil
}

// KeptLabels returns the faces kept that way, with the person each was
// kept as.
func (s *Store) KeptLabels() (map[int64]int64, error) {
	rows, err := s.DB.Query(`SELECT face_id, person_id FROM label_reviews`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := map[int64]int64{}
	for rows.Next() {
		var f, p int64
		if err := rows.Scan(&f, &p); err != nil {
			return nil, err
		}
		out[f] = p
	}
	return out, rows.Err()
}

// AutoLabelled returns every automatically labelled face, with its
// person.
func (s *Store) AutoLabelled() (map[int64]int64, error) {
	rows, err := s.DB.Query(`SELECT id, person_id FROM faces WHERE person_source = 'auto' AND person_id IS NOT NULL`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := map[int64]int64{}
	for rows.Next() {
		var f, p int64
		if err := rows.Scan(&f, &p); err != nil {
			return nil, err
		}
		out[f] = p
	}
	return out, rows.Err()
}
