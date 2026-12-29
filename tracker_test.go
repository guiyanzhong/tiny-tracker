package main

// Constitution tests ported from tests/test_tracker.py (Phase A core scope;
// the HTTP-layer and notify_gates tests of the Python suite belong to the
// later phases). Same names, same semantics, t.TempDir() sqlite files.

import (
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"
)

// newTestDB is the pytest `db` fixture: a fresh sqlite file per test.
func newTestDB(t *testing.T) string {
	t.Helper()
	p := filepath.Join(t.TempDir(), "t.db")
	if err := InitDB(p); err != nil {
		t.Fatalf("init_db: %v", err)
	}
	return p
}

// mk mirrors the Python mk() helper: a default bug ticket, overridable.
func mk(t *testing.T, db string, mods ...func(*NewTicket)) int64 {
	t.Helper()
	in := NewTicket{Type: "bug", Title: "login button dead", Reporter: "alice"}
	for _, m := range mods {
		m(&in)
	}
	tid, err := CreateTicket(db, in)
	if err != nil {
		t.Fatalf("mk: %v", err)
	}
	return tid
}

// sp makes a provided-string pointer (Python's non-None kwarg).
func sp(s string) *string { return &s }

func ok(t *testing.T, err error) {
	t.Helper()
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
}

func wantTrackerError(t *testing.T, err error) {
	t.Helper()
	if err == nil {
		t.Fatal("expected TrackerError, got nil")
	}
	var te TrackerError
	if !errors.As(err, &te) {
		t.Fatalf("expected TrackerError, got %T: %v", err, err)
	}
}

// walkTo mirrors the Python _walk_to helper (default actor "agent"/"agent").
func walkTo(t *testing.T, db string, tid int64, states []string) {
	t.Helper()
	for _, s := range states {
		ok(t, Transition(db, tid, s, "agent", "agent", ""))
	}
}

func waitingIDs(t *testing.T, db, actor string) []int64 {
	t.Helper()
	w, err := TicketsWaitingOn(db, actor)
	if err != nil {
		t.Fatalf("tickets_waiting_on: %v", err)
	}
	ids := make([]int64, 0, len(w))
	for _, tk := range w {
		ids = append(ids, tk.ID)
	}
	return ids
}

// ---------- creation ----------

func TestCreateMinimal(t *testing.T) {
	db := newTestDB(t)
	tid := mk(t, db)
	tk, err := GetTicket(db, tid)
	ok(t, err)
	if tk.State != "new" || tk.DisplayID != fmt.Sprintf("T-%04d", tid) {
		t.Fatalf("state/display_id = %q/%q", tk.State, tk.DisplayID)
	}
	if tk.Events[0].Kind != "create" {
		t.Fatalf("first event kind = %q", tk.Events[0].Kind)
	}
	if tk.Events[0].Actor != "alice" { // actor defaults to reporter
		t.Fatalf("first event actor = %q", tk.Events[0].Actor)
	}
}

func TestCreateValidation(t *testing.T) {
	db := newTestDB(t)
	_, err := CreateTicket(db, NewTicket{Type: "wish", Title: "login button dead", Reporter: "alice"})
	wantTrackerError(t, err)
	_, err = CreateTicket(db, NewTicket{Type: "bug", Title: "  ", Reporter: "alice"})
	wantTrackerError(t, err)
	_, err = CreateTicket(db, NewTicket{Type: "bug", Title: "x", Reporter: " "})
	wantTrackerError(t, err)
}

// ---------- state machine ----------

func TestHappyPathFullPipeline(t *testing.T) {
	db := newTestDB(t)
	tid := mk(t, db)
	path := []string{"triaged", "spec-draft", "spec-signed", "planned", "implementing",
		"reviewing", "testing", "deploying-test", "awaiting-acceptance",
		"proposing", "awaiting-approval", "merged", "releasing", "live", "closed"}
	for _, s := range path {
		ok(t, Transition(db, tid, s, "bob", "human", ""))
	}
	tk, err := GetTicket(db, tid)
	ok(t, err)
	if tk.State != "closed" {
		t.Fatalf("state = %q", tk.State)
	}
	// every step logged: create + 15 transitions = 16 events
	if len(tk.Events) != 16 {
		t.Fatalf("events = %d, want 16", len(tk.Events))
	}
}

func TestIllegalTransitionRejected(t *testing.T) {
	db := newTestDB(t)
	tid := mk(t, db)
	wantTrackerError(t, Transition(db, tid, "implementing", "x", "agent", "")) // skips everything
	wantTrackerError(t, Transition(db, tid, "nonsense", "x", "agent", ""))
	tk, err := GetTicket(db, tid)
	ok(t, err)
	if tk.State != "new" { // unchanged
		t.Fatalf("state = %q", tk.State)
	}
}

func TestRejectionLoops(t *testing.T) {
	db := newTestDB(t)
	tid := mk(t, db)
	walkTo(t, db, tid, []string{"triaged", "spec-draft", "spec-signed", "planned",
		"implementing", "reviewing", "testing"})
	ok(t, Transition(db, tid, "implementing", "reviewer", "agent", "")) // test fail loops back
	tk, err := GetTicket(db, tid)
	ok(t, err)
	if tk.State != "implementing" {
		t.Fatalf("state = %q", tk.State)
	}
}

func TestBlockedRoundtrip(t *testing.T) {
	db := newTestDB(t)
	tid := mk(t, db)
	ok(t, Transition(db, tid, "triaged", "a", "human", ""))
	ok(t, Transition(db, tid, "blocked", "a", "human", "waiting for mac mini"))
	// must return to where it was, nowhere else
	wantTrackerError(t, Transition(db, tid, "implementing", "a", "human", ""))
	ok(t, Transition(db, tid, "triaged", "a", "human", ""))
	tk, err := GetTicket(db, tid)
	ok(t, err)
	if tk.State != "triaged" {
		t.Fatalf("state = %q", tk.State)
	}
}

func TestTerminalIsFinal(t *testing.T) {
	db := newTestDB(t)
	tid := mk(t, db)
	ok(t, Transition(db, tid, "cancelled", "a", "human", ""))
	wantTrackerError(t, Transition(db, tid, "triaged", "a", "human", ""))
}

// ---------- actor discipline ----------

func TestActorKindEnforced(t *testing.T) {
	db := newTestDB(t)
	tid := mk(t, db)
	wantTrackerError(t, Transition(db, tid, "triaged", "x", "robot", ""))
	wantTrackerError(t, Comment(db, tid, "hi", "", "human"))
}

// ---------- bindings ----------

func TestBindingsAppendOnlyLatestWins(t *testing.T) {
	db := newTestDB(t)
	tid := mk(t, db)
	ok(t, Bind(db, tid, "head_sha", "aaa111", "agent-1", "agent"))
	ok(t, Bind(db, tid, "head_sha", "bbb222", "agent-1", "agent"))
	ok(t, Bind(db, tid, "test_url", "http://macmini:8000/x", "agent-1", "agent"))
	tk, err := GetTicket(db, tid)
	ok(t, err)
	if tk.Bindings["head_sha"] != "bbb222" { // latest wins
		t.Fatalf("head_sha = %q", tk.Bindings["head_sha"])
	}
	if !strings.HasSuffix(tk.Bindings["test_url"], "/x") {
		t.Fatalf("test_url = %q", tk.Bindings["test_url"])
	}
	// but the log keeps both — nothing is overwritten
	shaEvents := 0
	for _, e := range tk.Events {
		if e.Kind == "binding" && e.Key != nil && *e.Key == "head_sha" {
			shaEvents++
		}
	}
	if shaEvents != 2 {
		t.Fatalf("head_sha binding events = %d, want 2", shaEvents)
	}
}

func TestBindingsMapMatchesPerTicketFold(t *testing.T) {
	db := newTestDB(t)
	t1 := mk(t, db)
	t2 := mk(t, db)
	ok(t, Bind(db, t1, "assignee", "xiaochun", "a", "human"))
	ok(t, Bind(db, t1, "assignee", "janny", "a", "human")) // reassign: latest wins
	ok(t, Bind(db, t2, "test_url", "http://x", "a", "human"))
	bmap, err := BindingsMap(db)
	ok(t, err)
	if want := map[string]string{"assignee": "janny"}; !reflect.DeepEqual(bmap[t1], want) {
		t.Fatalf("bmap[t1] = %v, want %v", bmap[t1], want)
	}
	if want := map[string]string{"test_url": "http://x"}; !reflect.DeepEqual(bmap[t2], want) {
		t.Fatalf("bmap[t2] = %v, want %v", bmap[t2], want)
	}
	// bulk fold must agree with the per-ticket fold exactly — same semantics
	tk1, err := GetTicket(db, t1)
	ok(t, err)
	tk2, err := GetTicket(db, t2)
	ok(t, err)
	if !reflect.DeepEqual(bmap[t1], tk1.Bindings) || !reflect.DeepEqual(bmap[t2], tk2.Bindings) {
		t.Fatalf("bulk fold disagrees with per-ticket fold")
	}
}

// ---------- attachments ----------

func TestAttachAndRetrieve(t *testing.T) {
	db := newTestDB(t)
	tid := mk(t, db)
	out, err := Attach(db, tid, "screenshot.png", []byte("\x89PNG-binary"), "image/png", "alice", "human")
	ok(t, err)
	if !strings.HasPrefix(out.URL, "/api/attachments/") {
		t.Fatalf("url = %q", out.URL)
	}
	tk, err := GetTicket(db, tid)
	ok(t, err)
	var att []Event
	for _, e := range tk.Events {
		if e.Kind == "attachment" {
			att = append(att, e)
		}
	}
	if len(att) != 1 {
		t.Fatalf("attachment events = %d, want 1", len(att))
	}
	var payload struct {
		Filename string `json:"filename"`
		Stored   string `json:"stored"`
		Mime     string `json:"mime"`
		Size     int    `json:"size"`
	}
	if err := json.Unmarshal([]byte(att[0].Payload), &payload); err != nil {
		t.Fatalf("payload: %v", err)
	}
	if payload.Filename != "screenshot.png" || payload.Size != 11 {
		t.Fatalf("payload = %+v", payload)
	}
	// bytes actually on disk next to the db
	path := filepath.Join(filepath.Dir(db), "attachments", payload.Stored)
	got, err := os.ReadFile(path)
	if err != nil {
		t.Fatalf("read attachment: %v", err)
	}
	if string(got) != "\x89PNG-binary" {
		t.Fatalf("attachment bytes mismatch")
	}
}

func TestAttachValidation(t *testing.T) {
	db := newTestDB(t)
	tid := mk(t, db)
	_, err := Attach(db, tid, "x.png", nil, "image/png", "a", "human")
	wantTrackerError(t, err)
	_, err = Attach(db, 999, "x.png", []byte("x"), "image/png", "a", "human")
	wantTrackerError(t, err)
}

// ---------- actors ----------

func TestActingDoesNotRegisterIdentities(t *testing.T) {
	// Identities are ISSUED (token minting / actor-set), never self-declared
	// by acting. An unknown actor string may appear in ledger events (db
	// layer is inside the trust boundary) but it must never conjure an actor row.
	db := newTestDB(t)
	tid := mk(t, db) // reporter 'alice' acts at creation — implicitly, no row
	actors, err := ListActors(db)
	ok(t, err)
	for _, p := range actors {
		if p.Name == "alice" {
			t.Fatal("alice must not be registered by acting")
		}
	}
	ok(t, Transition(db, tid, "triaged", "bot-1", "agent", ""))
	actors, err = ListActors(db)
	ok(t, err)
	for _, p := range actors {
		if p.Name == "bot-1" {
			t.Fatal("bot-1 must not be registered by acting")
		}
	}
	// explicit issuance is the only registration path
	ok(t, SetActor(db, "alice", sp("h@example.com"), sp("approver"), nil))
	actors, err = ListActors(db)
	ok(t, err)
	var alice *Actor
	for i := range actors {
		if actors[i].Name == "alice" {
			alice = &actors[i]
		}
	}
	if alice == nil || alice.Email != "h@example.com" || alice.Role != "approver" {
		t.Fatalf("alice = %+v", alice)
	}
	ok(t, RemoveActor(db, "alice"))
	actors, err = ListActors(db)
	ok(t, err)
	for _, p := range actors {
		if p.Name == "alice" {
			t.Fatal("alice must be removed")
		}
	}
	// but the ledger never forgets: past events keep the name
	tk, err := GetTicket(db, tid)
	ok(t, err)
	found := false
	for _, e := range tk.Events {
		if e.Actor == "bot-1" {
			found = true
		}
	}
	if !found {
		t.Fatal("ledger lost bot-1")
	}
}

// ---------- fast lane / gates / rollback ----------

func TestFastLaneTriagedToImplementing(t *testing.T) {
	// Small tickets skip spec ceremony; the gates remain unskippable.
	db := newTestDB(t)
	tid := mk(t, db)
	ok(t, Transition(db, tid, "triaged", "y", "human", ""))
	ok(t, Transition(db, tid, "implementing", "y", "human", ""))
	tk, err := GetTicket(db, tid)
	ok(t, err)
	if tk.State != "implementing" {
		t.Fatalf("state = %q", tk.State)
	}
}

func TestGatesUnskippableEvenWithFastLane(t *testing.T) {
	// No path reaches merged except through awaiting-approval, and no path
	// reaches proposing except through awaiting-acceptance — fast lane or not.
	db := newTestDB(t)
	tid := mk(t, db)
	ok(t, Transition(db, tid, "triaged", "y", "human", ""))
	ok(t, Transition(db, tid, "implementing", "y", "human", ""))
	for _, illegal := range []string{"proposing", "awaiting-approval", "merged", "live"} {
		wantTrackerError(t, Transition(db, tid, illegal, "y", "human", ""))
	}
}

func TestRollbackFixForwardLoop(t *testing.T) {
	db := newTestDB(t)
	tid := mk(t, db)
	walkTo(t, db, tid, []string{"triaged", "implementing", "reviewing", "testing", "deploying-test",
		"awaiting-acceptance", "proposing", "awaiting-approval", "merged", "releasing"})
	ok(t, Transition(db, tid, "rolled-back", "ops", "human", ""))
	// rollback is not the end: the ticket can go back into implementing
	ok(t, Transition(db, tid, "implementing", "dev", "human", ""))
	tk, err := GetTicket(db, tid)
	ok(t, err)
	if tk.State != "implementing" {
		t.Fatalf("state = %q", tk.State)
	}
}

// ---------- ball in court ----------

func TestBallInCourtResolution(t *testing.T) {
	// The three ball cases: acceptance→reporter, approval→approvers,
	// bounce-to-new→reporter. Fresh intake is NOT the reporter's ball.
	db := newTestDB(t)
	tid := mk(t, db)                                      // reporter alice, state new, fresh intake
	if ids := waitingIDs(t, db, "alice"); len(ids) != 0 { // fresh ticket: nobody bounced it
		t.Fatalf("waiting on alice = %v", ids)
	}
	// bounce back for info -> ball lands in reporter's court
	ok(t, Transition(db, tid, "triaged", "bob", "human", ""))
	ok(t, Transition(db, tid, "new", "bob", "human", ""))
	if ids := waitingIDs(t, db, "alice"); !reflect.DeepEqual(ids, []int64{tid}) {
		t.Fatalf("waiting on alice = %v, want [%d]", ids, tid)
	}
	if ids := waitingIDs(t, db, "bob"); len(ids) != 0 {
		t.Fatalf("waiting on bob = %v", ids)
	}
	// walk to acceptance gate -> reporter's ball again
	walkTo(t, db, tid, []string{"triaged", "implementing", "reviewing", "testing", "deploying-test",
		"awaiting-acceptance"})
	if ids := waitingIDs(t, db, "alice"); !reflect.DeepEqual(ids, []int64{tid}) {
		t.Fatalf("waiting on alice = %v, want [%d]", ids, tid)
	}
	// approval gate -> approver's ball, not reporter's
	walkTo(t, db, tid, []string{"proposing", "awaiting-approval"})
	if ids := waitingIDs(t, db, "alice"); len(ids) != 0 {
		t.Fatalf("waiting on alice = %v", ids)
	}
	if ids := waitingIDs(t, db, "bob"); len(ids) != 0 { // bob is a mere member
		t.Fatalf("waiting on bob = %v", ids)
	}
	ok(t, SetActor(db, "bob", nil, sp("approver"), nil))
	if ids := waitingIDs(t, db, "bob"); !reflect.DeepEqual(ids, []int64{tid}) {
		t.Fatalf("waiting on bob = %v, want [%d]", ids, tid)
	}
}

// --- meeting type + retype (2026-12-29) ---

func TestMeetingTypeCreate(t *testing.T) {
	db := newTestDB(t)
	tid := mk(t, db, func(in *NewTicket) { in.Type = "meeting"; in.Title = "12-28 review" })
	got, err := GetTicket(db, tid)
	ok(t, err)
	if got.Type != "meeting" {
		t.Fatalf("type = %q, want meeting", got.Type)
	}
	if got.State != "new" {
		t.Fatalf("state = %q, want new", got.State)
	}
}

func TestCreateRejectsUnknownType(t *testing.T) {
	db := newTestDB(t)
	_, err := CreateTicket(db, NewTicket{Type: "chat", Title: "x", Reporter: "alice"})
	wantTrackerError(t, err)
}

func TestRetypeAppendsEventAndKeepsHistory(t *testing.T) {
	db := newTestDB(t)
	tid := mk(t, db) // bug
	ok(t, Retype(db, tid, "meeting", "alice", "human", "it is a thread"))
	got, err := GetTicket(db, tid)
	ok(t, err)
	if got.Type != "meeting" {
		t.Fatalf("type = %q, want meeting", got.Type)
	}
	var retypeEvents int
	for _, e := range got.Events {
		if e.Kind == "retype" {
			retypeEvents++
			if e.FromState == nil || *e.FromState != "bug" {
				t.Fatalf("retype from_state = %v, want bug", e.FromState)
			}
			if e.ToState == nil || *e.ToState != "meeting" {
				t.Fatalf("retype to_state = %v, want meeting", e.ToState)
			}
			if e.Value == nil || *e.Value != "it is a thread" {
				t.Fatalf("retype note = %v", e.Value)
			}
		}
	}
	if retypeEvents != 1 {
		t.Fatalf("retype events = %d, want 1", retypeEvents)
	}
	// same-type retype is rejected (the log stays signal)
	wantTrackerError(t, Retype(db, tid, "meeting", "alice", "human", ""))
}

func TestMigrateSchemaAddsMeetingToOldDB(t *testing.T) {
	dir := t.TempDir()
	p := filepath.Join(dir, "old.db")
	// build the pre-meeting schema, seed one ticket + one event, then InitDB
	db, err := openDB(p)
	ok(t, err)
	oldSchema := strings.Replace(schema, "'bug', 'feature', 'task', 'meeting'", "'bug', 'feature', 'task'", 1)
	oldSchema = strings.Replace(oldSchema, "'create', 'transition', 'comment', 'binding', 'attachment', 'retype'", "'create', 'transition', 'comment', 'binding', 'attachment'", 1)
	_, err = db.Exec(oldSchema)
	ok(t, err)
	_, err = db.Exec(`INSERT INTO tickets (type,title,reporter,created_at) VALUES ('task','legacy one','alice','2026-12-01T00:00:00')`)
	ok(t, err)
	_, err = db.Exec(`INSERT INTO events (ticket_id,ts,actor,actor_kind,kind) VALUES (1,'2026-12-01T00:00:00','alice','human','create')`)
	ok(t, err)
	db.Close()

	ok(t, InitDB(p)) // migrate

	db2, err := openDB(p)
	ok(t, err)
	defer db2.Close()
	var n int
	if err := db2.QueryRow("SELECT count(*) FROM tickets").Scan(&n); err != nil || n != 1 {
		t.Fatalf("tickets after migrate = %d (err %v), want 1", n, err)
	}
	if err := db2.QueryRow("SELECT count(*) FROM events").Scan(&n); err != nil || n != 1 {
		t.Fatalf("events after migrate = %d (err %v), want 1", n, err)
	}
	if _, err := db2.Exec(`INSERT INTO tickets (type,title,reporter,created_at) VALUES ('meeting','new one','alice','2026-12-29T00:00:00')`); err != nil {
		t.Fatalf("meeting type still rejected after migrate: %v", err)
	}
}

func TestMeetingDisplayIDHasMPrefix(t *testing.T) {
	db := newTestDB(t)
	mtid := mk(t, db, func(in *NewTicket) { in.Type = "meeting"; in.Title = "12-29 review" })
	btid := mk(t, db)

	mt, err := GetTicket(db, mtid)
	ok(t, err)
	if want := fmt.Sprintf("M-%04d", mtid); mt.DisplayID != want {
		t.Fatalf("meeting display id = %q, want %q", mt.DisplayID, want)
	}
	bt, err := GetTicket(db, btid)
	ok(t, err)
	if want := fmt.Sprintf("T-%04d", btid); bt.DisplayID != want {
		t.Fatalf("task display id = %q, want %q", bt.DisplayID, want)
	}

	list, err := ListTickets(db, "", "")
	ok(t, err)
	for _, tk := range list {
		switch tk.Type {
		case "meeting":
			if !strings.HasPrefix(tk.DisplayID, "M-") {
				t.Fatalf("meeting in list has %q", tk.DisplayID)
			}
		default:
			if !strings.HasPrefix(tk.DisplayID, "T-") {
				t.Fatalf("non-meeting in list has %q", tk.DisplayID)
			}
		}
	}
}
