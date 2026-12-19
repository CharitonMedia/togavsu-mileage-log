package mileagelog

import (
	"bytes"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"net/url"
	"regexp"
	"slices"
	"strings"
	"sync"
	"testing"

	"github.com/CharitonMedia/togavsu/pkg/modulekit"
)

// layoutCore is a fake core for the layout tests: it verifies context tokens as a staff
// user and keeps one arrangement per page, starting from the manifest's order, changing
// it on panel posts the way the core does.
type layoutCore struct {
	mu    sync.Mutex
	pages map[string]*modulekit.LayoutArrangement
	calls []string
	// moduleTok and viewTok are the module's token and a staff user's context token,
	// made fresh for each test.
	moduleTok, viewTok string
}

func (c *layoutCore) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.calls = append(c.calls, r.Method+" "+r.URL.Path+" "+r.Header.Get("Authorization")+" "+r.Header.Get(modulekit.ContextHeader))
	if r.URL.Path == "/api/v1/modules/"+ID+"/context-tokens/verify" {
		writeJSON(w, http.StatusOK, map[string]any{"viewer_user_id": "user-staff", "roles": []string{"staff"}})
		return
	}
	rest, ok := strings.CutPrefix(r.URL.Path, "/api/v1/modules/"+ID+"/layout-pages/")
	if !ok || r.Header.Get(modulekit.ContextHeader) == "" {
		writeJSON(w, http.StatusNotFound, map[string]any{"code": "not_found", "message": "not found"})
		return
	}
	parts := strings.Split(rest, "/")
	a := c.pages[parts[0]]
	if a == nil {
		d := declaredLayout(parts[0])
		a = &d
		c.pages[parts[0]] = a
	}
	if len(parts) == len([]string{"page", "panels", "id", "op"}) && parts[1] == "panels" {
		var body struct {
			Past string `json:"past"`
		}
		_ = json.NewDecoder(r.Body).Decode(&body)
		at := slices.IndexFunc(a.Panels, func(p modulekit.LayoutPanel) bool { return p.ID == parts[2] })
		past := slices.IndexFunc(a.Panels, func(p modulekit.LayoutPanel) bool { return p.ID == body.Past })
		switch parts[3] {
		case modulekit.PanelHide:
			a.Panels[at].Hidden = true
		case modulekit.PanelShow:
			a.Panels[at].Hidden = false
		case modulekit.PanelSide, modulekit.PanelMain:
			a.Panels[at].Side = parts[3] == modulekit.PanelSide
		case modulekit.PanelUp, modulekit.PanelDown:
			a.Panels[at], a.Panels[past] = a.Panels[past], a.Panels[at]
		}
		a.Current = ""
	}
	writeJSON(w, http.StatusOK, a)
}

func newLayoutCore(t *testing.T) (*layoutCore, *Server) {
	t.Helper()
	c := &layoutCore{pages: map[string]*modulekit.LayoutArrangement{}, moduleTok: testToken(t, "module"), viewTok: testToken(t, "ctx")}
	srv := httptest.NewServer(c)
	t.Cleanup(srv.Close)
	return c, New(Config{Core: srv.URL, Token: c.moduleTok})
}

var panelIDs = regexp.MustCompile(`<section class="card panel" id="panel-([a-z-]+)">`)

// drawn draws page's screen for the request with synthetic data and answers the panel
// ids in drawn order and the page's HTML.
func drawn(t *testing.T, s *Server, r *http.Request, name, page string) ([]string, string) {
	t.Helper()
	base := Base{Title: "Synthetic", Context: r.URL.Query().Get("context")}
	var data any
	var bp *Base
	if name == "trips" {
		pd := &tripsPageData{Base: base}
		data, bp = pd, &pd.Base
	} else {
		pd := &expensePageData{Base: base, Q: quote{Trip: trip{ID: "t-1", Date: "2026-12-01", From: "Testville", To: "Testcounty courthouse", Miles: "12.5"}, Amount: "$8.75"}}
		data, bp = pd, &pd.Base
	}
	tok := r.URL.Query().Get("context")
	if tok == "" {
		tok = r.Header.Get(contextHeader)
	}
	sc, err := drawScreen(s.layout(r, page, tok), name, bp, data)
	if err != nil {
		t.Fatal(err)
	}
	bp.Screen = sc
	var buf bytes.Buffer
	if err := pages.ExecuteTemplate(&buf, name, data); err != nil {
		t.Fatal(err)
	}
	var ids []string
	for _, m := range panelIDs.FindAllStringSubmatch(buf.String(), -1) {
		ids = append(ids, m[one])
	}
	return ids, buf.String()
}

// screens is each arrangeable screen: its template and layout page.
var screens = []struct{ name, page string }{{"trips", "trips"}, {"expense", "expense"}}

func declaredIDs(page string) []string {
	var ids []string
	for _, side := range []bool{false, true} {
		for _, p := range declaredLayout(page).Panels {
			if p.Side == side && !p.Hidden {
				ids = append(ids, p.ID)
			}
		}
	}
	return ids
}

// Every staff screen is declared in the manifest and draws its panels in the declared
// order, with the setup bar, when no one has changed it.
func TestScreensDrawDeclaredOrder(t *testing.T) {
	c, s := newLayoutCore(t)
	for _, sc := range screens {
		if len(declaredLayout(sc.page).Panels) < one+one {
			t.Fatalf("%s: the manifest declares %d panels", sc.page, len(declaredLayout(sc.page).Panels))
		}
		ids, html := drawn(t, s, httptest.NewRequest(http.MethodGet, "/"+sc.name+"?context="+c.viewTok, nil), sc.name, sc.page)
		if !slices.Equal(ids, declaredIDs(sc.page)) {
			t.Fatalf("%s drew %v, want %v", sc.page, ids, declaredIDs(sc.page))
		}
		if !strings.Contains(html, `id="page-setups"`) || !strings.Contains(html, `href="/ui/static/app.css"`) || !strings.Contains(html, `action="/m/mileage-log/layout/reset"`) {
			t.Fatalf("%s: no setup bar or core stylesheet", sc.page)
		}
	}
}

// A Customize post goes through the module to the core as the viewer, and the screen
// then draws the new order; Hide takes a panel off the screen.
func TestLayoutFormRoundTrip(t *testing.T) {
	c, s := newLayoutCore(t)
	h := s.Handler()
	post := func(action string, f url.Values) *httptest.ResponseRecorder {
		r := httptest.NewRequest(http.MethodPost, "/layout/"+action, strings.NewReader(f.Encode()))
		r.Header.Set("Content-Type", "application/x-www-form-urlencoded")
		w := httptest.NewRecorder()
		h.ServeHTTP(w, r)
		return w
	}
	screen := func() []string {
		ids, _ := drawn(t, s, httptest.NewRequest(http.MethodGet, "/trips?context="+c.viewTok, nil), "trips", "trips")
		return ids
	}
	if got := screen(); !slices.Equal(got, []string{"rate", "form", "trips"}) {
		t.Fatalf("before: %v", got)
	}
	back := "/m/mileage-log/trips?context=" + c.viewTok
	w := post("panel", url.Values{"context": {c.viewTok}, "page": {"trips"}, "back": {back}, "panel": {"trips"}, "op": {"up"}, "past": {"form"}, "edit": {"1"}})
	if loc := w.Header().Get("Location"); w.Code != http.StatusSeeOther || !strings.HasPrefix(loc, "/m/mileage-log/trips?") || !strings.Contains(loc, "edit=1") {
		t.Fatalf("panel post: %d %s", w.Code, loc)
	}
	if last := c.calls[len(c.calls)-1]; last != "POST /api/v1/modules/mileage-log/layout-pages/trips/panels/trips/up Bearer "+c.moduleTok+" "+c.viewTok {
		t.Fatalf("core call: %s", last)
	}
	if got := screen(); !slices.Equal(got, []string{"rate", "trips", "form"}) {
		t.Fatalf("after move: %v", got)
	}
	post("panel", url.Values{"context": {c.viewTok}, "page": {"trips"}, "back": {back}, "panel": {"rate"}, "op": {"hide"}})
	if got := screen(); !slices.Equal(got, []string{"trips", "form"}) {
		t.Fatalf("after hide: %v", got)
	}
	// A post with no context token never reaches the core.
	n := len(c.calls)
	if w := post("panel", url.Values{"page": {"trips"}, "panel": {"rate"}, "op": {"hide"}}); w.Code != http.StatusUnauthorized || len(c.calls) != n {
		t.Fatalf("no context: %d, %d core calls", w.Code, len(c.calls)-n)
	}
}

// With no core to answer, each screen still draws in the declared order, without the
// setup bar or Customize buttons.
func TestScreensFallBackWithNoCore(t *testing.T) {
	srv := httptest.NewServer(http.NotFoundHandler())
	srv.Close()
	s := New(Config{Core: srv.URL, Token: testToken(t, "module")})
	for _, sc := range screens {
		ids, html := drawn(t, s, httptest.NewRequest(http.MethodGet, "/"+sc.name+"?context="+testToken(t, "ctx")+"&edit=1", nil), sc.name, sc.page)
		if !slices.Equal(ids, declaredIDs(sc.page)) || strings.Contains(html, "page-setups") || strings.Contains(html, "panel-ops") {
			t.Fatalf("%s fallback drew %v", sc.page, ids)
		}
	}
}

// Customize returns to the same screen: the forms' way back keeps the matter picked in
// the address and drops the one-time note a trip post left.
func TestLayoutReturnKeepsScreenState(t *testing.T) {
	c, s := newLayoutCore(t)
	_, html := drawn(t, s, httptest.NewRequest(http.MethodGet, "/trips?context="+c.viewTok+"&matter_id=m-synthetic&note=logged", nil), "trips", "trips")
	m := regexp.MustCompile(`name="back" value="([^"]*)"`).FindStringSubmatch(html)
	if m == nil {
		t.Fatal("no back field")
	}
	back, err := url.Parse(strings.ReplaceAll(m[one], "&amp;", "&"))
	if err != nil || back.Path != "/m/mileage-log/trips" || back.Query().Get("matter_id") != "m-synthetic" || back.Query().Get("context") != c.viewTok || back.Query().Has("note") {
		t.Fatalf("back = %s", m[one])
	}
}
