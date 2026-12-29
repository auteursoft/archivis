package main

import (
	"database/sql"
	"errors"
	"fmt"
	"strings"
	"testing"

	"github.com/auteursoft/archivis/internal/indexer"
	"github.com/auteursoft/archivis/internal/ml"
	"github.com/auteursoft/archivis/internal/store"
)

func aesthetic(t *testing.T, g *globals, args ...string) (string, error) {
	t.Helper()
	return stdout(t, func() error { return runAesthetic(g, args) })
}

func mustAesthetic(t *testing.T, g *globals, args ...string) string {
	t.Helper()
	out, err := aesthetic(t, g, args...)
	if err != nil {
		t.Fatalf("aesthetic %s: %v\n%s", strings.Join(args, " "), err, out)
	}
	return out
}

// aesthetic profile adds, lists and removes profiles and says whose
// ratings go to one; --profile points use, exclude, include, excluded and
// models at a profile, and without it they work on the general taste as
// before.
func TestAestheticProfiles(t *testing.T) {
	g, _, ids := flagsCatalogue(t)
	withStore(t, g, func(st *store.Store) {
		for i, rater := range []string{"ann", "zed"} {
			if _, err := st.AddFeedback(store.Feedback{PhotoID: ids["a.jpg"], Rater: rater, Rating: sql.NullFloat64{Float64: float64(3 + 4*i), Valid: true}}); err != nil {
				t.Fatal(err)
			}
		}
	})
	if out := mustAesthetic(t, g, "profiles"); !strings.Contains(out, "general") || strings.Contains(out, "photojournalism") {
		t.Fatalf("profiles in a new catalogue:\n%s", out)
	}
	if out := mustAesthetic(t, g, "profile", "add", "Photojournalism"); !strings.Contains(out, "added the profile photojournalism") {
		t.Fatalf("add:\n%s", out)
	}
	if _, err := aesthetic(t, g, "profile", "add", "photojournalism"); err == nil || !strings.Contains(err.Error(), "already") {
		t.Fatalf("the same profile twice: %v", err)
	}
	if _, err := aesthetic(t, g, "profile", "add", "general"); err == nil {
		t.Fatal("a profile called general")
	}
	// zed is a photojournalist: zed's ratings go there, with the one given before
	if out := mustAesthetic(t, g, "profile", "assign", "zed", "photojournalism", "--move"); !strings.Contains(out, "zed") || !strings.Contains(out, "moved 1") {
		t.Fatalf("assign:\n%s", out)
	}
	if _, err := aesthetic(t, g, "profile", "assign", "zed", "fashion"); err == nil || !strings.Contains(err.Error(), "fashion") {
		t.Fatalf("a profile never added: %v", err)
	}
	out := mustAesthetic(t, g, "profiles")
	for _, want := range []string{"general", "photojournalism", "Photojournalism", "zed", ml.BuiltinAestheticID} {
		if !strings.Contains(out, want) {
			t.Errorf("profiles lacks %q:\n%s", want, out)
		}
	}
	withStore(t, g, func(st *store.Store) {
		if def, _ := st.RaterProfile("zed"); def != "photojournalism" {
			t.Fatalf("zed rates for %q", def)
		}
		if sum, _ := st.FeedbackSummary(); len(sum.Raters) != 1 || sum.Raters[0].Rater != "ann" {
			t.Fatalf("the general taste's raters: %+v", sum.Raters)
		}
		if sum, _ := st.ProfileFeedbackSummary("photojournalism"); len(sum.Raters) != 1 || sum.Raters[0].Rater != "zed" {
			t.Fatalf("the profile's raters: %+v", sum.Raters)
		}
	})
	// models: the general taste by default, the profile when asked, and the summary names both
	if out := mustAesthetic(t, g, "models"); !strings.Contains(out, "1 photos judged; ann 1") || strings.Contains(out, "zed 1") {
		t.Fatalf("models:\n%s", out)
	}
	if out := mustAesthetic(t, g, "models", "--profile", "photojournalism"); !strings.Contains(out, "1 photos judged; zed 1") || strings.Contains(out, "ann 1") {
		t.Fatalf("models --profile:\n%s", out)
	}
	if out, err := stdout(t, func() error { return runModels(g, nil) }); err != nil || !strings.Contains(out, "profile photojournalism") || !strings.Contains(out, "(zed 1)") {
		t.Fatalf("models summary: %v\n%s", err, out)
	}
	// leaving out, per profile
	if out := mustAesthetic(t, g, "exclude", "--rater", "zed", "--profile", "photojournalism"); !strings.Contains(out, "(archivis aesthetic train --profile photojournalism)") {
		t.Fatalf("exclude --rater --profile does not say how the profile's model follows:\n%s", out)
	}
	if out := mustAesthetic(t, g, "excluded"); !strings.Contains(out, "nothing is left out") {
		t.Fatalf("left out of the general taste:\n%s", out)
	}
	if out := mustAesthetic(t, g, "excluded", "--profile", "photojournalism"); !strings.Contains(out, "rater zed: every judgement") {
		t.Fatalf("left out of the profile:\n%s", out)
	}
	mustAesthetic(t, g, "include", "--rater", "zed", "--profile", "photojournalism")
	if out := mustAesthetic(t, g, "excluded", "--profile", "photojournalism"); !strings.Contains(out, "nothing is left out") {
		t.Fatalf("after taking back:\n%s", out)
	}
	// one judgement by its id: of the taste named, and of no other
	var zedID, annID string
	withStore(t, g, func(st *store.Store) {
		// (the fixture's photos have no embedding, so they are looked up as stored)
		var z, a int64
		if err := st.DB.QueryRow(`SELECT id FROM aesthetic_feedback WHERE rater = 'zed' AND profile = 'photojournalism'`).Scan(&z); err != nil {
			t.Fatal(err)
		}
		if err := st.DB.QueryRow(`SELECT id FROM aesthetic_feedback WHERE rater = 'ann' AND profile = ''`).Scan(&a); err != nil {
			t.Fatal(err)
		}
		zedID, annID = fmt.Sprint(z), fmt.Sprint(a)
	})
	if _, err := aesthetic(t, g, "exclude", zedID); !errors.Is(err, store.ErrFeedbackProfile) || !strings.Contains(err.Error(), "--profile photojournalism") {
		t.Fatalf("the profile's judgement left out without --profile: %v", err)
	}
	if _, err := aesthetic(t, g, "exclude", annID, "--profile", "photojournalism"); !errors.Is(err, store.ErrFeedbackProfile) || !strings.Contains(err.Error(), "without --profile") {
		t.Fatalf("a general judgement left out with --profile: %v", err)
	}
	if out := mustAesthetic(t, g, "excluded", "--profile", "photojournalism") + mustAesthetic(t, g, "excluded"); strings.Count(out, "nothing is left out") != 2 {
		t.Fatalf("something was left out by an id of another taste:\n%s", out)
	}
	// (the profile's own model is what follows it)
	if out := mustAesthetic(t, g, "exclude", zedID, "--profile", "photojournalism"); !strings.Contains(out, "excluded 1 judgements given for the profile photojournalism") || !strings.Contains(out, "(archivis aesthetic train --profile photojournalism)") {
		t.Fatalf("exclude ID --profile:\n%s", out)
	}
	if _, err := aesthetic(t, g, "include", zedID); !errors.Is(err, store.ErrFeedbackProfile) {
		t.Fatalf("the profile's judgement taken back without --profile: %v", err)
	}
	if out := mustAesthetic(t, g, "include", zedID, "--profile", "photojournalism"); !strings.Contains(out, "included 1 judgements given for the profile photojournalism") || !strings.Contains(out, "(archivis aesthetic train --profile photojournalism)") {
		t.Fatalf("include ID --profile:\n%s", out)
	}
	// its own blend
	var eight *ml.Aesthetic
	withStore(t, g, func(st *store.Store) {
		eight, _ = ml.NewAesthetic("eight", make([]float32, ml.EmbedDim), 8)
		if _, err := st.AddAestheticModel(store.AestheticModel{ID: eight.ID, Name: eight.Name, Kind: "imported", Model: eight.JSON()}); err != nil {
			t.Fatal(err)
		}
	})
	if out := mustAesthetic(t, g, "use", "--profile", "photojournalism", "eight=2"); !strings.Contains(out, "photojournalism") {
		t.Fatalf("use --profile:\n%s", out)
	}
	withStore(t, g, func(st *store.Store) {
		if w, _ := st.ProfileWeights("photojournalism"); len(w) != 1 || w[eight.ID] != 2 {
			t.Fatalf("the profile's blend: %v", w)
		}
		for _, m := range mustList(t, st) {
			if m.Active != (m.Kind == "builtin") {
				t.Fatalf("the general blend followed: %s active %v", m.ID, m.Active)
			}
		}
	})
	if _, err := aesthetic(t, g, "use", "--profile", "fashion", "eight"); err == nil || !strings.Contains(err.Error(), "fashion") {
		t.Fatalf("a blend for a profile never added: %v", err)
	}
	if _, err := aesthetic(t, g, "suspects", "--profile", "fashion"); err == nil || !strings.Contains(err.Error(), "fashion") {
		t.Fatalf("a check of a profile never added: %v", err)
	}
	// suspects of the profile needs enough judgements of the profile
	if _, err := aesthetic(t, g, "suspects", "--profile", "photojournalism"); err == nil || !strings.Contains(err.Error(), "judgements so far") {
		t.Fatalf("too few in the profile: %v", err)
	}
	// train for the profile needs enough judgements of the profile too
	if _, err := aesthetic(t, g, "train", "--profile", "photojournalism"); err == nil || !strings.Contains(err.Error(), "judgements so far") {
		t.Fatalf("train --profile with too few: %v", err)
	}
	if _, err := aesthetic(t, g, "train", "--profile", "fashion"); err == nil || !strings.Contains(err.Error(), "fashion") {
		t.Fatalf("training a profile never added: %v", err)
	}
	// a profile with judgements stays
	if _, err := aesthetic(t, g, "profile", "remove", "photojournalism"); err == nil || !strings.Contains(err.Error(), "judgement") {
		t.Fatalf("removed with judgements: %v", err)
	}
	mustAesthetic(t, g, "profile", "assign", "zed", "general", "--move")
	if out := mustAesthetic(t, g, "profile", "remove", "photojournalism"); !strings.Contains(out, "removed the profile photojournalism") {
		t.Fatalf("remove:\n%s", out)
	}
	if out := mustAesthetic(t, g, "models"); !strings.Contains(out, "ann 1") || !strings.Contains(out, "zed 1") {
		t.Fatalf("models once zed's are back:\n%s", out)
	}
	for _, bad := range [][]string{{"profile"}, {"profile", "add"}, {"profile", "assign", "zed"}, {"profile", "remove"}, {"profile", "rename", "x"}} {
		if _, err := aesthetic(t, g, bad...); err == nil {
			t.Errorf("aesthetic %s was accepted", strings.Join(bad, " "))
		}
	}
}

func mustList(t *testing.T, st *store.Store) []store.AestheticModel {
	t.Helper()
	ms, err := st.AestheticModels()
	if err != nil {
		t.Fatal(err)
	}
	return ms
}

// A profile is not added while an index runs: the index would go on
// scoring new photos without it.
func TestProfileAddWaitsForIndex(t *testing.T) {
	g, _, _ := flagsCatalogue(t)
	unlock, err := indexer.LockIndex(g.data)
	if err != nil {
		t.Fatal(err)
	}
	_, err = aesthetic(t, g, "profile", "add", "Magazine")
	unlock()
	if err == nil || !strings.Contains(err.Error(), "already running") {
		t.Fatalf("added during an index run: %v", err)
	}
	withStore(t, g, func(st *store.Store) {
		if ps, _ := st.Profiles(); len(ps) != 0 {
			t.Fatalf("profiles: %+v", ps)
		}
	})
}

// profile assign --move is one change: if the move fails the rater is not
// assigned either, and the same command again moves the ratings.
func TestProfileAssignMoveIsOneChange(t *testing.T) {
	g, _, ids := flagsCatalogue(t)
	withStore(t, g, func(st *store.Store) {
		if _, err := st.AddFeedback(store.Feedback{PhotoID: ids["a.jpg"], Rater: "zed", Rating: sql.NullFloat64{Float64: 7, Valid: true}}); err != nil {
			t.Fatal(err)
		}
		if _, err := st.DB.Exec(`CREATE TRIGGER no_move BEFORE UPDATE OF profile ON aesthetic_feedback BEGIN SELECT RAISE(ABORT, 'the move failed'); END`); err != nil {
			t.Fatal(err)
		}
	})
	mustAesthetic(t, g, "profile", "add", "Photojournalism")
	if out, err := aesthetic(t, g, "profile", "assign", "zed", "photojournalism", "--move"); err == nil || !strings.Contains(err.Error(), "the move failed") || strings.Contains(out, "from now on") {
		t.Fatalf("a failed move: %v\n%s", err, out)
	}
	withStore(t, g, func(st *store.Store) {
		if def, _ := st.RaterProfile("zed"); def != "" {
			t.Fatalf("after a failed move zed rates for %q", def)
		}
		if _, err := st.DB.Exec(`DROP TRIGGER no_move`); err != nil {
			t.Fatal(err)
		}
	})
	if out := mustAesthetic(t, g, "profile", "assign", "zed", "photojournalism", "--move"); !strings.Contains(out, "from now on") || !strings.Contains(out, "moved 1 photos' judgements by zed from the general taste") {
		t.Fatalf("the same command again:\n%s", out)
	}
}

// What suspects prints to leave a judgement out names the profile checked.
func TestSuspectsHintNamesTheProfile(t *testing.T) {
	c := &indexer.FeedbackCheck{Samples: 30, Judgements: []indexer.SuspectJudgement{{Feedback: store.Feedback{ID: 7, PhotoID: 3, Rater: "zed", Rating: sql.NullFloat64{Float64: 9, Valid: true}}, Predicted: 2}}}
	out, _ := stdout(t, func() error { printProfileFeedbackCheck(c, " --profile photojournalism"); return nil })
	if !strings.Contains(out, "archivis aesthetic exclude ID --profile photojournalism") {
		t.Errorf("the profile's check:\n%s", out)
	}
	out, _ = stdout(t, func() error { printFeedbackCheck(c); return nil })
	if !strings.Contains(out, "archivis aesthetic exclude ID)") || strings.Contains(out, "--profile") {
		t.Errorf("the general check:\n%s", out)
	}
}
