package main

import (
	"flag"
	"fmt"
	"log"
	"net/http"
	"os"
	"path/filepath"
	"time"

	"polycarbonate/internal/api"
	"polycarbonate/internal/journal"
	"polycarbonate/internal/scan"
	"polycarbonate/internal/store"
)

// version is set by the build (see the Makefile); a plain `go build` says "dev".
var version = "dev"

func main() {
	var (
		showVer  = flag.Bool("version", false, "print the version and exit")
		addr     = flag.String("addr", ":8080", "listen address")
		dataDir  = flag.String("data", "/var/lib/polycarbonate", "state directory (db + art cache)")
		library  = flag.String("library", "/srv/music", "music library root")
		webDir   = flag.String("web", "", "serve web UI from this directory instead of embedded assets")
		initPass = flag.String("initial-password", os.Getenv("POLYCARBONATE_INITIAL_PASSWORD"), "password for the seeded account; only used the first time, when the account is absent")
	)
	flag.Parse()
	if *showVer {
		fmt.Println("polycarbonated", version)
		return
	}

	artDir := filepath.Join(*dataDir, "art")
	if err := os.MkdirAll(artDir, 0o755); err != nil {
		log.Fatal(err)
	}
	st, err := store.Open(filepath.Join(*dataDir, "polycarbonate.db"))
	if err != nil {
		log.Fatal(err)
	}
	// Account maintenance from the shell (also the way back in if every admin
	// password is lost):  polycarbonated -data DIR user list|add|role|passwd|del ...
	if flag.Arg(0) == "user" {
		os.Exit(userCommand(st, flag.Args()[1:]))
	}
	// API tokens (for an MCP client or a script):  polycarbonated -data DIR token list|add|del ...
	if flag.Arg(0) == "token" {
		os.Exit(tokenCommand(st, flag.Args()[1:]))
	}
	// Album ownership:  polycarbonated -data DIR owner            (who owns how much)
	//                   polycarbonated -data DIR owner claim NAME (NAME takes every album that has no owner yet)
	// There is no default owner: albums added later are unowned until claimed.
	if flag.Arg(0) == "owner" {
		if flag.Arg(1) == "claim" && flag.Arg(2) != "" {
			n, err := st.AssignUnowned(flag.Arg(2))
			if err != nil {
				fmt.Fprintln(os.Stderr, "error: no such account:", flag.Arg(2))
				os.Exit(1)
			}
			fmt.Printf("%s now owns %d more albums\n", flag.Arg(2), n)
		} else if flag.Arg(1) != "" {
			fmt.Fprintln(os.Stderr, "usage: owner | owner claim NAME")
			os.Exit(2)
		}
		counts, none, err := st.OwnerCounts()
		if err != nil {
			fmt.Fprintln(os.Stderr, "error:", err)
			os.Exit(1)
		}
		for name, c := range counts {
			fmt.Printf("%-24s %d\n", name, c)
		}
		fmt.Printf("%-24s %d\n", "(no owner)", none)
		os.Exit(0)
	}
	sc := scan.New(st, *library, artDir)
	if st.ReleaseCount() == 0 {
		log.Print("catalog empty, starting initial scan")
		sc.Start()
	}
	jl := journal.Open(filepath.Join(*dataDir, "journal.jsonl"))
	srv := api.New(st, sc, jl, *webDir, *initPass)
	thumbDir := filepath.Join(*dataDir, "thumbs")
	if err := os.MkdirAll(thumbDir, 0o700); err != nil {
		log.Printf("thumb cache disabled: %v", err)
	} else {
		srv.SetThumbDir(thumbDir)
	}

	transDir := filepath.Join(*dataDir, "transcodes")
	if err := os.MkdirAll(transDir, 0o700); err != nil {
		log.Printf("transcode cache disabled: %v", err)
	} else {
		srv.SetTranscodeDir(transDir)
	}

	server := &http.Server{
		Addr:              *addr,
		Handler:           srv,
		ReadHeaderTimeout: 10 * time.Second,
		ReadTimeout:       30 * time.Second,
		IdleTimeout:       120 * time.Second,
		MaxHeaderBytes:    1 << 16, // 64 KiB
		// Deliberately no WriteTimeout: audio streams are long-lived.
	}
	log.Printf("polycarbonate listening on %s (library %s, data %s)", *addr, *library, *dataDir)
	log.Fatal(server.ListenAndServe())
}

func userCommand(st *store.Store, args []string) int {
	usage := func() int {
		fmt.Fprintln(os.Stderr, `usage:
  user list
  user add NAME ROLE [PASSWORD]     ROLE: playback | library | admin
  user role NAME ROLE
  user passwd NAME PASSWORD
  user del NAME
A blank password is only accepted for playback accounts (e.g. a guest).`)
		return 2
	}
	fail := func(err error) int { fmt.Fprintln(os.Stderr, "error:", err); return 1 }
	if len(args) == 0 {
		return usage()
	}
	arg := func(i int) string {
		if i < len(args) {
			return args[i]
		}
		return ""
	}
	checkPass := func(pass, role string) error {
		if role != api.RolePlayback && len(pass) < 8 {
			return fmt.Errorf("password must be at least 8 characters for %s accounts", role)
		}
		return nil
	}
	switch args[0] {
	case "list":
		users, err := st.ListUsers()
		if err != nil {
			return fail(err)
		}
		for _, u := range users {
			fmt.Printf("%-24s %s\n", u.Username, u.Role)
		}
	case "add":
		name, role, pass := arg(1), arg(2), arg(3)
		if name == "" || !api.ValidRole(role) {
			return usage()
		}
		if err := checkPass(pass, role); err != nil {
			return fail(err)
		}
		if _, _, _, err := st.UserRecord(name); err == nil {
			return fail(fmt.Errorf("account %q already exists", name))
		}
		hash, err := api.HashPassword(pass)
		if err != nil {
			return fail(err)
		}
		if err := st.CreateUser(name, hash, role, time.Now().Unix()); err != nil {
			return fail(err)
		}
		fmt.Printf("created %s (%s)\n", name, role)
	case "role":
		id, _, _, err := st.UserRecord(arg(1))
		if err != nil || !api.ValidRole(arg(2)) {
			return usage()
		}
		if err := st.SetUserRole(id, arg(2)); err != nil {
			return fail(err)
		}
		fmt.Printf("%s is now %s\n", arg(1), arg(2))
	case "passwd":
		id, _, role, err := st.UserRecord(arg(1))
		if err != nil {
			return fail(fmt.Errorf("no such account"))
		}
		if err := checkPass(arg(2), role); err != nil {
			return fail(err)
		}
		hash, err := api.HashPassword(arg(2))
		if err != nil {
			return fail(err)
		}
		if err := st.UpdateUserPassword(id, hash); err != nil {
			return fail(err)
		}
		st.DeleteUserSessions(id)
		fmt.Printf("password set for %s; its sessions were signed out\n", arg(1))
	case "del":
		id, _, _, err := st.UserRecord(arg(1))
		if err != nil {
			return fail(fmt.Errorf("no such account"))
		}
		if err := st.DeleteUser(id); err != nil {
			return fail(err)
		}
		fmt.Printf("deleted %s\n", arg(1))
	default:
		return usage()
	}
	return 0
}

func tokenCommand(st *store.Store, args []string) int {
	usage := func() int {
		fmt.Fprintln(os.Stderr, `usage:
  token list
  token add NAME ROLE [ACCOUNT] [DAYS]   ROLE: playback | library | admin; ACCOUNT: who it acts as (default: the first admin); DAYS: 0 = never expires
  token del ID
The token is printed once, by "add"; only its hash is stored.`)
		return 2
	}
	fail := func(err error) int { fmt.Fprintln(os.Stderr, "error:", err); return 1 }
	arg := func(i int) string {
		if i < len(args) {
			return args[i]
		}
		return ""
	}
	when := func(t int64) string {
		if t == 0 {
			return "never"
		}
		return time.Unix(t, 0).Format("2006-01-02 15:04")
	}
	switch arg(0) {
	case "list":
		toks, err := st.ListAPITokens()
		if err != nil {
			return fail(err)
		}
		fmt.Printf("%-4s %-28s %-9s %-18s %-17s %-17s %s\n", "ID", "NAME", "ROLE", "ACCOUNT", "LAST USED", "EXPIRES", "ENDS IN")
		for _, t := range toks {
			fmt.Printf("%-4d %-28s %-9s %-18s %-17s %-17s …%s\n", t.ID, t.Name, t.Role, t.Username, when(t.LastUsed), when(t.ExpiresAt), t.Hint)
		}
	case "add":
		name, role, acct := arg(1), arg(2), arg(3)
		if name == "" || !api.ValidRole(role) {
			return usage()
		}
		if acct == "" {
			users, err := st.ListUsers()
			if err != nil {
				return fail(err)
			}
			for _, u := range users {
				if u.Role == api.RoleAdmin {
					acct = u.Username
					break
				}
			}
		}
		uid, _, urole, err := st.UserRecord(acct)
		if err != nil {
			return fail(fmt.Errorf("no such account %q", acct))
		}
		if !api.RoleAtMost(role, urole) {
			return fail(fmt.Errorf("%s is a %s account; a token for it can't carry more than that", acct, urole))
		}
		days := 0
		if arg(4) != "" {
			if _, err := fmt.Sscanf(arg(4), "%d", &days); err != nil || days < 0 {
				return usage()
			}
		}
		tok, hash, hint, err := api.NewAPIToken()
		if err != nil {
			return fail(err)
		}
		now := time.Now()
		var exp int64
		if days > 0 {
			exp = now.Add(time.Duration(days) * 24 * time.Hour).Unix()
		}
		if _, err := st.CreateAPIToken(name, hash, hint, uid, role, now.Unix(), exp); err != nil {
			return fail(err)
		}
		fmt.Fprintf(os.Stderr, "created token %q (%s, acting as %s, expires %s). It is shown once:\n", name, role, acct, when(exp))
		fmt.Println(tok)
	case "del":
		var id int64
		if _, err := fmt.Sscanf(arg(1), "%d", &id); err != nil {
			return usage()
		}
		found, err := st.DeleteAPIToken(id)
		if err != nil {
			return fail(err)
		}
		if !found {
			return fail(fmt.Errorf("no such token"))
		}
		fmt.Printf("revoked token %d\n", id)
	default:
		return usage()
	}
	return 0
}
