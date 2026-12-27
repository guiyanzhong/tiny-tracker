package main

// Bearer token tests ported from tests/test_tracker.py, plus one
// cross-language compatibility test: a token minted by the Python
// original must verify here.

import (
	"database/sql"
	"strings"
	"testing"
)

func TestTokenLifecycle(t *testing.T) {
	db := newTestDB(t)
	tok, err := CreateToken(db, "alice", "human", "phone")
	if err != nil {
		t.Fatal(err)
	}
	if !strings.HasPrefix(tok, "ttk_") {
		t.Fatalf("token = %q", tok)
	}
	// minting registers the actor immediately — no first-act required
	actors, err := ListActors(db)
	if err != nil {
		t.Fatal(err)
	}
	found := false
	for _, a := range actors {
		if a.Name == "alice" {
			found = true
		}
	}
	if !found {
		t.Fatal("alice not registered by token minting")
	}
	if a, k, ok, err := VerifyToken(db, tok); err != nil || !ok || a != "alice" || k != "human" {
		t.Fatalf("verify = (%q, %q, %v, %v)", a, k, ok, err)
	}
	if _, _, ok, err := VerifyToken(db, "ttk_deadbeef"); err != nil || ok {
		t.Fatalf("deadbeef verifies: %v %v", ok, err)
	}
	if _, _, ok, err := VerifyToken(db, ""); err != nil || ok {
		t.Fatalf("empty verifies: %v %v", ok, err)
	}
	tokens, err := ListTokens(db)
	if err != nil {
		t.Fatal(err)
	}
	ok(t, RevokeToken(db, tokens[0].ID))
	if _, _, ok, err := VerifyToken(db, tok); err != nil || ok {
		t.Fatalf("revoked token still opens doors: %v %v", ok, err)
	}
	// several live tokens per actor, independently revocable
	t2, err := CreateToken(db, "alice", "human", "laptop")
	if err != nil {
		t.Fatal(err)
	}
	if a, k, ok, err := VerifyToken(db, t2); err != nil || !ok || a != "alice" || k != "human" {
		t.Fatalf("second token verify = (%q, %q, %v, %v)", a, k, ok, err)
	}
}

func TestVerifyTokenForgivesPasteJunk(t *testing.T) {
	db := newTestDB(t)
	tok, err := CreateToken(db, "alice", "human", "phone")
	if err != nil {
		t.Fatal(err)
	}
	// tokens travel through markdown/chat/rendered HTML before being pasted —
	// the door must forgive the debris of the journey
	junk := []string{
		"`" + tok + "`",        // backticks
		"  " + tok + "\u3000",  // full-width space
		tok + "\u200b",         // zero-width space
		"token: " + tok + "\n", // prose + newline
	}
	for _, paste := range junk {
		if a, k, ok, err := VerifyToken(db, paste); err != nil || !ok || a != "alice" || k != "human" {
			t.Fatalf("paste %q verifies = (%q, %q, %v, %v)", paste, a, k, ok, err)
		}
	}
	// but truncation is unforgivable — a partial key is not the key
	if _, _, ok, err := VerifyToken(db, tok[:len(tok)-1]); err != nil || ok {
		t.Fatalf("truncated tail verifies: %v %v", ok, err)
	}
	if _, _, ok, err := VerifyToken(db, tok[1:]); err != nil || ok {
		t.Fatalf("truncated head verifies: %v %v", ok, err)
	}
}

func TestTokenMintingStampsActorKind(t *testing.T) {
	db := newTestDB(t)
	if _, err := CreateToken(db, "devin-bot", "agent", "ci"); err != nil {
		t.Fatal(err)
	}
	if _, err := CreateToken(db, "alice", "human", "phone"); err != nil {
		t.Fatal(err)
	}
	actors, err := ListActors(db)
	if err != nil {
		t.Fatal(err)
	}
	kinds := map[string]string{}
	for _, a := range actors {
		kinds[a.Name] = a.Kind
	}
	if kinds["devin-bot"] != "agent" {
		t.Fatalf("devin-bot kind = %q", kinds["devin-bot"])
	}
	if kinds["alice"] != "human" {
		t.Fatalf("alice kind = %q", kinds["alice"])
	}
}

// TestTokenPythonCompatibility pins the cross-language contract: this row
// (token + sha256) was produced by Python's create_token —
// secrets.token_hex(20) + hashlib.sha256(token.encode()).hexdigest().
// If the Go hash/format ever drifts, this fails.
func TestTokenPythonCompatibility(t *testing.T) {
	const pyToken = "ttk_6a705b660397b8d473f52edee8c0a9394eb5848f"
	const pyHash = "4ac070561c9234666561b3f2752ecd8fa721aa21a79451cc6c42ab5b36a8ae70"
	db := newTestDB(t)
	err := withTx(db, func(tx *sql.Tx) error {
		_, err := tx.Exec(
			"INSERT INTO tokens (prefix, token_hash, actor, actor_kind, label, created_at) VALUES (?,?,?,?,?,?)",
			pyToken[:12], pyHash, "py-user", "human", "python-minted", nowISO())
		return err
	})
	if err != nil {
		t.Fatal(err)
	}
	a, k, ok, err := VerifyToken(db, pyToken)
	if err != nil || !ok || a != "py-user" || k != "human" {
		t.Fatalf("python-minted token verify = (%q, %q, %v, %v)", a, k, ok, err)
	}
}
