package api

import (
	"encoding/json"
	"fmt"
	"path/filepath"
	"strings"
	"testing"

	"polycarbonate/internal/store"
)

func TestSourcesAndMove(t *testing.T) {
	s, root, session, play, a, b := splitFixture(t)

	// A new source is a new folder, and is then one of the choices.
	if code, _ := do(s, "POST", "/api/sources", play, map[string]any{"name": "Vinyl"}); code != 403 {
		t.Errorf("a playback account made a source: HTTP %d", code)
	}
	for _, bad := range []string{"", "  ", ".hidden", "a/b", strings.Repeat("x", 41)} {
		if code, _ := do(s, "POST", "/api/sources", session, map[string]any{"name": bad}); code != 400 {
			t.Errorf("source name %q: HTTP %d", bad, code)
		}
	}
	code, body := do(s, "POST", "/api/sources", session, map[string]any{"name": "  Vinyl   rips "})
	if code != 200 || !strings.Contains(string(body), `"name":"Vinyl rips"`) || !strings.Contains(string(body), `"created":true`) {
		t.Fatalf("create: %d %s", code, body)
	}
	if _, body := do(s, "POST", "/api/sources", session, map[string]any{"name": "vinyl RIPS"}); !strings.Contains(string(body), `"name":"Vinyl rips"`) || !strings.Contains(string(body), `"created":false`) {
		t.Errorf("the same name again: %s", body)
	}
	if _, body := do(s, "GET", "/api/sources", play, nil); !strings.Contains(string(body), `{"name":"Vinyl rips","albums":0}`) || !strings.Contains(string(body), `{"name":"unspecified","albums":2}`) {
		t.Errorf("list: %s", body)
	}
	if _, body := do(s, "GET", "/api/uploads", session, nil); !strings.Contains(string(body), `"Vinyl rips"`) {
		t.Errorf("the upload screen's sources: %s", body)
	}

	// Moving: refused where it should be, planned by a dry run, then done.
	path := fmt.Sprintf("/api/releases/%d/move", b)
	if code, _ := do(s, "POST", path, play, map[string]any{"source": "Vinyl rips"}); code != 403 {
		t.Errorf("playback move: HTTP %d", code)
	}
	if code, _ := do(s, "POST", path, session, map[string]any{"source": "nowhere"}); code != 400 {
		t.Errorf("unknown source: HTTP %d", code)
	}
	if code, _ := do(s, "POST", path, session, map[string]any{"source": "unspecified"}); code != 409 {
		t.Errorf("same source: HTTP %d", code)
	}
	code, body = do(s, "POST", path, session, map[string]any{"source": "Vinyl rips", "dry": true})
	if code != 200 || !strings.Contains(string(body), `"to":"Vinyl rips/Artist/Set (2)"`) || names(t, filepath.Join(root, "Vinyl rips")) != "" {
		t.Fatalf("dry run: %d %s", code, body)
	}
	lid, _, _, _ := s.st.UserRecord("listener")
	before, _ := json.Marshal(mustLibrary(t, s, lid))
	code, body = do(s, "POST", path, session, map[string]any{"source": "Vinyl rips"})
	if code != 200 {
		t.Fatalf("move: %d %s", code, body)
	}
	if got := names(t, filepath.Join(root, "Vinyl rips/Artist/Set (2)")); got != "01. Three.flac | 01. Three.lrc | cover.jpg" {
		t.Errorf("moved folder holds %q", got)
	}
	if got := names(t, filepath.Join(root, "unspecified/Artist")); got != "Set" {
		t.Errorf("left behind: %q", got)
	}
	var rels []store.Release
	_, body = do(s, "GET", "/api/releases", session, nil)
	json.Unmarshal(body, &rels)
	src := map[int64]string{}
	for _, r := range rels {
		src[r.ID] = r.Source
	}
	if len(rels) != 2 || src[a] != "unspecified" || src[b] != "Vinyl rips" {
		t.Errorf("catalog after the move: %v", src)
	}
	// The account that had it saved still has it saved, under the same id.
	after, _ := json.Marshal(mustLibrary(t, s, lid))
	if string(before) != string(after) || !strings.Contains(string(after), fmt.Sprint(b)) {
		t.Errorf("saved albums changed: %s -> %s", before, after)
	}
	if _, body := do(s, "GET", fmt.Sprintf("/api/releases/%d", b), session, nil); !strings.Contains(string(body), `"title":"Three"`) {
		t.Errorf("the moved album: %s", body)
	}
	// Where the destination is taken, nothing moves.
	flac(t, filepath.Join(root, "Vinyl rips/Artist/Set/01 X.flac"), map[string]string{"ALBUM": "Other", "ARTIST": "Artist", "TITLE": "X"})
	if code, _ := do(s, "POST", fmt.Sprintf("/api/releases/%d/move", a), session, map[string]any{"source": "Vinyl rips"}); code != 409 {
		t.Errorf("a taken destination: HTTP %d", code)
	}
	if got := names(t, filepath.Join(root, "unspecified/Artist/Set")); !strings.Contains(got, "01. One.flac") {
		t.Errorf("a refused move moved files: %s", got)
	}
}

func mustLibrary(t *testing.T, s *Server, uid int64) any {
	t.Helper()
	lib, err := s.st.Library(uid)
	if err != nil {
		t.Fatal(err)
	}
	return lib
}
