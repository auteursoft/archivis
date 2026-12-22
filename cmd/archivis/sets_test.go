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

// sets give hands a set to an account: one made before accounts (no
// account's), or another's. It needs the account, and refuses a name the
// account already has a set of.
func TestSetsGive(t *testing.T) {
	g, _, ids := flagsCatalogue(t)
	withStore(t, g, func(st *store.Store) {
		var out bytes.Buffer
		run := func(user string, args ...string) error {
			out.Reset()
			return setsCmd(st, args, user, &out)
		}
		if err := run("", "create", "Old picks"); err != nil {
			t.Fatal(err)
		}
		if err := run("", "add", "Old picks", fmt.Sprint(ids["a.jpg"])); err != nil {
			t.Fatal(err)
		}
		if err := run("", "give", "Old picks"); err == nil || !strings.Contains(err.Error(), "--user") {
			t.Fatalf("without accounts, or an account named: %v", err)
		}
		alice, _ := st.CreateUser("alice", store.RoleEditor, "x")
		bob, _ := st.CreateUser("bob", store.RoleViewer, "x")
		if err := run("", "list"); err != nil || !strings.Contains(out.String(), "sets give") {
			t.Fatalf("the list does not say how to hand it over: %v %q", err, out.String())
		}
		if err := run("", "give", "Old picks"); err == nil || !strings.Contains(err.Error(), "--user") {
			t.Fatalf("no account named: %v", err)
		}
		if err := run("carol", "give", "Old picks"); err == nil || !strings.Contains(err.Error(), "no account") {
			t.Fatalf("an unknown account: %v", err)
		}
		if err := run("ALICE", "give", "old PICKS"); err != nil || !strings.Contains(out.String(), "alice") {
			t.Fatalf("give: %v %q", err, out.String())
		}
		x, _ := st.SetByName(alice.ID, "Old picks")
		if x == nil || x.Count != 1 || x.Shared {
			t.Fatalf("alice's set after: %+v", x)
		}
		if !strings.Contains(out.String(), "sets share") {
			t.Errorf("give does not say the set is private now: %q", out.String())
		}
		// bob has one of that name: refused, and it stays alice's
		if _, err := st.CreateSet(bob.ID, "OLD picks"); err != nil {
			t.Fatal(err)
		}
		if err := run("bob", "give", fmt.Sprint(x.ID)); err == nil || !strings.Contains(err.Error(), "already has a set") {
			t.Fatalf("a name the account has: %v", err)
		}
		if y, _ := st.Set(x.ID); y == nil || y.Owner != alice.ID {
			t.Fatalf("after the refusal: %+v", y)
		}
		if err := run("alice", "give", "no such set"); err == nil {
			t.Fatal("gave a set that is not there")
		}
	})
}

// A number that is one set's number and another set's name names neither:
// the command refuses, saying which two, and each is still reached the
// other way.
func TestSetsNumberThatIsAlsoAName(t *testing.T) {
	g, _, _ := flagsCatalogue(t)
	withStore(t, g, func(st *store.Store) {
		var out bytes.Buffer
		run := func(args ...string) error {
			out.Reset()
			return setsCmd(st, args, "", &out)
		}
		for _, name := range []string{"2", "Book", "3"} { // sets 1, 2 and 3
			if err := run("create", name); err != nil {
				t.Fatal(err)
			}
		}
		for _, args := range [][]string{{"delete", "2"}, {"rename", "2", "Other"}, {"share", "2", "on"}, {"add", "2", "1"}} {
			err := run(args...)
			if err == nil || !strings.Contains(err.Error(), "Book") || !strings.Contains(err.Error(), "set 1") {
				t.Fatalf("%v with a number that is also another set's name: %v", args, err)
			}
		}
		if sets, _ := st.VisibleSets(store.SetViewer{}); len(sets) != 3 {
			t.Fatalf("%d sets left", len(sets))
		}
		if x, _ := st.Set(2); x == nil || x.Name != "Book" || x.Shared {
			t.Fatalf("set 2 was changed: %+v", x)
		}
		// set 3 is called "3": its number and its name are the same set
		if err := run("share", "3", "on"); err != nil {
			t.Fatal(err)
		}
		// each of the two is reached the other way
		if err := run("delete", "book"); err != nil || !strings.Contains(out.String(), "deleted set 2") {
			t.Fatalf("by its name: %v %q", err, out.String())
		}
		if err := run("delete", "1"); err != nil || !strings.Contains(out.String(), "deleted set 1 (2)") {
			t.Fatalf("by its number: %v %q", err, out.String())
		}
	})
}
