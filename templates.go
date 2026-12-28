package main

// Server-rendered UI templates: the 10 jinja2 files converted 1:1 to
// html/template, embedded into the binary. Block inheritance is emulated the
// standard way: base.html + _nav.html parse first, each page file is parsed
// into a Clone of that tree, redefining "content" (and, on board/topology,
// "head" — a later Parse with the same name replaces the earlier definition,
// which is exactly the override we want).

import (
	"embed"
	"fmt"
	"html/template"
	"net/http"
	"net/url"
	"strings"
)

//go:embed templates templates/_nav.html
var templateFS embed.FS

var tmplFuncs = template.FuncMap{
	// Python: request.state.actor[:1] | upper — avatar letter.
	"firstUpper": func(s string) string {
		r := []rune(s)
		if len(r) == 0 {
			return ""
		}
		return strings.ToUpper(string(r[0]))
	},
}

var uiPages = map[string]*template.Template{}

func init() {
	if err := loadUITemplates(); err != nil {
		panic("tiny-tracker: templates: " + err.Error())
	}
}

func loadUITemplates() error {
	base, err := template.New("base.html").Funcs(tmplFuncs).ParseFS(templateFS,
		"templates/base.html", "templates/_nav.html")
	if err != nil {
		return err
	}
	// default empty head block; board.html/topology.html replace it with
	// their meta-refresh definitions
	if _, err := base.Parse(`{{define "head"}}{{end}}`); err != nil {
		return err
	}
	pages := []string{
		"index.html", "board.html", "ticket.html", "topology.html",
		"actors.html", "new.html", "enter.html", "error.html",
	}
	for _, p := range pages {
		clone, err := base.Clone()
		if err != nil {
			return err
		}
		if _, err := clone.ParseFS(templateFS, "templates/"+p); err != nil {
			return fmt.Errorf("%s: %w", p, err)
		}
		uiPages[p] = clone
	}
	return nil
}

// ---------- view structs (data assembly in handlers, templates stay thin) ----------

// baseCtx carries what base.html/_nav.html need on every page. Python's
// render() setdefault("chrome", True) becomes Chrome defaulting true except
// for the auth page.
type baseCtx struct {
	Chrome    bool
	Active    string
	Actor     string
	ActorKind string
	SideStats *sideStats
}

func (b *baseCtx) base() *baseCtx { return b }

type sideStats struct {
	Open     int
	Inflight int
	Gates    int
	Done     int
}

// pageCtx lets renderPage reach the embedded base of any page struct.
type pageCtx interface{ base() *baseCtx }

func newBaseCtx(active string, who actorInfo) baseCtx {
	return baseCtx{Chrome: true, Active: active, Actor: who.Name, ActorKind: who.Kind}
}

// ---- index ----

type bindFilter struct {
	Key      string
	Value    string
	HasValue bool
}

type bindingChip struct{ Key, Value string }

type ticketView struct {
	ID           int64
	DisplayID    string
	Type         string
	Title        string
	Reporter     string
	Priority     string
	State        string
	CreatedShort string
	BindingChips []bindingChip
}

type ticketGroup struct {
	Label   string
	Tickets []ticketView
}

type indexPage struct {
	baseCtx
	TypeFilter  string
	BindFilters []bindFilter
	Groups      []ticketGroup
}

// ---- board ----

type boardCard struct {
	ticketView
	LedClass string
	LedTitle string
}

type doneCard struct {
	ID        int64
	DisplayID string
	Title     string
	Type      string
	ClosedOn  string // state_since date part
}

type boardColumn struct {
	Label   string
	Classes string
	Cards   []boardCard
}

type boardPage struct {
	baseCtx
	Columns []boardColumn
	Done    []doneCard
	Hidden  int
}

// ---- topology ----

type topoPage struct {
	baseCtx
	Width  float64
	Height float64
	Nodes  []TopoNode // sorted by state for deterministic output
	Paths  []TopoPath
}

// ---- actors ----

type holdView struct {
	Key        string
	KeyValue   string
	Href       string // precomputed bind-filter link
	ID         int64
	DisplayID  string
	TitleShort string
}

type ballView struct {
	ID         int64
	DisplayID  string
	TitleShort string
}

type actorView struct {
	Name  string
	Kind  string
	Role  string
	Email string
	Holds []holdView
	Ball  []ballView
}

type tokenView struct {
	Prefix    string
	Label     string
	CreatedOn string
	RevokedOn string
	Revoked   bool
}

type actorsPage struct {
	baseCtx
	Actors []actorView
	Tokens map[string][]tokenView
}

// ---- ticket ----

type ticketDetailView struct {
	ID           int64
	DisplayID    string
	Type         string
	Title        string
	Priority     string
	Reporter     string
	System       string
	Environment  string
	Body         string
	Repro        string
	State        string
	CreatedShort string
}

type bindingChipView struct{ Key, Value, URL string }

type moveView struct {
	State    string
	Terminal bool
}

type eventView struct {
	TsShort   string
	Actor     string
	ActorKind string
	Kind      string
	Mine      bool
	HTML      template.HTML
}

type ticketPage struct {
	baseCtx
	T            ticketDetailView
	Terminal     bool
	IsMeeting    bool
	BindingChips []bindingChipView
	Moves        []moveView
	Types        []string
	Events       []eventView
}

// ticketTypes is the single source of the type vocabulary the UI offers.
var ticketTypes = []string{"bug", "feature", "task", "meeting"}

// ---- new / enter / error ----

type newPage struct{ baseCtx }

type enterPage struct {
	baseCtx
	Error string
}

type errorPage struct {
	baseCtx
	Message string
	Back    string
}

// ---------- render ----------

func (s *Server) renderPage(w http.ResponseWriter, status int, page string, data pageCtx) {
	bc := data.base()
	if bc.Chrome {
		bc.SideStats = s.computeSideStats()
	}
	w.Header().Set("Content-Type", "text/html; charset=utf-8")
	w.WriteHeader(status)
	if err := uiPages[page].Execute(w, data); err != nil {
		// headers are already sent; the data assembly above makes template
		// errors near-impossible, but never fail silently
		fmt.Printf("tiny-tracker: template %s: %v\n", page, err)
	}
}

func (s *Server) computeSideStats() *sideStats {
	st := &sideStats{}
	allt, err := ListTickets(s.DB, "", "")
	if err != nil {
		return st
	}
	for _, t := range allt {
		switch t.State {
		case "closed", "cancelled":
		case "implementing", "reviewing", "testing", "deploying-test":
			st.Open++
			st.Inflight++
		case "awaiting-acceptance", "proposing", "awaiting-approval":
			st.Open++
			st.Gates++
		default:
			st.Open++
		}
	}
	if done, err := RecentlyClosed(s.DB, doneDays); err == nil {
		st.Done = len(done)
	}
	return st
}

// ---------- small display helpers ----------

// tsShort is Python's ts[:16].replace('T', ' '): "2026-12-28T01:41:59+0800"
// becomes "2026-12-28 01:41".
func tsShort(s string) string {
	if len(s) > 16 {
		s = s[:16]
	}
	return strings.Replace(s, "T", " ", 1)
}

func tsDate(s string) string {
	if len(s) > 10 {
		return s[:10]
	}
	return s
}

// chipValue shortens long binding values for cards (Python: ≤14 as-is, else
// 12 runes + ellipsis; hashes are long by nature).
func chipValue(v string) string {
	runes := []rune(v)
	if len(runes) <= 14 {
		return v
	}
	return string(runes[:12]) + "…"
}

func bindingChipsFor(kvs map[string]string) []bindingChip {
	if len(kvs) == 0 {
		return nil
	}
	keys := make([]string, 0, len(kvs))
	for k := range kvs {
		keys = append(keys, k)
	}
	sortStrings(keys)
	chips := make([]bindingChip, 0, len(keys))
	for _, k := range keys {
		chips = append(chips, bindingChip{Key: k, Value: chipValue(kvs[k])})
	}
	return chips
}

func bindFilterHref(key, value string) string {
	return "/?bind=" + url.QueryEscape(key) + "=" + url.QueryEscape(value)
}
