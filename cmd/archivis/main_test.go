package main

import (
	"errors"
	"flag"
	"fmt"
	"os"
	"path/filepath"
	"reflect"
	"regexp"
	"sort"
	"strings"
	"testing"

	"github.com/auteursoft/archivis/internal/indexer"
)

func TestSplitCommand(t *testing.T) {
	for _, tc := range []struct {
		in   []string
		cmd  string
		args []string
	}{
		{[]string{"stats"}, "stats", []string{}},
		{[]string{"--data", "/x", "stats", "-limit", "3"}, "stats", []string{"-limit", "3", "--data", "/x"}},
		{[]string{"--data=/x", "index", "/p"}, "index", []string{"/p", "--data=/x"}},
		{[]string{"--provider", "cpu"}, "", []string{"--provider", "cpu"}},
		// every valued global flag, its value apart, before the command
		{[]string{"--clip-provider", "cpu", "serve"}, "serve", []string{"--clip-provider", "cpu"}},
		{[]string{"-face-provider", "coreml-gpu", "--provider", "auto", "index", "/p"}, "index", []string{"/p", "-face-provider", "coreml-gpu", "--provider", "auto"}},
		{[]string{"--ort-lib", "/l", "--threads", "2", "stats"}, "stats", []string{"--ort-lib", "/l", "--threads", "2"}},
	} {
		cmd, args := splitCommand(tc.in)
		if cmd != tc.cmd || !reflect.DeepEqual(args, tc.args) {
			t.Errorf("%v: got %q %v", tc.in, cmd, args)
		}
	}
}

// A catalogue made before the rename (~/.photodex) is moved to ~/.archivis
// once, and an existing ~/.archivis is never overwritten.
func TestAdoptOldDataDir(t *testing.T) {
	home := t.TempDir()
	old, dir := filepath.Join(home, ".photodex"), filepath.Join(home, ".archivis")
	if got := adoptOldDataDir(old, dir); got != dir {
		t.Fatalf("fresh install: got %s", got)
	}
	os.MkdirAll(old, 0o755)
	os.WriteFile(filepath.Join(old, "photodex.db"), []byte("labels"), 0o644)
	if got := adoptOldDataDir(old, dir); got != dir {
		t.Fatalf("got %s, want %s", got, dir)
	}
	if b, _ := os.ReadFile(filepath.Join(dir, "photodex.db")); string(b) != "labels" {
		t.Fatal("old catalogue not moved")
	}
	os.MkdirAll(old, 0o755) // both exist: keep the new one, leave the old alone
	if got := adoptOldDataDir(old, dir); got != dir {
		t.Fatalf("got %s", got)
	}
	if _, err := os.Stat(old); err != nil {
		t.Fatal("old directory touched although the new one exists")
	}
}

// Only a run that relies on the default location adopts ~/.photodex; an
// explicit --data (or data variable) must never move anything.
func TestUsesDefaultData(t *testing.T) {
	t.Setenv("ARCHIVIS_DATA", "")
	t.Setenv("PHOTODEX_DATA", "")
	for _, tc := range []struct {
		args []string
		want bool
	}{
		{[]string{"-limit", "3"}, true},
		{[]string{"--data", "/x"}, false},
		{[]string{"-data=/x"}, false},
		{[]string{"--data=/x", "stats"}, false},
		{[]string{"--", "--data"}, true}, // after "--" it is a folder name, not a flag
		{[]string{"/photos/data"}, true},
	} {
		if got := usesDefaultData(tc.args); got != tc.want {
			t.Errorf("%v: got %v", tc.args, got)
		}
	}
	t.Setenv("ARCHIVIS_DATA", "/y")
	if usesDefaultData(nil) {
		t.Error("ARCHIVIS_DATA set but treated as default")
	}
}

// Re-exporting with --copy into a folder holding links from an earlier
// export must never write through them into the originals.
func TestExportNeverWritesThroughLinks(t *testing.T) {
	dir := t.TempDir()
	orig := filepath.Join(dir, "IMG_0001.JPG")
	other := filepath.Join(dir, "IMG_0002.JPG")
	os.WriteFile(orig, []byte("original photo bytes"), 0o644)
	os.WriteFile(other, []byte("a different photo"), 0o644)
	dest := filepath.Join(dir, "picks")
	os.Mkdir(dest, 0o755)
	target := filepath.Join(dest, "0001_IMG_0001.JPG")

	if ok, err := exportPhoto(orig, target, false); !ok || err != nil {
		t.Fatalf("link: %v %v", ok, err)
	}
	if ok, _ := exportPhoto(orig, target, false); !ok {
		t.Fatal("re-linking the same photo should count as exported")
	}
	// same name, different photo, link mode: must not count or change anything
	if ok, _ := exportPhoto(other, target, false); ok {
		t.Fatal("a link to another photo was counted as exported")
	}
	// now --copy over the link
	if ok, err := exportPhoto(orig, target, true); !ok || err != nil {
		t.Fatalf("copy: %v %v", ok, err)
	}
	if b, _ := os.ReadFile(orig); string(b) != "original photo bytes" {
		t.Fatalf("original was modified: %q", b)
	}
	st, _ := os.Lstat(target)
	if st.Mode()&os.ModeSymlink != 0 {
		t.Fatal("target is still a link")
	}
	if b, _ := os.ReadFile(target); string(b) != "original photo bytes" {
		t.Fatalf("copy has wrong content: %q", b)
	}
	// a different photo copied onto an existing real file: left alone
	if ok, _ := exportPhoto(other, target, true); ok {
		t.Fatal("existing file overwritten")
	}
	if b, _ := os.ReadFile(target); string(b) != "original photo bytes" {
		t.Fatalf("existing export changed: %q", b)
	}
	// a link pointing at another photo, then --copy of a different photo:
	// the original behind the link must survive
	t2 := filepath.Join(dest, "0002_x.JPG")
	os.Symlink(other, t2)
	exportPhoto(orig, t2, true)
	if b, _ := os.ReadFile(other); string(b) != "a different photo" {
		t.Fatalf("photo behind a link was overwritten: %q", b)
	}
	if ents, _ := os.ReadDir(dest); len(ents) != 2 {
		t.Fatalf("leftover temporary files: %d entries", len(ents))
	}
}

func TestLoopbackOnly(t *testing.T) {
	for addr, want := range map[string]bool{
		"127.0.0.1:8088": true, "localhost:8088": true, "[::1]:8088": true,
		":8088": false, "0.0.0.0:8088": false, "[::]:8088": false, "192.168.1.5:8088": false, "photos.lan:8088": false,
	} {
		if got := loopbackOnly(addr); got != want {
			t.Errorf("%s: %v", addr, got)
		}
	}
	for addr, want := range map[string]string{":8088": "localhost:8088", "0.0.0.0:8088": "localhost:8088", "[::]:8088": "localhost:8088", "127.0.0.1:8088": "127.0.0.1:8088"} {
		if got := browseURL(addr); got != want {
			t.Errorf("browseURL(%s) = %s", addr, got)
		}
	}
}

func TestFiniteFlags(t *testing.T) {
	for _, args := range [][]string{{"-x", "NaN"}, {"-x", "inf"}, {"-x", "-Inf"}} {
		fs := flag.NewFlagSet("t", flag.ContinueOnError)
		fs.Float64("x", 0.4, "")
		fs.Parse(args)
		if finiteFlags(fs) == nil {
			t.Errorf("%v accepted", args)
		}
	}
	fs := flag.NewFlagSet("t", flag.ContinueOnError)
	fs.Float64("x", 0.4, "")
	fs.Parse([]string{"-x", "0.55"})
	if err := finiteFlags(fs); err != nil {
		t.Fatal(err)
	}
}

// Changing the aesthetic blend is refused while an index runs (it would keep
// scoring new photos with the previous models); a dry run and listing work.
func TestAestheticChangesWaitForIndex(t *testing.T) {
	dir := t.TempDir()
	// the commands' --data default; never the real ~/.archivis
	t.Setenv("ARCHIVIS_DATA", dir)
	t.Setenv("HOME", t.TempDir())
	unlock, err := indexer.LockIndex(dir)
	if err != nil {
		t.Fatal(err)
	}
	g := &globals{data: dir}
	for _, args := range [][]string{{"use", "eva"}, {"train"}} {
		if err := runAesthetic(g, args); !errors.Is(err, indexer.ErrIndexRunning) {
			t.Errorf("%v during an index: %v", args, err)
		}
	}
	if err := runAesthetic(g, []string{"models"}); err != nil {
		t.Errorf("models during an index: %v", err)
	}
	if err := runAesthetic(g, []string{"train", "--dry-run"}); errors.Is(err, indexer.ErrIndexRunning) {
		t.Errorf("dry run refused: %v", err)
	}
	unlock()
	if err := runAesthetic(g, []string{"use", "eva"}); err != nil {
		t.Errorf("use after the index: %v", err)
	}
}

// The usage lists exactly the commands there are, each on one line as
// "  NAME  summary", up to the empty line before "Global flags": the
// documentation site's command reference is generated from these lines
// (docs/_ext/includes.py), and stops the build at one it cannot read.
func TestUsageListsEveryCommand(t *testing.T) {
	_, rest, ok := strings.Cut(usage, "\nCommands:\n")
	if !ok {
		t.Fatal(`the usage has no "Commands:" line`)
	}
	block, after, ok := strings.Cut(rest, "\n\n")
	if !ok || !strings.HasPrefix(after, "Global flags") {
		t.Fatalf(`the commands do not end with an empty line and "Global flags": %q`, after)
	}
	line := regexp.MustCompile(`^  (\S+)\s{2,}\S.*$`)
	listed := map[string]bool{}
	for _, l := range strings.Split(block, "\n") {
		m := line.FindStringSubmatch(l)
		if m == nil {
			t.Errorf(`not "  NAME  summary" on one line: %q`, l)
			continue
		}
		if listed[m[1]] {
			t.Errorf("%s is listed twice", m[1])
		}
		listed[m[1]] = true
	}
	var missing, unknown []string
	for name := range commands() {
		if !listed[name] {
			missing = append(missing, name)
		}
	}
	for name := range listed {
		if commands()[name] == nil {
			unknown = append(unknown, name)
		}
	}
	sort.Strings(missing)
	sort.Strings(unknown)
	if len(missing) > 0 || len(unknown) > 0 {
		t.Errorf("commands missing from the usage: %v; listed there but no command: %v", missing, unknown)
	}
}

// The usage's line for sets names every subcommand that sets' own help has.
func TestUsageNamesEverySetsSubcommand(t *testing.T) {
	var line string
	for _, l := range strings.Split(usage, "\n") {
		if strings.HasPrefix(l, "  sets ") {
			line = l
		}
	}
	_, list, ok := strings.Cut(line, ": ")
	if !ok {
		t.Fatalf("the usage's line for sets lists no subcommands: %q", line)
	}
	listed := map[string]bool{}
	for _, w := range strings.Split(list, " | ") {
		listed[w] = true
	}
	subs := regexp.MustCompile(`(?m)^  sets (\w+)`).FindAllStringSubmatch(setsHelp, -1)
	if len(subs) < 7 || !listed["list"] {
		t.Fatalf("found %d subcommands in sets' help, and list is listed: %v", len(subs), listed["list"])
	}
	for _, m := range subs {
		if !listed[m[1]] {
			t.Errorf("sets %s is not on the usage's line for sets: %q", m[1], line)
		}
	}
}

// No test here runs a command on the data folder of whoever runs the
// tests: a command's --data defaults to $ARCHIVIS_DATA, else ~/.archivis,
// and both lead to a folder made for this run (see TestMain).
func TestCommandsDefaultToAFolderMadeForTheTests(t *testing.T) {
	if testData == "" {
		t.Fatal("no folder was made for the tests' commands")
	}
	for _, env := range []string{os.Getenv("ARCHIVIS_DATA"), ""} {
		t.Setenv("ARCHIVIS_DATA", env)
		if d := defaultData(); !strings.HasPrefix(d, testData+string(filepath.Separator)) {
			t.Errorf("with ARCHIVIS_DATA=%q a command's data folder is %s, outside %s", env, d, testData)
		}
	}
}

// testData is the folder made for this run's commands.
var testData string

// TestMain keeps every test of this package away from the data folder of
// whoever runs them. A command's --data defaults to $ARCHIVIS_DATA, else
// ~/.archivis, and registering its flags sets that default: a test that
// did not name its own folder in the environment would run its command
// on a real catalogue. Here both lead into a folder made for this run
// (tests still set their own; this is for one that forgets).
func TestMain(m *testing.M) {
	dir, err := os.MkdirTemp("", "archivis-cmd-tests")
	if err == nil {
		dir, err = filepath.EvalSymlinks(dir)
	}
	if err != nil {
		fmt.Fprintln(os.Stderr, "no folder for the tests' commands:", err)
		os.Exit(1)
	}
	testData = dir
	home := filepath.Join(dir, "home")
	os.MkdirAll(home, 0o755)
	os.Setenv("ARCHIVIS_DATA", filepath.Join(dir, "data"))
	os.Unsetenv("PHOTODEX_DATA")
	os.Setenv("HOME", home)
	os.Setenv("USERPROFILE", home) // the home folder on Windows
	code := m.Run()
	os.RemoveAll(dir)
	os.Exit(code)
}
