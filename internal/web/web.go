// Package web serves the archivis browser UI.
package web

import (
	"bytes"
	"cmp"
	"context"
	"crypto/rand"
	"database/sql"
	"embed"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"html/template"
	"io"
	"io/fs"
	"log"
	"math"
	"mime"
	"net/http"
	"net/url"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"slices"
	"sort"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/auteursoft/archivis/internal/auth"
	"github.com/auteursoft/archivis/internal/catalog"
	"github.com/auteursoft/archivis/internal/imageio"
	"github.com/auteursoft/archivis/internal/indexer"
	"github.com/auteursoft/archivis/internal/ml"
	"github.com/auteursoft/archivis/internal/quality"
	"github.com/auteursoft/archivis/internal/store"
)

//go:embed templates/*.html
var templateFS embed.FS

//go:embed static
var staticFS embed.FS

// Server is the HTTP UI.
type Server struct {
	cat  *catalog.Catalog
	Auth string // "user:password" for basic auth until the first account exists; empty = none
	// OnStart, if set, runs once in the background when ListenAndServe
	// starts, after the startup regroup (so the folders, and the Photos
	// libraries they list, are current), as part of its background work:
	// its context ends, and it is waited for, before ListenAndServe returns.
	OnStart func(ctx context.Context)
	// IndexCommand, if set, makes the command that indexes one collection
	// (archivis index --only DIR, with the server's own options): the
	// Storage page's Index now.
	IndexCommand func(dir string) *exec.Cmd

	imu        sync.Mutex
	indexRun   *indexRun    // the last Index now
	indexLoads atomic.Int64 // what Index now runs catalogued, loaded (for tests)

	matchMu sync.Mutex // one match from the People page at a time (matchFaces)

	mmu             sync.Mutex
	modelJob        *modelJob                   // the last model job (Models page)
	feedbackChecked *feedbackChecked            // the last check of the aesthetic feedback (the general taste's)
	profileChecked  map[string]*feedbackChecked // and of each profile's, by profile

	hasUsers           atomic.Bool
	ipLimit, nameLimit *auth.Limiter

	tmpl map[string]*template.Template

	qmu     sync.Mutex
	queries map[string]*queryEntry

	dmu        sync.Mutex
	discovered []catalog.Cluster
	discAt     time.Time

	ymu      sync.Mutex
	years    []int // years with dated photos, for the year pickers
	yearsSeq int64 // catalogue change number years was read at
	yearsAt  time.Time

	regrouping  atomic.Bool
	lastRegroup atomic.Int64                    // unix time the last regroup started
	background  sync.WaitGroup                  // background work in flight (waited for on shutdown, and by tests)
	ctx         atomic.Pointer[context.Context] // the serving lifetime (nil: not serving, as in tests)
	// bgMu guards closing: once shutting down, no background work starts
	// (goBackground), so none can use the catalogue after it closes
	bgMu    sync.Mutex
	closing bool
}

// goBackground runs fn as background work, which shutting down waits for,
// unless shutting down has begun (false: fn does not run).
func (s *Server) goBackground(fn func()) bool {
	s.bgMu.Lock()
	defer s.bgMu.Unlock()
	if s.closing {
		return false
	}
	s.background.Add(1)
	go func() {
		defer s.background.Done()
		fn()
	}()
	return true
}

// stopBackground takes no more background work and waits for what is in
// flight: after it, nothing of the server's uses the catalogue.
func (s *Server) stopBackground() {
	s.bgMu.Lock()
	s.closing = true
	s.bgMu.Unlock()
	s.background.Wait()
}

type queryEntry struct {
	q  *catalog.QueryResult
	at time.Time
}

func New(c *catalog.Catalog) *Server {
	s := &Server{cat: c, queries: map[string]*queryEntry{}, tmpl: map[string]*template.Template{},
		// failed sign-ins allowed per 15 minutes, per address and per name
		ipLimit: auth.NewLimiter(20, 15*time.Minute), nameLimit: auth.NewLimiter(10, 15*time.Minute)}
	base := template.Must(template.New("base").Funcs(funcs).ParseFS(templateFS, "templates/layout.html"))
	pages, _ := fs.Glob(templateFS, "templates/*.html")
	for _, p := range pages {
		name := strings.TrimSuffix(filepath.Base(p), ".html")
		if name == "layout" {
			continue
		}
		s.tmpl[name] = template.Must(template.Must(base.Clone()).ParseFS(templateFS, p))
	}
	return s
}

// Handler returns the routed HTTP handler.
func (s *Server) Handler() http.Handler {
	mux := http.NewServeMux()
	st, _ := fs.Sub(staticFS, "static")
	mux.Handle("GET /static/", http.StripPrefix("/static/", http.FileServer(http.FS(st))))
	mux.HandleFunc("GET /{$}", s.handleBrowse)
	mux.HandleFunc("GET /albums", s.handleAlbums)
	mux.HandleFunc("GET /photo/{id}", s.handlePhoto)
	mux.HandleFunc("GET /face/{id}", s.handleFace)
	mux.HandleFunc("POST /query", s.handleQueryUpload)
	mux.HandleFunc("GET /query/{tok}", s.handleQuery)
	mux.HandleFunc("GET /query/{tok}/img", s.handleQueryImage)
	mux.HandleFunc("GET /query/{tok}/face/{i}", s.handleQueryImage)
	mux.HandleFunc("GET /people", s.handlePeople)
	mux.HandleFunc("GET /person/{id}", s.handlePerson)
	mux.HandleFunc("GET /discover", s.handleDiscover)
	mux.HandleFunc("GET /bursts", s.handleGroups(burstsPage))
	mux.HandleFunc("GET /duplicates", s.handleGroups(duplicatesPage))
	mux.HandleFunc("GET /guide", s.handleGuide)
	mux.HandleFunc("GET /t/{fp}", s.handleThumb)
	mux.HandleFunc("GET /f/{fp}/{ord}", s.handleFaceThumb)
	mux.HandleFunc("GET /preview/{id}", s.handlePreview)
	mux.HandleFunc("GET /original/{id}", s.handleOriginal)
	mux.HandleFunc("POST /api/assign", s.apiAssign)
	mux.HandleFunc("POST /api/unassign", s.apiUnassign)
	mux.HandleFunc("POST /api/person/{id}/rename", s.apiRename)
	mux.HandleFunc("POST /api/person/{id}/delete", s.apiDeletePerson)
	mux.HandleFunc("POST /api/match", s.apiMatch)
	mux.HandleFunc("POST /api/refresh", s.apiRefresh)
	mux.HandleFunc("POST /api/photo/{id}/aesthetic", s.apiAestheticFeedback)
	mux.HandleFunc("POST /api/star/{id}", s.apiStar)
	mux.HandleFunc("GET /api/stars", s.apiStars)
	mux.HandleFunc("POST /api/flag/{id}", s.apiFlag)
	mux.HandleFunc("GET /api/flags", s.apiFlags)
	mux.HandleFunc("GET /admin/flags", s.handleFlagReview)
	mux.HandleFunc("POST /admin/flags/accept", s.acceptFlags)
	mux.HandleFunc("POST /admin/flags/{action}", s.restoreFlag) // restore, unrestore
	mux.HandleFunc("GET /login", s.handleLogin)
	mux.HandleFunc("POST /login", s.handleLogin)
	mux.HandleFunc("POST /logout", s.handleLogout)
	mux.HandleFunc("GET /invite/{tok}", s.handleInvite)
	mux.HandleFunc("POST /invite/{tok}", s.handleInvite)
	mux.HandleFunc("GET /admin/users", s.handleUsers)
	mux.HandleFunc("POST /admin/invite", s.adminInvite)
	mux.HandleFunc("POST /admin/invite/revoke", s.adminRevokeInvite)
	mux.HandleFunc("POST /admin/users/{id}", s.adminUser)
	mux.HandleFunc("GET /admin/settings", s.handleSettings)
	mux.HandleFunc("POST /admin/settings", s.saveSettings)
	mux.HandleFunc("POST /admin/albums/name", s.renameAlbum)
	mux.HandleFunc("GET /sets", s.handleSets)
	mux.HandleFunc("POST /sets/new", s.newSet)
	mux.HandleFunc("POST /sets/add", s.addToChosenSet)
	mux.HandleFunc("GET /set/{id}", s.handleSet)
	mux.HandleFunc("POST /set/{id}/{action}", s.setChange)
	mux.HandleFunc("GET /admin/models", s.handleModels)
	mux.HandleFunc("POST /admin/models/{action}", s.modelsAction)
	mux.HandleFunc("GET /admin/storage", s.handleStorage)
	mux.HandleFunc("POST /admin/storage/collection/add", s.addCollection)
	mux.HandleFunc("POST /admin/storage/collection/name", s.nameCollection)
	mux.HandleFunc("POST /admin/storage/collection/remove", s.removeCollection)
	mux.HandleFunc("POST /admin/storage/collection/relocate", s.relocateCollection)
	mux.HandleFunc("POST /admin/storage/collection/index", s.indexNow)
	mux.HandleFunc("POST /admin/storage/location/set", s.setLocation)
	mux.HandleFunc("POST /admin/storage/location/forget", s.forgetLocation)
	var h http.Handler = mux
	h = s.authenticate(h)
	h = sameOrigin(h)
	return logRequests(securityHeaders(h))
}

// securityHeaders forbids framing (clickjacking the admin page) and MIME
// sniffing, and keeps full URLs out of Referer headers sent elsewhere.
func securityHeaders(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		h := w.Header()
		h.Set("X-Frame-Options", "DENY")
		h.Set("Content-Security-Policy", "frame-ancestors 'none'")
		h.Set("X-Content-Type-Options", "nosniff")
		h.Set("Referrer-Policy", "same-origin")
		next.ServeHTTP(w, r)
	})
}

// sameOrigin blocks cross-site request forgery: a state-changing request
// must come from archivis's own pages. Browsers send Sec-Fetch-Site (and
// Origin) on such requests, so a page on another site cannot delete people
// or relabel faces through a visitor's browser, even with Basic Auth
// credentials cached. API calls must also be JSON, which a cross-site HTML
// form cannot send. Requests without these headers (curl, scripts) are
// allowed: they do not carry a victim's browser credentials.
func sameOrigin(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.Method {
		case http.MethodGet, http.MethodHead, http.MethodOptions:
			next.ServeHTTP(w, r)
			return
		}
		if site := r.Header.Get("Sec-Fetch-Site"); site != "" && site != "same-origin" && site != "none" {
			http.Error(w, "cross-site request refused", http.StatusForbidden)
			return
		}
		if origin := r.Header.Get("Origin"); origin != "" && origin != "null" {
			u, err := url.Parse(origin)
			if err != nil || u.Host != r.Host {
				http.Error(w, "cross-origin request refused", http.StatusForbidden)
				return
			}
		} else if origin == "null" {
			http.Error(w, "cross-origin request refused", http.StatusForbidden)
			return
		}
		if strings.HasPrefix(r.URL.Path, "/api/") {
			ct := r.Header.Get("Content-Type")
			if mt, _, _ := mime.ParseMediaType(ct); mt != "application/json" {
				http.Error(w, "API requests must be JSON", http.StatusUnsupportedMediaType)
				return
			}
		}
		next.ServeHTTP(w, r)
	})
}

// startup is the background work ListenAndServe starts with: the groups and
// folders worked out if stale, then OnStart, then the folders again if it
// changed them (photos' sources pick album covers), at once rather than at
// the next periodic regroup. A regroup already under way (the ticker's, or
// a settings change's) may have read the sources before OnStart changed
// them; it leaves them stale, so startup waits for it, then regroups.
func (s *Server) startup(ctx context.Context) {
	s.regroup(false)
	if s.OnStart == nil {
		return
	}
	s.OnStart(ctx)
	for s.regrouping.Load() {
		select {
		case <-ctx.Done():
			return
		case <-time.After(200 * time.Millisecond):
		}
	}
	s.regroup(true) // past the rate limit the first run just set; only if stale
}

// ListenAndServe serves until the process exits, refreshing the in-memory
// indexes periodically so photos indexed meanwhile become searchable.
// The background work (refreshes, regroups) stops, and is waited for, before
// it returns, so the caller may close the catalogue.
func (s *Server) ListenAndServe(addr string) error {
	ctx, stop := context.WithCancel(context.Background())
	s.ctx.Store(&ctx)
	defer func() {
		stop() // a regroup in progress stops at its next step
		s.stopBackground()
	}()
	s.goBackground(func() { s.startup(ctx) })
	s.goBackground(func() {
		tick := time.NewTicker(time.Minute)
		defer tick.Stop()
		for {
			select {
			case <-ctx.Done():
				return
			case <-tick.C:
			}
			if err := s.cat.Refresh(); err != nil {
				log.Printf("refresh: %v", err)
			}
			s.expireQueries()
			s.regroupInBackground(false)
		}
	})
	srv := &http.Server{Addr: addr, Handler: s.Handler(), ReadHeaderTimeout: 10 * time.Second}
	return srv.ListenAndServe()
}

// logRequests logs each request (but not thumbnails and static files) with
// its status and time, and for a failed API call its error message, so the
// log shows whether, say, naming a face worked.
func logRequests(h http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		start := time.Now()
		rec := &statusRecorder{ResponseWriter: w, status: http.StatusOK, keep: strings.HasPrefix(r.URL.Path, "/api/")}
		h.ServeHTTP(rec, r)
		if !strings.HasPrefix(r.URL.Path, "/t/") && !strings.HasPrefix(r.URL.Path, "/f/") && !strings.HasPrefix(r.URL.Path, "/static/") {
			uri := r.URL.RequestURI()
			if strings.HasPrefix(r.URL.Path, "/invite/") {
				uri = "/invite/…" // the token signs someone up or resets a password
			}
			msg := ""
			if rec.status >= 400 && rec.body.Len() > 0 {
				msg = fmt.Sprintf(": %q", strings.TrimSpace(rec.body.String())) // quoted: one log line, whatever it says
			}
			log.Printf("%s %s %d %s%s", r.Method, uri, rec.status, time.Since(start).Round(time.Millisecond), msg)
		}
	})
}

// statusRecorder notes a response's status, and keeps the start of an API
// response's body for the log.
type statusRecorder struct {
	http.ResponseWriter
	status int
	wrote  bool // the status is sent; later WriteHeader calls change nothing
	keep   bool
	body   bytes.Buffer
}

func (s *statusRecorder) WriteHeader(code int) {
	// Record what the client gets: the first final status. Informational
	// 1xx responses do not commit one, except 101 (the connection switches
	// protocol, so it is the last status sent).
	if !s.wrote && (code >= 200 || code == http.StatusSwitchingProtocols) {
		s.status, s.wrote = code, true
	}
	s.ResponseWriter.WriteHeader(code)
}

// Unwrap lets http.ResponseController reach the real writer (flushing,
// deadlines).
func (s *statusRecorder) Unwrap() http.ResponseWriter { return s.ResponseWriter }

// ReadFrom keeps the real writer's fast path (sendfile) for files, such as
// originals, when the body is not being kept for the log.
func (s *statusRecorder) ReadFrom(r io.Reader) (int64, error) {
	if rf, ok := s.ResponseWriter.(io.ReaderFrom); ok && !s.keep {
		return rf.ReadFrom(r)
	}
	return io.Copy(struct{ io.Writer }{s}, r)
}

func (s *statusRecorder) Write(b []byte) (int, error) {
	s.wrote = true // writing a body sends the status (200 unless set)
	if s.keep && s.body.Len() < 300 {
		s.body.Write(b[:min(len(b), 300-s.body.Len())])
	}
	return s.ResponseWriter.Write(b)
}

// ---- template helpers ---------------------------------------------------

var funcs = template.FuncMap{
	// plural: plural 1 "photo" -> "1 photo", plural 3 "photo" -> "3 photos"
	"plural": func(n int, word string) string {
		if n == 1 {
			return "1 " + word
		}
		return fmt.Sprintf("%d %ss", n, word)
	},
	// seq: seq 1 3 -> [1 2 3]
	"seq": func(a, b int) []int {
		var out []int
		for i := a; i <= b; i++ {
			out = append(out, i)
		}
		return out
	},
	"filtersSet": filtersSet,
	"f0":         func(v float64) string { return fmt.Sprintf("%.0f", v) },
	"f1":         func(v float64) string { return fmt.Sprintf("%.1f", v) },
	"f2":         func(v float64) string { return fmt.Sprintf("%.2f", v) },
	"f3":         func(v float32) string { return fmt.Sprintf("%.3f", v) },
	"deref":      func(p *int) int { return *p },
	"stars": func(n int) string {
		return strings.Repeat("★", max(0, min(n, 5))) + strings.Repeat("☆", 5-max(0, min(n, 5)))
	},
	"pct": func(v float64) string { return fmt.Sprintf("%.0f%%", v*100) },
	"pct1": func(v float64) string {
		return fmt.Sprintf("%.1f%%", v*100)
	},
	"date": func(t int64) string {
		if t <= 0 {
			return ""
		}
		return time.Unix(t, 0).UTC().Format("2 Jan 2006 15:04")
	},
	"scoreClass":  scoreClass,
	"sortChoices": sortChoices,
	"warnings":    warnings,
	"badgeHelp":   badgeHelp,
	"unitClass": func(v float64) string {
		switch {
		case v >= 0.75:
			return "good"
		case v >= 0.45:
			return "ok"
		default:
			return "bad"
		}
	},
	"castLabel": quality.CastLabel,
	"base":      filepath.Base,
	"dir":       filepath.Dir,
	"shutter": func(t float64) string {
		if t <= 0 {
			return ""
		}
		if t >= 1 {
			return fmt.Sprintf("%gs", math.Round(t*10)/10)
		}
		return fmt.Sprintf("1/%.0fs", 1/t)
	},
	"pos":   func(v float64) string { return fmt.Sprintf("%.3f%%", v*100) },
	"add":   func(a, b int) int { return a + b },
	"sub":   func(a, b int) int { return a - b },
	"q":     func(v any) string { return template.URLQueryEscaper(v) },
	"json":  func(v any) template.JS { b, _ := json.Marshal(v); return template.JS(b) },
	"faceW": func(f store.Face) float64 { return f.X2 - f.X1 },
	"sub1":  func(a, b float64) float64 { return a - b },
	"pcount": func(p store.Photo) string {
		return fmt.Sprintf("%d×%d", p.Width, p.Height)
	},
}

type page struct {
	// SearchIn: the header searches within this page's photos (a set's),
	// SearchWhat says what they are; "": the whole catalogue (or an album)
	SearchIn, SearchWhat string
	Title                string
	Nav                  string
	Stats                store.Stats
	Filter               store.Filter
	Query                string
	Error                string
	Data                 any
	People               []store.Person
	Tags                 []store.Tag
	// the keywords files carry, most used first (for the filter form)
	Keywords []store.KeywordCount
	Params   map[string]string
	Years    []int // years with photos, for the filter form's year pickers
	// the aesthetic profiles, for the filter form's Sort menu
	Profiles []store.Profile

	User    *store.User // signed in; nil without accounts
	CanEdit bool        // may change labels, rate and download originals
	Admin   bool        // may manage accounts
	Bare    bool        // sign-in pages: no navigation or catalogue figures
}

// who fills in the signed-in account and what it may do.
func (p *page) who(r *http.Request) {
	p.User = userFrom(r)
	p.CanEdit = p.User == nil || store.RoleAtLeast(p.User.Role, store.RoleEditor)
	p.Admin = p.User != nil && p.User.Role == store.RoleAdmin
}

func (s *Server) render(w http.ResponseWriter, r *http.Request, name string, p *page) {
	s.renderStatus(w, r, name, p, http.StatusOK)
}

func (s *Server) renderStatus(w http.ResponseWriter, r *http.Request, name string, p *page, status int) {
	p.who(r)
	if !p.Bare {
		p.Stats, _ = s.cat.Store.Stats()
	}
	t, ok := s.tmpl[name]
	if !ok {
		http.Error(w, "no template "+name, 500)
		return
	}
	// Render to a buffer so a template error is a 500, not a truncated 200.
	var buf bytes.Buffer
	if err := t.ExecuteTemplate(&buf, "layout", p); err != nil {
		log.Printf("template %s: %v", name, err)
		http.Error(w, "could not render this page: "+err.Error(), 500)
		return
	}
	w.Header().Set("Content-Type", "text/html; charset=utf-8")
	w.WriteHeader(status)
	buf.WriteTo(w)
}

// notFound renders a friendly 404 page.
func (s *Server) notFound(w http.ResponseWriter, r *http.Request, msg string) {
	s.renderStatus(w, r, "notfound", &page{Title: "Not found", Data: msg}, http.StatusNotFound)
}

func idParam(r *http.Request, name string) (int64, bool) {
	v, err := strconv.ParseInt(r.PathValue(name), 10, 64)
	return v, err == nil && v > 0
}

// fval reads a numeric query parameter; anything non-finite ("NaN",
// "Inf") counts as absent, since NaN would make every comparison false.
func fval(r *http.Request, k string) float64 {
	v, err := strconv.ParseFloat(r.URL.Query().Get(k), 64)
	if err != nil || math.IsNaN(v) || math.IsInf(v, 0) {
		return 0
	}
	return v
}

func parseFilter(r *http.Request) store.Filter {
	q := r.URL.Query()
	f := store.Filter{
		MinOverall:    fval(r, "min_overall"),
		MinFocus:      fval(r, "min_focus"),
		MinExposure:   fval(r, "min_exposure"),
		MinAesthetic:  fval(r, "min_aesthetic"),
		MaxCast:       fval(r, "max_cast"),
		MaxBlockiness: fval(r, "max_jpeg"),
		Camera:        q.Get("camera"),
		Lens:          q.Get("lens"),
		PathContains:  q.Get("path"),
		Tag:           q.Get("tag"),
		Keyword:       strings.TrimSpace(q.Get("keyword")),
		Words:         strings.TrimSpace(q.Get("words")),
		Faces:         q.Get("faces"),
		Mono:          q.Get("mono"),
		Sort:          q.Get("sort"),
		Limit:         120,
	}
	f.YearFrom, f.YearTo = yearRange(q)
	f.Source = sourceFilter(q.Get("source"))
	if c := q.Get("copies"); c == "one" || c == "many" {
		f.Copies = c
	}
	if q.Get("starred") == "1" {
		f.Starred, f.StarredBy = true, starUser(r)
	}
	switch v := q.Get("flag"); v {
	case "any", "none", "keep", "slow", "delete":
		f.Flag, f.FlagBy = v, starUser(r)
	}
	f.PersonID, _ = strconv.ParseInt(q.Get("person"), 10, 64)
	pg, _ := strconv.Atoi(q.Get("page"))
	if pg > 0 {
		f.Offset = min(pg, maxPage) * f.Limit // bounded: no overflow, no huge result buffers
	}
	return f
}

// sourceFilter maps the form's source choice to the filter's: memes and
// screenshots are left out unless asked for ("all", or "memes").
func sourceFilter(v string) string {
	switch v {
	case "all":
		return ""
	case "camera", "saved", "memes":
		return v
	}
	return "photos"
}

// maxPage bounds paging (120 photos a page): far beyond what anyone pages
// through, and it keeps a text search's candidate list bounded.
const maxPage = 1000

// ---- pages --------------------------------------------------------------

// pageErrs collects failures of parts of a page, so a failed lookup is
// shown as an error rather than looking like "nothing found".
type pageErrs []string

func (e *pageErrs) note(what string, err error) {
	if err != nil {
		*e = append(*e, what+": "+err.Error())
	}
}

func (e pageErrs) String() string {
	if len(e) == 0 {
		return ""
	}
	return "Part of this page could not be loaded — " + strings.Join(e, "; ")
}

type browseData struct {
	AddTo    *addToSet // the form adding these photos to a set
	Notice   string    // what that form just did (done=…)
	Photos   []catalog.PhotoHit
	Total    int
	Page     int
	HasMore  bool
	Searched bool
	Stacked  bool // near-identical burst frames show as one card
	NoMemes  bool // memes and screenshots are left out (the default)
	// Prev and Next are the pager links, with every filter kept. They are
	// built here: a query string put into the template as text would be
	// escaped into a single parameter, and the filters lost.
	Prev, Next template.URL
}

// advancedFilters are the filter form's fields under Advanced: every one
// but Sort. Years is one filter with two fields.
var advancedFilters = []string{"min_overall", "min_focus", "min_exposure", "max_cast", "max_jpeg", "min_aesthetic", "faces", "person",
	"tag", "starred", "flag", "mono", "copies", "camera", "path", "words", "keyword"}

// filtersSet counts the filters the form shows as set (p: its values, as
// filterForm made them), for Advanced to open by itself and say so: a
// filter at work is never hidden. Sort is not one. Source counts when it
// is not what the page shows anyway (source_default: a set shows memes and
// screenshots too, and says so).
func filtersSet(p map[string]string) int {
	n := 0
	for _, name := range advancedFilters {
		if strings.TrimSpace(p[name]) != "" {
			n++
		}
	}
	if strings.TrimSpace(p["year_from"]) != "" || strings.TrimSpace(p["year_to"]) != "" {
		n++
	}
	// a source the form does not offer is read as its first choice, as the
	// filter reads it (sourceFilter)
	source := p["source"]
	switch source {
	case "all", "camera", "saved", "memes":
	default:
		source = ""
	}
	if source != p["source_default"] {
		n++
	}
	return n
}

// filterForm fills in what the shared filter form shows: the request's
// values and the people and categories to choose from.
// yearRange reads the year range: year_from and year_to (either may be
// missing; a reversed pair is swapped), or the older single year=N.
func yearRange(q url.Values) (from, to int) {
	year := func(k string) int {
		y, err := strconv.Atoi(q.Get(k))
		if err != nil || y < 1800 || y > 3000 {
			return 0
		}
		return y
	}
	from, to = year("year_from"), year("year_to")
	if from == 0 && to == 0 {
		if y := year("year"); y != 0 {
			return y, y
		}
	}
	if from != 0 && to != 0 && from > to {
		from, to = to, from
	}
	return from, to
}

// filterForm fills in what the shared filter form shows: the request's
// values, where the form submits (action), and the people, categories and
// years to choose from.
func (s *Server) filterForm(r *http.Request, p *page, action string) {
	if p.Params == nil {
		p.Params = map[string]string{}
	}
	for k, v := range r.URL.Query() {
		if len(v) > 0 {
			p.Params[k] = v[0]
		}
	}
	p.Params["action"] = action
	// show an old single year=N link in the range pickers
	from, to := yearRange(r.URL.Query())
	p.Params["year_from"], p.Params["year_to"] = "", ""
	if from != 0 {
		p.Params["year_from"] = strconv.Itoa(from)
	}
	if to != 0 {
		p.Params["year_to"] = strconv.Itoa(to)
	}
	p.People, _ = s.cat.Store.People()
	p.Tags, _ = s.cat.Store.TagCounts()
	p.Keywords, _ = s.cat.Store.KeywordCounts(200)
	p.Years = s.yearList()
	p.Profiles, _ = s.cat.Store.Profiles()
}

// yearList is the list of years with photos, re-read when photos have
// changed, or a minute on (deleting photos, as prune does, leaves seq as
// it was; reading the list costs one row per year).
func (s *Server) yearList() []int {
	s.ymu.Lock()
	defer s.ymu.Unlock()
	seq := s.cat.Store.MaxSeq()
	if s.years == nil || seq != s.yearsSeq || time.Since(s.yearsAt) > time.Minute {
		ys, err := s.cat.Store.Years()
		if err != nil {
			log.Printf("years: %v", err)
			return s.years
		}
		s.years, s.yearsSeq, s.yearsAt = ys, seq, time.Now()
	}
	return s.years
}

// pageLink is a pager link to page n of path with every other query value
// kept. Built here: a query string put into a template as text would be
// escaped into a single parameter, and the filters lost.
func pageLink(r *http.Request, path string, n int) template.URL {
	qs := r.URL.Query()
	qs.Del("done") // what a form just did is said once, not on the next page too
	qs.Set("page", strconv.Itoa(n))
	return template.URL(path + "?" + qs.Encode()) // Encode escapes every key and value
}

func (s *Server) handleBrowse(w http.ResponseWriter, r *http.Request) {
	f := parseFilter(r)
	text := strings.TrimSpace(r.URL.Query().Get("q"))
	p := &page{Title: "Photos", Nav: "browse", Filter: f, Query: text}
	if f.Starred {
		p.Title, p.Nav = "Starred photos", "starred"
	} else if f.Flag != "" && f.Flag != "none" {
		p.Title, p.Nav = "Flagged photos", "flagged"
	}
	s.filterForm(r, p, "/")
	if f.Starred {
		p.Params["reset"] = "/?starred=1" // Reset clears the other filters: the Starred page stays the Starred page
	}
	p.Data = s.browse(r, p, f, text, "/", -1)
	s.render(w, r, "browse", p)
}

// browse fills in a page of photos matching f (and the text search, if
// any), with stacking as set, for the Photos page and album pages at path.
// total, if not -1, is the photos matching f, known without counting.
func (s *Server) browse(r *http.Request, p *page, f store.Filter, text, path string, total int) *browseData {
	d := &browseData{Page: f.Offset / f.Limit, NoMemes: f.Source == "photos", Notice: r.URL.Query().Get("done")}
	pageURL := func(n int) template.URL { return pageLink(r, path, n) }
	// a set is photos picked one by one: each shows, stacked or not
	stacking := s.cat.Store.GetSettings().StackBursts && f.Set == 0
	defer func() { d.AddTo = s.addToSetForm(r, d) }()
	if text != "" {
		d.Searched = true
		// one hit past the page says whether another page follows
		want := f.Offset + f.Limit
		hits, err := s.searchStacked(text, f, want+1, stacking)
		if err != nil {
			p.Error = err.Error()
		} else {
			d.Photos, d.HasMore, err = searchPage(s.cat.Store, hits, f)
			if err != nil {
				p.Error = err.Error()
			}
			d.Total = len(d.Photos)
		}
	} else {
		f.Stacked = stacking
		d.Stacked = stacking
		f.SkipCount = total >= 0
		ps, n, more, err := s.cat.Store.BrowsePage(f)
		if err != nil {
			p.Error = err.Error()
		}
		for _, ph := range ps {
			hit := catalog.PhotoHit{Photo: ph}
			if stacking && ph.StackTop == ph.ID && ph.StackSize > 1 {
				hit.Stack = ph.StackSize
			}
			d.Photos = append(d.Photos, hit)
		}
		d.Total = n
		if total >= 0 {
			d.Total = total
		}
		d.HasMore = more
	}
	if d.Page > 0 {
		d.Prev = pageURL(d.Page - 1)
	}
	if d.HasMore {
		d.Next = pageURL(d.Page + 1)
	}
	return d
}

// searchPage cuts page f out of the best hits of a search, fetched one
// past the page (offset+limit+1, best first): the extra hit, if there is
// one, only says that another page follows.
// st is read only for a profile's sort (catalog.SortHits).
func searchPage(st *store.Store, hits []catalog.PhotoHit, f store.Filter) ([]catalog.PhotoHit, bool, error) {
	want := f.Offset + f.Limit
	more := len(hits) > want
	hits = hits[:min(len(hits), want)]
	// "Best match" (relevance) unless another order is chosen
	if err := catalog.SortHits(st, hits, f.Sort); err != nil {
		return nil, more, err
	}
	if f.Offset >= len(hits) {
		return nil, more, nil
	}
	return hits[f.Offset:], more, nil
}

// searchStacked returns the best n hits for a text search; with stacking,
// a stack of near-identical frames counts once (its best-matching frame,
// marked with the stack's size), widening the search to still fill n.
func (s *Server) searchStacked(text string, f store.Filter, n int, stacking bool) ([]catalog.PhotoHit, error) {
	if !stacking {
		return s.cat.SearchText(text, f, n)
	}
	e, err := s.cat.TextVector(text) // once, however many passes
	if err != nil {
		return nil, err
	}
	return catalog.SearchStacks(func(k int) ([]catalog.PhotoHit, error) { return s.cat.SearchVector(e, f, k) }, n)
}

type faceView struct {
	store.Face
	Photo  store.Photo
	Person string
	Score  float32
}

type photoData struct {
	Photo   store.Photo
	Faces   []faceView
	Tags    []store.Tag
	Similar []catalog.PhotoHit
	Copies  []catalog.PhotoHit // the other photos in its Duplicates set (identical, or highly similar shots of its scene)
	Stack   []catalog.PhotoHit // the other frames of its stack of near-identical burst frames
	Metrics []metricRow
	Cast    string
	// Feedback is this viewer's latest judgement of the aesthetic score,
	// for the profile their judgements are given for.
	Feedback *store.Feedback
	// Tastes, when the catalogue has aesthetic profiles: the general taste
	// and each profile, to choose which one a judgement is for
	Tastes []tasteChoice
	// Shown is the score a verdict would be about: the chosen taste's
	Shown sql.NullFloat64
	Slow  bool // its file is in slow storage (moved there on a flag)
	// what the file says about itself (nil: not read yet)
	File *store.FileMeta
	// SidecarsOn: names given here are written into sidecars; Sidecar:
	// what was written into this photo's (nil: nothing yet)
	SidecarsOn bool
	Sidecar    *store.SidecarWritten
	// its other copies (same content), and when its content was last
	// checked against the catalogue (0: never) and whether it matched
	CopyPaths []string
	LinkPaths []string // other names of its own file (links), catalogued as photos: no copies
	CheckedAt int64
	CheckedOK bool
	// CheckedEdges: only its size and edges were compared (it is catalogued
	// with an earlier, partial fingerprint)
	CheckedEdges bool
	// CheckedError: its file was there and could not be read (why)
	CheckedError string
	// the viewer's own sets, whether each holds it; and the others they
	// may see that do
	MySets    []setChoice
	OtherSets []store.Set
}

// tasteChoice is a taste (the general one, or a profile) a photo can be
// judged for.
type tasteChoice struct {
	Name, Title string          // Name as forms give it: "general" for the general taste
	Score       sql.NullFloat64 // its score of the photo
	Selected    bool            // the one the viewer's judgements are given for
	Said        string          // what the viewer said of the photo for it ("": nothing yet)
}

// saidText is a judgement in the words the photo page uses.
func saidText(f store.Feedback) string {
	if f.Rating.Valid {
		return fmt.Sprintf("%.0f / 10", f.Rating.Float64)
	}
	return map[string]string{"agree": "about right", "high": "too high", "low": "too low"}[f.Verdict]
}

type setChoice struct {
	Set store.Set
	In  bool
}

type metricRow struct {
	Name, Value, Note string
	Score             float64 // 0..1 or -1 for no bar
}

// otherFiles sorts the photos catalogued with the content of the photo at
// path into copies, in files of their own, and links: other names of the
// photo's own file (a symbolic or hard link to a file is catalogued as a
// photo), which a failing drive takes with it. Where the disk can't say (a
// file not there, a drive not mounted), a name counts as a copy.
func otherFiles(path string, same []string) (copies, links []string) {
	fi, err := os.Stat(path)
	for _, p := range same {
		if err == nil {
			if o, oerr := os.Stat(p); oerr == nil && os.SameFile(fi, o) {
				links = append(links, p)
				continue
			}
		}
		copies = append(copies, p)
	}
	return copies, links
}

func (s *Server) handlePhoto(w http.ResponseWriter, r *http.Request) {
	id, ok := idParam(r, "id")
	if !ok {
		s.notFound(w, r, "That photo is not in the catalogue (it may have been removed or re-indexed).")
		return
	}
	ph, err := s.cat.Store.Photo(id)
	if err != nil || ph == nil {
		s.notFound(w, r, "That photo is not in the catalogue (it may have been removed or re-indexed).")
		return
	}
	d := &photoData{Photo: *ph}
	d.Slow = s.cat.Store.InSlowStorage(ph.Path) // the current location, or one used before
	var errs pageErrs
	d.File, err = s.cat.Store.FileMetaOf(id)
	errs.note("the file's own metadata", err)
	if d.SidecarsOn = s.cat.Store.GetSettings().WriteSidecars; d.SidecarsOn {
		d.Sidecar, err = s.cat.Store.SidecarOf(id)
		errs.note("what was written into its sidecar", err)
	}
	{
		v := s.setViewer(r)
		own, err := s.cat.Store.OwnSets(v)
		errs.note("sets", err)
		with, err := s.cat.Store.SetsWithPhoto(id, v)
		errs.note("sets", err)
		in := map[int64]bool{}
		for _, x := range with {
			in[x.ID] = true
		}
		mine := map[int64]bool{}
		for _, x := range own {
			mine[x.ID] = true
			d.MySets = append(d.MySets, setChoice{Set: x, In: in[x.ID]})
		}
		for _, x := range with {
			if !mine[x.ID] {
				d.OtherSets = append(d.OtherSets, x)
			}
		}
	}
	copies, err := s.cat.Store.CopiesOf(id)
	errs.note("copies", err)
	d.CopyPaths, d.LinkPaths = otherFiles(ph.Path, copies)
	fx, err := s.cat.Store.Fixity(id)
	errs.note("content check", err)
	d.CheckedAt, d.CheckedOK, d.CheckedEdges, d.CheckedError = fx.At, fx.OK, fx.Edges, fx.Error
	faces, err := s.cat.Store.FacesForPhoto(id)
	errs.note("faces", err)
	names := s.personNames()
	for _, f := range faces {
		d.Faces = append(d.Faces, faceView{Face: f, Photo: *ph, Person: names[f.PersonID.Int64]})
	}
	d.Tags, err = s.cat.Store.TagsForPhoto(id)
	errs.note("tags", err)
	similar := store.Filter{Source: "photos"} // memes left out, as on the pages; a meme's own page may list alike ones
	if ph.Source == store.SourceMeme {
		similar.Source = ""
	}
	d.Similar, err = s.cat.SimilarPhotos(id, similar, 12)
	if _, has := s.cat.PhotoIndex().Vector(id); has { // no embedding is not a failure
		errs.note("similar photos", err)
	}
	if ph.StackTop != 0 {
		frames, err := s.cat.Store.StackMembers(ph.StackTop)
		errs.note("stack", err)
		for _, f := range frames {
			if f.ID != id {
				d.Stack = append(d.Stack, catalog.PhotoHit{Photo: f})
			}
		}
	}
	if ph.DupID != 0 {
		copies, err := s.cat.Store.GroupMembers(store.GroupDuplicate, ph.DupID)
		errs.note("duplicates", err)
		for _, c := range copies {
			if c.ID != id {
				d.Copies = append(d.Copies, catalog.PhotoHit{Photo: c})
			}
		}
	}
	d.Cast = quality.CastLabel(ph.CastA, ph.CastB, ph.CastStrength)
	d.Metrics = metricsFor(ph, d.Cast)
	if ph.Aesthetic.Valid {
		sc, err := s.cat.Store.AestheticScores(id)
		errs.note("aesthetic scores", err)
		if note := s.blendNote(sc); note != "" {
			for i := range d.Metrics {
				if d.Metrics[i].Name == "Aesthetic" {
					d.Metrics[i].Note += "; " + note
				}
			}
		}
	}
	// what the viewer said of it, for each taste; and with profiles, the
	// choice of the one to judge it for: the one set for them, to begin with
	who := rater(r)
	saidBy, err := s.cat.Store.PhotoFeedbacks(id, who)
	errs.note("your rating", err)
	profiles, err := s.cat.Store.Profiles()
	errs.note("aesthetic profiles", err)
	mine := ""
	d.Shown = ph.Aesthetic
	if len(profiles) > 0 {
		mine, err = s.cat.Store.RaterProfile(who)
		errs.note("your profile", err)
		scores, err := s.cat.Store.ProfileScores(id)
		errs.note("profile scores", err)
		d.Tastes = []tasteChoice{{Name: store.GeneralProfile, Title: generalTitle, Score: ph.Aesthetic, Selected: mine == ""}}
		if f, ok := saidBy[""]; ok {
			d.Tastes[0].Said = saidText(f)
		}
		for _, pr := range profiles {
			c := tasteChoice{Name: pr.Name, Title: pr.Title, Selected: mine == pr.Name}
			if v, ok := scores[pr.Name]; ok {
				c.Score = sql.NullFloat64{Float64: v, Valid: true}
				at := len(d.Metrics)
				for i, m := range d.Metrics { // under Aesthetic, and the profiles before it
					if m.Name == "Aesthetic" || strings.HasPrefix(m.Name, "Aesthetic: ") {
						at = i + 1
					}
				}
				d.Metrics = slices.Insert(d.Metrics, at, metricRow{"Aesthetic: " + pr.Title, fmt.Sprintf("%.1f / 10", v),
					"the " + pr.Title + " profile's score: its own blend of the aesthetic models", ml.AestheticPercent(v) / 100})
			}
			if f, ok := saidBy[pr.Name]; ok {
				c.Said = saidText(f)
			}
			if c.Selected {
				d.Shown = c.Score
			}
			d.Tastes = append(d.Tastes, c)
		}
	}
	if f, ok := saidBy[mine]; ok {
		d.Feedback = &f
	}
	p := &page{Title: filepath.Base(ph.Path), Nav: "browse", Data: d, Error: errs.String()}
	p.People, _ = s.cat.Store.People()
	s.render(w, r, "photo", p)
}

// blendNote describes a photo's aesthetic score when several models
// contribute to it, e.g. "blend of eva-ridge 6.1, mine 6.8".
func (s *Server) blendNote(scores map[string]float64) string {
	active, err := indexer.ActiveAesthetics(s.cat.Store)
	if err != nil || len(active) < 2 {
		return ""
	}
	var parts []string
	for _, m := range active {
		if v, ok := scores[m.ID]; ok {
			parts = append(parts, fmt.Sprintf("%s %.1f", m.Name, v))
		}
	}
	if len(parts) < 2 {
		return ""
	}
	return "blend of " + strings.Join(parts, ", ")
}

// rater identifies who gave feedback: the account, the basic-auth user,
// or "local".
func rater(r *http.Request) string {
	if u := userFrom(r); u != nil {
		return u.Name
	}
	if u, _, ok := r.BasicAuth(); ok && u != "" {
		return u
	}
	return "local"
}

// apiAestheticFeedback records a viewer's judgement of a photo's aesthetic
// score: {"rating": 1-10} and/or {"verdict": "agree"|"high"|"low"}. It is
// kept, with the score shown and the models behind it, to train future
// aesthetic models (archivis aesthetic train). With "profile" it is given
// for that aesthetic profile ("general": the general taste); without, for
// the profile set for the viewer. A verdict is about that profile's score.
func (s *Server) apiAestheticFeedback(w http.ResponseWriter, r *http.Request) {
	id, _ := idParam(r, "id")
	var req struct {
		Rating  *float64 `json:"rating"`
		Verdict string   `json:"verdict"`
		Profile *string  `json:"profile"`
	}
	if err := readJSON(r, &req); err != nil {
		jsonErr(w, err)
		return
	}
	ph, err := s.cat.Store.Photo(id)
	if err != nil || ph == nil {
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(http.StatusNotFound)
		json.NewEncoder(w).Encode(map[string]string{"error": store.ErrNoPhoto.Error()})
		return
	}
	f := store.Feedback{PhotoID: id, Rater: rater(r), Verdict: req.Verdict}
	if req.Rating != nil {
		if *req.Rating < 1 || *req.Rating > 10 {
			jsonErr(w, fmt.Errorf("rating must be between 1 and 10"))
			return
		}
		f.Rating = sql.NullFloat64{Float64: *req.Rating, Valid: true}
	}
	// the profile it is for: as chosen, else the one set for the rater
	if req.Profile != nil {
		f.Profile = store.ProfileKey(strings.TrimSpace(*req.Profile))
	} else if f.Profile, err = s.cat.Store.RaterProfile(f.Rater); err != nil {
		jsonErr(w, err)
		return
	}
	shown := ph.Aesthetic
	if f.Profile != "" {
		scores, err := s.cat.Store.ProfileScores(id)
		if err != nil {
			jsonErr(w, err)
			return
		}
		v, ok := scores[f.Profile]
		shown = sql.NullFloat64{Float64: v, Valid: ok}
	}
	if f.Verdict != "" && !shown.Valid {
		jsonErr(w, fmt.Errorf("this photo has no aesthetic score to judge; rate it instead"))
		return
	}
	f.Shown = shown.Float64
	if active, err := indexer.ProfileAesthetics(s.cat.Store, f.Profile); err == nil {
		f.Models = indexer.DescribeBlend(active)
	}
	fid, err := s.cat.Store.AddFeedback(f)
	if err != nil {
		jsonErr(w, err)
		return
	}
	writeJSON(w, map[string]any{"ok": true, "id": fid, "profile": cmp.Or(f.Profile, store.GeneralProfile)})
}

func metricsFor(p *store.Photo, cast string) []metricRow {
	rows := []metricRow{
		{"Overall", fmt.Sprintf("%.0f / 100", p.Overall), "technical quality blended with aesthetics", p.Overall / 100},
		{"Technical", fmt.Sprintf("%.0f / 100", p.Technical), "predicted human quality rating (model trained on 10,000 rated photos)", p.Technical / 100},
	}
	if p.Aesthetic.Valid {
		rows = append(rows, metricRow{"Aesthetic", fmt.Sprintf("%.1f / 10", p.Aesthetic.Float64), "predicted average rating by people judging appeal (most photos score 4–7.5)", ml.AestheticPercent(p.Aesthetic.Float64) / 100})
	}
	focusNote := "contrast-normalised edge energy of the sharpest regions"
	if p.FaceSharpness.Valid {
		focusNote += fmt.Sprintf("; main face %.0f", p.FaceSharpness.Float64)
	}
	rows = append(rows,
		metricRow{"Focus", fmt.Sprintf("%.0f%%", p.FocusScore*100), focusNote, p.FocusScore},
		metricRow{"Exposure", fmt.Sprintf("%.0f%%", p.ExposureScore*100), fmt.Sprintf("mean %.0f%%, clipped highlights %.1f%%, crushed shadows %.1f%%, range %.0f%%", p.Brightness*100, p.Highlights*100, p.Shadows*100, p.DynamicRange*100), p.ExposureScore},
	)
	if p.Monochrome {
		rows = append(rows, metricRow{"White balance", "monochrome", "black & white image", 1})
	} else {
		rows = append(rows, metricRow{"White balance", fmt.Sprintf("%.0f%%", p.ColorScore*100), fmt.Sprintf("%s cast, %.1f° from neutral (grey-edge estimate)", cast, p.CastStrength), p.ColorScore})
	}
	rows = append(rows,
		metricRow{"Noise", fmt.Sprintf("%.0f%%", p.NoiseScore*100), fmt.Sprintf("estimated σ %.2f levels", p.Noise), p.NoiseScore},
		metricRow{"Compression", fmt.Sprintf("%.2f", p.Blockiness), blockNote(p.Blockiness), -1},
		metricRow{"Contrast", fmt.Sprintf("%.2f", p.Contrast), "RMS contrast of luminance", -1},
		metricRow{"Colourfulness", fmt.Sprintf("%.0f", p.Colorfulness), "Hasler–Süsstrunk (≈0 grey, 33 moderate, 60+ vivid)", -1},
	)
	return rows
}

func blockNote(b float64) string {
	switch {
	case b < 1.15:
		return "no visible JPEG block artefacts"
	case b < 1.5:
		return "mild JPEG compression artefacts"
	default:
		return "heavy JPEG compression: visible 8×8 blocks"
	}
}

func (s *Server) personNames() map[int64]string {
	ps, _ := s.cat.Store.People()
	m := map[int64]string{}
	for _, p := range ps {
		m[p.ID] = p.Name
	}
	return m
}

type faceData struct {
	Face    faceView
	Matches []faceView
	Min     float64
	Photos  int  // distinct photos among Matches
	AtLeast bool // Matches hit the search limit, so there may be more
}

// faceLimit and queryLimit cap how many similar faces a page lists.
const faceLimit, queryLimit = 400, 200

// matchPhotos counts the distinct photos among matched faces, leaving out
// photo `except` (0 = none), and whether the list was cut off at limit (so
// the true number may be higher).
func matchPhotos(fs []faceView, limit int, except int64) (int, bool) {
	seen := map[int64]bool{}
	for _, f := range fs {
		if f.PhotoID != except {
			seen[f.PhotoID] = true
		}
	}
	return len(seen), len(fs) >= limit
}

func (s *Server) handleFace(w http.ResponseWriter, r *http.Request) {
	id, ok := idParam(r, "id")
	if !ok {
		s.notFound(w, r, "That face is not in the catalogue. Faces are re-detected when a photo is re-indexed, so old links can go stale.")
		return
	}
	fs, err := s.cat.Store.FacesByID([]int64{id})
	if err != nil || len(fs) == 0 {
		s.notFound(w, r, "That face is not in the catalogue. Faces are re-detected when a photo is re-indexed, so old links can go stale.")
		return
	}
	ph, err := s.cat.Store.Photo(fs[0].PhotoID)
	if err != nil {
		http.Error(w, err.Error(), 500)
		return
	}
	if ph == nil {
		s.notFound(w, r, "That face's photo is no longer in the catalogue.")
		return
	}
	names := s.personNames()
	min := fval(r, "min")
	if min <= 0 {
		min = 0.35
	}
	d := &faceData{Face: faceView{Face: fs[0], Photo: *ph, Person: names[fs[0].PersonID.Int64]}, Min: min}
	hits, err := s.cat.SearchFaces(s.cat.FaceVectors([]int64{id}), faceLimit, float32(min), func(fid int64) bool { return fid == id })
	if err != nil {
		http.Error(w, err.Error(), 500)
		return
	}
	for _, h := range hits {
		d.Matches = append(d.Matches, faceView{Face: h.Face, Photo: h.Photo, Person: names[h.PersonID.Int64], Score: h.Score})
	}
	d.Photos, d.AtLeast = matchPhotos(d.Matches, faceLimit, d.Face.PhotoID)
	p := &page{Title: "Similar faces", Nav: "people", Data: d}
	p.People, _ = s.cat.Store.People()
	s.render(w, r, "face", p)
}

// ---- query by uploaded photo ------------------------------------------

// analyzeSlots bounds concurrent upload analyses (each decodes a full image
// and runs the models), so a burst of uploads queues instead of exhausting
// memory.
var analyzeSlots = make(chan struct{}, 2)

func (s *Server) handleQueryUpload(w http.ResponseWriter, r *http.Request) {
	r.Body = http.MaxBytesReader(w, r.Body, 200<<20)
	mr, err := r.MultipartReader()
	if err != nil {
		http.Error(w, "no image uploaded", 400)
		return
	}
	// Stream the file to disk rather than holding it (up to 200 MB) in memory.
	var tmpPath string
	for {
		part, err := mr.NextPart()
		if err != nil {
			break
		}
		if part.FormName() != "image" {
			part.Close()
			continue
		}
		tmp, err := os.CreateTemp("", "archivis-upload-*")
		if err != nil {
			http.Error(w, err.Error(), 500)
			return
		}
		tmpPath = tmp.Name()
		_, err = io.Copy(tmp, part)
		tmp.Close()
		part.Close()
		if err != nil {
			os.Remove(tmpPath)
			http.Error(w, "upload failed: "+err.Error(), 400)
			return
		}
		break
	}
	if tmpPath == "" {
		http.Error(w, "no image uploaded", 400)
		return
	}
	defer os.Remove(tmpPath)
	select {
	case analyzeSlots <- struct{}{}:
		defer func() { <-analyzeSlots }()
	case <-r.Context().Done():
		return
	}
	q, err := s.cat.AnalyzeQueryFile(tmpPath)
	if err != nil {
		s.render(w, r, "browse", &page{Title: "Search", Nav: "browse", Error: err.Error(), Data: &browseData{}})
		return
	}
	b := make([]byte, 8)
	rand.Read(b)
	tok := hex.EncodeToString(b)
	s.cacheQuery(tok, q)
	http.Redirect(w, r, "/query/"+tok, http.StatusSeeOther)
}

// maxQueries bounds the upload cache: entries are small once the decoded
// image is dropped, but uploads must not grow the heap without limit.
const maxQueries = 50

// cacheQuery keeps an analysed upload for its result page, dropping the
// decoded image (the page needs only faces, embedding, metrics and the small
// JPEGs) and evicting the oldest entry when the cache is full.
func (s *Server) cacheQuery(tok string, q *catalog.QueryResult) {
	if q.Analysis != nil {
		q.Analysis.Decoded = nil
		for i := range q.Analysis.Faces {
			q.Analysis.Faces[i].Aligned = nil // the page uses the small JPEG crops
		}
	}
	s.qmu.Lock()
	defer s.qmu.Unlock()
	for len(s.queries) >= maxQueries {
		oldest := ""
		for k, v := range s.queries {
			if oldest == "" || v.at.Before(s.queries[oldest].at) {
				oldest = k
			}
		}
		delete(s.queries, oldest)
	}
	s.queries[tok] = &queryEntry{q, time.Now()}
}

func (s *Server) expireQueries() {
	s.qmu.Lock()
	defer s.qmu.Unlock()
	for k, v := range s.queries {
		if time.Since(v.at) > 2*time.Hour {
			delete(s.queries, k)
		}
	}
}

type queryFace struct {
	Index   int
	Matches []faceView
	Photos  int  // distinct photos among Matches
	AtLeast bool // Matches hit the search limit
}

type queryData struct {
	Token   string
	Faces   []queryFace
	Similar []catalog.PhotoHit
	Metrics []metricRow
	NoMemes bool // memes and screenshots are left out of the matches
}

func (s *Server) handleQuery(w http.ResponseWriter, r *http.Request) {
	tok := r.PathValue("tok")
	s.qmu.Lock()
	e := s.queries[tok]
	s.qmu.Unlock()
	if e == nil {
		http.Redirect(w, r, "/", http.StatusSeeOther)
		return
	}
	a := e.q.Analysis
	d := &queryData{Token: tok, NoMemes: true}
	names := s.personNames()
	// memes and screenshots left out, as on the pages: of faces too
	memes, err := s.cat.Store.MemeIDs()
	skip := func(fid int64) bool { return memes[s.cat.PhotoOfFace(fid)] }
	min := fval(r, "min")
	if min <= 0 {
		min = 0.35
	}
	var errs pageErrs
	errs.note("memes and screenshots", err)
	for i, f := range a.Faces {
		hits, err := s.cat.SearchFaces([][]float32{f.Embedding}, queryLimit, float32(min), skip)
		errs.note(fmt.Sprintf("face %d search", i+1), err)
		qf := queryFace{Index: i}
		for _, h := range hits {
			qf.Matches = append(qf.Matches, faceView{Face: h.Face, Photo: h.Photo, Person: names[h.PersonID.Int64], Score: h.Score})
		}
		qf.Photos, qf.AtLeast = matchPhotos(qf.Matches, queryLimit, 0)
		d.Faces = append(d.Faces, qf)
	}
	if a.CLIP != nil {
		var err error
		d.Similar, err = s.cat.SearchVector(a.CLIP, store.Filter{Source: "photos"}, 48) // memes left out, as on the pages
		errs.note("similar scenes", err)
	}
	ph := a.Result.Photo
	d.Metrics = metricsFor(&ph, quality.CastLabel(ph.CastA, ph.CastB, ph.CastStrength))
	s.render(w, r, "query", &page{Title: "Search by photo", Nav: "browse", Data: d, Error: errs.String()})
}

func (s *Server) handleQueryImage(w http.ResponseWriter, r *http.Request) {
	s.qmu.Lock()
	e := s.queries[r.PathValue("tok")]
	s.qmu.Unlock()
	if e == nil {
		http.NotFound(w, r)
		return
	}
	b := e.q.Thumb
	if is := r.PathValue("i"); is != "" {
		i, err := strconv.Atoi(is)
		if err != nil || i < 0 || i >= len(e.q.FaceJPG) {
			http.NotFound(w, r)
			return
		}
		b = e.q.FaceJPG[i]
	}
	w.Header().Set("Content-Type", "image/jpeg")
	w.Write(b)
}

// ---- people -------------------------------------------------------------

type personData struct {
	Person      store.Person
	Faces       []faceView
	Suggestions []faceView
	Min         float64
}

func (s *Server) handlePeople(w http.ResponseWriter, r *http.Request) {
	p := &page{Title: "People", Nav: "people"}
	ps, err := s.cat.Store.People()
	if err != nil {
		p.Error = err.Error()
	}
	type card struct {
		store.Person
		Cover *faceView
	}
	var cards []card
	for _, x := range ps {
		c := card{Person: x}
		if x.CoverFace > 0 {
			if fs, _ := s.cat.Store.FacesByID([]int64{x.CoverFace}); len(fs) == 1 {
				if ph, _ := s.cat.Store.Photo(fs[0].PhotoID); ph != nil {
					c.Cover = &faceView{Face: fs[0], Photo: *ph}
				}
			}
		}
		cards = append(cards, c)
	}
	p.Data = cards
	s.render(w, r, "people", p)
}

func (s *Server) facesWithPhotos(fs []store.Face, names map[int64]string) []faceView {
	var ids []int64
	for _, f := range fs {
		ids = append(ids, f.PhotoID)
	}
	photos, _ := s.cat.Store.Photos(ids)
	byID := map[int64]store.Photo{}
	for _, p := range photos {
		byID[p.ID] = p
	}
	out := make([]faceView, 0, len(fs))
	for _, f := range fs {
		out = append(out, faceView{Face: f, Photo: byID[f.PhotoID], Person: names[f.PersonID.Int64], Score: float32(f.PersonSim.Float64)})
	}
	return out
}

func (s *Server) handlePerson(w http.ResponseWriter, r *http.Request) {
	id, ok := idParam(r, "id")
	if !ok {
		s.notFound(w, r, "That person does not exist (they may have been merged or deleted).")
		return
	}
	per, err := s.cat.Store.Person(id)
	if err != nil || per == nil {
		s.notFound(w, r, "That person does not exist (they may have been merged or deleted).")
		return
	}
	names := s.personNames()
	d := &personData{Person: *per}
	var errs pageErrs
	fs, err := s.cat.Store.LabeledFaces(id, false)
	errs.note("labelled faces", err)
	// every face already labelled as them, before the display list is cut
	labelled := make(map[int64]bool, len(fs))
	for _, f := range fs {
		labelled[f.ID] = true
	}
	// confirmed first, then auto by similarity
	sort.SliceStable(fs, func(i, j int) bool {
		mi, mj := fs[i].PersonSource.String == "manual", fs[j].PersonSource.String == "manual"
		if mi != mj {
			return mi
		}
		return fs[i].PersonSim.Float64 > fs[j].PersonSim.Float64
	})
	if len(fs) > 600 {
		fs = fs[:600]
	}
	d.Faces = s.facesWithPhotos(fs, names)
	d.Min = fval(r, "min")
	if d.Min <= 0 {
		d.Min = 0.35
	}
	// Suggestions: faces similar to confirmed ones, not yet labelled as them.
	manual, err := s.cat.Store.LabeledFaces(id, true)
	errs.note("confirmed faces", err)
	var mids []int64
	for _, f := range manual {
		mids = append(mids, f.ID)
	}
	if len(mids) > 0 {
		// Each exemplar costs a full scan, so use a few mutually
		// dissimilar ones (covering ages, angles, lighting).
		vecs := catalog.Diverse(s.cat.FaceVectors(mids), 8)
		hits, err := s.cat.SearchFaces(vecs, 120, float32(d.Min), func(fid int64) bool { return labelled[fid] })
		errs.note("suggestions", err)
		for _, h := range hits {
			if h.PersonSource.String == "manual" {
				continue // confirmed as someone else
			}
			d.Suggestions = append(d.Suggestions, faceView{Face: h.Face, Photo: h.Photo, Person: names[h.PersonID.Int64], Score: h.Score})
		}
	}
	p := &page{Title: per.Name, Nav: "people", Data: d, Error: errs.String()}
	p.People, _ = s.cat.Store.People()
	s.render(w, r, "person", p)
}

func (s *Server) handleDiscover(w http.ResponseWriter, r *http.Request) {
	s.dmu.Lock()
	if r.URL.Query().Get("refresh") != "" || s.discAt.IsZero() || time.Since(s.discAt) > 10*time.Minute {
		cl, err := s.cat.Discover(5000, 3, 0.5)
		if err != nil {
			s.dmu.Unlock()
			http.Error(w, err.Error(), 500)
			return
		}
		s.discovered, s.discAt = cl, time.Now()
	}
	clusters := s.discovered
	s.dmu.Unlock()
	type cv struct {
		Photos int // distinct photos the cluster's faces are in
		Faces  []faceView
	}
	var out []cv
	names := s.personNames()
	for _, c := range clusters {
		out = append(out, cv{c.Photos, s.facesWithPhotos(c.Faces, names)})
	}
	p := &page{Title: "Discover people", Nav: "discover", Data: out}
	p.People, _ = s.cat.Store.People()
	s.render(w, r, "discover", p)
}

func (s *Server) handleGuide(w http.ResponseWriter, r *http.Request) {
	s.render(w, r, "guide", &page{Title: "How scores work", Nav: "guide"})
}

// ---- images -------------------------------------------------------------

// fpRe matches content fingerprints: 32 hex digits (full-content SHA-256,
// indexer.Fingerprint) or 24 for photos catalogued before that.
var fpRe = regexp.MustCompile(`^(?:[0-9a-f]{32}|[0-9a-f]{24})$`)

// serveCached serves an image the browser may keep. "private": a shared
// cache (a proxy) must not hand one person's photos to another request,
// which would skip the sign-in check.
func serveCached(w http.ResponseWriter, r *http.Request, path string) {
	w.Header().Set("Cache-Control", "private, max-age=604800")
	http.ServeFile(w, r, path)
}

func (s *Server) handleThumb(w http.ResponseWriter, r *http.Request) {
	fp := strings.TrimSuffix(r.PathValue("fp"), ".jpg")
	if !fpRe.MatchString(fp) {
		http.NotFound(w, r)
		return
	}
	serveCached(w, r, s.cat.Layout.Thumb(fp))
}

func (s *Server) handleFaceThumb(w http.ResponseWriter, r *http.Request) {
	fp := r.PathValue("fp")
	ord, err := strconv.Atoi(strings.TrimSuffix(r.PathValue("ord"), ".jpg"))
	if !fpRe.MatchString(fp) || err != nil || ord < 0 {
		http.NotFound(w, r)
		return
	}
	serveCached(w, r, s.cat.Layout.FaceThumb(fp, ord))
}

// handlePreview renders a large JPEG (cached on disk) of any supported format.
func (s *Server) handlePreview(w http.ResponseWriter, r *http.Request) {
	id, ok := idParam(r, "id")
	if !ok {
		http.NotFound(w, r)
		return
	}
	ph, err := s.cat.Store.Photo(id)
	if err != nil || ph == nil {
		http.NotFound(w, r)
		return
	}
	cache := filepath.Join(s.cat.Layout.Dir, "previews", ph.Fingerprint[:2], ph.Fingerprint+".jpg")
	if _, err := os.Stat(cache); err != nil {
		d, err := imageio.Load(ph.Path, 1800)
		if err != nil {
			// The original is offline: show the thumbnail, but don't let the
			// browser keep it as the preview once the drive is back.
			w.Header().Set("Cache-Control", "no-store")
			http.ServeFile(w, r, s.cat.Layout.Thumb(ph.Fingerprint))
			return
		}
		b, err := imageio.EncodeJPEG(d.Img, 88)
		if err != nil {
			http.Error(w, err.Error(), 500)
			return
		}
		// Written atomically: a concurrent request or a crash never sees
		// (or leaves) a half-written preview.
		err = os.MkdirAll(filepath.Dir(cache), 0o755)
		if err == nil {
			err = indexer.WriteAtomic(cache, b)
		}
		if err != nil {
			log.Printf("preview cache %s: %v (serving uncached)", cache, err)
			w.Header().Set("Content-Type", "image/jpeg")
			w.Header().Set("Cache-Control", "no-store")
			w.Write(b)
			return
		}
	}
	serveCached(w, r, cache)
}

func (s *Server) handleOriginal(w http.ResponseWriter, r *http.Request) {
	id, ok := idParam(r, "id")
	if !ok {
		http.NotFound(w, r)
		return
	}
	ph, err := s.cat.Store.Photo(id)
	if err != nil || ph == nil {
		http.NotFound(w, r)
		return
	}
	w.Header().Set("Content-Disposition", fmt.Sprintf("inline; filename=%q", filepath.Base(ph.Path)))
	http.ServeFile(w, r, ph.Path)
}

// ---- JSON API -----------------------------------------------------------

func readJSON(r *http.Request, v any) error {
	return json.NewDecoder(io.LimitReader(r.Body, 4<<20)).Decode(v)
}

func writeJSON(w http.ResponseWriter, v any) {
	w.Header().Set("Content-Type", "application/json")
	json.NewEncoder(w).Encode(v)
}

func jsonErr(w http.ResponseWriter, err error) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(400)
	json.NewEncoder(w).Encode(map[string]string{"error": err.Error()})
}

func (s *Server) apiAssign(w http.ResponseWriter, r *http.Request) {
	var req struct {
		Name  string  `json:"name"`
		Faces []int64 `json:"faces"`
		Match bool    `json:"match"`
	}
	if err := readJSON(r, &req); err != nil || strings.TrimSpace(req.Name) == "" || len(req.Faces) == 0 {
		jsonErr(w, fmt.Errorf("need a name and at least one face"))
		return
	}
	// one transaction: unknown face ids change nothing and create no person
	id, err := s.cat.Store.LabelFaces(req.Name, req.Faces)
	if err != nil {
		if errors.Is(err, store.ErrNoFace) {
			w.Header().Set("Content-Type", "application/json")
			w.WriteHeader(http.StatusNotFound)
			json.NewEncoder(w).Encode(map[string]string{"error": err.Error()})
			return
		}
		jsonErr(w, err)
		return
	}
	s.labelsChanged()
	resp := map[string]any{"person": id, "assigned": len(req.Faces), "auto": 0}
	if req.Match {
		// The manual labels are already saved, so a matching failure is a
		// partial success: report it rather than fail the whole request.
		o := catalog.MatchFromSettings(s.cat.Store.GetSettings())
		o.PersonID = id
		n, err := s.matchFaces(o)
		resp["auto"] = n
		if errors.Is(err, indexer.ErrIndexRunning) {
			// not a failure: the name is saved, and an index run matches
			// faces with those named by then
			resp["auto_later"] = "an index run, or another job, is using the catalogue. An index run looks for other faces like it when it ends; or use Re-match all faces on the People page later"
		} else if err != nil {
			log.Printf("auto-match for person %d: %v", id, err)
			resp["auto_error"] = err.Error()
		}
		if n > 0 {
			s.labelsChanged()
		}
	}
	writeJSON(w, resp)
}

// matchFaces auto-labels faces under the index lock, as an index run saves
// faces anew (ErrIndexRunning if one, or another job, has it). Matches
// asked for here at once take turns, rather than find each other's lock.
func (s *Server) matchFaces(o catalog.MatchOptions) (int, error) {
	s.matchMu.Lock()
	defer s.matchMu.Unlock()
	unlock, err := indexer.LockIndex(s.cat.Layout.Dir)
	if err != nil {
		return 0, err
	}
	defer unlock()
	return s.matchLocked(o)
}

// matchLocked auto-labels faces, as they are now: an index run since the
// server last loaded them may have added some, or given a face's number to
// another. The caller holds the index lock.
func (s *Server) matchLocked(o catalog.MatchOptions) (int, error) {
	if err := s.cat.Refresh(); err != nil {
		return 0, err
	}
	return s.cat.AutoMatch(o)
}

// labelsChanged drops the cached Discover clusters: they are built from
// unlabelled faces, so any labelling change makes them stale.
func (s *Server) labelsChanged() {
	s.dmu.Lock()
	s.discAt = time.Time{}
	s.dmu.Unlock()
}

func (s *Server) apiUnassign(w http.ResponseWriter, r *http.Request) {
	var req struct {
		Faces []int64 `json:"faces"`
	}
	if err := readJSON(r, &req); err != nil {
		jsonErr(w, err)
		return
	}
	if err := s.cat.Store.UnassignFaces(req.Faces); err != nil {
		jsonErr(w, err)
		return
	}
	s.labelsChanged()
	writeJSON(w, map[string]any{"ok": true})
}

func (s *Server) apiRename(w http.ResponseWriter, r *http.Request) {
	id, _ := idParam(r, "id")
	var req struct {
		Name string `json:"name"`
	}
	if err := readJSON(r, &req); err != nil {
		jsonErr(w, err)
		return
	}
	if err := s.cat.Store.RenamePerson(id, req.Name); err != nil {
		if errors.Is(err, store.ErrNoPerson) {
			w.Header().Set("Content-Type", "application/json")
			w.WriteHeader(http.StatusNotFound)
			json.NewEncoder(w).Encode(map[string]string{"error": err.Error()})
			return
		}
		jsonErr(w, err)
		return
	}
	p, err := s.cat.Store.PersonByName(req.Name)
	if err != nil || p == nil {
		jsonErr(w, fmt.Errorf("renamed person not found"))
		return
	}
	writeJSON(w, map[string]any{"person": p.ID})
}

func (s *Server) apiDeletePerson(w http.ResponseWriter, r *http.Request) {
	id, _ := idParam(r, "id")
	if err := s.cat.Store.DeletePerson(id); err != nil {
		if errors.Is(err, store.ErrNoPerson) {
			w.Header().Set("Content-Type", "application/json")
			w.WriteHeader(http.StatusNotFound)
			json.NewEncoder(w).Encode(map[string]string{"error": err.Error()})
			return
		}
		jsonErr(w, err)
		return
	}
	s.labelsChanged()
	writeJSON(w, map[string]any{"ok": true})
}

func (s *Server) apiMatch(w http.ResponseWriter, r *http.Request) {
	n, err := s.matchFaces(catalog.MatchFromSettings(s.cat.Store.GetSettings()))
	if n > 0 {
		s.labelsChanged()
	}
	if errors.Is(err, indexer.ErrIndexRunning) {
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(http.StatusConflict)
		json.NewEncoder(w).Encode(map[string]string{"error": "an index run, or another job, is using the catalogue: try again when it has finished"})
		return
	}
	if err != nil {
		jsonErr(w, err)
		return
	}
	writeJSON(w, map[string]any{"auto": n})
}

func (s *Server) apiRefresh(w http.ResponseWriter, r *http.Request) {
	if err := s.cat.Refresh(); err != nil {
		jsonErr(w, err)
		return
	}
	writeJSON(w, map[string]any{"photos": s.cat.PhotoIndex().Len(), "faces": s.cat.FaceIndex().Len()})
}
