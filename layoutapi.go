package mileagelog

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"io"
	"mime"
	"net/http"
	"sort"
	"strconv"
	"strings"

	"github.com/CharitonMedia/togavsu/pkg/modulekit"
)

// Agent endpoints for screen layouts. Each Customize action on a screen (move, hide,
// show, save a setup, open one, reset, and an admin's starting layout) is also a JSON
// call under /api/layouts/, so an agent can arrange a screen for the person whose
// context token it sends. The module passes the call to the core's module layout API as
// that person and answers the core's JSON as the core sent it. The core decides who may
// do what; this file only checks the page is one the manifest declares.

// layoutRoutes are the layout endpoints, for the route table.
func (s *Server) layoutRoutes() []route {
	setupPath := "/api/layouts/{page}/setups/{setup_id}"
	rs := []route{
		{Method: "GET", Path: "/api/layouts/{page}", OperationID: "getScreenLayout", Status: http.StatusOK,
			Summary:  "How the viewer has arranged a screen: its panels in order, with hidden ones, and the viewer's saved setups",
			layoutDo: func(c lcall) (modulekit.LayoutArrangement, error) { return c.lc.Arrangement(c.ctx, c.tok, c.page) }},
		{Method: "POST", Path: "/api/layouts/{page}/panels/{panel}/{op}", OperationID: "changeScreenPanel", Status: http.StatusOK,
			Summary:  "Move, hide, or show one panel of a screen for the viewer: op is hide, show, up, down, side, or main",
			Body:     map[string]any{"past": str("Optional: the shown panel to move past, from getScreenLayout")},
			Optional: true,
			layoutDo: func(c lcall) (modulekit.LayoutArrangement, error) {
				return c.lc.PanelOp(c.ctx, c.tok, c.page, c.r.PathValue("panel"), c.r.PathValue("op"), c.in["past"])
			}},
		{Method: "POST", Path: "/api/layouts/{page}/setups", OperationID: "saveScreenSetup", Status: http.StatusOK,
			Summary: "Save the viewer's current arrangement of a screen as a named setup",
			Body: map[string]any{
				"name":    str("The setup's name, one line"),
				"default": map[string]any{"type": "boolean", "description": "Make it the viewer's default for this screen"},
			},
			Required: []string{"name"},
			layoutDo: func(c lcall) (modulekit.LayoutArrangement, error) {
				return c.lc.SaveSetup(c.ctx, c.tok, c.page, strings.TrimSpace(c.in["name"]), c.in["default"] == "true")
			}},
		{Method: "POST", Path: setupPath + "/apply", OperationID: "openScreenSetup", Status: http.StatusOK,
			Summary: "Open one of the viewer's saved setups of a screen, or the standard layout (the last of getScreenLayout's reset_options)",
			Body:    map[string]any{}, Optional: true,
			layoutDo: func(c lcall) (modulekit.LayoutArrangement, error) {
				return c.lc.ApplySetup(c.ctx, c.tok, c.page, c.setup())
			}},
		{Method: "POST", Path: setupPath + "/default", OperationID: "defaultScreenSetup", Status: http.StatusOK,
			Summary: "Make a saved setup the viewer's default for a screen and open it",
			Body:    map[string]any{}, Optional: true,
			layoutDo: func(c lcall) (modulekit.LayoutArrangement, error) {
				return c.lc.DefaultSetup(c.ctx, c.tok, c.page, c.setup())
			}},
		{Method: "POST", Path: setupPath + "/rename", OperationID: "renameScreenSetup", Status: http.StatusOK,
			Summary:  "Rename one of the viewer's saved setups of a screen",
			Body:     map[string]any{"name": str("The new name, one line")},
			Required: []string{"name"},
			layoutDo: func(c lcall) (modulekit.LayoutArrangement, error) {
				return c.lc.RenameSetup(c.ctx, c.tok, c.page, strings.TrimSpace(c.in["name"]), c.setup())
			}},
		{Method: "POST", Path: setupPath + "/overwrite", OperationID: "overwriteScreenSetup", Status: http.StatusOK,
			Summary: "Replace a saved setup with the viewer's current arrangement of the screen",
			Body:    map[string]any{}, Optional: true,
			layoutDo: func(c lcall) (modulekit.LayoutArrangement, error) {
				return c.lc.OverwriteSetup(c.ctx, c.tok, c.page, c.setup())
			}},
		{Method: "DELETE", Path: setupPath, OperationID: "deleteScreenSetup", Status: http.StatusOK,
			Summary: "Delete one of the viewer's saved setups of a screen",
			layoutDo: func(c lcall) (modulekit.LayoutArrangement, error) {
				return c.lc.DeleteSetup(c.ctx, c.tok, c.page, c.setup())
			}},
		{Method: "POST", Path: "/api/layouts/{page}/reset", OperationID: "resetScreenLayout", Status: http.StatusOK,
			Summary: "Put a screen back to a setup exactly as it was saved: setup_id, or left out for the viewer's default, else the standard layout",
			Body:    map[string]any{"setup_id": str("Optional: a setup id from getScreenLayout's reset_options")}, Optional: true,
			layoutDo: func(c lcall) (modulekit.LayoutArrangement, error) {
				return c.lc.Reset(c.ctx, c.tok, c.page, modulekit.ID(c.in["setup_id"]))
			}},
		{Method: "POST", Path: "/api/layouts/{page}/role-layout", OperationID: "setScreenRoleLayout", Status: http.StatusOK,
			Summary:  "Save the viewer's current arrangement as the layout a role starts from. Togavsu allows this for admins only",
			Body:     map[string]any{"role": str("The role, such as staff or attorney, from getScreenLayout's roles")},
			Required: []string{"role"},
			layoutDo: func(c lcall) (modulekit.LayoutArrangement, error) {
				return c.lc.SetRoleLayout(c.ctx, c.tok, c.page, c.in["role"])
			}},
	}
	for i := range rs {
		rs[i].h = s.layoutCall(rs[i].Body, rs[i].layoutDo)
	}
	return rs
}

// lcall is one layout call: the viewer's context token, the page, the request and its
// body, and a layout client that records the core's answer.
type lcall struct {
	ctx  context.Context
	r    *http.Request
	tok  string
	page string
	in   input
	lc   modulekit.LayoutClient
}

func (c lcall) setup() modulekit.ID { return modulekit.ID(c.r.PathValue("setup_id")) }

// layoutPageIDs are the page ids the manifest declares, sorted.
func layoutPageIDs() []string {
	declaredLayout("")
	var ids []string
	for id := range declaredPages {
		if id != "" {
			ids = append(ids, id)
		}
	}
	sort.Strings(ids)
	return ids
}

// layoutCall makes one layout endpoint: it checks the page, reads the body against the
// fields the route declares (body, as in the OpenAPI document), calls the core as the
// viewer within layoutWait, and answers the core's JSON unchanged.
func (s *Server) layoutCall(body map[string]any, do func(lcall) (modulekit.LayoutArrangement, error)) func(http.ResponseWriter, *http.Request, viewer) {
	return func(w http.ResponseWriter, r *http.Request, v viewer) {
		page := r.PathValue("page")
		declaredLayout(page)
		if _, ok := declaredPages[page]; !ok {
			s.fail(w, r, notFound())
			return
		}
		in := input{}
		if r.Method == http.MethodPost {
			var err error
			if in, err = readLayoutInput(r, body); err != nil {
				s.fail(w, r, err)
				return
			}
		}
		rec := &coreAnswer{key: r.Header.Get(idemHeader)}
		lc := s.layoutClient()
		lc.HTTP = rec.client(s.c.HTTP)
		// A core that takes the call and never answers gets layoutWait, then the agent
		// gets the module's "can't reach Togavsu" answer to retry.
		ctx, cancel := context.WithTimeout(r.Context(), layoutWait)
		defer cancel()
		if _, err := do(lcall{ctx: ctx, r: r, tok: v.Token, page: page, in: in, lc: lc}); err != nil {
			if ra := rec.retryAfter; ra != "" {
				w.Header().Set("Retry-After", ra)
			}
			s.failLayout(w, r, err, rec.body)
			return
		}
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(http.StatusOK)
		_, _ = w.Write(rec.body)
	}
}

// layoutErrors are the status and code an agent gets for each of the core's layout
// refusals (modulekit.Code), in the module's error shape.
var layoutErrors = map[string]struct {
	status int
	code   string
}{
	"validation":      {http.StatusUnprocessableEntity, "validation_failed"},
	"forbidden":       {http.StatusForbidden, "forbidden"},
	"not_found":       {http.StatusNotFound, "not_found"},
	"layout_limit":    {http.StatusConflict, "layout_limit"},
	"unauthenticated": {http.StatusUnauthorized, "unauthenticated"},
	// A setup saved or renamed to a name the viewer already uses.
	"conflict": {http.StatusConflict, "conflict"},
	// An Idempotency-Key used before with a different body.
	"idempotency_conflict": {http.StatusConflict, "idempotency_conflict"},
	// The module lacks a layouts permission the firm hasn't approved.
	"scope_denied": {http.StatusForbidden, "scope_denied"},
	// The core's per-token request limit: try again after Retry-After.
	"rate_limited": {http.StatusTooManyRequests, "rate_limited"},
}

// failLayout answers a refused layout call in the module's error shape, with the core's
// message (raw is the core's answer), which is written for the person. A failure with no
// layout code, such as a core that can't be reached, gets the module's usual answer.
func (s *Server) failLayout(w http.ResponseWriter, r *http.Request, err error, raw []byte) {
	e, ok := layoutErrors[modulekit.Code(err)]
	if !ok {
		s.fail(w, r, err)
		return
	}
	var problem struct {
		Message string `json:"message"`
		Detail  string `json:"detail"`
	}
	_ = json.Unmarshal(raw, &problem)
	msg := strings.TrimSpace(problem.Message)
	if msg == "" {
		msg = strings.TrimSpace(problem.Detail)
	}
	if msg == "" {
		msg = "Togavsu refused the layout change"
	}
	writeJSON(w, e.status, map[string]any{"code": e.code, "message": msg})
}

// layoutReady answers the module's usual "can't reach Togavsu" error when it has no
// core address or token, before anything else.
func (s *Server) layoutReady(h http.HandlerFunc) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		if strings.TrimSpace(s.c.Core) == "" || strings.TrimSpace(s.c.Token) == "" {
			writeJSON(w, http.StatusBadGateway, map[string]any{"code": "core_unavailable", "message": "Mileage Log can't reach Togavsu right now"})
			return
		}
		h(w, r)
	}
}

// idemHeader is the header that makes a repeated write return the first answer.
const idemHeader = "Idempotency-Key"

// coreAnswer keeps the body of the core's last answer, so the endpoint can send it on
// as the core wrote it (a write with layouts:write alone answers {"acknowledged": true}).
// key is the caller's Idempotency-Key, passed on to the core so a retried write is
// replayed there and not made twice.
type coreAnswer struct {
	body []byte
	key  string
	// retryAfter is the core's Retry-After on a refusal, passed on to the caller.
	retryAfter string
}

func (a *coreAnswer) client(base *http.Client) *http.Client {
	c := http.Client{}
	if base != nil {
		c = *base
	}
	next := c.Transport
	if next == nil {
		next = http.DefaultTransport
	}
	c.Transport = roundTrip(func(req *http.Request) (*http.Response, error) {
		if a.key != "" && req.Method != http.MethodGet {
			req = req.Clone(req.Context())
			req.Header.Set(idemHeader, a.key)
		}
		res, err := next.RoundTrip(req)
		if err != nil {
			return nil, err
		}
		raw, err := io.ReadAll(io.LimitReader(res.Body, formBytes))
		_ = res.Body.Close()
		if err != nil {
			return nil, err
		}
		a.body = raw
		a.retryAfter = res.Header.Get("Retry-After")
		res.Body = io.NopCloser(bytes.NewReader(raw))
		return res, nil
	})
	return &c
}

type roundTrip func(*http.Request) (*http.Response, error)

func (f roundTrip) RoundTrip(r *http.Request) (*http.Response, error) { return f(r) }

// Layout request bodies. Each field is checked against the type the route declares
// (string or boolean), and a field the route doesn't declare is refused, so a malformed
// call is a validation error and never a different layout change: a reset with an
// object for setup_id would otherwise reset to the default. A null is the same as
// leaving the field out.

// errLayoutBody is a layout body that isn't a JSON object.
var errLayoutBody = unprocessable("the request body must be a JSON object")

// fieldType is the JSON type a route's body schema gives a field.
func fieldType(body map[string]any, name string) (string, bool) {
	f, ok := body[name].(map[string]any)
	if !ok {
		return "", false
	}
	t, _ := f["type"].(string)
	return t, true
}

// readLayoutInput reads a layout call's body (JSON or a form) into input, checking each
// field against body. Booleans come out as "true" or "false".
func readLayoutInput(r *http.Request, body map[string]any) (input, error) {
	out := input{}
	ct, _, _ := mime.ParseMediaType(r.Header.Get("Content-Type"))
	if ct != "application/json" {
		if err := r.ParseForm(); err != nil {
			return nil, unprocessable("the form could not be read")
		}
		for k, vs := range r.PostForm {
			if k == modulekit.ContextParam || k == "csrf" || strings.HasPrefix(k, "_") || len(vs) == zero {
				continue
			}
			t, ok := fieldType(body, k)
			if !ok {
				return nil, unprocessable("this call takes no field " + strconv.Quote(k))
			}
			v := vs[len(vs)-one]
			if t == "boolean" {
				switch v {
				case "true", "on":
					v = "true"
				case "false", "":
					v = "false"
				default:
					return nil, unprocessable(k + " must be true or false")
				}
			}
			out[k] = v
		}
		return out, nil
	}
	var raw any
	dec := json.NewDecoder(io.LimitReader(r.Body, formBytes))
	if err := dec.Decode(&raw); err != nil {
		if errors.Is(err, io.EOF) {
			return out, nil
		}
		return nil, unprocessable("the request body is not valid JSON")
	}
	if raw == nil {
		return out, nil
	}
	obj, ok := raw.(map[string]any)
	if !ok {
		return nil, errLayoutBody
	}
	for k, v := range obj {
		t, ok := fieldType(body, k)
		if !ok {
			return nil, unprocessable("this call takes no field " + strconv.Quote(k))
		}
		if v == nil {
			continue
		}
		switch t {
		case "boolean":
			b, ok := v.(bool)
			if !ok {
				return nil, unprocessable(k + " must be true or false")
			}
			out[k] = strconv.FormatBool(b)
		default:
			sv, ok := v.(string)
			if !ok {
				return nil, unprocessable(k + " must be a string")
			}
			out[k] = sv
		}
	}
	return out, nil
}
