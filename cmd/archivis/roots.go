package main

import (
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"

	"github.com/auteursoft/archivis/internal/indexer"
	"github.com/auteursoft/archivis/internal/store"
)

// rootsHelp is the command's help (archivis roots -h).
const rootsHelp = `The collections: the folders indexed, which Albums starts from. An index
run without folders indexes them all (each run given folders records them).
They are also on the web interface's Storage page.
  roots list             list them
  roots add FOLDER...    add folders to index (and those indexed before
                         Albums existed)
  roots remove FOLDER    stop indexing a folder and showing it (its photos
                         stay catalogued)
  roots name FOLDER NAME show a folder as NAME in Albums ("" for its own name;
                         FOLDER "iphone" names the iPhone album)
  roots relocate OLD NEW the collection OLD is now at NEW (a drive mounted
                         elsewhere, or copied to another): its photos are
                         re-pointed there, with everything given them. A
                         sample of them must be found at NEW first. The
                         next index confirms each by its content: a file
                         that differs is catalogued as a new photo, and
                         the photo goes back to its path under OLD`

func runRoots(g *globals, args []string) error {
	fs := newFlagSet("roots", rootsHelp)
	dry := fs.Bool("dry-run", false, "relocate: check, and change nothing")
	force := fs.Bool("force", false, "relocate: even if too few of the sampled photos are found at the new folder, or some are other files; files that differ are then catalogued as new photos, and do not take over the old ones' names and ratings")
	g.register(fs)
	pos := parseInterleaved(fs, args)
	if len(pos) == 0 {
		pos = []string{"list"}
	}
	if pos[0] == "add" || pos[0] == "relocate" || pos[0] == "remove" {
		// not under an index run, which reads and records the same paths
		// (and records its collections as it ends: one removed would be
		// recorded again); nor, for add, while a location is being set,
		// which holds this lock: each is checked against the other, and
		// both would pass with one inside the other. The lock is a file
		// in the data folder, which a first command makes (roots add is
		// the first on a new one)
		if err := os.MkdirAll(g.data, 0o755); err != nil {
			return err
		}
		unlock, err := indexer.LockIndex(g.data)
		if errors.Is(err, indexer.ErrIndexRunning) {
			return fmt.Errorf("%w: run it when the index has finished", err)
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
	switch pos[0] {
	case "list":
		roots, err := st.Roots()
		if err != nil {
			return err
		}
		names, err := st.AlbumNames()
		if err != nil {
			return err
		}
		if len(roots) == 0 {
			fmt.Fprintln(os.Stderr, "no folders recorded yet: the next index run records its folders, or run `archivis roots add FOLDER`")
		}
		for _, r := range roots {
			if n := names[r]; n != "" {
				fmt.Printf("%s  (shown as %q)\n", r, n)
			} else {
				fmt.Println(r)
			}
		}
		if n := names[store.IPhoneAlbum]; n != "" {
			fmt.Printf("iPhone album shown as %q\n", n)
		}
	case "add":
		if len(pos) < 2 {
			return fmt.Errorf("usage: roots add FOLDER...")
		}
		for _, d := range pos[1:] {
			// a drive not mounted now may be recorded (one indexed
			// before Albums existed); the Storage page asks for one
			// that is there
			p, err := indexer.AddCollection(st, d, g.data, false)
			if err != nil {
				return err
			}
			note := ""
			if why := indexer.FolderProblem(p); why != "" {
				note = " (it " + why + ")"
			}
			fmt.Printf("added %s%s: the next index run without folders indexes it\n", p, note)
		}
	case "relocate":
		if len(pos) != 3 {
			return fmt.Errorf("usage: roots relocate [--dry-run] [--force] OLD NEW")
		}
		p, err := indexer.PlanRelocation(st, pos[1], pos[2], g.data)
		if err != nil {
			return err
		}
		fmt.Printf("%s -> %s: %d photos; %d of %d checked are there; %d of %d of those read are the same files\n", p.Old, p.New, p.Photos, p.Found, p.Sampled, p.ContentSame, p.ContentChecked)
		for _, m := range p.Missing {
			fmt.Printf("  not there: %s\n", m)
		}
		if err := p.Problem(*force); err != nil {
			return err
		}
		if *dry {
			fmt.Println("dry run: nothing changed")
			return nil
		}
		n, err := st.RelocatePrefix(p.Old, p.New)
		if err != nil {
			return err
		}
		fmt.Printf("re-pointed %d photos to %s; the next index run reads each of them once, to confirm it is the same file (one that is not is catalogued as a new photo, and the photo re-pointed to it goes back to its old path, with its names and ratings); Albums is worked out again then, or by the web interface\n", n, p.New)
	case "remove":
		if len(pos) != 2 {
			return fmt.Errorf("usage: roots remove FOLDER")
		}
		ok, err := st.RemoveRoot(pos[1])
		if err != nil {
			return err
		}
		if !ok {
			return fmt.Errorf("%s is not a recorded folder (see `archivis roots list`)", pos[1])
		}
	case "name":
		if len(pos) != 3 {
			return fmt.Errorf(`usage: roots name FOLDER "Display name" (or "" to clear)`)
		}
		album := pos[1]
		if strings.EqualFold(album, store.IPhoneAlbum) {
			album = store.IPhoneAlbum
		}
		ok, err := st.SetAlbumName(album, pos[2])
		if err != nil {
			return err
		}
		if !ok {
			return fmt.Errorf("%s is not a recorded folder (see `archivis roots list`)", pos[1])
		}
	default:
		return fmt.Errorf("unknown roots command %q (list | add | remove | name | relocate)", pos[0])
	}
	return nil
}

// recordedCollections lists the collections (indexed folders) the
// catalogue in data has, without creating one.
func recordedCollections(data string) ([]string, error) {
	db := indexer.Layout{Dir: data}.DB()
	if _, err := os.Stat(db); err != nil {
		return nil, nil
	}
	st, err := store.Open(db)
	if err != nil {
		return nil, err
	}
	defer st.Close()
	return st.Roots()
}

// recordedCollection is dir, if it is one of the collections.
func recordedCollection(data, dir string) (string, error) {
	rs, err := recordedCollections(data)
	if err != nil {
		return "", err
	}
	abs, err := filepath.Abs(dir)
	if err != nil {
		return "", err
	}
	abs = store.TrimDir(abs)
	for _, r := range rs {
		if r == abs {
			return r, nil
		}
	}
	return "", fmt.Errorf("%s is not a collection (see archivis roots list; add it with archivis roots add)", abs)
}

// stillCollections are those of had that are among now, in had's order.
func stillCollections(had, now []string) []string {
	var out []string
	for _, r := range had {
		if slices.Contains(now, r) {
			out = append(out, r)
		}
	}
	return out
}
