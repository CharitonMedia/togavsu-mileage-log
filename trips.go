package mileagelog

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"net/http"
	"regexp"
	"sort"
	"strconv"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/CharitonMedia/togavsu-mileage-log/internal/modkit"
)

// idRe is the core's id form (a UUID), for matter, trip and expense type ids.
var idRe = regexp.MustCompile(`^[0-9a-f]{8}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{12}$`)

// trip is one logged trip.
type trip struct {
	ID              string `json:"id"`
	UserID          string `json:"user_id"`
	MatterID        string `json:"matter_id"`
	Date            string `json:"date"`
	From            string `json:"from"`
	To              string `json:"to"`
	MilesHundredths int64  `json:"-"`
	Miles           string `json:"miles"`
	Purpose         string `json:"purpose"`
	CreatedAt       int64  `json:"created_at"`
	ExpenseID       string `json:"expense_id,omitempty"`
	ExpenseRate     string `json:"expense_rate_per_mile,omitempty"`
	ExpenseCost     *int64 `json:"expense_cost_cents,omitempty"`
	// Unconfirmed: a save was sent to Togavsu and its answer never came back. The trip
	// can't be deleted, and the next save finishes it with the values first sent.
	Unconfirmed bool `json:"expense_unconfirmed,omitempty"`
	// pending is the stored request behind Unconfirmed, and pendingKey its key.
	pending    *storedRequest
	pendingKey string

	// Filled for the viewer when the trip is shown.
	Matter      string `json:"matter,omitempty"`
	MatterOK    bool   `json:"matter_available"`
	AmountCents *int64 `json:"amount_cents,omitempty"`
}

const tripColumns = `id, user_id, matter_id, to_char(trip_date, 'YYYY-MM-DD'), from_place, to_place, miles_hundredths, purpose,
created_at, coalesce(expense_id, ''), expense_rate_mills, expense_cost_cents, expense_request, coalesce(expense_request_key, '')`

// storedRequest is trips.expense_request: the exact body sent to the core's
// createExpense, and the rate it was worked out at.
type storedRequest struct {
	Body      expenseWrite `json:"body"`
	RateMills int64        `json:"rate_mills"`
}

type scanner interface{ Scan(...any) error }

func scanTrip(row scanner) (trip, error) {
	var t trip
	var rateM, cost sql.NullInt64
	var req []byte
	if err := row.Scan(&t.ID, &t.UserID, &t.MatterID, &t.Date, &t.From, &t.To, &t.MilesHundredths, &t.Purpose,
		&t.CreatedAt, &t.ExpenseID, &rateM, &cost, &req, &t.pendingKey); err != nil {
		return t, err
	}
	if req != nil {
		var p storedRequest
		if err := json.Unmarshal(req, &p); err != nil {
			return t, err
		}
		t.pending, t.Unconfirmed = &p, true
	}
	t.Miles = milesText(t.MilesHundredths)
	if rateM.Valid {
		t.ExpenseRate = decimal(rateM.Int64, rateDecimals, mills)
	}
	if cost.Valid {
		c := cost.Int64
		t.ExpenseCost = &c
	}
	return t, nil
}

// Expensed reports whether the trip is already an expense.
func (t trip) Expensed() bool { return t.ExpenseID != "" }

// description is the expense's description: what the client's invoice line says.
func (t trip) description(r int64) string {
	return "Mileage: " + t.Miles + " miles from " + t.From + " to " + t.To + " at " + rateText(r) + " per mile. " + t.Purpose
}

// myTrips lists the viewer's trips, newest first.
func (s *Server) myTrips(ctx context.Context, v viewer) ([]trip, error) {
	rows, err := s.c.DB.QueryContext(ctx, `SELECT `+tripColumns+` FROM trips WHERE user_id = $1
ORDER BY trip_date DESC, created_at DESC LIMIT $2`, v.UserID, tripRows)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []trip
	for rows.Next() {
		t, err := scanTrip(rows)
		if err != nil {
			return nil, err
		}
		out = append(out, t)
	}
	return out, rows.Err()
}

// myTrip reads one of the viewer's trips; another person's trip is not found.
func (s *Server) myTrip(ctx context.Context, q interface {
	QueryRowContext(context.Context, string, ...any) *sql.Row
}, v viewer, id string, lock bool) (trip, error) {
	if !idRe.MatchString(id) {
		return trip{}, notFound()
	}
	sqlText := `SELECT ` + tripColumns + ` FROM trips WHERE id = $1 AND user_id = $2`
	if lock {
		sqlText += ` FOR UPDATE`
	}
	t, err := scanTrip(q.QueryRowContext(ctx, sqlText, id, v.UserID))
	if errors.Is(err, sql.ErrNoRows) {
		return trip{}, notFound()
	}
	return t, err
}

// label fills each trip's matter label and its amount at rate r, as the viewer sees
// them. A matter the viewer can no longer read shows as unavailable, and its trip can't
// become an expense here.
func (s *Server) label(ctx context.Context, v viewer, ts []trip, known []matter, r rate) error {
	byID := map[string]matter{}
	for _, m := range known {
		byID[m.ID] = m
	}
	for i := range ts {
		m, ok := byID[ts[i].MatterID]
		if !ok {
			got, err := s.matterFor(ctx, v.Token, ts[i].MatterID)
			switch {
			case err == nil:
				m, ok = got, true
				byID[m.ID] = m
			case isHidden(err):
			default:
				return err
			}
		}
		ts[i].MatterOK = ok
		if ok {
			ts[i].Matter = m.Label()
		}
		switch {
		case ts[i].Expensed():
		case ts[i].pending != nil:
			// The amount first sent, whatever the rate is now.
			c := ts[i].pending.Body.AmountCents
			ts[i].AmountCents = &c
		case r.Set():
			c := costCents(ts[i].MilesHundredths, r.Mills)
			ts[i].AmountCents = &c
		}
	}
	return nil
}

// isHidden is a core answer that the viewer can't see the record.
func isHidden(err error) bool {
	var ce *coreError
	var ie *inputError
	return (errors.As(err, &ce) && (ce.Status == http.StatusNotFound || ce.Status == http.StatusForbidden)) ||
		(errors.As(err, &ie) && ie.Status == http.StatusNotFound)
}

// tripsPageData is the Mileage Log page.
type tripsPageData struct {
	Base
	Rate    rate
	Matters []matter
	Pick    string
	Trips   []trip
}

func (s *Server) tripsPage(w http.ResponseWriter, r *http.Request, v viewer) {
	ctx := r.Context()
	rt, _, err := s.firmRate(ctx)
	if err != nil {
		s.fail(w, r, err)
		return
	}
	ms, err := s.matters(ctx, v.Token)
	if err != nil {
		s.fail(w, r, err)
		return
	}
	ts, err := s.myTrips(ctx, v)
	if err != nil {
		s.fail(w, r, err)
		return
	}
	if err := s.label(ctx, v, ts, ms, rt); err != nil {
		s.fail(w, r, err)
		return
	}
	pd := &tripsPageData{Base: s.base(r, v, "Mileage Log"), Rate: rt, Matters: ms,
		Pick: r.URL.Query().Get("matter_id"), Trips: ts}
	s.screen(w, r, "trips", "trips", &pd.Base, pd)
}

// listTrips is GET /api/trips: the viewer's trips, newest first, with the firm's rate.
func (s *Server) listTrips(w http.ResponseWriter, r *http.Request, v viewer) {
	ctx := r.Context()
	rt, _, err := s.firmRate(ctx)
	if err != nil {
		s.fail(w, r, err)
		return
	}
	ts, err := s.myTrips(ctx, v)
	if err != nil {
		s.fail(w, r, err)
		return
	}
	if err := s.label(ctx, v, ts, nil, rt); err != nil {
		s.fail(w, r, err)
		return
	}
	if ts == nil {
		ts = []trip{}
	}
	writeJSON(w, http.StatusOK, map[string]any{"rate": rateJSON(rt), "data": ts})
}

// rateJSON describes the firm's rate for an agent.
func rateJSON(r rate) map[string]any {
	switch {
	case r.Set():
		return map[string]any{"set": true, "dollars_per_mile": r.Value()}
	case r.Broken():
		return map[string]any{"set": false, "message": "The Mileage Log rate setting isn't a dollar amount. An admin needs to fix it."}
	default:
		return map[string]any{"set": false, "message": "No mileage rate is set. An admin sets it in the Mileage Log settings."}
	}
}

// text reads a required line of text, trimmed, at most textMax characters.
func text(in input, key, label string) (string, error) {
	v := strings.TrimSpace(in[key])
	if v == "" {
		return "", unprocessable(label + " is required")
	}
	if utf8.RuneCountInString(v) > textMax || strings.ContainsAny(v, "\r\n") {
		return "", unprocessable(label + " must be one line of at most " + strconv.Itoa(textMax) + " characters")
	}
	return v, nil
}

// logTrip is POST /api/trips: date, matter_id, from, to, miles, purpose.
func (s *Server) logTrip(w http.ResponseWriter, r *http.Request, v viewer) {
	ctx := r.Context()
	in, err := readInput(r)
	if err != nil {
		s.fail(w, r, err)
		return
	}
	t, err := s.readTrip(ctx, v, in)
	if err != nil {
		s.fail(w, r, err)
		return
	}
	t.ID = modkit.NewID(s.c.Now().UnixMilli())
	t.UserID = v.UserID
	t.CreatedAt = s.c.Now().Unix()
	if _, err := s.c.DB.ExecContext(ctx, `INSERT INTO trips (id, user_id, matter_id, trip_date, from_place, to_place, miles_hundredths, purpose, created_at)
VALUES ($1, $2, $3, $4, $5, $6, $7, $8, $9)`, t.ID, t.UserID, t.MatterID, t.Date, t.From, t.To, t.MilesHundredths, t.Purpose, t.CreatedAt); err != nil {
		s.fail(w, r, err)
		return
	}
	t.MatterOK = true
	s.done(w, r, http.StatusCreated, t, "logged")
}

// readTrip checks a new trip's fields. The matter must be one the viewer can read.
func (s *Server) readTrip(ctx context.Context, v viewer, in input) (trip, error) {
	var t trip
	d := strings.TrimSpace(in["date"])
	if _, err := time.Parse(time.DateOnly, d); err != nil {
		return t, unprocessable("date must be a date such as 2026-12-08")
	}
	t.Date = d
	var err error
	if t.From, err = text(in, "from", "From"); err != nil {
		return t, err
	}
	if t.To, err = text(in, "to", "To"); err != nil {
		return t, err
	}
	if t.Purpose, err = text(in, "purpose", "Purpose"); err != nil {
		return t, err
	}
	if t.MilesHundredths, err = parseMiles(in["miles"]); err != nil {
		return t, unprocessable(err.Error())
	}
	t.Miles = milesText(t.MilesHundredths)
	id := strings.TrimSpace(in["matter_id"])
	if id == "" {
		return t, unprocessable("Matter is required")
	}
	m, err := s.matterFor(ctx, v.Token, id)
	if err != nil {
		if isHidden(err) {
			return t, unprocessable("pick a matter you can see")
		}
		return t, err
	}
	t.MatterID, t.Matter = m.ID, m.Label()
	return t, nil
}

// unconfirmedDelete is the refusal to delete a trip whose expense isn't confirmed.
const unconfirmedDelete = "Togavsu didn't confirm this trip's expense, so the trip can't be deleted; press Save expense again to finish it first"

// deleteTrip is DELETE /api/trips/{id} (or POST …/delete from the page). A trip that is
// already an expense stays: change the expense on the matter instead. So does a trip
// whose expense was sent and not confirmed: the core may hold that expense already.
func (s *Server) deleteTrip(w http.ResponseWriter, r *http.Request, v viewer) {
	ctx := r.Context()
	if _, err := readInput(r); err != nil {
		s.fail(w, r, err)
		return
	}
	t, err := s.myTrip(ctx, s.c.DB, v, r.PathValue("id"), false)
	if err != nil {
		s.fail(w, r, err)
		return
	}
	res, err := s.c.DB.ExecContext(ctx, `DELETE FROM trips WHERE id = $1 AND user_id = $2 AND expense_id IS NULL AND expense_request IS NULL`, t.ID, v.UserID)
	if err != nil {
		s.fail(w, r, err)
		return
	}
	if n, _ := res.RowsAffected(); n == int64(zero) {
		// Read again: a save may have started or finished since the read above.
		now, err := s.myTrip(ctx, s.c.DB, v, t.ID, false)
		switch {
		case err != nil:
			s.fail(w, r, err)
		case now.Unconfirmed && !now.Expensed():
			s.fail(w, r, conflict(unconfirmedDelete))
		default:
			s.fail(w, r, conflict("this trip is already an expense; change the expense on the matter instead"))
		}
		return
	}
	s.done(w, r, http.StatusOK, map[string]any{"deleted": t.ID}, "deleted")
}

// quote is what saving a trip as an expense would send, before anything is saved.
type quote struct {
	Trip          trip          `json:"trip"`
	RatePerMile   string        `json:"rate_per_mile"`
	AmountCents   int64         `json:"amount_cents"`
	Amount        string        `json:"amount"`
	Description   string        `json:"description"`
	ExpenseTypeID string        `json:"expense_type_id,omitempty"`
	ExpenseTypes  []expenseType `json:"expense_types"`
	MarkupNote    string        `json:"markup_note"`
	// Unconfirmed: these values were already sent to Togavsu and the answer never came
	// back. They are fixed: saving again uses them, whatever the rate is now and whatever
	// expense type or billable the call sends.
	Unconfirmed     bool   `json:"unconfirmed,omitempty"`
	Billable        *bool  `json:"billable,omitempty"`
	ExpenseTypeName string `json:"expense_type_name,omitempty"`
	rateMills       int64
}

// BillableText is the stored Billable choice of an unconfirmed expense, for the page.
func (q quote) BillableText() string {
	if q.Billable != nil && *q.Billable {
		return "Yes"
	}
	return "No"
}

// markupNote says where markup comes from: the core, by the firm's own settings.
const markupNote = "If the firm has expense markup turned on, Togavsu adds it when the expense is saved, the same as any other expense."

// storedQuote is the quote of a trip whose expense was sent and not confirmed: the
// values first sent, as fixed text. The firm's rate now plays no part.
func (s *Server) storedQuote(ctx context.Context, v viewer, t trip) (quote, error) {
	m, err := s.matterFor(ctx, v.Token, t.MatterID)
	if err != nil {
		return quote{}, err
	}
	t.Matter, t.MatterOK = m.Label(), true
	types, err := s.expenseTypes(ctx, v.Token)
	if err != nil {
		return quote{}, err
	}
	b := t.pending.Body
	q := quote{Trip: t, RatePerMile: decimal(t.pending.RateMills, rateDecimals, mills), AmountCents: b.AmountCents, Amount: dollars(b.AmountCents),
		Description: b.Description, ExpenseTypeID: b.ExpenseTypeID, ExpenseTypes: types, MarkupNote: markupNote,
		Unconfirmed: true, Billable: &b.Billable, rateMills: t.pending.RateMills}
	for _, et := range types {
		if et.ID == b.ExpenseTypeID {
			q.ExpenseTypeName = et.Name
		}
	}
	return q, nil
}

// quoteFor works out a trip's expense at the firm's rate, as the viewer.
func (s *Server) quoteFor(ctx context.Context, v viewer, t trip) (quote, error) {
	if t.Expensed() {
		return quote{}, conflict("this trip is already an expense")
	}
	if t.pending != nil {
		return s.storedQuote(ctx, v, t)
	}
	rt, st, err := s.firmRate(ctx)
	if err != nil {
		return quote{}, err
	}
	if !rt.Set() {
		msg, _ := rateJSON(rt)["message"].(string)
		return quote{}, unprocessable(msg)
	}
	m, err := s.matterFor(ctx, v.Token, t.MatterID)
	if err != nil {
		return quote{}, err
	}
	t.Matter, t.MatterOK = m.Label(), true
	types, err := s.expenseTypes(ctx, v.Token)
	if err != nil {
		return quote{}, err
	}
	q := quote{Trip: t, RatePerMile: rt.Value(), AmountCents: costCents(t.MilesHundredths, rt.Mills),
		Description: t.description(rt.Mills), ExpenseTypes: types, MarkupNote: markupNote, rateMills: rt.Mills}
	q.Amount = dollars(q.AmountCents)
	if want := strings.TrimSpace(st["expense_type"]); want != "" {
		for _, et := range types {
			if strings.EqualFold(et.Name, want) {
				q.ExpenseTypeID = et.ID
			}
		}
	}
	return q, nil
}

type expensePageData struct {
	Base
	Q quote
}

// expensePage is the review page: the amount, the description and the expense type,
// shown before anything is saved.
func (s *Server) expensePage(w http.ResponseWriter, r *http.Request, v viewer) {
	ctx := r.Context()
	t, err := s.myTrip(ctx, s.c.DB, v, r.PathValue("id"), false)
	if err != nil {
		s.fail(w, r, err)
		return
	}
	q, err := s.quoteFor(ctx, v, t)
	if err != nil {
		s.fail(w, r, err)
		return
	}
	pd := &expensePageData{Base: s.base(r, v, "Make expense"), Q: q}
	s.screen(w, r, "expense", "expense", &pd.Base, pd)
}

// quoteAPI is GET /api/trips/{id}/quote: the same review as JSON.
func (s *Server) quoteAPI(w http.ResponseWriter, r *http.Request, v viewer) {
	t, err := s.myTrip(r.Context(), s.c.DB, v, r.PathValue("id"), false)
	if err != nil {
		s.fail(w, r, err)
		return
	}
	q, err := s.quoteFor(r.Context(), v, t)
	if err != nil {
		s.fail(w, r, err)
		return
	}
	writeJSON(w, http.StatusOK, q)
}

// unconfirmedError is a save whose expense Togavsu didn't confirm: the stored request
// stays, and the next save looks for the expense before it sends anything.
type unconfirmedError struct{ cause error }

func (e *unconfirmedError) Error() string { return "expense not confirmed: " + e.cause.Error() }
func (e *unconfirmedError) Unwrap() error { return e.cause }

// unconfirmedMessage is what the person reads when a save wasn't confirmed.
const unconfirmedMessage = "Togavsu didn't confirm this expense. Press Save expense again; it won't be added twice."

// lookupDeniedMessage is what the person reads when the firm hasn't approved the
// permission the lookup needs.
const lookupDeniedMessage = "Mileage Log can't check whether this expense was already saved, so nothing was sent. An admin needs to approve the module's permission to read expenses under Administrative, Modules and marketplace."

// refused reports whether err is the core saying no to the expense: a 4xx answer other
// than 408 (timed out) and 429 (busy). Nothing was saved, so the person can fix it.
func refused(err error) bool {
	var ce *coreError
	return errors.As(err, &ce) && ce.Status >= http.StatusBadRequest && ce.Status < http.StatusInternalServerError &&
		ce.Status != http.StatusRequestTimeout && ce.Status != http.StatusTooManyRequests
}

// prepareExpense is step one of a save, in one transaction: lock the trip and refuse one
// that is already an expense. If no request is stored, check the rate, the amount the
// person reviewed and the expense type, then store the body about to be sent and a new
// key. It returns the trip's stored request and key, and whether this call stored them.
func (s *Server) prepareExpense(ctx context.Context, v viewer, id string, in input) (storedRequest, string, bool, error) {
	tx, err := s.c.DB.BeginTx(ctx, nil)
	if err != nil {
		return storedRequest{}, "", false, err
	}
	defer tx.Rollback()
	t, err := s.myTrip(ctx, tx, v, id, true)
	if err != nil {
		return storedRequest{}, "", false, err
	}
	if t.Expensed() {
		return storedRequest{}, "", false, conflict("this trip is already an expense")
	}
	seen := strings.TrimSpace(in["amount_cents"])
	if t.pending != nil {
		// Already sent once: the stored values stand. A different expense type or
		// billable is ignored; a different amount is still a conflict.
		if seen != "" && seen != strconv.FormatInt(t.pending.Body.AmountCents, ten) {
			return storedRequest{}, "", false, conflict("this trip's expense was already sent to Togavsu for " + dollars(t.pending.Body.AmountCents) + " and wasn't confirmed; review it again")
		}
		return *t.pending, t.pendingKey, false, nil
	}
	typeID := strings.TrimSpace(in["expense_type_id"])
	if !idRe.MatchString(typeID) {
		return storedRequest{}, "", false, unprocessable("pick an expense type")
	}
	billable := true
	if b, ok := in["billable"]; ok {
		billable = b == "true" || b == "on" || b == "1"
	}
	q, err := s.quoteFor(ctx, v, t)
	if err != nil {
		return storedRequest{}, "", false, err
	}
	if seen != "" && seen != strconv.FormatInt(q.AmountCents, ten) {
		return storedRequest{}, "", false, conflict("the firm's mileage rate changed since you looked; review the amount again")
	}
	req := storedRequest{Body: expenseWrite{MatterID: t.MatterID, IncurredOn: t.Date, Description: q.Description, AmountCents: q.AmountCents,
		ExpenseTypeID: typeID, Billable: billable}, RateMills: q.rateMills}
	raw, err := json.Marshal(req)
	if err != nil {
		return storedRequest{}, "", false, err
	}
	key := modkit.NewID(s.c.Now().UnixMilli())
	if _, err := tx.ExecContext(ctx, `UPDATE trips SET expense_request = $1, expense_request_key = $2 WHERE id = $3`, string(raw), key, t.ID); err != nil {
		return storedRequest{}, "", false, err
	}
	return req, key, true, tx.Commit()
}

// makeExpense is POST /api/trips/{id}/expense: expense_type_id, billable (true when
// left out) and, optionally, amount_cents, the amount the person reviewed. If the firm's
// rate changed since then, nothing is saved and the person reviews it again.
//
// The save runs in two steps so one trip can't become two expenses. Step one
// (prepareExpense) writes down what is about to be sent and commits. Step two locks the
// trip again and keeps the lock while the core is called, so two presses can't both
// send. A request an earlier attempt stored may already be an expense in the core, so
// step two looks for that expense first and sends only when there is none.
func (s *Server) makeExpense(w http.ResponseWriter, r *http.Request, v viewer) {
	ctx := r.Context()
	in, err := readInput(r)
	if err != nil {
		s.fail(w, r, err)
		return
	}
	_, key, stored, err := s.prepareExpense(ctx, v, r.PathValue("id"), in)
	if err != nil {
		s.fail(w, r, err)
		return
	}
	tx, err := s.c.DB.BeginTx(ctx, nil)
	if err != nil {
		s.fail(w, r, err)
		return
	}
	defer tx.Rollback()
	t, err := s.myTrip(ctx, tx, v, r.PathValue("id"), true)
	if err != nil {
		s.fail(w, r, err)
		return
	}
	if t.Expensed() {
		s.fail(w, r, conflict("this trip is already an expense"))
		return
	}
	if t.pending == nil {
		// Another save of this trip ran in between and the core refused it.
		s.fail(w, r, conflict("another save of this trip was refused just now; review the expense and save it again"))
		return
	}
	req := *t.pending
	var e expense
	found := false
	// Only the request this very call stored is known not to have been sent yet.
	if !stored || t.pendingKey != key {
		e, found, err = s.sentExpense(ctx, tx, v, t, req.Body)
		if err != nil {
			var ce *coreError
			if errors.As(err, &ce) && ce.Code == "scope_denied" {
				s.fail(w, r, &inputError{Status: http.StatusConflict, Code: "conflict", Msg: lookupDeniedMessage})
				return
			}
			s.fail(w, r, &unconfirmedError{cause: err})
			return
		}
	}
	if !found {
		e, err = s.createExpense(ctx, v.Token, t.pendingKey, req.Body)
		if refused(err) {
			// Nothing was saved: drop the stored request so the person can fix it.
			if _, cerr := tx.ExecContext(ctx, `UPDATE trips SET expense_request = NULL, expense_request_key = NULL WHERE id = $1`, t.ID); cerr != nil {
				s.fail(w, r, &unconfirmedError{cause: cerr})
				return
			}
			if cerr := tx.Commit(); cerr != nil {
				s.fail(w, r, &unconfirmedError{cause: cerr})
				return
			}
			s.fail(w, r, err)
			return
		}
		if err != nil {
			s.fail(w, r, &unconfirmedError{cause: err})
			return
		}
	}
	if _, err := tx.ExecContext(ctx, `UPDATE trips SET expense_id = $1, expense_rate_mills = $2, expense_cost_cents = $3,
expensed_by = $4, expensed_at = $5, expense_request = NULL, expense_request_key = NULL WHERE id = $6`,
		e.ID, req.RateMills, req.Body.AmountCents, v.UserID, s.c.Now().Unix(), t.ID); err != nil {
		s.fail(w, r, &unconfirmedError{cause: err})
		return
	}
	if err := tx.Commit(); err != nil {
		s.fail(w, r, &unconfirmedError{cause: err})
		return
	}
	s.done(w, r, http.StatusCreated, map[string]any{"trip_id": t.ID, "expense": e,
		"cost": dollars(e.AmountCents), "markup_percent": e.MarkupPercent}, "expensed")
}

// sentExpense looks in the core for the expense an earlier attempt's request made: one
// the viewer created on the trip's matter and date with the same description, amount,
// expense type and billable, that no other trip holds. Of several, the first made.
func (s *Server) sentExpense(ctx context.Context, tx *sql.Tx, v viewer, t trip, want expenseWrite) (expense, bool, error) {
	all, err := s.expensesOn(ctx, v.Token, t.MatterID, t.Date)
	if err != nil {
		return expense{}, false, err
	}
	var match []listedExpense
	for _, e := range all {
		if e.CreatedBy == v.UserID && e.MatterID == want.MatterID && e.IncurredOn == want.IncurredOn && e.Description == want.Description &&
			e.AmountCents == want.AmountCents && e.ExpenseTypeID == want.ExpenseTypeID && e.Billable == want.Billable {
			match = append(match, e)
		}
	}
	sort.SliceStable(match, func(i, j int) bool {
		if match[i].CreatedAt != match[j].CreatedAt {
			return match[i].CreatedAt < match[j].CreatedAt
		}
		return match[i].ID < match[j].ID
	})
	for _, e := range match {
		var held bool
		if err := tx.QueryRowContext(ctx, `SELECT EXISTS (SELECT 1 FROM trips WHERE expense_id = $1 AND id <> $2)`, e.ID, t.ID).Scan(&held); err != nil {
			return expense{}, false, err
		}
		if !held {
			return e.expense, true, nil
		}
	}
	return expense{}, false, nil
}
