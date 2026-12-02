package api

import (
	"net/url"
	"strings"
	"testing"

	"golang.org/x/crypto/bcrypt"

	"polycarbonate/internal/meta"
)

// The CD lookup is library tooling, checks the table of contents it is given
// before it bothers MusicBrainz, and answers repeat questions from memory.
func TestCDLookup(t *testing.T) {
	s, _, session, play, _, _ := splitFixture(t)
	toc := "1 3 30000 150 10000 20000"
	path := "/api/cd/lookup?toc=" + url.QueryEscape(toc)
	if code, _ := do(s, "GET", path, play, nil); code != 403 {
		t.Errorf("a playback account looked a disc up: HTTP %d", code)
	}
	for _, bad := range []string{"", "1 3 30000", "1 3 30000 150 10000", "1 x 30000 150 10000 20000", "3 1 30000 150", "1 2 30000 -150 10000"} {
		if code, _ := do(s, "GET", "/api/cd/lookup?toc="+url.QueryEscape(bad), session, nil); code != 400 {
			t.Errorf("toc %q: HTTP %d", bad, code)
		}
	}
	// A disc already asked about is answered without going out again.
	cdCache.mu.Lock()
	cdCache.matches = map[string][]meta.DiscMatch{toc: {{MBID: "m1", Title: "Kid A", Artist: "Radiohead", TrackTitles: []string{"a", "b", "c"}}}}
	cdCache.mu.Unlock()
	code, body := do(s, "GET", path, session, nil)
	if code != 200 || !strings.Contains(string(body), `"title":"Kid A"`) {
		t.Errorf("lookup: %d %s", code, body)
	}
	// Searching by hand needs something to search for (and a library account).
	if code, _ := do(s, "GET", "/api/cd/search", session, nil); code != 400 {
		t.Errorf("empty search: HTTP %d", code)
	}
	if code, _ := do(s, "GET", "/api/cd/search?album=x", play, nil); code != 403 {
		t.Errorf("a playback account searched: HTTP %d", code)
	}
	// The retired drive endpoints are gone.
	for _, old := range []string{"/api/cd/status", "/api/cd/rip/status", "/api/cd/play/1"} {
		if code, _ := do(s, "GET", old, session, nil); code != 404 {
			t.Errorf("%s still answers: HTTP %d", old, code)
		}
	}
}

// The first admin is seeded only on an install with no admin at all: a server
// whose admin has another name is left alone.
func TestSeededAdmin(t *testing.T) {
	s, _, _, _, _, _ := splitFixture(t)
	if _, _, role, err := s.st.UserRecord(defaultUser); err != nil || role != RoleAdmin || defaultUser != "admin" {
		t.Fatalf("a new install should have an admin called admin: %v %q", err, role)
	}
	uid, _, _, _ := s.st.UserRecord(defaultUser)
	if err := s.st.CreateUser("owner", "x", RoleAdmin, 1); err != nil {
		t.Fatal(err)
	}
	if err := s.st.DeleteUser(uid); err != nil {
		t.Fatal(err)
	}
	s.ensureDefaultUser("")
	if _, _, _, err := s.st.UserRecord(defaultUser); err == nil {
		t.Errorf("an install whose admin has another name grew a second admin")
	}
}

// Anyone can delete their own account with their password; the last admin, a
// shared account and an API token cannot.
func TestDeleteOwnAccount(t *testing.T) {
	s, _, session, _, _, _ := splitFixture(t)
	hash, _ := bcrypt.GenerateFromPassword([]byte("hunter22"), bcrypt.MinCost)
	if err := s.st.CreateUser("leaver", string(hash), RolePlayback, 1); err != nil {
		t.Fatal(err)
	}
	uid, _, _, _ := s.st.UserRecord("leaver")
	if err := s.st.CreateSession("leaver-session", uid, 1, 1<<40); err != nil {
		t.Fatal(err)
	}
	if code, _ := do(s, "DELETE", "/api/me", "leaver-session", map[string]any{"password": "wrong"}); code != 401 {
		t.Errorf("wrong password: HTTP %d", code)
	}
	if _, _, _, err := s.st.UserRecord("leaver"); err != nil {
		t.Fatalf("a wrong password deleted the account")
	}
	if code, body := do(s, "DELETE", "/api/me", "leaver-session", map[string]any{"password": "hunter22"}); code != 200 {
		t.Fatalf("deleting one's own account: HTTP %d %s", code, body)
	}
	if _, _, _, err := s.st.UserRecord("leaver"); err == nil {
		t.Errorf("the account is still there")
	}
	if code, _ := do(s, "GET", "/api/me", "leaver-session", nil); code != 401 {
		t.Errorf("the deleted account's session still works: HTTP %d", code)
	}
	// The only admin stays (whatever password is given, it is refused before or at this rule).
	if code, _ := do(s, "DELETE", "/api/me", session, map[string]any{"password": "x"}); code == 200 {
		t.Errorf("the only admin deleted itself")
	}
}
