// Auth: every API route requires a signed-in account, and each account has
// one of three access levels:
//
//	playback: browse the library and play it
//	library:  also edit tags/art, match metadata, scan, analyse, rip, manage variants
//	admin:    also manage accounts and server settings
//
// Only /api/ping, /api/login and a share link's own track (/api/share/{token})
// are reachable without a session.
package api

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"log"
	"net"
	"net/http"
	"strconv"
	"strings"
	"sync"
	"time"

	"golang.org/x/crypto/bcrypt"
)

const (
	defaultUser = "admin"
	sessionTTL  = 30 * 24 * time.Hour
)

// Access levels, lowest to highest.
const (
	RolePlayback = "playback"
	RoleLibrary  = "library"
	RoleAdmin    = "admin"
)

func roleRank(role string) int {
	switch role {
	case RolePlayback:
		return 1
	case RoleLibrary:
		return 2
	case RoleAdmin:
		return 3
	}
	return 0
}

// RoleAtMost reports whether role a is no higher than role b.
func RoleAtMost(a, b string) bool { return roleRank(a) <= roleRank(b) }

// ValidRole reports whether role names an access level.
func ValidRole(role string) bool { return roleRank(role) > 0 }

// HashPassword bcrypt-hashes a password (which may be empty, for a guest).
func HashPassword(pass string) (string, error) {
	h, err := bcrypt.GenerateFromPassword([]byte(pass), bcrypt.DefaultCost)
	return string(h), err
}

// account is the signed-in caller, attached to the request by the gate.
type account struct {
	id       int64
	name     string
	role     string
	token    string
	viaToken bool // signed in with an API token rather than a session
}

type ctxKey struct{}

func caller(r *http.Request) account {
	a, _ := r.Context().Value(ctxKey{}).(account)
	return a
}

// requiredRole maps a request to the lowest access level allowed to make it.
// "" means the route is open (no session needed).
func requiredRole(method, path string) string {
	if method == http.MethodOptions || path == "/api/ping" || (path == "/api/login" && method == http.MethodPost) {
		return ""
	}
	seg := strings.Split(strings.Trim(strings.TrimPrefix(path, "/api/"), "/"), "/")
	last := seg[len(seg)-1]
	// A share link's own token is its credential: reading the one track it
	// points at needs no session. (Creating and managing links does.)
	if seg[0] == "share" && !writeMethod(method) {
		return ""
	}
	// Listening parties. Starting one, and the list of one's own, need an
	// account. What happens inside a party is open to its guests as well:
	// those handlers decide for themselves who is asking (an invited
	// account, or a guest holding the key the party gave it).
	if seg[0] == "parties" {
		if len(seg) >= 3 {
			return ""
		}
		return RolePlayback
	}
	if seg[0] == "shares" {
		if last == "revoke" {
			return RoleAdmin // invalidates every outstanding link
		}
		return RoleLibrary
	}
	// Accounts and server settings.
	if seg[0] == "users" || seg[0] == "settings" {
		return RoleAdmin
	}
	// API tokens: any signed-in account keeps its own (the handlers hold an
	// account to its own tokens and its own level; an admin sees them all).
	if seg[0] == "tokens" {
		return RolePlayback
	}
	// A session can always end itself or ask who it is.
	// ...or change its own password (the handler refuses shared, blank-password
	// accounts such as "guest").
	if path == "/api/logout" || path == "/api/me" || path == "/api/password" {
		return RolePlayback
	}
	// An account's own data (settings, saved library, playlists): any signed-in
	// account, playback-only ones included.
	if seg[0] == "me" && len(seg) > 1 && (seg[1] == "settings" || seg[1] == "library" || seg[1] == "names" || seg[1] == "playlists" || seg[1] == "lastfm" || seg[1] == "scrobble") {
		return RolePlayback
	}
	// Things that act on the whole library belong to admins: a full rescan,
	// analysing everything, and merging albums as variants of one another.
	if (seg[0] == "scan" && writeMethod(method)) || seg[0] == "variants" ||
		(seg[0] == "analyze" && writeMethod(method)) {
		return RoleAdmin
	}
	// Everything else that changes something needs a library account. What a
	// library account may change is then narrowed to what it owns (ownerGate).
	if writeMethod(method) {
		return RoleLibrary
	}
	// Reads that are library tooling: they spawn per-track subprocesses, proxy
	// third-party lookups (a CD's identity among them), or dump the whole catalog.
	switch {
	case seg[0] == "cd", seg[0] == "export", seg[0] == "match", seg[0] == "automatch", seg[0] == "uploads", seg[0] == "convertible":
		return RoleLibrary
	case seg[0] == "releases" && len(seg) == 3 &&
		(last == "tags" || last == "artsearch" || last == "match" || last == "journal" || last == "analysis"):
		return RoleLibrary
	}
	return RolePlayback
}

// A bcrypt hash of a random string, compared against on unknown-user logins so
// a missing account costs the same time as a wrong password (no enumeration).
var dummyHash []byte

func init() {
	dummyHash, _ = bcrypt.GenerateFromPassword([]byte("polycarbonate-dummy-"+mustToken()), bcrypt.DefaultCost)
}

// ensureDefaultUser seeds the first admin account on an install that has no
// admin at all. (Not "when the name is missing": a server whose admin goes by
// another name must not grow a second one.) The password comes from
// initialPass (an env/flag at startup); if that's empty, a random one is
// generated and logged once so first boot is usable.
func (s *Server) ensureDefaultUser(initialPass string) {
	users, err := s.st.ListUsers()
	if err != nil {
		log.Printf("auth: listing accounts: %v", err)
		return
	}
	for _, u := range users {
		if u.Role == RoleAdmin {
			return
		}
	}
	if _, _, err := s.st.UserByName(defaultUser); err == nil {
		log.Printf("auth: there is no admin account, and %q exists without admin access; raise an account with `polycarbonated user role NAME admin`", defaultUser)
		return
	}
	pass := initialPass
	generated := false
	if pass == "" {
		pass = mustToken()[:16]
		generated = true
	}
	hash, err := bcrypt.GenerateFromPassword([]byte(pass), bcrypt.DefaultCost)
	if err != nil {
		log.Printf("auth: hashing initial password: %v", err)
		return
	}
	if err := s.st.CreateUser(defaultUser, string(hash), RoleAdmin, time.Now().Unix()); err != nil {
		log.Printf("auth: seeding user: %v", err)
		return
	}
	if generated {
		log.Printf("auth: created user %q with generated password: %s  (change it, it is not shown again)", defaultUser, pass)
	} else {
		log.Printf("auth: created user %q from the supplied initial password", defaultUser)
	}
}

// --- token plumbing ---

func bearer(r *http.Request) string {
	if after, ok := strings.CutPrefix(r.Header.Get("Authorization"), "Bearer "); ok {
		return strings.TrimSpace(after)
	}
	return ""
}

// requireAuth / requireMediaAuth predate the central gate, which now
// authenticates every API request; they remain as explicit markers on routes
// that must never be opened up.
func (s *Server) requireAuth(h http.HandlerFunc) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		if caller(r).id == 0 {
			httpErr(w, http.StatusUnauthorized, fmt.Errorf("authentication required"))
			return
		}
		h(w, r)
	}
}

func (s *Server) requireMediaAuth(h http.HandlerFunc) http.HandlerFunc { return s.requireAuth(h) }

func writeMethod(m string) bool {
	switch m {
	case http.MethodPost, http.MethodPut, http.MethodPatch, http.MethodDelete:
		return true
	}
	return false
}

// gate authenticates and authorizes an /api/ request. It returns the request
// with the caller attached, and 0 or the HTTP status to refuse with. The token
// comes from the Authorization header, or from ?tok= on reads (media elements
// and images can't send headers).
func (s *Server) gate(r *http.Request) (*http.Request, int) {
	if !strings.HasPrefix(r.URL.Path, "/api/") {
		return r, 0 // the static UI shell: it holds nothing until signed in
	}
	need := requiredRole(r.Method, r.URL.Path)
	if need == "" {
		return r, 0
	}
	tok := bearer(r)
	if tok == "" && !writeMethod(r.Method) {
		tok = r.URL.Query().Get("tok")
	}
	who, ok := s.authenticate(tok)
	if !ok {
		return r, http.StatusUnauthorized
	}
	if roleRank(who.role) < roleRank(need) {
		return r, http.StatusForbidden
	}
	if who.viaToken && tokenForbidden(r.Method, r.URL.Path) {
		return r, http.StatusForbidden
	}
	if who.role != RoleAdmin && !s.ownerGate(r.Method, r.URL.Path, who.id) {
		return r, http.StatusForbidden
	}
	return r.WithContext(context.WithValue(r.Context(), ctxKey{}, who)), 0
}

// authenticate resolves a credential (a session token or an API token) to the
// account it stands for.
func (s *Server) authenticate(tok string) (account, bool) {
	if tok == "" {
		return account{}, false
	}
	if who, ok := s.tokenAccount(tok); ok {
		return who, true
	}
	id, name, role, ok := s.st.SessionAccount(tok, time.Now().Unix())
	if !ok {
		return account{}, false
	}
	return account{id: id, name: name, role: role, token: tok}, true
}

// ownerGate narrows a library account to the albums it owns. Editing an
// album (its tags, cover, match, history, analysis run) is allowed only to its
// owner; admins are not subject to this. Returns false to refuse.
func (s *Server) ownerGate(method, path string, uid int64) bool {
	seg := strings.Split(strings.Trim(strings.TrimPrefix(path, "/api/"), "/"), "/")
	if seg[0] != "releases" || len(seg) < 2 {
		return true
	}
	if len(seg) == 2 && method != http.MethodDelete {
		return true // reading an album
	}
	last := seg[len(seg)-1]
	editing := writeMethod(method) || last == "tags" || last == "artsearch" || last == "match" || last == "journal"
	if !editing {
		return true
	}
	rid, err := strconv.ParseInt(seg[1], 10, 64)
	if err != nil {
		return true // the handler will reject it
	}
	return s.ownsRelease(uid, rid)
}

// ownsRelease reports whether the account owns the album.
func (s *Server) ownsRelease(uid, releaseID int64) bool {
	dir, err := s.st.ReleaseDir(releaseID)
	return err == nil && s.st.OwnerID(dir) == uid
}

// mayEditDir: admins may change anything; a library account only what it owns.
func (s *Server) mayEditDir(r *http.Request, dir string) bool {
	a := caller(r)
	return a.role == RoleAdmin || s.st.OwnerID(dir) == a.id
}

// --- login rate limiting ---
//
// A fixed-window limiter: per client IP and a global ceiling, counting failed
// attempts only. A success clears the IP. Blocks return 429 with Retry-After.

type loginLimiter struct {
	mu        sync.Mutex
	perIP     map[string]*window
	global    window
	windowLen time.Duration
	ipMax     int
	globalMax int
}

type window struct {
	count int
	reset time.Time
}

func newLoginLimiter() *loginLimiter {
	return &loginLimiter{
		perIP:     map[string]*window{},
		windowLen: time.Minute,
		ipMax:     8,
		// A backstop against mass bcrypt CPU abuse. Kept generous so a stranger
		// tripping it can't easily lock the (per-IP) owner out of login.
		globalMax: 120,
	}
}

func (l *loginLimiter) roll(w *window, now time.Time) {
	if now.After(w.reset) {
		w.count = 0
		w.reset = now.Add(l.windowLen)
	}
}

// allow reserves an attempt slot atomically and reports whether it may proceed
// (and if not, how long to wait). Counting the attempt up front, rather than
// only on later failure, is what makes the limit hold under a concurrent
// burst: every racing request increments the same counter under the lock, so
// only ipMax of them get through. A successful login refunds its slot via ok().
func (l *loginLimiter) allow(ip string) (bool, time.Duration) {
	now := time.Now()
	l.mu.Lock()
	defer l.mu.Unlock()
	l.roll(&l.global, now)
	if l.global.count >= l.globalMax {
		return false, time.Until(l.global.reset)
	}
	w := l.perIP[ip]
	if w == nil {
		w = &window{reset: now.Add(l.windowLen)}
		l.perIP[ip] = w
	}
	l.roll(w, now)
	if w.count >= l.ipMax {
		return false, time.Until(w.reset)
	}
	// Reserve this attempt before the slow bcrypt compare runs.
	l.global.count++
	w.count++
	if len(l.perIP) > 4096 { // bound memory: drop stale windows
		for k, v := range l.perIP {
			if now.After(v.reset) {
				delete(l.perIP, k)
			}
		}
	}
	return true, 0
}

// ok refunds a successful login's reserved slot and clears the IP's window so
// a legitimate sign-in never counts against the limit.
func (l *loginLimiter) ok(ip string) {
	l.mu.Lock()
	defer l.mu.Unlock()
	if l.global.count > 0 {
		l.global.count--
	}
	delete(l.perIP, ip)
}

func clientIP(r *http.Request) string {
	host, _, err := net.SplitHostPort(r.RemoteAddr)
	if err != nil {
		host = r.RemoteAddr
	}
	// Behind a local reverse proxy (Caddy) every connection arrives from
	// loopback, so the real client is in X-Forwarded-For. Trust it only when
	// the connection itself is loopback, and take the LAST entry: the hop the
	// trusted proxy appended, which a client can't spoof past (earlier entries
	// may be client-supplied).
	if ip := net.ParseIP(host); ip != nil && ip.IsLoopback() {
		if xff := r.Header.Get("X-Forwarded-For"); xff != "" {
			parts := strings.Split(xff, ",")
			if last := strings.TrimSpace(parts[len(parts)-1]); last != "" {
				return last
			}
		}
	}
	return host
}

// --- handlers ---

func (s *Server) login(w http.ResponseWriter, r *http.Request) {
	ip := clientIP(r)
	if ok, wait := s.limiter.allow(ip); !ok {
		w.Header().Set("Retry-After", fmt.Sprintf("%d", int(wait.Seconds())+1))
		httpErr(w, http.StatusTooManyRequests, fmt.Errorf("too many attempts, retry in %ds", int(wait.Seconds())+1))
		return
	}
	var req struct {
		Username string `json:"username"`
		Password string `json:"password"`
	}
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
		httpErr(w, 400, err)
		return
	}
	username := strings.TrimSpace(req.Username)
	id, hash, role, err := s.st.UserRecord(username)
	if err != nil {
		bcrypt.CompareHashAndPassword(dummyHash, []byte(req.Password)) // constant-ish time
		httpErr(w, 401, fmt.Errorf("invalid credentials"))             // slot already counted in allow()
		return
	}
	if bcrypt.CompareHashAndPassword([]byte(hash), []byte(req.Password)) != nil {
		httpErr(w, 401, fmt.Errorf("invalid credentials"))
		return
	}
	s.limiter.ok(ip) // success: refund the reserved slot
	s.st.PurgeExpiredSessions(time.Now().Unix())
	tok, err := newToken()
	if err != nil {
		httpErr(w, 500, err)
		return
	}
	now := time.Now()
	if err := s.st.CreateSession(tok, id, now.Unix(), now.Add(sessionTTL).Unix()); err != nil {
		httpErr(w, 500, err)
		return
	}
	writeJSON(w, map[string]any{"token": tok, "username": username, "role": role})
}

func (s *Server) logout(w http.ResponseWriter, r *http.Request) {
	s.st.DeleteSession(caller(r).token)
	writeJSON(w, map[string]bool{"ok": true})
}

// changePassword updates the signed-in account's password and signs out every
// other session. The caller proves possession of the current password.
func (s *Server) changePassword(w http.ResponseWriter, r *http.Request) {
	me := caller(r)
	tok, userID := me.token, me.id
	var req struct {
		Current string `json:"current"`
		New     string `json:"new"`
	}
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
		httpErr(w, 400, err)
		return
	}
	if len(req.New) < 8 {
		httpErr(w, 400, fmt.Errorf("new password must be at least 8 characters"))
		return
	}
	_, hash, _, err := s.st.UserRecord(me.name)
	if err == nil && sharedAccount(hash) {
		httpErr(w, http.StatusForbidden, fmt.Errorf("this is a shared account; its password can only be changed by an admin"))
		return
	}
	if err != nil || bcrypt.CompareHashAndPassword([]byte(hash), []byte(req.Current)) != nil {
		httpErr(w, 401, fmt.Errorf("current password is incorrect"))
		return
	}
	nh, err := bcrypt.GenerateFromPassword([]byte(req.New), bcrypt.DefaultCost)
	if err != nil {
		httpErr(w, 500, err)
		return
	}
	if err := s.st.UpdateUserPassword(userID, string(nh)); err != nil {
		httpErr(w, 500, err)
		return
	}
	s.st.DeleteUserSessionsExcept(userID, tok) // keep the caller signed in
	writeJSON(w, map[string]bool{"ok": true})
}

// sharedAccount: an account with a blank password is a shared login (the
// guest account). Anyone can sign in to it, so nobody using it may change it.
func sharedAccount(passHash string) bool {
	return bcrypt.CompareHashAndPassword([]byte(passHash), []byte("")) == nil
}

// me reports the session's account and access level.
func (s *Server) me(w http.ResponseWriter, r *http.Request) {
	a := caller(r)
	_, hash, _, err := s.st.UserRecord(a.name)
	writeJSON(w, map[string]any{"authed": true, "username": a.name, "role": a.role,
		"canChangePassword": err == nil && !sharedAccount(hash)})
}

// --- account management (admin) ---

func (s *Server) listUsers(w http.ResponseWriter, r *http.Request) {
	users, err := s.st.ListUsers()
	if err != nil {
		httpErr(w, 500, err)
		return
	}
	writeJSON(w, users)
}

// checkNewPassword applies the password rules for an account of the given
// level: only a playback account may have a short or empty one (a "guest").
func checkNewPassword(pass, role string) error {
	if role != RolePlayback && len(pass) < 8 {
		return fmt.Errorf("password must be at least 8 characters for %s accounts", role)
	}
	return nil
}

func (s *Server) createUser(w http.ResponseWriter, r *http.Request) {
	var req struct {
		Username string `json:"username"`
		Password string `json:"password"`
		Role     string `json:"role"`
	}
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
		httpErr(w, 400, err)
		return
	}
	name := strings.TrimSpace(req.Username)
	if name == "" || len(name) > 64 || strings.ContainsAny(name, "/\\?#") {
		httpErr(w, 400, fmt.Errorf("invalid username"))
		return
	}
	if !ValidRole(req.Role) {
		httpErr(w, 400, fmt.Errorf("role must be playback, library or admin"))
		return
	}
	if err := checkNewPassword(req.Password, req.Role); err != nil {
		httpErr(w, 400, err)
		return
	}
	if _, _, _, err := s.st.UserRecord(name); err == nil {
		httpErr(w, 409, fmt.Errorf("that username is taken"))
		return
	}
	hash, err := HashPassword(req.Password)
	if err != nil {
		httpErr(w, 500, err)
		return
	}
	if err := s.st.CreateUser(name, hash, req.Role, time.Now().Unix()); err != nil {
		httpErr(w, 500, err)
		return
	}
	writeJSON(w, map[string]any{"username": name, "role": req.Role})
}

func (s *Server) updateUser(w http.ResponseWriter, r *http.Request) {
	name := r.PathValue("name")
	id, curHash, role, err := s.st.UserRecord(name)
	if err != nil {
		httpErr(w, 404, fmt.Errorf("no such account"))
		return
	}
	var req struct {
		Role     *string `json:"role"`
		Password *string `json:"password"`
	}
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
		httpErr(w, 400, err)
		return
	}
	newRole := role
	if req.Role != nil {
		if !ValidRole(*req.Role) {
			httpErr(w, 400, fmt.Errorf("role must be playback, library or admin"))
			return
		}
		newRole = *req.Role
		// The access level changes on its own, with one exception: an account
		// with no password at all (a shared login) can't be given more than
		// playback until it has one.
		if roleRank(newRole) > roleRank(RolePlayback) && req.Password == nil && sharedAccount(curHash) {
			httpErr(w, 400, fmt.Errorf("%s has no password. Give it one (8+ characters) before raising its access.", name))
			return
		}
		if role == RoleAdmin && newRole != RoleAdmin && s.st.CountRole(RoleAdmin) <= 1 {
			httpErr(w, 409, fmt.Errorf("this is the only admin account"))
			return
		}
	}
	if req.Password != nil {
		if err := checkNewPassword(*req.Password, newRole); err != nil {
			httpErr(w, 400, err)
			return
		}
		hash, err := HashPassword(*req.Password)
		if err != nil {
			httpErr(w, 500, err)
			return
		}
		if err := s.st.UpdateUserPassword(id, hash); err != nil {
			httpErr(w, 500, err)
			return
		}
		s.st.DeleteUserSessionsExcept(id, caller(r).token) // sign that account out elsewhere
	}
	if newRole != role {
		if err := s.st.SetUserRole(id, newRole); err != nil {
			httpErr(w, 500, err)
			return
		}
	}
	writeJSON(w, map[string]any{"username": name, "role": newRole})
}

func (s *Server) deleteUser(w http.ResponseWriter, r *http.Request) {
	name := r.PathValue("name")
	id, _, role, err := s.st.UserRecord(name)
	if err != nil {
		httpErr(w, 404, fmt.Errorf("no such account"))
		return
	}
	if id == caller(r).id {
		httpErr(w, 409, fmt.Errorf("you can't delete the account you're signed in with"))
		return
	}
	if role == RoleAdmin && s.st.CountRole(RoleAdmin) <= 1 {
		httpErr(w, 409, fmt.Errorf("this is the only admin account"))
		return
	}
	if err := s.st.DeleteUser(id); err != nil {
		httpErr(w, 500, err)
		return
	}
	writeJSON(w, map[string]bool{"ok": true})
}

// deleteMe: DELETE /api/me with {"password": "...", "albums": bool} removes
// the caller's own account and everything kept for it (sessions, API tokens,
// playlists, saved library, settings, Last.fm link). With albums set, the
// albums it added go too, except those someone else has saved, which pass to
// them; without it they stay in the library, without an owner. Not for a shared, blank-password account (an admin
// removes those), not for the last admin, and not through an API token.
func (s *Server) deleteMe(w http.ResponseWriter, r *http.Request) {
	me := caller(r)
	if me.viaToken {
		httpErr(w, http.StatusForbidden, fmt.Errorf("an account is deleted by its owner, signed in"))
		return
	}
	var req struct {
		Password string `json:"password"`
		Albums   bool   `json:"albums"`
	}
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
		httpErr(w, 400, fmt.Errorf("bad request"))
		return
	}
	_, hash, role, err := s.st.UserRecord(me.name)
	if err != nil {
		httpErr(w, 404, fmt.Errorf("no such account"))
		return
	}
	if sharedAccount(hash) {
		httpErr(w, http.StatusForbidden, fmt.Errorf("this is a shared account; only an admin can remove it"))
		return
	}
	if bcrypt.CompareHashAndPassword([]byte(hash), []byte(req.Password)) != nil {
		httpErr(w, 401, fmt.Errorf("that password is incorrect"))
		return
	}
	if role == RoleAdmin && s.st.CountRole(RoleAdmin) <= 1 {
		httpErr(w, 409, fmt.Errorf("this is the only admin account: make someone else an admin first"))
		return
	}
	removed := 0
	if req.Albums {
		ids, _ := s.st.OwnedReleases(me.id)
		for _, id := range ids {
			dir, err := s.st.ReleaseDir(id)
			if err != nil {
				continue
			}
			passedTo, err := s.removeAlbum(dir)
			if err != nil {
				httpErr(w, 500, fmt.Errorf("could not remove your albums (%v); the account was not deleted", err))
				return
			}
			if passedTo == "" {
				removed++
			}
		}
	}
	if err := s.st.DeleteUser(me.id); err != nil {
		httpErr(w, 500, err)
		return
	}
	writeJSON(w, map[string]any{"ok": true, "albumsRemoved": removed})
}

func newToken() (string, error) {
	b := make([]byte, 32)
	if _, err := rand.Read(b); err != nil {
		return "", err
	}
	return hex.EncodeToString(b), nil
}

func mustToken() string {
	t, err := newToken()
	if err != nil { // crypto/rand failure is fatal-grade; fall back to time
		return hex.EncodeToString([]byte(time.Now().String()))
	}
	return t
}
