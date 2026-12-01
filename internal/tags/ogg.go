package tags

import (
	"bufio"
	"bytes"
	"encoding/base64"
	"encoding/binary"
	"fmt"
	"image"
	_ "image/jpeg"
	_ "image/png"
	"io"
	"os"
	"strings"
)

// Ogg Vorbis and Ogg Opus.
//
// Both keep their tags as Vorbis comments, in the stream's second header
// packet. An Ogg file is a run of pages, each numbered and checksummed, so the
// comments cannot simply be overwritten: the header packets are laid out into
// pages again, and if that takes a different number of pages than before,
// every page after them is renumbered and its checksum redone. The audio
// packets themselves are never touched.
//
// Only the ordinary case is handled: one logical stream per file. A chained
// or multiplexed file is refused rather than guessed at.

var oggCRC = func() (t [256]uint32) {
	for i := range t {
		r := uint32(i) << 24
		for j := 0; j < 8; j++ {
			if r&0x80000000 != 0 {
				r = r<<1 ^ 0x04c11db7
			} else {
				r <<= 1
			}
		}
		t[i] = r
	}
	return
}()

func oggChecksum(page []byte) uint32 {
	var c uint32
	for _, b := range page {
		c = c<<8 ^ oggCRC[byte(c>>24)^b]
	}
	return c
}

type oggPage struct {
	raw    []byte // the whole page as read
	flags  byte
	serial uint32
	seq    uint32
	segs   []byte
	data   []byte
}

func readOggPage(r *bufio.Reader) (*oggPage, error) {
	var h [27]byte
	if _, err := io.ReadFull(r, h[:]); err != nil {
		return nil, err
	}
	if string(h[:4]) != "OggS" || h[4] != 0 {
		return nil, fmt.Errorf("not an Ogg page")
	}
	segs := make([]byte, h[26])
	if _, err := io.ReadFull(r, segs); err != nil {
		return nil, io.ErrUnexpectedEOF
	}
	n := 0
	for _, s := range segs {
		n += int(s)
	}
	data := make([]byte, n)
	if _, err := io.ReadFull(r, data); err != nil {
		return nil, io.ErrUnexpectedEOF
	}
	raw := make([]byte, 0, 27+len(segs)+n)
	raw = append(append(append(raw, h[:]...), segs...), data...)
	return &oggPage{raw: raw, flags: h[5], serial: binary.LittleEndian.Uint32(h[14:]), seq: binary.LittleEndian.Uint32(h[18:]), segs: segs, data: data}, nil
}

// oggHeaders is what the front of an Ogg audio file holds.
type oggHeaders struct {
	first   []byte // the first page, verbatim (the identification header)
	serial  uint32
	opus    bool
	comment []byte   // the comment packet
	after   [][]byte // header packets after it (Vorbis: the setup header)
	pages   uint32   // how many pages the headers took
	rest    int64    // where the audio pages begin
}

func readOggHeaders(f *os.File) (*oggHeaders, error) {
	r := bufio.NewReaderSize(f, 1<<16)
	var h oggHeaders
	var off int64
	p, err := readOggPage(r)
	if err != nil {
		return nil, fmt.Errorf("not an Ogg file")
	}
	off += int64(len(p.raw))
	if p.flags&0x02 == 0 || len(p.segs) == 0 || p.segs[len(p.segs)-1] == 255 {
		return nil, fmt.Errorf("unexpected Ogg layout")
	}
	h.first, h.serial, h.pages = p.raw, p.serial, 1
	want := 0
	switch {
	case bytes.HasPrefix(p.data, []byte("OpusHead")):
		h.opus, want = true, 1
	case bytes.HasPrefix(p.data, []byte("\x01vorbis")):
		want = 2
	default:
		return nil, fmt.Errorf("an Ogg file that is neither Vorbis nor Opus")
	}
	var packets [][]byte
	var cur []byte
	for len(packets) < want {
		p, err := readOggPage(r)
		if err != nil {
			return nil, fmt.Errorf("the Ogg headers are cut short")
		}
		if p.serial != h.serial {
			return nil, fmt.Errorf("an Ogg file with more than one stream in it")
		}
		off += int64(len(p.raw))
		h.pages++
		pos := 0
		for i, s := range p.segs {
			cur = append(cur, p.data[pos:pos+int(s)]...)
			pos += int(s)
			if s < 255 {
				packets = append(packets, cur)
				cur = nil
				if len(packets) == want && i != len(p.segs)-1 {
					return nil, fmt.Errorf("unexpected Ogg layout (audio shares a page with the headers)")
				}
			}
		}
	}
	h.comment, h.after, h.rest = packets[0], packets[1:], off
	return &h, nil
}

// Comments that are really pictures: kept, but not shown as tags.
func oggPictureKey(k string) bool {
	return k == "METADATA_BLOCK_PICTURE" || k == "COVERART" || k == "COVERARTMIME"
}

// parseVorbisComments reads a comment packet into its vendor string and entries.
func parseVorbisComments(pkt []byte, opus bool) (vendor string, entries []string, err error) {
	magic := "\x03vorbis"
	if opus {
		magic = "OpusTags"
	}
	if !bytes.HasPrefix(pkt, []byte(magic)) {
		return "", nil, fmt.Errorf("the comment header is missing")
	}
	b := pkt[len(magic):]
	take := func() (string, bool) {
		if len(b) < 4 {
			return "", false
		}
		n := int(binary.LittleEndian.Uint32(b))
		if n < 0 || n > len(b)-4 {
			return "", false
		}
		s := string(b[4 : 4+n])
		b = b[4+n:]
		return s, true
	}
	vendor, ok := take()
	if !ok || len(b) < 4 {
		return "", nil, fmt.Errorf("the comment header is damaged")
	}
	count := int(binary.LittleEndian.Uint32(b))
	b = b[4:]
	for i := 0; i < count; i++ {
		e, ok := take()
		if !ok {
			return "", nil, fmt.Errorf("the comment header is damaged")
		}
		entries = append(entries, e)
	}
	return vendor, entries, nil
}

func buildVorbisComments(vendor string, entries []string, opus bool) []byte {
	var b bytes.Buffer
	if opus {
		b.WriteString("OpusTags")
	} else {
		b.WriteString("\x03vorbis")
	}
	var n [4]byte
	put := func(s string) {
		binary.LittleEndian.PutUint32(n[:], uint32(len(s)))
		b.Write(n[:])
		b.WriteString(s)
	}
	put(vendor)
	binary.LittleEndian.PutUint32(n[:], uint32(len(entries)))
	b.Write(n[:])
	for _, e := range entries {
		put(e)
	}
	if !opus {
		b.WriteByte(1) // framing bit
	}
	return b.Bytes()
}

// oggPaginate lays packets out into pages numbered from 1.
func oggPaginate(serial uint32, packets [][]byte) [][]byte {
	var lacing []byte
	var data []byte
	for _, p := range packets {
		for n := len(p); ; n -= 255 {
			if n < 255 {
				lacing = append(lacing, byte(n))
				break
			}
			lacing = append(lacing, 255)
		}
		data = append(data, p...)
	}
	var pages [][]byte
	seq := uint32(1)
	continued := false
	for len(lacing) > 0 {
		n := min(255, len(lacing))
		segs := lacing[:n]
		lacing = lacing[n:]
		size, completes := 0, false
		for _, s := range segs {
			size += int(s)
			completes = completes || s < 255
		}
		page := make([]byte, 27, 27+n+size)
		copy(page, "OggS")
		if continued {
			page[5] = 0x01
		}
		if !completes { // no packet ends here: the position is "none"
			for i := 6; i < 14; i++ {
				page[i] = 0xff
			}
		}
		binary.LittleEndian.PutUint32(page[14:], serial)
		binary.LittleEndian.PutUint32(page[18:], seq)
		page[26] = byte(n)
		page = append(append(page, segs...), data[:size]...)
		data = data[size:]
		binary.LittleEndian.PutUint32(page[22:], oggChecksum(page))
		pages = append(pages, page)
		continued = segs[n-1] == 255
		seq++
	}
	return pages
}

type oggFormat struct{}

func (oggFormat) read(path string) ([][2]string, error) {
	f, err := os.Open(path)
	if err != nil {
		return nil, err
	}
	defer f.Close()
	h, err := readOggHeaders(f)
	if err != nil {
		return nil, err
	}
	_, entries, err := parseVorbisComments(h.comment, h.opus)
	if err != nil {
		return nil, err
	}
	var pairs [][2]string
	for _, e := range entries {
		k, v, ok := strings.Cut(e, "=")
		if k = strings.ToUpper(k); ok && !oggPictureKey(k) {
			pairs = append(pairs, [2]string{k, v})
		}
	}
	return pairs, nil
}

// rewrite replaces the comment entries with what edit makes of the old ones.
func (oggFormat) rewrite(path string, edit func(old []string) ([]string, error)) error {
	return replaceFile(path, func(src *os.File, dst io.Writer) error {
		h, err := readOggHeaders(src)
		if err != nil {
			return err
		}
		vendor, old, err := parseVorbisComments(h.comment, h.opus)
		if err != nil {
			return err
		}
		entries, err := edit(old)
		if err != nil {
			return err
		}
		pages := oggPaginate(h.serial, append([][]byte{buildVorbisComments(vendor, entries, h.opus)}, h.after...))
		if _, err := dst.Write(h.first); err != nil {
			return err
		}
		for _, p := range pages {
			if _, err := dst.Write(p); err != nil {
				return err
			}
		}
		if _, err := src.Seek(h.rest, io.SeekStart); err != nil {
			return err
		}
		delta := uint32(1+len(pages)) - h.pages
		if delta == 0 {
			_, err := io.Copy(dst, src) // the same number of pages: the rest is as it was
			return err
		}
		r := bufio.NewReaderSize(src, 1<<16)
		for {
			p, err := readOggPage(r)
			if err == io.EOF {
				return nil
			}
			if err != nil {
				return fmt.Errorf("the Ogg stream is damaged part-way through")
			}
			if p.serial != h.serial {
				return fmt.Errorf("an Ogg file with more than one stream in it")
			}
			binary.LittleEndian.PutUint32(p.raw[18:], p.seq+delta)
			binary.LittleEndian.PutUint32(p.raw[22:], 0)
			binary.LittleEndian.PutUint32(p.raw[22:], oggChecksum(p.raw))
			if _, err := dst.Write(p.raw); err != nil {
				return err
			}
		}
	})
}

func (o oggFormat) write(path string, pairs [][2]string) error {
	return o.rewrite(path, func(old []string) ([]string, error) {
		var entries []string
		for _, p := range pairs {
			k := strings.ToUpper(strings.TrimSpace(p[0]))
			if !ValidKey(k) {
				return nil, fmt.Errorf("invalid tag key %q", p[0])
			}
			if oggPictureKey(k) || strings.TrimSpace(p[1]) == "" {
				continue
			}
			entries = append(entries, k+"="+p[1])
		}
		for _, e := range old { // pictures stay
			if k, _, ok := strings.Cut(e, "="); ok && oggPictureKey(strings.ToUpper(k)) {
				entries = append(entries, e)
			}
		}
		return entries, nil
	})
}

// A picture in an Ogg file is a comment holding a base64 FLAC picture block.
func (o oggFormat) picture(path string, img []byte, mime string) error {
	w, h := 0, 0
	if cfg, _, err := image.DecodeConfig(bytes.NewReader(img)); err == nil {
		w, h = cfg.Width, cfg.Height
	}
	var b bytes.Buffer
	be := func(n int) { binary.Write(&b, binary.BigEndian, uint32(n)) }
	be(3) // front cover
	be(len(mime))
	b.WriteString(mime)
	be(0) // no description
	be(w)
	be(h)
	be(24) // colour depth
	be(0)  // not indexed
	be(len(img))
	b.Write(img)
	entry := "METADATA_BLOCK_PICTURE=" + base64.StdEncoding.EncodeToString(b.Bytes())
	return o.rewrite(path, func(old []string) ([]string, error) {
		var entries []string
		for _, e := range old {
			if k, _, ok := strings.Cut(e, "="); !ok || !oggPictureKey(strings.ToUpper(k)) {
				entries = append(entries, e)
			}
		}
		return append(entries, entry), nil
	})
}
