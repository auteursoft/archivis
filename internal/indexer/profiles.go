package indexer

import (
	"database/sql"
	"fmt"

	"github.com/auteursoft/archivis/internal/store"
)

// Aesthetic profiles (store/profiles.go): named tastes beside the general
// one, each with its own blend of the aesthetic models and its own score
// for every photo.

// ProfileBlend is a profile's blend: its models with their weights.
type ProfileBlend struct {
	Name   string
	Models []AestheticModel
}

// ProfileAesthetics loads a profile's blend ("": the general taste's, as
// ActiveAesthetics). Legacy models (no weights) cannot score new photos
// and are skipped.
func ProfileAesthetics(st *store.Store, profile string) ([]AestheticModel, error) {
	if profile == "" {
		return ActiveAesthetics(st)
	}
	p, err := st.Profile(profile)
	if err != nil {
		return nil, err
	}
	if p == nil {
		return nil, fmt.Errorf("%w %q", store.ErrNoProfile, profile)
	}
	all, err := st.ProfileModels(profile)
	if err != nil {
		return nil, err
	}
	return blendOf(all)
}

// ProfileBlends loads every profile's blend, by profile name.
func ProfileBlends(st *store.Store) ([]ProfileBlend, error) {
	ps, err := st.Profiles()
	if err != nil {
		return nil, err
	}
	var out []ProfileBlend
	for _, p := range ps {
		ms, err := ProfileAesthetics(st, p.Name)
		if err != nil {
			return nil, fmt.Errorf("profile %s: %w", p.Name, err)
		}
		out = append(out, ProfileBlend{Name: p.Name, Models: ms})
	}
	return out, nil
}

// ScoreProfiles rates an embedding for the general taste and for every
// profile: each model of any blend scores it once (scores, by model), and
// the scores are blended as the general taste blends them (invalid when it
// has no models) and as each profile does (by, by profile; a profile
// without models has no score).
func ScoreProfiles(general []AestheticModel, profiles []ProfileBlend, emb []float32) (scores map[string]float64, blend sql.NullFloat64, by map[string]float64) {
	scores, blend = ScoreAesthetic(general, emb)
	for _, p := range profiles {
		if len(p.Models) == 0 {
			continue
		}
		if scores == nil {
			scores = map[string]float64{}
		}
		for _, m := range p.Models {
			if _, ok := scores[m.ID]; !ok {
				scores[m.ID] = float64(m.Score(emb))
			}
		}
		if v := BlendAesthetic(p.Models, scores); v.Valid {
			if by == nil {
				by = map[string]float64{}
			}
			by[p.Name] = v.Float64
		}
	}
	return scores, blend, by
}

// CreateProfile adds a profile called title, as decided by by, and works
// out its score of every photo. Its blend starts as the general one, so
// its scores start as the general scores.
func CreateProfile(st *store.Store, title, by string) (store.Profile, error) {
	p, err := st.AddProfile(title, by)
	if err != nil {
		return p, err
	}
	_, err = st.RefreshProfileScores(p.Name)
	return p, err
}

// ActivateProfile sets a profile's blend, scores photos that a model new
// to it has not scored yet, and works out the profile's scores again. The
// general blend and scores, and the other profiles', stay as they are.
func ActivateProfile(st *store.Store, profile string, weights map[string]float64) error {
	if profile == "" {
		return Activate(st, weights)
	}
	all, err := st.AestheticModels()
	if err != nil {
		return err
	}
	usable := map[string]bool{}
	for _, m := range all {
		usable[m.ID] = len(m.Model) > 0
	}
	for id := range weights {
		if !usable[id] {
			return fmt.Errorf("aesthetic model %s cannot score photos (unknown, or scores only)", id)
		}
	}
	if len(weights) == 0 {
		return fmt.Errorf("at least one aesthetic model must stay in the blend")
	}
	if err := st.SetProfileWeights(profile, weights); err != nil {
		return err
	}
	blend, err := ProfileAesthetics(st, profile)
	if err != nil {
		return err
	}
	for _, m := range blend {
		if _, err := ScoreUnscored(st, m.Aesthetic); err != nil {
			return err
		}
	}
	_, err = st.RefreshProfileScores(profile)
	return err
}
