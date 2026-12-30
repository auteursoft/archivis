// Command archivis indexes a photo archive for face search, natural-language
// search and objective quality ranking, and serves a local web UI over it.
package main

import (
	"cmp"
	"context"
	"encoding/csv"
	"encoding/json"
	"flag"
	"fmt"
	"io"
	"math"
	"net"
	"os"
	"os/signal"
	"path/filepath"
	"runtime"
	"slices"
	"strconv"
	"strings"
	"sync"
	"syscall"
	"time"

	"github.com/auteursoft/archivis/internal/catalog"
	"github.com/auteursoft/archivis/internal/indexer"
	"github.com/auteursoft/archivis/internal/ml"
	"github.com/auteursoft/archivis/internal/store"
	"github.com/auteursoft/archivis/internal/web"
)

const usage = `Archivis — face search and quality ranking for large photo archives

Usage: archivis <command> [flags]

Commands:
  setup        download ONNX Runtime and the models (~900 MB, once)
  index        catalogue photos under one or more folders (incremental, resumable)
  serve        run the web interface (search, people, quality browsing)
  search       search from the terminal: text, --face IMAGE or --like IMAGE
  list         list photos matching quality/metadata filters (paths, csv or json)
  export       symlink or copy matching photos into a folder (e.g. for Lightroom)
  people       list | add NAME FACE_ID... | match | suspects | unlabel | keep | rename | merge | delete
  models       what learns from your feedback, and how to refine it
  verify       read photos again and check their content against the catalogue: status | accept
  meta         what the files say about themselves (XMP, IPTC): backfill | keywords | show
  sidecars     write names given here into XMP sidecars (off by default): write | remove
  sets         photos put together by hand: list | create | add | remove | share | rename | delete | give
  aesthetic    models | train | use ID[=W]... | import FILE | export ID | suspects | exclude | include | excluded | profiles | profile add NAME
  retag        recompute category tags from stored embeddings
  prune        drop catalogue entries for files that no longer exist
  stats        catalogue summary
  groups       bursts, stacks, duplicates and folders: status | rebuild
  quality      MUSIQ scores of photos indexed before it was installed: status | backfill
  flags        photos flagged keep / slow storage / delete: status | set-cold | set-delete | locations | forget | apply | deleted | restore
  roots        the collections (the folders indexed, which Albums starts from): list | add | remove | name | relocate
  errors       show files that failed to index
  inspect      show what Archivis reads from photo files (camera, lens, preview, rotation)
  users        web accounts: list | add-admin | invite | reset | password | role | disable | enable | signout
  settings     list | get NAME | set NAME VALUE (e.g. burst_gap)
  version      which build this is (git commit), to check an upgrade took

Global flags (all commands):
  --data DIR       data directory (default $ARCHIVIS_DATA or ~/.archivis)
  --provider P     cpu | coreml | coreml-gpu | cuda | directml | auto (default auto)
  --clip-provider P, --face-provider P
                   that model alone on another provider (default --provider)
  --ort-lib PATH   path to the onnxruntime shared library

Run "archivis <command> -h" for command flags.
`

type globals struct {
	data     string
	provider string
	// clipProvider and faceProvider, when set, run that model on another
	// provider than the rest (each model where it is fastest)
	clipProvider, faceProvider string
	ortLib                     string
	threads                    int
}

func defaultData() string {
	if d := os.Getenv("ARCHIVIS_DATA"); d != "" {
		return d
	}
	if d := os.Getenv("PHOTODEX_DATA"); d != "" { // the name before Archivis
		return d
	}
	home, _ := os.UserHomeDir()
	return filepath.Join(home, ".archivis")
}

// usesDefaultData reports whether this run relies on the default data
// directory: no --data flag and no data-directory variable.
func usesDefaultData(args []string) bool {
	if os.Getenv("ARCHIVIS_DATA") != "" || os.Getenv("PHOTODEX_DATA") != "" {
		return false
	}
	for _, a := range args {
		if a == "--" {
			break
		}
		if n := strings.TrimLeft(a, "-"); n != a && (n == "data" || strings.HasPrefix(n, "data=")) {
			return false
		}
	}
	return true
}

// adoptOldDataDir moves a catalogue made before the rename to Archivis
// (~/.photodex) to the new location, once. If the move fails it keeps
// using the old directory rather than starting an empty catalogue.
func adoptOldDataDir(old, dir string) string {
	if _, err := os.Stat(dir); err == nil {
		return dir
	}
	if _, err := os.Stat(old); err != nil {
		return dir
	}
	if err := os.Rename(old, dir); err != nil {
		fmt.Fprintf(os.Stderr, "note: using %s (could not rename it to %s: %v)\n", old, dir, err)
		return old
	}
	fmt.Fprintf(os.Stderr, "note: moved your catalogue from %s to %s\n", old, dir)
	return dir
}

func (g *globals) register(fs *flag.FlagSet) {
	fs.StringVar(&g.data, "data", defaultData(), "data directory")
	fs.StringVar(&g.provider, "provider", "auto", "execution provider: cpu, coreml (Neural Engine, GPU, CPU), coreml-gpu (GPU, CPU), cuda, directml, auto")
	fs.StringVar(&g.clipProvider, "clip-provider", "", "execution provider for CLIP alone (search, tags); default --provider")
	fs.StringVar(&g.faceProvider, "face-provider", "", "execution provider for face detection and recognition alone; default --provider")
	fs.StringVar(&g.ortLib, "ort-lib", "", "onnxruntime shared library path")
	fs.IntVar(&g.threads, "threads", 0, "threads per model invocation (0 = automatic)")
}

func (g *globals) modelsDir() string { return filepath.Join(g.data, "models") }

// args are the global options as given, for a command this one starts.
func (g *globals) args() []string {
	a := []string{"--data", g.data}
	for _, o := range []struct{ name, v, def string }{
		{"provider", g.provider, "auto"}, {"clip-provider", g.clipProvider, ""},
		{"face-provider", g.faceProvider, ""}, {"ort-lib", g.ortLib, ""},
	} {
		if o.v != o.def {
			a = append(a, "--"+o.name, o.v)
		}
	}
	if g.threads != 0 {
		a = append(a, "--threads", strconv.Itoa(g.threads))
	}
	return a
}

func newFlagSet(name, help string) *flag.FlagSet {
	fs := flag.NewFlagSet(name, flag.ExitOnError)
	fs.Usage = func() {
		fmt.Fprintf(os.Stderr, "archivis %s — %s\n\nFlags:\n", name, help)
		fs.PrintDefaults()
	}
	return fs
}

// parseInterleaved lets flags appear after positional arguments
// ("archivis index /photos --workers 8").
// parseFlags parses and then rejects non-finite numbers: Go's flag package
// accepts "NaN" and "Inf", and a NaN threshold makes every comparison false,
// silently disabling the check it controls.
func parseFlags(fs *flag.FlagSet, args []string) {
	fs.Parse(args)
	if err := finiteFlags(fs); err != nil {
		fmt.Fprintf(os.Stderr, "%s: %v\n", fs.Name(), err)
		os.Exit(2)
	}
}

func finiteFlags(fs *flag.FlagSet) error {
	var bad error
	fs.Visit(func(f *flag.Flag) {
		if g, ok := f.Value.(flag.Getter); ok && bad == nil {
			if v, ok := g.Get().(float64); ok && (math.IsNaN(v) || math.IsInf(v, 0)) {
				bad = fmt.Errorf("-%s must be a finite number, not %v", f.Name, v)
			}
		}
	})
	return bad
}

func parseInterleaved(fs *flag.FlagSet, args []string) []string {
	var pos []string
	for {
		parseFlags(fs, args)
		args = fs.Args()
		if len(args) == 0 {
			return pos
		}
		pos = append(pos, args[0])
		args = args[1:]
	}
}

type need struct{ faces, clip, musiq bool }

// modelOptions are the face and CLIP models' options: opts, with the
// provider --face-provider or --clip-provider names, if any.
func (g *globals) modelOptions(opts ml.Options) (faces, clip ml.Options) {
	faces, clip = opts, opts
	if g.faceProvider != "" {
		faces.Provider = g.faceProvider
	}
	if g.clipProvider != "" {
		clip.Provider = g.clipProvider
	}
	return faces, clip
}

// loadEngines loads the models an index run asks for (a variable so tests
// can run one without them).
var loadEngines = (*globals).engines

// engines loads the requested models.
func (g *globals) engines(n need, workers int) (*indexer.Engines, error) {
	lib := g.ortLib
	if lib == "" {
		if p := filepath.Join(g.data, "lib", ml.LibraryName()); fileExists(p) {
			lib = p
		}
	}
	threads := g.threads
	if threads <= 0 {
		threads = max(1, runtime.NumCPU()/max(1, workers))
	}
	opts := ml.Options{LibraryPath: lib, Provider: g.provider, IntraOpThreads: threads}
	if err := ml.Init(opts); err != nil {
		return nil, err
	}
	faceOpts, clipOpts := g.modelOptions(opts)
	eng := &indexer.Engines{}
	var err error
	if n.faces {
		if eng.Faces, err = ml.NewFaceEngine(filepath.Join(g.modelsDir(), "buffalo_l"), faceOpts); err != nil {
			return nil, fmt.Errorf("%w\n(run `archivis setup` first)", err)
		}
	}
	if n.clip {
		if eng.CLIP, err = ml.NewCLIP(filepath.Join(g.modelsDir(), "clip"), clipOpts); err != nil {
			return nil, fmt.Errorf("%w\n(run `archivis setup` first)", err)
		}
		if eng.CLIP.HasText() {
			cats, err := indexer.LoadCategories(filepath.Join(g.data, "categories.txt"))
			if err != nil {
				return nil, err
			}
			if eng.Tagger, err = indexer.NewTagger(eng.CLIP, cats); err != nil {
				return nil, err
			}
			if eng.Sources, err = indexer.NewSources(eng.CLIP); err != nil {
				return nil, err
			}
		}
	}
	if n.musiq {
		// optional: without it the technical score is the measurements'
		// rating alone, as before MUSIQ was added
		if !fileExists(filepath.Join(g.modelsDir(), "musiq", "koniq.onnx")) {
			fmt.Fprintln(os.Stderr, "note: MUSIQ is not installed, so technical scores use archivis's measurements alone; run `archivis setup` to add it")
		} else if m, err := ml.NewMUSIQ(g.modelsDir(), clipOpts); err != nil {
			fmt.Fprintf(os.Stderr, "warning: MUSIQ could not be loaded, so technical scores use archivis's measurements alone: %v\n", err)
		} else {
			eng.MUSIQ = m // only a loaded model: a nil *ml.MUSIQ would be a non-nil scorer
		}
	}
	return eng, nil
}

func fileExists(p string) bool { _, err := os.Stat(p); return err == nil }

// commands is every command by name. The usage above lists each of them
// (TestUsageListsEveryCommand).
func commands() map[string]func(*globals, []string) error {
	return map[string]func(*globals, []string) error{
		"setup": runSetup, "index": runIndex, "serve": runServe, "search": runSearch,
		"list": runList, "export": runExport, "people": runPeople, "retag": runRetag,
		"prune": runPrune, "stats": runStats, "errors": runErrors, "aesthetic": runAesthetic, "inspect": runInspect,
		"users": runUsers, "version": runVersion, "settings": runSettings, "groups": runGroups, "quality": runQuality, "flags": runFlags,
		"roots": runRoots, "verify": runVerify, "meta": runMeta, "sidecars": runSidecars, "sets": runSets, "models": runModels,
	}
}

func main() {
	if len(os.Args) < 2 || os.Args[1] == "-h" || os.Args[1] == "--help" || os.Args[1] == "help" {
		fmt.Print(usage)
		return
	}
	g := &globals{}
	cmd, args := splitCommand(os.Args[1:])
	if cmd == "" && wantsVersion(args) { // --version, also after global flags
		printVersion(os.Stdout)
		return
	}
	fn, ok := commands()[cmd]
	if cmd == "" {
		fmt.Print(usage)
		os.Exit(2)
	}
	if !ok {
		fmt.Fprintf(os.Stderr, "unknown command %q\n\n%s", cmd, usage)
		os.Exit(2)
	}
	if cmd != "version" && usesDefaultData(args) { // a version check changes nothing
		home, _ := os.UserHomeDir()
		dir := filepath.Join(home, ".archivis")
		if got := adoptOldDataDir(filepath.Join(home, ".photodex"), dir); got != dir {
			os.Setenv("ARCHIVIS_DATA", got) // the move failed: keep using the old directory
		}
	}
	if err := fn(g, args); err != nil {
		fmt.Fprintln(os.Stderr, "error:", err)
		os.Exit(1)
	}
}

// splitCommand finds the command word even when global flags come first
// ("archivis --data /x stats"), moving those flags after the command.
func splitCommand(argv []string) (string, []string) {
	valued := valuedGlobals()
	var pre []string
	for i := 0; i < len(argv); i++ {
		a := argv[i]
		if !strings.HasPrefix(a, "-") {
			return a, append(append([]string{}, argv[i+1:]...), pre...)
		}
		pre = append(pre, a)
		name := strings.TrimLeft(a, "-")
		if !strings.Contains(name, "=") && valued[name] && i+1 < len(argv) {
			i++
			pre = append(pre, argv[i])
		}
	}
	return "", pre
}

// valuedGlobals are the global flags that take a value (all but booleans),
// read from register so that a flag added there is never missed here.
func valuedGlobals() map[string]bool {
	var g globals
	fs := flag.NewFlagSet("", flag.ContinueOnError)
	g.register(fs)
	valued := map[string]bool{}
	fs.VisitAll(func(f *flag.Flag) {
		if b, ok := f.Value.(interface{ IsBoolFlag() bool }); !ok || !b.IsBoolFlag() {
			valued[f.Name] = true
		}
	})
	return valued
}

func signalContext() (context.Context, context.CancelFunc) {
	ctx, cancel := context.WithCancel(context.Background())
	ch := make(chan os.Signal, 2)
	signal.Notify(ch, os.Interrupt, syscall.SIGTERM)
	go func() {
		<-ch
		fmt.Fprintln(os.Stderr, "\nstopping after in-flight photos finish (Ctrl-C again to abort)…")
		cancel()
		<-ch
		os.Exit(130)
	}()
	return ctx, cancel
}

// recordOfflineRoots records folders for Albums when none of them could be
// indexed (drives not mounted), so they show once mounted; only into a
// catalogue that already exists, never creating one for it.
func recordOfflineRoots(data string, roots []string) {
	db := indexer.Layout{Dir: data}.DB()
	if _, err := os.Stat(db); err != nil {
		return
	}
	st, err := store.Open(db)
	if err == nil {
		err = st.RecordRoots(roots)
		st.Close()
	}
	if err != nil {
		fmt.Fprintf(os.Stderr, "warning: recording the folders for Albums: %v\n", err)
	}
}

func runIndex(g *globals, args []string) error {
	fs := newFlagSet("index", "Catalogue photos under the given folders; without folders, under every collection (archivis roots, or the web interface's Storage page).")
	workers := fs.Int("workers", runtime.NumCPU(), "parallel photos in flight")
	force := fs.Bool("force", false, "re-analyse photos even if unchanged")
	retry := fs.Bool("retry-errors", false, "retry files that failed before")
	var excludes multiFlag
	fs.Var(&excludes, "exclude", "skip paths containing this text or dir names matching this glob (repeatable)")
	noFaces := fs.Bool("no-faces", false, "skip face detection")
	noMatch := fs.Bool("no-match", false, "don't auto-label people after indexing")
	minBytes := fs.Int64("min-bytes", 4096, "skip files smaller than this many bytes (icons, tiny thumbnails)")
	backfill := fs.Duration("backfill", 0, "afterwards, spend up to this long (e.g. 2h) scoring photos indexed before MUSIQ was installed (archivis quality backfill does them all at once)")
	verify := fs.Duration("verify", 0, "afterwards, spend up to this long (e.g. 30m) reading photos again and comparing their content with the catalogue, the ones checked longest ago first; the run ends with an error if a photo is found corrupted or can't be read (archivis verify does it on demand)")
	applyFl := fs.Bool("apply-flags", false, "afterwards, move the photos admins flagged for slow storage or deletion to the locations set with archivis flags (nothing, with a note, if a location is not set or its drive is not there)")
	only := fs.String("only", "", "index just this collection (one of those archivis roots lists), with the --exclude, --min-bytes, --no-faces and --no-match of the last run without --only for any of them not given; the Storage page's Index now runs this")
	prune := fs.Bool("prune", false, "afterwards, remove photos deleted from these folders from the catalogue; only when every folder is there and not empty (an unmounted drive's is not) before and after the run, and the run read and recorded everything; else an error says why and nothing is removed")
	g.register(fs)
	roots := parseInterleaved(fs, args)
	if *prune && *force {
		return fmt.Errorf("--prune can't be used with --force: re-analysing every photo doesn't recognise moved ones, so pruning would drop their old records with their names and ratings; run --force without --prune, and --prune on a later run")
	}
	named := len(roots) > 0 // the folders given, not the collections
	for _, r := range roots {
		if strings.TrimSpace(r) == "" {
			return fmt.Errorf("an empty folder name was given (a variable not set in the job's command?): it would be taken for the folder archivis runs in")
		}
	}
	switch {
	case *only != "" && named:
		return fmt.Errorf("--only takes one collection: give no other folders")
	case *only != "":
		c, err := recordedCollection(g.data, *only)
		if err != nil {
			return err
		}
		roots = []string{c}
		// catalogued as the last run without --only did, which Index now
		// knows nothing of: what the nightly job excludes stays out
		last, err := recordedIndexOptions(g.data)
		if err != nil {
			return err
		}
		if last != nil {
			given := map[string]bool{}
			fs.Visit(func(f *flag.Flag) { given[f.Name] = true })
			o := indexOptions{Exclude: excludes, MinBytes: *minBytes, NoFaces: *noFaces, NoMatch: *noMatch}
			if used := o.fill(*last, given); len(used) > 0 {
				fmt.Fprintf(os.Stderr, "with the options of the last run without --only: %s\n", strings.Join(used, " "))
			}
			excludes, *minBytes, *noFaces, *noMatch = o.Exclude, o.MinBytes, o.NoFaces, o.NoMatch
		}
	case !named:
		rs, err := recordedCollections(g.data)
		if err != nil {
			return err
		}
		if len(rs) == 0 {
			return fmt.Errorf("no collections yet: give the folders to index (archivis index /Volumes/Archive1), or add them with archivis roots add or on the web interface's Storage page")
		}
		roots = rs
	}
	fmt.Fprintf(os.Stderr, "%s %s: indexing %s\n", time.Now().Format("2006-01-02 15:04:05"), versionInfo(), strings.Join(roots, ", "))
	// A drive that isn't mounted shouldn't stop the others from being
	// indexed (e.g. a nightly job over several archive drives).
	var avail []string
	notReady := map[string]string{} // for --prune: why a folder can't show deletions, as indexing starts
	for _, r := range roots {
		if p := folderProblem(r); p != "" {
			notReady[r] = p
		}
		if st, err := os.Stat(r); err != nil || !st.IsDir() {
			fmt.Fprintf(os.Stderr, "warning: skipping %s: not a folder (drive not mounted?)\n", r)
			continue
		}
		avail = append(avail, r)
	}
	if len(avail) == 0 {
		// only the folders given: the collections are recorded already,
		// and this is before the index lock, so one the Storage page (or
		// archivis roots remove) stopped indexing since they were looked
		// up would be recorded again
		if named {
			recordOfflineRoots(g.data, roots)
		}
		return fmt.Errorf("none of the folders to index exist: %s", strings.Join(roots, ", "))
	}
	asked := roots // recorded for Albums, mounted or not
	roots = avail
	if err := os.MkdirAll(g.data, 0o755); err != nil {
		return err
	}
	unlock, err := indexer.LockIndex(g.data)
	if err != nil {
		return err
	}
	release := sync.OnceFunc(unlock)
	defer release()
	eng, err := loadEngines(g, need{faces: !*noFaces, clip: true, musiq: true}, *workers)
	if err != nil {
		return err
	}
	cat, err := catalog.Open(g.data, eng)
	if err != nil {
		return err
	}
	defer cat.Close()
	switch {
	case *only != "":
		// looked up before the lock was taken: the Storage page (or
		// archivis roots remove) may have stopped indexing it since. It
		// is not recorded again, and not indexed
		rs, err := cat.Store.Roots()
		if err != nil {
			return err
		}
		if !slices.Contains(rs, asked[0]) {
			return fmt.Errorf("%s is no longer a collection (indexing it was stopped as this run started): nothing was indexed", asked[0])
		}
	case !named:
		// a run without folders follows the list of collections, which it
		// read before the lock was taken too: one whose indexing was
		// stopped since is not indexed, and nothing is recorded, as the
		// list is what was recorded. (One added since waits for the next
		// run, or for Index now.)
		rs, err := cat.Store.Roots()
		if err != nil {
			return err
		}
		for _, r := range asked {
			if !slices.Contains(rs, r) {
				fmt.Fprintf(os.Stderr, "warning: %s is no longer a collection (indexing it was stopped as this run started): not indexed\n", r)
				delete(notReady, r)
			}
		}
		asked, roots = stillCollections(asked, rs), stillCollections(roots, rs)
		if len(roots) == 0 {
			if len(asked) == 0 {
				return fmt.Errorf("the collections are no longer collections (indexing them was stopped as this run started): nothing was indexed")
			}
			return fmt.Errorf("none of the folders to index exist: %s", strings.Join(asked, ", "))
		}
	default:
		if err := cat.Store.RecordRoots(asked); err != nil {
			fmt.Fprintf(os.Stderr, "warning: recording the indexed folders for Albums: %v\n", err)
		}
	}
	if *only == "" {
		// a job that names its folders re-adds those removed on the
		// Storage page, and misses those added there: the page says so
		cat.Store.SetMeta(store.MetaIndexNamedFolders, map[bool]string{true: strings.Join(asked, "\n"), false: ""}[named])
		// and what it catalogues, for a run with --only to do the same
		if err := recordIndexOptions(cat.Store, indexOptions{Exclude: excludes, MinBytes: *minBytes, NoFaces: *noFaces, NoMatch: *noMatch}); err != nil {
			fmt.Fprintf(os.Stderr, "warning: recording this run's options for Index now: %v\n", err)
		}
	}
	if *applyFl {
		// photos asked back from the delete location go back before the
		// index, which catalogues them again tonight, with what people
		// had given them
		res, err := indexer.ApplyRestores(cat.Store, false, func(f string, a ...any) { fmt.Fprintf(os.Stderr, f, a...) })
		if err != nil {
			fmt.Fprintf(os.Stderr, "warning: restoring photos from the delete location: %v (retried on the next run)\n", err)
		}
		reportRestores(os.Stderr, res, false)
	}
	ctx, cancel := signalContext()
	defer cancel()
	ix := indexer.New(indexer.Config{
		Roots: roots, Exclude: excludes, Workers: *workers, Force: *force,
		RetryErrors: *retry, MinBytes: *minBytes, Progress: os.Stderr,
	}, cat.Store, eng, cat.Layout)
	fmt.Fprintf(os.Stderr, "indexing %s with %d workers (Ctrl-C to stop; rerun to resume)\n", strings.Join(roots, ", "), *workers)
	runErr := ix.Run(ctx)
	if runErr != nil && runErr != context.Canceled {
		return runErr
	}
	if ctx.Err() == nil {
		var pj *pruneJob
		if *prune && runErr == nil {
			pj = &pruneJob{folders: asked, notReady: notReady, gaps: ix.Stats.Gaps.Load()}
		}
		flagsThenCleanUp(ctx, cat.Store, *applyFl, pj, os.Stderr)
	}
	if !*noMatch && ctx.Err() == nil {
		// The photos are indexed either way; a failure here only means named
		// people were not matched, so say so and how to retry.
		if err := cat.Refresh(); err != nil {
			return fmt.Errorf("indexing finished, but loading the new faces for auto-labelling failed: %w (retry with `archivis people match`)", err)
		}
		n, err := cat.AutoMatch(catalog.MatchFromSettings(cat.Store.GetSettings()))
		if err != nil {
			return fmt.Errorf("indexing finished, but auto-labelling named people failed: %w (retry with `archivis people match`)", err)
		}
		if n > 0 {
			fmt.Fprintf(os.Stderr, "auto-labelled %d faces of named people\n", n)
		}
	}
	if ctx.Err() == nil {
		// under the index lock, before regrouping lets another run in
		sidecarsAfterIndex(ctx, cat.Store, os.Stderr)
	}
	if ctx.Err() == nil {
		classifySources(ctx, cat.Store, eng.Sources, false)
	}
	if *backfill > 0 && ctx.Err() == nil {
		backfillMUSIQ(ctx, cat.Store, eng.MUSIQ, time.Now().Add(*backfill), max(1, *workers/2), os.Stderr)
	}
	var check func() error
	if *verify > 0 {
		check = func() error { return verifyAfterIndex(ctx, cat.Store, *verify, os.Stderr) }
	}
	verifyErr := checkThenRegroup(ctx, release, check, func() { regroupAndMark(ctx, g.data, cat.Store) })
	st, _ := cat.Store.Stats()
	fmt.Fprintf(os.Stderr, "catalogue: %d photos, %d faces, %d people\n", st.Photos, st.Faces, st.People)
	if verifyErr != nil {
		return fmt.Errorf("indexing finished, but checking files (--verify) failed: %w", verifyErr)
	}
	return nil
}

// indexOptions are the index options that change what is catalogued:
// which files (--exclude, --min-bytes), their faces (--no-faces) and the
// names put on them (--no-match). A run without --only records its own
// (store.MetaIndexOptions).
type indexOptions struct {
	Exclude  []string `json:"exclude"`
	MinBytes int64    `json:"min_bytes"`
	NoFaces  bool     `json:"no_faces"`
	NoMatch  bool     `json:"no_match"`
}

// fill takes from last each option that was not given on the command line
// (given, by flag name), and returns those it took that say something, as
// they would be written there.
func (o *indexOptions) fill(last indexOptions, given map[string]bool) []string {
	var used []string
	if !given["exclude"] {
		o.Exclude = last.Exclude
		for _, e := range last.Exclude {
			used = append(used, "--exclude", strconv.Quote(e))
		}
	}
	if !given["min-bytes"] {
		o.MinBytes = last.MinBytes
		used = append(used, "--min-bytes", strconv.FormatInt(last.MinBytes, 10))
	}
	if !given["no-faces"] {
		if o.NoFaces = last.NoFaces; o.NoFaces {
			used = append(used, "--no-faces")
		}
	}
	if !given["no-match"] {
		if o.NoMatch = last.NoMatch; o.NoMatch {
			used = append(used, "--no-match")
		}
	}
	return used
}

func recordIndexOptions(st *store.Store, o indexOptions) error {
	b, err := json.Marshal(o)
	if err != nil {
		return err
	}
	return st.SetMeta(store.MetaIndexOptions, string(b))
}

// recordedIndexOptions are the options the last index run without --only
// recorded in the catalogue in data (nil if none has), read without
// creating one.
func recordedIndexOptions(data string) (*indexOptions, error) {
	db := indexer.Layout{Dir: data}.DB()
	if _, err := os.Stat(db); err != nil {
		return nil, nil
	}
	st, err := store.Open(db)
	if err != nil {
		return nil, err
	}
	defer st.Close()
	v := st.GetMeta(store.MetaIndexOptions)
	if v == "" {
		return nil, nil
	}
	var o indexOptions
	if err := json.Unmarshal([]byte(v), &o); err != nil {
		return nil, fmt.Errorf("the index options recorded by the last run can't be read (%v): give --exclude and --min-bytes with --only, or run archivis index without --only first", err)
	}
	return &o, nil
}

type multiFlag []string

func (m *multiFlag) String() string     { return strings.Join(*m, ",") }
func (m *multiFlag) Set(v string) error { *m = append(*m, v); return nil }

func runServe(g *globals, args []string) error {
	fs := newFlagSet("serve", "Run the web interface.")
	addr := fs.String("addr", "127.0.0.1:8088", "listen address (use 0.0.0.0:8088 to expose on your network)")
	auth := fs.String("auth", cmp.Or(os.Getenv("ARCHIVIS_AUTH"), os.Getenv("PHOTODEX_AUTH")), "require HTTP basic auth, as user:password, until the first account exists (see archivis users; default $ARCHIVIS_AUTH, which keeps it out of the process list)")
	g.register(fs)
	parseFlags(fs, args)
	eng, err := g.engines(need{faces: true, clip: true}, 1)
	if err != nil {
		return err
	}
	cat, err := catalog.Open(g.data, eng)
	if err != nil {
		return err
	}
	defer cat.Close()
	srv := web.New(cat)
	srv.Auth = *auth
	if exe, err := os.Executable(); err == nil {
		srv.IndexCommand = web.IndexCommandFor(exe, g.args()) // the Storage page's Index now
	}
	// photos catalogued before memes were told apart: worked out from their
	// stored embeddings, in the server's background work (until then they
	// show), which stops before the catalogue closes
	srv.OnStart = func(ctx context.Context) {
		classifySources(ctx, cat.Store, eng.Sources, false)
		markScreenshots(ctx, cat.Store)
	}
	accounts, err := cat.Store.HasUsers()
	if err != nil {
		return err
	}
	if accounts && *auth != "" {
		fmt.Fprintln(os.Stderr, "note: accounts exist, so --auth / ARCHIVIS_AUTH is ignored; everyone signs in with their own account")
	} else if u, p, ok := strings.Cut(*auth, ":"); *auth != "" && (!ok || u == "" || p == "") {
		return fmt.Errorf("--auth / ARCHIVIS_AUTH must be user:password")
	}
	if !loopbackOnly(*addr) && *auth == "" && !accounts {
		fmt.Fprintf(os.Stderr, "warning: %s is reachable from other machines and --auth is not set; anyone on your network can browse your photos\n", *addr)
	}
	fmt.Fprintf(os.Stderr, "%s: %d photos, %d faces loaded — open http://%s\n", versionInfo(), cat.PhotoIndex().Len(), cat.FaceIndex().Len(), browseURL(*addr))
	return srv.ListenAndServe(*addr)
}

// explicitSort is the --sort order for search results, or "" (keep the
// similarity ranking) when --sort wasn't given: its default ("overall")
// suits browsing, not searching.
func explicitSort(fs *flag.FlagSet, f *store.Filter) string {
	set := false
	fs.Visit(func(fl *flag.Flag) {
		if fl.Name == "sort" {
			set = true
		}
	})
	if !set {
		return ""
	}
	return f.Sort
}

// loopbackOnly reports whether a listen address accepts connections only
// from this machine. ":8088", "0.0.0.0:8088", "[::]:8088" and LAN addresses
// do not.
func loopbackOnly(addr string) bool {
	host, _, err := net.SplitHostPort(addr)
	if err != nil {
		return false
	}
	if host == "localhost" {
		return true
	}
	ip := net.ParseIP(host)
	return ip != nil && ip.IsLoopback()
}

// browseURL is the address to open in a browser for a listen address.
func browseURL(addr string) string {
	host, port, err := net.SplitHostPort(addr)
	if err != nil {
		return addr
	}
	if ip := net.ParseIP(host); host == "" || (ip != nil && ip.IsUnspecified()) {
		host = "localhost"
	}
	return net.JoinHostPort(host, port)
}

// filterFlags registers the shared quality/metadata filters.
func filterFlags(fs *flag.FlagSet) *store.Filter {
	f := &store.Filter{}
	fs.Float64Var(&f.MinOverall, "min-overall", 0, "minimum overall score (0-100)")
	fs.Float64Var(&f.MinTechnical, "min-technical", 0, "minimum technical score (0-100)")
	fs.Float64Var(&f.MinFocus, "min-focus", 0, "minimum focus score (0-1)")
	fs.Float64Var(&f.MinExposure, "min-exposure", 0, "minimum exposure score (0-1)")
	fs.Float64Var(&f.MinAesthetic, "min-aesthetic", 0, "minimum aesthetic rating (0-10; most photos score 4-7.5)")
	fs.Float64Var(&f.MaxCast, "max-cast", 0, "maximum colour cast strength (e.g. 6)")
	fs.StringVar(&f.Camera, "camera", "", "camera make/model contains")
	fs.StringVar(&f.Lens, "lens", "", "lens contains")
	fs.StringVar(&f.PathContains, "path", "", "path contains")
	fs.StringVar(&f.Tag, "tag", "", "category tag (see `archivis stats`)")
	fs.StringVar(&f.Keyword, "keyword", "", "a keyword the file carries (see archivis meta keywords)")
	fs.StringVar(&f.Words, "words", "", "words in the file's title, headline, caption, keywords or place")
	fs.StringVar(&f.Faces, "faces", "", "any | none | 1 | group")
	fs.StringVar(&f.Mono, "mono", "", "only | exclude black & white")
	fs.StringVar(&f.Source, "source", "", "photos (no memes or screenshots) | camera | saved | memes")
	fs.StringVar(&f.Copies, "copies", "", "one (no other copy of its content catalogued) | many")
	fs.IntVar(&f.Year, "year", 0, "year taken")
	fs.IntVar(&f.YearFrom, "year-from", 0, "taken in this year or later")
	fs.IntVar(&f.YearTo, "year-to", 0, "taken in this year or earlier")
	fs.StringVar(&f.Sort, "sort", "overall", "overall|technical|aesthetic|aesthetic:PROFILE|sharpness|newest|oldest|colorful|faces|worst|path (aesthetic:PROFILE: by an aesthetic profile's score; archivis aesthetic profiles lists them)")
	fs.IntVar(&f.Limit, "limit", 100, "maximum results (0 = all)")
	return f
}

// setFlag is --set, resolved by useSet once the catalogue is open.
func setFlag(fs *flag.FlagSet) *string {
	return fs.String("set", "", "only the photos in this set (its number or name: see archivis sets)")
}

// useSet narrows f to the set named, if any.
func useSet(st *store.Store, f *store.Filter, ref string) error {
	if ref == "" {
		return nil
	}
	x, err := findSet(st, ref)
	if err != nil {
		return err
	}
	f.Set = x.ID
	return nil
}

// profileSort refuses --sort aesthetic:PROFILE for a profile there is
// none of, with the ones there are.
func profileSort(st *store.Store, f *store.Filter) error {
	name, ok := strings.CutPrefix(f.Sort, "aesthetic:")
	if !ok {
		return nil
	}
	if in, ok := store.SortProfile(f.Sort); ok {
		p, err := st.Profile(in)
		if err != nil || p != nil {
			return err
		}
	}
	ps, err := st.Profiles()
	if err != nil {
		return err
	}
	var names []string
	for _, p := range ps {
		names = append(names, p.Name)
	}
	if len(names) == 0 {
		return fmt.Errorf("--sort aesthetic:%s: %w %q, and none has been added (archivis aesthetic profile add NAME)", name, store.ErrNoProfile, name)
	}
	return fmt.Errorf("--sort aesthetic:%s: %w %q (there are: %s)", name, store.ErrNoProfile, name, strings.Join(names, ", "))
}

func personFilter(cat *catalog.Catalog, name string, f *store.Filter) error {
	if name == "" {
		return nil
	}
	p, err := cat.Store.PersonByName(name)
	if err != nil {
		return err
	}
	if p == nil {
		return fmt.Errorf("no person named %q", name)
	}
	f.PersonID = p.ID
	return nil
}

func runSearch(g *globals, args []string) error {
	fs := newFlagSet("search", `Search: archivis search "children playing in snow" | --face img.jpg | --like img.jpg`)
	faceImg := fs.String("face", "", "find photos of the person in this image (largest face)")
	likeImg := fs.String("like", "", "find photos that look like this image")
	minSim := fs.Float64("min-sim", 0.4, "minimum face similarity for --face")
	person := fs.String("person", "", "only photos of this named person")
	format := fs.String("format", "table", "table | paths | csv | json")
	f := filterFlags(fs)
	g.register(fs)
	text := strings.Join(parseInterleaved(fs, args), " ")
	if text == "" && *faceImg == "" && *likeImg == "" {
		return fmt.Errorf("give a text query, --face IMAGE or --like IMAGE")
	}
	eng, err := g.engines(need{faces: *faceImg != "", clip: true}, 1)
	if err != nil {
		return err
	}
	cat, err := catalog.Open(g.data, eng)
	if err != nil {
		return err
	}
	defer cat.Close()
	if err := personFilter(cat, *person, f); err != nil {
		return err
	}
	if err := profileSort(cat.Store, f); err != nil {
		return err
	}
	if f.Limit <= 0 {
		f.Limit = math.MaxInt32 // --limit 0: everything
	}
	switch {
	case *faceImg != "":
		q, err := cat.AnalyzeQueryFile(*faceImg)
		if err != nil {
			return err
		}
		if len(q.Analysis.Faces) == 0 {
			return fmt.Errorf("no face found in %s", *faceImg)
		}
		best := 0
		for i, fc := range q.Analysis.Faces {
			if fc.Width() > q.Analysis.Faces[best].Width() {
				best = i
			}
		}
		ph, err := cat.SearchFacePhotos(q.Analysis.Faces[best].Embedding, *f, f.Limit, float32(*minSim))
		if err != nil {
			return err
		}
		if err := catalog.SortHits(cat.Store, ph, explicitSort(fs, f)); err != nil {
			return err
		}
		return printPhotos(ph, *format)
	case *likeImg != "":
		q, err := cat.AnalyzeQueryFile(*likeImg)
		if err != nil {
			return err
		}
		hits, err := cat.SearchVector(q.Analysis.CLIP, *f, f.Limit)
		if err != nil {
			return err
		}
		if err := catalog.SortHits(cat.Store, hits, explicitSort(fs, f)); err != nil {
			return err
		}
		return printPhotos(hits, *format)
	default:
		hits, err := cat.SearchText(text, *f, f.Limit)
		if err != nil {
			return err
		}
		if err := catalog.SortHits(cat.Store, hits, explicitSort(fs, f)); err != nil {
			return err
		}
		return printPhotos(hits, *format)
	}
}

func runList(g *globals, args []string) error {
	fs := newFlagSet("list", "List photos by quality/metadata filters, e.g. --min-focus 0.7 --sort aesthetic")
	person := fs.String("person", "", "only photos of this named person")
	format := fs.String("format", "table", "table | paths | csv | json")
	f := filterFlags(fs)
	set := setFlag(fs)
	g.register(fs)
	parseFlags(fs, args)
	cat, err := catalog.Open(g.data, nil)
	if err != nil {
		return err
	}
	defer cat.Close()
	if err := personFilter(cat, *person, f); err != nil {
		return err
	}
	if err := profileSort(cat.Store, f); err != nil {
		return err
	}
	if err := useSet(cat.Store, f, *set); err != nil {
		return err
	}
	if f.Limit <= 0 {
		f.Limit = math.MaxInt32 // --limit 0: everything
	}
	ps, total, err := cat.Store.Browse(*f)
	if err != nil {
		return err
	}
	hits := make([]catalog.PhotoHit, len(ps))
	for i, p := range ps {
		hits[i] = catalog.PhotoHit{Photo: p}
	}
	// stderr, so `--format paths|csv|json` output stays clean for scripts
	if *format == "table" {
		fmt.Fprintf(os.Stderr, "%d of %d matching photos\n", len(ps), total)
	} else if total > len(ps)+f.Offset {
		fmt.Fprintf(os.Stderr, "note: %d photos match; listed %d (raise --limit, or 0 for all)\n", total, len(ps))
	}
	return printPhotos(hits, *format)
}

func runExport(g *globals, args []string) error {
	fs := newFlagSet("export", "Link or copy photos matching filters into a folder: archivis export --min-overall 75 --person Alice ./picks")
	person := fs.String("person", "", "only photos of this named person")
	query := fs.String("query", "", "natural-language query to rank by")
	cp := fs.Bool("copy", false, "copy files instead of symlinking")
	f := filterFlags(fs)
	set := setFlag(fs)
	g.register(fs)
	pos := parseInterleaved(fs, args)
	if len(pos) != 1 {
		return fmt.Errorf("give exactly one destination folder")
	}
	dest := pos[0]
	var eng *indexer.Engines
	var err error
	if *query != "" {
		if eng, err = g.engines(need{clip: true}, 1); err != nil {
			return err
		}
	}
	cat, err := catalog.Open(g.data, eng)
	if err != nil {
		return err
	}
	defer cat.Close()
	if err := personFilter(cat, *person, f); err != nil {
		return err
	}
	if err := profileSort(cat.Store, f); err != nil {
		return err
	}
	if err := useSet(cat.Store, f, *set); err != nil {
		return err
	}
	if f.Limit <= 0 {
		f.Limit = math.MaxInt32 // --limit 0: everything
	}
	var ps []store.Photo
	total := -1
	if *query != "" {
		hits, err := cat.SearchText(*query, *f, f.Limit)
		if err != nil {
			return err
		}
		if err := catalog.SortHits(cat.Store, hits, explicitSort(fs, f)); err != nil {
			return err
		}
		for _, h := range hits {
			ps = append(ps, h.Photo)
		}
	} else if ps, total, err = cat.Store.Browse(*f); err != nil {
		return err
	}
	if err := os.MkdirAll(dest, 0o755); err != nil {
		return err
	}
	n := 0
	for i, p := range ps {
		name := fmt.Sprintf("%04d_%s", i+1, filepath.Base(p.Path))
		ok, err := exportPhoto(p.Path, filepath.Join(dest, name), *cp)
		if err != nil {
			return err
		}
		if ok {
			n++
		}
	}
	fmt.Printf("exported %d photos to %s\n", n, dest)
	if total > len(ps) {
		fmt.Fprintf(os.Stderr, "note: %d photos match; only the first %d were exported (raise --limit, or 0 for all)\n", total, len(ps))
	}
	return nil
}

// exportPhoto links or copies src to target without ever writing through an
// existing name: a copy is written to a temporary file and renamed into
// place, which replaces a symlink rather than following it (a plain
// os.Create would truncate the original a previous export's link points
// to). A link from an earlier export is replaced by the copy; any other
// existing file is left alone and reported. It returns whether target now
// holds src.
func exportPhoto(src, target string, copyFile bool) (bool, error) {
	if st, err := os.Lstat(target); err == nil {
		link, _ := os.Readlink(target)
		isLink := st.Mode()&os.ModeSymlink != 0
		switch {
		case !copyFile && isLink && link == src:
			return true, nil // already exported
		case copyFile && isLink:
			// becomes a real copy below; the link itself is replaced
		default:
			fmt.Fprintf(os.Stderr, "skip: %s already exists (not overwriting)\n", target)
			return false, nil
		}
	}
	if !copyFile {
		return true, os.Symlink(src, target)
	}
	in, err := os.Open(src)
	if err != nil {
		fmt.Fprintln(os.Stderr, "skip:", err)
		return false, nil
	}
	defer in.Close()
	tmp, err := os.CreateTemp(filepath.Dir(target), ".export-*")
	if err != nil {
		return false, err
	}
	_, err = io.Copy(tmp, in)
	if cerr := tmp.Close(); err == nil {
		err = cerr
	}
	if err == nil {
		err = os.Chmod(tmp.Name(), 0o644)
	}
	if err == nil {
		err = os.Rename(tmp.Name(), target)
	}
	if err != nil {
		os.Remove(tmp.Name())
		return false, err
	}
	return true, nil
}

func printPhotos(hits []catalog.PhotoHit, format string) error {
	switch format {
	case "paths":
		for _, h := range hits {
			fmt.Println(h.Path)
		}
	case "csv":
		w := csv.NewWriter(os.Stdout)
		w.Write([]string{"path", "score", "overall", "technical", "aesthetic", "focus", "exposure", "color", "noise", "faces", "taken", "camera", "lens"})
		for _, h := range hits {
			w.Write([]string{h.Path, fmt.Sprintf("%.3f", h.Score), f1(h.Overall), f1(h.Technical), f2(h.Aesthetic.Float64),
				f2(h.FocusScore), f2(h.ExposureScore), f2(h.ColorScore), f2(h.NoiseScore), fmt.Sprint(h.FaceCount),
				takenStr(h.TakenAt), strings.TrimSpace(h.CameraMake + " " + h.CameraModel), h.Lens})
		}
		w.Flush()
	case "json":
		type row struct {
			Path      string   `json:"path"`
			Score     float32  `json:"score,omitempty"`
			Overall   float64  `json:"overall"`
			Technical float64  `json:"technical"`
			Aesthetic *float64 `json:"aesthetic,omitempty"`
			Focus     float64  `json:"focus"`
			Exposure  float64  `json:"exposure"`
			Color     float64  `json:"color"`
			Noise     float64  `json:"noise"`
			Faces     int      `json:"faces"`
			Taken     string   `json:"taken,omitempty"`
			Camera    string   `json:"camera,omitempty"`
		}
		var rows []row
		for _, h := range hits {
			r := row{Path: h.Path, Score: h.Score, Overall: h.Overall, Technical: h.Technical, Focus: h.FocusScore,
				Exposure: h.ExposureScore, Color: h.ColorScore, Noise: h.NoiseScore, Faces: h.FaceCount,
				Taken: takenStr(h.TakenAt), Camera: strings.TrimSpace(h.CameraMake + " " + h.CameraModel)}
			if h.Aesthetic.Valid {
				a := h.Aesthetic.Float64
				r.Aesthetic = &a
			}
			rows = append(rows, r)
		}
		enc := json.NewEncoder(os.Stdout)
		enc.SetIndent("", "  ")
		return enc.Encode(rows)
	default:
		for _, h := range hits {
			score := ""
			if h.Score != 0 {
				score = fmt.Sprintf("%.3f  ", h.Score)
			}
			fmt.Printf("%soverall %5.1f  focus %.2f  exp %.2f  %s  %s\n", score, h.Overall, h.FocusScore, h.ExposureScore, takenStr(h.TakenAt), h.Path)
		}
	}
	return nil
}

func f1(v float64) string { return fmt.Sprintf("%.1f", v) }
func f2(v float64) string { return fmt.Sprintf("%.2f", v) }

func takenStr(t int64) string {
	if t <= 0 {
		return "----------"
	}
	return time.Unix(t, 0).UTC().Format("2006-01-02")
}

func runRetag(g *globals, args []string) error {
	fs := newFlagSet("retag", "Recompute category tags (edit DATA/categories.txt to customise categories).")
	g.register(fs)
	parseFlags(fs, args)
	eng, err := g.engines(need{clip: true}, 1)
	if err != nil {
		return err
	}
	if eng.Tagger == nil {
		return fmt.Errorf("CLIP text model missing")
	}
	cat, err := catalog.Open(g.data, eng)
	if err != nil {
		return err
	}
	defer cat.Close()
	tags := map[int64][]store.Tag{}
	n := 0
	var writeErr error
	_, err = cat.Store.EachEmbedding(false, 0, func(id int64, b []byte) {
		if writeErr != nil {
			return // a batch failed: stop writing, report it below
		}
		tags[id] = eng.Tagger.Tags(decodeF16(b))
		if len(tags) >= 5000 {
			if writeErr = cat.Store.ReplaceTags(tags); writeErr == nil {
				n += len(tags)
			}
			tags = map[int64][]store.Tag{}
		}
	})
	if err != nil {
		return err
	}
	if writeErr != nil {
		return fmt.Errorf("retagging stopped after %d photos: %w", n, writeErr)
	}
	if err := cat.Store.ReplaceTags(tags); err != nil {
		return err
	}
	n += len(tags)
	fmt.Printf("retagged %d photos\n", n)
	ctx, cancel := signalContext()
	defer cancel()
	classifySources(ctx, cat.Store, eng.Sources, true) // the rules may have changed too
	if ctx.Err() == nil {
		regroupAndMark(ctx, g.data, cat.Store) // Apple's screenshots, then covers and groups for the new sources
	}
	return nil
}

// classifySources works out which photos are memes or screenshots, from
// their stored embeddings (all of them, or those not worked out yet); with
// no classifier (no CLIP text model), which are camera photos. A failure is
// only reported: the photos stay shown, and the next run retries.
func classifySources(ctx context.Context, st *store.Store, s *indexer.Sources, all bool) {
	n, err := indexer.ClassifySources(ctx, st, s, all)
	if err != nil && ctx.Err() == nil {
		fmt.Fprintf(os.Stderr, "warning: telling memes and screenshots from photos: %v (retried on the next run)\n", err)
	}
	if n > 0 {
		memes, _ := st.MemeCount(nil)
		fmt.Fprintf(os.Stderr, "sources: worked out %d photos; %d memes and screenshots in all\n", n, memes)
	}
}

// markScreenshots marks the photos Apple Photos itself calls screenshots,
// in the Photos libraries the folders last found, whatever their analysis
// said; it returns how many changed. A failure is only reported.
func markScreenshots(ctx context.Context, st *store.Store) int {
	n, err := st.MarkLibraryScreenshots(ctx)
	if err != nil && ctx.Err() == nil {
		fmt.Fprintf(os.Stderr, "warning: reading Apple Photos' screenshots: %v (retried on the next run)\n", err)
	}
	if n > 0 {
		fmt.Fprintf(os.Stderr, "sources: %d photos are screenshots by Apple Photos\n", n)
	}
	return n
}

// checkThenRegroup ends an index run that was not stopped. Its index lock
// goes first: indexing is done, and another index run may start while
// this one checks files (check, index --verify; nil for none), which can
// take as long as it was given, and works out the groups. A check is
// recorded only for a photo still catalogued as it was listed, so it needs
// no lock (see Verify). A run that was stopped does neither, and keeps its
// lock until it ends.
func checkThenRegroup(ctx context.Context, release func(), check func() error, regroup func()) (checkErr error) {
	if ctx.Err() != nil {
		return nil
	}
	release()
	if check != nil {
		checkErr = check()
	}
	if ctx.Err() == nil {
		regroup()
	}
	return checkErr
}

// regroupAndMark works out the groups and folders, then marks Apple
// Photos' screenshots in the libraries those folders found (a library new
// in this run included); covers then leave the screenshots out, so if any
// changed the folders are worked out again (only they: nothing else is
// stale).
func regroupAndMark(ctx context.Context, dir string, st *store.Store) {
	regroup(ctx, dir, st)
	if ctx.Err() == nil && markScreenshots(ctx, st) > 0 && ctx.Err() == nil {
		regroup(ctx, dir, st)
	}
}

func runPrune(g *globals, args []string) error {
	fs := newFlagSet("prune", "Remove catalogue entries for deleted files under the given folders.\n"+
		"Folders whose files are all missing and that are themselves gone or empty look\n"+
		"like an offline drive and are kept unless --all-missing is given. Photos of a\n"+
		"relocated collection that no index has found at the new path yet are always kept.")
	dry := fs.Bool("dry-run", false, "only list what would be removed")
	allMissing := fs.Bool("all-missing", false, "also prune folders whose files are all gone (you deleted them; the drive is not just offline)")
	g.register(fs)
	roots := parseInterleaved(fs, args)
	if len(roots) == 0 {
		return fmt.Errorf("give the folder(s) to prune (only entries under them are checked)")
	}
	st, err := store.Open(indexer.Layout{Dir: g.data}.DB())
	if err != nil {
		return err
	}
	defer st.Close()
	res, err := st.Prune(roots, *dry, *allMissing)
	if err != nil {
		return err
	}
	for _, p := range res.Gone {
		fmt.Println(p)
	}
	verb := "removed"
	if *dry {
		verb = "would remove"
	}
	fmt.Fprintf(os.Stderr, "%s %d entries\n", verb, len(res.Gone))
	if m := movedToTwins(res); m != "" {
		fmt.Fprintln(os.Stderr, m)
	}
	if len(res.Unconfirmed) > 0 {
		fmt.Fprintln(os.Stderr, keptUnconfirmed(res)+":")
		for _, p := range res.Unconfirmed {
			fmt.Fprintf(os.Stderr, "  %s\n", p)
		}
	}
	if len(res.Held) > 0 {
		fmt.Fprintf(os.Stderr, "kept %d folder(s) whose files are all missing and that are gone or empty — an offline drive looks the same:\n", len(res.Held))
		for _, d := range res.Held {
			fmt.Fprintf(os.Stderr, "  %s\n", d)
		}
		fmt.Fprintln(os.Stderr, "if you deleted them, rerun with --all-missing")
	}
	return nil
}

func runStats(g *globals, args []string) error {
	fs := newFlagSet("stats", "Catalogue summary.")
	g.register(fs)
	parseFlags(fs, args)
	st, err := store.Open(indexer.Layout{Dir: g.data}.DB())
	if err != nil {
		return err
	}
	defer st.Close()
	s, err := st.Stats()
	if err != nil {
		return err
	}
	fmt.Printf("photos   %d\nfaces    %d\npeople   %d (%d labelled faces)\nerrors   %d\n", s.Photos, s.Faces, s.People, s.Labeled, s.Errors)
	tags, _ := st.TagCounts()
	if len(tags) > 0 {
		fmt.Println("\ntags:")
		for _, t := range tags {
			fmt.Printf("  %-14s %d\n", t.Tag, int(t.Score))
		}
	}
	return nil
}

func runErrors(g *globals, args []string) error {
	fs := newFlagSet("errors", "List files that failed to index (retry with index --retry-errors).")
	limit := fs.Int("limit", 100, "how many")
	g.register(fs)
	parseFlags(fs, args)
	st, err := store.Open(indexer.Layout{Dir: g.data}.DB())
	if err != nil {
		return err
	}
	defer st.Close()
	errs, err := st.Errors(*limit)
	if err != nil {
		return err
	}
	for _, e := range errs {
		fmt.Printf("%s\t%s\n", e[0], e[1])
	}
	return nil
}
