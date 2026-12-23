package mileagelog

import (
	"bytes"
	"context"
	"errors"
	"html/template"
	"net/http"
	"net/url"
	"strings"
	"sync"
	"time"

	"github.com/CharitonMedia/togavsu/pkg/modulekit"
)

// Screen layouts (PRD 8.6). Each screen is split into panels that every firm user
// (staff, paralegal, attorney or admin) can move, hide and save as named setups. The
// manifest's layout_pages list the panels in the order the screen drew them before; the
// core keeps each person's arrangement, and this file draws the screen in that order
// with the kit's setup bar and Customize buttons. A layout changes only where panels
// sit, never what data the viewer can read.

// layoutAction is the frame address of the layout form handler.
const layoutAction = Prefix + "/layout"

// layoutClient calls the core's module layout API with the module's token.
func (s *Server) layoutClient() modulekit.LayoutClient {
	return modulekit.LayoutClient{Core: s.c.Core, Token: s.c.Token, Module: ID, HTTP: s.c.HTTP}
}

// layoutWait is how long a screen waits for the core to answer its layout read before
// it draws the panels in the manifest's order with no setup bar. A core that takes the
// request and never answers would otherwise hold the screen blank, because the module's
// HTTP client has no overall timeout. It bounds only the layout read; the screen's data
// reads keep the request's context. The layout form posts and the JSON layout
// endpoints get the same wait.
var layoutWait = time.Duration(int64(three) * nanosPerSecond)

// errEmptyLayout is a core answer that names no panels.
var errEmptyLayout = errors.New("the core's layout answer has no panels")

// errOtherViewer is a layout form whose context field names someone other than the
// viewer the module checked.
var errOtherViewer = &inputError{Status: http.StatusForbidden, Code: "forbidden", Msg: "This form is for a different sign-in. Reload the page and try again."}

// layoutForms takes the setup bar's and Customize buttons' posts. The viewer must be one
// the module serves, as on every screen, and the form's context field must be that same
// viewer's token: the kit changes the layout of the person the form names, so a form
// naming anyone else is refused before it reaches the core.
func (s *Server) layoutForms() http.HandlerFunc {
	h := modulekit.LayoutFormHandler(s.layoutClient())
	return s.guard(func(w http.ResponseWriter, r *http.Request, v viewer) {
		if err := r.ParseForm(); err != nil || r.PostFormValue(modulekit.ContextParam) != v.Token {
			s.render(w, errOtherViewer.Status, "error", map[string]any{"Status": errOtherViewer.Status,
				"Body": map[string]any{"code": errOtherViewer.Code, "message": errOtherViewer.Msg}})
			return
		}
		// The way back names the token the page opened with, which may have run out since
		// (pages/app.js refreshes it every minute). Send the frame back with the token this
		// post was checked with, so the screen opens after the change.
		if back, err := url.Parse(r.PostFormValue("back")); err == nil && back.Query().Has(modulekit.ContextParam) {
			q := back.Query()
			q.Set(modulekit.ContextParam, v.Token)
			back.RawQuery = q.Encode()
			r.PostForm.Set("back", back.String())
		}
		// The core gets layoutWait to answer the change, as a screen's layout read does;
		// a core that never answers ends in the kit's "couldn't save" notice on the screen.
		ctx, cancel := context.WithTimeout(r.Context(), layoutWait)
		defer cancel()
		h.ServeHTTP(w, r.WithContext(ctx))
	})
}

// screenLayout is one screen's layout: the viewer's arrangement when the core answers
// (live), else the manifest's order with no setup bar, so the screen always draws.
type screenLayout struct {
	modulekit.LayoutView
	live bool
}

// Bar, Buttons and HiddenPanels draw nothing on the fallback layout.
func (l screenLayout) Bar() template.HTML {
	if !l.live {
		return ""
	}
	return l.LayoutView.Bar()
}

func (l screenLayout) Buttons(panel string) template.HTML {
	if !l.live {
		return ""
	}
	return l.LayoutView.Buttons(panel)
}

func (l screenLayout) HiddenPanels(tab string) template.HTML {
	if !l.live {
		return ""
	}
	return l.LayoutView.HiddenPanels(tab)
}

// layout reads the viewer's arrangement of page, or the manifest's order when the core
// can't answer within layoutWait. tok is the context token the module's guard verified;
// the kit reads it, and the forms' way back, from the address, so it goes there in place
// of whatever the address carried (a request with the token in a header only gets it
// added). The one-time note of a form post ("Trip logged.") comes off, so a layout change
// doesn't show it again. Every other part of the address (matter_id, the trip in the
// path) stays, so Customize returns to the same screen.
func (s *Server) layout(r *http.Request, page, tok string) screenLayout {
	q := r.URL.Query()
	q.Set(modulekit.ContextParam, tok)
	q.Del("note")
	ctx, cancel := context.WithTimeout(r.Context(), layoutWait)
	defer cancel()
	u := *r.URL
	u.RawQuery = q.Encode()
	lr := r.Clone(ctx)
	lr.URL = &u
	v, err := modulekit.LayoutViewFor(lr, s.layoutClient(), page, layoutAction)
	// A core answer with no panels (an empty or unreadable arrangement) would draw an
	// empty screen; it gets the manifest's order like a core that can't answer.
	if err == nil && len(v.Arrangement.Panels) == zero {
		err = errEmptyLayout
	}
	if err == nil {
		return screenLayout{LayoutView: v, live: true}
	}
	s.c.Log.Printf("mileage-log: layout of %s: %v", page, err)
	return screenLayout{LayoutView: modulekit.LayoutView{Page: page, Arrangement: declaredLayout(page)}}
}

var (
	declaredOnce  sync.Once
	declaredPages map[string]modulekit.LayoutPage
)

// declaredLayout is page as the manifest declares it: the standard layout.
func declaredLayout(page string) modulekit.LayoutArrangement {
	declaredOnce.Do(func() {
		declaredPages = map[string]modulekit.LayoutPage{}
		raw, err := packageFS.ReadFile("package/" + modulekit.ManifestFile)
		if err != nil {
			return
		}
		m, err := modulekit.ParseManifest(raw)
		if err != nil {
			return
		}
		for _, p := range m.LayoutPages {
			declaredPages[p.ID] = p
		}
	})
	p := declaredPages[page]
	a := modulekit.LayoutArrangement{Page: modulekit.LayoutPageID(ID, page), Title: p.Title}
	for _, side := range []bool{false, true} {
		order := zero
		for _, pn := range p.Panels {
			if pn.Side != side {
				continue
			}
			col := "main"
			if side {
				col = "side"
			}
			a.Panels = append(a.Panels, modulekit.LayoutPanel{ID: pn.ID, Title: pn.Title, Tab: pn.Tab, Column: col, Side: side, Hidden: pn.Hidden, Order: order})
			order++
		}
	}
	return a
}

// drawnPanel is one shown panel with its body drawn.
type drawnPanel struct {
	ID, Title string
	Buttons   template.HTML
	Body      template.HTML
}

// drawnScreen is a screen's panels in the viewer's order, for the "panels" template.
type drawnScreen struct {
	Bar        template.HTML
	Main, Side []drawnPanel
	Hidden     template.HTML
}

// drawScreen draws each shown panel of l from the template named <name>-<panel id>,
// with data as the panel's data; base is data's Base, told first which panels show.
// Hidden panels are not drawn, and neither is a panel whose body draws nothing, so the
// Customize buttons move a panel only past panels the viewer can see.
func drawScreen(l screenLayout, name string, base *Base, data any) (*drawnScreen, error) {
	return drawScreenWith(pages, l, name, base, data)
}

// drawScreenWith is drawScreen with the panel templates taken from set.
func drawScreenWith(set *template.Template, l screenLayout, name string, base *Base, data any) (*drawnScreen, error) {
	base.shown = map[string]bool{}
	for _, p := range l.Arrangement.Panels {
		base.shown[p.ID] = !p.Hidden
	}
	bodies := map[string]template.HTML{}
	for _, p := range l.Arrangement.Panels {
		if p.Hidden {
			continue
		}
		var buf bytes.Buffer
		if err := set.ExecuteTemplate(&buf, name+"-"+p.ID, data); err != nil {
			return nil, err
		}
		if strings.TrimSpace(buf.String()) == "" {
			base.shown[p.ID] = false
			continue
		}
		bodies[p.ID] = template.HTML(buf.String())
	}
	// The buttons are worked out on the panels that are drawn.
	drawnView := l
	drawnView.Arrangement.Panels = nil
	for _, p := range l.Arrangement.Panels {
		if _, ok := bodies[p.ID]; ok || p.Hidden {
			drawnView.Arrangement.Panels = append(drawnView.Arrangement.Panels, p)
		}
	}
	out := &drawnScreen{Bar: l.Bar(), Hidden: l.HiddenPanels("")}
	for _, side := range []bool{false, true} {
		for _, p := range drawnView.Column("", side) {
			d := drawnPanel{ID: p.ID, Title: p.Title, Buttons: drawnView.Buttons(p.ID), Body: bodies[p.ID]}
			if side {
				out.Side = append(out.Side, d)
			} else {
				out.Main = append(out.Main, d)
			}
		}
	}
	return out, nil
}
