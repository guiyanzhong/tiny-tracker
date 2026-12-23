"""tiny-tracker core: ticket ledger model + SQLite storage.

Design constitution (read before changing anything):

1. EVENTS ARE THE TRUTH, TICKET STATE IS A CACHE.
   Every mutation of a ticket is an append-only row in `events`
   (create/transition/comment/binding/attachment). `tickets.state` and the current bindings
   are derived conveniences updated in the same transaction — never
   written independently, never trusted over the log.

2. THE STATE MACHINE IS EXPLICIT.
   Legal transitions are enumerated in EDGES below. The db layer rejects
   any transition not listed. States are cheap strings; enforcement lives
   in one place (`transition`).

3. EVERY EVENT CARRIES AN ACTOR AND AN ACTOR KIND.
   human / agent / system. Without this, no retrospection is possible:
   you cannot answer "how is the automation doing" if you cannot tell
   who did what.

4. BINDINGS ARE APPEND-ONLY KEY-VALUE EVENTS.
   spec_hash / head_sha / deploy_sha / test_url ... The latest binding
   event for a key is its current value. Hash-binding is how humans and
   machines agree they are looking at the same version of a thing.

5. HIGH-RISK ACTIONS START HUMAN-GATED.
   Nothing in the storage layer enforces this — it is a workflow policy.
   But the schema must make the gates *representable* from day one:
   awaiting-acceptance, awaiting-approval, releasing are first-class states.

6. IDENTITY IS VERIFIED AT THE SHELL, TRUSTED AT THE CORE.
   The db layer accepts actor claims (it is inside the trust boundary);
   the HTTP layer derives actor/actor_kind from bearer tokens — a token
   is bound to exactly one actor, so impersonation is not forbidden but
   impossible. Tokens: opaque random strings, sha256-hashed at rest,
   several per actor (one per device/bot), individually revocable.

No multi-tenancy — this is a single-team tool. That is a roadmap
decision, not an accident.
"""

import json
import os
import re
import sqlite3
import time

SCHEMA = """
CREATE TABLE IF NOT EXISTS tickets (
    id INTEGER PRIMARY KEY AUTOINCREMENT,
    type TEXT NOT NULL CHECK (type IN ('bug', 'feature', 'task')),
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
    kind TEXT NOT NULL CHECK (kind IN ('create', 'transition', 'comment', 'binding', 'attachment')),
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
"""

def now_iso() -> str:
    return time.strftime("%Y-%m-%dT%H:%M:%S%z", time.localtime())


def connect(path: str) -> sqlite3.Connection:
    conn = sqlite3.connect(path)
    conn.row_factory = sqlite3.Row
    conn.execute("PRAGMA foreign_keys = ON")
    return conn


def init_db(path: str) -> None:
    os.makedirs(os.path.dirname(os.path.abspath(path)), exist_ok=True)
    wf = (os.environ.get("TRACKER_WORKFLOW")
          or os.path.join(os.path.dirname(os.path.abspath(path)), "workflow.toml"))
    if not os.path.isfile(wf):
        wf = _EXAMPLE_WORKFLOW
    use_workflow(*load_workflow_file(wf))
    with connect(path) as conn:
        conn.executescript(SCHEMA)


class TrackerError(Exception):
    """Domain error: invalid transition, missing ticket, bad input."""


def _append_event(conn, ticket_id, actor, actor_kind, kind,
                  from_state=None, to_state=None, key=None, value=None, payload=None):
    if actor_kind not in ("human", "agent", "system"):
        raise TrackerError(f"actor_kind must be human/agent/system, got {actor_kind!r}")
    if not actor:
        raise TrackerError("actor is required on every event")
    # NOTE: no auto-registration here. Identities are ISSUED (token minting
    # registers the actor), not self-declared by acting — an actor string in
    # the ledger that no token ever existed for is a forensic anomaly, not
    # a census entry.
    conn.execute(
        "INSERT INTO events (ticket_id, ts, actor, actor_kind, kind, from_state, to_state, key, value, payload)"
        " VALUES (?,?,?,?,?,?,?,?,?,?)",
        (ticket_id, now_iso(), actor, actor_kind, kind, from_state, to_state, key, value,
         json.dumps(payload or {}, ensure_ascii=False)),
    )


def create_ticket(db: str, *, type, title, reporter, priority="P1",
                  system="", environment="", body="", repro="",
                  actor=None, actor_kind="human") -> int:
    if type not in ("bug", "feature", "task"):
        raise TrackerError(f"type must be bug/feature/task, got {type!r}")
    if not title.strip():
        raise TrackerError("title is required")
    if not reporter.strip():
        raise TrackerError("reporter is required")
    with connect(db) as conn:
        cur = conn.execute(
            "INSERT INTO tickets (type, title, priority, reporter, system, environment, body, repro, state, created_at)"
            " VALUES (?,?,?,?,?,?,?,?, 'new', ?)",
            (type, title.strip(), priority, reporter.strip(), system, environment, body, repro, now_iso()),
        )
        tid = cur.lastrowid
        _append_event(conn, tid, actor or reporter, actor_kind, "create",
                      payload={"type": type, "title": title.strip()})
        return tid


def _ticket_row(conn, ticket_id) -> sqlite3.Row:
    row = conn.execute("SELECT * FROM tickets WHERE id = ?", (ticket_id,)).fetchone()
    if not row:
        raise TrackerError(f"ticket {ticket_id} not found")
    return row


def _last_unblocked_state(conn, ticket_id) -> str:
    """The state the ticket was in before entering blocked (for unblocking)."""
    rows = conn.execute(
        "SELECT from_state, to_state FROM events WHERE ticket_id = ? AND kind = 'transition' ORDER BY id",
        (ticket_id,),
    ).fetchall()
    state = "new"
    for r in rows:
        if r["to_state"] != "blocked":
            state = r["to_state"]
    return state


def transition(db: str, ticket_id: int, to_state: str, *, actor, actor_kind, note="") -> None:
    if to_state not in STATES:
        raise TrackerError(f"unknown state {to_state!r}")
    with connect(db) as conn:
        row = _ticket_row(conn, ticket_id)
        cur = row["state"]
        # side states: blocked/cancelled enterable from anywhere non-terminal
        if to_state in ("blocked", "cancelled"):
            if cur in TERMINAL:
                raise TrackerError(f"cannot move terminal ticket ({cur}) to {to_state}")
        elif cur == "blocked":
            # out of blocked: only back to where it was before blocking
            expected = _last_unblocked_state(conn, ticket_id)
            if to_state != expected:
                raise TrackerError(f"blocked ticket must return to {expected!r}, not {to_state!r}")
        elif cur in TERMINAL:
            raise TrackerError(f"ticket is terminal ({cur})")
        elif to_state not in EDGES.get(cur, set()):
            raise TrackerError(f"illegal transition {cur} → {to_state}")
        _append_event(conn, ticket_id, actor, actor_kind, "transition",
                      from_state=cur, to_state=to_state, value=note or None)
        conn.execute("UPDATE tickets SET state = ? WHERE id = ?", (to_state, ticket_id))


def comment(db: str, ticket_id: int, text: str, *, actor, actor_kind) -> None:
    if not text.strip():
        raise TrackerError("comment text is required")
    with connect(db) as conn:
        _ticket_row(conn, ticket_id)
        _append_event(conn, ticket_id, actor, actor_kind, "comment", value=text.strip())


def bind(db: str, ticket_id: int, key: str, value: str, *, actor, actor_kind) -> None:
    """Append a binding event: spec_hash/head_sha/deploy_sha/test_url/approval/...
    Latest event for a key is its current value."""
    if not key.strip() or not value.strip():
        raise TrackerError("binding key and value are required")
    with connect(db) as conn:
        _ticket_row(conn, ticket_id)
        _append_event(conn, ticket_id, actor, actor_kind, "binding",
                      key=key.strip(), value=value.strip())


def attach(db: str, ticket_id: int, filename: str, data: bytes, mime: str,
           *, actor, actor_kind) -> dict:
    """Store attachment bytes under <db_dir>/attachments/ and record metadata
    as an append-only event. The ledger never holds bytes — it holds the truth
    *about* the bytes (who added what, when)."""
    if not data:
        raise TrackerError("empty attachment")
    if len(data) > 20 * 1024 * 1024:
        raise TrackerError("attachment over 20MB limit")
    safe = re.sub(r"[^A-Za-z0-9._-]", "_", os.path.basename(filename or "file"))[-80:] or "file"
    with connect(db) as conn:
        _ticket_row(conn, ticket_id)
        att_dir = os.path.join(os.path.dirname(os.path.abspath(db)), "attachments")
        os.makedirs(att_dir, exist_ok=True)
        # unique on disk: nanosecond prefix, original name preserved in metadata
        stored = f"{time.time_ns()}-{safe}"
        with open(os.path.join(att_dir, stored), "wb") as f:
            f.write(data)
        payload = {"filename": filename, "stored": stored, "mime": mime, "size": len(data)}
        _append_event(conn, ticket_id, actor, actor_kind, "attachment", payload=payload)
        eid = conn.execute("SELECT last_insert_rowid()").fetchone()[0]
        return {"event_id": eid, "url": f"/api/attachments/{stored}", "filename": filename}


def set_actor(db: str, name: str, email: str = None, role: str = None, kind: str = None) -> None:
    if role is not None and role not in ("member", "approver"):
        raise TrackerError(f"role must be member/approver, got {role!r}")
    if kind is not None and kind not in ("human", "agent"):
        raise TrackerError(f"kind must be human/agent, got {kind!r}")
    with connect(db) as conn:
        row = conn.execute("SELECT name FROM actors WHERE name = ?", (name,)).fetchone()
        if not row:
            conn.execute("INSERT INTO actors (name, email, role, kind, first_seen) VALUES (?,?,?,?,?)",
                         (name, email or "", role or "member", kind or "human", now_iso()))
        else:
            # kind is immutable after issuance — a human row must never quietly
            # become an agent row or vice versa; reissue under a new name instead
            if email is not None:
                conn.execute("UPDATE actors SET email = ? WHERE name = ?", (email, name))
            if role is not None:
                conn.execute("UPDATE actors SET role = ? WHERE name = ?", (role, name))


def remove_actor(db: str, name: str) -> None:
    """Delete the actor ROW (config: email/role). The ledger is untouched —
    past events keep their actor string forever; deletion only means
    'no live config for this identity'."""
    with connect(db) as conn:
        cur = conn.execute("DELETE FROM actors WHERE name = ?", (name,))
        if cur.rowcount == 0:
            raise TrackerError(f"actor {name!r} not found")


def list_actors(db: str) -> list:
    with connect(db) as conn:
        return [dict(r) for r in conn.execute("SELECT * FROM actors ORDER BY name").fetchall()]


def tickets_in_states(db: str, states: list) -> list:
    """Tickets currently in any of `states`, each annotated with the timestamp
    it entered that state (state_since) — the raw material for gate reminders."""
    if not states:
        return []
    marks = ",".join("?" for _ in states)
    with connect(db) as conn:
        rows = conn.execute(
            f"SELECT * FROM tickets WHERE state IN ({marks}) ORDER BY id", states
        ).fetchall()
        out = []
        for r in rows:
            ev = conn.execute(
                "SELECT ts FROM events WHERE ticket_id = ? AND kind = 'transition' AND to_state = ?"
                " ORDER BY id DESC LIMIT 1", (r["id"], r["state"]),
            ).fetchone()
            out.append({**dict(r), "display_id": f"T-{r['id']:04d}",
                        "state_since": ev["ts"] if ev else r["created_at"]})
        return out


def last_system_note(db: str, ticket_id: int, prefix: str) -> str:
    """Timestamp of the most recent system comment starting with `prefix`
    (the notification watermark), or '' if never."""
    with connect(db) as conn:
        row = conn.execute(
            "SELECT ts FROM events WHERE ticket_id = ? AND kind = 'comment' AND actor_kind = 'system'"
            " AND value LIKE ? ORDER BY id DESC LIMIT 1",
            (ticket_id, prefix + "%"),
        ).fetchone()
    return row["ts"] if row else ""


def bindings_map(db: str) -> dict:
    """{ticket_id: {key: current_value}} folded from every binding event in
    one scan — latest wins, same semantics as get_ticket's per-ticket fold.
    Board/people pages need bindings for many tickets at once; per-ticket
    event scans would multiply queries for zero semantic gain."""
    out = {}
    with connect(db) as conn:
        rows = conn.execute(
            "SELECT ticket_id, key, value FROM events WHERE kind = 'binding' ORDER BY id"
        ).fetchall()
    for r in rows:
        out.setdefault(r["ticket_id"], {})[r["key"]] = r["value"]
    return out


def get_ticket(db: str, ticket_id: int) -> dict:
    with connect(db) as conn:
        row = _ticket_row(conn, ticket_id)
        events = conn.execute(
            "SELECT * FROM events WHERE ticket_id = ? ORDER BY id", (ticket_id,)
        ).fetchall()
    bindings = {}
    for e in events:
        if e["kind"] == "binding":
            bindings[e["key"]] = e["value"]
    return {
        **dict(row),
        "display_id": f"T-{row['id']:04d}",
        "bindings": bindings,
        "events": [dict(e) for e in events],
    }


def list_tickets(db: str, state=None, type=None) -> list:
    sql, args = "SELECT * FROM tickets", []
    conds = []
    if state:
        conds.append("state = ?"); args.append(state)
    if type:
        conds.append("type = ?"); args.append(type)
    if conds:
        sql += " WHERE " + " AND ".join(conds)
    sql += " ORDER BY id DESC"
    with connect(db) as conn:
        rows = conn.execute(sql, args).fetchall()
    return [{**dict(r), "display_id": f"T-{r['id']:04d}"} for r in rows]


def ball_map() -> dict:
    """Static part of ball ownership: which states mean 'a human gate waits'.
    Value 'reporter' = the ticket reporter holds the ball; 'approvers' = all
    actors with role approver. Machine states (implementing/reviewing/...) are
    absent on purpose: agents poll by state directly, they don't need resolution."""
    return {"awaiting-acceptance": "reporter", "awaiting-approval": "approvers"}


def tickets_waiting_on(db: str, actor: str) -> list:
    """Tickets whose ball is in `actor`'s court right now:
    - awaiting-acceptance and actor is the reporter
    - awaiting-approval and actor has role approver
    - bounced back to 'new' for more info (latest transition target is new)
      and actor is the reporter
    Agents never appear here — their ball IS the state filter."""
    out = []
    with connect(db) as conn:
        rows = conn.execute("SELECT * FROM tickets WHERE state IN ('awaiting-acceptance', 'awaiting-approval', 'new')").fetchall()
        role_row = conn.execute("SELECT role FROM actors WHERE name = ?", (actor,)).fetchone()
        is_approver = bool(role_row and role_row["role"] == "approver")
        for r in rows:
            mine = False
            if r["state"] == "awaiting-acceptance" and r["reporter"] == actor:
                mine = True
            elif r["state"] == "awaiting-approval" and is_approver:
                mine = True
            elif r["state"] == "new" and r["reporter"] == actor:
                # fresh intake is nobody's 'ball' for the reporter — but a bounce-back is:
                last = conn.execute(
                    "SELECT to_state FROM events WHERE ticket_id = ? AND kind = 'transition' ORDER BY id DESC LIMIT 1",
                    (r["id"],)).fetchone()
                if last and last["to_state"] == "new":
                    mine = True
            if mine:
                out.append({**dict(r), "display_id": f"T-{r['id']:04d}"})
    return out


# ---------- workflow as data ----------
# Single source of truth: workflow.example.toml next to this file IS the
# default machine — there is no hardcoded copy to drift away from it.
# Resolution order at init_db: $TRACKER_WORKFLOW → <db_dir>/workflow.toml
# → the bundled example. States are cheap strings; reshaping the machine
# never migrates the ledger, it only governs what happens next.

def load_workflow_file(path: str) -> tuple:
    """Load a workflow TOML (see workflow.example.toml). Returns
    (states, edges, terminal). Fail fast on any structural violation —
    a broken workflow definition must never reach production traffic."""
    import tomllib
    with open(path, "rb") as f:
        data = tomllib.load(f)
    edges = {k: set(v) for k, v in data.get("edges", {}).items()}
    terminal = set(data.get("terminal", []))
    return validate_workflow(edges, terminal)


def validate_workflow(edges: dict, terminal: set) -> tuple:
    states = set(terminal) | {"blocked", "cancelled"}
    for frm, tos in edges.items():
        states.add(frm)
        states.update(tos)
        bad = tos & {"blocked", "cancelled"}
        if bad:
            raise TrackerError(f"side states {sorted(bad)} must not be explicit edges — they are implied from anywhere")
    if "new" not in states:
        raise TrackerError("workflow must contain a 'new' state — tickets are born there")
    for s in terminal - {"cancelled"}:
        if edges.get(s):
            raise TrackerError(f"terminal state {s!r} must not have outgoing edges")
    for frm in edges:
        if frm not in terminal and not edges[frm]:
            raise TrackerError(f"state {frm!r} is a dead end: no outgoing edges, not terminal")
    # reachability from 'new' through edges (side states excluded — they lead nowhere new)
    reachable, frontier = {"new"}, ["new"]
    while frontier:
        nxt = []
        for s in frontier:
            for t in edges.get(s, set()):
                if t not in reachable:
                    reachable.add(t)
                    nxt.append(t)
        frontier = nxt
    unreachable = (states - {"blocked", "cancelled"}) - reachable
    if unreachable:
        raise TrackerError(f"states unreachable from 'new': {sorted(unreachable)}")
    return sorted(states), edges, terminal


def use_workflow(states, edges, terminal) -> None:
    """Replace the process-level state machine. The ledger never references
    the machine — events are cheap strings — so reshaping the workflow never
    touches history; it only governs what happens NEXT."""
    global STATES, EDGES, TERMINAL
    STATES, EDGES, TERMINAL = states, edges, terminal


_EXAMPLE_WORKFLOW = os.path.join(os.path.dirname(os.path.abspath(__file__)), "workflow.example.toml")
STATES, EDGES, TERMINAL = load_workflow_file(_EXAMPLE_WORKFLOW)


# ---------- bearer tokens: verified identity at the shell ----------
# A token is shown once at creation; the db holds only its sha256.
# Several tokens per actor (one per device/bot) — revoke the lost one,
# the others keep working. Revocation never rewrites the ledger: past
# events stay attributed to the actor, the token just stops opening doors.

def create_token(db: str, actor: str, actor_kind: str = "human", label: str = "") -> str:
    """Mint a bearer token bound to `actor`. Returns the plaintext token —
    the ONLY time it is ever visible. Store it or lose it."""
    import hashlib
    import secrets
    if not actor.strip():
        raise TrackerError("actor is required")
    if actor_kind not in ("human", "agent"):
        raise TrackerError(f"actor_kind must be human/agent, got {actor_kind!r}")
    token = "ttk_" + secrets.token_hex(20)
    with connect(db) as conn:
        # minting a token IS the birth certificate of an identity — register
        # the actor right here instead of waiting for their first event
        conn.execute(
            "INSERT OR IGNORE INTO actors (name, kind, first_seen) VALUES (?, ?, ?)",
            (actor.strip(), actor_kind, now_iso()),
        )
        conn.execute(
            "INSERT INTO tokens (prefix, token_hash, actor, actor_kind, label, created_at)"
            " VALUES (?,?,?,?,?,?)",
            (token[:12], hashlib.sha256(token.encode()).hexdigest(),
             actor.strip(), actor_kind, label, now_iso()),
        )
    return token


def canonical_token(token: str):
    """The canonical `ttk_<40 hex>` shape extracted from a paste, or None.
    Single source for both verification and anything that stores/re-serves
    the token (cookie) — the raw paste must never be persisted as-is."""
    import re
    m = re.search(r"ttk_[0-9a-f]{40}", token or "")
    return m.group(0) if m else None


def verify_token(db: str, token: str):
    """(actor, actor_kind) for a live token, else None. Constant-shape
    lookup: unknown, revoked and malformed tokens are indistinguishable.

    Forgiving at the door: tokens travel through markdown docs, chat apps
    and rendered HTML before being pasted back — they pick up backticks,
    zero-width spaces, full-width whitespace, surrounding prose. Anything
    byte-exact is user-hostile here, so we extract the canonical shape
    from whatever arrived instead of demanding it byte-for-byte."""
    import hashlib
    canon = canonical_token(token)
    if canon is None:
        return None
    h = hashlib.sha256(canon.encode()).hexdigest()
    with connect(db) as conn:
        row = conn.execute(
            "SELECT actor, actor_kind FROM tokens WHERE token_hash = ? AND revoked_at = ''",
            (h,),
        ).fetchone()
    return (row["actor"], row["actor_kind"]) if row else None


def list_tokens(db: str) -> list:
    with connect(db) as conn:
        return [dict(r) for r in conn.execute(
            "SELECT id, prefix, actor, actor_kind, label, created_at, revoked_at"
            " FROM tokens ORDER BY id").fetchall()]


def revoke_token(db: str, token_id: int) -> None:
    with connect(db) as conn:
        cur = conn.execute(
            "UPDATE tokens SET revoked_at = ? WHERE id = ? AND revoked_at = ''",
            (now_iso(), token_id),
        )
        if cur.rowcount == 0:
            raise TrackerError(f"token {token_id} not found or already revoked")


def recent_activity(db: str, minutes: int = 15) -> dict:
    """{ticket_id: (actor_kind, ts)} for tickets whose latest event is younger
    than `minutes` — the raw material for the wallboard's pulse LEDs."""
    with connect(db) as conn:
        rows = conn.execute(
            "SELECT e.ticket_id, e.actor_kind, e.ts FROM events e"
            " JOIN (SELECT ticket_id, MAX(id) AS mid FROM events GROUP BY ticket_id) m"
            " ON e.ticket_id = m.ticket_id AND e.id = m.mid"
        ).fetchall()
    cutoff = time.time() - minutes * 60
    now = time.time()
    out = {}
    for r in rows:
        try:
            ts = time.mktime(time.strptime(r["ts"][:19], "%Y-%m-%dT%H:%M:%S"))
        except ValueError:
            continue
        if ts >= cutoff:
            out[r["ticket_id"]] = (r["actor_kind"], r["ts"], int(now - ts))
    return out


def recently_closed(db: str, days: int = 7) -> list:
    """Tickets closed within `days`, newest closure first — the board's Done
    column. Closure time is derived from the ledger (latest transition into
    closed), never stored."""
    rows = tickets_in_states(db, ["closed"])
    cutoff = time.time() - days * 86400
    out = []
    for r in rows:
        try:
            ts = time.mktime(time.strptime(r["state_since"][:19], "%Y-%m-%dT%H:%M:%S"))
        except ValueError:
            continue
        if ts >= cutoff:
            out.append(r)
    out.sort(key=lambda r: r["state_since"], reverse=True)
    return out


def main():
    """Token administration is a CLI, not a web UI: minting a key is an
    operator act performed on the host, not a self-service feature."""
    import argparse
    p = argparse.ArgumentParser(prog="tracker", description="tiny-tracker operator CLI")
    p.add_argument("--db", default=os.environ.get("TRACKER_DB", os.path.expanduser("~/.tiny-tracker/tracker.db")))
    sub = p.add_subparsers(dest="cmd", required=True)
    c = sub.add_parser("token-create", help="mint a token (shown once)")
    c.add_argument("--actor", required=True)
    c.add_argument("--kind", default="human", choices=["human", "agent"])
    c.add_argument("--label", default="")
    sub.add_parser("token-list")
    r = sub.add_parser("token-revoke")
    r.add_argument("id", type=int)
    a = sub.add_parser("actor-set", help="create/update actor config (email, role)")
    a.add_argument("--name", required=True)
    a.add_argument("--email", default=None)
    a.add_argument("--role", default=None, choices=["member", "approver"])
    a.add_argument("--kind", default=None, choices=["human", "agent"], help="issuance only; immutable after")
    sub.add_parser("actor-list")
    d = sub.add_parser("actor-remove", help="delete actor config row (ledger untouched)")
    d.add_argument("name")
    args = p.parse_args()
    init_db(args.db)
    if args.cmd == "token-create":
        token = create_token(args.db, args.actor, args.kind, args.label)
        print(f"token for {args.actor} ({args.kind}) — shown once, store it now:\n{token}")
    elif args.cmd == "token-list":
        for t in list_tokens(args.db):
            flag = "REVOKED" if t["revoked_at"] else "live   "
            print(f'{t["id"]:>3} {flag} {t["prefix"]}…  {t["actor"]:<20} {t["actor_kind"]:<6} {t["label"]}  (created {t["created_at"][:10]})')
    elif args.cmd == "token-revoke":
        try:
            revoke_token(args.db, args.id)
            print(f"token {args.id} revoked")
        except TrackerError as e:
            print(f"error: {e}")
    elif args.cmd == "actor-set":
        set_actor(args.db, args.name, email=args.email, role=args.role, kind=args.kind)
        print(f"actor {args.name} updated")
    elif args.cmd == "actor-list":
        for a in list_actors(args.db):
            print(f'{a["name"]:<16} {a["kind"]:<6} {a["role"]:<9} {a["email"] or "-"}')
    elif args.cmd == "actor-remove":
        try:
            remove_actor(args.db, args.name)
            print(f"actor {args.name} removed (ledger events keep the name forever)")
        except TrackerError as e:
            print(f"error: {e}")


if __name__ == "__main__":
    main()
