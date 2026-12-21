# Operating pipeline agents on tiny-tracker

How to run role agents (code/review/test/deploy bots) against a tiny-tracker
hub. Hard-won operational facts — read before automating anything.

## Scheduling: cron + flock, never while-loops

Role agents are one-shot CLI invocations on a schedule. Do NOT run them in a
`while true; sleep` loop:

- a while-loop is one more long-lived process to babysit; when it dies
  silently your pipeline stops and nobody notices;
- error handling in the loop means reinventing a worse init system;
- it does not survive reboots.

cron has no long-lived process: every fire is a fresh life, failure-isolated
by construction. But bare cron overlaps — it fires on schedule regardless of
whether the previous run finished, and two parallel instances of the same
role will claim the same ticket and stomp each other's git state (double
token cost, corrupted work). The whole protection fits in one word:

```cron
*/10 * * * * flock -n /tmp/code-bot.lock /home/ygui/bin/run-code-bot.sh >> /tmp/code-bot.log 2>&1
*/10 * * * * flock -n /tmp/review-bot.lock /home/ygui/bin/run-review-bot.sh >> /tmp/review-bot.log 2>&1
```

`flock -n` semantics: the lock lives on the open file handle, so

- acquired → run normally, released automatically when the process exits;
- not acquired (previous run still going) → exit immediately, skip this round.

Tickets don't expire — skipping rounds costs nothing. Because the lock is on
the file HANDLE, a kill -9 or reboot leaves no stale lock behind (unlike the
touch/rm-lockfile idiom, whose orphaned locks silently disable the pipeline).

Each `run-*.sh` is a one-shot agent invocation with the role prompt; the
`tiny-tracker` skill teaches the agent the API mechanics.

## Order of operations: manual first, cron second

Do not automate a flow you have not watched. Run each role manually twice
first — you will find prompt bugs, missing context, API confusion. Those are
far harder to diagnose once scattered across cron logs. Cronify only after
the manual runs look boring.

## Distinct actor identities per role

Every bot uses its own `actor` name (`code-bot`, `review-bot`, ...) with
`actor_kind: "agent"`. The `/actors` census is how you see the machine
population; the ledger is how you audit who did what. Never let bots act
under a human's name.

## What to observe in early runs (the real experiment output)

1. Transition-note quality: do bots write human-readable notes on the timeline?
2. Stall shapes: where do agents get stuck? Expect the orphan-ticket failure
   mode — claimed, crashed mid-work, ticket sits in `implementing` forever.
   That is evidence for lease/timeout design; record it, don't patch it yet.
3. Context sufficiency: can an agent work from title/body/repro alone?
   Usually not — that gap is the empirical case for spec requirements.
4. Review independence: what context makes the review agent a genuinely
   independent judge rather than an echo of the dev agent?
