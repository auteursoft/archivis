package web

import (
	"fmt"
	"net/http"
	"net/url"
	"strings"
	"testing"

	"github.com/auteursoft/archivis/internal/store"
)

// The sidecars switch is off until turned on in Settings, and the photo
// page then says where its names go, and where they went.
func TestSidecarsSetting(t *testing.T) {
	s, cat, _ := newTestServer(t)
	b := &browser{t: t, h: s.Handler()}
	r := &store.Result{Photo: store.Photo{Path: "/st/0.jpg", Size: 1, MTime: 1, Fingerprint: "f0", Version: store.SchemaVersion},
		Faces: []store.Face{{X1: 0.1, Y1: 0.1, X2: 0.3, Y2: 0.4, Embedding: []byte{1}}}}
	if err := cat.Store.Save([]*store.Result{r}); err != nil {
		t.Fatal(err)
	}
	ids := []int64{r.Photo.ID}
	body := b.do("GET", "/admin/settings", nil).Body.String()
	if !strings.Contains(body, `name="sidecars" value="on" >`) || strings.Contains(body, `name="sidecars" value="on" checked`) {
		t.Fatal("the switch is not shown off")
	}
	photo := fmt.Sprintf("/photo/%d", ids[0])
	if strings.Contains(b.do("GET", photo, nil).Body.String(), "sidecar") {
		t.Fatal("sidecars mentioned while off")
	}
	if rec := b.do("POST", "/admin/settings", url.Values{"sidecars": {"on", "off"}}); rec.Code != http.StatusSeeOther || !cat.Store.GetSettings().WriteSidecars {
		t.Fatalf("on: %d", rec.Code)
	}
	if !strings.Contains(b.do("GET", "/admin/settings", nil).Body.String(), `name="sidecars" value="on" checked`) {
		t.Fatal("the switch is not shown on")
	}
	if !strings.Contains(b.do("GET", photo, nil).Body.String(), "written into the photo's sidecar at the next index") {
		t.Fatal("not said where names go")
	}
	cat.Store.RecordSidecar(ids[0], "/st/0.jpg.xmp", "d", []string{"Ada", "Bob"})
	if body := b.do("GET", photo, nil).Body.String(); !strings.Contains(body, "Names given here (Ada, Bob) were written into 0.jpg.xmp on") {
		t.Fatalf("not said where names went")
	}
	cat.Store.RecordSidecar(ids[0], "/st/0.jpg.xmp", "d", nil)
	if body := b.do("GET", photo, nil).Body.String(); !strings.Contains(body, "The file's sidecar names these faces already; its names stand.") {
		t.Fatal("not said the file's names stand")
	}
	if rec := b.do("POST", "/admin/settings", url.Values{"sidecars": {"off"}}); rec.Code != http.StatusSeeOther || cat.Store.GetSettings().WriteSidecars {
		t.Fatalf("off: %d", rec.Code)
	}
	if rec := b.do("POST", "/admin/settings", url.Values{"sidecars": {"maybe"}}); rec.Code != http.StatusBadRequest {
		t.Fatalf("maybe: %d", rec.Code)
	}
}
