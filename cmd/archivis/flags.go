package main

import (
	"context"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strings"

	"github.com/auteursoft/archivis/internal/indexer"
	"github.com/auteursoft/archivis/internal/store"
)

const flagsHelp = `What people flagged in the web interface (keep, move to slow storage,
delete), and moving those files. Each account flags for itself; what the
admins flagged (everyone, without accounts) is what gets moved, and admins
review the others' flags on the web interface's Flags page.
  flags status              how many photos wait, the two locations, and
                            whether each is ready
  flags set-cold FOLDER     where "slow storage" photos are moved to
  flags set-delete FOLDER   where "delete" photos are moved to (nothing is
                            erased: empty that folder yourself)
                            Both refuse a folder on the system's own disk
                            (what a drive that isn't mounted leaves behind)
                            unless you add --on-system-disk, and wait
                            for a running index or flags apply to end.
                            A folder holding a location's marker is that
                            location, moved or mounted elsewhere: its
                            photos are re-pointed there. Any other folder
                            becomes the new location, and the one before
                            stays known (its photos stay where they are)
  flags locations           the locations, current and used before
  flags forget FOLDER       drop a location used before that holds no
                            catalogued photos any more
  flags apply               move the decided files now (index --apply-flags
                            does this after a nightly index)
A location is a folder apart from the indexed folders; setting it leaves a
` + indexer.StorageMarker + ` file there, without which nothing is moved to it (a drive
that isn't mounted). Files keep their folders under it: /Volumes/Archive1/
2024/trip/a.NEF goes to FOLDER/Archive1/2024/trip/a.NEF, and nothing
already there is ever replaced. Slow-storage photos
stay in the catalogue at their new path; deleted ones leave it.`

func runFlags(g *globals, args []string) error {
	fs := newFlagSet("flags", flagsHelp)
	dry := fs.Bool("dry-run", false, "with apply: list what would move, and move nothing")
	only := fs.String("only", "", "with apply: cold or delete alone")
	system := fs.Bool("on-system-disk", false, "with set-cold or set-delete: the folder belongs on the disk the system, your home folder or the catalogue is on")
	g.register(fs)
	pos := parseInterleaved(fs, args)
	if len(pos) == 0 {
		pos = []string{"status"}
	}
	onlyFlag := 0
	switch *only {
	case "":
	case "cold", "slow":
		onlyFlag = store.FlagSlow
	case "delete":
		onlyFlag = store.FlagDelete
	default:
		return fmt.Errorf("--only takes cold or delete")
	}
	setting := (pos[0] == "set-cold" || pos[0] == "set-delete" || pos[0] == "forget") && len(pos) == 2
	if (pos[0] == "apply" && len(pos) == 1 && !*dry) || setting {
		// not alongside an index run, which reads and records the same
		// files; and a location is not changed under a run that is
		// moving files to it
		unlock, err := indexer.LockIndex(g.data)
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
	switch {
	case pos[0] == "status" && len(pos) == 1:
		return flagsStatus(st, os.Stdout)
	case pos[0] == "locations" && len(pos) == 1:
		return flagsLocations(st, os.Stdout)
	case pos[0] == "forget" && len(pos) == 2:
		if strings.TrimSpace(pos[1]) == "" { // not the folder archivis runs in
			return fmt.Errorf("no folder given")
		}
		ls, err := st.StorageLocations(0)
		if err != nil {
			return err
		}
		want, _ := filepath.Abs(pos[1])
		for _, l := range ls {
			if l.Dir == store.TrimDir(want) || l.Dir == pos[1] {
				if err := st.ForgetStorageLocation(l.ID); err != nil {
					return err
				}
				fmt.Printf("forgot %s\n", l.Dir)
				return nil
			}
		}
		return fmt.Errorf("%s is not a location (see archivis flags locations)", pos[1])
	case setting:
		flag, what := store.FlagSlow, "slow storage"
		if pos[0] == "set-delete" {
			flag, what = store.FlagDelete, "the delete location"
		}
		c, err := indexer.SetStorage(st, flag, pos[1], *system)
		if err != nil {
			return err
		}
		fmt.Println(storageChangeText(what, c))
		return nil
	case pos[0] == "apply" && len(pos) == 1:
		ctx, cancel := signalContext()
		defer cancel()
		if !applyFlags(ctx, st, indexer.FlagApplyOptions{DryRun: *dry, Only: onlyFlag, Log: os.Stdout}, os.Stderr) {
			return fmt.Errorf("not everything could be moved (see above)")
		}
		return nil
	}
	return fmt.Errorf("usage: flags [status] | set-cold [--on-system-disk] FOLDER | set-delete [--on-system-disk] FOLDER | locations | forget FOLDER | apply [--dry-run] [--only cold|delete]")
}

// storageChangeText says what setting a location did.
func storageChangeText(what string, c indexer.StorageChange) string {
	switch {
	case c.Relocated:
		return fmt.Sprintf("%s is %s: the same storage as %s (its marker), so its %d photos were re-pointed there", what, c.Dir, c.From, c.Photos)
	case c.Previous != "":
		return fmt.Sprintf("%s is %s; %s stays known as one used before (its photos stay where they are)", what, c.Dir, c.Previous)
	}
	return fmt.Sprintf("%s is %s", what, c.Dir)
}

// flagsLocations lists the locations, current and past, with how many
// photos are catalogued in each.
func flagsLocations(st *store.Store, w io.Writer) error {
	ls, err := st.StorageLocations(0)
	if err != nil {
		return err
	}
	if len(ls) == 0 {
		fmt.Fprintln(w, "no locations set (archivis flags set-cold FOLDER, set-delete FOLDER)")
	}
	for _, l := range ls {
		state := "used before"
		if l.Current {
			state = "current"
			if err := indexer.FlagDirProblem(st, l.FlagLocation); err != nil {
				state += ", NOT READY: " + err.Error()
			}
		}
		n, err := st.CountUnder(l.Dir)
		if err != nil {
			return err
		}
		fmt.Fprintf(w, "%-12s %s (%s; %d photos catalogued there)\n", kindWord(l.Kind), l.Dir, state, n)
	}
	return nil
}

func kindWord(kind int) string {
	if kind == store.FlagSlow {
		return "slow storage"
	}
	return "delete"
}

func flagsStatus(st *store.Store, w io.Writer) error {
	counts, err := st.ReviewCounts()
	if err != nil {
		return err
	}
	fmt.Fprintf(w, "to slow storage: %d photos decided\nto delete:       %d photos decided\nkeep:            %d\n", counts[store.ReviewSlow], counts[store.ReviewDelete], counts[store.ReviewKeep])
	fmt.Fprintf(w, "for an admin to decide (flagged by others): %d\nadmins disagree (not moved): %d\n", counts[store.ReviewTodo], counts[store.ReviewConflict])
	for _, x := range []struct {
		flag      int
		name, set string
	}{{store.FlagSlow, "slow storage", "set-cold"}, {store.FlagDelete, "delete location", "set-delete"}} {
		dir := st.FlagDir(x.flag)
		switch err := indexer.FlagDirProblem(st, st.FlagLocation(x.flag)); {
		case dir == "":
			fmt.Fprintf(w, "%s: not set (archivis flags %s FOLDER)\n", x.name, x.set)
		case err != nil:
			fmt.Fprintf(w, "%s: %s, NOT READY: %v\n", x.name, dir, err)
		default:
			fmt.Fprintf(w, "%s: %s, ready\n", x.name, dir)
		}
	}
	return nil
}

// applyFlags moves the decided files and says what it did on w; it reports
// whether everything that waited was moved (or, in a dry run, could be).
func applyFlags(ctx context.Context, st *store.Store, o indexer.FlagApplyOptions, w io.Writer) bool {
	a, err := indexer.ApplyFlags(ctx, st, o)
	if a.Nothing() && err == nil {
		return true // nothing waits: say nothing
	}
	verb := "moved"
	if o.DryRun {
		verb = "would move"
	}
	if n := len(a.Slow) + len(a.Deleted); n > 0 || a.Finished > 0 {
		fmt.Fprintf(w, "flags: %s %d photos to slow storage and %d to the delete location", verb, len(a.Slow), len(a.Deleted))
		if a.Finished > 0 {
			fmt.Fprintf(w, " (%d of them moves an earlier run was stopped in)", a.Finished)
		}
		if a.Sidecars > 0 {
			fmt.Fprintf(w, "; took %d sidecar files along", a.Sidecars)
		}
		if a.LabelsMoved+a.RatingsMoved+a.StarsMoved > 0 {
			fmt.Fprintf(w, "; passed %d face names, %d ratings and %d stars of deleted photos to identical photos still there", a.LabelsMoved, a.RatingsMoved, a.StarsMoved)
		}
		fmt.Fprintln(w)
	}
	for _, n := range a.NotReady {
		fmt.Fprintf(w, "error: flags: %s\n", n)
	}
	list := func(what string, xs []indexer.SkippedMove) {
		if len(xs) == 0 {
			return
		}
		fmt.Fprintf(w, "%s %d photos:\n", what, len(xs))
		for i, x := range xs {
			if i == 20 {
				fmt.Fprintf(w, "  … and %d more (archivis flags apply --dry-run lists them)\n", len(xs)-20)
				break
			}
			fmt.Fprintf(w, "  %s: %s\n", x.Path, strings.TrimSpace(x.Why))
		}
	}
	list("flags: left", a.Skipped)
	list("error: flags: could not move", a.Failed)
	if err != nil {
		fmt.Fprintf(w, "error: flags: %v (the rest waits for the next run)\n", err)
	}
	return err == nil && len(a.Failed) == 0 && len(a.NotReady) == 0
}
