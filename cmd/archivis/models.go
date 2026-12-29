package main

import (
	"fmt"
	"io"
	"os"
	"strings"

	"github.com/auteursoft/archivis/internal/indexer"
	"github.com/auteursoft/archivis/internal/ml"
	"github.com/auteursoft/archivis/internal/store"
)

const modelsHelp = `What learns from your feedback, and how to refine it (also the web
interface's Models page):
  models            the models, what each learns from and how much
                    feedback it has, and the commands that refine them`

func runModels(g *globals, args []string) error {
	fs := newFlagSet("models", modelsHelp)
	g.register(fs)
	if pos := parseInterleaved(fs, args); len(pos) > 0 {
		return fmt.Errorf("usage: archivis models")
	}
	if err := os.MkdirAll(g.data, 0o755); err != nil {
		return err
	}
	st, err := store.Open(indexer.Layout{Dir: g.data}.DB())
	if err != nil {
		return err
	}
	defer st.Close()
	if _, err := indexer.SyncAesthetics(st, ml.DefaultAesthetic()); err != nil {
		return fmt.Errorf("aesthetic models: %w", err)
	}
	return modelsReport(st, os.Stdout)
}

func modelsReport(st *store.Store, w io.Writer) error {
	sum, err := st.FeedbackSummary()
	if err != nil {
		return err
	}
	ms, err := st.AestheticModels()
	if err != nil {
		return err
	}
	fmt.Fprintln(w, "LEARN FROM FEEDBACK")
	fmt.Fprintf(w, "\naesthetic score: learns from ratings and verdicts on photo pages\n")
	var raters []string
	for _, r := range sum.Raters {
		x := fmt.Sprintf("%s %d", r.Rater, r.Photos)
		if r.Excluded {
			x += " (left out)"
		}
		raters = append(raters, x)
	}
	fmt.Fprintf(w, "  feedback: %d photos judged", sum.Photos)
	if len(raters) > 0 {
		fmt.Fprintf(w, " (%s)", strings.Join(raters, ", "))
	}
	if sum.Excluded > 0 {
		fmt.Fprintf(w, "; %d judgements left out", sum.Excluded)
	}
	fmt.Fprintln(w)
	for _, m := range ms {
		if !m.Active {
			continue
		}
		note := indexer.MetricsNote(m.Metrics)
		if note != "" {
			note = "; " + note
		}
		fmt.Fprintf(w, "  in the blend: %s (%s, weight %.3g%s)\n", m.ID, m.Kind, m.Weight, note)
	}
	fmt.Fprintln(w, "  refine:  archivis aesthetic train [--dry-run]    (fits a model to the feedback; joins the blend if better)")
	fmt.Fprintln(w, "  drift:   archivis aesthetic suspects             (judgements and raters that pull it the wrong way)")
	fmt.Fprintln(w, "           archivis aesthetic exclude ID... | --rater NAME, then train again")
	fmt.Fprintln(w, "  blend:   archivis aesthetic models, archivis aesthetic use ID[=WEIGHT]...")
	// the profiles: tastes of their own beside the general one
	profiles, err := st.Profiles()
	if err != nil {
		return err
	}
	for _, p := range profiles {
		sum, err := st.ProfileFeedbackSummary(p.Name)
		if err != nil {
			return err
		}
		var raters []string
		for _, r := range sum.Raters {
			x := fmt.Sprintf("%s %d", r.Rater, r.Photos)
			if r.Excluded {
				x += " (left out)"
			}
			raters = append(raters, x)
		}
		fmt.Fprintf(w, "  profile %s: %d photos judged", p.Name, sum.Photos)
		if len(raters) > 0 {
			fmt.Fprintf(w, " (%s)", strings.Join(raters, ", "))
		}
		if sum.Excluded > 0 {
			fmt.Fprintf(w, "; %d judgements left out", sum.Excluded)
		}
		fmt.Fprintln(w)
	}
	fmt.Fprintln(w, "  profiles: archivis aesthetic profiles            (more than one taste: photojournalism, magazine)")
	if len(profiles) > 0 {
		fmt.Fprintln(w, "           add --profile NAME to models, use, suspects, exclude, include, excluded")
	}
	labels, err := st.AllManualLabels()
	if err != nil {
		return err
	}
	auto, err := st.AutoLabelled()
	if err != nil {
		return err
	}
	people, err := st.People()
	if err != nil {
		return err
	}
	v := st.GetSettings()
	fmt.Fprintf(w, "\npeople (auto-labelling): learns from faces named by hand\n")
	fmt.Fprintf(w, "  feedback: %d people, %d faces named by hand; %d faces labelled automatically\n", len(people), len(labels), len(auto))
	fmt.Fprintf(w, "  matching: %d%% alike, %d points ahead of the next person (archivis settings set match_threshold|match_margin)\n", v.MatchThreshold, v.MatchMargin)
	fmt.Fprintln(w, "  refine:  archivis people match                  (the nightly index does this too)")
	fmt.Fprintln(w, "  drift:   archivis people suspects               (named faces that may be misnamed)")
	fmt.Fprintln(w, "           archivis people unlabel FACE_ID..., then archivis people match")
	fmt.Fprintln(w, "\nFIXED (not trained here)")
	fmt.Fprintln(w, "  CLIP     search, similar photos, categories, memes; edit DATA/categories.txt, then archivis retag")
	fmt.Fprintln(w, "  MUSIQ    the learned half of the technical score")
	fmt.Fprintln(w, "  faces    finding faces and telling them apart (InsightFace)")
	return nil
}
