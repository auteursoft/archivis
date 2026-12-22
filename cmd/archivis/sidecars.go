package main

import (
	"context"
	"fmt"
	"io"
	"os"
	"time"

	"github.com/auteursoft/archivis/internal/indexer"
	"github.com/auteursoft/archivis/internal/store"
)

const sidecarsHelp = `Write the names given to faces in Archivis into the photos' XMP sidecars,
so that Lightroom, digiKam, Photo Mechanic and whoever has the photos next
see who is in them: as face regions (the Metadata Working Group's) and as
keywords. Only names given by hand are written, not auto-labels. Photos
themselves are never changed; a sidecar's other contents are kept as they
are, and where it names a face or a person already, its name stands.
Off until turned on: archivis settings set sidecars on (or Settings, on the
web interface). Then each index writes the sidecars whose names changed.
  sidecars                      what has been written
  sidecars write [--dry-run] [--for 1h]   write them now
  sidecars remove [--dry-run]   take Archivis's names out of every sidecar it
                                wrote (turn the setting off first)`

func runSidecars(g *globals, args []string) error {
	fs := newFlagSet("sidecars", sidecarsHelp)
	dry := fs.Bool("dry-run", false, "say what would be written, and write nothing")
	budget := fs.Duration("for", 0, "write: stop after this long (0: all)")
	g.register(fs)
	pos := parseInterleaved(fs, args)
	if len(pos) == 0 {
		pos = []string{"status"}
	}
	if len(pos) != 1 || (pos[0] != "status" && pos[0] != "write" && pos[0] != "remove") {
		return fmt.Errorf("usage: sidecars [write [--dry-run] [--for DURATION] | remove [--dry-run]]")
	}
	if pos[0] != "status" && !*dry {
		// not alongside an index run, which reads the sidecars and may be
		// writing them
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
	on := st.GetSettings().WriteSidecars
	switch pos[0] {
	case "status":
		n, err := st.SidecarsWritten()
		if err != nil {
			return err
		}
		state := "off: nothing is written (archivis settings set sidecars on)"
		if on {
			state = "on: each index writes the sidecars whose names changed"
		}
		fmt.Printf("writing sidecars is %s\n%d photos' sidecars hold names Archivis wrote\n", state, n)
		return nil
	case "write":
		if !on && !*dry {
			return fmt.Errorf("writing sidecars is off: turn it on first (archivis settings set sidecars on), or see what would be written with --dry-run")
		}
	case "remove":
		if on && !*dry {
			return fmt.Errorf("writing sidecars is on, so the next index would write the names again: turn it off first (archivis settings set sidecars off)")
		}
	}
	o := indexer.SidecarOptions{DryRun: *dry, Remove: pos[0] == "remove", Logf: func(f string, a ...any) { fmt.Printf(f, a...) }}
	if *budget > 0 {
		o.Deadline = time.Now().Add(*budget)
	}
	ctx, cancel := signalContext()
	defer cancel()
	res, err := indexer.WriteSidecars(ctx, st, o)
	verb := map[[2]bool]string{{false, false}: "wrote", {true, false}: "would write", {false, true}: "took Archivis's names out of",
		{true, true}: "would take Archivis's names out of"}[[2]bool{*dry, o.Remove}]
	sidecarReport(os.Stdout, res, verb)
	if err == nil && len(res.Failed) > 0 {
		err = fmt.Errorf("%d sidecars could not be written", len(res.Failed))
	}
	return err
}

// sidecarsAfterIndex writes the sidecars whose names changed, if the
// sidecars setting is on (each index runs it).
func sidecarsAfterIndex(ctx context.Context, st *store.Store, w io.Writer) {
	if !st.GetSettings().WriteSidecars {
		return
	}
	res, err := indexer.WriteSidecars(ctx, st, indexer.SidecarOptions{Logf: func(f string, a ...any) { fmt.Fprintf(w, f, a...) }})
	if err != nil {
		fmt.Fprintf(w, "warning: writing sidecars: %v\n", err)
	}
	sidecarReport(w, res, "wrote")
}

// sidecarReport says what WriteSidecars did.
func sidecarReport(w io.Writer, res indexer.SidecarResult, verb string) {
	fmt.Fprintf(w, "sidecars: %s %d, %d already up to date\n", verb, len(res.Written), res.Unchanged)
	list := func(what string, ns []indexer.SidecarNote, most int) {
		if len(ns) == 0 {
			return
		}
		fmt.Fprintf(w, "%s (%d):\n", what, len(ns))
		for i, n := range ns {
			if i == most {
				fmt.Fprintf(w, "  … and %d more\n", len(ns)-most)
				break
			}
			fmt.Fprintf(w, "  %s: %s\n", n.Path, n.Why)
		}
	}
	list("names the files already give otherwise, so not written", res.Kept, 20)
	list("not written now", res.Skipped, 20)
	list("left in a sidecar two photos share", res.Left, 20)
	list("failed", res.Failed, 50)
}
