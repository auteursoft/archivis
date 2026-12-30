package main

import (
	"errors"
	"fmt"
	"math"
	"os"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/auteursoft/archivis/internal/indexer"
	"github.com/auteursoft/archivis/internal/ml"
	"github.com/auteursoft/archivis/internal/store"
)

// aestheticHelp is the command's help (archivis aesthetic -h).
const aestheticHelp = `Aesthetic models: every model a catalogue has used is kept, with its
score for every photo; the aesthetic score shown is a weighted blend of the
active models.
  aesthetic models                list models, blend weights and feedback
  aesthetic train                 fit a model to the ratings and verdicts given
                                  on photo pages; it joins the blend only if it
                                  predicts held-out judgements better
  aesthetic use ID[=WEIGHT]...    set the blend (IDs may be abbreviated)
  aesthetic import FILE           register a model JSON {"name","w","b"}
  aesthetic export ID             print a model's JSON
  aesthetic suspects              judgements and raters that pull the model
                                  the wrong way (what the others' predict
                                  far from them; raters whose judgements make
                                  predictions of the others' worse; leaving a
                                  rater out is recommended only when the others
                                  together have more judgements)
  aesthetic exclude ID...         leave judgements out of training (the IDs
  aesthetic exclude --rater NAME  suspects lists), or every one of a rater;
                                  an ID whose rater has judged the photo
                                  again since is refused
  aesthetic include ID...         take them back (or --rater NAME)
  aesthetic excluded              list what is left out
Profiles are named tastes beside the general one (photojournalism,
magazine), each with its own blend, its own score for every photo and its
own judgements:
  aesthetic profiles              list them: blend, judgements, raters
  aesthetic profile add NAME      add one; its blend starts as the general one
  aesthetic profile remove NAME   remove one no judgement was given for
  aesthetic profile assign RATER PROFILE [--move]
                                  RATER's ratings are given for PROFILE from
                                  now on ("general": the general taste),
                                  unless they choose another when rating;
                                  --move takes there the ones they gave for
                                  the profile they rated for until now
  --profile NAME                  models, train, use, suspects, exclude,
                                  include and excluded then work on that
                                  profile (default: the general taste); an ID
                                  given for another taste is refused; train
                                  fits a model to the judgements given for the
                                  profile and adds it to the profile's blend
                                  if it predicts them better
Also on the web interface's Models page.`

func runAesthetic(g *globals, args []string) error {
	fs := newFlagSet("aesthetic", aestheticHelp)
	rater := fs.String("rater", "", "train: use only this rater's judgements (default: everyone's); exclude, include: every judgement of this rater")
	name := fs.String("name", "", "train: name of the new model (default: the rater, or \"user\"; with --profile, the profile and the rater)")
	minN := fs.Int("min", 20, "train: minimum number of judgements")
	dry := fs.Bool("dry-run", false, "train: evaluate and report, but do not save the model")
	force := fs.Bool("force", false, "train: add the model to the blend even if it is not better")
	profile := fs.String("profile", "", "models, train, use, suspects, exclude, include, excluded: the aesthetic profile to work on (default: the general taste)")
	move := fs.Bool("move", false, "profile assign: also move the ratings the rater gave until now")
	g.register(fs)
	pos := parseInterleaved(fs, args)
	if len(pos) == 0 {
		pos = []string{"models"}
	}
	// The database alone: these commands need no vector index.
	if err := os.MkdirAll(g.data, 0o755); err != nil {
		return err
	}
	// Adding a profile under a running index would leave it scoring new
	// photos without the profile until its next run.
	adds := pos[0] == "profile" && len(pos) > 1 && pos[1] == "add"
	if pos[0] == "use" || (pos[0] == "train" && !*dry) || adds {
		// Changing the blend under a running index would leave it scoring
		// new photos with the previous models until its next run.
		unlock, err := indexer.LockIndex(g.data)
		if errors.Is(err, indexer.ErrIndexRunning) {
			if adds {
				return fmt.Errorf("%w: run `aesthetic profile add` when it has finished", err)
			}
			return fmt.Errorf("%w: run `aesthetic %s` when it has finished (--dry-run works meanwhile)", err, pos[0])
		}
		if err != nil {
			return err
		}
		defer unlock()
	}
	st, err := store.Open(indexer.Layout{Dir: g.data}.DB())
	if err != nil {
		return err
	}
	defer st.Close()
	if _, err := indexer.SyncAesthetics(st, ml.DefaultAesthetic()); err != nil {
		return fmt.Errorf("aesthetic models: %w", err)
	}
	// the profile to work on ("": the general taste)
	in := store.ProfileKey(*profile)
	if in != "" {
		if p, err := st.Profile(in); err != nil {
			return err
		} else if p == nil {
			return fmt.Errorf("%w %q (archivis aesthetic profiles lists them)", store.ErrNoProfile, in)
		}
	}
	// what a command to run next needs added, to work on the same profile
	also := ""
	if in != "" {
		also = " --profile " + in
	}
	switch pos[0] {
	case "models":
		if len(pos) != 1 {
			return fmt.Errorf("usage: aesthetic models [--profile NAME]")
		}
		return listAesthetic(st, in)
	case "profiles":
		if len(pos) != 1 {
			return fmt.Errorf("usage: aesthetic profiles")
		}
		return listProfiles(st)
	case "profile":
		return runProfile(st, pos[1:], *move)
	case "train":
		if len(pos) != 1 {
			return fmt.Errorf("usage: aesthetic train [--profile NAME] [--rater NAME] [--name NAME] [--dry-run] [--force]")
		}
		// the profile's own judgements, from its own blend
		res, err := indexer.TrainProfile(st, in, *rater, indexer.TrainOptions{Name: *name, MinSamples: *minN})
		if err != nil {
			return err
		}
		given := ""
		if in != "" {
			given = " given for the profile " + in
		}
		fmt.Printf("trained %s on %d judgements%s (%d ratings, %d verdicts), λ=%g\n",
			res.Model.ID, res.Samples, given, res.Ratings, res.Samples-res.Ratings, res.Lambda)
		fmt.Printf("on judgements held out from fitting:\n")
		fmt.Printf("  %-28s error %.2f points%s\n", "current blend", res.PriorRMSE, rho(res.PriorRho))
		fmt.Printf("  %-28s error %.2f points%s\n", "new model", res.RMSE, rho(res.Rho))
		if res.Mix > 0 && res.Mix < 1 {
			fmt.Printf("  %-28s error %.2f points%s\n", fmt.Sprintf("blend with %.0f%% new model", res.Mix*100), res.BlendRMSE, rho(res.BlendRho))
		}
		switch {
		case *dry:
			fmt.Println("dry run: nothing saved")
			return nil
		case res.Better || *force:
			if err := indexer.SaveTrainedFor(st, in, res, true); err != nil {
				return err
			}
			if in != "" {
				fmt.Printf("saved and added to the blend of the profile %s; its scores updated (%s)\n", in, weightsText(res.Weights))
				break
			}
			fmt.Printf("saved and added to the blend; aesthetic scores updated (%s)\n", weightsText(res.Weights))
		default:
			if err := indexer.SaveTrainedFor(st, in, res, false); err != nil {
				return err
			}
			fmt.Println("saved but not added to the blend: it is not clearly better yet (more judgements help;",
				"--force adds it anyway, or `aesthetic use"+also+"` later)")
		}
		return nil
	case "use":
		if len(pos) < 2 {
			return fmt.Errorf("usage: aesthetic use ID[=WEIGHT]...")
		}
		weights := map[string]float64{}
		for _, a := range pos[1:] {
			idText, wText, hasW := strings.Cut(a, "=")
			id, err := findAesthetic(st, idText)
			if err != nil {
				return err
			}
			w := 1.0
			if hasW {
				if w, err = strconv.ParseFloat(wText, 64); err != nil || !(w > 0) || math.IsInf(w, 0) {
					return fmt.Errorf("%s: weight must be a positive number", a)
				}
			}
			weights[id] = w
		}
		if err := indexer.ActivateProfile(st, in, weights); err != nil {
			return err
		}
		if in != "" {
			fmt.Printf("blend set for the profile %s; its scores updated (%s)\n", in, weightsText(weights))
			return nil
		}
		fmt.Printf("blend set; aesthetic scores updated (%s)\n", weightsText(weights))
		return nil
	case "import":
		if len(pos) != 2 {
			return fmt.Errorf("usage: aesthetic import FILE")
		}
		b, err := os.ReadFile(pos[1])
		if err != nil {
			return err
		}
		a, err := ml.ParseAesthetic(b)
		if err != nil {
			return err
		}
		added, err := st.AddAestheticModel(store.AestheticModel{ID: a.ID, Name: a.Name, Kind: "imported", Model: a.JSON()})
		if err != nil {
			return err
		}
		if !added {
			fmt.Printf("%s is already registered\n", a.ID)
			return nil
		}
		fmt.Printf("registered %s; add it to the blend with `archivis aesthetic use`\n", a.ID)
		return nil
	case "suspects":
		// the profile's own judgements, against its own blend
		fb, embs, err := st.LatestProfileFeedback(in, "")
		if err != nil {
			return err
		}
		active, err := indexer.ProfileAesthetics(st, in)
		if err != nil {
			return err
		}
		c, err := indexer.CheckFeedback(fb, embs, active, indexer.TrainOptions{MinSamples: *minN})
		if err != nil {
			return err
		}
		printProfileFeedbackCheck(c, also)
		return nil
	case "exclude", "include":
		who := "archivis " + pos[0]
		if *rater != "" {
			if len(pos) != 1 {
				return fmt.Errorf("usage: aesthetic %s --rater NAME (or IDs, not both)", pos[0])
			}
			if pos[0] == "exclude" {
				err = st.ExcludeProfileRater(in, *rater, who)
			} else {
				err = st.IncludeProfileRater(in, *rater)
			}
			if err != nil {
				return err
			}
			if in != "" {
				fmt.Printf("%sd every judgement %s gave for the profile %s; train again for its model to follow (archivis aesthetic train%s)\n", pos[0], *rater, in, also)
				return nil
			}
			fmt.Printf("%sd every judgement of %s; train again for the model to follow (archivis aesthetic train)\n", pos[0], *rater)
			return nil
		}
		if len(pos) < 2 {
			return fmt.Errorf("usage: aesthetic %s ID... | --rater NAME", pos[0])
		}
		var ids []int64
		for _, a := range pos[1:] {
			id, err := strconv.ParseInt(a, 10, 64)
			if err != nil || id <= 0 {
				return fmt.Errorf("%q is not a judgement id (archivis aesthetic suspects lists them)", a)
			}
			ids = append(ids, id)
		}
		// of the taste named, and of no other: an id of another taste's
		// judgement is not what its list showed
		var n int
		if pos[0] == "exclude" {
			n, err = st.ExcludeProfileFeedback(in, ids, who)
		} else {
			n, err = st.IncludeProfileFeedback(in, ids)
		}
		var other *store.FeedbackProfileError
		if errors.As(err, &other) {
			// say how to do it for the taste the judgement was given for
			hint := fmt.Sprintf("archivis aesthetic %s %d, without --profile", pos[0], other.ID)
			if other.Profile != "" {
				hint = fmt.Sprintf("archivis aesthetic %s %d --profile %s", pos[0], other.ID, other.Profile)
			}
			return fmt.Errorf("%w: nothing was changed (for that one: %s)", err, hint)
		}
		if errors.Is(err, store.ErrFeedbackChanged) {
			if pos[0] == "include" {
				return fmt.Errorf("%w: nothing was taken back (archivis aesthetic excluded lists what is left out now)", err)
			}
			return fmt.Errorf("%w: nothing was left out (archivis aesthetic suspects lists the judgements as they are now)", err)
		}
		if err != nil {
			return err
		}
		if in != "" {
			fmt.Printf("%sd %d judgements given for the profile %s; train again for its model to follow (archivis aesthetic train%s)\n", pos[0], n, in, also)
			return nil
		}
		fmt.Printf("%sd %d judgements; train again for the model to follow (archivis aesthetic train)\n", pos[0], n)
		return nil
	case "excluded":
		rs, err := st.ExcludedProfileRaters(in)
		if err != nil {
			return err
		}
		for _, r := range rs {
			fmt.Printf("rater %s: every judgement (by %s, %s)\n", r.Rater, r.By, time.Unix(r.At, 0).Format("2006-01-02"))
		}
		fs, err := st.ExcludedProfileFeedback(in, 1000)
		if err != nil {
			return err
		}
		for _, f := range fs {
			fmt.Printf("%6d  photo %d  %s: %s (by %s, %s)\n", f.ID, f.PhotoID, f.Rater, judgementText(f), f.ExcludedBy, time.Unix(f.ExcludedAt, 0).Format("2006-01-02"))
		}
		if len(rs)+len(fs) == 0 {
			if in != "" {
				fmt.Printf("nothing is left out of the profile %s's training\n", in)
			} else {
				fmt.Println("nothing is left out of training")
			}
		}
		return nil
	case "export":
		if len(pos) != 2 {
			return fmt.Errorf("usage: aesthetic export ID")
		}
		id, err := findAesthetic(st, pos[1])
		if err != nil {
			return err
		}
		ms, err := st.AestheticModels()
		if err != nil {
			return err
		}
		for _, m := range ms {
			if m.ID == id {
				if len(m.Model) == 0 {
					return fmt.Errorf("%s holds earlier scores only; its weights are unknown", id)
				}
				fmt.Println(string(m.Model))
			}
		}
		return nil
	}
	return fmt.Errorf("unknown aesthetic command %q (models, train, use, import, export, suspects, exclude, include, excluded, profiles, profile)", pos[0])
}

// runProfile is aesthetic profile add | remove | assign.
func runProfile(st *store.Store, pos []string, move bool) error {
	const usage = "usage: aesthetic profile add NAME | remove NAME | assign RATER PROFILE [--move]"
	if len(pos) == 0 {
		return errors.New(usage)
	}
	switch pos[0] {
	case "add":
		if len(pos) < 2 {
			return errors.New(usage)
		}
		p, err := indexer.CreateProfile(st, strings.Join(pos[1:], " "), "archivis aesthetic profile add")
		if errors.Is(err, store.ErrProfileExists) {
			return fmt.Errorf("%w (archivis aesthetic profiles lists them)", err)
		}
		if err != nil {
			return err
		}
		fmt.Printf("added the profile %s (%s); its blend starts as the general one, so its scores start as the general scores\n", p.Name, p.Title)
		fmt.Printf("send a rater's ratings there: archivis aesthetic profile assign RATER %s\n", p.Name)
		return nil
	case "remove":
		if len(pos) != 2 {
			return errors.New(usage)
		}
		name := store.ProfileKey(pos[1])
		if name == "" {
			return errors.New("the general taste is not a profile to remove")
		}
		if err := st.RemoveProfile(name); errors.Is(err, store.ErrProfileInUse) {
			return fmt.Errorf("%w: send its raters' ratings elsewhere first (archivis aesthetic profile assign RATER general --move)", err)
		} else if err != nil {
			return err
		}
		fmt.Printf("removed the profile %s\n", name)
		return nil
	case "assign":
		if len(pos) != 3 {
			return errors.New(usage)
		}
		rater, to := pos[1], store.ProfileKey(pos[2])
		// one change: a move that fails leaves the rater where they were,
		// so that the same command again moves the ratings
		from, n, err := st.AssignRater(rater, to, "archivis aesthetic profile assign", move)
		if err != nil {
			return err
		}
		fmt.Printf("ratings %s gives from now on are for %s, unless they choose another profile when rating\n", rater, profileWord(to))
		if move {
			fmt.Printf("moved %d photos' judgements by %s from %s\n", n, rater, profileWord(from))
		}
		return nil
	}
	return errors.New(usage)
}

// profileWord names a profile in a sentence.
func profileWord(name string) string {
	if name == "" {
		return "the general taste"
	}
	return "the profile " + name
}

// listProfiles prints the general taste and every profile: its blend, how
// many photos were judged for it, and whose ratings go to it.
func listProfiles(st *store.Store) error {
	ps, err := st.Profiles()
	if err != nil {
		return err
	}
	assigned, err := st.RaterProfiles()
	if err != nil {
		return err
	}
	fmt.Printf("%-24s %-24s %7s  %-10s  %s\n", "PROFILE", "TITLE", "JUDGED", "ADDED", "BLEND")
	for _, p := range append([]store.Profile{{}}, ps...) {
		sum, err := st.ProfileFeedbackSummary(p.Name)
		if err != nil {
			return err
		}
		ms, err := st.ProfileModels(p.Name)
		if err != nil {
			return err
		}
		blend := map[string]float64{}
		for _, m := range ms {
			if m.Active {
				blend[m.ID] = m.Weight
			}
		}
		name, title, added := p.Name, p.Title, ""
		if p.Name == "" {
			name, title = store.GeneralProfile, "the general taste"
		} else {
			added = time.Unix(p.CreatedAt, 0).Format("2006-01-02")
		}
		fmt.Printf("%-24s %-24s %7d  %-10s  %s\n", name, title, sum.Photos, added, weightsText(blend))
		var raters []string
		for _, a := range assigned {
			if a.Profile == p.Name {
				raters = append(raters, a.Rater)
			}
		}
		if len(raters) > 0 {
			fmt.Printf("%-24s rated for by default: %s\n", "", strings.Join(raters, ", "))
		}
	}
	if len(ps) == 0 {
		fmt.Println("\nno profile yet: archivis aesthetic profile add NAME")
	}
	return nil
}

func listAesthetic(st *store.Store, profile string) error {
	ms, err := st.ProfileModels(profile)
	if err != nil {
		return err
	}
	if profile != "" {
		fmt.Printf("profile %s: weights are its blend's\n", profile)
	}
	fmt.Printf("%-28s %-8s %-7s %9s  %-10s  %s\n", "MODEL", "KIND", "WEIGHT", "PHOTOS", "ADDED", "NOTES")
	for _, m := range ms {
		w := "-"
		if m.Active {
			w = strconv.FormatFloat(m.Weight, 'g', 3, 64)
		}
		note := indexer.MetricsNote(m.Metrics)
		if len(m.Model) == 0 {
			note = "earlier scores, kept for the record"
		}
		fmt.Printf("%-28s %-8s %-7s %9d  %-10s  %s\n", m.ID, m.Kind, w, m.Scored, time.Unix(m.CreatedAt, 0).Format("2006-01-02"), note)
	}
	sum, err := st.ProfileFeedbackSummary(profile)
	if err != nil {
		return err
	}
	fmt.Printf("\n%d photos judged", sum.Photos)
	for _, r := range sum.Raters {
		fmt.Printf("; %s %d", r.Rater, r.Photos)
	}
	if sum.NoEmbedding > 0 {
		fmt.Printf(" (%d without a CLIP embedding cannot be used for training)", sum.NoEmbedding)
	}
	fmt.Println()
	return nil
}

// findAesthetic resolves a model ID or a unique prefix of one.
func findAesthetic(st *store.Store, prefix string) (string, error) {
	ms, err := st.AestheticModels()
	if err != nil {
		return "", err
	}
	var hits []string
	for _, m := range ms {
		if m.ID == prefix {
			return m.ID, nil
		}
		if strings.HasPrefix(m.ID, prefix) {
			hits = append(hits, m.ID)
		}
	}
	switch len(hits) {
	case 0:
		return "", fmt.Errorf("no aesthetic model %q (see `archivis aesthetic models`)", prefix)
	case 1:
		return hits[0], nil
	}
	return "", fmt.Errorf("%q matches several models: %s", prefix, strings.Join(hits, ", "))
}

func weightsText(w map[string]float64) string {
	var parts []string
	for id, v := range w {
		parts = append(parts, fmt.Sprintf("%s ×%.2g", id, v))
	}
	slices.Sort(parts)
	return strings.Join(parts, ", ")
}

func rho(v float64) string {
	if math.IsNaN(v) {
		return ""
	}
	return fmt.Sprintf(", rank agreement with ratings %.2f", v)
}

// judgementText is a judgement in words.
func judgementText(f store.Feedback) string {
	if f.Rating.Valid {
		return fmt.Sprintf("rated %.0f", f.Rating.Float64)
	}
	return map[string]string{"high": "score too high", "low": "score too low", "agree": "score right"}[f.Verdict]
}

// printFeedbackCheck prints what CheckFeedback found for the general taste.
func printFeedbackCheck(c *indexer.FeedbackCheck) { printProfileFeedbackCheck(c, "") }

// printProfileFeedbackCheck prints what CheckFeedback found; also is what
// the commands it names need added to work on the profile checked (""
// for the general taste).
func printProfileFeedbackCheck(c *indexer.FeedbackCheck, also string) {
	fmt.Printf("%d judgements; a model fitted to them is off by %.2f points on judgements it did not see\n", c.Samples, c.RMSE)
	if len(c.Raters) > 0 {
		fmt.Println("\nraters (error on the other raters' judgements, with this rater's and without):")
		for _, r := range c.Raters {
			verdict := "helps, or makes no difference"
			switch {
			case r.LeaveOut():
				verdict = "MAKES IT WORSE: archivis aesthetic exclude --rater " + r.Rater + also
			case r.Hurts:
				// as many judgements as all the others, or more: not theirs to leave out
				verdict = fmt.Sprintf("tastes differ (against the others' %d judgements): nothing is recommended", r.Others)
			}
			fmt.Printf("  %-20s %4d judgements  %.2f with, %.2f without  %s\n", r.Rater, r.Judgements, r.With, r.Without, verdict)
		}
	}
	if len(c.Judgements) > 0 {
		fmt.Printf("\njudgements far from what the others' predict (leave one out: archivis aesthetic exclude ID%s):\n", also)
		for _, j := range c.Judgements {
			fmt.Printf("  %6d  photo %-8d %-16s %s, predicted %.1f\n", j.Feedback.ID, j.Feedback.PhotoID, j.Feedback.Rater, judgementText(j.Feedback), j.Predicted)
		}
	}
	if len(c.Conflicts) > 0 {
		fmt.Println("\nphotos rated far apart:")
		for _, x := range c.Conflicts {
			fmt.Printf("  photo %-8d %s %.0f (id %d), %s %.0f (id %d)\n", x.PhotoID, x.A.Rater, x.A.Rating.Float64, x.A.ID, x.B.Rater, x.B.Rating.Float64, x.B.ID)
		}
	}
	if len(c.Judgements)+len(c.Conflicts) == 0 {
		hurts := false
		for _, r := range c.Raters {
			hurts = hurts || r.Hurts
		}
		if !hurts {
			fmt.Println("nothing pulls the model the wrong way")
		}
	}
}
