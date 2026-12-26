package main

import (
	"flag"
	"io"
	"strings"
	"testing"

	"github.com/auteursoft/archivis/internal/store"
)

// `people match` takes what the command line gives over the saved
// settings, also where that is a flag's own default: --threshold 0 asks
// for a threshold of 0, which matching accepts.
func TestPeopleMatchOptionsFromFlags(t *testing.T) {
	v := store.DefaultSettings // 45 and 8
	for _, c := range []struct {
		args              []string
		threshold, margin float32
	}{
		{nil, 0.45, 0.08},
		{[]string{"--threshold", "0.6"}, 0.6, 0.08},
		{[]string{"--margin", "0.2"}, 0.45, 0.2},
		{[]string{"--threshold", "0"}, 0, 0.08},
		{[]string{"--margin", "0"}, 0.45, 0},
		{[]string{"--threshold", "0", "--margin", "-1"}, 0, -1},
	} {
		fs := flag.NewFlagSet("people", flag.ContinueOnError)
		fs.SetOutput(io.Discard)
		fs.Float64("threshold", 0, "")
		fs.Float64("margin", -1, "")
		if err := fs.Parse(c.args); err != nil {
			t.Fatal(err)
		}
		if o := matchOptions(v, fs); o.Threshold != c.threshold || o.Margin != c.margin {
			t.Errorf("%v: threshold %v and margin %v, want %v and %v", c.args, o.Threshold, o.Margin, c.threshold, c.margin)
		}
	}
}

// The command hands matching what it was given: a margin out of range is
// refused, not passed over for the saved one.
func TestPeopleMatchRefusesAMarginOutOfRange(t *testing.T) {
	data := t.TempDir()
	t.Setenv("ARCHIVIS_DATA", data)
	g := &globals{data: data}
	if err := runPeople(g, []string{"match"}); err != nil {
		t.Fatalf("match with the saved settings: %v", err)
	}
	// a command's --data defaults to $ARCHIVIS_DATA, else ~/.archivis:
	// this one must have matched in the folder made for it, not there
	if g.data != data {
		t.Fatalf("the command ran on %s, not on the test's folder %s", g.data, data)
	}
	if err := runPeople(g, []string{"match", "--threshold", "0"}); err != nil {
		t.Fatalf("match --threshold 0: %v", err)
	}
	err := runPeople(g, []string{"match", "--margin", "-1"})
	if err == nil || !strings.Contains(err.Error(), "margin") {
		t.Fatalf("match --margin -1: %v", err)
	}
}
