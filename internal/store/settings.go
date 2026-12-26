package store

import (
	"fmt"
	"strconv"
	"strings"
)

// Settings are catalogue-wide options an admin can change (in the web
// interface or with `archivis settings`). They live in the meta table.
type Settings struct {
	// StackBursts collapses alike shots of one scene into one card
	// on the Photos page.
	StackBursts bool
	// BurstGap is the most seconds between frames of one burst.
	BurstGap int
	// StackHamming is how many bits two frames' perceptual hashes may
	// differ by and still count as the same picture.
	StackHamming int
	// SceneGap is the most minutes between one camera's shots for them to
	// count as one scene, whose alike shots stack even when they are not
	// one burst (0: stack only within bursts).
	SceneGap int
	// SimilarCLIP is how alike, in percent (the cosine of their CLIP
	// embeddings times 100), two shots of one scene must look to count as
	// one picture: they stack, and are listed as duplicates, even when
	// reframing changed their perceptual hashes (0: hashes alone).
	SimilarCLIP int
	// MatchThreshold is how alike, in percent (cosine times 100), an
	// unnamed face must be to a person's named ones to be labelled with
	// them automatically; MatchMargin how far, in points, that person
	// must lead the next one.
	MatchThreshold int
	MatchMargin    int
	// WriteSidecars writes the names given to faces in Archivis into the
	// photos' XMP sidecars (indexer.WriteSidecars). Off unless turned on.
	WriteSidecars bool
}

// DefaultSettings are used for any setting never changed.
var DefaultSettings = Settings{StackBursts: true, BurstGap: 3, StackHamming: 10, SceneGap: 10, SimilarCLIP: 93, MatchThreshold: 45, MatchMargin: 8}

// Setting limits.
const (
	MinBurstGap, MaxBurstGap             = 1, 60
	MinStackHamming, MaxStackHamming     = 0, 16
	MinSceneGap, MaxSceneGap             = 0, 120
	MinSimilarCLIP, MaxSimilarCLIP       = 80, 99 // or 0: off
	MinMatchThreshold, MaxMatchThreshold = 30, 80
	MinMatchMargin, MaxMatchMargin       = 0, 30
)

// settingKeys are the settings' names, as `archivis settings` and the meta
// table use them.
var settingKeys = []string{"burst_gap", "match_margin", "match_threshold", "scene_gap", "sidecars", "similar_clip", "stack_bursts", "stack_hamming"}

// SettingNames lists the settings' names.
func SettingNames() []string { return append([]string(nil), settingKeys...) }

// GetSettings reads the settings, with defaults for any never set or
// unreadable.
func (s *Store) GetSettings() Settings {
	out := DefaultSettings
	// Settings saved before scenes stacked (no scene_gap stored) hold the
	// old default similarity, 6, which suited frames of one burst; they get
	// the new default, which suits shots minutes apart, until saved again.
	before := s.GetMeta("setting_scene_gap") == ""
	for _, k := range settingKeys {
		if v := s.GetMeta("setting_" + k); v != "" && !(before && k == "stack_hamming" && v == "6") {
			_ = out.Set(k, v) // a bad stored value keeps the default
		}
	}
	return out
}

// SetSettings validates and saves all the settings.
func (s *Store) SetSettings(v Settings) error {
	if err := v.Validate(); err != nil {
		return err
	}
	for _, k := range settingKeys {
		if err := s.SetMeta("setting_"+k, v.Get(k)); err != nil {
			return err
		}
	}
	return nil
}

// Validate reports whether every setting is within its limits.
func (v Settings) Validate() error {
	if v.BurstGap < MinBurstGap || v.BurstGap > MaxBurstGap {
		return fmt.Errorf("burst gap must be %d-%d seconds", MinBurstGap, MaxBurstGap)
	}
	if v.StackHamming < MinStackHamming || v.StackHamming > MaxStackHamming {
		return fmt.Errorf("stack similarity must be %d-%d bits", MinStackHamming, MaxStackHamming)
	}
	if v.SceneGap < MinSceneGap || v.SceneGap > MaxSceneGap {
		return fmt.Errorf("scene gap must be %d-%d minutes", MinSceneGap, MaxSceneGap)
	}
	if v.SimilarCLIP != 0 && (v.SimilarCLIP < MinSimilarCLIP || v.SimilarCLIP > MaxSimilarCLIP) {
		return fmt.Errorf("visual similarity must be %d-%d%% (or 0: off)", MinSimilarCLIP, MaxSimilarCLIP)
	}
	if v.MatchThreshold < MinMatchThreshold || v.MatchThreshold > MaxMatchThreshold {
		return fmt.Errorf("the face match threshold must be %d-%d%%", MinMatchThreshold, MaxMatchThreshold)
	}
	if v.MatchMargin < MinMatchMargin || v.MatchMargin > MaxMatchMargin {
		return fmt.Errorf("the face match margin must be %d-%d points", MinMatchMargin, MaxMatchMargin)
	}
	return nil
}

// Get returns one setting as text.
func (v Settings) Get(name string) string {
	switch name {
	case "stack_bursts":
		return map[bool]string{true: "on", false: "off"}[v.StackBursts]
	case "sidecars":
		return map[bool]string{true: "on", false: "off"}[v.WriteSidecars]
	case "burst_gap":
		return strconv.Itoa(v.BurstGap)
	case "stack_hamming":
		return strconv.Itoa(v.StackHamming)
	case "scene_gap":
		return strconv.Itoa(v.SceneGap)
	case "similar_clip":
		return strconv.Itoa(v.SimilarCLIP)
	case "match_threshold":
		return strconv.Itoa(v.MatchThreshold)
	case "match_margin":
		return strconv.Itoa(v.MatchMargin)
	}
	return ""
}

// Set changes one setting from text (on/off/true/false/1/0 for switches),
// checking its limits.
func (v *Settings) Set(name, value string) error {
	value = strings.TrimSpace(value)
	switch name {
	case "stack_bursts", "sidecars":
		var on bool
		switch strings.ToLower(value) {
		case "on", "true", "1", "yes":
			on = true
		case "off", "false", "0", "no":
		default:
			return fmt.Errorf("%s must be on or off", name)
		}
		if name == "sidecars" {
			v.WriteSidecars = on
		} else {
			v.StackBursts = on
		}
		return nil
	case "burst_gap", "stack_hamming", "scene_gap", "similar_clip", "match_threshold", "match_margin":
		n, err := strconv.Atoi(value)
		if err != nil {
			return fmt.Errorf("%s must be a whole number", name)
		}
		next := *v
		switch name {
		case "burst_gap":
			next.BurstGap = n
		case "stack_hamming":
			next.StackHamming = n
		case "similar_clip":
			next.SimilarCLIP = n
		case "match_threshold":
			next.MatchThreshold = n
		case "match_margin":
			next.MatchMargin = n
		default:
			next.SceneGap = n
		}
		if err := next.Validate(); err != nil {
			return err
		}
		*v = next
		return nil
	}
	return fmt.Errorf("unknown setting %q (settings: %s)", name, strings.Join(settingKeys, ", "))
}
