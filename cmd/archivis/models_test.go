package main

import (
	"database/sql"
	"errors"
	"fmt"
	"io"
	"math/rand"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/auteursoft/archivis/internal/catalog"
	"github.com/auteursoft/archivis/internal/indexer"
	"github.com/auteursoft/archivis/internal/ml"
	"github.com/auteursoft/archivis/internal/store"
	"github.com/auteursoft/archivis/internal/vindex"
)

// stdout runs fn and returns what it printed.
func stdout(t *testing.T, fn func() error) (string, error) {
	t.Helper()
	r, w, err := os.Pipe()
	if err != nil {
		t.Fatal(err)
	}
	old := os.Stdout
	os.Stdout = w
	done := make(chan string)
	go func() { b, _ := io.ReadAll(r); done <- string(b) }()
	err = fn()
	w.Close()
	os.Stdout = old
	return <-done, err
}

// models says what learns from feedback, how much there is, and how to
// refine it; aesthetic exclude/include/excluded leave judgements out and
// take them back.
func TestModelsAndExclusions(t *testing.T) {
	g, _, ids := flagsCatalogue(t)
	withStore(t, g, func(st *store.Store) {
		for i, rater := range []string{"ann", "zed"} {
			if _, err := st.AddFeedback(store.Feedback{PhotoID: ids["a.jpg"], Rater: rater, Rating: sql.NullFloat64{Float64: float64(3 + 4*i), Valid: true}}); err != nil {
				t.Fatal(err)
			}
		}
	})
	out, err := stdout(t, func() error { return runModels(g, nil) })
	if err != nil {
		t.Fatal(err)
	}
	for _, want := range []string{"aesthetic score: learns from ratings", "1 photos judged (ann 1, zed 1)", "in the blend:", "archivis aesthetic suspects",
		"people (auto-labelling): learns from faces named by hand", "matching: 45% alike, 8 points", "archivis people suspects", "FIXED"} {
		if !strings.Contains(out, want) {
			t.Errorf("models lacks %q:\n%s", want, out)
		}
	}
	if _, err := stdout(t, func() error { return runAesthetic(g, []string{"exclude", "--rater", "zed"}) }); err != nil {
		t.Fatal(err)
	}
	var first int64
	withStore(t, g, func(st *store.Store) {
		fb, _ := st.PhotoFeedback(ids["a.jpg"], "ann")
		first = fb.ID
	})
	if out, err := stdout(t, func() error { return runAesthetic(g, []string{"exclude", fmt.Sprint(first)}) }); err != nil || !strings.Contains(out, "excluded 1 judgements") {
		t.Fatalf("%q %v", out, err)
	}
	out, _ = stdout(t, func() error { return runAesthetic(g, []string{"excluded"}) })
	if !strings.Contains(out, "rater zed: every judgement") || !strings.Contains(out, "ann: rated 3") {
		t.Fatalf("excluded:\n%s", out)
	}
	if out, _ := stdout(t, func() error { return runModels(g, nil) }); !strings.Contains(out, "zed 1 (left out)") || !strings.Contains(out, "1 judgements left out") {
		t.Fatalf("models after excluding:\n%s", out)
	}
	stdout(t, func() error { return runAesthetic(g, []string{"include", fmt.Sprint(first)}) })
	stdout(t, func() error { return runAesthetic(g, []string{"include", "--rater", "zed"}) })
	if out, _ := stdout(t, func() error { return runAesthetic(g, []string{"excluded"}) }); !strings.Contains(out, "nothing is left out") {
		t.Fatalf("after taking back:\n%s", out)
	}
	if err := runAesthetic(g, []string{"exclude", "x"}); err == nil {
		t.Fatal("a judgement id that is not one")
	}
	if err := runAesthetic(g, []string{"exclude", "--rater", "zed", "5"}); err == nil {
		t.Fatal("a rater and ids")
	}
	// suspects needs enough judgements
	if err := runAesthetic(g, []string{"suspects"}); err == nil || !strings.Contains(err.Error(), "at least") {
		t.Fatalf("too few: %v", err)
	}
}

// people suspects lists a misnamed face; unlabel takes the name off; keep
// stops a face being listed.
func TestPeopleSuspects(t *testing.T) {
	g, _, _ := flagsCatalogue(t)
	rng := rand.New(rand.NewSource(2))
	face := func(dir int) []byte {
		v := make([]float32, 512)
		for i := range v {
			v[i] = float32(0.01 * rng.NormFloat64())
		}
		v[dir] += 1
		return vindex.EncodeF16(ml.Normalize(v))
	}
	var faces []int64
	withStore(t, g, func(st *store.Store) {
		var rs []*store.Result
		for i, dir := range []int{0, 0, 0, 0, 5} {
			p := fmt.Sprintf("/faces/%d.jpg", i)
			rs = append(rs, &store.Result{Photo: store.Photo{Path: p, Size: 1, MTime: 1, Fingerprint: fmt.Sprintf("%032x", 500+i), Version: store.SchemaVersion, FaceCount: 1},
				Faces: []store.Face{{X1: .1, Y1: .1, X2: .3, Y2: .4, Score: .9, Embedding: face(dir)}}})
		}
		if err := st.Save(rs); err != nil {
			t.Fatal(err)
		}
		for _, r := range rs {
			faces = append(faces, r.Faces[0].ID)
		}
		if _, err := st.LabelFaces("Ada", faces); err != nil {
			t.Fatal(err)
		}
	})
	odd := faces[4]
	out, err := stdout(t, func() error { return runPeople(g, []string{"suspects"}) })
	if err != nil || !strings.Contains(out, fmt.Sprintf("face %d", odd)) || strings.Contains(out, fmt.Sprintf("face %d ", faces[0])) {
		t.Fatalf("suspects: %v\n%s", err, out)
	}
	if out, _ := stdout(t, func() error { return runPeople(g, []string{"suspects", "--person", "Bob"}) }); !strings.Contains(out, "every named face looks like") {
		t.Fatalf("another person's: %s", out)
	}
	if _, err := stdout(t, func() error { return runPeople(g, []string{"keep", fmt.Sprint(odd)}) }); err != nil {
		t.Fatal(err)
	}
	if out, _ := stdout(t, func() error { return runPeople(g, []string{"suspects"}) }); strings.Contains(out, fmt.Sprintf("face %d", odd)) {
		t.Fatalf("a kept face is listed:\n%s", out)
	}
	if _, err := stdout(t, func() error { return runPeople(g, []string{"unlabel", fmt.Sprint(odd)}) }); err != nil {
		t.Fatal(err)
	}
	cat, err := catalog.Open(g.data, nil)
	if err != nil {
		t.Fatal(err)
	}
	defer cat.Close()
	if fs, _ := cat.Store.FacesByID([]int64{odd}); fs[0].PersonID.Valid {
		t.Fatal("the name is still on")
	}
	if err := runPeople(g, []string{"unlabel", "999999"}); err == nil {
		t.Fatal("unlabelled a face that is not one")
	}
	if err := runPeople(g, []string{"keep", fmt.Sprint(odd)}); err == nil || !strings.Contains(err.Error(), "not named") {
		t.Fatalf("kept an unnamed face: %v", err)
	}
}

// people match rewrites the automatic labels, so it waits for an index run
// (which saves faces anew, keeping only names given by hand); listing and
// suspects don't.
func TestPeopleMatchWaitsForIndex(t *testing.T) {
	g, _, _ := flagsCatalogue(t)
	unlock, err := indexer.LockIndex(g.data)
	if err != nil {
		t.Fatal(err)
	}
	if err := runPeople(g, []string{"match"}); !errors.Is(err, indexer.ErrIndexRunning) {
		t.Errorf("match during an index: %v", err)
	}
	for _, args := range [][]string{{"list"}, {"suspects"}} {
		if _, err := stdout(t, func() error { return runPeople(g, args) }); err != nil {
			t.Errorf("%v during an index: %v", args, err)
		}
	}
	unlock()
	if _, err := stdout(t, func() error { return runPeople(g, []string{"match"}) }); err != nil {
		t.Errorf("match after the index: %v", err)
	}
}

// people match on a data directory that does not exist yet makes it, as
// the other commands do, and matches nothing: the lock it takes first is a
// file in that directory.
func TestPeopleMatchMakesTheDataDirectory(t *testing.T) {
	g := &globals{data: filepath.Join(t.TempDir(), "fresh", "archivis")}
	t.Setenv("ARCHIVIS_DATA", g.data)
	out, err := stdout(t, func() error { return runPeople(g, []string{"match"}) })
	if err != nil || !strings.Contains(out, "auto-labelled 0 faces") {
		t.Fatalf("match in a new data directory: %q %v", out, err)
	}
	if _, err := os.Stat(indexer.Layout{Dir: g.data}.DB()); err != nil {
		t.Fatalf("no catalogue was made: %v", err)
	}
	// and the lock is given back
	unlock, err := indexer.LockIndex(g.data)
	if err != nil {
		t.Fatalf("the index lock after the match: %v", err)
	}
	unlock()
}

// aesthetic suspects names the command that leaves a rater out only when
// the others together have more judgements than that rater; for the one
// with most of them it says that tastes differ, and recommends nothing.
func TestSuspectsDoesNotRecommendLeavingOutTheMajority(t *testing.T) {
	out, _ := stdout(t, func() error {
		printFeedbackCheck(&indexer.FeedbackCheck{Samples: 330, RMSE: 1, Raters: []indexer.RaterCheck{
			{Rater: "owner", Judgements: 300, Others: 30, With: 0.75, Without: 0.41, Hurts: true},
			{Rater: "guest", Judgements: 30, Others: 300, With: 0.80, Without: 0.40, Hurts: true},
		}})
		return nil
	})
	if strings.Contains(out, "exclude --rater owner") || !strings.Contains(out, "exclude --rater guest") {
		t.Fatalf("what is recommended:\n%s", out)
	}
	for _, want := range []string{"tastes differ", "300 judgements", "the others' 30"} {
		if !strings.Contains(out, want) {
			t.Errorf("suspects lacks %q:\n%s", want, out)
		}
	}
	if strings.Contains(out, "nothing pulls the model the wrong way") {
		t.Errorf("a rater hurts, yet:\n%s", out)
	}
}

// aesthetic exclude refuses a judgement whose rater has judged the photo
// again since, and says so; the new judgement stays in training.
func TestExcludeRefusesAJudgementReplacedSince(t *testing.T) {
	g, _, ids := flagsCatalogue(t)
	var shown, again int64
	withStore(t, g, func(st *store.Store) {
		if _, err := st.DB.Exec(`INSERT OR REPLACE INTO photo_clip (photo_id, clip) VALUES (?, ?)`, ids["a.jpg"], make([]byte, 1024)); err != nil {
			t.Fatal(err)
		}
		for i, id := range []*int64{&shown, &again} {
			var err error
			if *id, err = st.AddFeedback(store.Feedback{PhotoID: ids["a.jpg"], Rater: "ann", Rating: sql.NullFloat64{Float64: float64(2 + 7*i), Valid: true}}); err != nil {
				t.Fatal(err)
			}
		}
	})
	_, err := stdout(t, func() error { return runAesthetic(g, []string{"exclude", fmt.Sprint(shown)}) })
	if !errors.Is(err, store.ErrFeedbackChanged) || !strings.Contains(err.Error(), "nothing was left out") {
		t.Fatalf("exclude a judgement replaced since: %v", err)
	}
	withStore(t, g, func(st *store.Store) {
		if fb, _, err := st.LatestFeedback("ann"); err != nil || len(fb) != 1 || fb[0].ID != again {
			t.Fatalf("in training: %+v %v", fb, err)
		}
	})
	if out, err := stdout(t, func() error { return runAesthetic(g, []string{"exclude", fmt.Sprint(again)}) }); err != nil || !strings.Contains(out, "excluded 1 judgements") {
		t.Fatalf("exclude the judgement that counts: %q %v", out, err)
	}
}

// aesthetic include refuses a judgement left out whose rater has judged
// the photo again since, and says so; the new judgement stays the one in
// training.
func TestIncludeRefusesAJudgementJudgedAgainSince(t *testing.T) {
	g, _, ids := flagsCatalogue(t)
	var rated, verdict int64
	withStore(t, g, func(st *store.Store) {
		if _, err := st.DB.Exec(`INSERT OR REPLACE INTO photo_clip (photo_id, clip) VALUES (?, ?)`, ids["a.jpg"], make([]byte, 1024)); err != nil {
			t.Fatal(err)
		}
		var err error
		if rated, err = st.AddFeedback(store.Feedback{PhotoID: ids["a.jpg"], Rater: "ann", Rating: sql.NullFloat64{Float64: 2, Valid: true}}); err != nil {
			t.Fatal(err)
		}
	})
	if out, err := stdout(t, func() error { return runAesthetic(g, []string{"exclude", fmt.Sprint(rated)}) }); err != nil || !strings.Contains(out, "excluded 1 judgements") {
		t.Fatalf("exclude: %q %v", out, err)
	}
	withStore(t, g, func(st *store.Store) {
		var err error
		if verdict, err = st.AddFeedback(store.Feedback{PhotoID: ids["a.jpg"], Rater: "ann", Verdict: "high", Shown: 6}); err != nil {
			t.Fatal(err)
		}
	})
	out, err := stdout(t, func() error { return runAesthetic(g, []string{"include", fmt.Sprint(rated)}) })
	if !errors.Is(err, store.ErrFeedbackChanged) || !strings.Contains(err.Error(), "nothing was taken back") || strings.Contains(err.Error(), "left out (") {
		t.Errorf("include a judgement judged again since: %q %v", out, err)
	}
	withStore(t, g, func(st *store.Store) {
		if fb, _, err := st.LatestFeedback("ann"); err != nil || len(fb) != 1 || fb[0].ID != verdict {
			t.Fatalf("in training: %+v %v, not ann's verdict %d", fb, err, verdict)
		}
	})
}
