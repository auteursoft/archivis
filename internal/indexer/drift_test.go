package indexer

import (
	"database/sql"
	"math/rand"
	"testing"

	"github.com/auteursoft/archivis/internal/ml"
	"github.com/auteursoft/archivis/internal/store"
	"github.com/auteursoft/archivis/internal/vindex"
)

// driftFeedback is judgements by raters who share a taste beyond the
// built-in model, one who rates the opposite way, a few slips, and a photo
// two raters rated far apart.
func driftFeedback(t *testing.T) ([]store.Feedback, [][]byte, []AestheticModel) {
	t.Helper()
	rng := rand.New(rand.NewSource(7))
	builtin := ml.DefaultAesthetic()
	active := []AestheticModel{{builtin, 1}}
	taste := randUnit(rng)
	// photos differ a good deal in what the taste is about (as real tastes
	// follow what photos show), so a model can learn it
	photoOf := func() []float32 {
		x := randUnit(rng)
		t := float32(rng.NormFloat64())
		for j := range x {
			x[j] += 0.5 * t * taste[j]
		}
		return ml.Normalize(x)
	}
	var fb []store.Feedback
	var embs [][]byte
	id := int64(0)
	add := func(rater string, photo int64, x []float32, y float64) {
		id++
		y = min(max(y, 0), 10)
		fb = append(fb, store.Feedback{ID: id, PhotoID: photo, Rater: rater, Rating: sql.NullFloat64{Float64: y, Valid: true}})
		embs = append(embs, vindex.EncodeF16(x))
	}
	photo := int64(0)
	for _, r := range []string{"ann", "bob", "cy"} {
		for i := 0; i < 90; i++ {
			photo++
			x := photoOf()
			add(r, photo, x, float64(builtin.Score(x))+3*float64(ml.Dot(taste, x))+0.3*rng.NormFloat64())
		}
	}
	for i := 0; i < 90; i++ { // zed likes what the others don't
		photo++
		x := photoOf()
		add("zed", photo, x, float64(builtin.Score(x))-3*float64(ml.Dot(taste, x))+0.3*rng.NormFloat64())
	}
	// slips: ann gives a 10 and a 0 to ordinary photos
	for _, y := range []float64{10, 0} {
		photo++
		x := photoOf()
		for s := float64(builtin.Score(x)) + 3*float64(ml.Dot(taste, x)); s < 4 || s > 6; s = float64(builtin.Score(x)) + 3*float64(ml.Dot(taste, x)) {
			x = photoOf()
		}
		add("ann", photo, x, y)
	}
	// one photo, two raters far apart
	photo++
	x := photoOf()
	add("bob", photo, x, 9)
	add("cy", photo, x, 2)
	return fb, embs, active
}

// The slips are found, and few honest judgements with them; the rater who
// rates the opposite way is found to hurt predictions of the others, and
// the others are not; the photo rated far apart is listed.
func TestCheckFeedback(t *testing.T) {
	fb, embs, active := driftFeedback(t)
	c, err := CheckFeedback(fb, embs, active, TrainOptions{})
	if err != nil {
		t.Fatal(err)
	}
	t.Logf("%d samples, held-out error %.2f; %d suspect judgements, %d conflicts", c.Samples, c.RMSE, len(c.Judgements), len(c.Conflicts))
	slips := 0
	for _, j := range c.Judgements {
		if j.Feedback.Rater == "ann" && (j.Target == 10 || j.Target == 0) {
			slips++
		}
	}
	if slips != 2 {
		t.Fatalf("found %d of the 2 slips: %+v", slips, c.Judgements)
	}
	if len(c.Judgements) > 20 {
		t.Fatalf("%d judgements flagged: too many honest ones", len(c.Judgements))
	}
	hurts := map[string]bool{}
	for _, r := range c.Raters {
		t.Logf("%s: %d judgements, others' error %.2f with, %.2f without", r.Rater, r.Judgements, r.With, r.Without)
		hurts[r.Rater] = r.Hurts
	}
	if len(c.Raters) != 4 || !hurts["zed"] || hurts["ann"] || hurts["bob"] || hurts["cy"] {
		t.Fatalf("raters: %+v", c.Raters)
	}
	if c.Raters[0].Rater != "zed" {
		t.Fatalf("the rater who hurts is not first: %+v", c.Raters)
	}
	if len(c.Conflicts) != 1 || c.Conflicts[0].A.Rating.Float64 != 9 || c.Conflicts[0].B.Rating.Float64 != 2 {
		t.Fatalf("conflicts: %+v", c.Conflicts)
	}
	// once zed and the slips are left out, nothing much remains
	var keep []store.Feedback
	var keepE [][]byte
	for i, f := range fb {
		if f.Rater == "zed" || (f.Rater == "ann" && (f.Rating.Float64 == 10 || f.Rating.Float64 == 0)) {
			continue
		}
		keep, keepE = append(keep, f), append(keepE, embs[i])
	}
	c2, err := CheckFeedback(keep, keepE, active, TrainOptions{})
	if err != nil {
		t.Fatal(err)
	}
	for _, r := range c2.Raters {
		if r.Hurts {
			t.Fatalf("after leaving them out, %s hurts: %+v", r.Rater, c2.Raters)
		}
	}
	if c2.RMSE >= c.RMSE {
		t.Fatalf("held-out error did not improve: %.3f -> %.3f", c.RMSE, c2.RMSE)
	}
}

// A rater who agrees with the others but slipped several times is not
// taken for one with a taste of their own: the slips are set aside from
// the raters' check, in what models are fitted to as in what they are
// judged on.
func TestCheckFeedbackSlipsAreNotATaste(t *testing.T) {
	fb, embs, active := driftFeedback(t)
	// zed out; ann slips on eight more photos
	var keep []store.Feedback
	var keepE [][]byte
	for i, f := range fb {
		if f.Rater != "zed" {
			keep, keepE = append(keep, f), append(keepE, embs[i])
		}
	}
	rng := rand.New(rand.NewSource(11))
	b := ml.DefaultAesthetic()
	for i := 0; i < 8; i++ {
		x := randUnit(rng)
		y := 10.0
		if float64(b.Score(x)) > 5 {
			y = 0
		}
		keep = append(keep, store.Feedback{ID: int64(10000 + i), PhotoID: int64(10000 + i), Rater: "ann", Rating: sql.NullFloat64{Float64: y, Valid: true}})
		keepE = append(keepE, vindex.EncodeF16(x))
	}
	c, err := CheckFeedback(keep, keepE, active, TrainOptions{})
	if err != nil {
		t.Fatal(err)
	}
	for _, r := range c.Raters {
		t.Logf("%s: %.2f with, %.2f without", r.Rater, r.With, r.Without)
		if r.Hurts {
			t.Fatalf("%s is taken for a taste of their own: %+v", r.Rater, c.Raters)
		}
	}
}

// Every judgement of one photo is in one fold: a model fitted with one
// person's judgement of a photo is never judged on another person's
// judgement of that same photo, which it has as good as seen.
func TestRaterFoldsKeepAPhotoTogether(t *testing.T) {
	var photos []int64
	for p := int64(1); p <= 60; p++ {
		for r := int64(0); r <= p%3; r++ { // one to three people judged each
			photos = append(photos, p)
		}
	}
	fold := raterFolds(photos, 5, 1)
	of := map[int64]int{}
	count := make([]int, 5)
	for i, p := range photos {
		if f, ok := of[p]; ok && f != fold[i] {
			t.Fatalf("photo %d is in folds %d and %d", p, f, fold[i])
		}
		of[p] = fold[i]
		count[fold[i]]++
	}
	for f, c := range count {
		if c == 0 {
			t.Fatalf("fold %d is empty: %v", f, count)
		}
	}
}

// A rater is checked only with enough judgements left once those set aside
// (suspect, or conflicting with another rater's) are out, and the count
// shown is of those.
func TestCheckRatersCountsWhatIsLeft(t *testing.T) {
	fb, embs, active := driftFeedback(t)
	// dee judges six photos bob judged too, five of them far from bob
	n := len(fb)
	for i := 0; i < 6; i++ {
		f := fb[90+i] // bob's
		y := 10.0     // far from bob's (ConflictPoints or more apart), but the last
		if f.Rating.Float64 >= 5 {
			y = 0
		}
		if i == 5 {
			y = f.Rating.Float64
		}
		fb = append(fb, store.Feedback{ID: int64(n + i + 1), PhotoID: f.PhotoID, Rater: "dee", Rating: sql.NullFloat64{Float64: y, Valid: true}})
		embs = append(embs, embs[90+i])
	}
	c, err := CheckFeedback(fb, embs, active, TrainOptions{})
	if err != nil {
		t.Fatal(err)
	}
	for _, r := range c.Raters {
		if r.Rater == "dee" {
			t.Fatalf("dee, with %d judgements left, was checked: %+v", r.Judgements, r)
		}
		if r.Rater == "bob" && r.Judgements >= 91 {
			t.Fatalf("bob's count includes judgements set aside: %d", r.Judgements)
		}
	}
}

// A rater is checked only against enough of the others' judgements left
// once those set aside are out: with one other rater, four of whose six
// judgements are left (two in conflict), ann is not checked.
func TestCheckRatersNeedsOthersLeft(t *testing.T) {
	fb, embs, active := driftFeedback(t)
	var keep []store.Feedback
	var keepE [][]byte
	for i, f := range fb {
		if f.Rater == "ann" {
			keep, keepE = append(keep, f), append(keepE, embs[i])
		}
	}
	for i := 0; i < 6; i++ {
		f := keep[i]
		y := f.Rating.Float64 // as ann, but the first two far from ann's
		if i < 2 {
			y = 10
			if f.Rating.Float64 >= 5 {
				y = 0
			}
		}
		keep = append(keep, store.Feedback{ID: int64(1000 + i), PhotoID: f.PhotoID, Rater: "dee", Rating: sql.NullFloat64{Float64: y, Valid: true}})
		keepE = append(keepE, keepE[i])
	}
	c, err := CheckFeedback(keep, keepE, active, TrainOptions{})
	if err != nil {
		t.Fatal(err)
	}
	if len(c.Raters) != 0 {
		t.Fatalf("checked against judgements set aside: %+v", c.Raters)
	}
}

// With an owner's 300 judgements and a guest's 30 of another taste, "the
// others" for the owner is the guest alone: the owner's judgements make a
// model worse at the guest's, but leaving out most of what there is, for
// a tenth as much, is not offered. Tastes differ, and that is all the
// check says. The guest, the few, may be left out.
func TestCheckRatersDoesNotOfferTheMajority(t *testing.T) {
	rng := rand.New(rand.NewSource(5))
	builtin := ml.DefaultAesthetic()
	active := []AestheticModel{{builtin, 1}}
	taste := randUnit(rng)
	var fb []store.Feedback
	var embs [][]byte
	add := func(rater string, sign float64) {
		x := randUnit(rng)
		t := float32(rng.NormFloat64())
		for j := range x {
			x[j] += 0.5 * t * taste[j]
		}
		x = ml.Normalize(x)
		y := float64(builtin.Score(x)) + sign*3*float64(ml.Dot(taste, x)) + 0.3*rng.NormFloat64()
		id := int64(len(fb) + 1)
		fb = append(fb, store.Feedback{ID: id, PhotoID: id, Rater: rater, Rating: sql.NullFloat64{Float64: min(max(y, 0), 10), Valid: true}})
		embs = append(embs, vindex.EncodeF16(x))
	}
	for range 300 {
		add("owner", 1)
	}
	for range 30 {
		add("guest", -1)
	}
	c, err := CheckFeedback(fb, embs, active, TrainOptions{})
	if err != nil {
		t.Fatal(err)
	}
	by := map[string]RaterCheck{}
	for _, r := range c.Raters {
		t.Logf("%s: %d judgements, the others %d; others' error %.2f with, %.2f without; hurts %v", r.Rater, r.Judgements, r.Others, r.With, r.Without, r.Hurts)
		by[r.Rater] = r
	}
	owner, guest := by["owner"], by["guest"]
	if owner.Rater == "" || guest.Rater == "" {
		t.Fatalf("raters checked: %+v", c.Raters)
	}
	if !owner.Hurts {
		t.Fatalf("the statistics changed: the owner's judgements no longer make the guest's predictions worse: %+v", owner)
	}
	if owner.Others != guest.Judgements || guest.Others != owner.Judgements || owner.Others >= owner.Judgements {
		t.Fatalf("the others' judgements: owner %+v, guest %+v", owner, guest)
	}
	if owner.LeaveOut() {
		t.Fatalf("leaving out the owner's %d judgements is offered, for the guest's %d", owner.Judgements, owner.Others)
	}
	if guest.Hurts && !guest.LeaveOut() {
		t.Fatalf("the guest's few judgements hurt, and leaving them out is not offered: %+v", guest)
	}
}

// Leaving a rater out is offered only when the others together have more
// judgements than the rater.
func TestRaterLeaveOut(t *testing.T) {
	for _, c := range []struct {
		r    RaterCheck
		want bool
	}{
		{RaterCheck{Judgements: 30, Others: 300, Hurts: true}, true},
		{RaterCheck{Judgements: 300, Others: 30, Hurts: true}, false},
		{RaterCheck{Judgements: 50, Others: 50, Hurts: true}, false}, // even: neither is "the others"
		{RaterCheck{Judgements: 30, Others: 300}, false},
	} {
		if got := c.r.LeaveOut(); got != c.want {
			t.Errorf("%d judgements, the others %d, hurts %v: offered %v", c.r.Judgements, c.r.Others, c.r.Hurts, got)
		}
	}
}
