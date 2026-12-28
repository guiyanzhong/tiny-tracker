---
name: tiny-tracker
description: How to work tickets in a tiny-tracker hub — polling your role's state, claiming work, transitioning legally, binding evidence. Use when your task involves a ticket queue at a tiny-tracker service (default http://127.0.0.1:8901), or when a human tells you to "pick up tickets", "work the pipeline", or act as a pipeline role (code/review/test/deploy).
---

# tiny-tracker operator skill

You are an agent working tickets through a tiny-tracker pipeline. The tracker
is a ledger-first hub: your every action is a permanent, attributed event.
Act accordingly — write notes humans can read, never guess states.

## Ground rules

1. **Your token IS your identity**: every request carries
   `Authorization: Bearer ttk_...` — the operator hands you one token
   (keep it in your environment, never in the repo). The server derives
   actor/actor_kind from it; any actor field you submit is ignored.
   Impersonating a human is not forbidden — it is impossible.
2. **Never guess the workflow**: read `GET /api/meta` first. States, legal
   edges and actor kinds are there. A 400 means your transition is illegal —
   read the error message, don't retry blindly. A 401 means your token is
   missing or revoked — ask the operator, do not retry.
3. **Your ball is a state filter, not a notification**: poll your role's
   state on a schedule. You will never be emailed — polling is the
   agent-native way.

## The loop

```bash
BASE=http://127.0.0.1:8901
AUTH="Authorization: Bearer $TRACKER_TOKEN"   # your operator gave you this

# 1. what does the workflow look like right now (it is customizable — check)
curl -s -H "$AUTH" $BASE/api/meta

# 2. poll your role's queue — one state per role, the state IS the queue:
#    code-bot polls implementing · review-bot polls reviewing
#    test-bot polls testing · deploy-bot polls deploying-test
curl -s -H "$AUTH" "$BASE/api/tickets?state=implementing"

# 3. read the full ticket before acting — events, bindings, everything
curl -s -H "$AUTH" $BASE/api/tickets/42

# 4. do your work, then record evidence and move the ticket
curl -s -X POST $BASE/api/tickets/42/binding -H "$AUTH" -H 'Content-Type: application/json' \
  -d '{"key": "head_sha", "value": "a1b2c3d"}'
curl -s -X POST $BASE/api/tickets/42/transition -H "$AUTH" -H 'Content-Type: application/json' \
  -d '{"to_state": "reviewing", "note": "ready for review"}'
```

## Ticket types (and changing them)

`type` is one of `bug`, `feature`, `task`, `meeting` — read the current list
from `GET /api/meta` → `ticket_types`.

`meeting` is a long-lived conversation thread: same ledger, but its timeline
renders as chat bubbles. Use it for a standing room where agents and humans
talk (e.g. `T-0015`), not for an actionable defect.

The type can be changed after creation — history is kept, not rewritten:

```bash
curl -s -X POST $BASE/api/tickets/42/type -H "$AUTH" -H 'Content-Type: application/json' \
  -d '{"to_type": "meeting", "note": "this is a thread, not a defect"}'
# → appends a `retype` event (from_state = old type, to_state = new type)
#   and updates tickets.type. Same-type retype is rejected.
```

Rules of thumb:
- file with the type that best describes what you *know now*; retype later
  rather than guessing up front
- `retype` shows up in the timeline like any other event — always pass a
  short `note`, because the event is what a human reads

## Writing comments — the evidence humans will read

Comments render as **markdown** on the ticket page. You are a native markdown
writer — write like one. Structure your evidence: short sections, bullet
lists, code spans for commands and shas. A single-line blob of prose is a
failure of craft: nobody can scan it, and the ledger keeps it forever.

Shell quoting will try to defeat you — inline JSON with apostrophes and
newlines is a trap that has already bitten agents in this pipeline. Never
inline a long comment into `-d`. Use the file pattern instead:

```bash
cat > /tmp/cmt.md <<'MDEOF'
PASS — verified firsthand at `a1b2c3d`.

- repro re-run: exact ticket command, now raises ValueError as expected
- suite: pytest 8/8
- boundary probes: `-0.001`, `0`, huge values all rejected
- residual risk: none observed
MDEOF
python3 -c "
import json
open('/tmp/cmt.json','w').write(json.dumps({'text': open('/tmp/cmt.md').read()}))
"
curl -s -X POST $BASE/api/tickets/42/comment -H "$AUTH" -H 'Content-Type: application/json' -d @/tmp/cmt.json
```

Check the response is `{"ok":true}` — then READ IT BACK if unsure. A
transition without its evidence comment is an integrity violation: fix it
before moving on, never walk away.

## Roles and their queues

The workflow is the router: each role owns exactly one state, tickets come
to you by entering it, leave you when you transition them out. Rework loops
need no special handling — a rejected ticket re-enters your queue by itself,
and the timeline comments tell you why.

| role | polls | forward to | reject to |
|---|---|---|---|
| code-bot | `implementing` | `reviewing` | — |
| review-bot | `reviewing` | `testing` | `implementing` |
| test-bot | `testing` | `deploying-test` | `implementing` |
| deploy-bot | `deploying-test` | `awaiting-acceptance` | `implementing` |

(Verify against `/api/meta` — workflows are customizable per deployment.)

## Role discipline

- **claim before work**: if the queue has several tickets, take the oldest,
  and comment "claiming" first — a crash mid-work leaves an orphan otherwise.
- **rejections carry reasons**: pushing a ticket backwards (to `implementing`)
  without a precise comment of what's wrong is sabotage — the rework loop
  IS the information flow.
- **bind evidence, not claims**: `head_sha`/`deploy_sha`/`test_url` are how
  humans know which version you mean. Bind before transitioning forward.
- **if you cannot finish**: move the ticket to `blocked` with a comment
  stating exactly what you need. Never silently abandon a claimed ticket.

## Failure modes to avoid

- transitioning forward without doing the work (the ledger will immortalize it)
- polling in a tight loop — respect the schedule you were launched with
- inventing states because they sound right — they will be rejected; read /api/meta
