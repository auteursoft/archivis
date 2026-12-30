package web

import (
	"fmt"
	"html/template"

	"github.com/auteursoft/archivis/internal/store"
)

// Help where the words appear: what each Sort option means, and what the
// badges on photo cards mean, one line each with a link to its section of
// the Scores page (/guide). The Sort menu and its help are made from one
// list, and the cards' badges and their help from another, so neither can
// say something the page does not do.

// sortChoice is one option of the Sort menu.
type sortChoice struct {
	Value, Label string
	Help         string // one line on what it sorts by
	Anchor       string // its section of the Scores page ("": none)
}

// the sorts every page with the filter form offers, in the menu's order
var sortList = []sortChoice{
	{"overall", "Best overall", "the overall score: half how well the photo is made, half how appealing it is likely to be.", "overall"},
	{"technical", "Best technical", "how well the photo is made (focus, exposure, noise, compression), as people rate it.", "technical"},
	{"aesthetic", "Most aesthetic", "how appealing people are likely to find the photo: their predicted rating out of 10.", "aesthetic"},
	{"sharpness", "Sharpest", "the best-focused photos first.", "focus"},
	{"colorful", "Most colourful", "the most vivid colours first.", "colourfulness"},
	{"newest", "Newest", "by the date taken, latest first.", ""},
	{"oldest", "Oldest", "by the date taken, earliest first; photos with no date come last.", ""},
	{"faces", "Most faces", "the photos with the most faces first.", "faces"},
	{"worst", "Worst first (cull)", "the lowest overall scores first, to find what to delete.", "overall"},
}

// sortChoices is the Sort menu of a page: on a search, Best match comes
// first; on the album list, the albums' own order. Each aesthetic profile
// has a sort of its own, after the general taste's Most aesthetic.
func sortChoices(search, albumList bool, profiles []store.Profile) []sortChoice {
	var out []sortChoice
	if search {
		out = append(out, sortChoice{"relevance", "Best match", "closest to what you searched for.", ""})
	}
	if albumList {
		out = append(out, sortChoice{"", "Albums in their order", "the albums as \"Albums by\" orders them; any other choice shows the albums that hold matching photos, by their best match.", ""})
	}
	for _, c := range sortList {
		out = append(out, c)
		if c.Value != "aesthetic" {
			continue
		}
		for _, p := range profiles {
			out = append(out, sortChoice{store.ProfileSort(p.Name), "Most aesthetic (" + p.Title + ")",
				"how appealing the photo is by the " + p.Title + " profile, a taste of its own beside the general one: its predicted rating out of 10.", "aesthetic"})
		}
	}
	return out
}

// The limits past which a card carries a warning badge, and from which its
// number (the overall score) is green or amber.
const (
	softBelow     = 0.3 // focus score
	exposureBelow = 0.5 // exposure score
	castBelow     = 0.1 // colour score (never on black and white)
	jpegAbove     = 1.5 // blockiness
	goodFrom      = 75  // overall score
	okFrom        = 50
)

// scoreClass is the colour of a card's number: good, ok or bad.
func scoreClass(overall float64) string {
	switch {
	case overall >= goodFrom:
		return "good"
	case overall >= okFrom:
		return "ok"
	}
	return "bad"
}

// warning is a badge on a photo's card.
type warning struct {
	Label, Title string
}

// warnings are the badges a photo's card carries, in the cards' order.
func warnings(p store.Photo) []warning {
	var out []warning
	if p.FocusScore < softBelow {
		out = append(out, warning{"soft", "out of focus or blurred"})
	}
	if p.ExposureScore < exposureBelow {
		out = append(out, warning{"exposure", "badly over- or under-exposed"})
	}
	if p.ColorScore < castBelow && !p.Monochrome {
		out = append(out, warning{"cast", "strong colour cast"})
	}
	if p.Blockiness > jpegAbove {
		out = append(out, warning{"JPEG", "heavy JPEG compression"})
	}
	return out
}

// badgeLine is one line of the help on the cards' badges.
type badgeLine struct {
	Label  template.HTML // the badge, as the line names it
	Help   string
	Anchor string
}

// badgeHelp explains the number and the warning badges, with the limits
// warnings uses.
func badgeHelp() []badgeLine {
	pct := func(v float64) string { return fmt.Sprintf("%.0f%%", v*100) }
	return []badgeLine{
		{"The number", fmt.Sprintf("is the photo's overall score, 0 to 100: green from %d, amber from %d, red below.", goodFrom, okFrom), "overall"},
		{"<b>soft</b>", "focus under " + pct(softBelow) + ": out of focus or blurred.", "focus"},
		{"<b>exposure</b>", "exposure under " + pct(exposureBelow) + ": badly over- or under-exposed.", "exposure"},
		{"<b>cast</b>", "colour under " + pct(castBelow) + ": a strong colour cast (never on black and white).", "colour"},
		{"<b>JPEG</b>", "heavy JPEG compression: blocks show.", "technical"},
	}
}
