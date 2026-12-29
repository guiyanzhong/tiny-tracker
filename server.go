package main

// tiny-tracker HTTP app: JSON API + minimal server-rendered UI (the UI lives
// in ui.go on top of this routing core).
//
// Single write path: every mutation goes through the Phase-A store functions.
// The API is the product — the HTML UI is a thin observer over it, so agents
// and humans share exactly the same capabilities.

import (
	"context"
	"embed"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"sort"
	"strconv"
	"strings"
)

//go:embed static
var staticFS embed.FS

// resolveDBPath mirrors Python: $TRACKER_DB wins, else ~/.tiny-tracker/tracker.db.
func resolveDBPath() string {
	if p := os.Getenv("TRACKER_DB"); p != "" {
		return p
	}
	home, err := os.UserHomeDir()
	if err != nil {
		return ".tiny-tracker/tracker.db"
	}
	return filepath.Join(home, ".tiny-tracker", "tracker.db")
}

// Server is the HTTP app: one database file, stdlib routing.
type Server struct {
	DB string
}

// ---------- JSON view shapes (byte-compatible with the Python dicts) ----------

// ticketJSON is a tickets-table row plus display_id — the list/ball shape.
type ticketJSON struct {
	ID          int64  `json:"id"`
	Type        string `json:"type"`
	Title       string `json:"title"`
	Priority    string `json:"priority"`
	Reporter    string `json:"reporter"`
	System      string `json:"system"`
	Environment string `json:"environment"`
	Body        string `json:"body"`
	Repro       string `json:"repro"`
	State       string `json:"state"`
	CreatedAt   string `json:"created_at"`
	DisplayID   string `json:"display_id"`
}

// ticketDetailJSON is get_ticket's shape: row + bindings + events.
type ticketDetailJSON struct {
	ticketJSON
	Bindings map[string]string `json:"bindings"`
	Events   []eventJSON       `json:"events"`
}

// eventJSON is one ledger row; nullable columns serialize as null.
type eventJSON struct {
	ID        int64   `json:"id"`
	TicketID  int64   `json:"ticket_id"`
	Ts        string  `json:"ts"`
	Actor     string  `json:"actor"`
	ActorKind string  `json:"actor_kind"`
	Kind      string  `json:"kind"`
	FromState *string `json:"from_state"`
	ToState   *string `json:"to_state"`
	Key       *string `json:"key"`
	Value     *string `json:"value"`
	Payload   string  `json:"payload"`
}

func ticketToJSON(t Ticket) ticketJSON {
	return ticketJSON{
		ID: t.ID, Type: t.Type, Title: t.Title, Priority: t.Priority,
		Reporter: t.Reporter, System: t.System, Environment: t.Environment,
		Body: t.Body, Repro: t.Repro, State: t.State, CreatedAt: t.CreatedAt,
		DisplayID: t.DisplayID,
	}
}

func ticketToDetail(t Ticket) ticketDetailJSON {
	d := ticketDetailJSON{ticketJSON: ticketToJSON(t), Bindings: t.Bindings}
	if d.Bindings == nil {
		d.Bindings = map[string]string{}
	}
	events := t.Events
	if events == nil {
		events = []Event{}
	}
	for _, e := range events {
		d.Events = append(d.Events, eventJSON{
			ID: e.ID, TicketID: e.TicketID, Ts: e.Ts, Actor: e.Actor,
			ActorKind: e.ActorKind, Kind: e.Kind, FromState: e.FromState,
			ToState: e.ToState, Key: e.Key, Value: e.Value, Payload: e.Payload,
		})
	}
	if d.Events == nil {
		d.Events = []eventJSON{}
	}
	return d
}

// ---------- request identity ----------

type actorCtxKey struct{}

type actorInfo struct{ Name, Kind string }

// actorOf returns the verified identity carried by the request ("" when the
// open doors /enter and /static served it anonymously).
func actorOf(r *http.Request) actorInfo {
	if v, ok := r.Context().Value(actorCtxKey{}).(actorInfo); ok {
		return v
	}
	return actorInfo{}
}

// ---------- small helpers ----------

func errJSON(w http.ResponseWriter, msg string, status int) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(status)
	json.NewEncoder(w).Encode(map[string]string{"error": msg})
}

// writeJSON marshals v with Python-JSONResponse semantics: no HTML escaping
// of <>& (Go's json.Encoder escapes them by default), trailing newline.
func writeJSON(w http.ResponseWriter, status int, v any) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(status)
	enc := json.NewEncoder(w)
	enc.SetEscapeHTML(false)
	enc.Encode(v)
}

// trackerHTTPError maps store errors onto the Python response shapes:
// TrackerError → 400 (404 where Python used it), anything else → 500.
func trackerHTTPError(w http.ResponseWriter, err error, notFound bool) {
	var te TrackerError
	if errors.As(err, &te) {
		status := 400
		if notFound {
			status = 404
		}
		errJSON(w, string(te), status)
		return
	}
	errJSON(w, "internal error: "+err.Error(), 500)
}

// pathTicketID parses the {ticket_id} segment; Python's int route converter
// 404s on non-numeric paths before the handler runs.
func pathTicketID(w http.ResponseWriter, r *http.Request) (int64, bool) {
	id, err := strconv.ParseInt(r.PathValue("ticket_id"), 10, 64)
	if err != nil {
		errJSON(w, "not found", 404)
		return 0, false
	}
	return id, true
}

// jsonBody decodes a JSON object body; "" for missing keys (Python d.get).
type jsonBody map[string]any

func readJSONBody(w http.ResponseWriter, r *http.Request) (jsonBody, bool) {
	var d map[string]any
	if err := json.NewDecoder(r.Body).Decode(&d); err != nil {
		errJSON(w, "invalid json", 400)
		return nil, false
	}
	if d == nil {
		d = map[string]any{}
	}
	return d, true
}

// str returns the string value at key; missing or null → def (Python's
// d.get(key, def) — an explicit null reads as "", like Python's None
// stringifying through the store's validations).
func (d jsonBody) str(key, def string) string {
	v, ok := d[key]
	if !ok || v == nil {
		return def
	}
	s, ok := v.(string)
	if !ok {
		return ""
	}
	return s
}

// ---------- routes ----------

// routes builds the full route table (API + UI + static).
func (s *Server) routes() http.Handler {
	mux := http.NewServeMux()

	// JSON API — same paths, methods, status codes as app.py
	mux.HandleFunc("GET /api/meta", s.apiMeta)
	mux.HandleFunc("GET /api/ball", s.apiBall)
	mux.HandleFunc("GET /api/tickets", s.apiListTickets)
	mux.HandleFunc("POST /api/tickets", s.apiCreateTicket)
	mux.HandleFunc("GET /api/tickets/{ticket_id}", s.apiGetTicket)
	mux.HandleFunc("POST /api/tickets/{ticket_id}/transition", s.apiTransition)
	mux.HandleFunc("POST /api/tickets/{ticket_id}/comment", s.apiComment)
	mux.HandleFunc("POST /api/tickets/{ticket_id}/binding", s.apiBind)
	mux.HandleFunc("POST /api/tickets/{ticket_id}/type", s.apiRetype)
	mux.HandleFunc("POST /api/tickets/{ticket_id}/attachments", s.apiUploadAttachment)
	mux.HandleFunc("GET /api/attachments/{stored}", s.apiGetAttachment)

	// static assets — embedded, the only other open door
	mux.HandleFunc("GET /static/{path...}", s.serveStatic)

	// server-rendered UI (ui.go)
	s.registerUIRoutes(mux)

	return s.tokenGate(mux)
}

// ---------- bearer token auth ----------

// tokenGate is the middleware every request crosses. Every request carries a
// verified identity or it does not pass. Token arrives as Bearer header
// (agents/curl) or tt_token cookie (browsers). /enter and /static are the only
// open doors — you cannot even READ without a token: the board leaks project
// state like any internal tool.
func (s *Server) tokenGate(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		path := r.URL.Path
		token := ""
		if auth := r.Header.Get("Authorization"); strings.HasPrefix(auth, "Bearer ") {
			token = strings.TrimSpace(strings.TrimPrefix(auth, "Bearer "))
		}
		if token == "" {
			if c, err := r.Cookie("tt_token"); err == nil {
				token = c.Value
			}
		}
		authed := false
		var who actorInfo
		if token != "" {
			actor, kind, ok, err := VerifyToken(s.DB, token)
			if err != nil {
				errJSON(w, "internal error: "+err.Error(), 500)
				return
			}
			if ok {
				who = actorInfo{actor, kind}
				authed = true
			}
		}
		if !authed {
			if path == "/enter" || strings.HasPrefix(path, "/static/") {
				next.ServeHTTP(w, r)
				return
			}
			if strings.HasPrefix(path, "/api/") {
				errJSON(w, "unauthorized — present a bearer token (see operator CLI token-create)", 401)
				return
			}
			http.Redirect(w, r, "/enter", http.StatusSeeOther)
			return
		}
		ctx := context.WithValue(r.Context(), actorCtxKey{}, who)
		next.ServeHTTP(w, r.WithContext(ctx))
	})
}

// ---------- JSON API handlers ----------

func (s *Server) apiCreateTicket(w http.ResponseWriter, r *http.Request) {
	d, okBody := readJSONBody(w, r)
	if !okBody {
		return
	}
	who := actorOf(r)
	reporter := d.str("reporter", "")
	if reporter == "" {
		// reporter defaults to the verified creator but stays a free field:
		// filing a bug on behalf of a colleague is legitimate and meaningful
		reporter = who.Name
	}
	ticketType := d.str("type", "")
	tid, err := CreateTicket(s.DB, NewTicket{
		Type:        ticketType,
		Title:       d.str("title", ""),
		Reporter:    reporter,
		Priority:    d.str("priority", "P1"),
		System:      d.str("system", ""),
		Environment: d.str("environment", ""),
		Body:        d.str("body", ""),
		Repro:       d.str("repro", ""),
		Actor:       who.Name,
		ActorKind:   who.Kind,
	})
	if err != nil {
		trackerHTTPError(w, err, false)
		return
	}
	writeJSON(w, 201, map[string]any{"id": tid, "display_id": displayIDFor(tid, ticketType)})
}

func (s *Server) apiListTickets(w http.ResponseWriter, r *http.Request) {
	q := r.URL.Query()
	tickets, err := ListTickets(s.DB, q.Get("state"), q.Get("type"))
	if err != nil {
		trackerHTTPError(w, err, false)
		return
	}
	// repeated bind params are AND filters: 'key' or 'key=value'
	type spec struct {
		key, value string
		hasValue   bool
	}
	var specs []spec
	for _, b := range q["bind"] {
		if strings.TrimSpace(b) == "" {
			continue
		}
		key, value, hasValue := parseBindSpec(b)
		specs = append(specs, spec{key, value, hasValue})
	}
	if len(specs) > 0 {
		bmap, err := BindingsMap(s.DB)
		if err != nil {
			trackerHTTPError(w, err, false)
			return
		}
		filtered := tickets[:0]
		for _, t := range tickets {
			kvs := bmap[t.ID]
			match := true
			for _, sp := range specs {
				if !bindMatch(kvs, sp.key, sp.value, sp.hasValue) {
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
	out := make([]ticketJSON, len(tickets))
	for i, t := range tickets {
		out[i] = ticketToJSON(t)
	}
	writeJSON(w, 200, map[string]any{"tickets": out})
}

func (s *Server) apiGetTicket(w http.ResponseWriter, r *http.Request) {
	tid, ok := pathTicketID(w, r)
	if !ok {
		return
	}
	t, err := GetTicket(s.DB, tid)
	if err != nil {
		trackerHTTPError(w, err, true) // not-found is the only TrackerError here
		return
	}
	writeJSON(w, 200, ticketToDetail(t))
}

func (s *Server) apiTransition(w http.ResponseWriter, r *http.Request) {
	tid, ok := pathTicketID(w, r)
	if !ok {
		return
	}
	d, okBody := readJSONBody(w, r)
	if !okBody {
		return
	}
	who := actorOf(r)
	// identity comes from the token only — a client-supplied "actor" field
	// is dead weight, never consulted
	err := Transition(s.DB, tid, d.str("to_state", ""), who.Name, who.Kind, d.str("note", ""))
	if err != nil {
		trackerHTTPError(w, err, false)
		return
	}
	writeJSON(w, 200, map[string]bool{"ok": true})
}

func (s *Server) apiComment(w http.ResponseWriter, r *http.Request) {
	tid, ok := pathTicketID(w, r)
	if !ok {
		return
	}
	d, okBody := readJSONBody(w, r)
	if !okBody {
		return
	}
	who := actorOf(r)
	if err := Comment(s.DB, tid, d.str("text", ""), who.Name, who.Kind); err != nil {
		trackerHTTPError(w, err, false)
		return
	}
	writeJSON(w, 200, map[string]bool{"ok": true})
}

func (s *Server) apiRetype(w http.ResponseWriter, r *http.Request) {
	tid, ok := pathTicketID(w, r)
	if !ok {
		return
	}
	d, okBody := readJSONBody(w, r)
	if !okBody {
		return
	}
	who := actorOf(r)
	if err := Retype(s.DB, tid, d.str("to_type", ""), who.Name, who.Kind, d.str("note", "")); err != nil {
		trackerHTTPError(w, err, false)
		return
	}
	writeJSON(w, 200, map[string]bool{"ok": true})
}

func (s *Server) apiBind(w http.ResponseWriter, r *http.Request) {
	tid, ok := pathTicketID(w, r)
	if !ok {
		return
	}
	d, okBody := readJSONBody(w, r)
	if !okBody {
		return
	}
	who := actorOf(r)
	if err := Bind(s.DB, tid, d.str("key", ""), d.str("value", ""), who.Name, who.Kind); err != nil {
		trackerHTTPError(w, err, false)
		return
	}
	writeJSON(w, 200, map[string]bool{"ok": true})
}

func (s *Server) apiUploadAttachment(w http.ResponseWriter, r *http.Request) {
	// Raw-bytes upload: the body IS the file, filename in query params.
	// Multipart is the wrong shape for paste-upload (the client already holds
	// raw bytes), so this endpoint sidesteps it entirely.
	tid, ok := pathTicketID(w, r)
	if !ok {
		return
	}
	data, err := io.ReadAll(r.Body)
	if err != nil {
		errJSON(w, "read body failed", 400)
		return
	}
	mime := r.Header.Get("Content-Type")
	if mime == "" {
		mime = "application/octet-stream"
	}
	mime = strings.SplitN(mime, ";", 2)[0]
	name := r.URL.Query().Get("name")
	if name == "" {
		name = "file"
	}
	who := actorOf(r)
	out, err := Attach(s.DB, tid, name, data, mime, who.Name, who.Kind)
	if err != nil {
		trackerHTTPError(w, err, false)
		return
	}
	writeJSON(w, 201, out)
}

func (s *Server) apiGetAttachment(w http.ResponseWriter, r *http.Request) {
	stored := r.PathValue("stored")
	if strings.Contains(stored, "/") || strings.Contains(stored, "..") {
		errJSON(w, "bad name", 400)
		return
	}
	dbAbs, err := filepath.Abs(s.DB)
	if err != nil {
		errJSON(w, "internal error", 500)
		return
	}
	path := filepath.Join(filepath.Dir(dbAbs), "attachments", stored)
	data, err := os.ReadFile(path)
	if err != nil {
		errJSON(w, "not found", 404)
		return
	}
	mime := "application/octet-stream"
	switch strings.ToLower(filepath.Ext(stored)) {
	case ".png":
		mime = "image/png"
	case ".jpg", ".jpeg":
		mime = "image/jpeg"
	case ".gif":
		mime = "image/gif"
	case ".webp":
		mime = "image/webp"
	}
	w.Header().Set("Content-Type", mime)
	w.Write(data)
}

// apiBall is 'What waits on me' — the query every human dashboard and every
// poll loop actually wants. Agents don't need it: their ball is a state filter.
func (s *Server) apiBall(w http.ResponseWriter, r *http.Request) {
	// the ball query is always about the verified caller — you cannot
	// peek at someone else's court through a parameter
	who := actorOf(r)
	tickets, err := TicketsWaitingOn(s.DB, who.Name)
	if err != nil {
		trackerHTTPError(w, err, false)
		return
	}
	out := make([]ticketJSON, len(tickets))
	for i, t := range tickets {
		out[i] = ticketToJSON(t)
	}
	writeJSON(w, 200, map[string]any{"actor": who.Name, "tickets": out})
}

// apiMeta is machine-readable capabilities: states, edges, binding
// conventions. Agents read this instead of guessing the workflow.
func (s *Server) apiMeta(w http.ResponseWriter, r *http.Request) {
	edges := WorkflowEdges()
	sortedEdges := make(map[string][]string, len(edges))
	for k, v := range edges {
		list := make([]string, 0, len(v))
		for to := range v {
			list = append(list, to)
		}
		sortStrings(list)
		sortedEdges[k] = list
	}
	terminal := WorkflowTerminal()
	termList := make([]string, 0, len(terminal))
	for t := range terminal {
		termList = append(termList, t)
	}
	sortStrings(termList)
	writeJSON(w, 200, map[string]any{
		"states":       WorkflowStates(),
		"edges":        sortedEdges,
		"actor_kinds":  []string{"human", "agent", "system"},
		"ticket_types": []string{"bug", "feature", "task", "meeting"},
		"terminal":     termList,
		"ball_gates":   BallMap(),
	})
}

// ---------- static ----------

func (s *Server) serveStatic(w http.ResponseWriter, r *http.Request) {
	p := r.PathValue("path")
	if strings.Contains(p, "..") {
		errJSON(w, "not found", 404)
		return
	}
	data, err := staticFS.ReadFile("static/" + p)
	if err != nil {
		errJSON(w, "not found", 404)
		return
	}
	mime := "application/octet-stream"
	if strings.HasSuffix(p, ".js") {
		mime = "text/javascript"
	} else if strings.HasSuffix(p, ".css") {
		mime = "text/css"
	}
	w.Header().Set("Content-Type", mime)
	w.Write(data)
}

// ---------- shared bind-filter semantics (index page uses them too) ----------

// parseBindSpec: 'key' or 'key=value' — the URL is the query interface.
// Values may contain '=' (split once).
func parseBindSpec(spec string) (key, value string, hasValue bool) {
	i := strings.Index(spec, "=")
	if i < 0 {
		return strings.TrimSpace(spec), "", false
	}
	return strings.TrimSpace(spec[:i]), strings.TrimSpace(spec[i+1:]), true
}

func bindMatch(kvs map[string]string, key, value string, hasValue bool) bool {
	v, ok := kvs[key]
	if !ok {
		return false
	}
	return !hasValue || v == value
}

func sortStrings(s []string) {
	sort.Strings(s)
}
