package main

import (
	"context"
	"fmt"
	"io"
	"os"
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
                            for a running index or flags apply to end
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
	setting := (pos[0] == "set-cold" || pos[0] == "set-delete") && len(pos) == 2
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
	case setting:
		flag, what := store.FlagSlow, "slow storage"
		if pos[0] == "set-delete" {
			flag, what = store.FlagDelete, "the delete location"
		}
		dir, err := indexer.SetFlagDir(st, flag, pos[1], *system)
		if err != nil {
			return err
		}
		fmt.Printf("%s is %s\n", what, dir)
		return nil
	case pos[0] == "apply" && len(pos) == 1:
		ctx, cancel := signalContext()
		defer cancel()
		if !applyFlags(ctx, st, indexer.FlagApplyOptions{DryRun: *dry, Only: onlyFlag, Log: os.Stdout}, os.Stderr) {
			return fmt.Errorf("not everything could be moved (see above)")
		}
		return nil
	}
	return fmt.Errorf("usage: flags [status] | set-cold [--on-system-disk] FOLDER | set-delete [--on-system-disk] FOLDER | apply [--dry-run] [--only cold|delete]")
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
