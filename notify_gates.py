"""Gate reminder cron script: reads the ledger, emails humans about tickets
waiting on them, records each reminder as a system event on the ticket.

Design notes:
- Read-only on the ledger except the watermark comments it writes — the
  tracker app itself is untouched. This is the ledger dividend: notification
  is a downstream consumer of the event log, not a feature of the hub.
- Dedup is watermark-based: a ticket in a gate state gets re-reminded only
  after REMIND_HOURS since the last reminder *for that state*. The watermark
  lives in the ledger itself, so no side state can drift out of sync.
- Run from cron, e.g. every 2 hours:
    */2 * * * * cd /path/to/tiny-tracker && .venv/bin/python notify_gates.py

Env config: SMTP_HOST SMTP_PORT SMTP_USER SMTP_PASS SMTP_FROM
            TRACKER_DB TRACKER_BASE_URL NOTIFY_REMIND_HOURS (default 24)
"""

import os
import smtplib
import sys
import time
from email.mime.text import MIMEText
from email.header import Header
from html import escape

import tracker

DB_PATH = os.environ.get("TRACKER_DB", os.path.expanduser("~/.tiny-tracker/tracker.db"))
BASE_URL = os.environ.get("TRACKER_BASE_URL", "http://127.0.0.1:8901").rstrip("/")
REMIND_HOURS = float(os.environ.get("NOTIFY_REMIND_HOURS", "24"))

# which gate notifies whom — the routing policy, deliberately tiny and explicit
GATE_ROUTING = {
    "awaiting-acceptance": "reporter",     # the person who filed it verifies the fix
    "awaiting-approval": "approvers",      # humans with role=approver
}

WATERMARK = "[gate-reminder"


def parse_iso(ts: str) -> float:
    return time.mktime(time.strptime(ts[:19], "%Y-%m-%dT%H:%M:%S"))


def hours_since(ts: str) -> float:
    return (time.time() - parse_iso(ts)) / 3600


def collect_reminders(db: str) -> dict:
    """{email: [(ticket, gate)], ...} for tickets due a reminder."""
    actors = {p["name"]: p for p in tracker.list_actors(db)}
    approver_emails = [p["email"] for p in actors.values()
                   if p["role"] == "approver" and p["email"] and p.get("kind", "human") == "human"]
    out = {}
    for gate, route in GATE_ROUTING.items():
        for t in tracker.tickets_in_states(db, [gate]):
            mark = f"{WATERMARK} {gate}]"
            last = tracker.last_system_note(db, t["id"], mark)
            if last and hours_since(last) < REMIND_HOURS:
                continue  # reminded recently, stay silent
            if route == "reporter":
                person = actors.get(t["reporter"], {})
                # agents are never emailed — their nudge channel is the API,
                # not SMTP; a reporter row with no email is equally silent.
                email = person.get("email", "") if person.get("kind", "human") == "human" else ""
                targets = [email] if email else []
            else:
                targets = approver_emails
            for email in targets:
                out.setdefault(email, []).append((t, gate))
    return out


def render_html(email: str, items: list) -> str:
    rows = []
    for t, gate in items:
        waited = hours_since(t["state_since"])
        rows.append(
            f'<tr><td style="padding:8px 12px;border-bottom:1px solid #eee">'
            f'<a href="{BASE_URL}/t/{t["id"]}"><b>{escape(t["display_id"])}</b> {escape(t["title"])}</a></td>'
            f'<td style="padding:8px 12px;border-bottom:1px solid #eee">{escape(gate)}</td>'
            f'<td style="padding:8px 12px;border-bottom:1px solid #eee">{waited:.0f}h</td>'
            f'<td style="padding:8px 12px;border-bottom:1px solid #eee">{escape(t["reporter"])}</td></tr>'
        )
    return f"""<html><body style="font:14px/1.6 -apple-system,'Segoe UI',sans-serif;color:#1a1a1a">
<p>Tickets are waiting at human gates in <b>tiny-tracker</b>:</p>
<table style="border-collapse:collapse;border:1px solid #e2e4e8">
<tr style="background:#f6f7f9"><th style="padding:8px 12px;text-align:left">ticket</th>
<th style="padding:8px 12px;text-align:left">gate</th>
<th style="padding:8px 12px;text-align:left">waiting</th>
<th style="padding:8px 12px;text-align:left">reporter</th></tr>
{''.join(rows)}
</table>
<p style="color:#6b7280;font-size:12px">Board: <a href="{BASE_URL}/board">{BASE_URL}/board</a>
 — sent by notify_gates.py; reminder interval {REMIND_HOURS:g}h</p>
</body></html>"""


def send_html(to: str, subject: str, html_body: str) -> None:
    msg = MIMEText(html_body, "html", "utf-8")
    msg["Subject"] = Header(subject, "utf-8")
    msg["From"] = os.environ["SMTP_FROM"]
    msg["To"] = to
    host = os.environ["SMTP_HOST"]
    port = int(os.environ.get("SMTP_PORT", "465"))
    user = os.environ.get("SMTP_USER", "")
    password = os.environ.get("SMTP_PASS", "")
    if port == 465:
        smtp = smtplib.SMTP_SSL(host, port, timeout=20)
    else:
        smtp = smtplib.SMTP(host, port, timeout=20)
        smtp.starttls()
    with smtp:
        if user:
            smtp.login(user, password)
        smtp.sendmail(msg["From"], [to], msg.as_string())


def main() -> int:
    due = collect_reminders(DB_PATH)
    if not due:
        print("nothing due")
        return 0
    sent_total = 0
    for email, items in sorted(due.items()):
        subject = f"[tiny-tracker] {len(items)} ticket(s) waiting at human gates"
        try:
            send_html(email, subject, render_html(email, items))
        except Exception as e:
            print(f"send to {email} FAILED: {e}", file=sys.stderr)
            continue
        sent_total += 1
        print(f"sent to {email}: {len(items)} ticket(s)")
        # watermark each ticket once per gate — the ledger remembers, cron stays dumb
        seen = set()
        for t, gate in items:
            if (t["id"], gate) in seen:
                continue
            seen.add((t["id"], gate))
            tracker.comment(DB_PATH, t["id"],
                            f"{WATERMARK} {gate}] sent to {email}",
                            actor="notify-gates", actor_kind="system")
    return 0 if sent_total else 1


if __name__ == "__main__":
    sys.exit(main())
