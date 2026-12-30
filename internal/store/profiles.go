package store

import (
	"database/sql"
	"errors"
	"fmt"
	"math"
	"regexp"
	"strings"
	"time"
)

// Aesthetic profiles: more than one taste. "Aesthetic" means one thing to
// a photojournalist and another to a magazine's picture editor, so beside
// the general taste (the blend in aesthetic_models, the score in
// photos.aesthetic) a catalogue can have named profiles. Each has
//
//   - its own blend of the aesthetic models (profile_models), begun as a
//     copy of the general one;
//   - its own score for every photo (profile_scores): the blend of its
//     models' stored scores;
//   - its own judgements: a rating or verdict is given for one profile
//     (aesthetic_feedback.profile), the one set for its rater
//     (rater_profiles) unless they choose another, and each profile trains
//     on, checks and leaves out its own.
//
// In the store the general taste is the profile "".

// Profile is a named taste.
type Profile struct {
	Name      string // made from the title: "photo-journalism"
	Title     string // as people see it: "Photo journalism"
	CreatedAt int64
	CreatedBy string
}

// GeneralProfile is what the general taste is called where a profile is
// named by people (commands, forms): no profile can take the name. In the
// store it is "".
const GeneralProfile = "general"

// ProfileKey is the profile a name given by people stands for in the
// store: "" for the general taste's, else the name.
func ProfileKey(name string) string {
	if name == GeneralProfile {
		return ""
	}
	return name
}

var (
	// ErrNoProfile: no profile has that name.
	ErrNoProfile = errors.New("no aesthetic profile")
	// ErrProfileExists: a profile has that name already.
	ErrProfileExists = errors.New("there is already an aesthetic profile")
	// ErrProfileInUse: judgements belong to the profile.
	ErrProfileInUse = errors.New("judgements were given for the profile")
)

var profileClean = regexp.MustCompile(`[^a-z0-9]+`)

// ProfileName makes a profile's name from its title: lower case, with
// hyphens ("Photo Journalism" -> "photo-journalism"; "" when nothing of
// the title can be kept).
func ProfileName(title string) string {
	s := strings.Trim(profileClean.ReplaceAllString(strings.ToLower(title), "-"), "-")
	if len(s) > 40 {
		s = strings.TrimRight(s[:40], "-")
	}
	return s
}

// AddProfile adds a profile called title, as decided by by. Its blend
// starts as a copy of the general one; its scores are worked out by
// RefreshProfileScores.
func (s *Store) AddProfile(title, by string) (Profile, error) {
	title = strings.Join(strings.Fields(title), " ")
	p := Profile{Name: ProfileName(title), Title: title, CreatedAt: time.Now().Unix(), CreatedBy: by}
	switch {
	case p.Name == "":
		return p, errors.New("a profile needs a name with a letter or a digit in it")
	case p.Name == GeneralProfile:
		return p, fmt.Errorf("%q is the general taste's name: give the profile another", title)
	case len(title) > 60:
		return p, errors.New("a profile's name can be 60 characters at most")
	}
	tx, err := s.DB.Begin()
	if err != nil {
		return p, err
	}
	defer tx.Rollback()
	res, err := tx.Exec(`INSERT OR IGNORE INTO aesthetic_profiles (name, title, created_at, created_by) VALUES (?, ?, ?, ?)`, p.Name, p.Title, p.CreatedAt, p.CreatedBy)
	if err != nil {
		return p, err
	}
	if n, _ := res.RowsAffected(); n == 0 {
		return p, fmt.Errorf("%w called %s", ErrProfileExists, p.Name)
	}
	if _, err := tx.Exec(`INSERT OR REPLACE INTO profile_models (profile, model, weight)
		SELECT ?, id, weight FROM aesthetic_models WHERE active = 1 AND weight > 0`, p.Name); err != nil {
		return p, err
	}
	return p, tx.Commit()
}

// Profiles lists the profiles, by name.
func (s *Store) Profiles() ([]Profile, error) {
	rows, err := s.DB.Query(`SELECT name, title, created_at, created_by FROM aesthetic_profiles ORDER BY name`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []Profile
	for rows.Next() {
		var p Profile
		if err := rows.Scan(&p.Name, &p.Title, &p.CreatedAt, &p.CreatedBy); err != nil {
			return nil, err
		}
		out = append(out, p)
	}
	return out, rows.Err()
}

// Profile returns the profile of that name (nil: there is none).
func (s *Store) Profile(name string) (*Profile, error) {
	var p Profile
	err := s.DB.QueryRow(`SELECT name, title, created_at, created_by FROM aesthetic_profiles WHERE name = ?`, name).
		Scan(&p.Name, &p.Title, &p.CreatedAt, &p.CreatedBy)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	return &p, nil
}

// hasProfile says, in tx, whether there is a profile of that name.
func hasProfile(tx *sql.Tx, name string) (bool, error) {
	var one int
	err := tx.QueryRow(`SELECT 1 FROM aesthetic_profiles WHERE name = ?`, name).Scan(&one)
	if errors.Is(err, sql.ErrNoRows) {
		return false, nil
	}
	return err == nil, err
}

// RemoveProfile removes a profile, with its blend, its scores and what was
// set for raters about it. One that judgements were given for stays
// (ErrProfileInUse): they are someone's work, and would train nothing.
// Send its raters' judgements elsewhere first (MoveFeedback).
func (s *Store) RemoveProfile(name string) error {
	tx, err := s.DB.Begin()
	if err != nil {
		return err
	}
	defer tx.Rollback()
	if ok, err := hasProfile(tx, name); err != nil {
		return err
	} else if !ok {
		return fmt.Errorf("%w %q", ErrNoProfile, name)
	}
	var n int
	if err := tx.QueryRow(`SELECT COUNT(*) FROM aesthetic_feedback WHERE profile = ?`, name).Scan(&n); err != nil {
		return err
	}
	if n > 0 {
		return fmt.Errorf("%w %s (%d): it stays while they do", ErrProfileInUse, name, n)
	}
	for _, q := range []string{
		`DELETE FROM profile_models WHERE profile = ?`,
		`DELETE FROM profile_scores WHERE profile = ?`,
		`DELETE FROM rater_profiles WHERE profile = ?`,
		`DELETE FROM feedback_excluded_raters WHERE profile = ?`,
		`DELETE FROM aesthetic_profiles WHERE name = ?`,
	} {
		if _, err := tx.Exec(q, name); err != nil {
			return err
		}
	}
	return tx.Commit()
}

// ProfileWeights returns a profile's blend: its models' weights, by model.
func (s *Store) ProfileWeights(profile string) (map[string]float64, error) {
	rows, err := s.DB.Query(`SELECT model, weight FROM profile_models WHERE profile = ?`, profile)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := map[string]float64{}
	for rows.Next() {
		var m string
		var w float64
		if err := rows.Scan(&m, &w); err != nil {
			return nil, err
		}
		out[m] = w
	}
	return out, rows.Err()
}

// SetProfileWeights makes exactly the given models a profile's blend, with
// the given weights. The general blend, and every other profile's, stay as
// they are.
func (s *Store) SetProfileWeights(profile string, weights map[string]float64) error {
	tx, err := s.DB.Begin()
	if err != nil {
		return err
	}
	defer tx.Rollback()
	if ok, err := hasProfile(tx, profile); err != nil {
		return err
	} else if !ok {
		return fmt.Errorf("%w %q", ErrNoProfile, profile)
	}
	if len(weights) == 0 {
		return errors.New("at least one aesthetic model must stay in a profile's blend")
	}
	if _, err := tx.Exec(`DELETE FROM profile_models WHERE profile = ?`, profile); err != nil {
		return err
	}
	for id, w := range weights {
		if !(w > 0) || math.IsInf(w, 0) { // also refuses NaN
			return fmt.Errorf("aesthetic model %s: weight must be positive", id)
		}
		res, err := tx.Exec(`INSERT INTO profile_models (profile, model, weight) SELECT ?, id, ? FROM aesthetic_models WHERE id = ?`, profile, w, id)
		if err != nil {
			return err
		}
		if n, _ := res.RowsAffected(); n == 0 {
			return fmt.Errorf("no aesthetic model %s", id)
		}
	}
	return tx.Commit()
}

// ReplaceProfileModel gives the model to, in every profile's blend that
// has one of the models from, their weight there together (a new built-in
// model taking over from the earlier ones). It reports whether any blend
// changed.
func (s *Store) ReplaceProfileModel(from []string, to string) (bool, error) {
	if len(from) == 0 {
		return false, nil
	}
	tx, err := s.DB.Begin()
	if err != nil {
		return false, err
	}
	defer tx.Rollback()
	in := `(` + placeholders(len(from)) + `)`
	args := make([]any, len(from))
	for i, m := range from {
		args[i] = m
	}
	res, err := tx.Exec(`INSERT INTO profile_models (profile, model, weight)
		SELECT profile, ?, SUM(weight) FROM profile_models WHERE model IN `+in+` GROUP BY profile
		ON CONFLICT (profile, model) DO UPDATE SET weight = weight + excluded.weight`, append([]any{to}, args...)...)
	if err != nil {
		return false, err
	}
	n, _ := res.RowsAffected()
	if _, err := tx.Exec(`DELETE FROM profile_models WHERE model IN `+in, args...); err != nil {
		return false, err
	}
	return n > 0, tx.Commit()
}

// ProfileModels lists the registered models as a profile blends them:
// Active and Weight are the profile's ("": the general taste's, as
// AestheticModels gives them).
func (s *Store) ProfileModels(profile string) ([]AestheticModel, error) {
	ms, err := s.AestheticModels()
	if err != nil || profile == "" {
		return ms, err
	}
	w, err := s.ProfileWeights(profile)
	if err != nil {
		return nil, err
	}
	for i := range ms {
		ms[i].Weight = w[ms[i].ID]
		ms[i].Active = ms[i].Weight > 0
	}
	return ms, nil
}

// RefreshProfileScores works out a profile's score of every photo again:
// the weighted mean of the scores its blend's models gave the photo, as
// stored (a photo none of them has scored has none). It writes only what
// changed, and returns how many photos that was. It is one statement: the
// scores it reads are those it blends, whatever an index run saves
// meanwhile.
func (s *Store) RefreshProfileScores(profile string) (int, error) {
	tx, err := s.DB.Begin()
	if err != nil {
		return 0, err
	}
	defer tx.Rollback()
	const blended = `SELECT a.photo_id AS photo_id, SUM(a.score * m.weight) / SUM(m.weight) AS v
		FROM aesthetic_scores a JOIN profile_models m ON m.model = a.model AND m.profile = ?1
		GROUP BY a.photo_id`
	res, err := tx.Exec(`INSERT INTO profile_scores (photo_id, profile, score)
		SELECT b.photo_id, ?1, b.v FROM (`+blended+`) b
		WHERE NOT EXISTS (SELECT 1 FROM profile_scores o WHERE o.photo_id = b.photo_id AND o.profile = ?1 AND abs(o.score - b.v) < 1e-9)
		ON CONFLICT (photo_id, profile) DO UPDATE SET score = excluded.score`, profile)
	if err != nil {
		return 0, err
	}
	n, _ := res.RowsAffected()
	res, err = tx.Exec(`DELETE FROM profile_scores WHERE profile = ?1 AND NOT EXISTS (
		SELECT 1 FROM aesthetic_scores a JOIN profile_models m ON m.model = a.model AND m.profile = ?1
		WHERE a.photo_id = profile_scores.photo_id)`, profile)
	if err != nil {
		return 0, err
	}
	gone, _ := res.RowsAffected()
	return int(n + gone), tx.Commit()
}

// ProfileScores returns each profile's score of a photo, by profile.
func (s *Store) ProfileScores(photoID int64) (map[string]float64, error) {
	rows, err := s.DB.Query(`SELECT profile, score FROM profile_scores WHERE photo_id = ?`, photoID)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := map[string]float64{}
	for rows.Next() {
		var p string
		var v float64
		if err := rows.Scan(&p, &v); err != nil {
			return nil, err
		}
		out[p] = v
	}
	return out, rows.Err()
}

// RaterProfile is the profile a rater's judgements are given for unless
// they choose another when judging.
type RaterProfile struct {
	Rater, Profile, By string
	At                 int64
}

// SetRaterProfile sets the profile rater's judgements are given for from
// now on, as decided by by ("": back to the general taste). What they
// gave before stays where it is (MoveFeedback moves it).
func (s *Store) SetRaterProfile(rater, profile, by string) error {
	if strings.TrimSpace(rater) == "" {
		return errors.New("whose ratings? A rater's name is needed")
	}
	if profile == "" {
		_, err := s.DB.Exec(`DELETE FROM rater_profiles WHERE rater = ?`, rater)
		return err
	}
	res, err := s.DB.Exec(`INSERT OR REPLACE INTO rater_profiles (rater, profile, by, at)
		SELECT ?, name, ?, ? FROM aesthetic_profiles WHERE name = ?`, rater, by, time.Now().Unix(), profile)
	if err != nil {
		return err
	}
	if n, _ := res.RowsAffected(); n == 0 {
		return fmt.Errorf("%w %q", ErrNoProfile, profile)
	}
	return nil
}

// RaterProfile returns the profile set for a rater ("": the general
// taste).
func (s *Store) RaterProfile(rater string) (string, error) {
	var p string
	err := s.DB.QueryRow(`SELECT profile FROM rater_profiles WHERE rater = ?`, rater).Scan(&p)
	if errors.Is(err, sql.ErrNoRows) {
		return "", nil
	}
	return p, err
}

// RaterProfiles lists the raters a profile is set for, by rater.
func (s *Store) RaterProfiles() ([]RaterProfile, error) {
	rows, err := s.DB.Query(`SELECT rater, profile, by, at FROM rater_profiles ORDER BY rater`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []RaterProfile
	for rows.Next() {
		var r RaterProfile
		if err := rows.Scan(&r.Rater, &r.Profile, &r.By, &r.At); err != nil {
			return nil, err
		}
		out = append(out, r)
	}
	return out, rows.Err()
}

// AssignRater sends what rater rates from now on to the profile to ("":
// the general taste), as decided by by, and with move also takes there the
// judgements they gave for the profile they rated for until now (from),
// those left out of training left out still. It is one change: if the
// move fails the rater is not assigned either, so that trying again finds
// the same from and moves them. It returns from and how many photos'
// judgements were moved.
func (s *Store) AssignRater(rater, to, by string, move bool) (from string, moved int, err error) {
	if strings.TrimSpace(rater) == "" {
		return "", 0, errors.New("whose ratings? A rater's name is needed")
	}
	tx, err := s.DB.Begin()
	if err != nil {
		return "", 0, err
	}
	defer tx.Rollback()
	if err := tx.QueryRow(`SELECT profile FROM rater_profiles WHERE rater = ?`, rater).Scan(&from); err != nil && !errors.Is(err, sql.ErrNoRows) {
		return "", 0, err
	}
	if to == "" {
		if _, err := tx.Exec(`DELETE FROM rater_profiles WHERE rater = ?`, rater); err != nil {
			return from, 0, err
		}
	} else {
		res, err := tx.Exec(`INSERT OR REPLACE INTO rater_profiles (rater, profile, by, at)
			SELECT ?, name, ?, ? FROM aesthetic_profiles WHERE name = ?`, rater, by, time.Now().Unix(), to)
		if err != nil {
			return from, 0, err
		}
		if n, _ := res.RowsAffected(); n == 0 {
			return from, 0, fmt.Errorf("%w %q", ErrNoProfile, to)
		}
	}
	if move && from != to {
		if err := tx.QueryRow(`SELECT COUNT(DISTINCT photo_id) FROM aesthetic_feedback WHERE rater = ? AND profile = ?`, rater, from).Scan(&moved); err != nil {
			return from, 0, err
		}
		if _, err := tx.Exec(`UPDATE aesthetic_feedback SET profile = ? WHERE rater = ? AND profile = ?`, to, rater, from); err != nil {
			return from, 0, err
		}
	}
	if err := tx.Commit(); err != nil {
		return from, 0, err
	}
	return from, moved, nil
}

// MoveFeedback gives every judgement rater gave for the profile from to
// the profile to instead ("": the general taste), those left out of
// training left out still. It returns how many photos' judgements moved.
func (s *Store) MoveFeedback(rater, from, to string) (int, error) {
	tx, err := s.DB.Begin()
	if err != nil {
		return 0, err
	}
	defer tx.Rollback()
	if to != "" {
		if ok, err := hasProfile(tx, to); err != nil {
			return 0, err
		} else if !ok {
			return 0, fmt.Errorf("%w %q", ErrNoProfile, to)
		}
	}
	if from == to {
		return 0, nil
	}
	var n int
	if err := tx.QueryRow(`SELECT COUNT(DISTINCT photo_id) FROM aesthetic_feedback WHERE rater = ? AND profile = ?`, rater, from).Scan(&n); err != nil {
		return 0, err
	}
	if _, err := tx.Exec(`UPDATE aesthetic_feedback SET profile = ? WHERE rater = ? AND profile = ?`, to, rater, from); err != nil {
		return 0, err
	}
	return n, tx.Commit()
}

// Raters lists everyone who has judged a photo, for any profile, by name.
func (s *Store) Raters() ([]string, error) {
	rows, err := s.DB.Query(`SELECT DISTINCT rater FROM aesthetic_feedback ORDER BY rater`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []string
	for rows.Next() {
		var r string
		if err := rows.Scan(&r); err != nil {
			return nil, err
		}
		out = append(out, r)
	}
	return out, rows.Err()
}

// A profile's sort: the photos by that profile's score, highest first (as
// "aesthetic" sorts by the general taste's). Its name is "aesthetic:" and
// the profile's name.

const profileSortPrefix = "aesthetic:"

var profileSlug = regexp.MustCompile(`^[a-z0-9]+(-[a-z0-9]+)*$`)

// ProfileSort is the name of a profile's sort (see Filter.Sort).
func ProfileSort(profile string) string { return profileSortPrefix + profile }

// SortProfile is the profile a sort goes by, and whether the sort is a
// profile's at all. Only a name a profile can have counts (ProfileName
// makes them): the name becomes part of the query.
func SortProfile(sort string) (string, bool) {
	name, ok := strings.CutPrefix(sort, profileSortPrefix)
	if !ok || name == GeneralProfile || len(name) > 40 || !profileSlug.MatchString(name) {
		return "", false
	}
	return name, true
}

// profileKey is the SQL expression of a photo's score for the profile a
// sort goes by (NULL: none), and whether the sort is a profile's. It
// holds no comma and no " BY ", which Filter.order and qualify rely on.
func profileKey(sort string) (string, bool) {
	name, ok := SortProfile(sort)
	if !ok {
		return "", false
	}
	return `(SELECT score FROM profile_scores WHERE photo_id = photos.id AND profile = '` + name + `')`, true
}

// KnownSort is sort, unless it is the sort of a profile there is none of
// (removed since a link was made): then "overall", as for any unknown
// sort.
func (s *Store) KnownSort(sort string) (string, error) {
	name, ok := SortProfile(sort)
	if !ok {
		return sort, nil
	}
	p, err := s.Profile(name)
	if err != nil {
		return sort, err
	}
	if p == nil {
		return "overall", nil
	}
	return sort, nil
}

// ProfileScoresOf returns a profile's score of each of the photos ids
// that has one.
func (s *Store) ProfileScoresOf(profile string, ids []int64) (map[int64]float64, error) {
	out := map[int64]float64{}
	for start := 0; start < len(ids); start += 500 {
		chunk := ids[start:min(len(ids), start+500)]
		rows, err := s.DB.Query(`SELECT photo_id, score FROM profile_scores WHERE profile = ? AND photo_id IN (`+
			strings.TrimSuffix(strings.Repeat("?,", len(chunk)), ",")+`)`, append([]any{profile}, int64sToAny(chunk)...)...)
		if err != nil {
			return nil, err
		}
		for rows.Next() {
			var id int64
			var v float64
			if err := rows.Scan(&id, &v); err != nil {
				rows.Close()
				return nil, err
			}
			out[id] = v
		}
		err = rows.Err()
		rows.Close()
		if err != nil {
			return nil, err
		}
	}
	return out, nil
}
