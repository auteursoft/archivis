package store

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"time"
)

// Sets: photos people put together by hand, from any folder (collection).
// Each belongs to the account that made it, and is private to it until its
// owner shares it; a shared set is seen by everyone. Admins see every set
// and may change any. Without accounts there is one owner, everyone (0),
// and every set is everyone's. A set made then is no account's once there
// are accounts: everyone still sees it, as a shared one, admins change it,
// and GiveSet hands it to an account.

// Set is a set of photos, with how many it holds and its best photo.
type Set struct {
	ID        int64
	Owner     int64  // the account (0: everyone, without accounts)
	OwnerName string // its name ("" without accounts)
	Name      string
	Shared    bool
	Count     int
	CoverID   int64  // its best photo (0: empty)
	Cover     string // that photo's fingerprint, for its thumbnail
	CreatedAt int64
	UpdatedAt int64
}

// SetViewer is who looks at sets.
type SetViewer struct {
	User     int64 // the account (0 without accounts)
	Admin    bool
	Accounts bool // the catalogue has accounts
}

// Owns reports whether the set is v's own: the one their account made, or
// was given; all without accounts. A set from before accounts is no
// account's.
func (v SetViewer) Owns(s *Set) bool {
	return s != nil && (!v.Accounts || (s.Owner != 0 && s.Owner == v.User))
}

// Unowned reports whether the set is no account's though there are
// accounts: it was made before the first one.
func (v SetViewer) Unowned(s *Set) bool {
	return s != nil && v.Accounts && s.Owner == 0
}

// CanSee reports whether v may see the set: their own, a shared one, one
// from before accounts, any for an admin, all without accounts.
func (v SetViewer) CanSee(s *Set) bool {
	return v.Owns(s) || (s != nil && (s.Shared || s.Owner == 0 || v.Admin))
}

// CanEdit reports whether v may change the set: their own, any for an
// admin, all without accounts.
func (v SetViewer) CanEdit(s *Set) bool {
	return v.Owns(s) || (s != nil && v.Admin)
}

// MaxSetName is the longest set name, in bytes.
const MaxSetName = 200

// ErrSetExists: the owner already has a set of that name.
var ErrSetExists = errors.New("you already have a set of that name")

// setName is name on one line, without stray spaces, checked.
func setName(name string) (string, error) {
	name = strings.Join(strings.Fields(name), " ")
	switch {
	case name == "":
		return "", errors.New("a set needs a name")
	case len(name) > MaxSetName:
		return "", fmt.Errorf("a set name may be at most %d bytes", MaxSetName)
	}
	return name, nil
}

func isUnique(err error) bool {
	return err != nil && strings.Contains(err.Error(), "UNIQUE constraint failed")
}

// CreateSet makes an empty set for owner and returns its id.
func (s *Store) CreateSet(owner int64, name string) (int64, error) {
	name, err := setName(name)
	if err != nil {
		return 0, err
	}
	now := time.Now().Unix()
	r, err := s.DB.Exec(`INSERT INTO sets (owner_id, name, name_key, created_at, updated_at) VALUES (?, ?, ?, ?, ?)`, owner, name, NameKey(name), now, now)
	if isUnique(err) {
		return 0, ErrSetExists
	}
	if err != nil {
		return 0, err
	}
	return r.LastInsertId()
}

const setCols = `s.id, s.owner_id, COALESCE(u.name, ''), s.name, s.shared, s.created_at, s.updated_at,
	(SELECT COUNT(*) FROM set_photos c WHERE c.set_id = s.id),
	COALESCE((SELECT p.id || ' ' || p.fingerprint FROM set_photos c JOIN photos p ON p.id = c.photo_id
		WHERE c.set_id = s.id ORDER BY p.overall DESC, p.id LIMIT 1), '')`

func (s *Store) querySets(where string, args ...any) ([]Set, error) {
	rows, err := s.DB.Query(`SELECT `+setCols+` FROM sets s LEFT JOIN users u ON u.id = s.owner_id `+where, args...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []Set
	for rows.Next() {
		var x Set
		var cover string
		if err := rows.Scan(&x.ID, &x.Owner, &x.OwnerName, &x.Name, &x.Shared, &x.CreatedAt, &x.UpdatedAt, &x.Count, &cover); err != nil {
			return nil, err
		}
		if id, fp, ok := strings.Cut(cover, " "); ok {
			fmt.Sscan(id, &x.CoverID)
			x.Cover = fp
		}
		out = append(out, x)
	}
	return out, rows.Err()
}

// Set is one set, by id (nil if there is none).
func (s *Store) Set(id int64) (*Set, error) {
	xs, err := s.querySets(`WHERE s.id = ?`, id)
	if err != nil || len(xs) == 0 {
		return nil, err
	}
	return &xs[0], nil
}

// SetByName is owner's set of that name (any case), or nil.
func (s *Store) SetByName(owner int64, name string) (*Set, error) {
	name, err := setName(name)
	if err != nil {
		return nil, err
	}
	xs, err := s.querySets(`WHERE s.owner_id = ? AND s.name_key = ?`, owner, NameKey(name))
	if err != nil || len(xs) == 0 {
		return nil, err
	}
	return &xs[0], nil
}

// VisibleSets lists the sets v may see (CanSee): their own first, then the
// others, each most recently changed first.
func (s *Store) VisibleSets(v SetViewer) ([]Set, error) {
	return s.querySets(`WHERE ? = 0 OR s.owner_id = ? OR s.shared = 1 OR s.owner_id = 0 OR ? = 1
		ORDER BY s.owner_id != ?, s.updated_at DESC, s.id DESC`, v.Accounts, v.User, v.Admin, v.User)
}

// OwnSets lists the sets photos are added to from other pages, most
// recently changed first: v's own (all of them, without accounts) and,
// for an admin, those from before accounts, which are no account's.
func (s *Store) OwnSets(v SetViewer) ([]Set, error) {
	return s.querySets(`WHERE ? = 0 OR (s.owner_id = ? AND s.owner_id != 0) OR (s.owner_id = 0 AND ? = 1)
		ORDER BY s.updated_at DESC, s.id DESC`, v.Accounts, v.User, v.Admin)
}

// SetsWithPhoto lists the sets v may see that hold the photo.
func (s *Store) SetsWithPhoto(photo int64, v SetViewer) ([]Set, error) {
	return s.querySets(`WHERE s.id IN (SELECT set_id FROM set_photos WHERE photo_id = ?)
		AND (? = 0 OR s.owner_id = ? OR s.shared = 1 OR s.owner_id = 0 OR ? = 1)
		ORDER BY s.owner_id != ?, s.name COLLATE NOCASE`, photo, v.Accounts, v.User, v.Admin, v.User)
}

func (s *Store) touchSet(tx interface {
	Exec(string, ...any) (sql.Result, error)
}, id int64) error {
	_, err := tx.Exec(`UPDATE sets SET updated_at = ? WHERE id = ?`, time.Now().Unix(), id)
	return err
}

// RenameSet renames a set.
func (s *Store) RenameSet(id int64, name string) error {
	name, err := setName(name)
	if err != nil {
		return err
	}
	_, err = s.DB.Exec(`UPDATE sets SET name = ?, name_key = ?, updated_at = ? WHERE id = ?`, name, NameKey(name), time.Now().Unix(), id)
	if isUnique(err) {
		return errors.New("its owner already has a set of that name")
	}
	return err
}

// ShareSet shares a set with everyone, or makes it private again.
func (s *Store) ShareSet(id int64, shared bool) error {
	_, err := s.DB.Exec(`UPDATE sets SET shared = ?, updated_at = ? WHERE id = ?`, shared, time.Now().Unix(), id)
	return err
}

// ErrSetNameTaken: the account a set would go to has one of its name.
var ErrSetNameTaken = errors.New("that account already has a set of that name")

// GiveSet hands a set to the account owner: one made before accounts, or
// another account's. Whether it is shared stays as it was.
func (s *Store) GiveSet(id, owner int64) error {
	r, err := s.DB.Exec(`UPDATE sets SET owner_id = ?, updated_at = ? WHERE id = ? AND EXISTS (SELECT 1 FROM users WHERE id = ?)`,
		owner, time.Now().Unix(), id, owner)
	if isUnique(err) {
		return ErrSetNameTaken
	}
	if err != nil {
		return err
	}
	if n, _ := r.RowsAffected(); n == 0 {
		return errors.New("no such set, or no such account")
	}
	return nil
}

// DeleteSet deletes a set (its photos stay catalogued).
func (s *Store) DeleteSet(id int64) error {
	_, err := s.DB.Exec(`DELETE FROM sets WHERE id = ?`, id)
	return err
}

// AddToSet adds photos to a set, as added by the account by, and returns
// how many were not in it already (photos not catalogued are skipped).
func (s *Store) AddToSet(id, by int64, photos []int64) (int, error) {
	tx, err := s.DB.Begin()
	if err != nil {
		return 0, err
	}
	defer tx.Rollback()
	var exists bool
	if err := tx.QueryRow(`SELECT EXISTS (SELECT 1 FROM sets WHERE id = ?)`, id).Scan(&exists); err != nil {
		return 0, err
	}
	if !exists {
		return 0, errors.New("no such set")
	}
	now := time.Now().Unix()
	n := 0
	for start := 0; start < len(photos); start += 500 {
		chunk := photos[start:min(len(photos), start+500)]
		r, err := tx.Exec(`INSERT OR IGNORE INTO set_photos (set_id, photo_id, added_by, added_at)
			SELECT ?, id, ?, ? FROM photos WHERE id IN (`+placeholders(len(chunk))+`)`,
			append([]any{id, by, now}, int64sToAny(chunk)...)...)
		if err != nil {
			return 0, err
		}
		m, _ := r.RowsAffected()
		n += int(m)
	}
	if n > 0 {
		if err := s.touchSet(tx, id); err != nil {
			return 0, err
		}
	}
	return n, tx.Commit()
}

// RemoveFromSet takes photos out of a set and returns how many were in it.
func (s *Store) RemoveFromSet(id int64, photos []int64) (int, error) {
	tx, err := s.DB.Begin()
	if err != nil {
		return 0, err
	}
	defer tx.Rollback()
	n := 0
	for start := 0; start < len(photos); start += 500 {
		chunk := photos[start:min(len(photos), start+500)]
		r, err := tx.Exec(`DELETE FROM set_photos WHERE set_id = ? AND photo_id IN (`+placeholders(len(chunk))+`)`,
			append([]any{id}, int64sToAny(chunk)...)...)
		if err != nil {
			return 0, err
		}
		m, _ := r.RowsAffected()
		n += int(m)
	}
	if n > 0 {
		if err := s.touchSet(tx, id); err != nil {
			return 0, err
		}
	}
	return n, tx.Commit()
}

// InSet returns which of ids are in the set.
func (s *Store) InSet(id int64, ids []int64) (map[int64]bool, error) {
	out := map[int64]bool{}
	for start := 0; start < len(ids); start += 500 {
		chunk := ids[start:min(len(ids), start+500)]
		rows, err := s.DB.Query(`SELECT photo_id FROM set_photos WHERE set_id = ? AND photo_id IN (`+placeholders(len(chunk))+`)`,
			append([]any{id}, int64sToAny(chunk)...)...)
		if err != nil {
			return nil, err
		}
		for rows.Next() {
			var p int64
			if err := rows.Scan(&p); err != nil {
				rows.Close()
				return nil, err
			}
			out[p] = true
		}
		rows.Close()
		if err := rows.Err(); err != nil {
			return nil, err
		}
	}
	return out, nil
}

// fillSetKeys gives sets made before names had their key (NameKey) one,
// before the index that keeps them unique is made, renaming any whose key
// another of its owner's sets already has; it drops the index on names in
// ASCII case that it replaces.
func fillSetKeys(db *sql.DB) error {
	if _, err := db.Exec(`DROP INDEX IF EXISTS sets_owner_name`); err != nil {
		return err
	}
	rows, err := db.Query(`SELECT id, owner_id, name, name_key FROM sets ORDER BY id`)
	if err != nil {
		if strings.Contains(err.Error(), "no such table") {
			return nil // a new catalogue: the schema makes it
		}
		return err
	}
	type set struct {
		id, owner int64
		name, key string
	}
	var all []set
	for rows.Next() {
		var x set
		if err := rows.Scan(&x.id, &x.owner, &x.name, &x.key); err != nil {
			rows.Close()
			return err
		}
		all = append(all, x)
	}
	rows.Close()
	if err := rows.Err(); err != nil {
		return err
	}
	// Names that were distinct in ASCII case (SQLite's NOCASE) can share a
	// key ("Ärzte", "ärzte"), and the unique index on keys would then stop
	// the catalogue opening. Each set keeps its own name if it can, the
	// oldest first; the others are renamed "NAME (2)", "NAME (3)", ...
	taken := map[int64]map[string]bool{}
	take := func(owner int64, key string) bool {
		if taken[owner] == nil {
			taken[owner] = map[string]bool{}
		}
		if taken[owner][key] {
			return false
		}
		taken[owner][key] = true
		return true
	}
	var todo, clash []set
	for _, x := range all {
		if x.key != "" {
			take(x.owner, x.key)
		} else {
			todo = append(todo, x)
		}
	}
	for _, x := range todo {
		if x.key = NameKey(x.name); take(x.owner, x.key) {
			if _, err := db.Exec(`UPDATE sets SET name_key = ? WHERE id = ?`, x.key, x.id); err != nil {
				return err
			}
		} else {
			clash = append(clash, x)
		}
	}
	for _, x := range clash {
		for n := 2; ; n++ {
			name := fmt.Sprintf("%s (%d)", x.name, n)
			if key := NameKey(name); take(x.owner, key) {
				if _, err := db.Exec(`UPDATE sets SET name = ?, name_key = ? WHERE id = ?`, name, key, x.id); err != nil {
					return err
				}
				break
			}
		}
	}
	return nil
}

// deletedPhotosSetIDs is the highest set id in the deleted photos' records
// of the sets they were in (0 for none). A record that can't be read
// names none.
func deletedPhotosSetIDs(ctx context.Context, tx *sql.Tx) (int64, error) {
	var there bool
	if err := tx.QueryRowContext(ctx, `SELECT EXISTS (SELECT 1 FROM sqlite_master WHERE type = 'table' AND name = 'deleted_photos')`).Scan(&there); err != nil || !there {
		return 0, err
	}
	rows, err := tx.QueryContext(ctx, `SELECT given FROM deleted_photos`)
	if err != nil {
		return 0, err
	}
	defer rows.Close()
	var high int64
	for rows.Next() {
		var given string
		if err := rows.Scan(&given); err != nil {
			return 0, err
		}
		var g Given
		if json.Unmarshal([]byte(given), &g) != nil {
			continue
		}
		for _, s := range g.Sets {
			high = max(high, s.Set)
		}
	}
	return high, rows.Err()
}

// moveSetPlaces puts photo to in every set photo from is in, as the clean-ups
// do before removing a copy for the photo it copies.
func moveSetPlaces(tx *sql.Tx, from, to int64) error {
	_, err := tx.Exec(`INSERT OR IGNORE INTO set_photos (set_id, photo_id, added_by, added_at)
		SELECT set_id, ?, added_by, added_at FROM set_photos WHERE photo_id = ?`, to, from)
	return err
}

// setIDGap is how far above the highest set id it can find
// setsAutoincrement starts new ids.
const setIDGap = 1000

// setsAutoincrement rebuilds, once, a sets table made before set ids were
// never given out again (AUTOINCREMENT), keeping every set and its photos.
// From the rebuild on no id is given out twice: SQLite keeps the highest
// it has given in sqlite_sequence, whatever is deleted since.
// The old table kept no such note, so the ids it gave to sets deleted
// since are known only from what still names one: a set left, or a
// deleted photo's record of the sets it was in (a restore puts it back in
// the set of that id, which must be no set made since). New ids start
// setIDGap above the highest of those. Nothing else in the catalogue holds
// a set's id once the set is gone: its places (set_photos) go with it.
// Outside the catalogue an id from the old table can live on in a page
// left open, or in a number someone kept, and one more than setIDGap
// above all the catalogue names can come round again. So a form names its
// set by the id and by when the set was made (setMeant in the web
// package), and a page from before the rebuild changes no set. A number
// typed by hand, on the command line or in an address, means the set that
// has it now.
// Foreign keys are off on its connection while it does (set_photos refers
// to the table), and checked before it commits.
func setsAutoincrement(db *sql.DB) error {
	var def string
	err := db.QueryRow(`SELECT sql FROM sqlite_master WHERE type = 'table' AND name = 'sets'`).Scan(&def)
	if errors.Is(err, sql.ErrNoRows) || strings.Contains(strings.ToUpper(def), "AUTOINCREMENT") {
		return nil // none yet (the schema makes it), or done
	}
	if err != nil {
		return err
	}
	ctx := context.Background()
	conn, err := db.Conn(ctx)
	if err != nil {
		return err
	}
	defer conn.Close()
	if _, err := conn.ExecContext(ctx, `PRAGMA foreign_keys = OFF`); err != nil {
		return err
	}
	defer conn.ExecContext(ctx, `PRAGMA foreign_keys = ON`)
	tx, err := conn.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer tx.Rollback()
	for _, q := range []string{
		`CREATE TABLE sets_new (
			id         INTEGER PRIMARY KEY AUTOINCREMENT,
			owner_id   INTEGER NOT NULL,
			name       TEXT NOT NULL,
			shared     INTEGER NOT NULL DEFAULT 0,
			created_at INTEGER NOT NULL,
			updated_at INTEGER NOT NULL,
			name_key   TEXT NOT NULL DEFAULT '')`,
		`INSERT INTO sets_new (id, owner_id, name, shared, created_at, updated_at, name_key)
			SELECT id, owner_id, name, shared, created_at, updated_at, name_key FROM sets`,
		`DROP TABLE sets`,
		`ALTER TABLE sets_new RENAME TO sets`,
		// the highest id given out, as AUTOINCREMENT keeps it (no row yet
		// if there are no sets)
		`DELETE FROM sqlite_sequence WHERE name = 'sets'`,
	} {
		if _, err := tx.ExecContext(ctx, q); err != nil {
			return err
		}
	}
	high, err := deletedPhotosSetIDs(ctx, tx)
	if err != nil {
		return err
	}
	if _, err := tx.ExecContext(ctx, `INSERT INTO sqlite_sequence (name, seq) SELECT 'sets', MAX(COALESCE(MAX(id), 0), ?) + ? FROM sets`, high, setIDGap); err != nil {
		return err
	}
	rows, err := tx.QueryContext(ctx, `PRAGMA foreign_key_check(set_photos)`)
	if err != nil {
		return err
	}
	bad := rows.Next()
	rows.Close()
	if bad {
		return errors.New("rebuilding sets: a set's photos lost their set")
	}
	return tx.Commit()
}
