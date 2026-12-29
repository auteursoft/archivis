package store

import (
	"database/sql"
	"errors"
	"fmt"
	"strings"
	"time"

	"golang.org/x/text/unicode/norm"
)

// The locations flagged files are moved to, set by the operator (archivis
// flags set-cold / set-delete, or the Storage page). Each kind has at most
// one current location, where moves go; those used before are kept: a past
// slow-storage location still holds photos the catalogue has there, which
// are still in slow storage.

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

// StorageLocation is a folder files are, or were, moved to for a flag.
type StorageLocation struct {
	ID   int64
	Kind int // FlagSlow or FlagDelete
	FlagLocation
	Current            bool
	AddedAt, RetiredAt int64
}

func hasLocation(flag int) bool { return flag == FlagSlow || flag == FlagDelete }

// migrateFlagLocations moves locations saved by earlier versions (in the
// meta table) to storage_locations, as the current ones.
func migrateFlagLocations(db *sql.DB) error {
	for flag, k := range map[int]string{FlagSlow: "flags_cold", FlagDelete: "flags_delete"} {
		var dir, token, system string
		db.QueryRow(`SELECT value FROM meta WHERE key = ?`, k+"_dir").Scan(&dir)
		if dir == "" {
			continue
		}
		db.QueryRow(`SELECT value FROM meta WHERE key = ?`, k+"_token").Scan(&token)
		db.QueryRow(`SELECT value FROM meta WHERE key = ?`, k+"_system").Scan(&system)
		tx, err := db.Begin()
		if err != nil {
			return err
		}
		var n int
		if err := tx.QueryRow(`SELECT COUNT(*) FROM storage_locations WHERE kind = ?`, flag).Scan(&n); err != nil {
			tx.Rollback()
			return err
		}
		if n == 0 {
			if _, err := tx.Exec(`INSERT INTO storage_locations (kind, dir, token, system_disk, current, added_at) VALUES (?, ?, ?, ?, 1, ?)`,
				flag, dir, token, system == "1", time.Now().Unix()); err != nil {
				tx.Rollback()
				return err
			}
		}
		if _, err := tx.Exec(`DELETE FROM meta WHERE key IN (?, ?, ?)`, k+"_dir", k+"_token", k+"_system"); err != nil {
			tx.Rollback()
			return err
		}
		if err := tx.Commit(); err != nil {
			return err
		}
	}
	return nil
}

const locationCols = `id, kind, dir, token, system_disk, current, added_at, retired_at`

func scanLocation(sc interface{ Scan(...any) error }) (StorageLocation, error) {
	var l StorageLocation
	err := sc.Scan(&l.ID, &l.Kind, &l.Dir, &l.Token, &l.SystemDisk, &l.Current, &l.AddedAt, &l.RetiredAt)
	return l, err
}

// FlagLocation is the current location for a flag (FlagSlow: slow storage;
// FlagDelete: the delete location), or the zero value.
func (s *Store) FlagLocation(flag int) FlagLocation {
	l, err := scanLocation(s.DB.QueryRow(`SELECT `+locationCols+` FROM storage_locations WHERE kind = ? AND current = 1`, flag))
	if err != nil {
		return FlagLocation{}
	}
	return l.FlagLocation
}

// FlagDir is the folder of a flag's current location, or "".
func (s *Store) FlagDir(flag int) string { return s.FlagLocation(flag).Dir }

// StorageLocations lists the locations of a kind (0: both), the current
// ones first, then the newest.
func (s *Store) StorageLocations(kind int) ([]StorageLocation, error) {
	rows, err := s.DB.Query(`SELECT `+locationCols+` FROM storage_locations WHERE ? = 0 OR kind = ?
		ORDER BY kind, current DESC, added_at DESC, id DESC`, kind, kind)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []StorageLocation
	for rows.Next() {
		l, err := scanLocation(rows)
		if err != nil {
			return nil, err
		}
		out = append(out, l)
	}
	return out, rows.Err()
}

// StorageLocation is one location, by id (nil if there is none).
func (s *Store) StorageLocation(id int64) (*StorageLocation, error) {
	l, err := scanLocation(s.DB.QueryRow(`SELECT `+locationCols+` FROM storage_locations WHERE id = ?`, id))
	if err == sql.ErrNoRows {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	return &l, nil
}

// makeCurrent makes the location id the current one of its kind, the
// one before it a past one.
func makeCurrent(tx *sql.Tx, kind int, id int64) error {
	now := time.Now().Unix()
	if _, err := tx.Exec(`UPDATE storage_locations SET current = 0, retired_at = ? WHERE kind = ? AND current = 1 AND id != ?`, now, kind, id); err != nil {
		return err
	}
	_, err := tx.Exec(`UPDATE storage_locations SET current = 1, retired_at = 0 WHERE id = ?`, id)
	return err
}

// SetFlagLocation makes l the current location for flag: a location of
// that kind already in that folder takes l's marker token and disk setting
// (the caller has checked that it is that storage, or that no photos are
// catalogued in it: indexer.SetStorage), else l is added; the location
// current before becomes a past one. The zero value leaves the flag with
// no current location.
func (s *Store) SetFlagLocation(flag int, l FlagLocation) error {
	if !hasLocation(flag) {
		return fmt.Errorf("flag %d has no location", flag)
	}
	tx, err := s.DB.Begin()
	if err != nil {
		return err
	}
	defer tx.Rollback()
	if l.Dir == "" {
		if _, err := tx.Exec(`UPDATE storage_locations SET current = 0, retired_at = ? WHERE kind = ? AND current = 1`, time.Now().Unix(), flag); err != nil {
			return err
		}
		return tx.Commit()
	}
	var id int64
	switch err := tx.QueryRow(`SELECT id FROM storage_locations WHERE kind = ? AND dir = ?`, flag, l.Dir).Scan(&id); {
	case err == sql.ErrNoRows:
		r, err := tx.Exec(`INSERT INTO storage_locations (kind, dir, token, system_disk, added_at) VALUES (?, ?, ?, ?, ?)`,
			flag, l.Dir, l.Token, l.SystemDisk, time.Now().Unix())
		if err != nil {
			return err
		}
		if id, err = r.LastInsertId(); err != nil {
			return err
		}
	case err != nil:
		return err
	default:
		if _, err := tx.Exec(`UPDATE storage_locations SET token = ?, system_disk = ? WHERE id = ?`, l.Token, l.SystemDisk, id); err != nil {
			return err
		}
	}
	if err := makeCurrent(tx, flag, id); err != nil {
		return err
	}
	return tx.Commit()
}

// ErrPathsTaken: photos are already catalogued where others would be moved
// to.
var ErrPathsTaken = errors.New("photos are already catalogued there")

// RelocateStorage re-points the location id to dir, where the operator
// moved its files (or mounted its drive): the photos catalogued under its
// old folder are now under dir, and so are the deleted photos' files and
// the moves recorded there, and it becomes the current location of its
// kind (systemDisk: dir is on the system's own disk, as the operator said).
// It returns how many photos were re-pointed. Callers hold the index lock.
func (s *Store) RelocateStorage(id int64, dir string, systemDisk bool) (int64, error) {
	tx, err := s.DB.Begin()
	if err != nil {
		return 0, err
	}
	defer tx.Rollback()
	l, err := scanLocation(tx.QueryRow(`SELECT `+locationCols+` FROM storage_locations WHERE id = ?`, id))
	if err != nil {
		return 0, err
	}
	var n int64
	if l.Dir != dir {
		if n, err = relocateIn(tx, l.Dir, dir); err != nil {
			return 0, err
		}
	}
	if _, err := tx.Exec(`UPDATE storage_locations SET dir = ?, system_disk = ? WHERE id = ?`, dir, systemDisk, id); err != nil {
		return 0, err
	}
	if err := makeCurrent(tx, l.Kind, id); err != nil {
		return 0, err
	}
	return n, tx.Commit()
}

// TakeOverStorage makes the past location id, which was the other kind's,
// the current location for kind, at dir (where its marker was found): it
// is the same storage, one location and not two (a location of kind
// already at dir is replaced by it), and what is recorded of the files
// moved to it follows it there. A location in use is refused, and so
// is slow storage photos are still catalogued in, or a stopped move to
// slow storage may have left a file in (they are not deleted files).
// Callers hold the index lock.
func (s *Store) TakeOverStorage(id int64, kind int, dir string, systemDisk bool) error {
	if !hasLocation(kind) {
		return fmt.Errorf("flag %d has no location", kind)
	}
	tx, err := s.DB.Begin()
	if err != nil {
		return err
	}
	defer tx.Rollback()
	l, err := scanLocation(tx.QueryRow(`SELECT `+locationCols+` FROM storage_locations WHERE id = ?`, id))
	if err != nil {
		return err
	}
	switch {
	case l.Kind == kind:
		return fmt.Errorf("%s is a location of that kind already", l.Dir)
	case l.Current:
		return fmt.Errorf("%s is where files are moved now: set another location first", l.Dir)
	case TrimDir(l.Dir) != TrimDir(dir) && (InDir(dir, l.Dir) || InDir(l.Dir, dir)):
		// not somewhere it can have moved to: what is recorded of its
		// files would be re-pointed into a folder they are not in
		return fmt.Errorf("%s and %s are one inside the other", l.Dir, dir)
	}
	// only slow storage becomes the delete location here (two kinds): the
	// photos catalogued in it, or at dir, are not deleted files
	if kind == FlagDelete {
		for _, d := range []string{l.Dir, dir} {
			for _, r := range underRanges(TrimDir(d)) {
				var n int
				if err := tx.QueryRow(`SELECT COUNT(*) FROM photos WHERE path >= ? AND path < ?`, r[0], r[1]).Scan(&n); err != nil {
					return err
				}
				if n > 0 {
					return fmt.Errorf("%d photos are still catalogued in %s, in slow storage: it can't become the delete location while they are there", n, d)
				}
			}
			var stopped int
			for _, r := range underRanges(TrimDir(d)) {
				var n int
				if err := tx.QueryRow(`SELECT COUNT(*) FROM flag_moving WHERE kind = ? AND to_path >= ? AND to_path < ?`, FlagSlow, r[0], r[1]).Scan(&n); err != nil {
					return err
				}
				stopped += n
			}
			if stopped > 0 {
				return fmt.Errorf("a move to slow storage that was stopped may have left a photo's file in %s: it can't become the delete location until that is settled (archivis flags apply)", d)
			}
			if d == dir {
				break
			}
		}
	}
	// found elsewhere than it was: what is kept of the files moved to it
	// (deleted photos' copies, where photos deleted from it were, what a
	// move that was cut short left in it) follows
	if l.Dir != dir {
		if err := relocateMoved(tx, l.Dir, dir); err != nil {
			return err
		}
	}
	// one folder, one location of a kind
	if _, err := tx.Exec(`DELETE FROM storage_locations WHERE kind = ? AND dir = ? AND id != ?`, kind, dir, id); err != nil {
		return err
	}
	if _, err := tx.Exec(`UPDATE storage_locations SET kind = ?, dir = ?, system_disk = ? WHERE id = ?`, kind, dir, systemDisk, id); err != nil {
		return err
	}
	if err := makeCurrent(tx, kind, id); err != nil {
		return err
	}
	return tx.Commit()
}

// ForgetStorageLocation removes a past location from the list. The
// current one, one still holding catalogued photos, or one something else
// is still to be found in (HeldUnder) is refused: the location is what a
// restore, or the run that finishes a move, goes by when its drive is
// mounted elsewhere and it is set again there.
func (s *Store) ForgetStorageLocation(id int64) error {
	l, err := s.StorageLocation(id)
	if err != nil {
		return err
	}
	if l == nil {
		return fmt.Errorf("no location %d", id)
	}
	if l.Current {
		return fmt.Errorf("%s is where files are moved now: set another location first", l.Dir)
	}
	if n, err := s.CountUnder(l.Dir); err != nil {
		return err
	} else if n > 0 {
		return fmt.Errorf("%d catalogued photos are still in %s", n, l.Dir)
	}
	if n, err := s.HeldUnder(l.Dir); err != nil {
		return err
	} else if n > 0 {
		return fmt.Errorf("%d deleted photos or unfinished moves still have files in %s: a restore, or the next flags apply, looks for them there", n, l.Dir)
	}
	_, err = s.DB.Exec(`DELETE FROM storage_locations WHERE id = ? AND current = 0`, id)
	return err
}

// InSlowStorage reports whether path is in a slow-storage location, the
// current one or one used before.
func (s *Store) InSlowStorage(path string) bool {
	ls, err := s.StorageLocations(FlagSlow)
	if err != nil {
		return false
	}
	for _, l := range ls {
		if InDir(path, l.Dir) {
			return true
		}
	}
	return false
}

// StorageDirs lists the folders of every location, current and past.
func (s *Store) StorageDirs() ([]string, error) {
	return s.strings(`SELECT DISTINCT dir FROM storage_locations ORDER BY dir`)
}

// underRanges are the ranges of paths below dir, one per separator a path
// like dir may use, and per spelling of its accented letters (macOS may
// store names decomposed while a typed path is composed): [lo, hi) in byte
// order, which the path index serves.
func underRanges(dir string) [][2]string {
	dir = TrimDir(dir)
	var out [][2]string
	seen := map[string]bool{}
	for _, d := range []string{dir, norm.NFC.String(dir), norm.NFD.String(dir)} {
		if seen[d] {
			continue
		}
		seen[d] = true
		for _, sep := range seps(d) {
			lo := d + string(sep)
			if strings.HasSuffix(d, string(sep)) { // "/"
				lo = d
			}
			out = append(out, [2]string{lo, lo[:len(lo)-1] + string(rune(sep)+1)})
		}
	}
	return out
}

// HoldsPhoto reports whether a photo is catalogued in the folder dir
// itself (not in a folder below it).
func (s *Store) HoldsPhoto(dir string) (bool, error) {
	for _, r := range underRanges(dir) {
		q := `SELECT EXISTS (SELECT 1 FROM photos WHERE path >= ? AND path < ?`
		args := []any{r[0], r[1]}
		for _, sep := range seps(dir) {
			q += ` AND instr(substr(path, length(?) + 1), ?) = 0`
			args = append(args, r[0], string(sep))
		}
		var any bool
		if err := s.DB.QueryRow(q+`)`, args...).Scan(&any); err != nil || any {
			return any, err
		}
	}
	return false, nil
}

// CountUnder counts the photos catalogued below dir.
func (s *Store) CountUnder(dir string) (int, error) {
	total := 0
	for _, r := range underRanges(dir) {
		var n int
		if err := s.DB.QueryRow(`SELECT COUNT(*) FROM photos WHERE path >= ? AND path < ?`, r[0], r[1]).Scan(&n); err != nil {
			return 0, err
		}
		total += n
	}
	return total, nil
}

// HeldUnder counts what, besides catalogued photos, is still to be found
// under dir: the files of deleted photos not restored (in the delete
// location until moved back or gone; or due back in slow storage, where
// one deleted from there goes), and moves cut short that were to or from
// it, which the next run finishes or undoes.
func (s *Store) HeldUnder(dir string) (int, error) {
	total := 0
	for _, r := range underRanges(dir) {
		for _, q := range []string{
			`SELECT COUNT(*) FROM deleted_photos WHERE restored_at = 0 AND gone_at = 0 AND moved_back_at = 0 AND deleted_path >= ?1 AND deleted_path < ?2`,
			`SELECT COUNT(*) FROM deleted_photos WHERE restored_at = 0 AND gone_at = 0 AND moved_from >= ?1 AND moved_from < ?2`,
			`SELECT COUNT(*) FROM flag_moving WHERE (to_path >= ?1 AND to_path < ?2) OR (from_path >= ?1 AND from_path < ?2)`,
		} {
			var n int
			if err := s.DB.QueryRow(q, r[0], r[1]).Scan(&n); err != nil {
				return 0, err
			}
			total += n
		}
	}
	return total, nil
}
