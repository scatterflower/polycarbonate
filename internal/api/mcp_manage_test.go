package api

import (
	"encoding/json"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"polycarbonate/internal/journal"
	"polycarbonate/internal/scan"
	"polycarbonate/internal/store"
)

// flac writes a short silent FLAC file with the given tags (needs ffmpeg).
func flac(t *testing.T, path string, tags map[string]string) {
	t.Helper()
	os.MkdirAll(filepath.Dir(path), 0o755)
	args := []string{"-v", "error", "-f", "lavfi", "-i", "anullsrc=r=44100:cl=mono", "-t", "0.2"}
	for k, v := range tags {
		args = append(args, "-metadata", k+"="+v)
	}
	if out, err := exec.Command("ffmpeg", append(args, "-y", path)...).CombinedOutput(); err != nil {
		t.Fatalf("ffmpeg: %v %s", err, out)
	}
}

// A library on disk with a two-disc album stored as two folders.
func splitFixture(t *testing.T) (s *Server, root, session, playTok string, a, b int64) {
	t.Helper()
	for _, tool := range []string{"ffmpeg", "ffprobe", "metaflac"} {
		if _, err := exec.LookPath(tool); err != nil {
			t.Skip(tool + " is not installed")
		}
	}
	root = t.TempDir()
	data := t.TempDir()
	st, err := store.Open(filepath.Join(data, "lib.db"))
	if err != nil {
		t.Fatal(err)
	}
	dirA, dirB := filepath.Join(root, "unspecified/Artist/Set"), filepath.Join(root, "unspecified/Artist/Set (2)")
	base := map[string]string{"ALBUM": "Set", "ARTIST": "Artist", "ALBUMARTIST": "Artist", "GENRE": "Rock"}
	with := func(extra map[string]string) map[string]string {
		m := map[string]string{}
		for k, v := range base {
			m[k] = v
		}
		for k, v := range extra {
			m[k] = v
		}
		return m
	}
	flac(t, filepath.Join(dirA, "01. One.flac"), with(map[string]string{"TITLE": "One", "DISCNUMBER": "1", "TRACKNUMBER": "1"}))
	flac(t, filepath.Join(dirA, "02. Two.flac"), with(map[string]string{"TITLE": "Two", "DISCNUMBER": "1", "TRACKNUMBER": "2"}))
	flac(t, filepath.Join(dirB, "01. Three.flac"), with(map[string]string{"TITLE": "Three", "DISCNUMBER": "2", "TRACKNUMBER": "1", "GENRE": "rock; Live"}))
	os.WriteFile(filepath.Join(dirA, "cover.jpg"), []byte("a"), 0o644)
	os.WriteFile(filepath.Join(dirB, "cover.jpg"), []byte("b"), 0o644)
	os.WriteFile(filepath.Join(dirB, "01. Three.lrc"), []byte("[00:00.00]la"), 0o644)
	sc := scan.New(st, root, filepath.Join(data, "art"))
	os.MkdirAll(filepath.Join(data, "art"), 0o755)
	ra, err := sc.RescanDir(dirA)
	if err != nil {
		t.Fatal(err)
	}
	rb, err := sc.RescanDir(dirB)
	if err != nil {
		t.Fatal(err)
	}
	s = New(st, sc, journal.Open(filepath.Join(data, "journal.jsonl")), root, "initial-password")
	now := time.Now().Unix()
	st.CreateUser("listener", "x", RolePlayback, now)
	st.SetOwner(dirA, defaultUser)
	st.SetOwner(dirB, defaultUser)
	lid, _, _, _ := st.UserRecord("listener")
	st.SetLibrary(lid, "album", dirB, true) // someone has the second disc saved
	uid, _, _, _ := st.UserRecord(defaultUser)
	session = "session-for-merge-tests"
	st.CreateSession(session, uid, now, now+3600)
	tok, hash, hint, _ := NewAPIToken()
	st.CreateAPIToken("p", hash, hint, lid, RolePlayback, now, 0)
	return s, root, session, tok, ra.ID, rb.ID
}

func names(t *testing.T, dir string) string {
	t.Helper()
	ents, err := os.ReadDir(dir)
	if err != nil {
		return "(gone)"
	}
	var out []string
	for _, e := range ents {
		out = append(out, e.Name())
	}
	return strings.Join(out, " | ")
}

func TestMergeSplitAlbum(t *testing.T) {
	s, root, session, play, a, b := splitFixture(t)
	dirA, dirB := filepath.Join(root, "unspecified/Artist/Set"), filepath.Join(root, "unspecified/Artist/Set (2)")

	// It is found, with the first disc as the one to keep.
	text, isErr := call(t, s, session, "find_split_albums", nil)
	if isErr || !strings.Contains(text, `"mergeable":true`) || !strings.Contains(text, fmt.Sprintf(`"suggestedInto":%d`, a)) || !strings.Contains(text, `"folder":"unspecified/Artist/Set (2)"`) {
		t.Fatalf("find_split_albums: %s", text)
	}
	// Not for a playback account.
	if code, _ := do(s, "POST", "/api/releases/merge", play, map[string]any{"into": a, "from": []int64{b}}); code != 403 {
		t.Errorf("playback merge: HTTP %d", code)
	}
	// A dry run plans and touches nothing.
	code, body := do(s, "POST", "/api/releases/merge", session, map[string]any{"into": a, "from": []int64{b}, "dry": true})
	if code != 200 || !strings.Contains(string(body), `"to":"unspecified/Artist/Set/2-01. Three.flac"`) || !strings.Contains(string(body), `2-01. Three.lrc`) || !strings.Contains(string(body), `"tracksAfter":3`) {
		t.Fatalf("dry run: %d %s", code, body)
	}
	if got := names(t, dirB); !strings.Contains(got, "01. Three.flac") {
		t.Fatalf("dry run moved files: %s", got)
	}
	// For real.
	code, body = do(s, "POST", "/api/releases/merge", session, map[string]any{"into": a, "from": []int64{b}})
	if code != 200 {
		t.Fatalf("merge: %d %s", code, body)
	}
	if got, want := names(t, dirA), "01. One.flac | 02. Two.flac | 2-01. Three.flac | 2-01. Three.lrc | cover (2).jpg | cover.jpg"; got != want {
		t.Errorf("merged folder holds %q, want %q", got, want)
	}
	if got := names(t, dirB); got != "(gone)" {
		t.Errorf("emptied folder still there: %s", got)
	}
	var rels []store.Release
	_, body = do(s, "GET", "/api/releases", session, nil)
	json.Unmarshal(body, &rels)
	if len(rels) != 1 || rels[0].ID != a || rels[0].TrackCount != 3 {
		t.Fatalf("catalog after merge: %s", body)
	}
	text, _ = call(t, s, session, "get_album", map[string]any{"id": a})
	if !strings.Contains(text, `"title":"Three"`) || !strings.Contains(text, `"disc":2`) || !strings.Contains(text, `"folder":"unspecified/Artist/Set"`) {
		t.Errorf("merged album: %s", text)
	}
	// The account that had disc two saved now has the album saved.
	lid, _, _, _ := s.st.UserRecord("listener")
	lib, _ := s.st.Library(lid)
	if lb, _ := json.Marshal(lib); !strings.Contains(string(lb), fmt.Sprint(a)) {
		t.Errorf("saved album did not follow the merge: %s", lb)
	}
	if text, _ := call(t, s, session, "find_split_albums", nil); !strings.Contains(text, `"groups":0`) {
		t.Errorf("still reported as split: %s", text)
	}
}

func TestMergeRefusesCopies(t *testing.T) {
	s, root, session, _, a, _ := splitFixture(t)
	dirC := filepath.Join(root, "bandcamp/Artist/Set")
	// (a copy whose files carry no disc number at all: still disc one)
	flac(t, filepath.Join(dirC, "01 One.flac"), map[string]string{"ALBUM": "Set", "ARTIST": "Artist", "ALBUMARTIST": "Artist", "TITLE": "One", "TRACKNUMBER": "1"})
	rc, err := s.sc.RescanDir(dirC)
	if err != nil {
		t.Fatal(err)
	}
	code, body := do(s, "POST", "/api/releases/merge", session, map[string]any{"into": a, "from": []int64{rc.ID}})
	if code != 409 || !strings.Contains(string(body), "copies") {
		t.Errorf("merging a copy: %d %s", code, body)
	}
	if got := names(t, dirC); got != "01 One.flac" {
		t.Errorf("a refused merge moved files: %s", got)
	}
	if text, _ := call(t, s, session, "find_split_albums", nil); !strings.Contains(text, `"mergeable":false`) {
		t.Errorf("copies should be reported as not mergeable: %s", text)
	}
}

func TestGenreTools(t *testing.T) {
	s, _, session, play, a, b := splitFixture(t)
	text, isErr := call(t, s, play, "list_genres", nil)
	if isErr || !strings.Contains(text, `"name":"Rock","albums":1`) || !strings.Contains(text, `"name":"Live","albums":1`) {
		t.Fatalf("list_genres: %s", text)
	}
	if text, isErr := call(t, s, play, "rename_genre", map[string]any{"from": "rock", "to": "Alternative"}); !isErr {
		t.Errorf("a playback token renamed a genre: %s", text)
	}
	// Dry by default.
	text, isErr = call(t, s, session, "rename_genre", map[string]any{"from": "rock", "to": "Alternative"})
	if isErr || !strings.Contains(text, `"dryRun":true`) || !strings.Contains(text, `"albums":2`) {
		t.Fatalf("dry run: %s", text)
	}
	if text, _ := call(t, s, session, "list_genres", nil); strings.Contains(text, "Alternative") {
		t.Fatalf("the dry run wrote: %s", text)
	}
	text, isErr = call(t, s, session, "rename_genre", map[string]any{"from": "rock", "to": "Alternative", "dry_run": false})
	if isErr || !strings.Contains(text, `"albumsWritten":2`) || !strings.Contains(text, `"tracksWritten":3`) || !strings.Contains(text, `"remaining":0`) {
		t.Fatalf("rename: %s", text)
	}
	text, _ = call(t, s, session, "list_genres", nil)
	if strings.Contains(strings.ToLower(text), `"rock"`) || !strings.Contains(text, `"name":"Alternative","albums":2`) || !strings.Contains(text, `"name":"Live","albums":1`) {
		t.Errorf("genres after rename: %s", text)
	}
	// The other genre on the same file survived, and the files were written.
	_, body := do(s, "GET", fmt.Sprintf("/api/releases/%d/tags", b), session, nil)
	if !strings.Contains(string(body), `["GENRE","Alternative"]`) || !strings.Contains(string(body), `["GENRE","Live"]`) {
		t.Errorf("tags in the file: %s", body)
	}
	if text, _ := call(t, s, session, "list_albums", map[string]any{"genre": "alternative", "detail": true}); !strings.Contains(text, `"matched":2`) || !strings.Contains(text, `"folder":"unspecified/Artist/Set"`) || !strings.Contains(text, `"megabytes"`) {
		t.Errorf("list_albums detail: %s", text)
	}
	if text, _ := call(t, s, play, "list_albums", map[string]any{"detail": true}); strings.Contains(text, `"folder"`) {
		t.Errorf("a playback token saw folders: %s", text)
	}
	_ = a
}

func TestProposalsTool(t *testing.T) {
	s, root, session, play, a, _ := splitFixture(t)
	dir := filepath.Join(root, "unspecified/Artist/Set")
	sum, _ := json.Marshal(amSummary{Reasons: []string{"same track count"}, Flags: []string{"year differs"},
		Changes: []amChange{{Key: "DATE", Cur: "", New: "1999", Kind: "fill"}}, TitleChanges: [][2]string{{"One", "One (Live)"}}, LocalTracks: 2, RemoteTracks: 2})
	if err := s.st.SaveProposal(store.MatchProposal{Dir: dir, Source: "mb", Score: 0.91, Tier: "high", Status: "pending", Summary: string(sum)}); err != nil {
		t.Fatal(err)
	}
	if text, isErr := call(t, s, play, "list_match_proposals", nil); !isErr {
		t.Errorf("a playback token read proposals: %s", text)
	}
	text, isErr := call(t, s, session, "list_match_proposals", map[string]any{"tier": "high", "min_score": 0.9})
	for _, want := range []string{`"matched":1`, fmt.Sprintf(`"albumId":%d`, a), `"score":0.91`, `"tag":"DATE"`, `"new":"1999"`, `"trackTitlesThatDiffer":1`, `"year differs"`} {
		if isErr || !strings.Contains(text, want) {
			t.Errorf("list_match_proposals lacks %s: %s", want, text)
		}
	}
	if text, _ := call(t, s, session, "list_match_proposals", map[string]any{"min_score": 0.95}); !strings.Contains(text, `"matched":0`) {
		t.Errorf("score filter: %s", text)
	}
	if text, _ := call(t, s, session, "list_match_proposals", map[string]any{"status": "applied"}); !strings.Contains(text, `"matched":0`) || !strings.Contains(text, `"pending":1`) {
		t.Errorf("status filter: %s", text)
	}
}
