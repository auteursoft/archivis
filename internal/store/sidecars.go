package store

import (
	"database/sql"
	"errors"
	"strings"
	"time"
)

// Writing sidecars: with the sidecars setting on, the names given to faces
// in Archivis (by hand, not auto-labelled) are written into each photo's
// XMP sidecar (indexer.WriteSidecars). This is the catalogue's side: which
// photos to write, and what was written.

// SidecarFace is a face named by hand, its box normalised on the photo as
// shown.
type SidecarFace struct {
	Name           string
	X1, Y1, X2, Y2 float64
}

// SidecarPhoto is a photo whose sidecar may need writing: it has faces
// named by hand, or Archivis wrote its sidecar before.
type SidecarPhoto struct {
	ID            int64
	Path          string
	Width, Height int // as shown
	Faces         []SidecarFace
	// what was written before ("" for nothing), and the names written
	Sidecar, Digest string
	Names           []string
	// the sidecar's size and date (nanoseconds) as Archivis left it (0: not
	// known), and a hash of its bytes then ("": not known)
	Size, MTime int64
	Content     string
	// Unconfirmed: a relocation re-pointed the photo to Path, and no index
	// has yet found the file there to be it (as store.Known has it)
	Unconfirmed bool
}

// SidecarCandidates lists up to limit photos with ids after after whose
// sidecars may need writing, in id order.
func (s *Store) SidecarCandidates(after int64, limit int) ([]SidecarPhoto, error) {
	rows, err := s.DB.Query(`SELECT p.id, p.path, COALESCE(p.width, 0), COALESCE(p.height, 0), COALESCE(x.sidecar, ''), COALESCE(x.digest, ''), COALESCE(x.names, ''),
			COALESCE(x.size, 0), COALESCE(x.mtime, 0), COALESCE(x.content, ''), EXISTS (SELECT 1 FROM photo_relocated r WHERE r.photo_id = p.id)
		FROM (SELECT photo_id AS id FROM faces WHERE person_source = 'manual' AND person_id IS NOT NULL AND photo_id > ?
		      UNION SELECT photo_id FROM sidecar_state WHERE photo_id > ?) c
		JOIN photos p ON p.id = c.id LEFT JOIN sidecar_state x ON x.photo_id = p.id
		ORDER BY p.id LIMIT ?`, after, after, limit)
	if err != nil {
		return nil, err
	}
	var out []SidecarPhoto
	at := map[int64]int{}
	for rows.Next() {
		var c SidecarPhoto
		var names string
		if err := rows.Scan(&c.ID, &c.Path, &c.Width, &c.Height, &c.Sidecar, &c.Digest, &names, &c.Size, &c.MTime, &c.Content, &c.Unconfirmed); err != nil {
			rows.Close()
			return nil, err
		}
		c.Names = splitNames(names)
		at[c.ID] = len(out)
		out = append(out, c)
	}
	rows.Close()
	if err := rows.Err(); err != nil || len(out) == 0 {
		return out, err
	}
	ids := make([]int64, len(out))
	for i, c := range out {
		ids[i] = c.ID
	}
	frows, err := s.DB.Query(`SELECT f.photo_id, pe.name, f.x1, f.y1, f.x2, f.y2 FROM faces f JOIN people pe ON pe.id = f.person_id
		WHERE f.person_source = 'manual' AND f.photo_id IN (`+placeholders(len(ids))+`) ORDER BY f.photo_id, f.ordinal, f.id`, int64sToAny(ids)...)
	if err != nil {
		return nil, err
	}
	defer frows.Close()
	for frows.Next() {
		var id int64
		var f SidecarFace
		if err := frows.Scan(&id, &f.Name, &f.X1, &f.Y1, &f.X2, &f.Y2); err != nil {
			return nil, err
		}
		out[at[id]].Faces = append(out[at[id]].Faces, f)
	}
	return out, frows.Err()
}

// RecordSidecar notes what was written into a photo's sidecar (names
// empty and sidecar "": nothing of Archivis's is in it any more). The
// sidecar's size, date and content are then not known, until SidecarLeftAs
// notes them.
func (s *Store) RecordSidecar(id int64, sidecar, digest string, names []string) error {
	if sidecar == "" {
		_, err := s.DB.Exec(`DELETE FROM sidecar_state WHERE photo_id = ?`, id)
		return err
	}
	_, err := s.DB.Exec(`INSERT INTO sidecar_state (photo_id, sidecar, digest, names, written_at)
		SELECT ?, ?, ?, ?, ? WHERE EXISTS (SELECT 1 FROM photos WHERE id = ?)
		ON CONFLICT(photo_id) DO UPDATE SET sidecar = excluded.sidecar, digest = excluded.digest, names = excluded.names, written_at = excluded.written_at,
			size = 0, mtime = 0, content = ''`,
		id, sidecar, digest, strings.Join(names, "\n"), time.Now().Unix(), id)
	return err
}

// SidecarLeftAs notes the size and date (nanoseconds) of a photo's sidecar
// as Archivis left it, and a hash of its bytes: while they are its, no
// other program has saved it.
func (s *Store) SidecarLeftAs(id, size, mtime int64, content string) error {
	_, err := s.DB.Exec(`UPDATE sidecar_state SET size = ?, mtime = ?, content = ? WHERE photo_id = ?`, size, mtime, content, id)
	return err
}

// SidecarSharers are the names that photos other than id are recorded as
// having written into sidecar (none: no other photo wrote into it).
func (s *Store) SidecarSharers(sidecar string, id int64) ([]string, error) {
	rows, err := s.DB.Query(`SELECT names FROM sidecar_state WHERE sidecar = ? AND photo_id != ?`, sidecar, id)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []string
	for rows.Next() {
		var names string
		if err := rows.Scan(&names); err != nil {
			return nil, err
		}
		out = append(out, splitNames(names)...)
	}
	return out, rows.Err()
}

// SidecarWritten is what Archivis last wrote into a photo's sidecar.
type SidecarWritten struct {
	Sidecar string
	Names   []string
	At      int64
}

// SidecarOf is what Archivis last wrote into the photo's sidecar (nil:
// nothing).
func (s *Store) SidecarOf(id int64) (*SidecarWritten, error) {
	var w SidecarWritten
	var names string
	err := s.DB.QueryRow(`SELECT sidecar, names, written_at FROM sidecar_state WHERE photo_id = ?`, id).Scan(&w.Sidecar, &names, &w.At)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	w.Names = splitNames(names)
	return &w, nil
}

// splitNames are the names recorded as written, kept one a line.
func splitNames(names string) []string {
	if names == "" {
		return nil
	}
	return strings.Split(names, "\n")
}

// SidecarsWritten counts the photos whose sidecars hold names Archivis
// wrote (not those whose names the sidecar gave already: nothing of
// Archivis's is there).
func (s *Store) SidecarsWritten() (int, error) {
	var n int
	err := s.DB.QueryRow(`SELECT COUNT(*) FROM sidecar_state WHERE names != ''`).Scan(&n)
	return n, err
}
