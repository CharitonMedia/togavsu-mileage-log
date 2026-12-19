package mileagelog

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"testing"
	"time"
)

// These tests cover the second module checkpoint: typed layout bodies, the core's rate
// limit, and the layout wait on writes.

// A layout body with a field of the wrong type, a field the call doesn't take, or a body
// that isn't an object is a validation error, and the core is never called. A null is
// the same as leaving the field out.
func TestLayoutBodyTypesAreChecked(t *testing.T) {
	c, h := newAPICore(t)
	c.answer = `{"acknowledged":true}`
	setup := "0190e0a0-0000-7000-8000-0000000000aa"
	for _, tc := range []struct{ path, body string }{
		{"/api/layouts/trips/reset", `{"setup_id":{"id":"` + setup + `"}}`},
		{"/api/layouts/trips/reset", `{"setup_id":["` + setup + `"]}`},
		{"/api/layouts/trips/reset", `{"setup_id":7}`},
		{"/api/layouts/trips/reset", `{"setupId":"` + setup + `"}`},
		{"/api/layouts/trips/reset", `["` + setup + `"]`},
		{"/api/layouts/trips/reset", `"` + setup + `"`},
		{"/api/layouts/trips/setups", `{"name":"Court day","default":"yes"}`},
		{"/api/layouts/trips/setups", `{"name":{"text":"Court day"}}`},
		{"/api/layouts/trips/panels/rate/hide", `{"past":false}`},
		{"/api/layouts/trips/role-layout", `{"role":["staff"]}`},
		{"/api/layouts/trips/setups/" + setup + "/apply", `{"setup_id":"` + setup + `"}`},
	} {
		n := c.calls
		rec := c.send(h, "POST", tc.path, tc.body)
		var body map[string]string
		_ = json.Unmarshal(rec.Body.Bytes(), &body)
		if rec.Code != http.StatusUnprocessableEntity || body["code"] != "validation_failed" || c.calls != n {
			t.Errorf("POST %s with a malformed body: %d %s, %d core calls", tc.path, rec.Code, body["code"], c.calls-n)
		}
	}
	// Null and typed fields go through.
	if rec := c.send(h, "POST", "/api/layouts/trips/reset", `{"setup_id":null}`); rec.Code != http.StatusOK || c.body != `{"setup_id":""}` {
		t.Errorf("null setup_id: %d sent %s", rec.Code, c.body)
	}
	if rec := c.send(h, "POST", "/api/layouts/trips/setups", `{"name":"Court day","default":false}`); rec.Code != http.StatusOK || !strings.Contains(c.body, `"default":false`) {
		t.Errorf("typed save: %d sent %s", rec.Code, c.body)
	}
}

// The core's rate limit is neither a missing sign-in nor an outage: 429 rate_limited,
// with the core's Retry-After, on the context check and on the layout call.
func TestRateLimitedIsItsOwnAnswer(t *testing.T) {
	limit := http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Retry-After", "7")
		writeJSON(w, http.StatusTooManyRequests, map[string]any{"code": "rate_limited", "message": "rate limit exceeded"})
	})
	for _, verify := range []bool{true, false} {
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			if r.URL.Path == "/api/v1/modules/"+ID+"/context-tokens/verify" && !verify {
				writeJSON(w, http.StatusOK, map[string]any{"viewer_user_id": "user-staff", "roles": []string{"staff"}})
				return
			}
			limit(w, r)
		}))
		h := New(Config{Core: srv.URL, Token: testToken(t, "module")}).Handler()
		for _, method := range []string{"GET", "POST"} {
			path := "/api/layouts/trips"
			if method == "POST" {
				path += "/reset"
			}
			req := httptest.NewRequest(method, path, nil)
			req.Header.Set(contextHeader, testToken(t, "ctx"))
			rec := httptest.NewRecorder()
			h.ServeHTTP(rec, req)
			var body map[string]string
			_ = json.Unmarshal(rec.Body.Bytes(), &body)
			if rec.Code != http.StatusTooManyRequests || body["code"] != "rate_limited" || rec.Header().Get("Retry-After") != "7" {
				t.Errorf("limited at verify=%v, %s: %d %s (Retry-After passed: %v)", verify, method, rec.Code, body["code"], rec.Header().Get("Retry-After") == "7")
			}
		}
		srv.Close()
	}
}

// A core that verifies the viewer, then takes a layout write and never answers: the JSON
// endpoints answer core_unavailable and the layout forms go back to the screen, each
// soon after layoutWait.
func TestLayoutWritesAreBounded(t *testing.T) {
	saved := layoutWait
	layoutWait = time.Duration(int64(one) * nanosPerSecond / int64(ten))
	t.Cleanup(func() { layoutWait = saved })
	release := make(chan struct{})
	viewTok := testToken(t, "ctx")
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
	s := New(Config{Core: srv.URL, Token: testToken(t, "module")})
	limit := layoutWait + time.Duration(two)*time.Second
	for _, tc := range []struct{ method, path, body string }{
		{"GET", "/api/layouts/trips", ""},
		{"POST", "/api/layouts/trips/panels/rate/hide", ""},
		{"POST", "/api/layouts/trips/setups", `{"name":"Court day"}`},
		{"POST", "/api/layouts/trips/reset", ""},
	} {
		req := httptest.NewRequest(tc.method, tc.path, strings.NewReader(tc.body))
		req.Header.Set("Content-Type", "application/json")
		req.Header.Set(contextHeader, viewTok)
		rec := httptest.NewRecorder()
		start := time.Now()
		s.Handler().ServeHTTP(rec, req)
		var body map[string]string
		_ = json.Unmarshal(rec.Body.Bytes(), &body)
		if took := time.Since(start); took > limit || rec.Code != http.StatusBadGateway || body["code"] != "core_unavailable" {
			t.Errorf("%s %s on a stalled core: %d %s after %s", tc.method, tc.path, rec.Code, body["code"], time.Since(start))
		}
	}
	start := time.Now()
	w := layoutPost(s, "panel", viewTok, "", url.Values{"context": {viewTok}, "page": {"trips"}, "back": {"/m/mileage-log/trips"}, "panel": {"rate"}, "op": {"hide"}})
	loc, _ := url.Parse(w.Header().Get("Location"))
	if took := time.Since(start); took > limit || w.Code != http.StatusSeeOther || loc == nil || loc.Path != "/m/mileage-log/trips" {
		t.Errorf("layout form on a stalled core: %d after %s", w.Code, took)
	}
}

// A core answer that names no panels draws the manifest's order, not an empty screen.
func TestEmptyLayoutAnswerFallsBack(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/api/v1/modules/"+ID+"/context-tokens/verify" {
			writeJSON(w, http.StatusOK, map[string]any{"viewer_user_id": "user-staff", "roles": []string{"staff"}})
			return
		}
		writeJSON(w, http.StatusOK, map[string]any{})
	}))
	t.Cleanup(srv.Close)
	s := New(Config{Core: srv.URL, Token: testToken(t, "module")})
	ids, _ := drawn(t, s, httptest.NewRequest(http.MethodGet, "/trips?context="+testToken(t, "ctx"), nil), "trips", "trips")
	if len(ids) == zero || ids[zero] != declaredIDs("trips")[zero] {
		t.Fatalf("empty core answer drew %v", ids)
	}
}
