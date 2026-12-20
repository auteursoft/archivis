package web

import (
	"log"
	"net/http"

	"github.com/auteursoft/archivis/internal/store"
)

// Settings: catalogue-wide options for admins. With accounts, /admin/ is
// admin-only (requiredRole). Without accounts there is no admin, and anyone
// the server admits (past --auth, if set) may change them, as they may
// edit everything else.

type settingsData struct {
	Settings               store.Settings
	MinGap, MaxGap         int
	MinHamming, MaxHamming int
	MinScene, MaxScene     int
	MinCLIP, MaxCLIP       int
	Saved                  bool
}

func (s *Server) renderSettings(w http.ResponseWriter, r *http.Request, v store.Settings, saved bool, errMsg string) {
	w.Header().Set("Cache-Control", "no-store")
	status := http.StatusOK
	if errMsg != "" {
		status = http.StatusBadRequest
	}
	s.renderStatus(w, r, "settings", &page{Title: "Settings", Nav: "settings", Error: errMsg,
		Data: &settingsData{Settings: v, MinGap: store.MinBurstGap, MaxGap: store.MaxBurstGap,
			MinHamming: store.MinStackHamming, MaxHamming: store.MaxStackHamming,
			MinScene: store.MinSceneGap, MaxScene: store.MaxSceneGap,
			MinCLIP: store.MinSimilarCLIP, MaxCLIP: store.MaxSimilarCLIP, Saved: saved}}, status)
}

func (s *Server) handleSettings(w http.ResponseWriter, r *http.Request) {
	s.renderSettings(w, r, s.cat.Store.GetSettings(), r.URL.Query().Get("saved") == "1", "")
}

func (s *Server) saveSettings(w http.ResponseWriter, r *http.Request) {
	r.Body = http.MaxBytesReader(w, r.Body, 16<<10)
	v := s.cat.Store.GetSettings()
	was := v
	if err := r.ParseForm(); err != nil {
		s.renderSettings(w, r, v, false, "could not read the form: "+err.Error())
		return
	}
	for _, name := range store.SettingNames() {
		if _, ok := r.PostForm[name]; ok {
			if err := v.Set(name, r.PostFormValue(name)); err != nil {
				s.renderSettings(w, r, v, false, err.Error())
				return
			}
		}
	}
	if err := s.cat.Store.SetSettings(v); err != nil {
		s.renderSettings(w, r, v, false, err.Error())
		return
	}
	// bursts, stacks and duplicates again, by the new rules, if those
	// changed (not for the sidecars switch alone)
	grouping := was
	grouping.WriteSidecars = v.WriteSidecars
	if grouping != v {
		s.regroupInBackground(true)
	}
	log.Printf("%s changed settings: burst gap %ds, scene gap %dmin, stacking %s, stack similarity %d bits, visual similarity %d%%, sidecars %s", // account, --auth user or "local"
		rater(r), v.BurstGap, v.SceneGap, v.Get("stack_bursts"), v.StackHamming, v.SimilarCLIP, v.Get("sidecars"))
	http.Redirect(w, r, "/admin/settings?saved=1", http.StatusSeeOther)
}
