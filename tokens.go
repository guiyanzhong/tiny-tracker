package main

// Bearer tokens: verified identity at the shell. A token is shown once at
// creation; the db holds only its sha256. Several tokens per actor (one
// per device/bot) — revoke the lost one, the others keep working.
// Revocation never rewrites the ledger: past events stay attributed to the
// actor, the token just stops opening doors.
//
// Format is identical to the Python original: "ttk_" + 40 lowercase hex
// chars (secrets.token_hex(20) / crypto/rand+hex), sha256 hex digest at
// rest — a token minted by Python verifies here and vice versa.

import (
	"crypto/rand"
	"crypto/sha256"
	"database/sql"
	"encoding/hex"
	"errors"
	"fmt"
	"regexp"
	"strings"
)

var tokenShape = regexp.MustCompile(`ttk_[0-9a-f]{40}`)

// CreateToken mints a bearer token bound to actor and returns the
// plaintext token — the ONLY time it is ever visible. Store it or lose it.
func CreateToken(dbPath, actor, actorKind, label string) (string, error) {
	actor = strings.TrimSpace(actor)
	if actor == "" {
		return "", TrackerError("actor is required")
	}
	if actorKind != "human" && actorKind != "agent" {
		return "", TrackerError(fmt.Sprintf("actor_kind must be human/agent, got %s", pyRepr(actorKind)))
	}
	raw := make([]byte, 20)
	if _, err := rand.Read(raw); err != nil {
		return "", err
	}
	token := "ttk_" + hex.EncodeToString(raw)
	sum := sha256.Sum256([]byte(token))
	tokenHash := hex.EncodeToString(sum[:])
	err := withTx(dbPath, func(tx *sql.Tx) error {
		// minting a token IS the birth certificate of an identity — register
		// the actor right here instead of waiting for their first event
		if _, err := tx.Exec("INSERT OR IGNORE INTO actors (name, kind, first_seen) VALUES (?, ?, ?)",
			actor, actorKind, nowISO()); err != nil {
			return err
		}
		_, err := tx.Exec(
			"INSERT INTO tokens (prefix, token_hash, actor, actor_kind, label, created_at) VALUES (?,?,?,?,?,?)",
			token[:12], tokenHash, actor, actorKind, label, nowISO())
		return err
	})
	if err != nil {
		return "", err
	}
	return token, nil
}

// CanonicalToken extracts the canonical `ttk_<40 hex>` shape from a paste,
// or "" if absent. Single source for both verification and anything that
// stores/re-serves the token (cookie) — the raw paste must never be
// persisted as-is.
func CanonicalToken(token string) string {
	return tokenShape.FindString(token)
}

// VerifyToken returns (actor, actor_kind) for a live token, else ok=false.
// Constant-shape lookup: unknown, revoked and malformed tokens are
// indistinguishable.
//
// Forgiving at the door: tokens travel through markdown docs, chat apps
// and rendered HTML before being pasted back — they pick up backticks,
// zero-width spaces, full-width whitespace, surrounding prose. Anything
// byte-exact is user-hostile here, so we extract the canonical shape from
// whatever arrived instead of demanding it byte-for-byte.
func VerifyToken(dbPath, token string) (actor, actorKind string, ok bool, err error) {
	canon := CanonicalToken(token)
	if canon == "" {
		return "", "", false, nil
	}
	sum := sha256.Sum256([]byte(canon))
	h := hex.EncodeToString(sum[:])
	err = withDB(dbPath, func(db *sql.DB) error {
		return db.QueryRow(
			"SELECT actor, actor_kind FROM tokens WHERE token_hash = ? AND revoked_at = ''", h,
		).Scan(&actor, &actorKind)
	})
	if errors.Is(err, sql.ErrNoRows) {
		return "", "", false, nil
	}
	if err != nil {
		return "", "", false, err
	}
	return actor, actorKind, true, nil
}

// TokenInfo mirrors one row of `tokens` (the secret itself is never stored).
type TokenInfo struct {
	ID        int64
	Prefix    string
	Actor     string
	ActorKind string
	Label     string
	CreatedAt string
	RevokedAt string
}

// ListTokens returns every token row ordered by id.
func ListTokens(dbPath string) ([]TokenInfo, error) {
	var out []TokenInfo
	err := withDB(dbPath, func(db *sql.DB) error {
		rows, err := db.Query(
			"SELECT id, prefix, actor, actor_kind, label, created_at, revoked_at" +
				" FROM tokens ORDER BY id")
		if err != nil {
			return err
		}
		defer rows.Close()
		for rows.Next() {
			var t TokenInfo
			if err := rows.Scan(&t.ID, &t.Prefix, &t.Actor, &t.ActorKind, &t.Label, &t.CreatedAt, &t.RevokedAt); err != nil {
				return err
			}
			out = append(out, t)
		}
		return rows.Err()
	})
	return out, err
}

// RevokeToken marks a live token revoked; unknown/already-revoked ids error.
func RevokeToken(dbPath string, tokenID int64) error {
	return withTx(dbPath, func(tx *sql.Tx) error {
		res, err := tx.Exec(
			"UPDATE tokens SET revoked_at = ? WHERE id = ? AND revoked_at = ''",
			nowISO(), tokenID)
		if err != nil {
			return err
		}
		n, err := res.RowsAffected()
		if err != nil {
			return err
		}
		if n == 0 {
			return TrackerError(fmt.Sprintf("token %d not found or already revoked", tokenID))
		}
		return nil
	})
}
