package main

import (
	"errors"
	"flag"
	"fmt"
	"os"
	"strconv"
	"strings"

	"github.com/auteursoft/archivis/internal/catalog"
	"github.com/auteursoft/archivis/internal/indexer"
	"github.com/auteursoft/archivis/internal/store"
	"github.com/auteursoft/archivis/internal/vindex"
)

var decodeF16 = vindex.DecodeF16

// matchOptions is how `people match` matches: as the settings say, but for
// what the command line gave (--threshold, --margin). A flag given counts
// whatever its value, its own default too: --threshold 0 asks for 0, which
// matching accepts, and a value matching refuses is refused there.
func matchOptions(v store.Settings, fs *flag.FlagSet) catalog.MatchOptions {
	o := catalog.MatchFromSettings(v)
	fs.Visit(func(f *flag.Flag) {
		given, ok := f.Value.(flag.Getter).Get().(float64)
		switch {
		case !ok:
		case f.Name == "threshold":
			o.Threshold = float32(given)
		case f.Name == "margin":
			o.Margin = float32(given)
		}
	})
	return o
}

// peopleHelp is the command's help (archivis people -h).
const peopleHelp = `Manage named people:
  people list
  people add NAME FACE_ID...      label faces (IDs are shown in the web UI)
  people match [--threshold 0.45] auto-label faces matching confirmed ones
  people suspects [--person NAME] named faces that may be misnamed: unlike the
                                  person's others, or more like someone
                                  else (a mistake spreads to auto-labels)
  people unlabel FACE_ID...       take the name off faces (then match again)
  people keep FACE_ID...          not suspect: don't list them again
  people rename OLD NEW           (merges if NEW exists)
  people merge INTO FROM
  people delete NAME`

func runPeople(g *globals, args []string) error {
	fs := newFlagSet("people", peopleHelp)
	fs.Float64("threshold", 0, "minimum similarity for match (default: the match_threshold setting, 0.45 unless changed)")
	person := fs.String("person", "", "suspects: only this person's faces")
	fs.Float64("margin", -1, "required lead over the next person for match (default: the match_margin setting, 0.08 unless changed)")
	g.register(fs)
	pos := parseInterleaved(fs, args)
	if len(pos) == 0 {
		pos = []string{"list"}
	}
	if pos[0] == "match" {
		// it rewrites the automatic labels, and an index run saves faces
		// anew (keeping names given by hand) and matches at its end. The
		// lock is a file in the data directory, which a first run makes
		// (catalog.Open would, but only after the lock)
		if err := os.MkdirAll(g.data, 0o755); err != nil {
			return err
		}
		unlock, err := indexer.LockIndex(g.data)
		if errors.Is(err, indexer.ErrIndexRunning) {
			return fmt.Errorf("%w: run `people match` when it has finished (the index matches at its end)", err)
		}
		if err != nil {
			return err
		}
		defer unlock()
	}
	cat, err := catalog.Open(g.data, nil)
	if err != nil {
		return err
	}
	defer cat.Close()
	st := cat.Store
	lookup := func(name string) (int64, error) {
		p, err := st.PersonByName(name)
		if err != nil {
			return 0, err
		}
		if p == nil {
			return 0, fmt.Errorf("no person named %q", name)
		}
		return p.ID, nil
	}
	switch pos[0] {
	case "list":
		if len(pos) != 1 {
			return fmt.Errorf("usage: people list")
		}
		ps, err := st.People()
		if err != nil {
			return err
		}
		if len(ps) == 0 {
			fmt.Println("no people yet — name faces in the web UI (archivis serve) or with `people add`")
		}
		for _, p := range ps {
			fmt.Printf("%-30s %6d photos (%d confirmed)  %d faces\n", p.Name, p.Photos, p.ManualPhotos, p.Faces)
		}
	case "add":
		if len(pos) < 3 {
			return fmt.Errorf("usage: people add NAME FACE_ID [FACE_ID ...]")
		}
		// parse everything first; LabelFaces then checks the ids exist and
		// changes nothing (creates no person) if any do not
		var faces []int64
		for _, s := range pos[2:] {
			f, err := strconv.ParseInt(s, 10, 64)
			if err != nil || f <= 0 {
				return fmt.Errorf("bad face id %q", s)
			}
			faces = append(faces, f)
		}
		if _, err := st.LabelFaces(pos[1], faces); err != nil {
			return err
		}
		fmt.Printf("labelled %d faces as %s\n", len(faces), pos[1])
	case "match":
		if len(pos) != 1 {
			return fmt.Errorf("usage: people match (it matches every named person; extra arguments are not supported)")
		}
		n, err := cat.AutoMatch(matchOptions(st.GetSettings(), fs))
		if err != nil {
			return err
		}
		fmt.Printf("auto-labelled %d faces\n", n)
	case "suspects":
		if len(pos) != 1 {
			return fmt.Errorf("usage: people suspects [--person NAME]")
		}
		sus, err := cat.SuspectLabels(catalog.MatchFromSettings(st.GetSettings()))
		if err != nil {
			return err
		}
		shown := 0
		for _, x := range sus {
			if *person != "" && !strings.EqualFold(x.Person, *person) {
				continue
			}
			shown++
			fmt.Printf("face %d (photo %d) named %s", x.FaceID, x.PhotoID, x.Person)
			if x.AutoLabels > 0 {
				fmt.Printf("; %d faces auto-labelled %s because they look like it", x.AutoLabels, x.Person)
			}
			fmt.Println()
			for _, r := range x.Reasons {
				fmt.Printf("    %s\n", r)
			}
		}
		if shown == 0 {
			fmt.Println("every named face looks like the person's others")
		} else {
			fmt.Println("\ntake a name off: archivis people unlabel FACE_ID (then archivis people match); not a mistake: archivis people keep FACE_ID")
		}
	case "unlabel", "keep":
		if len(pos) < 2 {
			return fmt.Errorf("usage: people %s FACE_ID...", pos[0])
		}
		var ids []int64
		for _, a := range pos[1:] {
			id, err := strconv.ParseInt(a, 10, 64)
			if err != nil {
				return fmt.Errorf("%q is not a face id", a)
			}
			ids = append(ids, id)
		}
		fs, err := st.FacesByID(ids)
		if err != nil {
			return err
		}
		if len(fs) != len(ids) {
			return fmt.Errorf("not every id is a face (archivis people suspects lists them)")
		}
		if pos[0] == "unlabel" {
			if err := st.UnassignFaces(ids); err != nil {
				return err
			}
			fmt.Printf("took the name off %d faces; archivis people match undoes the labels they caused\n", len(ids))
			return nil
		}
		for _, f := range fs {
			if !f.PersonID.Valid {
				return fmt.Errorf("face %d is not named", f.ID)
			}
			if err := st.KeepLabel(f.ID, f.PersonID.Int64, "archivis people keep"); err != nil {
				return err
			}
		}
		fmt.Printf("kept %d faces: not listed as suspect again while named the same\n", len(ids))
	case "rename":
		if len(pos) != 3 {
			return fmt.Errorf("usage: people rename OLD NEW")
		}
		id, err := lookup(pos[1])
		if err != nil {
			return err
		}
		return st.RenamePerson(id, pos[2])
	case "merge":
		if len(pos) != 3 {
			return fmt.Errorf("usage: people merge INTO FROM")
		}
		into, err := lookup(pos[1])
		if err != nil {
			return err
		}
		from, err := lookup(pos[2])
		if err != nil {
			return err
		}
		return st.MergePeople(into, from)
	case "delete":
		if len(pos) != 2 {
			return fmt.Errorf("usage: people delete NAME")
		}
		id, err := lookup(pos[1])
		if err != nil {
			return err
		}
		return st.DeletePerson(id)
	default:
		return fmt.Errorf("unknown people subcommand %q", pos[0])
	}
	return nil
}
