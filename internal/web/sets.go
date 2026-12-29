package web

import (
	"errors"
	"log"
	"net/http"
	"net/url"
	"strconv"
	"strings"

	"github.com/auteursoft/archivis/internal/store"
)

// Sets: photos people put together by hand, from any folder. Anyone
// signed in makes and fills their own (viewers too, as with stars); a set
// is private until its owner shares it; admins see and may change every
// set. A set made before accounts is no account's: everyone sees it and
// admins change it. Visibility is checked here, on every request: the role
// rule only says who may post at all.

// setViewer is who asks.
func (s *Server) setViewer(r *http.Request) store.SetViewer {
	on, _ := s.accountsOn()
	v := store.SetViewer{Accounts: on}
	if u := userFrom(r); u != nil {
		v.User, v.Admin = u.ID, u.Role == store.RoleAdmin
	}
	return v
}

// addToSet is the form that adds the photos on a page to one of the
// viewer's sets (for an admin, also those from before accounts), or to a
// new one.
type addToSet struct {
	Sets []store.Set
	IDs  []int64
	Back string
}

// addToSetForm is that form for the photos of a page (nil if none).
func (s *Server) addToSetForm(r *http.Request, d *browseData) *addToSet {
	if len(d.Photos) == 0 {
		return nil
	}
	sets, err := s.cat.Store.OwnSets(s.setViewer(r))
	if err != nil {
		return nil
	}
	a := &addToSet{Sets: sets, Back: r.URL.RequestURI()}
	for _, h := range d.Photos {
		a.IDs = append(a.IDs, h.ID)
	}
	return a
}

type setsData struct {
	Mine, Shared, Others []store.Set // others: other accounts' private sets, for admins
	Unowned              []store.Set // made before accounts: no account's, seen by everyone
	Accounts             bool
}

func (s *Server) handleSets(w http.ResponseWriter, r *http.Request) {
	v := s.setViewer(r)
	sets, err := s.cat.Store.VisibleSets(v)
	d := &setsData{Accounts: v.Accounts}
	for _, x := range sets {
		switch {
		case v.Owns(&x):
			d.Mine = append(d.Mine, x)
		case v.Unowned(&x):
			d.Unowned = append(d.Unowned, x)
		case x.Shared:
			d.Shared = append(d.Shared, x)
		default:
			d.Others = append(d.Others, x)
		}
	}
	p := &page{Title: "Sets", Nav: "sets", Data: d}
	if err != nil {
		p.Error = err.Error()
	}
	s.render(w, r, "sets", p)
}

type setData struct {
	*browseData
	Set     store.Set
	CanEdit bool
	Mine    bool // the viewer's own
	Unowned bool // no account's: made before accounts, seen by everyone
	Edit    bool // choosing photos to take out
}

// setFor is the set named by the path, if the viewer may see it.
func (s *Server) setFor(w http.ResponseWriter, r *http.Request) (*store.Set, store.SetViewer, bool) {
	v := s.setViewer(r)
	id, ok := idParam(r, "id")
	var x *store.Set
	if ok {
		x, _ = s.cat.Store.Set(id)
	}
	if !v.CanSee(x) {
		// the same for a private set as for none: whether it exists is
		// its owner's business
		s.notFound(w, r, "There is no such set, or it is not shared with you.")
		return nil, v, false
	}
	return x, v, true
}

func (s *Server) handleSet(w http.ResponseWriter, r *http.Request) {
	x, v, ok := s.setFor(w, r)
	if !ok {
		return
	}
	path := "/set/" + strconv.FormatInt(x.ID, 10)
	f := parseFilter(r)
	f.Set = x.ID
	if !r.URL.Query().Has("source") {
		f.Source = "" // picked by hand: memes and screenshots too, unless the filter says otherwise
	}
	text := strings.TrimSpace(r.URL.Query().Get("q"))
	p := &page{Title: x.Name, Nav: "sets", Filter: f, Query: text, SearchIn: path, SearchWhat: "set"}
	s.filterForm(r, p, path)
	if !r.URL.Query().Has("source") {
		p.Params["source"] = "all" // the form shows what the page shows
	}
	p.Params["source_default"] = "all" // and that is no filter set (filtersSet)
	p.Params["reset"] = path
	d := &setData{Set: *x, CanEdit: v.CanEdit(x), Mine: v.Owns(x), Unowned: v.Unowned(x),
		Edit: r.URL.Query().Get("edit") == "1"}
	d.browseData = s.browse(r, p, f, text, path, -1)
	if !d.CanEdit {
		d.Edit = false
	}
	p.Data = d
	s.render(w, r, "set", p)
}

// setIDs are the photo ids posted (id=…), at most 1,000.
func setIDs(r *http.Request) []int64 {
	var ids []int64
	seen := map[int64]bool{}
	for _, v := range r.PostForm["id"] {
		if id, err := strconv.ParseInt(v, 10, 64); err == nil && id > 0 && !seen[id] && len(ids) < 1000 {
			seen[id] = true
			ids = append(ids, id)
		}
	}
	return ids
}

func setForm(w http.ResponseWriter, r *http.Request) bool {
	r.Body = http.MaxBytesReader(w, r.Body, 256<<10)
	if err := r.ParseForm(); err != nil {
		http.Error(w, "could not read the form", http.StatusBadRequest)
		return false
	}
	return true
}

// back is where a set form returns to: the page it was on, if given.
func back(r *http.Request, def string, done string) string {
	to := def
	if b := r.PostFormValue("back"); b != "" {
		to = safeNext(b)
	}
	if done == "" {
		return to
	}
	u, err := url.Parse(to)
	if err != nil {
		return to
	}
	q := u.Query()
	q.Set("done", done)
	u.RawQuery = q.Encode()
	return u.String()
}

// newSet makes a set for the viewer, with the posted photos in it.
func (s *Server) newSet(w http.ResponseWriter, r *http.Request) {
	if !setForm(w, r) {
		return
	}
	s.makeSet(w, r)
}

// makeSet is newSet, once the form is read.
func (s *Server) makeSet(w http.ResponseWriter, r *http.Request) {
	v := s.setViewer(r)
	st := s.cat.Store
	id, err := st.CreateSet(v.User, r.PostFormValue("name"))
	if err != nil {
		http.Error(w, err.Error(), http.StatusBadRequest)
		return
	}
	n := 0
	if ids := setIDs(r); len(ids) > 0 {
		if n, err = st.AddToSet(id, v.User, ids); err != nil {
			http.Error(w, err.Error(), http.StatusInternalServerError)
			return
		}
	}
	log.Printf("%s made the set %d with %d photos", rater(r), id, n)
	setPath := "/set/" + strconv.FormatInt(id, 10)
	if r.PostFormValue("back") == "" {
		http.Redirect(w, r, setPath, http.StatusSeeOther)
		return
	}
	http.Redirect(w, r, back(r, setPath, "added"), http.StatusSeeOther)
}

// setMeant reports whether a form that says its set was made at made (in
// Unix seconds, as the set's page gave it) means x, and answers the form
// if not. A form names a set by its number and by when the set was made,
// so one for a set since deleted never changes another set that has its
// number. No number is given out twice from now on (see the sets table),
// but a catalogue from an early build kept no record of the numbers it had
// given to sets it deleted, and a page left open since then may name one
// (see setsAutoincrement in the store). A form that doesn't say when its
// set was made is from such a page, and changes nothing.
func setMeant(w http.ResponseWriter, x *store.Set, made string) bool {
	if made == strconv.FormatInt(x.CreatedAt, 10) {
		return true
	}
	http.Error(w, "The set this page showed is gone, or the page is from before Archivis was updated. Reload the page and try again.", http.StatusConflict)
	return false
}

// setChange changes a set the viewer may change: add or remove the posted
// photos, rename, share, delete. The form says which set (made=…, see
// setMeant).
func (s *Server) setChange(w http.ResponseWriter, r *http.Request) {
	if !setForm(w, r) {
		return
	}
	x, v, ok := s.setFor(w, r)
	if !ok {
		return
	}
	if !v.CanEdit(x) {
		http.Error(w, "only its owner, or an admin, may change this set", http.StatusForbidden)
		return
	}
	if !setMeant(w, x, r.PostFormValue("made")) {
		return
	}
	st := s.cat.Store
	path := "/set/" + strconv.FormatInt(x.ID, 10)
	var err error
	done := ""
	switch r.PathValue("action") {
	case "add":
		var n int
		n, err = st.AddToSet(x.ID, v.User, setIDs(r))
		done = "added"
		if n == 0 {
			done = "already"
		}
	case "remove":
		_, err = st.RemoveFromSet(x.ID, setIDs(r))
		done = "removed"
	case "rename":
		err = st.RenameSet(x.ID, r.PostFormValue("name"))
		done = "renamed"
	case "share":
		on := r.PostFormValue("shared") == "1"
		err = st.ShareSet(x.ID, on)
		done = map[bool]string{true: "shared", false: "private"}[on]
		if err == nil && x.Owner != v.User && v.Accounts {
			log.Printf("%s made %s's set %d %s", rater(r), x.OwnerName, x.ID, done)
		}
	case "delete":
		if err = st.DeleteSet(x.ID); err == nil {
			log.Printf("%s deleted the set %d (%q, %s's)", rater(r), x.ID, x.Name, x.OwnerName)
			http.Redirect(w, r, "/sets", http.StatusSeeOther)
			return
		}
	default:
		err = errors.New("no such change")
	}
	if err != nil {
		http.Error(w, err.Error(), http.StatusBadRequest)
		return
	}
	http.Redirect(w, r, back(r, path, done), http.StatusSeeOther)
}

// addToChosenSet adds the posted photos to the set chosen in the form
// (set=NUMBER.MADE, see setMeant), one the viewer may change. A name given for a new set makes
// that set instead: Enter in the name field posts here, as the form's
// first button does, with whichever set its list shows.
func (s *Server) addToChosenSet(w http.ResponseWriter, r *http.Request) {
	if !setForm(w, r) {
		return
	}
	if len(strings.Fields(r.PostFormValue("name"))) > 0 {
		s.makeSet(w, r)
		return
	}
	v := s.setViewer(r)
	number, made, _ := strings.Cut(r.PostFormValue("set"), ".")
	id, _ := strconv.ParseInt(number, 10, 64)
	x, _ := s.cat.Store.Set(id)
	if !v.CanSee(x) {
		s.notFound(w, r, "There is no such set, or it is not shared with you.")
		return
	}
	if !v.CanEdit(x) {
		http.Error(w, "only its owner, or an admin, may change this set", http.StatusForbidden)
		return
	}
	if !setMeant(w, x, made) {
		return
	}
	n, err := s.cat.Store.AddToSet(x.ID, v.User, setIDs(r))
	if err != nil {
		http.Error(w, err.Error(), http.StatusBadRequest)
		return
	}
	done := "added"
	if n == 0 {
		done = "already"
	}
	http.Redirect(w, r, back(r, "/set/"+strconv.FormatInt(x.ID, 10), done), http.StatusSeeOther)
}
