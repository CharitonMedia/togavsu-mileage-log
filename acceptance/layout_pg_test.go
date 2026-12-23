package acceptance

import (
	"html"
	"net/http"
	"net/url"
	"regexp"
	"slices"
	"strings"
	"testing"

	mileagelog "github.com/CharitonMedia/togavsu-mileage-log"
	"github.com/CharitonMedia/togavsu/pkg/modulekit"
	"github.com/CharitonMedia/togavsu/pkg/modulekit/coretest"
)

var panelIDs = regexp.MustCompile(`<section class="card panel" id="panel-([a-z]+)">`)

func panels(body string) []string {
	var ids []string
	for _, m := range panelIDs.FindAllStringSubmatch(body, -1) {
		ids = append(ids, m[1])
	}
	return ids
}

func field(body, name string) string {
	m := regexp.MustCompile(`name="` + name + `" value="([^"]*)"`).FindStringSubmatch(body)
	if m == nil {
		return ""
	}
	return html.UnescapeString(m[1])
}

// A staff user arranges the Mileage Log through the core's frame: the core lists the
// page for agents, the move shows on the next draw for that user only, and the
// attorney's screen keeps the standard order.
func TestStaffArrangesMileageLog(t *testing.T) {
	k := installed(t)
	page := modulekit.LayoutPageID(mileagelog.ID, "trips")
	if list := k.Staff.Must(http.StatusOK, "GET", "/api/v1/layout-pages", nil); !strings.Contains(list.Body, `"`+page+`"`) {
		t.Fatalf("layout-pages lacks %s: %s", page, list.Body)
	}
	tab := k.want(k.Tab(coretest.Staff, mileagelog.ID, "trips", ""), http.StatusOK)
	if !slices.Equal(panels(tab.Body), []string{"rate", "form", "trips"}) || !strings.Contains(tab.Body, `id="page-setups"`) {
		t.Fatalf("standard screen: %v", panels(tab.Body))
	}
	form := url.Values{"context": {field(tab.Body, "context")}, "page": {"trips"}, "back": {field(tab.Body, "back")},
		"csrf": {field(tab.Body, "csrf")}, "panel": {"trips"}, "op": {"up"}, "past": {"form"}}
	if r := k.Staff.Do("POST", "/m/"+mileagelog.ID+"/layout/panel", form, "X-CSRF-Token", ""); r.Code != http.StatusSeeOther || !strings.HasPrefix(r.Loc, "/m/"+mileagelog.ID+"/trips?") {
		t.Fatalf("move: %d %s %s", r.Code, r.Loc, r.Body)
	}
	if tab = k.Tab(coretest.Staff, mileagelog.ID, "trips", ""); !slices.Equal(panels(tab.Body), []string{"rate", "trips", "form"}) {
		t.Fatalf("after the move: %v", panels(tab.Body))
	}
	if tab = k.Tab(coretest.Attorney, mileagelog.ID, "trips", ""); !slices.Equal(panels(tab.Body), []string{"rate", "form", "trips"}) {
		t.Fatalf("the attorney's screen changed: %v", panels(tab.Body))
	}
}
