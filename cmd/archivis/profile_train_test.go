package main

import (
	"database/sql"
	"errors"
	"flag"
	"fmt"
	"math/rand"
	"path/filepath"
	"strings"
	"testing"

	"github.com/auteursoft/archivis/internal/indexer"
	"github.com/auteursoft/archivis/internal/ml"
	"github.com/auteursoft/archivis/internal/store"
	"github.com/auteursoft/archivis/internal/vindex"
)

// tasteData is a catalogue (in a temporary data folder) of n photos that
// differ in something people have a taste for, with the profile
// Photojournalism: ann and bob rate for the general taste and like it,
// pat and pia rate for the profile and like its opposite.
func tasteData(t *testing.T, n int) *globals {
	t.Helper()
	data := t.TempDir()
	t.Setenv("ARCHIVIS_DATA", data)
	st, err := store.Open(indexer.Layout{Dir: data}.DB())
	if err != nil {
		t.Fatal(err)
	}
	defer st.Close()
	rng := rand.New(rand.NewSource(5))
	builtin := ml.DefaultAesthetic()
	taste := make([]float32, ml.EmbedDim)
	taste[7] = 1
	var rs []*store.Result
	var xs [][]float32
	for i := 0; i < n; i++ {
		x := make([]float32, ml.EmbedDim)
		for j := range x {
			x[j] = float32(rng.NormFloat64())
		}
		x = ml.Normalize(x)
		x[7] += 0.5 * float32(rng.NormFloat64())
		x = vindex.DecodeF16(vindex.EncodeF16(ml.Normalize(x)))
		xs = append(xs, x)
		rs = append(rs, &store.Result{Photo: store.Photo{Path: filepath.Join("/t", fmt.Sprintf("%03d.jpg", i)), Size: 1, MTime: 1,
			Fingerprint: fmt.Sprintf("%032x", 700+i), Version: store.SchemaVersion, Overall: float64(n - i), CLIP: vindex.EncodeF16(x)}})
	}
	if err := st.Save(rs); err != nil {
		t.Fatal(err)
	}
	if _, err := indexer.SyncAesthetics(st, builtin); err != nil {
		t.Fatal(err)
	}
	if _, err := indexer.CreateProfile(st, "Photojournalism", "root"); err != nil {
		t.Fatal(err)
	}
	for i, r := range rs {
		rater, profile, sign := []string{"ann", "bob"}[i/2%2], "", 1.0
		if i%2 == 1 {
			rater, profile, sign = []string{"pat", "pia"}[i/2%2], "photojournalism", -1.0
		}
		y := float64(builtin.Score(xs[i])) + sign*3*float64(ml.Dot(taste, xs[i])) + 0.3*rng.NormFloat64()
		if _, err := st.AddFeedback(store.Feedback{PhotoID: r.Photo.ID, Rater: rater, Profile: profile,
			Rating: sql.NullFloat64{Float64: min(max(y, 0), 10), Valid: true}}); err != nil {
			t.Fatal(err)
		}
	}
	return &globals{data: data}
}

// aesthetic train --profile fits a model to the judgements given for that
// profile, reports how it does on judgements held out, and adds it to the
// profile's blend, not the general one; --dry-run saves nothing; it waits
// for an index run as training the general model does.
func TestTrainForAProfile(t *testing.T) {
	g := tasteData(t, 400)
	out := mustAesthetic(t, g, "train", "--profile", "photojournalism", "--dry-run")
	for _, want := range []string{"trained photojournalism-", "on 200 judgements", "for the profile photojournalism", "current blend", "new model", "dry run: nothing saved"} {
		if !strings.Contains(out, want) {
			t.Errorf("dry run lacks %q:\n%s", want, out)
		}
	}
	withStore(t, g, func(st *store.Store) {
		if ms := mustList(t, st); len(ms) != 1 {
			t.Fatalf("the dry run saved a model: %d", len(ms))
		}
	})
	// under an index run: refused, unless nothing is saved
	unlock, err := indexer.LockIndex(g.data)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := aesthetic(t, g, "train", "--profile", "photojournalism"); !errors.Is(err, indexer.ErrIndexRunning) {
		t.Fatalf("trained during an index run: %v", err)
	}
	unlock()
	out = mustAesthetic(t, g, "train", "--profile", "photojournalism")
	if !strings.Contains(out, "saved and added to the blend of the profile photojournalism") || !strings.Contains(out, "its scores updated") {
		t.Fatalf("train:\n%s", out)
	}
	var trained string
	withStore(t, g, func(st *store.Store) {
		for _, m := range mustList(t, st) {
			if m.Kind == "user" {
				trained = m.ID
			}
			if m.Active != (m.Kind == "builtin") {
				t.Fatalf("the general blend changed: %s active %v", m.ID, m.Active)
			}
		}
		if w, _ := st.ProfileWeights("photojournalism"); w[trained] <= 0 {
			t.Fatalf("the profile's blend: %v", w)
		}
	})
	if !strings.HasPrefix(trained, "photojournalism-") {
		t.Fatalf("the model is called %q", trained)
	}
	if out := mustAesthetic(t, g, "models", "--profile", "photojournalism"); !strings.Contains(out, trained) || !strings.Contains(out, "given for the profile photojournalism") {
		t.Fatalf("the profile's models:\n%s", out)
	}
	// one rater's, named after both; and a profile there is none of
	if out := mustAesthetic(t, g, "train", "--profile", "photojournalism", "--rater", "pat", "--dry-run"); !strings.Contains(out, "trained photojournalism-pat-") || !strings.Contains(out, "on 100 judgements") {
		t.Fatalf("pat's:\n%s", out)
	}
	if _, err := aesthetic(t, g, "train", "--profile", "fashion", "--dry-run"); !errors.Is(err, store.ErrNoProfile) {
		t.Fatalf("a profile there is none of: %v", err)
	}
	// the general taste: its own judgements, its own blend
	if out := mustAesthetic(t, g, "train", "--dry-run"); !strings.Contains(out, "trained user-") || !strings.Contains(out, "on 200 judgements") || strings.Contains(out, "profile") {
		t.Fatalf("general:\n%s", out)
	}
	// --min counts the judgements given for the profile
	if out, _ := stdout(t, func() error {
		return runAesthetic(g, []string{"train", "--profile", "photojournalism", "--min", "1000", "--dry-run"})
	}); strings.Contains(out, "saved") {
		t.Fatalf("trained on fewer than --min:\n%s", out)
	}
}

// list --sort aesthetic:PROFILE lists by that profile's score; a profile
// there is none of is refused, with the profiles there are.
func TestListSortsByProfile(t *testing.T) {
	g := tasteData(t, 40)
	var want []string
	withStore(t, g, func(st *store.Store) {
		// the profile's own scores, against the photos' order by overall
		if _, err := st.DB.Exec(`UPDATE profile_scores SET score = (SELECT 10 - overall / 4.0 FROM photos WHERE id = photo_id)`); err != nil {
			t.Fatal(err)
		}
		ps, _, err := st.Browse(store.Filter{Sort: "worst", Limit: 5})
		if err != nil {
			t.Fatal(err)
		}
		for _, p := range ps {
			want = append(want, p.Path)
		}
	})
	list := func(args ...string) (string, error) {
		return stdout(t, func() error { return runList(g, append([]string{"--format", "paths", "--limit", "5"}, args...)) })
	}
	out, err := list("--sort", "aesthetic:photojournalism")
	if err != nil {
		t.Fatal(err)
	}
	if got := strings.Fields(out); strings.Join(got, " ") != strings.Join(want, " ") {
		t.Fatalf("list by the profile:\n got %v\nwant %v", got, want)
	}
	if _, err := list("--sort", "aesthetic:fashion"); err == nil || !strings.Contains(err.Error(), "fashion") || !strings.Contains(err.Error(), "photojournalism") {
		t.Fatalf("a profile there is none of: %v", err)
	}
	if out, err := list("--sort", "aesthetic"); err != nil || len(strings.Fields(out)) != 5 {
		t.Fatalf("the general sort: %v\n%s", err, out)
	}
	// --sort's help names the choice, and still reads "-sort string"
	fs := newFlagSet("list", "")
	filterFlags(fs)
	if name, usage := flag.UnquoteUsage(fs.Lookup("sort")); name != "string" || !strings.Contains(usage, "aesthetic:PROFILE") {
		t.Fatalf("--sort's help: -sort %s: %s", name, usage)
	}
}
