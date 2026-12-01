package api

import (
	"encoding/json"
	"fmt"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"polycarbonate/internal/journal"
	"polycarbonate/internal/scan"
	"polycarbonate/internal/store"
)

// Tags of files that are not FLAC, edited through the API: the catalog
// follows, the edit is journalled, and undoing it puts the file back.
func TestEditTagsOtherFormats(t *testing.T) {
	for _, tool := range []string{"ffmpeg", "ffprobe"} {
		if _, err := exec.LookPath(tool); err != nil {
			t.Skip(tool + " is not installed")
		}
	}
	for _, ext := range []string{".mp3", ".opus", ".ogg", ".wav", ".aiff"} {
		t.Run(ext, func(t *testing.T) {
			root, data := t.TempDir(), t.TempDir()
			dir := filepath.Join(root, "downloads/Someone/Old Album")
			for i, title := range []string{"One", "Two"} {
				args := []string{"-v", "error", "-f", "lavfi", "-i", "sine=frequency=330:duration=0.5",
					"-metadata", "title=" + title, "-metadata", "artist=Someone", "-metadata", "album=Old Album", "-metadata", fmt.Sprintf("track=%d", i+1), "-metadata", "genre=Rock"}
				switch ext {
				case ".mp3":
					args = append(args, "-c:a", "libmp3lame", "-b:a", "64k")
				case ".opus":
					args = append(args, "-c:a", "libopus")
				case ".ogg":
					args = append(args, "-c:a", "libvorbis")
				case ".aiff":
					args = append(args, "-write_id3v2", "1")
				}
				p := filepath.Join(dir, fmt.Sprintf("%02d %s%s", i+1, title, ext))
				exec.Command("mkdir", "-p", dir).Run()
				if out, err := exec.Command("ffmpeg", append(args, "-y", p)...).CombinedOutput(); err != nil {
					t.Fatalf("ffmpeg: %v %s", err, out)
				}
			}
			st, err := store.Open(filepath.Join(data, "lib.db"))
			if err != nil {
				t.Fatal(err)
			}
			sc := scan.New(st, root, filepath.Join(data, "art"))
			rel, err := sc.RescanDir(dir)
			if err != nil {
				t.Fatal(err)
			}
			s := New(st, sc, journal.Open(filepath.Join(data, "journal.jsonl")), root, "initial-password")
			uid, _, _, _ := st.UserRecord(defaultUser)
			now := time.Now().Unix()
			st.CreateSession("s", uid, now, now+3600)
			path := fmt.Sprintf("/api/releases/%d", rel.ID)

			code, body := do(s, "GET", path+"/tags", "s", nil)
			if code != 200 || strings.Count(string(body), `"editable":true`) != 2 || !strings.Contains(string(body), `["TITLE","One"]`) {
				t.Fatalf("tags as found: %d %s", code, body)
			}
			code, body = do(s, "PUT", path+"/tags", "s", map[string]any{"album": map[string]any{
				"set": map[string][]string{"ALBUM": {"New Album"}, "ALBUMARTIST": {"The Someones"}, "GENRE": {"Ambient", "Drone"}, "DATE": {"2003"}, "LABEL": {"A Label"}}}})
			if code != 200 {
				t.Fatalf("edit: %d %s", code, body)
			}
			var got store.ReleaseWithTracks
			_, body = do(s, "GET", path, "s", nil)
			json.Unmarshal(body, &got)
			if got.Album != "New Album" || got.AlbumArtist != "The Someones" || got.Year != 2003 || got.Genre != "Ambient; Drone" || got.Label != "A Label" || len(got.Tracks) != 2 || got.Tracks[0].Title != "One" {
				t.Errorf("the catalog after the edit: %s", body)
			}
			// Undo everything: the files are as they were.
			if code, body := do(s, "POST", path+"/journal/revertall", "s", nil); code != 200 {
				t.Fatalf("revert: %d %s", code, body)
			}
			_, body = do(s, "GET", path, "s", nil)
			json.Unmarshal(body, &got)
			if got.Album != "Old Album" || got.Genre != "Rock" || got.Year != 0 {
				t.Errorf("the catalog after undoing: %s", body)
			}
			_, body = do(s, "GET", path+"/tags", "s", nil)
			if strings.Contains(string(body), "New Album") || !strings.Contains(string(body), `["ALBUM","Old Album"]`) {
				t.Errorf("the files after undoing: %s", body)
			}
		})
	}
}
