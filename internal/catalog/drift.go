package catalog

import (
	"fmt"
	"maps"
	"math"
	"sort"

	"github.com/auteursoft/archivis/internal/store"
	"github.com/auteursoft/archivis/internal/vindex"
)

// Auto-labelling learns from the faces people name: they are the examples
// unnamed faces are matched against. A misnamed face spreads its mistake
// to every face that matches it, and the examples are chosen to be as
// unlike each other as possible (diverse), so an odd one out is likely to
// be among them. SuspectLabels finds named faces that look unlike the
// person's others, or more like someone else.

// MatchFromSettings are the matching options the catalogue's settings ask
// for.
func MatchFromSettings(v store.Settings) MatchOptions {
	return MatchOptions{Threshold: float32(v.MatchThreshold) / 100, Margin: float32(v.MatchMargin) / 100, MaxPerPerson: DefaultMatch.MaxPerPerson}
}

// SuspectLabel is a named face that may be misnamed.
type SuspectLabel struct {
	FaceID, PhotoID, PersonID int64
	Person                    string
	// Own is how alike it is to the person's other named faces (their
	// average), Typical the person's usual Own (median)
	Own, Typical float32
	// another person matching would take it for, were it not named: by
	// their best example, like enough and by the margin over anyone else
	// (its own person by their other named faces) that AutoMatch asks
	// (0: none)
	LikeID   int64
	Like     string
	LikeSim  float32
	Exemplar bool // one of the faces matching compares unnamed ones with
	// AutoLabels counts the faces auto-labelled because they match this
	// one best among the person's examples
	AutoLabels int
	Reasons    []string
}

// MinNamedForSuspects is how many named faces a person needs before odd
// ones out can be told.
const MinNamedForSuspects = 3

// suspectInputs is everything a list of suspect labels is worked out
// from: the same inputs give the same list.
type suspectInputs struct {
	o MatchOptions
	// which face index (it is replaced by a rebuild), and its change
	// number, read before anything else: together they say what faces it
	// held. The index itself is not kept: one replaced is to be let go
	faceSwaps   int
	faceChanges uint64
	labels      map[int64]int64  // faces named by hand, with their person
	auto        map[int64]int64  // faces labelled automatically, with their person
	names       map[int64]string // people
}

func (a *suspectInputs) same(b *suspectInputs) bool {
	return a.o == b.o && a.faceSwaps == b.faceSwaps && a.faceChanges == b.faceChanges &&
		maps.Equal(a.labels, b.labels) && maps.Equal(a.auto, b.auto) && maps.Equal(a.names, b.names)
}

// SuspectLabels lists named faces that look unlike the person's other
// named faces (well below the person's usual likeness, or below the match
// threshold), or more like another named person: the most harmful first
// (those that look like someone else, then those whose mistake spread to
// the most auto-labelled faces). Faces kept by an admin (store.KeepLabel)
// are left out while named the same.
//
// Working the list out compares every named face with every other of its
// person's and with every person's examples: seconds on a large catalogue.
// The last list is kept, with all it was worked out from, and returned
// while none of that has changed. What it is worked out from is read anew
// on every call (a few quick queries and the faces' change number), so a
// change by anyone (a page, a command or an index run in another process)
// is seen at once: a list from before a change is never returned after it.
// Faces kept are only left out of the list, so keeping one (what the
// Models page is mostly used for) does not have it worked out again.
func (c *Catalog) SuspectLabels(o MatchOptions) ([]SuspectLabel, error) {
	if o.MaxPerPerson <= 0 {
		o.MaxPerPerson = DefaultMatch.MaxPerPerson
	}
	// one at a time: a second caller waits for the list, not works it out too
	c.suspectMu.Lock()
	defer c.suspectMu.Unlock()
	in := &suspectInputs{o: o, names: map[int64]string{}}
	c.mu.RLock()
	faces := c.faces
	in.faceSwaps = c.faceSwaps
	c.mu.RUnlock()
	// before the vectors are read: if they change meanwhile, the number
	// kept is from before, and the next call works the list out again
	in.faceChanges = faces.Changes()
	var err error
	if in.labels, err = c.Store.AllManualLabels(); err != nil {
		return nil, err
	}
	if in.auto, err = c.Store.AutoLabelled(); err != nil {
		return nil, err
	}
	people, err := c.Store.People()
	if err != nil {
		return nil, err
	}
	for _, p := range people {
		in.names[p.ID] = p.Name
	}
	if c.suspectsOf == nil || !c.suspectsOf.same(in) {
		c.suspectsOf, c.suspects = in, suspectLabels(in, faces)
		c.suspectRuns++
	}
	// the caller's own list, without the faces kept as they are named
	kept, err := c.Store.KeptLabels()
	if err != nil {
		return nil, err
	}
	out := make([]SuspectLabel, 0, len(c.suspects))
	for _, s := range c.suspects {
		if kp, ok := kept[s.FaceID]; !ok || kp != s.PersonID {
			out = append(out, s)
		}
	}
	// each face's photo, as it is now
	if len(out) > 0 {
		ids := make([]int64, len(out))
		for i, s := range out {
			ids[i] = s.FaceID
		}
		fs, err := c.Store.FacesByID(ids)
		if err != nil {
			return nil, err
		}
		photo := map[int64]int64{}
		for _, f := range fs {
			photo[f.ID] = f.PhotoID
		}
		for i := range out {
			out[i].PhotoID = photo[out[i].FaceID]
		}
	}
	return out, nil
}

// suspectLabels works the list out: with the faces kept, and without the
// faces' photos.
func suspectLabels(in *suspectInputs, faces *vindex.Index) []SuspectLabel {
	o, labels, names, auto := in.o, in.labels, in.names, in.auto
	// each person's named faces with their vectors, in id order (as
	// AutoMatch takes them)
	type face struct {
		id int64
		v  []float32
	}
	byPerson := map[int64][]face{}
	for f, p := range labels {
		if v, ok := faces.Vector(f); ok {
			byPerson[p] = append(byPerson[p], face{f, v})
		}
	}
	var persons []int64
	sum := map[int64][]float32{}
	for p, fs := range byPerson {
		sort.Slice(fs, func(i, j int) bool { return fs[i].id < fs[j].id })
		persons = append(persons, p)
		s := make([]float32, len(fs[0].v))
		for _, f := range fs {
			for i, x := range f.v {
				s[i] += x
			}
		}
		sum[p] = s
	}
	sort.Slice(persons, func(i, j int) bool { return persons[i] < persons[j] })
	// the examples matching uses, and the auto-labelled faces each draws
	exemplars := map[int64][]face{}
	isExemplar := map[int64]bool{}
	for _, p := range persons {
		fs := byPerson[p]
		vs := make([][]float32, len(fs))
		for i, f := range fs {
			vs[i] = f.v
		}
		for _, i := range diverseIdx(vs, o.MaxPerPerson) {
			exemplars[p] = append(exemplars[p], fs[i])
			isExemplar[fs[i].id] = true
		}
	}
	draws := map[int64]int{}
	for f, p := range auto {
		v, ok := faces.Vector(f)
		if !ok || len(exemplars[p]) == 0 {
			continue
		}
		best, bestSim := int64(0), float32(-2)
		for _, e := range exemplars[p] {
			if s := dot(v, e.v); s > bestSim {
				best, bestSim = e.id, s
			}
		}
		draws[best]++
	}
	var out []SuspectLabel
	for _, p := range persons {
		fs := byPerson[p]
		if len(fs) < MinNamedForSuspects {
			continue
		}
		own := make([]float32, len(fs))
		for i, f := range fs {
			rest := make([]float32, len(f.v))
			for j := range rest {
				rest[j] = sum[p][j] - f.v[j]
			}
			own[i] = dot(f.v, normalized(rest))
		}
		typical, spread := medianAndMAD(own)
		for i, f := range fs {
			sl := SuspectLabel{FaceID: f.id, PersonID: p, Person: names[p], Own: own[i], Typical: typical,
				Exemplar: isExemplar[f.id], AutoLabels: draws[f.id]}
			// whom matching would take it for, were it not named, as
			// AutoMatch decides: each person's best example, anyone with
			// a named face, the best by the margin over the next. Its own
			// person by the best of their other named faces (more than
			// their examples: a name is kept unless clearly another's)
			ownBest := float32(-2)
			for _, g := range fs {
				if g.id != f.id {
					ownBest = max(ownBest, dot(f.v, g.v))
				}
			}
			best := make([]float32, len(persons))
			for j, q := range persons {
				best[j] = -2
				if q != p {
					for _, e := range exemplars[q] {
						best[j] = max(best[j], dot(f.v, e.v))
					}
				}
			}
			for j, q := range persons {
				if q == p || best[j] < o.Threshold {
					continue
				}
				next := ownBest
				for k := range persons {
					if k != j {
						next = max(next, best[k])
					}
				}
				if best[j]-next >= o.Margin && best[j] > sl.LikeSim {
					sl.LikeID, sl.Like, sl.LikeSim = q, names[q], best[j]
				}
			}
			if sl.LikeID != 0 {
				sl.Reasons = append(sl.Reasons, fmt.Sprintf("looks more like %s (%d%% alike) than like %s's other named faces (%d%% at best)", sl.Like, pct(sl.LikeSim), sl.Person, pct(ownBest)))
			}
			if own[i] < typical-3*max(spread, 0.02) {
				sl.Reasons = append(sl.Reasons, fmt.Sprintf("unlike %s's other named faces: %d%% alike, where %s's usually are %d%%", sl.Person, pct(own[i]), sl.Person, pct(typical)))
			} else if own[i] < o.Threshold {
				sl.Reasons = append(sl.Reasons, fmt.Sprintf("less alike to %s's other named faces (%d%%) than auto-labelling asks of a match (%d%%)", sl.Person, pct(own[i]), pct(o.Threshold)))
			}
			if len(sl.Reasons) > 0 {
				out = append(out, sl)
			}
		}
	}
	sort.SliceStable(out, func(i, j int) bool {
		a, b := out[i], out[j]
		if (a.LikeID != 0) != (b.LikeID != 0) {
			return a.LikeID != 0
		}
		if a.AutoLabels != b.AutoLabels {
			return a.AutoLabels > b.AutoLabels
		}
		return a.Typical-a.Own > b.Typical-b.Own
	})
	return out
}

func normalized(v []float32) []float32 {
	var n float64
	for _, x := range v {
		n += float64(x) * float64(x)
	}
	out := make([]float32, len(v))
	if n == 0 {
		return out
	}
	inv := float32(1 / math.Sqrt(n))
	for i, x := range v {
		out[i] = x * inv
	}
	return out
}

// medianAndMAD are the median of v and the median distance from it.
func medianAndMAD(v []float32) (float32, float32) {
	s := append([]float32(nil), v...)
	sort.Slice(s, func(i, j int) bool { return s[i] < s[j] })
	med := s[len(s)/2]
	if len(s)%2 == 0 {
		med = (s[len(s)/2-1] + s[len(s)/2]) / 2
	}
	d := make([]float32, len(s))
	for i, x := range s {
		d[i] = float32(math.Abs(float64(x - med)))
	}
	sort.Slice(d, func(i, j int) bool { return d[i] < d[j] })
	mad := d[len(d)/2]
	if len(d)%2 == 0 {
		mad = (d[len(d)/2-1] + d[len(d)/2]) / 2
	}
	return med, mad
}

// pct is a similarity in whole percent (never "-0").
func pct(v float32) int {
	n := int(math.Round(100 * float64(v)))
	if n == 0 {
		return 0
	}
	return n
}
