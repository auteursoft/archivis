package web

import (
	"bufio"
	"errors"
	"fmt"
	"io"
	"log"
	"net"
	"net/http"
	"net/url"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"time"

	"github.com/auteursoft/archivis/internal/indexer"
	"github.com/auteursoft/archivis/internal/store"
)

// Storage: the collections (the folders indexed) and the locations
// flagged files are moved to, for admins (anyone the server admits,
// without accounts). Changing a path decides what is indexed and served,
// or where files are moved: without accounts, only a request from this
// machine, to localhost, or past the --auth password, may (mayChangePaths).

// indexRun is the last Index now: archivis index --only DIR, run by the
// server in the background.
type indexRun struct {
	Dir            string
	Started, Ended time.Time
	Running        bool
	Err            string // how it ended, if not well
	log            string // the file its output went to
}

type collectionRow struct {
	Path, Name string
	Photos     int
	Problem    string // why it can't be indexed now ("" if it can)
}

type locationRow struct {
	ID             int64
	Dir            string
	Current        bool
	Photos         int
	Held           int    // deleted photos' files and unfinished moves still there (store.HeldUnder)
	Problem        string // the current one's, if nothing can be moved to it
	SystemDisk     bool
	Added, Retired int64
}

type locationKind struct {
	Kind, Title, Set string // "cold" | "delete"; its name; the archivis flags command
	Current          *locationRow
	Past             []locationRow
}

type storageData struct {
	Collections  []collectionRow
	NamedFolders []string // the folders the last full index run was given
	Kinds        []locationKind
	Run          *indexRun
	Log          []string // the last lines of its output
	CanChange    bool     // this request may change paths
	CanIndex     bool     // Index now is available
	Done         string   // what was just done (a code the page words)
	N            int64
	What, From   string
	Relocate     *indexer.RelocatePlan // a relocation to confirm
	Problem      string                // why it can't go ahead as it is
	Force        bool                  // it can, if forced
}

// mayChangePaths reports whether the request may change the collections
// or the locations: with accounts, an admin's may (the /admin/ rule has
// checked); without, one past the --auth password, or from this machine,
// asked as localhost.
func (s *Server) mayChangePaths(r *http.Request) bool {
	if on, err := s.accountsOn(); err == nil && on {
		return true
	}
	return s.Auth != "" || fromThisMachine(r)
}

// fromThisMachine reports whether the request came from this machine, and
// not through a proxy (which would make every request look local), for a
// server asked by this machine's own name (localName): a page of another
// site, its name made to resolve here, reaches the server from this machine
// through a visitor's browser, but under that site's name.
func fromThisMachine(r *http.Request) bool {
	for _, h := range []string{"X-Forwarded-For", "Forwarded", "X-Real-IP"} {
		if r.Header.Get(h) != "" {
			return false
		}
	}
	host, _, err := net.SplitHostPort(r.RemoteAddr)
	if err != nil {
		return false
	}
	ip := net.ParseIP(host)
	return ip != nil && ip.IsLoopback() && localName(r.Host)
}

// localName reports whether a request's Host (with or without a port)
// names only this machine: localhost, or a loopback address.
func localName(host string) bool {
	if h, _, err := net.SplitHostPort(host); err == nil {
		host = h
	}
	host = strings.TrimSuffix(strings.TrimPrefix(host, "["), "]") // an IPv6 address without a port
	if strings.EqualFold(host, "localhost") {
		return true
	}
	ip := net.ParseIP(host)
	return ip != nil && ip.IsLoopback()
}

func (s *Server) handleStorage(w http.ResponseWriter, r *http.Request) {
	q := r.URL.Query()
	d := &storageData{Done: q.Get("done"), What: q.Get("what"), From: q.Get("from")}
	d.N, _ = strconv.ParseInt(q.Get("n"), 10, 64)
	s.renderStorage(w, r, d, http.StatusOK)
}

func (s *Server) renderStorage(w http.ResponseWriter, r *http.Request, d *storageData, status int) {
	st := s.cat.Store
	var errs pageErrs
	d.CanChange = s.mayChangePaths(r)
	d.CanIndex = s.IndexCommand != nil
	roots, err := st.Roots()
	errs.note("collections", err)
	names, err := st.AlbumNames()
	errs.note("album names", err)
	for _, root := range roots {
		c := collectionRow{Path: root, Name: names[root], Problem: indexer.FolderProblem(root)}
		c.Photos, err = st.CountUnder(root)
		errs.note("photo counts", err)
		d.Collections = append(d.Collections, c)
	}
	if v := st.GetMeta(store.MetaIndexNamedFolders); v != "" {
		d.NamedFolders = strings.Split(v, "\n")
	}
	for _, k := range []struct {
		flag             int
		kind, title, set string
	}{{store.FlagSlow, "cold", "Slow storage", "set-cold"}, {store.FlagDelete, "delete", "Delete location", "set-delete"}} {
		lk := locationKind{Kind: k.kind, Title: k.title, Set: k.set}
		ls, err := st.StorageLocations(k.flag)
		errs.note("locations", err)
		for _, l := range ls {
			row := locationRow{ID: l.ID, Dir: l.Dir, Current: l.Current, SystemDisk: l.SystemDisk, Added: l.AddedAt, Retired: l.RetiredAt}
			row.Photos, err = st.CountUnder(l.Dir)
			errs.note("photo counts", err)
			row.Held, err = st.HeldUnder(l.Dir)
			errs.note("deleted photos' files", err)
			if l.Current {
				if err := indexer.FlagDirProblem(st, l.FlagLocation); err != nil {
					row.Problem = err.Error()
				}
				lk.Current = &row
			} else {
				lk.Past = append(lk.Past, row)
			}
		}
		d.Kinds = append(d.Kinds, lk)
	}
	s.imu.Lock()
	if s.indexRun != nil {
		run := *s.indexRun
		d.Run = &run
	}
	s.imu.Unlock()
	if d.Run != nil {
		d.Log = tailLines(d.Run.log, 20)
	}
	w.Header().Set("Cache-Control", "no-store")
	s.renderStatus(w, r, "storage", &page{Title: "Storage", Nav: "storage", Error: errs.String(), Data: d}, status)
}

// storageRefused answers a change this request may not make.
func (s *Server) storageRefused(w http.ResponseWriter, r *http.Request) bool {
	if s.mayChangePaths(r) {
		return false
	}
	log.Printf("refused a change to the collections or locations from %s (not this machine at localhost, no --auth)", r.RemoteAddr)
	s.renderStorage(w, r, &storageData{}, http.StatusForbidden)
	return true
}

// storageFail shows the page again with what went wrong.
func (s *Server) storageFail(w http.ResponseWriter, r *http.Request, d *storageData, err error) {
	if d == nil {
		d = &storageData{}
	}
	d.Problem = err.Error()
	s.renderStorage(w, r, d, http.StatusBadRequest)
}

// storageDone goes back to the page, saying what was done.
func storageDone(w http.ResponseWriter, r *http.Request, done string, n int64, what, from string) {
	v := url.Values{"done": {done}}
	if n != 0 {
		v.Set("n", strconv.FormatInt(n, 10))
	}
	if what != "" {
		v.Set("what", what)
	}
	if from != "" {
		v.Set("from", from)
	}
	http.Redirect(w, r, "/admin/storage?"+v.Encode(), http.StatusSeeOther)
}

func storageForm(w http.ResponseWriter, r *http.Request) error {
	r.Body = http.MaxBytesReader(w, r.Body, 16<<10)
	return r.ParseForm()
}

// lockIndex takes the index lock for a change to paths, which an index run
// (reading and recording the same paths) must not be under way for.
func (s *Server) lockIndex() (func(), error) {
	unlock, err := indexer.LockIndex(s.cat.Layout.Dir)
	if errors.Is(err, indexer.ErrIndexRunning) {
		return nil, fmt.Errorf("%w: try again when it has finished", err)
	}
	return unlock, err
}

// isCollection is dir, if it is one of the collections.
func (s *Server) isCollection(dir string) (string, bool) {
	roots, err := s.cat.Store.Roots()
	if err != nil {
		return "", false
	}
	for _, root := range roots {
		if root == dir {
			return root, true
		}
	}
	return "", false
}

func (s *Server) addCollection(w http.ResponseWriter, r *http.Request) {
	if s.storageRefused(w, r) {
		return
	}
	if err := storageForm(w, r); err != nil {
		s.storageFail(w, r, nil, err)
		return
	}
	// not while a location is being set, which holds this lock: each is
	// checked against the other, and both would pass with one inside the
	// other
	unlock, err := s.lockIndex()
	if err != nil {
		s.storageFail(w, r, nil, err)
		return
	}
	p, err := indexer.AddCollection(s.cat.Store, r.PostFormValue("dir"), s.cat.Layout.Dir, true)
	unlock()
	if err != nil {
		s.storageFail(w, r, nil, err)
		return
	}
	log.Printf("%s added the collection %s", rater(r), p)
	storageDone(w, r, "added", 0, p, "")
}

func (s *Server) nameCollection(w http.ResponseWriter, r *http.Request) {
	if s.storageRefused(w, r) {
		return
	}
	if err := storageForm(w, r); err != nil {
		s.storageFail(w, r, nil, err)
		return
	}
	dir, ok := s.isCollection(r.PostFormValue("dir"))
	if !ok {
		s.storageFail(w, r, nil, fmt.Errorf("%s is not a collection", r.PostFormValue("dir")))
		return
	}
	// the collection was found above, and may have been relocated or
	// removed since (those wait for the index lock; a name does not):
	// then nothing was named, and the page says so
	named, err := s.cat.Store.SetAlbumName(dir, r.PostFormValue("name"))
	if err == nil && !named {
		err = fmt.Errorf("%s is no longer a collection (it was moved or removed just now): nothing was named", dir)
	}
	if err != nil {
		s.storageFail(w, r, nil, err)
		return
	}
	storageDone(w, r, "named", 0, dir, "")
}

func (s *Server) removeCollection(w http.ResponseWriter, r *http.Request) {
	if s.storageRefused(w, r) {
		return
	}
	if err := storageForm(w, r); err != nil {
		s.storageFail(w, r, nil, err)
		return
	}
	dir, ok := s.isCollection(r.PostFormValue("dir"))
	if !ok {
		s.storageFail(w, r, nil, fmt.Errorf("%s is not a collection", r.PostFormValue("dir")))
		return
	}
	// not under an index run, which records its collections as it ends
	// and would record this one again
	unlock, err := s.lockIndex()
	if err != nil {
		s.storageFail(w, r, nil, err)
		return
	}
	defer unlock()
	// the collection was found above, before the wait for the lock: it
	// may have been relocated or removed since. Then nothing was removed
	// (relocated, it is still indexed where it is), and the page says so
	removed, err := s.cat.Store.RemoveRoot(dir)
	if err == nil && !removed {
		err = fmt.Errorf("%s is no longer a collection (it was moved or removed just now): nothing was changed", dir)
	}
	if err != nil {
		s.storageFail(w, r, nil, err)
		return
	}
	log.Printf("%s stopped indexing the collection %s", rater(r), dir)
	storageDone(w, r, "removed", 0, dir, "")
}

// relocateCollection checks moving a collection and, once confirmed,
// re-points it and its photos.
func (s *Server) relocateCollection(w http.ResponseWriter, r *http.Request) {
	if s.storageRefused(w, r) {
		return
	}
	if err := storageForm(w, r); err != nil {
		s.storageFail(w, r, nil, err)
		return
	}
	dir, ok := s.isCollection(r.PostFormValue("dir"))
	if !ok {
		s.storageFail(w, r, nil, fmt.Errorf("%s is not a collection", r.PostFormValue("dir")))
		return
	}
	plan, err := indexer.PlanRelocation(s.cat.Store, dir, r.PostFormValue("to"), s.cat.Layout.Dir)
	if err != nil {
		s.storageFail(w, r, nil, err)
		return
	}
	force := r.PostFormValue("force") == "1"
	if r.PostFormValue("confirm") != "1" || plan.Problem(force) != nil {
		d := &storageData{Relocate: &plan}
		if err := plan.Problem(force); err != nil {
			d.Problem = err.Error()
			d.Force = plan.Taken == 0 // only a short sample can be overridden
		}
		s.renderStorage(w, r, d, http.StatusOK)
		return
	}
	unlock, err := s.lockIndex()
	if err != nil {
		s.storageFail(w, r, nil, err)
		return
	}
	n, err := indexer.RelocateCollection(s.cat.Store, plan.Old, plan.New, s.cat.Layout.Dir, force)
	unlock()
	if err != nil {
		s.storageFail(w, r, nil, err)
		return
	}
	log.Printf("%s relocated the collection %s to %s (%d photos)", rater(r), plan.Old, plan.New, n)
	s.regroupInBackground(true) // the folders changed
	storageDone(w, r, "relocated", n, plan.New, plan.Old)
}

// setLocation sets a kind's location (see indexer.SetStorage).
func (s *Server) setLocation(w http.ResponseWriter, r *http.Request) {
	if s.storageRefused(w, r) {
		return
	}
	if err := storageForm(w, r); err != nil {
		s.storageFail(w, r, nil, err)
		return
	}
	flag := map[string]int{"cold": store.FlagSlow, "delete": store.FlagDelete}[r.PostFormValue("kind")]
	if flag == 0 {
		s.storageFail(w, r, nil, errors.New("no such location"))
		return
	}
	unlock, err := s.lockIndex()
	if err != nil {
		s.storageFail(w, r, nil, err)
		return
	}
	c, err := indexer.SetStorage(s.cat.Store, flag, r.PostFormValue("dir"), r.PostFormValue("system") == "1")
	unlock()
	if err != nil {
		s.storageFail(w, r, nil, err)
		return
	}
	kind := r.PostFormValue("kind")
	switch {
	case c.Relocated:
		log.Printf("%s re-pointed the %s location %s to %s (%d photos)", rater(r), kind, c.From, c.Dir, c.Photos)
		s.regroupInBackground(true)
		storageDone(w, r, kind+"-relocated", c.Photos, c.Dir, c.From)
	case c.Previous != "":
		log.Printf("%s set the %s location to %s (%s stays known)", rater(r), kind, c.Dir, c.Previous)
		storageDone(w, r, kind+"-switched", 0, c.Dir, c.Previous)
	default:
		log.Printf("%s set the %s location to %s", rater(r), kind, c.Dir)
		storageDone(w, r, kind+"-set", 0, c.Dir, "")
	}
}

func (s *Server) forgetLocation(w http.ResponseWriter, r *http.Request) {
	if s.storageRefused(w, r) {
		return
	}
	if err := storageForm(w, r); err != nil {
		s.storageFail(w, r, nil, err)
		return
	}
	// not under an index or flag-move run, which reads the locations
	// once and keeps to what it read, as the command line's forget waits
	unlock, err := s.lockIndex()
	if err != nil {
		s.storageFail(w, r, nil, err)
		return
	}
	defer unlock()
	id, _ := strconv.ParseInt(r.PostFormValue("id"), 10, 64)
	l, err := s.cat.Store.StorageLocation(id)
	if err == nil && l == nil {
		err = errors.New("no such location")
	}
	if err == nil {
		err = s.cat.Store.ForgetStorageLocation(id)
	}
	if err != nil {
		s.storageFail(w, r, nil, err)
		return
	}
	storageDone(w, r, "forgot", 0, l.Dir, "")
}

// indexNow starts indexing one collection in the background (one run at a
// time; an index run already under way makes it stop at once, with that
// said in its log).
func (s *Server) indexNow(w http.ResponseWriter, r *http.Request) {
	if s.storageRefused(w, r) {
		return
	}
	if s.IndexCommand == nil {
		s.storageFail(w, r, nil, errors.New("this server can't start an index run: run archivis index on it"))
		return
	}
	if err := storageForm(w, r); err != nil {
		s.storageFail(w, r, nil, err)
		return
	}
	dir, ok := s.isCollection(r.PostFormValue("dir"))
	if !ok {
		s.storageFail(w, r, nil, fmt.Errorf("%s is not a collection", r.PostFormValue("dir")))
		return
	}
	if err := s.startIndex(dir); err != nil {
		s.storageFail(w, r, nil, err)
		return
	}
	log.Printf("%s started indexing %s", rater(r), dir)
	storageDone(w, r, "indexing", 0, dir, "")
}

func (s *Server) startIndex(dir string) error {
	s.imu.Lock()
	defer s.imu.Unlock()
	if s.indexRun != nil && s.indexRun.Running {
		return fmt.Errorf("%s is being indexed: wait for it to finish", s.indexRun.Dir)
	}
	logs := filepath.Join(s.cat.Layout.Dir, "logs")
	if err := os.MkdirAll(logs, 0o755); err != nil {
		return err
	}
	logFile := filepath.Join(logs, "index-now.log")
	f, err := os.Create(logFile)
	if err != nil {
		return err
	}
	cmd := s.IndexCommand(dir)
	cmd.Stdout, cmd.Stderr = f, f
	if err := cmd.Start(); err != nil {
		f.Close()
		return fmt.Errorf("starting archivis index: %w", err)
	}
	run := &indexRun{Dir: dir, Started: time.Now(), Running: true, log: logFile}
	s.indexRun = run
	// waiting for the run is not background work (shutting down does not
	// wait for it); loading what it catalogued is, so it never runs once
	// shutting down has begun and the catalogue may be closing
	go func() {
		err := cmd.Wait()
		f.Close()
		ended := time.Now()
		finish := func() {
			s.imu.Lock()
			run.Running, run.Ended = false, ended
			if err != nil {
				run.Err = err.Error()
			}
			s.imu.Unlock()
		}
		// what it catalogued, into search and the pages, before the run
		// shows as finished
		if !s.goBackground(func() {
			s.indexLoads.Add(1)
			if err := s.cat.Refresh(); err != nil {
				log.Printf("loading what the index run catalogued: %v", err)
			}
			s.regroup(true)
			finish()
		}) {
			finish()
		}
	}()
	return nil
}

// tailLines is the last n lines of a file (progress lines rewritten with
// carriage returns count as one: the last).
func tailLines(path string, n int) []string {
	f, err := os.Open(path)
	if err != nil {
		return nil
	}
	defer f.Close()
	if fi, err := f.Stat(); err == nil && fi.Size() > 64<<10 {
		f.Seek(fi.Size()-64<<10, io.SeekStart)
	}
	var lines []string
	sc := bufio.NewScanner(f)
	sc.Buffer(make([]byte, 0, 64<<10), 1<<20)
	for sc.Scan() {
		line := sc.Text()
		if i := strings.LastIndexByte(strings.TrimRight(line, "\r"), '\r'); i >= 0 {
			line = line[i+1:]
		}
		lines = append(lines, strings.TrimRight(line, "\r"))
		if len(lines) > n {
			lines = lines[1:]
		}
	}
	return lines
}

// IndexCommandFor makes the command Index now runs for a collection: the
// program exe's index --only DIR, with the global options given. What it
// catalogues (--exclude, --min-bytes) it takes from the last index run
// without --only, which recorded it.
func IndexCommandFor(exe string, global []string) func(dir string) *exec.Cmd {
	return func(dir string) *exec.Cmd {
		args := append([]string{"index", "--only", dir}, global...)
		return exec.Command(exe, args...)
	}
}
