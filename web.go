package mileagelog

import (
	"bytes"
	"encoding/json"
	"errors"
	"html/template"
	"io"
	"mime"
	"net/http"
	"net/url"
	"path"
	"strings"

	"github.com/CharitonMedia/togavsu/pkg/modulekit"
)

// The web layer: who is looking, how input is read, and how answers are written. Every
// screen action is a JSON endpoint under /api/ (served at /m/mileage-log/api/), and the
// screens' forms post to those same endpoints with a _return page, so an agent with a
// context token reaches exactly what a person reaches.

// viewer is the person (or agent) the core's context token names.
type viewer struct {
	UserID string
	Roles  []string
	Token  string
}

func (v viewer) has(roles ...string) bool {
	for _, have := range v.Roles {
		for _, want := range roles {
			if have == want {
				return true
			}
		}
	}
	return false
}

// expenseRoles are the roles the core's createExpense serves (its x-togavsu-access roles
// in api/openapi/v1/openapi.json: admin, attorney and staff; accountant read-only; client
// denied). Logging a trip is the first step of making an expense, so the module serves
// the same roles. The core still checks the role and the expense rules
// on every save; this gate only keeps the page from offering what the core would refuse.
var expenseRoles = []string{"admin", "attorney", "staff"}

func (v viewer) canExpense() bool { return v.has(expenseRoles...) }

// contextToken reads the frame's context token: the ?context= the core puts on every
// frame, a form field, or the header an agent sends.
func contextToken(r *http.Request) string {
	if t := r.URL.Query().Get("context"); t != "" {
		return t
	}
	if t := r.Header.Get(contextHeader); t != "" {
		return t
	}
	if isForm(r) {
		if err := r.ParseForm(); err == nil {
			return r.PostFormValue("context")
		}
	}
	return ""
}

func isForm(r *http.Request) bool {
	ct, _, _ := mime.ParseMediaType(r.Header.Get("Content-Type"))
	return ct == "application/x-www-form-urlencoded"
}

// errNoViewer is a request with no valid context token.
var errNoViewer = errors.New("open this page through Togavsu")

func (s *Server) viewer(r *http.Request) (viewer, error) {
	tok := contextToken(r)
	if tok == "" {
		return viewer{}, errNoViewer
	}
	var out struct {
		UserID string   `json:"viewer_user_id"`
		Roles  []string `json:"roles"`
	}
	if err := s.call(r.Context(), http.MethodPost, "/api/v1/modules/"+ID+"/context-tokens/verify", tok, "", nil, &out); err != nil {
		// Only the core's refusal of the token is a missing viewer. A core that can't be
		// reached, or fails with a 5xx, is an outage: the module's "can't reach Togavsu"
		// answer, so an agent retries instead of asking for a new token.
		// The core's request limit (429) is neither: the module's "busy, try again"
		// answer, so a valid viewer isn't told to sign in again.
		var ce *coreError
		if errors.As(err, &ce) && ce.Status >= http.StatusBadRequest && ce.Status < http.StatusInternalServerError && ce.Status != http.StatusTooManyRequests {
			return viewer{}, errNoViewer
		}
		return viewer{}, err
	}
	if out.UserID == "" {
		return viewer{}, errNoViewer
	}
	return viewer{UserID: out.UserID, Roles: out.Roles, Token: tok}, nil
}

// inputError is a refusal the module itself decides, with its HTTP status.
type inputError struct {
	Status int
	Code   string
	Msg    string
}

func (e *inputError) Error() string { return e.Msg }

func notFound() error {
	return &inputError{Status: http.StatusNotFound, Code: "not_found", Msg: "not found"}
}

func unprocessable(msg string) error {
	return &inputError{Status: http.StatusUnprocessableEntity, Code: "validation_failed", Msg: msg}
}

func conflict(msg string) error {
	return &inputError{Status: http.StatusConflict, Code: "conflict", Msg: msg}
}

// statusOf maps an error to the status and body the module answers with. A core 404 or
// 403 is the module's 404: the viewer can't see or change that record. A core
// validation or conflict passes through with the core's own words.
func statusOf(err error) (int, map[string]any) {
	var ue *unconfirmedError
	if errors.As(err, &ue) {
		return http.StatusBadGateway, map[string]any{"code": "expense_unconfirmed", "message": unconfirmedMessage}
	}
	var ie *inputError
	if errors.As(err, &ie) {
		return ie.Status, map[string]any{"code": ie.Code, "message": ie.Msg}
	}
	var ce *coreError
	if errors.As(err, &ce) {
		switch ce.Status {
		case http.StatusNotFound, http.StatusForbidden:
			return http.StatusNotFound, map[string]any{"code": "not_found", "message": "not found"}
		case http.StatusTooManyRequests:
			return ce.Status, map[string]any{"code": "rate_limited", "message": "Togavsu is busy. Try again in a moment."}
		case http.StatusUnprocessableEntity, http.StatusConflict, http.StatusBadRequest:
			msg := ce.Detail
			if msg == "" {
				msg = "Togavsu refused the expense"
			}
			return ce.Status, map[string]any{"code": ce.Code, "message": msg}
		}
	}
	if errors.Is(err, errNoViewer) {
		return http.StatusUnauthorized, map[string]any{"code": "unauthenticated", "message": errNoViewer.Error()}
	}
	return http.StatusBadGateway, map[string]any{"code": "core_unavailable", "message": "Mileage Log can't reach Togavsu right now"}
}

func writeJSON(w http.ResponseWriter, status int, v any) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(status)
	_ = json.NewEncoder(w).Encode(v)
}

// wantsPage reports the page a form post asked to go back to, or "".
func wantsPage(r *http.Request) string {
	if !isForm(r) {
		return ""
	}
	if err := r.ParseForm(); err != nil {
		return ""
	}
	ret := r.PostFormValue("_return")
	if !strings.HasPrefix(ret, "/") || strings.HasPrefix(ret, "//") || strings.Contains(ret, "..") || strings.Contains(ret, `\`) {
		return ""
	}
	return ret
}

// fail answers an error: a page for a form post or a page GET, JSON otherwise. The
// message names what was refused, never a value a person typed.
func (s *Server) fail(w http.ResponseWriter, r *http.Request, err error) {
	status, body := statusOf(err)
	var ce *coreError
	if errors.As(err, &ce) && ce.Status == http.StatusTooManyRequests && ce.RetryAfter != "" {
		w.Header().Set("Retry-After", ce.RetryAfter)
	}
	if status == http.StatusBadGateway {
		s.c.Log.Printf("mileage-log: %s %s: %v", r.Method, r.URL.Path, err)
	}
	if wantsPage(r) != "" || (r.Method == http.MethodGet && !strings.HasPrefix(r.URL.Path, "/api/")) {
		s.render(w, status, "error", map[string]any{"Status": status, "Body": body})
		return
	}
	writeJSON(w, status, body)
}

// done answers a successful write: back to the page a form named, or JSON.
func (s *Server) done(w http.ResponseWriter, r *http.Request, status int, v any, note string) {
	if ret := wantsPage(r); ret != "" {
		if u, err := url.Parse(ret); err == nil {
			q := u.Query()
			q.Set("context", contextToken(r))
			if note != "" {
				q.Set("note", note)
			}
			u.RawQuery = q.Encode()
			http.Redirect(w, r, Prefix+u.String(), http.StatusSeeOther)
			return
		}
	}
	writeJSON(w, status, v)
}

// guard verifies the viewer and answers 404 to a role the core's expense rules don't
// let make expenses.
func (s *Server) guard(h func(http.ResponseWriter, *http.Request, viewer)) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		r.Body = http.MaxBytesReader(w, r.Body, formBytes)
		v, err := s.viewer(r)
		if err != nil {
			s.fail(w, r, err)
			return
		}
		if !v.canExpense() {
			s.fail(w, r, notFound())
			return
		}
		h(w, r, v)
	}
}

// field reads one input: a JSON body's string or number, or a form field.
type input map[string]string

func readInput(r *http.Request) (input, error) {
	out := input{}
	ct, _, _ := mime.ParseMediaType(r.Header.Get("Content-Type"))
	if ct == "application/json" {
		var raw map[string]any
		if err := json.NewDecoder(io.LimitReader(r.Body, formBytes)).Decode(&raw); err != nil && !errors.Is(err, io.EOF) {
			return nil, unprocessable("the request body is not valid JSON")
		}
		for k, v := range raw {
			switch t := v.(type) {
			case string:
				out[k] = t
			case bool:
				if t {
					out[k] = "true"
				} else {
					out[k] = "false"
				}
			case json.Number, float64:
				b, _ := json.Marshal(t)
				out[k] = string(b)
			}
		}
		return out, nil
	}
	if err := r.ParseForm(); err != nil {
		return nil, unprocessable("the form could not be read")
	}
	for k, vs := range r.PostForm {
		if len(vs) > zero {
			out[k] = vs[len(vs)-one]
		}
	}
	return out, nil
}

// Pages.

var pages = template.Must(template.New("pages").Funcs(template.FuncMap{
	"link": func(ctx, p string, kv ...string) string {
		q := url.Values{"context": {ctx}}
		for i := zero; i+one < len(kv); i += two {
			if kv[i+one] != "" {
				q.Set(kv[i], kv[i+one])
			}
		}
		return Prefix + p + "?" + q.Encode()
	},
	"prefix":  func() string { return Prefix },
	"dollars": dollars,
	"miles":   milesText,
	"rate":    rateText,
	"deref":   func(p *int64) int64 { return *p },
}).ParseFS(pagesFS, "pages/*.html"))

// screen draws a page whose panels the viewer arranges: layoutPage is its layout_pages
// id, and each panel's body is the template <name>-<panel id>, given data.
func (s *Server) screen(w http.ResponseWriter, r *http.Request, name, layoutPage string, base *Base, data any) {
	sc, err := drawScreen(s.layout(r, layoutPage, base.Context), name, base, data)
	if err != nil {
		s.c.Log.Printf("mileage-log: page %s: %v", name, err)
		http.Error(w, "the page could not be drawn", http.StatusInternalServerError)
		return
	}
	base.Screen = sc
	s.render(w, http.StatusOK, name, data)
}

func (s *Server) render(w http.ResponseWriter, status int, name string, data any) {
	var buf bytes.Buffer
	if err := pages.ExecuteTemplate(&buf, name, data); err != nil {
		s.c.Log.Printf("mileage-log: page %s: %v", name, err)
		http.Error(w, "the page could not be drawn", http.StatusInternalServerError)
		return
	}
	w.Header().Set("Content-Type", "text/html; charset=utf-8")
	w.Header().Set("Content-Security-Policy", "default-src 'none'; style-src 'self'; script-src 'self'; img-src 'self'; form-action 'self'; base-uri 'none'")
	w.Header().Set("Cache-Control", "no-store")
	w.WriteHeader(status)
	_, _ = w.Write(buf.Bytes())
}

// static serves the one stylesheet and the one script; no outside assets.
func (s *Server) static(w http.ResponseWriter, r *http.Request) {
	name := path.Base(r.PathValue("name"))
	if name != "style.css" && name != "app.js" {
		http.NotFound(w, r)
		return
	}
	b, err := pagesFS.ReadFile("pages/" + name)
	if err != nil {
		http.NotFound(w, r)
		return
	}
	if strings.HasSuffix(name, ".css") {
		w.Header().Set("Content-Type", "text/css; charset=utf-8")
	} else {
		w.Header().Set("Content-Type", "text/javascript; charset=utf-8")
	}
	_, _ = w.Write(b)
}

// Base is what every page template gets.
type Base struct {
	Title   string
	Context string
	CSRF    string
	Note    string
	// Screen is the page's panels in the viewer's order (layouts.go).
	Screen *drawnScreen
	// shown is which panels the viewer's layout shows, set before the panels are drawn.
	shown map[string]bool
}

// Shows reports whether the viewer's layout of this screen shows panel, so one panel
// can repeat what a hidden one would have said.
func (b Base) Shows(panel string) bool { return b.shown[panel] }

func (s *Server) base(r *http.Request, v viewer, title string) Base {
	return Base{Title: title, Context: v.Token, CSRF: r.Header.Get(modulekit.FrameSessionCSRFHeader), Note: notes[r.URL.Query().Get("note")]}
}

// notes are the fixed lines a page shows after a form post; the query names one by key
// so nothing a person typed ever comes back through a URL.
var notes = map[string]string{
	"logged":   "Trip logged.",
	"deleted":  "Trip deleted.",
	"expensed": "Expense saved on the matter.",
}
