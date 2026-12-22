package indexer

import (
	"math"
	"math/rand"
	"sort"

	"github.com/auteursoft/archivis/internal/ml"
	"github.com/auteursoft/archivis/internal/store"
	"github.com/auteursoft/archivis/internal/vindex"
)

// Aesthetic models learn from people's ratings and verdicts. Some pull the
// wrong way: a slip (10 for a blurred frame), one person's taste far from
// everyone else's. CheckFeedback finds them by cross-validation, the way
// training judges a model: what a model fitted without a judgement
// predicts for it, and whether a rater's judgements help a model predict
// the others'.

// SuspectJudgement is a judgement far from what the others' teach.
type SuspectJudgement struct {
	Feedback  store.Feedback
	Target    float64 // the score it asks for (a rating, or the score shown moved by a verdict)
	Predicted float64 // what a model fitted without it predicts
}

// Off is how far the judgement is from the prediction, in points.
func (s SuspectJudgement) Off() float64 { return s.Target - s.Predicted }

// FeedbackConflict is a photo two raters rated far apart.
type FeedbackConflict struct {
	PhotoID int64
	A, B    store.Feedback
}

// RaterCheck says whether a rater's judgements help a model predict the
// other raters': the held-out error on the others' judgements of a model
// fitted with them and of one fitted without.
type RaterCheck struct {
	Rater         string
	Judgements    int
	With, Without float64 // RMSE, points
	Hurts         bool    // without them is clearly better (a tenth less error, beyond noise)
	Others        int     // the other raters' judgements, together, that they were checked against
}

// LeaveOut says whether leaving the rater's judgements out is to be
// offered: they hurt, and the others together have more judgements. A
// rater with as many as all the others, or more, is not "pulling the
// wrong way" for hurting predictions of the few: the tastes differ, and
// the check cannot say whose the shared model should follow.
func (r RaterCheck) LeaveOut() bool { return r.Hurts && r.Others > r.Judgements }

// FeedbackCheck is what CheckFeedback found.
type FeedbackCheck struct {
	Samples    int
	RMSE       float64 // held-out error of a model fitted to every judgement
	Judgements []SuspectJudgement
	Conflicts  []FeedbackConflict
	Raters     []RaterCheck
}

// Thresholds for CheckFeedback.
const (
	SuspectOff       = 2.5 // judgements this many held-out errors from their prediction…
	SuspectMinPoints = 2.0 // …and at least this many points
	ConflictPoints   = 4.0 // ratings of one photo this far apart conflict
	MinRaterSamples  = 5   // a rater needs this many judgements to be checked
	maxSuspects      = 100
)

// feedbackSamples is FeedbackSamples, saying which judgement each sample
// came from.
func feedbackSamples(fb []store.Feedback, embs [][]byte) ([]Sample, []int) {
	var out []Sample
	var from []int
	for i, f := range fb {
		s := Sample{X: vindex.DecodeF16(embs[i]), C: 1, Photo: f.PhotoID}
		switch {
		case f.Rating.Valid:
			s.Y, s.Rating = f.Rating.Float64, true
		case f.Verdict == "agree":
			s.Y, s.C = f.Shown, VerdictWeight
		case f.Verdict == "high":
			s.Y, s.C = f.Shown-VerdictStep, VerdictWeight
		case f.Verdict == "low":
			s.Y, s.C = f.Shown+VerdictStep, VerdictWeight
		default:
			continue
		}
		out = append(out, s)
		from = append(from, i)
	}
	return out, from
}

// CheckFeedback checks the judgements (store.LatestFeedback) against the
// current blend (active), as training would use them.
func CheckFeedback(fb []store.Feedback, embs [][]byte, active []AestheticModel, opt TrainOptions) (*FeedbackCheck, error) {
	samples, from := feedbackSamples(fb, embs)
	res, err := TrainAesthetic(samples, active, opt)
	if err != nil {
		return nil, err
	}
	out := &FeedbackCheck{Samples: len(samples), RMSE: res.RMSE}
	limit := max(SuspectOff*res.RMSE, SuspectMinPoints)
	// set aside from the raters' check: one slip would otherwise sway it
	aside := make([]bool, len(samples))
	for i, s := range samples {
		if math.Abs(s.Y-res.OOF[i]) >= limit {
			aside[i] = true
			out.Judgements = append(out.Judgements, SuspectJudgement{Feedback: fb[from[i]], Target: s.Y, Predicted: res.OOF[i]})
		}
	}
	sort.SliceStable(out.Judgements, func(i, j int) bool {
		return math.Abs(out.Judgements[i].Off()) > math.Abs(out.Judgements[j].Off())
	})
	if len(out.Judgements) > maxSuspects {
		out.Judgements = out.Judgements[:maxSuspects]
	}
	// ratings of one photo far apart
	byPhoto := map[int64][]store.Feedback{}
	for _, f := range fb {
		if f.Rating.Valid {
			byPhoto[f.PhotoID] = append(byPhoto[f.PhotoID], f)
		}
	}
	for photo, fs := range byPhoto {
		if len(fs) < 2 {
			continue
		}
		lo, hi := fs[0], fs[0]
		for _, f := range fs {
			if f.Rating.Float64 < lo.Rating.Float64 {
				lo = f
			}
			if f.Rating.Float64 > hi.Rating.Float64 {
				hi = f
			}
		}
		if hi.Rating.Float64-lo.Rating.Float64 >= ConflictPoints {
			out.Conflicts = append(out.Conflicts, FeedbackConflict{PhotoID: photo, A: hi, B: lo})
		}
	}
	sort.Slice(out.Conflicts, func(i, j int) bool {
		di := out.Conflicts[i].A.Rating.Float64 - out.Conflicts[i].B.Rating.Float64
		dj := out.Conflicts[j].A.Rating.Float64 - out.Conflicts[j].B.Rating.Float64
		if di != dj {
			return di > dj
		}
		return out.Conflicts[i].PhotoID < out.Conflicts[j].PhotoID
	})
	conflicting := map[int64]bool{}
	for _, c := range out.Conflicts {
		conflicting[c.A.ID], conflicting[c.B.ID] = true, true
	}
	for i := range samples {
		aside[i] = aside[i] || conflicting[fb[from[i]].ID]
	}
	if len(out.Conflicts) > maxSuspects {
		out.Conflicts = out.Conflicts[:maxSuspects]
	}
	out.Raters, err = checkRaters(samples, from, fb, aside, active, opt)
	return out, err
}

// raterFolds gives each judgement (of the photo photos[i]) a fold, every
// judgement of one photo the same: a model fitted with one person's
// judgement of a photo is never judged on another's judgement of it, which
// it has as good as seen.
func raterFolds(photos []int64, folds int, seed int64) []int {
	place := map[int64]int{}
	for _, p := range photos {
		if _, ok := place[p]; !ok {
			place[p] = len(place)
		}
	}
	folds = max(1, min(folds, len(place)))
	perm := rand.New(rand.NewSource(seed)).Perm(len(place))
	fold := make([]int, len(photos))
	for i, p := range photos {
		fold[i] = perm[place[p]] % folds
	}
	return fold
}

// checkRaters fits, for each rater with enough judgements, one model with
// and one without their judgements on each fold (the folds training uses),
// and compares both on the other raters' held-out judgements. Judgements
// set aside (suspect one by one, or conflicting) take no part: the check
// is of a rater's judgements as a whole, which one slip would sway.
func checkRaters(samples []Sample, from []int, fb []store.Feedback, aside []bool, active []AestheticModel, opt TrainOptions) ([]RaterCheck, error) {
	prior, err := PriorModel(active)
	if err != nil {
		return nil, err
	}
	// judgements set aside count for nothing: not toward a rater's
	// minimum, nor in the count shown
	byRater := map[string]int{}
	usable := 0
	for i, j := range from {
		if !aside[i] {
			byRater[fb[j].Rater]++
			usable++
		}
	}
	if len(byRater) < 2 {
		return nil, nil
	}
	folds := opt.Folds
	if folds <= 1 {
		folds = 5
	}
	fold, _ := sampleFolds(samples, folds, opt.Seed+1)
	var raters []string
	for r, k := range byRater {
		if k >= MinRaterSamples && usable-k >= MinRaterSamples {
			raters = append(raters, r)
		}
	}
	sort.Strings(raters)
	// every other λ of training's: each side still gets a fair pull, in
	// half the fits
	var lambdas []float64
	for i := 0; i < len(Lambdas); i += 2 {
		lambdas = append(lambdas, Lambdas[i])
	}
	var out []RaterCheck
	for _, rater := range raters {
		of := func(i int) bool { return fb[from[i]].Rater == rater }
		// the others' judgements, each predicted by models fitted on the
		// other folds with this rater's judgements and without, for each
		// λ: each side gets its best λ, so neither is held back by a pull
		// toward the prior chosen for the other
		var y, c []float64
		with := make([][]float64, len(lambdas))
		without := make([][]float64, len(lambdas))
		ok := true
		for f := 0; f < folds && ok; f++ {
			var tx, ox [][]float32
			var ty, tc, oy, oc []float64
			for i, s := range samples {
				if fold[i] == f || aside[i] {
					continue
				}
				tx, ty, tc = append(tx, s.X), append(ty, s.Y), append(tc, s.C)
				if !of(i) {
					ox, oy, oc = append(ox, s.X), append(oy, s.Y), append(oc, s.C)
				}
			}
			if len(ox) == 0 {
				ok = false
				break
			}
			var held []int
			for i := range samples {
				if fold[i] == f && !of(i) && !aside[i] {
					held = append(held, i)
					y, c = append(y, samples[i].Y), append(c, samples[i].C)
				}
			}
			for li, lambda := range lambdas {
				ww, wb, err := ml.FitRidgeToward(tx, ty, tc, prior.W, prior.B, lambda)
				if err != nil {
					return nil, err
				}
				ow, obias, err := ml.FitRidgeToward(ox, oy, oc, prior.W, prior.B, lambda)
				if err != nil {
					return nil, err
				}
				for _, i := range held {
					x := samples[i].X
					with[li] = append(with[li], float64(ml.Dot(ww, x))+float64(wb))
					without[li] = append(without[li], float64(ml.Dot(ow, x))+float64(obias))
				}
			}
		}
		if !ok || len(y) == 0 {
			continue
		}
		bw, bo := 0, 0
		for li := range lambdas {
			if wmse(with[li], y, c) < wmse(with[bw], y, c) {
				bw = li
			}
			if wmse(without[li], y, c) < wmse(without[bo], y, c) {
				bo = li
			}
		}
		rc := RaterCheck{Rater: rater, Judgements: byRater[rater], Others: usable - byRater[rater],
			With: wrmse(with[bw], y, c), Without: wrmse(without[bo], y, c)}
		gain, se := pairedGain(with[bw], without[bo], y, c)
		// clearly: a tenth less error, and twice its standard error (a
		// rater with a taste of their own shows far more; small gaps are
		// honest raters' noise)
		rc.Hurts = gain > 2*se && rc.Without < 0.9*rc.With
		out = append(out, rc)
	}
	sort.SliceStable(out, func(i, j int) bool {
		if out[i].Hurts != out[j].Hurts {
			return out[i].Hurts
		}
		return out[i].With-out[i].Without > out[j].With-out[j].Without
	})
	return out, nil
}
