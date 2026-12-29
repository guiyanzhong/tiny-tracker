package main

// tiny-tracker core: ticket ledger model + SQLite storage (Go port of
// tracker.py, contracts kept identical: same schema, same state machine,
// same token format, same error messages).
//
// Design constitution (read before changing anything):
//
//  1. EVENTS ARE THE TRUTH, TICKET STATE IS A CACHE. Every mutation of a
//     ticket is an append-only row in `events` (create/transition/comment/
//     binding/attachment). `tickets.state` and the current bindings are
//     derived conveniences updated in the same transaction — never written
//     independently, never trusted over the log.
//  2. THE STATE MACHINE IS EXPLICIT. Legal transitions live in the
//     process-level workflow (state.go); enforcement lives in one place
//     (Transition).
//  3. EVERY EVENT CARRIES AN ACTOR AND AN ACTOR KIND (human/agent/system).
//  4. BINDINGS ARE APPEND-ONLY KEY-VALUE EVENTS; the latest binding event
//     for a key is its current value.
//  5. HIGH-RISK ACTIONS START HUMAN-GATED — a workflow policy, but the
//     schema makes the gates representable (awaiting-acceptance,
//     awaiting-approval, releasing are first-class states).
//  6. IDENTITY IS VERIFIED AT THE SHELL, TRUSTED AT THE CORE. This layer
//     accepts actor claims; the HTTP layer derives actor/actor_kind from
//     bearer tokens (tokens.go).
//
// No multi-tenancy — this is a single-team tool.

import (
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"time"

	_ "modernc.org/sqlite" // pure-Go SQLite driver, no cgo
)

// TrackerError is a domain error: invalid transition, missing ticket, bad input.
type TrackerError string

func (e TrackerError) Error() string { return string(e) }

// pyRepr mimics Python's repr() for the simple strings that reach error
// messages: single quotes around the value.
func pyRepr(s string) string { return "'" + s + "'" }

// pyList mimics Python's repr() of a sorted string list: ['a', 'b'].
func pyList(items []string) string {
	quoted := make([]string, len(items))
	for i, s := range items {
		quoted[i] = "'" + s + "'"
	}
	return "[" + strings.Join(quoted, ", ") + "]"
}

// schema is byte-identical to the Python original — the same driver-level
// DDL keeps the sqlite file fully compatible in both directions.
const schema = `
CREATE TABLE IF NOT EXISTS tickets (
    id INTEGER PRIMARY KEY AUTOINCREMENT,
    type TEXT NOT NULL CHECK (type IN ('bug', 'feature', 'task', 'meeting')),
    title TEXT NOT NULL,
    priority TEXT NOT NULL DEFAULT 'P1' CHECK (priority IN ('P0', 'P1', 'P2')),
    reporter TEXT NOT NULL,
    system TEXT NOT NULL DEFAULT '',
    environment TEXT NOT NULL DEFAULT '',
    body TEXT NOT NULL DEFAULT '',
    repro TEXT NOT NULL DEFAULT '',
    state TEXT NOT NULL DEFAULT 'new',
    created_at TEXT NOT NULL
);
CREATE TABLE IF NOT EXISTS events (
    id INTEGER PRIMARY KEY AUTOINCREMENT,
    ticket_id INTEGER NOT NULL REFERENCES tickets(id),
    ts TEXT NOT NULL,
    actor TEXT NOT NULL,
    actor_kind TEXT NOT NULL CHECK (actor_kind IN ('human', 'agent', 'system')),
    kind TEXT NOT NULL CHECK (kind IN ('create', 'transition', 'comment', 'binding', 'attachment', 'retype')),
    from_state TEXT,
    to_state TEXT,
    key TEXT,
    value TEXT,
    payload TEXT NOT NULL DEFAULT '{}'
);
CREATE TABLE IF NOT EXISTS actors (
    name TEXT PRIMARY KEY,
    email TEXT NOT NULL DEFAULT '',
    role TEXT NOT NULL DEFAULT 'member' CHECK (role IN ('member', 'approver')),
    kind TEXT NOT NULL DEFAULT 'human' CHECK (kind IN ('human', 'agent')),
    first_seen TEXT NOT NULL
);
CREATE TABLE IF NOT EXISTS tokens (
    id INTEGER PRIMARY KEY AUTOINCREMENT,
    prefix TEXT NOT NULL,
    token_hash TEXT NOT NULL UNIQUE,
    actor TEXT NOT NULL,
    actor_kind TEXT NOT NULL CHECK (actor_kind IN ('human', 'agent')),
    label TEXT NOT NULL DEFAULT '',
    created_at TEXT NOT NULL,
    revoked_at TEXT NOT NULL DEFAULT ''
);
CREATE INDEX IF NOT EXISTS idx_events_ticket ON events(ticket_id, id);
CREATE INDEX IF NOT EXISTS idx_tickets_state ON tickets(state);
`

// Ticket mirrors one row of `tickets`, plus the derived conveniences
// (DisplayID, and for GetTicket: Bindings + Events; for TicketsInStates:
// StateSince). Zero values mean "not fetched by this query".
type Ticket struct {
	ID          int64
	Type        string
	Title       string
	Priority    string
	Reporter    string
	System      string
	Environment string
	Body        string
	Repro       string
	State       string
	CreatedAt   string
	DisplayID   string // "T-0001"
	StateSince  string // set by TicketsInStates / RecentlyClosed
	Bindings    map[string]string
	Events      []Event
}

// Event is one append-only ledger row.
type Event struct {
	ID        int64
	TicketID  int64
	Ts        string
	Actor     string
	ActorKind string
	Kind      string
	FromState *string
	ToState   *string
	Key       *string
	Value     *string
	Payload   string
}

// AttachResult is what Attach returns to the caller (HTTP layer serializes it).
type AttachResult struct {
	EventID  int64  `json:"event_id"`
	URL      string `json:"url"`
	Filename string `json:"filename"`
}

const ticketCols = "id, type, title, priority, reporter, system, environment, body, repro, state, created_at"
const eventCols = "id, ticket_id, ts, actor, actor_kind, kind, from_state, to_state, key, value, payload"

// nowISO matches Python time.strftime("%Y-%m-%dT%H:%M:%S%z", time.localtime()):
// local time with a numeric ±HHMM offset, e.g. 2026-12-28T01:41:59+0800.
func nowISO() string {
	return time.Now().Format("2006-01-02T15:04:05-0700")
}

// sqliteDSN builds a DSN that applies, on every pooled connection, the same
// defaults Python's sqlite3.connect has: 5s busy timeout, foreign keys ON.
// (Paths containing '?' or '&' would need escaping — out of scope for this
// tool's controlled paths.)
func sqliteDSN(path string) string {
	return "file:" + path + "?_pragma=busy_timeout(5000)&_pragma=foreign_keys(1)"
}

func openDB(path string) (*sql.DB, error) {
	db, err := sql.Open("sqlite", sqliteDSN(path))
	if err != nil {
		return nil, err
	}
	return db, nil
}

// withDB opens a fresh connection for read-only queries — one connection
// per call, exactly like the Python original.
func withDB(path string, fn func(db *sql.DB) error) error {
	db, err := openDB(path)
	if err != nil {
		return err
	}
	defer db.Close()
	return fn(db)
}

// withTx mirrors Python's `with connect(db) as conn:` — one atomic
// transaction per mutation: commit on success, rollback on error.
func withTx(path string, fn func(tx *sql.Tx) error) error {
	db, err := openDB(path)
	if err != nil {
		return err
	}
	defer db.Close()
	tx, err := db.Begin()
	if err != nil {
		return err
	}
	if err := fn(tx); err != nil {
		_ = tx.Rollback()
		return err
	}
	return tx.Commit()
}

type queryRower interface {
	QueryRow(query string, args ...any) *sql.Row
}

type rowScanner interface {
	Scan(dest ...any) error
}

func scanTicket(s rowScanner, t *Ticket) error {
	return s.Scan(&t.ID, &t.Type, &t.Title, &t.Priority, &t.Reporter, &t.System,
		&t.Environment, &t.Body, &t.Repro, &t.State, &t.CreatedAt)
}

func scanEvent(s rowScanner, e *Event) error {
	var from, to, key, value sql.NullString
	err := s.Scan(&e.ID, &e.TicketID, &e.Ts, &e.Actor, &e.ActorKind, &e.Kind,
		&from, &to, &key, &value, &e.Payload)
	e.FromState, e.ToState, e.Key, e.Value = nullStr(from), nullStr(to), nullStr(key), nullStr(value)
	return err
}

func nullStr(v sql.NullString) *string {
	if v.Valid {
		s := v.String
		return &s
	}
	return nil
}

// displayID renders the human-facing id: T-0001.
func displayID(id int64) string {
	return fmt.Sprintf("T-%04d", id)
}

// displayIDFor renders the human-facing id: meetings carry an M- prefix
// (M-0015 is ticket 15 when that ticket is a meeting), everything else T-.
func displayIDFor(id int64, ticketType string) string {
	if ticketType == "meeting" {
		return fmt.Sprintf("M-%04d", id)
	}
	return displayID(id)
}

// ticketRow fetches the ticket or raises the canonical not-found error.
func ticketRow(q queryRower, ticketID int64) (Ticket, error) {
	var t Ticket
	err := q.QueryRow("SELECT "+ticketCols+" FROM tickets WHERE id = ?", ticketID).Scan(
		&t.ID, &t.Type, &t.Title, &t.Priority, &t.Reporter, &t.System,
		&t.Environment, &t.Body, &t.Repro, &t.State, &t.CreatedAt)
	if errors.Is(err, sql.ErrNoRows) {
		return t, TrackerError(fmt.Sprintf("ticket %d not found", ticketID))
	}
	if err != nil {
		return t, err
	}
	return t, nil
}

func queryEvents(db *sql.DB, ticketID int64) ([]Event, error) {
	rows, err := db.Query(
		"SELECT "+eventCols+" FROM events WHERE ticket_id = ? ORDER BY id", ticketID)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var events []Event
	for rows.Next() {
		var e Event
		if err := scanEvent(rows, &e); err != nil {
			return nil, err
		}
		events = append(events, e)
	}
	return events, rows.Err()
}

// InitDB creates the parent directory, resolves the workflow
// ($TRACKER_WORKFLOW → <db_dir>/workflow.toml → the bundled example) and
// applies the schema.
func InitDB(path string) error {
	abs, err := filepath.Abs(path)
	if err != nil {
		return err
	}
	if err := os.MkdirAll(filepath.Dir(abs), 0o755); err != nil {
		return err
	}
	wf := os.Getenv("TRACKER_WORKFLOW")
	if wf == "" {
		wf = filepath.Join(filepath.Dir(abs), "workflow.toml")
	}
	data, err := os.ReadFile(wf)
	if errors.Is(err, os.ErrNotExist) {
		data = []byte(exampleWorkflowToml) // not a file → the bundled example
	} else if err != nil {
		return err
	}
	states, edges, terminal, err := loadWorkflowData(data)
	if err != nil {
		return err
	}
	UseWorkflow(states, edges, terminal)
	if err := withDB(path, func(db *sql.DB) error {
		_, err := db.Exec(schema)
		return err
	}); err != nil {
		return err
	}
	return migrateSchema(abs)
}

// migrateSchema brings an older database up to the current CHECK constraints.
// SQLite cannot ALTER a CHECK constraint, so the affected tables are rebuilt
// (create → copy → drop → rename) in one transaction on a dedicated
// connection with foreign keys off. Idempotent: a current DB is left alone.
func migrateSchema(dbPath string) error {
	db, err := openDB(dbPath)
	if err != nil {
		return err
	}
	var tsql, esql string
	if err := db.QueryRow("SELECT sql FROM sqlite_master WHERE type='table' AND name='tickets'").Scan(&tsql); err != nil {
		db.Close()
		return err
	}
	if err := db.QueryRow("SELECT sql FROM sqlite_master WHERE type='table' AND name='events'").Scan(&esql); err != nil {
		db.Close()
		return err
	}
	db.Close()
	needTickets := !strings.Contains(tsql, "'meeting'")
	needEvents := !strings.Contains(esql, "'retype'")
	if !needTickets && !needEvents {
		return nil
	}
	db2, err := sql.Open("sqlite", strings.Replace(sqliteDSN(dbPath), "_pragma=foreign_keys(1)", "_pragma=foreign_keys(0)", 1))
	if err != nil {
		return err
	}
	defer db2.Close()
	tx, err := db2.Begin()
	if err != nil {
		return err
	}
	rollback := func(e error) error {
		_ = tx.Rollback()
		return e
	}
	if needTickets {
		stmts := []string{
			`CREATE TABLE tickets_new (
    id INTEGER PRIMARY KEY AUTOINCREMENT,
    type TEXT NOT NULL CHECK (type IN ('bug', 'feature', 'task', 'meeting')),
    title TEXT NOT NULL,
    priority TEXT NOT NULL DEFAULT 'P1' CHECK (priority IN ('P0', 'P1', 'P2')),
    reporter TEXT NOT NULL,
    system TEXT NOT NULL DEFAULT '',
    environment TEXT NOT NULL DEFAULT '',
    body TEXT NOT NULL DEFAULT '',
    repro TEXT NOT NULL DEFAULT '',
    state TEXT NOT NULL DEFAULT 'new',
    created_at TEXT NOT NULL
)`,
			`INSERT INTO tickets_new (id, type, title, priority, reporter, system, environment, body, repro, state, created_at)
SELECT id, type, title, priority, reporter, system, environment, body, repro, state, created_at FROM tickets`,
			`DROP TABLE tickets`,
			`ALTER TABLE tickets_new RENAME TO tickets`,
			`CREATE INDEX IF NOT EXISTS idx_tickets_state ON tickets(state)`,
		}
		for _, q := range stmts {
			if _, err := tx.Exec(q); err != nil {
				return rollback(err)
			}
		}
	}
	if needEvents {
		stmts := []string{
			`CREATE TABLE events_new (
    id INTEGER PRIMARY KEY AUTOINCREMENT,
    ticket_id INTEGER NOT NULL REFERENCES tickets(id),
    ts TEXT NOT NULL,
    actor TEXT NOT NULL,
    actor_kind TEXT NOT NULL CHECK (actor_kind IN ('human', 'agent', 'system')),
    kind TEXT NOT NULL CHECK (kind IN ('create', 'transition', 'comment', 'binding', 'attachment', 'retype')),
    from_state TEXT,
    to_state TEXT,
    key TEXT,
    value TEXT,
    payload TEXT NOT NULL DEFAULT '{}'
)`,
			`INSERT INTO events_new (id, ticket_id, ts, actor, actor_kind, kind, from_state, to_state, key, value, payload)
SELECT id, ticket_id, ts, actor, actor_kind, kind, from_state, to_state, key, value, payload FROM events`,
			`DROP TABLE events`,
			`ALTER TABLE events_new RENAME TO events`,
			`CREATE INDEX IF NOT EXISTS idx_events_ticket ON events(ticket_id, id)`,
		}
		for _, q := range stmts {
			if _, err := tx.Exec(q); err != nil {
				return rollback(err)
			}
		}
	}
	return tx.Commit()
}

// createEventPayload keeps Python's insertion order for the create payload.
type createEventPayload struct {
	Type  string `json:"type"`
	Title string `json:"title"`
}

// attachEventPayload keeps Python's insertion order for the attachment payload.
type attachEventPayload struct {
	Filename string `json:"filename"`
	Stored   string `json:"stored"`
	Mime     string `json:"mime"`
	Size     int    `json:"size"`
}

// appendEvent is the single INSERT every mutation funnels through.
// NOTE: no auto-registration here. Identities are ISSUED (token minting
// registers the actor), not self-declared by acting — an actor string in
// the ledger that no token ever existed for is a forensic anomaly, not a
// census entry.
func appendEvent(tx *sql.Tx, ticketID int64, actor, actorKind, kind string,
	fromState, toState, key, value *string, payload any) (int64, error) {
	if actorKind != "human" && actorKind != "agent" && actorKind != "system" {
		return 0, TrackerError(fmt.Sprintf("actor_kind must be human/agent/system, got %s", pyRepr(actorKind)))
	}
	if actor == "" {
		return 0, TrackerError("actor is required on every event")
	}
	var payloadJSON []byte
	if payload == nil {
		payloadJSON = []byte("{}")
	} else {
		var err error
		payloadJSON, err = json.Marshal(payload)
		if err != nil {
			return 0, err
		}
	}
	res, err := tx.Exec(
		"INSERT INTO events (ticket_id, ts, actor, actor_kind, kind, from_state, to_state, key, value, payload)"+
			" VALUES (?,?,?,?,?,?,?,?,?,?)",
		ticketID, nowISO(), actor, actorKind, kind, fromState, toState, key, value, string(payloadJSON))
	if err != nil {
		return 0, err
	}
	return res.LastInsertId()
}

// NewTicket mirrors create_ticket's keyword arguments; zero values pick
// the documented defaults (P1 priority, human actor defaulting to reporter).
type NewTicket struct {
	Type        string
	Title       string
	Reporter    string
	Priority    string
	System      string
	Environment string
	Body        string
	Repro       string
	Actor       string
	ActorKind   string
}

// knownTicketType reports whether t is a type the ledger accepts.
// 'meeting' is a thread whose timeline reads like a conversation.
func knownTicketType(t string) bool {
	switch t {
	case "bug", "feature", "task", "meeting":
		return true
	}
	return false
}

// Retype changes a ticket's type and records the change as a 'retype' event
// (the ledger never rewrites history: from_state/to_state carry old/new type).
func Retype(dbPath string, ticketID int64, toType, actor, actorKind, note string) error {
	if !knownTicketType(toType) {
		return TrackerError(fmt.Sprintf("type must be bug/feature/task/meeting, got %s", pyRepr(toType)))
	}
	return withTx(dbPath, func(tx *sql.Tx) error {
		row, err := ticketRow(tx, ticketID)
		if err != nil {
			return err
		}
		from := row.Type
		if from == toType {
			return TrackerError(fmt.Sprintf("ticket is already type %s", pyRepr(toType)))
		}
		note = strings.TrimSpace(note)
		var noteVal *string
		if note != "" {
			noteVal = &note
		}
		if _, err := appendEvent(tx, ticketID, actor, actorKind, "retype",
			&from, &toType, nil, noteVal, nil); err != nil {
			return err
		}
		_, err = tx.Exec("UPDATE tickets SET type = ? WHERE id = ?", toType, ticketID)
		return err
	})
}

// CreateTicket inserts the ticket (state 'new') and appends its create event.
func CreateTicket(dbPath string, in NewTicket) (int64, error) {
	if !knownTicketType(in.Type) {
		return 0, TrackerError(fmt.Sprintf("type must be bug/feature/task/meeting, got %s", pyRepr(in.Type)))
	}
	title := strings.TrimSpace(in.Title)
	if title == "" {
		return 0, TrackerError("title is required")
	}
	reporter := strings.TrimSpace(in.Reporter)
	if reporter == "" {
		return 0, TrackerError("reporter is required")
	}
	priority := in.Priority
	if priority == "" {
		priority = "P1"
	}
	actorKind := in.ActorKind
	if actorKind == "" {
		actorKind = "human"
	}
	actor := in.Actor
	if actor == "" {
		actor = reporter // actor defaults to reporter
	}
	var tid int64
	err := withTx(dbPath, func(tx *sql.Tx) error {
		res, err := tx.Exec(
			"INSERT INTO tickets (type, title, priority, reporter, system, environment, body, repro, state, created_at)"+
				" VALUES (?,?,?,?,?,?,?,?, 'new', ?)",
			in.Type, title, priority, reporter, in.System, in.Environment, in.Body, in.Repro, nowISO())
		if err != nil {
			return err
		}
		tid, err = res.LastInsertId()
		if err != nil {
			return err
		}
		_, err = appendEvent(tx, tid, actor, actorKind, "create", nil, nil, nil, nil,
			createEventPayload{Type: in.Type, Title: title})
		return err
	})
	if err != nil {
		return 0, err
	}
	return tid, nil
}

// lastUnblockedState is the state the ticket was in before entering blocked
// (for unblocking).
func lastUnblockedState(tx *sql.Tx, ticketID int64) (string, error) {
	rows, err := tx.Query(
		"SELECT from_state, to_state FROM events WHERE ticket_id = ? AND kind = 'transition' ORDER BY id", ticketID)
	if err != nil {
		return "", err
	}
	defer rows.Close()
	state := "new"
	for rows.Next() {
		var from, to sql.NullString
		if err := rows.Scan(&from, &to); err != nil {
			return "", err
		}
		if to.Valid && to.String != "blocked" {
			state = to.String
		}
	}
	return state, rows.Err()
}

// Transition is THE enforcement point of the state machine. Side states
// (blocked/cancelled) are enterable from anywhere non-terminal; out of
// blocked there is exactly one legal destination — back to where the
// ticket was before blocking.
func Transition(dbPath string, ticketID int64, toState, actor, actorKind, note string) error {
	if !knownState(toState) {
		return TrackerError(fmt.Sprintf("unknown state %s", pyRepr(toState)))
	}
	return withTx(dbPath, func(tx *sql.Tx) error {
		row, err := ticketRow(tx, ticketID)
		if err != nil {
			return err
		}
		cur := row.State
		if toState == "blocked" || toState == "cancelled" {
			if isTerminalState(cur) {
				return TrackerError(fmt.Sprintf("cannot move terminal ticket (%s) to %s", cur, toState))
			}
		} else if cur == "blocked" {
			// out of blocked: only back to where it was before blocking
			expected, err := lastUnblockedState(tx, ticketID)
			if err != nil {
				return err
			}
			if toState != expected {
				return TrackerError(fmt.Sprintf("blocked ticket must return to %s, not %s",
					pyRepr(expected), pyRepr(toState)))
			}
		} else if isTerminalState(cur) {
			return TrackerError(fmt.Sprintf("ticket is terminal (%s)", cur))
		} else if !edgeAllowed(cur, toState) {
			return TrackerError(fmt.Sprintf("illegal transition %s → %s", cur, toState))
		}
		var noteVal *string
		if note != "" {
			noteVal = &note // value=note or None — empty note stays NULL
		}
		if _, err := appendEvent(tx, ticketID, actor, actorKind, "transition",
			&cur, &toState, nil, noteVal, nil); err != nil {
			return err
		}
		_, err = tx.Exec("UPDATE tickets SET state = ? WHERE id = ?", toState, ticketID)
		return err
	})
}

// Comment appends a comment event (text is stored trimmed).
func Comment(dbPath string, ticketID int64, text, actor, actorKind string) error {
	text = strings.TrimSpace(text)
	if text == "" {
		return TrackerError("comment text is required")
	}
	return withTx(dbPath, func(tx *sql.Tx) error {
		if _, err := ticketRow(tx, ticketID); err != nil {
			return err
		}
		_, err := appendEvent(tx, ticketID, actor, actorKind, "comment", nil, nil, nil, &text, nil)
		return err
	})
}

// Bind appends a binding event: spec_hash/head_sha/deploy_sha/test_url/...
// The latest event for a key is its current value.
func Bind(dbPath string, ticketID int64, key, value, actor, actorKind string) error {
	key = strings.TrimSpace(key)
	value = strings.TrimSpace(value)
	if key == "" || value == "" {
		return TrackerError("binding key and value are required")
	}
	return withTx(dbPath, func(tx *sql.Tx) error {
		if _, err := ticketRow(tx, ticketID); err != nil {
			return err
		}
		_, err := appendEvent(tx, ticketID, actor, actorKind, "binding", nil, nil, &key, &value, nil)
		return err
	})
}

// Attach stores attachment bytes under <db_dir>/attachments/ and records
// metadata as an append-only event. The ledger never holds bytes — it holds
// the truth *about* the bytes (who added what, when).
func Attach(dbPath string, ticketID int64, filename string, data []byte, mime, actor, actorKind string) (AttachResult, error) {
	if len(data) == 0 {
		return AttachResult{}, TrackerError("empty attachment")
	}
	if len(data) > 20*1024*1024 {
		return AttachResult{}, TrackerError("attachment over 20MB limit")
	}
	safe := sanitizeFilename(filename)
	var out AttachResult
	err := withTx(dbPath, func(tx *sql.Tx) error {
		if _, err := ticketRow(tx, ticketID); err != nil {
			return err
		}
		abs, err := filepath.Abs(dbPath)
		if err != nil {
			return err
		}
		attDir := filepath.Join(filepath.Dir(abs), "attachments")
		if err := os.MkdirAll(attDir, 0o755); err != nil {
			return err
		}
		// unique on disk: nanosecond prefix, original name preserved in metadata
		stored := fmt.Sprintf("%d-%s", time.Now().UnixNano(), safe)
		if err := os.WriteFile(filepath.Join(attDir, stored), data, 0o644); err != nil {
			return err
		}
		eid, err := appendEvent(tx, ticketID, actor, actorKind, "attachment", nil, nil, nil, nil,
			attachEventPayload{Filename: filename, Stored: stored, Mime: mime, Size: len(data)})
		if err != nil {
			return err
		}
		out = AttachResult{EventID: eid, URL: "/api/attachments/" + stored, Filename: filename}
		return nil
	})
	if err != nil {
		return AttachResult{}, err
	}
	return out, nil
}

// sanitizeFilename mirrors re.sub(r"[^A-Za-z0-9._-]", "_", basename)[-80:].
func sanitizeFilename(filename string) string {
	if filename == "" {
		filename = "file"
	}
	base := []rune(filepath.Base(filename))
	var b strings.Builder
	for _, r := range base {
		switch {
		case r >= 'A' && r <= 'Z', r >= 'a' && r <= 'z', r >= '0' && r <= '9',
			r == '.', r == '_', r == '-':
			b.WriteRune(r)
		default:
			b.WriteRune('_')
		}
	}
	s := b.String()
	if runes := []rune(s); len(runes) > 80 {
		s = string(runes[len(runes)-80:])
	}
	if s == "" {
		return "file"
	}
	return s
}
