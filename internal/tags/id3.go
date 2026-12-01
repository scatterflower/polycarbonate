package tags

import (
	"bytes"
	"compress/zlib"
	"encoding/binary"
	"fmt"
	"io"
	"os"
	"strconv"
	"strings"
	"unicode/utf16"
	"unicode/utf8"
)

// ID3v2: the tag format of MP3 files, also carried inside WAV and AIFF files
// as a chunk.
//
// Reading understands versions 2.2, 2.3 and 2.4 (unsynchronisation, extended
// headers, compressed frames, every text encoding). Writing always produces
// 2.4 with UTF-8 text, which is the version that can say everything the rest
// of the library says with Vorbis comments: several values under one key, and
// full dates.
//
// The rest of the program speaks Vorbis-comment names (ALBUMARTIST,
// TRACKNUMBER, MUSICBRAINZ_ALBUMID...). The tables below translate, following
// the conventions MusicBrainz Picard uses so that other software agrees about
// what was written. Frames that are not text (pictures, private and binary
// frames, play counts) are carried over untouched.

type id3Frame struct {
	id   string // four-character 2.4 identifier
	body []byte // payload, decoded (not unsynchronised, not compressed)
}

// Text frames with a Vorbis-comment name.
var id3Text = [][2]string{
	{"TITLE", "TIT2"}, {"ARTIST", "TPE1"}, {"ALBUM", "TALB"}, {"ALBUMARTIST", "TPE2"},
	{"DATE", "TDRC"}, {"ORIGINALDATE", "TDOR"}, {"GENRE", "TCON"}, {"COMPOSER", "TCOM"},
	{"LABEL", "TPUB"}, {"MEDIA", "TMED"}, {"ISRC", "TSRC"}, {"BPM", "TBPM"}, {"COPYRIGHT", "TCOP"},
	{"ALBUMARTISTSORT", "TSO2"}, {"ARTISTSORT", "TSOP"}, {"ALBUMSORT", "TSOA"}, {"TITLESORT", "TSOT"},
	{"COMPOSERSORT", "TSOC"}, {"COMPILATION", "TCMP"}, {"ENCODEDBY", "TENC"}, {"ENCODERSETTINGS", "TSSE"},
	{"LANGUAGE", "TLAN"}, {"CONDUCTOR", "TPE3"}, {"REMIXER", "TPE4"}, {"GROUPING", "TIT1"},
	{"SUBTITLE", "TIT3"}, {"DISCSUBTITLE", "TSST"}, {"MOOD", "TMOO"}, {"LYRICIST", "TEXT"},
	{"KEY", "TKEY"}, {"ORIGINALALBUM", "TOAL"}, {"ORIGINALARTIST", "TOPE"},
}

// User-defined text frames (TXXX) whose description is not simply the key.
var id3User = [][2]string{
	{"MUSICBRAINZ_ALBUMID", "MusicBrainz Album Id"}, {"MUSICBRAINZ_ARTISTID", "MusicBrainz Artist Id"},
	{"MUSICBRAINZ_ALBUMARTISTID", "MusicBrainz Album Artist Id"}, {"MUSICBRAINZ_RELEASEGROUPID", "MusicBrainz Release Group Id"},
	{"MUSICBRAINZ_RELEASETRACKID", "MusicBrainz Release Track Id"}, {"MUSICBRAINZ_WORKID", "MusicBrainz Work Id"},
	{"MUSICBRAINZ_DISCID", "MusicBrainz Disc Id"}, {"RELEASETYPE", "MusicBrainz Album Type"},
	{"RELEASESTATUS", "MusicBrainz Album Status"}, {"RELEASECOUNTRY", "MusicBrainz Album Release Country"},
	{"ACOUSTID_ID", "Acoustid Id"}, {"ACOUSTID_FINGERPRINT", "Acoustid Fingerprint"},
}

// Other names for the same thing, accepted when writing.
var id3Alias = map[string]string{
	"ALBUM ARTIST": "ALBUMARTIST", "ALBUM_ARTIST": "ALBUMARTIST", "TRACK": "TRACKNUMBER", "DISC": "DISCNUMBER",
	"TOTALTRACKS": "TRACKTOTAL", "TOTALDISCS": "DISCTOTAL", "YEAR": "DATE", "PUBLISHER": "LABEL",
	"UNSYNCEDLYRICS": "LYRICS", "DESCRIPTION": "COMMENT",
}

var (
	id3KeyToFrame, id3FrameToKey = map[string]string{}, map[string]string{}
	id3KeyToDesc, id3DescToKey   = map[string]string{}, map[string]string{}
)

func init() {
	for _, p := range id3Text {
		id3KeyToFrame[p[0]], id3FrameToKey[p[1]] = p[1], p[0]
	}
	for _, p := range id3User {
		id3KeyToDesc[p[0]], id3DescToKey[strings.ToLower(p[1])] = p[1], p[0]
	}
}

// Version 2.2 frame names (three characters) and their successors.
var id3v22 = map[string]string{
	"TT1": "TIT1", "TT2": "TIT2", "TT3": "TIT3", "TP1": "TPE1", "TP2": "TPE2", "TP3": "TPE3", "TP4": "TPE4",
	"TAL": "TALB", "TRK": "TRCK", "TPA": "TPOS", "TYE": "TYER", "TDA": "TDAT", "TOR": "TORY", "TCO": "TCON",
	"TCM": "TCOM", "TEN": "TENC", "TSS": "TSSE", "TBP": "TBPM", "TCP": "TCMP", "TPB": "TPUB", "TCR": "TCOP",
	"TXT": "TEXT", "TLA": "TLAN", "TMT": "TMED", "TRC": "TSRC", "TKE": "TKEY", "TOT": "TOAL", "TOA": "TOPE",
	"TSA": "TSOA", "TSP": "TSOP", "TST": "TSOT", "TS2": "TSO2", "TSC": "TSOC",
	"TXX": "TXXX", "COM": "COMM", "ULT": "USLT", "UFI": "UFID", "PIC": "APIC", "POP": "POPM", "CNT": "PCNT",
}

// Genres that old tags give by number.
var id3Genres = strings.Split("Blues|Classic Rock|Country|Dance|Disco|Funk|Grunge|Hip-Hop|Jazz|Metal|New Age|Oldies|Other|Pop|R&B|Rap|Reggae|Rock|Techno|Industrial|Alternative|Ska|Death Metal|Pranks|Soundtrack|Euro-Techno|Ambient|Trip-Hop|Vocal|Jazz+Funk|Fusion|Trance|Classical|Instrumental|Acid|House|Game|Sound Clip|Gospel|Noise|Alternative Rock|Bass|Soul|Punk|Space|Meditative|Instrumental Pop|Instrumental Rock|Ethnic|Gothic|Darkwave|Techno-Industrial|Electronic|Pop-Folk|Eurodance|Dream|Southern Rock|Comedy|Cult|Gangsta|Top 40|Christian Rap|Pop/Funk|Jungle|Native American|Cabaret|New Wave|Psychedelic|Rave|Showtunes|Trailer|Lo-Fi|Tribal|Acid Punk|Acid Jazz|Polka|Retro|Musical|Rock & Roll|Hard Rock", "|")

func syncsafe(b []byte) int {
	return int(b[0]&0x7f)<<21 | int(b[1]&0x7f)<<14 | int(b[2]&0x7f)<<7 | int(b[3]&0x7f)
}

func putSyncsafe(b []byte, n int) {
	b[0], b[1], b[2], b[3] = byte(n>>21)&0x7f, byte(n>>14)&0x7f, byte(n>>7)&0x7f, byte(n)&0x7f
}

// deunsync undoes unsynchronisation: a zero byte inserted after every 0xFF.
func deunsync(b []byte) []byte {
	if !bytes.Contains(b, []byte{0xff, 0x00}) {
		return b
	}
	out := make([]byte, 0, len(b))
	for i := 0; i < len(b); i++ {
		out = append(out, b[i])
		if b[i] == 0xff && i+1 < len(b) && b[i+1] == 0 {
			i++
		}
	}
	return out
}

func validFrameID(id []byte) bool {
	for _, c := range id {
		if !(c >= 'A' && c <= 'Z' || c >= '0' && c <= '9') {
			return false
		}
	}
	return true
}

// id3TagLen reports the length of the ID3v2 tag at the start of b (a header's
// worth of bytes is enough), or 0 if there is none.
func id3TagLen(b []byte) int {
	if len(b) < 10 || string(b[:3]) != "ID3" || b[3] == 0xff || b[4] == 0xff || b[6]|b[7]|b[8]|b[9] >= 0x80 {
		return 0
	}
	n := 10 + syncsafe(b[6:10])
	if b[3] == 4 && b[5]&0x10 != 0 {
		n += 10 // footer
	}
	return n
}

// parseID3 reads a whole tag (header included) into 2.4-named frames.
func parseID3(tag []byte) ([]id3Frame, error) {
	if id3TagLen(tag) == 0 || len(tag) < 10 {
		return nil, fmt.Errorf("not an ID3v2 tag")
	}
	ver, flags := tag[3], tag[5]
	end := 10 + syncsafe(tag[6:10])
	if end > len(tag) {
		end = len(tag)
	}
	body := tag[10:end]
	if ver < 2 || ver > 4 {
		return nil, fmt.Errorf("ID3v2.%d tags are not understood", ver)
	}
	if ver < 4 && flags&0x80 != 0 {
		body = deunsync(body)
	}
	if ver == 2 && flags&0x40 != 0 {
		return nil, fmt.Errorf("compressed ID3v2.2 tags are not understood")
	}
	if ver >= 3 && flags&0x40 != 0 && len(body) >= 4 { // extended header
		n := int(binary.BigEndian.Uint32(body)) + 4
		if ver == 4 {
			n = syncsafe(body)
		}
		if n > len(body) {
			return nil, fmt.Errorf("damaged ID3 tag")
		}
		body = body[n:]
	}
	var frames []id3Frame
	if ver == 2 {
		for len(body) >= 6 && body[0] != 0 {
			id, n := string(body[:3]), int(body[3])<<16|int(body[4])<<8|int(body[5])
			if !validFrameID(body[:3]) || 6+n > len(body) {
				break
			}
			data := body[6 : 6+n]
			body = body[6+n:]
			to, ok := id3v22[id]
			if !ok {
				continue
			}
			if to == "APIC" { // format is three characters instead of a MIME type
				if len(data) < 5 {
					continue
				}
				mime := "image/" + strings.ToLower(string(data[1:4]))
				if mime == "image/jpg" {
					mime = "image/jpeg"
				}
				data = append(append([]byte{data[0]}, append([]byte(mime), 0)...), data[4:]...)
			}
			frames = append(frames, id3Frame{to, data})
		}
		return frames, nil
	}
	for len(body) >= 10 && body[0] != 0 {
		if !validFrameID(body[:4]) {
			break
		}
		id := string(body[:4])
		n := int(binary.BigEndian.Uint32(body[4:8]))
		if ver == 4 {
			ss := syncsafe(body[4:8])
			// Some writers put a plain size in a 2.4 tag. Believe whichever
			// reading lands on another frame (or the end of the frames).
			lands := func(n int) bool {
				at := 10 + n
				return at == len(body) || at+4 <= len(body) && (body[at] == 0 || validFrameID(body[at:at+4]))
			}
			if body[4]|body[5]|body[6]|body[7] < 0x80 && (lands(ss) || !lands(n)) {
				n = ss
			}
		}
		if n <= 0 || 10+n > len(body) {
			break
		}
		f1 := body[9]
		data := body[10 : 10+n]
		body = body[10+n:]
		var compressed, encrypted, grouped, lengthed bool
		if ver == 3 {
			compressed, encrypted, grouped = f1&0x80 != 0, f1&0x40 != 0, f1&0x20 != 0
			lengthed = compressed
		} else {
			grouped, compressed, encrypted, lengthed = f1&0x40 != 0, f1&0x08 != 0, f1&0x04 != 0, f1&0x01 != 0
			if f1&0x02 != 0 || flags&0x80 != 0 {
				data = deunsync(data)
			}
		}
		if encrypted {
			continue // nothing can be done with it
		}
		if ver == 3 { // 2.3 order: decompressed size, then group byte
			if lengthed && len(data) >= 4 {
				data = data[4:]
			}
			if grouped && len(data) >= 1 {
				data = data[1:]
			}
		} else {
			if grouped && len(data) >= 1 {
				data = data[1:]
			}
			if lengthed && len(data) >= 4 {
				data = data[4:]
			}
		}
		if compressed {
			zr, err := zlib.NewReader(bytes.NewReader(data))
			if err != nil {
				continue
			}
			plain, err := io.ReadAll(io.LimitReader(zr, 64<<20))
			if err != nil {
				continue
			}
			data = plain
		}
		frames = append(frames, id3Frame{id, append([]byte(nil), data...)})
	}
	return frames, nil
}

// decodeID3Text decodes text in the given encoding. Embedded terminators
// (which separate several values) come out as NUL characters; trailing ones
// are dropped.
func decodeID3Text(enc byte, b []byte) string {
	var s string
	switch enc {
	case 1, 2: // UTF-16 with a byte-order mark, UTF-16BE
		order := binary.ByteOrder(binary.BigEndian)
		if enc == 1 {
			order = binary.LittleEndian // (what a missing mark usually means)
		}
		var out []uint16
		for i := 0; i+1 < len(b); i += 2 {
			u := order.Uint16(b[i:])
			if u == 0xfffe && enc == 1 { // a mark, read the wrong way round
				if order == binary.LittleEndian {
					order = binary.BigEndian
				} else {
					order = binary.LittleEndian
				}
				continue
			}
			if u == 0xfeff {
				continue
			}
			out = append(out, u)
		}
		s = string(utf16.Decode(out))
	case 3:
		s = string(b)
		if !utf8.ValidString(s) {
			s = latin1(b)
		}
	default:
		s = latin1(b)
	}
	return strings.TrimRight(s, "\x00")
}

func latin1(b []byte) string {
	r := make([]rune, len(b))
	for i, c := range b {
		r[i] = rune(c)
	}
	return string(r)
}

// cutID3Text splits "first<terminator>rest" in the given encoding.
func cutID3Text(enc byte, b []byte) (first, rest []byte) {
	if enc == 1 || enc == 2 {
		for i := 0; i+1 < len(b); i += 2 {
			if b[i] == 0 && b[i+1] == 0 {
				return b[:i], b[i+2:]
			}
		}
		return b, nil
	}
	if i := bytes.IndexByte(b, 0); i >= 0 {
		return b[:i], b[i+1:]
	}
	return b, nil
}

// values splits a decoded text frame into its values.
func id3Values(s string) []string {
	var out []string
	for _, v := range strings.Split(s, "\x00") {
		if v != "" {
			out = append(out, v)
		}
	}
	return out
}

// genreName turns "(17)", "17" or "(17)Rock" into a name.
func id3GenreName(v string) string {
	s := v
	if strings.HasPrefix(s, "(") {
		if i := strings.IndexByte(s, ')'); i > 0 {
			if rest := s[i+1:]; rest != "" && !strings.HasPrefix(rest, "(") {
				return rest // "(17)Rock": the refinement is the name
			}
			s = s[1:i]
		}
	}
	if n, err := strconv.Atoi(s); err == nil && n >= 0 && n < len(id3Genres) {
		return id3Genres[n]
	}
	return v
}

// id3Pairs turns frames into Vorbis-style pairs, and returns the frames that
// have no such form (to be written back as they are).
func id3Pairs(frames []id3Frame) (pairs [][2]string, keep []id3Frame) {
	add := func(k string, vals ...string) {
		for _, v := range vals {
			if v != "" {
				pairs = append(pairs, [2]string{k, v})
			}
		}
	}
	text := func(f id3Frame) string {
		if len(f.body) < 1 {
			return ""
		}
		return decodeID3Text(f.body[0], f.body[1:])
	}
	var year, dayMonth string
	haveDate := false
	for _, f := range frames {
		if f.id == "TDRC" && text(f) != "" {
			haveDate = true
		}
	}
	for _, f := range frames {
		switch {
		case f.id == "TRCK" || f.id == "TPOS":
			num, total, _ := strings.Cut(text(f), "/")
			if f.id == "TRCK" {
				add("TRACKNUMBER", strings.TrimSpace(num))
				add("TRACKTOTAL", strings.TrimSpace(total))
			} else {
				add("DISCNUMBER", strings.TrimSpace(num))
				add("DISCTOTAL", strings.TrimSpace(total))
			}
		case f.id == "TYER":
			year = text(f)
		case f.id == "TDAT":
			dayMonth = text(f)
		case f.id == "TIME" || f.id == "TRDA" || f.id == "TSIZ":
			// 2.3 leftovers with no 2.4 form
		case f.id == "TORY":
			add("ORIGINALDATE", text(f))
		case f.id == "TCON":
			for _, v := range id3Values(text(f)) {
				add("GENRE", id3GenreName(v))
			}
		case f.id == "TXXX":
			if len(f.body) < 1 {
				continue
			}
			d, v := cutID3Text(f.body[0], f.body[1:])
			desc := decodeID3Text(f.body[0], d)
			key, ok := id3DescToKey[strings.ToLower(desc)]
			if !ok {
				key = strings.ToUpper(desc)
			}
			if !ValidKey(key) {
				keep = append(keep, f)
				continue
			}
			add(key, id3Values(decodeID3Text(f.body[0], v))...)
		case f.id == "COMM" || f.id == "USLT":
			if len(f.body) < 5 {
				continue
			}
			d, v := cutID3Text(f.body[0], f.body[4:])
			if len(d) != 0 && !(len(d) == 2 && (f.body[0] == 1 || f.body[0] == 2)) { // a described comment is something else (iTunes data and the like)
				keep = append(keep, f)
				continue
			}
			key := "COMMENT"
			if f.id == "USLT" {
				key = "LYRICS"
			}
			add(key, strings.TrimRight(decodeID3Text(f.body[0], v), "\x00"))
		case f.id == "UFID":
			owner, id, _ := bytes.Cut(f.body, []byte{0})
			if string(owner) == "http://musicbrainz.org" {
				add("MUSICBRAINZ_TRACKID", string(id))
			} else {
				keep = append(keep, f)
			}
		case f.id[0] == 'T':
			key, ok := id3FrameToKey[f.id]
			if !ok {
				key = f.id // an uncommon text frame goes by its own name
			}
			add(key, id3Values(text(f))...)
		default:
			keep = append(keep, f)
		}
	}
	if !haveDate && year != "" {
		date := year
		if len(dayMonth) == 4 && len(year) == 4 { // DDMM
			date = year + "-" + dayMonth[2:] + "-" + dayMonth[:2]
		}
		// (where the first date-like tag was, near enough: in front)
		pairs = append([][2]string{{"DATE", date}}, pairs...)
	}
	return pairs, keep
}

func textFrame(id string, vals []string) id3Frame {
	return id3Frame{id, append([]byte{3}, strings.Join(vals, "\x00")...)}
}

// id3Frames turns pairs into frames (the inverse of id3Pairs).
func id3Frames(pairs [][2]string) ([]id3Frame, error) {
	var order []string
	vals := map[string][]string{}
	for _, p := range pairs {
		k := strings.ToUpper(strings.TrimSpace(p[0]))
		if a, ok := id3Alias[k]; ok {
			k = a
		}
		if !ValidKey(k) {
			return nil, fmt.Errorf("invalid tag key %q", p[0])
		}
		if strings.TrimSpace(p[1]) == "" {
			continue
		}
		if _, seen := vals[k]; !seen {
			order = append(order, k)
		}
		vals[k] = append(vals[k], strings.ReplaceAll(p[1], "\x00", ""))
	}
	var frames []id3Frame
	numbered := func(num, total, id string) {
		n, t := vals[num], vals[total]
		if len(n) == 0 && len(t) == 0 {
			return
		}
		v := ""
		if len(n) > 0 {
			v = n[0]
		}
		if len(t) > 0 && !strings.Contains(v, "/") {
			v += "/" + t[0]
		}
		frames = append(frames, textFrame(id, []string{v}))
		delete(vals, num)
		delete(vals, total)
	}
	for _, k := range order {
		v, ok := vals[k]
		if !ok {
			continue // already written with its partner
		}
		switch k {
		case "TRACKNUMBER", "TRACKTOTAL":
			numbered("TRACKNUMBER", "TRACKTOTAL", "TRCK")
		case "DISCNUMBER", "DISCTOTAL":
			numbered("DISCNUMBER", "DISCTOTAL", "TPOS")
		case "COMMENT", "LYRICS":
			id := "COMM"
			if k == "LYRICS" {
				id = "USLT"
			}
			body := append([]byte{3, 'e', 'n', 'g', 0}, strings.Join(v, "\n\n")...)
			frames = append(frames, id3Frame{id, body})
		case "MUSICBRAINZ_TRACKID":
			frames = append(frames, id3Frame{"UFID", append([]byte("http://musicbrainz.org\x00"), v[0]...)})
		default:
			if id, ok := id3KeyToFrame[k]; ok {
				frames = append(frames, textFrame(id, v))
			} else if len(k) == 4 && k[0] == 'T' && k != "TXXX" && validFrameID([]byte(k)) && id3FrameToKey[k] == "" {
				frames = append(frames, textFrame(k, v)) // an uncommon text frame, by its own name
			} else {
				desc, ok := id3KeyToDesc[k]
				if !ok {
					desc = k
				}
				frames = append(frames, id3Frame{"TXXX", append(append([]byte{3}, append([]byte(desc), 0)...), strings.Join(v, "\x00")...)})
			}
		}
	}
	return frames, nil
}

// buildID3 serialises frames as a 2.4 tag with some padding after them.
func buildID3(frames []id3Frame, padding int) ([]byte, error) {
	var b bytes.Buffer
	b.Write([]byte{'I', 'D', '3', 4, 0, 0, 0, 0, 0, 0})
	for _, f := range frames {
		if len(f.id) != 4 || len(f.body) == 0 {
			continue
		}
		if len(f.body) >= 1<<28 {
			return nil, fmt.Errorf("a %s frame is too large for a tag", f.id)
		}
		var h [10]byte
		copy(h[:4], f.id)
		putSyncsafe(h[4:8], len(f.body))
		b.Write(h[:])
		b.Write(f.body)
	}
	b.Write(make([]byte, padding))
	out := b.Bytes()
	if len(out)-10 >= 1<<28 {
		return nil, fmt.Errorf("the tag would be too large")
	}
	putSyncsafe(out[6:10], len(out)-10)
	return out, nil
}

// id3Write rebuilds a tag: the given pairs, plus whatever non-text frames the
// old tag (if any) held. Returns the old tag's pairs too, unused by callers
// that only write.
func id3Rebuild(old []byte, pairs [][2]string, padding int) ([]byte, error) {
	var keep []id3Frame
	if len(old) > 0 {
		if frames, err := parseID3(old); err == nil {
			_, keep = id3Pairs(frames)
		}
	}
	frames, err := id3Frames(pairs)
	if err != nil {
		return nil, err
	}
	return buildID3(append(frames, keep...), padding)
}

// id3WithPicture rebuilds a tag with one front-cover picture in place of any pictures it had.
func id3WithPicture(old []byte, img []byte, mime string, padding int) ([]byte, error) {
	var frames []id3Frame
	if len(old) > 0 {
		all, err := parseID3(old)
		if err != nil {
			return nil, err
		}
		for _, f := range all {
			if f.id != "APIC" {
				frames = append(frames, f)
			}
		}
		// frames written by older versions are renamed on the way through
		pairs, keep := id3Pairs(frames)
		text, err := id3Frames(pairs)
		if err != nil {
			return nil, err
		}
		frames = append(text, keep...)
	}
	body := append([]byte{0}, mime...)
	body = append(body, 0, 3, 0) // front cover, no description
	frames = append(frames, id3Frame{"APIC", append(body, img...)})
	return buildID3(frames, padding)
}

// --- MP3 files ---

// mp3Layout finds the ID3v2 tag(s) at the front of an MP3 file and the old
// ID3v1 tag at its end, if any.
func mp3Layout(f *os.File) (tag []byte, audioStart, audioEnd int64, err error) {
	st, err := f.Stat()
	if err != nil {
		return nil, 0, 0, err
	}
	audioEnd = st.Size()
	var head [10]byte
	for {
		n, _ := f.ReadAt(head[:], audioStart)
		l := id3TagLen(head[:n])
		if l == 0 || audioStart+int64(l) > st.Size() {
			break
		}
		if tag == nil { // the first tag is the tag; any more are skipped
			tag = make([]byte, l)
			if _, err := f.ReadAt(tag, audioStart); err != nil {
				return nil, 0, 0, err
			}
		}
		audioStart += int64(l)
	}
	if audioEnd-audioStart >= 128 {
		var v1 [3]byte
		f.ReadAt(v1[:], audioEnd-128)
		if string(v1[:]) == "TAG" {
			audioEnd -= 128
		}
	}
	return tag, audioStart, audioEnd, nil
}

type mp3Format struct{}

func (mp3Format) read(path string) ([][2]string, error) {
	f, err := os.Open(path)
	if err != nil {
		return nil, err
	}
	defer f.Close()
	tag, _, _, err := mp3Layout(f)
	if err != nil || tag == nil {
		return nil, err
	}
	frames, err := parseID3(tag)
	if err != nil {
		return nil, err
	}
	pairs, _ := id3Pairs(frames)
	return pairs, nil
}

// rewrite replaces the file's tag with what build makes of the old one. The
// audio is copied byte for byte. An ID3v1 tag at the end (30-character fields,
// no way to say most of what the new tag says, and stale the moment the new
// one differs) is dropped.
func (mp3Format) rewrite(path string, build func(old []byte) ([]byte, error)) error {
	return replaceFile(path, func(src *os.File, dst io.Writer) error {
		old, start, end, err := mp3Layout(src)
		if err != nil {
			return err
		}
		if end-start < 4 {
			return fmt.Errorf("%s has no audio in it", path)
		}
		tag, err := build(old)
		if err != nil {
			return err
		}
		if _, err := dst.Write(tag); err != nil {
			return err
		}
		_, err = io.Copy(dst, io.NewSectionReader(src, start, end-start))
		return err
	})
}

func (m mp3Format) write(path string, pairs [][2]string) error {
	return m.rewrite(path, func(old []byte) ([]byte, error) { return id3Rebuild(old, pairs, 1024) })
}

func (m mp3Format) picture(path string, img []byte, mime string) error {
	return m.rewrite(path, func(old []byte) ([]byte, error) { return id3WithPicture(old, img, mime, 1024) })
}
