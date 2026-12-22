package main

import (
	"context"
	"flag"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strings"
	"time"

	"github.com/auteursoft/archivis/internal/indexer"
	"github.com/auteursoft/archivis/internal/store"
)

const verifyHelp = `Read photos again and compare their content with what was catalogued
(fixity). A photo whose size and date are as catalogued but whose content
is not has been corrupted on disk: restore it from a backup before the
backup ages out. One that is there and can't be read (a failing drive) is
a failure too, and the command fails for either. Those checked longest ago (or never) go first, and with
them, in every run, those found corrupted.
  verify                    check up to --limit photos (default 1000)
  verify --all              check every photo
  verify --for 30m          check for up to 30 minutes (however many
                            photos, unless --limit is given too)
  verify --collection DIR   only photos below DIR (an error if none are
                            catalogued there)
  verify status             how much is checked, what failed, and how many
                            photos have no other copy catalogued
  verify accept FILE...     a photo found corrupted is as you want it (you
                            changed it yourself, keeping its date): once its
                            folder is indexed again with --force, check it
                            against what it holds now
A corrupted photo stays corrupted when it is indexed again as it is: until
its content is back (restored from a backup), or you accept it.
index --verify 30m does the same after each nightly index.`

func runVerify(g *globals, args []string) error {
	fs := newFlagSet("verify", verifyHelp)
	all := fs.Bool("all", false, "check every photo")
	limit := fs.Int("limit", 1000, "read at most this many photos (those that can't be reached, on a drive not mounted, say, don't count)")
	budget := fs.Duration("for", 0, "stop after this long")
	dir := fs.String("collection", "", "only photos below this folder")
	g.register(fs)
	pos := parseInterleaved(fs, args)
	st, err := store.Open(indexer.Layout{Dir: g.data}.DB())
	if err != nil {
		return err
	}
	defer st.Close()
	under := ""
	if *dir != "" {
		abs, err := filepath.Abs(*dir)
		if err != nil {
			return err
		}
		under = store.TrimDir(abs)
	}
	if under != "" {
		// a folder mistyped would read as "0 photos": nothing to check
		if n, err := st.FilterCount(store.Filter{Dirs: []string{under}, DirsByPath: true}); err != nil {
			return err
		} else if n == 0 {
			return fmt.Errorf("no photos are catalogued below %s (--collection takes a folder as it was indexed; archivis roots list shows the indexed folders)", under)
		}
	}
	if len(pos) == 1 && pos[0] == "status" {
		return verifyStatus(st, under, os.Stdout)
	}
	if len(pos) > 0 && pos[0] == "accept" {
		if len(pos) == 1 {
			return fmt.Errorf("usage: verify accept FILE...")
		}
		return verifyAccept(st, pos[1:], os.Stdout)
	}
	if len(pos) != 0 {
		return fmt.Errorf("usage: verify [--all | --limit N] [--for DURATION] [--collection DIR] | verify status | verify accept FILE...")
	}
	o := indexer.VerifyOptions{Dir: under, Limit: *limit, Progress: os.Stderr}
	limitGiven := false
	fs.Visit(func(f *flag.Flag) { limitGiven = limitGiven || f.Name == "limit" })
	if *all || (*budget > 0 && !limitGiven) {
		// --for is a limit of its own: the default 1000 is for a run
		// given neither
		o.Limit = 0
	}
	if *budget > 0 {
		o.Deadline = time.Now().Add(*budget)
	}
	ctx, cancel := signalContext()
	defer cancel()
	res, err := indexer.Verify(ctx, st, o)
	reportVerify(os.Stdout, res, err)
	if err != nil {
		return err
	}
	return verifyFailed(res)
}

// verifyFailed is the error a run ends with when it found photos corrupted,
// or there and not readable (nil when it found none).
func verifyFailed(res indexer.VerifyResult) error {
	var parts []string
	if n := len(res.Corrupt); n == 1 {
		parts = append(parts, "1 photo is corrupted")
	} else if n > 1 {
		parts = append(parts, fmt.Sprintf("%d photos are corrupted", n))
	}
	if n := len(res.ReadErrors); n == 1 {
		parts = append(parts, "1 photo could not be read")
	} else if n > 1 {
		parts = append(parts, fmt.Sprintf("%d photos could not be read", n))
	}
	if len(parts) == 0 {
		return nil
	}
	return fmt.Errorf("%s (listed above)", strings.Join(parts, ", "))
}

// reportVerify says what a check found.
func reportVerify(w io.Writer, res indexer.VerifyResult, err error) {
	fmt.Fprintf(w, "verify: %d photos read again, %d as catalogued", res.Checked, res.OK)
	if res.Edges > 0 {
		fmt.Fprintf(w, "; %d compared by size and edges only (catalogued with an earlier, partial fingerprint: damage in the middle of the file would not show)", res.Edges)
	}
	if res.Changed > 0 {
		fmt.Fprintf(w, "; %d edited since indexed (the next index reads them)", res.Changed)
	}
	if res.Missing > 0 {
		fmt.Fprintf(w, "; %d not there (deleted, or a drive not mounted)", res.Missing)
	}
	fmt.Fprintln(w)
	for _, p := range res.Corrupt {
		fmt.Fprintf(w, "error: verify: %s: %s\n", p.Path, p.Why)
	}
	for _, p := range res.ReadErrors {
		fmt.Fprintf(w, "error: verify: %s is there and can't be read (%s): check its drive, and restore it from a backup if it stays so\n", p.Path, p.Why)
	}
	for _, p := range res.Unreadable {
		fmt.Fprintf(w, "warning: verify: %s can't be looked at: %s\n", p.Path, p.Why)
	}
	if err != nil {
		fmt.Fprintf(w, "warning: verify stopped: %v (the rest waits for the next run)\n", err)
	}
}

// verifyAfterIndex is index --verify: it checks files for up to budget and
// reports what it found. It returns the error that stopped it, which fails
// the run (so a nightly job shows it), unless the run itself was stopped;
// running out of time is not an error. Photos found corrupted, or there and
// not readable, fail the run as well, as they fail archivis verify.
func verifyAfterIndex(ctx context.Context, st *store.Store, budget time.Duration, w io.Writer) error {
	res, err := indexer.Verify(ctx, st, indexer.VerifyOptions{Deadline: time.Now().Add(budget), Progress: w})
	reportVerify(w, res, err)
	if err != nil && ctx.Err() == nil {
		return err
	}
	return verifyFailed(res)
}

// verifyAccept is the owner's word that the photos at paths, found
// corrupted, hold what they want. Each is accepted or refused by itself.
func verifyAccept(st *store.Store, paths []string, w io.Writer) error {
	refused := 0
	for _, p := range paths {
		abs, err := filepath.Abs(p)
		if err == nil {
			err = indexer.Accept(st, abs)
		}
		if err != nil {
			fmt.Fprintf(w, "error: verify: %v\n", err)
			refused++
			continue
		}
		fmt.Fprintf(w, "accepted: %s (checked against what it holds now from here on)\n", abs)
	}
	if refused > 0 {
		return fmt.Errorf("%d of %d not accepted (see above)", refused, len(paths))
	}
	return nil
}

// verifyStatus says how much is checked, below a folder or in all.
func verifyStatus(st *store.Store, under string, w io.Writer) error {
	s, err := st.FixityStatusOf(under)
	if err != nil {
		return err
	}
	fmt.Fprintf(w, "%d photos; %d checked with their current content", s.Photos, s.Checked)
	if s.Since > 0 {
		fmt.Fprintf(w, " (the oldest check %s)", time.Unix(s.Since, 0).Format("2006-01-02"))
	}
	fmt.Fprintf(w, "; %d in the last 7 days\n", s.Checked7)
	if s.Edges > 0 {
		fmt.Fprintf(w, "%d more compared by size and edges only (their first and last 64 KiB): they were catalogued with an earlier, partial fingerprint, so damage in the middle of the file would not show; the index gives them a whole one when it reads them again (index --force)\n", s.Edges)
	}
	fmt.Fprintf(w, "%d photos have no other copy catalogued (archivis list --copies one); a backup may still hold them\n", s.OneCopy)
	fs, err := st.FixityFailuresUnder(under, 1000)
	if err != nil {
		return err
	}
	latest := ""
	if s.Failed+s.Unread > 1000 {
		latest = " (of both kinds, the latest 1000 listed)"
	}
	switch s.Failed {
	case 0:
		fmt.Fprintln(w, "no photo's content was found changed")
	case 1:
		fmt.Fprintf(w, "1 photo's content was found changed since it was catalogued%s:\n", latest)
	default:
		fmt.Fprintf(w, "%d photos' content was found changed since they were catalogued%s:\n", s.Failed, latest)
	}
	for _, f := range fs {
		if f.Error == "" {
			fmt.Fprintf(w, "CORRUPT  %s  (found %s): restore it from a backup\n", f.Path, time.Unix(f.CheckedAt, 0).Format("2006-01-02"))
		}
	}
	if s.Failed > 0 {
		fmt.Fprintln(w, "(a photo you changed yourself, keeping its date: archivis verify accept FILE)")
	}
	switch s.Unread {
	case 0:
		return nil
	case 1:
		fmt.Fprintf(w, "1 photo was there and could not be read%s:\n", latest)
	default:
		fmt.Fprintf(w, "%d photos were there and could not be read%s:\n", s.Unread, latest)
	}
	for _, f := range fs {
		if f.Error != "" {
			fmt.Fprintf(w, "UNREADABLE  %s  (%s): %s: check its drive, and restore it from a backup if it stays so\n", f.Path, time.Unix(f.CheckedAt, 0).Format("2006-01-02"), f.Error)
		}
	}
	return nil
}
