package api

import (
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	"net/http"
	"strconv"
	"strings"
	"time"

	"polycarbonate/internal/store"
)

// API tokens: credentials for programs. Anyone signed in can mint one for
// their own account, at their own access level or below; an admin can mint
// one for any account (here, or with `polycarbonated token add`). The token
// is shown once and only its hash is kept. A token
// is sent like a session ("Authorization: Bearer pct_..."), passes through the
// same gate as everything else, and can be revoked at any time.
//
// What a token can never do, whatever its level: manage accounts, passwords or
// tokens. Those stay with people who are signed in.

const tokenPrefix = "pct_"

// NewAPIToken makes a token and the hash and hint to store for it.
func NewAPIToken() (token, hash, hint string, err error) {
	raw, err := newToken()
	if err != nil {
		return "", "", "", err
	}
	token = tokenPrefix + raw
	return token, hashAPIToken(token), token[len(token)-4:], nil
}

func hashAPIToken(token string) string {
	sum := sha256.Sum256([]byte(token))
	return hex.EncodeToString(sum[:])
}

// tokenAccount resolves an API token to the account it acts as. The level is
// the token's, capped by the account's current one (an account that has since
// been lowered takes its tokens down with it).
func (s *Server) tokenAccount(tok string) (account, bool) {
	if !strings.HasPrefix(tok, tokenPrefix) {
		return account{}, false
	}
	_, uid, name, userRole, tokRole, ok := s.st.APITokenAccount(hashAPIToken(tok), time.Now().Unix())
	if !ok {
		return account{}, false
	}
	role := tokRole
	if roleRank(userRole) < roleRank(role) {
		role = userRole
	}
	return account{id: uid, name: name, role: role, token: tok, viaToken: true}, true
}

// tokenForbidden: routes no API token may use.
func tokenForbidden(method, path string) bool {
	seg := strings.Split(strings.Trim(strings.TrimPrefix(path, "/api/"), "/"), "/")
	switch seg[0] {
	case "users", "tokens", "password", "logout":
		return true
	}
	return false
}

func (s *Server) tokenRoutes() {
	s.route("GET /api/tokens", s.listTokens)
	s.route("POST /api/tokens", s.createToken)
	s.route("DELETE /api/tokens/{id}", s.deleteToken)
}

func (s *Server) listTokens(w http.ResponseWriter, r *http.Request) {
	toks, err := s.st.ListAPITokens()
	if err != nil {
		httpErr(w, 500, err)
		return
	}
	// An admin sees every token; everyone else, their own.
	if me := caller(r); me.role != RoleAdmin {
		mine := toks[:0]
		for _, t := range toks {
			if t.Username == me.name {
				mine = append(mine, t)
			}
		}
		toks = mine
	}
	if toks == nil {
		toks = []store.APIToken{}
	}
	writeJSON(w, toks)
}

// createToken: {"name": "...", "role": "playback|library|admin", "username": "" (default: the caller),
// "expiresDays": 0 (default: never)}. The reply is the only time the token itself is shown.
func (s *Server) createToken(w http.ResponseWriter, r *http.Request) {
	var req struct {
		Name        string `json:"name"`
		Role        string `json:"role"`
		Username    string `json:"username"`
		ExpiresDays int    `json:"expiresDays"`
	}
	if readBody(r, &req) != nil {
		httpErr(w, 400, fmt.Errorf("bad request"))
		return
	}
	name := strings.TrimSpace(req.Name)
	if name == "" || len(name) > 80 {
		httpErr(w, 400, fmt.Errorf("give the token a name (what will use it)"))
		return
	}
	if !ValidRole(req.Role) {
		httpErr(w, 400, fmt.Errorf("role must be playback, library or admin"))
		return
	}
	me := caller(r)
	uid, uname, urole := me.id, me.name, me.role
	if u := strings.TrimSpace(req.Username); u != "" && u != me.name {
		if me.role != RoleAdmin {
			httpErr(w, http.StatusForbidden, fmt.Errorf("a token can only be made for your own account"))
			return
		}
		id, _, role, err := s.st.UserRecord(u)
		if err != nil {
			httpErr(w, 404, fmt.Errorf("no such account"))
			return
		}
		uid, uname, urole = id, u, role
	}
	// A shared, blank-password account (a guest) belongs to nobody in
	// particular: only an admin gives it tokens.
	if me.role != RoleAdmin {
		if _, hash, _, err := s.st.UserRecord(me.name); err != nil || sharedAccount(hash) {
			httpErr(w, http.StatusForbidden, fmt.Errorf("this is a shared account; an admin can make a token for it"))
			return
		}
	}
	if roleRank(req.Role) > roleRank(urole) {
		httpErr(w, 400, fmt.Errorf("%s is a %s account; a token for it can't carry more than that", uname, urole))
		return
	}
	if req.ExpiresDays < 0 || req.ExpiresDays > 3650 {
		httpErr(w, 400, fmt.Errorf("expiresDays must be between 0 (never) and 3650"))
		return
	}
	tok, hash, hint, err := NewAPIToken()
	if err != nil {
		httpErr(w, 500, err)
		return
	}
	now := time.Now()
	var exp int64
	if req.ExpiresDays > 0 {
		exp = now.Add(time.Duration(req.ExpiresDays) * 24 * time.Hour).Unix()
	}
	id, err := s.st.CreateAPIToken(name, hash, hint, uid, req.Role, now.Unix(), exp)
	if err != nil {
		httpErr(w, 500, err)
		return
	}
	writeJSON(w, map[string]any{"id": id, "name": name, "username": uname, "role": req.Role, "expiresAt": exp, "token": tok})
}

func (s *Server) deleteToken(w http.ResponseWriter, r *http.Request) {
	id, err := strconv.ParseInt(r.PathValue("id"), 10, 64)
	if err != nil {
		httpErr(w, 400, fmt.Errorf("bad id"))
		return
	}
	// Someone who is not an admin revokes only their own (anyone else's reads as absent).
	if me := caller(r); me.role != RoleAdmin {
		if owner, ok := s.st.APITokenOwner(id); !ok || owner != me.id {
			httpErr(w, 404, fmt.Errorf("no such token"))
			return
		}
	}
	found, err := s.st.DeleteAPIToken(id)
	if err != nil {
		httpErr(w, 500, err)
		return
	}
	if !found {
		httpErr(w, 404, fmt.Errorf("no such token"))
		return
	}
	writeJSON(w, map[string]bool{"ok": true})
}
