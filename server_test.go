package main

// HTTP-layer tests ported from tests/test_tracker.py: the JSON API via
// httptest, exercising the same bearer-token path production agents do.

import (
	"encoding/json"
	"fmt"
	"io"
	"net/http/httptest"
	"strings"
	"testing"
)

// webClient mirrors the Python web_client() helper: a client carrying a real
// bearer token — the HTTP layer derives identity from it.
type webClient struct {
	t     *testing.T
	s     *Server
	token string
}

func newWebClient(t *testing.T, db, actor string) *webClient {
	t.Helper()
	token, err := CreateToken(db, actor, "human", "tests")
	if err != nil {
		t.Fatalf("create_token: %v", err)
	}
	return &webClient{t: t, s: &Server{DB: db}, token: token}
}

func (c *webClient) do(method, path, body, contentType string) *httptest.ResponseRecorder {
	c.t.Helper()
	var rdr io.Reader
	if body != "" {
		rdr = strings.NewReader(body)
	}
	req := httptest.NewRequest(method, path, rdr)
	if contentType != "" {
		req.Header.Set("Content-Type", contentType)
	}
	req.Header.Set("Authorization", "Bearer "+c.token)
	rec := httptest.NewRecorder()
	c.s.routes().ServeHTTP(rec, req)
	return rec
}

func (c *webClient) get(path string) *httptest.ResponseRecorder {
	return c.do("GET", path, "", "")
}

func (c *webClient) postJSON(path, body string) *httptest.ResponseRecorder {
	return c.do("POST", path, body, "application/json")
}

func (c *webClient) postRaw(path string, body []byte, contentType string) *httptest.ResponseRecorder {
	c.t.Helper()
	req := httptest.NewRequest("POST", path, strings.NewReader(string(body)))
	req.Header.Set("Content-Type", contentType)
	req.Header.Set("Authorization", "Bearer "+c.token)
	rec := httptest.NewRecorder()
	c.s.routes().ServeHTTP(rec, req)
	return rec
}

func decodeJSON(t *testing.T, rec *httptest.ResponseRecorder) map[string]any {
	t.Helper()
	var m map[string]any
	if err := json.Unmarshal(rec.Body.Bytes(), &m); err != nil {
		t.Fatalf("json decode: %v\nbody: %s", err, rec.Body.String())
	}
	return m
}

// ---------- api smoke ----------

func TestAPISmoke(t *testing.T) {
	db := newTestDB(t)
	tc := newWebClient(t, db, "tester")

	meta := decodeJSON(t, tc.get("/api/meta"))
	states, _ := meta["states"].([]any)
	found := false
	for _, s := range states {
		if s == "awaiting-acceptance" {
			found = true
		}
	}
	if !found {
		t.Error("meta.states missing awaiting-acceptance")
	}

	r := tc.postJSON("/api/tickets", `{"type":"bug","title":"x","reporter":"y"}`)
	if r.Code != 201 {
		t.Fatalf("create status = %d: %s", r.Code, r.Body.String())
	}
	tid := int64(decodeJSON(t, r)["id"].(float64))

	ok1 := decodeJSON(t, tc.postJSON(fmt.Sprintf("/api/tickets/%d/transition", tid),
		`{"to_state":"triaged","actor":"y"}`))
	if ok1["ok"] != true {
		t.Errorf("transition not ok: %v", ok1)
	}

	bad := tc.postJSON(fmt.Sprintf("/api/tickets/%d/transition", tid), `{"to_state":"live","actor":"y"}`)
	if bad.Code != 400 {
		t.Errorf("illegal transition status = %d, want 400", bad.Code)
	}

	detail := decodeJSON(t, tc.get(fmt.Sprintf("/api/tickets/%d", tid)))
	if detail["state"] != "triaged" {
		t.Errorf("detail state = %v", detail["state"])
	}

	// detail shape: bindings + events arrays always present (never null)
	if _, ok := detail["bindings"].(map[string]any); !ok {
		t.Errorf("bindings missing in detail: %v", detail)
	}
	if _, ok := detail["events"].([]any); !ok {
		t.Errorf("events missing in detail: %v", detail)
	}
}

// ---------- bind filtering ----------

func TestAPIBindFilter(t *testing.T) {
	db := newTestDB(t)
	tc := newWebClient(t, db, "tester")
	t1 := mk(t, db)
	t2 := mk(t, db)
	mk(t, db) // unbound ticket never matches
	ok(t, Bind(db, t1, "assignee", "xiaochun", "a", "human"))
	ok(t, Bind(db, t2, "assignee", "janny", "a", "human"))
	ok(t, Bind(db, t2, "test_url", "http://x", "a", "human"))

	ids := func(rec *httptest.ResponseRecorder) []int64 {
		t.Helper()
		m := decodeJSON(t, rec)
		var out []int64
		for _, v := range m["tickets"].([]any) {
			out = append(out, int64(v.(map[string]any)["id"].(float64)))
		}
		return out
	}

	if got := ids(tc.get("/api/tickets?bind=assignee=xiaochun")); len(got) != 1 || got[0] != t1 {
		t.Errorf("assignee=xiaochun = %v, want [%d]", got, t1)
	}
	keyOnly := ids(tc.get("/api/tickets?bind=assignee"))
	if len(keyOnly) != 2 {
		t.Errorf("assignee key-only = %v, want both %d %d", keyOnly, t1, t2)
	}
	// repeated params are AND: janny + test_url leaves only t2
	both := ids(tc.get("/api/tickets?bind=assignee=janny&bind=test_url"))
	if len(both) != 1 || both[0] != t2 {
		t.Errorf("janny+test_url = %v, want [%d]", both, t2)
	}
	if got := ids(tc.get("/api/tickets?bind=assignee=nobody")); len(got) != 0 {
		t.Errorf("nobody = %v, want none", got)
	}
}

// ---------- attachments ----------

func TestAPIUploadAndServe(t *testing.T) {
	db := newTestDB(t)
	tc := newWebClient(t, db, "tester")
	r := tc.postJSON("/api/tickets", `{"type":"bug","title":"x","reporter":"y"}`)
	tid := int64(decodeJSON(t, r)["id"].(float64))

	png := []byte{0x89, 'P', 'N', 'G', 'b', 'y', 't', 'e', 's'}
	up := tc.postRaw(fmt.Sprintf("/api/tickets/%d/attachments?name=shot.png", tid), png, "image/png")
	if up.Code != 201 {
		t.Fatalf("upload status = %d: %s", up.Code, up.Body.String())
	}
	url := decodeJSON(t, up)["url"].(string)

	got := tc.get(url)
	if got.Code != 200 || got.Body.String() != string(png) {
		t.Fatalf("serve status = %d body = %q", got.Code, got.Body.String())
	}
	if ct := got.Header().Get("Content-Type"); ct != "image/png" {
		t.Errorf("content-type = %q", ct)
	}

	// traversal rejected — mux decodes %2f into the path value, the handler
	// must reject any / or .. before touching disk
	trav := tc.get("/api/attachments/..%2f..%2fetc")
	if trav.Code != 400 && trav.Code != 404 {
		t.Errorf("traversal status = %d, want 400/404", trav.Code)
	}
}

// ---------- auth ----------

func TestHTTPRequiresToken(t *testing.T) {
	db := newTestDB(t)
	s := &Server{DB: db}

	// no token: /api/* → 401 JSON error
	req := httptest.NewRequest("GET", "/api/meta", nil)
	rec := httptest.NewRecorder()
	s.routes().ServeHTTP(rec, req)
	if rec.Code != 401 {
		t.Errorf("/api/meta anon = %d, want 401", rec.Code)
	}
	if !strings.Contains(rec.Body.String(), "unauthorized") {
		t.Errorf("401 body = %s", rec.Body.String())
	}

	// no token: HTML page → 303 to /enter
	req = httptest.NewRequest("GET", "/board", nil)
	rec = httptest.NewRecorder()
	s.routes().ServeHTTP(rec, req)
	if rec.Code != 303 || rec.Header().Get("Location") != "/enter" {
		t.Errorf("/board anon = %d loc=%q, want 303 /enter", rec.Code, rec.Header().Get("Location"))
	}

	// static is an open door
	req = httptest.NewRequest("GET", "/static/style.css", nil)
	rec = httptest.NewRecorder()
	s.routes().ServeHTTP(rec, req)
	if rec.Code != 200 {
		t.Errorf("/static/style.css = %d, want 200", rec.Code)
	}
	if ct := rec.Header().Get("Content-Type"); ct != "text/css" {
		t.Errorf("static css content-type = %q", ct)
	}

	// garbage token is not a token
	req = httptest.NewRequest("GET", "/api/meta", nil)
	req.Header.Set("Authorization", "Bearer ttk_deadbeef")
	rec = httptest.NewRecorder()
	s.routes().ServeHTTP(rec, req)
	if rec.Code != 401 {
		t.Errorf("garbage token = %d, want 401", rec.Code)
	}
}

func TestImpersonationIsImpossible(t *testing.T) {
	// The client-supplied actor field is dead weight: identity comes from the
	// token. Submitting actor=evil with alice's token writes alice.
	db := newTestDB(t)
	tc := newWebClient(t, db, "alice")
	r := tc.postJSON("/api/tickets", `{"type":"bug","title":"x","reporter":"y"}`)
	tid := int64(decodeJSON(t, r)["id"].(float64))
	tc.postJSON(fmt.Sprintf("/api/tickets/%d/transition", tid), `{"to_state":"triaged","actor":"evil-mallory"}`)
	tc.postJSON(fmt.Sprintf("/api/tickets/%d/comment", tid), `{"text":"hi","actor":"evil-mallory"}`)

	detail, err := GetTicket(db, tid)
	ok(t, err)
	actors := map[string]bool{}
	for _, e := range detail.Events {
		actors[e.Actor] = true
	}
	if actors["evil-mallory"] {
		t.Error("evil-mallory impersonated an event")
	}
	if !actors["alice"] {
		t.Error("alice missing from events")
	}
}

func TestRevokedTokenStopsOpeningDoors(t *testing.T) {
	db := newTestDB(t)
	tc := newWebClient(t, db, "tester")
	if got := tc.get("/api/meta").Code; got != 200 {
		t.Fatalf("live token = %d", got)
	}
	toks, err := ListTokens(db)
	ok(t, err)
	ok(t, RevokeToken(db, toks[0].ID))
	if got := tc.get("/api/meta").Code; got != 401 {
		t.Errorf("revoked token = %d, want 401", got)
	}
}

func TestAPICreateDefaultsReporterToTokenActor(t *testing.T) {
	// reporter stays a free field, but an empty one defaults to the verified
	// creator (filing for a colleague is legitimate and meaningful)
	db := newTestDB(t)
	tc := newWebClient(t, db, "alice")
	r := tc.postJSON("/api/tickets", `{"type":"bug","title":"x"}`)
	if r.Code != 201 {
		t.Fatalf("create = %d: %s", r.Code, r.Body.String())
	}
	tid := int64(decodeJSON(t, r)["id"].(float64))
	detail, err := GetTicket(db, tid)
	ok(t, err)
	if detail.Reporter != "alice" {
		t.Errorf("reporter = %q, want alice", detail.Reporter)
	}
	// display id comes back in the 201 body
	if decodeJSON(t, r)["display_id"] != "T-0001" {
		t.Errorf("display_id = %v", decodeJSON(t, r)["display_id"])
	}
}

func TestAPIBallAlwaysAboutTheCaller(t *testing.T) {
	// you cannot peek at someone else's court through a parameter
	db := newTestDB(t)
	tc := newWebClient(t, db, "alice")
	mk(t, db) // reporter alice, fresh intake — nobody's ball
	ball := decodeJSON(t, tc.get("/api/ball?actor=boss"))
	if ball["actor"] != "alice" {
		t.Errorf("ball actor = %v, want alice (token identity)", ball["actor"])
	}
	if n := len(ball["tickets"].([]any)); n != 0 {
		t.Errorf("fresh intake is not the reporter's ball: %d tickets", n)
	}
}

func TestAPIInvalidJSON(t *testing.T) {
	db := newTestDB(t)
	tc := newWebClient(t, db, "tester")
	r := tc.do("POST", "/api/tickets", "{not json", "application/json")
	if r.Code != 400 || !strings.Contains(r.Body.String(), "invalid json") {
		t.Errorf("invalid json = %d %s", r.Code, r.Body.String())
	}
}
