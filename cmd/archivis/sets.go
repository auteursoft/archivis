package main

import (
	"errors"
	"fmt"
	"io"
	"os"
	"strconv"
	"strings"

	"github.com/auteursoft/archivis/internal/indexer"
	"github.com/auteursoft/archivis/internal/store"
)

const setsHelp = `Sets: photos put together by hand, from any collection (also on the web
interface's Sets page). On the server you see and change every set.
  sets                         list them, with their owner, photos and sharing
  sets create NAME             a new, empty set (with accounts, give --user:
                               the account it belongs to)
  sets add SET PHOTO_ID...     add photos (ids as archivis list --format
  sets remove SET PHOTO_ID...  csv shows them, or the web's /photo/ID)
  sets share SET on|off        show it to everyone, or only its owner
  sets rename SET NAME
  sets delete SET              (its photos stay catalogued)
  sets give SET --user NAME    hand it to an account: it is theirs from
                               then on, private unless it is shared
SET is a set's number (from sets) or its name; a number that is one set's
number and another's name is refused. archivis list --set SET and
archivis export --set SET list or copy its photos: the first 100, or all
of them with --limit 0.
A set made before the first account is no account's: everyone sees it,
admins change it, and sets give hands it to an account.`

func runSets(g *globals, args []string) error {
	fs := newFlagSet("sets", setsHelp)
	user := fs.String("user", "", "create, give: the account the set belongs to")
	g.register(fs)
	pos := parseInterleaved(fs, args)
	if len(pos) == 0 {
		pos = []string{"list"}
	}
	st, err := store.Open(indexer.Layout{Dir: g.data}.DB())
	if err != nil {
		return err
	}
	defer st.Close()
	return setsCmd(st, pos, *user, os.Stdout)
}

func setsCmd(st *store.Store, pos []string, user string, out io.Writer) error {
	ids := func(args []string) ([]int64, error) {
		var out []int64
		for _, a := range args {
			id, err := strconv.ParseInt(a, 10, 64)
			if err != nil || id <= 0 {
				return nil, fmt.Errorf("%q is not a photo id", a)
			}
			out = append(out, id)
		}
		return out, nil
	}
	switch {
	case pos[0] == "list" && len(pos) == 1:
		sets, err := st.VisibleSets(store.SetViewer{Admin: true, Accounts: true})
		if err != nil {
			return err
		}
		if len(sets) == 0 {
			fmt.Fprintln(out, "no sets yet (archivis sets create NAME, or the web interface's Sets page)")
		}
		accounts, err := st.HasUsers()
		if err != nil {
			return err
		}
		for _, x := range sets {
			owner := x.OwnerName
			if owner == "" {
				owner = "everyone"
			}
			sharing := "private"
			if x.Shared {
				sharing = "shared"
			}
			if accounts && x.Owner == 0 {
				// made before accounts: seen by everyone whatever it says
				owner = "no account's: everyone sees it (archivis sets give " + strconv.FormatInt(x.ID, 10) + " --user NAME)"
				sharing += " once given"
			}
			fmt.Fprintf(out, "%4d  %-30s %6d photos  %s, %s\n", x.ID, x.Name, x.Count, owner, sharing)
		}
		return nil
	case pos[0] == "create" && len(pos) == 2:
		owner, err := setOwner(st, user)
		if err != nil {
			return err
		}
		id, err := st.CreateSet(owner, pos[1])
		if err != nil {
			return err
		}
		fmt.Fprintf(out, "made set %d\n", id)
		return nil
	case (pos[0] == "add" || pos[0] == "remove") && len(pos) >= 3:
		x, err := findSet(st, pos[1])
		if err != nil {
			return err
		}
		photos, err := ids(pos[2:])
		if err != nil {
			return err
		}
		var n int
		if pos[0] == "add" {
			n, err = st.AddToSet(x.ID, x.Owner, photos)
		} else {
			n, err = st.RemoveFromSet(x.ID, photos)
		}
		if err != nil {
			return err
		}
		verb := map[string]string{"add": "added", "remove": "took out"}[pos[0]]
		fmt.Fprintf(out, "%s %d photos (%s)\n", verb, n, x.Name)
		return nil
	case pos[0] == "share" && len(pos) == 3 && (pos[2] == "on" || pos[2] == "off"):
		x, err := findSet(st, pos[1])
		if err != nil {
			return err
		}
		return st.ShareSet(x.ID, pos[2] == "on")
	case pos[0] == "rename" && len(pos) == 3:
		x, err := findSet(st, pos[1])
		if err != nil {
			return err
		}
		return st.RenameSet(x.ID, pos[2])
	case pos[0] == "give" && len(pos) == 2:
		x, err := findSet(st, pos[1])
		if err != nil {
			return err
		}
		if user == "" {
			return fmt.Errorf("give the account the set goes to: --user NAME")
		}
		owner, err := setOwner(st, user)
		if err != nil {
			return err
		}
		if err := st.GiveSet(x.ID, owner); errors.Is(err, store.ErrSetNameTaken) {
			return fmt.Errorf("%s already has a set called %q: rename one of them first (archivis sets rename)", user, x.Name)
		} else if err != nil {
			return err
		}
		was := "no account's"
		if x.OwnerName != "" {
			was = x.OwnerName + "'s"
		}
		if y, err := st.Set(x.ID); err == nil && y != nil {
			user = y.OwnerName // as the account spells it
		}
		now := "shared with everyone"
		if !x.Shared {
			now = "private (archivis sets share " + strconv.FormatInt(x.ID, 10) + " on shows it to everyone)"
		}
		fmt.Fprintf(out, "set %d (%s) is %s's now, and %s; it was %s\n", x.ID, x.Name, user, now, was)
		return nil
	case pos[0] == "delete" && len(pos) == 2:
		x, err := findSet(st, pos[1])
		if err != nil {
			return err
		}
		if err := st.DeleteSet(x.ID); err != nil {
			return err
		}
		fmt.Fprintf(out, "deleted set %d (%s); its photos stay catalogued\n", x.ID, x.Name)
		return nil
	}
	return fmt.Errorf("usage: sets [list] | create NAME [--user ACCOUNT] | add SET ID... | remove SET ID... | share SET on|off | rename SET NAME | delete SET | give SET --user ACCOUNT")
}

// setOwner is the account a set made on the server belongs to: the one
// named, or everyone (0) without accounts.
func setOwner(st *store.Store, user string) (int64, error) {
	users, err := st.Users()
	if err != nil {
		return 0, err
	}
	if user == "" {
		if len(users) > 0 {
			return 0, fmt.Errorf("give the account the set belongs to: --user NAME")
		}
		return 0, nil
	}
	for _, u := range users { // in any case, as accounts are named (NameKey)
		if store.NameKey(u.Name) == store.NameKey(user) {
			return u.ID, nil
		}
	}
	return 0, fmt.Errorf("no account %q (see archivis users)", user)
}

// findSet is the set named by its number or its name (in any case, as
// Unicode has it: NameKey). A number that is one set's number and another
// set's name names neither: which was meant can't be told, and the
// commands delete and change.
func findSet(st *store.Store, ref string) (*store.Set, error) {
	var numbered *store.Set
	if id, err := strconv.ParseInt(ref, 10, 64); err == nil {
		if numbered, err = st.Set(id); err != nil {
			return nil, err
		}
	}
	sets, err := st.VisibleSets(store.SetViewer{Admin: true, Accounts: true})
	if err != nil {
		return nil, err
	}
	var hits []store.Set
	for _, x := range sets {
		if store.NameKey(x.Name) == store.NameKey(strings.Join(strings.Fields(ref), " ")) {
			hits = append(hits, x)
		}
	}
	if numbered != nil {
		var named []string
		for _, x := range hits {
			if x.ID != numbered.ID {
				named = append(named, fmt.Sprintf("set %d", x.ID))
			}
		}
		if len(named) == 0 {
			return numbered, nil
		}
		return nil, fmt.Errorf("%q is the number of the set %q and the name of %s: give the first by its name, the other by its number (see archivis sets)",
			ref, numbered.Name, strings.Join(named, ", "))
	}
	switch len(hits) {
	case 0:
		return nil, fmt.Errorf("no set %q (see archivis sets)", ref)
	case 1:
		return &hits[0], nil
	}
	var which []string
	for _, x := range hits {
		which = append(which, fmt.Sprintf("%d (%s's)", x.ID, x.OwnerName))
	}
	return nil, fmt.Errorf("several sets are called %q: give its number, one of %s", ref, strings.Join(which, ", "))
}
