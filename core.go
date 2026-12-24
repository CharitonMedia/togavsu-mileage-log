package mileagelog

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"sort"
	"strings"

	"github.com/CharitonMedia/togavsu-mileage-log/internal/modkit"
)

// The core API client. Every call carries the module token. A call a person's screen
// triggers also carries that person's context token, so the core answers exactly what
// that person may see and do, and records the person as the one who did it.

// contextHeader carries a frame's context token on the module's calls to the core.
const contextHeader = "X-Togavsu-Context-Token"

// coreError is a non-success answer from the core, with its Problem code.
type coreError struct {
	Status int
	Code   string
	Detail string
	Path   string
	// RetryAfter is the core's Retry-After header on a rate_limited refusal.
	RetryAfter string
}

func (e *coreError) Error() string {
	return fmt.Sprintf("core %s: %d %s %s", e.Path, e.Status, e.Code, e.Detail)
}

func readProblem(resp *http.Response, path string) error {
	raw, _ := io.ReadAll(io.LimitReader(resp.Body, formBytes))
	var p struct {
		Code    string `json:"code"`
		Detail  string `json:"detail"`
		Message string `json:"message"`
	}
	_ = json.Unmarshal(raw, &p)
	if p.Detail == "" {
		p.Detail = p.Message
	}
	return &coreError{Status: resp.StatusCode, Code: p.Code, Detail: p.Detail, Path: path, RetryAfter: resp.Header.Get("Retry-After")}
}

// success reports a 2xx status.
func success(code int) bool { return code >= http.StatusOK && code < http.StatusMultipleChoices }

// call sends one call to the core and decodes the JSON answer into out. key, when set,
// is the Idempotency-Key, so a repeated write returns the first answer.
func (s *Server) call(ctx context.Context, method, path, tok, key string, body, out any) error {
	var rd io.Reader
	if body != nil {
		raw, err := json.Marshal(body)
		if err != nil {
			return err
		}
		rd = bytes.NewReader(raw)
	}
	req, err := http.NewRequestWithContext(ctx, method, strings.TrimRight(s.c.Core, "/")+path, rd)
	if err != nil {
		return err
	}
	req.Header.Set("Authorization", "Bearer "+s.c.Token)
	if body != nil {
		req.Header.Set("Content-Type", "application/json")
	}
	if tok != "" {
		req.Header.Set(contextHeader, tok)
	}
	if method != http.MethodGet {
		if key == "" {
			key = modkit.NewID(s.c.Now().UnixMilli())
		}
		req.Header.Set("Idempotency-Key", key)
	}
	resp, err := s.c.HTTP.Do(req)
	if err != nil {
		return err
	}
	defer resp.Body.Close()
	if !success(resp.StatusCode) {
		return readProblem(resp, path)
	}
	if out == nil {
		_, _ = io.Copy(io.Discard, resp.Body)
		return nil
	}
	return json.NewDecoder(resp.Body).Decode(out)
}

// listAll reads every page of a core list.
func listAll[T any](ctx context.Context, s *Server, path string, q url.Values, tok string) ([]T, error) {
	if q == nil {
		q = url.Values{}
	}
	var out []T
	for {
		var pg struct {
			Data []T `json:"data"`
			Page struct {
				NextCursor *string `json:"next_cursor"`
			} `json:"page"`
		}
		if err := s.call(ctx, http.MethodGet, path+"?"+q.Encode(), tok, "", nil, &pg); err != nil {
			return nil, err
		}
		out = append(out, pg.Data...)
		if pg.Page.NextCursor == nil || *pg.Page.NextCursor == "" {
			return out, nil
		}
		q.Set("cursor", *pg.Page.NextCursor)
	}
}

// settings reads the module's own settings with its own token.
func (s *Server) settings(ctx context.Context) (map[string]string, error) {
	var rows []struct {
		Key   string `json:"key"`
		Value string `json:"value"`
	}
	if err := s.call(ctx, http.MethodGet, "/api/v1/modules/"+ID+"/settings", "", "", nil, &rows); err != nil {
		return nil, err
	}
	out := map[string]string{}
	for _, r := range rows {
		out[r.Key] = r.Value
	}
	return out, nil
}

// rate is the firm's mileage rate in mills per mile: errNoRate when the admin hasn't set
// one, errBadRate when the setting can't be read as dollars.
type rate struct {
	Mills int64
	Err   error
}

func (r rate) Set() bool     { return r.Err == nil }
func (r rate) Text() string  { return rateText(r.Mills) }
func (r rate) Blank() bool   { return errors.Is(r.Err, errNoRate) }
func (r rate) Broken() bool  { return errors.Is(r.Err, errBadRate) }
func (r rate) Value() string { return decimal(r.Mills, rateDecimals, mills) }

func (s *Server) firmRate(ctx context.Context) (rate, map[string]string, error) {
	st, err := s.settings(ctx)
	if err != nil {
		return rate{}, nil, err
	}
	m, err := parseRate(st["rate_per_mile"])
	return rate{Mills: m, Err: err}, st, nil
}

// matter is a core matter, with only the fields the module shows.
type matter struct {
	ID     string `json:"id"`
	Number string `json:"number"`
	Name   string `json:"name"`
	Status string `json:"status"`
}

func (m matter) Label() string {
	if m.Number == "" {
		return m.Name
	}
	return m.Number + " " + m.Name
}

// matters lists the matters the viewer can read, not archived, open ones first.
func (s *Server) matters(ctx context.Context, tok string) ([]matter, error) {
	ms, err := listAll[matter](ctx, s, "/api/v1/matters", url.Values{"archived": {"false"}}, tok)
	if err != nil {
		return nil, err
	}
	sort.SliceStable(ms, func(i, j int) bool {
		oi, oj := ms[i].Status == "open", ms[j].Status == "open"
		if oi != oj {
			return oi
		}
		return ms[i].Label() < ms[j].Label()
	})
	return ms, nil
}

// matterFor reads one matter as the viewer; a matter the viewer can't read is not found.
func (s *Server) matterFor(ctx context.Context, tok, id string) (matter, error) {
	var m matter
	if !idRe.MatchString(id) {
		return m, notFound()
	}
	err := s.call(ctx, http.MethodGet, "/api/v1/matters/"+url.PathEscape(id), tok, "", nil, &m)
	return m, err
}

// expenseType is one of the firm's expense types.
type expenseType struct {
	ID     string `json:"id"`
	Name   string `json:"name"`
	Active bool   `json:"active"`
}

// expenseTypes lists the firm's active expense types, as the viewer.
func (s *Server) expenseTypes(ctx context.Context, tok string) ([]expenseType, error) {
	ts, err := listAll[expenseType](ctx, s, "/api/v1/expense-types", url.Values{"active": {"true"}}, tok)
	if err != nil {
		return nil, err
	}
	out := ts[:zero]
	for _, t := range ts {
		if t.Active {
			out = append(out, t)
		}
	}
	sort.SliceStable(out, func(i, j int) bool { return strings.ToLower(out[i].Name) < strings.ToLower(out[j].Name) })
	return out, nil
}

// expenseWrite is the core's ExpenseWrite body. It never carries markup_percent: the
// core applies the firm's own expense markup settings to a new expense, the same as for
// one made on the core's expense screen.
type expenseWrite struct {
	MatterID      string `json:"matter_id"`
	IncurredOn    string `json:"incurred_on"`
	Description   string `json:"description"`
	AmountCents   int64  `json:"amount_cents"`
	ExpenseTypeID string `json:"expense_type_id"`
	Billable      bool   `json:"billable"`
}

// expense is the part of the core's Expense the module shows after a save.
type expense struct {
	ID            string `json:"id"`
	MatterID      string `json:"matter_id"`
	AmountCents   int64  `json:"amount_cents"`
	MarkupPercent int    `json:"markup_percent"`
	Billable      bool   `json:"billable"`
	Description   string `json:"description"`
}

// listedExpense is an expense as the core's listExpense returns it, with the fields the
// module matches an earlier request against.
type listedExpense struct {
	expense
	CreatedAt     string `json:"created_at"`
	CreatedBy     string `json:"created_by"`
	IncurredOn    string `json:"incurred_on"`
	ExpenseTypeID string `json:"expense_type_id"`
}

// expensesOn lists a matter's expenses incurred on one day through the core's
// listExpense, as the viewer, every page.
func (s *Server) expensesOn(ctx context.Context, tok, matterID, date string) ([]listedExpense, error) {
	return listAll[listedExpense](ctx, s, "/api/v1/expenses", url.Values{"matter_id": {matterID}, "from_date": {date}, "to_date": {date}}, tok)
}

// createExpense saves one expense through the core's createExpense, as the viewer. The
// core checks the viewer's role and the expense type.
func (s *Server) createExpense(ctx context.Context, tok, key string, w expenseWrite) (expense, error) {
	var e expense
	err := s.call(ctx, http.MethodPost, "/api/v1/expenses", tok, key, w, &e)
	return e, err
}
