package mileagelog

import (
	"bytes"
	"html/template"
	"net/http"
	"sync"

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

// layoutForms takes the setup bar's and Customize buttons' posts. The viewer must be one
// the module serves, as on every screen; the core then changes that viewer's layout
// only.
func (s *Server) layoutForms() http.HandlerFunc {
	h := modulekit.LayoutFormHandler(s.layoutClient())
	return s.guard(func(w http.ResponseWriter, r *http.Request, _ viewer) { h.ServeHTTP(w, r) })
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
// can't answer.
func (s *Server) layout(r *http.Request, page string) screenLayout {
	// The kit reads the context token, and the forms' way back, from the address. A
	// request that carries the token in a header or form field gets it put there, and
	// the one-time note of a form post ("Trip logged.") comes off, so a layout change
	// doesn't show it again. Every other part of the address (matter_id, the trip in
	// the path) stays, so Customize returns to the same screen.
	q := r.URL.Query()
	if q.Get(modulekit.ContextParam) == "" {
		if tok := contextToken(r); tok != "" {
			q.Set(modulekit.ContextParam, tok)
		}
	}
	q.Del("note")
	if q.Encode() != r.URL.RawQuery {
		u := *r.URL
		u.RawQuery = q.Encode()
		r = r.Clone(r.Context())
		r.URL = &u
	}
	v, err := modulekit.LayoutViewFor(r, s.layoutClient(), page, layoutAction)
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
// with data as the panel's data. Hidden panels are not drawn.
func drawScreen(l screenLayout, name string, data any) (*drawnScreen, error) {
	out := &drawnScreen{Bar: l.Bar(), Hidden: l.HiddenPanels("")}
	for _, side := range []bool{false, true} {
		for _, p := range l.Column("", side) {
			var buf bytes.Buffer
			if err := pages.ExecuteTemplate(&buf, name+"-"+p.ID, data); err != nil {
				return nil, err
			}
			d := drawnPanel{ID: p.ID, Title: p.Title, Buttons: l.Buttons(p.ID), Body: template.HTML(buf.String())}
			if side {
				out.Side = append(out.Side, d)
			} else {
				out.Main = append(out.Main, d)
			}
		}
	}
	return out, nil
}
