package store

import (
	"database/sql"
	"errors"
	"fmt"
	"math"
	"path/filepath"
	"strings"
	"testing"
)

func rated(photo int64, rater, profile string, rating float64) Feedback {
	return Feedback{PhotoID: photo, Rater: rater, Profile: profile, Rating: sql.NullFloat64{Float64: rating, Valid: true}}
}

func mustProfile(t *testing.T, st *Store, title string) Profile {
	t.Helper()
	p, err := st.AddProfile(title, "root")
	if err != nil {
		t.Fatal(err)
	}
	return p
}

// A profile is a named taste: added by the title people see, found by a
// name made from it, and listed. Its name is not taken twice, nor is the
// general taste's. It is removed only while no judgement belongs to it.
func TestProfilesAddListRemove(t *testing.T) {
	st, ps, _ := feedbackFixture(t, 1)
	if got, err := st.Profiles(); err != nil || len(got) != 0 {
		t.Fatalf("profiles in a new catalogue: %+v %v", got, err)
	}
	p, err := st.AddProfile("Photo Journalism", "root")
	if err != nil || p.Name != "photo-journalism" || p.Title != "Photo Journalism" || p.CreatedBy != "root" || p.CreatedAt == 0 {
		t.Fatalf("added: %+v %v", p, err)
	}
	if _, err := st.AddProfile("photo journalism", "root"); !errors.Is(err, ErrProfileExists) {
		t.Fatalf("the same name twice: %v", err)
	}
	for _, bad := range []string{"", "  ", "General", "general", "!!!"} {
		if _, err := st.AddProfile(bad, "root"); err == nil || errors.Is(err, ErrProfileExists) {
			t.Errorf("a profile titled %q: %v", bad, err)
		}
	}
	mustProfile(t, st, "Magazine")
	got, err := st.Profiles()
	if err != nil || len(got) != 2 || got[0].Name != "magazine" || got[1].Name != "photo-journalism" {
		t.Fatalf("listed: %+v %v", got, err)
	}
	if one, err := st.Profile("magazine"); err != nil || one == nil || one.Title != "Magazine" {
		t.Fatalf("found: %+v %v", one, err)
	}
	if none, err := st.Profile("fashion"); err != nil || none != nil {
		t.Fatalf("a profile never added: %+v %v", none, err)
	}
	// one with a judgement stays
	if _, err := st.AddFeedback(rated(ps[0].ID, "ann", "magazine", 7)); err != nil {
		t.Fatal(err)
	}
	if err := st.RemoveProfile("magazine"); !errors.Is(err, ErrProfileInUse) {
		t.Fatalf("removed with a judgement in it: %v", err)
	}
	if err := st.SetRaterProfile("bob", "photo-journalism", "root"); err != nil {
		t.Fatal(err)
	}
	if err := st.ExcludeProfileRater("photo-journalism", "bob", "root"); err != nil {
		t.Fatal(err)
	}
	if err := st.RemoveProfile("photo-journalism"); err != nil {
		t.Fatal(err)
	}
	if got, _ := st.Profiles(); len(got) != 1 || got[0].Name != "magazine" {
		t.Fatalf("after removing one: %+v", got)
	}
	// nothing of it is left behind
	if def, err := st.RaterProfile("bob"); err != nil || def != "" {
		t.Fatalf("bob still rates for a profile removed: %q %v", def, err)
	}
	for _, table := range []string{"profile_models", "profile_scores", "feedback_excluded_raters"} {
		var n int
		if err := st.DB.QueryRow(`SELECT COUNT(*) FROM ` + table + ` WHERE profile = 'photo-journalism'`).Scan(&n); err != nil || n != 0 {
			t.Errorf("%s keeps %d rows of a profile removed (%v)", table, n, err)
		}
	}
	if err := st.RemoveProfile("fashion"); !errors.Is(err, ErrNoProfile) {
		t.Fatalf("removing a profile never added: %v", err)
	}
}

// profileModels registers three models, two in the general blend, and
// gives each a score for every photo.
func profileModels(t *testing.T, st *Store, ps []Photo) {
	t.Helper()
	for _, id := range []string{"a-1", "b-1", "c-1"} {
		if _, err := st.AddAestheticModel(AestheticModel{ID: id, Name: id[:1], Kind: "user", Model: []byte(`{}`)}); err != nil {
			t.Fatal(err)
		}
	}
	if err := st.SetAestheticWeights(map[string]float64{"a-1": 2, "b-1": 1}); err != nil {
		t.Fatal(err)
	}
	for i, p := range ps {
		for m, v := range map[string]float64{"a-1": 4 + float64(i), "b-1": 7, "c-1": 9 - float64(i)} {
			if err := st.AddAestheticScores(m, map[int64]float64{p.ID: v}); err != nil {
				t.Fatal(err)
			}
		}
	}
}

// A new profile starts with the general blend. Its blend is then its own:
// changing it changes the profile's score of every photo and nothing of
// the general taste's.
func TestProfileHasItsOwnBlendAndScores(t *testing.T) {
	st, ps, _ := feedbackFixture(t, 3)
	profileModels(t, st, ps)
	p := mustProfile(t, st, "Photojournalism")
	w, err := st.ProfileWeights(p.Name)
	if err != nil || len(w) != 2 || w["a-1"] != 2 || w["b-1"] != 1 {
		t.Fatalf("a new profile's blend: %v %v", w, err)
	}
	if n, err := st.RefreshProfileScores(p.Name); err != nil || n != 3 {
		t.Fatalf("scored %d photos: %v", n, err)
	}
	for i, ph := range ps {
		sc, err := st.ProfileScores(ph.ID)
		if want := (2*(4+float64(i)) + 7) / 3; err != nil || len(sc) != 1 || math.Abs(sc[p.Name]-want) > 1e-9 {
			t.Fatalf("photo %d in the profile: %v, want %.4f (%v)", i, sc, want, err)
		}
	}
	if n, err := st.RefreshProfileScores(p.Name); err != nil || n != 0 {
		t.Fatalf("worked out again with nothing new: %d changed (%v)", n, err)
	}
	if err := st.SetProfileWeights(p.Name, map[string]float64{"c-1": 1}); err != nil {
		t.Fatal(err)
	}
	if n, err := st.RefreshProfileScores(p.Name); err != nil || n != 3 {
		t.Fatalf("after a new blend %d changed: %v", n, err)
	}
	if sc, _ := st.ProfileScores(ps[1].ID); sc[p.Name] != 8 {
		t.Fatalf("with its own blend: %v", sc)
	}
	// the general blend is as it was
	for _, m := range mustAesthetic(t, st) {
		if want := map[string]float64{"a-1": 2, "b-1": 1}[m.ID]; m.Weight != want || m.Active != (want > 0) {
			t.Fatalf("the general blend followed a profile's: %s active %v ×%g", m.ID, m.Active, m.Weight)
		}
	}
	in, err := st.ProfileModels(p.Name)
	if err != nil || len(in) != 3 {
		t.Fatalf("the models as the profile blends them: %+v %v", in, err)
	}
	for _, m := range in {
		if m.Active != (m.ID == "c-1") || (m.Active && m.Weight != 1) {
			t.Fatalf("in the profile: %s active %v ×%g", m.ID, m.Active, m.Weight)
		}
	}
	// and a change of the general blend leaves the profile's alone
	if err := st.SetAestheticWeights(map[string]float64{"b-1": 5}); err != nil {
		t.Fatal(err)
	}
	if w, _ := st.ProfileWeights(p.Name); len(w) != 1 || w["c-1"] != 1 {
		t.Fatalf("the profile's blend followed the general one: %v", w)
	}
	for name, bad := range map[string]map[string]float64{
		"a model never registered": {"z-9": 1}, "a weight of 0": {"a-1": 0}, "no model": {}, "an infinite weight": {"a-1": math.Inf(1)}} {
		if err := st.SetProfileWeights(p.Name, bad); err == nil {
			t.Errorf("%s was taken for a blend", name)
		}
	}
	if w, _ := st.ProfileWeights(p.Name); len(w) != 1 || w["c-1"] != 1 {
		t.Fatalf("a refused blend changed the blend: %v", w)
	}
	if err := st.SetProfileWeights("fashion", map[string]float64{"a-1": 1}); !errors.Is(err, ErrNoProfile) {
		t.Fatalf("a blend for a profile never added: %v", err)
	}
	// a photo none of the blend's models has scored has no score in the profile
	if _, err := st.DB.Exec(`DELETE FROM aesthetic_scores WHERE photo_id = ? AND model = 'c-1'`, ps[2].ID); err != nil {
		t.Fatal(err)
	}
	if n, err := st.RefreshProfileScores(p.Name); err != nil || n != 1 {
		t.Fatalf("a photo lost its only score: %d changed (%v)", n, err)
	}
	if sc, _ := st.ProfileScores(ps[2].ID); len(sc) != 0 {
		t.Fatalf("a score from no model: %v", sc)
	}
}

func mustAesthetic(t *testing.T, st *Store) []AestheticModel {
	t.Helper()
	ms, err := st.AestheticModels()
	if err != nil {
		t.Fatal(err)
	}
	return ms
}

// A judgement belongs to one profile (the general taste, unless it says).
// Each profile trains on its own: what a rater said of a photo for one
// neither counts in another nor replaces what they said there.
func TestFeedbackBelongsToAProfile(t *testing.T) {
	st, ps, add := feedbackFixture(t, 2)
	pj := mustProfile(t, st, "Photojournalism").Name
	add(ps[0].ID, "ann", 3) // general
	if _, err := st.AddFeedback(rated(ps[0].ID, "ann", pj, 9)); err != nil {
		t.Fatal(err)
	}
	if _, err := st.AddFeedback(rated(ps[1].ID, "pat", pj, 6)); err != nil {
		t.Fatal(err)
	}
	if _, err := st.AddFeedback(rated(ps[0].ID, "ann", "fashion", 5)); !errors.Is(err, ErrNoProfile) {
		t.Fatalf("a judgement for a profile never added: %v", err)
	}
	gen, embs, err := st.LatestFeedback("")
	if err != nil || len(gen) != 1 || len(embs) != 1 || gen[0].Rating.Float64 != 3 || gen[0].Profile != "" {
		t.Fatalf("the general taste trains on: %+v %v", gen, err)
	}
	in, embs, err := st.LatestProfileFeedback(pj, "")
	if err != nil || len(in) != 2 || len(embs) != 2 || in[0].Rating.Float64 != 9 || in[0].Profile != pj || in[1].Rater != "pat" {
		t.Fatalf("the profile trains on: %+v %v", in, err)
	}
	if own, _, _ := st.LatestProfileFeedback(pj, "pat"); len(own) != 1 || own[0].Rater != "pat" {
		t.Fatalf("one rater's in the profile: %+v", own)
	}
	// a later general judgement of the photo is not her judgement of it as photojournalism
	add(ps[0].ID, "ann", 5)
	if in, _, _ := st.LatestProfileFeedback(pj, "ann"); len(in) != 1 || in[0].Rating.Float64 != 9 {
		t.Fatalf("ann's in the profile after a general one: %+v", in)
	}
	if gen, _, _ := st.LatestFeedback("ann"); len(gen) != 1 || gen[0].Rating.Float64 != 5 {
		t.Fatalf("ann's general judgement: %+v", gen)
	}
	by, err := st.PhotoFeedbacks(ps[0].ID, "ann")
	if err != nil || len(by) != 2 || by[""].Rating.Float64 != 5 || by[pj].Rating.Float64 != 9 {
		t.Fatalf("what ann said of the photo, by profile: %+v %v", by, err)
	}
	sum, err := st.FeedbackSummary()
	if err != nil || sum.Photos != 1 || len(sum.Raters) != 1 || sum.Raters[0].Rater != "ann" {
		t.Fatalf("the general summary: %+v %v", sum, err)
	}
	sum, err = st.ProfileFeedbackSummary(pj)
	if err != nil || sum.Photos != 2 || len(sum.Raters) != 2 || sum.Raters[1].Rater != "pat" || sum.Raters[1].Photos != 1 {
		t.Fatalf("the profile's summary: %+v %v", sum, err)
	}
}

// Leaving out is per profile: a judgement, or a rater, left out of one
// profile's training counts as before in the others.
func TestExclusionsArePerProfile(t *testing.T) {
	st, ps, add := feedbackFixture(t, 2)
	pj := mustProfile(t, st, "Photojournalism").Name
	g := add(ps[0].ID, "ann", 3)
	p, err := st.AddFeedback(rated(ps[0].ID, "ann", pj, 9))
	if err != nil {
		t.Fatal(err)
	}
	count := func(profile string) int {
		t.Helper()
		fb, _, err := st.LatestProfileFeedback(profile, "")
		if err != nil {
			t.Fatal(err)
		}
		return len(fb)
	}
	// an id is left out of the taste named, and of no other: one given for
	// another taste is refused, and nothing of the list is left out
	if n, err := st.ExcludeFeedback([]int64{p}, "root"); !errors.Is(err, ErrFeedbackProfile) || n != 0 {
		t.Fatalf("a profile's judgement left out as a general one: %d %v", n, err)
	}
	if n, err := st.ExcludeProfileFeedback(pj, []int64{g}, "root"); !errors.Is(err, ErrFeedbackProfile) || n != 0 {
		t.Fatalf("a general judgement left out as the profile's: %d %v", n, err)
	}
	if n, err := st.ExcludeProfileFeedback(pj, []int64{p, g}, "root"); !errors.Is(err, ErrFeedbackProfile) || n != 0 || count(pj) != 1 || count("") != 1 {
		t.Fatalf("a list with another taste's judgement: %d %v; general %d, profile %d", n, err, count(""), count(pj))
	}
	if _, err := st.ExcludeProfileFeedback("fashion", []int64{p}, "root"); !errors.Is(err, ErrFeedbackProfile) {
		t.Fatalf("left out of a profile there is none of: %v", err)
	}
	if n, err := st.ExcludeProfileFeedback(pj, []int64{p}, "root"); err != nil || n != 1 {
		t.Fatalf("left out %d: %v", n, err)
	}
	if count("") != 1 || count(pj) != 0 {
		t.Fatalf("after leaving the profile's out: general %d, profile %d", count(""), count(pj))
	}
	if ex, err := st.ExcludedProfileFeedback(pj, 10); err != nil || len(ex) != 1 || ex[0].ID != p || ex[0].Profile != pj {
		t.Fatalf("left out of the profile: %+v %v", ex, err)
	}
	if ex, err := st.ExcludedFeedback(10); err != nil || len(ex) != 0 {
		t.Fatalf("left out of the general taste: %+v %v", ex, err)
	}
	if sum, _ := st.ProfileFeedbackSummary(pj); sum.Excluded != 1 {
		t.Fatalf("the profile's summary: %+v", sum)
	}
	if sum, _ := st.FeedbackSummary(); sum.Excluded != 0 {
		t.Fatalf("the general summary: %+v", sum)
	}
	if n, err := st.IncludeFeedback([]int64{p}); !errors.Is(err, ErrFeedbackProfile) || n != 0 || count(pj) != 0 {
		t.Fatalf("a profile's judgement taken back as a general one: %d %v", n, err)
	}
	if n, err := st.IncludeProfileFeedback(pj, []int64{p}); err != nil || n != 1 || count(pj) != 1 {
		t.Fatalf("taken back %d (%v), %d in the profile", n, err, count(pj))
	}
	// a judgement is stale only once its rater judged the photo again for the same profile
	add(ps[0].ID, "ann", 4)
	if n, err := st.ExcludeProfileFeedback(pj, []int64{p}, "root"); err != nil || n != 1 {
		t.Fatalf("a general judgement since made the profile's stale: %d %v", n, err)
	}
	if _, err := st.ExcludeFeedback([]int64{g}, "root"); !errors.Is(err, ErrFeedbackChanged) {
		t.Fatalf("a general judgement replaced since: %v", err)
	}
	st.IncludeProfileFeedback(pj, []int64{p})
	// a rater whole
	if _, err := st.AddFeedback(rated(ps[1].ID, "pat", pj, 6)); err != nil {
		t.Fatal(err)
	}
	if err := st.ExcludeProfileRater(pj, "ann", "root"); err != nil {
		t.Fatal(err)
	}
	if count("") != 1 || count(pj) != 1 {
		t.Fatalf("ann left out of the profile: general %d, profile %d", count(""), count(pj))
	}
	if rs, err := st.ExcludedProfileRaters(pj); err != nil || len(rs) != 1 || rs[0].Rater != "ann" || rs[0].By != "root" {
		t.Fatalf("raters left out of the profile: %+v %v", rs, err)
	}
	if rs, _ := st.ExcludedRaters(); len(rs) != 0 {
		t.Fatalf("raters left out of the general taste: %+v", rs)
	}
	if sum, _ := st.ProfileFeedbackSummary(pj); !sum.Raters[0].Excluded || sum.Raters[1].Excluded {
		t.Fatalf("the profile's raters: %+v", sum.Raters)
	}
	if sum, _ := st.FeedbackSummary(); sum.Raters[0].Excluded {
		t.Fatalf("the general raters: %+v", sum.Raters)
	}
	// asked for by name, hers in the profile are still there for a model of her own
	if own, _, _ := st.LatestProfileFeedback(pj, "ann"); len(own) != 1 {
		t.Fatalf("ann's own in the profile: %+v", own)
	}
	// left out of the general taste too: two decisions, taken back one by one
	if err := st.ExcludeRater("ann", "sam"); err != nil {
		t.Fatal(err)
	}
	if count("") != 0 || count(pj) != 1 {
		t.Fatalf("ann left out of both: general %d, profile %d", count(""), count(pj))
	}
	if err := st.IncludeProfileRater(pj, "ann"); err != nil {
		t.Fatal(err)
	}
	if rs, _ := st.ExcludedRaters(); count("") != 0 || count(pj) != 2 || len(rs) != 1 || rs[0].By != "sam" {
		t.Fatalf("taken back into the profile alone: general %d, profile %d, %+v", count(""), count(pj), rs)
	}
}

// A catalogue from before profiles keeps the raters it left out (of the
// general taste, the only one there was), and its judgements are general.
func TestOpenUpgradesFeedbackToProfiles(t *testing.T) {
	path := filepath.Join(t.TempDir(), "old.db")
	st, err := Open(path)
	if err != nil {
		t.Fatal(err)
	}
	r := &Result{Photo: Photo{Path: "/a/1.jpg", Size: 1, MTime: 7, Fingerprint: "one", Version: SchemaVersion}}
	if err := st.Save([]*Result{r}); err != nil {
		t.Fatal(err)
	}
	for _, q := range []string{
		`DROP TABLE feedback_excluded_raters`,
		`CREATE TABLE feedback_excluded_raters (rater TEXT PRIMARY KEY, by TEXT NOT NULL, at INTEGER NOT NULL)`,
		`INSERT INTO feedback_excluded_raters (rater, by, at) VALUES ('zed', 'root', 77)`,
		`DROP TABLE aesthetic_feedback`,
		`CREATE TABLE aesthetic_feedback (id INTEGER PRIMARY KEY, photo_id INTEGER NOT NULL REFERENCES photos(id) ON DELETE CASCADE,
			rater TEXT NOT NULL, rating REAL, verdict TEXT, shown REAL, models TEXT, created_at INTEGER NOT NULL,
			excluded_at INTEGER NOT NULL DEFAULT 0, excluded_by TEXT NOT NULL DEFAULT '')`,
		`INSERT INTO aesthetic_feedback (photo_id, rater, rating, created_at) VALUES (1, 'ann', 8, 5)`,
		`INSERT INTO photo_clip (photo_id, clip) VALUES (1, zeroblob(1024))`,
		`DROP TABLE aesthetic_profiles`, `DROP TABLE profile_models`, `DROP TABLE profile_scores`, `DROP TABLE rater_profiles`,
	} {
		if _, err := st.DB.Exec(q); err != nil {
			t.Fatalf("%s: %v", q, err)
		}
	}
	st.Close()
	for range 2 { // and the upgrade is made once
		if st, err = Open(path); err != nil {
			t.Fatal(err)
		}
		if rs, err := st.ExcludedRaters(); err != nil || len(rs) != 1 || rs[0].Rater != "zed" || rs[0].By != "root" || rs[0].At != 77 {
			t.Fatalf("raters left out before: %+v %v", rs, err)
		}
		if fb, _, err := st.LatestFeedback(""); err != nil || len(fb) != 1 || fb[0].Profile != "" || fb[0].Rating.Float64 != 8 {
			t.Fatalf("judgements from before: %+v %v", fb, err)
		}
		st.Close()
	}
	if st, err = Open(path); err != nil {
		t.Fatal(err)
	}
	defer st.Close()
	pj := mustProfile(t, st, "Photojournalism").Name
	if err := st.ExcludeProfileRater(pj, "zed", "sam"); err != nil {
		t.Fatal(err)
	}
	if rs, _ := st.ExcludedRaters(); len(rs) != 1 || rs[0].By != "root" {
		t.Fatalf("leaving zed out of a profile replaced the general decision: %+v", rs)
	}
	if rs, _ := st.ExcludedProfileRaters(pj); len(rs) != 1 || rs[0].By != "sam" {
		t.Fatalf("left out of the profile: %+v", rs)
	}
}

// A rater's judgements go to the profile set for them, until they choose
// another; the judgements they gave before can be moved there with them.
func TestRaterProfile(t *testing.T) {
	st, ps, add := feedbackFixture(t, 3)
	pj := mustProfile(t, st, "Photojournalism").Name
	if def, err := st.RaterProfile("pat"); err != nil || def != "" {
		t.Fatalf("a rater nobody set a profile for: %q %v", def, err)
	}
	if err := st.SetRaterProfile("pat", "fashion", "root"); !errors.Is(err, ErrNoProfile) {
		t.Fatalf("a profile never added: %v", err)
	}
	if err := st.SetRaterProfile("pat", pj, "root"); err != nil {
		t.Fatal(err)
	}
	if def, _ := st.RaterProfile("pat"); def != pj {
		t.Fatalf("pat rates for %q", def)
	}
	if all, err := st.RaterProfiles(); err != nil || len(all) != 1 || all[0].Rater != "pat" || all[0].Profile != pj || all[0].By != "root" {
		t.Fatalf("listed: %+v %v", all, err)
	}
	// what pat said before, as general judgements: two photos, one judged twice, one left out
	add(ps[0].ID, "pat", 2)
	add(ps[0].ID, "pat", 8)
	out := add(ps[1].ID, "pat", 1)
	add(ps[2].ID, "ann", 5)
	if _, err := st.ExcludeFeedback([]int64{out}, "root"); err != nil {
		t.Fatal(err)
	}
	n, err := st.MoveFeedback("pat", "", pj)
	if err != nil || n != 2 {
		t.Fatalf("moved pat's judgements of %d photos: %v", n, err)
	}
	if gen, _, _ := st.LatestFeedback(""); len(gen) != 1 || gen[0].Rater != "ann" {
		t.Fatalf("left in the general taste: %+v", gen)
	}
	if in, _, _ := st.LatestProfileFeedback(pj, ""); len(in) != 1 || in[0].Rating.Float64 != 8 {
		t.Fatalf("in the profile: %+v", in)
	}
	if ex, _ := st.ExcludedProfileFeedback(pj, 10); len(ex) != 1 || ex[0].ID != out {
		t.Fatalf("the one left out moved as left out: %+v", ex)
	}
	if n, err := st.MoveFeedback("pat", "", pj); err != nil || n != 0 {
		t.Fatalf("moved twice: %d %v", n, err)
	}
	if _, err := st.MoveFeedback("pat", pj, "fashion"); !errors.Is(err, ErrNoProfile) {
		t.Fatalf("moved to a profile never added: %v", err)
	}
	// back to the general taste
	if err := st.SetRaterProfile("pat", "", "root"); err != nil {
		t.Fatal(err)
	}
	if def, _ := st.RaterProfile("pat"); def != "" {
		t.Fatalf("pat still rates for %q", def)
	}
	if all, _ := st.RaterProfiles(); len(all) != 0 {
		t.Fatalf("listed after: %+v", all)
	}
}

// The profile scores worked out with a photo are saved with it, and those
// from before go when its content changes.
func TestSaveKeepsProfileScoresWithThePhoto(t *testing.T) {
	st, _ := flagFixture(t, 0)
	pj := mustProfile(t, st, "Photojournalism").Name
	save := func(fp string, scores map[string]float64) int64 {
		t.Helper()
		r := &Result{Photo: Photo{Path: "/s/1.jpg", Size: 1, MTime: 1, Fingerprint: fp, Version: SchemaVersion}, ProfileScores: scores}
		if err := st.Save([]*Result{r}); err != nil {
			t.Fatal(err)
		}
		return r.Photo.ID
	}
	id := save("one", map[string]float64{pj: 6.5})
	if sc, err := st.ProfileScores(id); err != nil || len(sc) != 1 || sc[pj] != 6.5 {
		t.Fatalf("saved with the photo: %v %v", sc, err)
	}
	// indexed again without an embedding, the same content: what it had still holds
	save("one", nil)
	if sc, _ := st.ProfileScores(id); sc[pj] != 6.5 {
		t.Fatalf("the same content indexed again: %v", sc)
	}
	save("one", map[string]float64{pj: 7})
	if sc, _ := st.ProfileScores(id); sc[pj] != 7 {
		t.Fatalf("scored again: %v", sc)
	}
	save("two", nil)
	if sc, _ := st.ProfileScores(id); len(sc) != 0 {
		t.Fatalf("another picture at the path kept the first one's score: %v", sc)
	}
}

// A deleted photo's judgements come back in the profiles they were given
// for.
func TestRestoreKeepsAJudgementsProfile(t *testing.T) {
	st, ps := flagFixture(t, 0)
	_ = ps
	pj := mustProfile(t, st, "Photojournalism").Name
	r := &Result{Photo: Photo{Path: "/pics/a.jpg", Size: 10, MTime: 100, Fingerprint: "0123456789abcdef0123456789abcdef", Version: SchemaVersion}}
	if err := st.Save([]*Result{r}); err != nil {
		t.Fatal(err)
	}
	if _, err := st.AddFeedback(rated(r.Photo.ID, "ann", pj, 8)); err != nil {
		t.Fatal(err)
	}
	if _, err := st.AddFeedback(rated(r.Photo.ID, "ann", "", 4)); err != nil {
		t.Fatal(err)
	}
	if err := st.SetFlag(0, r.Photo.ID, FlagDelete); err != nil {
		t.Fatal(err)
	}
	if _, err := st.MovedToDelete(r.Photo.ID, r.Photo.Path, "/trash/pics/a.jpg", "root"); err != nil {
		t.Fatal(err)
	}
	ds, _, err := st.DeletedPhotos(10, 0)
	if err != nil || len(ds) != 1 {
		t.Fatalf("%v %v", ds, err)
	}
	if err := st.RequestRestore(ds[0].ID, "root"); err != nil {
		t.Fatal(err)
	}
	if err := st.MovedBack(ds[0].ID, "root"); err != nil {
		t.Fatal(err)
	}
	again := &Result{Photo: Photo{Path: r.Photo.Path, Size: 10, MTime: 100, Fingerprint: r.Photo.Fingerprint, Version: SchemaVersion}}
	if err := st.Save([]*Result{again}); err != nil {
		t.Fatal(err)
	}
	by, err := st.PhotoFeedbacks(again.Photo.ID, "ann")
	if err != nil || len(by) != 2 || by[pj].Rating.Float64 != 8 || by[""].Rating.Float64 != 4 {
		t.Fatalf("back with the photo: %+v %v", by, err)
	}
}

// AssignRater says where a rater's ratings go from now on and, if asked,
// moves there the ones they gave until now, as one change: if the move
// fails the rater is not assigned either, so trying again moves them.
func TestAssignRaterIsOneChange(t *testing.T) {
	st, ps, add := feedbackFixture(t, 3)
	pj := mustProfile(t, st, "Photojournalism").Name
	add(ps[0].ID, "pat", 2)
	add(ps[1].ID, "pat", 8)
	add(ps[2].ID, "ann", 5)
	in := func(profile string) int {
		t.Helper()
		fb, _, err := st.LatestProfileFeedback(profile, "pat")
		if err != nil {
			t.Fatal(err)
		}
		return len(fb)
	}
	if _, _, err := st.AssignRater("pat", "fashion", "root", true); !errors.Is(err, ErrNoProfile) {
		t.Fatalf("a profile never added: %v", err)
	}
	if _, _, err := st.AssignRater(" ", pj, "root", false); err == nil {
		t.Fatal("no rater named")
	}
	// the move fails (as a full disk would make it): nothing changes
	if _, err := st.DB.Exec(`CREATE TRIGGER no_move BEFORE UPDATE OF profile ON aesthetic_feedback BEGIN SELECT RAISE(ABORT, 'the move failed'); END`); err != nil {
		t.Fatal(err)
	}
	if _, _, err := st.AssignRater("pat", pj, "root", true); err == nil || !strings.Contains(err.Error(), "the move failed") {
		t.Fatalf("the failed move: %v", err)
	}
	if def, _ := st.RaterProfile("pat"); def != "" || in("") != 2 || in(pj) != 0 {
		t.Fatalf("after a failed move pat rates for %q, with %d general and %d profile judgements", def, in(""), in(pj))
	}
	if _, err := st.DB.Exec(`DROP TRIGGER no_move`); err != nil {
		t.Fatal(err)
	}
	// trying again moves them
	from, n, err := st.AssignRater("pat", pj, "root", true)
	if err != nil || from != "" || n != 2 {
		t.Fatalf("assigned from %q, moved %d: %v", from, n, err)
	}
	if def, _ := st.RaterProfile("pat"); def != pj || in("") != 0 || in(pj) != 2 {
		t.Fatalf("pat rates for %q, with %d general and %d profile judgements", def, in(""), in(pj))
	}
	if all, _ := st.RaterProfiles(); len(all) != 1 || all[0].By != "root" {
		t.Fatalf("listed: %+v", all)
	}
	// the same again: nothing to move; without the move, only the assignment
	if from, n, err := st.AssignRater("pat", pj, "root", true); err != nil || from != pj || n != 0 {
		t.Fatalf("assigned twice: from %q, moved %d, %v", from, n, err)
	}
	if from, n, err := st.AssignRater("pat", "", "root", false); err != nil || from != pj || n != 0 || in(pj) != 2 {
		t.Fatalf("back to general without the move: from %q, moved %d, %v", from, n, err)
	}
	if def, _ := st.RaterProfile("pat"); def != "" {
		t.Fatalf("pat still rates for %q", def)
	}
	// ann's stay where they are throughout
	if fb, _, _ := st.LatestProfileFeedback("", "ann"); len(fb) != 1 {
		t.Fatalf("ann's: %+v", fb)
	}
}

// A judgement is never saved for a profile that is being removed at the
// same moment: either it is saved and the profile stays (it has a
// judgement), or the profile goes and the judgement is refused.
func TestJudgementAndRemovalDoNotCross(t *testing.T) {
	st, ps, _ := feedbackFixture(t, 1)
	for i := 0; i < 150; i++ {
		name := mustProfile(t, st, fmt.Sprintf("Round %d", i)).Name
		start := make(chan struct{})
		done := make(chan error, 2)
		go func() {
			<-start
			_, err := st.AddFeedback(rated(ps[0].ID, "ann", name, 5))
			done <- err
		}()
		go func() {
			<-start
			err := st.RemoveProfile(name)
			if errors.Is(err, ErrProfileInUse) {
				err = nil
			}
			done <- err
		}()
		close(start)
		for k := 0; k < 2; k++ {
			if err := <-done; err != nil && !errors.Is(err, ErrNoProfile) {
				t.Fatalf("round %d: %v", i, err)
			}
		}
	}
	var orphans int
	if err := st.DB.QueryRow(`SELECT COUNT(*) FROM aesthetic_feedback WHERE profile != '' AND profile NOT IN (SELECT name FROM aesthetic_profiles)`).Scan(&orphans); err != nil {
		t.Fatal(err)
	}
	if orphans != 0 {
		t.Fatalf("%d judgements were saved for a profile removed at the same moment", orphans)
	}
}
