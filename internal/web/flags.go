package web

import (
	"encoding/json"
	"errors"
	"html/template"
	"log"
	"net/http"
	"net/url"
	"strconv"
	"strings"

	"github.com/auteursoft/archivis/internal/indexer"
	"github.com/auteursoft/archivis/internal/store"
)

// Flags: each account says what it wants done with a photo: keep it, move
// it to slow storage, or delete it (its own flags, like stars; without
// accounts one shared list, user 0). Anyone signed in may flag
// (requiredRole): a flag moves nothing by itself. Only what the admins
// flag is moved, by the operator's `archivis flags apply` or the nightly
// index; the admins review everyone's flags on /admin/flags.

// apiFlag sets ({"flag": "keep" | "slow" | "delete"}) or clears ("") the
// requester's flag on a photo.
func (s *Server) apiFlag(w http.ResponseWriter, r *http.Request) {
	id, ok := idParam(r, "id")
	if !ok {
		jsonErr(w, errors.New("no such photo"))
		return
	}
	var req struct {
		Flag string `json:"flag"`
	}
	if err := readJSON(r, &req); err != nil {
		jsonErr(w, err)
		return
	}
	flag := store.FlagByName(req.Flag)
	if req.Flag != "" && flag == store.FlagNone {
		jsonErr(w, errors.New(`flag must be "keep", "slow", "delete" or ""`))
		return
	}
	if err := s.cat.Store.SetFlag(starUser(r), id, flag); err != nil {
		if errors.Is(err, store.ErrNoPhoto) {
			w.Header().Set("Content-Type", "application/json")
			w.WriteHeader(http.StatusNotFound)
			json.NewEncoder(w).Encode(map[string]string{"error": err.Error()})
			return
		}
		jsonErr(w, err)
		return
	}
	writeJSON(w, map[string]any{"ok": true, "flag": req.Flag})
}

// apiFlags gives the requester's flag on each of the photos ?ids=1,2,3 (at
// most 500) that has one, for the flag buttons on a page of cards.
func (s *Server) apiFlags(w http.ResponseWriter, r *http.Request) {
	var ids []int64
	for _, f := range strings.Split(r.URL.Query().Get("ids"), ",") {
		if id, err := strconv.ParseInt(strings.TrimSpace(f), 10, 64); err == nil && id > 0 {
			ids = append(ids, id)
		}
		if len(ids) == 500 {
			break
		}
	}
	got, err := s.cat.Store.Flags(starUser(r), ids)
	if err != nil {
		jsonErr(w, err)
		return
	}
	out := map[string]string{}
	for id, f := range got {
		out[strconv.FormatInt(id, 10)] = store.FlagName(f)
	}
	writeJSON(w, map[string]any{"flags": out})
}

// The review page.

const reviewPerPage = 60

type reviewTab struct {
	Kind, Name, Href string
	Count            int
	On               bool
}

type reviewFlag struct {
	Who, Flag string
	Decider   bool
}

type reviewItem struct {
	Photo store.Photo
	Flags []reviewFlag
	// Suggested is the flag the others agree on ("" if they don't, or none
	// did): what Accept gives it.
	Suggested string
}

type flagLocation struct {
	Name, Dir, Problem, Set string
}

type reviewData struct {
	Tabs       []reviewTab
	Kind       string
	Items      []reviewItem
	Moves      []moveRow
	Total      int
	Page       int
	Prev, Next template.URL
	Locations  []flagLocation
	Waiting    int  // decided photos not yet moved
	Accounts   bool // the server has accounts: the admins decide
	Accepted   int  // suggestions just accepted (after Accept all)
	Acceptable int  // suggestions on this page that Accept all would take
}

var reviewNames = map[string]string{
	store.ReviewTodo: "To decide", store.ReviewSlow: "Slow storage", store.ReviewDelete: "Delete",
	store.ReviewKeep: "Keep", store.ReviewConflict: "Admins disagree", "moved": "Moved",
}

// flagWho names whose flag it is: the account, or the shared list (which,
// once there are accounts, is what was flagged before them).
func flagWho(f store.FlagBy, accounts bool) string {
	if f.User != "" {
		return f.User
	}
	if f.UserID == 0 {
		if accounts {
			return "before accounts"
		}
		return "shared list"
	}
	return "account " + strconv.FormatInt(f.UserID, 10)
}

// suggested is the flag every non-decider gave the photo, or "".
func suggested(fs []store.FlagBy) string {
	flag := store.FlagNone
	for _, f := range fs {
		if f.Decider {
			continue
		}
		if flag != store.FlagNone && f.Flag != flag {
			return ""
		}
		flag = f.Flag
	}
	return store.FlagName(flag)
}

// handleFlagReview shows the admins what everyone flagged: what waits for
// them to decide, what they decided (and waits to be moved), where they
// disagree, and what was moved; with the two locations and their state.
func (s *Server) handleFlagReview(w http.ResponseWriter, r *http.Request) {
	st := s.cat.Store
	q := r.URL.Query()
	d := &reviewData{Kind: q.Get("list")}
	p := &page{Title: "Flags", Nav: "flags", Data: d}
	fail := func(err error) {
		if err != nil && p.Error == "" {
			p.Error = err.Error()
		}
	}
	d.Accepted, _ = strconv.Atoi(q.Get("accepted"))
	has, err := st.HasUsers()
	fail(err)
	d.Accounts = has
	counts, err := st.ReviewCounts()
	fail(err)
	_, moved, err := st.FlagMoves(0, 0)
	fail(err)
	if _, ok := reviewNames[d.Kind]; !ok {
		d.Kind = store.ReviewTodo
		if counts[store.ReviewTodo] == 0 { // nothing to decide: show what waits to be moved
			for _, k := range []string{store.ReviewSlow, store.ReviewDelete} {
				if counts[k] > 0 {
					d.Kind = k
					break
				}
			}
		}
	}
	for _, k := range append(append([]string{}, store.ReviewKinds...), "moved") {
		n := counts[k]
		if k == "moved" {
			n = moved
		}
		d.Tabs = append(d.Tabs, reviewTab{Kind: k, Name: reviewNames[k], Count: n, On: k == d.Kind,
			Href: "/admin/flags?list=" + url.QueryEscape(k)})
	}
	d.Waiting = counts[store.ReviewSlow] + counts[store.ReviewDelete]
	for _, x := range []struct {
		flag      int
		name, set string
	}{{store.FlagSlow, "Slow storage", "set-cold"}, {store.FlagDelete, "Delete location", "set-delete"}} {
		loc := flagLocation{Name: x.name, Dir: st.FlagDir(x.flag), Set: x.set}
		if loc.Dir != "" {
			if err := indexer.FlagDirProblem(st, st.FlagLocation(x.flag)); err != nil {
				loc.Problem = err.Error()
			}
		}
		d.Locations = append(d.Locations, loc)
	}
	pg, _ := strconv.Atoi(q.Get("page"))
	d.Page = min(max(pg, 0), maxPage)
	if d.Kind == "moved" {
		var moves []store.FlagMove
		moves, d.Total, err = st.FlagMoves(reviewPerPage, d.Page*reviewPerPage)
		fail(err)
		for _, m := range moves {
			row := moveRow{FlagMove: m}
			if m.Kind == store.FlagDelete {
				row.Deleted, err = st.DeletedAt(m.From, m.To, m.At)
				fail(err)
			}
			d.Moves = append(d.Moves, row)
		}
	} else {
		items, total, err := st.ReviewPage(d.Kind, reviewPerPage, d.Page*reviewPerPage)
		fail(err)
		d.Total = total
		for _, it := range items {
			v := reviewItem{Photo: it.Photo, Suggested: suggested(it.Flags)}
			for _, f := range it.Flags {
				v.Flags = append(v.Flags, reviewFlag{Who: flagWho(f, d.Accounts), Flag: store.FlagName(f.Flag), Decider: f.Decider})
			}
			if d.Kind == store.ReviewTodo && v.Suggested != "" {
				d.Acceptable++
			}
			d.Items = append(d.Items, v)
		}
	}
	if (d.Page+1)*reviewPerPage < d.Total && d.Page < maxPage {
		d.Next = pageLink(r, "/admin/flags", d.Page+1)
	}
	if d.Page > 0 {
		d.Prev = pageLink(r, "/admin/flags", d.Page-1)
	}
	w.Header().Set("Cache-Control", "no-store")
	s.render(w, r, "flags", p)
}

// moveRow is a move on the Moved list, with, for a photo deleted, what
// was kept of it and how far its restore has got.
type moveRow struct {
	store.FlagMove
	Deleted *store.DeletedPhoto
}

// restoreFlag asks for a deleted photo to be moved back (restore) or takes
// that back (unrestore): the server moves it on its next flags apply, and
// the index after catalogues it with what people had given it.
func (s *Server) restoreFlag(w http.ResponseWriter, r *http.Request) {
	r.Body = http.MaxBytesReader(w, r.Body, 16<<10)
	if err := r.ParseForm(); err != nil {
		http.Error(w, "could not read the form", http.StatusBadRequest)
		return
	}
	action := r.PathValue("action")
	if action != "restore" && action != "unrestore" {
		http.NotFound(w, r)
		return
	}
	id, _ := strconv.ParseInt(r.PostFormValue("id"), 10, 64)
	var err error
	if action == "unrestore" {
		// not under an index run, which may be moving the file back now:
		// taking the restore back then could not stop the move
		unlock, lerr := indexer.LockIndex(s.cat.Layout.Dir)
		if lerr != nil {
			http.Error(w, "an index run, which may be moving this photo back now, is under way: take the restore back once it has finished ("+lerr.Error()+")", http.StatusConflict)
			return
		}
		err = s.cat.Store.CancelRestore(id)
		unlock()
	} else {
		err = s.cat.Store.RequestRestore(id, rater(r))
	}
	if err != nil {
		http.Error(w, err.Error(), http.StatusBadRequest)
		return
	}
	log.Printf("%s: %s deleted photo %d", rater(r), action, id)
	page := strings.TrimSpace(r.PostFormValue("page"))
	to := "/admin/flags?list=moved"
	if n, err := strconv.Atoi(page); err == nil && n > 0 {
		to += "&page=" + strconv.Itoa(n)
	}
	http.Redirect(w, r, to, http.StatusSeeOther)
}

// acceptFlags gives the requesting admin's flag to each of the posted
// photos (ids) that waits to be decided and whose suggestions agree: the
// flag suggested. Photos whose suggestions differ, or that an admin has
// flagged meanwhile, are left for a decision by hand.
func (s *Server) acceptFlags(w http.ResponseWriter, r *http.Request) {
	r.Body = http.MaxBytesReader(w, r.Body, 64<<10)
	if err := r.ParseForm(); err != nil {
		http.Error(w, "could not read the form", http.StatusBadRequest)
		return
	}
	st := s.cat.Store
	var ids []int64
	seen := map[int64]bool{}
	for _, v := range r.PostForm["id"] {
		if id, err := strconv.ParseInt(v, 10, 64); err == nil && id > 0 && !seen[id] && len(ids) < 500 {
			seen[id] = true
			ids = append(ids, id)
		}
	}
	// what waits now, not what the page showed, and checked and flagged in
	// one transaction: a flag an admin sets meanwhile is not written over
	n, err := st.AcceptSuggestions(starUser(r), ids)
	if err != nil {
		http.Error(w, err.Error(), http.StatusInternalServerError)
		return
	}
	log.Printf("%s accepted %d flag suggestions", rater(r), n)
	http.Redirect(w, r, "/admin/flags?list="+store.ReviewTodo+"&accepted="+strconv.Itoa(n), http.StatusSeeOther)
}
