package indexer

import (
	"database/sql"
	"errors"
	"fmt"
	"math"
	"math/rand"
	"path/filepath"
	"strings"
	"testing"

	"github.com/auteursoft/archivis/internal/ml"
	"github.com/auteursoft/archivis/internal/store"
	"github.com/auteursoft/archivis/internal/vindex"
)

// tasteCatalogue is a catalogue of n photos that differ in something
// people have a taste for, scored by the built-in model, with the profile
// Photojournalism. The household rate for the general taste and like it;
// the photojournalists pat and pia rate for the profile and like its
// opposite. It returns each photo's share of it.
func tasteCatalogue(t *testing.T, n int) (*store.Store, []store.Photo, []float64) {
	t.Helper()
	st, err := store.Open(filepath.Join(t.TempDir(), "t.db"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { st.Close() })
	rng := rand.New(rand.NewSource(5))
	builtin := ml.DefaultAesthetic()
	taste := randUnit(rng)
	var rs []*store.Result
	var xs [][]float32
	for i := 0; i < n; i++ {
		x := randUnit(rng)
		k := float32(rng.NormFloat64())
		for j := range x {
			x[j] += 0.5 * k * taste[j]
		}
		x = ml.Normalize(x)
		xs = append(xs, x)
		rs = append(rs, &store.Result{Photo: store.Photo{Path: fmt.Sprintf("/t/%d.jpg", i), Size: 1, MTime: 1,
			Fingerprint: fmt.Sprintf("%032x", 900+i), Version: store.SchemaVersion, Technical: 50, CLIP: vindex.EncodeF16(x)}})
	}
	if err := st.Save(rs); err != nil {
		t.Fatal(err)
	}
	if _, err := SyncAesthetics(st, builtin); err != nil {
		t.Fatal(err)
	}
	if _, err := CreateProfile(st, "Photojournalism", "root"); err != nil {
		t.Fatal(err)
	}
	var ps []store.Photo
	var like []float64
	for i, r := range rs {
		p, err := st.Photo(r.Photo.ID)
		if err != nil || p == nil {
			t.Fatal(err)
		}
		ps = append(ps, *p)
		// what the stored (half-precision) embedding shows of it
		x := vindex.DecodeF16(vindex.EncodeF16(xs[i]))
		l := float64(ml.Dot(taste, x))
		like = append(like, l)
		rater, profile, sign := []string{"ann", "bob"}[i/2%2], "", 1.0
		if i%2 == 1 {
			rater, profile, sign = []string{"pat", "pia"}[i/2%2], "photojournalism", -1.0
		}
		y := float64(builtin.Score(x)) + sign*3*l + 0.3*rng.NormFloat64()
		if _, err := st.AddFeedback(store.Feedback{PhotoID: p.ID, Rater: rater, Profile: profile,
			Rating: sql.NullFloat64{Float64: min(max(y, 0), 10), Valid: true}}); err != nil {
			t.Fatal(err)
		}
	}
	return st, ps, like
}

// Training for a profile fits a model to the judgements given for that
// profile and no others, tests it on judgements held out from fitting
// against the profile's own blend, and adds it to that blend: the
// profile's score of every photo follows, and the general taste's blend
// and scores stay as they were.
func TestTrainProfile(t *testing.T) {
	st, ps, like := tasteCatalogue(t, 400)
	generalBlend, err := ActiveAesthetics(st)
	if err != nil {
		t.Fatal(err)
	}
	res, err := TrainProfile(st, "photojournalism", "", TrainOptions{})
	if err != nil {
		t.Fatal(err)
	}
	t.Logf("profile: %d judgements, error %.2f -> %.2f, mix %.1f", res.Samples, res.PriorRMSE, res.RMSE, res.Mix)
	if res.Samples != 200 {
		t.Fatalf("trained on %d judgements, not the profile's 200", res.Samples)
	}
	if !res.Better || res.RMSE >= res.PriorRMSE {
		t.Fatalf("the photojournalists' taste was not learnt: %+v", res)
	}
	if res.Model.Name != "photojournalism" || res.Parent != DescribeBlend(generalBlend) {
		t.Fatalf("model %q from %q", res.Model.Name, res.Parent)
	}
	// nothing is stored by training
	if ms, _ := st.AestheticModels(); len(ms) != 1 {
		t.Fatalf("%d models before saving", len(ms))
	}
	if err := SaveTrainedFor(st, "photojournalism", res, true); err != nil {
		t.Fatal(err)
	}
	// in the profile's blend, with the weights proposed
	w, err := st.ProfileWeights("photojournalism")
	if err != nil {
		t.Fatal(err)
	}
	if len(w) != len(res.Weights) || w[res.Model.ID] <= 0 {
		t.Fatalf("the profile's blend %v, want %v", w, res.Weights)
	}
	for id, v := range res.Weights {
		if math.Abs(w[id]-v) > 1e-9 {
			t.Fatalf("the profile's blend %v, want %v", w, res.Weights)
		}
	}
	// the general blend and scores are as they were
	after, err := ActiveAesthetics(st)
	if err != nil || len(after) != 1 || after[0].ID != generalBlend[0].ID {
		t.Fatalf("the general blend changed: %v %v", after, err)
	}
	follows := 0
	for i, p := range ps {
		now, err := st.Photo(p.ID)
		if err != nil || now.Aesthetic != p.Aesthetic {
			t.Fatalf("photo %d: general score %v -> %v (%v)", p.ID, p.Aesthetic, now.Aesthetic, err)
		}
		v, ok := profileScore(t, st, p.ID, "photojournalism")
		if !ok {
			t.Fatalf("photo %d has no profile score", p.ID)
		}
		// the photojournalists like less of it: the profile's score moves the other way
		if d := v - p.Aesthetic.Float64; (d < 0) == (like[i] > 0) {
			follows++
		}
	}
	if follows < len(ps)*9/10 {
		t.Fatalf("the profile's scores follow its raters for %d of %d photos", follows, len(ps))
	}
	// the model says what it was trained for
	ms, err := st.AestheticModels()
	if err != nil {
		t.Fatal(err)
	}
	found := false
	for _, m := range ms {
		if m.ID == res.Model.ID {
			found = true
			if note := MetricsNote(m.Metrics); !strings.Contains(note, "trained on 200 judgements") || !strings.Contains(note, "profile photojournalism") {
				t.Fatalf("note: %q", note)
			}
			if m.Active {
				t.Fatal("the profile's model joined the general blend")
			}
		}
	}
	if !found {
		t.Fatal("the model was not saved")
	}

	// the general taste trains on its own judgements, as before
	gen, err := TrainProfile(st, "", "", TrainOptions{})
	if err != nil {
		t.Fatal(err)
	}
	if gen.Samples != 200 || gen.Model.Name != "user" || !gen.Better {
		t.Fatalf("general: %d judgements, model %q, better %v", gen.Samples, gen.Model.Name, gen.Better)
	}
	if err := SaveTrainedFor(st, "", gen, true); err != nil {
		t.Fatal(err)
	}
	joined := false
	after, _ = ActiveAesthetics(st)
	for _, m := range after {
		joined = joined || m.ID == gen.Model.ID
	}
	if !joined {
		t.Fatalf("the general blend after training: %v", after)
	}
	if note := MetricsNote(func() string {
		ms, _ := st.AestheticModels()
		for _, m := range ms {
			if m.ID == gen.Model.ID {
				return m.Metrics
			}
		}
		return ""
	}()); !strings.Contains(note, "trained on 200 judgements") || strings.Contains(note, "profile") {
		t.Fatalf("general note: %q", note)
	}
	// and the profile's blend is not the general one's to change
	if w2, _ := st.ProfileWeights("photojournalism"); len(w2) != len(w) || w2[gen.Model.ID] != 0 {
		t.Fatalf("the profile's blend after general training: %v", w2)
	}
}

// One rater's model for a profile is named after both; a model that is
// saved without joining leaves the profile's blend and scores alone; a
// profile there is none of is refused.
func TestTrainProfileRaterAndSaveOnly(t *testing.T) {
	st, ps, _ := tasteCatalogue(t, 200)
	res, err := TrainProfile(st, "photojournalism", "pat", TrainOptions{})
	if err != nil {
		t.Fatal(err)
	}
	if res.Samples != 50 || res.Model.Name != "photojournalism-pat" {
		t.Fatalf("pat's model: %d judgements, %q", res.Samples, res.Model.Name)
	}
	if named, err := TrainProfile(st, "photojournalism", "pat", TrainOptions{Name: "Desk"}); err != nil || named.Model.Name != "desk" {
		t.Fatalf("a named model: %v %v", named, err)
	}
	if r, err := TrainProfile(st, "", "ann", TrainOptions{}); err != nil || r.Model.Name != "ann" || r.Samples != 50 {
		t.Fatalf("ann's general model: %+v %v", r, err)
	}
	before, _ := st.ProfileWeights("photojournalism")
	score, _ := profileScore(t, st, ps[0].ID, "photojournalism")
	if err := SaveTrainedFor(st, "photojournalism", res, false); err != nil {
		t.Fatal(err)
	}
	after, _ := st.ProfileWeights("photojournalism")
	if len(after) != len(before) || after[res.Model.ID] != 0 {
		t.Fatalf("saved only, but the blend is %v", after)
	}
	if now, _ := profileScore(t, st, ps[0].ID, "photojournalism"); now != score {
		t.Fatalf("saved only, but the score went %v -> %v", score, now)
	}
	if ms, _ := st.AestheticModels(); len(ms) != 2 {
		t.Fatalf("%d models", len(ms))
	}
	if _, err := TrainProfile(st, "fashion", "", TrainOptions{}); !errors.Is(err, store.ErrNoProfile) {
		t.Fatalf("a profile there is none of: %v", err)
	}
	if err := SaveTrainedFor(st, "fashion", res, true); !errors.Is(err, store.ErrNoProfile) {
		t.Fatalf("saving for a profile there is none of: %v", err)
	}
	// nor is a model saved as trained for it, joined or not
	desk, err := TrainProfile(st, "photojournalism", "pat", TrainOptions{Name: "Desk"})
	if err != nil {
		t.Fatal(err)
	}
	if err := SaveTrainedFor(st, "fashion", desk, false); !errors.Is(err, store.ErrNoProfile) {
		t.Fatalf("saving, unjoined, for a profile there is none of: %v", err)
	}
	if ms, _ := st.AestheticModels(); len(ms) != 2 {
		t.Fatalf("%d models after a refused save", len(ms))
	}
	// too few judgements for the profile, however many the general taste has
	st2, _, _ := tasteCatalogue(t, 30)
	if _, err := TrainProfile(st2, "photojournalism", "", TrainOptions{}); err == nil || !strings.Contains(err.Error(), "15 judgements") {
		t.Fatalf("15 judgements: %v", err)
	}
}
