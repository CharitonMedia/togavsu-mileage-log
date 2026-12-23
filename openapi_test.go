package mileagelog

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
)

// The OpenAPI document must list every JSON endpoint, because the core makes an agent
// tool from each operation in it. An endpoint missing from it is one an agent can't call.

// doc fetches the served document, with no context token.
func doc(t *testing.T) map[string]any {
	t.Helper()
	rec := httptest.NewRecorder()
	New(Config{}).Handler().ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/api/openapi.json", nil))
	if rec.Code != http.StatusOK || rec.Header().Get("Content-Type") != "application/json" {
		t.Fatalf("openapi.json: %d %q", rec.Code, rec.Header().Get("Content-Type"))
	}
	var d map[string]any
	if err := json.Unmarshal(rec.Body.Bytes(), &d); err != nil {
		t.Fatal(err)
	}
	return d
}

func TestOpenAPIListsEveryEndpoint(t *testing.T) {
	d := doc(t)
	servers, _ := d["servers"].([]any)
	if len(servers) != 1 || servers[0].(map[string]any)["url"] != Prefix {
		t.Fatalf("servers: %v, want one with url %s", d["servers"], Prefix)
	}
	ops := map[string]map[string]any{}
	for path, methods := range d["paths"].(map[string]any) {
		for method, op := range methods.(map[string]any) {
			ops[strings.ToUpper(method)+" "+path] = op.(map[string]any)
		}
	}
	registered := map[string]bool{}
	for _, rt := range New(Config{}).routes() {
		key := rt.Method + " " + rt.Path
		registered[key] = true
		switch {
		case !strings.HasPrefix(rt.Path, "/api/") || rt.Path == "/api/openapi.json" || rt.Path == "/api/{$}":
		case rt.FormFor != "":
			if ops[rt.FormFor] == nil {
				t.Errorf("%s is a form post for %s, which openapi.json doesn't list", key, rt.FormFor)
			}
		case ops[key] == nil:
			t.Errorf("%s is registered but missing from openapi.json", key)
		}
	}
	seen := map[string]string{}
	for key, op := range ops {
		if !registered[key] {
			t.Errorf("openapi.json lists %s, which the module doesn't serve", key)
		}
		id, _ := op["operationId"].(string)
		summary, _ := op["summary"].(string)
		if id == "" || summary == "" {
			t.Errorf("%s needs an operationId and a summary", key)
		}
		if other, dup := seen[id]; dup {
			t.Errorf("%s and %s share operationId %q", key, other, id)
		}
		seen[id] = key
		if strings.HasPrefix(key, "POST ") && op["requestBody"] == nil {
			t.Errorf("%s has no request body schema", key)
		}
		if strings.Contains(key, "{id}") && op["parameters"] == nil {
			t.Errorf("%s has no id parameter", key)
		}
	}
	// Five trip operations and ten screen layout operations.
	if len(ops) != 15 {
		t.Errorf("openapi.json lists %d operations, want 15: %v", len(ops), seen)
	}
}

// fakeCore answers only the context-token check: "client-token" is a client sign-in and
// "accountant-token" an accountant. Anything else is refused.
func fakeCore(t *testing.T) *httptest.Server {
	t.Helper()
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("Authorization") != "Bearer module-token" || r.URL.Path != "/api/v1/modules/"+ID+"/context-tokens/verify" {
			http.Error(w, "no", http.StatusUnauthorized)
			return
		}
		role := map[string]string{"client-token": "client", "accountant-token": "accountant"}[r.Header.Get(contextHeader)]
		if role == "" {
			http.Error(w, "no", http.StatusUnauthorized)
			return
		}
		_ = json.NewEncoder(w).Encode(map[string]any{"viewer_user_id": "u-" + role, "roles": []string{role}})
	}))
	t.Cleanup(srv.Close)
	return srv
}

// Every listed endpoint refuses a missing or forged context token (401) and a role that
// can't add expenses (404) before it reads the database or calls the core again. The
// acceptance tests run each one's success on a real core.
func TestOpenAPIEndpointsRefuse(t *testing.T) {
	h := New(Config{Core: fakeCore(t).URL, Token: "module-token"}).Handler()
	trip := "/api/trips/0190e0a0-0000-7000-8000-000000000001"
	for _, tc := range []struct{ method, path string }{
		{"GET", "/api/trips"}, {"POST", "/api/trips"}, {"DELETE", trip}, {"GET", trip + "/quote"}, {"POST", trip + "/expense"},
		{"GET", "/api/layouts/trips"}, {"POST", "/api/layouts/trips/panels/rate/hide"}, {"POST", "/api/layouts/trips/setups"},
		{"POST", "/api/layouts/trips/setups/x/apply"}, {"POST", "/api/layouts/trips/setups/x/default"}, {"POST", "/api/layouts/trips/setups/x/rename"},
		{"POST", "/api/layouts/trips/setups/x/overwrite"}, {"DELETE", "/api/layouts/trips/setups/x"}, {"POST", "/api/layouts/trips/reset"},
		{"POST", "/api/layouts/trips/role-layout"},
	} {
		for token, want := range map[string]int{"": http.StatusUnauthorized, "forged": http.StatusUnauthorized,
			"client-token": http.StatusNotFound, "accountant-token": http.StatusNotFound} {
			req := httptest.NewRequest(tc.method, tc.path, strings.NewReader(`{}`))
			req.Header.Set("Content-Type", "application/json")
			if token != "" {
				req.Header.Set(contextHeader, token)
			}
			rec := httptest.NewRecorder()
			h.ServeHTTP(rec, req)
			if rec.Code != want || rec.Header().Get("Content-Type") != "application/json" {
				t.Errorf("%s %s as %q = %d %s, want %d", tc.method, tc.path, token, rec.Code, rec.Header().Get("Content-Type"), want)
			}
		}
	}
}
