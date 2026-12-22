package store

import (
	"database/sql"
	"errors"
	"fmt"
	"strings"
	"time"
)

// ErrNotDecided means the deciders no longer agree on the flag a move was
// made for (one changed or cleared theirs meanwhile): the move is undone.
var ErrNotDecided = errors.New("the photo is no longer flagged that way")

// Flags: what an account wants done with a photo: keep it, move it to slow
// storage, or delete it. Each account has its own, as with stars (user_id 0
// is the one shared list of a server without accounts). Only the deciders'
// flags (the active admins; user 0 without accounts) count when files are
// moved: a photo is decided when every decider who flagged it gave the same
// flag. Other accounts' flags are suggestions an admin reviews.

// Flag values.
const (
	FlagNone   = 0
	FlagKeep   = 1
	FlagSlow   = 2
	FlagDelete = 3
	// MoveRestored is the kind flag_moves gives a photo moved back from the
	// delete location (not a flag anyone gives)
	MoveRestored = 4
)

var flagNames = [...]string{"", "keep", "slow", "delete"}

// FlagName is a flag's name ("" for none or unknown).
func FlagName(f int) string {
	if f < 0 || f >= len(flagNames) {
		return ""
	}
	return flagNames[f]
}

// FlagByName is the flag called name (FlagNone if there is none).
func FlagByName(name string) int {
	for f, n := range flagNames {
		if f != FlagNone && n == name {
			return f
		}
	}
	return FlagNone
}

// SetFlag sets user's flag on a photo (FlagNone clears it). Setting the
// flag it has, or clearing none, changes nothing; a photo that does not
// exist is ErrNoPhoto either way.
func (s *Store) SetFlag(user, photo int64, flag int) error {
	if flag != FlagNone && FlagName(flag) == "" {
		return fmt.Errorf("unknown flag %d", flag)
	}
	var res sql.Result
	var err error
	if flag == FlagNone {
		res, err = s.DB.Exec(`DELETE FROM flags WHERE user_id = ? AND photo_id = ?`, user, photo)
	} else {
		res, err = s.DB.Exec(`INSERT INTO flags (user_id, photo_id, flag, at) SELECT ?, id, ?, ? FROM photos WHERE id = ?
			ON CONFLICT (user_id, photo_id) DO UPDATE SET flag = excluded.flag, at = excluded.at WHERE flag != excluded.flag`,
			user, flag, time.Now().Unix(), photo)
	}
	if err != nil {
		return err
	}
	if n, _ := res.RowsAffected(); n == 0 {
		var ok bool
		if err := s.DB.QueryRow(`SELECT EXISTS(SELECT 1 FROM photos WHERE id = ?)`, photo).Scan(&ok); err != nil {
			return err
		}
		if !ok {
			return ErrNoPhoto
		}
	}
	return nil
}

// Flags returns user's flag on each of ids that has one.
func (s *Store) Flags(user int64, ids []int64) (map[int64]int, error) {
	out := map[int64]int{}
	for start := 0; start < len(ids); start += 500 {
		chunk := ids[start:min(len(ids), start+500)]
		rows, err := s.DB.Query(`SELECT photo_id, flag FROM flags WHERE user_id = ? AND photo_id IN (`+placeholders(len(chunk))+`)`,
			append([]any{user}, int64sToAny(chunk)...)...)
		if err != nil {
			return nil, err
		}
		for rows.Next() {
			var id int64
			var f int
			if err := rows.Scan(&id, &f); err != nil {
				rows.Close()
				return nil, err
			}
			out[id] = f
		}
		rows.Close()
		if err := rows.Err(); err != nil {
			return nil, err
		}
	}
	return out, nil
}

// queryer is a database or a transaction on it.
type queryer interface {
	Query(query string, args ...any) (*sql.Rows, error)
	QueryRow(query string, args ...any) *sql.Row
}

// Deciders are the accounts whose flags decide what is moved: the active
// admins, or the shared list (0) when there are no accounts.
func (s *Store) Deciders() ([]int64, error) { return deciders(s.DB) }

// deciders reads the deciders as q sees them: inside a transaction, the
// ones of the moment it decides for (an admin disabled or demoted just
// before no longer counts).
func deciders(q queryer) ([]int64, error) {
	var n int
	if err := q.QueryRow(`SELECT COUNT(*) FROM users`).Scan(&n); err != nil {
		return nil, err
	}
	if n == 0 {
		return []int64{0}, nil
	}
	rows, err := q.Query(`SELECT id FROM users WHERE role = ? AND disabled_at IS NULL ORDER BY id`, RoleAdmin)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []int64
	for rows.Next() {
		var id int64
		if err := rows.Scan(&id); err != nil {
			return nil, err
		}
		out = append(out, id)
	}
	return out, rows.Err()
}

// Review lists (ReviewPage's kind).
const (
	ReviewTodo     = "todo"     // flagged by others, by no decider yet
	ReviewSlow     = "slow"     // decided: to slow storage
	ReviewDelete   = "delete"   // decided: to the delete location
	ReviewKeep     = "keep"     // decided: keep
	ReviewConflict = "conflict" // the deciders disagree: nothing is moved
)

// ReviewKinds lists the review lists in the order they are shown.
var ReviewKinds = []string{ReviewTodo, ReviewSlow, ReviewDelete, ReviewKeep, ReviewConflict}

// reviewSQL is a query giving (photo_id, at) for a review list, and its
// arguments: at is when the list's newest flag on the photo was set.
func (s *Store) reviewSQL(kind string) (string, []any, error) {
	ds, err := s.Deciders()
	if err != nil {
		return "", nil, err
	}
	in := "(" + placeholders(len(ds)) + ")"
	if len(ds) == 0 {
		in = "(NULL)" // accounts, but no active admin: nobody decides
	}
	args := int64sToAny(ds)
	decided := `SELECT photo_id, MIN(flag) AS lo, MAX(flag) AS hi, MAX(at) AS at FROM flags WHERE user_id IN ` + in + ` GROUP BY photo_id`
	switch kind {
	case ReviewTodo:
		return `SELECT photo_id, MAX(at) AS at FROM flags WHERE user_id NOT IN ` + in + `
			AND photo_id NOT IN (SELECT photo_id FROM flags WHERE user_id IN ` + in + `) GROUP BY photo_id`, append(args, args...), nil
	case ReviewConflict:
		return `SELECT photo_id, at FROM (` + decided + `) WHERE lo != hi`, args, nil
	case ReviewSlow, ReviewDelete, ReviewKeep:
		return `SELECT photo_id, at FROM (` + decided + `) WHERE lo = hi AND lo = ?`, append(args, FlagByName(kind)), nil
	}
	return "", nil, fmt.Errorf("unknown review list %q", kind)
}

// ReviewCounts is how many photos each review list holds.
func (s *Store) ReviewCounts() (map[string]int, error) {
	out := map[string]int{}
	for _, k := range ReviewKinds {
		q, args, err := s.reviewSQL(k)
		if err != nil {
			return nil, err
		}
		var n int
		if err := s.DB.QueryRow(`SELECT COUNT(*) FROM (`+q+`)`, args...).Scan(&n); err != nil {
			return nil, err
		}
		out[k] = n
	}
	return out, nil
}

// FlagBy is one account's flag on a photo.
type FlagBy struct {
	UserID  int64
	User    string // the account's name ("" for the shared list)
	Flag    int
	At      int64
	Decider bool // the account's flags decide (an active admin, or the shared list)
}

// ReviewItem is a photo on a review list, with everyone's flags on it
// (deciders first, then by name).
type ReviewItem struct {
	Photo Photo
	Flags []FlagBy
}

// ReviewPage returns a page of a review list, most recently flagged first,
// and how many photos the list holds.
func (s *Store) ReviewPage(kind string, limit, offset int) ([]ReviewItem, int, error) {
	q, args, err := s.reviewSQL(kind)
	if err != nil {
		return nil, 0, err
	}
	var total int
	if err := s.DB.QueryRow(`SELECT COUNT(*) FROM (`+q+`)`, args...).Scan(&total); err != nil {
		return nil, 0, err
	}
	rows, err := s.DB.Query(`SELECT photo_id FROM (`+q+`) ORDER BY at DESC, photo_id DESC LIMIT ? OFFSET ?`, append(args, limit, offset)...)
	if err != nil {
		return nil, 0, err
	}
	var ids []int64
	for rows.Next() {
		var id int64
		if err := rows.Scan(&id); err != nil {
			rows.Close()
			return nil, 0, err
		}
		ids = append(ids, id)
	}
	rows.Close()
	if err := rows.Err(); err != nil {
		return nil, 0, err
	}
	ps, err := s.Photos(ids)
	if err != nil {
		return nil, 0, err
	}
	by, err := s.flagsOn(ids)
	if err != nil {
		return nil, 0, err
	}
	out := make([]ReviewItem, 0, len(ps))
	for _, p := range ps {
		out = append(out, ReviewItem{Photo: p, Flags: by[p.ID]})
	}
	return out, total, nil
}

// flagsOn returns every account's flag on the photos, per photo: deciders
// first, then by name.
func (s *Store) flagsOn(ids []int64) (map[int64][]FlagBy, error) {
	ds, err := s.Deciders()
	if err != nil {
		return nil, err
	}
	decider := map[int64]bool{}
	for _, d := range ds {
		decider[d] = true
	}
	out := map[int64][]FlagBy{}
	for start := 0; start < len(ids); start += 500 {
		chunk := ids[start:min(len(ids), start+500)]
		rows, err := s.DB.Query(`SELECT f.photo_id, f.user_id, COALESCE(u.name, ''), f.flag, f.at FROM flags f
			LEFT JOIN users u ON u.id = f.user_id WHERE f.photo_id IN (`+placeholders(len(chunk))+`)
			ORDER BY f.photo_id, COALESCE(u.name, ''), f.user_id`, int64sToAny(chunk)...)
		if err != nil {
			return nil, err
		}
		for rows.Next() {
			var id int64
			var f FlagBy
			if err := rows.Scan(&id, &f.UserID, &f.User, &f.Flag, &f.At); err != nil {
				rows.Close()
				return nil, err
			}
			f.Decider = decider[f.UserID]
			out[id] = append(out[id], f)
		}
		rows.Close()
		if err := rows.Err(); err != nil {
			return nil, err
		}
	}
	for id, fs := range out { // deciders first (stable: names stay in order)
		var a, b []FlagBy
		for _, f := range fs {
			if f.Decider {
				a = append(a, f)
			} else {
				b = append(b, f)
			}
		}
		out[id] = append(a, b...)
	}
	return out, nil
}

// DecidedPhoto is a photo the deciders agreed to move, as catalogued.
type DecidedPhoto struct {
	ID          int64
	Path        string
	Size, MTime int64
	Fingerprint string
	By          string // who decided: the deciders' names, comma-separated ("" for the shared list)
}

// Decided lists the photos decided as flag (FlagSlow or FlagDelete), by id.
func (s *Store) Decided(flag int) ([]DecidedPhoto, error) {
	q, args, err := s.reviewSQL(FlagName(flag))
	if err != nil {
		return nil, err
	}
	rows, err := s.DB.Query(`SELECT p.id, p.path, p.size, p.mtime, p.fingerprint FROM photos p
		JOIN (`+q+`) d ON d.photo_id = p.id ORDER BY p.id`, args...)
	if err != nil {
		return nil, err
	}
	var out []DecidedPhoto
	var ids []int64
	for rows.Next() {
		var p DecidedPhoto
		if err := rows.Scan(&p.ID, &p.Path, &p.Size, &p.MTime, &p.Fingerprint); err != nil {
			rows.Close()
			return nil, err
		}
		out = append(out, p)
		ids = append(ids, p.ID)
	}
	rows.Close()
	if err := rows.Err(); err != nil {
		return nil, err
	}
	by, err := s.flagsOn(ids)
	if err != nil {
		return nil, err
	}
	for i := range out {
		var names []string
		for _, f := range by[out[i].ID] {
			if f.Decider && f.User != "" {
				names = append(names, f.User)
			}
		}
		out[i].By = strings.Join(names, ", ")
	}
	return out, nil
}

// decidedIn reports whether, as tx sees it now, every decider who flagged
// the photo gave it flag (and at least one did). Who decides is read in tx
// too.
func decidedIn(tx *sql.Tx, id int64, flag int) (bool, error) {
	deciders, err := deciders(tx)
	if err != nil || len(deciders) == 0 {
		return false, err
	}
	var lo, hi sql.NullInt64
	err = tx.QueryRow(`SELECT MIN(flag), MAX(flag) FROM flags WHERE photo_id = ? AND user_id IN (`+placeholders(len(deciders))+`)`,
		append([]any{id}, int64sToAny(deciders)...)...).Scan(&lo, &hi)
	if err != nil {
		return false, err
	}
	return lo.Valid && lo.Int64 == int64(flag) && hi.Int64 == int64(flag), nil
}

// StillDecided reports whether the photo is decided as flag right now.
func (s *Store) StillDecided(id int64, flag int) (bool, error) {
	tx, err := s.DB.Begin()
	if err != nil {
		return false, err
	}
	defer tx.Rollback()
	return decidedIn(tx, id, flag)
}

// AcceptSuggestions gives user's flag to each of the photos ids that, as
// one transaction sees them, still waits to be decided (no decider has
// flagged it) and whose other flags all agree: the flag they suggest. It
// returns how many it flagged. A photo a decider flagged or cleared
// meanwhile, or whose suggestions differ, is left as it is.
func (s *Store) AcceptSuggestions(user int64, ids []int64) (int, error) {
	tx, err := s.DB.Begin()
	if err != nil {
		return 0, err
	}
	defer tx.Rollback()
	ds, err := deciders(tx)
	if err != nil {
		return 0, err
	}
	decider := map[int64]bool{}
	for _, d := range ds {
		decider[d] = true
	}
	n := 0
	now := time.Now().Unix()
	for _, id := range ids {
		rows, err := tx.Query(`SELECT user_id, flag FROM flags WHERE photo_id = ?`, id)
		if err != nil {
			return 0, err
		}
		suggested, ok := FlagNone, true
		for rows.Next() {
			var u int64
			var f int
			if err := rows.Scan(&u, &f); err != nil {
				rows.Close()
				return 0, err
			}
			switch {
			case decider[u]:
				ok = false // decided, or in dispute: not a suggestion to accept
			case suggested != FlagNone && f != suggested:
				ok = false // the suggestions differ
			default:
				suggested = f
			}
		}
		rows.Close()
		if err := rows.Err(); err != nil {
			return 0, err
		}
		if !ok || suggested == FlagNone {
			continue
		}
		if _, err := tx.Exec(`INSERT INTO flags (user_id, photo_id, flag, at) VALUES (?, ?, ?, ?)
			ON CONFLICT (user_id, photo_id) DO UPDATE SET flag = excluded.flag, at = excluded.at`, user, id, suggested, now); err != nil {
			return 0, err
		}
		n++
	}
	return n, tx.Commit()
}

// MoveStarted is a move under way: noted before a photo's file is touched
// and taken away once the catalogue has the move, or once the file is
// (still, or again) where it was. One that outlives a run was cut short:
// only then may a file found at To be taken for this photo's.
type MoveStarted struct {
	Photo    int64
	Kind     int // FlagSlow or FlagDelete
	From, To string
	// Token is that of the location To is in, or "" for a move noted by a
	// version of Archivis that did not record it.
	Token string
}

// StartMove notes that the photo's file is about to be moved from from to
// to, in the current location for flag kind.
func (s *Store) StartMove(photo int64, kind int, from, to string) error {
	token := ""
	if l := s.FlagLocation(kind); l.Dir != "" && InDir(to, l.Dir) {
		token = l.Token
	}
	_, err := s.DB.Exec(`INSERT OR REPLACE INTO flag_moving (photo_id, kind, from_path, to_path, at, token) VALUES (?, ?, ?, ?, ?, ?)`,
		photo, kind, from, to, time.Now().Unix(), token)
	return err
}

// EndMove takes the note away: the file was not moved, or was put back.
func (s *Store) EndMove(photo int64) error {
	_, err := s.DB.Exec(`DELETE FROM flag_moving WHERE photo_id = ?`, photo)
	return err
}

// MovesStarted lists the moves noted and not finished, by photo.
func (s *Store) MovesStarted() ([]MoveStarted, error) {
	rows, err := s.DB.Query(`SELECT photo_id, kind, from_path, to_path, token FROM flag_moving ORDER BY photo_id`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []MoveStarted
	for rows.Next() {
		var m MoveStarted
		if err := rows.Scan(&m.Photo, &m.Kind, &m.From, &m.To, &m.Token); err != nil {
			return nil, err
		}
		out = append(out, m)
	}
	return out, rows.Err()
}

// FlagMove is a file moved on a decision.
type FlagMove struct {
	At       int64
	Kind     int // FlagSlow or FlagDelete
	From, To string
	Decided  string // who decided
}

// MovedToSlow records that the photo's file now is at newPath, in slow
// storage: its path changes, the flags on it are cleared (they are done)
// and the move is logged. Only if the photo is still at from and still
// decided for slow storage: ErrNotDecided if a decider changed their flag
// while the file was being moved (the caller puts the file back).
func (s *Store) MovedToSlow(id int64, from, newPath string, mtime int64, decided string) error {
	tx, err := s.DB.Begin()
	if err != nil {
		return err
	}
	defer tx.Rollback()
	if ok, err := decidedIn(tx, id, FlagSlow); err != nil {
		return err
	} else if !ok {
		return ErrNotDecided
	}
	r, err := tx.Exec(`UPDATE photos SET path = ?, mtime = ? WHERE id = ? AND path = ?`, newPath, mtime, id, from)
	if err != nil {
		return err
	}
	if n, _ := r.RowsAffected(); n == 0 {
		return fmt.Errorf("photo %d is no longer catalogued at %s", id, from)
	}
	if _, err := tx.Exec(`DELETE FROM flags WHERE photo_id = ?`, id); err != nil {
		return err
	}
	if _, err := tx.Exec(`DELETE FROM flag_moving WHERE photo_id = ?`, id); err != nil { // done
		return err
	}
	if err := logMove(tx, FlagSlow, from, newPath, decided); err != nil {
		return err
	}
	return tx.Commit()
}

// MovedToSlowFrom is where the photo now at path was catalogued when it was
// moved there, to slow storage (the latest such move recorded), or "" if
// no move to path is recorded.
func (s *Store) MovedToSlowFrom(path string) (string, error) {
	var from string
	err := s.DB.QueryRow(`SELECT from_path FROM flag_moves WHERE kind = ? AND to_path = ? ORDER BY id DESC LIMIT 1`, FlagSlow, path).Scan(&from)
	if errors.Is(err, sql.ErrNoRows) {
		return "", nil
	}
	return from, err
}

// MovedToDelete records that the photo's file was moved to the delete
// location, at to: the photo leaves the catalogue as a pruned one does
// (what a person gave it passes to an identical photo still there, if
// any; res counts that), and the move is logged. Only if the photo is still
// at from and still decided for deletion (else ErrNotDecided, as for
// MovedToSlow). A restore moves it back to from.
func (s *Store) MovedToDelete(id int64, from, to, decided string) (PruneResult, error) {
	return s.MovedToDeleteFrom(id, from, "", to, decided)
}

// MovedToDeleteFrom is MovedToDelete for a photo whose restore goes back to
// back (its collection, for one in slow storage), not to from ("" for
// from).
func (s *Store) MovedToDeleteFrom(id int64, from, back, to, decided string) (PruneResult, error) {
	var res PruneResult
	tx, err := s.DB.Begin()
	if err != nil {
		return res, err
	}
	defer tx.Rollback()
	if ok, err := decidedIn(tx, id, FlagDelete); err != nil {
		return res, err
	} else if !ok {
		return res, ErrNotDecided
	}
	var cur string
	switch err := tx.QueryRow(`SELECT path FROM photos WHERE id = ?`, id).Scan(&cur); {
	case err != nil:
		return res, err
	case cur != from:
		return res, fmt.Errorf("photo %d is no longer catalogued at %s", id, from)
	}
	// what people gave it, kept for a restore: before an identical
	// photo is handed its ratings
	// one reading of the clock for the record and the move's row, which
	// finds the record by it (DeletedAt)
	now := time.Now().Unix()
	if err := keepDeleted(tx, id, back, to, decided, now); err != nil {
		return res, err
	}
	if err := moveToTwin(tx, from, map[string]bool{from: true}, &res); err != nil {
		return res, err
	}
	if _, err := tx.Exec(`DELETE FROM photos WHERE id = ?`, id); err != nil {
		return res, err
	}
	if err := logMoveAt(tx, FlagDelete, from, to, decided, now); err != nil {
		return res, err
	}
	res.Gone = []string{from}
	return res, tx.Commit()
}

func logMove(tx *sql.Tx, kind int, from, to, decided string) error {
	return logMoveAt(tx, kind, from, to, decided, time.Now().Unix())
}

func logMoveAt(tx *sql.Tx, kind int, from, to, decided string, at int64) error {
	_, err := tx.Exec(`INSERT INTO flag_moves (at, kind, from_path, to_path, decided) VALUES (?, ?, ?, ?, ?)`,
		at, kind, from, to, decided)
	return err
}

// FlagMoves returns a page of the moves, newest first, and how many there
// are.
func (s *Store) FlagMoves(limit, offset int) ([]FlagMove, int, error) {
	var total int
	if err := s.DB.QueryRow(`SELECT COUNT(*) FROM flag_moves`).Scan(&total); err != nil {
		return nil, 0, err
	}
	rows, err := s.DB.Query(`SELECT at, kind, from_path, to_path, decided FROM flag_moves ORDER BY id DESC LIMIT ? OFFSET ?`, limit, offset)
	if err != nil {
		return nil, 0, err
	}
	defer rows.Close()
	var out []FlagMove
	for rows.Next() {
		var m FlagMove
		if err := rows.Scan(&m.At, &m.Kind, &m.From, &m.To, &m.Decided); err != nil {
			return nil, 0, err
		}
		out = append(out, m)
	}
	return out, total, rows.Err()
}

// The locations files are moved to, set by the operator (archivis flags
// set-cold / set-delete).

// FlagLocation is where a flag's files are moved to.
type FlagLocation struct {
	Dir string // an absolute folder, symlinks resolved; "" when not set
	// Token is the random text the location's marker file must hold: a
	// folder with a marker from elsewhere, or with none (a drive not
	// mounted), is not the location that was set.
	Token string
	// SystemDisk: the operator said the folder is on the disk the system
	// (or the catalogue, or the home folder) is on. Otherwise finding it
	// there means its drive is not mounted.
	SystemDisk bool
}

var flagDirKeys = map[int]string{FlagSlow: "flags_cold", FlagDelete: "flags_delete"}

// FlagLocation is the location for a flag (FlagSlow: slow storage;
// FlagDelete: the delete location).
func (s *Store) FlagLocation(flag int) FlagLocation {
	k, ok := flagDirKeys[flag]
	if !ok {
		return FlagLocation{}
	}
	return FlagLocation{Dir: s.GetMeta(k + "_dir"), Token: s.GetMeta(k + "_token"), SystemDisk: s.GetMeta(k+"_system") == "1"}
}

// FlagDir is the folder of a flag's location, or "".
func (s *Store) FlagDir(flag int) string { return s.FlagLocation(flag).Dir }

// SetFlagLocation sets a flag's location (the zero value unsets it).
func (s *Store) SetFlagLocation(flag int, l FlagLocation) error {
	k, ok := flagDirKeys[flag]
	if !ok {
		return fmt.Errorf("flag %d has no location", flag)
	}
	system := ""
	if l.SystemDisk {
		system = "1"
	}
	tx, err := s.DB.Begin()
	if err != nil {
		return err
	}
	defer tx.Rollback()
	for key, v := range map[string]string{k + "_dir": l.Dir, k + "_token": l.Token, k + "_system": system} {
		if _, err := tx.Exec(`INSERT OR REPLACE INTO meta (key, value) VALUES (?, ?)`, key, v); err != nil {
			return err
		}
	}
	return tx.Commit()
}

// File is the path of the catalogue's database file ("" if unknown).
func (s *Store) File() string {
	var file string
	s.DB.QueryRow(`SELECT file FROM pragma_database_list WHERE name = 'main'`).Scan(&file)
	return file
}
