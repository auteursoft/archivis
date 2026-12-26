package store

import (
	"database/sql"
	"encoding/json"
	"errors"
	"math"
	"strings"
	"time"
)

// FileMeta is what a photo's file says about itself: its embedded XMP,
// IPTC-IIM and XMP sidecar, as photographers' tools wrote them. Archivis
// reads it and never writes it.
type FileMeta struct {
	Title, Caption, Headline string
	Keywords                 []string
	Rating                   *int // -1 (rejected) to 5; nil: none
	Label                    string
	Creator                  string
	Place                    string
	People                   []FileRegion // named faces
	Sources                  []string     // "embedded XMP", "IPTC", the sidecar's name
	// the sidecar read ("" for none), with its size and date (Unix
	// nanoseconds; 0 for one read too soon after it was saved to tell a
	// later save by its date: it is read again)
	Sidecar                   string
	SidecarSize, SidecarMTime int64
	// every sidecar read (the shared one and the photo's own), with their
	// sizes and dates, as xmp.Signature gives them
	Sidecars string
	ReadAt   int64
}

// FileRegion is a named face in the file's metadata, normalised 0..1 from
// the top left (all zero: a name without an area).
type FileRegion struct {
	Name       string
	X, Y, W, H float64
}

// Empty reports whether the file says nothing.
func (m *FileMeta) Empty() bool {
	return m == nil || (m.Title == "" && m.Caption == "" && m.Headline == "" && len(m.Keywords) == 0 && m.Rating == nil &&
		m.Label == "" && m.Creator == "" && m.Place == "" && len(m.People) == 0)
}

// setFileMeta replaces a photo's file metadata and keywords.
func setFileMeta(tx *sql.Tx, id int64, m *FileMeta) error {
	people := ""
	if len(m.People) > 0 {
		// an area that is not finite is no area (JSON can't hold it, and
		// the photo must still be recorded)
		ps := append([]FileRegion(nil), m.People...)
		for i, r := range ps {
			if v := r.X + r.Y + r.W + r.H; math.IsNaN(v) || math.IsInf(v, 0) || math.IsInf(r.X, 0) || math.IsInf(r.Y, 0) {
				ps[i] = FileRegion{Name: r.Name}
			}
		}
		b, err := json.Marshal(ps)
		if err != nil {
			return err
		}
		people = string(b)
	}
	var rating sql.NullInt64
	if m.Rating != nil {
		rating = sql.NullInt64{Int64: int64(*m.Rating), Valid: true}
	}
	at := m.ReadAt
	if at == 0 {
		at = time.Now().Unix()
	}
	// keywords that differ only in case as Unicode has it (Straße,
	// STRASSE), or in how an accent is written, are one: as first spelt.
	// They are kept a line each, so a line break in one is a space
	var kws []string
	seen := map[string]bool{}
	for _, k := range m.Keywords {
		if strings.ContainsAny(k, "\r\n") {
			k = strings.Join(strings.Fields(k), " ")
		}
		if k = strings.TrimSpace(k); k != "" && !seen[NameKey(k)] {
			seen[NameKey(k)] = true
			kws = append(kws, k)
		}
	}
	search := NameKey(strings.Join([]string{m.Title, m.Headline, m.Caption, strings.Join(kws, "\n"), m.Place}, "\n"))
	if _, err := tx.Exec(`INSERT OR REPLACE INTO photo_meta (photo_id, title, caption, headline, keywords, rating, label, creator, place,
		people, sources, sidecar, sidecar_size, sidecar_mtime, read_at, search, sidecars) VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?)`,
		id, m.Title, m.Caption, m.Headline, strings.Join(kws, "\n"), rating, m.Label, m.Creator, m.Place,
		people, strings.Join(m.Sources, "\n"), m.Sidecar, m.SidecarSize, m.SidecarMTime, at, search, m.Sidecars); err != nil {
		return err
	}
	if _, err := tx.Exec(`DELETE FROM photo_keywords WHERE photo_id = ?`, id); err != nil {
		return err
	}
	for _, k := range kws {
		if _, err := tx.Exec(`INSERT OR IGNORE INTO photo_keywords (photo_id, keyword, key) VALUES (?, ?, ?)`, id, k, NameKey(k)); err != nil {
			return err
		}
	}
	return nil
}

// SetFileMeta replaces the file metadata of the photo id (one read again
// without the photo changing: its sidecar changed, or it was read for the
// first time).
func (s *Store) SetFileMeta(id int64, m *FileMeta) error {
	tx, err := s.DB.Begin()
	if err != nil {
		return err
	}
	defer tx.Rollback()
	var ok bool
	if err := tx.QueryRow(`SELECT EXISTS (SELECT 1 FROM photos WHERE id = ?)`, id).Scan(&ok); err != nil || !ok {
		return err // gone meanwhile: nothing to do
	}
	if err := setFileMeta(tx, id, m); err != nil {
		return err
	}
	return tx.Commit()
}

// FileMetaOf is the photo's file metadata (nil if never read).
func (s *Store) FileMetaOf(id int64) (*FileMeta, error) {
	var m FileMeta
	var keywords, people, sources string
	var rating sql.NullInt64
	err := s.DB.QueryRow(`SELECT title, caption, headline, keywords, rating, label, creator, place, people, sources,
		sidecar, sidecar_size, sidecar_mtime, read_at, sidecars FROM photo_meta WHERE photo_id = ?`, id).
		Scan(&m.Title, &m.Caption, &m.Headline, &keywords, &rating, &m.Label, &m.Creator, &m.Place, &people, &sources,
			&m.Sidecar, &m.SidecarSize, &m.SidecarMTime, &m.ReadAt, &m.Sidecars)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	if keywords != "" {
		m.Keywords = strings.Split(keywords, "\n")
	}
	if sources != "" {
		m.Sources = strings.Split(sources, "\n")
	}
	if rating.Valid {
		v := int(rating.Int64)
		m.Rating = &v
	}
	if people != "" {
		if err := json.Unmarshal([]byte(people), &m.People); err != nil {
			return nil, err
		}
	}
	return &m, nil
}

// MetaToRead is a photo whose file metadata is to be read.
type MetaToRead struct {
	ID          int64
	Path        string
	Size, MTime int64 // as catalogued: the file read must still be this one
}

// MetaUnread lists up to limit photos whose file metadata was never read
// (catalogued before it was), with ids after after, in id order.
func (s *Store) MetaUnread(after int64, limit int) ([]MetaToRead, error) {
	rows, err := s.DB.Query(`SELECT p.id, p.path, p.size, p.mtime FROM photos p WHERE p.id > ?
		AND NOT EXISTS (SELECT 1 FROM photo_meta m WHERE m.photo_id = p.id) ORDER BY p.id LIMIT ?`, after, limit)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []MetaToRead
	for rows.Next() {
		var m MetaToRead
		if err := rows.Scan(&m.ID, &m.Path, &m.Size, &m.MTime); err != nil {
			return nil, err
		}
		out = append(out, m)
	}
	return out, rows.Err()
}

// MetaUnreadCount is how many photos' file metadata was never read.
func (s *Store) MetaUnreadCount() (int, error) {
	var n int
	err := s.DB.QueryRow(`SELECT COUNT(*) FROM photos p WHERE NOT EXISTS (SELECT 1 FROM photo_meta m WHERE m.photo_id = p.id)`).Scan(&n)
	return n, err
}

// KeywordCount is a keyword and how many photos carry it.
type KeywordCount struct {
	Keyword string
	Photos  int
}

// KeywordCounts lists the keywords files carry (one in any case, as most
// often spelt), the most used first (at most limit).
func (s *Store) KeywordCounts(limit int) ([]KeywordCount, error) {
	rows, err := s.DB.Query(`SELECT (SELECT keyword FROM photo_keywords s WHERE s.key = k.key GROUP BY keyword ORDER BY COUNT(*) DESC, keyword LIMIT 1),
		COUNT(*) AS n FROM photo_keywords k GROUP BY key ORDER BY n DESC, key LIMIT ?`, limit)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []KeywordCount
	for rows.Next() {
		var k KeywordCount
		if err := rows.Scan(&k.Keyword, &k.Photos); err != nil {
			return nil, err
		}
		out = append(out, k)
	}
	return out, rows.Err()
}

// likeEscape escapes LIKE's wildcards (with \).
func likeEscape(s string) string {
	return strings.NewReplacer(`\`, `\\`, `%`, `\%`, `_`, `\_`).Replace(s)
}
