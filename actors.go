package main

// Actor config rows: email/role are mutable config; kind is issuance-only.

import (
	"database/sql"
	"errors"
	"fmt"
)

// Actor mirrors one row of `actors` — the config (email/role) for an
// identity, never the ledger's actor strings themselves.
type Actor struct {
	Name      string
	Email     string
	Role      string
	Kind      string
	FirstSeen string
}

// SetActor creates or updates the actor config row. nil pointers mean
// "not provided" (Python None): email/role update only when given; kind is
// issuance-only — a human row must never quietly become an agent row or
// vice versa; reissue under a new name instead (silently ignored on update).
func SetActor(dbPath, name string, email, role, kind *string) error {
	if role != nil && *role != "member" && *role != "approver" {
		return TrackerError(fmt.Sprintf("role must be member/approver, got %s", pyRepr(*role)))
	}
	if kind != nil && *kind != "human" && *kind != "agent" {
		return TrackerError(fmt.Sprintf("kind must be human/agent, got %s", pyRepr(*kind)))
	}
	return withTx(dbPath, func(tx *sql.Tx) error {
		var one int
		err := tx.QueryRow("SELECT 1 FROM actors WHERE name = ?", name).Scan(&one)
		if errors.Is(err, sql.ErrNoRows) {
			e, r, k := "", "member", "human"
			if email != nil {
				e = *email
			}
			if role != nil {
				r = *role
			}
			if kind != nil {
				k = *kind
			}
			_, err := tx.Exec("INSERT INTO actors (name, email, role, kind, first_seen) VALUES (?,?,?,?,?)",
				name, e, r, k, nowISO())
			return err
		}
		if err != nil {
			return err
		}
		if email != nil {
			if _, err := tx.Exec("UPDATE actors SET email = ? WHERE name = ?", *email, name); err != nil {
				return err
			}
		}
		if role != nil {
			if _, err := tx.Exec("UPDATE actors SET role = ? WHERE name = ?", *role, name); err != nil {
				return err
			}
		}
		return nil
	})
}

// RemoveActor deletes the actor ROW (config: email/role). The ledger is
// untouched — past events keep their actor string forever; deletion only
// means 'no live config for this identity'.
func RemoveActor(dbPath, name string) error {
	return withTx(dbPath, func(tx *sql.Tx) error {
		res, err := tx.Exec("DELETE FROM actors WHERE name = ?", name)
		if err != nil {
			return err
		}
		n, err := res.RowsAffected()
		if err != nil {
			return err
		}
		if n == 0 {
			return TrackerError(fmt.Sprintf("actor %s not found", pyRepr(name)))
		}
		return nil
	})
}

// ListActors returns all actor config rows ordered by name.
func ListActors(dbPath string) ([]Actor, error) {
	var out []Actor
	err := withDB(dbPath, func(db *sql.DB) error {
		rows, err := db.Query("SELECT name, email, role, kind, first_seen FROM actors ORDER BY name")
		if err != nil {
			return err
		}
		defer rows.Close()
		for rows.Next() {
			var a Actor
			if err := rows.Scan(&a.Name, &a.Email, &a.Role, &a.Kind, &a.FirstSeen); err != nil {
				return err
			}
			out = append(out, a)
		}
		return rows.Err()
	})
	return out, err
}
