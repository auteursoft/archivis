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
