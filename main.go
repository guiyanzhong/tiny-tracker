package main

// Operator CLI + server entrypoint. The two Python entrypoints (app.py for
// the server, tracker.py for the CLI, notify_gates.py for the cron nudge)
// fold into one binary:
//
//	tiny-tracker                      # serve (mirrors: python app.py)
//	tiny-tracker serve [--db --host --port]
//	tiny-tracker token-create --actor alice --kind human --label laptop
//	tiny-tracker token-list
//	tiny-tracker token-revoke 3
//	tiny-tracker actor-set --name boss --role approver --email b@x.com
//	tiny-tracker actor-list
//	tiny-tracker actor-remove alice
//	tiny-tracker notify-gates         # cron email nudge
//
// Token administration is a CLI, not a web UI: minting a key is an operator
// act performed on the host, not a self-service feature.

import (
	"context"
	"errors"
	"flag"
	"fmt"
	"net/http"
	"os"
	"os/signal"
	"syscall"
)

func main() {
	if len(os.Args) < 2 {
		serveCLI(os.Args[1:])
		return
	}
	cmd, args := os.Args[1], os.Args[2:]
	switch cmd {
	case "serve":
		serveCLI(args)
	case "token-create":
		tokenCreateCLI(args)
	case "token-list":
		tokenListCLI(args)
	case "token-revoke":
		tokenRevokeCLI(args)
	case "actor-set":
		actorSetCLI(args)
	case "actor-list":
		actorListCLI(args)
	case "actor-remove":
		actorRemoveCLI(args)
	case "notify-gates":
		db := flagSubDB(args)
		if err := InitDB(db); err != nil {
			fmt.Fprintf(os.Stderr, "error: %v\n", err)
			os.Exit(1)
		}
		os.Exit(notifyGatesMain(db))
	case "help", "-h", "--help":
		usage()
	default:
		fmt.Fprintf(os.Stderr, "unknown command %q\n\n", cmd)
		usage()
		os.Exit(2)
	}
}

func usage() {
	fmt.Print(`tiny-tracker — ledger-first ticket hub

usage: tiny-tracker [command]

  serve                 start the web server (default when no command is given)
                        --db, --host, --port override TRACKER_DB/TRACKER_HOST/TRACKER_PORT
  token-create          mint a token (shown once): --actor NAME [--kind human|agent] [--label L]
  token-list            list tokens
  token-revoke ID       revoke a token
  actor-set             create/update actor config: --name NAME [--email E] [--role member|approver] [--kind human|agent]
  actor-list            list actors
  actor-remove NAME     delete actor config row (ledger untouched)
  notify-gates          cron email nudge for human-gate tickets (SMTP_* env)

all commands accept --db PATH (default $TRACKER_DB or ~/.tiny-tracker/tracker.db)
`)
}

// flagSubDB scans the leading flags shared by every subcommand for --db.
func flagSubDB(args []string) string {
	db := resolveDBPath()
	for i := 0; i < len(args)-1; i++ {
		if args[i] == "--db" {
			db = args[i+1]
			break
		}
	}
	return db
}

// flagSet builds a FlagSet with the common --db flag.
func flagSet(name string) (*flag.FlagSet, *string) {
	fs := flag.NewFlagSet(name, flag.ExitOnError)
	db := fs.String("db", resolveDBPath(), "database file ($TRACKER_DB or ~/.tiny-tracker/tracker.db)")
	return fs, db
}

// ---------- serve ----------

func serveCLI(args []string) {
	fs := flag.NewFlagSet("serve", flag.ExitOnError)
	db := fs.String("db", resolveDBPath(), "database file ($TRACKER_DB or ~/.tiny-tracker/tracker.db)")
	host := fs.String("host", envOr("TRACKER_HOST", "127.0.0.1"), "listen host ($TRACKER_HOST)")
	port := fs.Int("port", intEnvOr("TRACKER_PORT", 8901), "listen port ($TRACKER_PORT)")
	fs.Parse(args)

	if err := InitDB(*db); err != nil {
		fmt.Fprintf(os.Stderr, "error: init db: %v\n", err)
		os.Exit(1)
	}
	s := &Server{DB: *db}
	addr := fmt.Sprintf("%s:%d", *host, *port)
	fmt.Printf("tiny-tracker on http://%s  (db: %s)\n", addr, *db)

	srv := &http.Server{Addr: addr, Handler: s.routes()}
	errc := make(chan error, 1)
	go func() { errc <- srv.ListenAndServe() }()

	sig := make(chan os.Signal, 1)
	signal.Notify(sig, os.Interrupt, syscall.SIGTERM)
	select {
	case err := <-errc:
		if !errors.Is(err, http.ErrServerClosed) {
			fmt.Fprintf(os.Stderr, "error: %v\n", err)
			os.Exit(1)
		}
	case got := <-sig:
		fmt.Printf("\nshutting down (%v)\n", got)
		srv.Shutdown(context.Background())
	}
}

func envOr(key, def string) string {
	if v := os.Getenv(key); v != "" {
		return v
	}
	return def
}

func intEnvOr(key string, def int) int {
	if v := os.Getenv(key); v != "" {
		var n int
		if _, err := fmt.Sscanf(v, "%d", &n); err == nil {
			return n
		}
	}
	return def
}

// ---------- token / actor commands (mirror tracker.py main()) ----------

func tokenCreateCLI(args []string) {
	fs, db := flagSet("token-create")
	actor := fs.String("actor", "", "actor name (required)")
	kind := fs.String("kind", "human", "human or agent")
	label := fs.String("label", "", "free-form label (which laptop, which CI)")
	fs.Parse(args)
	if *actor == "" {
		fmt.Fprintln(os.Stderr, "error: --actor is required")
		os.Exit(2)
	}
	if err := InitDB(*db); err != nil {
		fmt.Fprintf(os.Stderr, "error: %v\n", err)
		os.Exit(1)
	}
	token, err := CreateToken(*db, *actor, *kind, *label)
	if err != nil {
		fmt.Fprintf(os.Stderr, "error: %v\n", err)
		os.Exit(1)
	}
	fmt.Printf("token for %s (%s) — shown once, store it now:\n%s\n", *actor, *kind, token)
}

func tokenListCLI(args []string) {
	fs, db := flagSet("token-list")
	fs.Parse(args)
	if err := InitDB(*db); err != nil {
		fmt.Fprintf(os.Stderr, "error: %v\n", err)
		os.Exit(1)
	}
	toks, err := ListTokens(*db)
	if err != nil {
		fmt.Fprintf(os.Stderr, "error: %v\n", err)
		os.Exit(1)
	}
	for _, t := range toks {
		flagStr := "live   "
		if t.RevokedAt != "" {
			flagStr = "REVOKED"
		}
		created := t.CreatedAt
		if len(created) > 10 {
			created = created[:10]
		}
		fmt.Printf("%3d %s %s…  %-20s %-6s %s  (created %s)\n",
			t.ID, flagStr, t.Prefix, t.Actor, t.ActorKind, t.Label, created)
	}
}

func tokenRevokeCLI(args []string) {
	fs, db := flagSet("token-revoke")
	fs.Parse(args)
	if fs.NArg() != 1 {
		fmt.Fprintln(os.Stderr, "usage: tiny-tracker token-revoke ID")
		os.Exit(2)
	}
	var id int64
	fmt.Sscanf(fs.Arg(0), "%d", &id)
	if err := InitDB(*db); err != nil {
		fmt.Fprintf(os.Stderr, "error: %v\n", err)
		os.Exit(1)
	}
	if err := RevokeToken(*db, id); err != nil {
		fmt.Printf("error: %v\n", err)
		os.Exit(1)
	}
	fmt.Printf("token %d revoked\n", id)
}

func actorSetCLI(args []string) {
	fs, db := flagSet("actor-set")
	name := fs.String("name", "", "actor name (required)")
	email := fs.String("email", "", "reminder address (optional)")
	role := fs.String("role", "", "member or approver (optional)")
	kind := fs.String("kind", "", "human or agent — issuance only, immutable after (optional)")
	fs.Parse(args)
	if *name == "" {
		fmt.Fprintln(os.Stderr, "error: --name is required")
		os.Exit(2)
	}
	if err := InitDB(*db); err != nil {
		fmt.Fprintf(os.Stderr, "error: %v\n", err)
		os.Exit(1)
	}
	var emailP, roleP, kindP *string
	set := map[string]bool{}
	fs.Visit(func(f *flag.Flag) { set[f.Name] = true })
	if set["email"] {
		emailP = email
	}
	if set["role"] {
		roleP = role
	}
	if set["kind"] {
		kindP = kind
	}
	if err := SetActor(*db, *name, emailP, roleP, kindP); err != nil {
		fmt.Fprintf(os.Stderr, "error: %v\n", err)
		os.Exit(1)
	}
	fmt.Printf("actor %s updated\n", *name)
}

func actorListCLI(args []string) {
	fs, db := flagSet("actor-list")
	fs.Parse(args)
	if err := InitDB(*db); err != nil {
		fmt.Fprintf(os.Stderr, "error: %v\n", err)
		os.Exit(1)
	}
	actors, err := ListActors(*db)
	if err != nil {
		fmt.Fprintf(os.Stderr, "error: %v\n", err)
		os.Exit(1)
	}
	for _, a := range actors {
		email := a.Email
		if email == "" {
			email = "-"
		}
		fmt.Printf("%-16s %-6s %-9s %s\n", a.Name, a.Kind, a.Role, email)
	}
}

func actorRemoveCLI(args []string) {
	fs, db := flagSet("actor-remove")
	fs.Parse(args)
	if fs.NArg() != 1 {
		fmt.Fprintln(os.Stderr, "usage: tiny-tracker actor-remove NAME")
		os.Exit(2)
	}
	name := fs.Arg(0)
	if err := InitDB(*db); err != nil {
		fmt.Fprintf(os.Stderr, "error: %v\n", err)
		os.Exit(1)
	}
	if err := RemoveActor(*db, name); err != nil {
		fmt.Printf("error: %v\n", err)
		os.Exit(1)
	}
	fmt.Printf("actor %s removed (ledger events keep the name forever)\n", name)
}
