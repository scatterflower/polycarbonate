// Package scan walks the library, probes every audio file, groups files by
// directory into releases, and resolves cover art (directory image first,
// embedded picture as fallback).
package scan

import (
	"fmt"
	"io/fs"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"sort"
	"strconv"
	"strings"
	"sync"

	"polycarbonate/internal/probe"
	"polycarbonate/internal/store"
	"polycarbonate/internal/tags"
)

// AudioExt reports whether a file name has an extension the library takes.
func AudioExt(name string) bool { return audioExt[strings.ToLower(filepath.Ext(name))] }

var audioExt = map[string]bool{
	".flac": true, ".mp3": true, ".m4a": true, ".ogg": true, ".opus": true,
	".wav": true, ".aiff": true, ".aif": true, ".dff": true, ".dsf": true, ".ape": true, ".wv": true,
}

type Status struct {
	Running bool   `json:"running"`
	Phase   string `json:"phase"`
	Done    int    `json:"done"`
	Total   int    `json:"total"`
	Err     string `json:"error,omitempty"`
}

type Scanner struct {
	st      *store.Store
	root    string
	artDir  string
	mu      sync.Mutex
	status  Status
	running bool
}

func New(st *store.Store, root, artDir string) *Scanner {
	return &Scanner{st: st, root: root, artDir: artDir}
}

// Root returns the library root (rip destinations live under it).
func (s *Scanner) Root() string { return s.root }

func (s *Scanner) Status() Status {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.status
}

func (s *Scanner) setStatus(f func(*Status)) {
	s.mu.Lock()
	f(&s.status)
	s.mu.Unlock()
}

// Start kicks off a full scan unless one is already running.
func (s *Scanner) Start() bool {
	s.mu.Lock()
	if s.running {
		s.mu.Unlock()
		return false
	}
	s.running = true
	s.status = Status{Running: true, Phase: "walking"}
	s.mu.Unlock()

	go func() {
		err := s.run()
		s.mu.Lock()
		s.running = false
		s.status.Running = false
		s.status.Phase = "idle"
		if err != nil {
			// Keep absolute library paths out of the public status endpoint.
			msg := err.Error()
			if s.root != "" {
				msg = strings.ReplaceAll(msg, s.root+"/", "")
				msg = strings.ReplaceAll(msg, s.root, "")
			}
			s.status.Err = msg
		} else {
			s.status.Err = ""
		}
		s.mu.Unlock()
	}()
	return true
}

// RescanDir re-indexes a single release directory and returns the new row.
func (s *Scanner) RescanDir(dir string) (*store.ReleaseWithTracks, error) {
	rel, err := s.Inspect(dir)
	if err != nil {
		return nil, err
	}
	if err := s.st.ReplaceRelease(rel); err != nil {
		return nil, err
	}
	return rel, nil
}

// Inspect reads one directory's audio files and describes them as a release,
// without touching the catalogue (uploads use it on files still in staging).
func (s *Scanner) Inspect(dir string) (*store.ReleaseWithTracks, error) {
	entries, err := os.ReadDir(dir)
	if err != nil {
		return nil, err
	}
	var pfs []probedFile
	for _, e := range entries {
		if e.IsDir() || !audioExt[strings.ToLower(filepath.Ext(e.Name()))] {
			continue
		}
		p := filepath.Join(dir, e.Name())
		fi, _ := e.Info()
		pr, err := probe.Probe(p)
		if err != nil {
			continue
		}
		var size int64
		if fi != nil {
			size = fi.Size()
		}
		pfs = append(pfs, probedFile{path: p, size: size, info: pr})
	}
	if len(pfs) == 0 {
		return nil, fmt.Errorf("no audio files in %s", dir)
	}
	rel := s.buildRelease(dir, pfs)
	return &rel, nil
}

type probedFile struct {
	path string
	size int64
	info *probe.Result
	err  error
}

func (s *Scanner) run() error {
	var files []string
	err := filepath.WalkDir(s.root, func(path string, d fs.DirEntry, err error) error {
		if err != nil {
			return nil // skip unreadable entries
		}
		if d.IsDir() && strings.HasPrefix(d.Name(), ".") && path != s.root {
			return filepath.SkipDir
		}
		if !d.IsDir() && audioExt[strings.ToLower(filepath.Ext(path))] {
			files = append(files, path)
		}
		return nil
	})
	if err != nil {
		return err
	}
	s.setStatus(func(st *Status) { st.Phase = "probing"; st.Total = len(files); st.Done = 0 })

	in := make(chan string)
	out := make(chan probedFile, 64)
	var wg sync.WaitGroup
	for i := 0; i < 8; i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			for p := range in {
				fi, _ := os.Stat(p)
				var size int64
				if fi != nil {
					size = fi.Size()
				}
				pr, err := probe.Probe(p)
				out <- probedFile{path: p, size: size, info: pr, err: err}
			}
		}()
	}
	go func() {
		for _, f := range files {
			in <- f
		}
		close(in)
		wg.Wait()
		close(out)
	}()

	byDir := map[string][]probedFile{}
	for pf := range out {
		s.setStatus(func(st *Status) { st.Done++ })
		if pf.err != nil {
			continue // unreadable/corrupt file: leave out of catalog for now
		}
		byDir[filepath.Dir(pf.path)] = append(byDir[filepath.Dir(pf.path)], pf)
	}

	s.setStatus(func(st *Status) { st.Phase = "art" })
	var rels []store.ReleaseWithTracks
	for dir, pfs := range byDir {
		rels = append(rels, s.buildRelease(dir, pfs))
	}
	sort.Slice(rels, func(i, j int) bool { return rels[i].Dir < rels[j].Dir })

	s.setStatus(func(st *Status) { st.Phase = "saving" })
	return s.st.ReplaceLibrary(rels)
}

func (s *Scanner) buildRelease(dir string, pfs []probedFile) store.ReleaseWithTracks {
	rel := store.ReleaseWithTracks{}
	rel.Dir = dir

	// Source = first path element under the library root.
	if rp, err := filepath.Rel(s.root, dir); err == nil {
		parts := strings.Split(filepath.ToSlash(rp), "/")
		if len(parts) > 0 && parts[0] != "." {
			rel.Source = parts[0]
		}
	}

	albumVotes := map[string]int{}
	albumArtistVotes := map[string]int{}
	albumArtistSortVotes := map[string]int{}
	artistVotes := map[string]int{}
	yearVotes := map[int]int{}
	discogsVotes := map[string]int{}
	mbVotes := map[string]int{}
	formVotes := [4]map[string]int{{}, {}, {}, {}} // the album's and album artist's other forms
	genreSeen := map[string]bool{}
	var genres []string
	mediaVotes := map[string]int{}
	labelVotes := map[string]int{}
	codecSeen := map[string]bool{}
	var codecs []string

	for _, pf := range pfs {
		t := pf.info.Tags()
		tags.Overlay(pf.path, t) // (ID3: every value of a tag, under the usual names)
		trk := store.Track{
			Path:       pf.path,
			Title:      t["title"],
			Artist:     t["artist"],
			Disc:       parseIntPrefix(t["disc"], t["discnumber"]),
			DurationMs: pf.info.DurationMs(),
			Size:       pf.size,
			Editable:   tags.Supported(pf.path),
		}
		trk.TrackNo, trk.TrackSuffix = parseTrackNo(t["tracknumber"], t["track"])
		// (names in their other forms; see tags/names.go)
		trk.TitleOriginal, trk.TitleTranslated = tags.Resolve(t, "title")
		trk.ArtistOriginal, trk.ArtistTranslated = tags.Resolve(t, "artist")
		trk.Codec, trk.SampleRate, trk.Bits, trk.Channels = pf.info.AudioStream()
		trk.Codec = normalizeCodec(trk.Codec)
		if trk.Codec == "dsd" {
			// ffmpeg reports DSD byte-packed (8 one-bit samples per "sample");
			// store the real 1-bit rate.
			trk.SampleRate *= 8
			trk.Bits = 1
		}
		if trk.Codec != "" && !codecSeen[trk.Codec] {
			codecSeen[trk.Codec] = true
			codecs = append(codecs, trk.Codec)
		}
		if trk.Title == "" {
			trk.Title = strings.TrimSuffix(filepath.Base(pf.path), filepath.Ext(pf.path))
		}
		rel.Tracks = append(rel.Tracks, trk)
		rel.TotalMs += trk.DurationMs
		rel.TotalBytes += trk.Size

		if v := t["album"]; v != "" {
			albumVotes[v]++
		}
		if v := firstNonEmpty(t["album_artist"], t["albumartist"]); v != "" {
			albumArtistVotes[v]++
		}
		ao, at := tags.Resolve(t, "album")
		aao, aat := tags.Resolve(t, "albumartist", "album_artist")
		for i, v := range []string{ao, at, aao, aat} {
			if v != "" {
				formVotes[i][v]++
			}
		}
		if v := firstNonEmpty(t["albumartistsort"], t["album_artist_sort"], t["album artist sort"]); v != "" {
			albumArtistSortVotes[v]++
		}
		if v := t["artist"]; v != "" {
			artistVotes[v]++
		}
		if y := yearOf(t); y != 0 {
			yearVotes[y]++
		}
		if v := t["discogs_release_id"]; v != "" {
			discogsVotes[v]++
		}
		if v := firstNonEmpty(t["musicbrainz_albumid"], t["musicbrainz album id"]); v != "" {
			mbVotes[v]++
		}
		for _, g := range strings.FieldsFunc(t["genre"], func(r rune) bool { return r == ';' || r == ',' || r == '/' }) {
			g = strings.TrimSpace(g)
			if g != "" && !genreSeen[g] {
				genreSeen[g] = true
				genres = append(genres, g)
			}
		}
		if v := firstNonEmpty(t["media"], t["tmed"]); v != "" {
			mediaVotes[v]++
		}
		if v := firstNonEmpty(t["label"], t["publisher"]); v != "" {
			labelVotes[v]++
		}
	}
	sort.Slice(rel.Tracks, func(i, j int) bool {
		a, b := rel.Tracks[i], rel.Tracks[j]
		if a.Disc != b.Disc {
			return a.Disc < b.Disc
		}
		if a.TrackNo != b.TrackNo {
			return a.TrackNo < b.TrackNo
		}
		if a.TrackSuffix != b.TrackSuffix {
			return a.TrackSuffix < b.TrackSuffix // 11, 11a, 11b
		}
		return a.Path < b.Path
	})

	rel.Album = topVote(albumVotes)
	if rel.Album == "" {
		rel.Album = filepath.Base(dir)
	}
	rel.AlbumArtist = topVote(albumArtistVotes)
	if rel.AlbumArtist == "" {
		if len(artistVotes) == 1 {
			rel.AlbumArtist = topVote(artistVotes)
		} else if len(artistVotes) > 1 {
			rel.AlbumArtist = "Various Artists"
		} else {
			rel.AlbumArtist = "Unknown Artist"
		}
	}
	rel.AlbumOriginal, rel.AlbumTranslated = topVote(formVotes[0]), topVote(formVotes[1])
	rel.AlbumArtistOriginal, rel.AlbumArtistTranslated = topVote(formVotes[2]), topVote(formVotes[3])
	rel.AlbumArtistSort = topVote(albumArtistSortVotes)
	rel.IsVarious = isVarious(rel.AlbumArtist)
	rel.SortKey = sortKey(rel.AlbumArtistSort, rel.AlbumArtist)
	rel.Year = topVote(yearVotes)
	rel.DiscogsID = topVote(discogsVotes)
	rel.MBID = topVote(mbVotes)
	rel.Genre = strings.Join(genres, "; ")
	rel.Media = topVote(mediaVotes)
	rel.Label = topVote(labelVotes)
	rel.Codecs = strings.Join(codecs, "; ")
	rel.Art = s.resolveArt(dir, rel.Tracks)
	return rel
}

var variousNames = map[string]bool{
	"various artists": true, "various": true, "va": true, "v.a.": true,
	"разные исполнители": true,
}

func isVarious(name string) bool {
	return variousNames[strings.ToLower(strings.TrimSpace(name))]
}

// sortKey builds the ordering key: the sort name (ALBUMARTISTSORT) when
// present, else the display name with a leading article stripped.
func sortKey(sortName, name string) string {
	k := sortName
	if k == "" {
		k = name
		for _, art := range []string{"the ", "a ", "an "} {
			if len(k) > len(art) && strings.EqualFold(k[:len(art)], art) {
				k = k[len(art):]
				break
			}
		}
	}
	return strings.ToLower(strings.TrimSpace(k))
}

var artNames = []string{"cover", "folder", "front", "album"}

// resolveArt prefers an image file in the release directory, falling back to
// extracting the embedded picture of the first track into the art cache.
func (s *Scanner) resolveArt(dir string, tracks []store.Track) string {
	entries, _ := os.ReadDir(dir)
	var anyImage string
	for _, e := range entries {
		name := strings.ToLower(e.Name())
		ext := filepath.Ext(name)
		if ext != ".jpg" && ext != ".jpeg" && ext != ".png" {
			continue
		}
		base := strings.TrimSuffix(name, ext)
		for _, want := range artNames {
			if base == want {
				return filepath.Join(dir, e.Name())
			}
		}
		if anyImage == "" {
			anyImage = filepath.Join(dir, e.Name())
		}
	}
	if anyImage != "" {
		return anyImage
	}
	if len(tracks) == 0 {
		return ""
	}
	dest := filepath.Join(s.artDir, fmt.Sprintf("%x.jpg", hashString(dir)))
	if fi, err := os.Stat(dest); err == nil && fi.Size() > 0 {
		return dest
	}
	cmd := exec.Command("ffmpeg", "-v", "quiet", "-y", "-i", tracks[0].Path,
		"-map", "0:v:0", "-frames:v", "1", "-q:v", "3", dest)
	if err := cmd.Run(); err != nil {
		os.Remove(dest)
		return ""
	}
	if fi, err := os.Stat(dest); err != nil || fi.Size() == 0 {
		os.Remove(dest)
		return ""
	}
	return dest
}

func hashString(s string) uint64 {
	var h uint64 = 14695981039346656037
	for i := 0; i < len(s); i++ {
		h ^= uint64(s[i])
		h *= 1099511628211
	}
	return h
}

// normalizeCodec collapses ffmpeg's variant names into facet-friendly ones.
func normalizeCodec(c string) string {
	switch {
	case strings.HasPrefix(c, "dsd_"):
		return "dsd"
	case strings.HasPrefix(c, "pcm_"):
		return "pcm"
	case c == "mp3float":
		return "mp3"
	}
	return c
}

// --- small helpers ---

var yearRe = regexp.MustCompile(`\b(1[89]\d\d|20\d\d)\b`)

func yearOf(tags map[string]string) int {
	for _, k := range []string{"originaldate", "originalyear", "date", "year"} {
		if m := yearRe.FindString(tags[k]); m != "" {
			y, _ := strconv.Atoi(m)
			return y
		}
	}
	return 0
}

// parseIntPrefix parses the leading integer of values like "3" or "3/12",
// taking the first non-empty candidate.
func parseIntPrefix(candidates ...string) int {
	for _, c := range candidates {
		c = strings.TrimSpace(c)
		if c == "" {
			continue
		}
		if i := strings.IndexAny(c, "/-"); i > 0 {
			c = c[:i]
		}
		if n, err := strconv.Atoi(strings.TrimSpace(c)); err == nil {
			return n
		}
	}
	return 0
}

var trackNoRe = regexp.MustCompile(`^0*(\d+)\s*([A-Za-z]{0,2})\s*(?:[/-].*)?$`)

// parseTrackNo reads a track number that may carry a letter: "11", "11a",
// "11B/20". The letter orders parts of a track, or tracks slotted in between
// (11, 11a, 11b, 12); it is kept lower-case. Anything else falls back to the
// leading number.
func parseTrackNo(candidates ...string) (int, string) {
	for _, c := range candidates {
		if m := trackNoRe.FindStringSubmatch(strings.TrimSpace(c)); m != nil {
			if n, err := strconv.Atoi(m[1]); err == nil {
				return n, strings.ToLower(m[2])
			}
		}
	}
	return parseIntPrefix(candidates...), ""
}

func firstNonEmpty(vals ...string) string {
	for _, v := range vals {
		if v != "" {
			return v
		}
	}
	return ""
}

func topVote[K comparable](votes map[K]int) K {
	var best K
	bestN := 0
	for k, n := range votes {
		if n > bestN {
			best, bestN = k, n
		}
	}
	return best
}
