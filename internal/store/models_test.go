package store

import (
	"database/sql"
	"errors"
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
	f, at := r.Faces[0].ID, r.Faces[0].Place("r") // where it is, as the caller saw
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
		if ok, err := st.RelabelFace(f, bob, to, at); err != nil || ok || named() != ada {
			t.Fatalf("to %d, seen as someone else: %v %v, named %d", to, ok, err, named())
		}
	}
	if ok, err := st.RelabelFace(f, ada, bob, at); err != nil || !ok || named() != bob {
		t.Fatalf("renamed: %v %v, named %d", ok, err, named())
	}
	if fs, _ := st.FacesByID([]int64{f}); fs[0].PersonSource.String != "manual" {
		t.Fatalf("a name given by hand: %+v", fs[0])
	}
	if ok, err := st.RelabelFace(f, bob, 0, at); err != nil || !ok || named() != 0 {
		t.Fatalf("name off: %v %v, named %d", ok, err, named())
	}
}

// A face's name is taken off, changed or kept only where the caller saw
// the face: in a photo of that content, at that place in it. Its number
// does not say so: a photo indexed again has its faces saved anew, and a
// number given up goes to the next face saved.
func TestFaceChangedOnlyWhereSeen(t *testing.T) {
	st, _ := flagFixture(t, 0)
	index := func(fingerprint string, x1 float64) Face {
		t.Helper()
		r := &Result{Photo: Photo{Path: "/w.jpg", Size: 1, MTime: 1, Fingerprint: fingerprint, Version: SchemaVersion, FaceCount: 1},
			Faces: []Face{{X1: x1, Y1: .1, X2: x1 + .2, Y2: .4, Score: .9, Embedding: make([]byte, 1024)}}}
		if err := st.Save([]*Result{r}); err != nil {
			t.Fatal(err)
		}
		return r.Faces[0]
	}
	seen := index("one", .1)
	ada, _ := st.LabelFaces("Ada", []int64{seen.ID})
	bob, _ := st.EnsurePerson("Bob")
	// another picture at the path since, with a face elsewhere in it: it
	// has the number, and is named Ada too
	now := index("two", .6)
	if now.ID != seen.ID {
		t.Fatalf("the face saved anew is %d, the one before was %d", now.ID, seen.ID)
	}
	f := now.ID
	if _, err := st.LabelFaces("Ada", []int64{f}); err != nil {
		t.Fatal(err)
	}
	named := func() int64 {
		t.Helper()
		fs, err := st.FacesByID([]int64{f})
		if err != nil || len(fs) != 1 {
			t.Fatal(fs, err)
		}
		return fs[0].PersonID.Int64
	}
	elsewhere, otherPhoto := now.Place("two"), now.Place("one")
	elsewhere.X1, elsewhere.X2 = seen.X1, seen.X2
	for what, at := range map[string]FacePlace{"the face before": seen.Place("one"), "another place in the photo": elsewhere, "that place in another photo": otherPhoto} {
		for _, to := range []int64{0, bob} {
			if ok, err := st.RelabelFace(f, ada, to, at); err != nil || ok || named() != ada {
				t.Fatalf("%s, to %d: %v %v, named %d", what, to, ok, err, named())
			}
		}
		if ok, err := st.KeepLabelAt(f, ada, at, "root"); err != nil || ok {
			t.Fatalf("%s, kept: %v %v", what, ok, err)
		}
		if kept, _ := st.KeptLabels(); len(kept) != 0 {
			t.Fatalf("%s: kept %v", what, kept)
		}
	}
	// where it is, as it is named
	at := now.Place("two")
	if ok, err := st.KeepLabelAt(f, bob, at, "root"); err != nil || ok {
		t.Fatalf("kept as someone it is not named: %v %v", ok, err)
	}
	if ok, err := st.KeepLabelAt(f, ada, at, "root"); err != nil || !ok {
		t.Fatalf("kept: %v %v", ok, err)
	}
	if kept, _ := st.KeptLabels(); kept[f] != ada {
		t.Fatalf("kept: %v", kept)
	}
	if ok, err := st.RelabelFace(f, ada, bob, at); err != nil || !ok || named() != bob {
		t.Fatalf("renamed: %v %v, named %d", ok, err, named())
	}
	if ok, err := st.RelabelFace(f, bob, 0, at); err != nil || !ok || named() != 0 {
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

// feedbackFixture is n photos that can be trained on, and a way to add a
// judgement of one (a rating, or with rating < 0 the verdict "high").
func feedbackFixture(t *testing.T, n int) (*Store, []Photo, func(photo int64, rater string, rating float64) int64) {
	t.Helper()
	st, ps := flagFixture(t, n)
	for _, p := range ps {
		if _, err := st.DB.Exec(`INSERT INTO photo_clip (photo_id, clip) VALUES (?, ?)`, p.ID, make([]byte, 1024)); err != nil {
			t.Fatal(err)
		}
	}
	return st, ps, func(photo int64, rater string, rating float64) int64 {
		t.Helper()
		f := Feedback{PhotoID: photo, Rater: rater, Rating: sql.NullFloat64{Float64: rating, Valid: true}}
		if rating < 0 {
			f = Feedback{PhotoID: photo, Rater: rater, Verdict: "high", Shown: 6}
		}
		id, err := st.AddFeedback(f)
		if err != nil {
			t.Fatal(err)
		}
		return id
	}
}

// A judgement is left out as the admin saw it. The list it was picked from
// may be hours old: if its rater has judged the photo again since, so that
// another judgement counts now, nothing is left out (the new judgement is
// not the one the admin looked at), and the caller is told.
func TestExcludeFeedbackOnlyTheJudgementShown(t *testing.T) {
	st, ps, add := feedbackFixture(t, 3)
	inTraining := func(rater string) map[int64]int64 { // photo -> judgement
		t.Helper()
		fb, _, err := st.LatestFeedback(rater)
		if err != nil {
			t.Fatal(err)
		}
		out := map[int64]int64{}
		for _, f := range fb {
			out[f.PhotoID] = f.ID
		}
		return out
	}
	shown := add(ps[0].ID, "ann", 2) // the check lists it
	again := add(ps[0].ID, "ann", 9) // then ann rates the photo again
	n, err := st.ExcludeFeedback([]int64{shown}, "root")
	if !errors.Is(err, ErrFeedbackChanged) || n != 0 {
		t.Errorf("left out %d by a judgement replaced since: %v", n, err)
	}
	if got := inTraining("ann")[ps[0].ID]; got != again {
		t.Fatalf("ann's new rating was left out with the one the admin saw: in training %d, not %d", got, again)
	}
	if ex, _ := st.ExcludedFeedback(10); len(ex) != 0 {
		t.Fatalf("left out: %+v", ex)
	}
	// one of several refused: none is left out
	other := add(ps[1].ID, "ann", 4)
	if n, err := st.ExcludeFeedback([]int64{other, shown}, "root"); !errors.Is(err, ErrFeedbackChanged) || n != 0 || len(inTraining("ann")) != 2 {
		t.Fatalf("one of two replaced since: left out %d, %v; in training %v", n, err, inTraining("ann"))
	}
	// the one that counts now can be left out; again changes nothing
	if n, err := st.ExcludeFeedback([]int64{again}, "root"); err != nil || n != 1 {
		t.Fatalf("the judgement that counts: %d %v", n, err)
	}
	if _, ok := inTraining("ann")[ps[0].ID]; ok {
		t.Fatal("still in training")
	}
	if n, err := st.ExcludeFeedback([]int64{again, 99999}, "root"); err != nil || n != 0 {
		t.Fatalf("left out already, and no such judgement: %d %v", n, err)
	}
	// a verdict after a rating never counted beside it, and does not come
	// in its place: the rating is still the judgement that counts
	rated := add(ps[2].ID, "bob", 8)
	add(ps[2].ID, "bob", -1)
	if n, err := st.ExcludeFeedback([]int64{rated}, "root"); err != nil || n != 1 || len(inTraining("bob")) != 0 {
		t.Fatalf("a rating with a later verdict: %d %v; in training %v", n, err, inTraining("bob"))
	}
	// a verdict replaced by a newer verdict
	v1 := add(ps[1].ID, "cy", -1)
	v2 := add(ps[1].ID, "cy", -1)
	if _, err := st.ExcludeFeedback([]int64{v1}, "root"); !errors.Is(err, ErrFeedbackChanged) || inTraining("cy")[ps[1].ID] != v2 {
		t.Fatalf("a verdict replaced since: %v; in training %v", err, inTraining("cy"))
	}
}

// What is listed (and counted) as left out is what is left out: once the
// rater judges the photo again, that judgement counts in training, and
// the pair is no longer listed with its old value.
func TestExcludedFeedbackListsWhatIsLeftOut(t *testing.T) {
	st, ps, add := feedbackFixture(t, 2)
	a := add(ps[0].ID, "ann", 2)
	b := add(ps[1].ID, "ann", 3)
	if n, err := st.ExcludeFeedback([]int64{a, b}, "root"); err != nil || n != 2 {
		t.Fatalf("left out %d: %v", n, err)
	}
	if ex, _ := st.ExcludedFeedback(10); len(ex) != 2 {
		t.Fatalf("listed: %+v", ex)
	}
	again := add(ps[0].ID, "ann", 7)
	fb, _, _ := st.LatestFeedback("ann")
	if len(fb) != 1 || fb[0].ID != again {
		t.Fatalf("in training: %+v", fb)
	}
	ex, err := st.ExcludedFeedback(10)
	if err != nil || len(ex) != 1 || ex[0].ID != b {
		t.Fatalf("listed as left out, though ann's new rating of the photo counts: %+v %v", ex, err)
	}
	if sum, _ := st.FeedbackSummary(); sum.Excluded != 1 {
		t.Fatalf("%d judgements counted as left out, 1 is", sum.Excluded)
	}
}

// A judgement is taken back as the admin saw it left out. The list it was
// picked from may be hours old: if its rater has judged the photo again
// since, that judgement counts and the pair is no longer left out. Then
// nothing is taken back (the old rating would count again, before the
// newer verdict), and the caller is told.
func TestIncludeFeedbackOnlyWhileLeftOut(t *testing.T) {
	st, ps, add := feedbackFixture(t, 3)
	inTraining := func(rater string) map[int64]int64 { // photo -> judgement
		t.Helper()
		fb, _, err := st.LatestFeedback(rater)
		if err != nil {
			t.Fatal(err)
		}
		out := map[int64]int64{}
		for _, f := range fb {
			out[f.PhotoID] = f.ID
		}
		return out
	}
	rated := add(ps[0].ID, "ann", 2)
	if n, err := st.ExcludeFeedback([]int64{rated}, "root"); err != nil || n != 1 {
		t.Fatalf("left out %d: %v", n, err)
	}
	verdict := add(ps[0].ID, "ann", -1) // then ann says the score is too high
	if got := inTraining("ann")[ps[0].ID]; got != verdict {
		t.Fatalf("in training %d, not ann's new verdict %d", got, verdict)
	}
	n, err := st.IncludeFeedback([]int64{rated})
	if !errors.Is(err, ErrFeedbackChanged) || n != 0 {
		t.Errorf("took back %d by a judgement no longer left out: %v", n, err)
	}
	if got := inTraining("ann")[ps[0].ID]; got != verdict {
		t.Fatalf("the rating left out counts again, before ann's verdict given since: in training %d, not %d", got, verdict)
	}
	// one of several refused: none is taken back
	other := add(ps[1].ID, "ann", 4)
	if n, err := st.ExcludeFeedback([]int64{other}, "root"); err != nil || n != 1 {
		t.Fatalf("left out %d: %v", n, err)
	}
	if n, err := st.IncludeFeedback([]int64{other, rated}); !errors.Is(err, ErrFeedbackChanged) || n != 0 || len(inTraining("ann")) != 1 {
		t.Fatalf("one of two judged again since: took back %d, %v; in training %v", n, err, inTraining("ann"))
	}
	if ex, _ := st.ExcludedFeedback(10); len(ex) != 1 || ex[0].ID != other {
		t.Fatalf("left out: %+v", ex)
	}
	// what is left out is taken back; again, a judgement that was never
	// left out, and one that is none, change nothing
	if n, err := st.IncludeFeedback([]int64{other}); err != nil || n != 1 || inTraining("ann")[ps[1].ID] != other {
		t.Fatalf("the judgement left out: %d %v; in training %v", n, err, inTraining("ann"))
	}
	if n, err := st.IncludeFeedback([]int64{other, verdict, 99999}); err != nil || n != 0 || len(inTraining("ann")) != 2 {
		t.Fatalf("not left out, and no such judgement: %d %v; in training %v", n, err, inTraining("ann"))
	}
	// the verdict left out too, the pair is left out whole again, listed
	// by its rating: taken back, the rating counts, as before either
	if n, err := st.ExcludeFeedback([]int64{verdict}, "root"); err != nil || n != 1 {
		t.Fatalf("left out %d: %v", n, err)
	}
	if ex, _ := st.ExcludedFeedback(10); len(ex) != 1 || ex[0].ID != rated {
		t.Fatalf("left out: %+v", ex)
	}
	if n, err := st.IncludeFeedback([]int64{rated, verdict}); err != nil || n != 1 || inTraining("ann")[ps[0].ID] != rated {
		t.Fatalf("a pair left out whole: %d %v; in training %v", n, err, inTraining("ann"))
	}
	// a newer rating counts the same way
	first := add(ps[2].ID, "bob", 3)
	if _, err := st.ExcludeFeedback([]int64{first}, "root"); err != nil {
		t.Fatal(err)
	}
	second := add(ps[2].ID, "bob", 8)
	if n, err := st.IncludeFeedback([]int64{first}); !errors.Is(err, ErrFeedbackChanged) || n != 0 || inTraining("bob")[ps[2].ID] != second {
		t.Fatalf("a rating replaced since: %d %v; in training %v", n, err, inTraining("bob"))
	}
}

// keptFace catalogues a photo with one face, names it Ada by hand and
// keeps it; it returns the photo's result (to save again) and Ada.
func keptFace(t *testing.T, st *Store) (*Result, int64) {
	t.Helper()
	r := &Result{Photo: Photo{Path: "/kept.jpg", Size: 1, MTime: 1, Fingerprint: "kept", Version: SchemaVersion, FaceCount: 1},
		Faces: []Face{{X1: .1, Y1: .1, X2: .3, Y2: .4, Score: .9, Embedding: make([]byte, 1024)}}}
	if err := st.Save([]*Result{r}); err != nil {
		t.Fatal(err)
	}
	ada, err := st.LabelFaces("Ada", []int64{r.Faces[0].ID})
	if err != nil {
		t.Fatal(err)
	}
	if err := st.KeepLabel(r.Faces[0].ID, ada, "root"); err != nil {
		t.Fatal(err)
	}
	if kept, _ := st.KeptLabels(); kept[r.Faces[0].ID] != ada {
		t.Fatalf("kept: %v", kept)
	}
	return r, ada
}

// A face kept as the person it is named stays kept when its photo is
// indexed again: its name is carried to the face found anew, and so is
// the admin's decision, with who made it and when. A face that is no
// longer found, or was not kept, gets none.
func TestKeepSurvivesReindex(t *testing.T) {
	st, _ := flagFixture(t, 0)
	r, ada := keptFace(t, st)
	old := r.Faces[0].ID
	st.DB.Exec(`UPDATE label_reviews SET at = 12345`)
	// indexed again (a new version of the analysis): the same face, found
	// a little to the side, and another face
	again := &Result{Photo: Photo{Path: "/kept.jpg", Size: 1, MTime: 2, Fingerprint: "kept", Version: SchemaVersion, FaceCount: 2},
		Faces: []Face{
			{Ordinal: 0, X1: .6, Y1: .6, X2: .8, Y2: .9, Score: .9, Embedding: make([]byte, 1024)},
			{Ordinal: 1, X1: .11, Y1: .1, X2: .31, Y2: .4, Score: .9, Embedding: make([]byte, 1024)},
		}}
	if err := st.Save([]*Result{again}); err != nil {
		t.Fatal(err)
	}
	other, same := again.Faces[0], again.Faces[1]
	if same.PersonID.Int64 != ada || same.PersonSource.String != "manual" || other.PersonID.Valid {
		t.Fatalf("names carried: %+v, %+v", same.PersonID, other.PersonID)
	}
	kept, err := st.KeptLabels()
	if err != nil {
		t.Fatal(err)
	}
	if kept[same.ID] != ada {
		t.Fatalf("the face (was %d, now %d) is no longer kept after its photo was indexed again: %v", old, same.ID, kept)
	}
	if len(kept) != 1 {
		t.Fatalf("kept: %v", kept)
	}
	var by string
	var at int64
	if err := st.DB.QueryRow(`SELECT by, at FROM label_reviews WHERE face_id = ?`, same.ID).Scan(&by, &at); err != nil || by != "root" || at != 12345 {
		t.Fatalf("who kept it and when: %q %d %v", by, at, err)
	}
	// indexed once more, the face not found: nothing is kept
	gone := &Result{Photo: Photo{Path: "/kept.jpg", Size: 1, MTime: 3, Fingerprint: "kept", Version: SchemaVersion, FaceCount: 1},
		Faces: []Face{{X1: .6, Y1: .6, X2: .8, Y2: .9, Score: .9, Embedding: make([]byte, 1024)}}}
	if err := st.Save([]*Result{gone}); err != nil {
		t.Fatal(err)
	}
	if kept, _ := st.KeptLabels(); len(kept) != 0 {
		t.Fatalf("kept, with the face gone: %v", kept)
	}
}

// A face kept as someone it is no longer named is not kept anew when its
// photo is indexed again.
func TestKeepNotCarriedForAnotherName(t *testing.T) {
	st, _ := flagFixture(t, 0)
	r, _ := keptFace(t, st)
	if _, err := st.LabelFaces("Bob", []int64{r.Faces[0].ID}); err != nil { // named Bob since: the keep (as Ada) no longer holds
		t.Fatal(err)
	}
	again := &Result{Photo: Photo{Path: "/kept.jpg", Size: 1, MTime: 2, Fingerprint: "kept", Version: SchemaVersion, FaceCount: 1},
		Faces: []Face{{X1: .1, Y1: .1, X2: .3, Y2: .4, Score: .9, Embedding: make([]byte, 1024)}}}
	if err := st.Save([]*Result{again}); err != nil {
		t.Fatal(err)
	}
	if kept, _ := st.KeptLabels(); len(kept) != 0 {
		t.Fatalf("kept as someone it is not named: %v", kept)
	}
}

// Merging two people keeps the faces kept as the one merged away: they are
// named the person merged into now, who is the same person.
func TestKeepSurvivesMerge(t *testing.T) {
	st, _ := flagFixture(t, 0)
	r, ada := keptFace(t, st)
	f := r.Faces[0].ID
	adaL, err := st.EnsurePerson("Ada Lovelace")
	if err != nil {
		t.Fatal(err)
	}
	if err := st.MergePeople(adaL, ada); err != nil {
		t.Fatal(err)
	}
	fs, _ := st.FacesByID([]int64{f})
	if fs[0].PersonID.Int64 != adaL {
		t.Fatalf("merged: named %d", fs[0].PersonID.Int64)
	}
	if kept, _ := st.KeptLabels(); kept[f] != adaL {
		t.Fatalf("the face kept as Ada is kept as person %d after Ada (%d) was merged into %d: listed as suspect again", kept[f], ada, adaL)
	}
	// and by renaming to a name that exists, which merges
	bob, _ := st.EnsurePerson("Bob")
	if err := st.RenamePerson(adaL, "Bob"); err != nil {
		t.Fatal(err)
	}
	if kept, _ := st.KeptLabels(); kept[f] != bob {
		t.Fatalf("after renaming into Bob (%d): kept as %d", bob, kept[f])
	}
}
