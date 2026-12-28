"""Constitution tests: state machine enforcement, actor discipline, binding semantics."""

import os
import sys

import pytest

sys.path.insert(0, os.path.dirname(os.path.dirname(os.path.abspath(__file__))))
import tracker  # noqa: E402


@pytest.fixture()
def db(tmp_path):
    p = str(tmp_path / "t.db")
    tracker.init_db(p)
    return p


def mk(db, **kw):
    args = dict(type="bug", title="login button dead", reporter="alice")
    args.update(kw)
    return tracker.create_ticket(db, **args)


# ---------- creation ----------

def test_create_minimal(db):
    tid = mk(db)
    t = tracker.get_ticket(db, tid)
    assert t["state"] == "new" and t["display_id"] == f"T-{tid:04d}"
    assert t["events"][0]["kind"] == "create"
    assert t["events"][0]["actor"] == "alice"  # actor defaults to reporter


def test_create_validation(db):
    with pytest.raises(tracker.TrackerError):
        mk(db, type="wish")
    with pytest.raises(tracker.TrackerError):
        mk(db, title="  ")
    with pytest.raises(tracker.TrackerError):
        mk(db, reporter="")


# ---------- state machine ----------

def test_happy_path_full_pipeline(db):
    tid = mk(db)
    path = ["triaged", "spec-draft", "spec-signed", "planned", "implementing",
            "reviewing", "testing", "deploying-test", "awaiting-acceptance",
            "proposing", "awaiting-approval", "merged", "releasing", "live", "closed"]
    for s in path:
        tracker.transition(db, tid, s, actor="bob", actor_kind="human")
    assert tracker.get_ticket(db, tid)["state"] == "closed"
    # every step logged: create + 15 transitions = 16 events
    assert len(tracker.get_ticket(db, tid)["events"]) == 16


def test_illegal_transition_rejected(db):
    tid = mk(db)
    with pytest.raises(tracker.TrackerError):
        tracker.transition(db, tid, "implementing", actor="x", actor_kind="agent")  # skips everything
    with pytest.raises(tracker.TrackerError):
        tracker.transition(db, tid, "nonsense", actor="x", actor_kind="agent")
    assert tracker.get_ticket(db, tid)["state"] == "new"  # unchanged


def test_rejection_loops(db):
    tid = mk(db)
    for s in ["triaged", "spec-draft", "spec-signed", "planned", "implementing", "reviewing", "testing"]:
        tracker.transition(db, tid, s, actor="a", actor_kind="agent")
    tracker.transition(db, tid, "implementing", actor="reviewer", actor_kind="agent")  # test fail loops back
    assert tracker.get_ticket(db, tid)["state"] == "implementing"


def test_blocked_roundtrip(db):
    tid = mk(db)
    tracker.transition(db, tid, "triaged", actor="a", actor_kind="human")
    tracker.transition(db, tid, "blocked", actor="a", actor_kind="human", note="waiting for mac mini")
    # must return to where it was, nowhere else
    with pytest.raises(tracker.TrackerError):
        tracker.transition(db, tid, "implementing", actor="a", actor_kind="human")
    tracker.transition(db, tid, "triaged", actor="a", actor_kind="human")
    assert tracker.get_ticket(db, tid)["state"] == "triaged"


def test_terminal_is_final(db):
    tid = mk(db)
    tracker.transition(db, tid, "cancelled", actor="a", actor_kind="human")
    with pytest.raises(tracker.TrackerError):
        tracker.transition(db, tid, "triaged", actor="a", actor_kind="human")


# ---------- actor discipline ----------

def test_actor_kind_enforced(db):
    tid = mk(db)
    with pytest.raises(tracker.TrackerError):
        tracker.transition(db, tid, "triaged", actor="x", actor_kind="robot")
    with pytest.raises(tracker.TrackerError):
        tracker.comment(db, tid, "hi", actor="", actor_kind="human")


# ---------- bindings ----------

def test_bindings_append_only_latest_wins(db):
    tid = mk(db)
    tracker.bind(db, tid, "head_sha", "aaa111", actor="agent-1", actor_kind="agent")
    tracker.bind(db, tid, "head_sha", "bbb222", actor="agent-1", actor_kind="agent")
    tracker.bind(db, tid, "test_url", "http://macmini:8000/x", actor="agent-1", actor_kind="agent")
    t = tracker.get_ticket(db, tid)
    assert t["bindings"]["head_sha"] == "bbb222"  # latest wins
    assert t["bindings"]["test_url"].endswith("/x")
    # but the log keeps both — nothing is overwritten
    sha_events = [e for e in t["events"] if e["kind"] == "binding" and e["key"] == "head_sha"]
    assert len(sha_events) == 2


def test_bindings_map_matches_per_ticket_fold(db):
    t1 = mk(db)
    t2 = mk(db)
    tracker.bind(db, t1, "assignee", "xiaochun", actor="a", actor_kind="human")
    tracker.bind(db, t1, "assignee", "janny", actor="a", actor_kind="human")  # reassign: latest wins
    tracker.bind(db, t2, "test_url", "http://x", actor="a", actor_kind="human")
    bmap = tracker.bindings_map(db)
    assert bmap[t1] == {"assignee": "janny"}
    assert bmap[t2] == {"test_url": "http://x"}
    # bulk fold must agree with the per-ticket fold exactly — same semantics
    assert bmap[t1] == tracker.get_ticket(db, t1)["bindings"]
    assert bmap[t2] == tracker.get_ticket(db, t2)["bindings"]


def test_api_bind_filter(db, monkeypatch):
    tc = web_client(db, monkeypatch)
    t1 = mk(db)
    t2 = mk(db)
    mk(db)  # unbound ticket never matches
    tracker.bind(db, t1, "assignee", "xiaochun", actor="a", actor_kind="human")
    tracker.bind(db, t2, "assignee", "janny", actor="a", actor_kind="human")
    tracker.bind(db, t2, "test_url", "http://x", actor="a", actor_kind="human")
    hit = tc.get("/api/tickets?bind=assignee=xiaochun").json()["tickets"]
    assert [t["id"] for t in hit] == [t1]
    key_only = tc.get("/api/tickets?bind=assignee").json()["tickets"]
    assert sorted(t["id"] for t in key_only) == sorted([t1, t2])
    # repeated params are AND: janny + test_url leaves only t2
    both = tc.get("/api/tickets?bind=assignee=janny&bind=test_url").json()["tickets"]
    assert [t["id"] for t in both] == [t2]
    assert tc.get("/api/tickets?bind=assignee=nobody").json()["tickets"] == []



def web_client(db, monkeypatch, actor="tester"):
    """TestClient carrying a real bearer token — the HTTP layer derives
    identity from it, so tests exercise the same path production agents do."""
    monkeypatch.setattr("app.DB_PATH", db)
    import app as webapp
    from starlette.testclient import TestClient
    token = tracker.create_token(db, actor, "human", "tests")
    return TestClient(webapp.app, headers={"Authorization": f"Bearer {token}"})


# ---------- api smoke ----------

def test_api_smoke(db, monkeypatch):
    tc = web_client(db, monkeypatch)
    meta = tc.get("/api/meta").json()
    assert "awaiting-acceptance" in meta["states"]
    r = tc.post("/api/tickets", json={"type": "bug", "title": "x", "reporter": "y"})
    assert r.status_code == 201
    tid = r.json()["id"]
    assert tc.post(f"/api/tickets/{tid}/transition",
                   json={"to_state": "triaged", "actor": "y"}).json()["ok"]
    bad = tc.post(f"/api/tickets/{tid}/transition", json={"to_state": "live", "actor": "y"})
    assert bad.status_code == 400
    detail = tc.get(f"/api/tickets/{tid}").json()
    assert detail["state"] == "triaged"
    # html ui renders
    assert "T-0001" in tc.get("/").text
    assert "Timeline" in tc.get(f"/t/{tid}").text


# ---------- attachments ----------

def test_attach_and_retrieve(db):
    tid = mk(db)
    out = tracker.attach(db, tid, "screenshot.png", b"\x89PNG-binary", "image/png",
                         actor="alice", actor_kind="human")
    assert out["url"].startswith("/api/attachments/")
    t = tracker.get_ticket(db, tid)
    att = [e for e in t["events"] if e["kind"] == "attachment"]
    assert len(att) == 1
    import json
    payload = json.loads(att[0]["payload"])
    assert payload["filename"] == "screenshot.png" and payload["size"] == 11
    # bytes actually on disk next to the db
    path = os.path.join(os.path.dirname(db), "attachments", payload["stored"])
    assert open(path, "rb").read() == b"\x89PNG-binary"


def test_attach_validation(db):
    tid = mk(db)
    with pytest.raises(tracker.TrackerError):
        tracker.attach(db, tid, "x.png", b"", "image/png", actor="a", actor_kind="human")
    with pytest.raises(tracker.TrackerError):
        tracker.attach(db, 999, "x.png", b"x", "image/png", actor="a", actor_kind="human")


def test_api_upload_and_serve(db, monkeypatch):
    tc = web_client(db, monkeypatch)
    tid = tc.post("/api/tickets", json={"type": "bug", "title": "x", "reporter": "y"}).json()["id"]
    r = tc.post(f"/api/tickets/{tid}/attachments?name=shot.png",
                content=b"\x89PNGbytes", headers={"Content-Type": "image/png"})
    assert r.status_code == 201
    url = r.json()["url"]
    got = tc.get(url)
    assert got.status_code == 200 and got.content == b"\x89PNGbytes"
    assert got.headers["content-type"] == "image/png"
    # traversal rejected
    assert tc.get("/api/attachments/..%2f..%2fetc").status_code in (400, 404)
    # timeline html renders the image inline
    assert "<img" in tc.get(f"/t/{tid}").text


def test_board_view(db, monkeypatch):
    tc = web_client(db, monkeypatch)
    tid = tc.post("/api/tickets", json={"type": "bug", "title": "kb test", "reporter": "y"}).json()["id"]
    html = tc.get("/board").text
    assert "kb test" in html and "Intake" in html
    # closed/cancelled hidden from board
    tc.post(f"/api/tickets/{tid}/transition", json={"to_state": "cancelled", "actor": "y"})
    assert "kb test" not in tc.get("/board").text
    assert "kb test" in tc.get("/").text  # still visible in list


# ---------- actors + gate reminders ----------

def test_acting_does_not_register_identities(db):
    """Identities are ISSUED (token minting / actor-set), never self-declared
    by acting. An unknown actor string may appear in ledger events (db layer
    is inside the trust boundary) but it must never conjure an actor row."""
    tid = mk(db)  # reporter 'alice' acts at creation — implicitly, no row
    assert not any(p["name"] == "alice" for p in tracker.list_actors(db))
    tracker.transition(db, tid, "triaged", actor="bot-1", actor_kind="agent")
    assert not any(p["name"] == "bot-1" for p in tracker.list_actors(db))
    # explicit issuance is the only registration path
    tracker.set_actor(db, "alice", email="h@example.com", role="approver")
    p = [p for p in tracker.list_actors(db) if p["name"] == "alice"][0]
    assert p["email"] == "h@example.com" and p["role"] == "approver"
    tracker.remove_actor(db, "alice")
    assert not any(p["name"] == "alice" for p in tracker.list_actors(db))
    # but the ledger never forgets: past events keep the name
    t = tracker.get_ticket(db, tid)
    assert any(e["actor"] == "bot-1" for e in t["events"])


def _walk_to(db, tid, states, actor="agent", kind="agent"):
    for s in states:
        tracker.transition(db, tid, s, actor=actor, actor_kind=kind)


def test_gate_reminder_collection_and_watermark(db, monkeypatch):
    import notify_gates
    monkeypatch.setattr(notify_gates, "DB_PATH", db)
    monkeypatch.setattr(notify_gates, "REMIND_HOURS", 24)
    tracker.set_actor(db, "alice", email="h@example.com")
    tracker.set_actor(db, "boss", email="boss@example.com", role="approver")
    tid = mk(db)  # reporter alice
    _walk_to(db, tid, ["triaged", "spec-draft", "spec-signed", "planned", "implementing",
                       "reviewing", "testing", "deploying-test", "awaiting-acceptance"])
    due = notify_gates.collect_reminders(db)
    assert "h@example.com" in due          # acceptance goes to reporter
    assert "boss@example.com" not in due   # approval gate not reached yet
    # watermark: after recording a reminder, the ticket goes silent
    t, gate = due["h@example.com"][0]
    tracker.comment(db, t["id"], f"[gate-reminder {gate}] sent to h@example.com",
                    actor="notify-gates", actor_kind="system")
    assert "h@example.com" not in notify_gates.collect_reminders(db)


def test_approval_gate_routes_to_approvers(db, monkeypatch):
    import notify_gates
    monkeypatch.setattr(notify_gates, "DB_PATH", db)
    tracker.set_actor(db, "alice", email="h@example.com")
    tracker.set_actor(db, "boss", email="boss@example.com", role="approver")
    tid = mk(db)
    _walk_to(db, tid, ["triaged", "spec-draft", "spec-signed", "planned", "implementing",
                       "reviewing", "testing", "deploying-test", "awaiting-acceptance",
                       "proposing", "awaiting-approval"])
    due = notify_gates.collect_reminders(db)
    assert "boss@example.com" in due and "h@example.com" not in due


def test_html_email_render(db, monkeypatch):
    import notify_gates
    tid = mk(db)
    _walk_to(db, tid, ["triaged", "spec-draft", "spec-signed", "planned", "implementing",
                       "reviewing", "testing", "deploying-test", "awaiting-acceptance"])
    t = tracker.tickets_in_states(db, ["awaiting-acceptance"])[0]
    html = notify_gates.render_html("x@example.com", [(t, "awaiting-acceptance")])
    assert f"/t/{tid}" in html and "login button dead" in html and "awaiting-acceptance" in html


def test_actors_page(db, monkeypatch):
    tc = web_client(db, monkeypatch)
    # the creator (token actor) self-registers; the reporter is just a field
    tc.post("/api/tickets", json={"type": "bug", "title": "x", "reporter": "alice"})
    page = tc.get("/actors").text
    assert "tester" in page
    # token visibility: prefix shown on the people page, never the secret
    assert "ttk_" in page
    # the page is visibility-only: no self-service editing, no POST route —
    # role changes are governance acts and live in the operator CLI, because
    # a web form for roles is a self-promotion-to-approver exploit


def test_token_minting_stamps_actor_kind(db):
    tracker.create_token(db, "devin-bot", "agent", "ci")
    tracker.create_token(db, "alice", "human", "phone")
    actors = {p["name"]: p for p in tracker.list_actors(db)}
    assert actors["devin-bot"]["kind"] == "agent"
    assert actors["alice"]["kind"] == "human"


def test_agents_never_emailed(db, monkeypatch):
    """An agent reporter (or agent approver) must never be a reminder target —
    their nudge channel is the API, not SMTP."""
    import notify_gates
    tracker.set_actor(db, "alice", email="h@example.com")
    tid = mk(db)
    _walk_to(db, tid, ["triaged", "spec-draft", "spec-signed", "planned", "implementing",
                       "reviewing", "testing", "deploying-test", "awaiting-acceptance"])
    # reporter acts once as an agent first? no — simulate an agent reporter:
    tid2 = tracker.create_ticket(db, type="bug", title="agent filed", reporter="ci-bot",
                                 actor="ci-bot", actor_kind="agent")
    tracker.set_actor(db, "ci-bot", email="ci-bot@example.com", kind="agent")  # even WITH an email on file
    _walk_to(db, tid2, ["triaged", "spec-draft", "spec-signed", "planned", "implementing",
                        "reviewing", "testing", "deploying-test", "awaiting-acceptance"])
    due = notify_gates.collect_reminders(db)
    assert "ci-bot@example.com" not in due
    assert "h@example.com" in due


def test_fast_lane_triaged_to_implementing(db):
    """Small tickets skip spec ceremony; the gates remain unskippable."""
    tid = mk(db)
    tracker.transition(db, tid, "triaged", actor="y", actor_kind="human")
    tracker.transition(db, tid, "implementing", actor="y", actor_kind="human")
    assert tracker.get_ticket(db, tid)["state"] == "implementing"


def test_gates_unskippable_even_with_fast_lane(db):
    """No path reaches merged except through awaiting-approval, and no path
    reaches proposing except through awaiting-acceptance — fast lane or not."""
    tid = mk(db)
    tracker.transition(db, tid, "triaged", actor="y", actor_kind="human")
    tracker.transition(db, tid, "implementing", actor="y", actor_kind="human")
    for illegal in ("proposing", "awaiting-approval", "merged", "live"):
        with pytest.raises(tracker.TrackerError):
            tracker.transition(db, tid, illegal, actor="y", actor_kind="human")


def test_rollback_fix_forward_loop(db):
    tid = mk(db)
    _walk_to(db, tid, ["triaged", "implementing", "reviewing", "testing", "deploying-test",
                       "awaiting-acceptance", "proposing", "awaiting-approval",
                       "merged", "releasing"])
    tracker.transition(db, tid, "rolled-back", actor="ops", actor_kind="human")
    # rollback is not the end: the ticket can go back into implementing
    tracker.transition(db, tid, "implementing", actor="dev", actor_kind="human")
    assert tracker.get_ticket(db, tid)["state"] == "implementing"


def test_ball_in_court_resolution(db):
    """The three ball cases: acceptance→reporter, approval→approvers,
    bounce-to-new→reporter. Fresh intake is NOT the reporter's ball."""
    tid = mk(db)  # reporter alice, state new, fresh intake
    assert not tracker.tickets_waiting_on(db, "alice")   # fresh ticket: nobody bounced it
    # bounce back for info -> ball lands in reporter's court
    tracker.transition(db, tid, "triaged", actor="bob", actor_kind="human")
    tracker.transition(db, tid, "new", actor="bob", actor_kind="human")
    assert [t["id"] for t in tracker.tickets_waiting_on(db, "alice")] == [tid]
    assert not tracker.tickets_waiting_on(db, "bob")
    # walk to acceptance gate -> reporter's ball again
    _walk_to(db, tid, ["triaged", "implementing", "reviewing", "testing", "deploying-test",
                       "awaiting-acceptance"])
    assert [t["id"] for t in tracker.tickets_waiting_on(db, "alice")] == [tid]
    # approval gate -> approver's ball, not reporter's
    _walk_to(db, tid, ["proposing", "awaiting-approval"])
    assert not tracker.tickets_waiting_on(db, "alice")
    assert not tracker.tickets_waiting_on(db, "bob")  # bob is a mere member
    tracker.set_actor(db, "bob", role="approver")
    assert [t["id"] for t in tracker.tickets_waiting_on(db, "bob")] == [tid]


# ---------- workflow as data ----------

def test_workflow_resolution_order(tmp_path, monkeypatch):
    """Single source of truth is the TOML. Resolution: $TRACKER_WORKFLOW wins,
    then <db_dir>/workflow.toml, then the bundled example."""
    mini = """terminal = ["done"]
[edges]
new = ["doing"]
doing = ["done"]
"""
    # 1. db-dir workflow.toml is picked up by init_db
    db = str(tmp_path / "t.db")
    (tmp_path / "workflow.toml").write_text(mini)
    tracker.init_db(db)
    assert tracker.EDGES == {"new": {"doing"}, "doing": {"done"}}
    # 2. without a db-dir file, the bundled example machine loads
    db2 = str(tmp_path / "sub" / "t2.db")
    tracker.init_db(db2)
    assert "awaiting-acceptance" in tracker.EDGES
    # 3. explicit env var beats both
    envf = tmp_path / "elsewhere.toml"
    envf.write_text(mini)
    monkeypatch.setenv("TRACKER_WORKFLOW", str(envf))
    tracker.init_db(db2)
    assert tracker.EDGES == {"new": {"doing"}, "doing": {"done"}}
    # restore default for other tests
    monkeypatch.delenv("TRACKER_WORKFLOW")
    tracker.init_db(db2)
    assert "awaiting-acceptance" in tracker.EDGES


def test_custom_workflow_governs_transitions(db, monkeypatch):
    """A minimal 3-state workflow replaces the 16-state default: its edges
    are enforced, the default chain is gone."""
    states, edges, terminal = tracker.validate_workflow(
        {"new": {"doing"}, "doing": {"done"}}, {"done"})
    monkeypatch.setattr(tracker, "EDGES", edges)
    monkeypatch.setattr(tracker, "TERMINAL", terminal)
    monkeypatch.setattr(tracker, "STATES", states)
    tid = mk(db)
    with pytest.raises(tracker.TrackerError):
        tracker.transition(db, tid, "triaged", actor="y", actor_kind="human")  # default chain gone
    tracker.transition(db, tid, "doing", actor="y", actor_kind="human")
    tracker.transition(db, tid, "done", actor="y", actor_kind="human")
    with pytest.raises(tracker.TrackerError):
        tracker.transition(db, tid, "doing", actor="y", actor_kind="human")  # terminal is final


def test_workflow_validation_rejects_broken_machines():
    # terminal with outgoing edges
    with pytest.raises(tracker.TrackerError):
        tracker.validate_workflow({"new": {"done"}, "done": {"new"}}, {"done"})
    # unreachable state
    with pytest.raises(tracker.TrackerError):
        tracker.validate_workflow({"new": {"done"}}, {"done", "limbo"})
    # missing 'new'
    with pytest.raises(tracker.TrackerError):
        tracker.validate_workflow({"start": {"done"}}, {"done"})
    # explicit side-state edges forbidden (they are implied)
    with pytest.raises(tracker.TrackerError):
        tracker.validate_workflow({"new": {"done", "blocked"}}, {"done"})


# ---------- bearer token auth ----------

def test_token_lifecycle(db):
    tok = tracker.create_token(db, "alice", "human", "phone")
    assert tok.startswith("ttk_")
    # minting registers the actor immediately — no first-act required
    assert any(a["name"] == "alice" for a in tracker.list_actors(db))
    assert tracker.verify_token(db, tok) == ("alice", "human")
    assert tracker.verify_token(db, "ttk_deadbeef") is None
    assert tracker.verify_token(db, "") is None
    tid = tracker.list_tokens(db)[0]["id"]
    tracker.revoke_token(db, tid)
    assert tracker.verify_token(db, tok) is None
    # several live tokens per actor, independently revocable
    t2 = tracker.create_token(db, "alice", "human", "laptop")
    assert tracker.verify_token(db, t2) == ("alice", "human")


def test_verify_token_forgives_paste_junk(db):
    tok = tracker.create_token(db, "alice", "human", "phone")
    # tokens travel through markdown/chat/rendered HTML before being pasted —
    # the door must forgive the debris of the journey
    assert tracker.verify_token(db, f"`{tok}`") == ("alice", "human")          # backticks
    assert tracker.verify_token(db, f"  {tok}\u3000") == ("alice", "human")   # full-width space
    assert tracker.verify_token(db, f"{tok}\u200b") == ("alice", "human")     # zero-width space
    assert tracker.verify_token(db, f"token: {tok}\n") == ("alice", "human")  # prose + newline
    # but truncation is unforgivable — a partial key is not the key
    assert tracker.verify_token(db, tok[:-1]) is None
    assert tracker.verify_token(db, tok[1:]) is None


def test_enter_with_prose_wrapped_token(db, monkeypatch):
    """the paste may carry chat prose; the cookie must carry the canonical
    token — raw unicode paste physically cannot encode into a cookie"""
    monkeypatch.setattr("app.DB_PATH", db)
    import app as webapp
    from starlette.testclient import TestClient
    tok = tracker.create_token(db, "alice", "human", "phone")
    c = TestClient(webapp.app)
    r = c.post("/enter", data={"token": f"ma clé : {tok} (copiée du doc) ✓"}, follow_redirects=False)
    assert r.status_code == 303
    assert c.cookies.get("tt_token") == tok


def test_comment_renders_markdown_but_not_injection():
    """timeline comments are a markdown canvas for agents; raw HTML must be
    escaped BEFORE rendering so injection is impossible by construction"""
    import app as webapp
    out = webapp.render_comment("**bold** and `code`\n\n- one\n- two")
    assert "<strong>bold</strong>" in out
    assert "<code>code</code>" in out
    assert "<li>one</li>" in out
    fenced = webapp.render_comment("evidence:\n\n```\nstates: 16, edges: 21\n```")
    assert "<pre>" in fenced and "states: 16" in fenced
    evil = webapp.render_comment("<script>alert(1)</script>")
    assert "<script>" not in evil
    assert "&lt;script&gt;" in evil


def test_http_requires_token(db, monkeypatch):
    monkeypatch.setattr("app.DB_PATH", db)
    import app as webapp
    from starlette.testclient import TestClient
    anon = TestClient(webapp.app, follow_redirects=False)
    assert anon.get("/api/meta").status_code == 401
    r = anon.get("/board")
    assert r.status_code == 303 and r.headers["location"] == "/enter"
    # static + enter are the only open doors
    assert anon.get("/enter").status_code == 200
    assert anon.get("/static/style.css").status_code == 200


def test_impersonation_is_impossible(db, monkeypatch):
    """The client-supplied actor field is dead weight: identity comes from
    the token. Submitting actor=evil with alice's token writes alice."""
    tc = web_client(db, monkeypatch, actor="alice")
    tid = tc.post("/api/tickets", json={"type": "bug", "title": "x", "reporter": "y"}).json()["id"]
    tc.post(f"/api/tickets/{tid}/transition", json={"to_state": "triaged", "actor": "evil-mallory"})
    tc.post(f"/api/tickets/{tid}/comment", json={"text": "hi", "actor": "evil-mallory"})
    t = tracker.get_ticket(db, tid)
    actors = {e["actor"] for e in t["events"]}
    assert "evil-mallory" not in actors and "alice" in actors


def test_revoked_token_stops_opening_doors(db, monkeypatch):
    tc = web_client(db, monkeypatch)
    assert tc.get("/api/meta").status_code == 200
    tracker.revoke_token(db, tracker.list_tokens(db)[0]["id"])
    assert tc.get("/api/meta").status_code == 401


def test_enter_page_sets_cookie(db, monkeypatch):
    monkeypatch.setattr("app.DB_PATH", db)
    import app as webapp
    from starlette.testclient import TestClient
    tok = tracker.create_token(db, "alice", "human", "browser")
    tc = TestClient(webapp.app, follow_redirects=False)
    bad = tc.post("/enter", data={"token": "ttk_nope"})
    assert bad.status_code == 403
    good = tc.post("/enter", data={"token": tok})
    assert good.status_code == 303
    assert "tt_token" in good.headers["set-cookie"]
    # cookie now carries the session: no header needed
    tc.cookies.set("tt_token", tok)
    assert tc.get("/api/meta").status_code == 200
