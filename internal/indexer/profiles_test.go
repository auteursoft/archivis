package indexer

import (
	"context"
	"database/sql"
	"fmt"
	"math"
	"math/rand"
	"os"
	"path/filepath"
	"testing"

	"github.com/auteursoft/archivis/internal/imageio"
	"github.com/auteursoft/archivis/internal/ml"
	"github.com/auteursoft/archivis/internal/store"
	"github.com/auteursoft/archivis/internal/vindex"
)

// profileCatalogue is a catalogue of n photos with CLIP embeddings, scored
// by the built-in model, and those embeddings.
func profileCatalogue(t *testing.T, n int) (*store.Store, []store.Photo, [][]float32) {
	t.Helper()
	st, err := store.Open(filepath.Join(t.TempDir(), "p.db"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { st.Close() })
	rng := rand.New(rand.NewSource(11))
	var rs []*store.Result
	var xs [][]float32
	for i := 0; i < n; i++ {
		x := randUnit(rng)
		xs = append(xs, x)
		rs = append(rs, &store.Result{Photo: store.Photo{Path: fmt.Sprintf("/p/%d.jpg", i), Size: 1, MTime: 1,
			Fingerprint: fmt.Sprintf("%032x", 500+i), Version: store.SchemaVersion, Technical: 50, CLIP: vindex.EncodeF16(x)}})
	}
	if err := st.Save(rs); err != nil {
		t.Fatal(err)
	}
	if _, err := SyncAesthetics(st, ml.DefaultAesthetic()); err != nil {
		t.Fatal(err)
	}
	var ps []store.Photo
	for _, r := range rs {
		p, err := st.Photo(r.Photo.ID)
		if err != nil || p == nil {
			t.Fatal(err)
		}
		ps = append(ps, *p)
	}
	return st, ps, xs
}

// flat is a model that rates every photo v.
func flat(t *testing.T, st *store.Store, name string, v float32) *ml.Aesthetic {
	t.Helper()
	a, err := ml.NewAesthetic(name, make([]float32, ml.EmbedDim), v)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := st.AddAestheticModel(store.AestheticModel{ID: a.ID, Name: a.Name, Kind: "imported", Model: a.JSON()}); err != nil {
		t.Fatal(err)
	}
	return a
}

func profileScore(t *testing.T, st *store.Store, photo int64, profile string) (float64, bool) {
	t.Helper()
	sc, err := st.ProfileScores(photo)
	if err != nil {
		t.Fatal(err)
	}
	v, ok := sc[profile]
	return v, ok
}

// A new profile scores every photo as the general taste does, until its
// blend is set: then its scores follow its own blend, and the general
// score and blend stay as they were.
func TestProfileBlendAndScores(t *testing.T) {
	st, ps, _ := profileCatalogue(t, 4)
	p, err := CreateProfile(st, "Photojournalism", "root")
	if err != nil {
		t.Fatal(err)
	}
	for _, ph := range ps {
		if v, ok := profileScore(t, st, ph.ID, p.Name); !ok || math.Abs(v-ph.Aesthetic.Float64) > 1e-9 {
			t.Fatalf("a new profile scores photo %d %v (%v), the general taste %v", ph.ID, v, ok, ph.Aesthetic.Float64)
		}
	}
	blend, err := ProfileAesthetics(st, p.Name)
	if err != nil || len(blend) != 1 || blend[0].ID != ml.DefaultAesthetic().ID || blend[0].Weight != 1 {
		t.Fatalf("a new profile's blend: %+v %v", blend, err)
	}
	eight := flat(t, st, "eight", 8)
	if err := ActivateProfile(st, p.Name, map[string]float64{eight.ID: 1, ml.DefaultAesthetic().ID: 1}); err != nil {
		t.Fatal(err)
	}
	for _, ph := range ps {
		if v, _ := profileScore(t, st, ph.ID, p.Name); math.Abs(v-(ph.Aesthetic.Float64+8)/2) > 1e-6 {
			t.Fatalf("photo %d in the profile: %v, want the mean of %v and 8", ph.ID, v, ph.Aesthetic.Float64)
		}
		now, _ := st.Photo(ph.ID)
		if now.Aesthetic != ph.Aesthetic || now.Overall != ph.Overall {
			t.Fatalf("the general scores of photo %d followed the profile's blend: %+v", ph.ID, now)
		}
	}
	if general, _ := ActiveAesthetics(st); len(general) != 1 || general[0].ID != ml.DefaultAesthetic().ID {
		t.Fatalf("the general blend followed the profile's: %+v", general)
	}
	all, err := ProfileBlends(st)
	if err != nil || len(all) != 1 || all[0].Name != p.Name || len(all[0].Models) != 2 {
		t.Fatalf("every profile's blend: %+v %v", all, err)
	}
	// a blend is refused whole
	legacy := store.AestheticModel{ID: "old-1", Name: "old", Kind: "legacy"}
	if _, err := st.AddAestheticModel(legacy); err != nil {
		t.Fatal(err)
	}
	for name, bad := range map[string]map[string]float64{"scores only": {"old-1": 1}, "nothing": {}, "unknown": {"nope": 1}} {
		if err := ActivateProfile(st, p.Name, bad); err == nil {
			t.Errorf("a blend of %s was set", name)
		}
	}
	if err := ActivateProfile(st, "fashion", map[string]float64{eight.ID: 1}); err == nil {
		t.Error("a blend was set for a profile never added")
	}
	if blend, _ := ProfileAesthetics(st, p.Name); len(blend) != 2 {
		t.Fatalf("a refused blend changed the blend: %+v", blend)
	}
	// "" is the general taste
	if general, err := ProfileAesthetics(st, ""); err != nil || len(general) != 1 {
		t.Fatalf("the general blend by its profile: %+v %v", general, err)
	}
}

// A photo is scored for every profile as it is indexed: by each model of
// any blend once, and blended as each profile blends them.
func TestScoreProfilesAtIndexTime(t *testing.T) {
	builtin := ml.DefaultAesthetic()
	eight, _ := ml.NewAesthetic("eight", make([]float32, ml.EmbedDim), 8)
	two, _ := ml.NewAesthetic("two", make([]float32, ml.EmbedDim), 2)
	general := []AestheticModel{{builtin, 1}}
	profiles := []ProfileBlend{
		{Name: "photojournalism", Models: []AestheticModel{{builtin, 1}, {eight, 3}}},
		{Name: "magazine", Models: []AestheticModel{{two, 1}}},
		{Name: "empty"},
	}
	x := randUnit(rand.New(rand.NewSource(3)))
	scores, blend, by := ScoreProfiles(general, profiles, x)
	b := float64(builtin.Score(x))
	if !blend.Valid || blend.Float64 != b {
		t.Fatalf("the general score: %+v, want %v", blend, b)
	}
	if len(scores) != 3 || scores[builtin.ID] != b || scores[eight.ID] != 8 || scores[two.ID] != 2 {
		t.Fatalf("each model's score: %v", scores)
	}
	if len(by) != 2 || math.Abs(by["photojournalism"]-(b+24)/4) > 1e-9 || by["magazine"] != 2 {
		t.Fatalf("each profile's score: %v", by)
	}
	// with no profile, as before them
	scores, blend, by = ScoreProfiles(general, nil, x)
	if len(scores) != 1 || !blend.Valid || len(by) != 0 {
		t.Fatalf("without profiles: %v %+v %v", scores, blend, by)
	}
	if scores, blend, by = ScoreProfiles(nil, nil, x); scores != nil || blend.Valid || len(by) != 0 {
		t.Fatalf("without models: %v %+v %v", scores, blend, by)
	}
}

// Photos catalogued while no model of a profile's blend had scored them
// get their profile score when the catalogue is next opened.
func TestSyncScoresNewPhotosForProfiles(t *testing.T) {
	st, _, _ := profileCatalogue(t, 2)
	p, err := CreateProfile(st, "Magazine", "root")
	if err != nil {
		t.Fatal(err)
	}
	eight := flat(t, st, "eight", 8)
	if err := ActivateProfile(st, p.Name, map[string]float64{eight.ID: 1}); err != nil {
		t.Fatal(err)
	}
	// saved by something that knew no profile: no score of the profile's model
	r := &store.Result{Photo: store.Photo{Path: "/p/new.jpg", Size: 1, MTime: 1, Fingerprint: fmt.Sprintf("%032x", 999),
		Version: store.SchemaVersion, CLIP: vindex.EncodeF16(randUnit(rand.New(rand.NewSource(5))))}}
	if err := st.Save([]*store.Result{r}); err != nil {
		t.Fatal(err)
	}
	if _, ok := profileScore(t, st, r.Photo.ID, p.Name); ok {
		t.Fatal("scored for the profile before anything scored it")
	}
	if _, err := SyncAesthetics(st, ml.DefaultAesthetic()); err != nil {
		t.Fatal(err)
	}
	if v, ok := profileScore(t, st, r.Photo.ID, p.Name); !ok || v != 8 {
		t.Fatalf("after opening the catalogue: %v %v", v, ok)
	}
}

// A new built-in model takes the earlier one's place in each profile's
// blend, as it does in the general one; the models people trained or
// imported keep their weights.
func TestNewBuiltinTakesOverInProfiles(t *testing.T) {
	st, ps, xs := profileCatalogue(t, 2)
	b := ml.DefaultAesthetic()
	p, err := CreateProfile(st, "Photojournalism", "root")
	if err != nil {
		t.Fatal(err)
	}
	eight := flat(t, st, "eight", 8)
	if err := ActivateProfile(st, p.Name, map[string]float64{b.ID: 2, eight.ID: 1}); err != nil {
		t.Fatal(err)
	}
	own, err := CreateProfile(st, "Own", "root") // a blend without the built-in model
	if err != nil {
		t.Fatal(err)
	}
	if err := ActivateProfile(st, own.Name, map[string]float64{eight.ID: 1}); err != nil {
		t.Fatal(err)
	}
	nb, _ := ml.NewAesthetic(b.Name, append([]float32(nil), b.W...), b.B+1) // a refit built-in model
	if _, err := SyncAesthetics(st, nb); err != nil {
		t.Fatal(err)
	}
	w, _ := st.ProfileWeights(p.Name)
	if len(w) != 2 || w[nb.ID] != 2 || w[eight.ID] != 1 {
		t.Fatalf("the profile's blend after a built-in update: %v", w)
	}
	if w, _ := st.ProfileWeights(own.Name); len(w) != 1 || w[eight.ID] != 1 {
		t.Fatalf("a blend without the built-in model after its update: %v", w)
	}
	want := (2*float64(nb.Score(xs[0])) + 8) / 3
	if v, _ := profileScore(t, st, ps[0].ID, p.Name); math.Abs(v-want) > 1e-4 {
		t.Fatalf("the profile's score after a built-in update: %v, want %v", v, want)
	}
}

// The check is per profile. Photojournalists who agree with each other,
// rating for their profile, are not taken for raters who pull the general
// taste the wrong way, nor the other way round; within the profile, a
// rater who rates against the others is found.
func TestCheckFeedbackPerProfile(t *testing.T) {
	st, ps, xs := profileCatalogue(t, 360)
	p, err := CreateProfile(st, "Photojournalism", "root")
	if err != nil {
		t.Fatal(err)
	}
	rng := rand.New(rand.NewSource(7))
	builtin := ml.DefaultAesthetic()
	taste := randUnit(rng)
	// as real tastes follow what photos show: the photos differ in it
	for i := range xs {
		k := float32(rng.NormFloat64())
		for j := range xs[i] {
			xs[i][j] += 0.5 * k * taste[j]
		}
		xs[i] = ml.Normalize(xs[i])
		if _, err := st.DB.Exec(`UPDATE photo_clip SET clip = ? WHERE photo_id = ?`, vindex.EncodeF16(xs[i]), ps[i].ID); err != nil {
			t.Fatal(err)
		}
	}
	add := func(i int, rater, profile string, sign float64) {
		y := float64(builtin.Score(xs[i])) + sign*3*float64(ml.Dot(taste, xs[i])) + 0.3*rng.NormFloat64()
		f := store.Feedback{PhotoID: ps[i].ID, Rater: rater, Profile: profile, Rating: sql.NullFloat64{Float64: min(max(y, 0), 10), Valid: true}}
		if _, err := st.AddFeedback(f); err != nil {
			t.Fatal(err)
		}
	}
	for i := range ps {
		switch i % 4 {
		case 0:
			add(i, []string{"ann", "bob"}[i/4%2], "", 1) // the household
		case 1:
			add(i, []string{"pat", "pia"}[i/4%2], p.Name, -1) // the photojournalists like what it does not
		case 2:
			add(i, "pat", p.Name, -1)
		case 3:
			if i%8 == 3 {
				add(i, "odd", p.Name, 1) // rates for the profile, against the photojournalists
			} else {
				add(i, "pia", p.Name, -1)
			}
		}
	}
	check := func(profile string) *FeedbackCheck {
		t.Helper()
		fb, embs, err := st.LatestProfileFeedback(profile, "")
		if err != nil {
			t.Fatal(err)
		}
		blend, err := ProfileAesthetics(st, profile)
		if err != nil {
			t.Fatal(err)
		}
		c, err := CheckFeedback(fb, embs, blend, TrainOptions{})
		if err != nil {
			t.Fatal(err)
		}
		for _, r := range c.Raters {
			t.Logf("%q %s: %d judgements, others' error %.2f with, %.2f without", profile, r.Rater, r.Judgements, r.With, r.Without)
		}
		return c
	}
	general := check("")
	if general.Samples != 90 {
		t.Fatalf("the general check took %d judgements, not the household's 90", general.Samples)
	}
	for _, r := range general.Raters {
		if r.Hurts || (r.Rater != "ann" && r.Rater != "bob") {
			t.Fatalf("the general check: %+v", general.Raters)
		}
	}
	in := check(p.Name)
	if in.Samples != 270 {
		t.Fatalf("the profile's check took %d judgements, not its 270", in.Samples)
	}
	hurts := map[string]bool{}
	for _, r := range in.Raters {
		hurts[r.Rater] = r.LeaveOut()
	}
	if len(in.Raters) != 3 || !hurts["odd"] || hurts["pat"] || hurts["pia"] {
		t.Fatalf("the profile's check: %+v", in.Raters)
	}
}

// A byte-identical copy of a catalogued photo is not analysed again: it
// takes the photo's scores, and with them its score in every profile.
func TestCopyKeepsProfileScores(t *testing.T) {
	d, err := imageio.Load("../imageio/testdata/astronaut.jpg", 0)
	if err != nil {
		t.Fatal(err)
	}
	src, err := imageio.EncodeJPEG(imageio.Resize(d.Img, 600, 600, imageio.Bicubic), 90)
	if err != nil {
		t.Fatal(err)
	}
	root := t.TempDir()
	a := filepath.Join(root, "a.jpg")
	os.WriteFile(a, src, 0o644)
	st, err := store.Open(filepath.Join(t.TempDir(), "c.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer st.Close()
	layout := Layout{Dir: t.TempDir()}
	run := func() *Indexer {
		ix := New(Config{Roots: []string{root}, Workers: 1}, st, &Engines{}, layout)
		if err := ix.Run(context.Background()); err != nil {
			t.Fatal(err)
		}
		return ix
	}
	run()
	p, err := st.AddProfile("Photojournalism", "root")
	if err != nil {
		t.Fatal(err)
	}
	var aid, cid int64
	st.DB.QueryRow(`SELECT id FROM photos WHERE path = ?`, a).Scan(&aid)
	if _, err := st.DB.Exec(`INSERT INTO profile_scores (photo_id, profile, score) VALUES (?, ?, 7.25)`, aid, p.Name); err != nil {
		t.Fatal(err)
	}
	cp := filepath.Join(root, "a-copy.jpg")
	os.WriteFile(cp, src, 0o644)
	if ix := run(); ix.Stats.Copied.Load() != 1 {
		t.Fatalf("identical copy not recognised (%d copies)", ix.Stats.Copied.Load())
	}
	st.DB.QueryRow(`SELECT id FROM photos WHERE path = ?`, cp).Scan(&cid)
	if v, ok := profileScore(t, st, cid, p.Name); !ok || v != 7.25 {
		t.Fatalf("the copy's score in the profile: %v %v", v, ok)
	}
}
