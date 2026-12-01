package api

import (
	"encoding/json"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"

	"polycarbonate/internal/probe"
	"polycarbonate/internal/tags"
)

// tone writes one second of a sine wave with the given codec arguments.
func tone(t *testing.T, path string, args ...string) {
	t.Helper()
	os.MkdirAll(filepath.Dir(path), 0o755)
	all := append([]string{"-v", "error", "-f", "lavfi", "-i", "sine=frequency=440:duration=1", "-metadata", "album=Mixed", "-metadata", "artist=Artist"}, args...)
	if out, err := exec.Command("ffmpeg", append(all, "-y", path)...).CombinedOutput(); err != nil {
		t.Fatalf("ffmpeg: %v %s", err, out)
	}
}

func TestConvertToFLAC(t *testing.T) {
	s, root, session, play, a, _ := splitFixture(t)
	dir := filepath.Join(root, "unspecified/Artist/Mixed")
	tone(t, filepath.Join(dir, "01 A.wav"), "-c:a", "pcm_s16le", "-metadata", "title=A", "-metadata", "track=1")
	tone(t, filepath.Join(dir, "02 B.m4a"), "-c:a", "alac", "-sample_fmt", "s32p", "-metadata", "title=B")
	tone(t, filepath.Join(dir, "03 C.wav"), "-c:a", "pcm_f32le", "-metadata", "title=C", "-metadata", "track=3")
	tone(t, filepath.Join(dir, "04 D.mp3"), "-c:a", "libmp3lame", "-metadata", "title=D", "-metadata", "track=4")
	os.WriteFile(filepath.Join(dir, "02 B.lrc"), []byte("[00:00.00]la"), 0o644)
	m4a := filepath.Join(dir, "02 B.m4a")
	if err := tags.Edit(m4a, map[string][]string{"GENRE": {"Rock", "Art Rock"}, "TRACKNUMBER": {"2a"}, "TITLE_TRANSLATED": {"Bee"}}, nil); err != nil {
		t.Fatal(err)
	}
	png := filepath.Join(t.TempDir(), "c.png")
	if out, err := exec.Command("ffmpeg", "-v", "error", "-f", "lavfi", "-i", "color=c=red:s=16x16", "-frames:v", "1", "-y", png).CombinedOutput(); err != nil {
		t.Fatalf("%v %s", err, out)
	}
	if err := tags.EmbedPicture(m4a, png); err != nil {
		t.Fatal(err)
	}
	rel, err := s.sc.RescanDir(dir)
	if err != nil {
		t.Fatal(err)
	}
	wasAudio, err := audioDigest(m4a)
	if err != nil {
		t.Fatal(err)
	}

	// Found, and not by a playback account.
	code, body := do(s, "GET", "/api/convertible", session, nil)
	if code != 200 || !strings.Contains(string(body), fmt.Sprintf(`"id":%d,"album":"Mixed"`, rel.ID)) || !strings.Contains(string(body), `"tracks":3`) || strings.Contains(string(body), fmt.Sprintf(`"id":%d,`, a)) {
		t.Fatalf("convertible: %d %s", code, body)
	}
	if code, _ := do(s, "GET", "/api/convertible", play, nil); code != 403 {
		t.Errorf("playback list: HTTP %d", code)
	}
	path := fmt.Sprintf("/api/releases/%d/convert", rel.ID)
	if code, _ := do(s, "POST", path, play, nil); code != 403 {
		t.Errorf("playback convert: HTTP %d", code)
	}
	// The tool is a dry run unless told otherwise, and says what it would skip.
	text, isErr := call(t, s, session, "convert_album_to_flac", map[string]any{"id": rel.ID})
	if isErr || !strings.Contains(text, `"convertible":2`) || !strings.Contains(text, "floating-point") || !strings.Contains(text, `"to":"02 B.flac"`) || !strings.Contains(text, `"format":"24-bit / 44100 Hz"`) {
		t.Fatalf("dry run: %s", text)
	}
	const before = "01 A.wav | 02 B.lrc | 02 B.m4a | 03 C.wav | 04 D.mp3"
	if got := names(t, dir); got != before {
		t.Fatalf("the dry run changed files: %s", got)
	}

	code, body = do(s, "POST", path, session, map[string]any{})
	if code != 200 {
		t.Fatalf("convert: %d %s", code, body)
	}
	var out struct {
		Converted, Skipped int
		Originals          string
		Release            struct {
			ID     int64
			Tracks []struct {
				Title, Codec string
			}
		}
	}
	json.Unmarshal(body, &out)
	if out.Converted != 2 || out.Skipped != 1 || out.Release.ID != rel.ID || len(out.Release.Tracks) != 4 {
		t.Fatalf("result: %s", body)
	}
	if got, want := names(t, dir), "01 A.flac | 02 B.flac | 02 B.lrc | 03 C.wav | 04 D.mp3"; got != want {
		t.Errorf("folder holds %q, want %q", got, want)
	}
	if got := names(t, filepath.Join(root, filepath.FromSlash(out.Originals))); got != "01 A.wav | 02 B.m4a" || !strings.HasPrefix(out.Originals, ".trash/") {
		t.Errorf("originals in %q: %s", out.Originals, got)
	}
	flacB := filepath.Join(dir, "02 B.flac")
	if now, err := audioDigest(flacB); err != nil || now != wasAudio {
		t.Errorf("the audio differs: %v", err)
	}
	if p, err := probe.Probe(flacB); err != nil {
		t.Error(err)
	} else if codec, _, bits, _ := p.AudioStream(); codec != "flac" || bits != 24 {
		t.Errorf("converted as %s %d-bit", codec, bits)
	}
	pairs, _ := tags.Read(flacB)
	got := map[string][]string{}
	for _, p := range pairs {
		got[p[0]] = append(got[p[0]], p[1])
	}
	if strings.Join(got["GENRE"], "|") != "Rock|Art Rock" || strings.Join(got["TRACKNUMBER"], "|") != "2a" || strings.Join(got["TITLE_TRANSLATED"], "|") != "Bee" || strings.Join(got["TITLE"], "|") != "B" {
		t.Errorf("tags in the FLAC: %v", pairs)
	}
	if pic, _ := exec.Command("metaflac", "--list", "--block-type=PICTURE", flacB).Output(); !strings.Contains(string(pic), "image/png") {
		t.Errorf("the cover did not come along")
	}
	for _, tr := range out.Release.Tracks {
		if (tr.Title == "A" || tr.Title == "B") && tr.Codec != "flac" {
			t.Errorf("track after: %+v", tr)
		}
	}
	if _, body := do(s, "GET", fmt.Sprintf("/api/releases/%d", rel.ID), session, nil); !strings.Contains(string(body), `"trackLabel":"2a"`) {
		t.Errorf("the album as served afterwards: %s", body)
	}
	// What is left cannot be converted, and saying so again changes nothing.
	code, body = do(s, "POST", path, session, map[string]any{})
	if code != 200 || !strings.Contains(string(body), `"converted":0`) || !strings.Contains(string(body), "floating-point") {
		t.Errorf("second run: %d %s", code, body)
	}

	// A name that is already taken stops it before anything is written.
	clash := filepath.Join(root, "unspecified/Artist/Clash")
	tone(t, filepath.Join(clash, "01 X.wav"), "-c:a", "pcm_s16le", "-metadata", "title=X")
	os.WriteFile(filepath.Join(clash, "01 X.flac"), []byte("not really"), 0o644)
	rc, err := s.sc.RescanDir(clash)
	if err != nil {
		t.Fatal(err)
	}
	if code, body := do(s, "POST", fmt.Sprintf("/api/releases/%d/convert", rc.ID), session, map[string]any{}); code != 409 {
		t.Errorf("clash: %d %s", code, body)
	}
	if got := names(t, clash); got != "01 X.flac | 01 X.wav" {
		t.Errorf("a refused conversion changed files: %s", got)
	}
}

func TestTaggingGuide(t *testing.T) {
	s, _, _, play, _, _ := splitFixture(t)
	text, isErr := call(t, s, play, "tagging_guide", nil)
	if isErr || !strings.HasPrefix(text, "# Tagging guide") || !strings.Contains(text, "ALBUMARTIST_ORIGINAL") {
		t.Fatalf("tagging_guide: %.200s", text)
	}
	rpc := func(method string, params any) string {
		_, body := do(s, "POST", "/mcp", play, map[string]any{"jsonrpc": "2.0", "id": 1, "method": method, "params": params})
		return string(body)
	}
	if got := rpc("resources/list", nil); !strings.Contains(got, taggingGuideURI) {
		t.Errorf("resources/list: %s", got)
	}
	if got := rpc("resources/read", map[string]any{"uri": taggingGuideURI}); !strings.Contains(got, "# Tagging guide") || !strings.Contains(got, "text/markdown") {
		t.Errorf("resources/read: %.200s", got)
	}
	if got := rpc("resources/read", map[string]any{"uri": "polycarbonate://nope"}); !strings.Contains(got, "no such resource") {
		t.Errorf("unknown resource: %s", got)
	}
	if got := rpc("initialize", map[string]any{}); !strings.Contains(got, `"resources"`) || !strings.Contains(got, "tagging_guide") {
		t.Errorf("initialize: %s", got)
	}
}
