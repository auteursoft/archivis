package web

import (
	"cmp"
	"errors"
	"fmt"
	"log"
	"net/http"
	"net/url"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/auteursoft/archivis/internal/catalog"
	"github.com/auteursoft/archivis/internal/indexer"
	"github.com/auteursoft/archivis/internal/store"
)

// Models: what learns from people's feedback (aesthetic scores from ratings
// and verdicts; auto-labelling from named faces) and what does not, for
// admins (anyone the server admits, without accounts, as Settings): refine
// and regenerate those models, and find and set aside the feedback that
// pulls them the wrong way.

// modelJob is the last model job run in the background: one at a time.
type modelJob struct {
	Kind           string // what it does, in words
	Started, Ended time.Time
	Running        bool
	Result         []string // what it found or did, line by line
	Err            string
}

// feedbackChecked is the last check of the aesthetic feedback.
type feedbackChecked struct {
	At    time.Time
	Check *indexer.FeedbackCheck
}

type modelRow struct {
	store.AestheticModel
	Note string // its evaluation, in words
}

type suspectFaceView struct {
	catalog.SuspectLabel
	Fingerprint string
	Ordinal     int
	Shown       string // which face its forms are for (faceShown)
}

// faceShown says in a form which face the page showed: where it is. Its
// number is not enough, as another face may have it by the time the form
// comes back (store.FacePlace).
func faceShown(p store.FacePlace) string {
	return fmt.Sprintf("%s %g %g %g %g", p.Fingerprint, p.X1, p.Y1, p.X2, p.Y2)
}

// parseFaceShown reads what faceShown wrote.
func parseFaceShown(v string) (p store.FacePlace, ok bool) {
	parts := strings.Fields(v)
	if len(parts) != 5 {
		return p, false
	}
	p.Fingerprint = parts[0]
	for i, to := range []*float64{&p.X1, &p.Y1, &p.X2, &p.Y2} {
		var err error
		if *to, err = strconv.ParseFloat(parts[i+1], 64); err != nil {
			return p, false
		}
	}
	return p, true
}

type suspectJudgementView struct {
	indexer.SuspectJudgement
	Photo *store.Photo
}

type conflictView struct {
	indexer.FeedbackConflict
	Photo *store.Photo
}

type excludedView struct {
	store.Feedback
	Photo *store.Photo
}

// profileRow is a profile on the Models page.
type profileRow struct {
	store.Profile
	Photos int      // photos judged for it
	Raters []string // whose judgements are given for it unless they choose
}

// raterProfileRow is a rater whose judgements are given for a profile.
type raterProfileRow struct {
	store.RaterProfile
	Title string // the profile's
}

type modelsData struct {
	// Profile is the taste the aesthetic part of the page is about (Name
	// "": the general one), and Profiles every named one
	Profile       store.Profile
	Profiles      []profileRow
	GeneralPhotos int // photos judged for the general taste
	RaterProfiles []raterProfileRow
	KnownRaters   []string // everyone who has judged a photo, or has an account
	Models        []modelRow
	Feedback      store.FeedbackSummary
	People        int
	Named, Auto   int
	Settings      store.Settings
	MinThreshold  int
	MaxThreshold  int
	MinMargin     int
	MaxMargin     int
	Job           *modelJob
	Checked       *feedbackChecked
	Faces         []suspectFaceView
	FacesMore     int // suspects beyond those shown
	Judgements    []suspectJudgementView
	Conflicts     []conflictView
	Excluded      []excludedView
	Raters        []store.ExcludedRater
	Done          string
	// the file of category prompts, in the data folder (wherever --data
	// put it)
	Categories string
}

const suspectsShown = 40

// generalTitle is what the general taste is called on pages.
const generalTitle = "General"

// profileTitle is a profile's title, by its name in the store.
func profileTitle(ps []store.Profile, name string) string {
	if name == "" {
		return generalTitle
	}
	for _, p := range ps {
		if p.Name == name {
			return p.Title
		}
	}
	return name
}

func (s *Server) handleModels(w http.ResponseWriter, r *http.Request) {
	st := s.cat.Store
	var errs pageErrs
	d := &modelsData{Settings: st.GetSettings(), Done: r.URL.Query().Get("done"),
		MinThreshold: store.MinMatchThreshold, MaxThreshold: store.MaxMatchThreshold,
		MinMargin: store.MinMatchMargin, MaxMargin: store.MaxMatchMargin,
		Categories: filepath.Join(s.cat.Layout.Dir, "categories.txt")}
	// the taste the aesthetic part is about
	d.Profile = store.Profile{Title: generalTitle}
	profiles, err := st.Profiles()
	errs.note("aesthetic profiles", err)
	if name := store.ProfileKey(r.URL.Query().Get("profile")); name != "" {
		p, err := st.Profile(name)
		if err != nil || p == nil {
			s.notFound(w, r, "There is no aesthetic profile of that name (it may have been removed).")
			return
		}
		d.Profile = *p
	}
	in := d.Profile.Name
	assigned, err := st.RaterProfiles()
	errs.note("raters' profiles", err)
	var titles []store.Profile
	titles = append(titles, profiles...)
	for _, a := range assigned {
		d.RaterProfiles = append(d.RaterProfiles, raterProfileRow{RaterProfile: a, Title: profileTitle(titles, a.Profile)})
	}
	for _, p := range profiles {
		row := profileRow{Profile: p}
		sum, err := st.ProfileFeedbackSummary(p.Name)
		errs.note("feedback", err)
		row.Photos = sum.Photos
		for _, a := range assigned {
			if a.Profile == p.Name {
				row.Raters = append(row.Raters, a.Rater)
			}
		}
		d.Profiles = append(d.Profiles, row)
	}
	// whose ratings can be sent to a profile: everyone who has judged a
	// photo, and every account
	known := map[string]bool{}
	raters, err := st.Raters()
	errs.note("raters", err)
	users, err := st.Users()
	errs.note("accounts", err)
	for _, u := range users {
		raters = append(raters, u.Name)
	}
	for _, name := range raters {
		if !known[name] {
			known[name] = true
			d.KnownRaters = append(d.KnownRaters, name)
		}
	}
	slices.Sort(d.KnownRaters)
	ms, err := st.ProfileModels(in)
	errs.note("aesthetic models", err)
	for _, m := range ms {
		d.Models = append(d.Models, modelRow{AestheticModel: m, Note: modelNote(m)})
	}
	d.Feedback, err = st.ProfileFeedbackSummary(in)
	errs.note("feedback", err)
	d.GeneralPhotos = d.Feedback.Photos
	if in != "" {
		general, err := st.FeedbackSummary()
		errs.note("feedback", err)
		d.GeneralPhotos = general.Photos
	}
	people, err := st.People()
	errs.note("people", err)
	d.People = len(people)
	labels, err := st.AllManualLabels()
	errs.note("named faces", err)
	d.Named = len(labels)
	auto, err := st.AutoLabelled()
	errs.note("auto-labelled faces", err)
	d.Auto = len(auto)
	s.mmu.Lock()
	if s.modelJob != nil {
		j := *s.modelJob
		d.Job = &j
	}
	d.Checked = s.feedbackChecked
	if in != "" {
		d.Checked = s.profileChecked[in]
	}
	s.mmu.Unlock()
	// faces that may be misnamed, as the labels are now (the catalogue
	// keeps the list while nothing it is made from has changed: working it
	// out takes seconds with thousands of named faces)
	sus, err := s.cat.SuspectLabels(catalog.MatchFromSettings(d.Settings))
	errs.note("faces to look at", err)
	if len(sus) > suspectsShown {
		d.FacesMore = len(sus) - suspectsShown
		sus = sus[:suspectsShown]
	}
	if len(sus) > 0 {
		ids := make([]int64, len(sus))
		for i, x := range sus {
			ids[i] = x.FaceID
		}
		faces, err := st.FacesByID(ids)
		errs.note("faces", err)
		byID := map[int64]store.Face{}
		var pids []int64
		for _, f := range faces {
			byID[f.ID] = f
			pids = append(pids, f.PhotoID)
		}
		photos := s.photosByID(pids, &errs)
		for _, x := range sus {
			f := byID[x.FaceID]
			v := suspectFaceView{SuspectLabel: x, Ordinal: f.Ordinal}
			// the face that has the number now, in its photo: the one whose
			// picture the page shows
			if p := photos[f.PhotoID]; p != nil {
				v.Fingerprint = p.Fingerprint
				v.Shown = faceShown(f.Place(p.Fingerprint))
			}
			d.Faces = append(d.Faces, v)
		}
	}
	// the last check of the aesthetic feedback, with each photo
	var pids []int64
	if d.Checked != nil {
		for _, j := range d.Checked.Check.Judgements {
			pids = append(pids, j.Feedback.PhotoID)
		}
		for _, c := range d.Checked.Check.Conflicts {
			pids = append(pids, c.PhotoID)
		}
	}
	excluded, err := st.ExcludedProfileFeedback(in, 100)
	errs.note("judgements left out", err)
	for _, f := range excluded {
		pids = append(pids, f.PhotoID)
	}
	photos := s.photosByID(pids, &errs)
	if d.Checked != nil {
		for _, j := range d.Checked.Check.Judgements {
			d.Judgements = append(d.Judgements, suspectJudgementView{SuspectJudgement: j, Photo: photos[j.Feedback.PhotoID]})
		}
		for _, c := range d.Checked.Check.Conflicts {
			d.Conflicts = append(d.Conflicts, conflictView{FeedbackConflict: c, Photo: photos[c.PhotoID]})
		}
	}
	for _, f := range excluded {
		d.Excluded = append(d.Excluded, excludedView{Feedback: f, Photo: photos[f.PhotoID]})
	}
	d.Raters, err = st.ExcludedProfileRaters(in)
	errs.note("raters left out", err)
	w.Header().Set("Cache-Control", "no-store")
	s.render(w, r, "models", &page{Title: "Models", Nav: "models", Error: errs.String(), Data: d})
}

// photosByID loads photos, by id.
func (s *Server) photosByID(ids []int64, errs *pageErrs) map[int64]*store.Photo {
	out := map[int64]*store.Photo{}
	if len(ids) == 0 {
		return out
	}
	ps, err := s.cat.Store.Photos(ids)
	errs.note("photos", err)
	for i := range ps {
		out[ps[i].ID] = &ps[i]
	}
	return out
}

// modelNote says how a trained model did, from its stored evaluation.
func modelNote(m store.AestheticModel) string {
	if len(m.Model) == 0 {
		return "earlier scores, kept for the record"
	}
	return indexer.MetricsNote(m.Metrics)
}

// startModelJob runs fn in the background as the model job kind, unless
// one is running. withLock takes the index lock for it first (a job that
// changes the blend must not run under an index run, which scores new
// photos with the blend it started with, nor one that rewrites automatic
// labels, as an index run saves faces anew). Evaluating changes nothing,
// and runs meanwhile, as aesthetic train --dry-run does. None starts once
// the server is shutting down (goBackground).
func (s *Server) startModelJob(kind string, withLock bool, fn func() ([]string, error)) error {
	s.mmu.Lock()
	if s.modelJob != nil && s.modelJob.Running {
		k := s.modelJob.Kind
		s.mmu.Unlock()
		return fmt.Errorf("%s is under way: wait for it to finish", k)
	}
	job, last := &modelJob{Kind: kind, Started: time.Now(), Running: true}, s.modelJob
	s.modelJob = job
	s.mmu.Unlock()
	if !s.goBackground(func() {
		var lines []string
		var err error
		if withLock {
			var unlock func()
			unlock, err = indexer.LockIndex(s.cat.Layout.Dir)
			if errors.Is(err, indexer.ErrIndexRunning) {
				err = fmt.Errorf("%w: try again when it has finished", err)
			}
			if err == nil {
				lines, err = fn()
				unlock()
			}
		} else {
			lines, err = fn()
		}
		s.mmu.Lock()
		job.Running, job.Ended, job.Result = false, time.Now(), lines
		if err != nil {
			job.Err = err.Error()
		}
		s.mmu.Unlock()
		if err != nil {
			log.Printf("%s: %v", kind, err)
		}
	}) {
		// shutting down: the catalogue is about to close, and the job
		// before stays the last one run
		s.mmu.Lock()
		if s.modelJob == job {
			s.modelJob = last
		}
		s.mmu.Unlock()
		return errors.New("Archivis is shutting down: nothing is started now")
	}
	return nil
}

func modelsForm(w http.ResponseWriter, r *http.Request) bool {
	r.Body = http.MaxBytesReader(w, r.Body, 64<<10)
	if err := r.ParseForm(); err != nil {
		http.Error(w, "could not read the form", http.StatusBadRequest)
		return false
	}
	return true
}

// modelsDone shows the Models page again, about the profile the form was
// for, saying what was done.
func modelsDone(w http.ResponseWriter, r *http.Request, done string) {
	q := url.Values{"done": {done}}
	if p := store.ProfileKey(strings.TrimSpace(r.PostFormValue("profile"))); p != "" {
		q.Set("profile", p)
	}
	http.Redirect(w, r, "/admin/models?"+q.Encode(), http.StatusSeeOther)
}

// trainText says what a training run found, line by line.
func trainText(res *indexer.TrainResult) []string {
	lines := []string{
		fmt.Sprintf("Trained on %d judgements (%d ratings, %d verdicts).", res.Samples, res.Ratings, res.Samples-res.Ratings),
		fmt.Sprintf("On judgements held out from fitting: the current blend is off by %.2f points, the new model by %.2f.", res.PriorRMSE, res.RMSE),
	}
	if res.Mix > 0 && res.Mix < 1 {
		lines = append(lines, fmt.Sprintf("A blend with %.0f%% of the new model is off by %.2f.", res.Mix*100, res.BlendRMSE))
	}
	return lines
}

func (s *Server) modelsAction(w http.ResponseWriter, r *http.Request) {
	if !modelsForm(w, r) {
		return
	}
	st := s.cat.Store
	who := rater(r)
	var err error
	done := ""
	// the profile the form is about ("": the general taste)
	in := store.ProfileKey(strings.TrimSpace(r.PostFormValue("profile")))
	title := generalTitle
	if in != "" {
		p, e := st.Profile(in)
		if e != nil || p == nil {
			http.Error(w, cmp.Or(e, fmt.Errorf("%w %q: load the Models page again", store.ErrNoProfile, in)).Error(), http.StatusBadRequest)
			return
		}
		title = p.Title
	}
	switch r.PathValue("action") {
	case "profile-add":
		// refused here what can be, so the page says so at once
		name := store.ProfileName(r.PostFormValue("title"))
		if p, e := st.Profile(name); e != nil || p != nil {
			err = cmp.Or(e, fmt.Errorf("%w called %s", store.ErrProfileExists, name))
			break
		}
		if name == "" || name == store.GeneralProfile {
			err = errors.New("give the profile a name of its own, with a letter or a digit in it (General is the general taste)")
			break
		}
		given := r.PostFormValue("title")
		// under the index lock: an index run scores new photos for the
		// profiles there were when it started
		err = s.startModelJob("Adding an aesthetic profile", true, func() ([]string, error) {
			p, err := indexer.CreateProfile(st, given, who)
			if err != nil {
				return nil, err
			}
			s.mmu.Lock()
			delete(s.profileChecked, p.Name) // a check of a profile of that name removed since
			s.mmu.Unlock()
			log.Printf("%s added the aesthetic profile %s", who, p.Name)
			return []string{fmt.Sprintf("Added %s. Its blend starts as the general one, so its scores start as the general scores.", p.Title)}, nil
		})
		done = "started"
	case "profile-remove":
		if in == "" {
			err = errors.New("the general taste is not a profile to remove")
			break
		}
		if err = st.RemoveProfile(in); err != nil {
			break
		}
		s.mmu.Lock()
		delete(s.profileChecked, in)
		s.mmu.Unlock()
		log.Printf("%s removed the aesthetic profile %s", who, in)
		http.Redirect(w, r, "/admin/models?done=profile-removed", http.StatusSeeOther)
		return
	case "rater-profile":
		// whose ratings go where from now on, and with "move" those they
		// gave for the profile they rated for until now
		name := strings.TrimSpace(r.PostFormValue("rater"))
		to := store.ProfileKey(strings.TrimSpace(r.PostFormValue("to")))
		// one change: a move that fails leaves the rater where they were,
		// so that the same form again moves the ratings
		from, moved, e := st.AssignRater(name, to, who, r.PostFormValue("move") == "1")
		if e != nil {
			err = e
			break
		}
		log.Printf("%s: %s's ratings go to the profile %q from now on (%d photos' judgements moved from %q)", who, name, to, moved, from)
		done = "assigned"
	case "evaluate", "train":
		if in != "" {
			err = errors.New("Evaluate and Train fit the general taste's model")
			break
		}
		train := r.PathValue("action") == "train"
		force := r.PostFormValue("force") == "1"
		kind := "Evaluating a new aesthetic model"
		if train {
			kind = "Training an aesthetic model"
		}
		err = s.startModelJob(kind, train, func() ([]string, error) {
			fb, embs, err := st.LatestFeedback("")
			if err != nil {
				return nil, err
			}
			active, err := indexer.ActiveAesthetics(st)
			if err != nil {
				return nil, err
			}
			res, err := indexer.TrainAesthetic(indexer.FeedbackSamples(fb, embs), active, indexer.TrainOptions{Name: "user"})
			if err != nil {
				return nil, err
			}
			lines := trainText(res)
			switch {
			case !train:
				if res.Better {
					lines = append(lines, "It would join the blend: Train saves it.")
				} else {
					lines = append(lines, "It is not clearly better yet: more judgements help.")
				}
			case res.Better || force:
				if err := indexer.SaveTrained(st, res, true); err != nil {
					return lines, err
				}
				lines = append(lines, fmt.Sprintf("Saved as %s and added to the blend; every photo's aesthetic score was worked out again.", res.Model.ID))
				log.Printf("%s trained the aesthetic model %s and added it to the blend", who, res.Model.ID)
			default:
				if err := indexer.SaveTrained(st, res, false); err != nil {
					return lines, err
				}
				lines = append(lines, fmt.Sprintf("Saved as %s, but not added to the blend: it is not clearly better yet. Add it below, or train again with more judgements.", res.Model.ID))
			}
			return lines, nil
		})
		done = "started"
	case "blend":
		weights := map[string]float64{}
		ms, e := st.ProfileModels(in)
		if e != nil {
			err = e
			break
		}
		for _, m := range ms {
			if r.PostFormValue("on_"+m.ID) != "1" {
				continue
			}
			wt, e := strconv.ParseFloat(cmp.Or(strings.TrimSpace(r.PostFormValue("w_"+m.ID)), "1"), 64)
			if e != nil || !(wt > 0) || wt > 1000 {
				err = fmt.Errorf("%s: the weight must be a positive number", m.ID)
				break
			}
			weights[m.ID] = wt
		}
		if err != nil {
			break
		}
		if len(weights) == 0 {
			err = errors.New("at least one aesthetic model must stay in the blend")
			break
		}
		kind, said := "Changing the aesthetic blend", "Blend set; every photo's aesthetic score was worked out again."
		if in != "" {
			kind = "Changing the blend of " + title
			said = fmt.Sprintf("Blend set; every photo's score in %s was worked out again.", title)
		}
		err = s.startModelJob(kind, true, func() ([]string, error) {
			if err := indexer.ActivateProfile(st, in, weights); err != nil {
				return nil, err
			}
			log.Printf("%s set the aesthetic blend (profile %q): %v", who, in, weights)
			return []string{said}, nil
		})
		done = "started"
	case "check":
		kind := "Checking the aesthetic feedback"
		if in != "" {
			kind = "Checking the feedback for " + title
		}
		err = s.startModelJob(kind, false, func() ([]string, error) {
			// the profile's own judgements, against its own blend
			fb, embs, err := st.LatestProfileFeedback(in, "")
			if err != nil {
				return nil, err
			}
			active, err := indexer.ProfileAesthetics(st, in)
			if err != nil {
				return nil, err
			}
			c, err := indexer.CheckFeedback(fb, embs, active, indexer.TrainOptions{})
			if err != nil {
				return nil, err
			}
			s.mmu.Lock()
			if in == "" {
				s.feedbackChecked = &feedbackChecked{At: time.Now(), Check: c}
			} else {
				if s.profileChecked == nil {
					s.profileChecked = map[string]*feedbackChecked{}
				}
				s.profileChecked[in] = &feedbackChecked{At: time.Now(), Check: c}
			}
			s.mmu.Unlock()
			hurts, differ := 0, 0
			for _, rc := range c.Raters {
				switch {
				case rc.LeaveOut():
					hurts++
				case rc.Hurts:
					differ++
				}
			}
			lines := []string{fmt.Sprintf("Checked %d judgements: %d far from what the others teach, %d photos rated far apart, %d raters whose judgements make predictions of the others' worse.",
				c.Samples, len(c.Judgements), len(c.Conflicts), hurts)}
			if differ > 0 {
				// as many judgements as all the others, or more: not theirs to leave out
				lines = append(lines, "The raters' tastes differ: one with as many judgements as all the others together, or more, makes predictions of the others' worse (below). Nothing is recommended.")
			}
			return lines, nil
		})
		done = "started"
	case "exclude", "include":
		var ids []int64
		for _, v := range r.PostForm["id"] {
			if id, e := strconv.ParseInt(v, 10, 64); e == nil && id > 0 {
				ids = append(ids, id)
			}
		}
		raterName := strings.TrimSpace(r.PostFormValue("rater"))
		if r.PathValue("action") == "exclude" {
			if raterName != "" {
				err = st.ExcludeProfileRater(in, raterName, who)
			} else {
				// of the taste the form is about, and of no other
				_, err = st.ExcludeProfileFeedback(in, ids, who)
			}
			done = "excluded"
			if errors.Is(err, store.ErrFeedbackChanged) {
				// the page showed another judgement than counts now
				log.Printf("%s: aesthetic feedback not left out: %v", who, err)
				modelsDone(w, r, "judged-again")
				return
			}
		} else {
			if raterName != "" {
				err = st.IncludeProfileRater(in, raterName)
			} else {
				_, err = st.IncludeProfileFeedback(in, ids)
			}
			done = "included"
			if errors.Is(err, store.ErrFeedbackChanged) {
				// the page showed it left out; a judgement given since counts
				log.Printf("%s: aesthetic feedback not taken back: %v", who, err)
				modelsDone(w, r, "not-taken-back")
				return
			}
		}
		if err == nil {
			log.Printf("%s %sd aesthetic feedback (ids %v, rater %q, profile %q)", who, r.PathValue("action"), ids, raterName, in)
		}
	case "match-settings":
		v := st.GetSettings()
		for _, name := range []string{"match_threshold", "match_margin"} {
			if err = v.Set(name, r.PostFormValue(name)); err != nil {
				break
			}
		}
		if err == nil {
			err = st.SetSettings(v)
		}
		done = "saved"
	case "match":
		o := catalog.MatchFromSettings(st.GetSettings())
		// under the index lock: an index run saves faces anew, keeping
		// only names given by hand, and matches at its end itself
		err = s.startModelJob("Matching unnamed faces", true, func() ([]string, error) {
			n, err := s.matchLocked(o)
			s.labelsChanged()
			if err != nil {
				return nil, err
			}
			return []string{fmt.Sprintf("Auto-labelled %d faces (labels from before were worked out again).", n)}, nil
		})
		done = "started"
	case "unlabel", "rename", "keep":
		face, _ := strconv.ParseInt(r.PostFormValue("face"), 10, 64)
		person, _ := strconv.ParseInt(r.PostFormValue("person"), 10, 64)
		// who the page showed the face named, and which face it showed
		// (where it is): it may be hours old, and the face named someone
		// else since, or its number another face's (a photo indexed again
		// has its faces saved anew)
		was, _ := strconv.ParseInt(r.PostFormValue("was"), 10, 64)
		at, shown := parseFaceShown(r.PostFormValue("shown"))
		fs, e := st.FacesByID([]int64{face})
		if e != nil || len(fs) != 1 || !fs[0].PersonID.Valid {
			err = cmp.Or(e, errors.New("no such named face"))
			break
		}
		if was <= 0 {
			err = errors.New("the form does not say who the face was named: load the Models page again")
			break
		}
		if !shown {
			err = errors.New("the form does not say which face it is for: load the Models page again")
			break
		}
		// each change is made only while the face is still the one at that
		// place, named so
		same := fs[0].PersonID.Int64 == was
		switch r.PathValue("action") {
		case "unlabel":
			if same {
				same, err = st.RelabelFace(face, was, 0, at)
			}
			done = "unlabelled"
		case "rename":
			if p, e := st.Person(person); e != nil || p == nil {
				err = cmp.Or(e, errors.New("no such person"))
				break
			}
			if same {
				same, err = st.RelabelFace(face, was, person, at)
			}
			done = "renamed"
		case "keep":
			if same {
				same, err = st.KeepLabelAt(face, was, at, who)
			}
			done = "kept"
		}
		if err == nil && !same {
			done = "stale"
			log.Printf("%s: face %d is no longer the face the page showed, named as it showed (person %d): nothing changed", who, face, was)
		} else if err == nil {
			s.labelsChanged()
			log.Printf("%s: face %d %s", who, face, done)
		}
	default:
		err = errors.New("no such action")
	}
	if err != nil {
		http.Error(w, err.Error(), http.StatusBadRequest)
		return
	}
	modelsDone(w, r, done)
}
