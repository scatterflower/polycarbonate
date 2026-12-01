package tags

import (
	"encoding/binary"
	"fmt"
	"io"
	"os"
	"strings"
)

// DSD: DSF and DSDIFF (.dff).
//
// DSF has a place for tags by design: an ID3v2 tag after the audio, pointed
// at from the file's first chunk. DSDIFF has none, only a title and an artist
// in its "DIIN" chunk; the convention that players and taggers share is an
// ID3 tag carried as an "ID3 " chunk, as in AIFF. That is where the tags go,
// with the title and artist chunks kept in step. The audio is copied as it is.

const maxTagBytes = 256 << 20

func id3PairsOf(tag []byte) [][2]string {
	frames, err := parseID3(tag)
	if err != nil {
		return nil
	}
	pairs, _ := id3Pairs(frames)
	return pairs
}

// --- DSF ---

// dsfLayout finds where the audio ends and the tag after it, if any.
func dsfLayout(f *os.File) (tag []byte, audioEnd int64, err error) {
	st, err := f.Stat()
	if err != nil {
		return nil, 0, err
	}
	var h [28]byte
	if _, err := f.ReadAt(h[:], 0); err != nil || string(h[:4]) != "DSD " || binary.LittleEndian.Uint64(h[4:]) != 28 {
		return nil, 0, fmt.Errorf("not a DSF file")
	}
	ptr := int64(binary.LittleEndian.Uint64(h[20:]))
	if ptr == 0 {
		return nil, st.Size(), nil
	}
	if ptr < 28 || ptr > st.Size() {
		return nil, 0, fmt.Errorf("the DSF file is cut short or malformed")
	}
	if st.Size()-ptr > maxTagBytes {
		return nil, 0, fmt.Errorf("the tag is too large to read")
	}
	tag = make([]byte, st.Size()-ptr)
	if _, err := f.ReadAt(tag, ptr); err != nil {
		return nil, 0, err
	}
	if id3TagLen(tag) == 0 {
		tag = nil // not a tag after all: whatever it is goes
	}
	return tag, ptr, nil
}

type dsfFormat struct{}

func (dsfFormat) read(path string) ([][2]string, error) {
	f, err := os.Open(path)
	if err != nil {
		return nil, err
	}
	defer f.Close()
	tag, _, err := dsfLayout(f)
	if err != nil {
		return nil, err
	}
	return id3PairsOf(tag), nil
}

func (dsfFormat) rewrite(path string, build func(old []byte) ([]byte, error)) error {
	return replaceFile(path, func(src *os.File, dst io.Writer) error {
		old, end, err := dsfLayout(src)
		if err != nil {
			return err
		}
		tag, err := build(old)
		if err != nil {
			return err
		}
		if len(tag) <= 10 { // nothing in it
			tag = nil
		}
		var h [28]byte
		if _, err := src.ReadAt(h[:], 0); err != nil {
			return err
		}
		binary.LittleEndian.PutUint64(h[12:], uint64(end)+uint64(len(tag)))
		ptr := uint64(0)
		if tag != nil {
			ptr = uint64(end)
		}
		binary.LittleEndian.PutUint64(h[20:], ptr)
		if _, err := dst.Write(h[:]); err != nil {
			return err
		}
		if _, err := io.Copy(dst, io.NewSectionReader(src, 28, end-28)); err != nil {
			return err
		}
		_, err = dst.Write(tag)
		return err
	})
}

func (d dsfFormat) write(path string, pairs [][2]string) error {
	return d.rewrite(path, func(old []byte) ([]byte, error) { return id3Rebuild(old, pairs, 0) })
}

func (d dsfFormat) picture(path string, img []byte, mime string) error {
	return d.rewrite(path, func(old []byte) ([]byte, error) { return id3WithPicture(old, img, mime, 0) })
}

// --- DSDIFF ---

type dffChunk struct {
	id   string
	off  int64 // of the chunk's data
	size int64
}

func scanDFF(f *os.File) ([]dffChunk, error) {
	st, err := f.Stat()
	if err != nil {
		return nil, err
	}
	var h [16]byte
	if _, err := f.ReadAt(h[:], 0); err != nil || string(h[:4]) != "FRM8" || string(h[12:]) != "DSD " {
		return nil, fmt.Errorf("not a DSDIFF file")
	}
	var chunks []dffChunk
	for off := int64(16); off+12 <= st.Size(); {
		var ch [12]byte
		if _, err := f.ReadAt(ch[:], off); err != nil {
			return nil, err
		}
		size := int64(binary.BigEndian.Uint64(ch[4:]))
		if size < 0 || off+12+size > st.Size() {
			return nil, fmt.Errorf("the file is cut short or malformed (a %q chunk runs past its end)", string(ch[:4]))
		}
		chunks = append(chunks, dffChunk{string(ch[:4]), off + 12, size})
		off += 12 + size + size&1
	}
	return chunks, nil
}

func dffData(f *os.File, c dffChunk) ([]byte, error) {
	if c.size > maxTagBytes {
		return nil, fmt.Errorf("a %q chunk is too large to read", c.id)
	}
	b := make([]byte, c.size)
	_, err := f.ReadAt(b, c.off)
	return b, err
}

// dffSub splits a chunk that is itself a list of chunks.
func dffSub(b []byte) (subs [][2][]byte) {
	for len(b) >= 12 {
		n := binary.BigEndian.Uint64(b[4:])
		if n > uint64(len(b)-12) {
			break
		}
		subs = append(subs, [2][]byte{b[:4], b[12 : 12+n]})
		b = b[min(uint64(len(b)), 12+n+n&1):]
	}
	return
}

func dffChunkBytes(id string, data []byte) []byte {
	b := make([]byte, 12, 12+len(data)+1)
	copy(b, id)
	binary.BigEndian.PutUint64(b[4:], uint64(len(data)))
	b = append(b, data...)
	if len(data)&1 == 1 {
		b = append(b, 0)
	}
	return b
}

// The title and artist chunks hold a length, then the text.
func dffText(b []byte) string {
	if len(b) < 4 {
		return ""
	}
	n := int(binary.BigEndian.Uint32(b))
	return infoText(b[4:min(len(b), 4+max(n, 0))])
}

func dffNative(f *os.File, chunks []dffChunk) (pairs [][2]string) {
	for _, c := range chunks {
		if c.id != "DIIN" {
			continue
		}
		b, err := dffData(f, c)
		if err != nil {
			continue
		}
		var title, artist string
		for _, s := range dffSub(b) {
			switch string(s[0]) {
			case "DITI":
				title = dffText(s[1])
			case "DIAR":
				artist = dffText(s[1])
			}
		}
		if title != "" {
			pairs = append(pairs, [2]string{"TITLE", title})
		}
		if artist != "" {
			pairs = append(pairs, [2]string{"ARTIST", artist})
		}
	}
	return
}

type dffFormat struct{}

func (dffFormat) read(path string) ([][2]string, error) {
	f, err := os.Open(path)
	if err != nil {
		return nil, err
	}
	defer f.Close()
	chunks, err := scanDFF(f)
	if err != nil {
		return nil, err
	}
	for _, c := range chunks {
		if c.id != "ID3 " {
			continue
		}
		b, err := dffData(f, c)
		if err != nil {
			return nil, err
		}
		if pairs := id3PairsOf(b); len(pairs) > 0 {
			return pairs, nil
		}
	}
	return dffNative(f, chunks), nil
}

// rewrite copies the file with its ID3 chunk replaced by what build makes of
// the old one. pairs are the tags the title and artist chunks should follow
// (nil = leave those alone).
func (dffFormat) rewrite(path string, build func(old []byte, native [][2]string) (tag []byte, pairs [][2]string, err error)) error {
	return replaceFile(path, func(src *os.File, dst io.Writer) error {
		chunks, err := scanDFF(src)
		if err != nil {
			return err
		}
		var old []byte
		for _, c := range chunks {
			if c.id == "ID3 " && old == nil {
				if old, err = dffData(src, c); err != nil {
					return err
				}
			}
		}
		tag, pairs, err := build(old, dffNative(src, chunks))
		if err != nil {
			return err
		}
		if len(tag) <= 10 {
			tag = nil
		}
		// What the title and artist chunks should say.
		info := func(rest [][2][]byte) []byte {
			var b []byte
			for _, s := range rest {
				if id := string(s[0]); id != "DITI" && id != "DIAR" {
					b = append(b, dffChunkBytes(id, s[1])...)
				}
			}
			for _, m := range [][2]string{{"DIAR", "ARTIST"}, {"DITI", "TITLE"}} {
				var vals []string
				for _, p := range pairs {
					if strings.EqualFold(p[0], m[1]) && p[1] != "" {
						vals = append(vals, p[1])
					}
				}
				if v := strings.Join(vals, "; "); v != "" {
					d := binary.BigEndian.AppendUint32(nil, uint32(len(v)))
					b = append(b, dffChunkBytes(m[0], append(d, v...))...)
				}
			}
			return b
		}
		type piece struct {
			head []byte
			from int64
			n    int64
		}
		var pieces []piece
		total := int64(4) // the form type
		emit := func(id string, data []byte) {
			b := dffChunkBytes(id, data)
			pieces = append(pieces, piece{head: b})
			total += int64(len(b))
		}
		wroteInfo := false
		for _, c := range chunks {
			switch {
			case c.id == "ID3 ":
				// replaced, at the end
			case c.id == "DIIN" && pairs != nil:
				b, err := dffData(src, c)
				if err != nil {
					return err
				}
				if wroteInfo {
					emit(c.id, b)
					continue
				}
				wroteInfo = true
				if body := info(dffSub(b)); len(body) > 0 {
					emit("DIIN", body)
				}
			default:
				var h [12]byte
				copy(h[:4], c.id)
				binary.BigEndian.PutUint64(h[4:], uint64(c.size))
				pieces = append(pieces, piece{head: h[:], from: c.off, n: c.size + c.size&1})
				total += 12 + c.size + c.size&1
			}
		}
		if pairs != nil && !wroteInfo {
			if body := info(nil); len(body) > 0 {
				emit("DIIN", body)
			}
		}
		if tag != nil {
			emit("ID3 ", tag)
		}
		var h [16]byte
		copy(h[:4], "FRM8")
		binary.BigEndian.PutUint64(h[4:], uint64(total))
		copy(h[12:], "DSD ")
		if _, err := dst.Write(h[:]); err != nil {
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

func (d dffFormat) write(path string, pairs [][2]string) error {
	return d.rewrite(path, func(old []byte, _ [][2]string) ([]byte, [][2]string, error) {
		tag, err := id3Rebuild(old, pairs, 0)
		if pairs == nil {
			pairs = [][2]string{}
		}
		return tag, pairs, err
	})
}

func (d dffFormat) picture(path string, img []byte, mime string) error {
	return d.rewrite(path, func(old []byte, native [][2]string) ([]byte, [][2]string, error) {
		if len(id3PairsOf(old)) == 0 && len(native) > 0 { // tags that so far lived only in the native chunks come along
			var err error
			if old, err = id3Rebuild(old, native, 0); err != nil {
				return nil, nil, err
			}
		}
		tag, err := id3WithPicture(old, img, mime, 0)
		return tag, nil, err
	})
}
