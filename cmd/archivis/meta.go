package main

import (
	"fmt"
	"io"
	"os"
	"strings"
	"time"

	"github.com/auteursoft/archivis/internal/indexer"
	"github.com/auteursoft/archivis/internal/store"
)

const metaHelp = `What the files say about themselves: title, caption, headline, keywords,
rating, label, creator, place and named faces, read from embedded XMP,
IPTC-IIM and XMP sidecars (NAME.xmp, NAME.EXT.xmp), as Lightroom, Capture
One, Photo Mechanic, digiKam and others wrote them. Archivis reads them and
never changes them (with the sidecars setting on, it adds the names given
here to sidecars: archivis sidecars). Each index reads them for new and
changed photos, and again for a photo whose sidecar changed.
  meta backfill [--for 2h]   read them for photos catalogued before; it says
                             how many it could not read (files not there,
                             unreadable, or changed) and are left: run it
                             again for those
  meta keywords              the keywords, with how many photos carry each
  meta show FILE             what one file says (read now)
Filter by them with archivis list --keyword K --words "w1 w2", or on the
web interface (Keyword, Words).`

func runMeta(g *globals, args []string) error {
	fs := newFlagSet("meta", metaHelp)
	budget := fs.Duration("for", 0, "backfill: stop after this long (0: all)")
	g.register(fs)
	pos := parseInterleaved(fs, args)
	if len(pos) == 2 && pos[0] == "show" {
		m, err := indexer.ReadFileMeta(pos[1])
		if err != nil {
			return err
		}
		printFileMeta(os.Stdout, m)
		return nil
	}
	st, err := store.Open(indexer.Layout{Dir: g.data}.DB())
	if err != nil {
		return err
	}
	defer st.Close()
	switch {
	case len(pos) == 1 && pos[0] == "backfill":
		var deadline time.Time
		if *budget > 0 {
			deadline = time.Now().Add(*budget)
		}
		ctx, cancel := signalContext()
		defer cancel()
		// what could not be read (a drive not mounted, a damaged sidecar) is
		// said, and waits for another run: as with quality backfill, that
		// is not a failure of the command
		b, err := indexer.BackfillMetaStats(ctx, st, deadline)
		fmt.Println(b)
		if b.First != "" {
			fmt.Printf("the first not read: %s\n", b.First)
		}
		return err
	case len(pos) == 1 && pos[0] == "keywords":
		ks, err := st.KeywordCounts(100000)
		if err != nil {
			return err
		}
		if len(ks) == 0 {
			fmt.Println("no keywords read from the files yet (archivis meta backfill reads them for photos catalogued before)")
		}
		for _, k := range ks {
			fmt.Printf("%7d  %s\n", k.Photos, k.Keyword)
		}
		return nil
	}
	return fmt.Errorf("usage: meta backfill [--for DURATION] | keywords | show FILE")
}

// printFileMeta prints what a file says.
func printFileMeta(w io.Writer, m *store.FileMeta) {
	if m.Empty() {
		fmt.Fprintln(w, "the file says nothing about itself")
		return
	}
	line := func(k, v string) {
		if v != "" {
			fmt.Fprintf(w, "%-9s %s\n", k, v)
		}
	}
	line("title", m.Title)
	line("headline", m.Headline)
	line("caption", m.Caption)
	line("keywords", strings.Join(m.Keywords, ", "))
	// -1 is XMP's mark for a rejected file: said as the photo page says it
	switch {
	case m.Rating != nil && *m.Rating < 0:
		line("rating", "rejected")
	case m.Rating != nil:
		line("rating", fmt.Sprint(*m.Rating))
	}
	line("label", m.Label)
	line("place", m.Place)
	line("creator", m.Creator)
	var people []string
	for _, p := range m.People {
		people = append(people, p.Name)
	}
	line("people", strings.Join(people, ", "))
	line("from", strings.Join(m.Sources, ", "))
}
