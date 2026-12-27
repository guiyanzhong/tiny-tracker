package main

// Gate reminder tests ported from tests/test_tracker.py (notify_gates section):
// routing, watermark dedup, agent exclusion, email rendering.

import (
	"strings"
	"testing"
	"time"
)

const acceptWalk = "triaged spec-draft spec-signed planned implementing reviewing testing deploying-test awaiting-acceptance"

func TestGateReminderCollectionAndWatermark(t *testing.T) {
	db := newTestDB(t)
	ok(t, SetActor(db, "alice", sp("h@example.com"), nil, nil))
	ok(t, SetActor(db, "boss", sp("boss@example.com"), sp("approver"), nil))
	tid := mk(t, db)
	walkTo(t, db, tid, strings.Fields(acceptWalk))

	now := time.Now()
	due := collectReminders(db, 24, now)
	if !hasReminder(due, "h@example.com") {
		t.Fatal("acceptance gate must remind the reporter")
	}
	if hasReminder(due, "boss@example.com") {
		t.Fatal("approval gate not reached yet — boss must not be reminded")
	}
	// watermark: after recording a reminder, the ticket goes silent
	items := due["h@example.com"]
	if len(items) == 0 {
		t.Fatal("no items for h@example.com")
	}
	ok(t, Comment(db, items[0].Ticket.ID,
		"[gate-reminder "+items[0].Gate+"] sent to h@example.com", "notify-gates", "system"))
	due = collectReminders(db, 24, time.Now())
	if hasReminder(due, "h@example.com") {
		t.Fatal("watermark must silence a recently-reminded ticket")
	}
}

func TestApprovalGateRoutesToApprovers(t *testing.T) {
	db := newTestDB(t)
	ok(t, SetActor(db, "alice", sp("h@example.com"), nil, nil))
	ok(t, SetActor(db, "boss", sp("boss@example.com"), sp("approver"), nil))
	tid := mk(t, db)
	walkTo(t, db, tid, strings.Fields(acceptWalk+" proposing awaiting-approval"))

	due := collectReminders(db, 24, time.Now())
	if !hasReminder(due, "boss@example.com") {
		t.Fatal("approval gate must remind approvers")
	}
	if hasReminder(due, "h@example.com") {
		t.Fatal("reporter must not be reminded at the approval gate")
	}
}

func TestHTMLEmailRender(t *testing.T) {
	db := newTestDB(t)
	tid := mk(t, db)
	walkTo(t, db, tid, strings.Fields(acceptWalk))
	tickets, err := TicketsInStates(db, []string{"awaiting-acceptance"})
	ok(t, err)
	if len(tickets) == 0 {
		t.Fatal("no ticket in awaiting-acceptance")
	}
	html := renderHTMLEmail("http://127.0.0.1:8901", 24,
		[]ReminderItem{{Ticket: tickets[0], Gate: "awaiting-acceptance"}}, time.Now())
	for _, want := range []string{
		"/t/" + itoa(tid), "login button dead", "awaiting-acceptance",
	} {
		if !strings.Contains(html, want) {
			t.Errorf("email html missing %q", want)
		}
	}
}

func TestAgentsNeverEmailed(t *testing.T) {
	// An agent reporter (or agent approver) must never be a reminder target —
	// their nudge channel is the API, not SMTP.
	db := newTestDB(t)
	ok(t, SetActor(db, "alice", sp("h@example.com"), nil, nil))
	tid := mk(t, db)
	walkTo(t, db, tid, strings.Fields(acceptWalk))
	// simulate an agent reporter — even WITH an email on file
	tid2, err := CreateTicket(db, NewTicket{
		Type: "bug", Title: "agent filed", Reporter: "ci-bot",
		Actor: "ci-bot", ActorKind: "agent",
	})
	ok(t, err)
	ok(t, SetActor(db, "ci-bot", sp("ci-bot@example.com"), nil, sp("agent")))
	walkTo(t, db, tid2, strings.Fields(acceptWalk))

	due := collectReminders(db, 24, time.Now())
	if hasReminder(due, "ci-bot@example.com") {
		t.Fatal("agent reporter must never be emailed")
	}
	if !hasReminder(due, "h@example.com") {
		t.Fatal("human reporter must be reminded")
	}
}

func TestReminderItemWaited(t *testing.T) {
	// waited-hours rendering is part of the email contract
	now := time.Now()
	item := ReminderItem{Ticket: Ticket{ID: 1, StateSince: now.Add(-90 * time.Minute).Format("2006-01-02T15:04:05")}}
	html := renderHTMLEmail("http://x", 24, []ReminderItem{item}, now)
	if !strings.Contains(html, ">1h</td>") {
		t.Errorf("email does not show 1h wait: %s", html)
	}
}

func hasReminder(due map[string][]ReminderItem, email string) bool {
	_, ok := due[email]
	return ok
}

func itoa(n int64) string {
	if n == 0 {
		return "0"
	}
	neg := n < 0
	if neg {
		n = -n
	}
	var buf [24]byte
	i := len(buf)
	for n > 0 {
		i--
		buf[i] = byte('0' + n%10)
		n /= 10
	}
	if neg {
		i--
		buf[i] = '-'
	}
	return string(buf[i:])
}
