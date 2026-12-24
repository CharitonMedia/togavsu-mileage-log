package acceptance

import (
	"encoding/json"
	"errors"
	"net/http"
	"sort"
	"strings"
	"sync"
	"testing"
	"time"

	mileagelog "github.com/CharitonMedia/togavsu-mileage-log"
	"github.com/CharitonMedia/togavsu/pkg/modulekit/coretest"
)

// One trip can't become two expenses. Each test below breaks the save between the
// module and the real core, saves again, and counts the expenses in the core.

// coreProxy sits between the module and the core: every call the module makes to the
// core goes through it. It can pass a createExpense through and then drop the core's
// answer, stop one before it reaches the core, fail a listExpense, and slow a
// createExpense down. It counts what reached the core.
type coreProxy struct {
	mu sync.Mutex
	// dropAnswers: the next n createExpense calls reach the core, and their answers are lost.
	dropAnswers int
	// blockSends: the next n createExpense calls never reach the core.
	blockSends int
	// failLookups: the next n listExpense calls fail before they reach the core.
	failLookups int
	// slow delays each createExpense before it is passed on.
	slow time.Duration
	// sends counts createExpense calls that reached the core; lookups, listExpense calls.
	sends, lookups int
}

func (p *coreProxy) set(f func(*coreProxy)) {
	p.mu.Lock()
	defer p.mu.Unlock()
	f(p)
}

func (p *coreProxy) sent() int {
	p.mu.Lock()
	defer p.mu.Unlock()
	return p.sends
}

func (p *coreProxy) RoundTrip(req *http.Request) (*http.Response, error) {
	expenses := req.URL.Path == "/api/v1/expenses"
	create := expenses && req.Method == http.MethodPost
	lookup := expenses && req.Method == http.MethodGet
	p.mu.Lock()
	drop, block, fail, slow := false, false, false, time.Duration(0)
	switch {
	case create && p.blockSends > 0:
		p.blockSends--
		block = true
	case create:
		p.sends++
		slow = p.slow
		if p.dropAnswers > 0 {
			p.dropAnswers--
			drop = true
		}
	case lookup:
		p.lookups++
		if p.failLookups > 0 {
			p.failLookups--
			fail = true
		}
	}
	p.mu.Unlock()
	if block {
		return nil, errors.New("proxy: the request never reached the core")
	}
	if fail {
		return nil, errors.New("proxy: the lookup failed")
	}
	if slow > 0 {
		time.Sleep(slow)
	}
	resp, err := http.DefaultTransport.RoundTrip(req)
	if err != nil {
		return nil, err
	}
	if drop {
		resp.Body.Close()
		return nil, errors.New("proxy: the core's answer was lost")
	}
	return resp, nil
}

// save posts the trip's expense as who.
func (k *kit) save(who, trip string, body map[string]any) coretest.Resp {
	k.t.Helper()
	if body == nil {
		body = map[string]any{"expense_type_id": k.expenseType}
	}
	return k.do(who, "POST", "/api/trips/"+trip+"/expense", body)
}

// lostSave saves the trip with the core's answer lost: the core has the expense and the
// module is told nothing.
func (k *kit) lostSave(who, trip string) {
	k.t.Helper()
	k.proxy.set(func(p *coreProxy) { p.dropAnswers = 1 })
	k.unconfirmed(k.save(who, trip, nil))
}

// unconfirmed checks r is the module's "not confirmed" answer.
func (k *kit) unconfirmed(r coretest.Resp) {
	k.t.Helper()
	if r.Code != http.StatusBadGateway || r.JSON["code"] != "expense_unconfirmed" ||
		r.JSON["message"] != "Togavsu didn't confirm this expense. Press Save expense again; it won't be added twice." {
		k.t.Fatalf("want the not-confirmed answer, got %d %s", r.Code, r.Body)
	}
}

type listedTrip struct {
	ID          string `json:"id"`
	ExpenseID   string `json:"expense_id"`
	Unconfirmed bool   `json:"expense_unconfirmed"`
	AmountCents *int64 `json:"amount_cents"`
	Rate        string `json:"expense_rate_per_mile"`
	Cost        *int64 `json:"expense_cost_cents"`
}

// trip reads one of who's trips from the list.
func (k *kit) trip(who, id string) listedTrip {
	k.t.Helper()
	var out struct {
		Data []listedTrip `json:"data"`
	}
	r := k.want(k.do(who, "GET", "/api/trips", nil), http.StatusOK)
	if err := json.Unmarshal([]byte(r.Body), &out); err != nil {
		k.t.Fatal(err)
	}
	for _, t := range out.Data {
		if t.ID == id {
			return t
		}
	}
	k.t.Fatalf("trip %s is not in the list: %s", id, r.Body)
	return listedTrip{}
}

// pending counts trips with a stored request.
func (k *kit) pending() int {
	k.t.Helper()
	return k.Count(`SELECT count(*) FROM mod_mileage_log.trips WHERE expense_request IS NOT NULL`)
}

// oneExpense checks the matter has exactly one expense and returns it.
func (k *kit) oneExpense(matter string) coreExpense {
	k.t.Helper()
	got := k.expenses(matter)
	if len(got) != 1 {
		k.t.Fatalf("%d expenses on the matter, want 1: %+v", len(got), got)
	}
	return got[0]
}

// The answer is lost, then the person saves again: one expense, and the trip points to
// it. In between, the list, the page, the quote and the review page say the expense
// isn't confirmed and show the values first sent as fixed text.
func TestLostAnswerThenSavedAgain(t *testing.T) {
	k := installed(t)
	k.setRate("0.7")
	trip := k.logTrip(coretest.Staff, k.Open, "12.5")
	k.lostSave(coretest.Staff, trip)
	x := k.oneExpense(k.Open)
	if got := k.trip(coretest.Staff, trip); !got.Unconfirmed || got.ExpenseID != "" || got.AmountCents == nil || *got.AmountCents != 875 {
		t.Fatalf("trip after the lost answer: %+v", got)
	}
	page := k.want(k.Tab(coretest.Staff, mileagelog.ID, "trips", ""), http.StatusOK)
	if !strings.Contains(page.Body, "Not confirmed") || !strings.Contains(page.Body, "Finish saving the expense") || strings.Contains(page.Body, "/api/trips/"+trip+"/delete") {
		t.Fatalf("trips page: %s", page.Body)
	}
	q := k.want(k.do(coretest.Staff, "GET", "/api/trips/"+trip+"/quote", nil), http.StatusOK)
	if q.JSON["unconfirmed"] != true || q.JSON["amount_cents"] != float64(875) || q.JSON["expense_type_id"] != k.expenseType ||
		q.JSON["billable"] != true || q.JSON["expense_type_name"] != "Mileage" || q.JSON["description"] != x.Description {
		t.Fatalf("quote: %s", q.Body)
	}
	review := k.want(k.do(coretest.Staff, "GET", "/trips/"+trip+"/expense", nil), http.StatusOK)
	if !strings.Contains(review.Body, "it won't be added twice") || !strings.Contains(review.Body, "$8.75") ||
		!strings.Contains(review.Body, "Save expense") || strings.Contains(review.Body, `name="expense_type_id"`) || strings.Contains(review.Body, `name="billable"`) {
		t.Fatalf("review page: %s", review.Body)
	}
	e := k.want(k.save(coretest.Staff, trip, nil), http.StatusCreated)
	if e.JSON["cost"] != "$8.75" {
		t.Fatalf("saved again: %s", e.Body)
	}
	if got := k.oneExpense(k.Open); got.ID != x.ID {
		t.Fatalf("the expense changed: %+v, was %+v", got, x)
	}
	if got := k.trip(coretest.Staff, trip); got.ExpenseID != x.ID || got.Unconfirmed || got.Cost == nil || *got.Cost != 875 || got.Rate != "0.700" {
		t.Fatalf("trip after saving again: %+v, want expense %s", got, x.ID)
	}
	if n := k.proxy.sent(); n != 1 {
		t.Fatalf("%d createExpense calls reached the core, want 1", n)
	}
	if n := k.pending(); n != 0 {
		t.Fatalf("%d stored requests left", n)
	}
	// Once more: already an expense.
	k.want(k.save(coretest.Staff, trip, nil), http.StatusConflict)
	k.oneExpense(k.Open)
}

// The answer is lost, the firm's rate changes, and the person saves again: one expense,
// at the first rate. The list and the quote keep the first amount, even with no rate set.
func TestLostAnswerThenRateChanged(t *testing.T) {
	k := installed(t)
	k.setRate("0.7")
	trip := k.logTrip(coretest.Staff, k.Open, "12.5")
	k.lostSave(coretest.Staff, trip)
	k.setRate("0.9")
	if got := k.trip(coretest.Staff, trip); got.AmountCents == nil || *got.AmountCents != 875 {
		t.Fatalf("the unconfirmed amount moved with the rate: %+v", got)
	}
	q := k.want(k.do(coretest.Staff, "GET", "/api/trips/"+trip+"/quote", nil), http.StatusOK)
	if q.JSON["amount_cents"] != float64(875) || q.JSON["rate_per_mile"] != "0.700" || !strings.Contains(q.Body, "at $0.700 per mile") {
		t.Fatalf("quote after the rate changed: %s", q.Body)
	}
	// The amount at the new rate is not what was sent.
	k.want(k.save(coretest.Staff, trip, map[string]any{"expense_type_id": k.expenseType, "amount_cents": "1125"}), http.StatusConflict)
	// No rate at all: the trip still shows as not confirmed, with the way to finish it.
	k.setRate("")
	page := k.want(k.Tab(coretest.Staff, mileagelog.ID, "trips", ""), http.StatusOK)
	if !strings.Contains(page.Body, "No mileage rate is set") || !strings.Contains(page.Body, "Not confirmed") || !strings.Contains(page.Body, "Finish saving the expense") {
		t.Fatalf("trips page with no rate: %s", page.Body)
	}
	k.want(k.save(coretest.Staff, trip, map[string]any{"expense_type_id": k.expenseType, "amount_cents": "875"}), http.StatusCreated)
	x := k.oneExpense(k.Open)
	if x.AmountCents != 875 || !strings.Contains(x.Description, "at $0.700 per mile") {
		t.Fatalf("expense %+v, want the first rate", x)
	}
	if got := k.trip(coretest.Staff, trip); got.ExpenseID != x.ID || got.Rate != "0.700" {
		t.Fatalf("trip %+v", got)
	}
}

// The answer is lost, and the person saves again with a different expense type and
// Billable off: one expense, with the first values.
func TestLostAnswerThenDifferentTypeAndBillable(t *testing.T) {
	k := installed(t)
	k.setRate("0.7")
	other, _ := k.Admin.Must(http.StatusCreated, "POST", "/api/v1/expense-types", map[string]any{"name": "Travel"}).JSON["id"].(string)
	trip := k.logTrip(coretest.Staff, k.Open, "12.5")
	k.lostSave(coretest.Staff, trip)
	k.want(k.save(coretest.Staff, trip, map[string]any{"expense_type_id": other, "billable": false}), http.StatusCreated)
	x := k.oneExpense(k.Open)
	if x.ExpenseTypeID != k.expenseType || !x.Billable {
		t.Fatalf("expense %+v, want the first type %s and billable", x, k.expenseType)
	}
	if got := k.trip(coretest.Staff, trip); got.ExpenseID != x.ID {
		t.Fatalf("trip %+v", got)
	}
}

// The answer is lost, the core forgets the request's key, and the person saves again:
// one expense. The module found the expense by looking for it, not by the key: nothing
// was sent a second time.
func TestLostAnswerThenKeyForgotten(t *testing.T) {
	k := installed(t)
	k.setRate("0.7")
	trip := k.logTrip(coretest.Staff, k.Open, "12.5")
	k.lostSave(coretest.Staff, trip)
	if n := k.Count(`WITH gone AS (DELETE FROM core.billing_records WHERE kind = 'idempotency' RETURNING 1) SELECT count(*) FROM gone`); n == 0 {
		t.Fatal("the core held no stored key to delete")
	}
	k.want(k.save(coretest.Staff, trip, nil), http.StatusCreated)
	x := k.oneExpense(k.Open)
	if got := k.trip(coretest.Staff, trip); got.ExpenseID != x.ID {
		t.Fatalf("trip %+v", got)
	}
	if n := k.proxy.sent(); n != 1 {
		t.Fatalf("%d createExpense calls reached the core, want 1", n)
	}
}

// The request never reached the core, and the person saves again: one expense.
func TestRequestNeverArrivedThenSavedAgain(t *testing.T) {
	k := installed(t)
	k.setRate("0.7")
	trip := k.logTrip(coretest.Staff, k.Open, "12.5")
	k.proxy.set(func(p *coreProxy) { p.blockSends = 1 })
	k.unconfirmed(k.save(coretest.Staff, trip, nil))
	if n := len(k.expenses(k.Open)); n != 0 {
		t.Fatalf("%d expenses though the request never arrived", n)
	}
	if got := k.trip(coretest.Staff, trip); !got.Unconfirmed {
		t.Fatalf("trip %+v", got)
	}
	k.want(k.save(coretest.Staff, trip, nil), http.StatusCreated)
	x := k.oneExpense(k.Open)
	if got := k.trip(coretest.Staff, trip); got.ExpenseID != x.ID {
		t.Fatalf("trip %+v", got)
	}
}

// Two identical trips on the same day, both with lost answers, both saved again: two
// expenses, one on each trip.
func TestTwoIdenticalTripsEachKeepTheirOwnExpense(t *testing.T) {
	k := installed(t)
	k.setRate("0.7")
	a := k.logTrip(coretest.Staff, k.Open, "12.5")
	b := k.logTrip(coretest.Staff, k.Open, "12.5")
	k.lostSave(coretest.Staff, a)
	k.lostSave(coretest.Staff, b)
	if n := len(k.expenses(k.Open)); n != 2 {
		t.Fatalf("%d expenses after two lost answers, want 2", n)
	}
	k.want(k.save(coretest.Staff, a, nil), http.StatusCreated)
	k.want(k.save(coretest.Staff, b, nil), http.StatusCreated)
	got := k.expenses(k.Open)
	if len(got) != 2 {
		t.Fatalf("%d expenses, want 2: %+v", len(got), got)
	}
	ta, tb := k.trip(coretest.Staff, a), k.trip(coretest.Staff, b)
	ids := map[string]bool{got[0].ID: true, got[1].ID: true}
	if ta.ExpenseID == tb.ExpenseID || !ids[ta.ExpenseID] || !ids[tb.ExpenseID] {
		t.Fatalf("trips hold %q and %q, want one each of %v", ta.ExpenseID, tb.ExpenseID, ids)
	}
	if n := k.proxy.sent(); n != 2 {
		t.Fatalf("%d createExpense calls reached the core, want 2", n)
	}
}

// The core refuses the expense: nothing is stored, the person sees the core's message,
// and a corrected save works. The pinned core answers an expense type the firm doesn't
// have with 400 and code "validation".
func TestCoreRefusalClearsTheRequest(t *testing.T) {
	k := installed(t)
	k.setRate("0.7")
	trip := k.logTrip(coretest.Staff, k.Open, "12.5")
	r := k.save(coretest.Staff, trip, map[string]any{"expense_type_id": "018f0000-0000-7000-8000-000000000001"})
	if r.Code != http.StatusBadRequest || r.JSON["code"] != "validation" || r.JSON["message"] != "That type doesn't exist." {
		t.Fatalf("an expense type the firm doesn't have: %d %s", r.Code, r.Body)
	}
	if n := k.pending(); n != 0 {
		t.Fatalf("%d stored requests after the core refused", n)
	}
	if got := k.trip(coretest.Staff, trip); got.Unconfirmed || got.ExpenseID != "" {
		t.Fatalf("trip %+v", got)
	}
	if n := len(k.expenses(k.Open)); n != 0 {
		t.Fatalf("%d expenses after the refusal", n)
	}
	k.want(k.save(coretest.Staff, trip, nil), http.StatusCreated)
	x := k.oneExpense(k.Open)
	if x.ExpenseTypeID != k.expenseType {
		t.Fatalf("expense %+v", x)
	}
	// A refused trip can still be deleted; this one is now an expense, so it can't.
	k.want(k.do(coretest.Staff, "DELETE", "/api/trips/"+trip, nil), http.StatusConflict)
}

// Two saves at the same moment: one expense, and the other save gets a conflict.
func TestTwoSavesAtOnce(t *testing.T) {
	k := installed(t)
	k.setRate("0.7")
	trip := k.logTrip(coretest.Staff, k.Open, "12.5")
	// The first createExpense is still on its way while the second save arrives.
	k.proxy.set(func(p *coreProxy) { p.slow = 500 * time.Millisecond })
	body := map[string]any{"expense_type_id": k.expenseType}
	paths := []string{
		at("/api/trips/"+trip+"/expense", k.ContextFor(coretest.Staff, mileagelog.ID, "")),
		at("/api/trips/"+trip+"/expense", k.ContextFor(coretest.Staff, mileagelog.ID, "")),
	}
	clients := []*coretest.Client{k.NewClient(), k.NewClient()}
	codes := make([]int, len(paths))
	bodies := make([]string, len(paths))
	var wg sync.WaitGroup
	for i := range paths {
		wg.Add(1)
		go func() {
			defer wg.Done()
			r := clients[i].Do("POST", paths[i], body)
			codes[i], bodies[i] = r.Code, r.Body
		}()
	}
	wg.Wait()
	sort.Ints(codes)
	if codes[0] != http.StatusCreated || codes[1] != http.StatusConflict {
		t.Fatalf("two saves at once answered %v, want one 201 and one 409: %v", codes, bodies)
	}
	x := k.oneExpense(k.Open)
	if got := k.trip(coretest.Staff, trip); got.ExpenseID != x.ID {
		t.Fatalf("trip %+v", got)
	}
	if n := k.proxy.sent(); n != 1 {
		t.Fatalf("%d createExpense calls reached the core, want 1", n)
	}
}

// Deleting a trip whose expense isn't confirmed is refused: the core may hold its expense.
func TestUnconfirmedTripCannotBeDeleted(t *testing.T) {
	k := installed(t)
	k.setRate("0.7")
	trip := k.logTrip(coretest.Staff, k.Open, "12.5")
	k.lostSave(coretest.Staff, trip)
	r := k.want(k.do(coretest.Staff, "DELETE", "/api/trips/"+trip, nil), http.StatusConflict)
	if !strings.Contains(r.Body, "didn't confirm this trip's expense") {
		t.Fatalf("delete refusal: %s", r.Body)
	}
	if got := k.trip(coretest.Staff, trip); !got.Unconfirmed {
		t.Fatalf("trip %+v", got)
	}
	k.oneExpense(k.Open)
}

// The lookup fails: nothing is sent, and the request stays stored for the next save.
func TestLookupFailureSendsNothing(t *testing.T) {
	k := installed(t)
	k.setRate("0.7")
	trip := k.logTrip(coretest.Staff, k.Open, "12.5")
	// The first request never arrived, so a save that skipped the lookup would send now.
	k.proxy.set(func(p *coreProxy) { p.blockSends = 1 })
	k.unconfirmed(k.save(coretest.Staff, trip, nil))
	k.proxy.set(func(p *coreProxy) { p.failLookups = 1 })
	k.unconfirmed(k.save(coretest.Staff, trip, nil))
	if n := k.proxy.sent(); n != 0 {
		t.Fatalf("%d createExpense calls reached the core though the lookup failed", n)
	}
	if n := len(k.expenses(k.Open)); n != 0 {
		t.Fatalf("%d expenses though the lookup failed", n)
	}
	if n := k.pending(); n != 1 {
		t.Fatalf("%d stored requests, want 1", n)
	}
	k.want(k.save(coretest.Staff, trip, nil), http.StatusCreated)
	k.oneExpense(k.Open)
}
