package main

// Page-level tests for the server-rendered UI. The four enter/board/actors
// cases are ports of tests/test_tracker.py (test_board_view, test_actors_page,
// test_enter_page_sets_cookie, test_enter_with_prose_wrapped_token); the rest
// pin the routes ui.go serves so the templates stay wired to real data.

import (
	"fmt"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"testing"
)

// anonDo fires a request with no credentials (the token gate is the subject).
func anonDo(t *testing.T, s *Server, method, path, body, contentType string) *httptest.ResponseRecorder {
	t.Helper()
	var rdr *strings.Reader
	if body != "" {
		rdr = strings.NewReader(body)
	} else {
		rdr = strings.NewReader("")
	}
	req := httptest.NewRequest(method, path, rdr)
	if contentType != "" {
		req.Header.Set("Content-Type", contentType)
	}
	rec := httptest.NewRecorder()
	s.routes().ServeHTTP(rec, req)
	return rec
}

func wantIn(t *testing.T, body, needle, what string) {
	t.Helper()
	if !strings.Contains(body, needle) {
		t.Errorf("%s: %q missing from response", what, needle)
	}
}

func wantNotIn(t *testing.T, body, needle, what string) {
	t.Helper()
	if strings.Contains(body, needle) {
		t.Errorf("%s: %q unexpectedly present", what, needle)
	}
}

// ---------- board (port of test_board_view) ----------

func TestBoardView(t *testing.T) {
	db := newTestDB(t)
	tc := newWebClient(t, db, "y")
	r := tc.postJSON("/api/tickets", `{"type":"bug","title":"kb test","reporter":"y"}`)
	if r.Code != 201 {
		t.Fatalf("create = %d: %s", r.Code, r.Body.String())
	}
	tid := int64(decodeJSON(t, r)["id"].(float64))

	html := tc.get("/board").Body.String()
	wantIn(t, html, "kb test", "/board")
	wantIn(t, html, "Intake", "/board")

	// closed/cancelled hidden from board
	tc.postJSON(fmt.Sprintf("/api/tickets/%d/transition", tid), `{"to_state":"cancelled","actor":"y"}`)
	wantNotIn(t, tc.get("/board").Body.String(), "kb test", "/board after cancel")
	// still visible in the overview list (Parked group)
	wantIn(t, tc.get("/").Body.String(), "kb test", "/ after cancel")
}

// ---------- actors (port of test_actors_page) ----------

func TestActorsPage(t *testing.T) {
	db := newTestDB(t)
	tc := newWebClient(t, db, "tester")
	tc.postJSON("/api/tickets", `{"type":"bug","title":"x","reporter":"alice"}`)

	page := tc.get("/actors").Body.String()
	// the creator (token actor) self-registers; the reporter is just a field
	wantIn(t, page, "tester", "/actors")
	wantNotIn(t, page, "alice", "/actors (reporter is not an actor row)")
	// token visibility: prefix shown on the people page, never the secret
	wantIn(t, page, "ttk_", "/actors")
	wantNotIn(t, page, tc.token, "/actors (secret must not leak)")

	// the page is visibility-only: no self-service editing, no POST route —
	// role changes are governance acts and live in the operator CLI, because
	// a web form for roles is a self-promotion-to-approver exploit
	if code := tc.do("POST", "/actors", "", "application/x-www-form-urlencoded").Code; code != 405 {
		t.Errorf("POST /actors = %d, want 405 method not allowed", code)
	}
}

// ---------- enter (ports of the two enter tests) ----------

func TestEnterPageSetsCookie(t *testing.T) {
	db := newTestDB(t)
	s := &Server{DB: db}
	tok, err := CreateToken(db, "alice", "human", "browser")
	ok(t, err)

	bad := anonDo(t, s, "POST", "/enter", url.Values{"token": {"ttk_nope"}}.Encode(),
		"application/x-www-form-urlencoded")
	if bad.Code != 403 {
		t.Fatalf("bad token = %d, want 403", bad.Code)
	}

	good := anonDo(t, s, "POST", "/enter", url.Values{"token": {tok}}.Encode(),
		"application/x-www-form-urlencoded")
	if good.Code != 303 {
		t.Fatalf("good token = %d, want 303: %s", good.Code, good.Body.String())
	}
	var cookie *http.Cookie = nil
	for _, c := range good.Result().Cookies() {
		if c.Name == "tt_token" {
			cookie = c
		}
	}
	if cookie == nil {
		t.Fatal("set-cookie missing tt_token")
	}
	if cookie.Value != tok {
		t.Errorf("cookie value = %q, want the canonical token", cookie.Value)
	}
	if !cookie.HttpOnly {
		t.Error("tt_token must be httponly")
	}
	// cookie now carries the session: no header needed
	req := httptest.NewRequest("GET", "/api/meta", nil)
	req.AddCookie(&http.Cookie{Name: "tt_token", Value: tok})
	rec := httptest.NewRecorder()
	s.routes().ServeHTTP(rec, req)
	if rec.Code != 200 {
		t.Errorf("cookie-only /api/meta = %d, want 200", rec.Code)
	}
}

func TestEnterWithProseWrappedToken(t *testing.T) {
	// the paste may carry chat prose; the cookie must carry the canonical
	// token — raw unicode paste physically cannot encode into a cookie
	db := newTestDB(t)
	s := &Server{DB: db}
	tok, err := CreateToken(db, "alice", "human", "phone")
	ok(t, err)

	rec := anonDo(t, s, "POST", "/enter",
		url.Values{"token": {"ma clé : " + tok + " (copiée du doc) ✓"}}.Encode(),
		"application/x-www-form-urlencoded")
	if rec.Code != 303 {
		t.Fatalf("prose-wrapped token = %d, want 303: %s", rec.Code, rec.Body.String())
	}
	got := ""
	for _, c := range rec.Result().Cookies() {
		if c.Name == "tt_token" {
			got = c.Value
		}
	}
	if got != tok {
		t.Errorf("cookie = %q, want canonical %q", got, tok)
	}
}

// ---------- overview filtering ----------

func TestIndexPageBindFilter(t *testing.T) {
	db := newTestDB(t)
	tc := newWebClient(t, db, "tester")
	t1 := mk(t, db, func(n *NewTicket) { n.Title = "bound one" })
	t2 := mk(t, db, func(n *NewTicket) { n.Title = "bound two" })
	ok(t, Bind(db, t1, "assignee", "xiaochun", "a", "human"))
	ok(t, Bind(db, t2, "assignee", "janny", "a", "human"))

	page := tc.get("/?bind=assignee=xiaochun").Body.String()
	wantIn(t, page, "bound one", "/?bind")
	wantNotIn(t, page, "bound two", "/?bind")
	wantIn(t, page, "filter-note", "/?bind")
	wantIn(t, page, "assignee=xiaochun", "/?bind")

	// no match → the empty-state branch, not a blank page
	none := tc.get("/?bind=assignee=nobody").Body.String()
	wantIn(t, none, "Nothing matches.", "empty filter")

	// unfiltered overview shows both
	all := tc.get("/").Body.String()
	wantIn(t, all, "bound one", "/")
	wantIn(t, all, "bound two", "/")
}

// ---------- ticket detail ----------

func TestTicketPageRendersTimelineAndMoves(t *testing.T) {
	db := newTestDB(t)
	tc := newWebClient(t, db, "tester")
	tid := mk(t, db, func(n *NewTicket) {
		n.Title = "login button dead"
		n.Body = "clicked, nothing happened"
	})
	page := tc.get(fmt.Sprintf("/t/%d", tid)).Body.String()

	wantIn(t, page, "login button dead", "ticket page")
	wantIn(t, page, "T-0001", "ticket page")
	wantIn(t, page, "clicked, nothing happened", "ticket page")
	wantIn(t, page, "created this ticket", "timeline")
	// move shortcuts for a fresh ticket: forward targets plus the parking pair
	for _, st := range []string{"triaged", "blocked", "cancelled"} {
		wantIn(t, page, fmt.Sprintf(`value="%s"`, st), "move list")
	}
	wantIn(t, page, fmt.Sprintf(`action="/t/%d/bind"`, tid), "bind form")
	wantIn(t, page, fmt.Sprintf(`action="/t/%d/comment"`, tid), "comment form")
}

func TestMeetingTicketPageIsChat(t *testing.T) {
	db := newTestDB(t)
	tc := newWebClient(t, db, "tester")
	tid := mk(t, db, func(n *NewTicket) { n.Type = "meeting"; n.Title = "12-29 sync" })
	ok(t, Comment(db, tid, "hello thread", "tester", "human"))

	page := tc.get(fmt.Sprintf("/t/%d", tid)).Body.String()
	// the thread is the page: bubbles live in #chatLog, the composer is its
	// own form at the bottom, and the poll hook is wired for meetings only
	wantIn(t, page, `id="chatLog"`, "meeting page")
	wantIn(t, page, `id="chatForm"`, "meeting page")
	// html/template pads the int inside the JS call: startChatThread( 1 )
	wantIn(t, page, "startChatThread(", "meeting page")
	wantIn(t, page, fmt.Sprintf("startChatThread( %d )", tid), "meeting page")
	wantIn(t, page, "hello thread", "meeting page")
	wantIn(t, page, "bubble-row", "meeting page")
	// ticket machinery is folded away, not deleted: report, move, type still
	// render inside the details block
	wantIn(t, page, `<details class="panel chat-details">`, "meeting page")
	wantIn(t, page, fmt.Sprintf(`action="/t/%d/bind"`, tid), "meeting page details")
	wantIn(t, page, fmt.Sprintf(`action="/t/%d/type"`, tid), "meeting page details")

	// non-meeting pages keep the classic layout and never start the poller
	bug := mk(t, db, func(n *NewTicket) { n.Title = "plain bug" })
	bp := tc.get(fmt.Sprintf("/t/%d", bug)).Body.String()
	wantIn(t, bp, `class="evt evt-create"`, "bug page timeline")
	wantNotIn(t, bp, "startChatThread(", "bug page")
	wantNotIn(t, bp, `id="chatLog"`, "bug page")
}

func TestTicketPagePostsRedirectAndRecord(t *testing.T) {
	db := newTestDB(t)
	tc := newWebClient(t, db, "tester")
	tid := mk(t, db)

	move := tc.do("POST", fmt.Sprintf("/t/%d/move", tid),
		url.Values{"to_state": {"triaged"}}.Encode(), "application/x-www-form-urlencoded")
	if move.Code != 303 || move.Header().Get("Location") != fmt.Sprintf("/t/%d", tid) {
		t.Fatalf("move = %d loc=%q, want 303 /t/%d", move.Code, move.Header().Get("Location"), tid)
	}
	comment := tc.do("POST", fmt.Sprintf("/t/%d/comment", tid),
		url.Values{"text": {"**bold** evidence"}}.Encode(), "application/x-www-form-urlencoded")
	if comment.Code != 303 {
		t.Fatalf("comment = %d: %s", comment.Code, comment.Body.String())
	}
	bind := tc.do("POST", fmt.Sprintf("/t/%d/bind", tid),
		url.Values{"key": {"assignee"}, "value": {"xiaochun"}}.Encode(), "application/x-www-form-urlencoded")
	if bind.Code != 303 {
		t.Fatalf("bind = %d: %s", bind.Code, bind.Body.String())
	}

	page := tc.get(fmt.Sprintf("/t/%d", tid)).Body.String()
	wantIn(t, page, "triaged", "timeline after move")
	wantIn(t, page, "<strong>bold</strong>", "markdown comment")
	wantIn(t, page, "assignee", "binding strip")

	// an illegal move is a 400 error page pointing back at the ticket
	bad := tc.do("POST", fmt.Sprintf("/t/%d/move", tid),
		url.Values{"to_state": {"live"}}.Encode(), "application/x-www-form-urlencoded")
	if bad.Code != 400 {
		t.Errorf("illegal move = %d, want 400", bad.Code)
	}
	wantIn(t, bad.Body.String(), "Go back", "error page")
}

func TestTicketPageMissingIs404(t *testing.T) {
	db := newTestDB(t)
	tc := newWebClient(t, db, "tester")
	r := tc.get("/t/999999")
	if r.Code != 404 {
		t.Errorf("missing ticket = %d, want 404", r.Code)
	}
	wantIn(t, r.Body.String(), "Something did not check out", "error page")
}

// ---------- topology ----------

func TestTopologyPageRendersMap(t *testing.T) {
	db := newTestDB(t)
	tc := newWebClient(t, db, "tester")
	tid := mk(t, db, func(n *NewTicket) { n.Title = "map me" })

	page := tc.get("/topology").Body.String()
	wantIn(t, page, `id="topoSvg"`, "topology")
	wantIn(t, page, "topo-node", "topology")
	wantIn(t, page, "map me", "topology")
	wantIn(t, page, fmt.Sprintf(`href="/t/%d"`, tid), "topology")
	// the map dimensions reach the pan/zoom script as plain numbers
	wantIn(t, page, "const MAP_W = ", "topology")
	wantIn(t, page, "MAP_H = ", "topology")
	// states of the default machine all appear as nodes
	for _, st := range []string{"new", "awaiting-acceptance", "closed"} {
		wantIn(t, page, ">"+st+"<", "topology node label")
	}
}

// ---------- new ticket form ----------

func TestNewTicketPageUsesTokenActor(t *testing.T) {
	db := newTestDB(t)
	tc := newWebClient(t, db, "tester")
	page := tc.get("/new").Body.String()
	wantIn(t, page, `id="newform"`, "/new")
	wantIn(t, page, `value="tester"`, "/new (reporter prefilled from token)")
	wantIn(t, page, `/static/tracker.js`, "/new")
}
