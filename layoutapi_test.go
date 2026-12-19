package mileagelog

import (
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
)

// testToken is a fake token made fresh for each run, so no token is ever written in the
// source.
func testToken(t *testing.T, label string) string {
	t.Helper()
	b := make([]byte, two*ten)
	if _, err := rand.Read(b); err != nil {
		t.Fatal(err)
	}
	return label + "-" + hex.EncodeToString(b)
}

// apiCore is a fake core for the layout endpoints: it verifies the viewer's context
// token as staff, records each layout call, and answers what the test sets.
type apiCore struct {
	mu                 sync.Mutex
	moduleTok, viewTok string
	method, path, body string
	ctxSent, authSent  string
	idemSent           string
	// verifyStatus, when set, is what the context-token check answers.
	verifyStatus int
	status       int
	answer       string
	calls        int
}

func (c *apiCore) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	c.mu.Lock()
	defer c.mu.Unlock()
	if r.URL.Path == "/api/v1/modules/"+ID+"/context-tokens/verify" {
		if c.verifyStatus != 0 {
			http.Error(w, "synthetic", c.verifyStatus)
			return
		}
		if r.Header.Get(contextHeader) != c.viewTok {
			http.Error(w, "no", http.StatusUnauthorized)
			return
		}
		writeJSON(w, http.StatusOK, map[string]any{"viewer_user_id": "user-staff", "roles": []string{"staff"}})
		return
	}
	raw, _ := io.ReadAll(r.Body)
	c.calls++
	c.method, c.path, c.body = r.Method, r.URL.Path, string(raw)
	c.ctxSent, c.authSent, c.idemSent = r.Header.Get(contextHeader), r.Header.Get("Authorization"), r.Header.Get(idemHeader)
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(c.status)
	_, _ = io.WriteString(w, c.answer)
}

func newAPICore(t *testing.T) (*apiCore, http.Handler) {
	t.Helper()
	c := &apiCore{moduleTok: testToken(t, "module"), viewTok: testToken(t, "ctx"), status: http.StatusOK}
	srv := httptest.NewServer(c)
	t.Cleanup(srv.Close)
	return c, New(Config{Core: srv.URL, Token: c.moduleTok}).Handler()
}

func (c *apiCore) send(h http.Handler, method, path, body string) *httptest.ResponseRecorder {
	var rd io.Reader
	if body != "" {
		rd = strings.NewReader(body)
	}
	req := httptest.NewRequest(method, path, rd)
	if body != "" {
		req.Header.Set("Content-Type", "application/json")
	}
	req.Header.Set(contextHeader, c.viewTok)
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, req)
	return rec
}

// Each layout endpoint calls the core's module layout API as the viewer, with the body
// the core expects, and answers the core's JSON unchanged.
func TestLayoutEndpointsCallTheCore(t *testing.T) {
	c, h := newAPICore(t)
	core := "/api/v1/modules/" + ID + "/layout-pages/trips"
	setup := "0190e0a0-0000-7000-8000-0000000000aa"
	for _, tc := range []struct {
		method, path, body string
		wantMethod, want   string
		wantBody           map[string]any
	}{
		{"GET", "/api/layouts/trips", "", "GET", core, nil},
		{"POST", "/api/layouts/trips/panels/trips/up", `{"past":"form"}`, "POST", core + "/panels/trips/up", map[string]any{"past": "form"}},
		{"POST", "/api/layouts/trips/panels/rate/hide", "", "POST", core + "/panels/rate/hide", map[string]any{"past": ""}},
		{"POST", "/api/layouts/trips/setups", `{"name":" Court day ","default":true}`, "POST", core + "/setups", map[string]any{"name": "Court day", "default": true}},
		{"POST", "/api/layouts/trips/setups/" + setup + "/apply", "", "POST", core + "/setups/" + setup + "/apply", nil},
		{"POST", "/api/layouts/trips/setups/" + setup + "/default", "", "POST", core + "/setups/" + setup + "/default", nil},
		{"POST", "/api/layouts/trips/setups/" + setup + "/rename", `{"name":"Office day"}`, "POST", core + "/setups/" + setup + "/rename", map[string]any{"name": "Office day"}},
		{"POST", "/api/layouts/trips/setups/" + setup + "/overwrite", "", "POST", core + "/setups/" + setup + "/overwrite", map[string]any{}},
		{"DELETE", "/api/layouts/trips/setups/" + setup, "", "DELETE", core + "/setups/" + setup, nil},
		{"POST", "/api/layouts/trips/reset", `{"setup_id":"` + setup + `"}`, "POST", core + "/reset", map[string]any{"setup_id": setup}},
		{"POST", "/api/layouts/expense/reset", "", "POST", "/api/v1/modules/" + ID + "/layout-pages/expense/reset", map[string]any{"setup_id": ""}},
		{"POST", "/api/layouts/trips/role-layout", `{"role":"staff"}`, "POST", core + "/role-layout", map[string]any{"role": "staff"}},
	} {
		c.answer = `{"acknowledged":true}`
		rec := c.send(h, tc.method, tc.path, tc.body)
		if rec.Code != http.StatusOK || strings.TrimSpace(rec.Body.String()) != c.answer || rec.Header().Get("Content-Type") != "application/json" {
			t.Errorf("%s %s = %d %q", tc.method, tc.path, rec.Code, rec.Body.String())
			continue
		}
		if c.method != tc.wantMethod || c.path != tc.want || c.ctxSent != c.viewTok || c.authSent != "Bearer "+c.moduleTok {
			t.Errorf("%s %s called %s %s (context passed: %v, module token: %v)", tc.method, tc.path, c.method, c.path, c.ctxSent == c.viewTok, c.authSent == "Bearer "+c.moduleTok)
		}
		var got map[string]any
		if c.body != "" {
			if err := json.Unmarshal([]byte(c.body), &got); err != nil {
				t.Errorf("%s %s sent %q", tc.method, tc.path, c.body)
			}
		}
		if tc.wantBody == nil && c.body != "" || tc.wantBody != nil && !sameJSON(got, tc.wantBody) {
			t.Errorf("%s %s sent body %s, want %v", tc.method, tc.path, c.body, tc.wantBody)
		}
	}
	// A full arrangement comes back as the core wrote it.
	c.answer = `{"page":"m.mileage-log.trips","panels":[{"id":"trips","hidden":false}],"can_save":true}`
	if rec := c.send(h, "GET", "/api/layouts/trips", ""); strings.TrimSpace(rec.Body.String()) != c.answer {
		t.Fatalf("arrangement: %s", rec.Body.String())
	}
}

func sameJSON(a, b map[string]any) bool {
	x, _ := json.Marshal(a)
	y, _ := json.Marshal(b)
	return string(x) == string(y)
}

// The core's refusals come back in the module's error shape with a fitting status and
// the core's message; a page the manifest doesn't declare is 404 without a core call.
func TestLayoutEndpointsMapRefusals(t *testing.T) {
	c, h := newAPICore(t)
	for _, tc := range []struct {
		coreStatus int
		code       string
		want       int
		wantCode   string
	}{
		{http.StatusBadRequest, "validation", http.StatusUnprocessableEntity, "validation_failed"},
		{http.StatusForbidden, "forbidden", http.StatusForbidden, "forbidden"},
		{http.StatusNotFound, "not_found", http.StatusNotFound, "not_found"},
		{http.StatusConflict, "layout_limit", http.StatusConflict, "layout_limit"},
		{http.StatusUnauthorized, "unauthenticated", http.StatusUnauthorized, "unauthenticated"},
		{http.StatusConflict, "conflict", http.StatusConflict, "conflict"},
		{http.StatusConflict, "idempotency_conflict", http.StatusConflict, "idempotency_conflict"},
		{http.StatusForbidden, "scope_denied", http.StatusForbidden, "scope_denied"},
	} {
		c.status = tc.coreStatus
		c.answer = `{"code":"` + tc.code + `","message":"Synthetic refusal."}`
		rec := c.send(h, "POST", "/api/layouts/trips/setups", `{"name":"Court day"}`)
		var body map[string]string
		_ = json.Unmarshal(rec.Body.Bytes(), &body)
		if rec.Code != tc.want || body["code"] != tc.wantCode || body["message"] != "Synthetic refusal." {
			t.Errorf("core %d %s: got %d %v", tc.coreStatus, tc.code, rec.Code, body)
		}
	}
	c.status = http.StatusOK
	n := c.calls
	for _, path := range []string{"/api/layouts/billing", "/api/layouts/m.mileage-log.trips"} {
		if rec := c.send(h, "GET", path, ""); rec.Code != http.StatusNotFound || c.calls != n {
			t.Errorf("GET %s = %d with %d core calls, want 404 and none", path, rec.Code, c.calls-n)
		}
	}
	if rec := c.send(h, "POST", "/api/layouts/nope/panels/rate/hide", ""); rec.Code != http.StatusNotFound || c.calls != n {
		t.Errorf("unknown page panel op = %d", rec.Code)
	}
}

// With no core address or token, the endpoints answer the module's usual "can't reach
// Togavsu" error and never panic.
func TestLayoutEndpointsWithNoCore(t *testing.T) {
	for _, cfg := range []Config{{}, {Core: "http://127.0.0.1:1"}, {Token: testToken(t, "module")}} {
		h := New(cfg).Handler()
		req := httptest.NewRequest("GET", "/api/layouts/trips", nil)
		req.Header.Set(contextHeader, testToken(t, "ctx"))
		rec := httptest.NewRecorder()
		h.ServeHTTP(rec, req)
		var body map[string]string
		_ = json.Unmarshal(rec.Body.Bytes(), &body)
		if rec.Code != http.StatusBadGateway || body["code"] != "core_unavailable" {
			t.Errorf("%+v: %d %v", cfg, rec.Code, body)
		}
	}
}
