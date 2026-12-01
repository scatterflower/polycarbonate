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

// A library with names in two forms and lettered track numbers:
//
//	album A: FLAC, artist tagged in the original with a translation, album and titles likewise
//	album B: MP3, the same artist tagged only by the translated name
func namesFixture(t *testing.T) (s *Server, session string, a, b int64) {
	t.Helper()
	for _, tool := range []string{"ffmpeg", "ffprobe", "metaflac"} {
		if _, err := exec.LookPath(tool); err != nil {
			t.Skip(tool + " is not installed")
		}
	}
	root, data := t.TempDir(), t.TempDir()
	dirA, dirB := filepath.Join(root, "rips/植松伸夫/ファイナルファンタジー"), filepath.Join(root, "downloads/Nobuo Uematsu/Other Works")
	mk := func(path string, tags map[string]string) {
		exec.Command("mkdir", "-p", filepath.Dir(path)).Run()
		args := []string{"-v", "error", "-f", "lavfi", "-i", "sine=frequency=300:duration=0.3"}
		for k, v := range tags {
			args = append(args, "-metadata", k+"="+v)
		}
		if strings.HasSuffix(path, ".mp3") {
			args = append(args, "-c:a", "libmp3lame", "-b:a", "64k")
		}
		if out, err := exec.Command("ffmpeg", append(args, "-y", path)...).CombinedOutput(); err != nil {
			t.Fatalf("ffmpeg: %v %s", err, out)
		}
	}
	album := map[string]string{"ALBUM": "ファイナルファンタジー", "ALBUM_TRANSLATED": "Final Fantasy", "ALBUMARTIST": "植松伸夫", "ALBUMARTIST_TRANSLATED": "Nobuo Uematsu", "ARTIST": "植松伸夫"}
	with := func(base, extra map[string]string) map[string]string {
		m := map[string]string{}
		for k, v := range base {
			m[k] = v
		}
		for k, v := range extra {
			m[k] = v
		}
		return m
	}
	// (written out of order, to see them sorted: 11, 11a, 11b, 12)
	mk(filepath.Join(dirA, "d.flac"), with(album, map[string]string{"TITLE": "決戦", "TITLE_TRANSLATED": "Decisive Battle", "TRACKNUMBER": "12"}))
	mk(filepath.Join(dirA, "c.flac"), with(album, map[string]string{"TITLE": "プレリュード b", "TRACKNUMBER": "11b"}))
	mk(filepath.Join(dirA, "a.flac"), with(album, map[string]string{"TITLE": "プレリュード", "TITLE_TRANSLATED": "Prelude", "TRACKNUMBER": "11"}))
	mk(filepath.Join(dirA, "b.flac"), with(album, map[string]string{"TITLE": "プレリュード a", "TRACKNUMBER": "11A/20"}))
	mk(filepath.Join(dirB, "01.mp3"), map[string]string{"album": "Other Works", "artist": "Nobuo Uematsu", "album_artist": "Nobuo Uematsu", "title": "A Song", "track": "1"})

	st, err := store.Open(filepath.Join(data, "lib.db"))
	if err != nil {
		t.Fatal(err)
	}
	sc := scan.New(st, root, filepath.Join(data, "art"))
	ra, err := sc.RescanDir(dirA)
	if err != nil {
		t.Fatal(err)
	}
	rb, err := sc.RescanDir(dirB)
	if err != nil {
		t.Fatal(err)
	}
	s = New(st, sc, journal.Open(filepath.Join(data, "journal.jsonl")), root, "initial-password")
	uid, _, _, _ := st.UserRecord(defaultUser)
	now := time.Now().Unix()
	st.CreateSession("names-session", uid, now, now+3600)
	return s, "names-session", ra.ID, rb.ID
}

func TestNameFormsAndTrackSuffixes(t *testing.T) {
	s, session, a, b := namesFixture(t)
	get := func(path string, out any) string {
		code, body := do(s, "GET", path, session, nil)
		if code != 200 {
			t.Fatalf("%s: HTTP %d %s", path, code, body)
		}
		if out != nil {
			json.Unmarshal(body, out)
		}
		return string(body)
	}
	var rel store.ReleaseWithTracks

	// By default an account is shown the original and sorts by the translation.
	var listed []store.Release
	get("/api/releases", &listed)
	for _, r := range listed {
		if r.AlbumArtist != "植松伸夫" || r.SortArtist != "nobuo uematsu" {
			t.Errorf("default view: shown %q, sorted by %q (want the original shown, the translation sorted by)", r.AlbumArtist, r.SortArtist)
		}
		if r.ID == a && (r.Album != "ファイナルファンタジー" || r.SortAlbum != "final fantasy") {
			t.Errorf("default view of the album: shown %q, sorted by %q", r.Album, r.SortAlbum)
		}
	}
	// ...and either can be chosen on its own.
	listed = nil
	get("/api/releases?names=translated&namesSort=original", &listed)
	for _, r := range listed {
		if r.AlbumArtist != "Nobuo Uematsu" || r.SortArtist != "植松伸夫" {
			t.Errorf("translated shown, original sorted: %q / %q", r.AlbumArtist, r.SortArtist)
		}
	}
	var sorted []store.TrackRow
	get("/api/tracks", &sorted)
	for _, r := range sorted {
		if r.Title == "決戦" && r.SortTitle != "decisive battle" {
			t.Errorf("track sort key: %q", r.SortTitle)
		}
	}

	// As tagged: the fields as the files have them, both forms alongside.
	get(fmt.Sprintf("/api/releases/%d?names=tagged", a), &rel)
	if rel.Album != "ファイナルファンタジー" || rel.AlbumOriginal != "ファイナルファンタジー" || rel.AlbumTranslated != "Final Fantasy" ||
		rel.AlbumArtist != "植松伸夫" || rel.AlbumArtistTranslated != "Nobuo Uematsu" {
		t.Errorf("tagged view of the album: %+v", rel.Release)
	}
	// Track numbers with letters, in order, labelled.
	var order []string
	for _, tr := range rel.Tracks {
		l := tr.TrackLabel
		if l == "" {
			l = fmt.Sprint(tr.TrackNo)
		}
		order = append(order, l)
	}
	if got := strings.Join(order, " "); got != "11 11a 11b 12" {
		t.Errorf("track order: %s", got)
	}
	if rel.Tracks[0].Title != "プレリュード" || rel.Tracks[0].TitleTranslated != "Prelude" || rel.Tracks[1].TitleTranslated != "" || rel.Tracks[1].TrackNo != 11 {
		t.Errorf("tracks: %+v", rel.Tracks[:2])
	}

	// Translated, asked for by the request.
	rel = store.ReleaseWithTracks{}
	get(fmt.Sprintf("/api/releases/%d?names=translated", a), &rel)
	if rel.Album != "Final Fantasy" || rel.AlbumArtist != "Nobuo Uematsu" || rel.AlbumOriginal != "ファイナルファンタジー" ||
		rel.Tracks[0].Title != "Prelude" || rel.Tracks[0].Artist != "Nobuo Uematsu" || rel.Tracks[1].Title != "プレリュード a" || rel.Tracks[3].Title != "Decisive Battle" {
		t.Errorf("translated view: %+v / %+v", rel.Release, rel.Tracks)
	}

	// The pairing found on album A applies to album B, whose files only have the translated name.
	rel = store.ReleaseWithTracks{}
	get(fmt.Sprintf("/api/releases/%d?names=original", b), &rel)
	if rel.AlbumArtist != "植松伸夫" || rel.AlbumArtistTranslated != "Nobuo Uematsu" || rel.Tracks[0].Artist != "植松伸夫" || rel.Album != "Other Works" || rel.AlbumOriginal != "" {
		t.Errorf("original view of the other album: %+v / %+v", rel.Release, rel.Tracks)
	}

	// The account's own setting decides when the request does not say.
	if code, _ := do(s, "PUT", "/api/me/settings", session, map[string]any{"names": "translated"}); code != 200 {
		t.Fatalf("setting: HTTP %d", code)
	}
	var rels []store.Release
	get("/api/releases", &rels)
	artists := map[string]int{}
	for _, r := range rels {
		artists[r.AlbumArtist]++
	}
	if len(rels) != 2 || artists["Nobuo Uematsu"] != 2 {
		t.Errorf("with the setting, both albums should be by one artist under one name: %v", artists)
	}
	var rows []store.TrackRow
	get("/api/tracks", &rows)
	titles := map[string]bool{}
	for _, r := range rows {
		titles[r.Title] = true
		if r.AlbumArtist != "Nobuo Uematsu" {
			t.Errorf("track list artist: %q", r.AlbumArtist)
		}
	}
	if !titles["Prelude"] || !titles["Decisive Battle"] || titles["決戦"] {
		t.Errorf("track list titles: %v", titles)
	}

	// Found by either name, whichever the files carry.
	for q, want := range map[string]int{"Uematsu": 2, "植松": 2, "Final Fantasy": 1, "ファイナル": 1, "Prelude": 1, "Decisive": 1, "nothing like this": 0} {
		var ids []int64
		get("/api/search?q="+strings.ReplaceAll(q, " ", "%20"), &ids)
		if len(ids) != want {
			t.Errorf("search %q found %d albums, want %d", q, len(ids), want)
		}
	}

	// A saved artist is one artist under either name.
	if code, body := do(s, "POST", "/api/me/library", session, map[string]any{"kind": "artist", "name": "Nobuo Uematsu", "on": true}); code != 200 || !strings.Contains(string(body), "植松伸夫") || !strings.Contains(string(body), "Nobuo Uematsu") {
		t.Errorf("saving the artist: %d %s", code, body)
	}
	if code, body := do(s, "POST", "/api/me/library", session, map[string]any{"kind": "artist", "name": "植松伸夫", "on": false}); code != 200 || strings.Contains(string(body), "Uematsu") {
		t.Errorf("removing the artist by the other name: %d %s", code, body)
	}

	// The MCP tools show the files' own form with the other beside it.
	text, isErr := call(t, s, session, "search_library", map[string]any{"query": "final fantasy", "kind": "album"})
	if isErr || !strings.Contains(text, `"album":"ファイナルファンタジー"`) || !strings.Contains(text, `"albumTranslated":"Final Fantasy"`) || !strings.Contains(text, `"artistTranslated":"Nobuo Uematsu"`) {
		t.Errorf("search_library: %s", text)
	}
	text, _ = call(t, s, session, "get_album", map[string]any{"id": a})
	if !strings.Contains(text, `"numberAsTagged":"11a"`) || !strings.Contains(text, `"titleTranslated":"Prelude"`) {
		t.Errorf("get_album: %s", text)
	}

	// Writing a translation through the tag API, on the MP3 album.
	if code, body := do(s, "PUT", fmt.Sprintf("/api/releases/%d/tags", b), session, map[string]any{
		"album":  map[string]any{"set": map[string][]string{"ALBUM_ORIGINAL": {"その他の作品"}}},
		"tracks": []map[string]any{{"id": rel.Tracks[0].ID, "set": map[string][]string{"TITLE_TRANSLATED": {"Une chanson"}}}}}); code != 200 {
		t.Fatalf("writing companions: %d %s", code, body)
	}
	rel = store.ReleaseWithTracks{}
	get(fmt.Sprintf("/api/releases/%d?names=original", b), &rel)
	if rel.Album != "その他の作品" || rel.AlbumTranslated != "Other Works" || rel.Tracks[0].Title != "A Song" || rel.Tracks[0].TitleTranslated != "Une chanson" {
		t.Errorf("after writing companions to the MP3s: %+v / %+v", rel.Release, rel.Tracks)
	}
}

func TestSortText(t *testing.T) {
	titles := []string{"Soothing Sounds for Baby Volume 3, 12 to 18 Months", "Soothing Sounds For Baby -  Volume 2: 6 To 12 Months", "Soothing Sounds For Baby - Volume 1: 1 To 6 Months"}
	keys := []string{}
	for _, v := range titles {
		keys = append(keys, sortText(v))
	}
	if !(keys[2] < keys[1] && keys[1] < keys[0]) {
		t.Errorf("volumes out of order: %q", keys)
	}
	for in, want := range map[string]string{"The Beatles": "beatles", "†": "†", "  A REALM REBORN: FINAL FANTASY XIV  ": "realm reborn final fantasy xiv", "Godspeed You! Black Emperor": "godspeed you black emperor", "雰囲気": "雰囲気", "A": "a"} {
		if got := sortText(in); got != want {
			t.Errorf("sortText(%q) = %q, want %q", in, got, want)
		}
	}
}

func TestArtistSortKey(t *testing.T) {
	v := &nameView{pref: namesOriginal, sort: namesTranslated, toTrans: map[string]string{}, toOrig: map[string]string{}}
	// A romanised sort name from the files stands in when sorting by the translation...
	if _, key, _, _ := v.artist("椎名林檎", "", "Ringo Sheena", "Shiina, Ringo"); key != "shiina, ringo" {
		t.Errorf("sort tag with translated sort: %q", key)
	}
	if _, key, _, _ := v.artist("The Beatles", "", "", ""); key != "beatles" {
		t.Errorf("leading article: %q", key)
	}
	// ...but not when sorting a non-Latin name by its original form.
	v.sort = namesOriginal
	if _, key, _, _ := v.artist("椎名林檎", "", "Ringo Sheena", "Shiina, Ringo"); key != "椎名林檎" {
		t.Errorf("sort tag with original sort: %q", key)
	}
	if _, key, _, _ := v.artist("The Beatles", "", "", "Beatles, The"); key != "beatles, the" {
		t.Errorf("a Latin name keeps its sort name: %q", key)
	}
}

// Artists, albums and track titles can each be shown in their own form.
func TestNamesPerKind(t *testing.T) {
	s, session, _, _ := namesFixture(t)
	rows := func(path string) []store.TrackRow {
		var out []store.TrackRow
		_, body := do(s, "GET", path, session, nil)
		json.Unmarshal(body, &out)
		return out
	}
	orig, trans := rows("/api/tracks?names=original"), rows("/api/tracks?names=translated")
	differ := func(f func(store.TrackRow) string) bool {
		for i := range orig {
			if f(orig[i]) != f(trans[i]) {
				return true
			}
		}
		return false
	}
	title, artist, album := func(r store.TrackRow) string { return r.Title }, func(r store.TrackRow) string { return r.AlbumArtist }, func(r store.TrackRow) string { return r.Album }
	if len(orig) == 0 || len(orig) != len(trans) || !differ(title) || !differ(artist) || !differ(album) {
		t.Fatalf("the fixture should have two forms of each kind of name")
	}
	check := func(what string, got []store.TrackRow, artists, albums, titles []store.TrackRow) {
		t.Helper()
		for i := range got {
			if got[i].AlbumArtist != artists[i].AlbumArtist || got[i].Artist != artists[i].Artist || got[i].Album != albums[i].Album || got[i].Title != titles[i].Title {
				t.Errorf("%s: row %d is %q / %q / %q", what, i, got[i].AlbumArtist, got[i].Album, got[i].Title)
			}
		}
	}
	// From the request.
	check("query", rows("/api/tracks?names=original&namesArtist=translated"), trans, orig, orig)
	// From the account: one kind set apart from the rest, then each on its own.
	put := func(set map[string]any) {
		t.Helper()
		if code, _ := do(s, "PUT", "/api/me/settings", session, set); code != 200 {
			t.Fatalf("setting: HTTP %d", code)
		}
	}
	put(map[string]any{"namesTitle": "translated"})
	check("titles translated, the rest by default", rows("/api/tracks"), orig, orig, trans)
	put(map[string]any{"names": "translated", "namesTitle": "original", "namesAlbum": "original"})
	check("only artists translated", rows("/api/tracks"), trans, orig, orig)
	// Asking for one form outright still means all of it (what the tools rely on).
	check("names= over the settings", rows("/api/tracks?names=translated"), trans, trans, trans)
	var rel store.ReleaseWithTracks
	_, body := do(s, "GET", fmt.Sprintf("/api/releases/%d", orig[0].ReleaseID), session, nil)
	json.Unmarshal(body, &rel)
	if rel.AlbumArtist != trans[0].AlbumArtist || rel.Album != orig[0].Album {
		t.Errorf("album page: %q / %q", rel.AlbumArtist, rel.Album)
	}
}

// One artist, album or track can be shown in its own form, over the account's general choice.
func TestNameOverrides(t *testing.T) {
	s, session, _, _ := namesFixture(t)
	rows := func(path string) []store.TrackRow {
		var out []store.TrackRow
		_, body := do(s, "GET", path, session, nil)
		json.Unmarshal(body, &out)
		return out
	}
	set := func(in map[string]any) string {
		t.Helper()
		code, body := do(s, "PUT", "/api/me/names", session, in)
		if code != 200 {
			t.Fatalf("PUT names %v: %d %s", in, code, body)
		}
		return string(body)
	}
	orig, trans := rows("/api/tracks?names=original"), rows("/api/tracks?names=translated")
	// Find an album and a track whose titles have two forms, and the artist.
	ai, ti := -1, -1
	for i := range orig {
		if ai < 0 && orig[i].Album != trans[i].Album {
			ai = i
		}
		if ti < 0 && orig[i].Title != trans[i].Title && orig[i].Album == trans[i].Album {
			ti = i
		}
	}
	if ai < 0 {
		t.Fatal("the fixture has no album with two forms")
	}
	rel := orig[ai].ReleaseID

	// The account shows originals (the default); this album is to be translated.
	set(map[string]any{"kind": "album", "id": rel, "form": "translated"})
	for i, r := range rows("/api/tracks") {
		want := orig[i]
		if r.ReleaseID == rel {
			want.Album, want.Title = trans[i].Album, trans[i].Title // its tracks follow it
		}
		if r.Album != want.Album || r.Title != want.Title || r.AlbumArtist != orig[i].AlbumArtist {
			t.Errorf("album override: row %d is %q / %q / %q", i, r.AlbumArtist, r.Album, r.Title)
		}
	}
	// One of its tracks back to the original, over the album.
	tid := orig[ai].ID
	set(map[string]any{"kind": "track", "id": tid, "form": "original"})
	for i, r := range rows("/api/tracks") {
		if r.ID == tid && r.Title != orig[i].Title {
			t.Errorf("track override: %q", r.Title)
		}
	}
	var one store.ReleaseWithTracks
	_, body := do(s, "GET", fmt.Sprintf("/api/releases/%d", rel), session, nil)
	json.Unmarshal(body, &one)
	if one.Album != trans[ai].Album {
		t.Errorf("album page title: %q", one.Album)
	}
	// The artist by either name: set by the translated one, kept under the original.
	got := set(map[string]any{"kind": "artist", "name": trans[0].AlbumArtist, "form": "translated"})
	if !strings.Contains(got, fmt.Sprintf("%q:\"translated\"", orig[0].AlbumArtist)) || !strings.Contains(got, fmt.Sprintf(`"%d":"translated"`, rel)) {
		t.Errorf("GET names: %s", got)
	}
	for i, r := range rows("/api/tracks") {
		if orig[i].AlbumArtist == orig[0].AlbumArtist && (r.AlbumArtist != trans[i].AlbumArtist || r.Artist != trans[i].Artist) {
			t.Errorf("artist override: row %d is %q / %q", i, r.AlbumArtist, r.Artist)
		}
	}
	// A request that names a form itself gets exactly that.
	for i, r := range rows("/api/tracks?names=original") {
		if r.Album != orig[i].Album || r.AlbumArtist != orig[i].AlbumArtist || r.Title != orig[i].Title {
			t.Errorf("names=original with overrides set: row %d is %q / %q / %q", i, r.AlbumArtist, r.Album, r.Title)
		}
	}
	// Cleared again.
	set(map[string]any{"kind": "album", "id": rel, "form": ""})
	set(map[string]any{"kind": "track", "id": tid, "form": ""})
	if got := set(map[string]any{"kind": "artist", "name": orig[0].AlbumArtist, "form": ""}); got != `{"albums":{},"artists":{},"tracks":{}}`+"\n" {
		t.Errorf("after clearing: %s", got)
	}
	for i, r := range rows("/api/tracks") {
		if r.Album != orig[i].Album || r.AlbumArtist != orig[i].AlbumArtist || r.Title != orig[i].Title {
			t.Errorf("after clearing: row %d is %q / %q / %q", i, r.AlbumArtist, r.Album, r.Title)
		}
	}
	// An artist's choice covers every title on the artist's albums; an album's own choice comes before it.
	artist := orig[ai].AlbumArtist
	set(map[string]any{"kind": "artist", "name": artist, "form": "translated"})
	for i, r := range rows("/api/tracks") {
		want := orig[i]
		if orig[i].AlbumArtist == artist {
			want = trans[i]
		}
		if r.Album != want.Album || r.Title != want.Title || r.AlbumArtist != want.AlbumArtist {
			t.Errorf("artist choice: row %d is %q / %q / %q, want %q / %q / %q", i, r.AlbumArtist, r.Album, r.Title, want.AlbumArtist, want.Album, want.Title)
		}
	}
	one = store.ReleaseWithTracks{}
	_, body = do(s, "GET", fmt.Sprintf("/api/releases/%d", rel), session, nil)
	json.Unmarshal(body, &one)
	if one.Album != trans[ai].Album || one.Tracks[0].Title == "" {
		t.Errorf("album page under the artist's choice: %q", one.Album)
	}
	for _, tr := range one.Tracks {
		for i := range orig {
			if orig[i].ID == tr.ID && tr.Title != trans[i].Title {
				t.Errorf("album page track under the artist's choice: %q, want %q", tr.Title, trans[i].Title)
			}
		}
	}
	set(map[string]any{"kind": "album", "id": rel, "form": "original"})
	for i, r := range rows("/api/tracks") {
		if r.ReleaseID == rel && (r.Album != orig[i].Album || r.Title != orig[i].Title || r.AlbumArtist != trans[i].AlbumArtist) {
			t.Errorf("album choice over the artist's: row %d is %q / %q / %q", i, r.AlbumArtist, r.Album, r.Title)
		}
	}
	set(map[string]any{"kind": "album", "id": rel, "form": ""})
	set(map[string]any{"kind": "artist", "name": artist, "form": ""})
	if code, _ := do(s, "PUT", "/api/me/names", session, map[string]any{"kind": "album", "id": rel, "form": "english"}); code != 400 {
		t.Errorf("a bad form: HTTP %d", code)
	}
	_ = ti
}
