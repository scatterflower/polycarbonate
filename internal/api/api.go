// Package api wires the HTTP surface: JSON endpoints, art and audio
// streaming, tag editing, and the web UI (embedded, or -web for dev).
package api

import (
	"encoding/json"
	"fmt"
	"io"
	"log"
	"net/http"
	"net/url"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"time"

	"polycarbonate/internal/journal"
	"polycarbonate/internal/meta"
	"polycarbonate/internal/probe"
	"polycarbonate/internal/scan"
	"polycarbonate/internal/store"
	"polycarbonate/internal/tags"
	"polycarbonate/web"
)

type Server struct {
	st           *store.Store
	sc           *scan.Scanner
	jl           *journal.Journal
	mux          *http.ServeMux
	limiter      *loginLimiter
	transSem     chan struct{} // bounds total concurrent ffmpeg transcodes
	anonTransSem chan struct{} // smaller sub-budget for anonymous streams
	thumbs       *thumber      // downscaled cover-art cache (nil = originals only)
	trans        *transCache   // converted-stream cache (nil = live pipes only)
	enrichKick   chan struct{} // wakes the background metadata pass
	am           amJob         // the bulk matching lookup
	up           uploads       // upload staging
	sigs         sigIndex      // audio checksums of what is in the library
	mbArtistMu   sync.Mutex
	mbArtists    map[string]*mbArtistEntry // MusicBrainz discographies fetched this run

	routes []string // every registered API pattern ("GET /api/releases/{id}"), for the reference

	shareMu       sync.Mutex
	shareKeyBytes []byte      // share-link signing secret (loaded on first use)
	shareIdx      *shareIndex // what share links can currently resolve to

	parties *partyHub // listening parties (in memory)
}

// route registers an API handler and notes its pattern.
func (s *Server) route(pattern string, h http.HandlerFunc) {
	s.routes = append(s.routes, pattern)
	s.mux.HandleFunc(pattern, h)
}

// SetThumbDir enables downscaled cover art, cached under dir.
func (s *Server) SetThumbDir(dir string) { s.thumbs = newThumber(dir) }

// SetTranscodeDir enables the converted-stream cache under dir.
func (s *Server) SetTranscodeDir(dir string) { s.trans = newTransCache(dir) }

func New(st *store.Store, sc *scan.Scanner, jl *journal.Journal, webDir, initialPass string) *Server {
	s := &Server{
		st: st, sc: sc, jl: jl, mux: http.NewServeMux(),
		limiter:      newLoginLimiter(),
		transSem:     make(chan struct{}, 4),
		anonTransSem: make(chan struct{}, 2),
		parties:      newPartyHub(),
	}

	s.route("GET /api/releases", s.listReleases)
	s.route("GET /api/tracks", s.listTracks)
	s.route("POST /api/releases/merge", s.mergeReleases)
	s.route("POST /api/releases/{id}/move", s.moveRelease)
	s.route("GET /api/sources", s.listSources)
	s.route("POST /api/sources", s.createSource)
	s.route("POST /api/releases/{id}/convert", s.convertRelease)
	s.route("GET /api/convertible", s.listConvertible)
	s.route("GET /api/releases/{id}", s.getRelease)
	s.route("GET /api/releases/{id}/tags", s.requireAuth(s.getTags))
	s.route("PUT /api/releases/{id}/tags", s.putTags)
	s.route("GET /api/releases/{id}/artsearch", s.requireAuth(s.artSearch))
	s.route("POST /api/releases/{id}/art", s.applyArt)
	s.route("GET /api/releases/{id}/match", s.requireAuth(s.matchSearch))
	s.route("GET /api/match/details", s.requireAuth(s.matchDetails))
	s.route("GET /api/settings", s.getSettings)
	s.route("PUT /api/settings", s.putSettings)
	s.route("GET /api/releases/{id}/journal", s.releaseJournal)
	s.route("POST /api/releases/{id}/journal/revertall", s.revertAll)
	s.route("POST /api/journal/revert", s.revertEntry)
	s.route("POST /api/releases/{id}/rescan", s.rescanRelease)
	s.route("GET /api/art/{id}", s.art)
	s.route("GET /api/stream/{id}", s.stream)
	s.route("POST /api/scan", s.startScan)
	s.route("GET /api/scan/status", s.scanStatus)
	s.route("GET /api/search", s.search)
	s.route("GET /api/export", s.requireAuth(s.exportLibrary))
	s.route("POST /api/releases/{id}/analyze", s.startAnalyze)
	s.route("GET /api/releases/{id}/analysis", s.getAnalysis)
	s.route("GET /api/tracks/{id}/lyrics", s.trackLyrics)
	s.route("GET /api/lyrics", s.requireAuth(s.genericLyrics))
	s.route("GET /api/cd/lookup", s.requireAuth(s.cdLookup))
	s.route("GET /api/cd/search", s.requireAuth(s.cdSearch))
	s.route("POST /api/analyze/all", s.startAnalyzeAll)
	s.route("POST /api/analyze/stop", s.stopAnalyzeAll)
	s.route("GET /api/analyze/status", s.analyzeAllStatus)
	s.route("GET /api/variants", s.listVariants)
	s.route("POST /api/variants", s.confirmVariant)
	s.route("DELETE /api/variants/{gid}", s.dissolveVariant)
	s.route("POST /api/login", s.login)
	s.route("POST /api/logout", s.logout)
	s.route("POST /api/password", s.changePassword)
	s.route("GET /api/me", s.me)
	s.route("DELETE /api/me", s.deleteMe)
	s.route("POST /api/shares", s.createShare)
	s.route("POST /api/shares/revoke", s.revokeShares)
	s.route("GET /api/share/{token}", s.shareInfo)
	s.route("GET /api/share/{token}/stream/{id}", s.shareScoped((*scope).allowsTrack, s.stream))
	s.route("GET /api/share/{token}/lyrics/{id}", s.shareScoped((*scope).allowsTrack, s.trackLyrics))
	s.route("GET /api/share/{token}/art/{id}", s.shareScoped((*scope).allowsRelease, s.art))
	s.partyRoutes()
	s.userDataRoutes()
	s.radioRoutes()
	s.automatchRoutes()
	s.uploadRoutes()
	s.tokenRoutes()
	s.mcpRoutes()
	s.route("GET /api/users", s.listUsers)
	s.route("POST /api/users", s.createUser)
	s.route("PUT /api/users/{name}", s.updateUser)
	s.route("DELETE /api/users/{name}", s.deleteUser)
	// Identifies a Polycarbonate backend to a client that was just pointed at this URL.
	s.route("GET /api/ping", func(w http.ResponseWriter, r *http.Request) {
		// (The time lets a client line its clock up with the server's.)
		writeJSON(w, map[string]any{"app": "polycarbonate", "api": 1, "now": time.Now().UnixMilli()})
	})
	s.ensureDefaultUser(initialPass)

	var fs http.Handler
	if webDir != "" {
		fs = http.FileServer(http.Dir(webDir))
	} else {
		fs = http.FileServer(http.FS(web.Static()))
	}
	// Embedded files carry no modtime, so without validators browsers cache
	// them heuristically and keep stale JS across deploys. Force revalidation.
	s.mux.Handle("/", http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Cache-Control", "no-cache")
		// The privacy page has a plain address of its own, for store listings.
		if r.URL.Path == "/privacy" {
			r = r.Clone(r.Context())
			r.URL.Path = "/privacy.html"
		}
		fs.ServeHTTP(w, r)
	}))
	return s
}

func (s *Server) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	h := w.Header()
	h.Set("X-Content-Type-Options", "nosniff")
	h.Set("Referrer-Policy", "no-referrer") // keep the media ?tok= out of Referer
	h.Set("Content-Security-Policy",
		"default-src 'self'; img-src 'self' https: data:; media-src 'self'; "+
			"style-src 'self' 'unsafe-inline'; script-src 'self'; connect-src 'self'; "+
			"object-src 'none'; base-uri 'none'; frame-ancestors 'none'")
	// The API is usable cross-origin, so a frontend hosted elsewhere (the
	// desktop/mobile app, or another web deploy) can point at this backend.
	// Safe with "*": auth is a bearer token the client must send explicitly,
	// never an ambient cookie, so a foreign page gains nothing a curl couldn't.
	if strings.HasPrefix(r.URL.Path, "/api/") {
		h.Set("Access-Control-Allow-Origin", "*")
		h.Set("Access-Control-Expose-Headers", "Content-Length, Content-Range, Accept-Ranges, Retry-After")
		if r.Method == http.MethodOptions {
			h.Set("Access-Control-Allow-Methods", "GET, POST, PUT, PATCH, DELETE, OPTIONS")
			h.Set("Access-Control-Allow-Headers", "Authorization, Content-Type, Range")
			h.Set("Access-Control-Max-Age", "86400")
			w.WriteHeader(http.StatusNoContent)
			return
		}
	}
	// Nothing under /api/ is anonymous except ping and login: every other
	// route needs a session whose access level covers it.
	r, status := s.gate(r)
	if status != 0 {
		msg := "authentication required"
		if status == http.StatusForbidden {
			msg = "your account does not have access to this"
		}
		httpErr(w, status, fmt.Errorf("%s", msg))
		return
	}
	// Request bodies are small JSON everywhere except the one route that takes
	// a file, which sets its own (much larger) cap.
	isUpload := r.Method == http.MethodPut && strings.HasPrefix(r.URL.Path, "/api/uploads/") && strings.HasSuffix(r.URL.Path, "/file")
	if writeMethod(r.Method) && !isUpload {
		r.Body = http.MaxBytesReader(w, r.Body, 2<<20) // 2 MiB request-body cap
	}
	s.mux.ServeHTTP(w, r)
}

func writeJSON(w http.ResponseWriter, v any) {
	w.Header().Set("Content-Type", "application/json; charset=utf-8")
	if err := json.NewEncoder(w).Encode(v); err != nil {
		log.Printf("writeJSON: %v", err)
	}
}

func httpErr(w http.ResponseWriter, code int, err error) {
	w.Header().Set("Content-Type", "application/json; charset=utf-8")
	w.WriteHeader(code)
	json.NewEncoder(w).Encode(map[string]string{"error": err.Error()})
}

func pathID(r *http.Request) (int64, bool) {
	id, err := strconv.ParseInt(r.PathValue("id"), 10, 64)
	return id, err == nil
}

// --- catalog ---

func (s *Server) listReleases(w http.ResponseWriter, r *http.Request) {
	rels, err := s.st.ListReleases()
	if err != nil {
		httpErr(w, 500, err)
		return
	}
	if rels == nil {
		rels = []store.Release{}
	}
	// Tag releases that belong to a confirmed variant group so the grid can
	// collapse them under the group's primary.
	if groups, err := s.st.DirGroups(); err == nil {
		for i := range rels {
			if g, ok := groups[rels[i].Dir]; ok {
				rels[i].GroupID, rels[i].GroupPrimary = g.GID, g.Primary
			}
		}
	}
	if owners, err := s.st.OwnerNames(); err == nil {
		for i := range rels {
			rels[i].Owner = owners[rels[i].Dir]
		}
	}
	view := s.names(r)
	for i := range rels {
		if rels[i].Art != "" {
			rels[i].ArtV = artVersion(rels[i].Art)
		}
		view.release(&rels[i])
	}
	writeJSON(w, rels)
}

func (s *Server) listTracks(w http.ResponseWriter, r *http.Request) {
	tracks, err := s.st.ListTracks()
	if err != nil {
		httpErr(w, 500, err)
		return
	}
	if tracks == nil {
		tracks = []store.TrackRow{}
	}
	view := s.names(r)
	for i := range tracks {
		view.trackRow(&tracks[i])
	}
	writeJSON(w, tracks)
}

func (s *Server) getRelease(w http.ResponseWriter, r *http.Request) {
	id, ok := pathID(r)
	if !ok {
		httpErr(w, 400, fmt.Errorf("bad id"))
		return
	}
	rel, err := s.st.GetRelease(id)
	if err != nil {
		httpErr(w, 404, fmt.Errorf("not found"))
		return
	}
	view := s.names(r)
	view.release(&rel.Release)
	for i := range rel.Tracks {
		view.track(&rel.Tracks[i])
	}
	writeJSON(w, rel)
}

// --- tags ---

type trackTags struct {
	ID       int64       `json:"id"`
	File     string      `json:"file"`
	Editable bool        `json:"editable"`
	Tags     [][2]string `json:"tags"` // ordered KEY,value pairs; keys may repeat
}

func (s *Server) getTags(w http.ResponseWriter, r *http.Request) {
	id, ok := pathID(r)
	if !ok {
		httpErr(w, 400, fmt.Errorf("bad id"))
		return
	}
	rel, err := s.st.GetRelease(id)
	if err != nil {
		httpErr(w, 404, fmt.Errorf("not found"))
		return
	}
	out := make([]trackTags, 0, len(rel.Tracks))
	for _, t := range rel.Tracks {
		tt := trackTags{ID: t.ID, File: filepath.Base(t.Path), Editable: tags.Supported(t.Path)}
		if tt.Editable {
			if pairs, err := tags.Read(t.Path); err == nil {
				tt.Tags = pairs
			}
		} else if pr, err := probe.Probe(t.Path); err == nil {
			for k, v := range pr.Tags() {
				tt.Tags = append(tt.Tags, [2]string{strings.ToUpper(k), v})
			}
		}
		if tt.Tags == nil {
			tt.Tags = [][2]string{}
		}
		out = append(out, tt)
	}
	writeJSON(w, map[string]any{"release": rel.Release, "tracks": out})
}

type tagEdit struct {
	Set    map[string][]string `json:"set"`
	Remove []string            `json:"remove"`
}

type putTagsReq struct {
	Album  tagEdit `json:"album"` // applied to every editable track
	Tracks []struct {
		ID int64 `json:"id"`
		tagEdit
	} `json:"tracks"`
}

func (s *Server) putTags(w http.ResponseWriter, r *http.Request) {
	id, ok := pathID(r)
	if !ok {
		httpErr(w, 400, fmt.Errorf("bad id"))
		return
	}
	var req putTagsReq
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
		httpErr(w, 400, err)
		return
	}
	paths, err := s.st.TracksOf(id)
	if err != nil {
		httpErr(w, 404, fmt.Errorf("not found"))
		return
	}
	skipped := 0
	if len(req.Album.Set) > 0 || len(req.Album.Remove) > 0 {
		for _, p := range paths {
			if !tags.Supported(p) {
				skipped++
				continue
			}
			if err := s.editWithJournal(p, req.Album.Set, req.Album.Remove); err != nil {
				httpErr(w, 500, err)
				return
			}
		}
	}
	for _, te := range req.Tracks {
		p, ok := paths[te.ID]
		if !ok {
			httpErr(w, 400, fmt.Errorf("track %d not in release", te.ID))
			return
		}
		if !tags.Supported(p) {
			skipped++
			continue
		}
		if err := s.editWithJournal(p, te.Set, te.Remove); err != nil {
			httpErr(w, 500, err)
			return
		}
	}
	rel, err := s.rescanByID(id)
	if err != nil {
		httpErr(w, 500, err)
		return
	}
	writeJSON(w, map[string]any{"release": rel, "skippedNonFlac": skipped})
}

// --- art ---

func (s *Server) art(w http.ResponseWriter, r *http.Request) {
	id, ok := pathID(r)
	if !ok {
		httpErr(w, 400, fmt.Errorf("bad id"))
		return
	}
	art, err := s.st.ReleaseArt(id)
	if err != nil || art == "" {
		http.Error(w, "no art", 404)
		return
	}
	q := r.URL.Query()
	// ?v=<artV> pins the URL to one version of the file, so it can be cached
	// for good. Without it, revalidate every time (release IDs must never
	// serve stale art); ServeFile answers those with cheap 304s.
	if v := q.Get("v"); v != "" {
		w.Header().Set("Cache-Control", "private, max-age=31536000, immutable")
	} else {
		w.Header().Set("Cache-Control", "no-cache")
	}
	// ?s=<px> asks for a downscaled copy (snapped to a fixed set of sizes).
	// Any failure falls back to the original.
	if n, _ := strconv.Atoi(q.Get("s")); n > 0 {
		if size := snapThumb(n); size > 0 {
			if p, err := s.thumbs.path(art, size); err == nil {
				art = p
			} else {
				log.Printf("art thumb %d (release %d): %v", size, id, err)
			}
		}
	}
	http.ServeFile(w, r, art)
}

func (s *Server) artSearch(w http.ResponseWriter, r *http.Request) {
	id, ok := pathID(r)
	if !ok {
		httpErr(w, 400, fmt.Errorf("bad id"))
		return
	}
	rel, err := s.st.GetRelease(id)
	if err != nil {
		httpErr(w, 404, fmt.Errorf("not found"))
		return
	}
	album, artist := rel.Album, rel.AlbumArtist
	if q := r.URL.Query().Get("q"); q != "" {
		album, artist = q, ""
	}
	cands, err := meta.SearchMB(meta.Query{Album: album, Artist: artist})
	if err != nil {
		httpErr(w, 502, err)
		return
	}
	if cands == nil {
		cands = []meta.Candidate{}
	}
	writeJSON(w, cands)
}

// --- metadata matching ---

func (s *Server) discogs() meta.Discogs {
	return meta.Discogs{Token: s.st.Setting("discogs_token")}
}

func (s *Server) matchSearch(w http.ResponseWriter, r *http.Request) {
	id, ok := pathID(r)
	if !ok {
		httpErr(w, 400, fmt.Errorf("bad id"))
		return
	}
	rel, err := s.st.GetRelease(id)
	if err != nil {
		httpErr(w, 404, fmt.Errorf("not found"))
		return
	}
	query := meta.Query{
		Album:   rel.Album,
		Artist:  rel.AlbumArtist,
		Barcode: r.URL.Query().Get("barcode"),
		CatNo:   r.URL.Query().Get("catno"),
		Matrix:  r.URL.Query().Get("matrix"),
	}
	if q := r.URL.Query().Get("album"); q != "" {
		query.Album = q
	}
	if q := r.URL.Query().Get("artist"); q != "" {
		query.Artist = q
	}
	var cands []meta.Candidate
	switch r.URL.Query().Get("source") {
	case "discogs":
		cands, err = s.discogs().Search(query)
	default:
		cands, err = meta.SearchMB(query)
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

func (s *Server) matchDetails(w http.ResponseWriter, r *http.Request) {
	id := r.URL.Query().Get("id")
	if id == "" {
		httpErr(w, 400, fmt.Errorf("id required"))
		return
	}
	var det *meta.Details
	var err error
	switch r.URL.Query().Get("source") {
	case "discogs":
		det, err = s.discogs().Details(id, r.URL.Query().Get("lite") == "1")
	default:
		det, err = meta.DetailsMB(id)
	}
	if err != nil {
		httpErr(w, 502, err)
		return
	}
	writeJSON(w, det)
}

// --- settings ---

func (s *Server) getSettings(w http.ResponseWriter, r *http.Request) {
	// Whether each credential is set; the values themselves are never sent back.
	writeJSON(w, map[string]bool{
		"discogsToken": s.st.Setting("discogs_token") != "",
		"lastfmKey":    s.st.Setting("lastfm_key") != "",
		"lastfmSecret": s.st.Setting("lastfm_secret") != "",
	})
}

func (s *Server) putSettings(w http.ResponseWriter, r *http.Request) {
	var req struct {
		DiscogsToken *string `json:"discogsToken"`
		LastfmKey    *string `json:"lastfmKey"`
		LastfmSecret *string `json:"lastfmSecret"`
	}
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
		httpErr(w, 400, err)
		return
	}
	if req.DiscogsToken != nil {
		if err := s.st.SetSetting("discogs_token", strings.TrimSpace(*req.DiscogsToken)); err != nil {
			httpErr(w, 500, err)
			return
		}
	}
	for key, v := range map[string]*string{"lastfm_key": req.LastfmKey, "lastfm_secret": req.LastfmSecret} {
		if v != nil {
			if err := s.st.SetSetting(key, strings.TrimSpace(*v)); err != nil {
				httpErr(w, 500, err)
				return
			}
			s.kickEnrich()
		}
	}
	s.getSettings(w, r)
}

type applyArtReq struct {
	MBID  string `json:"mbid"`
	URL   string `json:"url"` // direct image URL (e.g. Discogs cover)
	Embed bool   `json:"embed"`
}

func (s *Server) applyArt(w http.ResponseWriter, r *http.Request) {
	id, ok := pathID(r)
	if !ok {
		httpErr(w, 400, fmt.Errorf("bad id"))
		return
	}
	var req applyArtReq
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
		httpErr(w, 400, err)
		return
	}
	if req.MBID == "" && req.URL == "" {
		httpErr(w, 400, fmt.Errorf("mbid or url required"))
		return
	}
	dir, err := s.st.ReleaseDir(id)
	if err != nil {
		httpErr(w, 404, fmt.Errorf("not found"))
		return
	}
	var saved string
	if req.MBID != "" {
		saved, err = meta.DownloadFrontCAA(req.MBID, dir)
	} else {
		u, perr := url.Parse(req.URL)
		if perr != nil || u.Scheme != "https" {
			httpErr(w, 400, fmt.Errorf("https image URLs only"))
			return
		}
		host := strings.ToLower(u.Hostname())
		if !allowedArtHost(host) {
			httpErr(w, 400, fmt.Errorf("image host not allowed: %s", host))
			return
		}
		var hdr map[string]string
		// Only ever attach the Discogs token to an actual Discogs host.
		if isDiscogsHost(host) {
			hdr = map[string]string{"Authorization": "Discogs token=" + s.st.Setting("discogs_token")}
		}
		saved, err = meta.DownloadImage(req.URL, dir, hdr)
	}
	if err != nil {
		httpErr(w, 502, err)
		return
	}
	embedded := 0
	if req.Embed {
		paths, _ := s.st.TracksOf(id)
		for _, p := range paths {
			if tags.Supported(p) {
				if err := tags.EmbedPicture(p, saved); err != nil {
					httpErr(w, 500, err)
					return
				}
				s.jl.Append("picture", p, nil, nil) // not revertible; recorded for the audit trail
				embedded++
			}
		}
	}
	rel, err := s.rescanByID(id)
	if err != nil {
		httpErr(w, 500, err)
		return
	}
	writeJSON(w, map[string]any{"release": rel, "saved": filepath.Base(saved), "embedded": embedded})
}

// isDiscogsHost matches Discogs image hosts exactly (so the token is never
// sent to a look-alike like "discogs.com.evil.example").
func isDiscogsHost(host string) bool {
	return host == "discogs.com" || host == "i.discogs.com" ||
		host == "img.discogs.com" || strings.HasSuffix(host, ".discogs.com")
}

// allowedArtHost gates the initial art URL; redirects are re-checked by the
// same allowlist inside meta.DownloadImage.
func allowedArtHost(host string) bool { return meta.AllowedImageHost(host) }

// editWithJournal performs a tag edit with the file's full before/after
// state recorded in the journal, so the write can be reverted later.
func (s *Server) editWithJournal(p string, set map[string][]string, remove []string) error {
	before, _ := tags.Read(p)
	if err := tags.Edit(p, set, remove); err != nil {
		return err
	}
	after, _ := tags.Read(p)
	if _, err := s.jl.Append("tags", p, before, after); err != nil {
		log.Printf("journal append: %v", err)
	}
	return nil
}

// --- journal ---

func (s *Server) releaseJournal(w http.ResponseWriter, r *http.Request) {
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
	all, err := s.jl.All()
	if err != nil {
		httpErr(w, 500, err)
		return
	}
	out := []journal.Entry{}
	for i := len(all) - 1; i >= 0; i-- { // newest first
		if filepath.Dir(all[i].Path) == dir {
			out = append(out, all[i])
		}
	}
	writeJSON(w, out)
}

func (s *Server) revertEntry(w http.ResponseWriter, r *http.Request) {
	var req struct {
		ID string `json:"id"`
	}
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
		httpErr(w, 400, err)
		return
	}
	e, err := s.jl.Get(req.ID)
	if err != nil {
		httpErr(w, 404, err)
		return
	}
	if !s.mayEditDir(r, filepath.Dir(e.Path)) {
		httpErr(w, http.StatusForbidden, fmt.Errorf("that album belongs to someone else"))
		return
	}
	if e.Before == nil {
		httpErr(w, 400, fmt.Errorf("entry %s (%s) has no recorded before-state", e.ID, e.Op))
		return
	}
	current, _ := tags.Read(e.Path)
	if err := tags.SetAll(e.Path, e.Before); err != nil {
		httpErr(w, 500, err)
		return
	}
	s.jl.Append("revert", e.Path, current, e.Before)
	rel, err := s.sc.RescanDir(filepath.Dir(e.Path))
	if err != nil {
		httpErr(w, 500, err)
		return
	}
	writeJSON(w, map[string]any{"release": rel})
}

// revertAll restores every journaled file of a release to its earliest
// recorded state (i.e. before the first polycarbonate edit).
func (s *Server) revertAll(w http.ResponseWriter, r *http.Request) {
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
	all, err := s.jl.All()
	if err != nil {
		httpErr(w, 500, err)
		return
	}
	earliest := map[string][][2]string{} // path -> first recorded before-state
	for _, e := range all {
		if filepath.Dir(e.Path) != dir || e.Before == nil {
			continue
		}
		if _, seen := earliest[e.Path]; !seen {
			earliest[e.Path] = e.Before
		}
	}
	if len(earliest) == 0 {
		httpErr(w, 404, fmt.Errorf("no journaled edits for this release"))
		return
	}
	reverted := 0
	for p, before := range earliest {
		current, _ := tags.Read(p)
		if err := tags.SetAll(p, before); err != nil {
			httpErr(w, 500, err)
			return
		}
		s.jl.Append("revert", p, current, before)
		reverted++
	}
	rel, err := s.sc.RescanDir(dir)
	if err != nil {
		httpErr(w, 500, err)
		return
	}
	writeJSON(w, map[string]any{"release": rel, "reverted": reverted})
}

// --- lyrics ---

// trackLyrics resolves lyrics for a track: a .lrc sidecar wins, then the
// cache, then LRCLIB (cached either way, including known-missing).
func (s *Server) trackLyrics(w http.ResponseWriter, r *http.Request) {
	id, ok := pathID(r)
	if !ok {
		httpErr(w, 400, fmt.Errorf("bad id"))
		return
	}
	m, err := s.st.TrackMeta(id)
	if err != nil {
		httpErr(w, 404, fmt.Errorf("not found"))
		return
	}
	ext := filepath.Ext(m.Path)
	sidecar := m.Path[:len(m.Path)-len(ext)] + ".lrc"
	if b, err := os.ReadFile(sidecar); err == nil && len(b) > 0 {
		writeJSON(w, map[string]string{"synced": string(b), "plain": "", "source": "sidecar"})
		return
	}
	if cached, _ := s.st.LyricsFor(m.Path); cached != nil {
		writeJSON(w, map[string]string{"synced": cached.Synced, "plain": cached.Plain, "source": cached.Source})
		return
	}
	artist := m.Artist
	if artist == "" {
		artist = m.AlbumArtist
	}
	res, err := meta.LyricsLRCLIB(artist, m.Title, m.Album, float64(m.DurationMs)/1000)
	if err != nil {
		httpErr(w, 502, err)
		return
	}
	l := &store.Lyrics{Path: m.Path, Source: "", FetchedAt: timeNowUnix()}
	if res != nil {
		l.Synced, l.Plain, l.Source = res.Synced, res.Plain, "lrclib"
	}
	s.st.SaveLyrics(l)
	writeJSON(w, map[string]string{"synced": l.Synced, "plain": l.Plain, "source": l.Source})
}

func timeNowUnix() int64 { return time.Now().Unix() }

// genericLyrics looks up lyrics by metadata alone, for something with no file;
// cached under the caller's key.
func (s *Server) genericLyrics(w http.ResponseWriter, r *http.Request) {
	q := r.URL.Query()
	key, artist, title := q.Get("key"), q.Get("artist"), q.Get("title")
	if key == "" || title == "" {
		httpErr(w, 400, fmt.Errorf("key and title required"))
		return
	}
	if cached, _ := s.st.LyricsFor(key); cached != nil {
		writeJSON(w, map[string]string{"synced": cached.Synced, "plain": cached.Plain, "source": cached.Source})
		return
	}
	dur, _ := strconv.ParseFloat(q.Get("duration"), 64)
	res, err := meta.LyricsLRCLIB(artist, title, q.Get("album"), dur)
	if err != nil {
		httpErr(w, 502, err)
		return
	}
	l := &store.Lyrics{Path: key, FetchedAt: timeNowUnix()}
	if res != nil {
		l.Synced, l.Plain, l.Source = res.Synced, res.Plain, "lrclib"
	}
	s.st.SaveLyrics(l)
	writeJSON(w, map[string]string{"synced": l.Synced, "plain": l.Plain, "source": l.Source})
}

// --- scanning ---

func (s *Server) rescanByID(id int64) (*store.ReleaseWithTracks, error) {
	dir, err := s.st.ReleaseDir(id)
	if err != nil {
		return nil, err
	}
	return s.sc.RescanDir(dir)
}

func (s *Server) rescanRelease(w http.ResponseWriter, r *http.Request) {
	id, ok := pathID(r)
	if !ok {
		httpErr(w, 400, fmt.Errorf("bad id"))
		return
	}
	rel, err := s.rescanByID(id)
	if err != nil {
		httpErr(w, 500, err)
		return
	}
	writeJSON(w, rel)
}

func (s *Server) search(w http.ResponseWriter, r *http.Request) {
	q := strings.TrimSpace(r.URL.Query().Get("q"))
	if q == "" {
		writeJSON(w, []int64{})
		return
	}
	ids, err := s.st.SearchIDs(q)
	if err != nil {
		httpErr(w, 500, err)
		return
	}
	// An artist is found by any name it goes by, including one that only
	// other files carry.
	view := s.names(r)
	have := map[int64]bool{}
	for _, id := range ids {
		have[id] = true
	}
	also := func(known, other string) {
		if !strings.Contains(known, foldName(q)) {
			return
		}
		for _, name := range view.artistForms(other) {
			more, _ := s.st.ReleaseIDsByArtist(name)
			for _, id := range more {
				if !have[id] {
					have[id] = true
					ids = append(ids, id)
				}
			}
		}
	}
	for o, t := range view.toTrans {
		also(o, t)
	}
	for t, o := range view.toOrig {
		also(t, o)
	}
	if ids == nil {
		ids = []int64{}
	}
	writeJSON(w, ids)
}

func timeNow() string { return time.Now().UTC().Format(time.RFC3339) }

// exportLibrary renders the complete catalog, hidden fields included, as
// pretty-printed JSON for the Library export box.
func (s *Server) exportLibrary(w http.ResponseWriter, r *http.Request) {
	rels, err := s.st.ListReleases()
	if err != nil {
		httpErr(w, 500, err)
		return
	}
	out := make([]map[string]any, 0, len(rels))
	for _, rel := range rels {
		full, err := s.st.GetRelease(rel.ID)
		if err != nil {
			continue
		}
		tracks := make([]map[string]any, 0, len(full.Tracks))
		for _, t := range full.Tracks {
			tracks = append(tracks, map[string]any{
				"path": t.Path, "disc": t.Disc, "trackNo": t.TrackNo,
				"title": t.Title, "artist": t.Artist, "durationMs": t.DurationMs,
				"codec": t.Codec, "sampleRate": t.SampleRate, "bits": t.Bits,
				"channels": t.Channels, "size": t.Size, "editable": tags.Supported(t.Path),
			})
		}
		out = append(out, map[string]any{
			"dir": full.Dir, "source": full.Source, "album": full.Album,
			"albumArtist": full.AlbumArtist, "albumArtistSort": full.AlbumArtistSort,
			"isVarious": full.IsVarious, "year": full.Year,
			"discogsId": full.DiscogsID, "mbid": full.MBID,
			"genre": full.Genre, "media": full.Media, "label": full.Label,
			"codecs": full.Codecs, "art": full.Art,
			"trackCount": full.TrackCount, "totalMs": full.TotalMs,
			"totalBytes": full.TotalBytes, "tracks": tracks,
		})
	}
	body, err := json.MarshalIndent(map[string]any{
		"exportedAt": timeNow(), "releases": out,
	}, "", "  ")
	if err != nil {
		httpErr(w, 500, err)
		return
	}
	w.Header().Set("Content-Type", "application/json; charset=utf-8")
	w.Write(body)
}

func (s *Server) startScan(w http.ResponseWriter, r *http.Request) {
	writeJSON(w, map[string]bool{"started": s.sc.Start()})
}

func (s *Server) scanStatus(w http.ResponseWriter, r *http.Request) {
	writeJSON(w, s.sc.Status())
}

// --- streaming ---

var streamTypes = map[string]string{
	".flac": "audio/flac", ".mp3": "audio/mpeg", ".m4a": "audio/mp4",
	".ogg": "audio/ogg", ".opus": "audio/ogg", ".wav": "audio/wav",
	".aiff": "audio/aiff", ".aif": "audio/aiff",
}

// Live transcode profiles. Opus requires 48 kHz; MP3 is capped there too —
// fine, these are the lossy convenience paths, FLAC streams the original.
var streamProfiles = map[string][]string{
	"opus128": {"-c:a", "libopus", "-b:a", "128k", "-ar", "48000", "-f", "ogg"},
	"opus64":  {"-c:a", "libopus", "-b:a", "64k", "-ar", "48000", "-f", "ogg"},
	"mp3v0":   {"-c:a", "libmp3lame", "-q:a", "0", "-ar", "48000", "-f", "mp3"},
}

var profileCT = map[string]string{
	"opus128": "audio/ogg", "opus64": "audio/ogg", "mp3v0": "audio/mpeg",
}

var validRates = map[string]bool{
	"44100": true, "48000": true, "88200": true, "96000": true,
	"176400": true, "192000": true, "352800": true, "384000": true,
}

// acquireTranscode reserves a transcode slot. Playback-only accounts (guests)
// draw from a smaller sub-budget so they can never occupy every slot; library
// and admin accounts use the full pool. Returns a release func, or false when
// at capacity.
func (s *Server) acquireTranscode(authed bool) (func(), bool) {
	if !authed {
		select {
		case s.anonTransSem <- struct{}{}:
		default:
			return nil, false
		}
	}
	select {
	case s.transSem <- struct{}{}:
	default:
		if !authed {
			<-s.anonTransSem
		}
		return nil, false
	}
	return func() {
		<-s.transSem
		if !authed {
			<-s.anonTransSem
		}
	}, true
}

func (s *Server) stream(w http.ResponseWriter, r *http.Request) {
	id, ok := pathID(r)
	if !ok {
		httpErr(w, 400, fmt.Errorf("bad id"))
		return
	}
	path, err := s.st.TrackPath(id)
	if err != nil {
		httpErr(w, 404, fmt.Errorf("not found"))
		return
	}
	pf := r.URL.Query().Get("fmt")
	var prof []string
	ct := profileCT[pf]
	switch {
	case pf == "flacpcm":
		// DSD (or anything the browser can't decode) resampled to PCM FLAC.
		rate := r.URL.Query().Get("rate")
		if !validRates[rate] {
			rate = "48000"
		}
		prof = []string{"-af", "aresample=resampler=soxr:precision=28", "-ar", rate}
		if r.URL.Query().Get("bits") == "24" {
			prof = append(prof, "-sample_fmt", "s32", "-bits_per_raw_sample", "24")
		} else {
			prof = append(prof, "-sample_fmt", "s16")
		}
		prof = append(prof, "-c:a", "flac", "-f", "flac")
		ct = "audio/flac"
	default:
		var transcode bool
		prof, transcode = streamProfiles[pf]
		if !transcode {
			if ct, ok := streamTypes[strings.ToLower(filepath.Ext(path))]; ok {
				w.Header().Set("Content-Type", ct)
			}
			http.ServeFile(w, r, path) // ServeFile handles Range requests for seeking
			return
		}
	}

	// Converted streams are produced once into the transcode cache and then
	// served as ordinary files: a known length, byte ranges (so the player can
	// seek, and can pick up where it left off after a dropped connection) and
	// no dependence on this request staying open while ffmpeg runs.
	if s.trans != nil {
		key := pf + "|" + r.URL.Query().Get("rate") + "|" + r.URL.Query().Get("bits")
		file, err := s.trans.get(path, key, prof, func() (func(), bool) {
			return s.acquireTranscode(roleRank(caller(r).role) >= roleRank(RoleLibrary))
		})
		if err == errBusy {
			w.Header().Set("Retry-After", "3")
			httpErr(w, http.StatusServiceUnavailable, fmt.Errorf("server busy, try again"))
			return
		}
		if err == nil {
			w.Header().Set("Content-Type", ct)
			w.Header().Set("Cache-Control", "private, max-age=3600")
			http.ServeFile(w, r, file)
			return
		}
		log.Printf("transcode cache: %v (falling back to a live stream)", err)
	}

	// Cap concurrent transcodes, keeping headroom for signed-in sessions so a
	// handful of anonymous streams can't crowd out the owner's own playback.
	release, ok := s.acquireTranscode(roleRank(caller(r).role) >= roleRank(RoleLibrary))
	if !ok {
		httpErr(w, http.StatusServiceUnavailable, fmt.Errorf("server busy, try again"))
		return
	}
	defer release()

	args := []string{"-v", "error"}
	if t := r.URL.Query().Get("t"); t != "" {
		if sec, err := strconv.ParseFloat(t, 64); err == nil && sec > 0 {
			args = append(args, "-ss", strconv.FormatFloat(sec, 'f', 3, 64))
		}
	}
	args = append(args, "-i", path, "-vn", "-map", "0:a:0")
	args = append(args, prof...)
	args = append(args, "-")
	cmd := exec.CommandContext(r.Context(), "ffmpeg", args...)
	out, err := cmd.StdoutPipe()
	if err != nil {
		httpErr(w, 500, err)
		return
	}
	if err := cmd.Start(); err != nil {
		httpErr(w, 500, err)
		return
	}
	w.Header().Set("Content-Type", ct)
	w.Header().Set("Cache-Control", "no-store")
	io.Copy(w, out) // ends on client disconnect (context kills ffmpeg) or EOF
	cmd.Wait()
}
