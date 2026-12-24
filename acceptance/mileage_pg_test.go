package acceptance

import (
	"crypto/ed25519"
	"encoding/json"
	"log"
	"net/http"
	"net/url"
	"strings"
	"testing"

	mileagelog "github.com/CharitonMedia/togavsu-mileage-log"
	"github.com/CharitonMedia/togavsu/pkg/modulekit"
	"github.com/CharitonMedia/togavsu/pkg/modulekit/coretest"
)

// The acceptance suite on the real composed core (pkg/modulekit/coretest). The module is
// installed from its signed package, approved on the admin's Modules tab and served in
// this process from the deployment's own token and database login. Every expense it
// makes goes through the core's own createExpense, and every check below reads the
// expense back from the core.

type kit struct {
	*coretest.Core
	t           *testing.T
	expenseType string
	// proxy sits between the module and the core (unconfirmed_pg_test.go).
	proxy *coreProxy
}

func installed(t *testing.T) *kit {
	t.Helper()
	c := coretest.New(t)
	k := &kit{Core: c, t: t, proxy: &coreProxy{}}
	var logs strings.Builder
	t.Cleanup(func() {
		if t.Failed() {
			t.Logf("module log:\n%s", logs.String())
		}
	})
	c.Serve(mileagelog.ID, func(m coretest.Module) http.Handler {
		return mileagelog.New(mileagelog.Config{Core: m.CoreURL, Token: m.Token, DB: m.DB, Log: log.New(&logs, "", 0),
			HTTP: &http.Client{Transport: k.proxy}}).Handler()
	})
	pub, priv, err := ed25519.GenerateKey(nil)
	if err != nil {
		t.Fatal(err)
	}
	files, err := modulekit.ReadDir("../package")
	if err != nil {
		t.Fatal(err)
	}
	signed, _, err := modulekit.BuildInstallable(priv, files)
	if err != nil {
		t.Fatal(err)
	}
	c.TrustKey("Mileage Log test key", pub)
	c.Install(signed)
	c.ApproveAll(mileagelog.ID)
	r := c.Admin.Must(http.StatusCreated, "POST", "/api/v1/expense-types", map[string]any{"name": "Mileage"})
	k.expenseType, _ = r.JSON["id"].(string)
	return k
}

// at adds the context token to a module path.
func at(path, tok string) string {
	sep := "?"
	if strings.Contains(path, "?") {
		sep = "&"
	}
	return "/m/" + mileagelog.ID + path + sep + "context=" + url.QueryEscape(tok)
}

// do calls the module as who, the way the core's sandboxed frame does: the context
// token on the URL and no parent-page cookies.
func (k *kit) do(who, method, path string, body any) coretest.Resp {
	k.t.Helper()
	return k.NewClient().Do(method, at(path, k.ContextFor(who, mileagelog.ID, "")), body)
}

func (k *kit) want(r coretest.Resp, code int) coretest.Resp {
	k.t.Helper()
	if r.Code != code {
		k.t.Fatalf("status %d, want %d: %s", r.Code, code, r.Body)
	}
	return r
}

// direct is an expense the admin makes on the core with no markup_percent, on a second
// test matter, to compare the core's own markup rule against.
func (k *kit) direct() coretest.Resp {
	k.t.Helper()
	other, _ := k.Matter("Reference test matter", "", nil)
	return k.Admin.Must(http.StatusCreated, "POST", "/api/v1/expenses", map[string]any{"matter_id": other, "incurred_on": "2026-12-01",
		"description": "Reference", "amount_cents": 100, "expense_type_id": k.expenseType})
}

func (k *kit) setRate(v string) {
	k.t.Helper()
	k.Admin.Must(http.StatusOK, "PUT", "/api/v1/modules/"+mileagelog.ID+"/settings", map[string]string{"rate_per_mile": v, "expense_type": "mileage"})
}

func (k *kit) logTrip(who, matter, miles string) string {
	k.t.Helper()
	r := k.want(k.do(who, "POST", "/api/trips", map[string]any{"date": "2026-12-01", "matter_id": matter,
		"from": "Office", "to": "County courthouse", "miles": miles, "purpose": "Hearing"}), http.StatusCreated)
	id, _ := r.JSON["id"].(string)
	if id == "" {
		k.t.Fatalf("no trip id: %s", r.Body)
	}
	return id
}

type coreExpense struct {
	ID            string `json:"id"`
	AmountCents   int64  `json:"amount_cents"`
	MarkupPercent int    `json:"markup_percent"`
	Billable      bool   `json:"billable"`
	Description   string `json:"description"`
	IncurredOn    string `json:"incurred_on"`
	CreatedBy     string `json:"created_by"`
	ExpenseTypeID string `json:"expense_type_id"`
}

// expenses lists matter's expenses as the attorney.
func (k *kit) expenses(matter string) []coreExpense {
	k.t.Helper()
	r := k.Attorney.Must(http.StatusOK, "GET", "/api/v1/expenses?matter_id="+matter, nil)
	var out struct {
		Data []coreExpense `json:"data"`
	}
	if err := json.Unmarshal([]byte(r.Body), &out); err != nil {
		k.t.Fatal(err)
	}
	return out.Data
}

// With no rate set, trips log but nothing becomes an expense, and the page says why.
// Once the admin sets the firm's rate, the review shows the amount before anything is
// saved, and the save makes exactly one core expense for that amount, made by the
// person, with the core's own markup rule applied.
func TestTripBecomesExpense(t *testing.T) {
	k := installed(t)
	page := k.Tab(coretest.Staff, mileagelog.ID, "trips", "")
	if page.Code != http.StatusOK || !strings.Contains(page.Body, "No mileage rate is set") {
		t.Fatalf("page without a rate: %d %s", page.Code, page.Body)
	}
	trip := k.logTrip(coretest.Staff, k.Open, "12.5")
	if r := k.do(coretest.Staff, "GET", "/api/trips/"+trip+"/quote", nil); r.Code != http.StatusUnprocessableEntity || !strings.Contains(r.Body, "No mileage rate is set") {
		t.Fatalf("quote without a rate: %d %s", r.Code, r.Body)
	}
	k.want(k.do(coretest.Staff, "POST", "/api/trips/"+trip+"/expense", map[string]any{"expense_type_id": k.expenseType}), http.StatusUnprocessableEntity)
	k.setRate("not a rate")
	if r := k.do(coretest.Staff, "GET", "/api/trips", nil); !strings.Contains(r.Body, "isn't a dollar amount") {
		t.Fatalf("a broken rate: %s", r.Body)
	}
	k.want(k.do(coretest.Staff, "POST", "/api/trips/"+trip+"/expense", map[string]any{"expense_type_id": k.expenseType}), http.StatusUnprocessableEntity)
	if n := len(k.expenses(k.Open)); n != 0 {
		t.Fatalf("%d expenses before a rate was set", n)
	}

	k.setRate("0.7")
	q := k.want(k.do(coretest.Staff, "GET", "/api/trips/"+trip+"/quote", nil), http.StatusOK)
	if q.JSON["amount_cents"] != float64(875) || q.JSON["expense_type_id"] != k.expenseType || q.JSON["amount"] != "$8.75" {
		t.Fatalf("quote: %s", q.Body)
	}
	review := k.want(k.do(coretest.Staff, "GET", "/trips/"+trip+"/expense", nil), http.StatusOK)
	if !strings.Contains(review.Body, "$8.75") || !strings.Contains(review.Body, "Save expense") {
		t.Fatalf("review page: %s", review.Body)
	}
	// The rate changed after the person looked: nothing is saved.
	k.want(k.do(coretest.Staff, "POST", "/api/trips/"+trip+"/expense", map[string]any{"expense_type_id": k.expenseType, "amount_cents": "700"}), http.StatusConflict)

	// What a direct expense gets from the core's markup rule, for comparison.
	ref := k.direct()
	wantMarkup := ref.JSON["markup_percent"]

	e := k.want(k.do(coretest.Staff, "POST", "/api/trips/"+trip+"/expense", map[string]any{"expense_type_id": k.expenseType, "amount_cents": "875"}), http.StatusCreated)
	if e.JSON["cost"] != "$8.75" {
		t.Fatalf("saved: %s", e.Body)
	}
	got := k.expenses(k.Open)
	if len(got) != 1 {
		t.Fatalf("%d expenses on the matter", len(got))
	}
	x := got[0]
	if x.AmountCents != 875 || !x.Billable || x.IncurredOn != "2026-12-01" || x.CreatedBy != k.Staff.ID || x.ExpenseTypeID != k.expenseType ||
		float64(x.MarkupPercent) != wantMarkup || !strings.HasPrefix(x.Description, "Mileage: 12.5 miles from Office to County courthouse at $0.700 per mile.") {
		t.Fatalf("core expense: %+v (direct markup %v)", x, wantMarkup)
	}

	// Again: already an expense, still one expense; and it can't be deleted here.
	k.want(k.do(coretest.Staff, "POST", "/api/trips/"+trip+"/expense", map[string]any{"expense_type_id": k.expenseType}), http.StatusConflict)
	k.want(k.do(coretest.Staff, "DELETE", "/api/trips/"+trip, nil), http.StatusConflict)
	if n := len(k.expenses(k.Open)); n != 1 {
		t.Fatalf("%d expenses after a repeat", n)
	}
	list := k.want(k.do(coretest.Staff, "GET", "/api/trips", nil), http.StatusOK)
	if !strings.Contains(list.Body, `"expense_id":"`+x.ID+`"`) {
		t.Fatalf("trip list: %s", list.Body)
	}
}

// The firm's markup percent is the core's to apply. With a firm markup set, the module's
// expense carries the same markup a direct expense gets, and the amount stays the cost.
func TestMarkupComesFromTheCore(t *testing.T) {
	k := installed(t)
	k.setRate("0.5")
	k.Admin.Must(http.StatusOK, "PATCH", "/api/v1/settings/billing.expense_markup_percent", map[string]any{"value": "10"})
	ref := k.direct()
	trip := k.logTrip(coretest.Attorney, k.Open, "10")
	k.want(k.do(coretest.Attorney, "POST", "/api/trips/"+trip+"/expense", map[string]any{"expense_type_id": k.expenseType, "billable": false}), http.StatusCreated)
	got := k.expenses(k.Open)
	if len(got) != 1 || got[0].AmountCents != 500 || float64(got[0].MarkupPercent) != ref.JSON["markup_percent"] || got[0].Billable {
		t.Fatalf("expense %+v, direct markup %v", got, ref.JSON["markup_percent"])
	}
	t.Logf("firm markup applied by the core: %d%%", got[0].MarkupPercent)
}

// The page's own forms: a frame form post logs a trip and comes back to the page, and
// the review form saves the expense.
func TestFormPosts(t *testing.T) {
	k := installed(t)
	k.setRate("0.655")
	tok := k.ContextFor(coretest.Staff, mileagelog.ID, "")
	frame := k.NewClient()
	r := frame.Do("POST", "/m/"+mileagelog.ID+"/api/trips", url.Values{"context": {tok}, "_return": {"/trips"}, "date": {"2026-12-02"},
		"matter_id": {k.Open}, "from": {"Office"}, "to": {"Bank"}, "miles": {"3.33"}, "purpose": {"Records pickup"}})
	if r.Code != http.StatusSeeOther || !strings.Contains(r.Loc, "/m/"+mileagelog.ID+"/trips?") || !strings.Contains(r.Loc, "note=logged") {
		t.Fatalf("form post: %d %q %s", r.Code, r.Loc, r.Body)
	}
	page := frame.Do("GET", r.Loc, nil)
	if !strings.Contains(page.Body, "Trip logged.") || !strings.Contains(page.Body, "$2.18") || !strings.Contains(page.Body, "Make expense") {
		t.Fatalf("page after logging: %s", page.Body)
	}
	var trips struct {
		Data []struct {
			ID string `json:"id"`
		} `json:"data"`
	}
	_ = json.Unmarshal([]byte(k.do(coretest.Staff, "GET", "/api/trips", nil).Body), &trips)
	if len(trips.Data) != 1 {
		t.Fatalf("trips: %+v", trips)
	}
	id := trips.Data[0].ID
	r = frame.Do("POST", "/m/"+mileagelog.ID+"/api/trips/"+id+"/expense", url.Values{"context": {tok}, "_return": {"/trips"},
		"expense_type_id": {k.expenseType}, "amount_cents": {"218"}, "billable": {"false", "true"}})
	if r.Code != http.StatusSeeOther || !strings.Contains(r.Loc, "note=expensed") {
		t.Fatalf("expense form post: %d %q %s", r.Code, r.Loc, r.Body)
	}
	got := k.expenses(k.Open)
	if len(got) != 1 || got[0].AmountCents != 218 || !got[0].Billable {
		t.Fatalf("expense: %+v", got)
	}
}

// Roles come from the core: an accountant or a client gets no page and logs no trip;
// staff log trips on any matter; nobody sees or changes another person's trip.
func TestRolesAndPeople(t *testing.T) {
	k := installed(t)
	k.setRate("0.7")
	for _, who := range []string{coretest.Accountant, coretest.ClientRole} {
		c := k.As(who).Do("POST", "/api/v1/modules/"+mileagelog.ID+"/context-tokens", map[string]any{})
		if c.Code != http.StatusCreated {
			continue // the core gives this person no frame of this module at all
		}
		tok, _ := c.JSON["token"].(string)
		for _, path := range []string{"/trips", "/api/trips"} {
			if r := k.NewClient().Do("GET", at(path, tok), nil); r.Code != http.StatusNotFound {
				t.Fatalf("%s GET %s: %d %s", who, path, r.Code, r.Body)
			}
		}
		r := k.NewClient().Do("POST", at("/api/trips", tok), map[string]any{"date": "2026-12-01", "matter_id": k.Open,
			"from": "A", "to": "B", "miles": "1", "purpose": "C"})
		if r.Code != http.StatusNotFound {
			t.Fatalf("%s logged a trip: %d %s", who, r.Code, r.Body)
		}
	}
	if n := k.Count(`SELECT count(*) FROM mod_mileage_log.trips`); n != 0 {
		t.Fatalf("%d trips after refused roles", n)
	}

	// Every matter: staff are offered the second matter and save a trip on it. The
	// attorney's trip there stays the attorney's.
	second, _ := k.Matter("Fictional second matter", "", nil)
	if !strings.Contains(k.want(k.Tab(coretest.Staff, mileagelog.ID, "trips", ""), http.StatusOK).Body, second) {
		t.Fatal("the second matter is not offered to staff")
	}
	staffTrip := k.logTrip(coretest.Staff, second, "3")
	k.want(k.do(coretest.Staff, "POST", "/api/trips/"+staffTrip+"/expense", map[string]any{"expense_type_id": k.expenseType}), http.StatusCreated)
	trip := k.logTrip(coretest.Attorney, second, "2")
	k.want(k.do(coretest.Staff, "GET", "/api/trips/"+trip+"/quote", nil), http.StatusNotFound)
	k.want(k.do(coretest.Staff, "POST", "/api/trips/"+trip+"/expense", map[string]any{"expense_type_id": k.expenseType}), http.StatusNotFound)
	k.want(k.do(coretest.Staff, "DELETE", "/api/trips/"+trip, nil), http.StatusNotFound)
	k.want(k.do(coretest.Attorney, "POST", "/api/trips/"+trip+"/expense", map[string]any{"expense_type_id": k.expenseType}), http.StatusCreated)
	if n := len(k.expenses(second)); n != 2 {
		t.Fatalf("%d expenses on the second matter", n)
	}

	// Bad input names the field and saves nothing.
	for _, body := range []map[string]any{
		{"date": "12/01/2026", "matter_id": k.Open, "from": "A", "to": "B", "miles": "1", "purpose": "C"},
		{"date": "2026-12-01", "matter_id": k.Open, "from": "", "to": "B", "miles": "1", "purpose": "C"},
		{"date": "2026-12-01", "matter_id": k.Open, "from": "A", "to": "B", "miles": "0", "purpose": "C"},
		{"date": "2026-12-01", "matter_id": k.Open, "from": "A", "to": "B", "miles": "1.234", "purpose": "C"},
		{"date": "2026-12-01", "matter_id": "", "from": "A", "to": "B", "miles": "1", "purpose": "C"},
	} {
		k.want(k.do(coretest.Staff, "POST", "/api/trips", body), http.StatusUnprocessableEntity)
	}
	// A trip not yet an expense can be deleted by its own person.
	mine := k.logTrip(coretest.Staff, k.Open, "4")
	k.want(k.do(coretest.Staff, "DELETE", "/api/trips/"+mine, nil), http.StatusOK)
	k.want(k.do(coretest.Staff, "GET", "/api/trips/"+mine+"/quote", nil), http.StatusNotFound)
}

// The module describes every JSON endpoint for agents, with paths under its server url
// and an operationId on each.
func TestOpenAPI(t *testing.T) {
	k := installed(t)
	r := k.want(k.do(coretest.Staff, "GET", "/api/openapi.json", nil), http.StatusOK)
	for _, p := range []string{`"url":"/m/mileage-log"`, `"/api/trips":`, `"/api/trips/{id}/quote":`, `"/api/trips/{id}/expense":`,
		`"operationId":"logTrip"`, `"operationId":"saveTripExpense"`} {
		if !strings.Contains(r.Body, p) {
			t.Fatalf("openapi lacks %s: %s", p, r.Body)
		}
	}
}
