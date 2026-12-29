package main

// Read-side queries: board/people/gate views folded from the event log.

import (
	"database/sql"
	"sort"
	"strings"
	"time"
)

// queryTickets runs a ticket query and collects all rows before returning
// (rows fully drained + closed up front, so follow-up per-ticket queries
// never hold the connection mid-iteration).
func queryTickets(db *sql.DB, sqlText string, args ...any) ([]Ticket, error) {
	rows, err := db.Query(sqlText, args...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []Ticket
	for rows.Next() {
		var t Ticket
		if err := scanTicket(rows, &t); err != nil {
			return nil, err
		}
		out = append(out, t)
	}
	return out, rows.Err()
}

// TicketsInStates returns tickets currently in any of `states`, each
// annotated with the timestamp it entered that state (StateSince) — the
// raw material for gate reminders.
func TicketsInStates(dbPath string, states []string) ([]Ticket, error) {
	if len(states) == 0 {
		return []Ticket{}, nil
	}
	marks := strings.TrimSuffix(strings.Repeat("?,", len(states)), ",")
	args := make([]any, len(states))
	for i, s := range states {
		args[i] = s
	}
	var tickets []Ticket
	err := withDB(dbPath, func(db *sql.DB) error {
		var err error
		tickets, err = queryTickets(db,
			"SELECT "+ticketCols+" FROM tickets WHERE state IN ("+marks+") ORDER BY id", args...)
		if err != nil {
			return err
		}
		// state_since: latest transition into the current state, else created_at
		for i := range tickets {
			var since sql.NullString
			err := db.QueryRow(
				"SELECT ts FROM events WHERE ticket_id = ? AND kind = 'transition' AND to_state = ?"+
					" ORDER BY id DESC LIMIT 1", tickets[i].ID, tickets[i].State).Scan(&since)
			if err != nil && err != sql.ErrNoRows {
				return err
			}
			tickets[i].StateSince = tickets[i].CreatedAt
			if since.Valid {
				tickets[i].StateSince = since.String
			}
			tickets[i].DisplayID = displayIDFor(tickets[i].ID, tickets[i].Type)
		}
		return nil
	})
	if err != nil {
		return nil, err
	}
	return tickets, nil
}

// LastSystemNote returns the timestamp of the most recent system comment
// starting with `prefix` (the notification watermark), or "" if never.
func LastSystemNote(dbPath string, ticketID int64, prefix string) (string, error) {
	var out string
	err := withDB(dbPath, func(db *sql.DB) error {
		var ts sql.NullString
		err := db.QueryRow(
			"SELECT ts FROM events WHERE ticket_id = ? AND kind = 'comment' AND actor_kind = 'system'"+
				" AND value LIKE ? ORDER BY id DESC LIMIT 1", ticketID, prefix+"%").Scan(&ts)
		if err == sql.ErrNoRows {
			return nil
		}
		if err != nil {
			return err
		}
		out = ts.String
		return nil
	})
	return out, err
}

// BindingsMap returns {ticket_id: {key: current_value}} folded from every
// binding event in one scan — latest wins, same semantics as GetTicket's
// per-ticket fold. Board/people pages need bindings for many tickets at
// once; per-ticket event scans would multiply queries for zero semantic gain.
func BindingsMap(dbPath string) (map[int64]map[string]string, error) {
	out := map[int64]map[string]string{}
	err := withDB(dbPath, func(db *sql.DB) error {
		rows, err := db.Query("SELECT ticket_id, key, value FROM events WHERE kind = 'binding' ORDER BY id")
		if err != nil {
			return err
		}
		defer rows.Close()
		for rows.Next() {
			var tid int64
			var key, value string
			if err := rows.Scan(&tid, &key, &value); err != nil {
				return err
			}
			if out[tid] == nil {
				out[tid] = map[string]string{}
			}
			out[tid][key] = value
		}
		return rows.Err()
	})
	return out, err
}

// GetTicket returns the ticket with its full event log (ordered by id) and
// the bindings folded from that log (latest event per key wins).
func GetTicket(dbPath string, ticketID int64) (Ticket, error) {
	var t Ticket
	err := withDB(dbPath, func(db *sql.DB) error {
		row, err := ticketRow(db, ticketID)
		if err != nil {
			return err
		}
		t = row
		events, err := queryEvents(db, ticketID)
		if err != nil {
			return err
		}
		t.Events = events
		t.Bindings = map[string]string{}
		for _, e := range events {
			if e.Kind == "binding" {
				t.Bindings[*e.Key] = *e.Value
			}
		}
		t.DisplayID = displayIDFor(t.ID, t.Type)
		return nil
	})
	if err != nil {
		return Ticket{}, err
	}
	return t, nil
}

// ListTickets returns tickets (newest first), optionally filtered by
// state and/or type. Empty filter values mean "no filter".
func ListTickets(dbPath, state, listType string) ([]Ticket, error) {
	sqlText := "SELECT " + ticketCols + " FROM tickets"
	var conds []string
	var args []any
	if state != "" {
		conds = append(conds, "state = ?")
		args = append(args, state)
	}
	if listType != "" {
		conds = append(conds, "type = ?")
		args = append(args, listType)
	}
	if len(conds) > 0 {
		sqlText += " WHERE " + strings.Join(conds, " AND ")
	}
	sqlText += " ORDER BY id DESC"
	var tickets []Ticket
	err := withDB(dbPath, func(db *sql.DB) error {
		var err error
		tickets, err = queryTickets(db, sqlText, args...)
		if err != nil {
			return err
		}
		for i := range tickets {
			tickets[i].DisplayID = displayIDFor(tickets[i].ID, tickets[i].Type)
		}
		return nil
	})
	if err != nil {
		return nil, err
	}
	return tickets, nil
}

// BallMap is the static part of ball ownership: which states mean 'a human
// gate waits'. Value "reporter" = the ticket reporter holds the ball;
// "approvers" = all actors with role approver. Machine states
// (implementing/reviewing/...) are absent on purpose: agents poll by state
// directly, they don't need resolution.
func BallMap() map[string]string {
	return map[string]string{
		"awaiting-acceptance": "reporter",
		"awaiting-approval":   "approvers",
	}
}

// TicketsWaitingOn returns tickets whose ball is in `actor`'s court right
// now:
//   - awaiting-acceptance and actor is the reporter
//   - awaiting-approval and actor has role approver
//   - bounced back to 'new' for more info (latest transition target is new)
//     and actor is the reporter
//
// Agents never appear here — their ball IS the state filter.
func TicketsWaitingOn(dbPath, actor string) ([]Ticket, error) {
	var out []Ticket
	err := withDB(dbPath, func(db *sql.DB) error {
		tickets, err := queryTickets(db,
			"SELECT "+ticketCols+" FROM tickets WHERE state IN ('awaiting-acceptance', 'awaiting-approval', 'new')")
		if err != nil {
			return err
		}
		var role sql.NullString
		if err := db.QueryRow("SELECT role FROM actors WHERE name = ?", actor).Scan(&role); err != nil && err != sql.ErrNoRows {
			return err
		}
		isApprover := role.Valid && role.String == "approver"

		for _, r := range tickets {
			mine := false
			if r.State == "awaiting-acceptance" && r.Reporter == actor {
				mine = true
			} else if r.State == "awaiting-approval" && isApprover {
				mine = true
			} else if r.State == "new" && r.Reporter == actor {
				// fresh intake is nobody's 'ball' for the reporter — but a bounce-back is:
				var last sql.NullString
				err := db.QueryRow(
					"SELECT to_state FROM events WHERE ticket_id = ? AND kind = 'transition'"+
						" ORDER BY id DESC LIMIT 1", r.ID).Scan(&last)
				if err != nil && err != sql.ErrNoRows {
					return err
				}
				if last.Valid && last.String == "new" {
					mine = true
				}
			}
			if mine {
				r.DisplayID = displayIDFor(r.ID, r.Type)
				out = append(out, r)
			}
		}
		return nil
	})
	if err != nil {
		return nil, err
	}
	return out, nil
}

// Activity is the pulse entry for one ticket: who touched it last and when.
type Activity struct {
	ActorKind string
	Ts        string
	Age       int // seconds since the event, computed at query time
}

// RecentActivity returns {ticket_id: activity} for tickets whose latest
// event is younger than `minutes` — the raw material for the wallboard's
// pulse LEDs.
func RecentActivity(dbPath string, minutes int) (map[int64]Activity, error) {
	type row struct {
		ticketID  int64
		actorKind string
		ts        string
	}
	var rows []row
	err := withDB(dbPath, func(db *sql.DB) error {
		rs, err := db.Query(
			"SELECT e.ticket_id, e.actor_kind, e.ts FROM events e" +
				" JOIN (SELECT ticket_id, MAX(id) AS mid FROM events GROUP BY ticket_id) m" +
				" ON e.ticket_id = m.ticket_id AND e.id = m.mid")
		if err != nil {
			return err
		}
		defer rs.Close()
		for rs.Next() {
			var r row
			if err := rs.Scan(&r.ticketID, &r.actorKind, &r.ts); err != nil {
				return err
			}
			rows = append(rows, r)
		}
		return rs.Err()
	})
	if err != nil {
		return nil, err
	}
	now := time.Now().Unix()
	cutoff := now - int64(minutes)*60
	out := map[int64]Activity{}
	for _, r := range rows {
		ts, ok := parseLocalSeconds(r.ts)
		if !ok {
			continue
		}
		if ts >= cutoff {
			out[r.ticketID] = Activity{ActorKind: r.actorKind, Ts: r.ts, Age: int(now - ts)}
		}
	}
	return out, nil
}

// RecentlyClosed returns tickets closed within `days`, newest closure
// first — the board's Done column. Closure time is derived from the ledger
// (latest transition into closed), never stored.
func RecentlyClosed(dbPath string, days int) ([]Ticket, error) {
	rows, err := TicketsInStates(dbPath, []string{"closed"})
	if err != nil {
		return nil, err
	}
	now := time.Now().Unix()
	cutoff := now - int64(days)*86400
	var out []Ticket
	for _, r := range rows {
		ts, ok := parseLocalSeconds(r.StateSince)
		if !ok {
			continue
		}
		if ts >= cutoff {
			out = append(out, r)
		}
	}
	sort.SliceStable(out, func(i, j int) bool { return out[i].StateSince > out[j].StateSince })
	return out, nil
}

// parseLocalSeconds mirrors Python time.mktime(time.strptime(ts[:19],
// "%Y-%m-%dT%H:%M:%S")): local-time parse of the second-precision prefix,
// false on anything unparseable (caller skips the row).
func parseLocalSeconds(ts string) (int64, bool) {
	s := ts
	if len(s) > 19 {
		s = s[:19]
	}
	t, err := time.ParseInLocation("2006-01-02T15:04:05", s, time.Local)
	if err != nil {
		return 0, false
	}
	return t.Unix(), true
}
