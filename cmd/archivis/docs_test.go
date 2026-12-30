package main

import (
	"os"
	"path/filepath"
	"regexp"
	"sort"
	"strings"
	"testing"

	"github.com/auteursoft/archivis/internal/store"
)

// These tests hold the guides at the top of the repository (README.md,
// DEPLOY.md) and the usage's command list to what the program has today:
// a command, subcommand, setting or package added without a word in them
// fails here.

// guide reads a guide at the top of the repository, with any line ends.
func guide(t *testing.T, name string) string {
	t.Helper()
	b, err := os.ReadFile(filepath.Join("..", "..", name))
	if err != nil {
		t.Fatal(err)
	}
	return strings.ReplaceAll(string(b), "\r\n", "\n")
}

// section is a guide's text from a heading to the next heading of the same
// or a higher level (a line of a code block is no heading).
func section(t *testing.T, doc, heading string) string {
	t.Helper()
	level := len(heading) - len(strings.TrimLeft(heading, "#"))
	var out []string
	in, code := false, false
	for _, l := range strings.Split(doc, "\n") {
		if strings.HasPrefix(strings.TrimSpace(l), "```") {
			code = !code
		}
		if !code && strings.HasPrefix(l, "#") {
			n := len(l) - len(strings.TrimLeft(l, "#"))
			if in && n <= level {
				break
			}
			if l == heading {
				in = true
				continue
			}
		}
		if in {
			out = append(out, l)
		}
	}
	if !in {
		t.Fatalf("the guide has no heading %q", heading)
	}
	return strings.Join(out, "\n")
}

// The usage's line for a command names every subcommand the command's own
// help has: the command reference of the documentation site starts from
// that line.
func TestUsageNamesEverySubcommand(t *testing.T) {
	helps := map[string]string{
		"flags": flagsHelp, "roots": rootsHelp, "people": peopleHelp, "verify": verifyHelp,
		"users": usersHelp, "meta": metaHelp, "sidecars": sidecarsHelp, "sets": setsHelp,
		"settings": settingsHelp, "groups": groupsHelp, "quality": qualityHelp, "aesthetic": aestheticHelp,
	}
	lines := map[string]string{}
	for _, l := range strings.Split(usage, "\n") {
		if m := regexp.MustCompile(`^  (\S+)\s{2,}(\S.*)$`).FindStringSubmatch(l); m != nil {
			lines[m[1]] = m[2]
		}
	}
	checked := 0
	for name, help := range helps {
		line, ok := lines[name]
		if !ok {
			t.Errorf("the usage has no line for %s", name)
			continue
		}
		subs := regexp.MustCompile(`(?m)^  `+name+` ([a-z][a-z-]*)`).FindAllStringSubmatch(help, -1)
		if len(subs) == 0 {
			t.Errorf("found no subcommand in the help of %s", name)
		}
		for _, m := range subs {
			checked++
			if !regexp.MustCompile(`(^|[^\w-])` + regexp.QuoteMeta(m[1]) + `($|[^\w-])`).MatchString(line) {
				t.Errorf("%s %s is not on the usage's line for %s: %q", name, m[1], name, line)
			}
		}
	}
	if checked < 40 {
		t.Fatalf("only %d subcommands were looked for: the test reads the helps wrongly", checked)
	}
}

// README.md's examples show every command at least once: a command added
// to the program is added there, or it is one nobody finds.
func TestReadmeShowsEveryCommand(t *testing.T) {
	readme := guide(t, "README.md")
	var missing []string
	for name := range commands() {
		if !regexp.MustCompile(`archivis ` + regexp.QuoteMeta(name) + `($|[^\w-])`).MatchString(readme) {
			missing = append(missing, name)
		}
	}
	sort.Strings(missing)
	if len(missing) > 0 {
		t.Errorf("README.md shows no example of: archivis %s", strings.Join(missing, ", archivis "))
	}
}

// README.md's "How it works" lists every package under internal/.
func TestReadmeListsEveryPackage(t *testing.T) {
	how := section(t, guide(t, "README.md"), "## How it works")
	dirs, err := os.ReadDir(filepath.Join("..", "..", "internal"))
	if err != nil {
		t.Fatal(err)
	}
	n := 0
	for _, d := range dirs {
		if !d.IsDir() {
			continue
		}
		n++
		if !regexp.MustCompile(`(?m)^internal/` + regexp.QuoteMeta(d.Name()) + `\s`).MatchString(how) {
			t.Errorf("README.md's How it works does not list internal/%s", d.Name())
		}
	}
	if n < 5 {
		t.Fatalf("found %d packages under internal/", n)
	}
}

// README.md says what setup downloads as setup has it: every model family
// in its list is named.
func TestReadmeNamesWhatSetupDownloads(t *testing.T) {
	install := section(t, guide(t, "README.md"), "## Install")
	names := map[string]string{"buffalo_l": "buffalo_l", "clip": "CLIP", "musiq": "MUSIQ"}
	seen := map[string]bool{}
	for _, f := range modelFiles {
		family, _, _ := strings.Cut(f.dest, "/")
		want, ok := names[family]
		if !ok {
			t.Errorf("setup downloads %s: this test does not know what README.md should call it", f.dest)
			continue
		}
		if !seen[family] && !strings.Contains(install, want) {
			t.Errorf("setup downloads %s, and README.md's Install does not name %s", f.dest, want)
		}
		seen[family] = true
	}
	if len(seen) < 3 {
		t.Fatalf("setup's list has %d model families", len(seen))
	}
}

// DEPLOY.md's Settings section names every setting there is, also those
// explained in another section.
func TestGuideNamesEverySetting(t *testing.T) {
	settings := section(t, guide(t, "DEPLOY.md"), "## Settings")
	if i := strings.Index(settings, "\n### "); i >= 0 {
		settings = settings[:i] // the part before its subsections: the list and Stacks
	}
	for _, name := range store.SettingNames() {
		if !strings.Contains(settings, "`"+name+"`") && !strings.Contains(settings, "settings set "+name+" ") {
			t.Errorf("the start of DEPLOY.md's Settings does not name the setting %s", name)
		}
	}
}

// Where the guide and the sets help say how to find a photo's id for
// `sets add`, they name a place that shows one. `archivis list` prints
// none (its csv has no such column), so neither may point there.
func TestGuideSaysWhereAPhotosIDShows(t *testing.T) {
	out, err := stdout(t, func() error { return printPhotos(nil, "csv") })
	if err != nil {
		t.Fatal(err)
	}
	header := strings.Split(strings.TrimSpace(out), ",")
	hasID := false
	for _, col := range header {
		if col == "id" {
			hasID = true
		}
	}
	sets := section(t, guide(t, "DEPLOY.md"), "### Sets")
	for where, text := range map[string]string{"DEPLOY.md's Sets": sets, "the sets help": setsHelp} {
		flat := strings.Join(strings.Fields(text), " ")
		if !hasID && regexp.MustCompile(`ids,? as archivis list`).MatchString(flat) {
			t.Errorf("%s says archivis list shows photo ids, and its csv has the columns %v", where, header)
		}
		if !strings.Contains(flat, "/photo/") {
			t.Errorf("%s does not say that a photo's id is in its page's address (/photo/ID)", where)
		}
	}
}

// The troubleshooting line on the 100-photo limit quotes what list and
// export print.
func TestGuideQuotesTheLimitNotes(t *testing.T) {
	trouble := section(t, guide(t, "DEPLOY.md"), "## Troubleshooting")
	src, err := os.ReadFile("main.go")
	if err != nil {
		t.Fatal(err)
	}
	for _, quoted := range regexp.MustCompile("`list` or `export` says? \"([^\"]+)\"(?: or \"([^\"]+)\")?").FindAllStringSubmatch(trouble, -1) {
		for _, q := range quoted[1:] {
			if q != "" && !strings.Contains(string(src), q) {
				t.Errorf("DEPLOY.md's Troubleshooting quotes %q, which neither list nor export prints", q)
			}
		}
	}
	if !strings.Contains(trouble, "`list` or `export` say") {
		t.Fatal("DEPLOY.md's Troubleshooting has no line on list and export's limit")
	}
}
