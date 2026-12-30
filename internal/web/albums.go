package web

import (
	"log"
	"net/http"
	"net/url"
	"slices"
	"sort"
	"strings"
	"time"

	"github.com/auteursoft/archivis/internal/catalog"
	"github.com/auteursoft/archivis/internal/store"
)

// byPathMax is the most photos an album may hold to be read through the
// path index and sorted (beyond it, walking the sort's own index and
// skipping photos elsewhere is quicker).
const byPathMax = 200000

// albumCard is a folder shown as a card: its best photo and how many.
type albumCard struct {
	Name     string
	Own      string // the folder's own name (Name may be a display name)
	Album    string // a top-level album's key for renaming: its root, or store.IPhoneAlbum
	Href     string
	Path     string
	Total    int          // photos below, less memes and screenshots (as the album's page shows by default)
	Cover    *store.Photo // nil if none
	NewestAt int64        // 0: none dated
	Avg      float64
	Scored   bool // Avg means something

	dirs []string // the folders it stands for (the iPhone card: every library)
	all  int      // photos below them, memes too
}

// Newest is the month of the newest photo below ("" if none is dated).
func (c albumCard) Newest() string {
	if c.NewestAt == 0 {
		return ""
	}
	return time.Unix(c.NewestAt, 0).UTC().Format("Jan 2006")
}

type crumb struct{ Name, Href, Path string }

type albumsData struct {
	*browseData         // the photos (nil on the top page)
	Top         bool    // the top page: the indexed folders
	NoRoots     bool    // no indexed folders recorded yet
	Name        string  // the album shown
	Path        string  // its folder, when Name is a display name
	Crumbs      []crumb // the way up to it
	Tabs        []tab   // the album's photos, bursts and duplicates
	Folders     []albumCard
	Sort        string      // how the album cards are ordered (albumSorts)
	Keep        [][2]string // the page's other parameters, for the album sort form
	Stale       bool        // the folders are being worked out
	// Filtered: the cards are narrowed to albums holding photos that match
	// the filters, each shown by its best match; PhotoSort: they are also
	// ordered by that photo (the photos' sort), not by Sort.
	Filtered, PhotoSort bool
	Reset               string // the album list without filters (the top page)
}

// albumSorts are the orders album cards can be shown in (asort=), the
// first the default.
var albumSorts = []string{"name", "newest", "score"}

func albumHref(v url.Values) string { return "/albums?" + v.Encode() }

// dirHref links to a folder's album, keeping the album cards' order.
func dirHref(dir, asort string) string {
	v := url.Values{"dir": {dir}}
	if asort != albumSorts[0] {
		v.Set("asort", asort)
	}
	return albumHref(v)
}

// listKeys are the album pages' own parameters; every other one is a
// filter (or the photos' sort), carried from a list into its albums.
var listKeys = map[string]bool{"dir": true, "iphone": true, "page": true, "lf": true, "asort": true, "q": true}

// carried is a request's filters and photo sort (no album parameters).
func carried(q url.Values) url.Values {
	out := url.Values{}
	for k, vs := range q {
		if !listKeys[k] {
			out[k] = vs
		}
	}
	return out
}

// withFilters adds filters, and the list to go back to (lf), to an album
// link.
func withFilters(href string, filters url.Values, lf string) string {
	if len(filters) == 0 && lf == "" {
		return href
	}
	u, err := url.Parse(href)
	if err != nil {
		return href
	}
	v := u.Query()
	for k, vs := range filters {
		v[k] = vs
	}
	if lf != "" {
		v.Set("lf", lf)
	}
	return albumHref(v)
}

// listActive reports whether the album cards are narrowed: a filter beyond
// the default (memes left out), another source chosen (everything, too:
// it widens the photos, and the albums opened should keep it), or a photo
// sort chosen. f holds no album: the cards' own folders are their groups.
func listActive(f store.Filter, q url.Values) bool {
	return f.Narrows() || f.Source != sourceFilter("") || q.Get("sort") != ""
}

// listTop is the link to the album list: the filtered one an album was
// opened from (lf), else the plain one in the cards' order.
func listTop(asort, lf string) string {
	switch {
	case lf != "":
		return "/albums?" + lf
	case asort != albumSorts[0]:
		return "/albums?asort=" + url.QueryEscape(asort)
	}
	return "/albums"
}

// matchCards keeps the cards whose albums hold a photo matching f, each
// with its best match (under f's sort) as cover; with a photo sort chosen,
// ordered by that photo.
func (s *Server) matchCards(cs []albumCard, f store.Filter, bySort bool, fail func(error)) []albumCard {
	groups, sizes := make([][]string, len(cs)), make([]int, len(cs))
	for i, c := range cs {
		groups[i], sizes[i] = c.dirs, c.all
	}
	less := catalog.PhotoLess(f.Sort)
	best, err := s.cat.Store.BestMatches(f, groups, sizes, less)
	fail(err)
	out := cs[:0:0]
	for i, c := range cs {
		if i < len(best) && best[i] != nil {
			c.Cover = best[i]
			out = append(out, c)
		}
	}
	if bySort {
		// under a profile's sort the covers are compared by its scores of them
		ids := make([]int64, len(out))
		for i, c := range out {
			ids[i] = c.Cover.ID
		}
		less, err := catalog.SortLess(s.cat.Store, f.Sort, ids)
		fail(err)
		if err == nil {
			sort.SliceStable(out, func(i, j int) bool { return less(*out[i].Cover, *out[j].Cover) })
		}
	}
	return out
}

// sortCards orders album cards: by name (case aside, then path); by the
// newest photo, undated last; or by average score, unscored last.
func sortCards(cs []albumCard, by string) {
	byName := func(a, b albumCard) bool {
		if x, y := strings.ToLower(a.Name), strings.ToLower(b.Name); x != y {
			return x < y
		}
		return a.Path < b.Path
	}
	sort.SliceStable(cs, func(i, j int) bool {
		a, b := cs[i], cs[j]
		switch by {
		case "newest":
			if (a.NewestAt == 0) != (b.NewestAt == 0) {
				return b.NewestAt == 0
			}
			if a.NewestAt != b.NewestAt {
				return a.NewestAt > b.NewestAt
			}
		case "score":
			if a.Scored != b.Scored {
				return a.Scored
			}
			if a.Avg != b.Avg {
				return a.Avg > b.Avg
			}
		}
		return byName(a, b)
	})
}

// handleAlbums serves Albums: the indexed folders (and every Apple Photos
// library, together as "iPhone"); a folder's subfolders, then everything
// below it, with the Photos page's filters, sorts and search.
func (s *Server) handleAlbums(w http.ResponseWriter, r *http.Request) {
	st := s.cat.Store
	q := r.URL.Query()
	dir, iphone := store.TrimDir(q.Get("dir")), q.Get("iphone") != ""
	p := &page{Title: "Albums", Nav: "albums"}
	d := &albumsData{Stale: st.FoldersStale(), Sort: albumSorts[0]}
	if v := q.Get("asort"); slices.Contains(albumSorts, v) {
		d.Sort = v
	}
	for k, vs := range q {
		if k != "asort" && k != "page" {
			for _, v := range vs {
				d.Keep = append(d.Keep, [2]string{k, v})
			}
		}
	}
	sort.Slice(d.Keep, func(i, j int) bool { return d.Keep[i][0] < d.Keep[j][0] })
	p.Data = d
	if d.Stale {
		s.regroupInBackground(false)
	}
	fail := func(err error) {
		if err != nil && p.Error == "" {
			p.Error = err.Error()
		}
	}
	roots, err := st.Roots()
	fail(err)
	names, err := st.AlbumNames()
	fail(err)
	var libs []store.Folder
	if dir == "" { // the top page or the iPhone album
		libs, err = st.PhotosLibraries()
		fail(err)
	}

	if dir == "" && !iphone {
		d.Top = true
		d.NoRoots = len(roots) == 0
		var fs []store.Folder
		for _, rt := range roots {
			f, err := st.Folder(rt)
			fail(err)
			if f == nil {
				f = &store.Folder{Path: rt}
			}
			fs = append(fs, *f)
		}
		d.Folders = s.albumCards(fs, d.Sort, fail)
		for i := range d.Folders {
			c := &d.Folders[i]
			c.Album = c.Path
			if n := names[c.Path]; n != "" {
				c.Name = n
			}
		}
		if lib := iphoneAlbum(libs); lib != nil {
			c := s.albumCards([]store.Folder{*lib}, d.Sort, fail)[0]
			c.dirs = nil
			for _, l := range libs {
				c.dirs = append(c.dirs, l.Path)
			}
			v := url.Values{"iphone": {"1"}}
			if d.Sort != albumSorts[0] {
				v.Set("asort", d.Sort)
			}
			c.Name, c.Own, c.Album, c.Href, c.Path = "iPhone", "iPhone", store.IPhoneAlbum, albumHref(v), "Apple Photos libraries"
			if n := names[store.IPhoneAlbum]; n != "" {
				c.Name = n
			}
			d.Folders = append(d.Folders, c)
		}
		sortCards(d.Folders, d.Sort)
		// the filters narrow the albums to those holding a match
		f := parseFilter(r)
		p.Filter = f
		s.filterForm(r, p, "/albums")
		p.Params["albumlist"] = "1" // no photo sort unless one is chosen: the cards keep their order
		reset := listTop(d.Sort, "")
		p.Params["reset"], d.Reset = reset, reset
		if listActive(f, q) {
			d.Filtered, d.PhotoSort = true, q.Get("sort") != ""
			d.Folders = s.matchCards(d.Folders, f, d.PhotoSort, fail)
			filters := carried(q)
			lf := filters.Encode() // this list, to come back to from inside an album
			if q.Get("asort") != "" {
				l := url.Values{}
				for k, vs := range filters {
					l[k] = vs
				}
				l.Set("asort", d.Sort)
				lf = l.Encode()
			}
			for i := range d.Folders {
				d.Folders[i].Href = withFilters(d.Folders[i].Href, filters, lf)
			}
		}
		s.render(w, r, "albums", p)
		return
	}

	f := parseFilter(r)
	text := strings.TrimSpace(q.Get("q"))
	p.Filter, p.Query = f, text
	lf := q.Get("lf") // the filtered album list this album was opened from
	total := 0
	reset := url.Values{}
	al := s.openAlbum(dir, iphone, roots, names, libs, d.Sort, lf, fail)
	d.Name, d.Path, d.Crumbs, d.Tabs, f.Dirs, total = al.Name, al.Path, al.Crumbs, al.tabs(q, "albums"), al.dirs, al.total
	if iphone {
		reset.Set("iphone", "1")
	} else {
		reset.Set("dir", dir)
		subs, err := st.Subfolders(dir)
		fail(err)
		d.Folders = s.albumCards(subs, d.Sort, fail)
		for i := range d.Folders { // a subfolder that is a named root too: by its name here as well
			if c := &d.Folders[i]; names[c.Path] != "" && slices.Contains(roots, c.Path) {
				c.Name = names[c.Path]
			}
		}
		sortCards(d.Folders, d.Sort)
		// subfolders narrowed by this album's filters, as the top list by its
		// own; links carry this album's filters and, unchanged, the list to
		// go back to
		cf := f
		cf.Dirs = nil // the album itself: no filter, its subfolders are the groups
		if listActive(cf, q) {
			d.Filtered, d.PhotoSort = true, q.Get("sort") != ""
			d.Folders = s.matchCards(d.Folders, cf, d.PhotoSort, fail)
		}
		for i := range d.Folders {
			d.Folders[i].Href = withFilters(d.Folders[i].Href, carried(q), lf)
		}
	}
	p.Title = d.Name + " · Albums"
	f.DirsByPath = total < byPathMax
	known := -1
	plain := f
	plain.Dirs = nil
	if !plain.Narrows() && !d.Stale {
		known = total // the folders say how many: no count
		if plain.Source == "photos" {
			memes, err := st.MemeCount(f.Dirs) // less the memes left out (an index of them alone)
			fail(err)
			known = max(0, total-memes)
		}
	}
	s.filterForm(r, p, "/albums")
	if text != "" {
		reset.Set("q", text)
	}
	if d.Sort != albumSorts[0] {
		reset.Set("asort", d.Sort)
	}
	if lf != "" {
		reset.Set("lf", lf) // cleared here, the list's filters still wait above
	}
	p.Params["reset"] = albumHref(reset)
	d.browseData = s.browse(r, p, f, text, "/albums", known)
	s.render(w, r, "albums", p)
}

// album is an album a page shows, or shows the bursts or duplicates of: a
// folder (with everything below it), or the Apple Photos libraries
// together (iPhone).
type album struct {
	dir    string
	iphone bool
	Name   string  // as shown
	Path   string  // its folder, when Name is a display name
	Crumbs []crumb // Albums down to its parent
	dirs   []string
	total  int // photos in it, memes too
	asort  string
	lf     string // the filtered album list it was opened from
}

// openAlbum works out the album dir names (or, iphone, the Apple Photos
// libraries libs), with the album cards' order asort and the list lf it
// was opened from for the way back.
func (s *Server) openAlbum(dir string, iphone bool, roots []string, names map[string]string, libs []store.Folder, asort, lf string, fail func(error)) album {
	a := album{dir: dir, iphone: iphone, asort: asort, lf: lf}
	if iphone {
		a.Name = "iPhone"
		if n := names[store.IPhoneAlbum]; n != "" {
			a.Name = n
		}
		a.Crumbs = []crumb{{"Albums", listTop(asort, lf), ""}}
		for _, l := range libs {
			a.dirs = append(a.dirs, l.Path)
			a.total += l.Total
		}
		if len(a.dirs) == 0 {
			a.dirs = []string{"\x00none"} // no libraries: nothing
		}
		return a
	}
	a.Name = store.Folder{Path: dir}.Name()
	if n := names[dir]; n != "" && slices.Contains(roots, dir) {
		a.Name, a.Path = n, dir
	}
	a.dirs = []string{dir}
	if fo, err := s.cat.Store.Folder(dir); err != nil {
		fail(err)
	} else if fo != nil {
		a.total = fo.Total
	}
	a.Crumbs = crumbs(dir, slices.Clone(roots), names, asort, lf)
	return a
}

// tab is a link to one view of an album.
type tab struct {
	Name, Href string
	On         bool
}

// tabs link to the album's photos, bursts and duplicates (on: the one
// shown), each with the filters of q, the album's search text (which only
// the photos use; the others keep it for the way back) and the way back to
// the album list.
func (a album) tabs(q url.Values, on string) []tab {
	v := carried(q)
	v.Del("page")
	if a.iphone {
		v.Set("iphone", "1")
	} else {
		v.Set("dir", a.dir)
	}
	if a.asort != albumSorts[0] {
		v.Set("asort", a.asort)
	}
	if a.lf != "" {
		v.Set("lf", a.lf)
	}
	if text := strings.TrimSpace(q.Get("q")); text != "" {
		v.Set("q", text)
	}
	return []tab{
		{"Photos", albumHref(v), on == "albums"},
		{"Bursts", "/bursts?" + v.Encode(), on == "bursts"},
		{"Duplicates", "/duplicates?" + v.Encode(), on == "duplicates"},
	}
}

// albumOf is the album a bursts or duplicates page is limited to by its
// dir or iphone parameter (nil: none, the whole catalogue).
func (s *Server) albumOf(q url.Values, fail func(error)) *album {
	dir, iphone := store.TrimDir(q.Get("dir")), q.Get("iphone") != ""
	if dir == "" && !iphone {
		return nil
	}
	st := s.cat.Store
	roots, err := st.Roots()
	fail(err)
	names, err := st.AlbumNames()
	fail(err)
	var libs []store.Folder
	if iphone {
		dir = ""
		libs, err = st.PhotosLibraries()
		fail(err)
	}
	asort := albumSorts[0]
	if v := q.Get("asort"); slices.Contains(albumSorts, v) {
		asort = v
	}
	a := s.openAlbum(dir, iphone, roots, names, libs, asort, q.Get("lf"), fail)
	return &a
}

// iphoneAlbum folds the Apple Photos libraries into one album (nil if none).
func iphoneAlbum(libs []store.Folder) *store.Folder {
	if len(libs) == 0 {
		return nil
	}
	a := libs[0]
	for _, l := range libs[1:] {
		a.Add(l) // the cover as folders choose theirs
	}
	return &a
}

// albumCards makes cards for folders, with their covers, linking to them
// with the cards' order kept.
func (s *Server) albumCards(fs []store.Folder, asort string, fail func(error)) []albumCard {
	var ids []int64
	for _, f := range fs {
		if f.CoverID != 0 {
			ids = append(ids, f.CoverID)
		}
	}
	covers := map[int64]*store.Photo{}
	if len(ids) > 0 {
		ps, err := s.cat.Store.Photos(ids)
		fail(err)
		for i := range ps {
			covers[ps[i].ID] = &ps[i]
		}
	}
	out := make([]albumCard, 0, len(fs))
	for _, f := range fs {
		avg, scored := f.AvgScore()
		out = append(out, albumCard{Name: f.Name(), Own: f.Name(), Href: dirHref(f.Path, asort), Path: f.Path, Total: f.Total - f.Memes,
			Cover: covers[f.CoverID], NewestAt: f.NewestAt, Avg: avg, Scored: scored, dirs: []string{f.Path}, all: f.Total})
	}
	return out
}

// crumbs is the way from Albums down to dir's parent: through the deepest
// indexed folder holding it (by its display name, if it has one), or from
// the top if none does; the links keep the album cards' order, and lead
// back to the filtered list lf (if any) with its filters.
func crumbs(dir string, roots []string, names map[string]string, asort, lf string) []crumb {
	back, _ := url.ParseQuery(lf)
	listFilters := carried(back)
	root := ""
	sort.Slice(roots, func(i, j int) bool { return len(roots[i]) > len(roots[j]) })
	for _, rt := range roots {
		if store.InDir(dir, rt) {
			root = rt
			break
		}
	}
	var up []crumb
	for d := store.ParentDir(dir); d != "" && len(d) >= len(root); d = store.ParentDir(d) {
		name := store.Folder{Path: d}.Name()
		if n := names[d]; n != "" && d == root {
			name = n
		}
		up = append(up, crumb{name, withFilters(dirHref(d, asort), listFilters, lf), d})
		if d == root {
			break
		}
	}
	out := []crumb{{"Albums", listTop(asort, lf), ""}}
	for i := len(up) - 1; i >= 0; i-- {
		out = append(out, up[i])
	}
	return out
}

// renameAlbum sets a top-level album's display name (admins, as /admin/
// is; anyone without accounts), then goes back to Albums.
func (s *Server) renameAlbum(w http.ResponseWriter, r *http.Request) {
	r.Body = http.MaxBytesReader(w, r.Body, 16<<10)
	if err := r.ParseForm(); err != nil {
		http.Error(w, "could not read the form", http.StatusBadRequest)
		return
	}
	album, name := r.PostFormValue("album"), r.PostFormValue("name")
	ok, err := s.cat.Store.SetAlbumName(album, name)
	switch {
	case err != nil:
		http.Error(w, err.Error(), http.StatusBadRequest)
		return
	case !ok:
		http.Error(w, "no such album: "+album, http.StatusNotFound)
		return
	}
	log.Printf("%s named album %s %q", rater(r), album, strings.Join(strings.Fields(name), " "))
	back := "/albums"
	if v := r.PostFormValue("asort"); slices.Contains(albumSorts, v) && v != albumSorts[0] {
		back += "?asort=" + v
	}
	http.Redirect(w, r, back, http.StatusSeeOther)
}
