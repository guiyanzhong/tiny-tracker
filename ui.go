package main

// The server-rendered UI — a thin observer over the same store the JSON API
// uses. Logic (state grouping, LED classes, holds) lives here; templates/
// only place values.

import (
	"encoding/json"
	"fmt"
	"html/template"
	"net/http"
	"slices"
	"sort"
	"strconv"
	"strings"
)

const doneDays = 7 // closure is emotionally valuable but only when fresh

var stateGroups = []struct {
	Label  string
	States []string
}{
	{"Intake", []string{"new", "triaged", "spec-draft", "spec-signed", "planned"}},
	{"In flight", []string{"implementing", "reviewing", "testing", "deploying-test"}},
	{"Human gates", []string{"awaiting-acceptance", "proposing", "awaiting-approval"}},
	{"Shipping", []string{"merged", "releasing", "live"}},
	{"Done", []string{"closed", "rolled-back"}},
	{"Parked", []string{"blocked", "cancelled"}},
}

var boardCols = []struct {
	Label  string
	States []string
	Accent string
}{
	{"Intake", []string{"new", "triaged", "spec-draft", "spec-signed", "planned"}, "acc-intake"},
	{"In flight", []string{"implementing", "reviewing", "testing", "deploying-test"}, "acc-flight"},
	{"Human gates", []string{"awaiting-acceptance", "proposing", "awaiting-approval"}, "acc-gates"},
	{"Shipping", []string{"merged", "releasing", "live"}, "acc-ship"},
	{"Parked", []string{"blocked"}, "acc-park"},
}

// registerUIRoutes wires the HTML pages onto the shared mux (auth gate
// applies — /enter is the only open page door).
func (s *Server) registerUIRoutes(mux *http.ServeMux) {
	mux.HandleFunc("GET /enter", s.uiEnter)
	mux.HandleFunc("POST /enter", s.uiEnter)
	mux.HandleFunc("GET /{$}", s.uiIndex)
	mux.HandleFunc("GET /board", s.uiBoard)
	mux.HandleFunc("GET /topology", s.uiTopology)
	mux.HandleFunc("GET /actors", s.uiActors)
	mux.HandleFunc("GET /new", s.uiNew)
	mux.HandleFunc("GET /t/{ticket_id}", s.uiTicket)
	mux.HandleFunc("POST /t/{ticket_id}/move", s.uiMove)
	mux.HandleFunc("POST /t/{ticket_id}/comment", s.uiCommentPost)
	mux.HandleFunc("POST /t/{ticket_id}/bind", s.uiBind)
	mux.HandleFunc("POST /t/{ticket_id}/type", s.uiRetype)
}

func ticketRowOf(t Ticket, kvs map[string]string) ticketView {
	return ticketView{
		ID:           t.ID,
		DisplayID:    t.DisplayID,
		Type:         t.Type,
		Title:        t.Title,
		Reporter:     t.Reporter,
		Priority:     t.Priority,
		State:        t.State,
		CreatedShort: tsShort(t.CreatedAt),
		BindingChips: bindingChipsFor(kvs),
	}
}

// ---------- index (overview) ----------

func (s *Server) uiIndex(w http.ResponseWriter, r *http.Request) {
	who := actorOf(r)
	tickets, err := ListTickets(s.DB, "", r.URL.Query().Get("type"))
	if err != nil {
		s.renderError(w, 500, err.Error(), "")
		return
	}
	bmap, err := BindingsMap(s.DB)
	if err != nil {
		s.renderError(w, 500, err.Error(), "")
		return
	}
	p := &indexPage{baseCtx: newBaseCtx("list", who), TypeFilter: r.URL.Query().Get("type")}
	for _, b := range r.URL.Query()["bind"] {
		key, value, hasValue := parseBindSpec(b)
		if key != "" {
			p.BindFilters = append(p.BindFilters, bindFilter{Key: key, Value: value, HasValue: hasValue})
		}
	}
	if len(p.BindFilters) > 0 {
		filtered := tickets[:0]
		for _, t := range tickets {
			match := true
			for _, f := range p.BindFilters {
				if !bindMatch(bmap[t.ID], f.Key, f.Value, f.HasValue) {
					match = false
					break
				}
			}
			if match {
				filtered = append(filtered, t)
			}
		}
		tickets = filtered
	}
	byState := map[string][]ticketView{}
	for _, t := range tickets {
		row := ticketRowOf(t, bmap[t.ID])
		byState[t.State] = append(byState[t.State], row)
	}
	for _, g := range stateGroups {
		var group []ticketView
		for _, st := range g.States {
			group = append(group, byState[st]...)
		}
		if len(group) > 0 {
			p.Groups = append(p.Groups, ticketGroup{Label: g.Label, Tickets: group})
		}
	}
	s.renderPage(w, 200, "index.html", p)
}

// ---------- board ----------

func (s *Server) uiBoard(w http.ResponseWriter, r *http.Request) {
	who := actorOf(r)
	allt, err := ListTickets(s.DB, "", r.URL.Query().Get("type"))
	if err != nil {
		s.renderError(w, 500, err.Error(), "")
		return
	}
	var open []Ticket
	for _, t := range allt {
		if t.State != "closed" && t.State != "cancelled" {
			open = append(open, t)
		}
	}
	done, _ := RecentlyClosed(s.DB, doneDays)
	fresh, _ := RecentActivity(s.DB, 60)
	bmap, _ := BindingsMap(s.DB)

	p := &boardPage{baseCtx: newBaseCtx("board", who)}
	for _, def := range boardCols {
		col := boardColumn{Label: def.Label}
		for _, t := range open {
			if !slices.Contains(def.States, t.State) {
				continue
			}
			card := boardCard{ticketView: ticketRowOf(t, bmap[t.ID])}
			if act, isFresh := fresh[t.ID]; isFresh {
				// hot (<15min): pulsing at full brightness; warm (15-60min): steady dim glow
				card.LedClass = "led"
				if act.ActorKind == "agent" {
					card.LedClass += " agent"
				}
				if act.Age >= 900 {
					card.LedClass += " warm"
				}
				card.LedTitle = fmt.Sprintf("last activity %s by %s", tsShort(act.Ts), act.ActorKind)
			}
			col.Cards = append(col.Cards, card)
		}
		// a human-gate column glows the moment anything sits in it — the amber
		// "a person owes an answer here" signal the board exists to show
		classes := def.Accent
		if def.Accent == "acc-gates" && len(col.Cards) > 0 {
			classes += " hot"
		}
		if len(col.Cards) > 0 {
			classes += " nonempty"
		}
		col.Classes = classes
		p.Columns = append(p.Columns, col)
	}
	for _, t := range done {
		p.Done = append(p.Done, doneCard{
			ID: t.ID, DisplayID: t.DisplayID, Title: t.Title, Type: t.Type,
			ClosedOn: tsDate(t.StateSince),
		})
	}
	// hidden = cancelled + closed too old for the Done window
	cancelled, closed := 0, 0
	for _, t := range allt {
		if t.State == "cancelled" {
			cancelled++
		} else if t.State == "closed" {
			closed++
		}
	}
	p.Hidden = cancelled + closed - len(done)
	s.renderPage(w, 200, "board.html", p)
}

// ---------- topology ----------

func (s *Server) uiTopology(w http.ResponseWriter, r *http.Request) {
	who := actorOf(r)
	tickets, err := ListTickets(s.DB, "", "")
	if err != nil {
		s.renderError(w, 500, err.Error(), "")
		return
	}
	terminal := WorkflowTerminal()
	byState := map[string][]TopoChip{}
	for _, t := range tickets {
		if !terminal[t.State] {
			byState[t.State] = append(byState[t.State], TopoChip{
				ID: t.ID, DisplayID: t.DisplayID, Type: t.Type, Title: t.Title,
			})
		}
	}
	lay := topoLayout(WorkflowStates(), WorkflowEdges(), terminal, byState)
	gates := BallMap()
	fresh, _ := RecentActivity(s.DB, 60)
	// a state glows if anything inside it stirred recently — same semantics as board LEDs
	type ledInfo struct {
		kind string
		age  int
	}
	stateLed := map[string]ledInfo{}
	for _, t := range tickets {
		if act, isFresh := fresh[t.ID]; isFresh && !terminal[t.State] {
			if cur, ok := stateLed[t.State]; !ok || act.Age < cur.age {
				stateLed[t.State] = ledInfo{kind: act.ActorKind, age: act.Age}
			}
		}
	}
	p := &topoPage{baseCtx: newBaseCtx("topo", who), Width: lay.Width, Height: lay.Height, Paths: lay.Paths}
	names := make([]string, 0, len(lay.Nodes))
	for name := range lay.Nodes {
		names = append(names, name)
	}
	sort.Strings(names)
	for _, name := range names {
		n := *lay.Nodes[name]
		n.Gate = gates[name] != ""
		if led, ok := stateLed[name]; ok {
			n.LedClass = "led"
			if led.kind == "agent" {
				n.LedClass += " agent"
			}
			if led.age >= 900 {
				n.LedClass += " warm"
			}
		}
		p.Nodes = append(p.Nodes, n)
	}
	s.renderPage(w, 200, "topology.html", p)
}

// ---------- actors ----------

func (s *Server) uiActors(w http.ResponseWriter, r *http.Request) {
	who := actorOf(r)
	actors, err := ListActors(s.DB)
	if err != nil {
		s.renderError(w, 500, err.Error(), "")
		return
	}
	bmap, err := BindingsMap(s.DB)
	if err != nil {
		s.renderError(w, 500, err.Error(), "")
		return
	}
	allt, err := ListTickets(s.DB, "", "")
	if err != nil {
		s.renderError(w, 500, err.Error(), "")
		return
	}
	openByID := map[int64]Ticket{}
	for _, t := range allt {
		if t.State != "closed" && t.State != "cancelled" {
			openByID[t.ID] = t
		}
	}
	toks, _ := ListTokens(s.DB)
	tokensByActor := map[string][]tokenView{}
	for _, t := range toks {
		tokensByActor[t.Actor] = append(tokensByActor[t.Actor], tokenView{
			Prefix: t.Prefix, Label: t.Label, CreatedOn: tsDate(t.CreatedAt),
			RevokedOn: tsDate(t.RevokedAt), Revoked: t.RevokedAt != "",
		})
	}

	p := &actorsPage{baseCtx: newBaseCtx("actors", who), Tokens: tokensByActor}
	for _, a := range actors {
		av := actorView{Name: a.Name, Kind: a.Kind, Role: a.Role, Email: a.Email}
		// holdings: any binding whose value names this actor means they hold
		// that ticket under that key (assignee, reviewer, notify... — the key
		// space is open, so scan them all rather than hard-coding a list)
		tids := make([]int64, 0, len(bmap))
		for tid := range bmap {
			tids = append(tids, tid)
		}
		sort.Slice(tids, func(i, j int) bool { return tids[i] < tids[j] })
		for _, tid := range tids {
			t, ok := openByID[tid]
			if !ok {
				continue
			}
			keys := make([]string, 0, len(bmap[tid]))
			for k := range bmap[tid] {
				keys = append(keys, k)
			}
			sort.Strings(keys)
			for _, k := range keys {
				if bmap[tid][k] == a.Name {
					short, _ := truncateRunes(t.Title, 28)
					av.Holds = append(av.Holds, holdView{
						Key: k, KeyValue: a.Name, Href: bindFilterHref(k, a.Name),
						ID: tid, DisplayID: t.DisplayID, TitleShort: short,
					})
				}
			}
		}
		// ball waits are the state-machine-derived counterpart: no binding involved at all
		if ball, err := TicketsWaitingOn(s.DB, a.Name); err == nil {
			for _, t := range ball {
				short, _ := truncateRunes(t.Title, 28)
				av.Ball = append(av.Ball, ballView{ID: t.ID, DisplayID: t.DisplayID, TitleShort: short})
			}
		}
		p.Actors = append(p.Actors, av)
	}
	// visibility is not management: everyone can see how many live keys each
	// actor holds (prefix/label/age — the hash is all we store, so the secret
	// itself is undisplayable by construction). Minting/revoking stays in the
	// operator CLI.
	s.renderPage(w, 200, "actors.html", p)
}

// ---------- new ticket ----------

func (s *Server) uiNew(w http.ResponseWriter, r *http.Request) {
	s.renderPage(w, 200, "new.html", &newPage{baseCtx: newBaseCtx("new", actorOf(r))})
}

// ---------- ticket detail ----------

// renderEventHTML is the EVT_RENDER table: one timeline event → trusted HTML
// (values escaped here; the template injects .HTML without re-escaping).
func renderEventHTML(e Event) template.HTML {
	str := func(p *string) string {
		if p == nil {
			return ""
		}
		return *p
	}
	switch e.Kind {
	case "create":
		return template.HTML("created this ticket")
	case "transition":
		out := htmlEsc(str(e.FromState)) + " → <b>" + htmlEsc(str(e.ToState)) + "</b>"
		if v := str(e.Value); v != "" {
			out += " — " + htmlEsc(v)
		}
		return template.HTML(out)
	case "comment":
		return renderComment(str(e.Value))
	case "retype":
		out := htmlEsc(str(e.FromState)) + " → <b>" + htmlEsc(str(e.ToState)) + "</b>"
		if v := str(e.Value); v != "" {
			out += " — " + htmlEsc(v)
		}
		return template.HTML("retyped " + out)
	case "binding":
		return template.HTML("bound <code>" + htmlEsc(str(e.Key)) + "</code> = <code>" + htmlEsc(str(e.Value)) + "</code>")
	case "attachment":
		var p struct {
			Filename string `json:"filename"`
			Stored   string `json:"stored"`
			Mime     string `json:"mime"`
		}
		if err := json.Unmarshal([]byte(e.Payload), &p); err != nil {
			return template.HTML(`<div class="meta">unreadable attachment</div>`)
		}
		url := "/api/attachments/" + htmlEsc(p.Stored)
		name := p.Filename
		if name == "" {
			name = "file"
		}
		name = htmlEsc(name)
		if strings.HasPrefix(p.Mime, "image/") {
			return template.HTML(`<a href="` + url + `" target="_blank"><img src="` + url + `" class="att-img"></a><div class="meta">` + name + `</div>`)
		}
		return template.HTML(`<a href="` + url + `">` + name + `</a>`)
	default:
		return template.HTML(htmlEsc(e.Kind))
	}
}

func (s *Server) uiTicket(w http.ResponseWriter, r *http.Request) {
	tid, ok := pathTicketID(w, r)
	if !ok {
		return
	}
	who := actorOf(r)
	t, err := GetTicket(s.DB, tid)
	if err != nil {
		s.renderError(w, 404, err.Error(), "")
		return
	}
	p := &ticketPage{
		baseCtx: newBaseCtx("", who),
		T: ticketDetailView{
			ID: t.ID, DisplayID: t.DisplayID, Type: t.Type, Title: t.Title,
			Priority: t.Priority, Reporter: t.Reporter, System: t.System,
			Environment: t.Environment, Body: t.Body, Repro: t.Repro,
			State: t.State, CreatedShort: tsShort(t.CreatedAt),
		},
	}
	terminal := WorkflowTerminal()
	p.Terminal = terminal[t.State]
	var chipKeys []string
	for k := range t.Bindings {
		chipKeys = append(chipKeys, k)
	}
	sort.Strings(chipKeys)
	for _, k := range chipKeys {
		v := t.Bindings[k]
		url := ""
		if strings.HasPrefix(v, "http") {
			url = v
		}
		p.BindingChips = append(p.BindingChips, bindingChipView{Key: k, Value: v, URL: url})
	}
	// transition shortcuts: forward motion first, then parking/terminal;
	// out-of-block target is computed server-side in transition
	cur := t.State
	edgeSet := map[string]bool{}
	for to := range WorkflowEdges()[cur] {
		edgeSet[to] = true
	}
	if !p.Terminal && cur != "blocked" {
		edgeSet["blocked"] = true
		edgeSet["cancelled"] = true
	}
	if cur == "blocked" {
		edgeSet = map[string]bool{}
	}
	if len(edgeSet) > 0 && !p.Terminal {
		var nxts []string
		for n := range edgeSet {
			nxts = append(nxts, n)
		}
		sort.Strings(nxts)
		var forward []string
		for _, n := range nxts {
			if n != "blocked" && n != "cancelled" {
				forward = append(forward, n)
			}
		}
		if edgeSet["blocked"] {
			forward = append(forward, "blocked")
		}
		if edgeSet["cancelled"] {
			forward = append(forward, "cancelled")
		}
		for _, n := range forward {
			p.Moves = append(p.Moves, moveView{State: n, Terminal: n == "cancelled"})
		}
	}
	p.IsMeeting = t.Type == "meeting"
	p.Types = ticketTypes
	for _, e := range t.Events {
		p.Events = append(p.Events, eventView{
			TsShort: tsShort(e.Ts), Actor: e.Actor, ActorKind: e.ActorKind,
			Kind: e.Kind, Mine: e.Actor == who.Name,
			HTML: renderEventHTML(e),
		})
	}
	s.renderPage(w, 200, "ticket.html", p)
}

// ---------- form posts ----------

func (s *Server) uiMove(w http.ResponseWriter, r *http.Request) {
	tid, ok := pathTicketID(w, r)
	if !ok {
		return
	}
	if err := r.ParseForm(); err != nil {
		s.renderError(w, 400, "bad form", "/t/"+strconv.FormatInt(tid, 10))
		return
	}
	who := actorOf(r)
	if err := Transition(s.DB, tid, r.PostFormValue("to_state"), who.Name, who.Kind, ""); err != nil {
		s.renderError(w, 400, err.Error(), fmt.Sprintf("/t/%d", tid))
		return
	}
	http.Redirect(w, r, fmt.Sprintf("/t/%d", tid), http.StatusSeeOther)
}

func (s *Server) uiBind(w http.ResponseWriter, r *http.Request) {
	tid, ok := pathTicketID(w, r)
	if !ok {
		return
	}
	if err := r.ParseForm(); err != nil {
		s.renderError(w, 400, "bad form", fmt.Sprintf("/t/%d", tid))
		return
	}
	who := actorOf(r)
	if err := Bind(s.DB, tid, r.PostFormValue("key"), r.PostFormValue("value"), who.Name, who.Kind); err != nil {
		s.renderError(w, 400, err.Error(), fmt.Sprintf("/t/%d", tid))
		return
	}
	http.Redirect(w, r, fmt.Sprintf("/t/%d", tid), http.StatusSeeOther)
}

func (s *Server) uiRetype(w http.ResponseWriter, r *http.Request) {
	tid, ok := pathTicketID(w, r)
	if !ok {
		return
	}
	if err := r.ParseForm(); err != nil {
		s.renderError(w, 400, "bad form", fmt.Sprintf("/t/%d", tid))
		return
	}
	who := actorOf(r)
	toType := r.PostFormValue("to_type")
	// no change requested → just go back (the form always posts the select)
	if cur, err := GetTicket(s.DB, tid); err == nil && cur.Type == toType {
		http.Redirect(w, r, fmt.Sprintf("/t/%d", tid), http.StatusSeeOther)
		return
	}
	if err := Retype(s.DB, tid, toType, who.Name, who.Kind, r.PostFormValue("note")); err != nil {
		s.renderError(w, 400, err.Error(), fmt.Sprintf("/t/%d", tid))
		return
	}
	http.Redirect(w, r, fmt.Sprintf("/t/%d", tid), http.StatusSeeOther)
}

func (s *Server) uiCommentPost(w http.ResponseWriter, r *http.Request) {
	tid, ok := pathTicketID(w, r)
	if !ok {
		return
	}
	if err := r.ParseForm(); err != nil {
		s.renderError(w, 400, "bad form", fmt.Sprintf("/t/%d", tid))
		return
	}
	who := actorOf(r)
	if err := Comment(s.DB, tid, r.PostFormValue("text"), who.Name, who.Kind); err != nil {
		s.renderError(w, 400, err.Error(), fmt.Sprintf("/t/%d", tid))
		return
	}
	http.Redirect(w, r, fmt.Sprintf("/t/%d", tid), http.StatusSeeOther)
}

// ---------- enter (the only open page door) ----------

func (s *Server) uiEnter(w http.ResponseWriter, r *http.Request) {
	if r.Method == http.MethodPost {
		if err := r.ParseForm(); err != nil {
			s.renderError(w, 400, "bad form", "")
			return
		}
		token := strings.TrimSpace(r.PostFormValue("token"))
		canon := CanonicalToken(token)
		if canon != "" {
			if _, _, ok, err := VerifyToken(s.DB, canon); err == nil && ok {
				http.SetCookie(w, &http.Cookie{
					Name:     "tt_token",
					Value:    canon,
					MaxAge:   90 * 86400,
					HttpOnly: true,
					SameSite: http.SameSiteLaxMode,
					Path:     "/",
				})
				http.Redirect(w, r, "/", http.StatusSeeOther)
				return
			}
		}
		// httponly: no JS access needed, forms carry it; samesite=lax
		// blocks cross-site POSTs from smuggling the capability.
		// cookie carries the canonical shape — the raw paste may hold
		// prose/unicode that cookies physically cannot encode
		s.renderPage(w, 403, "enter.html", &enterPage{baseCtx: baseCtx{}, Error: "unknown or revoked token"})
		return
	}
	s.renderPage(w, 200, "enter.html", &enterPage{baseCtx: baseCtx{}})
}

// ---------- error page ----------

func (s *Server) renderError(w http.ResponseWriter, status int, message, back string) {
	s.renderPage(w, status, "error.html", &errorPage{baseCtx: baseCtx{Chrome: true}, Message: message, Back: back})
}
