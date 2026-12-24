package mileagelog

import (
	"net/http"
	"regexp"
	"strconv"
	"strings"

	"github.com/CharitonMedia/togavsu/pkg/modulekit"
)

// route is one page or JSON endpoint. Every JSON endpoint is listed in the module's
// OpenAPI document at /api/openapi.json, so an agent reaches what a person reaches. The
// core makes an agent tool from each operation there, named by its OperationID.
type route struct {
	Method      string
	Path        string
	OperationID string
	Summary     string
	// Body is the JSON request body's properties, by name; Required names the ones a
	// call must send. Both are empty for a call with no body.
	Body     map[string]any
	Required []string
	// Optional marks a body a call may leave out.
	Optional bool
	// Status is the answer on success.
	Status int
	// Idempotent marks a write that passes the caller's Idempotency-Key to the core.
	Idempotent bool
	Page       bool
	// FormFor marks a POST the page forms use in place of a method a form can't send.
	// It names the listed route ("DELETE /api/...") that runs the same handler, so the
	// document lists that one and not this.
	FormFor string
	h       func(http.ResponseWriter, *http.Request, viewer)
	// layoutDo is a layout endpoint's core call; layoutRoutes makes h from it.
	layoutDo func(lcall) (modulekit.LayoutArrangement, error)
	handler  http.HandlerFunc
}

// str is a string property for a request body.
func str(description string) map[string]any {
	return map[string]any{"type": "string", "description": description}
}

func (s *Server) routes() []route {
	rs := []route{
		// Pages.
		{Method: "GET", Path: "/trips", Summary: "Mileage Log: log a trip and list your trips", Page: true, h: s.tripsPage},
		{Method: "GET", Path: "/trips/{id}/expense", Summary: "Review a trip's expense before saving it", Page: true, h: s.expensePage},

		// JSON.
		{Method: "GET", Path: "/api/trips", OperationID: "listTrips", Status: http.StatusOK,
			Summary: "Your trips, newest first, with the firm's rate and each trip's amount. expense_unconfirmed marks a trip whose expense was sent and not confirmed: save it again to finish", h: s.listTrips},
		{Method: "POST", Path: "/api/trips", OperationID: "logTrip", Status: http.StatusCreated,
			Summary: "Log a trip: date (YYYY-MM-DD), matter_id, from, to, miles (up to two decimals), purpose",
			Body: map[string]any{
				"date":      str("The day of the trip, YYYY-MM-DD"),
				"matter_id": str("A matter the viewer can see"),
				"from":      str("Where the trip started, one line"),
				"to":        str("Where the trip went, one line"),
				"miles":     str("Miles driven, up to two decimals, such as 12.5"),
				"purpose":   str("Why the trip was made, one line"),
			},
			Required: []string{"date", "matter_id", "from", "to", "miles", "purpose"}, h: s.logTrip},
		{Method: "DELETE", Path: "/api/trips/{id}", OperationID: "deleteTrip", Status: http.StatusOK,
			Summary: "Delete a trip that is not yet an expense. A trip whose expense is not confirmed can't be deleted (conflict)", h: s.deleteTrip},
		{Method: "POST", Path: "/api/trips/{id}/delete", FormFor: "DELETE /api/trips/{id}",
			Summary: "Delete a trip that is not yet an expense (form post)", h: s.deleteTrip},
		{Method: "GET", Path: "/api/trips/{id}/quote", OperationID: "quoteTripExpense", Status: http.StatusOK,
			Summary: "What saving the trip as an expense would send: amount, description, expense types; nothing is saved. unconfirmed true means these values were already sent and not confirmed: they are fixed, with the expense_type_id and billable first sent", h: s.quoteAPI},
		{Method: "POST", Path: "/api/trips/{id}/expense", OperationID: "saveTripExpense", Status: http.StatusCreated,
			Summary: "Save the trip as an expense on its matter: expense_type_id, billable (default true), amount_cents (the amount you reviewed). If the answer is expense_unconfirmed (502), call it again: it checks Togavsu for the expense first and never adds it twice, using the values first sent",
			Body: map[string]any{
				"expense_type_id": str("One of the expense_types from quoteTripExpense"),
				"billable":        map[string]any{"type": "boolean", "description": "Bill the client for it; true when left out"},
				"amount_cents":    map[string]any{"type": "integer", "description": "The amount_cents from quoteTripExpense; if the firm's rate changed since, nothing is saved and the answer is a conflict. On an unconfirmed trip it must be the amount first sent"},
			},
			Required: []string{"expense_type_id"}, h: s.makeExpense},
	}
	for i := range rs {
		rs[i].handler = s.guard(rs[i].h)
	}
	// Screen layouts (layoutapi.go): the same viewer check, after the module knows it
	// can reach the core.
	for _, rt := range s.layoutRoutes() {
		rt.Idempotent = rt.Method != http.MethodGet
		rt.handler = s.layoutReady(s.guard(rt.h))
		rs = append(rs, rt)
	}
	rs = append(rs, route{Method: "GET", Path: "/api/openapi.json", Summary: "This document", handler: s.openapi},
		route{Method: "GET", Path: "/api/{$}", Summary: "API index", handler: s.openapi})
	return rs
}

var pathParam = regexp.MustCompile(`\{([a-z_]+)\}`)

// pathParameter describes one path parameter for the OpenAPI document.
func pathParameter(name string) map[string]any {
	schema := map[string]any{"type": "string"}
	desc := map[string]string{
		"id":       "The trip's id, from listTrips or logTrip",
		"page":     "The screen: trips (Mileage Log) or expense (Make expense)",
		"panel":    "A panel id, from getScreenLayout",
		"op":       "What to do with the panel",
		"setup_id": "A setup id from getScreenLayout's reset_options; the last one is the standard layout, the screen as it ships",
	}[name]
	switch name {
	case "page":
		schema["enum"] = layoutPageIDs()
	case "op":
		schema["enum"] = []string{modulekit.PanelHide, modulekit.PanelShow, modulekit.PanelUp, modulekit.PanelDown, modulekit.PanelSide, modulekit.PanelMain}
	}
	return map[string]any{"name": name, "in": "path", "required": true, "description": desc, "schema": schema}
}

// listed reports whether the OpenAPI document lists the route: every JSON endpoint but
// the document itself, the index, and the form posts.
func (rt route) listed() bool {
	return !rt.Page && rt.FormFor == "" && strings.HasPrefix(rt.Path, "/api/") && rt.Path != "/api/{$}" && rt.Path != "/api/openapi.json"
}

// openapi describes every JSON endpoint. Each takes the context token in the
// X-Togavsu-Context-Token header (or ?context=) and answers JSON. Paths are relative to
// the server url, /m/mileage-log.
func (s *Server) openapi(w http.ResponseWriter, r *http.Request) {
	paths := map[string]map[string]any{}
	for _, rt := range s.routes() {
		if !rt.listed() {
			continue
		}
		if paths[rt.Path] == nil {
			paths[rt.Path] = map[string]any{}
		}
		var params []map[string]any
		for _, m := range pathParam.FindAllStringSubmatch(rt.Path, -1) {
			params = append(params, pathParameter(m[firstGroup]))
		}
		op := map[string]any{
			"operationId": rt.OperationID,
			"summary":     rt.Summary,
			"responses": map[string]any{
				strconv.Itoa(rt.Status): map[string]any{"description": "OK", "content": map[string]any{
					"application/json": map[string]any{"schema": map[string]string{"type": "object"}}}},
				"default": map[string]string{"$ref": "#/components/responses/Error"},
			},
			"x-roles": expenseRoles,
		}
		if rt.Idempotent {
			params = append(params, map[string]any{"name": idemHeader, "in": "header", "required": false,
				"description": "Optional: send the same key again to repeat a write without making it twice",
				"schema":      map[string]any{"type": "string", "maxLength": idemKeyChars}})
		}
		if params != nil {
			op["parameters"] = params
		}
		if rt.Body != nil {
			schema := map[string]any{"type": "object", "properties": rt.Body}
			// JSON Schema wants required left out, never null, when no field is required.
			if len(rt.Required) > zero {
				schema["required"] = rt.Required
			}
			// A layout call refuses a field it doesn't take (readLayoutInput).
			if rt.layoutDo != nil {
				schema["additionalProperties"] = false
			}
			op["requestBody"] = map[string]any{"required": !rt.Optional, "content": map[string]any{"application/json": map[string]any{"schema": schema}}}
		}
		paths[rt.Path][strings.ToLower(rt.Method)] = op
	}
	writeJSON(w, http.StatusOK, map[string]any{
		"openapi": "3.1.0",
		"info": map[string]string{"title": "Togavsu Mileage Log", "version": Version,
			"description": "Agent API of the mileage-log Togavsu module, served by the core under /m/mileage-log/api/. Every call carries the viewer's X-Togavsu-Context-Token and acts only as that viewer can. Amounts are integer cents."},
		"servers": []map[string]string{{"url": Prefix}},
		"components": map[string]any{
			"securitySchemes": map[string]any{"context": map[string]string{"type": "apiKey", "in": "header", "name": contextHeader}},
			"responses": map[string]any{"Error": map[string]any{
				"description": "Refused. code is unauthenticated (401), forbidden (403, a layout change Togavsu allows only for admins), not_found (404, also for a role that can't add expenses), validation_failed (422), conflict (409, also a setup name already in use), layout_limit (409, the viewer has saved the most setups allowed for that screen), idempotency_conflict (409, an Idempotency-Key sent again with a different body), scope_denied (403, a layouts permission the firm hasn't approved), rate_limited (429, Togavsu is busy: try again after the Retry-After seconds), core_unavailable (502, also when Togavsu can't be reached to check the context token), or expense_unconfirmed (502, Togavsu didn't confirm a saved expense: call saveTripExpense again and it won't be added twice). A refusal from the core passes on its own code.",
				"content":     map[string]any{"application/json": map[string]any{"schema": map[string]string{"$ref": "#/components/schemas/Error"}}},
			}},
			"schemas": map[string]any{"Error": map[string]any{"type": "object", "required": []string{"code", "message"},
				"properties": map[string]any{"code": map[string]string{"type": "string"}, "message": map[string]string{"type": "string"}}}},
		},
		"security": []map[string][]string{{"context": {}}},
		"paths":    paths,
	})
}
