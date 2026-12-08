package mileagelog

import (
	"net/http"
	"regexp"
	"sort"
	"strings"
)

// route is one page or JSON endpoint. Every JSON endpoint is listed in the module's
// OpenAPI document at /api/openapi.json, so an agent reaches what a person reaches.
type route struct {
	Method  string
	Path    string
	Summary string
	Page    bool
	h       func(http.ResponseWriter, *http.Request, viewer)
	handler http.HandlerFunc
}

func (s *Server) routes() []route {
	rs := []route{
		// Pages.
		{Method: "GET", Path: "/trips", Summary: "Mileage Log: log a trip and list your trips", Page: true, h: s.tripsPage},
		{Method: "GET", Path: "/trips/{id}/expense", Summary: "Review a trip's expense before saving it", Page: true, h: s.expensePage},

		// JSON.
		{Method: "GET", Path: "/api/trips", Summary: "Your trips, newest first, with the firm's rate and each trip's amount", h: s.listTrips},
		{Method: "POST", Path: "/api/trips", Summary: "Log a trip: date (YYYY-MM-DD), matter_id, from, to, miles (up to two decimals), purpose", h: s.logTrip},
		{Method: "DELETE", Path: "/api/trips/{id}", Summary: "Delete a trip that is not yet an expense", h: s.deleteTrip},
		{Method: "POST", Path: "/api/trips/{id}/delete", Summary: "Delete a trip that is not yet an expense (form post)", h: s.deleteTrip},
		{Method: "GET", Path: "/api/trips/{id}/quote", Summary: "What saving the trip as an expense would send: amount, description, expense types; nothing is saved", h: s.quoteAPI},
		{Method: "POST", Path: "/api/trips/{id}/expense", Summary: "Save the trip as an expense on its matter: expense_type_id, billable (default true), amount_cents (the amount you reviewed)", h: s.makeExpense},
	}
	for i := range rs {
		rs[i].handler = s.guard(rs[i].h)
	}
	rs = append(rs, route{Method: "GET", Path: "/api/openapi.json", Summary: "This document", handler: s.openapi},
		route{Method: "GET", Path: "/api/{$}", Summary: "API index", handler: s.openapi})
	return rs
}

var pathParam = regexp.MustCompile(`\{([a-z_]+)\}`)

// openapi describes every JSON endpoint. Each takes the context token in the
// X-Togavsu-Context-Token header (or ?context=) and answers JSON.
func (s *Server) openapi(w http.ResponseWriter, r *http.Request) {
	paths := map[string]map[string]any{}
	for _, rt := range s.routes() {
		if rt.Page || !strings.HasPrefix(rt.Path, "/api/") || rt.Path == "/api/{$}" || rt.Path == "/api/openapi.json" {
			continue
		}
		p := Prefix + rt.Path
		if paths[p] == nil {
			paths[p] = map[string]any{}
		}
		var params []map[string]any
		for _, m := range pathParam.FindAllStringSubmatch(rt.Path, -1) {
			params = append(params, map[string]any{"name": m[firstGroup], "in": "path", "required": true, "schema": map[string]string{"type": "string"}})
		}
		op := map[string]any{"summary": rt.Summary, "responses": map[string]any{"200": map[string]string{"description": "JSON"}},
			"x-roles": expenseRoles}
		if params != nil {
			op["parameters"] = params
		}
		paths[p][strings.ToLower(rt.Method)] = op
	}
	keys := make([]string, zero, len(paths))
	for k := range paths {
		keys = append(keys, k)
	}
	sort.Strings(keys)
	writeJSON(w, http.StatusOK, map[string]any{
		"openapi": "3.1.0",
		"info":    map[string]string{"title": "Togavsu Mileage Log", "version": Version},
		"components": map[string]any{"securitySchemes": map[string]any{"context": map[string]string{
			"type": "apiKey", "in": "header", "name": contextHeader}}},
		"security": []map[string][]string{{"context": {}}},
		"paths":    paths,
	})
}
