package api

import (
	"fmt"
	"log"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"sort"
	"strconv"
	"strings"
	"sync"
	"time"

	"polycarbonate/internal/probe"
	"polycarbonate/internal/tags"
)

// Converting to FLAC.
//
// Lossless audio in some other container (Apple Lossless, WAV, AIFF, Monkey's
// Audio, WavPack) holds exactly what a FLAC file would, usually in more space
// and with worse tagging. Converting moves the same samples into FLAC: the
// audio is decoded and encoded again, the tags and any cover inside the file
// are carried over, and the result is accepted only if it decodes to exactly
// what the original does. The originals then go to the trash, where they stay
// for 14 days like anything else removed.
//
// What is left alone: lossy files (nothing to gain), DSD (turning it into PCM
// is not lossless), and audio FLAC cannot hold as it is (floating-point
// samples, 8-bit and 32-bit).

// convertibleCodec reports whether a track's codec, as the catalogue names it,
// is lossless audio that is not already FLAC.
func convertibleCodec(codec string) bool {
	switch strings.ToLower(codec) {
	case "alac", "pcm", "ape", "wavpack", "tta", "tak", "shorten", "wmalossless":
		return true
	}
	return false
}

type convertTrack struct {
	ID      int64  `json:"id"`
	File    string `json:"file"`
	To      string `json:"to,omitempty"`
	Codec   string `json:"codec"`
	Format  string `json:"format,omitempty"` // "16-bit / 44100 Hz"
	Skipped string `json:"skipped,omitempty"`
	Bytes   int64  `json:"bytes"`
	NewSize int64  `json:"bytesAfter,omitempty"`

	src, tmp, dst string
	bits          int
}

// convertCheck looks at one file and says why it cannot become FLAC as it is, if it cannot.
func convertCheck(path string) (codec string, bits, rate, channels int, cover string, why string) {
	p, err := probe.Probe(path)
	if err != nil {
		return "", 0, 0, 0, "", "the file could not be read"
	}
	codec, rate, bits, channels = p.AudioStream()
	fmtName := ""
	for _, st := range p.Streams {
		switch st.CodecType {
		case "audio":
			if fmtName == "" {
				fmtName = st.SampleFmt
			}
		case "video": // a picture kept in the file
			if cover == "" {
				switch st.CodecName {
				case "mjpeg":
					cover = ".jpg"
				case "png":
					cover = ".png"
				}
			}
		}
	}
	switch {
	case codec == "":
		why = "no audio in it"
	case codec == "flac":
		why = "already FLAC"
	case strings.HasPrefix(codec, "dsd_"):
		why = "DSD: turning it into PCM would not be lossless"
	case strings.HasPrefix(fmtName, "flt") || strings.HasPrefix(fmtName, "dbl") || strings.HasPrefix(codec, "pcm_f"):
		why = "floating-point samples, which FLAC cannot hold"
	case strings.HasPrefix(codec, "pcm_") && !strings.HasPrefix(codec, "pcm_s16") && !strings.HasPrefix(codec, "pcm_s24"):
		why = fmt.Sprintf("%s audio, which FLAC cannot hold as it is", strings.TrimPrefix(codec, "pcm_"))
	case !strings.HasPrefix(codec, "pcm_") && !convertibleCodec(codec):
		why = codec + " is not lossless"
	case bits != 16 && bits != 24:
		why = fmt.Sprintf("%d-bit audio, which FLAC cannot hold as it is", bits)
	case channels < 1 || channels > 8:
		why = fmt.Sprintf("%d channels, more than FLAC holds", channels)
	}
	return
}

// audioDigest is a checksum of everything the file decodes to.
func audioDigest(path string) (string, error) {
	out, err := exec.Command("ffmpeg", "-v", "error", "-nostdin", "-i", path, "-map", "0:a:0", "-c:a", "pcm_s32le", "-f", "md5", "-").Output()
	s := strings.TrimSpace(string(out))
	if err != nil || !strings.HasPrefix(s, "MD5=") {
		return "", fmt.Errorf("could not decode %s", filepath.Base(path))
	}
	return s, nil
}

// convertFile writes t.src as FLAC to t.tmp: same audio, same tags, same cover.
func convertFile(t *convertTrack, cover string) error {
	if out, err := exec.Command("ffmpeg", "-v", "error", "-nostdin", "-i", t.src, "-map", "0:a:0", "-map_metadata", "0",
		"-c:a", "flac", "-compression_level", "8", "-f", "flac", "-y", t.tmp).CombinedOutput(); err != nil {
		return fmt.Errorf("encoding failed: %s", strings.TrimSpace(string(out)))
	}
	// The same samples, in the same shape.
	rate, bits, ch := 0, 0, 0
	if p, err := probe.Probe(t.tmp); err == nil {
		_, rate, bits, ch = p.AudioStream()
	}
	_, wantBits, wantRate, wantCh, _, _ := convertCheck(t.src)
	if bits != wantBits || rate != wantRate || ch != wantCh {
		return fmt.Errorf("the FLAC came out as %d-bit / %d Hz / %d channels, not %d-bit / %d Hz / %d channels", bits, rate, ch, wantBits, wantRate, wantCh)
	}
	was, err := audioDigest(t.src)
	if err != nil {
		return err
	}
	now, err := audioDigest(t.tmp)
	if err != nil {
		return err
	}
	if was != now {
		return fmt.Errorf("the FLAC does not decode to the same audio as the original")
	}
	// Tags as this program reads them (every value, the usual names), where it
	// reads that kind of file; otherwise as ffmpeg carried them.
	if tags.Supported(t.src) {
		if pairs, err := tags.Read(t.src); err == nil {
			if err := tags.SetAll(t.tmp, pairs); err != nil {
				return fmt.Errorf("the tags could not be carried over: %v", err)
			}
		}
	}
	if cover != "" {
		img := t.tmp + cover
		defer os.Remove(img)
		if out, err := exec.Command("ffmpeg", "-v", "error", "-nostdin", "-i", t.src, "-map", "0:v:0", "-c:v", "copy",
			"-frames:v", "1", "-update", "1", "-f", "image2", "-y", img).CombinedOutput(); err != nil {
			return fmt.Errorf("the cover could not be carried over: %s", strings.TrimSpace(string(out)))
		}
		if err := tags.EmbedPicture(t.tmp, img); err != nil {
			return fmt.Errorf("the cover could not be carried over: %v", err)
		}
	}
	if st, err := os.Stat(t.src); err == nil {
		os.Chmod(t.tmp, st.Mode().Perm())
		os.Chtimes(t.tmp, st.ModTime(), st.ModTime())
	}
	if st, err := os.Stat(t.tmp); err == nil {
		t.NewSize = st.Size()
	}
	return nil
}

// POST /api/releases/{id}/convert: {"dry": false}. Converts the album's
// lossless tracks that are not FLAC into FLAC, in place: "01 Title.wav"
// becomes "01 Title.flac". Every converted file is checked to decode to
// exactly the audio of its original before anything is replaced, and if any
// track fails the album is left as it was. The originals go to the trash.
// "dry" reports what would be converted and what would be skipped, and why.
func (s *Server) convertRelease(w http.ResponseWriter, r *http.Request) {
	id, err := strconv.ParseInt(r.PathValue("id"), 10, 64)
	if err != nil {
		httpErr(w, 400, fmt.Errorf("bad album id"))
		return
	}
	var in struct {
		Dry bool `json:"dry"`
	}
	readBody(r, &in)
	mergeMu.Lock() // (one change to the library's files at a time)
	defer mergeMu.Unlock()

	full, err := s.st.GetRelease(id)
	if err != nil {
		httpErr(w, 404, fmt.Errorf("no album %d", id))
		return
	}
	root := filepath.Clean(s.sc.Root())
	if rp, err := filepath.Rel(root, full.Dir); err != nil || strings.HasPrefix(rp, "..") || rp == "." {
		httpErr(w, 400, fmt.Errorf("album %d is not inside the library", id))
		return
	}
	if !s.mayEditDir(r, full.Dir) {
		httpErr(w, 403, fmt.Errorf("album %d (%s) is not yours to change", id, full.Album))
		return
	}

	// Plan.
	entries, err := os.ReadDir(full.Dir)
	if err != nil {
		httpErr(w, 500, err)
		return
	}
	taken := map[string]bool{}
	for _, e := range entries {
		taken[strings.ToLower(e.Name())] = true
	}
	var plan []*convertTrack
	var todo []*convertTrack
	covers := map[*convertTrack]string{}
	for _, t := range full.Tracks {
		if strings.EqualFold(filepath.Ext(t.Path), ".flac") || !(convertibleCodec(t.Codec) || t.Codec == "dsd") {
			continue // FLAC already, or lossy
		}
		ct := &convertTrack{ID: t.ID, File: filepath.Base(t.Path), Codec: t.Codec, Bytes: t.Size, src: t.Path}
		plan = append(plan, ct)
		codec, bits, rate, _, cover, why := convertCheck(t.Path)
		if why != "" {
			ct.Skipped = why
			continue
		}
		ct.Codec, ct.bits = codec, bits
		ct.Format = fmt.Sprintf("%d-bit / %d Hz", bits, rate)
		ct.To = strings.TrimSuffix(ct.File, filepath.Ext(ct.File)) + ".flac"
		if taken[strings.ToLower(ct.To)] {
			httpErr(w, 409, fmt.Errorf("%s would become %s, which is already there", ct.File, ct.To))
			return
		}
		taken[strings.ToLower(ct.To)] = true
		ct.dst = filepath.Join(full.Dir, ct.To)
		ct.tmp = filepath.Join(full.Dir, ".convert-"+ct.To)
		covers[ct] = cover
		todo = append(todo, ct)
	}
	out := map[string]any{"album": full.Album, "tracks": plan, "convertible": len(todo), "skipped": len(plan) - len(todo)}
	if in.Dry || len(todo) == 0 {
		out["dry"] = in.Dry
		out["converted"] = 0
		writeJSON(w, out)
		return
	}

	// Encode and check every file before replacing any.
	cleanup := func() {
		for _, t := range todo {
			os.Remove(t.tmp)
		}
	}
	errs := make([]error, len(todo))
	var wg sync.WaitGroup
	slots := make(chan struct{}, max(1, min(6, runtime.NumCPU()/2)))
	for i, t := range todo {
		wg.Add(1)
		go func() {
			defer wg.Done()
			slots <- struct{}{}
			defer func() { <-slots }()
			errs[i] = convertFile(t, covers[t])
		}()
	}
	wg.Wait()
	for i, err := range errs {
		if err != nil {
			cleanup()
			httpErr(w, 500, fmt.Errorf("%s: %v. Nothing was changed", todo[i].File, err))
			return
		}
	}

	// Put the new files in place, then take the originals away.
	for i, t := range todo {
		if err := os.Rename(t.tmp, t.dst); err != nil {
			for _, d := range todo[:i] {
				os.Remove(d.dst)
			}
			cleanup()
			httpErr(w, 500, fmt.Errorf("could not put %s in place: nothing was changed", t.To))
			return
		}
	}
	trash := filepath.Join(root, ".trash", fmt.Sprintf("%d-%s", time.Now().Unix(),
		safeName(filepath.Base(filepath.Dir(full.Dir))+" - "+filepath.Base(full.Dir)+" (before FLAC)", "album")))
	if err := os.MkdirAll(trash, 0o755); err != nil {
		for _, t := range todo {
			os.Remove(t.dst)
		}
		httpErr(w, 500, fmt.Errorf("could not make room for the originals in the trash: nothing was changed"))
		return
	}
	paths := map[string]string{}
	var before, after int64
	var left []string
	for _, t := range todo {
		if err := os.Rename(t.src, filepath.Join(trash, t.File)); err != nil {
			// The FLAC is good and in place; a second copy of the track would
			// only confuse the catalogue, so the FLAC gives way.
			os.Remove(t.dst)
			left = append(left, t.File)
			t.Skipped, t.To, t.NewSize = "the original could not be moved to the trash", "", 0
			continue
		}
		paths[t.src] = t.dst
		before += t.Bytes
		after += t.NewSize
	}
	now := time.Now()
	os.Chtimes(trash, now, now) // the 14 days count from now
	if err := s.st.RenamePaths(paths); err != nil {
		log.Printf("convert: records for %s: %v", full.Dir, err)
	}
	if err := s.jl.Rename(paths); err != nil {
		log.Printf("convert: history for %s: %v", full.Dir, err)
	}
	rel, err := s.sc.RescanDir(full.Dir)
	if err != nil {
		httpErr(w, 500, fmt.Errorf("the files were converted, but reading the album again failed: %v", err))
		return
	}
	if tr, err := filepath.Rel(root, trash); err == nil {
		out["originals"] = filepath.ToSlash(tr)
	}
	out["converted"], out["skipped"] = len(paths), len(plan)-len(paths)
	out["bytesBefore"], out["bytesAfter"] = before, after
	out["release"] = rel
	writeJSON(w, out)
}

type convertibleAlbum struct {
	ID          int64  `json:"id"`
	Album       string `json:"album"`
	AlbumArtist string `json:"albumArtist"`
	Tracks      int    `json:"tracks"` // the ones that are lossless and not FLAC
	Codecs      string `json:"codecs"`
	Megabytes   int64  `json:"megabytes"`
	Note        string `json:"note,omitempty"`
}

// GET /api/convertible: the albums holding lossless tracks that are not FLAC,
// largest first. Whether each track can in fact be converted is settled by
// looking at the file, which POST /api/releases/{id}/convert does (dry or not).
func (s *Server) listConvertible(w http.ResponseWriter, r *http.Request) {
	tracks, err := s.st.ListTracks()
	if err != nil {
		httpErr(w, 500, err)
		return
	}
	rels, err := s.st.ListReleases()
	if err != nil {
		httpErr(w, 500, err)
		return
	}
	type acc struct {
		n      int
		bytes  int64
		codecs map[string]bool
		wide   bool
	}
	by := map[int64]*acc{}
	for _, t := range tracks {
		if !convertibleCodec(t.Codec) {
			continue
		}
		a := by[t.ReleaseID]
		if a == nil {
			a = &acc{codecs: map[string]bool{}}
			by[t.ReleaseID] = a
		}
		a.n++
		a.bytes += t.Size
		a.codecs[t.Codec] = true
		a.wide = a.wide || (t.Bits != 16 && t.Bits != 24)
	}
	out := []convertibleAlbum{}
	var total int64
	for _, rel := range rels {
		a := by[rel.ID]
		if a == nil {
			continue
		}
		var codecs []string
		for c := range a.codecs {
			codecs = append(codecs, c)
		}
		sort.Strings(codecs)
		ca := convertibleAlbum{ID: rel.ID, Album: rel.Album, AlbumArtist: rel.AlbumArtist, Tracks: a.n, Codecs: strings.Join(codecs, "; "), Megabytes: a.bytes / 1e6}
		if a.wide {
			ca.Note = "some tracks are not 16- or 24-bit and may be skipped"
		}
		total += a.bytes
		out = append(out, ca)
	}
	sort.SliceStable(out, func(i, j int) bool { return out[i].Megabytes > out[j].Megabytes })
	writeJSON(w, map[string]any{"albums": out, "megabytes": total / 1e6})
}
