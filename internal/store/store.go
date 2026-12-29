// Package store persists the photo catalogue in SQLite.
package store

import (
	"database/sql"
	"errors"
	"fmt"
	"maps"
	"os"
	"strings"
	"time"

	_ "github.com/mattn/go-sqlite3"
)

// SchemaVersion is bumped when the analysis pipeline changes in a way that
// warrants re-processing photos (see Photo.Version).
const SchemaVersion = 1

const schema = `
CREATE TABLE IF NOT EXISTS photos (
	id               INTEGER PRIMARY KEY,
	path             TEXT NOT NULL UNIQUE,
	size             INTEGER NOT NULL,
	mtime            INTEGER NOT NULL,
	fingerprint      TEXT NOT NULL,
	format           TEXT,
	width            INTEGER,
	height           INTEGER,
	taken_at         INTEGER,
	camera_make      TEXT,
	camera_model     TEXT,
	lens             TEXT,
	focal_length     REAL,
	focal35          REAL,
	fnumber          REAL,
	exposure_time    REAL,
	iso              INTEGER,
	flash            INTEGER,
	gps_lat          REAL,
	gps_lon          REAL,
	artist           TEXT,
	phash            INTEGER,
	sharpness        REAL,
	sharpness_global REAL,
	face_sharpness   REAL,
	brightness       REAL,
	highlights       REAL,
	shadows          REAL,
	dynamic_range    REAL,
	contrast         REAL,
	cast_a           REAL,
	cast_b           REAL,
	cast_strength    REAL,
	colorfulness     REAL,
	saturation       REAL,
	monochrome       INTEGER,
	noise            REAL,
	focus_score      REAL,
	exposure_score   REAL,
	color_score      REAL,
	noise_score      REAL,
	technical        REAL,
	-- MUSIQ's predicted opinion score (0-100, at 512 px; ml.MUSIQ), part of
	-- technical; NULL until scored (archivis quality backfill)
	musiq            REAL,
	aesthetic        REAL,
	overall          REAL,
	face_count       INTEGER NOT NULL DEFAULT 0,
	blockiness       REAL NOT NULL DEFAULT 1,
	-- where the photo came from (source.go): 0 not yet worked out, 1 a
	-- camera (its metadata names one), 2 a saved image, 3 a meme or screenshot
	source           INTEGER NOT NULL DEFAULT 0,
	-- 1: Apple Photos calls it a screenshot (screenshots.go). Never written
	-- by Save, and while set, Save keeps source 3 whatever analysis says.
	apple_shot       INTEGER NOT NULL DEFAULT 0,
	indexed_at       INTEGER NOT NULL,
	version          INTEGER NOT NULL,
	-- change counter: each Save takes the next value (see nextSeq), so a
	-- reader can find everything saved since it last looked
	seq              INTEGER NOT NULL DEFAULT 0,
	-- groups, worked out by RebuildGroups (groups.go), never by Save; 0 = none.
	-- burst_id: the burst (photo_groups id) this frame belongs to.
	-- stack_top: the best frame of this frame's stack of near-identical
	-- frames (itself, for the top); stack_size: frames in that stack;
	-- stacked: 1 for frames shown only through their stack's top.
	-- dup_id: the set of duplicates: identical images (same perceptual
	-- hash) and the highly similar shots of a stack.
	burst_id         INTEGER NOT NULL DEFAULT 0,
	stack_top        INTEGER NOT NULL DEFAULT 0,
	stack_size       INTEGER NOT NULL DEFAULT 0,
	stacked          INTEGER NOT NULL DEFAULT 0,
	dup_id           INTEGER NOT NULL DEFAULT 0
);
CREATE INDEX IF NOT EXISTS photos_fp      ON photos(fingerprint);
CREATE INDEX IF NOT EXISTS photos_taken   ON photos(taken_at);
CREATE INDEX IF NOT EXISTS photos_overall ON photos(overall);
CREATE INDEX IF NOT EXISTS photos_phash   ON photos(phash);
CREATE INDEX IF NOT EXISTS photos_burst   ON photos(taken_at, camera_make, camera_model);
CREATE INDEX IF NOT EXISTS photos_seq     ON photos(seq);
-- hidden stack members by their top (small: only stacked rows)
CREATE INDEX IF NOT EXISTS photos_stacked ON photos(stack_top) WHERE stacked = 1;

-- One row per burst (kind 1) or set of identical images (kind 2), with
-- what pages sort by, so a page of groups is an index range, not an
-- aggregation over every photo. id is the group's lowest member photo id.
CREATE TABLE IF NOT EXISTS photo_groups (
	kind          INTEGER NOT NULL,
	id            INTEGER NOT NULL,
	size          INTEGER NOT NULL,
	start_at      INTEGER NOT NULL,
	end_at        INTEGER NOT NULL,
	oldest_at     INTEGER NOT NULL DEFAULT 0,
	camera        TEXT NOT NULL DEFAULT '',
	best_id       INTEGER NOT NULL,
	best_overall  REAL NOT NULL,
	min_overall   REAL NOT NULL,
	max_technical REAL NOT NULL DEFAULT 0,
	max_aesthetic REAL NOT NULL DEFAULT 0,
	max_focus     REAL NOT NULL DEFAULT 0,
	focus_sharp   REAL NOT NULL DEFAULT 0,
	max_colorful  REAL NOT NULL DEFAULT 0,
	max_faces     INTEGER NOT NULL DEFAULT 0,
	faces_overall REAL NOT NULL DEFAULT 0,
	-- members that are memes or screenshots (a group of only those is left out by default)
	memes         INTEGER NOT NULL DEFAULT 0,
	members       TEXT NOT NULL,
	PRIMARY KEY (kind, id)
) WITHOUT ROWID;
CREATE INDEX IF NOT EXISTS photo_groups_overall   ON photo_groups(kind, best_overall);
CREATE INDEX IF NOT EXISTS photo_groups_worst2    ON photo_groups(kind, min_overall, id DESC);
CREATE INDEX IF NOT EXISTS photo_groups_end       ON photo_groups(kind, end_at);
CREATE INDEX IF NOT EXISTS photo_groups_oldest    ON photo_groups(kind, oldest_at = 0, oldest_at, id DESC);
CREATE INDEX IF NOT EXISTS photo_groups_technical ON photo_groups(kind, max_technical);
CREATE INDEX IF NOT EXISTS photo_groups_aesthetic ON photo_groups(kind, max_aesthetic);
CREATE INDEX IF NOT EXISTS photo_groups_focus     ON photo_groups(kind, max_focus, focus_sharp);
CREATE INDEX IF NOT EXISTS photo_groups_colorful  ON photo_groups(kind, max_colorful);
CREATE INDEX IF NOT EXISTS photo_groups_faces2    ON photo_groups(kind, max_faces, faces_overall);

-- Grouped photos, for the rebuild to find any left over from an earlier,
-- interrupted one (small: only photos in a group).
CREATE INDEX IF NOT EXISTS photos_in_burst ON photos(burst_id) WHERE burst_id != 0;
CREATE INDEX IF NOT EXISTS photos_in_dup   ON photos(dup_id) WHERE dup_id != 0;

-- Memes and screenshots by path, to count them (all, or below a folder)
-- without reading every photo; photos whose source is not worked out yet.
CREATE INDEX IF NOT EXISTS photos_memes     ON photos(path) WHERE source = 3;
CREATE INDEX IF NOT EXISTS photos_unsourced ON photos(id) WHERE source = 0;
CREATE INDEX IF NOT EXISTS photos_in_stack ON photos(stack_top) WHERE stack_size != 0; -- tops too, which need not be in a burst

-- Deleting a stack's top shows its other frames again; any delete marks
-- the groups for rebuilding (prune, cleanups), even of a photo not yet
-- grouped: a rebuild under way may have read it already.
CREATE TRIGGER IF NOT EXISTS photos_ungroup2 AFTER DELETE ON photos
BEGIN
	UPDATE photos SET stacked = 0, stack_top = 0, stack_size = 0 WHERE stacked = 1 AND stack_top = OLD.id;
	INSERT OR REPLACE INTO meta (key, value)
		VALUES ('groups_dirty', COALESCE((SELECT CAST(value AS INTEGER) FROM meta WHERE key = 'groups_dirty'), 0) + 1);
END;

-- A photo moved (a file recognised at a new path) changes the folders. Only
-- a real change counts: re-saving a photo writes its path unchanged.
DROP TRIGGER IF EXISTS photos_moved;
CREATE TRIGGER IF NOT EXISTS photos_moved2 AFTER UPDATE OF path ON photos
WHEN OLD.path IS NOT NEW.path
BEGIN
	INSERT OR REPLACE INTO meta (key, value)
		VALUES ('folders_dirty', COALESCE((SELECT CAST(value AS INTEGER) FROM meta WHERE key = 'folders_dirty'), 0) + 1);
END;

-- CLIP embeddings live in their own table so that filtering and counting
-- photos scans small rows (the 1 KB blobs made full scans ~7x slower).
CREATE TABLE IF NOT EXISTS photo_clip (
	photo_id INTEGER PRIMARY KEY REFERENCES photos(id) ON DELETE CASCADE,
	clip     BLOB NOT NULL
);

CREATE TABLE IF NOT EXISTS people (
	id         INTEGER PRIMARY KEY,
	name       TEXT NOT NULL UNIQUE COLLATE NOCASE,
	created_at INTEGER NOT NULL,
	-- the person's own, given once (by the trigger below) and never to
	-- another: an id is given out again once its person is removed, even
	-- within the second, so the id and created_at do not say who it is
	token      TEXT NOT NULL DEFAULT ''
);
CREATE TRIGGER IF NOT EXISTS people_token AFTER INSERT ON people WHEN NEW.token = ''
BEGIN
	UPDATE people SET token = lower(hex(randomblob(16))) WHERE id = NEW.id;
END;

CREATE TABLE IF NOT EXISTS faces (
	id            INTEGER PRIMARY KEY,
	photo_id      INTEGER NOT NULL REFERENCES photos(id) ON DELETE CASCADE,
	ordinal       INTEGER NOT NULL,
	x1 REAL, y1 REAL, x2 REAL, y2 REAL,
	score         REAL,
	width_px      REAL,
	sharpness     REAL,
	yaw           REAL,
	embedding     BLOB NOT NULL,
	person_id     INTEGER REFERENCES people(id) ON DELETE SET NULL,
	person_source TEXT,
	person_sim    REAL
);
CREATE INDEX IF NOT EXISTS faces_photo  ON faces(photo_id);
CREATE INDEX IF NOT EXISTS faces_person ON faces(person_id);

CREATE TABLE IF NOT EXISTS tags (
	photo_id INTEGER NOT NULL REFERENCES photos(id) ON DELETE CASCADE,
	tag      TEXT NOT NULL,
	score    REAL NOT NULL,
	PRIMARY KEY (photo_id, tag)
) WITHOUT ROWID;
CREATE INDEX IF NOT EXISTS tags_tag ON tags(tag, score);

CREATE TABLE IF NOT EXISTS errors (
	path  TEXT PRIMARY KEY,
	size  INTEGER,
	mtime INTEGER,
	error TEXT,
	at    INTEGER
);

CREATE TABLE IF NOT EXISTS meta (key TEXT PRIMARY KEY, value TEXT);

-- The folders indexed (archivis index ROOT...; archivis roots), shown as
-- the top level of Albums.
CREATE TABLE IF NOT EXISTS roots (
	path     TEXT PRIMARY KEY,
	added_at INTEGER NOT NULL DEFAULT 0,
	-- shown instead of the folder's own name ('' for that)
	name     TEXT NOT NULL DEFAULT ''
);

-- Every folder holding photos (at any depth below it), with its count,
-- best photo, newest date and scores: worked out with the groups
-- (RebuildFolders), so Albums pages read an index.
CREATE TABLE IF NOT EXISTS folders (
	path          TEXT PRIMARY KEY,
	parent        TEXT NOT NULL,
	total         INTEGER NOT NULL,
	cover_id      INTEGER NOT NULL,
	cover_overall REAL NOT NULL,
	-- the latest taken_at below (0: none dated), and how many photos below
	-- have an overall score and their sum (for the average)
	newest_at     INTEGER NOT NULL DEFAULT 0,
	scored        INTEGER NOT NULL DEFAULT 0,
	score_sum     REAL NOT NULL DEFAULT 0,
	-- of the photos below, how many are memes or screenshots
	memes         INTEGER NOT NULL DEFAULT 0
) WITHOUT ROWID;
CREATE INDEX IF NOT EXISTS folders_parent ON folders(parent, path);

CREATE TABLE IF NOT EXISTS aesthetic_models (
	id         TEXT PRIMARY KEY,
	name       TEXT NOT NULL,
	kind       TEXT NOT NULL,
	parent     TEXT,
	model      BLOB,
	active     INTEGER NOT NULL DEFAULT 0,
	weight     REAL NOT NULL DEFAULT 0,
	metrics    TEXT,
	created_at INTEGER NOT NULL
);

CREATE TABLE IF NOT EXISTS aesthetic_scores (
	photo_id INTEGER NOT NULL REFERENCES photos(id) ON DELETE CASCADE,
	model    TEXT NOT NULL,
	score    REAL NOT NULL,
	PRIMARY KEY (photo_id, model)
) WITHOUT ROWID;
CREATE INDEX IF NOT EXISTS aesthetic_scores_model ON aesthetic_scores(model);

CREATE TABLE IF NOT EXISTS aesthetic_feedback (
	id         INTEGER PRIMARY KEY,
	photo_id   INTEGER NOT NULL REFERENCES photos(id) ON DELETE CASCADE,
	rater      TEXT NOT NULL,
	rating     REAL,
	verdict    TEXT,
	shown      REAL,
	models     TEXT,
	created_at INTEGER NOT NULL,
	-- set when an admin took this rater's judgement of this photo out of
	-- training (it pulled the model the wrong way); kept for the record
	excluded_at INTEGER NOT NULL DEFAULT 0,
	excluded_by TEXT NOT NULL DEFAULT '',
	-- the aesthetic profile it was given for ('': the general taste). Each
	-- profile trains on its own judgements (profiles.go)
	profile    TEXT NOT NULL DEFAULT ''
);
CREATE INDEX IF NOT EXISTS aesthetic_feedback_photo ON aesthetic_feedback(photo_id);

-- Raters whose judgements are all left out of a profile's training
-- (profile '': the general taste's; models.go).
CREATE TABLE IF NOT EXISTS feedback_excluded_raters (
	rater   TEXT NOT NULL,
	by      TEXT NOT NULL,
	at      INTEGER NOT NULL,
	profile TEXT NOT NULL DEFAULT '',
	PRIMARY KEY (profile, rater)
);

-- Aesthetic profiles: named tastes (photojournalism, magazine) beside the
-- general one, each with its own blend of the aesthetic models and its own
-- score for every photo (profiles.go). The general taste has no row: its
-- blend is aesthetic_models.active and weight, its score photos.aesthetic.
CREATE TABLE IF NOT EXISTS aesthetic_profiles (
	name       TEXT PRIMARY KEY,
	title      TEXT NOT NULL,
	created_at INTEGER NOT NULL,
	created_by TEXT NOT NULL DEFAULT ''
);

-- A profile's blend: its models and their weights.
CREATE TABLE IF NOT EXISTS profile_models (
	profile TEXT NOT NULL,
	model   TEXT NOT NULL,
	weight  REAL NOT NULL,
	PRIMARY KEY (profile, model)
) WITHOUT ROWID;

-- A profile's score of a photo: the blend of its models' scores of it
-- (aesthetic_scores).
CREATE TABLE IF NOT EXISTS profile_scores (
	photo_id INTEGER NOT NULL REFERENCES photos(id) ON DELETE CASCADE,
	profile  TEXT NOT NULL,
	score    REAL NOT NULL,
	PRIMARY KEY (photo_id, profile)
) WITHOUT ROWID;

-- The profile a rater's judgements are given for unless they choose
-- another when judging (no row: the general taste).
CREATE TABLE IF NOT EXISTS rater_profiles (
	rater   TEXT PRIMARY KEY,
	profile TEXT NOT NULL,
	by      TEXT NOT NULL,
	at      INTEGER NOT NULL
);

-- Named faces an admin looked at and kept, though they looked unlike the
-- person's others: not listed as suspect again while named the same.
CREATE TABLE IF NOT EXISTS label_reviews (
	face_id   INTEGER PRIMARY KEY REFERENCES faces(id) ON DELETE CASCADE,
	person_id INTEGER NOT NULL,
	by        TEXT NOT NULL,
	at        INTEGER NOT NULL
);

-- Photos each account has starred (user_id 0: everyone, without accounts).
-- Accounts are never deleted (only disabled), so their stars stay theirs.
CREATE TABLE IF NOT EXISTS stars (
	user_id  INTEGER NOT NULL,
	photo_id INTEGER NOT NULL REFERENCES photos(id) ON DELETE CASCADE,
	at       INTEGER NOT NULL,
	PRIMARY KEY (user_id, photo_id)
) WITHOUT ROWID;
CREATE INDEX IF NOT EXISTS stars_photo ON stars(photo_id);

-- What each account wants done with a photo (flags.go): 1 keep, 2 move to
-- slow storage, 3 delete (user_id 0: everyone, without accounts). Only the
-- admins' flags decide; the others' are suggestions for them.
CREATE TABLE IF NOT EXISTS flags (
	user_id  INTEGER NOT NULL,
	photo_id INTEGER NOT NULL REFERENCES photos(id) ON DELETE CASCADE,
	flag     INTEGER NOT NULL,
	at       INTEGER NOT NULL,
	PRIMARY KEY (user_id, photo_id)
) WITHOUT ROWID;
CREATE INDEX IF NOT EXISTS flags_photo ON flags(photo_id);

-- Files moved on those decisions: to slow storage (kind 2, still
-- catalogued, at to_path) or to the delete location (kind 3, no longer
-- catalogued).
CREATE TABLE IF NOT EXISTS flag_moves (
	id        INTEGER PRIMARY KEY,
	at        INTEGER NOT NULL,
	kind      INTEGER NOT NULL,
	from_path TEXT NOT NULL,
	to_path   TEXT NOT NULL,
	decided   TEXT NOT NULL DEFAULT ''
);

-- Moves under way: written before a file is touched, removed once the
-- catalogue has the move or the file is where it was. A row left by a run
-- that was cut short is what lets the next one take the file at to_path
-- for this photo's. token is that of the location to_path is in: what is
-- found, or not, at to_path counts only while that location is there.
CREATE TABLE IF NOT EXISTS flag_moving (
	photo_id INTEGER PRIMARY KEY REFERENCES photos(id) ON DELETE CASCADE,
	kind INTEGER NOT NULL,
	from_path TEXT NOT NULL,
	to_path TEXT NOT NULL,
	at INTEGER NOT NULL,
	token TEXT NOT NULL DEFAULT ''
);

-- Photos a collection's relocation re-pointed (folders.go), until an index
-- confirms each by its content: where it was catalogued before (old_path;
-- '' if a version that did not keep it relocated the photo), and its file's
-- date there. A photo that turns out not to be the file at its new path
-- goes back there.
CREATE TABLE IF NOT EXISTS photo_relocated (
	photo_id  INTEGER PRIMARY KEY REFERENCES photos(id) ON DELETE CASCADE,
	old_path  TEXT NOT NULL,
	old_mtime INTEGER NOT NULL
);

-- The folders flagged files are moved to (locations.go): for slow storage
-- (kind 2) and deletion (kind 3), the current one of each kind and those
-- used before. A past slow-storage location still holds catalogued photos.
-- token is what the folder's marker file holds: the same token found in
-- another folder means the same storage, moved or mounted elsewhere.
CREATE TABLE IF NOT EXISTS storage_locations (
	id          INTEGER PRIMARY KEY,
	kind        INTEGER NOT NULL,
	dir         TEXT NOT NULL,
	token       TEXT NOT NULL,
	system_disk INTEGER NOT NULL DEFAULT 0,
	current     INTEGER NOT NULL DEFAULT 0,
	added_at    INTEGER NOT NULL,
	retired_at  INTEGER NOT NULL DEFAULT 0
);
CREATE UNIQUE INDEX IF NOT EXISTS storage_locations_current ON storage_locations(kind) WHERE current = 1;

-- Photos moved to the delete location (deleted.go): what people gave each
-- (named faces, ratings and verdicts, stars) is kept here when it leaves
-- the catalogue, so that restoring it brings that back. A restore is
-- requested in the web interface or with archivis flags restore; the
-- server moves the file back, and the next index run that catalogues it
-- (by path, size and date, or by content) puts back what was kept.
CREATE TABLE IF NOT EXISTS deleted_photos (
	id                   INTEGER PRIMARY KEY,
	fingerprint          TEXT NOT NULL,
	size                 INTEGER NOT NULL,
	mtime                INTEGER NOT NULL,
	path                 TEXT NOT NULL,
	deleted_path         TEXT NOT NULL,
	given                TEXT NOT NULL,
	deleted_at           INTEGER NOT NULL,
	decided              TEXT NOT NULL DEFAULT '',
	restore_requested_at INTEGER NOT NULL DEFAULT 0,
	restore_requested_by TEXT NOT NULL DEFAULT '',
	moved_back_at        INTEGER NOT NULL DEFAULT 0,
	restored_at          INTEGER NOT NULL DEFAULT 0,
	gone_at              INTEGER NOT NULL DEFAULT 0,
	-- where it was catalogued when moved to the delete location: path, or
	-- for one deleted from slow storage, its place there
	moved_from           TEXT NOT NULL DEFAULT '',
	-- named faces not found again when it was catalogued again (as in
	-- given; '' for none), and the photo they are still to come to
	names_pending        TEXT NOT NULL DEFAULT '',
	restored_photo       INTEGER NOT NULL DEFAULT 0,
	-- names not given back, their people removed since ('' for none)
	names_lost           TEXT NOT NULL DEFAULT ''
);
CREATE INDEX IF NOT EXISTS deleted_photos_fp   ON deleted_photos(fingerprint) WHERE restored_at = 0;
CREATE INDEX IF NOT EXISTS deleted_photos_path ON deleted_photos(path) WHERE restored_at = 0;
CREATE INDEX IF NOT EXISTS deleted_photos_names ON deleted_photos(restored_photo) WHERE names_pending != '';

-- A photo that leaves the catalogue no longer waits for names: its id may
-- be given to another photo.
CREATE TRIGGER IF NOT EXISTS photos_names_pending AFTER DELETE ON photos
BEGIN
	UPDATE deleted_photos SET names_pending = '', restored_photo = 0 WHERE restored_photo = OLD.id AND names_pending != '';
END;

-- Fixity (fixity.go): each photo's file read again, and its content
-- compared with the fingerprint it was catalogued with. fingerprint is the
-- one checked: a photo indexed again with new content is unchecked again.
-- A check that failed (ok 0) found other content (got), or could not read
-- the file though it was there (error: why).
CREATE TABLE IF NOT EXISTS fixity (
	photo_id    INTEGER PRIMARY KEY REFERENCES photos(id) ON DELETE CASCADE,
	fingerprint TEXT NOT NULL,
	checked_at  INTEGER NOT NULL,
	ok          INTEGER NOT NULL,
	got         TEXT NOT NULL DEFAULT '',
	error       TEXT NOT NULL DEFAULT ''
);
-- content a check found in a file (got, a whole-content fingerprint) in
-- place of what its photo was catalogued with (fingerprint), and the file
-- it was found in: its photo's record (photo_id), its name without its
-- folder (name) and its date (mtime); 0, '' and 0 in rows kept before each
-- was: any. The corrupted file's photo, catalogued with got (indexed
-- again), is still failed. The record is not a reference: a renamed
-- folder's file is catalogued anew, and is known by its name and date once
-- its old record is gone. Not the content alone: another photo may
-- properly hold it.
CREATE TABLE IF NOT EXISTS fixity_rot (
	got         TEXT NOT NULL,
	fingerprint TEXT NOT NULL,
	found_at    INTEGER NOT NULL,
	mtime       INTEGER NOT NULL DEFAULT 0,
	name        TEXT NOT NULL DEFAULT '',
	photo_id    INTEGER NOT NULL DEFAULT 0,
	PRIMARY KEY (got, fingerprint, mtime, name, photo_id)
) WITHOUT ROWID;
CREATE INDEX IF NOT EXISTS fixity_failed ON fixity(photo_id) WHERE ok = 0;
-- when verify last tried a photo it could not check (not there, edited
-- since, unreadable): it goes to the end of the queue all the same, while
-- it is catalogued with the content it had then (fingerprint)
CREATE TABLE IF NOT EXISTS fixity_tries (
	photo_id    INTEGER PRIMARY KEY REFERENCES photos(id) ON DELETE CASCADE,
	tried_at    INTEGER NOT NULL,
	fingerprint TEXT NOT NULL DEFAULT ''
);

-- What the files say about themselves (filemeta.go): read from embedded
-- XMP, IPTC-IIM and XMP sidecars, as Lightroom, Capture One, Photo
-- Mechanic and others wrote it. Never written back by Archivis. sidecar
-- (with its size and date) is the sidecar read, so that one changed since
-- is read again although the photo is unchanged.
CREATE TABLE IF NOT EXISTS photo_meta (
	photo_id      INTEGER PRIMARY KEY REFERENCES photos(id) ON DELETE CASCADE,
	title         TEXT NOT NULL DEFAULT '',
	caption       TEXT NOT NULL DEFAULT '',
	headline      TEXT NOT NULL DEFAULT '',
	keywords      TEXT NOT NULL DEFAULT '',
	rating        INTEGER,
	label         TEXT NOT NULL DEFAULT '',
	creator       TEXT NOT NULL DEFAULT '',
	place         TEXT NOT NULL DEFAULT '',
	people        TEXT NOT NULL DEFAULT '',
	sources       TEXT NOT NULL DEFAULT '',
	sidecar       TEXT NOT NULL DEFAULT '',
	sidecar_size  INTEGER NOT NULL DEFAULT 0,
	sidecar_mtime INTEGER NOT NULL DEFAULT 0,
	read_at       INTEGER NOT NULL,
	-- title, headline, caption, keywords and place in any case (NameKey),
	-- for the Words filter: SQLite's own case folding is ASCII only
	search        TEXT NOT NULL DEFAULT '',
	-- every sidecar read (the shared NAME.xmp, the photo's own), with
	-- their sizes and dates (xmp.Signature): one changing is read again
	sidecars      TEXT NOT NULL DEFAULT ''
);
-- keyword as the file spells it; key in any case (NameKey)
CREATE TABLE IF NOT EXISTS photo_keywords (
	photo_id INTEGER NOT NULL REFERENCES photos(id) ON DELETE CASCADE,
	keyword  TEXT NOT NULL,
	key      TEXT NOT NULL,
	PRIMARY KEY (photo_id, key)
) WITHOUT ROWID;
CREATE INDEX IF NOT EXISTS photo_keywords_key ON photo_keywords(key);

-- Sidecars Archivis wrote (sidecars.go), when the sidecars setting is on:
-- what it wrote (digest), so a photo's sidecar is written again only when
-- the names given in Archivis change; names: those it wrote, one a line.
-- size, mtime, content: the sidecar's size, date (nanoseconds) and a hash
-- of its bytes as Archivis left it (0 and '': not known), so that one
-- another program saved since is looked into.
CREATE TABLE IF NOT EXISTS sidecar_state (
	photo_id   INTEGER PRIMARY KEY REFERENCES photos(id) ON DELETE CASCADE,
	sidecar    TEXT NOT NULL,
	digest     TEXT NOT NULL,
	names      TEXT NOT NULL DEFAULT '',
	written_at INTEGER NOT NULL,
	size       INTEGER NOT NULL DEFAULT 0,
	mtime      INTEGER NOT NULL DEFAULT 0,
	content    TEXT NOT NULL DEFAULT ''
);
-- Sets (sets.go): photos people put together by hand, from any folder.
-- Each belongs to the account that made it (owner_id 0: everyone, without
-- accounts), private to it until shared.
-- name_key: the name in any case as Unicode has it (NameKey); one owner's
-- set names are unique so, where SQLite's NOCASE folds ASCII only
-- AUTOINCREMENT: a deleted set's id is never given out again, so a page
-- still open on it can't change a set made since
CREATE TABLE IF NOT EXISTS sets (
	id         INTEGER PRIMARY KEY AUTOINCREMENT,
	owner_id   INTEGER NOT NULL,
	name       TEXT NOT NULL,
	shared     INTEGER NOT NULL DEFAULT 0,
	created_at INTEGER NOT NULL,
	updated_at INTEGER NOT NULL,
	name_key   TEXT NOT NULL DEFAULT ''
);
CREATE UNIQUE INDEX IF NOT EXISTS sets_owner_key ON sets(owner_id, name_key);
CREATE TABLE IF NOT EXISTS set_photos (
	set_id   INTEGER NOT NULL REFERENCES sets(id) ON DELETE CASCADE,
	photo_id INTEGER NOT NULL REFERENCES photos(id) ON DELETE CASCADE,
	added_by INTEGER NOT NULL DEFAULT 0,
	added_at INTEGER NOT NULL,
	PRIMARY KEY (set_id, photo_id)
) WITHOUT ROWID;
CREATE INDEX IF NOT EXISTS set_photos_photo ON set_photos(photo_id);

CREATE TABLE IF NOT EXISTS users (
	id          INTEGER PRIMARY KEY,
	name        TEXT NOT NULL,
	name_key    TEXT NOT NULL UNIQUE,
	role        TEXT NOT NULL,
	pw_hash     TEXT,
	created_at  INTEGER NOT NULL,
	disabled_at INTEGER
);

CREATE TABLE IF NOT EXISTS invites (
	token_hash TEXT PRIMARY KEY,
	name       TEXT NOT NULL,
	role       TEXT NOT NULL,
	user_id    INTEGER REFERENCES users(id) ON DELETE CASCADE,
	created_by TEXT,
	created_at INTEGER NOT NULL,
	expires_at INTEGER NOT NULL,
	used_at    INTEGER
);

CREATE TABLE IF NOT EXISTS sessions (
	token_hash TEXT PRIMARY KEY,
	user_id    INTEGER NOT NULL REFERENCES users(id) ON DELETE CASCADE,
	created_at INTEGER NOT NULL,
	expires_at INTEGER NOT NULL,
	last_seen  INTEGER NOT NULL,
	client     TEXT
);
CREATE INDEX IF NOT EXISTS sessions_user ON sessions(user_id);
`

// Store is the catalogue database.
type Store struct {
	DB *sql.DB
}

// Open opens (creating if needed) the database at path.
func Open(path string) (*Store, error) {
	// _txlock=immediate: every transaction here writes, so take the write
	// lock when it begins. A deferred transaction that reads first fails at
	// once with "database is locked" if another writer (the indexer, in
	// another process) commits before its first write, and the busy timeout
	// cannot help; an immediate one waits its turn (up to 30 s) instead.
	dsn := "file:" + path + "?_journal_mode=WAL&_synchronous=NORMAL&_busy_timeout=30000&_foreign_keys=on&_cache_size=-131072&_txlock=immediate"
	db, err := sql.Open("sqlite3", dsn)
	if err != nil {
		return nil, err
	}
	db.SetMaxOpenConns(8)
	if err := migrateClipColumn(db); err != nil {
		db.Close()
		return nil, fmt.Errorf("migrating catalogue: %w", err)
	}
	if err := addMissingColumns(db); err != nil {
		db.Close()
		return nil, fmt.Errorf("migrating catalogue: %w", err)
	}
	if err := fillSetKeys(db); err != nil {
		db.Close()
		return nil, fmt.Errorf("migrating catalogue: %w", err)
	}
	if err := setsAutoincrement(db); err != nil {
		db.Close()
		return nil, fmt.Errorf("migrating catalogue: %w", err)
	}
	// an earlier release created photos_burst with a different column order
	db.Exec(`DROP INDEX IF EXISTS photos_burst_v1`)
	// group sort indexes replaced by ones matching their ORDER BY exactly
	for _, old := range []string{"photo_groups_worst", "photo_groups_start", "photo_groups_start2", "photo_groups_faces"} {
		db.Exec(`DROP INDEX IF EXISTS ` + old)
	}
	db.Exec(`DROP TRIGGER IF EXISTS photos_ungroup`) // replaced by photos_ungroup2
	var oldDef string
	db.QueryRow(`SELECT sql FROM sqlite_master WHERE name = 'photos_burst'`).Scan(&oldDef)
	if strings.Contains(oldDef, "camera_make, camera_model, taken_at") {
		db.Exec(`DROP INDEX photos_burst`)
	}
	// a fixity_rot made before it kept the file it was found in (its key
	// was the two fingerprints alone, then those and the file's date) is
	// made anew, its rows kept with what they have
	var rotKey int
	db.QueryRow(`SELECT COALESCE(SUM(pk > 0), 0) FROM pragma_table_info('fixity_rot')`).Scan(&rotKey)
	if rotKey == 2 || rotKey == 3 {
		if err := remakeFixityRot(db, rotKey == 3); err != nil {
			db.Close()
			return nil, fmt.Errorf("migrating catalogue: %w", err)
		}
	}
	// a feedback_excluded_raters from before profiles, keyed by the rater
	// alone, is made anew: its raters were left out of the general taste
	var ratersKey int
	db.QueryRow(`SELECT COALESCE(SUM(pk > 0), 0) FROM pragma_table_info('feedback_excluded_raters')`).Scan(&ratersKey)
	if ratersKey == 1 {
		if err := remakeExcludedRaters(db); err != nil {
			db.Close()
			return nil, fmt.Errorf("migrating catalogue: %w", err)
		}
	}
	if _, err := db.Exec(schema); err != nil {
		db.Close()
		return nil, fmt.Errorf("initialising schema: %w", err)
	}
	if err := migrateFlagLocations(db); err != nil {
		db.Close()
		return nil, fmt.Errorf("migrating catalogue: %w", err)
	}
	// failures recorded before fixity_rot was kept, each for its own photo.
	// Looked for first: an open with nothing to carry over writes nothing,
	// so it doesn't wait for (or fail on) another process that is writing
	var one int
	if db.QueryRow(`SELECT 1`+fixityUncarried+` LIMIT 1`).Scan(&one) == nil {
		if _, err := db.Exec(fixityCarry); err != nil {
			db.Close()
			return nil, fmt.Errorf("migrating catalogue: %w", err)
		}
	}
	// people made before each had a token of their own. Looked for first:
	// an open with nothing to do writes nothing
	if db.QueryRow(`SELECT 1 FROM people WHERE token = '' LIMIT 1`).Scan(&one) == nil {
		if _, err := db.Exec(`UPDATE people SET token = lower(hex(randomblob(16))) WHERE token = ''`); err != nil {
			db.Close()
			return nil, fmt.Errorf("migrating catalogue: %w", err)
		}
	}
	return &Store{DB: db}, nil
}

// remakeFixityRot makes anew a fixity_rot from before it kept the file its
// content was found in: its rows are kept, with the file's date if the
// table had it (dated), and no name or record (any file with that date).
func remakeFixityRot(db *sql.DB, dated bool) error {
	tx, err := db.Begin()
	if err != nil {
		return err
	}
	defer tx.Rollback()
	mtime := "0" // (a date column added to the old table meanwhile holds 0 too)
	if dated {
		mtime = "mtime"
	}
	for _, q := range []string{
		`ALTER TABLE fixity_rot RENAME TO fixity_rot_before`,
		`CREATE TABLE fixity_rot (
			got         TEXT NOT NULL,
			fingerprint TEXT NOT NULL,
			found_at    INTEGER NOT NULL,
			mtime       INTEGER NOT NULL DEFAULT 0,
			name        TEXT NOT NULL DEFAULT '',
			photo_id    INTEGER NOT NULL DEFAULT 0,
			PRIMARY KEY (got, fingerprint, mtime, name, photo_id)
		) WITHOUT ROWID`,
		`INSERT INTO fixity_rot (got, fingerprint, found_at, mtime) SELECT got, fingerprint, found_at, ` + mtime + ` FROM fixity_rot_before`,
		`DROP TABLE fixity_rot_before`,
	} {
		if _, err := tx.Exec(q); err != nil {
			return err
		}
	}
	return tx.Commit()
}

// remakeExcludedRaters makes anew a feedback_excluded_raters from before
// profiles, whose key was the rater alone: its rows are kept, as raters
// left out of the general taste (the only one there was).
func remakeExcludedRaters(db *sql.DB) error {
	tx, err := db.Begin()
	if err != nil {
		return err
	}
	defer tx.Rollback()
	for _, q := range []string{
		`ALTER TABLE feedback_excluded_raters RENAME TO feedback_excluded_raters_before`,
		`CREATE TABLE feedback_excluded_raters (
			rater   TEXT NOT NULL,
			by      TEXT NOT NULL,
			at      INTEGER NOT NULL,
			profile TEXT NOT NULL DEFAULT '',
			PRIMARY KEY (profile, rater)
		)`,
		`INSERT INTO feedback_excluded_raters (rater, by, at, profile) SELECT rater, by, at, '' FROM feedback_excluded_raters_before`,
		`DROP TABLE feedback_excluded_raters_before`,
	} {
		if _, err := tx.Exec(q); err != nil {
			return err
		}
	}
	return tx.Commit()
}

func (s *Store) Close() error { return s.DB.Close() }

// nextSeq takes the next change number inside a write transaction. SQLite
// has a single writer, so numbers become visible in commit order: a reader
// that remembers the highest number it has seen misses nothing, however
// long the save took.
func nextSeq(tx *sql.Tx) (int64, error) {
	if _, err := tx.Exec(`INSERT INTO meta (key, value) VALUES ('seq', '1')
		ON CONFLICT(key) DO UPDATE SET value = CAST(value AS INTEGER) + 1`); err != nil {
		return 0, err
	}
	var n int64
	err := tx.QueryRow(`SELECT CAST(value AS INTEGER) FROM meta WHERE key = 'seq'`).Scan(&n)
	return n, err
}

// MaxSeq is the latest change number committed (0 if none).
func (s *Store) MaxSeq() int64 {
	var n int64
	s.DB.QueryRow(`SELECT CAST(value AS INTEGER) FROM meta WHERE key = 'seq'`).Scan(&n)
	return n
}

// migrateClipColumn moves embeddings out of the photos table in catalogues
// created by earlier versions.
func migrateClipColumn(db *sql.DB) error {
	rows, err := db.Query(`PRAGMA table_info(photos)`)
	if err != nil {
		return err
	}
	has := false
	for rows.Next() {
		var cid, notnull, pk int
		var name, typ string
		var dflt any
		rows.Scan(&cid, &name, &typ, &notnull, &dflt, &pk)
		if name == "clip" {
			has = true
		}
	}
	rows.Close()
	if !has {
		return nil
	}
	fmt.Fprintln(os.Stderr, "upgrading catalogue: moving embeddings to their own table (one-off, may take a few minutes)…")
	for _, q := range []string{
		`CREATE TABLE IF NOT EXISTS photo_clip (photo_id INTEGER PRIMARY KEY REFERENCES photos(id) ON DELETE CASCADE, clip BLOB NOT NULL)`,
		`INSERT OR REPLACE INTO photo_clip (photo_id, clip) SELECT id, clip FROM photos WHERE clip IS NOT NULL`,
		`ALTER TABLE photos DROP COLUMN clip`,
	} {
		if _, err := db.Exec(q); err != nil {
			return err
		}
	}
	_, err = db.Exec(`VACUUM`)
	return err
}

// addMissingColumns brings tables created by older versions up to the
// current schema by adding every column the schema declares that the table
// lacks. Column definitions are read from the schema itself, so new columns
// are migrated without a hand-written list. SQLite cannot add PRIMARY KEY or
// UNIQUE columns, and NOT NULL columns need a default, which is supplied.
func addMissingColumns(db *sql.DB) error {
	for table, cols := range schemaColumns() {
		var n int
		if err := db.QueryRow(`SELECT COUNT(*) FROM sqlite_master WHERE type = 'table' AND name = ?`, table).Scan(&n); err != nil {
			return err
		}
		if n == 0 {
			continue // fresh catalogue: the schema creates it
		}
		have := map[string]bool{}
		rows, err := db.Query(`SELECT name FROM pragma_table_info(?)`, table)
		if err != nil {
			return err
		}
		for rows.Next() {
			var name string
			if err := rows.Scan(&name); err != nil {
				rows.Close()
				return err
			}
			have[name] = true
		}
		rows.Close()
		for _, c := range cols {
			if have[c.name] {
				continue
			}
			decl := c.decl
			up := strings.ToUpper(decl)
			if strings.Contains(up, "PRIMARY KEY") || strings.Contains(up, "UNIQUE") {
				return fmt.Errorf("table %s lacks key column %s and cannot be upgraded in place", table, c.name)
			}
			// Existing rows get a typed default: the Go code scans most
			// columns into plain strings/numbers, which cannot hold NULL.
			// Columns it reads as nullable keep NULL ("unknown").
			if !strings.Contains(up, "DEFAULT") && !nullableColumns[c.name] {
				if strings.HasPrefix(up, "TEXT") {
					decl += " DEFAULT ''"
				} else if !strings.HasPrefix(up, "BLOB") {
					decl += " DEFAULT 0"
				}
			}
			if _, err := db.Exec(`ALTER TABLE ` + table + ` ADD COLUMN ` + c.name + ` ` + decl); err != nil {
				return fmt.Errorf("adding %s.%s: %w", table, c.name, err)
			}
		}
	}
	return nil
}

type columnDef struct{ name, decl string }

// nullableColumns are scanned into sql.Null* types, where NULL means unknown.
var nullableColumns = map[string]bool{
	"gps_lat": true, "gps_lon": true, "face_sharpness": true, "aesthetic": true, "musiq": true,
	"person_id": true, "person_source": true, "person_sim": true,
}

// schemaColumns parses the column definitions of each CREATE TABLE in schema.
func schemaColumns() map[string][]columnDef {
	out := map[string][]columnDef{}
	var table string
	for _, line := range strings.Split(schema, "\n") {
		t := strings.TrimSpace(line)
		switch {
		case strings.HasPrefix(t, "CREATE TABLE IF NOT EXISTS "):
			f := strings.Fields(strings.TrimPrefix(t, "CREATE TABLE IF NOT EXISTS "))
			table = f[0]
		case table != "" && strings.HasPrefix(t, ")"):
			table = ""
		case table != "" && t != "" && !strings.HasPrefix(t, "--"):
			t = strings.TrimSuffix(t, ",")
			f := strings.Fields(t)
			if len(f) < 2 || strings.ToUpper(f[0]) == "PRIMARY" || strings.ToUpper(f[0]) == "UNIQUE" {
				continue // table constraints, not columns
			}
			// "x1 REAL, y1 REAL, ..." declares several columns on one line
			for _, part := range strings.Split(t, ",") {
				pf := strings.Fields(strings.TrimSpace(part))
				if len(pf) >= 2 {
					out[table] = append(out[table], columnDef{pf[0], strings.Join(pf[1:], " ")})
				}
			}
		}
	}
	return out
}

// CLIP returns the stored embedding of a photo (nil if none).
func (s *Store) CLIP(photoID int64) ([]byte, error) {
	var b []byte
	err := s.DB.QueryRow(`SELECT clip FROM photo_clip WHERE photo_id = ?`, photoID).Scan(&b)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, nil
	}
	return b, err
}

// Photo is one catalogued image.
type Photo struct {
	ID              int64
	Path            string
	Size            int64
	MTime           int64
	Fingerprint     string
	Format          string
	Width, Height   int
	TakenAt         int64 // unix seconds; 0 = unknown
	CameraMake      string
	CameraModel     string
	Lens            string
	FocalLength     float64
	Focal35         float64
	FNumber         float64
	ExposureTime    float64
	ISO             int
	Flash           bool
	GPSLat, GPSLon  sql.NullFloat64
	Artist          string
	PHash           uint64
	Sharpness       float64
	SharpnessGlobal float64
	FaceSharpness   sql.NullFloat64
	Brightness      float64
	Highlights      float64
	Shadows         float64
	DynamicRange    float64
	Contrast        float64
	CastA, CastB    float64
	CastStrength    float64
	Colorfulness    float64
	Saturation      float64
	Monochrome      bool
	Noise           float64
	FocusScore      float64
	ExposureScore   float64
	ColorScore      float64
	NoiseScore      float64
	Technical       float64
	MUSIQ           sql.NullFloat64 // MUSIQ's opinion score (0-100), part of Technical; invalid until scored
	Aesthetic       sql.NullFloat64
	Overall         float64
	FaceCount       int
	Blockiness      float64 // JPEG block artefacts, 1 = none
	CLIP            []byte  // float16 embedding (stored in photo_clip; not filled by queries — see Store.CLIP)
	IndexedAt       int64
	Version         int
	Source          int // SourceCamera, SourceSaved, SourceMeme; 0 = not yet worked out

	// Groups (read-only here: set by RebuildGroups, never by Save).
	BurstID   int64 // the burst this frame belongs to (0 = none)
	StackTop  int64 // best frame of this frame's stack (0 = not stacked)
	StackSize int   // frames in that stack
	Stacked   bool  // shown only through StackTop
	DupID     int64 // the set of duplicates (0 = none)
}

// Face is a detected face.
type Face struct {
	ID             int64
	PhotoID        int64
	Ordinal        int
	X1, Y1, X2, Y2 float64 // normalised 0..1
	Score          float64
	WidthPx        float64
	Sharpness      float64
	Yaw            float64
	Embedding      []byte // float16
	PersonID       sql.NullInt64
	PersonSource   sql.NullString
	PersonSim      sql.NullFloat64
}

// Tag is a classifier label.
type Tag struct {
	Tag   string
	Score float64
}

const photoCols = `id, path, size, mtime, fingerprint, format, width, height, taken_at,
	camera_make, camera_model, lens, focal_length, focal35, fnumber, exposure_time, iso, flash,
	gps_lat, gps_lon, artist, phash, sharpness, sharpness_global, face_sharpness, brightness,
	highlights, shadows, dynamic_range, contrast, cast_a, cast_b, cast_strength, colorfulness,
	saturation, monochrome, noise, focus_score, exposure_score, color_score, noise_score,
	technical, aesthetic, overall, face_count, blockiness, indexed_at, version, source, musiq`

// readCols are photoCols plus the group columns. Reads use them; writes
// (insertPhotoSQL, updatePhotoSQL) use photoCols, so saving a re-indexed
// photo never resets its groups.
const readCols = photoCols + `, burst_id, stack_top, stack_size, stacked, dup_id`

func (p *Photo) scanArgs() []any {
	return []any{&p.ID, &p.Path, &p.Size, &p.MTime, &p.Fingerprint, &p.Format, &p.Width, &p.Height, &p.TakenAt,
		&p.CameraMake, &p.CameraModel, &p.Lens, &p.FocalLength, &p.Focal35, &p.FNumber, &p.ExposureTime, &p.ISO, &p.Flash,
		&p.GPSLat, &p.GPSLon, &p.Artist, (*int64ptr)(&p.PHash), &p.Sharpness, &p.SharpnessGlobal, &p.FaceSharpness, &p.Brightness,
		&p.Highlights, &p.Shadows, &p.DynamicRange, &p.Contrast, &p.CastA, &p.CastB, &p.CastStrength, &p.Colorfulness,
		&p.Saturation, &p.Monochrome, &p.Noise, &p.FocusScore, &p.ExposureScore, &p.ColorScore, &p.NoiseScore,
		&p.Technical, &p.Aesthetic, &p.Overall, &p.FaceCount, &p.Blockiness, &p.IndexedAt, &p.Version, &p.Source, &p.MUSIQ,
		&p.BurstID, &p.StackTop, &p.StackSize, &p.Stacked, &p.DupID}
}

// int64ptr lets a uint64 phash round-trip through SQLite's signed integers.
type int64ptr uint64

func (u *int64ptr) Scan(v any) error {
	switch x := v.(type) {
	case int64:
		*u = int64ptr(uint64(x))
	case nil:
		*u = 0
	default:
		return fmt.Errorf("phash: unexpected %T", v)
	}
	return nil
}

func (p *Photo) insertArgs() []any {
	return []any{p.Path, p.Size, p.MTime, p.Fingerprint, p.Format, p.Width, p.Height, p.TakenAt,
		p.CameraMake, p.CameraModel, p.Lens, p.FocalLength, p.Focal35, p.FNumber, p.ExposureTime, p.ISO, p.Flash,
		p.GPSLat, p.GPSLon, p.Artist, int64(p.PHash), p.Sharpness, p.SharpnessGlobal, p.FaceSharpness, p.Brightness,
		p.Highlights, p.Shadows, p.DynamicRange, p.Contrast, p.CastA, p.CastB, p.CastStrength, p.Colorfulness,
		p.Saturation, p.Monochrome, p.Noise, p.FocusScore, p.ExposureScore, p.ColorScore, p.NoiseScore,
		p.Technical, p.Aesthetic, p.Overall, p.FaceCount, p.Blockiness, p.IndexedAt, p.Version, p.Source, p.MUSIQ}
}

var insertPhotoSQL = func() string {
	cols := strings.TrimPrefix(photoCols, "id, ")
	n := strings.Count(cols, ",") + 1
	return "INSERT INTO photos (" + cols + ") VALUES (" + strings.TrimSuffix(strings.Repeat("?,", n), ",") + ")"
}()

var updatePhotoSQL = func() string {
	cols := strings.Split(strings.TrimPrefix(photoCols, "id, "), ",")
	for i, c := range cols {
		cols[i] = strings.TrimSpace(c) + " = ?"
		if cols[i] == "source = ?" { // Apple's screenshot flag outranks a re-analysis
			cols[i] = "source = CASE WHEN apple_shot = 1 THEN 3 ELSE ? END"
		}
	}
	return "UPDATE photos SET " + strings.Join(cols, ", ") + " WHERE id = ?"
}()

// Known describes what the catalogue already has for a path.
type Known struct {
	ID          int64
	Size        int64
	MTime       int64 // 0 for a relocated photo, until it is confirmed
	Version     int
	Fingerprint string
	// Unconfirmed: a relocation re-pointed the photo to this path, and no
	// index has yet found the file there to be it, by its content. Until
	// then it never passes for unchanged, and is never saved over.
	Unconfirmed bool
	// of an unconfirmed photo: where it was relocated from, and its file's
	// date there ("" and 0 where that was not noted)
	OldPath  string
	OldMTime int64
	// what the file's metadata was read with: whether it was read, and
	// the sidecar ("" for none) with its size and date (Unix nanoseconds)
	MetaRead                  bool
	Sidecar                   string
	SidecarSize, SidecarMTime int64
	// every sidecar read, as xmp.Signature gives them ("" for none)
	Sidecars string
}

// Lookup returns the catalogue state of a path, if any.
func (s *Store) Lookup(path string) (*Known, error) {
	var k Known
	err := s.DB.QueryRow(`SELECT p.id, p.size, p.mtime, p.version, p.fingerprint,
		r.photo_id IS NOT NULL, COALESCE(r.old_path, ''), COALESCE(r.old_mtime, 0), m.photo_id IS NOT NULL,
		COALESCE(m.sidecar, ''), COALESCE(m.sidecar_size, 0), COALESCE(m.sidecar_mtime, 0), COALESCE(m.sidecars, '')
		FROM photos p LEFT JOIN photo_relocated r ON r.photo_id = p.id LEFT JOIN photo_meta m ON m.photo_id = p.id WHERE p.path = ?`, path).
		Scan(&k.ID, &k.Size, &k.MTime, &k.Version, &k.Fingerprint, &k.Unconfirmed, &k.OldPath, &k.OldMTime,
			&k.MetaRead, &k.Sidecar, &k.SidecarSize, &k.SidecarMTime, &k.Sidecars)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, nil
	}
	return &k, err
}

// ErrorFor returns a recorded error for an unchanged file.
func (s *Store) ErrorFor(path string, size, mtime int64) (bool, error) {
	var n int
	err := s.DB.QueryRow(`SELECT COUNT(*) FROM errors WHERE path = ? AND size = ? AND mtime = ?`, path, size, mtime).Scan(&n)
	return n > 0, err
}

// ByFingerprint returns photos with the given content fingerprint.
func (s *Store) ByFingerprint(fp string) ([]Photo, error) {
	return s.queryPhotos(`SELECT `+readCols+` FROM photos WHERE fingerprint = ?`, fp)
}

func (s *Store) queryPhotos(q string, args ...any) ([]Photo, error) {
	rows, err := s.DB.Query(q, args...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []Photo
	for rows.Next() {
		var p Photo
		if err := rows.Scan(p.scanArgs()...); err != nil {
			return nil, err
		}
		out = append(out, p)
	}
	return out, rows.Err()
}

// Photo loads one photo by id.
func (s *Store) Photo(id int64) (*Photo, error) {
	ps, err := s.queryPhotos(`SELECT `+readCols+` FROM photos WHERE id = ?`, id)
	if err != nil || len(ps) == 0 {
		return nil, err
	}
	return &ps[0], nil
}

// Photos loads several photos by id, preserving the input order.
func (s *Store) Photos(ids []int64) ([]Photo, error) {
	if len(ids) == 0 {
		return nil, nil
	}
	byID := map[int64]Photo{}
	for start := 0; start < len(ids); start += 500 {
		chunk := ids[start:min(len(ids), start+500)]
		q := `SELECT ` + readCols + ` FROM photos WHERE id IN (` + placeholders(len(chunk)) + `)`
		ps, err := s.queryPhotos(q, int64sToAny(chunk)...)
		if err != nil {
			return nil, err
		}
		for _, p := range ps {
			byID[p.ID] = p
		}
	}
	out := make([]Photo, 0, len(ids))
	for _, id := range ids {
		if p, ok := byID[id]; ok {
			out = append(out, p)
		}
	}
	return out, nil
}

func placeholders(n int) string { return strings.TrimSuffix(strings.Repeat("?,", n), ",") }

func int64sToAny(v []int64) []any {
	out := make([]any, len(v))
	for i, x := range v {
		out[i] = x
	}
	return out
}

// Result is everything the indexer produced for one file.
type Result struct {
	Photo Photo
	Faces []Face
	Tags  []Tag
	// AestheticScores holds each aesthetic model's rating of the photo, by
	// model ID; Photo.Aesthetic is their blend.
	AestheticScores map[string]float64
	// ProfileScores holds each aesthetic profile's score of the photo, by
	// profile name (nil: not worked out; those it has are kept while its
	// content is the same)
	ProfileScores map[string]float64
	// Meta is what the file says about itself (nil: not read; what was
	// read before is kept)
	Meta *FileMeta
	// NamesLost is filled in by Save for a deleted photo coming back: the
	// names of its faces left unnamed, their person having been removed.
	NamesLost []string
}

// ErrUnconfirmed: the photo catalogued at a path was relocated there and is
// still to be confirmed, and what was to be saved there is other content.
var ErrUnconfirmed = errors.New("the photo relocated there is still to be confirmed, and this file is not it: nothing is saved over it")

// Save writes results in a single transaction, replacing earlier versions of
// the same paths. It fills in the assigned photo and face IDs. A relocated
// photo still to be confirmed (see RelocatePrefix) is replaced only by its
// own content, which confirms it; any other is refused (ErrUnconfirmed), so
// that what people gave the photo never passes to another picture: the
// indexer puts such a photo back first (ReturnRelocated).
func (s *Store) Save(results []*Result) error {
	tx, err := s.DB.Begin()
	if err != nil {
		return err
	}
	defer tx.Rollback()
	ps := &prepared{tx: tx}
	find := ps.prep(`SELECT p.id, p.fingerprint, EXISTS (SELECT 1 FROM photo_relocated r WHERE r.photo_id = p.id)
		FROM photos p WHERE p.path = ?`)
	confirm := ps.prep(`DELETE FROM photo_relocated WHERE photo_id = ?`)
	upd := ps.prep(updatePhotoSQL)
	clearF := ps.prep(`DELETE FROM faces WHERE photo_id = ?`)
	clearT := ps.prep(`DELETE FROM tags WHERE photo_id = ?`)
	clearC := ps.prep(`DELETE FROM photo_clip WHERE photo_id = ?`)
	clearA := ps.prep(`DELETE FROM aesthetic_scores WHERE photo_id = ?`)
	clearP := ps.prep(`DELETE FROM profile_scores WHERE photo_id = ?`)
	ins := ps.prep(insertPhotoSQL)
	insF := ps.prep(`INSERT INTO faces (photo_id, ordinal, x1, y1, x2, y2, score, width_px, sharpness, yaw, embedding, person_id, person_source, person_sim)
		VALUES (?,?,?,?,?,?,?,?,?,?,?,?,?,?)`)
	insR := ps.prep(`INSERT OR REPLACE INTO label_reviews (face_id, person_id, by, at) VALUES (?,?,?,?)`)
	insT := ps.prep(`INSERT OR REPLACE INTO tags (photo_id, tag, score) VALUES (?,?,?)`)
	insC := ps.prep(`INSERT INTO photo_clip (photo_id, clip) VALUES (?,?)`)
	insA := ps.prep(`INSERT OR REPLACE INTO aesthetic_scores (photo_id, model, score) VALUES (?,?,?)`)
	// (a profile removed while the photo was analysed gets no score)
	insP := ps.prep(`INSERT OR REPLACE INTO profile_scores (photo_id, profile, score)
		SELECT ?, name, ? FROM aesthetic_profiles WHERE name = ?`)
	delE := ps.prep(`DELETE FROM errors WHERE path = ?`)
	waits := ps.prep(`SELECT id, names_pending FROM deleted_photos WHERE restored_photo = ? AND names_pending != ''`)
	setSeq := ps.prep(`UPDATE photos SET seq = ? WHERE id = ?`)
	if ps.err != nil {
		return ps.err
	}
	seq, err := nextSeq(tx)
	if err != nil {
		return err
	}
	// a deleted photo's own path first: a copy of it elsewhere in the same
	// batch is not taken for it before the file at its path is
	order, err := deletedPathsFirst(tx, results)
	if err != nil {
		return err
	}
	for _, r := range order {
		p := &r.Photo
		var back *DeletedPhoto
		var unnamed []GivenFace // of back's named faces, those not found again
		// faces given a kept name back (of back, or one that waited) that
		// an admin had kept as they are named, by their place in r.Faces
		var keptBack map[int]labelReview
		r.NamesLost = nil
		var existing int64
		var oldFP string
		var unconfirmed bool
		found := find.QueryRow(p.Path).Scan(&existing, &oldFP, &unconfirmed) == nil
		if found && unconfirmed {
			if oldFP != p.Fingerprint {
				return fmt.Errorf("%s: %w", p.Path, ErrUnconfirmed)
			}
			if _, err := confirm.Exec(existing); err != nil {
				return err
			}
		}
		kept, err := preserveLabels(tx, p.Path, r.Faces)
		if err != nil {
			return err
		}
		// Re-indexing updates the row in place so photo IDs (and the URLs
		// built from them) stay stable; faces and tags are replaced.
		if found {
			// other content at a path catalogued: it may be the photo
			// deleted from this very path, its file put back by hand over
			// that of a photo catalogued here since. It comes back onto
			// this record then, with what it was given
			if oldFP != p.Fingerprint {
				d, err := deletedReturning(tx, p)
				if err != nil {
					return err
				}
				if d != nil && d.Path == p.Path {
					back = d
					if unnamed, keptBack, r.NamesLost, err = back.Given.nameFaces(tx, r.Faces); err != nil {
						return err
					}
				}
			}
			if _, err := upd.Exec(append(p.insertArgs(), existing)...); err != nil {
				return fmt.Errorf("update %s: %w", p.Path, err)
			}
			// Replace everything derived from the old analysis, including
			// its CLIP embedding (a re-index without one must not leave the
			// stale vector searchable). Aesthetic scores are kept when the
			// content is unchanged: they still hold, and those of inactive
			// or legacy models could not be recomputed.
			clear := []*sql.Stmt{clearF, clearT, clearC}
			if oldFP != p.Fingerprint {
				clear = append(clear, clearA, clearP)
			}
			for _, st := range clear {
				if _, err := st.Exec(existing); err != nil {
					return fmt.Errorf("clear %s: %w", p.Path, err)
				}
			}
			p.ID = existing
			// a deleted photo that came back with a named face not found:
			// an analysis with faces may find it now
			if back == nil && len(r.Faces) > 0 {
				if keptBack, r.NamesLost, err = namePending(tx, waits, existing, r.Faces); err != nil {
					return err
				}
			}
		} else {
			// a deleted photo coming back: what people gave it returns
			if back, err = deletedReturning(tx, p); err != nil {
				return err
			}
			if back != nil {
				if unnamed, keptBack, r.NamesLost, err = back.Given.nameFaces(tx, r.Faces); err != nil {
					return err
				}
			}
			res, err := ins.Exec(p.insertArgs()...)
			if err != nil {
				return fmt.Errorf("insert %s: %w", p.Path, err)
			}
			p.ID, _ = res.LastInsertId()
		}
		if _, err := setSeq.Exec(seq, p.ID); err != nil {
			return err
		}
		// kept through the delete, as those kept through an index are: a
		// name comes back only to a face not named by hand, so no two
		// decisions are for one face
		maps.Copy(kept, keptBack)
		if len(p.CLIP) > 0 {
			if _, err := insC.Exec(p.ID, p.CLIP); err != nil {
				return err
			}
		}
		for i := range r.Faces {
			f := &r.Faces[i]
			f.PhotoID = p.ID
			res, err := insF.Exec(f.PhotoID, f.Ordinal, f.X1, f.Y1, f.X2, f.Y2, f.Score, f.WidthPx, f.Sharpness, f.Yaw, f.Embedding, f.PersonID, f.PersonSource, f.PersonSim)
			if err != nil {
				return err
			}
			f.ID, _ = res.LastInsertId()
			if k, ok := kept[i]; ok { // kept as it is named, before: still so
				if _, err := insR.Exec(f.ID, f.PersonID, k.by, k.at); err != nil {
					return err
				}
			}
		}
		for _, t := range r.Tags {
			if _, err := insT.Exec(p.ID, t.Tag, t.Score); err != nil {
				return err
			}
		}
		for m, v := range r.AestheticScores {
			if _, err := insA.Exec(p.ID, m, v); err != nil {
				return err
			}
		}
		for name, v := range r.ProfileScores {
			if _, err := insP.Exec(p.ID, v, name); err != nil {
				return err
			}
		}
		if _, err := delE.Exec(p.Path); err != nil {
			return err
		}
		if back != nil {
			if err := back.restoreOnto(tx, p.ID, unnamed, r.NamesLost); err != nil {
				return err
			}
			// back with the content a check found in its file, corrupted,
			// before it was deleted: the failure is this record's now,
			// under the date the file came back with
			if back.Fingerprint != p.Fingerprint && len(back.Fingerprint) == 32 && len(p.Fingerprint) == 32 {
				if err := rotFollows(tx, back, p); err != nil {
					return err
				}
			}
		}
		if r.Meta != nil {
			if err := setFileMeta(tx, p.ID, r.Meta); err != nil {
				return err
			}
		}
	}
	return tx.Commit()
}

// prepared collects the first error from a series of Prepare calls.
type prepared struct {
	tx  *sql.Tx
	err error
}

func (p *prepared) prep(q string) *sql.Stmt {
	if p.err != nil {
		return nil
	}
	st, err := p.tx.Prepare(q)
	if err != nil {
		p.err = fmt.Errorf("preparing statement: %w", err)
	}
	return st
}

// MovePath updates a photo's path in place (the file was moved/renamed, or
// found at its path with another date). The file was known by its content,
// so a relocated photo is confirmed by it.
func (s *Store) MovePath(id int64, newPath string, mtime int64) error {
	tx, err := s.DB.Begin()
	if err != nil {
		return err
	}
	defer tx.Rollback()
	if _, err := tx.Exec(`UPDATE photos SET path = ?, mtime = ? WHERE id = ?`, newPath, mtime, id); err != nil {
		return err
	}
	if _, err := tx.Exec(`DELETE FROM photo_relocated WHERE photo_id = ?`, id); err != nil {
		return err
	}
	return tx.Commit()
}

// RecordError remembers that a file failed so unchanged files aren't retried.
func (s *Store) RecordError(path string, size, mtime int64, msg string) error {
	_, err := s.DB.Exec(`INSERT OR REPLACE INTO errors (path, size, mtime, error, at) VALUES (?,?,?,?,?)`,
		path, size, mtime, msg, time.Now().Unix())
	return err
}

// FacesForPhoto returns the faces of a photo.
func (s *Store) FacesForPhoto(photoID int64) ([]Face, error) {
	return s.queryFaces(`WHERE photo_id = ? ORDER BY ordinal`, photoID)
}

// FacesByID loads faces by id (order not preserved).
func (s *Store) FacesByID(ids []int64) ([]Face, error) {
	var out []Face
	for start := 0; start < len(ids); start += 500 {
		chunk := ids[start:min(len(ids), start+500)]
		fs, err := s.queryFaces(`WHERE id IN (`+placeholders(len(chunk))+`)`, int64sToAny(chunk)...)
		if err != nil {
			return nil, err
		}
		out = append(out, fs...)
	}
	return out, nil
}

const faceCols = `id, photo_id, ordinal, x1, y1, x2, y2, score, width_px, sharpness, yaw, embedding, person_id, person_source, person_sim`

func (s *Store) queryFaces(where string, args ...any) ([]Face, error) {
	rows, err := s.DB.Query(`SELECT `+faceCols+` FROM faces `+where, args...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []Face
	for rows.Next() {
		var f Face
		if err := rows.Scan(&f.ID, &f.PhotoID, &f.Ordinal, &f.X1, &f.Y1, &f.X2, &f.Y2, &f.Score, &f.WidthPx, &f.Sharpness, &f.Yaw, &f.Embedding, &f.PersonID, &f.PersonSource, &f.PersonSim); err != nil {
			return nil, err
		}
		out = append(out, f)
	}
	return out, rows.Err()
}

// TagsForPhoto returns a photo's tags, best first.
func (s *Store) TagsForPhoto(photoID int64) ([]Tag, error) {
	rows, err := s.DB.Query(`SELECT tag, score FROM tags WHERE photo_id = ? ORDER BY score DESC`, photoID)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []Tag
	for rows.Next() {
		var t Tag
		rows.Scan(&t.Tag, &t.Score)
		out = append(out, t)
	}
	return out, rows.Err()
}

// ReplaceTags rewrites the tags of many photos (used by re-classification).
func (s *Store) ReplaceTags(tags map[int64][]Tag) error {
	tx, err := s.DB.Begin()
	if err != nil {
		return err
	}
	defer tx.Rollback()
	ps := &prepared{tx: tx}
	del := ps.prep(`DELETE FROM tags WHERE photo_id = ?`)
	ins := ps.prep(`INSERT INTO tags (photo_id, tag, score) VALUES (?,?,?)`)
	if ps.err != nil {
		return ps.err
	}
	for id, ts := range tags {
		if _, err := del.Exec(id); err != nil {
			return err
		}
		for _, t := range ts {
			if _, err := ins.Exec(id, t.Tag, t.Score); err != nil {
				return err
			}
		}
	}
	return tx.Commit()
}

// Meta helpers ------------------------------------------------------------

func (s *Store) GetMeta(key string) string {
	var v string
	s.DB.QueryRow(`SELECT value FROM meta WHERE key = ?`, key).Scan(&v)
	return v
}

func (s *Store) SetMeta(key, value string) error {
	_, err := s.DB.Exec(`INSERT OR REPLACE INTO meta (key, value) VALUES (?, ?)`, key, value)
	return err
}

// Stats summarises the catalogue.
type Stats struct {
	Photos, Faces, People, Labeled, Errors int64
}

func (s *Store) Stats() (Stats, error) {
	var st Stats
	err := s.DB.QueryRow(`SELECT
		(SELECT COUNT(*) FROM photos), (SELECT COUNT(*) FROM faces), (SELECT COUNT(*) FROM people),
		(SELECT COUNT(*) FROM faces WHERE person_id IS NOT NULL), (SELECT COUNT(*) FROM errors)`).
		Scan(&st.Photos, &st.Faces, &st.People, &st.Labeled, &st.Errors)
	return st, err
}
