package mileagelog

import (
	"encoding/json"
	"html/template"
	"net/http"
	"net/http/httptest"
	"net/url"
	"regexp"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/CharitonMedia/togavsu/pkg/modulekit"
)

// These tests cover the module checkpoint's layout findings: a stalled core, one viewer
// per request, a token refreshed while a page is open, conditional panels, a hidden
// review panel, error codes, Idempotency-Key, the OpenAPI schemas, and dark mode.

// A core that takes the layout read and never answers: the screen still draws in the
// manifest's order, without the setup bar, soon after layoutWait.
func TestLayoutReadIsBounded(t *testing.T) {
	release := make(chan struct{})
	moduleTok := testToken(t, "module")
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/api/v1/modules/"+ID+"/context-tokens/verify" {
			writeJSON(w, http.StatusOK, map[string]any{"viewer_user_id": "user-staff", "roles": []string{"staff"}})
			return
		}
		select {
		case <-release:
		case <-r.Context().Done():
		}
	}))
	t.Cleanup(srv.Close)
	t.Cleanup(func() { close(release) })
	s := New(Config{Core: srv.URL, Token: moduleTok})
	start := time.Now()
	ids, html := drawn(t, s, httptest.NewRequest(http.MethodGet, "/trips?context="+testToken(t, "ctx"), nil), "trips", "trips")
	if took := time.Since(start); took > layoutWait+time.Duration(two)*time.Second {
		t.Fatalf("the screen waited %s for a stalled core", took)
	}
	if !slices.Equal(ids, declaredIDs("trips")) || strings.Contains(html, "page-setups") {
		t.Fatalf("stalled core drew %v (bar: %v)", ids, strings.Contains(html, "page-setups"))
	}
}

// layoutPost posts one layout form to the module, with query and header tokens when
// set, and answers the recorder.
func layoutPost(s *Server, action, query, header string, f url.Values) *httptest.ResponseRecorder {
	target := "/layout/" + action
	if query != "" {
		target += "?context=" + url.QueryEscape(query)
	}
	r := httptest.NewRequest(http.MethodPost, target, strings.NewReader(f.Encode()))
	r.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	if header != "" {
		r.Header.Set(contextHeader, header)
	}
	w := httptest.NewRecorder()
	s.Handler().ServeHTTP(w, r)
	return w
}

// A layout form whose context field names another sign-in than the one the module
// verified (from the query or the header) is refused before it reaches the core.
func TestLayoutFormMustMatchVerifiedViewer(t *testing.T) {
	c, s := newLayoutCore(t)
	other := testToken(t, "other")
	f := url.Values{"context": {other}, "page": {"trips"}, "back": {"/m/mileage-log/trips"}, "panel": {"rate"}, "op": {"hide"}}
	for _, tc := range []struct{ name, query, header string }{
		{"query", c.viewTok, ""}, {"header", "", c.viewTok}, {"both", c.viewTok, other},
	} {
		n := c.callCount()
		w := layoutPost(s, "panel", tc.query, tc.header, f)
		if w.Code != http.StatusForbidden {
			t.Errorf("%s: %d, want 403", tc.name, w.Code)
		}
		for _, call := range c.callsSince(n) {
			if strings.Contains(call, "/layout-pages/") {
				t.Errorf("%s: reached the core: %s", tc.name, call)
			}
		}
	}
	// The same form with the verified token goes through.
	f.Set("context", c.viewTok)
	if w := layoutPost(s, "panel", c.viewTok, "", f); w.Code != http.StatusSeeOther {
		t.Fatalf("matching form: %d", w.Code)
	}
}

// A page left open past the five-minute token life: the page script puts the fresh
// token in the form's context field, and the change sends the frame back with that
// token, even if the way back still names the old one.
func TestLayoutFormReturnsWithFreshToken(t *testing.T) {
	c, s := newLayoutCore(t)
	old := testToken(t, "old")
	back := "/m/mileage-log/trips?context=" + old + "&matter_id=m-synthetic"
	w := layoutPost(s, "panel", "", "", url.Values{"context": {c.viewTok}, "page": {"trips"}, "back": {back}, "panel": {"rate"}, "op": {"hide"}, "edit": {"1"}})
	loc, err := url.Parse(w.Header().Get("Location"))
	if w.Code != http.StatusSeeOther || err != nil {
		t.Fatalf("post: %d %v", w.Code, err)
	}
	if loc.Query().Get("context") != c.viewTok || loc.Query().Get("matter_id") != "m-synthetic" || strings.Contains(loc.String(), old) {
		t.Fatal("the way back does not carry the fresh token and the screen's state")
	}
	// The page script refreshes the forms' way back along with their context fields.
	js, err := pagesFS.ReadFile("pages/app.js")
	if err != nil || !strings.Contains(string(js), `input[name=back]`) {
		t.Fatal("pages/app.js does not refresh the layout forms' way back")
	}
}

// The screen gives the kit the token the guard verified: with the header only, and in
// place of another token in the address.
func TestScreenUsesVerifiedToken(t *testing.T) {
	c, s := newLayoutCore(t)
	backRe := regexp.MustCompile(`name="back" value="([^"]*)"`)
	check := func(name string, r *http.Request) {
		n := c.callCount()
		sc, err := drawScreen(s.layout(r, "trips", c.viewTok), "trips", &Base{}, &tripsPageData{})
		if err != nil {
			t.Fatal(err)
		}
		for _, call := range c.callsSince(n) {
			if strings.Contains(call, "/layout-pages/") && !strings.HasSuffix(call, " "+c.viewTok) {
				t.Errorf("%s: the layout read used another token", name)
			}
		}
		m := backRe.FindStringSubmatch(string(sc.Bar))
		if m == nil {
			t.Fatalf("%s: no setup bar", name)
		}
		u, _ := url.Parse(strings.ReplaceAll(m[one], "&amp;", "&"))
		if u.Query().Get("context") != c.viewTok {
			t.Errorf("%s: the way back names another token", name)
		}
		if !strings.Contains(string(sc.Bar), `name="context" value="`+c.viewTok+`"`) {
			t.Errorf("%s: the forms carry another token", name)
		}
	}
	hdr := httptest.NewRequest(http.MethodGet, "/trips?matter_id=m-synthetic", nil)
	hdr.Header.Set(contextHeader, c.viewTok)
	check("header only", hdr)
	check("other token in the address", httptest.NewRequest(http.MethodGet, "/trips?context="+testToken(t, "other"), nil))
	// The guard verifies the address's token before the header's, and the screen is drawn
	// with the one it verified.
	both := httptest.NewRequest(http.MethodGet, "/trips?context="+c.viewTok, nil)
	both.Header.Set(contextHeader, testToken(t, "other"))
	if contextToken(both) != c.viewTok {
		t.Fatal("contextToken does not prefer the address's token")
	}
}

// A panel whose body draws nothing is left out, and the Customize buttons of the panels
// around it move past each other, not past the empty one.
func TestCustomizeSkipsEmptyPanel(t *testing.T) {
	set := template.Must(template.New("t").Parse(`{{define "x-a"}}A{{end}}{{define "x-b"}} {{end}}{{define "x-c"}}C{{end}}`))
	l := screenLayout{live: true, LayoutView: modulekit.LayoutView{Page: "trips", Action: layoutAction, Back: "/m/mileage-log/trips", Editing: true,
		Arrangement: modulekit.LayoutArrangement{Page: modulekit.LayoutPageID(ID, "trips"), Panels: []modulekit.LayoutPanel{
			{ID: "a", Title: "A", Column: "main"}, {ID: "b", Title: "B", Column: "main", Order: one}, {ID: "c", Title: "C", Column: "main", Order: two}}}}}
	base := &Base{}
	sc, err := drawScreenWith(set, l, "x", base, base)
	if err != nil {
		t.Fatal(err)
	}
	var ids []string
	for _, p := range sc.Main {
		ids = append(ids, p.ID)
	}
	if !slices.Equal(ids, []string{"a", "c"}) || base.Shows("b") {
		t.Fatalf("drew %v", ids)
	}
	if !strings.Contains(string(sc.Main[zero].Buttons), `name="past" value="c"`) || !strings.Contains(string(sc.Main[one].Buttons), `name="past" value="a"`) {
		t.Fatal("the buttons move past the empty panel")
	}
}

// With every main panel hidden, the side panels still sit in the side column.
func TestSidePanelsWithEmptyMain(t *testing.T) {
	c, s := newLayoutCore(t)
	a := declaredLayout("trips")
	for i := range a.Panels {
		a.Panels[i].Hidden = a.Panels[i].ID != "rate"
		a.Panels[i].Side = a.Panels[i].ID == "rate"
	}
	c.setPage("trips", &a)
	_, html := drawn(t, s, httptest.NewRequest(http.MethodGet, "/trips?context="+c.viewTok, nil), "trips", "trips")
	if !regexp.MustCompile(`<div class="matter-main">\s*</div>\s*<div class="matter-side">\s*<section class="card panel" id="panel-rate">`).MatchString(html) {
		t.Fatal("the side panel is not in the side column")
	}
}

// With the review panel hidden, the Save expense panel shows the matter, amount, and
// description it would save, so no one saves an expense without seeing it.
func TestExpenseSaveShowsSummaryWhenReviewHidden(t *testing.T) {
	c, s := newLayoutCore(t)
	r := func() string {
		_, html := drawn(t, s, httptest.NewRequest(http.MethodGet, "/trips/t-1/expense?context="+c.viewTok, nil), "expense", "expense")
		return html
	}
	if strings.Contains(r(), `id="save-summary"`) {
		t.Fatal("summary shown while the review panel shows")
	}
	a := declaredLayout("expense")
	for i := range a.Panels {
		a.Panels[i].Hidden = a.Panels[i].ID == "review"
	}
	c.setPage("expense", &a)
	html := r()
	if !strings.Contains(html, `id="save-summary"`) || !strings.Contains(html, "$8.75") || strings.Contains(html, `id="panel-review"`) {
		t.Fatal("no summary with the save button while the review panel is hidden")
	}
}

// The page sets the core's color mode to follow the device, as the module's sheet does,
// so the core's cards turn dark when the text does.
func TestPageFollowsDeviceColorMode(t *testing.T) {
	c, s := newLayoutCore(t)
	_, html := drawn(t, s, httptest.NewRequest(http.MethodGet, "/trips?context="+c.viewTok, nil), "trips", "trips")
	if !strings.Contains(html, `<html lang="en" data-mode="device">`) {
		t.Fatal("the page does not set data-mode")
	}
}

// A context check that fails because the core is down or failing is an outage (502),
// not a missing sign-in (401); a refused token is still 401.
func TestVerifyOutageIsNotUnauthenticated(t *testing.T) {
	c, h := newAPICore(t)
	for status, want := range map[int]int{http.StatusInternalServerError: http.StatusBadGateway, http.StatusServiceUnavailable: http.StatusBadGateway,
		http.StatusUnauthorized: http.StatusUnauthorized} {
		c.verifyStatus = status
		if rec := c.send(h, "GET", "/api/layouts/trips", ""); rec.Code != want {
			t.Errorf("verify %d: answered %d, want %d", status, rec.Code, want)
		}
	}
	srv := httptest.NewServer(http.NotFoundHandler())
	srv.Close()
	h = New(Config{Core: srv.URL, Token: testToken(t, "module")}).Handler()
	req := httptest.NewRequest("GET", "/api/layouts/trips", nil)
	req.Header.Set(contextHeader, testToken(t, "ctx"))
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, req)
	if rec.Code != http.StatusBadGateway {
		t.Fatalf("unreachable core: %d", rec.Code)
	}
}

// A duplicate setup name on save and on rename is a 409 conflict, not an outage.
func TestSetupNameConflict(t *testing.T) {
	c, h := newAPICore(t)
	c.status = http.StatusConflict
	c.answer = `{"code":"conflict","message":"You already have a setup with that name."}`
	for _, path := range []string{"/api/layouts/trips/setups", "/api/layouts/trips/setups/0190e0a0-0000-7000-8000-0000000000aa/rename"} {
		rec := c.send(h, "POST", path, `{"name":"Court day"}`)
		var body map[string]string
		_ = json.Unmarshal(rec.Body.Bytes(), &body)
		if rec.Code != http.StatusConflict || body["code"] != "conflict" || body["message"] != "You already have a setup with that name." {
			t.Errorf("%s: %d %v", path, rec.Code, body)
		}
	}
}

// The caller's Idempotency-Key goes on to the core with each layout write, and the
// OpenAPI document lists it.
func TestLayoutIdempotencyKeyPassesThrough(t *testing.T) {
	c, h := newAPICore(t)
	c.answer = `{"acknowledged":true}`
	key := testToken(t, "key")
	req := httptest.NewRequest("POST", "/api/layouts/trips/panels/rate/hide", nil)
	req.Header.Set(contextHeader, c.viewTok)
	req.Header.Set(idemHeader, key)
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, req)
	if rec.Code != http.StatusOK || c.idemSent != key {
		t.Fatalf("%d, key passed: %v", rec.Code, c.idemSent == key)
	}
	d := doc(t)
	op := d["paths"].(map[string]any)["/api/layouts/{page}/panels/{panel}/{op}"].(map[string]any)["post"].(map[string]any)
	found := false
	for _, p := range op["parameters"].([]any) {
		pm := p.(map[string]any)
		found = found || pm["in"] == "header" && pm["name"] == idemHeader
	}
	if !found {
		t.Fatal("openapi.json does not list Idempotency-Key on layout writes")
	}
}

// No request schema in the OpenAPI document has "required": null, which JSON Schema
// refuses; every path parameter is declared.
func TestOpenAPISchemasAreValid(t *testing.T) {
	d := doc(t)
	var walk func(path string, v any)
	walk = func(path string, v any) {
		switch x := v.(type) {
		case map[string]any:
			for k, val := range x {
				if k == "required" && val == nil {
					t.Errorf("%s: required is null", path)
				}
				walk(path+"/"+k, val)
			}
		case []any:
			for _, val := range x {
				walk(path, val)
			}
		}
	}
	walk("", d)
	for path, methods := range d["paths"].(map[string]any) {
		for method, op := range methods.(map[string]any) {
			declared := map[string]bool{}
			if ps, ok := op.(map[string]any)["parameters"].([]any); ok {
				for _, p := range ps {
					pm := p.(map[string]any)
					if pm["in"] == "path" {
						declared[pm["name"].(string)] = true
					}
				}
			}
			for _, m := range pathParam.FindAllStringSubmatch(path, -1) {
				if !declared[m[firstGroup]] {
					t.Errorf("%s %s: path parameter %s is not declared", method, path, m[firstGroup])
				}
			}
		}
	}
}

func (c *layoutCore) setPage(page string, a *modulekit.LayoutArrangement) {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.pages[page] = a
}

func (c *layoutCore) callCount() int {
	c.mu.Lock()
	defer c.mu.Unlock()
	return len(c.calls)
}

func (c *layoutCore) callsSince(n int) []string {
	c.mu.Lock()
	defer c.mu.Unlock()
	return append([]string(nil), c.calls[n:]...)
}
