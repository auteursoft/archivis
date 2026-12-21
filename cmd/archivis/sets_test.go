package main

import (
	"bytes"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/auteursoft/archivis/internal/store"
)

// The sets command round trip: create, add, share, list, export the set,
// remove, delete; names and numbers both name a set.
func TestSetsCommand(t *testing.T) {
	g, root, ids := flagsCatalogue(t)
	var out bytes.Buffer
	withStore(t, g, func(st *store.Store) {
		run := func(args ...string) error {
			out.Reset()
			return setsCmd(st, args, "", &out)
		}
		if err := run("create", "Book picks"); err != nil {
			t.Fatal(err)
		}
		if err := run("add", "book PICKS", fmt.Sprint(ids["a.jpg"]), fmt.Sprint(ids["b.jpg"])); err != nil || !strings.Contains(out.String(), "added 2 photos") {
			t.Fatalf("%v %q", err, out.String())
		}
		if err := run("add", "Book picks", "x"); err == nil {
			t.Fatal("a photo id that is not one")
		}
		if err := run("share", "1", "on"); err != nil {
			t.Fatal(err)
		}
		if err := run("list"); err != nil || !strings.Contains(out.String(), "Book picks") || !strings.Contains(out.String(), "2 photos  everyone, shared") {
			t.Fatalf("%v %q", err, out.String())
		}
		if err := run("remove", "1", fmt.Sprint(ids["a.jpg"])); err != nil || !strings.Contains(out.String(), "took out 1 photos") {
			t.Fatalf("%v %q", err, out.String())
		}
		if err := run("add", "nope", "1"); err == nil || !strings.Contains(err.Error(), "no set") {
			t.Fatalf("an unknown set: %v", err)
		}
		// with accounts, a set made on the server needs its owner
		st.CreateUser("alice", store.RoleEditor, "x")
		if err := run("create", "Hers"); err == nil || !strings.Contains(err.Error(), "--user") {
			t.Fatalf("no owner: %v", err)
		}
		out.Reset()
		if err := setsCmd(st, []string{"create", "Book picks"}, "ALICE", &out); err != nil {
			t.Fatal(err)
		}
		if err := run("add", "book picks", "1"); err == nil || !strings.Contains(err.Error(), "several sets") {
			t.Fatalf("an ambiguous name: %v", err)
		}
		// accounts and sets are named in any case, as Unicode has it
		st.CreateUser("straße", store.RoleEditor, "x")
		if err := setsCmd(st, []string{"create", "Ärzte"}, "STRASSE", &out); err != nil {
			t.Fatalf("an account in another case: %v", err)
		}
		if err := run("add", "ÄRZTE", "1"); err != nil {
			t.Fatalf("a set in another case: %v", err)
		}
	})
	// list and export take --set
	dest := filepath.Join(t.TempDir(), "picks")
	if err := runExport(g, []string{"--set", "1", dest}); err != nil {
		t.Fatal(err)
	}
	ents, _ := os.ReadDir(dest)
	if len(ents) != 1 || !strings.HasSuffix(ents[0].Name(), "b.jpg") {
		t.Fatalf("exported %v", ents)
	}
	if err := runList(g, []string{"--set", "no such set"}); err == nil {
		t.Fatal("listed an unknown set")
	}
	_ = root
	withStore(t, g, func(st *store.Store) {
		out.Reset()
		if err := setsCmd(st, []string{"delete", "1"}, "", &out); err != nil || !strings.Contains(out.String(), "its photos stay catalogued") {
			t.Fatalf("%v %q", err, out.String())
		}
		if n := st.Count(false); n != 2 {
			t.Fatalf("%d photos", n)
		}
	})
}
