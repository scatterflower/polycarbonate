package tags

import (
	"bytes"
	"encoding/binary"
	"fmt"
	"io"
	"os"
	"strings"
	"unicode/utf8"
)

// WAV and AIFF.
//
// Both are a list of chunks inside one outer chunk (little-endian "RIFF" for
// WAV, big-endian "FORM" for AIFF). Neither has a real tag format of its own:
// WAV has a short list of text fields (LIST/INFO), AIFF has a name and an
// author. The convention that works everywhere is an ID3 tag carried as a
// chunk, so that is where the tags go ("id3 " in WAV, "ID3 " in AIFF). The
// native text fields are kept in step with it for software that only reads
// those. The audio chunk is copied as it is.

type riffChunk struct {
	id   string
	off  int64 // of the chunk's data
	size int64
}

type riffFile struct {
	order  binary.ByteOrder
	form   string // "WAVE", "AIFF" or "AIFC"
	chunks []riffChunk
}

func scanRIFF(f *os.File) (*riffFile, error) {
	st, err := f.Stat()
	if err != nil {
		return nil, err
	}
	var h [12]byte
	if _, err := f.ReadAt(h[:], 0); err != nil {
		return nil, fmt.Errorf("not a WAV or AIFF file")
	}
	r := &riffFile{form: string(h[8:12])}
	switch {
	case string(h[:4]) == "RIFF" && r.form == "WAVE":
		r.order = binary.LittleEndian
	case string(h[:4]) == "FORM" && (r.form == "AIFF" || r.form == "AIFC"):
		r.order = binary.BigEndian
	case string(h[:4]) == "RF64" || string(h[:4]) == "BW64":
		return nil, fmt.Errorf("64-bit WAV files are not supported")
	default:
		return nil, fmt.Errorf("not a WAV or AIFF file")
	}
	for off := int64(12); off+8 <= st.Size(); {
		var ch [8]byte
		if _, err := f.ReadAt(ch[:], off); err != nil {
			return nil, err
		}
		size := int64(r.order.Uint32(ch[4:]))
		if off+8+size > st.Size() {
			return nil, fmt.Errorf("the file is cut short or malformed (a %q chunk runs past its end)", string(ch[:4]))
		}
		r.chunks = append(r.chunks, riffChunk{string(ch[:4]), off + 8, size})
		off += 8 + size + size&1
	}
	return r, nil
}

func (r *riffFile) isTag(id string) bool { return strings.EqualFold(id, "id3 ") }

func (r *riffFile) data(f *os.File, c riffChunk) ([]byte, error) {
	if c.size > 256<<20 {
		return nil, fmt.Errorf("a %q chunk is too large to read", c.id)
	}
	b := make([]byte, c.size)
	_, err := f.ReadAt(b, c.off)
	return b, err
}

// WAV's native text fields and the tags they correspond to.
var riffInfo = [][2]string{
	{"INAM", "TITLE"}, {"IART", "ARTIST"}, {"IPRD", "ALBUM"}, {"ICRD", "DATE"},
	{"IGNR", "GENRE"}, {"ITRK", "TRACKNUMBER"}, {"ICMT", "COMMENT"}, {"ICOP", "COPYRIGHT"},
}

func infoText(b []byte) string {
	b = bytes.TrimRight(b, "\x00")
	if utf8.Valid(b) {
		return string(b)
	}
	return latin1(b)
}

// parseInfo reads a LIST/INFO chunk's fields.
func parseInfo(b []byte) (fields [][2]string) {
	for b = b[4:]; len(b) >= 8; {
		n := int(binary.LittleEndian.Uint32(b[4:]))
		if 8+n > len(b) {
			break
		}
		fields = append(fields, [2]string{string(b[:4]), infoText(b[8 : 8+n])})
		b = b[min(len(b), 8+n+n&1):]
	}
	return
}

// nativePairs reads the tags a file has without an ID3 chunk.
func (r *riffFile) nativePairs(f *os.File) (pairs [][2]string) {
	for _, c := range r.chunks {
		b, err := r.data(f, c)
		if err != nil {
			continue
		}
		switch {
		case r.form == "WAVE" && c.id == "LIST" && len(b) >= 4 && string(b[:4]) == "INFO":
			for _, fl := range parseInfo(b) {
				for _, m := range riffInfo {
					if m[0] == fl[0] && fl[1] != "" {
						pairs = append(pairs, [2]string{m[1], fl[1]})
					}
				}
			}
		case r.form != "WAVE" && c.id == "NAME" && len(b) > 0:
			pairs = append(pairs, [2]string{"TITLE", infoText(b)})
		case r.form != "WAVE" && c.id == "AUTH" && len(b) > 0:
			pairs = append(pairs, [2]string{"ARTIST", infoText(b)})
		}
	}
	return
}

type riffFormat struct{}

func (riffFormat) read(path string) ([][2]string, error) {
	f, err := os.Open(path)
	if err != nil {
		return nil, err
	}
	defer f.Close()
	r, err := scanRIFF(f)
	if err != nil {
		return nil, err
	}
	for _, c := range r.chunks {
		if !r.isTag(c.id) {
			continue
		}
		b, err := r.data(f, c)
		if err != nil {
			return nil, err
		}
		if frames, err := parseID3(b); err == nil {
			pairs, _ := id3Pairs(frames)
			return pairs, nil
		}
	}
	return r.nativePairs(f), nil
}

// rewrite copies the file with its ID3 chunk replaced by what build makes of
// the old one. first reports the native text fields to write for the new tag
// (nil = leave them alone).
func (riffFormat) rewrite(path string, build func(old []byte, native [][2]string) (tag []byte, pairs [][2]string, err error)) error {
	return replaceFile(path, func(src *os.File, dst io.Writer) error {
		r, err := scanRIFF(src)
		if err != nil {
			return err
		}
		var old []byte
		for _, c := range r.chunks {
			if r.isTag(c.id) && old == nil {
				if old, err = r.data(src, c); err != nil {
					return err
				}
			}
		}
		tag, pairs, err := build(old, r.nativePairs(src))
		if err != nil {
			return err
		}
		first := func(key string) string {
			var vals []string
			for _, p := range pairs {
				if strings.EqualFold(p[0], key) && p[1] != "" {
					vals = append(vals, p[1])
				}
			}
			return strings.Join(vals, "; ")
		}
		var out bytes.Buffer // everything but the audio is small; the audio is streamed
		type piece struct {
			head []byte
			from int64 // copy this much of src from here, or
			n    int64
		}
		var pieces []piece
		total := int64(4) // the form type
		emit := func(id string, data []byte) {
			var h [8]byte
			copy(h[:4], id)
			r.order.PutUint32(h[4:], uint32(len(data)))
			b := append(h[:], data...)
			if len(data)&1 == 1 {
				b = append(b, 0)
			}
			pieces = append(pieces, piece{head: b})
			total += int64(len(b))
		}
		info := func(keep [][2]string) []byte { // a LIST/INFO body: the mapped fields from the tags, others as they were
			b := []byte("INFO")
			add := func(id, v string) {
				if v == "" {
					return
				}
				d := append([]byte(v), 0)
				var h [8]byte
				copy(h[:4], id)
				binary.LittleEndian.PutUint32(h[4:], uint32(len(d)))
				b = append(append(b, h[:]...), d...)
				if len(d)&1 == 1 {
					b = append(b, 0)
				}
			}
			for _, m := range riffInfo {
				add(m[0], first(m[1]))
			}
		next:
			for _, fl := range keep {
				for _, m := range riffInfo {
					if m[0] == fl[0] {
						continue next
					}
				}
				add(fl[0], fl[1])
			}
			return b
		}
		wroteInfo, wroteName, wroteAuth := false, false, false
		for _, c := range r.chunks {
			switch {
			case r.isTag(c.id):
				// replaced, at the end
			case pairs != nil && r.form == "WAVE" && c.id == "LIST" && c.size >= 4:
				b, err := r.data(src, c)
				if err != nil {
					return err
				}
				if string(b[:4]) != "INFO" {
					emit(c.id, b)
				} else if !wroteInfo {
					wroteInfo = true
					if body := info(parseInfo(b)); len(body) > 4 {
						emit("LIST", body)
					}
				}
			case pairs != nil && r.form != "WAVE" && (c.id == "NAME" || c.id == "AUTH"):
				key, done := "TITLE", &wroteName
				if c.id == "AUTH" {
					key, done = "ARTIST", &wroteAuth
				}
				if v := first(key); v != "" && !*done {
					emit(c.id, []byte(v))
				}
				*done = true
			default:
				var h [8]byte
				copy(h[:4], c.id)
				r.order.PutUint32(h[4:], uint32(c.size))
				pieces = append(pieces, piece{head: h[:], from: c.off, n: c.size + c.size&1})
				total += 8 + c.size + c.size&1
			}
		}
		if pairs != nil && r.form == "WAVE" && !wroteInfo {
			if body := info(nil); len(body) > 4 {
				emit("LIST", body)
			}
		}
		if len(tag) > 0 {
			id := "id3 "
			if r.form != "WAVE" {
				id = "ID3 "
			}
			emit(id, tag)
		}
		if total > 0xffffffff {
			return fmt.Errorf("the file would be too large for its format")
		}
		var h [12]byte
		if r.form == "WAVE" {
			copy(h[:4], "RIFF")
		} else {
			copy(h[:4], "FORM")
		}
		r.order.PutUint32(h[4:], uint32(total))
		copy(h[8:], r.form)
		out.Write(h[:])
		if _, err := dst.Write(out.Bytes()); err != nil {
			return err
		}
		st, _ := src.Stat()
		for _, p := range pieces {
			if _, err := dst.Write(p.head); err != nil {
				return err
			}
			if p.n == 0 {
				continue
			}
			n := p.n
			if p.from+n > st.Size() { // a missing pad byte at the very end
				n = st.Size() - p.from
			}
			if _, err := io.Copy(dst, io.NewSectionReader(src, p.from, n)); err != nil {
				return err
			}
			if n < p.n {
				if _, err := dst.Write([]byte{0}); err != nil {
					return err
				}
			}
		}
		return nil
	})
}

func (rf riffFormat) write(path string, pairs [][2]string) error {
	return rf.rewrite(path, func(old []byte, _ [][2]string) ([]byte, [][2]string, error) {
		tag, err := id3Rebuild(old, pairs, 0)
		if pairs == nil {
			pairs = [][2]string{}
		}
		return tag, pairs, err
	})
}

func (rf riffFormat) picture(path string, img []byte, mime string) error {
	return rf.rewrite(path, func(old []byte, native [][2]string) ([]byte, [][2]string, error) {
		if old == nil && len(native) > 0 { // tags that so far lived only in the native fields come along
			var err error
			if old, err = id3Rebuild(nil, native, 0); err != nil {
				return nil, nil, err
			}
		}
		tag, err := id3WithPicture(old, img, mime, 0)
		return tag, nil, err
	})
}
