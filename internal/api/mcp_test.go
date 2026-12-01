package api

import (
	"bytes"
	"encoding/json"
	"fmt"
	"net/http/httptest"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"golang.org/x/crypto/bcrypt"

	"polycarbonate/internal/journal"
	"polycarbonate/internal/scan"
	"polycarbonate/internal/store"
)

// A server over an empty temp directory with two albums in its catalog, an
// admin, a playback account, and an API token for each.
func mcpFixture(t *testing.T) (s *Server, adminTok, playTok, session string) {
	t.Helper()
	dir := t.TempDir()
	st, err := store.Open(filepath.Join(dir, "lib.db"))
	if err != nil {
		t.Fatal(err)
	}
	err = st.ReplaceLibrary([]store.ReleaseWithTracks{
		{Release: store.Release{Dir: filepath.Join(dir, "rips/Radiohead/OK Computer"), Source: "rips", Album: "OK Computer", AlbumArtist: "Radiohead", Year: 1997, Genre: "Rock", Codecs: "flac", TrackCount: 2, TotalMs: 600000},
			Tracks: []store.Track{{Path: filepath.Join(dir, "a1.flac"), TrackNo: 1, Title: "Airbag", Codec: "flac"}, {Path: filepath.Join(dir, "a2.flac"), TrackNo: 2, Title: "Paranoid Android", Codec: "flac"}}},
		{Release: store.Release{Dir: filepath.Join(dir, "bandcamp/C418/Volume Alpha"), Source: "bandcamp", Album: "Minecraft - Volume Alpha", AlbumArtist: "C418", Year: 2011, Codecs: "flac", TrackCount: 1, TotalMs: 200000, MBID: "x"},
			Tracks: []store.Track{{Path: filepath.Join(dir, "b1.flac"), TrackNo: 1, Title: "Sweden", Codec: "flac"}}},
	})
	if err != nil {
		t.Fatal(err)
	}
	s = New(st, scan.New(st, dir, filepath.Join(dir, "art")), journal.Open(filepath.Join(dir, "journal.jsonl")), dir, "initial-password")
	now := time.Now().Unix()
	if err := st.CreateUser("listener", "x", RolePlayback, now); err != nil {
		t.Fatal(err)
	}
	mint := func(user, role string, exp int64) string {
		uid, _, _, err := st.UserRecord(user)
		if err != nil {
			t.Fatal(err)
		}
		tok, hash, hint, _ := NewAPIToken()
		if _, err := st.CreateAPIToken("test", hash, hint, uid, role, now, exp); err != nil {
			t.Fatal(err)
		}
		return tok
	}
	adminTok, playTok = mint(defaultUser, RoleAdmin, 0), mint("listener", RolePlayback, 0)
	uid, _, _, _ := st.UserRecord(defaultUser)
	session = "session-token-for-tests"
	if err := st.CreateSession(session, uid, now, now+3600); err != nil {
		t.Fatal(err)
	}
	return
}

func do(s *Server, method, path, tok string, body any) (int, []byte) {
	var rd bytes.Buffer
	if body != nil {
		json.NewEncoder(&rd).Encode(body)
	}
	req := httptest.NewRequest(method, path, &rd)
	if tok != "" {
		req.Header.Set("Authorization", "Bearer "+tok)
	}
	rec := httptest.NewRecorder()
	s.ServeHTTP(rec, req)
	return rec.Code, rec.Body.Bytes()
}

// call makes one MCP tools/call and returns the text and whether it was an error result.
func call(t *testing.T, s *Server, tok, tool string, args map[string]any) (string, bool) {
	t.Helper()
	code, body := do(s, "POST", "/mcp", tok, map[string]any{"jsonrpc": "2.0", "id": 7, "method": "tools/call", "params": map[string]any{"name": tool, "arguments": args}})
	if code != 200 {
		t.Fatalf("%s: HTTP %d %s", tool, code, body)
	}
	var resp struct {
		Result struct {
			Content []struct{ Text string }
			IsError bool
		}
		Error *rpcError
	}
	if err := json.Unmarshal(body, &resp); err != nil || resp.Error != nil || len(resp.Result.Content) != 1 {
		t.Fatalf("%s: bad reply %s", tool, body)
	}
	return resp.Result.Content[0].Text, resp.Result.IsError
}

func TestMCPHandshake(t *testing.T) {
	s, admin, _, _ := mcpFixture(t)
	if code, _ := do(s, "POST", "/mcp", "", map[string]any{"jsonrpc": "2.0", "id": 1, "method": "ping"}); code != 401 {
		t.Errorf("no credential: HTTP %d, want 401", code)
	}
	if code, _ := do(s, "POST", "/mcp", "pct_not-a-real-token", map[string]any{"jsonrpc": "2.0", "id": 1, "method": "ping"}); code != 401 {
		t.Errorf("unknown token: HTTP %d, want 401", code)
	}
	if code, _ := do(s, "GET", "/mcp", admin, nil); code != 405 {
		t.Errorf("GET: HTTP %d, want 405", code)
	}
	code, body := do(s, "POST", "/mcp", admin, map[string]any{"jsonrpc": "2.0", "id": 1, "method": "initialize", "params": map[string]any{"protocolVersion": "2025-03-26", "capabilities": map[string]any{}, "clientInfo": map[string]any{"name": "t", "version": "0"}}})
	if code != 200 || !strings.Contains(string(body), `"protocolVersion":"2025-03-26"`) || !strings.Contains(string(body), `"tools"`) {
		t.Errorf("initialize: %d %s", code, body)
	}
	_, body = do(s, "POST", "/mcp", admin, map[string]any{"jsonrpc": "2.0", "id": 1, "method": "initialize", "params": map[string]any{"protocolVersion": "2099-01-01"}})
	if !strings.Contains(string(body), `"protocolVersion":"`+mcpLatest+`"`) {
		t.Errorf("unknown version should be answered with ours: %s", body)
	}
	if code, body := do(s, "POST", "/mcp", admin, map[string]any{"jsonrpc": "2.0", "method": "notifications/initialized"}); code != 202 || len(body) != 0 {
		t.Errorf("notification: %d %q, want 202 and nothing", code, body)
	}
	_, body = do(s, "POST", "/mcp", admin, map[string]any{"jsonrpc": "2.0", "id": 2, "method": "tools/list"})
	for _, tool := range mcpTools {
		if !strings.Contains(string(body), `"name":"`+tool.name+`"`) {
			t.Errorf("tools/list lacks %s", tool.name)
		}
	}
	_, body = do(s, "POST", "/mcp", admin, map[string]any{"jsonrpc": "2.0", "id": 3, "method": "prompts/list"})
	if !strings.Contains(string(body), `-32601`) {
		t.Errorf("unknown method: %s", body)
	}
}

func TestMCPTools(t *testing.T) {
	s, admin, play, _ := mcpFixture(t)
	if text, isErr := call(t, s, play, "library_overview", nil); isErr || !strings.Contains(text, `"albums":2`) || !strings.Contains(text, `"tracks":3`) {
		t.Errorf("overview: %s", text)
	}
	text, isErr := call(t, s, play, "search_library", map[string]any{"query": "computer radiohead"})
	if isErr || !strings.Contains(text, "OK Computer") || strings.Contains(text, "Volume Alpha") {
		t.Errorf("search: %s", text)
	}
	if text, _ := call(t, s, play, "search_library", map[string]any{"query": "sweden", "kind": "track"}); !strings.Contains(text, `"title":"Sweden"`) || strings.Contains(text, `"albums"`) {
		t.Errorf("track search: %s", text)
	}
	if text, _ := call(t, s, play, "list_albums", map[string]any{"missing": "link"}); !strings.Contains(text, `"matched":1`) || !strings.Contains(text, "OK Computer") {
		t.Errorf("list_albums missing link: %s", text)
	}
	if text, _ := call(t, s, play, "list_albums", map[string]any{"year_from": 2000, "sort": "year_desc"}); !strings.Contains(text, `"matched":1`) || !strings.Contains(text, "Volume Alpha") {
		t.Errorf("list_albums by year: %s", text)
	}
	var found struct {
		Albums []struct{ ID int64 }
	}
	text, _ = call(t, s, play, "search_library", map[string]any{"query": "ok computer", "kind": "album"})
	json.Unmarshal([]byte(text), &found)
	if len(found.Albums) != 1 {
		t.Fatalf("album id: %s", text)
	}
	if text, isErr := call(t, s, play, "get_album", map[string]any{"id": found.Albums[0].ID}); isErr || !strings.Contains(text, "Paranoid Android") {
		t.Errorf("get_album: %s", text)
	}
	if text, isErr := call(t, s, play, "get_album", map[string]any{"id": 99999}); !isErr {
		t.Errorf("missing album should be an error result: %s", text)
	}
	if text, _ := call(t, s, play, "list_artists", map[string]any{"sort": "albums"}); !strings.Contains(text, "Radiohead") || !strings.Contains(text, "C418") {
		t.Errorf("list_artists: %s", text)
	}
	if text, isErr := call(t, s, play, "get_artist", map[string]any{"name": "radiohead"}); isErr || !strings.Contains(text, "OK Computer") {
		t.Errorf("get_artist: %s", text)
	}
	if text, isErr := call(t, s, admin, "api_reference", map[string]any{"filter": "tags"}); isErr || !strings.Contains(text, "PUT /api/releases/{id}/tags  [library]") || strings.Contains(text, "/api/users") {
		t.Errorf("api_reference: %s", text)
	}
}

func TestMCPPermissions(t *testing.T) {
	s, admin, play, _ := mcpFixture(t)
	// The generic tool is held to the token's level by the same gate as the API.
	if text, isErr := call(t, s, play, "api_request", map[string]any{"method": "GET", "path": "/api/me"}); isErr || !strings.Contains(text, `"role":"playback"`) || !strings.Contains(text, `"username":"listener"`) {
		t.Errorf("playback /api/me: %s", text)
	}
	if text, isErr := call(t, s, play, "api_request", map[string]any{"method": "PUT", "path": "/api/releases/1/tags", "body": map[string]any{}}); !isErr || !strings.Contains(text, "HTTP 403") {
		t.Errorf("a playback token edited tags: %s", text)
	}
	if text, isErr := call(t, s, play, "api_request", map[string]any{"method": "POST", "path": "/api/scan"}); !isErr || !strings.Contains(text, "HTTP 403") {
		t.Errorf("a playback token started a scan: %s", text)
	}
	if text, isErr := call(t, s, play, "lookup_release", map[string]any{"artist": "x"}); !isErr || !strings.Contains(text, "library access") {
		t.Errorf("a playback token used lookup_release: %s", text)
	}
	// No token, whatever its level, reaches accounts, passwords or tokens.
	for _, c := range [][2]string{{"GET", "/api/users"}, {"POST", "/api/users"}, {"GET", "/api/tokens"}, {"POST", "/api/tokens"}, {"POST", "/api/password"}, {"POST", "/api/logout"}} {
		if text, isErr := call(t, s, admin, "api_request", map[string]any{"method": c[0], "path": c[1], "body": map[string]any{"name": "x", "role": "admin", "username": "y", "password": "longenough"}}); !isErr || !strings.Contains(text, "HTTP 403") {
			t.Errorf("an admin token reached %s %s: %s", c[0], c[1], text)
		}
	}
	for _, bad := range []map[string]any{{"method": "POST", "path": "/api/login"}, {"method": "GET", "path": "/mcp"}, {"method": "GET", "path": "https://example.com/api/me"}, {"method": "TRACE", "path": "/api/me"}} {
		if text, isErr := call(t, s, admin, "api_request", bad); !isErr {
			t.Errorf("api_request %v should be refused: %s", bad, text)
		}
	}
	if text, isErr := call(t, s, admin, "api_request", map[string]any{"method": "GET", "path": "/api/stream/1"}); isErr || !strings.Contains(text, "not fetched") {
		t.Errorf("media route: %s", text)
	}
	if text, isErr := call(t, s, admin, "api_request", map[string]any{"method": "GET", "path": "/api/tracks", "max_chars": 300}); isErr || !strings.Contains(text, "cut at 300") {
		t.Errorf("long replies should be cut: %s", text)
	}
	// An admin token does have admin's reach elsewhere.
	if text, isErr := call(t, s, admin, "api_request", map[string]any{"method": "GET", "path": "/api/settings"}); isErr || !strings.Contains(text, "HTTP 200") {
		t.Errorf("admin /api/settings: %s", text)
	}
}

func TestAPITokens(t *testing.T) {
	s, admin, play, session := mcpFixture(t)
	// Minting is for someone signed in, never for a token (whatever its level).
	if code, _ := do(s, "POST", "/api/tokens", play, map[string]any{"name": "x", "role": "playback"}); code != 403 {
		t.Errorf("playback token minting: HTTP %d", code)
	}
	if code, _ := do(s, "POST", "/api/tokens", admin, map[string]any{"name": "x", "role": "playback"}); code != 403 {
		t.Errorf("admin token minting: HTTP %d", code)
	}
	if code, body := do(s, "POST", "/api/tokens", session, map[string]any{"name": "x", "role": "admin", "username": "listener"}); code != 400 {
		t.Errorf("a token above its account's level: HTTP %d %s", code, body)
	}
	code, body := do(s, "POST", "/api/tokens", session, map[string]any{"name": "assistant", "role": "library", "expiresDays": 30})
	var made struct {
		ID    int64
		Token string
		Role  string
	}
	json.Unmarshal(body, &made)
	if code != 200 || !strings.HasPrefix(made.Token, tokenPrefix) || made.Role != "library" {
		t.Fatalf("mint: HTTP %d %s", code, body)
	}
	if code, body := do(s, "GET", "/api/me", made.Token, nil); code != 200 || !strings.Contains(string(body), `"role":"library"`) {
		t.Errorf("new token on /api/me: %d %s", code, body)
	}
	// It is listed, without the token itself.
	code, body = do(s, "GET", "/api/tokens", session, nil)
	if code != 200 || !strings.Contains(string(body), `"name":"assistant"`) || strings.Contains(string(body), made.Token) || strings.Contains(string(body), hashAPIToken(made.Token)) {
		t.Errorf("list: %d %s", code, body)
	}
	// Lowering the account lowers its tokens.
	uid, _, _, _ := s.st.UserRecord(defaultUser)
	s.st.SetUserRole(uid, RolePlayback)
	if _, body := do(s, "GET", "/api/me", made.Token, nil); !strings.Contains(string(body), `"role":"playback"`) {
		t.Errorf("token outranks its account: %s", body)
	}
	s.st.SetUserRole(uid, RoleAdmin)
	// Revoked, it stops working.
	if code, _ := do(s, "DELETE", "/api/tokens/"+strings.TrimSpace(string(mustJSON(made.ID))), session, nil); code != 200 {
		t.Errorf("revoke: HTTP %d", code)
	}
	if code, _ := do(s, "GET", "/api/me", made.Token, nil); code != 401 {
		t.Errorf("revoked token: HTTP %d, want 401", code)
	}
	// An expired one never did.
	tok, hash, hint, _ := NewAPIToken()
	s.st.CreateAPIToken("old", hash, hint, uid, RoleAdmin, time.Now().Unix()-100, time.Now().Unix()-10)
	if code, _ := do(s, "GET", "/api/me", tok, nil); code != 401 {
		t.Errorf("expired token: HTTP %d, want 401", code)
	}
}

func mustJSON(v any) []byte { b, _ := json.Marshal(v); return b }

// Every route the server registers is described in the reference.
func TestAPIReferenceComplete(t *testing.T) {
	s, _, _, _ := mcpFixture(t)
	for _, pat := range s.routes {
		if strings.HasPrefix(pat, "GET /api/share/{token}/") {
			continue
		}
		if apiDocs[pat] == "" {
			t.Errorf("no description for %s (add one to apiDocs)", pat)
		}
	}
	have := map[string]bool{}
	for _, pat := range s.routes {
		have[pat] = true
	}
	for pat := range apiDocs {
		if !have[pat] {
			t.Errorf("apiDocs describes %s, which is not a route", pat)
		}
	}
}

// Anyone signed in keeps tokens for their own account, at their own level or
// below; they see and revoke only their own. An assistant is offered only the
// tools its token's level can use.
func TestOwnTokensAndToolList(t *testing.T) {
	s, admin, play, adminSession := mcpFixture(t)
	now := time.Now().Unix()
	uid, _, _, _ := s.st.UserRecord("listener")
	listener := "listener-session-for-tests"
	if err := s.st.CreateSession(listener, uid, now, now+3600); err != nil {
		t.Fatal(err)
	}
	blank, _ := bcrypt.GenerateFromPassword([]byte(""), bcrypt.MinCost)
	if err := s.st.CreateUser("guest", string(blank), RolePlayback, now); err != nil {
		t.Fatal(err)
	}
	gid, _, _, _ := s.st.UserRecord("guest")
	guest := "guest-session-for-tests"
	if err := s.st.CreateSession(guest, gid, now, now+3600); err != nil {
		t.Fatal(err)
	}

	// Its own level and below; never above, never for someone else.
	if code, body := do(s, "POST", "/api/tokens", listener, map[string]any{"name": "too much", "role": "library"}); code != 400 {
		t.Errorf("a playback account minted a library token: HTTP %d %s", code, body)
	}
	if code, body := do(s, "POST", "/api/tokens", listener, map[string]any{"name": "theirs", "role": "playback", "username": defaultUser}); code != 403 {
		t.Errorf("a token for another account: HTTP %d %s", code, body)
	}
	code, body := do(s, "POST", "/api/tokens", listener, map[string]any{"name": "my assistant", "role": "playback"})
	var made struct {
		ID    int64
		Token string
	}
	if code != 200 || json.Unmarshal(body, &made) != nil || !strings.HasPrefix(made.Token, tokenPrefix) {
		t.Fatalf("minting one's own token: %d %s", code, body)
	}
	if text, isErr := call(t, s, made.Token, "search_library", map[string]any{"query": "radiohead"}); isErr || !strings.Contains(text, "OK Computer") {
		t.Errorf("the new token at work: %s", text)
	}
	// A shared, blank-password account gets tokens from an admin only.
	if code, _ := do(s, "POST", "/api/tokens", guest, map[string]any{"name": "x", "role": "playback"}); code != 403 {
		t.Errorf("a shared account minted a token: HTTP %d", code)
	}
	if code, body := do(s, "POST", "/api/tokens", adminSession, map[string]any{"name": "for guest", "role": "playback", "username": "guest"}); code != 200 {
		t.Errorf("an admin minting for the shared account: HTTP %d %s", code, body)
	}

	// The list: one's own, or everything for an admin.
	if _, body := do(s, "GET", "/api/tokens", listener, nil); strings.Count(string(body), `"id":`) != 2 || strings.Contains(string(body), `"username":"`+defaultUser+`"`) || strings.Contains(string(body), "for guest") {
		t.Errorf("a listener's token list (their two expected): %s", body)
	}
	_, all := do(s, "GET", "/api/tokens", adminSession, nil)
	if !strings.Contains(string(all), "my assistant") || !strings.Contains(string(all), "for guest") {
		t.Errorf("an admin's token list: %s", all)
	}
	// Revoking: one's own, not someone else's.
	var toks []struct {
		ID       int64
		Username string
	}
	json.Unmarshal(all, &toks)
	for _, tk := range toks {
		if tk.Username == defaultUser {
			if code, _ := do(s, "DELETE", fmt.Sprintf("/api/tokens/%d", tk.ID), listener, nil); code != 404 {
				t.Errorf("a listener revoked an admin's token: HTTP %d", code)
			}
		}
	}
	if code, _ := do(s, "DELETE", fmt.Sprintf("/api/tokens/%d", made.ID), listener, nil); code != 200 {
		t.Errorf("revoking one's own token: HTTP %d", code)
	}
	if code, _ := do(s, "GET", "/api/me", made.Token, nil); code != 401 {
		t.Errorf("a revoked token still signs in: HTTP %d", code)
	}

	// The tool list is cut to the token's level.
	_, body = do(s, "POST", "/mcp", play, map[string]any{"jsonrpc": "2.0", "id": 1, "method": "tools/list"})
	for _, tool := range mcpTools {
		offered := strings.Contains(string(body), `"name":"`+tool.name+`"`)
		if want := roleRank(tool.role) <= roleRank(RolePlayback); offered != want {
			t.Errorf("tools/list for a playback token: %s offered=%v, want %v", tool.name, offered, want)
		}
	}
	_, body = do(s, "POST", "/mcp", admin, map[string]any{"jsonrpc": "2.0", "id": 2, "method": "tools/list"})
	if n := strings.Count(string(body), `"inputSchema"`); n != len(mcpTools) {
		t.Errorf("tools/list for an admin token: %d of %d tools", n, len(mcpTools))
	}
}
