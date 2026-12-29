// Package indexer walks photo folders and catalogues every image: metadata,
// quality metrics, faces, CLIP embeddings, tags and thumbnails. It is
// incremental (unchanged files are skipped), resumable (interrupt at any time)
// and recognises moved files and byte-identical copies by content fingerprint.
package indexer

import (
	"bufio"
	"bytes"
	"cmp"
	"context"
	"database/sql"
	"fmt"
	"io"
	"io/fs"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/auteursoft/archivis/internal/imageio"
	"github.com/auteursoft/archivis/internal/store"
)

// Config controls an indexing run.
type Config struct {
	Roots       []string
	Exclude     []string // substrings or glob patterns matched against paths/dir names
	Workers     int
	Force       bool // re-analyse even unchanged files
	RetryErrors bool
	MinBytes    int64 // skip files smaller than this (icons, tiny thumbnails)
	Progress    io.Writer
	// OnSaved is called (from the writer goroutine) after each batch commits.
	OnSaved func([]*store.Result)
}

// Stats are live counters for a run.
type Stats struct {
	Seen, Queued, Indexed, Copied, Moved, Unchanged, Errors, Faces atomic.Int64
	// Gaps counts what the run could not read or record: folders and
	// files it could not read (or that went between listing and reading),
	// catalogue lookups that failed, failed files, moves or photos it could
	// not save, catalogued photos moved to a file under --min-bytes, and
	// relocated photos that were not the files at their new paths. A run with gaps cannot show which files were deleted (a
	// photo moved where it could not look still has its old path), so
	// index --prune waits for one without.
	Gaps     atomic.Int64
	WalkDone atomic.Bool
	// Meta counts unchanged photos whose metadata was read again (their
	// sidecar changed)
	Meta atomic.Int64
}

// Indexer runs the pipeline.
type Indexer struct {
	cfg    Config
	store  *store.Store
	eng    *Engines
	layout Layout
	Stats  Stats
	legacy bool // the catalogue has photos with pre-full-hash fingerprints

	startedAt time.Time
}

func New(cfg Config, st *store.Store, eng *Engines, layout Layout) *Indexer {
	if cfg.Workers <= 0 {
		cfg.Workers = runtime.NumCPU()
	}
	if cfg.MinBytes <= 0 {
		cfg.MinBytes = 4 << 10
	}
	ix := &Indexer{cfg: cfg, store: st, eng: eng, layout: layout}
	// 24-digit fingerprints come from before full-content hashing.
	var one int
	ix.legacy = st.DB.QueryRow(`SELECT 1 FROM photos WHERE length(fingerprint) = 24 LIMIT 1`).Scan(&one) == nil
	return ix
}

type job struct {
	path  string
	info  os.FileInfo
	known *store.Known // as catalogued at path, if it is
	// metaOnly: the photo (id) is unchanged, but its metadata is to be
	// read again (its sidecar changed)
	metaOnly bool
	id       int64
}

type outcome struct {
	res   *store.Result
	move  *moveOp
	path  string
	info  os.FileInfo
	err   error
	faces int
	// metadata read for the photo metaFor (a move, or a metaOnly job)
	meta    *store.FileMeta
	metaFor int64
	// the relocated photo catalogued at path, still to be confirmed, when
	// the file is its content (confirm) or is not (other): see relocatedDone
	confirm, other int64
	// with other, for a file whose content the catalogue does not know
	// (no photo's moved or copied there): what it holds, and what the
	// relocated photo was catalogued with, for verify
	otherGot, otherWas string
	// with other: the file has the size and edges the photo was catalogued
	// with (an earlier fingerprint), but is not the same as the photo's
	// file, still where it was relocated from (unprovenBy)
	unproven   bool
	unprovenBy string
}

type moveOp struct {
	id    int64
	path  string
	mtime int64
	same  bool // not moved: the file at its path, confirmed by its content
}

var skipDirNames = map[string]bool{
	"@eaDir": true, "#recycle": true, "#snapshot": true, "$RECYCLE.BIN": true,
	"System Volume Information": true, "node_modules": true, "lost+found": true,
}

func (ix *Indexer) excluded(path string, isDir bool) bool {
	base := filepath.Base(path)
	// photo apps' own copies (thumbnails, previews) inside their libraries
	// and catalogs: only the originals are photos (store.InAppCache), at any
	// level, the root's own folders too (a root inside a cache adds nothing)
	if store.InAppCache(path) {
		return true
	}
	if isDir {
		if strings.HasPrefix(base, ".") && len(base) > 1 {
			return true
		}
		if skipDirNames[base] || strings.HasSuffix(base, ".lrdata") || strings.HasSuffix(base, ".noindex") {
			return true
		}
	} else if strings.HasPrefix(base, "._") { // macOS AppleDouble files
		return true
	}
	for _, e := range ix.cfg.Exclude {
		if ok, _ := filepath.Match(e, base); ok {
			return true
		}
		if !strings.ContainsAny(e, "*?[") && strings.Contains(path, e) {
			return true
		}
	}
	return false
}

// Run indexes all roots until done or ctx is cancelled.
func (ix *Indexer) Run(ctx context.Context) error {
	ix.startedAt = time.Now()
	jobs := make(chan job, ix.cfg.Workers*4)
	outs := make(chan outcome, ix.cfg.Workers*4)

	// walker
	var walkErr error
	go func() {
		defer close(jobs)
		defer ix.Stats.WalkDone.Store(true)
		for _, root := range ix.cfg.Roots {
			abs, err := filepath.Abs(root)
			if err != nil {
				walkErr = err
				return
			}
			// WalkDir doesn't follow a root that is a link (Abs drops a
			// trailing separator, which would): name a linked folder with
			// one, so it is walked and its photos keep the folder's name
			// as given (links inside it are still not followed)
			walkRoot := abs
			if l, err := os.Lstat(abs); err == nil && l.Mode()&fs.ModeSymlink != 0 {
				if t, err := os.Stat(abs); err == nil && t.IsDir() {
					walkRoot = abs + string(filepath.Separator)
				}
			}
			err = filepath.WalkDir(walkRoot, func(p string, d fs.DirEntry, err error) error {
				if ctx.Err() != nil {
					return ctx.Err()
				}
				if err != nil {
					ix.logf("warning: %v\n", err)
					ix.Stats.Gaps.Add(1)
					if d != nil && d.IsDir() {
						return fs.SkipDir
					}
					return nil
				}
				if d.IsDir() {
					if p != walkRoot && ix.excluded(p, true) {
						return fs.SkipDir
					}
					return nil
				}
				if !imageio.IsImagePath(p) || ix.excluded(p, false) {
					return nil
				}
				var info os.FileInfo
				switch {
				case d.Type().IsRegular():
					info, err = d.Info()
				case d.Type()&fs.ModeSymlink != 0:
					// follow links to files (links to folders are not followed,
					// which avoids loops)
					info, err = os.Stat(p)
					if err == nil && !info.Mode().IsRegular() {
						return nil
					}
				default:
					return nil
				}
				if err != nil {
					// gone since it was listed: deleted, or renamed into a
					// folder already walked, which this run can't tell apart
					ix.logf("warning: %v\n", err)
					ix.Stats.Gaps.Add(1)
					return nil
				}
				if info.Size() < ix.cfg.MinBytes {
					if why := ix.skippedMove(p, info.Size()); why != "" {
						ix.logf("warning: %s is under --min-bytes, so not indexed, but %s\n", p, why)
						ix.Stats.Gaps.Add(1)
					}
					return nil
				}
				ix.Stats.Seen.Add(1)
				// as catalogued at p, if it is; with --force, looked up only
				// to know a relocated photo still to be confirmed
				var known *store.Known
				k, err := ix.store.Lookup(p)
				if err != nil { // analysed again; whether it moved is checked then
					ix.logf("warning: looking up %s: %v\n", p, err)
					ix.Stats.Gaps.Add(1)
				} else {
					known = k
				}
				// a relocated photo is read, whatever its date and whatever
				// failed there before, until its content confirms it
				if !ix.cfg.Force && (known == nil || !known.Unconfirmed) {
					if err == nil && k != nil && k.Size == info.Size() && k.MTime == info.ModTime().Unix() && k.Version >= store.SchemaVersion {
						ix.Stats.Unchanged.Add(1)
						if metaStale(p, k) {
							select {
							case jobs <- job{path: p, info: info, metaOnly: true, id: k.ID}:
							case <-ctx.Done():
								return ctx.Err()
							}
						}
						return nil
					}
					if !ix.cfg.RetryErrors {
						if bad, _ := ix.store.ErrorFor(p, info.Size(), info.ModTime().Unix()); bad {
							ix.Stats.Unchanged.Add(1)
							return nil
						}
					}
				}
				ix.Stats.Queued.Add(1)
				select {
				case jobs <- job{path: p, info: info, known: known}:
				case <-ctx.Done():
					return ctx.Err()
				}
				return nil
			})
			if err != nil && ctx.Err() == nil {
				walkErr = err
				return
			}
		}
	}()

	// workers
	var wg sync.WaitGroup
	for i := 0; i < ix.cfg.Workers; i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			for j := range jobs {
				if ctx.Err() != nil {
					continue // drain
				}
				outs <- ix.process(j)
			}
		}()
	}
	go func() { wg.Wait(); close(outs) }()

	// progress
	stopProgress := make(chan struct{})
	progressDone := make(chan struct{})
	go func() {
		defer close(progressDone)
		ix.progressLoop(stopProgress)
	}()

	// writer (this goroutine)
	var batch []*store.Result
	flush := func() {
		if len(batch) == 0 {
			return
		}
		if err := ix.store.Save(batch); err != nil {
			// One bad row must not sink the batch: save photos one by one.
			// A photo that still fails is counted and logged but not
			// recorded as a bad file -- save errors (a busy or full disk)
			// are not the file's fault, so the next run retries it.
			ix.logf("\nerror saving a batch of %d (%v); saving one by one\n", len(batch), err)
			var saved []*store.Result
			for _, r := range batch {
				if err := ix.store.Save([]*store.Result{r}); err != nil {
					ix.Stats.Errors.Add(1)
					ix.Stats.Gaps.Add(1)
					ix.logf("error saving %s: %v (will retry next run)\n", r.Photo.Path, err)
					continue
				}
				saved = append(saved, r)
			}
			ix.sayNamesLost(saved)
			if len(saved) > 0 && ix.cfg.OnSaved != nil {
				ix.cfg.OnSaved(saved)
			}
		} else {
			ix.sayNamesLost(batch)
			if ix.cfg.OnSaved != nil {
				ix.cfg.OnSaved(batch)
			}
		}
		batch = batch[:0]
	}
	tick := time.NewTicker(3 * time.Second)
	defer tick.Stop()
loop:
	for {
		select {
		case o, ok := <-outs:
			if !ok {
				break loop
			}
			if (o.confirm != 0 || o.other != 0) && !ix.relocatedDone(o, flush) {
				continue
			}
			switch {
			case o.err != nil:
				ix.Stats.Errors.Add(1)
				ix.Stats.Gaps.Add(1) // it may be a moved photo whose new path wasn't recorded
				msg := o.err.Error()
				if err := ix.store.RecordError(o.path, o.info.Size(), o.info.ModTime().Unix(), msg); err != nil {
					ix.logf("\nerror recording failure of %s: %v\n", o.path, err)
				}
			case o.move != nil:
				if o.move.same {
					ix.Stats.Unchanged.Add(1)
				} else {
					ix.Stats.Moved.Add(1)
				}
				if err := ix.store.MovePath(o.move.id, o.move.path, o.move.mtime); err != nil {
					ix.Stats.Gaps.Add(1)
					ix.logf("\nerror recording move of %s: %v\n", o.path, err)
				} else if o.meta != nil {
					if err := ix.store.SetFileMeta(o.move.id, o.meta); err != nil {
						ix.logf("\nwarning: recording the metadata of %s: %v\n", o.path, err)
					}
				}
			case o.metaFor != 0:
				if o.meta != nil {
					ix.Stats.Meta.Add(1)
					if err := ix.store.SetFileMeta(o.metaFor, o.meta); err != nil {
						ix.logf("\nwarning: recording the metadata of %s: %v\n", o.path, err)
					}
				}
			default:
				ix.Stats.Faces.Add(int64(o.faces))
				batch = append(batch, o.res)
				if len(batch) >= 64 {
					flush()
				}
			}
		case <-tick.C:
			flush()
		}
	}
	flush()
	close(stopProgress)
	<-progressDone
	ix.printProgress(true)
	if walkErr != nil {
		return walkErr
	}
	return ctx.Err()
}

func (ix *Indexer) process(j job) (o outcome) {
	o.path, o.info = j.path, j.info
	defer func() {
		if r := recover(); r != nil {
			o.err = fmt.Errorf("panic: %v", r)
		}
	}()
	if j.metaOnly {
		o.meta, o.metaFor = ix.readMeta(j.path), j.id
		// only while the file is still, once read, the one the walk found
		// unchanged (its size and date): one replaced meanwhile is another
		// photo, which the next index run reads, and what was read of it
		// is not this record's
		if fi, err := os.Stat(j.path); err != nil || !fi.Mode().IsRegular() || fi.Size() != j.info.Size() || !fi.ModTime().Equal(j.info.ModTime()) {
			o.meta = nil
		}
		return
	}
	// what the file says about itself, whatever else happens to it
	defer func() {
		switch {
		case o.err != nil:
		case o.res != nil:
			o.res.Meta = ix.readMeta(j.path)
		case o.move != nil:
			o.meta = ix.readMeta(j.path)
		}
	}()
	fp, err := Fingerprint(j.path, j.info.Size())
	if err != nil {
		o.err = err
		return
	}
	// whether the file is the content catalogued at its path: asked of a
	// relocated photo still to be confirmed, and of an analysis to keep
	k := j.known
	keep := k != nil && !ix.cfg.Force && k.Version >= store.SchemaVersion
	same := k != nil && (k.Unconfirmed || keep) && k.Size == j.info.Size() && sameAsKnown(j, k, fp)
	// a relocated photo is confirmed by its content, or found not to be
	// the file at its new path, whatever is then done with the file
	if k != nil && k.Unconfirmed {
		// an earlier fingerprint, of the size and edges only, is no proof
		// of a copy that the photo's own file, still there, differs from
		if same && len(k.Fingerprint) == 24 && !legacyProven(j, k) {
			same, o.unproven, o.unprovenBy = false, true, k.OldPath
		}
		if same {
			o.confirm = k.ID
		} else {
			o.other = k.ID
		}
	}
	if !ix.cfg.Force {
		// the file catalogued at this path, its date changed (or left to
		// be confirmed, as relocating leaves it) but its content the same:
		// its date is noted, and its analysis kept
		if same && keep {
			o.move = &moveOp{k.ID, j.path, j.info.ModTime().Unix(), true}
			return
		}
		if ix.reuse(j, fp, false, &o) {
			return
		}
		// Photos catalogued before full-content fingerprints carry the old
		// partial one; look them up by it so moves keep their labels.
		if ix.legacy {
			if lfp, err := LegacyFingerprint(j.path, j.info.Size()); err == nil && ix.reuse(j, lfp, true, &o) {
				return
			}
		}
	}
	if o.other != 0 && !o.unproven {
		// not the relocated photo, nor any other the catalogue knows by
		// this content: the photo's own file, damaged or changed (one
		// with the size and edges of a photo catalogued by those is not
		// noted: a check by those would pass it)
		o.otherGot, o.otherWas = fp, k.Fingerprint
	}
	a, err := AnalyzeFile(j.path, j.info, fp, ix.eng, ix.layout)
	if err != nil {
		o.err = err
		return
	}
	if a.MUSIQErr != nil {
		ix.logf("warning: %s: %v (rated by its measurements; archivis quality backfill tries MUSIQ again)\n", j.path, a.MUSIQErr)
	}
	ix.Stats.Indexed.Add(1)
	o.res, o.faces = a.Result, len(a.Faces)
	return
}

// relocatedDone settles the relocated photo catalogued at o.path, which
// was still to be confirmed, before anything is recorded for the file
// found there, and reports whether that may go ahead. A photo the file is
// (o.confirm) is confirmed. One it is not (o.other) is never saved over:
// it goes back to where it was relocated from, with everything people gave
// it, and the file is then catalogued as any new one; if it can't go back
// it stays, without its flags, and the file is not catalogued. Either way
// that is a gap: a photo is not where the relocation said. A file with
// the size and edges of a photo catalogued by those, but not the same as
// that photo's file at the old path, is not it either (o.unproven). A file
// catalogued so with content of its own is noted for
// verify (o.otherGot): the collection's file, no longer what it was. What
// waits to be saved is saved first, so the path it goes back to is seen as
// it is.
func (ix *Indexer) relocatedDone(o outcome, flush func()) bool {
	if o.confirm != 0 {
		if o.move != nil {
			return true // recording its date confirms it (MovePath)
		}
		if err := ix.store.ConfirmRelocated(o.confirm); err != nil {
			ix.Stats.Gaps.Add(1)
			ix.logf("\nerror confirming the relocated photo at %s: %v (tried again next run)\n", o.path, err)
			return false
		}
		return true
	}
	flush()
	ix.Stats.Gaps.Add(1)
	r, err := ix.store.ReturnRelocated(o.other)
	not := "is not the photo that was relocated there (its content differs)"
	if o.unproven {
		not = fmt.Sprintf("is not the photo that was relocated there (it has that photo's size and its first and last 64 KiB, which is all the photo was catalogued by, before Archivis read whole files; but it is not the same as the file still at %s, where the photo was relocated from)", o.unprovenBy)
	}
	switch {
	case err != nil:
		ix.logf("\nerror: %s %s, and that photo's record could not be put back: %v (tried again next run; the file is not catalogued)\n", o.path, not, err)
	case r.Back != "":
		// content no photo is catalogued with, found in place of the
		// photo's: the file, catalogued with it, is a failure for verify
		// until it is put right or accepted
		verify := ""
		if o.otherGot != "" {
			verify = ", which archivis verify reports until it is put right or accepted (archivis verify accept): a relocated collection holds the same files, so this one was damaged on the way or changed since"
			if err := ix.store.NoteRot(o.otherGot, o.otherWas, o.path, o.info.ModTime().Unix()); err != nil {
				verify = fmt.Sprintf(" (it could not be noted for archivis verify: %v)", err)
			}
		}
		ix.logf("\nwarning: %s %s: that photo is catalogued at %s again, where it was relocated from, with everything it was given, outside any collection (as after Stop indexing); the file found is catalogued as a new photo%s\n", o.path, not, r.Back, verify)
		return true
	case r.Taken != "":
		ix.logf("\nwarning: %s %s, and another photo is now catalogued at %s, where it was relocated from: its record stays as it is, without its flags, so that no file is moved for it, and the file found is not catalogued\n", o.path, not, r.Taken)
	default:
		ix.logf("\nwarning: %s %s, and where it was relocated from was not recorded: its record stays as it is, without its flags, so that no file is moved for it, and the file found is not catalogued\n", o.path, not)
	}
	return false
}

// legacyProven reports whether the file, which has the size and edges a
// relocated photo was catalogued with before whole files were read, passes
// for that photo. Those are all such a photo is known by, and what a moved
// file catalogued so is taken for it by (reuse); but another picture can
// share them. So where this file's date is not the one the photo's had (a
// copy that did not keep dates) and that file is still where the photo was
// relocated from, as catalogued, the two are compared byte for byte, and
// one that differs is not the photo. With nothing to compare it with (the
// old file gone or changed, or where from not noted) it passes: the record
// sent back to a path with no file would only be pruned, with everything
// the photo was given.
func legacyProven(j job, k *store.Known) bool {
	if k.OldPath == "" || j.info.ModTime().Unix() == k.OldMTime {
		return true
	}
	fi, err := os.Stat(k.OldPath)
	if err != nil || !fi.Mode().IsRegular() || fi.Size() != k.Size || fi.ModTime().Unix() != k.OldMTime {
		return true
	}
	same, err := sameContent(k.OldPath, j.path)
	return err != nil || same
}

// sameAsKnown reports whether the file's content is the one catalogued at
// its path, by the kind of fingerprint it was catalogued with.
func sameAsKnown(j job, k *store.Known, fp string) bool {
	if len(k.Fingerprint) == 24 {
		lfp, err := LegacyFingerprint(j.path, j.info.Size())
		return err == nil && lfp == k.Fingerprint
	}
	return k.Fingerprint == fp
}

// skippedMove says why a file skipped for its size may be a catalogued
// photo moved there (one catalogued with a lower --min-bytes, its old file
// now gone), or "" if it isn't one. Such a move is a gap: pruning would
// drop the old record, names and ratings, though the photo is still there.
// Small files are cheap to fingerprint, so icons and tiny thumbnails that
// match nothing don't hold pruning off.
func (ix *Indexer) skippedMove(path string, size int64) string {
	fps := []func(string, int64) (string, error){Fingerprint}
	if ix.legacy {
		fps = append(fps, LegacyFingerprint)
	}
	for _, f := range fps {
		fp, err := f(path, size)
		if err != nil {
			return fmt.Sprintf("it couldn't be read to check it isn't a catalogued photo moved there: %v", err)
		}
		prev, err := ix.store.ByFingerprint(fp)
		if err != nil {
			return fmt.Sprintf("looking up catalogued copies of it failed: %v", err)
		}
		for _, p := range prev {
			if p.Size != size || p.Path == path {
				continue
			}
			if _, err := os.Stat(p.Path); os.IsNotExist(err) {
				return fmt.Sprintf("it is the catalogued %s, moved (index it with a lower --min-bytes to keep its record)", p.Path)
			}
		}
	}
	return ""
}

// reuse looks for an existing record of this content (moved file or copy)
// and fills o if one is found. A legacy fingerprint only proves equal size
// and edges, so a legacy copy is accepted after a byte-for-byte comparison;
// a legacy move (old path gone) cannot be compared and is accepted as before.
func (ix *Indexer) reuse(j job, fp string, legacy bool, o *outcome) bool {
	prev, err := ix.store.ByFingerprint(fp)
	if err != nil {
		// analysed as new: if it moved, its old record wasn't found
		ix.logf("warning: looking up earlier copies of %s: %v\n", j.path, err)
		ix.Stats.Gaps.Add(1)
		return false
	}
	for _, p := range prev {
		if p.Size != j.info.Size() || p.Version < store.SchemaVersion || p.Path == j.path {
			continue
		}
		if _, err := os.Stat(p.Path); os.IsNotExist(err) {
			// The file was moved or renamed: keep its record.
			o.move = &moveOp{p.ID, j.path, j.info.ModTime().Unix(), false}
			return true
		}
		if legacy {
			if same, err := sameContent(p.Path, j.path); err != nil || !same {
				continue
			}
		}
		// A byte-identical copy: reuse the analysis.
		r, err := ix.copyResult(p, j)
		if err == nil {
			ix.Stats.Copied.Add(1)
			o.res, o.faces = r, len(r.Faces)
			return true
		}
	}
	return false
}

// sameContent compares two files byte for byte.
func sameContent(a, b string) (bool, error) {
	fa, err := os.Open(a)
	if err != nil {
		return false, err
	}
	defer fa.Close()
	fb, err := os.Open(b)
	if err != nil {
		return false, err
	}
	defer fb.Close()
	ra, rb := bufio.NewReaderSize(fa, 1<<20), bufio.NewReaderSize(fb, 1<<20)
	ba, bb := make([]byte, 1<<16), make([]byte, 1<<16)
	for {
		na, ea := io.ReadFull(ra, ba)
		nb, eb := io.ReadFull(rb, bb)
		if na != nb || !bytes.Equal(ba[:na], bb[:nb]) {
			return false, nil
		}
		if ea != nil || eb != nil {
			done := func(e error) bool { return e == io.EOF || e == io.ErrUnexpectedEOF }
			if done(ea) && done(eb) {
				return true, nil
			}
			return false, cmp.Or(ea, eb)
		}
	}
}

func (ix *Indexer) copyResult(p store.Photo, j job) (*store.Result, error) {
	faces, err := ix.store.FacesForPhoto(p.ID)
	if err != nil {
		return nil, err
	}
	tags, err := ix.store.TagsForPhoto(p.ID)
	if err != nil {
		return nil, err
	}
	clip, err := ix.store.CLIP(p.ID)
	if err != nil {
		return nil, err
	}
	scores, err := ix.store.AestheticScores(p.ID)
	if err != nil {
		return nil, err
	}
	profiles, err := ix.store.ProfileScores(p.ID)
	if err != nil {
		return nil, err
	}
	np := p
	np.CLIP = clip
	np.ID = 0
	np.Path = j.path
	np.MTime = j.info.ModTime().Unix()
	np.IndexedAt = time.Now().Unix()
	for i := range faces {
		faces[i].ID, faces[i].PhotoID = 0, 0
		if faces[i].PersonSource.String != "manual" {
			faces[i].PersonID = sql.NullInt64{}
			faces[i].PersonSource = sql.NullString{}
			faces[i].PersonSim = sql.NullFloat64{}
		}
	}
	return &store.Result{Photo: np, Faces: faces, Tags: tags, AestheticScores: scores, ProfileScores: profiles}, nil
}

// sayNamesLost says which photos, deleted and now catalogued again, came
// back without a name they had (store.Result.NamesLost).
func (ix *Indexer) sayNamesLost(saved []*store.Result) {
	for _, r := range saved {
		if len(r.NamesLost) > 0 {
			ix.logf("\nwarning: %s is restored, but its faces named %s are left unnamed: those people were removed after it was deleted\n",
				r.Photo.Path, strings.Join(r.NamesLost, ", "))
		}
	}
}

func (ix *Indexer) logf(format string, args ...any) {
	if ix.cfg.Progress != nil {
		fmt.Fprintf(ix.cfg.Progress, format, args...)
	}
}

// interactive reports whether progress goes to a terminal. Otherwise (a
// systemd journal, a launchd log file) each update is a whole line, once a
// minute, instead of a line redrawn in place every two seconds.
func (ix *Indexer) interactive() bool {
	f, ok := ix.cfg.Progress.(*os.File)
	if !ok {
		return false
	}
	st, err := f.Stat()
	return err == nil && st.Mode()&os.ModeCharDevice != 0
}

func (ix *Indexer) progressLoop(stop chan struct{}) {
	every := 2 * time.Second
	if !ix.interactive() {
		every = time.Minute
	}
	t := time.NewTicker(every)
	defer t.Stop()
	for {
		select {
		case <-stop:
			return
		case <-t.C:
			ix.printProgress(false)
		}
	}
}

func (ix *Indexer) printProgress(final bool) {
	if ix.cfg.Progress == nil {
		return
	}
	s := &ix.Stats
	done := s.Indexed.Load() + s.Copied.Load() + s.Moved.Load() + s.Errors.Load()
	el := time.Since(ix.startedAt).Seconds()
	rate := 0.0
	if el > 0 {
		rate = float64(s.Indexed.Load()) / el
	}
	eta := ""
	if s.WalkDone.Load() && rate > 0 {
		left := s.Queued.Load() - done
		eta = fmt.Sprintf(" | ETA %s", (time.Duration(float64(left)/rate) * time.Second).Round(time.Second))
	}
	end := "\r"
	if final || !ix.interactive() {
		end = "\n"
	}
	walk := "scanning"
	if s.WalkDone.Load() {
		walk = "scanned"
	}
	meta := ""
	if n := s.Meta.Load(); n > 0 {
		meta = fmt.Sprintf(" | sidecars read %d", n)
	}
	fmt.Fprintf(ix.cfg.Progress, "%s %d | analysed %d (%.1f/s) | copies %d | moved %d | unchanged %d%s | errors %d | faces %d%s   %s",
		walk, s.Seen.Load(), s.Indexed.Load(), rate, s.Copied.Load(), s.Moved.Load(), s.Unchanged.Load(), meta, s.Errors.Load(), s.Faces.Load(), eta, end)
}
