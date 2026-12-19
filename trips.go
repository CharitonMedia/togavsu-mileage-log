package mileagelog

import (
	"context"
	"crypto/sha256"
	"database/sql"
	"encoding/hex"
	"encoding/json"
	"errors"
	"net/http"
	"regexp"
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

	// Filled for the viewer when the trip is shown.
	Matter      string `json:"matter,omitempty"`
	MatterOK    bool   `json:"matter_available"`
	AmountCents *int64 `json:"amount_cents,omitempty"`
}

const tripColumns = `id, user_id, matter_id, to_char(trip_date, 'YYYY-MM-DD'), from_place, to_place, miles_hundredths, purpose,
created_at, coalesce(expense_id, ''), expense_rate_mills, expense_cost_cents`

type scanner interface{ Scan(...any) error }

func scanTrip(row scanner) (trip, error) {
	var t trip
	var rateM, cost sql.NullInt64
	if err := row.Scan(&t.ID, &t.UserID, &t.MatterID, &t.Date, &t.From, &t.To, &t.MilesHundredths, &t.Purpose,
		&t.CreatedAt, &t.ExpenseID, &rateM, &cost); err != nil {
		return t, err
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
		if r.Set() && !ts[i].Expensed() {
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

// deleteTrip is DELETE /api/trips/{id} (or POST …/delete from the page). A trip that is
// already an expense stays: change the expense on the matter instead.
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
	res, err := s.c.DB.ExecContext(ctx, `DELETE FROM trips WHERE id = $1 AND user_id = $2 AND expense_id IS NULL`, t.ID, v.UserID)
	if err != nil {
		s.fail(w, r, err)
		return
	}
	if n, _ := res.RowsAffected(); n == int64(zero) {
		s.fail(w, r, conflict("this trip is already an expense; change the expense on the matter instead"))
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
	rateMills     int64
}

// markupNote says where markup comes from: the core, by the firm's own settings.
const markupNote = "If the firm has expense markup turned on, Togavsu adds it when the expense is saved, the same as any other expense."

// quoteFor works out a trip's expense at the firm's rate, as the viewer.
func (s *Server) quoteFor(ctx context.Context, v viewer, t trip) (quote, error) {
	if t.Expensed() {
		return quote{}, conflict("this trip is already an expense")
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

// makeExpense is POST /api/trips/{id}/expense: expense_type_id, billable (true when
// left out) and, optionally, amount_cents, the amount the person reviewed. If the firm's
// rate changed since then, nothing is saved and the person reviews it again.
func (s *Server) makeExpense(w http.ResponseWriter, r *http.Request, v viewer) {
	ctx := r.Context()
	in, err := readInput(r)
	if err != nil {
		s.fail(w, r, err)
		return
	}
	typeID := strings.TrimSpace(in["expense_type_id"])
	if !idRe.MatchString(typeID) {
		s.fail(w, r, unprocessable("pick an expense type"))
		return
	}
	billable := true
	if b, ok := in["billable"]; ok {
		billable = b == "true" || b == "on" || b == "1"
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
	q, err := s.quoteFor(ctx, v, t)
	if err != nil {
		s.fail(w, r, err)
		return
	}
	if seen := strings.TrimSpace(in["amount_cents"]); seen != "" && seen != strconv.FormatInt(q.AmountCents, ten) {
		s.fail(w, r, conflict("the firm's mileage rate changed since you looked; review the amount again"))
		return
	}
	body := expenseWrite{MatterID: t.MatterID, IncurredOn: t.Date, Description: q.Description, AmountCents: q.AmountCents,
		ExpenseTypeID: typeID, Billable: billable}
	raw, _ := json.Marshal(body)
	sum := sha256.Sum256(append([]byte(t.ID+"\n"), raw...))
	e, err := s.createExpense(ctx, v.Token, ID+"-"+hex.EncodeToString(sum[:]), body)
	if err != nil {
		s.fail(w, r, err)
		return
	}
	if _, err := tx.ExecContext(ctx, `UPDATE trips SET expense_id = $1, expense_rate_mills = $2, expense_cost_cents = $3,
expensed_by = $4, expensed_at = $5 WHERE id = $6`, e.ID, q.rateMills, q.AmountCents, v.UserID, s.c.Now().Unix(), t.ID); err != nil {
		s.fail(w, r, err)
		return
	}
	if err := tx.Commit(); err != nil {
		s.fail(w, r, err)
		return
	}
	s.done(w, r, http.StatusCreated, map[string]any{"trip_id": t.ID, "expense": e,
		"cost": dollars(e.AmountCents), "markup_percent": e.MarkupPercent}, "expensed")
}
