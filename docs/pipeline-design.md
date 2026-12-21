# Pipeline design v0.3 (draft)

The full picture: tracker as dumb-but-honest hub, intelligence at the edges.
Design philosophy settled on 2026-12-19 after one day of real use:

- **the hub enforces legality, never makes decisions** — it rejects illegal
  transitions with error codes/messages and nothing more;
- **push is for humans, pull is for agents** — human attention is scarce and
  unschedulable (email them); agent attention is cheap and cron-driven
  (they poll);
- **states grow with automation, pulled by pain** — never build machine
  states ahead of the machines that occupy them;
- **ceremony is compressible, gates are not** — the only way into proposing
  is through awaiting-acceptance, the only way into merged is through
  awaiting-approval.

## Flow

```
 reporter ──file──> new ──triage──> triaged ──┬─ small: ──────────> implementing
    ▲                │                        └─ big: spec-draft ──> spec-signed ──> planned ──> implementing
    │                │ bounce for info (triaged→new, reporter notified)
    │                ▼
    │           implementing ══> CODE AGENT: claim, bind claim_sha, work, commit,
    │                │          bind head_sha, forward
    │                ▼
    │           reviewing ══> REVIEW AGENT: git diff claim_sha..head_sha vs ticket intent
    │                │          reject→implementing w/ precise comment │ pass
    │                ▼
    │           testing ══> TEST AGENT: independent verification from spec,
    │                │          ephemeral instance + playwright, reject or pass
    │                ▼
    │           deploying-test ══> DEPLOY AGENT: deploy to test machine,
    │                │               smoke-check, bind deploy_sha + test_url
    │                ▼
    └──verify── awaiting-acceptance 〈〈〈 REPORTER judges on the test machine
                     │ reject→implementing │ accept
                     ▼
                proposing ──> awaiting-approval 〈〈〈 APPROVER judges merge risk
                     │ reject→implementing │ approve
                     ▼
                merged ──> releasing ──> live ──> closed
                                   └─ rolled-back ──> implementing (fix-forward)
```

Humans appear at exactly four points: triage, spec-signed (optional),
awaiting-acceptance (the reporter), awaiting-approval (the approver).
Everything else is machine work.

## Role harness design

### The sha pair is load-bearing

`claim_sha` bound when the code agent claims, `head_sha` bound when it
finishes. The review object is exactly `git diff claim_sha..head_sha` —
immutable, precise, machine-verifiable. Without the pair, "what is being
reviewed" has no unique answer.

### Commit before review

Code and review agents share one repo. The review agent must never evaluate
a dirty working tree: everything the code agent did must be committed before
the ticket enters reviewing. Working trees may carry experiment debris; the
sha interval must be complete in git history.

### Review independence is enforced by information constraint

Not by exhortation. The review agent gets: the ticket (intent), the spec,
and the diff interval. It does NOT get the dev agent's work log or
commentary — an agent re-reading its own reasoning will re-approve it.
Independence is a structural property of what you feed, not a personality
trait of the reviewer.

### Mixed fleet

The hub neither knows nor cares what kind of agent acts — batteries are
swappable per role. Heavy implementation work can use the strongest harness
available; read-mostly roles (review) are where small transparent harnesses
shine. Optimize cost only after the pipeline shape is proven.

## What the hub deliberately does not do

No accounts/passwords/SSO (a bearer token per actor IS the whole identity system) · no fine-grained permissions (one role bit: approver) · no assignee field yet (state implies ownership
at this team size) · no leases/timeouts on claimed tickets (wait for the
orphan-ticket failure mode to prove the need) · no webhooks (polling is the
agent-native way) · no metrics (needs two weeks of real data to mean
anything).
