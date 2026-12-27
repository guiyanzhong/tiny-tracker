package main

// Gate reminder cron job: reads the ledger, emails humans about tickets
// waiting on them, records each reminder as a system event on the ticket.
//
// Design notes:
//   - Read-only on the ledger except the watermark comments it writes — the
//     tracker app itself is untouched. This is the ledger dividend: notification
//     is a downstream consumer of the event log, not a feature of the hub.
//   - Dedup is watermark-based: a ticket in a gate state gets re-reminded only
//     after remindHours since the last reminder *for that state*. The watermark
//     lives in the ledger itself, so no side state can drift out of sync.
//   - Run from cron, e.g. every 2 hours:
//     */2 * * * * tiny-tracker notify-gates
//
// Env config: SMTP_HOST SMTP_PORT SMTP_USER SMTP_PASS SMTP_FROM
// TRACKER_DB TRACKER_BASE_URL NOTIFY_REMIND_HOURS (default 24)

import (
	"crypto/tls"
	"encoding/base64"
	"fmt"
	"net/smtp"
	"os"
	"sort"
	"strconv"
	"strings"
	"time"
)

// gateRouting: which gate notifies whom — the routing policy, deliberately
// tiny and explicit.
var gateRouting = map[string]string{
	"awaiting-acceptance": "reporter",  // the person who filed it verifies the fix
	"awaiting-approval":   "approvers", // humans with role=approver
}

const watermark = "[gate-reminder"

// notifyParseISO parses "YYYY-MM-DDTHH:MM:SS" (local time), matching Python's
// time.strptime(ts[:19], ...) + mktime.
func notifyParseISO(ts string) (time.Time, bool) {
	t, err := time.ParseInLocation("2006-01-02T15:04:05", ts[:19], time.Local)
	if err != nil {
		return time.Time{}, false
	}
	return t, true
}

func hoursSince(now time.Time, ts string) float64 {
	t, ok := notifyParseISO(ts)
	if !ok {
		// unparsable timestamps count as "long ago" — never block a reminder
		return 1e9
	}
	return now.Sub(t).Hours()
}

// ReminderItem is one (ticket, gate) pair due for a reminder.
type ReminderItem struct {
	Ticket Ticket
	Gate   string
}

// collectReminders returns {email: items} for tickets due a reminder.
func collectReminders(db string, remindHours float64, now time.Time) map[string][]ReminderItem {
	actors, _ := ListActors(db)
	actorByName := map[string]Actor{}
	var approverEmails []string
	for _, p := range actors {
		actorByName[p.Name] = p
		if p.Role == "approver" && p.Email != "" && p.Kind == "human" {
			approverEmails = append(approverEmails, p.Email)
		}
	}
	out := map[string][]ReminderItem{}
	gates := make([]string, 0, len(gateRouting))
	for gate := range gateRouting {
		gates = append(gates, gate)
	}
	sort.Strings(gates)
	for _, gate := range gates {
		route := gateRouting[gate]
		tickets, _ := TicketsInStates(db, []string{gate})
		mark := watermark + " " + gate + "]"
		for _, t := range tickets {
			last, _ := LastSystemNote(db, t.ID, mark)
			if last != "" && hoursSince(now, last) < remindHours {
				continue // reminded recently, stay silent
			}
			var targets []string
			if route == "reporter" {
				person, ok := actorByName[t.Reporter]
				// agents are never emailed — their nudge channel is the API,
				// not SMTP; a reporter row with no email is equally silent.
				if ok && person.Kind == "human" && person.Email != "" {
					targets = []string{person.Email}
				}
			} else {
				targets = approverEmails
			}
			for _, email := range targets {
				out[email] = append(out[email], ReminderItem{Ticket: t, Gate: gate})
			}
		}
	}
	return out
}

// renderHTMLEmail builds the reminder body. Python used f-strings with
// inline styles; this is the same table with the same inline styles.
func renderHTMLEmail(baseURL string, remindHours float64, items []ReminderItem, now time.Time) string {
	var rows strings.Builder
	for _, it := range items {
		t := it.Ticket
		waited := hoursSince(now, t.StateSince)
		rows.WriteString(fmt.Sprintf(
			`<tr><td style="padding:8px 12px;border-bottom:1px solid #eee">`+
				`<a href="%s/t/%d"><b>%s</b> %s</a></td>`+
				`<td style="padding:8px 12px;border-bottom:1px solid #eee">%s</td>`+
				`<td style="padding:8px 12px;border-bottom:1px solid #eee">%dh</td>`+
				`<td style="padding:8px 12px;border-bottom:1px solid #eee">%s</td></tr>`,
			baseURL, t.ID, htmlEsc(t.DisplayID), htmlEsc(t.Title),
			htmlEsc(it.Gate), int(waited), htmlEsc(t.Reporter)))
	}
	rh := strings.TrimRight(fmt.Sprintf("%g", remindHours), "0")
	rh = strings.TrimRight(rh, ".")
	return `<html><body style="font:14px/1.6 -apple-system,'Segoe UI',sans-serif;color:#1a1a1a">` +
		`<p>Tickets are waiting at human gates in <b>tiny-tracker</b>:</p>` +
		`<table style="border-collapse:collapse;border:1px solid #e2e4e8">` +
		`<tr style="background:#f6f7f9"><th style="padding:8px 12px;text-align:left">ticket</th>` +
		`<th style="padding:8px 12px;text-align:left">gate</th>` +
		`<th style="padding:8px 12px;text-align:left">waiting</th>` +
		`<th style="padding:8px 12px;text-align:left">reporter</th></tr>` +
		rows.String() + `</table>` +
		fmt.Sprintf(`<p style="color:#6b7280;font-size:12px">Board: <a href="%s/board">%s/board</a>`+
			` — sent by notify-gates; reminder interval %sh</p>`, baseURL, baseURL, rh) +
		`</body></html>`
}

// sendHTMLEmail delivers one HTML email. Port 465 speaks TLS from the first
// byte; anything else gets STARTTLS (matching the Python smtplib branches).
func sendHTMLEmail(host string, port int, user, password, from, to, subject, htmlBody string) error {
	addr := fmt.Sprintf("%s:%d", host, port)
	var conn *smtp.Client
	var err error
	if port == 465 {
		tlsConn, err := tls.Dial("tcp", addr, &tls.Config{ServerName: host})
		if err != nil {
			return err
		}
		conn, err = smtp.NewClient(tlsConn, host)
		if err != nil {
			return err
		}
	} else {
		conn, err = smtp.Dial(addr)
		if err != nil {
			return err
		}
		defer conn.Close()
		if ok, _ := conn.Extension("STARTTLS"); ok {
			if err := conn.StartTLS(&tls.Config{ServerName: host}); err != nil {
				return err
			}
		}
	}
	if port == 465 {
		defer conn.Close()
	}
	auth := smtp.PlainAuth("", user, password, host)
	if user != "" {
		if err := conn.Auth(auth); err != nil {
			return err
		}
	}
	if err := conn.Mail(from); err != nil {
		return err
	}
	if err := conn.Rcpt(to); err != nil {
		return err
	}
	w, err := conn.Data()
	if err != nil {
		return err
	}
	msg := buildMIMEHTML(from, to, subject, htmlBody)
	if _, err := w.Write([]byte(msg)); err != nil {
		return err
	}
	if err := w.Close(); err != nil {
		return err
	}
	return conn.Quit()
}

// buildMIMEHTML constructs a UTF-8 HTML MIME message: RFC2047-encoded subject,
// base64 body — the same shape Python's MIMEText(html, "html", "utf-8") +
// Header(subject, "utf-8") produced.
func buildMIMEHTML(from, to, subject, htmlBody string) string {
	enc := base64.StdEncoding
	encoded := make([]byte, enc.EncodedLen(len(htmlBody)))
	enc.Encode(encoded, []byte(htmlBody))
	// wrap at 76 chars per MIME convention
	var b strings.Builder
	for i := 0; i < len(encoded); i += 76 {
		end := i + 76
		if end > len(encoded) {
			end = len(encoded)
		}
		b.Write(encoded[i:end])
		b.WriteString("\r\n")
	}
	subj := mimeEncodeHeader(subject)
	return "From: " + from + "\r\n" +
		"To: " + to + "\r\n" +
		"Subject: " + subj + "\r\n" +
		"MIME-Version: 1.0\r\n" +
		"Content-Type: text/html; charset=\"utf-8\"\r\n" +
		"Content-Transfer-Encoding: base64\r\n" +
		"\r\n" + b.String()
}

func mimeEncodeHeader(s string) string {
	if isASCII(s) {
		return s
	}
	enc := base64.StdEncoding.EncodeToString([]byte(s))
	return "=?utf-8?B?" + enc + "?="
}

func isASCII(s string) bool {
	for i := 0; i < len(s); i++ {
		if s[i] > 127 {
			return false
		}
	}
	return true
}

// notifyGatesMain is the notify-gates CLI subcommand.
func notifyGatesMain(dbPath string) int {
	baseURL := strings.TrimRight(os.Getenv("TRACKER_BASE_URL"), "/")
	if baseURL == "" {
		baseURL = "http://127.0.0.1:8901"
	}
	remindHours := 24.0
	if v := os.Getenv("NOTIFY_REMIND_HOURS"); v != "" {
		if f, err := strconv.ParseFloat(v, 64); err == nil {
			remindHours = f
		}
	}
	now := time.Now()
	due := collectReminders(dbPath, remindHours, now)
	if len(due) == 0 {
		fmt.Println("nothing due")
		return 0
	}
	emails := make([]string, 0, len(due))
	for email := range due {
		emails = append(emails, email)
	}
	sort.Strings(emails)
	sentTotal := 0
	for _, email := range emails {
		items := due[email]
		subject := fmt.Sprintf("[tiny-tracker] %d ticket(s) waiting at human gates", len(items))
		host := os.Getenv("SMTP_HOST")
		port := 465
		if v := os.Getenv("SMTP_PORT"); v != "" {
			if p, err := strconv.Atoi(v); err == nil {
				port = p
			}
		}
		err := sendHTMLEmail(host, port,
			os.Getenv("SMTP_USER"), os.Getenv("SMTP_PASS"), os.Getenv("SMTP_FROM"),
			email, subject, renderHTMLEmail(baseURL, remindHours, items, now))
		if err != nil {
			fmt.Fprintf(os.Stderr, "send to %s FAILED: %v\n", email, err)
			continue
		}
		sentTotal++
		fmt.Printf("sent to %s: %d ticket(s)\n", email, len(items))
		// watermark each ticket once per gate — the ledger remembers, cron stays dumb
		seen := map[string]bool{}
		for _, it := range items {
			key := fmt.Sprintf("%d|%s", it.Ticket.ID, it.Gate)
			if seen[key] {
				continue
			}
			seen[key] = true
			Comment(dbPath, it.Ticket.ID,
				fmt.Sprintf("%s %s] sent to %s", watermark, it.Gate, email),
				"notify-gates", "system")
		}
	}
	if sentTotal == 0 {
		return 1
	}
	return 0
}
