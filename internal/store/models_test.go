package store

import (
	"database/sql"
	"testing"
)

// Leaving a judgement out takes its rater's every judgement of that photo
// out of training, kept on record; a rater can be left out whole; both
// come back.
func TestFeedbackExclusions(t *testing.T) {
	st, ps := flagFixture(t, 2)
	for _, p := range ps {
		st.DB.Exec(`INSERT INTO photo_clip (photo_id, clip) VALUES (?, ?)`, p.ID, make([]byte, 1024))
	}
	add := func(photo int64, rater string, rating float64) int64 {
		id, err := st.AddFeedback(Feedback{PhotoID: photo, Rater: rater, Rating: sql.NullFloat64{Float64: rating, Valid: true}})
		if err != nil {
			t.Fatal(err)
		}
		return id
	}
	early := add(ps[0].ID, "ann", 2)
	late := add(ps[0].ID, "ann", 9) // ann changed her mind
	add(ps[1].ID, "ann", 5)
	add(ps[0].ID, "bob", 6)
	count := func() int {
		fb, _, err := st.LatestFeedback("")
		if err != nil {
			t.Fatal(err)
		}
		return len(fb)
	}
	if count() != 3 {
		t.Fatalf("%d judgements", count())
	}
	if n, err := st.ExcludeFeedback([]int64{late}, "root"); err != nil || n != 1 {
		t.Fatalf("excluded %d: %v", n, err)
	}
	// her earlier rating of that photo does not come back in its place
	fb, _, _ := st.LatestFeedback("ann")
	if len(fb) != 1 || fb[0].PhotoID != ps[1].ID {
		t.Fatalf("ann's judgements in training: %+v", fb)
	}
	ex, err := st.ExcludedFeedback(10)
	if err != nil || len(ex) != 1 || ex[0].ID != late || ex[0].ExcludedBy != "root" || ex[0].ExcludedAt == 0 {
		t.Fatalf("excluded: %+v %v", ex, err)
	}
	if sum, _ := st.FeedbackSummary(); sum.Excluded != 1 || sum.LastAt == 0 {
		t.Fatalf("summary: %+v", sum)
	}
	if n, _ := st.IncludeFeedback([]int64{early}); n != 1 || count() != 3 {
		t.Fatalf("taken back: %d, %d in training", n, count())
	}
	// a rater whole
	if err := st.ExcludeRater("bob", "root"); err != nil {
		t.Fatal(err)
	}
	if count() != 2 {
		t.Fatalf("without bob: %d", count())
	}
	if rs, _ := st.ExcludedRaters(); len(rs) != 1 || rs[0].Rater != "bob" || rs[0].By != "root" {
		t.Fatalf("raters: %+v", rs)
	}
	if sum, _ := st.FeedbackSummary(); !sum.Raters[1].Excluded || sum.Raters[0].Excluded {
		t.Fatalf("summary raters: %+v", sum.Raters)
	}
	st.IncludeRater("bob")
	if count() != 3 {
		t.Fatalf("bob back: %d", count())
	}
	// a new judgement after one was left out counts
	st.ExcludeFeedback([]int64{late}, "root")
	add(ps[0].ID, "ann", 7)
	if count() != 3 {
		t.Fatalf("a new judgement: %d", count())
	}
}

// A face is kept only as the person it is named; settings for matching
// are checked.
func TestKeepLabelAndMatchSettings(t *testing.T) {
	st, _ := flagFixture(t, 0)
	r := &Result{Photo: Photo{Path: "/k.jpg", Size: 1, MTime: 1, Fingerprint: "k", Version: SchemaVersion, FaceCount: 1},
		Faces: []Face{{X1: .1, Y1: .1, X2: .3, Y2: .4, Score: .9, Embedding: make([]byte, 1024)}}}
	if err := st.Save([]*Result{r}); err != nil {
		t.Fatal(err)
	}
	f := r.Faces[0].ID
	ada, _ := st.LabelFaces("Ada", []int64{f})
	bob, _ := st.EnsurePerson("Bob")
	st.KeepLabel(f, bob, "root") // not named Bob: nothing
	if kept, _ := st.KeptLabels(); len(kept) != 0 {
		t.Fatalf("kept as someone it is not named: %v", kept)
	}
	if err := st.KeepLabel(f, ada, "root"); err != nil {
		t.Fatal(err)
	}
	if kept, _ := st.KeptLabels(); kept[f] != ada {
		t.Fatalf("kept: %v", kept)
	}
	v := st.GetSettings()
	for name, bad := range map[string]string{"match_threshold": "29", "match_margin": "31"} {
		if err := v.Set(name, bad); err == nil {
			t.Errorf("%s = %s accepted", name, bad)
		}
	}
	if err := v.Set("match_threshold", "55"); err != nil || v.MatchThreshold != 55 || v.Get("match_threshold") != "55" {
		t.Fatalf("%v %+v", err, v)
	}
}

// A face's name is taken off, or changed, only while it is named as the
// caller saw it.
func TestRelabelFaceOnlyAsSeen(t *testing.T) {
	st, _ := flagFixture(t, 0)
	r := &Result{Photo: Photo{Path: "/r.jpg", Size: 1, MTime: 1, Fingerprint: "r", Version: SchemaVersion, FaceCount: 1},
		Faces: []Face{{X1: .1, Y1: .1, X2: .3, Y2: .4, Score: .9, Embedding: make([]byte, 1024)}}}
	if err := st.Save([]*Result{r}); err != nil {
		t.Fatal(err)
	}
	f := r.Faces[0].ID
	ada, _ := st.LabelFaces("Ada", []int64{f})
	bob, _ := st.EnsurePerson("Bob")
	cy, _ := st.EnsurePerson("Cy")
	named := func() int64 {
		fs, err := st.FacesByID([]int64{f})
		if err != nil || len(fs) != 1 {
			t.Fatal(fs, err)
		}
		return fs[0].PersonID.Int64
	}
	for _, to := range []int64{0, cy} { // seen as Bob, which it is not
		if ok, err := st.RelabelFace(f, bob, to); err != nil || ok || named() != ada {
			t.Fatalf("to %d, seen as someone else: %v %v, named %d", to, ok, err, named())
		}
	}
	if ok, err := st.RelabelFace(f, ada, bob); err != nil || !ok || named() != bob {
		t.Fatalf("renamed: %v %v, named %d", ok, err, named())
	}
	if fs, _ := st.FacesByID([]int64{f}); fs[0].PersonSource.String != "manual" {
		t.Fatalf("a name given by hand: %+v", fs[0])
	}
	if ok, err := st.RelabelFace(f, bob, 0); err != nil || !ok || named() != 0 {
		t.Fatalf("name off: %v %v, named %d", ok, err, named())
	}
}

// A rater left out of the shared model can still have a model of their
// own: asked for by name, their judgements are returned (but not those
// left out one by one).
func TestExcludedRaterCanTrainTheirOwn(t *testing.T) {
	st, ps := flagFixture(t, 3)
	for _, p := range ps {
		st.DB.Exec(`INSERT INTO photo_clip (photo_id, clip) VALUES (?, ?)`, p.ID, make([]byte, 1024))
	}
	var zed []int64
	for _, p := range ps {
		for _, rater := range []string{"ann", "zed"} {
			id, err := st.AddFeedback(Feedback{PhotoID: p.ID, Rater: rater, Rating: sql.NullFloat64{Float64: 5, Valid: true}})
			if err != nil {
				t.Fatal(err)
			}
			if rater == "zed" {
				zed = append(zed, id)
			}
		}
	}
	if err := st.ExcludeRater("zed", "root"); err != nil {
		t.Fatal(err)
	}
	if _, err := st.ExcludeFeedback(zed[:1], "root"); err != nil {
		t.Fatal(err)
	}
	all, _, err := st.LatestFeedback("")
	if err != nil {
		t.Fatal(err)
	}
	for _, f := range all {
		if f.Rater == "zed" {
			t.Fatalf("a rater left out is in everyone's training: %+v", f)
		}
	}
	if len(all) != 3 {
		t.Fatalf("everyone's: %d judgements", len(all))
	}
	own, embs, err := st.LatestFeedback("zed")
	if err != nil {
		t.Fatal(err)
	}
	if len(own) != 2 || len(embs) != 2 {
		t.Fatalf("zed's own model has %d judgements to train on, not the 2 not left out one by one", len(own))
	}
	for _, f := range own {
		if f.Rater != "zed" || f.ID == zed[0] {
			t.Fatalf("zed's own: %+v", f)
		}
	}
}
