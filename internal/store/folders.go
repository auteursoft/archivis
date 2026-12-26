package store

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"math"
	"path/filepath"
	"slices"
	"sort"
	"strconv"
	"strings"
	"time"
)

// Folders: every folder holding photos (at any depth below it), with how
// many and the best of them, worked out from the catalogue's paths by
// RebuildFolders, for the Albums pages. Roots are the folders indexed.

// memeCover is taken off a meme's or screenshot's score as a cover, below
// any photo's (scores are 0-100).
const memeCover = 1000

// foldersVersion changes when the rules do, forcing a rebuild.
const foldersVersion = "5"

// Folder is a folder holding photos somewhere below it.
type Folder struct {
	Path         string
	Parent       string // "" at the top
	Total        int    // photos anywhere below
	CoverID      int64  // the best of them (highest overall, then lowest id; a meme only if all are)
	CoverOverall float64
	NewestAt     int64   // the latest taken_at below (0: none dated, as taken_at)
	Scored       int     // photos below with an overall score
	ScoreSum     float64 // their scores added up
	Memes        int     // photos below that are memes or screenshots (pages leave them out by default)
}

// AvgScore is the mean overall score of the photos below that have one
// (false if none has).
func (f Folder) AvgScore() (float64, bool) {
	if f.Scored == 0 {
		return 0, false
	}
	return f.ScoreSum / float64(f.Scored), true
}

// Add folds another folder's photos into f's figures (keeping f's path).
func (f *Folder) Add(o Folder) {
	f.Total += o.Total
	if o.CoverOverall > f.CoverOverall || (o.CoverOverall == f.CoverOverall && o.CoverID < f.CoverID) {
		f.CoverID, f.CoverOverall = o.CoverID, o.CoverOverall
	}
	if o.NewestAt != 0 && (f.NewestAt == 0 || o.NewestAt > f.NewestAt) { // 0 is undated; before 1970 is not
		f.NewestAt = o.NewestAt
	}
	f.Scored += o.Scored
	f.ScoreSum += o.ScoreSum
	f.Memes += o.Memes
}

// Name is the folder's last path element.
func (f Folder) Name() string {
	if i := strings.LastIndexAny(f.Path, seps(f.Path)); i >= 0 && i < len(f.Path)-1 {
		return f.Path[i+1:]
	}
	return f.Path
}

// seps are the separators in path p: "/" in a Unix path (where a name may
// hold a backslash), either in a Windows one.
func seps(p string) string {
	if strings.HasPrefix(p, "/") {
		return "/"
	}
	return `/\`
}

// TrimDir drops a folder path's trailing separators ("/" stays "/").
func TrimDir(p string) string {
	if t := strings.TrimRight(p, seps(p)); t != "" || p == "" {
		return t
	}
	return "/"
}

// ParentDir is the folder holding p: "/" for /pics, and "" for "/" and
// the top of a Windows path ("C:").
func ParentDir(p string) string {
	i := strings.LastIndexAny(p, seps(p))
	switch {
	case p == "/" || i < 0:
		return ""
	case i == 0:
		if seps(p) == "/" {
			return "/"
		}
		return ""
	}
	return p[:i]
}

// InDir reports whether p is folder dir or below it.
func InDir(p, dir string) bool {
	dir = TrimDir(dir)
	if dir == "/" {
		return strings.HasPrefix(p, "/")
	}
	return p == dir || (len(p) > len(dir) && strings.HasPrefix(p, dir) && strings.IndexByte(seps(dir), p[len(dir)]) >= 0)
}

// PhotosUnder reports whether any photo is catalogued below dir.
func (s *Store) PhotosUnder(dir string) (bool, error) {
	for _, r := range dirRanges(dir) {
		var held bool
		if err := s.DB.QueryRow(`SELECT EXISTS(SELECT 1 FROM photos WHERE path >= ? AND path < ?)`, r[0], r[1]).Scan(&held); err != nil || held {
			return held, err
		}
	}
	return false, nil
}

// RecordRoots notes folders as indexed roots (absolute paths), shown as
// the top of Albums.
func (s *Store) RecordRoots(paths []string) error {
	for _, p := range paths {
		if p = rootPath(p); p == "" {
			return errors.New("no folder given")
		}
		if _, err := s.DB.Exec(`INSERT OR IGNORE INTO roots (path, added_at) VALUES (?, ?)`, p, time.Now().Unix()); err != nil {
			return err
		}
	}
	return nil
}

// rootPath is how a root is recorded: absolute, no trailing separator. No
// name is no root ("", which none is recorded as), not the folder the
// program runs in.
func rootPath(p string) string {
	if strings.TrimSpace(p) == "" {
		return ""
	}
	if abs, err := filepath.Abs(p); err == nil {
		p = abs
	}
	return TrimDir(p)
}

// RemoveRoot forgets a root (its photos stay catalogued). It reports
// whether it was recorded.
func (s *Store) RemoveRoot(path string) (bool, error) {
	r, err := s.DB.Exec(`DELETE FROM roots WHERE path = ?`, rootPath(path))
	if err != nil {
		return false, err
	}
	n, _ := r.RowsAffected()
	return n > 0, nil
}

// Roots lists the recorded roots, by path.
func (s *Store) Roots() ([]string, error) {
	return s.strings(`SELECT path FROM roots ORDER BY path`)
}

// MetaIndexNamedFolders holds the folders the last full index run was
// given (one per line), or "" if it indexed the collections: a nightly job
// naming its folders re-adds collections removed in the web interface.
const MetaIndexNamedFolders = "index_named_folders"

// MetaIndexOptions holds the options of the last index run without --only
// that change what is catalogued (as JSON; see archivis index): a run with
// --only, as Index now starts one, uses them for any it was not given.
const MetaIndexOptions = "index_options"

// IPhoneAlbum is the album SetAlbumName and AlbumNames call the Apple
// Photos libraries' (a root's path is absolute, so never this).
const IPhoneAlbum = "iphone"

// MaxAlbumName is the longest display name, in bytes.
const MaxAlbumName = 200

// AlbumNames returns the display names set for the top-level albums: by
// root path, and the iPhone album's under IPhoneAlbum.
func (s *Store) AlbumNames() (map[string]string, error) {
	rows, err := s.DB.Query(`SELECT path, name FROM roots WHERE name != ''`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := map[string]string{}
	for rows.Next() {
		var p, n string
		if err := rows.Scan(&p, &n); err != nil {
			return nil, err
		}
		out[p] = n
	}
	if n := s.GetMeta("album_name_iphone"); n != "" {
		out[IPhoneAlbum] = n
	}
	return out, rows.Err()
}

// SetAlbumName gives a top-level album (a recorded root, or IPhoneAlbum)
// a display name; "" goes back to the folder's own. It reports whether the
// album exists.
func (s *Store) SetAlbumName(album, name string) (bool, error) {
	name = strings.Join(strings.Fields(name), " ") // one line, no stray spaces
	if len(name) > MaxAlbumName {
		return false, fmt.Errorf("an album name may be at most %d bytes", MaxAlbumName)
	}
	if album == IPhoneAlbum {
		return true, s.SetMeta("album_name_iphone", name)
	}
	// as recorded (the web pages send the stored path), else as typed
	for _, p := range []string{TrimDir(album), rootPath(album)} {
		r, err := s.DB.Exec(`UPDATE roots SET name = ? WHERE path = ?`, name, p)
		if err != nil {
			return false, err
		}
		if n, _ := r.RowsAffected(); n > 0 {
			return true, nil
		}
	}
	return false, nil
}

func (s *Store) strings(q string, args ...any) ([]string, error) {
	rows, err := s.DB.Query(q, args...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []string
	for rows.Next() {
		var v string
		if err := rows.Scan(&v); err != nil {
			return nil, err
		}
		out = append(out, v)
	}
	return out, rows.Err()
}

func (s *Store) folders(q string, args ...any) ([]Folder, error) {
	rows, err := s.DB.Query(`SELECT path, parent, total, cover_id, cover_overall, newest_at, scored, score_sum, memes FROM folders `+q, args...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []Folder
	for rows.Next() {
		var f Folder
		if err := rows.Scan(&f.Path, &f.Parent, &f.Total, &f.CoverID, &f.CoverOverall, &f.NewestAt, &f.Scored, &f.ScoreSum, &f.Memes); err != nil {
			return nil, err
		}
		out = append(out, f)
	}
	return out, rows.Err()
}

// Folder returns the folder at path (nil if it holds no photos).
func (s *Store) Folder(path string) (*Folder, error) {
	fs, err := s.folders(`WHERE path = ?`, TrimDir(path))
	if err != nil || len(fs) == 0 {
		return nil, err
	}
	return &fs[0], nil
}

// Subfolders lists the folders directly inside path, by name.
func (s *Store) Subfolders(path string) ([]Folder, error) {
	return s.folders(`WHERE parent = ? ORDER BY path`, TrimDir(path))
}

// PhotosLibraries lists the Apple Photos libraries (*.photoslibrary
// folders, not counting one inside another) that hold photos, by path, as
// the last RebuildFolders found them.
func (s *Store) PhotosLibraries() ([]Folder, error) {
	var paths []string
	if v := s.GetMeta("folders_libraries"); v != "" {
		if err := json.Unmarshal([]byte(v), &paths); err != nil {
			return nil, err
		}
	}
	if len(paths) == 0 {
		return nil, nil
	}
	args := make([]any, len(paths))
	for i, p := range paths {
		args[i] = p
	}
	return s.folders(`WHERE path IN (`+placeholders(len(paths))+`) ORDER BY path`, args...)
}

func isLibrary(p string) bool {
	const ext = ".photoslibrary"
	return len(p) > len(ext) && strings.EqualFold(p[len(p)-len(ext):], ext)
}

// outermost keeps the libraries not inside another of them, by path.
func outermost(libs []string) []string {
	in := map[string]bool{}
	for _, l := range libs {
		in[l] = true
	}
	var out []string
	for _, l := range libs {
		nested := false
		for d := ParentDir(l); d != "" && !nested; d = ParentDir(d) {
			nested = in[d]
		}
		if !nested {
			out = append(out, l)
		}
	}
	sort.Strings(out)
	return out
}

// windowsSlashes reports whether any Windows-style path (not starting with
// "/"; looked up by the index) holds a "/". The indexer writes only "\"
// there, so this is normally false.
func (s *Store) windowsSlashes() (bool, error) {
	var any bool
	err := s.DB.QueryRow(`SELECT EXISTS(SELECT 1 FROM photos WHERE (path < '/' OR path >= '0') AND instr(path, '/') > 0)`).Scan(&any)
	return any, err
}

// foldersDirty changes whenever photos are deleted or moved.
func (s *Store) foldersDirty() string {
	return s.GetMeta("groups_dirty") + "/" + s.GetMeta("folders_dirty")
}

// FoldersStale reports whether the folders may be out of date: photos
// added, changed, moved or deleted since, or never worked out.
func (s *Store) FoldersStale() bool {
	if s.GetMeta("folders_version") != foldersVersion || s.foldersDirty() != s.GetMeta("folders_clean") {
		return true
	}
	seq, err := strconv.ParseInt(s.GetMeta("folders_seq"), 10, 64)
	return err != nil || s.MaxSeq() > seq
}

// FolderStats reports what RebuildFolders did.
type FolderStats struct {
	Folders, Writes int
	Held            int // the most folders held in memory at once
	Took            time.Duration
}

// RebuildFolders works out every folder's count, best photo, newest date
// and scores from the
// catalogue's paths, writing only what changed, in short transactions.
// Photos are read in path order, where everything below a folder comes
// together, so each folder is finished as the scan leaves it; memory holds
// only the open folders and a batch of finished ones, however many there are.
func (s *Store) RebuildFolders(ctx context.Context) (FolderStats, error) {
	start := time.Now()
	var st FolderStats
	seq := s.MaxSeq()
	dirty := s.foldersDirty()
	if err := s.SetMeta("folders_version", ""); err != nil { // stale until finished
		return st, err
	}
	w := &batchWriter{s: s}
	// whether any photo lies in a path range: one indexed look
	holds, err := s.DB.PrepareContext(ctx, `SELECT EXISTS(SELECT 1 FROM photos WHERE path >= ? AND path < ?)`)
	if err != nil {
		return st, err
	}
	defer holds.Close()
	has := func(r [2]string) (bool, error) {
		var any bool
		err := holds.QueryRowContext(ctx, r[0], r[1]).Scan(&any)
		return any, err
	}
	// A Windows folder with photos below it through both separators
	// (C:\a\x and C:\a/z, with C:\a2\y sorting between) is split apart in
	// path order: only such folders are held to the end, their parts added
	// up. Without a "/" in any Windows path (as the indexer writes them)
	// there are none, and no folder is looked at.
	slashes, err := s.windowsSlashes()
	if err != nil {
		return st, err
	}
	split := func(dir string) (bool, error) {
		r := dirRanges(dir) // "/" range, then "\" range
		if !slashes || len(r) < 2 {
			return false, nil
		}
		for _, x := range r {
			if any, err := has(x); err != nil || !any {
				return false, err
			}
		}
		return true, nil
	}

	// the open folders: the chain of the current photo's folders, top first
	type open struct {
		f Folder
	}
	var chain []open
	var pending []Folder // finished folders, to compare with the stored ones
	flushPending := func() error {
		if len(pending) == 0 {
			return nil
		}
		old := map[string]Folder{}
		for start := 0; start < len(pending); start += 500 {
			chunk := pending[start:min(len(pending), start+500)]
			args := make([]any, len(chunk))
			for i, f := range chunk {
				args[i] = f.Path
			}
			if err := w.commit(); err != nil {
				return err
			}
			fs, err := s.folders(`WHERE path IN (`+placeholders(len(chunk))+`)`, args...)
			if err != nil {
				return err
			}
			for _, f := range fs {
				old[f.Path] = f
			}
		}
		for _, f := range pending {
			if o, ok := old[f.Path]; ok && o == f {
				continue
			}
			if err := w.exec(`INSERT OR REPLACE INTO folders (path, parent, total, cover_id, cover_overall, newest_at, scored, score_sum, memes)
				VALUES (?,?,?,?,?,?,?,?,?)`, f.Path, f.Parent, f.Total, f.CoverID, f.CoverOverall, f.NewestAt, f.Scored, f.ScoreSum, f.Memes); err != nil {
				return err
			}
			st.Writes++
		}
		pending = pending[:0]
		return nil
	}
	win := map[string]Folder{} // split Windows folders, held to the end
	held := func() {
		st.Held = max(st.Held, len(chain)+len(pending)+len(win))
	}
	var libs []string             // Apple Photos libraries
	finish := func(n int) error { // close the deepest n open folders
		for ; n > 0; n-- {
			f := chain[len(chain)-1].f
			chain = chain[:len(chain)-1]
			if isLibrary(f.Path) && (len(libs) == 0 || libs[len(libs)-1] != f.Path) {
				libs = append(libs, f.Path)
			}
			isSplit, err := split(f.Path)
			if err != nil {
				return err
			}
			if isSplit {
				if o, ok := win[f.Path]; ok {
					f.Add(o)
				}
				win[f.Path] = f
				held()
				continue
			}
			pending = append(pending, f)
			st.Folders++
		}
		held()
		if len(pending) >= 2000 {
			return flushPending()
		}
		return nil
	}

	after := ""
	for {
		if err := ctx.Err(); err != nil {
			w.rollback()
			return st, err
		}
		if err := w.commit(); err != nil {
			return st, err
		}
		rows, err := s.DB.Query(`SELECT path, id, overall, COALESCE(taken_at, 0), source FROM photos WHERE path > ? ORDER BY path LIMIT ?`, after, scanPage)
		if err != nil {
			return st, err
		}
		type ph struct {
			path    string
			id      int64
			overall sql.NullFloat64
			at      int64
			source  int
		}
		var batch []ph
		for rows.Next() {
			var p ph
			if err := rows.Scan(&p.path, &p.id, &p.overall, &p.at, &p.source); err != nil {
				rows.Close()
				return st, err
			}
			batch = append(batch, p)
		}
		rows.Close()
		if err := rows.Err(); err != nil {
			return st, err
		}
		for _, p := range batch {
			after = p.path
			// the photo's folders, top first
			var dirs []string
			for d := ParentDir(p.path); d != ""; d = ParentDir(d) {
				dirs = append(dirs, d)
			}
			for i, j := 0, len(dirs)-1; i < j; i, j = i+1, j-1 {
				dirs[i], dirs[j] = dirs[j], dirs[i]
			}
			// close the open folders this photo is not in
			same := 0
			for same < len(chain) && same < len(dirs) && chain[same].f.Path == dirs[same] {
				same++
			}
			if err := finish(len(chain) - same); err != nil {
				return st, err
			}
			for _, d := range dirs[same:] {
				chain = append(chain, open{Folder{Path: d, Parent: ParentDir(d), CoverOverall: math.Inf(-1)}})
			}
			held()
			one := Folder{Total: 1, CoverID: p.id, CoverOverall: p.overall.Float64, NewestAt: p.at} // unscored counts as 0 for the cover, as before
			if p.source == SourceMeme {
				one.CoverOverall -= memeCover // pages leave memes out: one is a cover only when nothing else is below
				one.Memes = 1
			}
			if p.overall.Valid {
				one.Scored, one.ScoreSum = 1, p.overall.Float64
			}
			for i := range chain {
				chain[i].f.Add(one)
			}
		}
		if len(batch) < scanPage {
			break
		}
	}
	if err := finish(len(chain)); err != nil {
		return st, err
	}
	for _, f := range win {
		pending = append(pending, f)
		st.Folders++
	}
	if err := flushPending(); err != nil {
		return st, err
	}
	// folders no longer holding photos: an indexed look below each
	empty := func(dir string) (bool, error) {
		for _, r := range dirRanges(dir) {
			if any, err := has(r); err != nil || any {
				return false, err
			}
		}
		return true, nil
	}
	at := ""
	for {
		if err := ctx.Err(); err != nil {
			w.rollback()
			return st, err
		}
		if err := w.commit(); err != nil {
			return st, err
		}
		paths, err := s.strings(`SELECT path FROM folders WHERE path > ? ORDER BY path LIMIT ?`, at, scanPage)
		if err != nil {
			return st, err
		}
		for _, p := range paths {
			at = p
			if gone, err := empty(p); err != nil {
				return st, err
			} else if !gone {
				continue
			}
			if err := w.exec(`DELETE FROM folders WHERE path = ?`, p); err != nil {
				return st, err
			}
			st.Writes++
		}
		if len(paths) < scanPage {
			break
		}
	}
	if err := w.commit(); err != nil {
		return st, err
	}
	lj, err := json.Marshal(outermost(slices.Compact(slices.Sorted(slices.Values(libs)))))
	if err != nil {
		return st, err
	}
	// the version last: until it is written, the folders read as stale
	for _, kv := range [][2]string{{"folders_libraries", string(lj)}, {"folders_seq", strconv.FormatInt(seq, 10)}, {"folders_clean", dirty}, {"folders_version", foldersVersion}} {
		if err := s.SetMeta(kv[0], kv[1]); err != nil {
			return st, err
		}
	}
	st.Took = time.Since(start)
	return st, nil
}

// RelocatePrefix re-points what the catalogue has below the folder old to
// the same place below new, where the files now are (a drive mounted
// elsewhere, a collection copied to another disk): photos, the indexed
// folders, the files that failed, moves under way, the moves made, the
// deleted photos to restore there and the sidecars Archivis wrote. Nothing is checked on disk. It refuses
// (ErrPathsTaken) when photos are already catalogued below new, and
// returns how many photos it re-pointed. Albums are worked
// out again afterwards (the photos' paths changed). Callers hold the index
// lock.
//
// The new folder is not known to hold the same files (a sample is read, at
// most), so each photo re-pointed is left to be confirmed by its content
// when it is next indexed: where it was, and its file's date there, are
// noted (photo_relocated), and its date is set to 0, so that no file is
// moved for it meanwhile. It keeps its record at the new path only if the
// file there is the same; else it goes back (ReturnRelocated). One
// relocated again before it is confirmed keeps what was noted first, and
// one relocated back to where it was is as it was.
func (s *Store) RelocatePrefix(old, new string) (int64, error) {
	tx, err := s.DB.Begin()
	if err != nil {
		return 0, err
	}
	defer tx.Rollback()
	for _, r := range underRanges(TrimDir(old)) {
		if _, err := tx.Exec(`INSERT OR IGNORE INTO photo_relocated (photo_id, old_path, old_mtime)
			SELECT id, path, mtime FROM photos WHERE path >= ? AND path < ?`, r[0], r[1]); err != nil {
			return 0, err
		}
	}
	n, err := relocateIn(tx, old, new)
	if err != nil {
		return 0, err
	}
	for _, q := range []string{
		`UPDATE photos SET mtime = (SELECT r.old_mtime FROM photo_relocated r WHERE r.photo_id = photos.id)
			WHERE id IN (SELECT r.photo_id FROM photo_relocated r JOIN photos p ON p.id = r.photo_id WHERE p.path = r.old_path)`,
		`DELETE FROM photo_relocated WHERE photo_id IN (SELECT p.id FROM photos p WHERE p.path = photo_relocated.old_path)`,
		`UPDATE photos SET mtime = 0 WHERE id IN (SELECT photo_id FROM photo_relocated)`,
	} {
		if _, err := tx.Exec(q); err != nil {
			return 0, err
		}
	}
	return n, tx.Commit()
}

// noteRelocated notes, in a catalogue from before photo_relocated, the
// photos a relocation left to be confirmed (their date 0): where from is
// not known.
func noteRelocated(db *sql.DB) error {
	_, err := db.Exec(`INSERT OR IGNORE INTO photo_relocated (photo_id, old_path, old_mtime) SELECT id, '', 0 FROM photos WHERE mtime = 0`)
	return err
}

// ConfirmRelocated notes that the file at a relocated photo's path was
// found to be it, by its content.
func (s *Store) ConfirmRelocated(id int64) error {
	_, err := s.DB.Exec(`DELETE FROM photo_relocated WHERE photo_id = ?`, id)
	return err
}

// Returned says what ReturnRelocated did with a photo.
type Returned struct {
	At string // where the relocation had left it
	// Back is where it is catalogued again, as it was: the path it was
	// relocated from. "" if it could not go back, and stays at At.
	Back string
	// Taken is the path it was relocated from, when it could not go back
	// because another photo is catalogued there now ("" when that path
	// was never noted).
	Taken string
}

// ReturnRelocated deals with a relocated photo, still to be confirmed,
// whose file at the new path turned out to be other content: its record is
// not that file's. It goes back to the path it was relocated from, with
// its date there and everything people gave it (outside any collection
// now, as after Stop indexing), and the note of a move under way and of
// the sidecar Archivis wrote go back with it. If another photo is catalogued at that path now, or the path
// was never noted, it stays where it is, still to be confirmed, but loses
// its flags and the note of a move: a flag given to it must never move the
// file found in its place. Callers hold the index lock.
func (s *Store) ReturnRelocated(id int64) (Returned, error) {
	var r Returned
	tx, err := s.DB.Begin()
	if err != nil {
		return r, err
	}
	defer tx.Rollback()
	var old string
	var mtime int64
	if err := tx.QueryRow(`SELECT p.path, r.old_path, r.old_mtime FROM photos p JOIN photo_relocated r ON r.photo_id = p.id WHERE p.id = ?`, id).
		Scan(&r.At, &old, &mtime); err != nil {
		return r, fmt.Errorf("photo %d is not a relocated photo to be confirmed: %w", id, err)
	}
	taken := 0
	if old != "" {
		if err := tx.QueryRow(`SELECT COUNT(*) FROM photos WHERE path = ? AND id != ?`, old, id).Scan(&taken); err != nil {
			return r, err
		}
	}
	if old == "" || taken > 0 {
		for _, q := range []string{`DELETE FROM flags WHERE photo_id = ?`, `DELETE FROM flag_moving WHERE photo_id = ?`} {
			if _, err := tx.Exec(q, id); err != nil {
				return r, err
			}
		}
		r.Taken = old
		return r, tx.Commit()
	}
	if _, err := tx.Exec(`UPDATE photos SET path = ?, mtime = ? WHERE id = ?`, old, mtime, id); err != nil {
		return r, err
	}
	if _, err := tx.Exec(`UPDATE flag_moving SET from_path = ? WHERE photo_id = ? AND from_path = ?`, old, id, r.At); err != nil {
		return r, err
	}
	// the sidecar Archivis wrote its names into is the one beside it
	// there, as before the relocation: not the one beside the other file
	was, now := withSep(old), withSep(r.At)
	if _, err := tx.Exec(`UPDATE sidecar_state SET sidecar = ? || substr(sidecar, length(?) + 1) WHERE photo_id = ? AND substr(sidecar, 1, length(?)) = ?`,
		was, now, id, now, now); err != nil {
		return r, err
	}
	if _, err := tx.Exec(`DELETE FROM photo_relocated WHERE photo_id = ?`, id); err != nil {
		return r, err
	}
	r.Back = old
	return r, tx.Commit()
}

// withSep is the folder holding p, as p names it: with the separator after
// it.
func withSep(p string) string {
	return p[:strings.LastIndexAny(p, seps(p))+1]
}

func relocateIn(tx *sql.Tx, old, new string) (int64, error) {
	old, new = TrimDir(old), TrimDir(new)
	if old == "" || new == "" || old == "/" || new == "/" {
		return 0, fmt.Errorf("can't relocate %q to %q", old, new)
	}
	if InDir(new, old) || InDir(old, new) {
		return 0, fmt.Errorf("%s and %s are one inside the other", old, new)
	}
	for _, r := range underRanges(new) {
		var n int
		if err := tx.QueryRow(`SELECT COUNT(*) FROM photos WHERE (path >= ? AND path < ?) OR path = ?`, r[0], r[1], new).Scan(&n); err != nil {
			return 0, err
		}
		if n > 0 {
			return 0, fmt.Errorf("%w: %d photos below %s (indexed there already?)", ErrPathsTaken, n, new)
		}
	}
	var moved int64
	for _, r := range underRanges(old) {
		sep := r[0][len(r[0])-1:]
		to := new + sep
		res, err := tx.Exec(`UPDATE photos SET path = ? || substr(path, length(?) + 1) WHERE path >= ? AND path < ?`, to, r[0], r[0], r[1])
		if err != nil {
			return 0, err
		}
		n, _ := res.RowsAffected()
		moved += n
		for _, q := range []string{
			`UPDATE OR REPLACE errors SET path = ? || substr(path, length(?) + 1) WHERE path >= ? AND path < ?`,
			`UPDATE OR REPLACE roots SET path = ? || substr(path, length(?) + 1) WHERE path >= ? AND path < ?`,
			// where a move cut short found the photo, which goes with it
			// (where it was going is relocateMoved's)
			`UPDATE flag_moving SET from_path = ? || substr(from_path, length(?) + 1) WHERE from_path >= ? AND from_path < ?`,
			// the sidecars Archivis wrote names into, beside the photos
			`UPDATE sidecar_state SET sidecar = ? || substr(sidecar, length(?) + 1) WHERE sidecar >= ? AND sidecar < ?`,
		} {
			if _, err := tx.Exec(q, to, r[0], r[0], r[1]); err != nil {
				return 0, err
			}
		}
	}
	if err := relocateMoved(tx, old, new); err != nil {
		return 0, err
	}
	if _, err := tx.Exec(`UPDATE OR REPLACE roots SET path = ? WHERE path = ?`, new, old); err != nil {
		return 0, err
	}
	return moved, nil
}

// relocateMoved re-points, from below the folder old to the same place
// below new, what is kept of the moves made: the moves themselves (the
// Moved list), and the deleted photos they stand for, which are found by
// those paths: where each goes back to (a collection relocated), where its
// file is in the delete location, and where it was moved from (a location
// set again where its drive is now). And where a move that was cut short
// was going: what it left is looked for there by the next run. Nothing of
// it is a catalogued photo's path, so nothing is in its way below new.
func relocateMoved(tx *sql.Tx, old, new string) error {
	old, new = TrimDir(old), TrimDir(new)
	for _, r := range underRanges(old) {
		to := new + r[0][len(r[0])-1:]
		for _, q := range []string{
			`UPDATE flag_moving SET to_path = ? || substr(to_path, length(?) + 1) WHERE to_path >= ? AND to_path < ?`,
			`UPDATE flag_moves SET from_path = ? || substr(from_path, length(?) + 1) WHERE from_path >= ? AND from_path < ?`,
			`UPDATE flag_moves SET to_path = ? || substr(to_path, length(?) + 1) WHERE to_path >= ? AND to_path < ?`,
			`UPDATE deleted_photos SET path = ? || substr(path, length(?) + 1) WHERE path >= ? AND path < ?`,
			`UPDATE deleted_photos SET deleted_path = ? || substr(deleted_path, length(?) + 1) WHERE deleted_path >= ? AND deleted_path < ?`,
			`UPDATE deleted_photos SET moved_from = ? || substr(moved_from, length(?) + 1) WHERE moved_from >= ? AND moved_from < ?`,
		} {
			if _, err := tx.Exec(q, to, r[0], r[0], r[1]); err != nil {
				return err
			}
		}
	}
	return nil
}

// PathSize is a catalogued file's path and size.
type PathSize struct {
	Path        string
	Size        int64
	Fingerprint string
}

// SampleUnder picks up to n photos catalogued below dir, at random.
func (s *Store) SampleUnder(dir string, n int) ([]PathSize, error) {
	var out []PathSize
	for _, r := range underRanges(dir) {
		rows, err := s.DB.Query(`SELECT path, size, fingerprint FROM photos WHERE path >= ? AND path < ? ORDER BY random() LIMIT ?`, r[0], r[1], n)
		if err != nil {
			return nil, err
		}
		for rows.Next() {
			var p PathSize
			if err := rows.Scan(&p.Path, &p.Size, &p.Fingerprint); err != nil {
				rows.Close()
				return nil, err
			}
			out = append(out, p)
		}
		rows.Close()
		if err := rows.Err(); err != nil {
			return nil, err
		}
	}
	if len(out) > n {
		out = out[:n]
	}
	return out, nil
}
