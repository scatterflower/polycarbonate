package api

import (
	"encoding/json"
	"fmt"
	"testing"
)

func TestPlaylistExportImport(t *testing.T) {
	s, _, session, play, a, b := splitFixture(t)

	code, body := do(s, "POST", "/api/me/playlists", session, map[string]any{"name": "Mix", "albums": []int64{b, a}})
	var made struct{ ID int64 }
	json.Unmarshal(body, &made)
	if code != 200 || made.ID == 0 {
		t.Fatalf("create: %d %s", code, body)
	}
	code, body = do(s, "GET", fmt.Sprintf("/api/me/playlists/%d/export", made.ID), session, nil)
	var file portablePlaylist
	if err := json.Unmarshal(body, &file); code != 200 || err != nil {
		t.Fatalf("export: %d %s", code, body)
	}
	if file.Format != playlistFormat || file.Version != 1 || file.Name != "Mix" || len(file.Tracks) != 3 ||
		file.Tracks[0].Title != "Three" || file.Tracks[1].Title != "One" || file.Tracks[1].Artist != "Artist" || file.Tracks[1].Album != "Set" {
		t.Fatalf("exported file: %s", body)
	}
	// Another account's playlist is not there to export.
	if code, _ := do(s, "GET", fmt.Sprintf("/api/me/playlists/%d/export", made.ID), play, nil); code != 404 {
		t.Errorf("someone else's playlist: HTTP %d", code)
	}

	// Into another account (a playback one): found by name, however it is
	// punctuated, with what the library lacks reported and an entry kept twice.
	file.Name = "Mix, again"
	file.Tracks[0].Title = "  THREE! "
	file.Tracks = append(file.Tracks, portableTrack{Title: "Nowhere", Artist: "Nobody"}, portableTrack{Title: "One", Artist: "Somebody Else", Album: "Other"}, portableTrack{Title: "two"})
	code, body = do(s, "POST", "/api/me/playlists/import", play, file)
	var got struct {
		ID      int64
		Name    string
		Added   int
		Missing []portableTrack
	}
	json.Unmarshal(body, &got)
	if code != 200 || got.Name != "Mix, again" || got.Added != 4 || len(got.Missing) != 2 || got.Missing[0].Title != "Nowhere" || got.Missing[1].Artist != "Somebody Else" {
		t.Fatalf("import: %d %s", code, body)
	}
	_, body = do(s, "GET", fmt.Sprintf("/api/me/playlists/%d", got.ID), play, nil)
	var pl struct{ Items []struct{ Title string } }
	json.Unmarshal(body, &pl)
	titles := ""
	for _, it := range pl.Items {
		titles += it.Title + " "
	}
	if titles != "Three One Two Two " {
		t.Errorf("imported order: %q", titles)
	}

	for _, bad := range []any{map[string]any{"name": "x"}, map[string]any{"format": playlistFormat, "version": 2, "name": "x"}, map[string]any{"format": playlistFormat, "version": 1, "name": " "}} {
		if code, _ := do(s, "POST", "/api/me/playlists/import", session, bad); code != 400 {
			t.Errorf("import of %v: HTTP %d", bad, code)
		}
	}
}
