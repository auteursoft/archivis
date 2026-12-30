package store

import (
	"context"
	"database/sql"
	"encoding/json"
	"fmt"
	"math"
	"math/bits"
	"slices"
	"sort"
	"strconv"
	"strings"
	"time"

	"github.com/auteursoft/archivis/internal/vindex"
)

// Groups: bursts (frames one camera shot within a few seconds of each
// other), stacks (alike shots of one scene, shown as one card: a scene is
// one camera's shots each within minutes of the last; alike is visually
// similar by CLIP embedding, or a close perceptual hash) and duplicates
// (sets of identical images, by perceptual hash, anywhere, joined with the
// stacks: highly similar shots of one scene). RebuildGroups works them out
// after indexing and stores them, so pages only read an index: per photo in
// the photos table's group columns, per group in photo_groups.

// Group kinds (photo_groups.kind).
const (
	GroupBurst     = 1
	GroupDuplicate = 2
)

// groupsVersion changes when the grouping rules do, forcing a rebuild.
const groupsVersion = "8"

// GroupOptions are the rules RebuildGroups groups by.
type GroupOptions struct {
	Gap     int64 // most seconds between frames of one burst
	Hamming int   // most differing perceptual-hash bits for frames to stack
	Scene   int64 // most seconds between shots of one scene, whose alike shots stack (below Gap: Gap)
	Similar int   // least CLIP similarity, in percent, for shots to stack (0: perceptual hashes only)
}

// sceneGap is the most seconds between shots of one scene.
func (o GroupOptions) sceneGap() int64 { return max(o.Scene, o.Gap) }

// GroupOptions are the catalogue's grouping rules (from its Settings).
func (s *Store) GroupOptions() GroupOptions {
	v := s.GetSettings()
	return GroupOptions{Gap: int64(v.BurstGap), Hamming: v.StackHamming, Scene: int64(v.SceneGap) * 60, Similar: v.SimilarCLIP}
}

// RebuildStats reports what RebuildGroups found and wrote.
type RebuildStats struct {
	Bursts, Stacks, Duplicates int  // groups found (bursts of 2+ frames)
	PhotoWrites, GroupWrites   int  // rows changed
	Folders, FolderWrites      int  // folders found and changed (when worked out)
	FoldersOnly                bool // only the folders were worked out
	Took                       time.Duration
}

// scanPage is the rows per read: short reads let the WAL checkpoint.
var scanPage = 50000

// scanHook, if set (by tests), sees how many rows each burst-scan read got.
var scanHook func(rows int)

// writeBatch is the most statements per write transaction (a variable so
// tests can flush often) ...
var writeBatch = 500

// ... and writeSlice the most time.
const writeSlice = 5 * time.Millisecond

// GroupsStale reports whether the stored groups may be out of date: photos
// changed or were deleted since, or the rules changed.
func (s *Store) GroupsStale(o GroupOptions) bool {
	if s.GroupRulesChanged(o) || s.GetMeta("groups_dirty") != s.GetMeta("groups_clean") {
		return true
	}
	seq, err := strconv.ParseInt(s.GetMeta("groups_seq"), 10, 64)
	return err != nil || s.MaxSeq() > seq
}

// markGroupsDirty notes, in tx, that groups need working out again though
// no photo's seq changed (scores rewritten in place). The photos_ungroup
// trigger does the same for deletes.
func markGroupsDirty(tx *sql.Tx) error {
	_, err := tx.Exec(`INSERT OR REPLACE INTO meta (key, value)
		VALUES ('groups_dirty', COALESCE((SELECT CAST(value AS INTEGER) FROM meta WHERE key = 'groups_dirty'), 0) + 1)`)
	return err
}

// GroupRulesChanged reports whether the groups were worked out by other
// rules (or never), so they should be worked out again at once.
func (s *Store) GroupRulesChanged(o GroupOptions) bool {
	return s.GetMeta("groups_version") != groupsVersion ||
		s.GetMeta("groups_gap") != strconv.FormatInt(o.Gap, 10) ||
		s.GetMeta("groups_hamming") != strconv.Itoa(o.Hamming) ||
		s.GetMeta("groups_scene") != strconv.FormatInt(o.sceneGap(), 10) ||
		s.GetMeta("groups_similar") != strconv.Itoa(o.Similar)
}

// GroupsRebuilding reports whether a rebuild is in progress (for a note on
// the pages; a crashed one counts for an hour).
func (s *Store) GroupsRebuilding() bool {
	t, err := strconv.ParseInt(s.GetMeta("groups_running"), 10, 64)
	return err == nil && time.Since(time.Unix(t, 0)) < time.Hour
}

// gphoto is what grouping needs of a photo, and its current group columns.
type gphoto struct {
	id                                         int64
	at                                         int64
	camera                                     string
	phash                                      uint64
	overall, technical, aesthetic, focus, colr float64
	sharpness                                  float64
	faces                                      int
	source                                     int
	cur                                        [5]int64  // burst_id, stack_top, stack_size, stacked, dup_id
	clip                                       []float32 // unit-length CLIP embedding (nil: none, or not loaded)
	w, h                                       int       // pixels (0: unknown)
}

type groupRow struct {
	kind, size                                        int
	id, start, end, best                              int64
	oldest                                            int64 // earliest dated member (0: none dated), for oldest first
	camera                                            string
	bestOverall, minOverall                           float64
	maxTechnical, maxAesthetic, maxFocus, maxColorful float64
	focusSharp                                        float64 // sharpness of the sharpest-focus member (its tie-break, as on the Photos page)
	maxFaces                                          int
	facesOverall                                      float64 // best overall among the members with the most faces
	memes                                             int     // members that are memes or screenshots (a group of only those is left out by default)
	members                                           string  // JSON ids, ascending
}

// rebuild holds one RebuildGroups run's state.
type rebuild struct {
	s       *Store
	ctx     context.Context
	o       GroupOptions
	st      RebuildStats
	w       *batchWriter
	pending []groupRow // groups found, not yet compared with the stored ones
	ids     [3][]int64 // new group ids by kind (burst, dup)
	members [3][]int64 // new groups' members by kind
	similar [][]int64  // the stacks found (2+ shots each): highly similar shots, so duplicates too
}

// RebuildGroups works out every burst, stack and set of duplicates
// and stores them, writing only what changed, in short transactions. It
// does not change photos' seq, so it does not make anything reload.
// Callers serialise runs (indexer.LockGroups).
func (s *Store) RebuildGroups(ctx context.Context, o GroupOptions) (RebuildStats, error) {
	start := time.Now()
	r := &rebuild{s: s, ctx: ctx, o: o, w: &batchWriter{s: s}}
	// read before scanning: changes during the scan count as unseen
	seq := s.MaxSeq()
	dirty := s.GetMeta("groups_dirty")
	if err := s.SetMeta("groups_running", strconv.FormatInt(time.Now().Unix(), 10)); err != nil {
		return r.st, err
	}
	defer s.SetMeta("groups_running", "")
	// Until this run finishes and stamps the groups current, they count as
	// stale: a run that fails, is cancelled or dies partway (after some
	// batches are written) leaves them to the next regroup to repair.
	if err := s.SetMeta("groups_version", ""); err != nil {
		return r.st, err
	}

	steps := []func() error{r.bursts, r.duplicates, r.deleteGone, r.resetOld}
	for _, step := range steps {
		if err := step(); err != nil {
			r.w.rollback()
			return r.st, err
		}
	}
	if err := r.w.commit(); err != nil {
		return r.st, err
	}
	for k, v := range map[string]string{
		"groups_seq": strconv.FormatInt(seq, 10), "groups_gap": strconv.FormatInt(o.Gap, 10),
		"groups_hamming": strconv.Itoa(o.Hamming), "groups_scene": strconv.FormatInt(o.sceneGap(), 10),
		"groups_similar": strconv.Itoa(o.Similar),
		"groups_clean":   dirty, "groups_version": groupsVersion,
	} {
		if err := s.SetMeta(k, v); err != nil {
			return r.st, err
		}
	}
	r.st.Took = time.Since(start)
	return r.st, nil
}

// bursts scans dated photos in time order (the photos_burst index covers
// the scan), keeping one open scene per camera; a scene ends when its
// camera's next shot is more than the scene gap later. Each scene is then
// cut into bursts where shots are more than the burst gap apart.
func (r *rebuild) bursts() error {
	open := map[string]*scene{}
	gap := r.o.sceneGap()
	var pending []*scene // ended scenes of 2+ shots, awaiting their details
	pendingN := 0
	flush := func() error {
		if err := r.sceneDetails(pending); err != nil {
			return err
		}
		pending, pendingN = pending[:0], 0
		return nil
	}
	end := func(cam string, x *scene) error {
		delete(open, cam)
		if len(x.ids) >= 2 {
			pending = append(pending, x)
			pendingN += len(x.ids)
			if pendingN >= 2000 {
				return flush()
			}
		}
		return nil
	}
	type frame struct {
		at  int64
		cam string
		id  int64
	}
	// read in pages by time alone (the index is in time order, then camera):
	// a page ends at a whole second, so its next page starts at the next one
	read := func(q string, args ...any) ([]frame, error) {
		rows, err := r.query(q, args...)
		if err != nil {
			return nil, err
		}
		defer rows.Close()
		var out []frame
		for rows.Next() {
			var f frame
			var mk, md string
			if err := rows.Scan(&f.at, &mk, &md, &f.id); err != nil {
				return nil, err
			}
			f.cam = mk + "\x00" + md
			out = append(out, f)
		}
		if scanHook != nil {
			scanHook(len(out))
		}
		return out, rows.Err()
	}
	const cols = `SELECT taken_at, COALESCE(camera_make, ''), COALESCE(camera_model, ''), id FROM photos`
	// feed adds frames, in time order, to their cameras' runs
	feed := func(batch []frame) error {
		for _, f := range batch {
			x := open[f.cam]
			if x != nil && f.at-x.ats[len(x.ats)-1] > gap {
				if err := end(f.cam, x); err != nil {
					return err
				}
				x = nil
			}
			if x == nil {
				x = &scene{}
				open[f.cam] = x
			}
			x.ids = append(x.ids, f.id)
			x.ats = append(x.ats, f.at)
		}
		return nil
	}
	at := int64(math.MinInt64)
	for {
		if err := r.ctx.Err(); err != nil {
			return err
		}
		batch, err := read(cols+` WHERE taken_at > ? AND taken_at != 0 ORDER BY taken_at LIMIT ?`, at, scanPage)
		if err != nil {
			return err
		}
		n := len(batch)
		if n == scanPage {
			last := batch[n-1].at
			i := n
			for i > 0 && batch[i-1].at == last {
				i--
			}
			if i > 0 {
				batch = batch[:i] // the last second's frames come next page
			} else {
				// a page of one second (a camera's default clock): read that
				// second in pages too, by id (photos_taken holds the rowid)
				for id := int64(math.MinInt64); ; {
					if err := r.ctx.Err(); err != nil {
						return err
					}
					chunk, err := read(cols+` INDEXED BY photos_taken WHERE taken_at = ? AND id > ? ORDER BY id LIMIT ?`, last, id, scanPage)
					if err != nil {
						return err
					}
					if err := feed(chunk); err != nil {
						return err
					}
					if len(chunk) < scanPage {
						break
					}
					id = chunk[len(chunk)-1].id
				}
				batch = nil
				at = last
			}
		}
		if len(batch) > 0 {
			at = batch[len(batch)-1].at
		}
		if err := feed(batch); err != nil {
			return err
		}
		// end runs no later frame can join (keeps open runs few)
		cams := make([]string, 0, len(open))
		for c := range open {
			cams = append(cams, c)
		}
		sort.Strings(cams)
		for _, c := range cams {
			if x := open[c]; n < scanPage || at-x.ats[len(x.ats)-1] > gap {
				if err := end(c, x); err != nil {
					return err
				}
			}
		}
		if n < scanPage {
			break
		}
	}
	return flush()
}

// scene is one camera's shots, in time order, each within the scene gap of
// the last.
type scene struct {
	ids, ats []int64
}

// sceneChunk is consecutive bursts of one scene (a lone shot is a burst of
// one), stacked together: a scene is cut into chunks of at most maxStackRun
// shots, between bursts, so stacking stays bounded.
type sceneChunk [][]int64

// sceneDetails cuts the scenes into bursts and chunks, loads the chunks'
// shots a batch at a time, and queues the changes.
func (r *rebuild) sceneDetails(scenes []*scene) error {
	var batch []sceneChunk
	batchN := 0
	add := func(c sceneChunk, n int) error {
		if n == 0 {
			return nil
		}
		batch = append(batch, c)
		batchN += n
		if batchN >= 2000 {
			err := r.chunkDetails(batch)
			batch, batchN = batch[:0], 0
			return err
		}
		return nil
	}
	for _, sc := range scenes {
		var cur sceneChunk
		curN := 0
		for i := 0; i < len(sc.ids); {
			j := i + 1
			for j < len(sc.ids) && sc.ats[j]-sc.ats[j-1] <= r.o.Gap {
				j++
			}
			b := sc.ids[i:j]
			i = j
			if len(b) > maxStackRun {
				// not stacked, and it ends the chunk: chunks are consecutive
				if err := add(cur, curN); err != nil {
					return err
				}
				cur, curN = nil, 0
				if err := r.hugeBurst(b); err != nil { // read in chunks
					return err
				}
				continue
			}
			if curN+len(b) > maxStackRun {
				if err := add(cur, curN); err != nil {
					return err
				}
				cur, curN = nil, 0
			}
			cur = append(cur, b)
			curN += len(b)
		}
		if err := add(cur, curN); err != nil {
			return err
		}
	}
	return r.chunkDetails(batch)
}

// chunkDetails loads the chunks' shots, stacks each chunk, makes a burst of
// each run of 2+ shots, and queues the changes.
func (r *rebuild) chunkDetails(chunks []sceneChunk) error {
	if len(chunks) == 0 {
		return nil
	}
	var ids []int64
	for _, c := range chunks {
		for _, b := range c {
			ids = append(ids, b...)
		}
	}
	byID, err := r.details(ids)
	if err != nil {
		return err
	}
	if r.o.Similar > 0 {
		if err := r.clips(byID); err != nil {
			return err
		}
		for _, p := range byID {
			if p.camera == "" {
				// no camera: dated photos without one (exports, scans,
				// downloads) share a "scene", so their looks alone must
				// not stack them; their hashes still may
				p.clip = nil
			}
		}
	}
	// Work out every chunk, then queue the writes.
	type plan struct {
		shots []*gphoto
		burst map[int64]int64    // shot -> its burst's id (2+ shots), else none
		want  map[int64][3]int64 // shot -> stack_top, stack_size, stacked
	}
	var plans []plan
	for _, c := range chunks {
		pl := plan{burst: map[int64]int64{}}
		for _, b := range c {
			var frames []*gphoto
			for _, id := range b {
				if p := byID[id]; p != nil { // else deleted meanwhile
					frames = append(frames, p)
				}
			}
			pl.shots = append(pl.shots, frames...)
			if len(frames) < 2 {
				continue
			}
			burst := frames[0].id
			for _, f := range frames {
				burst = min(burst, f.id)
			}
			for _, f := range frames {
				pl.burst[f.id] = burst
			}
			r.st.Bursts++
			r.addGroup(GroupBurst, frames)
		}
		pl.want = stackFrames(pl.shots, r.o)
		stacks := map[int64][]int64{} // top -> its stack, in shot order
		var tops []int64
		for _, p := range pl.shots {
			p.clip = nil // done with: the copy a group keeps of its best shot needs none
			if top := pl.want[p.id][0]; top != 0 {
				if stacks[top] == nil {
					tops = append(tops, top)
				}
				stacks[top] = append(stacks[top], p.id)
			}
		}
		for _, top := range tops {
			r.similar = append(r.similar, stacks[top])
		}
		plans = append(plans, pl)
	}
	for _, pl := range plans {
		for _, f := range pl.shots {
			w, burst := pl.want[f.id], pl.burst[f.id]
			if w[0] == f.id {
				r.st.Stacks++
			}
			if burst != 0 || w[0] != 0 {
				r.members[GroupBurst] = append(r.members[GroupBurst], f.id) // still grouped, and up to date: resetOld leaves it
			}
			if f.cur[0] != burst || f.cur[1] != w[0] || f.cur[2] != w[1] || f.cur[3] != w[2] {
				if err := r.w.exec(`UPDATE photos SET burst_id = ?, stack_top = ?, stack_size = ?, stacked = ? WHERE id = ?`,
					burst, w[0], w[1], w[2], f.id); err != nil {
					return err
				}
				r.st.PhotoWrites++
			}
		}
	}
	return r.writePending()
}

// hugeBurst handles a run too long to stack (a camera's default clock
// stamping thousands of photos alike): its frames are read, and their
// changes queued, a chunk at a time, so memory stays bounded but for the
// run's ids.
func (r *rebuild) hugeBurst(ids []int64) error {
	burst := slices.Min(ids)
	a := newGroupAcc(GroupBurst)
	for start := 0; start < len(ids); start += 2000 {
		if err := r.ctx.Err(); err != nil {
			return err
		}
		chunk := ids[start:min(len(ids), start+2000)]
		byID, err := r.details(chunk)
		if err != nil {
			return err
		}
		for _, id := range chunk {
			f := byID[id]
			if f == nil {
				continue // deleted meanwhile
			}
			a.add(f)
			r.members[GroupBurst] = append(r.members[GroupBurst], f.id)
			if f.cur[0] != burst || f.cur[1] != 0 || f.cur[2] != 0 || f.cur[3] != 0 {
				if err := r.w.exec(`UPDATE photos SET burst_id = ?, stack_top = 0, stack_size = 0, stacked = 0 WHERE id = ?`, burst, f.id); err != nil {
					return err
				}
				r.st.PhotoWrites++
			}
		}
	}
	if a.g.size < 2 {
		return nil
	}
	r.st.Bursts++
	g := a.row()
	g.id = burst // as the frames record it, even if that frame went meanwhile
	r.queueGroup(g)
	return r.writePending()
}

// maxStackRun is the most shots stacked together (a scene is stacked in
// chunks of at most this many), and the most frames a burst may have and
// still be stacked: stacking compares shots pairwise, and a burst of
// thousands (a camera stamping every photo with its default clock) is not
// a real burst.
var maxStackRun = 1000 // a variable so tests can make huge runs cheaply

// stackFrames clusters a scene's shots into stacks of alike shots: taking
// frames best first (overall, then lower id), each frame not yet in a stack
// starts one and takes every later frame not yet in a stack that is alike
// to it (alike). So the top is the best frame, and a slow pan does not
// chain into one stack. It returns each frame's (stack_top, stack_size,
// stacked); frames alone get zeros.
func stackFrames(frames []*gphoto, o GroupOptions) map[int64][3]int64 {
	order := append([]*gphoto(nil), frames...)
	sort.Slice(order, func(i, j int) bool {
		if order[i].overall != order[j].overall {
			return order[i].overall > order[j].overall
		}
		return order[i].id < order[j].id
	})
	out := make(map[int64][3]int64, len(frames))
	taken := make([]bool, len(order))
	for i, top := range order {
		if taken[i] || (top.phash == 0 && top.clip == nil) {
			continue
		}
		stack := []int{i}
		for j := i + 1; j < len(order); j++ {
			if !taken[j] && alike(top, order[j], o) {
				stack = append(stack, j)
			}
		}
		if len(stack) < 2 {
			continue
		}
		for _, j := range stack {
			taken[j] = true
			hidden := int64(0)
			if j != i {
				hidden = 1
			}
			out[order[j].id] = [3]int64{top.id, int64(len(stack)), hidden}
		}
	}
	return out
}

// alike reports whether two shots of one scene are one picture: they look
// alike by what is in them (CLIP embeddings at least o.Similar percent
// similar, which reframing barely changes), or their perceptual hashes
// differ by at most o.Hamming bits (which also covers shots not yet
// embedded). The hashes are compared first: that is cheap, and identical
// copies then need no embedding comparison.
//
// An embedding sees only the centre square of a frame (CLIP's crop), so
// looks alone count only for shots of the same shape (sameFrame), whose
// crops cover most of each frame and the same share of both.
func alike(a, b *gphoto, o GroupOptions) bool {
	if a.phash != 0 && b.phash != 0 && bits.OnesCount64(a.phash^b.phash) <= o.Hamming {
		return true
	}
	if o.Similar == 0 || a.clip == nil || b.clip == nil || len(a.clip) != len(b.clip) || !sameFrame(a, b) {
		return false
	}
	var dot float32
	for k, x := range a.clip {
		dot += x * b.clip[k]
	}
	return float64(dot) >= float64(o.Similar)/100
}

// maxCropAspect is the widest frame (long side over short side) whose
// embedding counts for stacking: CLIP's centre crop then covers at least
// half of it (two thirds of a 3:2 frame; a quarter of a 4:1 panorama).
const maxCropAspect = 2.0

// sameFrame reports whether two shots' embeddings cover comparable frames:
// both sizes known, neither wider than maxCropAspect, and their shapes
// within 10% of each other (whichever way up, as sizes may be stored before
// rotation).
func sameFrame(a, b *gphoto) bool {
	aspect := func(p *gphoto) float64 {
		if p.w <= 0 || p.h <= 0 {
			return 0
		}
		return float64(max(p.w, p.h)) / float64(min(p.w, p.h))
	}
	ra, rb := aspect(a), aspect(b)
	if ra == 0 || rb == 0 || ra > maxCropAspect || rb > maxCropAspect {
		return false
	}
	return max(ra, rb)/min(ra, rb) <= 1.1
}

// clips loads the photos' CLIP embeddings, scaled to unit length.
func (r *rebuild) clips(byID map[int64]*gphoto) error {
	ids := make([]int64, 0, len(byID))
	for id := range byID {
		ids = append(ids, id)
	}
	sort.Slice(ids, func(i, j int) bool { return ids[i] < ids[j] })
	for start := 0; start < len(ids); start += 500 {
		chunk := ids[start:min(len(ids), start+500)]
		rows, err := r.query(`SELECT photo_id, clip FROM photo_clip WHERE photo_id IN (`+placeholders(len(chunk))+`)`, int64sToAny(chunk)...)
		if err != nil {
			return err
		}
		for rows.Next() {
			var id int64
			var b []byte
			if err := rows.Scan(&id, &b); err != nil {
				rows.Close()
				return err
			}
			if p := byID[id]; p != nil {
				p.clip = unitVector(vindex.DecodeF16(b))
			}
		}
		rows.Close()
		if err := rows.Err(); err != nil {
			return err
		}
	}
	return nil
}

// unitVector scales v to length 1 (nil if empty or all zeros).
func unitVector(v []float32) []float32 {
	var n float64
	for _, x := range v {
		n += float64(x) * float64(x)
	}
	if n == 0 || math.IsNaN(n) || math.IsInf(n, 0) {
		return nil
	}
	k := float32(1 / math.Sqrt(n))
	for i := range v {
		v[i] *= k
	}
	return v
}

// duplicates scans photos by perceptual hash (the photos_phash index covers
// it); each hash shared by 2+ photos is a set of identical images. The
// stacks bursts found are highly similar shots, so duplicates too: a stack
// and the identical copies of any of its shots, anywhere, are one set (a
// photo is in at most one).
func (r *rebuild) duplicates() error {
	sets := newUnionFind()
	for _, st := range r.similar {
		for _, id := range st[1:] {
			sets.union(st[0], id)
		}
	}
	r.similar = nil
	var pending [][]int64
	pendingN := 0
	// add queues a set of identical images, or joins it to the stacks of
	// its shots
	add := func(g []int64) {
		for _, id := range g {
			if sets.has(id) {
				for _, o := range g {
					sets.union(id, o)
				}
				return
			}
		}
		pending = append(pending, g)
		pendingN += len(g)
	}
	flush := func() error {
		if len(pending) == 0 {
			return nil
		}
		var ids []int64
		for _, g := range pending {
			ids = append(ids, g...)
		}
		byID, err := r.details(ids)
		if err != nil {
			return err
		}
		for _, g := range pending {
			var ps []*gphoto
			for _, id := range g {
				if p := byID[id]; p != nil {
					ps = append(ps, p)
				}
			}
			if len(ps) < 2 {
				continue
			}
			dup := ps[0].id
			for _, p := range ps {
				dup = min(dup, p.id)
			}
			r.st.Duplicates++
			for _, p := range ps {
				r.members[GroupDuplicate] = append(r.members[GroupDuplicate], p.id)
				if p.cur[4] != dup {
					if err := r.w.exec(`UPDATE photos SET dup_id = ? WHERE id = ?`, dup, p.id); err != nil {
						return err
					}
					r.st.PhotoWrites++
				}
			}
			r.addGroup(GroupDuplicate, ps)
		}
		pending, pendingN = pending[:0], 0
		return r.writePending()
	}
	var cur []int64
	var curHash int64
	h, id := int64(math.MinInt64), int64(0)
	for {
		if err := r.ctx.Err(); err != nil {
			return err
		}
		rows, err := r.query(`SELECT phash, id FROM photos WHERE phash != 0 AND (phash, id) > (?, ?)
			ORDER BY phash, id LIMIT ?`, h, id, scanPage)
		if err != nil {
			return err
		}
		n := 0
		var batch [][2]int64
		for rows.Next() {
			if err := rows.Scan(&h, &id); err != nil {
				rows.Close()
				return err
			}
			n++
			batch = append(batch, [2]int64{h, id})
		}
		rows.Close()
		if err := rows.Err(); err != nil {
			return err
		}
		for _, x := range batch {
			if len(cur) > 0 && x[0] != curHash {
				if len(cur) >= 2 {
					add(cur)
				}
				cur = nil
			}
			curHash = x[0]
			cur = append(cur, x[1])
		}
		if pendingN >= 2000 {
			if err := flush(); err != nil {
				return err
			}
		}
		if n < scanPage {
			break
		}
	}
	if len(cur) >= 2 {
		add(cur)
	}
	// then the stacks, with the identical copies joined to them
	for _, g := range sets.sets() {
		pending = append(pending, g)
		pendingN += len(g)
		if pendingN >= 2000 {
			if err := flush(); err != nil {
				return err
			}
		}
	}
	return flush()
}

// unionFind joins photo ids into disjoint sets.
type unionFind struct{ parent map[int64]int64 }

func newUnionFind() *unionFind { return &unionFind{parent: map[int64]int64{}} }

func (u *unionFind) has(id int64) bool { _, ok := u.parent[id]; return ok }

func (u *unionFind) find(id int64) int64 {
	p, ok := u.parent[id]
	if !ok {
		u.parent[id] = id
		return id
	}
	if p == id {
		return id
	}
	root := u.find(p)
	u.parent[id] = root
	return root
}

func (u *unionFind) union(a, b int64) {
	ra, rb := u.find(a), u.find(b)
	if ra != rb {
		u.parent[max(ra, rb)] = min(ra, rb)
	}
}

// sets returns the sets, each in ascending order, by their smallest id.
func (u *unionFind) sets() [][]int64 {
	by := map[int64][]int64{}
	var roots []int64
	ids := make([]int64, 0, len(u.parent))
	for id := range u.parent {
		ids = append(ids, id)
	}
	sort.Slice(ids, func(i, j int) bool { return ids[i] < ids[j] })
	for _, id := range ids {
		root := u.find(id)
		if by[root] == nil {
			roots = append(roots, root)
		}
		by[root] = append(by[root], id)
	}
	out := make([][]int64, 0, len(roots))
	for _, root := range roots {
		out = append(out, by[root])
	}
	return out
}

// query reads, first committing pending writes: a write transaction must
// not stay open (blocking other writers) while the rebuild reads.
func (r *rebuild) query(q string, args ...any) (*sql.Rows, error) {
	if err := r.w.commit(); err != nil {
		return nil, err
	}
	return r.s.DB.Query(q, args...)
}

// details loads what grouping needs of the given photos, by id.
func (r *rebuild) details(ids []int64) (map[int64]*gphoto, error) {
	out := make(map[int64]*gphoto, len(ids))
	for start := 0; start < len(ids); start += 500 {
		chunk := ids[start:min(len(ids), start+500)]
		rows, err := r.query(`SELECT id, taken_at, TRIM(COALESCE(camera_make, '') || ' ' || COALESCE(camera_model, '')), phash, COALESCE(overall, 0),
			COALESCE(technical, 0), COALESCE(aesthetic, 0), COALESCE(focus_score, 0), COALESCE(colorfulness, 0), COALESCE(sharpness, 0), face_count,
			source, burst_id, stack_top, stack_size, stacked, dup_id, COALESCE(width, 0), COALESCE(height, 0) FROM photos WHERE id IN (`+placeholders(len(chunk))+`)`, int64sToAny(chunk)...)
		if err != nil {
			return nil, err
		}
		for rows.Next() {
			p := &gphoto{}
			if err := rows.Scan(&p.id, &p.at, &p.camera, (*int64ptr)(&p.phash), &p.overall, &p.technical, &p.aesthetic,
				&p.focus, &p.colr, &p.sharpness, &p.faces, &p.source, &p.cur[0], &p.cur[1], &p.cur[2], &p.cur[3], &p.cur[4], &p.w, &p.h); err != nil {
				rows.Close()
				return nil, err
			}
			out[p.id] = p
		}
		rows.Close()
		if err := rows.Err(); err != nil {
			return nil, err
		}
	}
	return out, nil
}

// groupAcc works out a group's photo_groups row from its members, added
// one at a time (so a huge group can be read in chunks).
type groupAcc struct {
	g    groupRow
	ids  []int64
	best *gphoto
}

func newGroupAcc(kind int) *groupAcc {
	return &groupAcc{g: groupRow{kind: kind, minOverall: math.Inf(1), start: math.MaxInt64, end: math.MinInt64}}
}

func (a *groupAcc) add(p *gphoto) {
	g := &a.g
	g.size++
	a.ids = append(a.ids, p.id)
	if p.source == SourceMeme {
		g.memes++
	}
	if a.best == nil || p.overall > a.best.overall || (p.overall == a.best.overall && p.id < a.best.id) {
		best := *p // a copy: chunks' details are dropped as the scan moves on
		a.best = &best
	}
	g.minOverall = math.Min(g.minOverall, p.overall)
	g.maxTechnical = math.Max(g.maxTechnical, p.technical)
	g.maxAesthetic = math.Max(g.maxAesthetic, p.aesthetic)
	if p.focus > g.maxFocus || (p.focus == g.maxFocus && p.sharpness > g.focusSharp) {
		g.maxFocus, g.focusSharp = p.focus, p.sharpness
	}
	g.maxColorful = math.Max(g.maxColorful, p.colr)
	if p.faces > g.maxFaces || (p.faces == g.maxFaces && p.overall > g.facesOverall) {
		g.maxFaces, g.facesOverall = p.faces, p.overall
	}
	g.start, g.end = min(g.start, p.at), max(g.end, p.at) // the whole span, undated (0) too: date filters rule groups out by it
	if p.at != 0 && (g.oldest == 0 || p.at < g.oldest) {
		g.oldest = p.at
	}
}

// row is the finished row (at least one member added).
func (a *groupAcc) row() groupRow {
	sort.Slice(a.ids, func(i, j int) bool { return a.ids[i] < a.ids[j] })
	g := a.g
	g.id, g.best, g.bestOverall, g.camera = a.ids[0], a.best.id, a.best.overall, a.best.camera
	b, _ := json.Marshal(a.ids)
	g.members = string(b)
	return g
}

// addGroup queues a group's photo_groups row.
func (r *rebuild) addGroup(kind int, ps []*gphoto) {
	a := newGroupAcc(kind)
	for _, p := range ps {
		a.add(p)
	}
	r.queueGroup(a.row())
}

func (r *rebuild) queueGroup(g groupRow) {
	r.pending = append(r.pending, g)
	r.ids[g.kind] = append(r.ids[g.kind], g.id)
}

const groupCols = `kind, id, size, start_at, end_at, oldest_at, camera, best_id, best_overall, min_overall,
	max_technical, max_aesthetic, max_focus, focus_sharp, max_colorful, max_faces, faces_overall, memes, members`

// writePending writes the queued groups that are new or changed, noting the
// old members of changed ones.
func (r *rebuild) writePending() error {
	for kind := GroupBurst; kind <= GroupDuplicate; kind++ {
		var ids []int64
		for _, g := range r.pending {
			if g.kind == kind {
				ids = append(ids, g.id)
			}
		}
		old := map[int64]groupRow{}
		for start := 0; start < len(ids); start += 500 {
			chunk := ids[start:min(len(ids), start+500)]
			rows, err := r.query(`SELECT `+groupCols+` FROM photo_groups WHERE kind = ? AND id IN (`+placeholders(len(chunk))+`)`,
				append([]any{kind}, int64sToAny(chunk)...)...)
			if err != nil {
				return err
			}
			for rows.Next() {
				var g groupRow
				if err := rows.Scan(&g.kind, &g.id, &g.size, &g.start, &g.end, &g.oldest, &g.camera, &g.best, &g.bestOverall, &g.minOverall,
					&g.maxTechnical, &g.maxAesthetic, &g.maxFocus, &g.focusSharp, &g.maxColorful, &g.maxFaces, &g.facesOverall, &g.memes, &g.members); err != nil {
					rows.Close()
					return err
				}
				old[g.id] = g
			}
			rows.Close()
			if err := rows.Err(); err != nil {
				return err
			}
		}
		for _, g := range r.pending {
			if g.kind != kind {
				continue
			}
			o, ok := old[g.id]
			if ok && o == g {
				continue
			}
			if err := r.w.exec(`INSERT OR REPLACE INTO photo_groups (`+groupCols+`) VALUES (?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?)`,
				g.kind, g.id, g.size, g.start, g.end, g.oldest, g.camera, g.best, g.bestOverall, g.minOverall,
				g.maxTechnical, g.maxAesthetic, g.maxFocus, g.focusSharp, g.maxColorful, g.maxFaces, g.facesOverall, g.memes, g.members); err != nil {
				return err
			}
			r.st.GroupWrites++
		}
	}
	r.pending = r.pending[:0]
	return nil
}

// deleteGone deletes the stored groups that no longer exist, noting their
// members.
func (r *rebuild) deleteGone() error {
	for kind := GroupBurst; kind <= GroupDuplicate; kind++ {
		keep := dedupe(r.ids[kind])
		id := int64(math.MinInt64)
		for {
			if err := r.ctx.Err(); err != nil {
				return err
			}
			type gone struct {
				id      int64
				members string
			}
			var batch []gone
			n := 0
			rows, err := r.query(`SELECT id, members FROM photo_groups WHERE kind = ? AND id > ? ORDER BY id LIMIT ?`, kind, id, scanPage)
			if err != nil {
				return err
			}
			for rows.Next() {
				var g gone
				if err := rows.Scan(&g.id, &g.members); err != nil {
					rows.Close()
					return err
				}
				n++
				id = g.id
				if !contains(keep, g.id) {
					batch = append(batch, g)
				}
			}
			rows.Close()
			if err := rows.Err(); err != nil {
				return err
			}
			for _, g := range batch {
				if err := r.w.exec(`DELETE FROM photo_groups WHERE kind = ? AND id = ?`, kind, g.id); err != nil {
					return err
				}
				r.st.GroupWrites++
			}
			if n < scanPage {
				break
			}
		}
	}
	return nil
}

// contains reports whether sorted ids holds id.
func contains(ids []int64, id int64) bool {
	i := sort.Search(len(ids), func(i int) bool { return ids[i] >= id })
	return i < len(ids) && ids[i] == id
}

// resetOld clears the group columns of every photo no longer in a group.
// It finds the grouped photos from the database (through the photos_in_*
// indexes), not from what this run replaced, so photos
// left over by an earlier, interrupted run are cleared too.
func (r *rebuild) resetOld() error {
	newBurst, newDup := dedupe(r.members[GroupBurst]), dedupe(r.members[GroupDuplicate])
	ids := func(q string) ([]int64, error) {
		rows, err := r.query(q)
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
	inBurst, err := ids(`SELECT id FROM photos WHERE burst_id != 0 UNION SELECT id FROM photos WHERE stack_size != 0`)
	if err != nil {
		return err
	}
	inDup, err := ids(`SELECT id FROM photos WHERE dup_id != 0`)
	if err != nil {
		return err
	}
	// Work out both lists before the first write, so no write transaction
	// is open through the checks. Frames still in a group were brought up
	// to date when it was found.
	gone := func(have, keep []int64) []int64 {
		var out []int64
		for _, id := range dedupe(have) {
			if !contains(keep, id) {
				out = append(out, id)
			}
		}
		return out
	}
	leftBurst, leftDup := gone(inBurst, newBurst), gone(inDup, newDup)
	for i, id := range leftBurst {
		if i%writeBatch == 0 {
			if err := r.ctx.Err(); err != nil {
				return err // stop between batches; RebuildGroups drops the rest
			}
		}
		if err := r.w.exec(`UPDATE photos SET burst_id = 0, stack_top = 0, stack_size = 0, stacked = 0 WHERE id = ?`, id); err != nil {
			return err
		}
		r.st.PhotoWrites++
	}
	for i, id := range leftDup {
		if i%writeBatch == 0 {
			if err := r.ctx.Err(); err != nil {
				return err
			}
		}
		if err := r.w.exec(`UPDATE photos SET dup_id = 0 WHERE id = ?`, id); err != nil {
			return err
		}
		r.st.PhotoWrites++
	}
	return nil
}

// dedupe sorts ids and drops repeats.
func dedupe(ids []int64) []int64 {
	sort.Slice(ids, func(i, j int) bool { return ids[i] < ids[j] })
	out := ids[:0]
	for i, id := range ids {
		if i == 0 || id != ids[i-1] {
			out = append(out, id)
		}
	}
	return out
}

// batchWriter writes in short transactions, so other writers (the web
// interface naming a face, an index run) wait at most a few milliseconds.
// Statements are queued, not run: a transaction is open only while a full
// queue (or commit) is flushed, never while the rebuild computes between
// writes. A flush ends its transaction after writeBatch statements or
// writeSlice of time, whichever comes first. Queued writes are not visible
// to reads until flushed (rebuild.query flushes before reading).
type batchWriter struct {
	s     *Store
	queue []queued
}

type queued struct {
	q    string
	args []any
}

func (w *batchWriter) exec(q string, args ...any) error {
	w.queue = append(w.queue, queued{q, args})
	if len(w.queue) >= writeBatch {
		return w.commit()
	}
	return nil
}

// commit runs every queued statement.
func (w *batchWriter) commit() error {
	for len(w.queue) > 0 {
		n, err := w.flush(w.queue)
		w.queue = w.queue[n:]
		if err != nil {
			w.queue = nil
			return err
		}
	}
	w.queue = nil
	return nil
}

// flush runs queued statements in one transaction until they or its time
// slice run out, returning how many it committed.
func (w *batchWriter) flush(qs []queued) (int, error) {
	tx, err := w.s.DB.Begin()
	if err != nil {
		return 0, err
	}
	defer tx.Rollback() // after Commit, a no-op
	stmts := map[string]*sql.Stmt{}
	began := time.Now()
	n := 0
	for _, x := range qs {
		st := stmts[x.q]
		if st == nil {
			if st, err = tx.Prepare(x.q); err != nil {
				return 0, err
			}
			stmts[x.q] = st
		}
		if _, err := st.Exec(x.args...); err != nil {
			return 0, err
		}
		n++
		if time.Since(began) >= writeSlice {
			break
		}
	}
	return n, tx.Commit() // closes the statements
}

// rollback drops the queued statements (those already flushed stay).
func (w *batchWriter) rollback() { w.queue = nil }

// ---- reading groups ---------------------------------------------------

// GroupPageInfo says what lies beyond a page of groups.
type GroupPageInfo struct {
	More    bool // further groups follow
	Partial bool // the page stopped at maxGroupWalk groups checked; more may match
}

// Group is a burst or a set of duplicates, as a page shows it.
type Group struct {
	Kind     int
	ID       int64
	Size     int // members in all
	StartAt  int64
	EndAt    int64
	Camera   string
	Members  []Photo // the members matching the page's filter, best first (only the best, for a summary)
	Matching int     // how many members match the filter (all, without one)
}

// GroupMembers returns every member of a group, best first (nil if the
// group is gone).
func (s *Store) GroupMembers(kind int, id int64) ([]Photo, error) {
	gs, err := s.loadGroups(kind, []int64{id}, "", nil, false)
	if err != nil || len(gs) == 0 {
		return nil, err
	}
	return gs[0].Members, nil
}

// groupSort maps a sort name to the photo_groups column and direction a
// page of groups is ordered by (ties: newer group id first).
func groupSort(name string) string {
	if profile, ok := SortProfile(name); ok {
		// a profile's sort: by the best of its scores of the members (no
		// column records it, so it is worked out for each group); groups
		// none of whose members it scored come last. It holds no comma:
		// qualify splits the order at them.
		return `(SELECT MAX(s.score) FROM json_each(members) AS m JOIN profile_scores AS s ON s.photo_id = m.value AND s.profile = '` + profile + `') DESC`
	}
	switch name {
	case "worst":
		return "min_overall ASC"
	case "newest":
		return "end_at DESC"
	case "oldest":
		return "oldest_at = 0, oldest_at ASC" // by the earliest dated member; all-undated groups last
	case "technical":
		return "max_technical DESC"
	case "aesthetic":
		return "max_aesthetic DESC"
	case "sharpness":
		return "max_focus DESC, focus_sharp DESC" // as the Photos page: focus, then sharpness
	case "colorful":
		return "max_colorful DESC"
	case "faces":
		return "max_faces DESC, faces_overall DESC" // as the Photos page: faces, then overall
	}
	return "best_overall DESC"
}

// photoFirst reports whether a filter picks out few photos through an
// index, so matching groups are best found from the photos (then ordered)
// rather than by walking groups in order and checking their members: a
// person, a tag, a keyword or words from the files, the starred photos or
// folders holding few photos (an album's).
func (f Filter) photoFirst() bool {
	return f.PersonID > 0 || f.Tag != "" || f.Starred || (f.Flag != "" && f.Flag != "none") || (len(f.Dirs) > 0 && f.DirsByPath) ||
		strings.TrimSpace(f.Keyword) != "" || strings.TrimSpace(f.Words) != ""
}

// maxGroupWalk bounds how many groups a page with a quality-style filter
// checks; past it the page says it is partial.
var maxGroupWalk = 200000 // a variable so tests can reach it

// GroupPage returns a page of groups of a kind with at least minSize
// members (f.Offset and f.Limit count groups), ordered by f.Sort over each
// group's best (or, for "worst", worst) member, and whether more follow.
// With a filter, a group is listed if any member matches, with only its
// matching members.
func (s *Store) GroupPage(kind int, f Filter, minSize int, summary bool) ([]Group, GroupPageInfo, error) {
	var info GroupPageInfo
	limit := max(1, f.Limit)
	offset := max(0, f.Offset)
	var err error
	if f.Sort, err = s.KnownSort(f.Sort); err != nil {
		return nil, info, err
	}
	order := groupSort(f.Sort) + ", id DESC"
	where, args := f.where()
	var ids []int64
	switch {
	case where == "":
		ids, err = s.groupIDs(`SELECT id FROM photo_groups WHERE kind = ? AND size >= ? ORDER BY `+order+` LIMIT ? OFFSET ?`,
			kind, minSize, limit+1, offset)
	case f.Source == "photos" && !f.Narrows():
		// memes left out, nothing else (the pages' default): a group shows if
		// any member is not a meme, which the groups record; the members
		// shown are still filtered below
		ids, err = s.groupIDs(`SELECT id FROM photo_groups WHERE kind = ? AND size >= ? AND memes < size ORDER BY `+order+` LIMIT ? OFFSET ?`,
			kind, minSize, limit+1, offset)
	case f.photoFirst():
		ids, err = s.groupsFromPhotos(kind, minSize, order, where, args, offset+limit+1)
		if len(ids) > offset {
			ids = ids[offset:]
		} else {
			ids = nil
		}
	default:
		ids, info.Partial, err = s.walkGroups(kind, minSize, f, order, where, args, offset, limit+1)
	}
	if err != nil {
		return nil, info, err
	}
	info.More = len(ids) > limit
	if info.More {
		ids = ids[:limit]
	}
	groups, err := s.loadGroups(kind, ids, where, args, summary)
	return groups, info, err
}

func (s *Store) groupIDs(q string, args ...any) ([]int64, error) {
	rows, err := s.DB.Query(q, args...)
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

// groupsFromPhotos finds the groups with a matching member from the
// matching photos, then orders them; it returns up to n ids.
func (s *Store) groupsFromPhotos(kind, minSize int, order, where string, args []any, n int) ([]int64, error) {
	col := "burst_id"
	if kind == GroupDuplicate {
		col = "dup_id"
	}
	gids, err := s.groupIDs(`SELECT DISTINCT `+col+` FROM photos`+where+` AND `+col+` != 0`, args...)
	if err != nil {
		return nil, err
	}
	return s.orderGroups(kind, minSize, gids, order, n)
}

// orderGroups returns the first n of the given groups with at least
// minSize members, in page order, through a temporary table.
func (s *Store) orderGroups(kind, minSize int, ids []int64, order string, n int) ([]int64, error) {
	if len(ids) == 0 {
		return nil, nil
	}
	conn, err := s.DB.Conn(context.Background())
	if err != nil {
		return nil, err
	}
	defer conn.Close()
	ctx := context.Background()
	if _, err := conn.ExecContext(ctx, `CREATE TEMP TABLE IF NOT EXISTS page_groups (id INTEGER PRIMARY KEY)`); err != nil {
		return nil, err
	}
	defer conn.ExecContext(ctx, `DELETE FROM page_groups`)
	for start := 0; start < len(ids); start += 500 {
		chunk := ids[start:min(len(ids), start+500)]
		if _, err := conn.ExecContext(ctx, `INSERT OR IGNORE INTO page_groups (id) VALUES `+strings.TrimSuffix(strings.Repeat("(?),", len(chunk)), ","),
			int64sToAny(chunk)...); err != nil {
			return nil, err
		}
	}
	rows, err := conn.QueryContext(ctx, `SELECT g.id FROM photo_groups g JOIN page_groups p ON p.id = g.id
		WHERE g.kind = ? AND g.size >= ? ORDER BY `+qualify(order, "g.")+` LIMIT ?`, kind, minSize, n)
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

// qualify prefixes the column names in an ORDER BY clause.
func qualify(order, prefix string) string {
	parts := strings.Split(order, ",")
	for i, p := range parts {
		p = strings.TrimSpace(p)
		if !strings.HasPrefix(p, "(") { // an expression of its own (a profile's sort) names the groups' columns only
			p = prefix + p
		}
		parts[i] = p
	}
	return strings.Join(parts, ", ")
}

// walkGroups goes through groups in page order, checking members against
// the filter in chunks, until it has skipped offset and found n matching
// groups, or checked maxGroupWalk groups (partial: more may match beyond).
// A date range first rules out
// groups whose span misses it.
func (s *Store) walkGroups(kind, minSize int, f Filter, order, where string, args []any, offset, n int) (out []int64, partial bool, err error) {
	q := `SELECT id, members FROM photo_groups WHERE kind = ? AND size >= ?`
	qa := []any{kind, minSize}
	from, to := f.From, f.To
	if yf, yt := f.years(); yf != 0 || yt != 0 { // the same bounds where() uses
		if yf != 0 && (from == 0 || YearStart(yf) > from) {
			from = YearStart(yf)
		}
		if yt != 0 && (to == 0 || YearStart(yt+1) < to) {
			to = YearStart(yt + 1)
		}
	}
	if from != 0 {
		q += ` AND end_at >= ?`
		qa = append(qa, from)
	}
	if to != 0 {
		q += ` AND start_at < ?`
		qa = append(qa, to)
	}
	type gm struct {
		id      int64
		members []int64
	}
	// Read groups in batches, each read whole before its members are checked
	// (a cursor held open while checking would take a second connection,
	// and enough pages at once would wait on each other for ever). Batches
	// grow, so a page found early costs little and a long walk re-skips
	// little.
	skipped := 0
	for at, size := 0, min(1000, maxGroupWalk); at < maxGroupWalk; at, size = at+size, min(size*4, maxGroupWalk-at-size) {
		rows, err := s.DB.Query(q+` ORDER BY `+order+` LIMIT ? OFFSET ?`, append(qa, size, at)...)
		if err != nil {
			return nil, false, err
		}
		var batch []gm
		for rows.Next() {
			var g gm
			var members string
			if err := rows.Scan(&g.id, &members); err != nil {
				rows.Close()
				return nil, false, err
			}
			json.Unmarshal([]byte(members), &g.members)
			batch = append(batch, g)
		}
		rows.Close()
		if err := rows.Err(); err != nil {
			return nil, false, err
		}
		for start := 0; start < len(batch); start += 1000 {
			chunk := batch[start:min(len(batch), start+1000)]
			var all []int64
			for _, g := range chunk {
				all = append(all, g.members...)
			}
			match, err := s.matching(all, where, args)
			if err != nil {
				return nil, false, err
			}
			for _, g := range chunk {
				for _, id := range g.members {
					if match[id] {
						if skipped < offset {
							skipped++
						} else {
							out = append(out, g.id)
						}
						break
					}
				}
				if len(out) >= n {
					return out, false, nil
				}
			}
		}
		if len(batch) < size {
			return out, false, nil // every group checked
		}
	}
	return out, true, nil
}

// matching returns which of ids pass the filter (where/args from where()).
func (s *Store) matching(ids []int64, where string, args []any) (map[int64]bool, error) {
	out := map[int64]bool{}
	for start := 0; start < len(ids); start += 500 {
		chunk := ids[start:min(len(ids), start+500)]
		got, err := s.groupIDs(`SELECT id FROM photos`+where+` AND id IN (`+placeholders(len(chunk))+`)`,
			append(append([]any{}, args...), int64sToAny(chunk)...)...)
		if err != nil {
			return nil, err
		}
		for _, id := range got {
			out[id] = true
		}
	}
	return out, nil
}

// loadGroups loads groups by id, in order, with their members matching the
// filter (all members without one), best first. A summary loads only the
// best matching member (with the count), so a set of thousands of copies
// costs one photo's details.
func (s *Store) loadGroups(kind int, ids []int64, where string, args []any, summary bool) ([]Group, error) {
	if len(ids) == 0 {
		return nil, nil
	}
	rows, err := s.DB.Query(`SELECT id, size, start_at, end_at, camera, best_id, members FROM photo_groups WHERE kind = ? AND id IN (`+
		placeholders(len(ids))+`)`, append([]any{kind}, int64sToAny(ids)...)...)
	if err != nil {
		return nil, err
	}
	byID := map[int64]*Group{}
	members := map[int64][]int64{}
	best := map[int64]int64{} // group -> its best member
	var all []int64
	for rows.Next() {
		g := &Group{Kind: kind}
		var m string
		var b int64
		if err := rows.Scan(&g.ID, &g.Size, &g.StartAt, &g.EndAt, &g.Camera, &b, &m); err != nil {
			rows.Close()
			return nil, err
		}
		var ms []int64
		json.Unmarshal([]byte(m), &ms)
		byID[g.ID], members[g.ID], best[g.ID] = g, ms, b
		all = append(all, ms...)
	}
	rows.Close()
	if err := rows.Err(); err != nil {
		return nil, err
	}
	keep := map[int64]bool(nil)
	if where != "" {
		if keep, err = s.matching(all, where, args); err != nil {
			return nil, err
		}
	}
	// the members whose details to load
	var load []int64
	switch {
	case summary && keep == nil:
		for _, b := range best {
			load = append(load, b)
		}
	case summary:
		// the best matching member of each group, from scores alone
		if best, err = s.bestOf(members, keep); err != nil {
			return nil, err
		}
		for _, b := range best {
			load = append(load, b)
		}
	case keep == nil:
		load = all
	default:
		for id := range keep {
			load = append(load, id)
		}
	}
	ps, err := s.Photos(load)
	if err != nil {
		return nil, err
	}
	photo := make(map[int64]Photo, len(ps))
	for _, p := range ps {
		photo[p.ID] = p
	}
	out := make([]Group, 0, len(ids))
	for _, id := range ids {
		g := byID[id]
		if g == nil {
			continue
		}
		for _, m := range members[id] {
			if keep == nil || keep[m] {
				g.Matching++
			}
			if summary && m != best[id] {
				continue
			}
			if p, ok := photo[m]; ok && (keep == nil || keep[m]) {
				g.Members = append(g.Members, p)
			}
		}
		sort.SliceStable(g.Members, func(i, j int) bool {
			a, b := g.Members[i], g.Members[j]
			if a.Overall != b.Overall {
				return a.Overall > b.Overall
			}
			return a.ID < b.ID
		})
		if len(g.Members) > 0 {
			out = append(out, *g)
		}
	}
	return out, nil
}

// bestOf returns each group's best member among those kept (highest
// overall, then lowest id), reading only ids and scores.
func (s *Store) bestOf(members map[int64][]int64, keep map[int64]bool) (map[int64]int64, error) {
	var ids []int64
	for id := range keep {
		ids = append(ids, id)
	}
	score := make(map[int64]float64, len(ids))
	for start := 0; start < len(ids); start += 500 {
		chunk := ids[start:min(len(ids), start+500)]
		rows, err := s.DB.Query(`SELECT id, COALESCE(overall, 0) FROM photos WHERE id IN (`+placeholders(len(chunk))+`)`, int64sToAny(chunk)...)
		if err != nil {
			return nil, err
		}
		for rows.Next() {
			var id int64
			var o float64
			if err := rows.Scan(&id, &o); err != nil {
				rows.Close()
				return nil, err
			}
			score[id] = o
		}
		rows.Close()
		if err := rows.Err(); err != nil {
			return nil, err
		}
	}
	out := map[int64]int64{}
	for g, ms := range members {
		for _, m := range ms {
			o, ok := score[m]
			if !ok || !keep[m] {
				continue
			}
			if b, has := out[g]; !has || o > score[b] || (o == score[b] && m < b) {
				out[g] = m
			}
		}
	}
	return out, nil
}

// String describes the stats for logs.
func (st RebuildStats) String() string {
	var s string
	if !st.FoldersOnly {
		s = fmt.Sprintf("%d bursts (%d stacks), %d sets of duplicates; %d photos and %d groups updated; ",
			st.Bursts, st.Stacks, st.Duplicates, st.PhotoWrites, st.GroupWrites)
	}
	if st.FoldersOnly || st.Folders > 0 || st.FolderWrites > 0 {
		s += fmt.Sprintf("%d folders (%d updated); ", st.Folders, st.FolderWrites)
	}
	s = strings.TrimSuffix(s, "; ")
	return s + " in " + st.Took.Round(time.Millisecond).String()
}
