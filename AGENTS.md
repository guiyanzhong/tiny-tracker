# AGENTS.md — tiny-tracker development guide

## The constitution (five rules, in `tracker.go`'s package doc)

1. Events are the truth; ticket state is a cache. Append-only, never rewrite.
2. The state machine is explicit; enforcement lives in `transition()` only.
3. Every event carries actor + actor_kind (human/agent/system).
4. Bindings are append-only key-value events; latest wins; log keeps all.
5. High-risk actions start human-gated — workflow policy, but schema must
   represent every gate from day one.

## Schema evolution discipline

Pre-release (now): the schema evolves freely — no migration machinery, no
deployed databases to preserve. Post-release: SQLite cannot ALTER a CHECK
constraint, so migrations come in two kinds — **additive** (`CREATE TABLE IF
NOT EXISTS` / introspect-then-`ALTER TABLE ADD COLUMN`) and **mutative**
(full table rebuild). Every mutative change MUST then ship with an
upgrade-path regression test of the shape: build a db with the old schema →
run new `init_db` → assert rows preserved + new capability unlocked. Fresh-db
tests never cover this path — that blind spot has already bitten once.

## Discipline

- All writes flow through `tracker.go` event functions — never UPDATE the
  tickets row outside the same transaction as its event, never UPDATE/DELETE
  events at all.
- API is the product; UI is a thin observer. Nothing UI-only, nothing API-only.
- Comments and docs in English. User-facing ticket content can be any language.
- No frontend framework, no build chain. Pages are server-rendered with
  html/template (`templates/`, embedded in the binary), CSS lives in
  `static/style.css`, client-side JS in `static/`. Templates stay thin: data
  assembly and logic in `ui.go`/`templates.go`, rendering in templates —
  never the reverse.
  The rule is "few files, each independently readable in one sitting" — when a
  file stops being readable, that's the signal to split, not before.
- Before handoff: `go test -count=1 ./...` green, `gofmt -l *.go` empty.

## Verification

```bash
go vet ./... && go build ./... && go test -count=1 ./...
TRACKER_DB=/tmp/smoke.db ./tiny-tracker   # real smoke: curl + browser
```

`legacy-python/` is the original starlette + sqlite3 implementation, kept for
reference only — the Go binary is the product. Do not add features there; port
anything you still need.
