package tags

import (
	"bytes"
	"encoding/binary"
	"fmt"
	"io"
	"os"
	"strconv"
	"strings"
	"unicode/utf16"
)

// MP4 (.m4a): Apple Lossless and AAC.
//
// An MP4 file is a tree of atoms. The tags are the iTunes-style list at
// moov/udta/meta/ilst: one atom per tag, a few dozen of them with fixed
// four-character names, and anything else as a "----" atom naming itself.
// The names follow MusicBrainz Picard, as the ID3 tables do.
//
// The audio sits in "mdat", and the index in moov points into it by position
// in the file. So when moov comes first and changes size, every one of those
// positions is moved by the difference. Padding beside the tags is used up
// first, which usually leaves the size, and so the index, as it was.
//
// Fragmented files (streaming segments) are refused.

type mp4Box struct {
	typ  string
	body []byte
}

// mp4Boxes splits the inside of a container atom. The bodies point into b.
func mp4Boxes(b []byte) ([]mp4Box, error) {
	var out []mp4Box
	for len(b) >= 8 {
		size, head := uint64(binary.BigEndian.Uint32(b)), uint64(8)
		switch size {
		case 0:
			size = uint64(len(b))
		case 1:
			if len(b) < 16 {
				return nil, fmt.Errorf("the MP4 file is malformed")
			}
			size, head = binary.BigEndian.Uint64(b[8:]), 16
		}
		if size < head || size > uint64(len(b)) {
			return nil, fmt.Errorf("the MP4 file is malformed (a %q atom runs past its end)", string(b[4:8]))
		}
		out = append(out, mp4Box{string(b[4:8]), b[head:size]})
		b = b[size:]
	}
	return out, nil // (a few zero bytes may end a list; they are dropped)
}

func mp4Put(typ string, body []byte) []byte {
	b := make([]byte, 8, 8+len(body))
	binary.BigEndian.PutUint32(b, uint32(8+len(body)))
	copy(b[4:], typ)
	return append(b, body...)
}

func mp4Join(boxes []mp4Box) []byte {
	var b []byte
	for _, x := range boxes {
		b = append(b, mp4Put(x.typ, x.body)...)
	}
	return b
}

// Atoms holding text, and their Vorbis-comment names.
var mp4Text = [][2]string{
	{"TITLE", "\xa9nam"}, {"ARTIST", "\xa9ART"}, {"ALBUM", "\xa9alb"}, {"ALBUMARTIST", "aART"},
	{"DATE", "\xa9day"}, {"GENRE", "\xa9gen"}, {"COMPOSER", "\xa9wrt"}, {"COMMENT", "\xa9cmt"},
	{"GROUPING", "\xa9grp"}, {"LYRICS", "\xa9lyr"}, {"ENCODEDBY", "\xa9too"}, {"COPYRIGHT", "cprt"},
	{"ALBUMSORT", "soal"}, {"ARTISTSORT", "soar"}, {"ALBUMARTISTSORT", "soaa"}, {"TITLESORT", "sonm"},
	{"COMPOSERSORT", "soco"}, {"WORK", "\xa9wrk"}, {"MOVEMENTNAME", "\xa9mvn"},
}

var mp4KeyToAtom, mp4AtomToKey = map[string]string{}, map[string]string{}

func init() {
	for _, p := range mp4Text {
		mp4KeyToAtom[p[0]], mp4AtomToKey[p[1]] = p[1], p[0]
	}
}

const mp4Mean = "com.apple.iTunes"

// The name a "----" atom gives a key, and back.
func mp4FreeName(key string) string {
	if key == "MUSICBRAINZ_TRACKID" {
		return "MusicBrainz Track Id"
	}
	if d, ok := id3KeyToDesc[key]; ok {
		return d
	}
	return key
}

func mp4FreeKey(name string) string {
	if strings.EqualFold(name, "MusicBrainz Track Id") {
		return "MUSICBRAINZ_TRACKID"
	}
	if k, ok := id3DescToKey[strings.ToLower(name)]; ok {
		return k
	}
	return strings.ToUpper(name)
}

// mp4Data is one value inside a tag atom.
type mp4Data struct {
	kind uint32 // 1 text, 2 UTF-16 text, 13 JPEG, 14 PNG, 21 integer, 0 as the atom defines
	b    []byte
}

func mp4DataBox(kind uint32, payload []byte) mp4Box {
	b := make([]byte, 8, 8+len(payload))
	binary.BigEndian.PutUint32(b, kind)
	return mp4Box{"data", append(b, payload...)}
}

// mp4Item reads one tag atom: its values and, for a "----" atom, who defined
// it and what it calls itself.
func mp4Item(x mp4Box) (mean, name string, data []mp4Data, ok bool) {
	kids, err := mp4Boxes(x.body)
	if err != nil {
		return "", "", nil, false
	}
	for _, k := range kids {
		switch {
		case k.typ == "data" && len(k.body) >= 8:
			data = append(data, mp4Data{binary.BigEndian.Uint32(k.body) & 0xffffff, k.body[8:]})
		case k.typ == "mean" && len(k.body) >= 4:
			mean = string(k.body[4:])
		case k.typ == "name" && len(k.body) >= 4:
			name = string(k.body[4:])
		}
	}
	return mean, name, data, len(data) > 0
}

func (d mp4Data) text() (string, bool) {
	switch d.kind {
	case 1:
		return strings.TrimRight(string(d.b), "\x00"), true
	case 2:
		u := make([]uint16, len(d.b)/2)
		for i := range u {
			u[i] = binary.BigEndian.Uint16(d.b[2*i:])
		}
		return strings.TrimRight(string(utf16.Decode(u)), "\x00"), true
	}
	return "", false
}

func (d mp4Data) number() int {
	n := 0
	for _, c := range d.b[:min(len(d.b), 4)] {
		n = n<<8 | int(c)
	}
	return n
}

// mp4Pairs reads a tag list. keep holds the atoms that are not shown as tags
// (pictures, flags, anything not text); names is how each "----" atom spelt
// its own name, by key.
func mp4Pairs(items []mp4Box) (pairs [][2]string, keep []mp4Box, names map[string]string) {
	names = map[string]string{}
	add := func(k, v string) {
		if v != "" {
			pairs = append(pairs, [2]string{k, v})
		}
	}
	texts := func(data []mp4Data) (vals []string, ok bool) {
		for _, d := range data {
			v, isText := d.text()
			if !isText {
				return nil, false
			}
			vals = append(vals, v)
		}
		return vals, true
	}
	var trknAt, diskAt = -1, -1 // where the numbered atoms' own numbers went
	for _, x := range items {
		mean, name, data, ok := mp4Item(x)
		if !ok {
			keep = append(keep, x)
			continue
		}
		switch {
		case x.typ == "----":
			key := mp4FreeKey(name)
			vals, isText := texts(data)
			if mean != mp4Mean || !isText || !ValidKey(key) {
				keep = append(keep, x)
				continue
			}
			names[key] = name
			for _, v := range vals {
				add(key, v)
			}
		case x.typ == "trkn" || x.typ == "disk":
			if len(data[0].b) < 6 {
				keep = append(keep, x)
				continue
			}
			num, total := "TRACKNUMBER", "TRACKTOTAL"
			if x.typ == "disk" {
				num, total = "DISCNUMBER", "DISCTOTAL"
			}
			if n := binary.BigEndian.Uint16(data[0].b[2:]); n > 0 {
				if x.typ == "trkn" {
					trknAt = len(pairs)
				} else {
					diskAt = len(pairs)
				}
				add(num, strconv.Itoa(int(n)))
			}
			if n := binary.BigEndian.Uint16(data[0].b[4:]); n > 0 {
				add(total, strconv.Itoa(int(n)))
			}
		case x.typ == "gnre":
			if n := data[0].number(); n >= 1 && n <= len(id3Genres) {
				add("GENRE", id3Genres[n-1])
			}
		case x.typ == "tmpo" && (data[0].kind == 21 || data[0].kind == 0):
			add("BPM", strconv.Itoa(data[0].number()))
		case x.typ == "cpil" && (data[0].kind == 21 || data[0].kind == 0):
			add("COMPILATION", strconv.Itoa(data[0].number()))
		default:
			key, known := mp4AtomToKey[x.typ]
			vals, isText := texts(data)
			if !known || !isText {
				keep = append(keep, x)
				continue
			}
			for _, v := range vals {
				add(key, v)
			}
		}
	}
	// A number with a letter ("11a") does not fit the numbered atom and is
	// written beside it in full; that one is the track's number.
	drop := map[int]bool{}
	for i, at := range []int{trknAt, diskAt} {
		key := []string{"TRACKNUMBER", "DISCNUMBER"}[i]
		if _, full := names[key]; full && at >= 0 {
			drop[at] = true
		}
	}
	if len(drop) > 0 {
		var kept [][2]string
		for i, p := range pairs {
			if !drop[i] {
				kept = append(kept, p)
			}
		}
		pairs = kept
	}
	return pairs, keep, names
}

// mp4Items turns pairs into tag atoms (the inverse of mp4Pairs).
func mp4Items(pairs [][2]string, names map[string]string) ([]mp4Box, error) {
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
	var items []mp4Box
	text := func(typ string, v []string) {
		var kids []mp4Box
		for _, s := range v {
			kids = append(kids, mp4DataBox(1, []byte(s)))
		}
		items = append(items, mp4Box{typ, mp4Join(kids)})
	}
	free := func(key string, v []string) {
		name, ok := names[key]
		if !ok {
			name = mp4FreeName(key)
		}
		kids := []mp4Box{
			{"mean", append(make([]byte, 4), mp4Mean...)},
			{"name", append(make([]byte, 4), name...)},
		}
		for _, s := range v {
			kids = append(kids, mp4DataBox(1, []byte(s)))
		}
		items = append(items, mp4Box{"----", mp4Join(kids)})
	}
	// whole reports a number the numbered atoms can hold; lead is the digits it starts with.
	whole := func(s string) (n int, ok bool) {
		n, err := strconv.Atoi(strings.TrimSpace(s))
		return n, err == nil && n >= 0 && n <= 0xffff
	}
	lead := func(s string) int {
		s = strings.TrimSpace(s)
		i := 0
		for i < len(s) && s[i] >= '0' && s[i] <= '9' {
			i++
		}
		n, _ := whole(s[:i])
		return n
	}
	numbered := func(numKey, totalKey, typ string) {
		num, total := "", ""
		if v := vals[numKey]; len(v) > 0 {
			num = v[0]
		}
		if v := vals[totalKey]; len(v) > 0 {
			total = v[0]
		}
		if n, t, both := strings.Cut(num, "/"); both && total == "" {
			num, total = strings.TrimSpace(n), strings.TrimSpace(t)
		}
		delete(vals, numKey)
		delete(vals, totalKey)
		n, nOK := whole(num)
		t, tOK := whole(total)
		if num == "" {
			nOK = true
		} else if !nOK {
			n = lead(num)
		}
		if total == "" {
			tOK = true
		} else if !tOK {
			t = lead(total)
		}
		if n > 0 || t > 0 {
			b := make([]byte, 8)
			binary.BigEndian.PutUint16(b[2:], uint16(n))
			binary.BigEndian.PutUint16(b[4:], uint16(t))
			if typ == "disk" {
				b = b[:6]
			}
			items = append(items, mp4Box{typ, mp4Join([]mp4Box{mp4DataBox(0, b)})})
		}
		if !nOK {
			free(numKey, []string{num})
		}
		if !tOK {
			free(totalKey, []string{total})
		}
	}
	for _, k := range order {
		v, ok := vals[k]
		if !ok {
			continue // already written with its partner
		}
		switch k {
		case "TRACKNUMBER", "TRACKTOTAL":
			numbered("TRACKNUMBER", "TRACKTOTAL", "trkn")
		case "DISCNUMBER", "DISCTOTAL":
			numbered("DISCNUMBER", "DISCTOTAL", "disk")
		case "BPM":
			if n, ok := whole(v[0]); ok && len(v) == 1 {
				items = append(items, mp4Box{"tmpo", mp4Join([]mp4Box{mp4DataBox(21, []byte{byte(n >> 8), byte(n)})})})
			} else {
				free(k, v)
			}
		case "COMPILATION":
			if len(v) == 1 && (v[0] == "0" || v[0] == "1") {
				items = append(items, mp4Box{"cpil", mp4Join([]mp4Box{mp4DataBox(21, []byte{v[0][0] - '0'})})})
			} else {
				free(k, v)
			}
		default:
			if typ, ok := mp4KeyToAtom[k]; ok {
				text(typ, v)
			} else {
				free(k, v)
			}
		}
	}
	return items, nil
}

// --- the file ---

type mp4Atom struct {
	typ  string
	off  int64 // of the atom's header
	size int64 // header and all
}

// mp4Layout lists the file's top-level atoms and reads moov whole.
func mp4Layout(f *os.File) (top []mp4Atom, moovAt int, moov []byte, err error) {
	st, err := f.Stat()
	if err != nil {
		return nil, 0, nil, err
	}
	moovAt = -1
	for off := int64(0); off+8 <= st.Size(); {
		var h [16]byte
		if _, err := f.ReadAt(h[:8], off); err != nil {
			return nil, 0, nil, err
		}
		size, head := int64(binary.BigEndian.Uint32(h[:])), int64(8)
		switch size {
		case 0:
			size = st.Size() - off
		case 1:
			if _, err := f.ReadAt(h[8:], off+8); err != nil {
				return nil, 0, nil, fmt.Errorf("not an MP4 file")
			}
			size, head = int64(binary.BigEndian.Uint64(h[8:])), 16
		}
		typ := string(h[4:8])
		if size < head || off+size > st.Size() {
			if len(top) == 0 {
				return nil, 0, nil, fmt.Errorf("not an MP4 file")
			}
			return nil, 0, nil, fmt.Errorf("the file is cut short or malformed (a %q atom runs past its end)", typ)
		}
		switch typ {
		case "moof", "sidx", "styp":
			return nil, 0, nil, fmt.Errorf("fragmented MP4 files are not supported")
		case "moov":
			if moovAt >= 0 {
				return nil, 0, nil, fmt.Errorf("an MP4 file with two indexes in it")
			}
			if size > maxTagBytes {
				return nil, 0, nil, fmt.Errorf("the MP4 index is too large to read")
			}
			moovAt = len(top)
			moov = make([]byte, size-head)
			if _, err := f.ReadAt(moov, off+head); err != nil {
				return nil, 0, nil, err
			}
		}
		top = append(top, mp4Atom{typ, off, size})
		off += size
	}
	if moovAt < 0 {
		return nil, 0, nil, fmt.Errorf("not an MP4 file")
	}
	return top, moovAt, moov, nil
}

func mp4Find(boxes []mp4Box, typ string) int {
	for i, x := range boxes {
		if x.typ == typ {
			return i
		}
	}
	return -1
}

// A meta atom starts with four bytes of version and flags, except in files
// written the QuickTime way, where its children follow directly.
func mp4MetaPrefix(body []byte) int {
	if len(body) >= 8 && string(body[4:8]) == "hdlr" {
		return 0
	}
	return min(4, len(body))
}

// mp4TagList digs the tag atoms out of moov.
func mp4TagList(moov []byte) ([]mp4Box, error) {
	path := []string{"udta", "meta", "ilst"}
	b := moov
	for _, typ := range path {
		kids, err := mp4Boxes(b)
		if err != nil {
			return nil, err
		}
		i := mp4Find(kids, typ)
		if i < 0 {
			return nil, nil
		}
		b = kids[i].body
		if typ == "meta" {
			b = b[mp4MetaPrefix(b):]
		}
	}
	return mp4Boxes(b)
}

// mp4Shift moves every position in moov's index that lies past from by delta.
func mp4Shift(kids []mp4Box, from, delta int64) error {
	for _, x := range kids {
		switch x.typ {
		case "trak", "mdia", "minf", "stbl":
			sub, err := mp4Boxes(x.body)
			if err != nil {
				return err
			}
			if err := mp4Shift(sub, from, delta); err != nil {
				return err
			}
		case "stco", "co64":
			width := 4
			if x.typ == "co64" {
				width = 8
			}
			if len(x.body) < 8 {
				return fmt.Errorf("the MP4 index is malformed")
			}
			n := int(binary.BigEndian.Uint32(x.body[4:]))
			if n < 0 || n > (len(x.body)-8)/width {
				return fmt.Errorf("the MP4 index is malformed")
			}
			for i := 0; i < n; i++ {
				e := x.body[8+i*width:]
				if width == 4 {
					if at := int64(binary.BigEndian.Uint32(e)); at >= from {
						if at+delta < 0 || at+delta > 0xffffffff {
							return fmt.Errorf("the file would be too large for its index")
						}
						binary.BigEndian.PutUint32(e, uint32(at+delta))
					}
				} else if at := int64(binary.BigEndian.Uint64(e)); at >= from {
					binary.BigEndian.PutUint64(e, uint64(at+delta))
				}
			}
		}
	}
	return nil
}

var mp4Handler = append(append(make([]byte, 8), "mdirappl"...), make([]byte, 9)...)

type mp4Format struct{}

func (mp4Format) read(path string) ([][2]string, error) {
	f, err := os.Open(path)
	if err != nil {
		return nil, err
	}
	defer f.Close()
	_, _, moov, err := mp4Layout(f)
	if err != nil {
		return nil, err
	}
	items, err := mp4TagList(moov)
	if err != nil {
		return nil, err
	}
	pairs, _, _ := mp4Pairs(items)
	return pairs, nil
}

// rewrite copies the file with its tag list replaced by what edit makes of the old one.
func (mp4Format) rewrite(path string, edit func(old []mp4Box) ([]mp4Box, error)) error {
	return replaceFile(path, func(src *os.File, dst io.Writer) error {
		top, moovAt, moov, err := mp4Layout(src)
		if err != nil {
			return err
		}
		moovKids, err := mp4Boxes(moov)
		if err != nil {
			return err
		}
		if mp4Find(moovKids, "cmov") >= 0 {
			return fmt.Errorf("MP4 files with a compressed index are not supported")
		}
		// Down to the tag list, making what is missing on the way.
		ui := mp4Find(moovKids, "udta")
		if ui < 0 {
			moovKids = append(moovKids, mp4Box{typ: "udta"})
			ui = len(moovKids) - 1
		}
		udtaKids, err := mp4Boxes(moovKids[ui].body)
		if err != nil {
			return err
		}
		mi := mp4Find(udtaKids, "meta")
		oldMeta := 0
		var metaPrefix []byte
		var metaKids []mp4Box
		if mi < 0 {
			udtaKids = append(udtaKids, mp4Box{typ: "meta"})
			mi = len(udtaKids) - 1
			metaPrefix = make([]byte, 4)
			metaKids = []mp4Box{{"hdlr", mp4Handler}}
		} else {
			body := udtaKids[mi].body
			oldMeta = len(body)
			n := mp4MetaPrefix(body)
			metaPrefix = body[:n]
			if metaKids, err = mp4Boxes(body[n:]); err != nil {
				return err
			}
		}
		var old []mp4Box
		ii := mp4Find(metaKids, "ilst")
		if ii >= 0 {
			if old, err = mp4Boxes(metaKids[ii].body); err != nil {
				return err
			}
		}
		items, err := edit(old)
		if err != nil {
			return err
		}
		list := mp4Box{"ilst", mp4Join(items)}
		var kids []mp4Box
		for i, k := range metaKids {
			switch {
			case i == ii:
				kids = append(kids, list)
			case k.typ != "free":
				kids = append(kids, k)
			}
		}
		if ii < 0 {
			kids = append(kids, list)
		}
		// Padding: what keeps the size as it was if that can be done, some fresh otherwise.
		meta := append(append([]byte(nil), metaPrefix...), mp4Join(kids)...)
		pad := 2048
		if slack := oldMeta - len(meta); slack == 0 {
			pad = -1
		} else if slack >= 8 && slack <= 1<<16 {
			pad = slack - 8
		}
		if pad >= 0 {
			meta = append(meta, mp4Put("free", make([]byte, pad))...)
		}
		udtaKids[mi].body = meta
		moovKids[ui].body = mp4Join(udtaKids)
		size := int64(8)
		for _, k := range moovKids {
			size += 8 + int64(len(k.body))
		}
		if size > 0xffffffff {
			return fmt.Errorf("the tags would be too large")
		}
		delta := size - top[moovAt].size
		if delta != 0 {
			if err := mp4Shift(moovKids, top[moovAt].off, delta); err != nil {
				return err
			}
		}
		for i, a := range top {
			if i == moovAt {
				if _, err := dst.Write(mp4Put("moov", mp4Join(moovKids))); err != nil {
					return err
				}
				continue
			}
			if _, err := io.Copy(dst, io.NewSectionReader(src, a.off, a.size)); err != nil {
				return err
			}
		}
		return nil
	})
}

func (m mp4Format) write(path string, pairs [][2]string) error {
	return m.rewrite(path, func(old []mp4Box) ([]mp4Box, error) {
		_, keep, names := mp4Pairs(old)
		items, err := mp4Items(pairs, names)
		return append(items, keep...), err
	})
}

// A cover is a "covr" atom; it can say JPEG or PNG and nothing else.
func (m mp4Format) picture(path string, img []byte, mime string) error {
	kind := uint32(13)
	switch {
	case mime == "image/png":
		kind = 14
	case mime != "image/jpeg" || !bytes.HasPrefix(img, []byte{0xff, 0xd8}):
		return fmt.Errorf("a cover in an MP4 file has to be a JPEG or a PNG")
	}
	return m.rewrite(path, func(old []mp4Box) ([]mp4Box, error) {
		var items []mp4Box
		for _, x := range old {
			if x.typ != "covr" {
				items = append(items, x)
			}
		}
		return append(items, mp4Box{"covr", mp4Join([]mp4Box{mp4DataBox(kind, img)})}), nil
	})
}
