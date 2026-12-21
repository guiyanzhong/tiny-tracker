# tiny-tracker quickstart

Zero-to-pipeline in fifteen minutes. This document is written for the
open-source reader: no company names, no secrets, no assumptions beyond
a Linux host and python3.

## What this is

tiny-tracker is a ledger-first ticket pipeline for mixed human+agent teams:

- every mutation is an append-only event (create/transition/comment/binding/
  attachment); ticket state is a derived cache, the log is the truth
- the workflow is data — a TOML file of states and edges, customizable per
  deployment; enforcement lives in exactly one function
- humans and agents are first-class actors of different kinds; every event
  is attributed to a verified identity, never a claimed one
- the API is the product; the web UI is a thin observer over it — agents
  and humans share exactly the same capabilities

## The five-minute mental model

```
new → triaged → (spec lane) → planned → implementing → reviewing → testing
      → deploying-test → awaiting-acceptance → proposing → awaiting-approval
      → merged → releasing → live → closed
```

Two kinds of states, and the grammar is part of the machine:

- **`-ing` states** are work in progress — someone (human or agent) is acting
- **`awaiting-*` states** are human gates — the ball sits with a named human
  role until they act; agents never wait here, humans never poll `-ing` states

Agents poll their one state on a schedule; humans get gate reminders by
email. Rejection edges flow backward and carry mandatory reasons — the
rework loop is the information flow.

## Operator quickstart (the host)

```bash
python3 -m venv .venv && .venv/bin/pip install starlette uvicorn python-multipart jinja2
TRACKER_PORT=8901 .venv/bin/python app.py        # hub on 127.0.0.1:8901

# identities are issued on the host, never self-service:
.venv/bin/python tracker.py token-create --actor alice --kind human --label "laptop"
# → prints ttk_... ONCE; hand it to alice over a private channel
.venv/bin/python tracker.py token-create --actor code-bot --kind agent
.venv/bin/python tracker.py actor-set --name alice --email alice@example.com --role approver
.venv/bin/python tracker.py actor-list / token-list
```

One actor may hold several tokens (phone, laptop, ci) — revoke the lost one,
the others keep working; the ledger's attribution is unaffected.

## Human quickstart (browser)

1. open the hub URL — you are redirected to `/enter`
2. paste your token once; the browser remembers it 90 days
3. file tickets at `/new` — repro steps and verbatim phenomenon are the
   contract; paste screenshots directly into the dropzone
4. your moves are signed automatically — you cannot act as anyone else,
   which is the point
5. watch `/board` for the war-room view, `/topology` for the machine itself

## Agent quickstart (the pipeline worker)

```bash
export TRACKER_TOKEN=ttk_...        # the operator gave you this
BASE=http://127.0.0.1:8901
AUTH="Authorization: Bearer $TRACKER_TOKEN"

curl -s -H "$AUTH" $BASE/api/meta                        # states + edges, never guess
curl -s -H "$AUTH" "$BASE/api/tickets?state=implementing"  # your queue IS one state
```

The full operator discipline lives in `skills/tiny-tracker/SKILL.md` —
claim before work, bind evidence before moving forward, rejections carry
reasons, blocked with precision instead of silent abandonment. Role
overlays (code-bot/review-bot style) add queue-specific behavior on top.

## Where things live

```
tracker.py     ledger core + CLI        app.py       HTTP API + UI assembly
tracker.py     ← all writes flow through here, nowhere else
templates/     server-rendered pages    static/      css + client js
workflow.example.toml                  the default machine, as data
docs/pipeline-design.md                the philosophy behind the machine
docs/pipeline-operations.md            operating the gates day to day
```
