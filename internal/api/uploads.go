package api

import (
	"crypto/rand"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"io"
	"log"
	"net/http"
	"os"
	"path/filepath"
	"sort"
	"strconv"
	"strings"
	"sync"
	"time"

	"polycarbonate/internal/meta"
	"polycarbonate/internal/scan"
	"polycarbonate/internal/store"
	"polycarbonate/internal/tags"
)

// Uploads. Files arrive in a staging area inside the library volume (a
// dot-directory, which the scanner skips), grouped into albums. Nothing joins
// the library until a person has confirmed, album by album, what it is: a
// release on MusicBrainz or Discogs, or failing that the files' own tags. On
// confirmation the album is tagged, moved to <library>/<source>/<artist>/<album>,
// catalogued, and recorded as owned by whoever uploaded it.
//
// A batch lives entirely on disk (batch.json plus one directory per album with
// an album.json), so it survives a server restart mid-review.

const (
	uploadMaxFile  = 4 << 30
	uploadMaxAge   = 14 * 24 * time.Hour // abandoned batches are swept after this
	uploadMaxFiles = 5000
)

// The folders an upload can be filed under; the first is the default.
var uploadSources = []string{"unspecified", "purchases", "downloads", "rips"}

type upBatch struct {
	ID      string `json:"id"`
	User    string `json:"user"`
	UID     int64  `json:"uid"`
	Source  string `json:"source"`
	Created int64  `json:"created"`
}

type upAlbum struct {
	N     int    `json:"n"`
	Key   string `json:"key"`   // the folder the browser sent it from ("" = loose files)
	State string `json:"state"` // uploading | analyzing | ready | failed
	Error string `json:"error,omitempty"`
	// What the files say about themselves.
	Album     string          `json:"album"`
	Artist    string          `json:"artist"`
	Year      int             `json:"year"`
	Tracks    int             `json:"tracks"`
	TotalMs   int64           `json:"totalMs"`
	Files     int             `json:"files"`
	Bytes     int64           `json:"bytes"`
	NotFLAC   int             `json:"notFlac"` // files whose tags can't be written
	MatchFrom string          `json:"matchFrom,omitempty"`
	Score     float64         `json:"score"`
	Tier      string          `json:"tier,omitempty"`
	Summary   json.RawMessage `json:"summary,omitempty"`
	// Dup: the library already holds exactly this audio. Confirming it stores
	// nothing new; the existing album is added to the uploader's library.
	Dup    bool   `json:"dup,omitempty"`
	DupDir string `json:"dupDir,omitempty"` // persisted; stripped from API replies
	// Working: its lookup is running right now (as opposed to waiting its turn).
	Working bool `json:"working,omitempty"`
	// Have: what has arrived so far (name -> size), for albums still being sent,
	// so an interrupted upload can pick up where it stopped. Not stored.
	Have       map[string]int64 `json:"have,omitempty"`
	Details    string           `json:"-"`
	DetailsRaw string           `json:"details,omitempty"` // persisted; stripped from API replies
}

type uploads struct {
	mu   sync.Mutex // serialises changes to a batch's files on disk
	once sync.Once
	sem  chan struct{} // how many albums are worked out at once, across all batches
}

// upWorkers: reading the files and checksumming is local and runs in parallel;
// the sources pace their own requests (MusicBrainz allows about one a second),
// so more workers mostly means no album waits on another's disk work.
const upWorkers = 4

func (u *uploads) slot() func() {
	u.once.Do(func() { u.sem = make(chan struct{}, upWorkers) })
	u.sem <- struct{}{}
	return func() { <-u.sem }
}

func (s *Server) uploadRoot() string { return filepath.Join(s.sc.Root(), ".uploads") }

func (s *Server) uploadRoutes() {
	s.route("GET /api/uploads", s.upList)
	s.route("POST /api/uploads", s.upCreate)
	s.route("PUT /api/uploads/{id}/file", s.upFile)
	s.route("POST /api/uploads/{id}/analyze", s.upAnalyze)
	s.route("GET /api/uploads/{id}/albums/{n}/search", s.upSearch)
	s.route("POST /api/uploads/{id}/albums/{n}/choose", s.upChoose)
	s.route("POST /api/uploads/{id}/commit", s.upCommit)
	s.route("DELETE /api/uploads/{id}", s.upDiscard)
	s.route("DELETE /api/uploads/{id}/albums/{n}", s.upDiscard)
	s.route("POST /api/uploads/check", s.upCheck)
	s.route("POST /api/uploads/claim", s.upClaim)
	s.route("DELETE /api/releases/{id}", s.deleteRelease)
	go s.upSweep()
	go s.upResume()
	go s.trashSweep()
}

// safeName makes one path component out of a title: no separators, no
// leading dots, not empty, not absurdly long.
func safeName(v, fallback string) string {
	v = strings.Map(func(r rune) rune {
		if r == '/' || r == '\\' || r == 0 || r < 0x20 {
			return ' '
		}
		return r
	}, v)
	v = strings.TrimLeft(strings.Join(strings.Fields(v), " "), ". ")
	v = strings.TrimRight(v, ". ")
	for len(v) > 150 {
		_, size := lastRune(v)
		v = v[:len(v)-size]
	}
	if v == "" {
		return fallback
	}
	return v
}

func lastRune(v string) (rune, int) {
	r := []rune(v)
	return r[len(r)-1], len(string(r[len(r)-1]))
}

func readJSONFile(path string, v any) error {
	b, err := os.ReadFile(path)
	if err != nil {
		return err
	}
	return json.Unmarshal(b, v)
}

func writeJSONFile(path string, v any) error {
	b, err := json.Marshal(v)
	if err != nil {
		return err
	}
	tmp := path + ".tmp"
	if err := os.WriteFile(tmp, b, 0o600); err != nil {
		return err
	}
	return os.Rename(tmp, path)
}

// upBatchFor loads a batch and checks it belongs to the caller.
func (s *Server) upBatchFor(r *http.Request) (*upBatch, string, bool) {
	id := r.PathValue("id")
	if len(id) != 16 || strings.Trim(id, "0123456789abcdef") != "" {
		return nil, "", false
	}
	dir := filepath.Join(s.uploadRoot(), id)
	var b upBatch
	// A batch belongs to its uploader. An admin may also act on it (to clear a
	// queue someone left); what is filed is still owned by the uploader.
	if readJSONFile(filepath.Join(dir, "batch.json"), &b) != nil || (b.UID != caller(r).id && caller(r).role != RoleAdmin) {
		return nil, "", false
	}
	return &b, dir, true
}

func albumDir(batchDir string, n int) string { return filepath.Join(batchDir, fmt.Sprintf("a%04d", n)) }

func loadAlbums(batchDir string) []upAlbum {
	entries, _ := os.ReadDir(batchDir)
	var out []upAlbum
	for _, e := range entries {
		if !e.IsDir() || !strings.HasPrefix(e.Name(), "a") {
			continue
		}
		var a upAlbum
		if readJSONFile(filepath.Join(batchDir, e.Name(), "album.json"), &a) == nil {
			a.Details = a.DetailsRaw
			out = append(out, a)
		}
	}
	sort.Slice(out, func(i, j int) bool { return out[i].N < out[j].N })
	return out
}

func saveAlbum(batchDir string, a *upAlbum) error {
	a.DetailsRaw = a.Details
	return writeJSONFile(filepath.Join(albumDir(batchDir, a.N), "album.json"), a)
}

func audioFiles(dir string) (names []string, bytes int64) {
	entries, _ := os.ReadDir(dir)
	for _, e := range entries {
		if e.IsDir() || !scan.AudioExt(e.Name()) {
			continue
		}
		names = append(names, e.Name())
		if fi, err := e.Info(); err == nil {
			bytes += fi.Size()
		}
	}
	sort.Strings(names)
	return
}

// --- list / create / discard ---

func (s *Server) upList(w http.ResponseWriter, r *http.Request) {
	uid := caller(r).id
	everyone := caller(r).role == RoleAdmin && r.URL.Query().Get("all") == "1" // an admin looking at the whole queue
	entries, _ := os.ReadDir(s.uploadRoot())
	type batchOut struct {
		upBatch
		Albums []upAlbum `json:"albums"`
	}
	out := []batchOut{}
	for _, e := range entries {
		var b upBatch
		dir := filepath.Join(s.uploadRoot(), e.Name())
		if !e.IsDir() || readJSONFile(filepath.Join(dir, "batch.json"), &b) != nil || (b.UID != uid && !everyone) {
			continue
		}
		albums := loadAlbums(dir)
		for i := range albums {
			albums[i].DetailsRaw, albums[i].DupDir = "", ""
			if albums[i].State == "uploading" || albums[i].State == "analyzing" {
				// not counted yet: count what is on disk
				if albums[i].State == "uploading" {
					albums[i].Have = map[string]int64{}
				}
				albums[i].Files, albums[i].Bytes = 0, 0
				es, _ := os.ReadDir(albumDir(dir, albums[i].N))
				for _, f := range es {
					if fi, err := f.Info(); err == nil && !f.IsDir() && f.Name() != "album.json" && !strings.HasPrefix(f.Name(), ".part-") {
						if albums[i].Have != nil {
							albums[i].Have[f.Name()] = fi.Size()
						}
						albums[i].Files++
						albums[i].Bytes += fi.Size()
					}
				}
			}
		}
		if albums == nil {
			albums = []upAlbum{}
		}
		out = append(out, batchOut{b, albums})
	}
	sort.Slice(out, func(i, j int) bool { return out[i].Created > out[j].Created })
	writeJSON(w, map[string]any{"batches": out, "sources": s.sources(), "discogsReady": s.st.Setting("discogs_token") != ""})
}

// upCreate: {"source": "bandcamp"} opens a batch.
func (s *Server) upCreate(w http.ResponseWriter, r *http.Request) {
	var in struct {
		Source string `json:"source"`
	}
	readBody(r, &in)
	raw := make([]byte, 8)
	if _, err := rand.Read(raw); err != nil {
		httpErr(w, 500, err)
		return
	}
	b := upBatch{ID: hex.EncodeToString(raw), User: caller(r).name, UID: caller(r).id, Source: s.validSource(in.Source), Created: time.Now().Unix()}
	dir := filepath.Join(s.uploadRoot(), b.ID)
	if err := os.MkdirAll(dir, 0o755); err != nil {
		httpErr(w, 500, fmt.Errorf("the library volume isn't writable"))
		return
	}
	if err := writeJSONFile(filepath.Join(dir, "batch.json"), b); err != nil {
		httpErr(w, 500, err)
		return
	}
	writeJSON(w, b)
}

func (s *Server) upDiscard(w http.ResponseWriter, r *http.Request) {
	_, dir, ok := s.upBatchFor(r)
	if !ok {
		httpErr(w, 404, fmt.Errorf("no such upload"))
		return
	}
	s.up.mu.Lock()
	defer s.up.mu.Unlock()
	if nv := r.PathValue("n"); nv != "" {
		n, err := strconv.Atoi(nv)
		if err != nil {
			httpErr(w, 404, fmt.Errorf("no such album"))
			return
		}
		os.RemoveAll(albumDir(dir, n))
		if len(loadAlbums(dir)) > 0 {
			writeJSON(w, map[string]any{"ok": true})
			return
		}
	}
	os.RemoveAll(dir)
	writeJSON(w, map[string]any{"ok": true})
}

// --- receiving files ---

// upFile: PUT /api/uploads/{id}/file?album=<folder>&name=<file> with the file
// as the body. Files sent with the same album value land in the same album.
func (s *Server) upFile(w http.ResponseWriter, r *http.Request) {
	_, dir, ok := s.upBatchFor(r)
	if !ok {
		httpErr(w, 404, fmt.Errorf("no such upload"))
		return
	}
	name := filepath.Base(strings.ReplaceAll(r.URL.Query().Get("name"), "\\", "/"))
	name = safeName(name, "")
	ext := strings.ToLower(filepath.Ext(name))
	isArt := ext == ".jpg" || ext == ".jpeg" || ext == ".png"
	if name == "" || !(scan.AudioExt(name) || isArt) {
		httpErr(w, http.StatusUnsupportedMediaType, fmt.Errorf("%s is not a kind of file the library takes", r.URL.Query().Get("name")))
		return
	}
	key := r.URL.Query().Get("album")
	// A whole album can take minutes to arrive: lift the server's read deadline.
	http.NewResponseController(w).SetReadDeadline(time.Time{})

	s.up.mu.Lock()
	albums := loadAlbums(dir)
	var a *upAlbum
	total := 0
	for i := range albums {
		total += albums[i].Files
		if albums[i].Key == key && albums[i].State == "uploading" {
			a = &albums[i]
		}
	}
	if total >= uploadMaxFiles {
		s.up.mu.Unlock()
		httpErr(w, http.StatusRequestEntityTooLarge, fmt.Errorf("too many files in one upload"))
		return
	}
	if a == nil {
		n := 1
		if len(albums) > 0 {
			n = albums[len(albums)-1].N + 1
		}
		a = &upAlbum{N: n, Key: key, State: "uploading"}
		if err := os.MkdirAll(albumDir(dir, n), 0o755); err != nil {
			s.up.mu.Unlock()
			httpErr(w, 500, err)
			return
		}
		saveAlbum(dir, a)
	}
	n := a.N
	s.up.mu.Unlock()

	dst := filepath.Join(albumDir(dir, n), name)
	tmp, err := os.CreateTemp(albumDir(dir, n), ".part-*")
	if err != nil {
		httpErr(w, 500, err)
		return
	}
	size, err := io.Copy(tmp, http.MaxBytesReader(w, r.Body, uploadMaxFile))
	tmp.Close()
	if err == nil && size == 0 {
		err = fmt.Errorf("empty file")
	}
	if err == nil {
		err = os.Rename(tmp.Name(), dst)
	}
	if err != nil {
		os.Remove(tmp.Name())
		httpErr(w, http.StatusBadRequest, fmt.Errorf("%s did not arrive whole: %v", name, err))
		return
	}
	os.Chmod(dst, 0o644)
	writeJSON(w, map[string]any{"album": n, "name": name, "size": size})
}

// --- working out what was uploaded ---

// splitByAlbum: files sent loose (not in folders) may be several albums.
// Each distinct ALBUM tag gets a directory of its own.
func (s *Server) splitByAlbum(batchDir string, a *upAlbum) {
	if a.Key != "" {
		return // a folder is one album whatever its tags say; only loose files are sorted by tag
	}
	dir := albumDir(batchDir, a.N)
	names, _ := audioFiles(dir)
	groups := map[string][]string{}
	var order []string
	for _, nm := range names {
		album := ""
		if tags.Supported(filepath.Join(dir, nm)) {
			if t, err := tags.Read(filepath.Join(dir, nm)); err == nil {
				album = tagFirst(t, "ALBUM") + "\x00" + tagFirst(t, "ALBUMARTIST")
			}
		}
		if _, ok := groups[album]; !ok {
			order = append(order, album)
		}
		groups[album] = append(groups[album], nm)
	}
	if len(order) < 2 {
		return
	}
	next := a.N
	for _, x := range loadAlbums(batchDir) {
		if x.N > next {
			next = x.N
		}
	}
	for _, g := range order[1:] {
		next++
		nd := albumDir(batchDir, next)
		if os.MkdirAll(nd, 0o755) != nil {
			continue
		}
		for _, nm := range groups[g] {
			os.Rename(filepath.Join(dir, nm), filepath.Join(nd, nm))
		}
		saveAlbum(batchDir, &upAlbum{N: next, Key: a.Key, State: "uploading"})
	}
}

func (s *Server) analyzeAlbum(batchDir string, a *upAlbum, matchFrom, forceID string) {
	dir := albumDir(batchDir, a.N)
	a.Working = true
	saveAlbum(batchDir, a)
	defer func() {
		if _, err := os.Stat(dir); err == nil { // (not discarded meanwhile)
			a.Working = false
			saveAlbum(batchDir, a)
		}
	}()
	// A transfer that was cut off (the connection dropped, the server restarted)
	// leaves a partial file behind; it must not travel into the library.
	if parts, _ := filepath.Glob(filepath.Join(dir, ".part-*")); len(parts) > 0 {
		for _, p := range parts {
			os.Remove(p)
		}
	}
	names, bytes := audioFiles(dir)
	a.Files, a.Bytes, a.Error = len(names), bytes, ""
	a.NotFLAC = 0
	for _, nm := range names {
		if !tags.Supported(filepath.Join(dir, nm)) {
			a.NotFLAC++
		}
	}
	rel, err := s.sc.Inspect(dir)
	if err != nil {
		a.State, a.Error = "failed", "none of these files could be read as audio"
		saveAlbum(batchDir, a)
		return
	}
	a.Album, a.Artist, a.Year, a.Tracks, a.TotalMs = rel.Album, rel.AlbumArtist, rel.Year, len(rel.Tracks), rel.TotalMs
	if a.Album == filepath.Base(dir) { // no album tag: the scanner fell back to our staging folder's name
		a.Album = ""
		if a.Key != "" {
			a.Album = filepath.Base(a.Key)
		} else if len(names) > 0 {
			a.Album = strings.TrimSuffix(names[0], filepath.Ext(names[0]))
		}
		rel.Album = a.Album
	}
	a.MatchFrom = matchFrom
	a.Dup, a.DupDir = false, ""
	// Already here, bit for bit? Then there is nothing to look up or store.
	if forceID == "" {
		if dupDir := s.findExactCopy(rel); dupDir != "" {
			sum, _ := json.Marshal(amSummary{Reasons: []string{"identical audio to a copy already in the library"}, Flags: []string{},
				Changes: []amChange{}, TitleChanges: [][2]string{}, LocalTracks: len(rel.Tracks), RemoteTracks: len(rel.Tracks)})
			a.Dup, a.DupDir, a.Score, a.Tier, a.Summary, a.Details, a.State = true, dupDir, 1, "high", sum, "", "ready"
			saveAlbum(batchDir, a)
			return
		}
	}
	var p store.MatchProposal
	for attempt := 0; ; attempt++ {
		p, err = s.amFind(rel, matchFrom, forceID, nil)
		if err == nil || attempt >= 3 || !(strings.Contains(err.Error(), "503") || strings.Contains(err.Error(), "429")) {
			break
		}
		time.Sleep(time.Duration(3*(attempt+1)) * time.Second)
	}
	if err != nil {
		a.State, a.Error = "failed", "the lookup failed: "+err.Error()
		saveAlbum(batchDir, a)
		return
	}
	a.Score, a.Tier, a.Summary, a.Details = p.Score, p.Tier, json.RawMessage(p.Summary), p.Details
	a.State = "ready"
	saveAlbum(batchDir, a)
}

// upAnalyze: {"matchFrom": "mb"|"discogs", "redo": false} starts working out
// every album that has not been looked up yet. Returns at once; poll the list.
func (s *Server) upAnalyze(w http.ResponseWriter, r *http.Request) {
	b, dir, ok := s.upBatchFor(r)
	if !ok {
		httpErr(w, 404, fmt.Errorf("no such upload"))
		return
	}
	var in struct {
		MatchFrom string `json:"matchFrom"`
		Redo      bool   `json:"redo"`
	}
	readBody(r, &in)
	// "none": no lookup. The albums go straight into the library with the tags
	// their files already have; they can be matched later from Match library.
	if in.MatchFrom == "none" {
		s.up.mu.Lock()
		for _, a := range loadAlbums(dir) {
			if a.State == "uploading" {
				s.splitByAlbum(dir, &a)
			}
		}
		var todo []upAlbum
		for _, a := range loadAlbums(dir) {
			if a.State == "uploading" || a.State == "failed" {
				a.State, a.Error = "filing", ""
				saveAlbum(dir, &a)
				todo = append(todo, a)
			}
		}
		s.up.mu.Unlock()
		go s.upFileAll(b, dir, todo)
		writeJSON(w, map[string]any{"queued": len(todo)})
		return
	}
	from := amSource(in.MatchFrom)
	if from == "discogs" && s.st.Setting("discogs_token") == "" {
		httpErr(w, http.StatusConflict, fmt.Errorf("Discogs needs a token. An admin can add one in Settings."))
		return
	}
	s.up.mu.Lock()
	for _, a := range loadAlbums(dir) {
		if a.State == "uploading" {
			s.splitByAlbum(dir, &a)
		}
	}
	var todo []upAlbum
	for _, a := range loadAlbums(dir) {
		if a.State == "uploading" || a.State == "failed" || (in.Redo && a.State == "ready") {
			a.State, a.MatchFrom = "analyzing", from
			saveAlbum(dir, &a)
			todo = append(todo, a)
		}
	}
	s.up.mu.Unlock()
	go s.upWork(dir, todo, from)
	writeJSON(w, map[string]any{"queued": len(todo)})
}

// upWork looks a batch's albums up, a few at a time. Slots are shared by all
// batches and taken one album at a time, so two people's uploads interleave
// instead of one waiting for the whole of the other's.
func (s *Server) upWork(batchDir string, todo []upAlbum, from string) {
	// Albums by one artist go together: the first fetches that artist's
	// discography, and the rest are then matched from it without a request.
	for i := range todo {
		release := s.up.slot()
		go func(a *upAlbum) {
			defer release()
			if _, err := os.Stat(albumDir(batchDir, a.N)); err == nil { // (not discarded meanwhile)
				s.analyzeAlbum(batchDir, a, from, "")
			}
		}(&todo[i])
	}
}

// upFileAll files albums into the library as they are, a few at a time.
func (s *Server) upFileAll(b *upBatch, batchDir string, todo []upAlbum) {
	var wg sync.WaitGroup
	for i := range todo {
		release := s.up.slot()
		wg.Add(1)
		go func(a *upAlbum) {
			defer wg.Done()
			defer release()
			dir := albumDir(batchDir, a.N)
			if _, err := os.Stat(dir); err != nil {
				return // discarded meanwhile
			}
			if parts, _ := filepath.Glob(filepath.Join(dir, ".part-*")); len(parts) > 0 {
				for _, p := range parts {
					os.Remove(p)
				}
			}
			// One album is filed at a time: two copies of the same album in one
			// batch must see each other, and must not race for a folder name.
			s.up.mu.Lock()
			_, err := s.upFileAway(b, batchDir, a, false, upCommitReq{})
			s.up.mu.Unlock()
			if err != nil {
				log.Printf("upload %s album %d: %v", b.ID, a.N, err)
				if _, serr := os.Stat(dir); serr == nil {
					a.State, a.Error = "failed", "could not be added: "+err.Error()
					saveAlbum(batchDir, a)
				}
			}
		}(&todo[i])
	}
	wg.Wait()
	s.up.mu.Lock()
	if len(loadAlbums(batchDir)) == 0 {
		os.RemoveAll(batchDir)
	}
	s.up.mu.Unlock()
}

// upResume picks up lookups that a restart interrupted: albums left marked as
// being looked up are queued again.
func (s *Server) upResume() {
	entries, _ := os.ReadDir(s.uploadRoot())
	for _, e := range entries {
		dir := filepath.Join(s.uploadRoot(), e.Name())
		var b upBatch
		if !e.IsDir() || readJSONFile(filepath.Join(dir, "batch.json"), &b) != nil {
			continue
		}
		byFrom := map[string][]upAlbum{}
		var filing []upAlbum
		for _, a := range loadAlbums(dir) {
			if a.State == "filing" {
				filing = append(filing, a)
			}
			if a.State == "analyzing" {
				a.Working = false
				saveAlbum(dir, &a)
				from := amSource(a.MatchFrom)
				byFrom[from] = append(byFrom[from], a)
			}
		}
		for from, todo := range byFrom {
			go s.upWork(dir, todo, from)
		}
		if len(filing) > 0 {
			bb := b
			go s.upFileAll(&bb, dir, filing)
		}
	}
}

func (s *Server) upAlbumFor(r *http.Request) (*upBatch, string, *upAlbum, bool) {
	b, dir, ok := s.upBatchFor(r)
	if !ok {
		return nil, "", nil, false
	}
	n, err := strconv.Atoi(r.PathValue("n"))
	if err != nil {
		return nil, "", nil, false
	}
	for _, a := range loadAlbums(dir) {
		if a.N == n {
			return b, dir, &a, true
		}
	}
	return nil, "", nil, false
}

// upSearch: candidates for one uploaded album, searched by hand.
func (s *Server) upSearch(w http.ResponseWriter, r *http.Request) {
	_, _, a, ok := s.upAlbumFor(r)
	if !ok {
		httpErr(w, 404, fmt.Errorf("no such album"))
		return
	}
	q := meta.Query{Album: a.Album, Artist: a.Artist, Barcode: r.URL.Query().Get("barcode"), CatNo: r.URL.Query().Get("catno")}
	if v := r.URL.Query().Get("album"); v != "" {
		q.Album = v
	}
	if r.URL.Query().Has("artist") {
		q.Artist = r.URL.Query().Get("artist")
	}
	var cands []meta.Candidate
	var err error
	if r.URL.Query().Get("source") == "discogs" {
		cands, err = s.discogs().Search(q)
	} else {
		cands, err = meta.SearchMB(q)
	}
	if err != nil {
		httpErr(w, 502, err)
		return
	}
	if cands == nil {
		cands = []meta.Candidate{}
	}
	writeJSON(w, cands)
}

// upChoose: {"source": "mb", "id": "..."} scores one hand-picked release
// against the album and makes it the proposal.
func (s *Server) upChoose(w http.ResponseWriter, r *http.Request) {
	_, dir, a, ok := s.upAlbumFor(r)
	var in struct {
		Source string `json:"source"`
		ID     string `json:"id"`
	}
	if !ok || readBody(r, &in) != nil || in.ID == "" {
		httpErr(w, 400, fmt.Errorf("bad request"))
		return
	}
	release := s.up.slot()
	s.analyzeAlbum(dir, a, amSource(in.Source), in.ID)
	release()
	a.DetailsRaw, a.DupDir = "", ""
	writeJSON(w, a)
}

// --- confirming: into the library ---

type upCommitReq struct {
	// Albums whose proposed match the uploader confirms is right.
	Match []int `json:"match"`
	// Albums with no listing anywhere: the uploader confirms the files' own tags.
	AsTagged  []int `json:"asTagged"`
	Fill      bool  `json:"fill"`
	Overwrite bool  `json:"overwrite"`
	Titles    bool  `json:"titles"`
}

func (s *Server) upCommit(w http.ResponseWriter, r *http.Request) {
	b, dir, ok := s.upBatchFor(r)
	var in upCommitReq
	if !ok || readBody(r, &in) != nil {
		httpErr(w, 400, fmt.Errorf("bad request"))
		return
	}
	s.up.mu.Lock()
	defer s.up.mu.Unlock()
	albums := loadAlbums(dir)
	byN := map[int]*upAlbum{}
	for i := range albums {
		byN[albums[i].N] = &albums[i]
	}
	type done struct {
		N         int    `json:"n"`
		ReleaseID int64  `json:"releaseId"`
		Album     string `json:"album"`
	}
	added, failed := []done{}, []map[string]any{}
	file := func(n int, matched bool) {
		a := byN[n]
		// A match can only be confirmed once the lookup has produced one. Filing
		// with the files' own tags needs no lookup, only that one isn't running
		// on the album this instant.
		if a == nil || (matched && a.State != "ready") || (!matched && a.Working) {
			return
		}
		rel, err := s.upFileAway(b, dir, a, matched, in)
		if err != nil {
			log.Printf("upload %s album %d: %v", b.ID, n, err)
			failed = append(failed, map[string]any{"n": n, "album": a.Album, "error": err.Error()})
			return
		}
		added = append(added, done{n, rel.ID, rel.Album})
	}
	for _, n := range in.Match {
		file(n, true)
	}
	for _, n := range in.AsTagged {
		file(n, false)
	}
	if len(loadAlbums(dir)) == 0 {
		os.RemoveAll(dir) // everything is filed: the batch is finished
	}
	writeJSON(w, map[string]any{"added": added, "failed": failed})
}

// upFileAway tags one staged album, moves it into the library, catalogues it
// and records its owner.
func (s *Server) upFileAway(b *upBatch, batchDir string, a *upAlbum, matched bool, opt upCommitReq) (*store.ReleaseWithTracks, error) {
	dir := albumDir(batchDir, a.N)
	// The library already has this exact audio: keep the one copy, and put it
	// in the uploader's library as if they had added it from the full library.
	if a.Dup && a.DupDir != "" {
		if id, err := s.st.ReleaseIDByDir(a.DupDir); err == nil {
			if existing, err := s.st.GetRelease(id); err == nil {
				if err := s.st.SetLibrary(b.UID, "album", a.DupDir, true); err != nil {
					return nil, err
				}
				os.RemoveAll(dir)
				return existing, nil
			}
		}
		// (it has gone since the upload was looked at: file this copy normally)
		a.Dup, a.DupDir = false, ""
		matched = matched && a.Details != ""
	}
	// Look again at the last moment: the same album may have arrived since this
	// one was looked up (twice in one batch, or filed by someone else meanwhile).
	if !a.Dup {
		if staged, err := s.sc.Inspect(dir); err == nil {
			if dupDir := s.findExactCopy(staged); dupDir != "" {
				if id, err := s.st.ReleaseIDByDir(dupDir); err == nil {
					if existing, err := s.st.GetRelease(id); err == nil && s.st.SetLibrary(b.UID, "album", dupDir, true) == nil {
						os.RemoveAll(dir)
						return existing, nil
					}
				}
			}
		}
	}
	if matched {
		var d meta.Details
		if a.Details == "" || json.Unmarshal([]byte(a.Details), &d) != nil || d.ID == "" {
			return nil, fmt.Errorf("there is no match to confirm")
		}
		rel, err := s.sc.Inspect(dir)
		if err != nil {
			return nil, err
		}
		for i, t := range rel.Tracks {
			if !tags.Supported(t.Path) {
				continue // tags can't be written to this kind of file; it is filed as it is
			}
			cur, _ := tags.Read(t.Path)
			set := map[string][]string{idKey(a.MatchFrom): {d.ID}}
			for _, f := range amFields {
				nv := strings.TrimSpace(f.get(&d))
				if nv == "" {
					continue
				}
				have := tagFirst(cur, f.key)
				if (have == "" && opt.Fill) || (have != "" && have != nv && opt.Overwrite) {
					if f.key == "GENRE" {
						set[f.key] = d.Genres
					} else {
						set[f.key] = []string{nv}
					}
				}
			}
			if opt.Titles && len(d.Tracks) == len(rel.Tracks) && d.Tracks[i].Title != "" && d.Tracks[i].Title != t.Title {
				set["TITLE"] = []string{d.Tracks[i].Title}
			}
			// (Not journalled: there is no earlier state of a new file to go back to.)
			if err := tags.Edit(t.Path, set, nil); err != nil {
				return nil, fmt.Errorf("writing tags: %w", err)
			}
		}
	}
	// Where it goes is decided by what the files now say.
	rel, err := s.sc.Inspect(dir)
	if err != nil {
		return nil, err
	}
	artist := rel.AlbumArtist
	if rel.IsVarious || artist == "" {
		artist = firstNonEmptyStr(artist, "Various Artists")
	}
	parent := filepath.Join(s.sc.Root(), b.Source, safeName(artist, "Unknown Artist"))
	title := rel.Album
	if title == filepath.Base(dir) { // no album tag: the scanner fell back to the staging folder's name
		title = ""
		if a.Key != "" {
			title = filepath.Base(a.Key)
		} else if len(rel.Tracks) > 0 {
			title = strings.TrimSuffix(filepath.Base(rel.Tracks[0].Path), filepath.Ext(rel.Tracks[0].Path))
		}
	}
	base := safeName(title, "Unknown Album")
	dest := filepath.Join(parent, base)
	for i := 2; ; i++ {
		if _, err := os.Stat(dest); os.IsNotExist(err) {
			break
		}
		dest = filepath.Join(parent, fmt.Sprintf("%s (%d)", base, i))
	}
	if err := os.MkdirAll(parent, 0o755); err != nil {
		return nil, err
	}
	os.Remove(filepath.Join(dir, "album.json"))
	if err := os.Rename(dir, dest); err != nil {
		saveAlbum(batchDir, a) // still staged: put its record back
		return nil, err
	}
	out, err := s.sc.RescanDir(dest)
	if err != nil {
		return nil, err
	}
	if err := s.st.SetOwner(dest, b.User); err != nil {
		log.Printf("upload: owner for %s: %v", dest, err)
	}
	s.groupWithSameRelease(out, dest)
	return out, nil
}

// audioSig identifies a file's audio. For FLAC it is the MD5 of the decoded
// samples that every FLAC carries in its header, so two files with the same
// music but different tags or padding still compare equal. Anything else is
// compared byte for byte.
func audioSig(path string) string {
	if sig := flacHeaderMD5(path); sig != "" {
		return "flac:" + sig
	}
	f, err := os.Open(path)
	if err != nil {
		return ""
	}
	defer f.Close()
	h := sha256.New()
	if _, err := io.Copy(h, f); err != nil {
		return ""
	}
	return "file:" + hex.EncodeToString(h.Sum(nil))
}

// flacHeaderMD5 reads the MD5 of the decoded audio from a FLAC file's first
// metadata block (STREAMINFO, which is always first). "" if the file isn't
// FLAC or the encoder left the field empty. The browser reads the same 16
// bytes to ask whether an album is already here before sending it.
func flacHeaderMD5(path string) string {
	f, err := os.Open(path)
	if err != nil {
		return ""
	}
	defer f.Close()
	var b [42]byte
	if _, err := io.ReadFull(f, b[:]); err != nil || string(b[:4]) != "fLaC" || b[4]&0x7f != 0 {
		return ""
	}
	sig := hex.EncodeToString(b[26:42])
	if strings.Trim(sig, "0") == "" {
		return ""
	}
	return sig
}

func albumSig(tracks []store.Track) string {
	sigs := make([]string, 0, len(tracks))
	for _, t := range tracks {
		sg := audioSig(t.Path)
		if sg == "" {
			return ""
		}
		sigs = append(sigs, sg)
	}
	sort.Strings(sigs)
	return strings.Join(sigs, ",")
}

// findExactCopy returns the directory of an album already in the library whose
// tracks are, one for one, the same audio as the staged album's ("" if none).
//
// Which albums are worth comparing is decided by shape, not by name: the same
// number of tracks and the same total length to within a hair. Identical audio
// always has identical lengths, while names and artists often differ between
// two copies (one of them has usually been retagged from a match).
func (s *Server) findExactCopy(rel *store.ReleaseWithTracks) string {
	all, err := s.st.ListReleases()
	if err != nil {
		return ""
	}
	slack := int64(60 * max(1, len(rel.Tracks))) // ms; rounding in each track's reported length
	mine := ""
	for _, r := range all {
		diff := r.TotalMs - rel.TotalMs
		if diff < 0 {
			diff = -diff
		}
		if r.TrackCount != len(rel.Tracks) || diff > slack {
			continue
		}
		full, err := s.st.GetRelease(r.ID)
		if err != nil {
			continue
		}
		if mine == "" {
			if mine = albumSig(rel.Tracks); mine == "" {
				return ""
			}
		}
		if albumSig(full.Tracks) == mine {
			return r.Dir
		}
	}
	return ""
}

// groupWithSameRelease: a newly filed album that is another copy of something
// already in the library (the same MusicBrainz or Discogs release, or the same
// name, artist, track count and near enough the same length) joins it as a
// variant, so the library shows one album rather than two. The best copy
// (lossless, then higher resolution) leads the group.
func (s *Server) groupWithSameRelease(rel *store.ReleaseWithTracks, dir string) {
	all, err := s.st.ListReleases()
	if err != nil {
		return
	}
	key := store.VariantKey(rel.AlbumArtist, rel.Album)
	groups, _ := s.st.DirGroups()
	dirs := map[string]bool{}
	for _, r := range all {
		if r.Dir == dir {
			continue
		}
		sameID := (rel.MBID != "" && r.MBID == rel.MBID) || (rel.DiscogsID != "" && r.DiscogsID == rel.DiscogsID)
		diff := r.TotalMs - rel.TotalMs
		if diff < 0 {
			diff = -diff
		}
		sameShape := store.VariantKey(r.AlbumArtist, r.Album) == key && r.TrackCount == len(rel.Tracks) && diff < int64(3000*max(1, len(rel.Tracks)))
		if sameID || sameShape {
			dirs[r.Dir] = true
		}
	}
	if len(dirs) == 0 {
		return
	}
	// bring along the rest of any group those copies are already in
	for d := range dirs {
		if g, ok := groups[d]; ok {
			for other, og := range groups {
				if og.GID == g.GID {
					dirs[other] = true
				}
			}
		}
	}
	dirs[dir] = true
	members, err := s.st.VariantMembers()
	if err != nil {
		return
	}
	// Who leads: the copy that led before, or the best of the existing ones.
	// The newcomer takes over only if it is a real step up (lossless over
	// lossy, more bits, a higher sample rate), never for being a bigger file.
	class := func(m store.VariantMember) int {
		c := m.MaxBits*1000 + m.SampleRate/100
		if isLossless(m.Codecs) {
			c += 100000
		}
		return c
	}
	list, primary, best := []string{}, "", -1
	var newcomer *store.VariantMember
	for i, m := range members {
		if !dirs[m.Dir] {
			continue
		}
		list = append(list, m.Dir)
		if m.Dir == dir {
			newcomer = &members[i]
			continue
		}
		sc := primaryScore(m)
		if g, ok := groups[m.Dir]; ok && g.Primary {
			sc += 1 << 30 // an existing lead stays the lead among the existing copies
		}
		if sc > best {
			best, primary = sc, m.Dir
		}
	}
	if len(list) < 2 || primary == "" {
		return
	}
	if newcomer != nil {
		for _, m := range members {
			if m.Dir == primary && class(*newcomer) > class(m) {
				primary = dir
				break
			}
		}
	}
	if _, err := s.st.CreateVariantGroup(list, primary, time.Now().Unix()); err != nil {
		log.Printf("upload: grouping %s: %v", dir, err)
	}
}

func firstNonEmptyStr(vals ...string) string {
	for _, v := range vals {
		if v != "" {
			return v
		}
	}
	return ""
}

// upSweep removes batches nobody came back to.
func (s *Server) upSweep() {
	for {
		entries, _ := os.ReadDir(s.uploadRoot())
		for _, e := range entries {
			var b upBatch
			dir := filepath.Join(s.uploadRoot(), e.Name())
			if e.IsDir() && readJSONFile(filepath.Join(dir, "batch.json"), &b) == nil && time.Since(time.Unix(b.Created, 0)) > uploadMaxAge {
				os.RemoveAll(dir)
			}
		}
		time.Sleep(6 * time.Hour)
	}
}

// --- asking before sending: is this album already here? ---

type sigIndex struct {
	mu    sync.Mutex
	at    time.Time
	files map[string]sigFile // path -> checksum, remembered while the file is unchanged
	byAll map[string]string  // an album's sorted track checksums, joined -> its directory
}

type sigFile struct {
	size  int64
	mtime int64
	sig   string
}

// albumIndex maps "all of an album's audio checksums" to the album, for every
// album whose tracks all carry one (FLAC with the MD5 field filled in).
func (s *Server) albumIndex() map[string]string {
	x := &s.sigs
	x.mu.Lock()
	defer x.mu.Unlock()
	if x.byAll != nil && time.Since(x.at) < 20*time.Second {
		return x.byAll
	}
	if x.files == nil {
		x.files = map[string]sigFile{}
	}
	tracks, err := s.st.TrackFiles()
	if err != nil {
		return map[string]string{}
	}
	per := map[string][]string{}
	bad := map[string]bool{}
	seen := map[string]bool{}
	for _, t := range tracks {
		seen[t.Path] = true
		fi, err := os.Stat(t.Path)
		if err != nil {
			bad[t.Dir] = true
			continue
		}
		c, ok := x.files[t.Path]
		if !ok || c.size != fi.Size() || c.mtime != fi.ModTime().UnixNano() {
			c = sigFile{fi.Size(), fi.ModTime().UnixNano(), flacHeaderMD5(t.Path)}
			x.files[t.Path] = c
		}
		if c.sig == "" {
			bad[t.Dir] = true
			continue
		}
		per[t.Dir] = append(per[t.Dir], c.sig)
	}
	for p := range x.files {
		if !seen[p] {
			delete(x.files, p)
		}
	}
	out := map[string]string{}
	for dir, sigs := range per {
		if bad[dir] {
			continue
		}
		sort.Strings(sigs)
		key := strings.Join(sigs, ",")
		if _, dup := out[key]; !dup {
			out[key] = dir
		}
	}
	x.byAll, x.at = out, time.Now()
	return out
}

// upCheck: {"albums": [{"key": "...", "sigs": ["<32 hex>", ...]}]} asks, before
// anything is sent, which of these albums the library already holds. An album
// counts only if every one of its tracks is the same audio.
func (s *Server) upCheck(w http.ResponseWriter, r *http.Request) {
	var in struct {
		Albums []struct {
			Key  string   `json:"key"`
			Sigs []string `json:"sigs"`
		} `json:"albums"`
	}
	if readBody(r, &in) != nil {
		httpErr(w, 400, fmt.Errorf("bad request"))
		return
	}
	idx := s.albumIndex()
	owners, _ := s.st.OwnerNames()
	type hit struct {
		Key       string `json:"key"`
		ReleaseID int64  `json:"releaseId"`
		Album     string `json:"album"`
		Artist    string `json:"artist"`
		Owner     string `json:"owner"`
	}
	found := []hit{}
	for _, a := range in.Albums {
		if len(a.Sigs) == 0 || len(a.Sigs) > 2000 {
			continue
		}
		sigs := append([]string(nil), a.Sigs...)
		for i := range sigs {
			sigs[i] = strings.ToLower(sigs[i])
		}
		sort.Strings(sigs)
		dir, ok := idx[strings.Join(sigs, ",")]
		if !ok {
			continue
		}
		id, err := s.st.ReleaseIDByDir(dir)
		if err != nil {
			continue
		}
		rel, err := s.st.GetRelease(id)
		if err != nil {
			continue
		}
		found = append(found, hit{a.Key, id, rel.Album, rel.AlbumArtist, owners[dir]})
	}
	writeJSON(w, map[string]any{"found": found})
}

// upClaim: {"releases": [ids]} puts albums that were found to be already here
// into the caller's library, as if they had added them from the full library.
func (s *Server) upClaim(w http.ResponseWriter, r *http.Request) {
	var in struct {
		Releases []int64 `json:"releases"`
	}
	if readBody(r, &in) != nil {
		httpErr(w, 400, fmt.Errorf("bad request"))
		return
	}
	uid := caller(r).id
	n := 0
	for _, id := range in.Releases {
		dir, err := s.st.ReleaseDir(id)
		if err != nil {
			continue
		}
		if s.st.OwnerID(dir) != uid { // (their own albums are in their library already)
			if s.st.SetLibrary(uid, "album", dir, true) != nil {
				continue
			}
		}
		n++
	}
	writeJSON(w, map[string]any{"added": n})
}

// --- removing an album you own ---

// deleteRelease removes an album from the library. Its owner may (or an
// admin). If someone else has the album in their library, nothing is deleted:
// it passes to them instead. Otherwise the folder is moved to a trash folder
// in the library volume, where it stays for 14 days before it is erased.
func (s *Server) deleteRelease(w http.ResponseWriter, r *http.Request) {
	id, ok := pathID(r)
	if !ok {
		httpErr(w, 400, fmt.Errorf("bad id"))
		return
	}
	dir, err := s.st.ReleaseDir(id)
	if err != nil {
		httpErr(w, 404, fmt.Errorf("not found"))
		return
	}
	root := filepath.Clean(s.sc.Root())
	if rp, err := filepath.Rel(root, dir); err != nil || strings.HasPrefix(rp, "..") || strings.Count(filepath.ToSlash(rp), "/") < 1 {
		httpErr(w, 400, fmt.Errorf("that album can't be removed from here"))
		return
	}
	passedTo, err := s.removeAlbum(dir)
	if err != nil {
		httpErr(w, 500, err)
		return
	}
	if passedTo != "" {
		writeJSON(w, map[string]any{"removed": false, "passedTo": passedTo})
		return
	}
	writeJSON(w, map[string]any{"removed": true})
}

// removeAlbum takes an album out of the library on its owner's behalf. If
// someone else has saved it, it passes to them instead (their name is
// returned); otherwise it goes to the trash, which is emptied after 14 days.
func (s *Server) removeAlbum(dir string) (passedTo string, err error) {
	root := filepath.Clean(s.sc.Root())
	ownerID := s.st.OwnerID(dir)
	if savers, _ := s.st.AlbumSavers(dir, ownerID); len(savers) > 0 {
		if err := s.st.TransferAlbum(dir, savers[0]); err != nil {
			return "", err
		}
		owners, _ := s.st.OwnerNames()
		return owners[dir], nil
	}
	s.up.mu.Lock()
	defer s.up.mu.Unlock()
	trash := filepath.Join(root, ".trash")
	if err := os.MkdirAll(trash, 0o755); err != nil {
		return "", err
	}
	dest := filepath.Join(trash, fmt.Sprintf("%d-%s", time.Now().Unix(), safeName(filepath.Base(filepath.Dir(dir))+" - "+filepath.Base(dir), "album")))
	if err := os.Rename(dir, dest); err != nil {
		return "", fmt.Errorf("could not remove it: %v", err)
	}
	now := time.Now()
	os.Chtimes(dest, now, now) // the 14 days count from now
	if err := s.st.DeleteRelease(dir); err != nil {
		log.Printf("remove %s: %v", dir, err)
	}
	os.Remove(filepath.Dir(dir)) // the artist folder, if that was its last album (fails harmlessly otherwise)
	return "", nil
}

// trashSweep erases removed albums once they have sat in the trash for 14 days.
func (s *Server) trashSweep() {
	for {
		trash := filepath.Join(s.sc.Root(), ".trash")
		entries, _ := os.ReadDir(trash)
		for _, e := range entries {
			if fi, err := e.Info(); err == nil && time.Since(fi.ModTime()) > 14*24*time.Hour {
				os.RemoveAll(filepath.Join(trash, e.Name()))
			}
		}
		time.Sleep(6 * time.Hour)
	}
}
