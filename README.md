# tiny-tracker

A ledger-first ticket hub for teams where humans and agents ship together.

Most issue trackers assume every actor is a human clicking a web UI. That
assumption breaks the moment agents join the workforce: they need an API as a
first-class citizen, the system needs to know *who is a machine*, and everyone
needs to agree on *which version of things* was reviewed, tested, and approved.

tiny-tracker is built around three convictions:

1. **Events are the truth, ticket state is a cache.** Every mutation is an
   append-only event (transition, comment, binding, attachment). The timeline is not a
   view — it *is* the data. Retrospection ("what went wrong, who did what,
   how often are we reworking") is a query, not an archaeology dig.
2. **The state machine is explicit and enforced.** Tickets move along
   enumerated edges only — including the human gates (`awaiting-acceptance`,
   `awaiting-approval`, `releasing`) as first-class states. Automation can be
   tuned per-edge later without touching the data model.
3. **Agents and humans share one write path.** The JSON API is the product;
   the web UI is a thin observer over it. Anything a human can click, an agent
   can call — nothing is UI-only, nothing is API-only.

## What it is not (yet)

v0.1 is a single-team, trusted-network prototype: no auth, no multi-tenancy.
Those are roadmap decisions, not accidents. High-risk workflow policy
(payments/credentials/prod-data always human-gated) is a *workflow* concern —
the schema already makes every gate representable.

## Quickstart

```bash
go build -o tiny-tracker .        # one static binary, templates + static/ embedded
./tiny-tracker                    # serve http://127.0.0.1:8901

# every request needs a token — mint the first one on the host (shown once):
./tiny-tracker token-create --actor alice --kind human --label laptop
```

`./tiny-tracker` with no arguments serves; the operator CLI is folded into the
same binary (`token-create`, `token-list`, `token-revoke`, `actor-set`,
`actor-list`, `actor-remove`, `notify-gates`, `serve`). `tiny-tracker help`
lists them.

The web UI covers intake and human gates. Everything is also API — identity
comes from your bearer token, never from request fields:

```bash
AUTH="Authorization: Bearer ttk_..."

# file a ticket (reporter is a free field — filing for a colleague is legitimate)
curl -X POST localhost:8901/api/tickets -H "$AUTH" -H 'Content-Type: application/json' -d '{
  "type": "bug", "title": "login button unresponsive", "reporter": "alice",
  "body": "clicking login does nothing, no console error",
  "repro": "1. open /customers  2. click login  3. nothing"}'

# move it through the pipeline (state machine enforced)
curl -X POST localhost:8901/api/tickets/1/transition -H "$AUTH" -H 'Content-Type: application/json' \
  -d '{"to_state": "triaged", "note": "reproduced"}'

# bind version evidence — humans and machines agree on what they're looking at
curl -X POST localhost:8901/api/tickets/1/binding -H "$AUTH" -H 'Content-Type: application/json' \
  -d '{"key": "head_sha", "value": "a1b2c3d"}'
```

Reporters can paste or drop screenshots straight into the new-ticket form or the
ticket page — images stage as thumbnails, upload after creation (or immediately on
the ticket page), and render inline in the timeline. The upload endpoint takes
raw bytes directly — multipart is the wrong shape for paste-upload.

Ticket `type` is one of `bug`, `feature`, `task`, `meeting`. `meeting` is an
open-ended thread whose page reads as a chat: the thread in the middle, the
composer pinned to the bottom (Enter sends, Shift+Enter breaks the line), and
the ticket machinery (report, move, type) folded into a `<details>` block.
The page polls itself every 3s and appends new bubbles without a reload —
still server-rendered markup, just a page fetch plus a DOM diff on the
bubble count; sending a message POSTs to the same comment API, so there is
one write path and one renderer. The type can be changed later without
losing history: `POST /api/tickets/<id>/type {"to_type": "meeting", "note":
"..."}` appends a `retype` event carrying the old and new type; the ledger
keeps both.

`GET /api/meta` returns the full state machine, legal edges, and actor kinds —
agents read it instead of guessing the workflow.

## Operating

### Running the server

```bash
TRACKER_DB=/var/lib/tiny-tracker/tracker.db ./tiny-tracker    # serves :8901
```

Everything lives in **one SQLite file** (`TRACKER_DB`, default
`~/.tiny-tracker/tracker.db`). Backup is copying that file — ideally with
`sqlite3 "$TRACKER_DB" ".backup backup.db"` on a live database. There is
nothing else to back up: no external services, no object store, no cache.

**Security posture: small trusted teams.** Every request — reads included —
carries a bearer token tied to a verified actor (sha256 at rest, shown once at
minting, revocable individually). There are no accounts, passwords or SSO:
the token IS the identity, minted by an operator CLI on the host, never
self-service. What it does not have: rate limiting, audit hardening, or any
defense-in-depth against hostile networks. Run it on a LAN, behind a VPN, or
behind a reverse proxy you trust. Do not expose it to the internet as-is.

### Customizing the workflow

The state machine is data, not code — and there is exactly one source of
truth. `workflow.example.toml` in the repo **is** the default machine, not a
sample: if no custom file exists, it is what loads. To customize, copy it to
`workflow.toml` next to your database (e.g. `~/.tiny-tracker/workflow.toml`),
edit, restart. Resolution order: `$TRACKER_WORKFLOW` → `<db_dir>/workflow.toml`
→ the bundled example.

Validation at startup is fail-fast: no dead ends, no unreachable states, no
terminal states with outgoing edges, no explicit side-state edges (`blocked`/
`cancelled` are implied from anywhere). Why a file and not a database table:
**workflows are mutable, history is not.** Events reference states as cheap
strings forever, so reshaping the machine never migrates the ledger — it only
governs what happens next. And a version-controlled file makes workflow
changes themselves auditable.

### Upgrading

Pull the code, restart the process. Schema migrations run automatically at
startup and are of two kinds:

- **additive** (new tables/columns) — applied inline, no data touched;
- **mutative** (constraint changes) — the affected table is rebuilt in place,
  every row preserved, covered by regression tests.

Downgrades are not supported: keep a backup copy of the database file before
upgrading if you want an escape hatch.

### Actors and gate reminders

Actors (humans *and* agents) self-register in the `actors` table the first
time they act, stamped with the kind they first acted as. Identities are
issued by the operator on the host (`token-create` / `actor-set`) — the
`/actors` page is visibility only, never a self-service form.

Two states are **human gates**, and tickets can wait there silently forever
unless someone is nudged. `tiny-tracker notify-gates` is the nudge: a cron
command that reads the ledger and emails the right humans —

| gate | who gets emailed |
|---|---|
| `awaiting-acceptance` | the ticket's reporter (who better to judge "is it fixed?") |
| `awaiting-approval` | everyone with role `approver` |

Agents are never emailed — their nudge channel is the API, not SMTP.

```bash
# crontab example: scan every 2 hours
0 */2 * * * cd /opt/tiny-tracker && TRACKER_DB=/var/lib/tiny-tracker/tracker.db \
  SMTP_HOST=smtp.example.com SMTP_PORT=465 SMTP_USER=bot@example.com \
  SMTP_PASS=secret SMTP_FROM=bot@example.com \
  TRACKER_BASE_URL=https://tracker.internal.example.com \
  ./tiny-tracker notify-gates
```

| env var | default | meaning |
|---|---|---|
| `SMTP_HOST` `SMTP_PORT` | — / 465 | mail server (SSL; port 587 uses STARTTLS) |
| `SMTP_USER` `SMTP_PASS` | — | SMTP credentials (pass via env, never commit) |
| `SMTP_FROM` | — | sender address |
| `TRACKER_BASE_URL` | `http://127.0.0.1:8901` | ticket links in emails |
| `NOTIFY_REMIND_HOURS` | `24` | minimum hours between two reminders for the same ticket at the same gate |

Anti-spam is not a separate mechanism: **every reminder sent is itself a
ledger event** on the ticket (`system` actor). The dedup watermark is just
reading the ledger — which also means the timeline honestly shows when the
system nagged whom.

## The state machine

```
new → triaged → spec-draft → spec-signed → planned → implementing
      |   \_______________________________________________↑
      |              fast lane: small tickets skip spec ceremony
      └→ implementing → reviewing → testing → deploying-test
        → awaiting-acceptance → proposing → awaiting-approval
        → merged → releasing → live → closed

rejection loops: reviewing/testing/awaiting-acceptance/awaiting-approval → implementing
rollback loop:   rolled-back → implementing (rollback means the work is NOT done)
side states:     blocked (must return to pre-blocked state), cancelled — from anywhere
terminal:        closed, cancelled

invariant: ceremony is compressible, gates are not — the only way into
proposing is through awaiting-acceptance, the only way into merged is
through awaiting-approval.
```

## Documentation map

- `docs/pipeline-design.md` — the full pipeline picture: flow, sha-pair discipline, review independence
- `docs/pipeline-operations.md` — running role agents: cron+flock, manual-first order, observation checklist
- `skills/tiny-tracker/SKILL.md` — the operator skill: teach any agent to work the hub

## Layout

- `tracker.go` — the constitution: schema, state machine, append-only event writes
- `state.go`, `tokens.go`, `actors.go`, `queries.go` — workflow, identities, read models
- `server.go` — HTTP layer: JSON API; `ui.go` + `templates.go` — server-rendered UI
- `templates/` — html/template pages (embedded in the binary); `static/style.css` — all CSS
- `static/tracker.js` — the only browser JS: paste/drop uploads + the meeting chat poller/sender
- `notify.go` — emails humans about tickets waiting at HITL gates (`notify-gates`)
- `*_test.go` — constitution tests: machine enforcement, actor discipline, binding semantics
- `legacy-python/` — the original starlette + sqlite3 implementation, ported to Go and kept
  for reference only (not run, not maintained; the two are API- and schema-compatible)

## Roadmap signals (not commitments)

auth/identity · per-edge automation policy (which transitions
agents may perform ungated) · webhooks ·
metrics endpoints (turnaround, rejection rate, rework loops) · MCP wrapper

## License

Apache-2.0.
