package tags

import (
	"bytes"
	"encoding/binary"
	"encoding/json"
	"os"
	"os/exec"
	"path/filepath"
	"reflect"
	"regexp"
	"strings"
	"testing"
	"time"
)

func need(t *testing.T, tools ...string) {
	t.Helper()
	for _, tool := range tools {
		if _, err := exec.LookPath(tool); err != nil {
			t.Skip(tool + " is not installed")
		}
	}
}

func run(t *testing.T, name string, args ...string) string {
	t.Helper()
	out, err := exec.Command(name, args...).CombinedOutput()
	if err != nil {
		t.Fatalf("%s %s: %v\n%s", name, strings.Join(args, " "), err, out)
	}
	return string(out)
}

// make writes one second of a tone in the format the name asks for, tagged TITLE=Old ARTIST=Someone.
func makeAudio(t *testing.T, path string, extra ...string) {
	t.Helper()
	if ext := filepath.Ext(path); ext == ".dsf" || ext == ".dff" {
		makeDSD(t, path)
		return
	}
	args := []string{"-v", "error", "-f", "lavfi", "-i", "sine=frequency=440:duration=1", "-metadata", "title=Old", "-metadata", "artist=Someone"}
	switch filepath.Ext(path) {
	case ".mp3":
		args = append(args, "-c:a", "libmp3lame", "-b:a", "64k")
	case ".ogg":
		args = append(args, "-c:a", "libvorbis")
	case ".opus":
		args = append(args, "-c:a", "libopus", "-b:a", "48k")
	case ".wav":
		args = append(args, "-c:a", "pcm_s16le")
	case ".aiff":
		args = append(args, "-c:a", "pcm_s16be")
	case ".m4a":
		args = append(args, "-c:a", "alac")
	}
	run(t, "ffmpeg", append(append(args, extra...), "-y", path)...)
}

// makeDSD writes a short stereo DSD64 file by hand (ffmpeg reads DSD but does
// not write it), tagged like the rest: a DSF with an ID3 tag, a DSDIFF with
// only its own title and artist chunks.
func makeDSD(t *testing.T, path string) {
	t.Helper()
	audio := bytes.Repeat([]byte{0x69, 0x96, 0xa5, 0x5a}, 4096*2/4*4) // 4 blocks of 4096 bytes per channel
	le := func(b []byte, v ...uint64) []byte {
		for _, x := range v {
			b = binary.LittleEndian.AppendUint64(b, x)
		}
		return b
	}
	le32 := func(b []byte, v ...uint32) []byte {
		for _, x := range v {
			b = binary.LittleEndian.AppendUint32(b, x)
		}
		return b
	}
	var out []byte
	if filepath.Ext(path) == ".dsf" {
		tag, err := id3Rebuild(nil, [][2]string{{"TITLE", "Old"}, {"ARTIST", "Someone"}}, 0)
		if err != nil {
			t.Fatal(err)
		}
		end := uint64(28 + 52 + 12 + len(audio))
		out = le([]byte("DSD "), 28, end+uint64(len(tag)), end)
		out = le(append(out, "fmt "...), 52)
		out = le32(out, 1, 0, 2, 2, 2822400, 1) // version, raw DSD, stereo, 2 channels, rate, 1 bit, LSB first
		out = le(out, uint64(len(audio))*8/2)
		out = le32(out, 4096, 0)
		out = le(append(out, "data"...), uint64(12+len(audio)))
		out = append(append(out, audio...), tag...)
	} else {
		chunk := func(id string, data []byte) []byte { return dffChunkBytes(id, data) }
		text := func(s string) []byte { return append(binary.BigEndian.AppendUint32(nil, uint32(len(s))), s...) }
		prop := []byte("SND ")
		prop = append(prop, chunk("FS  ", binary.BigEndian.AppendUint32(nil, 2822400))...)
		prop = append(prop, chunk("CHNL", []byte("\x00\x02SLFTSRGT"))...)
		prop = append(prop, chunk("CMPR", []byte("DSD \x0enot compressed\x00"))...)
		body := []byte("DSD ")
		body = append(body, chunk("FVER", []byte{1, 5, 0, 0})...)
		body = append(body, chunk("PROP", prop)...)
		body = append(body, chunk("DSD ", audio)...)
		body = append(body, chunk("DIIN", append(chunk("DIAR", text("Someone")), chunk("DITI", text("Old"))...))...)
		body = append(body, chunk("COMT", []byte{0, 0})...)
		out = binary.BigEndian.AppendUint64([]byte("FRM8"), uint64(len(body)))
		out = append(out, body...)
	}
	if err := os.WriteFile(path, out, 0o644); err != nil {
		t.Fatal(err)
	}
}

// packets is a checksum of the file's compressed audio packets: the audio itself, bit for bit.
func packets(t *testing.T, path string) string {
	t.Helper()
	return strings.TrimSpace(run(t, "ffmpeg", "-v", "error", "-i", path, "-map", "0:a", "-c", "copy", "-f", "md5", "-"))
}

// clean decodes the whole file and reports anything ffmpeg complained about.
func clean(t *testing.T, path string) string {
	t.Helper()
	out, _ := exec.Command("ffmpeg", "-v", "warning", "-i", path, "-map", "0:a", "-f", "null", "-").CombinedOutput()
	var keep []string
	for _, l := range strings.Split(string(out), "\n") {
		switch {
		case strings.TrimSpace(l) == "":
		case strings.Contains(l, "Guessed Channel Layout"): // said of any plain WAV,
		case strings.Contains(l, "timescale not set"): // of any MP4 with a cover in it,
		case strings.Contains(l, "Estimating duration from bitrate"): // and of any DSD file
		default:
			keep = append(keep, l)
		}
	}
	if msg := oggProblems(path); msg != "" {
		keep = append(keep, msg)
	}
	return strings.Join(keep, "\n")
}

// oggProblems walks an Ogg file's pages checking each checksum and that the
// pages are numbered without a gap (which ffmpeg does not look at).
func oggProblems(path string) string {
	b, err := os.ReadFile(path)
	if err != nil || !bytes.HasPrefix(b, []byte("OggS")) {
		return ""
	}
	for want := uint32(0); len(b) > 0; want++ {
		if len(b) < 27 || string(b[:4]) != "OggS" {
			return "ogg: junk between pages"
		}
		n := 27 + int(b[26])
		if len(b) < n {
			return "ogg: page cut short"
		}
		for _, s := range b[27:n] {
			n += int(s)
		}
		if len(b) < n {
			return "ogg: page cut short"
		}
		page := append([]byte(nil), b[:n]...)
		sum := uint32(page[22]) | uint32(page[23])<<8 | uint32(page[24])<<16 | uint32(page[25])<<24
		page[22], page[23], page[24], page[25] = 0, 0, 0, 0
		if oggChecksum(page) != sum {
			return "ogg: bad page checksum"
		}
		if seq := uint32(b[18]) | uint32(b[19])<<8 | uint32(b[20])<<16 | uint32(b[21])<<24; seq != want {
			return "ogg: pages are not numbered in order"
		}
		b = b[n:]
	}
	return ""
}

// seen is what ffprobe (an independent reader) makes of the file's tags, keys lower-cased.
func seen(t *testing.T, path string) map[string]string {
	t.Helper()
	var p struct {
		Format  struct{ Tags map[string]string }
		Streams []struct {
			CodecType string `json:"codec_type"`
			Tags      map[string]string
		}
	}
	if err := json.Unmarshal([]byte(run(t, "ffprobe", "-v", "error", "-show_format", "-show_streams", "-of", "json", path)), &p); err != nil {
		t.Fatal(err)
	}
	m := map[string]string{}
	for _, s := range p.Streams {
		if s.CodecType == "audio" {
			for k, v := range s.Tags {
				m[strings.ToLower(k)] = v
			}
		}
	}
	for k, v := range p.Format.Tags {
		m[strings.ToLower(k)] = v
	}
	return m
}

func get(pairs [][2]string, key string) []string {
	var out []string
	for _, p := range pairs {
		if p[0] == key {
			out = append(out, p[1])
		}
	}
	return out
}

const mbid = "b1392450-e666-3926-a536-22c65f834433"

func TestRoundTripEveryFormat(t *testing.T) {
	need(t, "ffmpeg", "ffprobe")
	dir := t.TempDir()
	png := filepath.Join(dir, "cover.png")
	run(t, "ffmpeg", "-v", "error", "-f", "lavfi", "-i", "color=c=red:s=16x16", "-frames:v", "1", "-y", png)
	cases := []struct {
		name  string
		file  string
		extra []string
	}{
		{"mp3 (ID3v2.4)", "a.mp3", nil},
		{"mp3 (ID3v2.3 and ID3v1)", "b.mp3", []string{"-id3v2_version", "3", "-write_id3v1", "1"}},
		{"mp3 (no tag at all)", "c.mp3", []string{"-id3v2_version", "0", "-map_metadata", "-1"}},
		{"ogg vorbis", "a.ogg", nil},
		{"opus", "a.opus", nil},
		{"wav", "a.wav", nil},
		{"aiff", "a.aiff", []string{"-write_id3v2", "1"}},
		{"m4a (index after the audio)", "a.m4a", nil},
		{"m4a (index before the audio)", "b.m4a", []string{"-movflags", "+faststart"}},
		{"dsf", "a.dsf", nil},
		{"dff", "a.dff", nil},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			path := filepath.Join(dir, c.file)
			makeAudio(t, path, c.extra...)
			old := time.Now().Add(-48 * time.Hour).Truncate(time.Second)
			os.Chtimes(path, old, old)
			if !Supported(path) {
				t.Fatal("not supported")
			}
			audio := packets(t, path)
			before, err := Read(path)
			if err != nil {
				t.Fatalf("read: %v", err)
			}
			tagged := !strings.Contains(c.name, "no tag")
			if tagged && (len(get(before, "TITLE")) != 1 || get(before, "TITLE")[0] != "Old" || get(before, "ARTIST")[0] != "Someone") {
				t.Errorf("tags as made: %v", before)
			}

			set := map[string][]string{
				"TITLE": {"Nëw Títle ✓ 新"}, "ALBUM": {"The Album"}, "ALBUMARTIST": {"The Band"},
				"TRACKNUMBER": {"3"}, "TRACKTOTAL": {"12"}, "DISCNUMBER": {"2"}, "DATE": {"1997-05-21"},
				"GENRE": {"Rock", "Art Rock"}, "LABEL": {"Parlophone"}, "MEDIA": {"CD"},
				"MUSICBRAINZ_ALBUMID": {mbid}, "DISCOGS_RELEASE_ID": {"123456"}, "COMMENT": {"hello there"},
				"ALBUMARTISTSORT": {"Band, The"}, "CUSTOM THING": {"kept"},
			}
			if err := Edit(path, set, nil); err != nil {
				t.Fatalf("edit: %v", err)
			}
			after, err := Read(path)
			if err != nil {
				t.Fatalf("read back: %v", err)
			}
			for k, want := range set {
				if got := get(after, k); !reflect.DeepEqual(got, want) {
					t.Errorf("%s reads back as %q, want %q", k, got, want)
				}
			}
			if tagged && !reflect.DeepEqual(get(after, "ARTIST"), []string{"Someone"}) {
				t.Errorf("a tag that was not edited changed: ARTIST %q", get(after, "ARTIST"))
			}
			// An independent reader agrees, under the names the library's scanner looks for.
			s := seen(t, path)
			if strings.HasSuffix(c.file, ".dff") {
				// (ffprobe does not read a DSDIFF file's ID3 chunk, only the title
				// and artist chunks, which must have followed; the scanner reads
				// the rest through Overlay)
				if s["title"] != "Nëw Títle ✓ 新" || s["artist"] != "Someone" {
					t.Errorf("ffprobe reads the title and artist chunks as %q, %q", s["title"], s["artist"])
				}
				s = map[string]string{}
				Overlay(path, s)
			}
			first := func(keys ...string) string {
				for _, k := range keys {
					if s[k] != "" {
						return s[k]
					}
				}
				return ""
			}
			for what, pair := range map[string][2]string{
				"title": {first("title"), "Nëw Títle ✓ 新"}, "album": {first("album"), "The Album"},
				"album artist": {first("album_artist", "albumartist"), "The Band"},
				"date":         {first("date"), "1997-05-21"},
				"label":        {first("label", "publisher"), "Parlophone"}, "media": {first("media", "tmed"), "CD"},
				"musicbrainz": {first("musicbrainz_albumid", "musicbrainz album id"), mbid},
				"discogs":     {first("discogs_release_id"), "123456"},
				"sort name":   {first("albumartistsort", "album_artist_sort", "album artist sort", "tso2", "sort_album_artist"), "Band, The"},
			} {
				if pair[0] != pair[1] {
					t.Errorf("ffprobe reads %s as %q, want %q (all: %v)", what, pair[0], pair[1], s)
				}
			}
			if !strings.HasPrefix(first("track", "tracknumber"), "3") || !strings.HasPrefix(first("disc", "discnumber"), "2") {
				t.Errorf("ffprobe track/disc: %q / %q", first("track", "tracknumber"), first("disc", "discnumber"))
			}
			// (ffprobe reports only the first value of an ID3 frame; the library's
			// scanner reads those files through Overlay, checked just below)
			id3 := !strings.HasSuffix(c.file, ".ogg") && !strings.HasSuffix(c.file, ".opus")
			if g := first("genre"); !strings.Contains(g, "Rock") || (!id3 && !strings.Contains(g, "Art Rock")) {
				t.Errorf("ffprobe genre: %q", g)
			}
			Overlay(path, s)
			if s["genre"] != "Rock; Art Rock" && !(!id3 && strings.Contains(s["genre"], "Art Rock")) {
				t.Errorf("genre as the scanner will see it: %q", s["genre"])
			}
			if id3 && (s["albumartist"] != "The Band" || s["label"] != "Parlophone" || s["media"] != "CD" || s["musicbrainz_albumid"] != mbid || s["tracknumber"] != "3") {
				t.Errorf("tags as the scanner will see them: %v", s)
			}
			if got := packets(t, path); got != audio {
				t.Errorf("the audio changed: %s -> %s", audio, got)
			}
			if msg := clean(t, path); msg != "" {
				t.Errorf("ffmpeg complains about the edited file: %s", msg)
			}
			if st, _ := os.Stat(path); !st.ModTime().Equal(old) {
				t.Errorf("modification time moved: %v", st.ModTime())
			}

			// A picture goes in without disturbing the tags or the audio.
			if err := EmbedPicture(path, png); err != nil {
				t.Fatalf("picture: %v", err)
			}
			withPic, _ := Read(path)
			if !reflect.DeepEqual(withPic, after) {
				t.Errorf("embedding a picture changed the tags:\n%v\n%v", after, withPic)
			}
			raw, _ := os.ReadFile(path)
			hasPicture := func(raw []byte) bool { // (in Ogg the picture is base64 inside a comment)
				return bytes.Contains(raw, []byte("image/png")) || bytes.Contains(raw, []byte("METADATA_BLOCK_PICTURE=")) || bytes.Contains(raw, []byte("covr"))
			}
			if !hasPicture(raw) {
				t.Errorf("no picture in the file")
			}
			if got := packets(t, path); got != audio {
				t.Errorf("the audio changed with the picture")
			}
			if msg := clean(t, path); msg != "" {
				t.Errorf("ffmpeg complains after the picture: %s", msg)
			}

			// Removing a key, and putting an earlier state back exactly (how undo works).
			if err := Edit(path, nil, []string{"comment", "CUSTOM THING"}); err != nil {
				t.Fatal(err)
			}
			less, _ := Read(path)
			if len(get(less, "COMMENT"))+len(get(less, "CUSTOM THING")) != 0 || len(get(less, "TITLE")) != 1 {
				t.Errorf("after removing two keys: %v", less)
			}
			if err := SetAll(path, before); err != nil {
				t.Fatal(err)
			}
			restored, _ := Read(path)
			if !reflect.DeepEqual(restored, before) {
				t.Errorf("restored tags differ:\n was %v\n now %v", before, restored)
			}
			raw, _ = os.ReadFile(path)
			if !hasPicture(raw) {
				t.Errorf("restoring the tags dropped the picture")
			}
			if got := packets(t, path); got != audio {
				t.Errorf("the audio changed on restore")
			}
			if strings.HasSuffix(c.file, ".mp3") && len(raw) > 128 && string(raw[len(raw)-128:len(raw)-125]) == "TAG" {
				t.Errorf("the old ID3v1 tag is still at the end")
			}
		})
	}
}

// Comments large enough to change how many pages the Ogg headers take, and back.
func TestOggRepagination(t *testing.T) {
	need(t, "ffmpeg", "ffprobe")
	for _, name := range []string{"long.ogg", "long.opus"} {
		path := filepath.Join(t.TempDir(), name)
		makeAudio(t, path, "-t", "3")
		audio := packets(t, path)
		lyrics := strings.Repeat("la la la, a long line of lyrics that goes on.\n", 6000) // ~280 KB: several pages
		if err := Edit(path, map[string][]string{"LYRICS": {lyrics}, "TITLE": {"Long"}}, nil); err != nil {
			t.Fatalf("%s: %v", name, err)
		}
		got, _ := Read(path)
		if l := get(got, "LYRICS"); len(l) != 1 || l[0] != lyrics {
			t.Errorf("%s: the long comment did not survive", name)
		}
		if packets(t, path) != audio {
			t.Errorf("%s: the audio changed", name)
		}
		if msg := clean(t, path); msg != "" {
			t.Errorf("%s: after growing: %s", name, msg)
		}
		if err := Edit(path, nil, []string{"LYRICS"}); err != nil {
			t.Fatal(err)
		}
		if packets(t, path) != audio {
			t.Errorf("%s: the audio changed on shrinking", name)
		}
		if msg := clean(t, path); msg != "" {
			t.Errorf("%s: after shrinking: %s", name, msg)
		}
		if s := seen(t, path); s["title"] != "Long" {
			t.Errorf("%s: ffprobe title %q", name, s["title"])
		}
	}
}

func TestID3Parsing(t *testing.T) {
	frame23 := func(id string, body []byte) []byte {
		h := []byte{id[0], id[1], id[2], id[3], 0, 0, byte(len(body) >> 8), byte(len(body)), 0, 0}
		return append(h, body...)
	}
	tag := func(ver byte, flags byte, body []byte) []byte {
		h := []byte{'I', 'D', '3', ver, 0, flags, 0, 0, 0, 0}
		putSyncsafe(h[6:], len(body))
		return append(h, body...)
	}
	utf16le := func(s string) []byte {
		b := []byte{1, 0xff, 0xfe}
		for _, r := range s {
			b = append(b, byte(r), byte(r>>8))
		}
		return b
	}
	// 2.3: UTF-16 text, a year and day/month in separate frames, a numbered genre, track "3/12".
	var body []byte
	body = append(body, frame23("TIT2", utf16le("Tïtle"))...)
	body = append(body, frame23("TYER", []byte("\x001997"))...)
	body = append(body, frame23("TDAT", []byte("\x002105"))...)
	body = append(body, frame23("TCON", []byte("\x00(17)"))...)
	body = append(body, frame23("TRCK", []byte("\x003/12"))...)
	body = append(body, frame23("TXXX", []byte("\x00MusicBrainz Album Id\x00"+mbid))...)
	body = append(body, frame23("COMM", []byte("\x00eng\x00a comment"))...)
	body = append(body, frame23("COMM", []byte("\x00engiTunNORM\x00 0000"))...)
	body = append(body, frame23("PRIV", []byte("owner\x00\x01\x02\xff\x00\x03"))...)
	body = append(body, make([]byte, 64)...) // padding
	frames, err := parseID3(tag(3, 0, body))
	if err != nil {
		t.Fatal(err)
	}
	pairs, keep := id3Pairs(frames)
	want := [][2]string{{"DATE", "1997-05-21"}, {"TITLE", "Tïtle"}, {"GENRE", "Rock"}, {"TRACKNUMBER", "3"}, {"TRACKTOTAL", "12"}, {"MUSICBRAINZ_ALBUMID", mbid}, {"COMMENT", "a comment"}}
	if !reflect.DeepEqual(pairs, want) {
		t.Errorf("2.3 tag:\n got %v\nwant %v", pairs, want)
	}
	if len(keep) != 2 || keep[0].id != "COMM" || keep[1].id != "PRIV" {
		t.Errorf("frames to carry over: %v", keep)
	}
	// The same tag, unsynchronised.
	unsync := bytes.ReplaceAll(body, []byte{0xff}, []byte{0xff, 0x00})
	if frames2, err := parseID3(tag(3, 0x80, unsync)); err != nil || !reflect.DeepEqual(frames2, frames) {
		t.Errorf("unsynchronised tag reads differently: %v", err)
	}
	// Rebuilt as 2.4 it says the same, and the private frames are carried.
	rebuilt, err := id3Rebuild(tag(3, 0, body), pairs, 16)
	if err != nil {
		t.Fatal(err)
	}
	frames3, _ := parseID3(rebuilt)
	pairs3, keep3 := id3Pairs(frames3)
	want3 := [][2]string{{"DATE", "1997-05-21"}, {"TITLE", "Tïtle"}, {"GENRE", "Rock"}, {"TRACKNUMBER", "3"}, {"TRACKTOTAL", "12"}, {"MUSICBRAINZ_ALBUMID", mbid}, {"COMMENT", "a comment"}}
	if !reflect.DeepEqual(pairs3, want3) || !reflect.DeepEqual(keep3, keep) || rebuilt[3] != 4 {
		t.Errorf("rebuilt:\n got %v %v", pairs3, keep3)
	}
	// 2.2: three-letter frames.
	f22 := func(id string, b []byte) []byte { return append([]byte{id[0], id[1], id[2], 0, 0, byte(len(b))}, b...) }
	v22 := append(f22("TT2", []byte("\x00Old Song")), f22("TP1", []byte("\x00Someone"))...)
	v22 = append(v22, f22("PIC", []byte("\x00JPG\x03\x00\xff\xd8\xff"))...)
	frames, err = parseID3(tag(2, 0, v22))
	pairs, keep = id3Pairs(frames)
	if err != nil || !reflect.DeepEqual(pairs, [][2]string{{"TITLE", "Old Song"}, {"ARTIST", "Someone"}}) || len(keep) != 1 || keep[0].id != "APIC" || !bytes.HasPrefix(keep[0].body, []byte("\x00image/jpeg\x00\x03")) {
		t.Errorf("2.2 tag: %v %v %v", err, pairs, keep)
	}
	// 2.4 written with plain (not syncsafe) frame sizes, as some software does.
	long := strings.Repeat("x", 200)
	bad := append([]byte{'T', 'I', 'T', '2', 0, 0, 0, byte(len(long) + 1), 0, 0, 3}, long...)
	bad = append(bad, []byte{'T', 'A', 'L', 'B', 0, 0, 0, 3, 0, 0, 3, 'A', 'B'}...)
	frames, _ = parseID3(tag(4, 0, bad))
	if pairs, _ = id3Pairs(frames); !reflect.DeepEqual(pairs, [][2]string{{"TITLE", long}, {"ALBUM", "AB"}}) {
		t.Errorf("2.4 with plain sizes: %d pairs", len(pairs))
	}
	// Several values, and names that mean the same thing.
	fr, err := id3Frames([][2]string{{"genre", "A"}, {"GENRE", "B"}, {"Album Artist", "X"}, {"YEAR", "2001"}, {"TOTALTRACKS", "9"}, {"TRACK", "2"}})
	if err != nil {
		t.Fatal(err)
	}
	built, _ := buildID3(fr, 0)
	frames, _ = parseID3(built)
	pairs, _ = id3Pairs(frames)
	if !reflect.DeepEqual(pairs, [][2]string{{"GENRE", "A"}, {"GENRE", "B"}, {"ALBUMARTIST", "X"}, {"DATE", "2001"}, {"TRACKNUMBER", "2"}, {"TRACKTOTAL", "9"}}) {
		t.Errorf("values and aliases: %v", pairs)
	}
	if _, err := id3Frames([][2]string{{"BAD=KEY", "x"}}); err == nil {
		t.Errorf("an invalid key was accepted")
	}
}

// A WAV whose only tags are the format's own text fields.
func TestWAVNativeFields(t *testing.T) {
	need(t, "ffmpeg", "ffprobe")
	path := filepath.Join(t.TempDir(), "n.wav")
	makeAudio(t, path)
	raw, _ := os.ReadFile(path)
	if !bytes.Contains(raw, []byte("INAM")) || bytes.Contains(bytes.ToLower(raw), []byte("id3 ")) {
		t.Skip("ffmpeg did not make the plain LIST/INFO file this test expects")
	}
	pairs, err := Read(path)
	if err != nil || !reflect.DeepEqual(get(pairs, "TITLE"), []string{"Old"}) {
		t.Fatalf("native fields: %v %v", pairs, err)
	}
	if err := Edit(path, map[string][]string{"TITLE": {"New"}}, nil); err != nil {
		t.Fatal(err)
	}
	raw, _ = os.ReadFile(path)
	if !bytes.Contains(raw, []byte("INAM")) || bytes.Contains(raw, []byte("Old\x00")) || !bytes.Contains(raw, []byte("id3 ")) {
		t.Errorf("the native title was not brought along with the new tag")
	}
	if got, _ := Read(path); !reflect.DeepEqual(get(got, "TITLE"), []string{"New"}) || !reflect.DeepEqual(get(got, "ARTIST"), []string{"Someone"}) {
		t.Errorf("after edit: %v", got)
	}
}

func TestRefusals(t *testing.T) {
	dir := t.TempDir()
	notOgg := filepath.Join(dir, "x.ogg")
	os.WriteFile(notOgg, []byte("this is not an ogg file at all"), 0o644)
	if err := Edit(notOgg, map[string][]string{"TITLE": {"x"}}, nil); err == nil {
		t.Errorf("a file that is not Ogg was written")
	}
	if b, _ := os.ReadFile(notOgg); string(b) != "this is not an ogg file at all" {
		t.Errorf("a refused write changed the file")
	}
	if ents, _ := os.ReadDir(dir); len(ents) != 1 {
		t.Errorf("a refused write left a temporary file behind")
	}
	if Supported(filepath.Join(dir, "x.ape")) || !Supported("a.FLAC") || !Supported("a.Mp3") {
		t.Errorf("Supported is wrong")
	}
	if err := Edit(filepath.Join(dir, "x.ape"), map[string][]string{"TITLE": {"x"}}, nil); err == nil {
		t.Errorf("an unsupported kind was accepted")
	}
}

// Real files, when given: TAGS_REAL_FILES is a list of paths (one per line).
// Each is copied, rewritten with its own tags (which must change nothing that
// can be read back), then edited, and the audio compared throughout.
func TestRealFiles(t *testing.T) {
	list := strings.TrimSpace(os.Getenv("TAGS_REAL_FILES"))
	if list == "" {
		t.Skip("no TAGS_REAL_FILES")
	}
	need(t, "ffmpeg", "ffprobe")
	dir := t.TempDir()
	for i, src := range strings.Split(list, "\n") {
		src = strings.TrimSpace(src)
		if src == "" {
			continue
		}
		raw, err := os.ReadFile(src)
		if err != nil {
			t.Errorf("%s: %v", src, err)
			continue
		}
		path := filepath.Join(dir, strings.Repeat("x", i+1)+strings.ToLower(filepath.Ext(src)))
		os.WriteFile(path, raw, 0o644)
		audio := packets(t, path)
		before, err := Read(path)
		if err != nil {
			t.Errorf("%s: read: %v", src, err)
			continue
		}
		wasSeen := seen(t, path)
		if err := SetAll(path, before); err != nil {
			t.Errorf("%s: rewrite: %v", src, err)
			continue
		}
		again, _ := Read(path)
		if !reflect.DeepEqual(again, before) {
			t.Errorf("%s: rewriting its own tags changed them:\n was %v\n now %v", src, before, again)
		}
		if got := packets(t, path); got != audio {
			t.Errorf("%s: the audio changed", src)
		}
		addr := regexp.MustCompile(`0x[0-9a-f]+`) // (ffmpeg's messages name a memory address)
		if msg := addr.ReplaceAllString(clean(t, path), ""); msg != "" && msg != addr.ReplaceAllString(clean(t, src), "") {
			t.Errorf("%s: ffmpeg now complains: %s", src, msg)
		}
		nowSeen := seen(t, path)
		for _, k := range []string{"title", "artist", "album", "date", "genre"} {
			if wasSeen[k] != nowSeen[k] {
				t.Errorf("%s: ffprobe's %s went from %q to %q", src, k, wasSeen[k], nowSeen[k])
			}
		}
		if err := Edit(path, map[string][]string{"GENRE": {"One", "Two"}, "MUSICBRAINZ_ALBUMID": {mbid}}, nil); err != nil {
			t.Errorf("%s: edit: %v", src, err)
			continue
		}
		edited, _ := Read(path)
		if !reflect.DeepEqual(get(edited, "GENRE"), []string{"One", "Two"}) || !reflect.DeepEqual(get(edited, "TITLE"), get(before, "TITLE")) {
			t.Errorf("%s: after edit: %v", src, edited)
		}
		if got := packets(t, path); got != audio {
			t.Errorf("%s: the audio changed on edit", src)
		}
		st, _ := os.Stat(path)
		t.Logf("%-70s %d tags, %d -> %d bytes, ok", filepath.Base(src), len(before), len(raw), st.Size())
	}
}

func TestResolveNames(t *testing.T) {
	for name, c := range map[string]struct {
		tags       map[string]string
		orig, tran string
	}{
		"nothing":                       {map[string]string{"title": "Song"}, "", ""},
		"role tags":                     {map[string]string{"title": "歌", "title_translated": "Song"}, "", "Song"},
		"role tag for the original":     {map[string]string{"title": "Song", "title_original": "歌"}, "歌", ""},
		"english main, japanese beside": {map[string]string{"title": "Answers", "title_ja": "Answers 〜アンサーズ〜"}, "Answers 〜アンサーズ〜", ""},
		"japanese main, english beside": {map[string]string{"title": "決戦", "title-en": "Decisive Battle"}, "", "Decisive Battle"},
		"english preferred to romaji":   {map[string]string{"title": "決戦", "title-ja-latn": "Kessen", "title-en": "Decisive Battle"}, "", "Decisive Battle"},
		"romaji when no english":        {map[string]string{"title": "決戦", "title-ja-latn": "Kessen", "title-ko": "결전"}, "", "Kessen"},
		"two latin languages":           {map[string]string{"title": "La Mer", "title-en": "The Sea"}, "", "The Sea"},
		"role tag wins":                 {map[string]string{"title": "Song", "title_ja": "歌", "title_original": "うた"}, "うた", ""},
		"not a language":                {map[string]string{"title": "Song", "title_sort": "Song, The", "titlesort": "x"}, "", ""},
		"same as the main tag":          {map[string]string{"title": "Song", "title_en": "Song"}, "", ""},
	} {
		if o, tr := Resolve(c.tags, "title"); o != c.orig || tr != c.tran {
			t.Errorf("%s: original %q translated %q, want %q %q", name, o, tr, c.orig, c.tran)
		}
	}
	// "album" must not take ALBUM_ARTIST for a language, and album artist goes by two spellings.
	tg := map[string]string{"album": "Album", "album_artist": "Band", "album_artist_ja": "バンド", "albumartist_translated": "The Band"}
	if o, tr := Resolve(tg, "album"); o != "" || tr != "" {
		t.Errorf("album picked up the album artist: %q %q", o, tr)
	}
	if o, tr := Resolve(tg, "albumartist", "album_artist"); o != "バンド" || tr != "The Band" {
		t.Errorf("album artist: %q %q", o, tr)
	}
}

// What is particular to MP4: numbers with letters, atoms that name themselves
// in their own spelling, and atoms that are not tags at all.
func TestMP4Particulars(t *testing.T) {
	need(t, "ffmpeg", "ffprobe")
	path := filepath.Join(t.TempDir(), "a.m4a")
	makeAudio(t, path, "-movflags", "+faststart", "-metadata", "track=11/12", "-metadata", "genre=Soundtrack")
	err := mp4Format{}.rewrite(path, func(old []mp4Box) ([]mp4Box, error) { // (ffmpeg writes no atoms of this kind)
		items, err := mp4Items([][2]string{{"ITUNES_CDDB_1", "ABC+1"}}, map[string]string{"ITUNES_CDDB_1": "iTunes_CDDB_1"})
		return append(old, items...), err
	})
	if err != nil {
		t.Fatal(err)
	}
	audio := packets(t, path)
	before, err := Read(path)
	if err != nil {
		t.Fatal(err)
	}
	if !reflect.DeepEqual(get(before, "TRACKNUMBER"), []string{"11"}) || !reflect.DeepEqual(get(before, "TRACKTOTAL"), []string{"12"}) ||
		!reflect.DeepEqual(get(before, "ITUNES_CDDB_1"), []string{"ABC+1"}) {
		t.Fatalf("as made: %v", before)
	}
	if err := Edit(path, map[string][]string{"TRACKNUMBER": {"11a"}, "BPM": {"120"}, "COMPILATION": {"1"}, "MUSICBRAINZ_TRACKID": {mbid}, "LYRICS": {strings.Repeat("la ", 40000)}}, nil); err != nil {
		t.Fatal(err)
	}
	after, _ := Read(path)
	for k, want := range map[string]string{"TRACKNUMBER": "11a", "TRACKTOTAL": "12", "BPM": "120", "COMPILATION": "1", "MUSICBRAINZ_TRACKID": mbid, "ITUNES_CDDB_1": "ABC+1", "GENRE": "Soundtrack"} {
		if got := get(after, k); len(got) != 1 || got[0] != want {
			t.Errorf("%s reads back as %q, want %q", k, got, want)
		}
	}
	s := seen(t, path)
	if s["track"] != "11/12" || s["itunes_cddb_1"] != "ABC+1" || s["musicbrainz track id"] != mbid || s["compilation"] != "1" {
		t.Errorf("ffprobe: %v", s)
	}
	raw, _ := os.ReadFile(path)
	if !bytes.Contains(raw, []byte("iTunes_CDDB_1")) {
		t.Errorf("an atom's own spelling of its name was lost")
	}
	if got := packets(t, path); got != audio {
		t.Errorf("the audio changed")
	}
	if msg := clean(t, path); msg != "" {
		t.Errorf("ffmpeg complains: %s", msg)
	}
	// Taking the long tag out again shrinks the file back, into padding.
	if err := Edit(path, nil, []string{"LYRICS"}); err != nil {
		t.Fatal(err)
	}
	size := func() int64 { st, _ := os.Stat(path); return st.Size() }
	was := size()
	if err := Edit(path, map[string][]string{"COMMENT": {"a few more bytes"}}, nil); err != nil {
		t.Fatal(err)
	}
	if size() != was {
		t.Errorf("a small edit changed the file's size (%d -> %d) though there was padding", was, size())
	}
	if got := packets(t, path); got != audio {
		t.Errorf("the audio changed")
	}
	if err := SetAll(path, before); err != nil {
		t.Fatal(err)
	}
	if restored, _ := Read(path); !reflect.DeepEqual(restored, before) {
		t.Errorf("restored tags differ:\n was %v\n now %v", before, restored)
	}
	// A fragmented file is refused and left alone.
	frag := filepath.Join(filepath.Dir(path), "f.m4a")
	makeAudio(t, frag, "-movflags", "+frag_keyframe+empty_moov")
	rawFrag, _ := os.ReadFile(frag)
	if err := Edit(frag, map[string][]string{"TITLE": {"x"}}, nil); err == nil {
		t.Errorf("a fragmented file was written")
	}
	if now, _ := os.ReadFile(frag); !bytes.Equal(now, rawFrag) {
		t.Errorf("a refused write changed the file")
	}
}
