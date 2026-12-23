"""tiny-tracker HTTP app: JSON API + minimal server-rendered UI.

Single write path: every mutation goes through tracker.py's event functions.
The API is the product — the HTML UI is a thin observer over it, so agents
and humans share exactly the same capabilities.
"""

import html

import markdown as mdlib
import json
import os

import tracker
import topology
from starlette.applications import Starlette
from starlette.responses import JSONResponse, HTMLResponse, RedirectResponse, Response
from starlette.routing import Route

DB_PATH = os.environ.get("TRACKER_DB", os.path.expanduser("~/.tiny-tracker/tracker.db"))

ACTOR_KINDS = ("human", "agent", "system")


def err(msg, status=400):
    return JSONResponse({"error": msg}, status_code=status)


async def api_create_ticket(request):
    try:
        d = await request.json()
    except Exception:
        return err("invalid json")
    try:
        # reporter defaults to the verified creator but stays a free field:
        # filing a bug on behalf of a colleague is legitimate and meaningful
        tid = tracker.create_ticket(
            DB_PATH, type=d.get("type", ""), title=d.get("title", ""),
            reporter=d.get("reporter", "") or request.state.actor,
            priority=d.get("priority", "P1"),
            system=d.get("system", ""), environment=d.get("environment", ""),
            body=d.get("body", ""), repro=d.get("repro", ""),
            actor=request.state.actor, actor_kind=request.state.actor_kind,
        )
    except tracker.TrackerError as e:
        return err(str(e))
    return JSONResponse({"id": tid, "display_id": f"T-{tid:04d}"}, status_code=201)


async def api_list_tickets(request):
    state = request.query_params.get("state") or None
    type_ = request.query_params.get("type") or None
    tickets = tracker.list_tickets(DB_PATH, state=state, type=type_)
    specs = [parse_bind_spec(x) for x in request.query_params.getlist("bind") if x.strip()]
    if specs:
        bmap = tracker.bindings_map(DB_PATH)
        tickets = [t for t in tickets
                   if all(bind_match(bmap.get(t["id"]) or {}, k, v) for k, v in specs if k)]
    return JSONResponse({"tickets": tickets})


async def api_get_ticket(request):
    tid = int(request.path_params["ticket_id"])
    try:
        return JSONResponse(tracker.get_ticket(DB_PATH, tid))
    except tracker.TrackerError as e:
        return err(str(e), 404)


async def api_transition(request):
    tid = int(request.path_params["ticket_id"])
    d = await request.json()
    try:
        tracker.transition(DB_PATH, tid, d.get("to_state", ""),
                           actor=request.state.actor, actor_kind=request.state.actor_kind,
                           note=d.get("note", ""))
    except tracker.TrackerError as e:
        return err(str(e))
    return JSONResponse({"ok": True})


async def api_comment(request):
    tid = int(request.path_params["ticket_id"])
    d = await request.json()
    try:
        tracker.comment(DB_PATH, tid, d.get("text", ""),
                        actor=request.state.actor, actor_kind=request.state.actor_kind)
    except tracker.TrackerError as e:
        return err(str(e))
    return JSONResponse({"ok": True})


async def api_bind(request):
    tid = int(request.path_params["ticket_id"])
    d = await request.json()
    try:
        tracker.bind(DB_PATH, tid, d.get("key", ""), d.get("value", ""),
                     actor=request.state.actor, actor_kind=request.state.actor_kind)
    except tracker.TrackerError as e:
        return err(str(e))
    return JSONResponse({"ok": True})


async def api_upload_attachment(request):
    """Raw-bytes upload: the body IS the file, filename in query params.
    Multipart is the wrong shape for paste-upload (the client already holds
    raw bytes), so this endpoint sidesteps it — python-multipart is only
    needed for the plain HTML forms."""
    tid = int(request.path_params["ticket_id"])
    data = await request.body()
    mime = request.headers.get("content-type", "application/octet-stream").split(";")[0]
    name = request.query_params.get("name", "file")
    try:
        out = tracker.attach(DB_PATH, tid, name, data, mime,
                             actor=request.state.actor, actor_kind=request.state.actor_kind)
    except tracker.TrackerError as e:
        return err(str(e))
    return JSONResponse(out, status_code=201)


async def api_get_attachment(request):
    stored = request.path_params["stored"]
    if "/" in stored or ".." in stored:
        return err("bad name", 400)
    base = os.path.join(os.path.dirname(os.path.abspath(DB_PATH)), "attachments")
    path = os.path.join(base, stored)
    if not os.path.isfile(path):
        return err("not found", 404)
    ext = os.path.splitext(stored)[1].lower()
    mime = {".png": "image/png", ".jpg": "image/jpeg", ".jpeg": "image/jpeg",
            ".gif": "image/gif", ".webp": "image/webp"}.get(ext, "application/octet-stream")
    return Response(open(path, "rb").read(), media_type=mime)


async def api_ball(request):
    """'What waits on me' — the query every human dashboard and every poll
    loop actually wants. Agents don't need it: their ball is a state filter."""
    # the ball query is always about the verified caller — you cannot
    # peek at someone else's court through a parameter
    actor = request.state.actor
    return JSONResponse({"actor": actor, "tickets": tracker.tickets_waiting_on(DB_PATH, actor)})


async def api_meta(request):
    """Machine-readable capabilities: states, edges, binding conventions.
    Agents read this instead of guessing the workflow."""
    return JSONResponse({"states": tracker.STATES, "edges": {k: sorted(v) for k, v in tracker.EDGES.items()},
                         "actor_kinds": ACTOR_KINDS, "terminal": sorted(tracker.TERMINAL),
                         "ball_gates": tracker.ball_map()})


async def serve_static(request):
    path = os.path.join(os.path.dirname(os.path.abspath(__file__)), "static", request.path_params["path"])
    if not os.path.isfile(path) or ".." in request.path_params["path"]:
        return err("not found", 404)
    mime = "text/javascript" if path.endswith(".js") else "text/css" if path.endswith(".css") else "application/octet-stream"
    return Response(open(path, "rb").read(), media_type=mime)


# ---------- minimal server-rendered UI (jinja2 templates, logic stays here) ----------

from starlette.templating import Jinja2Templates

templates = Jinja2Templates(directory=os.path.join(os.path.dirname(os.path.abspath(__file__)), "templates"))

STATE_GROUPS = [
    ("Intake", ["new", "triaged", "spec-draft", "spec-signed", "planned"]),
    ("In flight", ["implementing", "reviewing", "testing", "deploying-test"]),
    ("Human gates", ["awaiting-acceptance", "proposing", "awaiting-approval"]),
    ("Shipping", ["merged", "releasing", "live"]),
    ("Done", ["closed", "rolled-back"]),
    ("Parked", ["blocked", "cancelled"]),
]

BOARD_COLS = [
    ("Intake", ["new", "triaged", "spec-draft", "spec-signed", "planned"], "acc-intake"),
    ("In flight", ["implementing", "reviewing", "testing", "deploying-test"], "acc-flight"),
    ("Human gates", ["awaiting-acceptance", "proposing", "awaiting-approval"], "acc-gates"),
    ("Shipping", ["merged", "releasing", "live"], "acc-ship"),
    ("Parked", ["blocked"], "acc-park"),
]

DONE_DAYS = 7  # closure is emotionally valuable but only when fresh


def esc(s):
    return html.escape(str(s or ""))


def render_comment(text: str) -> str:
    """Comments are authored mostly by agents, who are native markdown writers
    — give them a canvas worth writing on. Raw HTML is escaped FIRST and
    markdown-rendered second, so injection is impossible by construction
    regardless of what the markdown library passes through. Tradeoff: no
    inline HTML in comments, which comments never needed anyway."""
    escaped = html.escape(str(text or ""), quote=False)
    # fenced_code + tables are the bread and butter of agent evidence —
    # without the extensions python-markdown silently flattens them.
    rendered = mdlib.markdown(escaped, extensions=["fenced_code", "tables", "sane_lists"])
    return f'<div class="cmt">{rendered}</div>'


def render(request, name, status=200, **ctx):
    ctx.setdefault("chrome", True)
    if ctx["chrome"]:
        allt = tracker.list_tickets(DB_PATH)
        ctx.setdefault("side_stats", {
            "open": sum(1 for t in allt if t["state"] not in ("closed", "cancelled")),
            "inflight": sum(1 for t in allt if t["state"] in ("implementing", "reviewing", "testing", "deploying-test")),
            "gates": sum(1 for t in allt if t["state"] in ("awaiting-acceptance", "proposing", "awaiting-approval")),
            "done": len(tracker.recently_closed(DB_PATH, days=DONE_DAYS)),
        })
    return templates.TemplateResponse(request, name, ctx, status_code=status)


async def ui_board(request):
    tickets = [t for t in tracker.list_tickets(DB_PATH) if t["state"] not in ("closed", "cancelled")]
    done = tracker.recently_closed(DB_PATH, days=DONE_DAYS)
    fresh = tracker.recent_activity(DB_PATH, minutes=60)
    bmap = tracker.bindings_map(DB_PATH)
    for t in tickets:
        # cards render every binding generically — the key space is open by
        # design, so the UI must not pick favourites. long values (hashes)
        # are shortened for the card, full text one click away on the ticket.
        t["binding_chips"] = [
            {"key": k, "value": v if len(v) <= 14 else v[:12] + "…"}
            for k, v in (bmap.get(t["id"]) or {}).items()
        ]
    columns = []
    for label, states, accent in BOARD_COLS:
        col = [t for t in tickets if t["state"] in states]
        cards = []
        for t in col:
            card = dict(t)
            card["led_class"] = card["led_title"] = ""
            if t["id"] in fresh:
                kind, ts, age = fresh[t["id"]]
                # hot (<15min): pulsing at full brightness; warm (15-60min): steady dim glow
                card["led_class"] = "led" + (" agent" if kind == "agent" else "") + (" warm" if age >= 900 else "")
                card["led_title"] = f'last activity {ts[:16].replace("T", " ")} by {kind}'
            cards.append(card)
        classes = accent
        if accent == "acc-gates" and col:
            classes += " hot"
        if col:
            classes += " nonempty"
        columns.append({"label": label, "classes": classes, "cards": cards})
    # hidden = cancelled + closed too old for the Done window
    allt = tracker.list_tickets(DB_PATH)
    hidden = sum(1 for t in allt if t["state"] == "cancelled") + \
             sum(1 for t in allt if t["state"] == "closed") - len(done)
    return render(request, "board.html", active="board", columns=columns, done=done, hidden=hidden)



async def ui_topology(request):
    tickets = tracker.list_tickets(DB_PATH)
    by_state = {}
    for t in tickets:
        if t["state"] not in tracker.TERMINAL:
            by_state.setdefault(t["state"], []).append(
                {"id": t["id"], "display_id": t["display_id"], "type": t["type"], "title": t["title"]})
    lay = topology.layout(tracker.STATES, tracker.EDGES, tracker.TERMINAL, by_state)
    gates = set(tracker.ball_map())
    fresh = tracker.recent_activity(DB_PATH, minutes=60)
    # a state glows if anything inside it stirred recently — same semantics as board LEDs
    state_led = {}
    for t in tickets:
        if t["id"] in fresh and t["state"] not in tracker.TERMINAL:
            kind, ts, age = fresh[t["id"]]
            cur = state_led.get(t["state"])
            if cur is None or age < cur[1]:
                state_led[t["state"]] = (kind, age)
    for s, n in lay["nodes"].items():
        n["gate"] = s in gates
        led = state_led.get(s)
        n["led_class"] = "" if not led else "led" + (" agent" if led[0] == "agent" else "") + (" warm" if led[1] >= 900 else "")
    return render(request, "topology.html", active="topo", width=lay["width"], height=lay["height"],
                  nodes=lay["nodes"], paths=lay["paths"])


def parse_bind_spec(spec: str):
    """'key' or 'key=value' — the URL is the query interface. Values may
    contain '=' (split once). Returns (key, value-or-None)."""
    key, sep, value = spec.partition("=")
    return key.strip(), (value.strip() if sep else None)


def bind_match(kvs: dict, key: str, value) -> bool:
    if key not in kvs:
        return False
    return value is None or kvs[key] == value


async def ui_index(request):
    tickets = tracker.list_tickets(DB_PATH)
    bmap = tracker.bindings_map(DB_PATH)
    specs = [(k, v) for k, v in (parse_bind_spec(x) for x in request.query_params.getlist("bind")) if k]
    active = [{"key": k, "value": v} for k, v in specs]
    if specs:
        tickets = [t for t in tickets
                   if all(bind_match(bmap.get(t["id"]) or {}, k, v) for k, v in specs)]
    for t in tickets:
        t["binding_chips"] = [
            {"key": k, "value": v if len(v) <= 14 else v[:12] + "…"}
            for k, v in (bmap.get(t["id"]) or {}).items()
        ]
    by_state = {}
    for t in tickets:
        by_state.setdefault(t["state"], []).append(t)
    groups = []
    for label, states in STATE_GROUPS:
        group = [t for s in states for t in by_state.get(s, [])]
        if group:
            groups.append({"label": label, "tickets": group})
    return render(request, "index.html", active="list", groups=groups, bind_filters=active)


async def ui_new(request):
    return render(request, "new.html", active="new", actor=request.state.actor)


async def ui_actors(request):
    actors = tracker.list_actors(DB_PATH)
    # holdings: any binding whose value names this actor means they hold that
    # ticket under that key (assignee, reviewer, notify... — the key space is
    # open, so scan them all rather than hard-coding a list). ball waits are
    # the state-machine-derived counterpart: no binding involved at all.
    bmap = tracker.bindings_map(DB_PATH)
    open_tickets = [t for t in tracker.list_tickets(DB_PATH) if t["state"] not in ("closed", "cancelled")]
    tindex = {t["id"]: t for t in open_tickets}
    for a in actors:
        holds = []
        for tid, kvs in bmap.items():
            t = tindex.get(tid)
            if not t:
                continue
            for k, v in kvs.items():
                if v == a["name"]:
                    holds.append({"key": k, "key_value": v, "id": tid, "display_id": t["display_id"], "title": t["title"], "state": t["state"]})
        a["holds"] = holds
        # actors unknown to the hub (a typo'd binding value) are invisible here
        # by construction — they have no row. surfacing them is the overview's job.
        a["ball"] = tracker.tickets_waiting_on(DB_PATH, a["name"])
    # visibility is not management: everyone can see how many live keys each
    # actor holds (prefix/label/age — the hash is all we store, so the secret
    # itself is undisplayable by construction). Minting/revoking stays in the
    # operator CLI.
    toks = {}
    for t in tracker.list_tokens(DB_PATH):
        toks.setdefault(t["actor"], []).append(t)
    return render(request, "actors.html", active="actors", actors=actors, tokens=toks)


def render_attachment(e):
    p = json.loads(e["payload"])
    url = f'/api/attachments/{esc(p["stored"])}'
    name = esc(p.get("filename", "file"))
    if str(p.get("mime", "")).startswith("image/"):
        return f'<a href="{url}" target="_blank"><img src="{url}" class="att-img"></a><div class="meta">{name}</div>'
    return f'<a href="{url}">{name}</a>'


EVT_RENDER = {
    "create": lambda e: "created this ticket",
    "transition": lambda e: f'{esc(e["from_state"])} → <b>{esc(e["to_state"])}</b>' + (f' — {esc(e["value"])}' if e["value"] else ""),
    "comment": lambda e: render_comment(e["value"]),
    "binding": lambda e: f'bound <code>{esc(e["key"])}</code> = <code>{esc(e["value"])}</code>',
    "attachment": render_attachment,
}


async def ui_ticket(request):
    tid = int(request.path_params["ticket_id"])
    try:
        t = tracker.get_ticket(DB_PATH, tid)
    except tracker.TrackerError as e:
        return render(request, "error.html", status=404, message=str(e), back="")
    binding_chips = []
    for k, v in (t["bindings"] or {}).items():
        binding_chips.append({"key": k, "value": v, "url": v if v.startswith("http") else ""})
    # transition shortcuts: forward motion first, then parking/terminal;
    # out-of-block target is computed server-side in transition
    cur = t["state"]
    nxts = sorted(tracker.EDGES.get(cur, set()) | ({"blocked", "cancelled"} if cur not in tracker.TERMINAL and cur != "blocked" else set()))
    if cur == "blocked":
        nxts = []
    moves = []
    if nxts and cur not in tracker.TERMINAL:
        forward = sorted(n for n in nxts if n not in ("blocked", "cancelled"))
        for n in forward + [n for n in ("blocked", "cancelled") if n in nxts]:
            moves.append({"state": n, "terminal": n == "cancelled"})
    events = [dict(e, html=EVT_RENDER[e["kind"]](e)) for e in reversed(t["events"])]
    return render(request, "ticket.html", active="", t=t, terminal=t["state"] in tracker.TERMINAL,
                  binding_chips=binding_chips, moves=moves, events=events)


async def ui_move(request):
    tid = int(request.path_params["ticket_id"])
    form = await request.form()
    try:
        tracker.transition(DB_PATH, tid, form.get("to_state", ""),
                           actor=request.state.actor, actor_kind=request.state.actor_kind)
    except tracker.TrackerError as e:
        return render(request, "error.html", status=400, message=str(e), back=f"/t/{tid}")
    return RedirectResponse(f"/t/{tid}", status_code=303)


async def ui_bind(request):
    tid = int(request.path_params["ticket_id"])
    form = await request.form()
    try:
        tracker.bind(DB_PATH, tid, form.get("key", ""), form.get("value", ""),
                     actor=request.state.actor, actor_kind=request.state.actor_kind)
    except tracker.TrackerError as e:
        return render(request, "error.html", status=400, message=str(e), back=f"/t/{tid}")
    return RedirectResponse(f"/t/{tid}", status_code=303)


async def ui_comment_post(request):
    tid = int(request.path_params["ticket_id"])
    form = await request.form()
    try:
        tracker.comment(DB_PATH, tid, form.get("text", ""),
                        actor=request.state.actor, actor_kind=request.state.actor_kind)
    except tracker.TrackerError as e:
        return render(request, "error.html", status=400, message=str(e), back=f"/t/{tid}")
    return RedirectResponse(f"/t/{tid}", status_code=303)


async def ui_enter(request):
    if request.method == "POST":
        form = await request.form()
        token = form.get("token", "").strip()
        canon = tracker.canonical_token(token)
        if canon and tracker.verify_token(DB_PATH, canon):
            resp = RedirectResponse("/", status_code=303)
            # httponly: no JS access needed, forms carry it; samesite=lax
            # blocks cross-site POSTs from smuggling the capability.
            # cookie carries the canonical shape — the raw paste may hold
            # prose/unicode that cookies physically cannot encode
            resp.set_cookie("tt_token", canon, max_age=90 * 86400, httponly=True, samesite="lax")
            return resp
        return render(request, "enter.html", status=403, error="unknown or revoked token", chrome=False)
    return render(request, "enter.html", error="", chrome=False)


app = Starlette(routes=[
    Route("/enter", ui_enter, methods=["GET", "POST"]),
    Route("/", ui_index),
    Route("/board", ui_board),
    Route("/topology", ui_topology),
    Route("/actors", ui_actors),
    Route("/new", ui_new),
    Route("/t/{ticket_id:int}", ui_ticket),
    Route("/t/{ticket_id:int}/move", ui_move, methods=["POST"]),
    Route("/t/{ticket_id:int}/comment", ui_comment_post, methods=["POST"]),
    Route("/t/{ticket_id:int}/bind", ui_bind, methods=["POST"]),
    Route("/api/tickets/{ticket_id:int}/attachments", api_upload_attachment, methods=["POST"]),
    Route("/api/attachments/{stored:str}", api_get_attachment),
    Route("/static/{path:str}", serve_static),
    Route("/api/meta", api_meta),
    Route("/api/ball", api_ball),
    Route("/api/tickets", api_list_tickets),
    Route("/api/tickets", api_create_ticket, methods=["POST"]),
    Route("/api/tickets/{ticket_id:int}", api_get_ticket),
    Route("/api/tickets/{ticket_id:int}/transition", api_transition, methods=["POST"]),
    Route("/api/tickets/{ticket_id:int}/comment", api_comment, methods=["POST"]),
    Route("/api/tickets/{ticket_id:int}/binding", api_bind, methods=["POST"]),
])


async def _token_gate(request, call_next):
    """Every request carries verified identity or it does not pass.
    Token arrives as Bearer header (agents/curl) or tt_token cookie (browsers).
    /enter and /static are the only open doors — you cannot even READ
    without a token: the board leaks project state like any internal tool."""
    path = request.url.path
    token = ""
    auth = request.headers.get("authorization", "")
    if auth.startswith("Bearer "):
        token = auth[7:].strip()
    if not token:
        token = request.cookies.get("tt_token", "")
    who = tracker.verify_token(DB_PATH, token) if token else None
    if who is None:
        if path == "/enter" or path.startswith("/static/"):
            return await call_next(request)
        if path.startswith("/api/"):
            return err("unauthorized — present a bearer token (see operator CLI token-create)", 401)
        return RedirectResponse("/enter", status_code=303)
    request.state.actor, request.state.actor_kind = who
    return await call_next(request)


from starlette.middleware.base import BaseHTTPMiddleware
app.add_middleware(BaseHTTPMiddleware, dispatch=_token_gate)


def main():
    import uvicorn
    tracker.init_db(DB_PATH)  # also resolves + activates the workflow
    port = int(os.environ.get("TRACKER_PORT", "8901"))
    host = os.environ.get("TRACKER_HOST", "127.0.0.1")
    print(f"tiny-tracker on http://{host}:{port}  (db: {DB_PATH})")
    uvicorn.run(app, host=host, port=port)


if __name__ == "__main__":
    main()
