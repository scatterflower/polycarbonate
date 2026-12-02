package api

import (
	"bytes"
	"encoding/json"
	"fmt"
	"io"
	"math/rand"
	"net/http"
	"net/http/httptest"
	"net/url"
	"sort"
	"strconv"
	"strings"

	_ "embed"

	"polycarbonate/internal/meta"
	"polycarbonate/internal/store"
)

// MCP: the library as a set of tools for an AI model.
//
// POST /mcp speaks the Model Context Protocol over its HTTP transport
// (JSON-RPC 2.0, one message per request, a JSON reply; no session and no
// event stream, which the protocol allows). The caller presents an API token
// (or a session token) as a bearer credential, and everything a tool does goes
// through the same gate as the web UI's requests: a tool can do exactly what
// that credential could do over the API, and nothing else.
//
// The tools come in two layers. A handful are shaped for a model: they answer
// in small, filtered pieces (the raw catalog is megabytes). Under them,
// api_request reaches any API route, with api_reference as its manual.

const mcpLatest = "2025-06-18"

var mcpVersions = map[string]bool{"2025-06-18": true, "2025-03-26": true, "2024-11-05": true}

// The house rules for tagging, served to models as a tool and as a resource.
//
//go:embed tagging_guide.md
var taggingGuide string

const taggingGuideURI = "polycarbonate://guides/tagging"

const mcpInstructions = `Polycarbonate is a self-hosted music library. Use library_overview for its size and shape, ` +
	`search_library to find things by name, list_albums / list_artists to browse with filters, and get_album / get_artist for detail. ` +
	`Ids are stable numbers: album ids and track ids are different spaces. ` +
	`radio_station builds a list of related tracks from one track; lookup_release searches MusicBrainz or Discogs. ` +
	`For upkeep: list_match_proposals (review what the bulk matcher found), list_genres and rename_genre, ` +
	`find_split_albums (one album stored as several folders; merge with POST /api/releases/merge), ` +
	`find_convertible_albums and convert_album_to_flac (lossless audio that is not FLAC, such as ALAC or WAV, rewritten as FLAC). ` +
	`Names can have two forms. A title, artist or album tag X may have companions: by role, X_ORIGINAL (the original form, when X holds a translation) ` +
	`or X_TRANSLATED (the translated or romanised form, when X holds the original); or by language, X-EN, X-JA, X-JA-LATN (X_JA is read the same), ` +
	`from which the roles are worked out (a non-Latin form is the original of a Latin one; otherwise X is the original). ` +
	`Tools show the result as ...Original / ...Translated where the two differ. ` +
	`To add a translation, write a companion tag (e.g. ALBUM_TRANSLATED and ALBUMARTIST_TRANSLATED on the album, TITLE-EN or TITLE_TRANSLATED per track) with PUT /api/releases/{id}/tags; ` +
	`never overwrite X itself to translate it. An artist pairing written on one album applies to that artist across the library. ` +
	`Track numbers may carry a letter (11, 11a, 11b). ` +
	`Before editing tags, read tagging_guide: it has this library's rules for which form of a name goes in which tag, ` +
	`artist spellings, album titles, genres and dates, and edits should follow it. ` +
	`Anything else the server can do (tags, cover art, playlists, saved albums, metadata matching, variants, scans, uploads) ` +
	`is reachable with api_request; read api_reference first. Changes to tags are written into the audio files, ` +
	`so confirm with the person before editing or deleting, and prefer small, reviewable steps.`

type rpcRequest struct {
	JSONRPC string          `json:"jsonrpc"`
	ID      json.RawMessage `json:"id,omitempty"`
	Method  string          `json:"method"`
	Params  json.RawMessage `json:"params,omitempty"`
}

type rpcError struct {
	Code    int    `json:"code"`
	Message string `json:"message"`
}

type rpcResponse struct {
	JSONRPC string          `json:"jsonrpc"`
	ID      json.RawMessage `json:"id"`
	Result  any             `json:"result,omitempty"`
	Error   *rpcError       `json:"error,omitempty"`
}

func (s *Server) mcpRoutes() {
	s.mux.HandleFunc("/mcp", s.mcp)
}

func (s *Server) mcp(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost {
		// No server-initiated stream is offered, so there is nothing to GET.
		w.Header().Set("Allow", "POST")
		httpErr(w, http.StatusMethodNotAllowed, fmt.Errorf("POST JSON-RPC messages to this endpoint"))
		return
	}
	who, ok := s.authenticate(bearer(r))
	if !ok {
		w.Header().Set("WWW-Authenticate", `Bearer realm="polycarbonate"`)
		httpErr(w, http.StatusUnauthorized, fmt.Errorf("send an API token as a bearer credential (an admin creates one in Settings or with POST /api/tokens)"))
		return
	}
	body, err := io.ReadAll(http.MaxBytesReader(w, r.Body, 4<<20))
	if err != nil {
		httpErr(w, http.StatusBadRequest, fmt.Errorf("request too large"))
		return
	}
	body = bytes.TrimSpace(body)
	if len(body) > 0 && body[0] == '[' { // a batch (older protocol versions)
		var batch []rpcRequest
		if json.Unmarshal(body, &batch) != nil {
			writeJSON(w, rpcResponse{JSONRPC: "2.0", ID: json.RawMessage("null"), Error: &rpcError{-32700, "parse error"}})
			return
		}
		out := []rpcResponse{}
		for _, req := range batch {
			if resp, has := s.mcpHandle(who, req); has {
				out = append(out, resp)
			}
		}
		if len(out) == 0 {
			w.WriteHeader(http.StatusAccepted)
			return
		}
		writeJSON(w, out)
		return
	}
	var req rpcRequest
	if json.Unmarshal(body, &req) != nil {
		writeJSON(w, rpcResponse{JSONRPC: "2.0", ID: json.RawMessage("null"), Error: &rpcError{-32700, "parse error"}})
		return
	}
	resp, has := s.mcpHandle(who, req)
	if !has {
		w.WriteHeader(http.StatusAccepted) // a notification: nothing to say back
		return
	}
	writeJSON(w, resp)
}

// mcpHandle answers one message. has is false for notifications.
func (s *Server) mcpHandle(who account, req rpcRequest) (resp rpcResponse, has bool) {
	if len(req.ID) == 0 || string(req.ID) == "null" {
		return resp, false
	}
	resp = rpcResponse{JSONRPC: "2.0", ID: req.ID}
	switch req.Method {
	case "initialize":
		var p struct {
			ProtocolVersion string `json:"protocolVersion"`
		}
		json.Unmarshal(req.Params, &p)
		v := mcpLatest
		if mcpVersions[p.ProtocolVersion] {
			v = p.ProtocolVersion
		}
		resp.Result = map[string]any{
			"protocolVersion": v,
			"capabilities":    map[string]any{"tools": map[string]any{}, "resources": map[string]any{}},
			"serverInfo":      map[string]any{"name": "polycarbonate", "title": "Polycarbonate music library", "version": "1"},
			"instructions":    mcpInstructions,
		}
	case "ping":
		resp.Result = map[string]any{}
	case "resources/list":
		resp.Result = map[string]any{"resources": []map[string]any{{
			"uri": taggingGuideURI, "name": "tagging-guide", "title": "Tagging guide",
			"description": "House rules for normalising this library's tags: which form of a name goes in which tag, artist spellings, album titles, genres, dates. Read before editing tags.",
			"mimeType":    "text/markdown",
		}}}
	case "resources/templates/list":
		resp.Result = map[string]any{"resourceTemplates": []any{}}
	case "resources/read":
		var p struct {
			URI string `json:"uri"`
		}
		if json.Unmarshal(req.Params, &p) != nil || p.URI != taggingGuideURI {
			resp.Error = &rpcError{-32002, "no such resource"}
			return resp, true
		}
		resp.Result = map[string]any{"contents": []map[string]any{{"uri": taggingGuideURI, "mimeType": "text/markdown", "text": taggingGuide}}}
	case "tools/list":
		list := make([]map[string]any, 0, len(mcpTools))
		for _, t := range mcpTools {
			// Only what this token's level can use: a tool that would be
			// refused is not offered.
			if roleRank(who.role) < roleRank(t.role) {
				continue
			}
			list = append(list, map[string]any{"name": t.name, "description": t.desc, "inputSchema": t.schema})
		}
		resp.Result = map[string]any{"tools": list}
	case "tools/call":
		var p struct {
			Name      string          `json:"name"`
			Arguments json.RawMessage `json:"arguments"`
		}
		if json.Unmarshal(req.Params, &p) != nil {
			resp.Error = &rpcError{-32602, "bad params"}
			return resp, true
		}
		var tool *mcpTool
		for i := range mcpTools {
			if mcpTools[i].name == p.Name {
				tool = &mcpTools[i]
			}
		}
		if tool == nil {
			resp.Error = &rpcError{-32602, "unknown tool: " + p.Name}
			return resp, true
		}
		text, err := "", error(nil)
		if roleRank(who.role) < roleRank(tool.role) {
			err = fmt.Errorf("this token is a %s one; %s needs %s access", who.role, tool.name, tool.role)
		} else {
			if len(bytes.TrimSpace(p.Arguments)) == 0 {
				p.Arguments = json.RawMessage("{}")
			}
			var out any
			if out, err = tool.run(s, who, p.Arguments); err == nil {
				if str, ok := out.(string); ok {
					text = str
				} else {
					// (plain JSON: no HTML-escaping of & < >, which only costs the reader)
					var b bytes.Buffer
					enc := json.NewEncoder(&b)
					enc.SetEscapeHTML(false)
					enc.Encode(out)
					text = strings.TrimSpace(b.String())
				}
			}
		}
		if err != nil {
			// A tool's own failure is a result the model can read and act on, not a protocol error.
			resp.Result = map[string]any{"content": []map[string]any{{"type": "text", "text": err.Error()}}, "isError": true}
		} else {
			resp.Result = map[string]any{"content": []map[string]any{{"type": "text", "text": text}}}
		}
	default:
		resp.Error = &rpcError{-32601, "method not found: " + req.Method}
	}
	return resp, true
}

// --- calling the API from inside ---

// apiCall makes an API request as the caller, through the front door (gate
// included), and returns what came back.
func (s *Server) apiCall(who account, method, target string, body []byte) (int, []byte) {
	req := httptest.NewRequest(method, target, bytes.NewReader(body))
	req.Header.Set("Authorization", "Bearer "+who.token)
	if len(body) > 0 {
		req.Header.Set("Content-Type", "application/json")
	}
	rec := httptest.NewRecorder()
	s.ServeHTTP(rec, req)
	return rec.Code, rec.Body.Bytes()
}

// apiGet decodes a successful GET into out.
func (s *Server) apiGet(who account, target string, out any) error {
	code, body := s.apiCall(who, http.MethodGet, target, nil)
	if code != http.StatusOK {
		var e struct {
			Error string `json:"error"`
		}
		json.Unmarshal(body, &e)
		if e.Error == "" {
			e.Error = http.StatusText(code)
		}
		return fmt.Errorf("%s (HTTP %d)", e.Error, code)
	}
	return json.Unmarshal(body, out)
}

// --- tools ---

type mcpTool struct {
	name   string
	desc   string
	role   string // lowest access level that may call it
	schema map[string]any
	run    func(s *Server, who account, args json.RawMessage) (any, error)
}

func obj(props map[string]any, required ...string) map[string]any {
	m := map[string]any{"type": "object", "properties": props, "additionalProperties": false}
	if len(required) > 0 {
		m["required"] = required
	}
	return m
}
func str(desc string) map[string]any { return map[string]any{"type": "string", "description": desc} }
func num(desc string) map[string]any { return map[string]any{"type": "integer", "description": desc} }
func enum(desc string, vals ...string) map[string]any {
	return map[string]any{"type": "string", "description": desc, "enum": vals}
}

var mcpTools []mcpTool

func init() {
	mcpTools = []mcpTool{
		{"library_overview", "Size and shape of the library: counts, total playing time and size, and breakdowns by source folder, format, decade, owner and the 25 commonest genres (list_genres has them all), plus how many albums lack a MusicBrainz/Discogs link or cover art.",
			RolePlayback, obj(map[string]any{}), toolOverview},
		{"search_library", "Find albums, tracks and artists by name. Every word of the query must appear (in any order, ignoring case) in the album's artist/title/year/genre, the track's title/artist/album, or the artist's name.",
			RolePlayback, obj(map[string]any{
				"query": str("Words to look for, e.g. \"radiohead computer\""),
				"kind":  enum("What to search. Default: all three.", "any", "album", "track", "artist"),
				"limit": num("Most results per kind (default 10, at most 50)"),
			}, "query"), toolSearch},
		{"list_albums", "Browse albums with filters, sorted and paged. Returns compact rows and the total that matched.",
			RolePlayback, obj(map[string]any{
				"artist":    str("Album artist contains this (ignoring case)"),
				"genre":     str("Genre tag contains this"),
				"year_from": num("Released in or after this year"),
				"year_to":   num("Released in or before this year"),
				"source":    str("Source folder exactly: purchases, downloads, rips, unspecified, or another folder the library already has"),
				"owner":     str("Owned by this account"),
				"codec":     str("Format contains this, e.g. flac, mp3, alac, dsd"),
				"missing":   enum("Only albums lacking this", "link", "art", "year", "genre"),
				"sort":      enum("Order (default artist)", "artist", "album", "year", "year_desc", "longest", "largest", "random"),
				"detail":    map[string]any{"type": "boolean", "description": "Also give each album's artist sort name, MusicBrainz and Discogs ids, label, media, size and folder (for telling copies apart)"},
				"limit":     num("Rows to return (default 50, at most 200)"),
				"offset":    num("Rows to skip, for paging"),
			}), toolListAlbums},
		{"get_album", "One album in full: its details and every track (track ids are what radio_station, lyrics and streams take).",
			RolePlayback, obj(map[string]any{"id": num("Album id")}, "id"), toolGetAlbum},
		{"list_artists", "Album artists with how much of each is in the library and their top Last.fm tags.",
			RolePlayback, obj(map[string]any{
				"query":  str("Name contains this"),
				"tag":    str("Has a Last.fm tag containing this, e.g. shoegaze"),
				"sort":   enum("Order (default name)", "name", "albums", "tracks"),
				"limit":  num("Rows to return (default 50, at most 200)"),
				"offset": num("Rows to skip, for paging"),
			}), toolListArtists},
		{"get_artist", "One artist: their albums here, Last.fm tags, and the artists Last.fm lists as similar, split into those in the library and those not (useful for recommendations in both directions).",
			RolePlayback, obj(map[string]any{"name": str("Artist name")}, "name"), toolGetArtist},
		{"radio_station", "A list of tracks from the library that sit near one track (same neighbourhood of artists, by Last.fm similarity), the seed first.",
			RolePlayback, obj(map[string]any{
				"track_id": num("Track id to start from"),
				"limit":    num("Tracks to return (default 25, at most 50)"),
			}, "track_id"), toolRadio},
		{"lookup_release", "Search MusicBrainz or Discogs for a release (for identifying an album, checking a year or label, or finding what an artist has put out). For one result's full detail and track list, call api_request GET /api/match/details with source and id.",
			RoleLibrary, obj(map[string]any{
				"source":  enum("Where to search (default musicbrainz)", "musicbrainz", "discogs"),
				"artist":  str("Artist"),
				"album":   str("Album title"),
				"barcode": str("Barcode"),
				"catno":   str("Catalogue number"),
				"limit":   num("Most results (default 10, at most 25)"),
			}), toolLookup},
		{"tagging_guide", "This library's rules for tags, as Markdown: which form of a name goes in which tag (Latin album artist with the original beside it, titles as released with a romanisation beside them), one spelling per artist, what belongs in an album title, the genre vocabulary, dates. Read it before writing any tag, and follow it so new edits match the existing ones.",
			RolePlayback, obj(map[string]any{}), func(*Server, account, json.RawMessage) (any, error) { return taggingGuide, nil }},
		{"api_reference", "The server's HTTP API: every route with the access level it needs and what it takes. Read this before using api_request.",
			RolePlayback, obj(map[string]any{"filter": str("Only routes whose path or description contains this, e.g. playlists, tags, variants")}), toolAPIReference},
		{"api_request", "Call any route of the server's HTTP API with this token's permissions and get the JSON reply. Use the specific tools where they fit: raw list routes return the whole catalog. Audio and image routes are not fetched; the tool returns their URL instead.",
			RolePlayback, obj(map[string]any{
				"method":    enum("HTTP method", "GET", "POST", "PUT", "PATCH", "DELETE"),
				"path":      str("Path beginning /api/, with any query string, e.g. /api/releases/12/tags"),
				"body":      map[string]any{"description": "JSON body for POST/PUT/PATCH", "type": []string{"object", "array", "null"}},
				"max_chars": num("Cut the reply after this many characters (default 20000, at most 200000)"),
			}, "method", "path"), toolAPIRequest},
	}
	mcpTools = append(mcpTools, manageTools()...)
}

func fold(v string) string { return strings.ToLower(strings.TrimSpace(v)) }

func clampInt(v, def, lo, hi int) int {
	if v == 0 {
		v = def
	}
	return min(hi, max(lo, v))
}

type albumRow struct {
	ID      int64  `json:"id"`
	Artist  string `json:"artist"`
	Album   string `json:"album"`
	Year    int    `json:"year,omitempty"`
	Genre   string `json:"genre,omitempty"`
	Tracks  int    `json:"tracks"`
	Minutes int    `json:"minutes"`
	Format  string `json:"format,omitempty"`
	Source  string `json:"source,omitempty"`
	Owner   string `json:"owner,omitempty"`
	// Other forms of the names, present where they differ from the tagged ones.
	ArtistOriginal   string `json:"artistOriginal,omitempty"`
	ArtistTranslated string `json:"artistTranslated,omitempty"`
	AlbumOriginal    string `json:"albumOriginal,omitempty"`
	AlbumTranslated  string `json:"albumTranslated,omitempty"`
	Linked           bool   `json:"linked"` // has a MusicBrainz or Discogs id
	HasArt           bool   `json:"hasArt"`
	Variants         bool   `json:"variantOfAnother,omitempty"` // a secondary copy in a variant group
}

func rowOf(r *store.Release) albumRow {
	return albumRow{ID: r.ID, Artist: r.AlbumArtist, Album: r.Album, Year: r.Year, Genre: r.Genre, Tracks: r.TrackCount,
		ArtistOriginal: r.AlbumArtistOriginal, ArtistTranslated: r.AlbumArtistTranslated,
		AlbumOriginal: r.AlbumOriginal, AlbumTranslated: r.AlbumTranslated,
		Minutes: int(r.TotalMs / 60000), Format: r.Codecs, Source: r.Source, Owner: r.Owner,
		Linked: r.MBID != "" || r.DiscogsID != "", HasArt: r.HasArt, Variants: r.GroupID != 0 && !r.GroupPrimary}
}

func (s *Server) mcpReleases(who account) ([]store.Release, error) {
	var rels []store.Release
	err := s.apiGet(who, "/api/releases?names=tagged", &rels) // (as the files have it, whatever the account prefers to see)
	return rels, err
}

func toolOverview(s *Server, who account, _ json.RawMessage) (any, error) {
	rels, err := s.mcpReleases(who)
	if err != nil {
		return nil, err
	}
	count := func(m map[string]int, k string) {
		if k == "" {
			k = "(none)"
		}
		m[k]++
	}
	bySource, byFormat, byDecade, byOwner, genres := map[string]int{}, map[string]int{}, map[string]int{}, map[string]int{}, map[string]int{}
	artists := map[string]bool{}
	var tracks int
	var ms, bytesTotal int64
	unlinked, noArt, secondary := 0, 0, 0
	for i := range rels {
		r := &rels[i]
		tracks += r.TrackCount
		ms += r.TotalMs
		bytesTotal += r.TotalBytes
		count(bySource, r.Source)
		count(byOwner, r.Owner)
		for _, c := range strings.Split(r.Codecs, ";") {
			if c = strings.TrimSpace(c); c != "" {
				byFormat[c]++
			}
		}
		if r.Year > 0 {
			byDecade[strconv.Itoa(r.Year/10*10)+"s"]++
		} else {
			byDecade["(no year)"]++
		}
		for _, g := range strings.Split(r.Genre, ";") {
			if g = strings.TrimSpace(g); g != "" {
				genres[g]++
			}
		}
		if !r.IsVarious && r.AlbumArtist != "" {
			artists[fold(r.AlbumArtist)] = true
		}
		if r.MBID == "" && r.DiscogsID == "" {
			unlinked++
		}
		if !r.HasArt {
			noArt++
		}
		if r.GroupID != 0 && !r.GroupPrimary {
			secondary++
		}
	}
	type kv struct {
		Name  string `json:"name"`
		Count int    `json:"albums"`
	}
	var top []kv
	for g, n := range genres {
		top = append(top, kv{g, n})
	}
	sort.Slice(top, func(i, j int) bool {
		return top[i].Count > top[j].Count || (top[i].Count == top[j].Count && top[i].Name < top[j].Name)
	})
	if len(top) > 25 {
		top = top[:25]
	}
	return map[string]any{
		"albums": len(rels), "tracks": tracks, "albumArtists": len(artists),
		"hours": ms / 3600000, "gigabytes": bytesTotal >> 30,
		"albumsBySource": bySource, "albumsByFormat": byFormat, "albumsByDecade": byDecade, "albumsByOwner": byOwner,
		"topGenres": top, "distinctGenres": len(genres),
		"withoutMusicBrainzOrDiscogsLink": unlinked, "withoutCoverArt": noArt, "secondaryCopiesInVariantGroups": secondary,
		"youAre": map[string]string{"account": who.name, "access": who.role},
	}, nil
}

func matchAll(hay string, words []string) bool {
	for _, w := range words {
		if !strings.Contains(hay, w) {
			return false
		}
	}
	return true
}

func toolSearch(s *Server, who account, args json.RawMessage) (any, error) {
	var in struct {
		Query string `json:"query"`
		Kind  string `json:"kind"`
		Limit int    `json:"limit"`
	}
	if json.Unmarshal(args, &in) != nil || strings.TrimSpace(in.Query) == "" {
		return nil, fmt.Errorf("query is required")
	}
	words := strings.Fields(fold(in.Query))
	limit := clampInt(in.Limit, 10, 1, 50)
	want := func(k string) bool { return in.Kind == "" || in.Kind == "any" || in.Kind == k }
	out := map[string]any{}
	rels, err := s.mcpReleases(who)
	if err != nil {
		return nil, err
	}
	if want("album") {
		rows, total := []albumRow{}, 0
		for i := range rels {
			r := &rels[i]
			if matchAll(fold(r.AlbumArtist+" "+r.Album+" "+strconv.Itoa(r.Year)+" "+r.Genre+" "+
				r.AlbumArtistOriginal+" "+r.AlbumArtistTranslated+" "+r.AlbumOriginal+" "+r.AlbumTranslated), words) {
				if total++; len(rows) < limit {
					rows = append(rows, rowOf(r))
				}
			}
		}
		out["albums"], out["albumsMatched"] = rows, total
	}
	if want("artist") {
		seen, total := map[string]int{}, 0
		names := []string{}
		for i := range rels {
			r := &rels[i]
			if r.IsVarious || r.AlbumArtist == "" || !matchAll(fold(r.AlbumArtist+" "+r.AlbumArtistOriginal+" "+r.AlbumArtistTranslated), words) {
				continue
			}
			if seen[r.AlbumArtist] == 0 {
				total++
				names = append(names, r.AlbumArtist)
			}
			seen[r.AlbumArtist]++
		}
		sort.Strings(names)
		type ar struct {
			Name   string `json:"name"`
			Albums int    `json:"albums"`
		}
		rows := []ar{}
		for _, n := range names {
			if len(rows) < limit {
				rows = append(rows, ar{n, seen[n]})
			}
		}
		out["artists"], out["artistsMatched"] = rows, total
	}
	if want("track") {
		var all []store.TrackRow
		if err := s.apiGet(who, "/api/tracks?names=tagged", &all); err != nil {
			return nil, err
		}
		type tr struct {
			ID      int64  `json:"id"`
			Title   string `json:"title"`
			Artist  string `json:"artist"`
			Album   string `json:"album"`
			AlbumID int64  `json:"albumId"`
			Seconds int    `json:"seconds"`
		}
		rows, total := []tr{}, 0
		for i := range all {
			t := &all[i]
			artist := t.Artist
			if artist == "" {
				artist = t.AlbumArtist
			}
			if matchAll(fold(t.Title+" "+artist+" "+t.Album+" "+t.TitleOriginal+" "+t.TitleTranslated+" "+t.ArtistOriginal+" "+t.ArtistTranslated), words) {
				if total++; len(rows) < limit {
					rows = append(rows, tr{t.ID, t.Title, artist, t.Album, t.ReleaseID, int(t.DurationMs / 1000)})
				}
			}
		}
		out["tracks"], out["tracksMatched"] = rows, total
	}
	return out, nil
}

func toolListAlbums(s *Server, who account, args json.RawMessage) (any, error) {
	var in struct {
		Artist, Genre, Source, Owner, Codec, Missing, Sort string
		YearFrom                                           int `json:"year_from"`
		YearTo                                             int `json:"year_to"`
		Limit, Offset                                      int
		Detail                                             bool
	}
	if err := json.Unmarshal(args, &in); err != nil {
		return nil, fmt.Errorf("bad arguments: %v", err)
	}
	rels, err := s.mcpReleases(who)
	if err != nil {
		return nil, err
	}
	var hit []*store.Release
	for i := range rels {
		r := &rels[i]
		switch {
		case in.Artist != "" && !strings.Contains(fold(r.AlbumArtist), fold(in.Artist)),
			in.Genre != "" && !strings.Contains(fold(r.Genre), fold(in.Genre)),
			in.Codec != "" && !strings.Contains(fold(r.Codecs), fold(in.Codec)),
			in.Source != "" && r.Source != in.Source,
			in.Owner != "" && r.Owner != in.Owner,
			in.YearFrom != 0 && r.Year < in.YearFrom,
			in.YearTo != 0 && (r.Year == 0 || r.Year > in.YearTo),
			in.Missing == "link" && (r.MBID != "" || r.DiscogsID != ""),
			in.Missing == "art" && r.HasArt,
			in.Missing == "year" && r.Year != 0,
			in.Missing == "genre" && r.Genre != "":
			continue
		}
		hit = append(hit, r)
	}
	byArtist := func(i, j int) bool {
		a, b := fold(hit[i].AlbumArtistSort+hit[i].AlbumArtist), fold(hit[j].AlbumArtistSort+hit[j].AlbumArtist)
		if a != b {
			return a < b
		}
		if hit[i].Year != hit[j].Year {
			return hit[i].Year < hit[j].Year
		}
		return fold(hit[i].Album) < fold(hit[j].Album)
	}
	switch in.Sort {
	case "album":
		sort.SliceStable(hit, func(i, j int) bool { return fold(hit[i].Album) < fold(hit[j].Album) })
	case "year":
		sort.SliceStable(hit, func(i, j int) bool { return hit[i].Year < hit[j].Year })
	case "year_desc":
		sort.SliceStable(hit, func(i, j int) bool { return hit[i].Year > hit[j].Year })
	case "longest":
		sort.SliceStable(hit, func(i, j int) bool { return hit[i].TotalMs > hit[j].TotalMs })
	case "largest":
		sort.SliceStable(hit, func(i, j int) bool { return hit[i].TotalBytes > hit[j].TotalBytes })
	case "random":
		rand.Shuffle(len(hit), func(i, j int) { hit[i], hit[j] = hit[j], hit[i] })
	default:
		sort.SliceStable(hit, byArtist)
	}
	limit, off := clampInt(in.Limit, 50, 1, 200), max(0, in.Offset)
	if in.Detail {
		folders := s.folders(who)
		rows := []albumDetail{}
		for i := off; i < len(hit) && len(rows) < limit; i++ {
			rows = append(rows, detailOf(hit[i], folders))
		}
		return map[string]any{"matched": len(hit), "offset": off, "albums": rows}, nil
	}
	rows := []albumRow{}
	for i := off; i < len(hit) && len(rows) < limit; i++ {
		rows = append(rows, rowOf(hit[i]))
	}
	return map[string]any{"matched": len(hit), "offset": off, "albums": rows}, nil
}

func toolGetAlbum(s *Server, who account, args json.RawMessage) (any, error) {
	var in struct {
		ID int64 `json:"id"`
	}
	if json.Unmarshal(args, &in) != nil || in.ID == 0 {
		return nil, fmt.Errorf("id is required")
	}
	var rel store.ReleaseWithTracks
	if err := s.apiGet(who, "/api/releases/"+strconv.FormatInt(in.ID, 10)+"?names=tagged", &rel); err != nil {
		return nil, err
	}
	type tr struct {
		ID               int64  `json:"id"`
		Disc             int    `json:"disc,omitempty"`
		No               int    `json:"no"`
		Label            string `json:"numberAsTagged,omitempty"` // "11a": a number with a suffix
		Title            string `json:"title"`
		Artist           string `json:"artist,omitempty"`
		TitleOriginal    string `json:"titleOriginal,omitempty"`
		TitleTranslated  string `json:"titleTranslated,omitempty"`
		ArtistOriginal   string `json:"artistOriginal,omitempty"`
		ArtistTranslated string `json:"artistTranslated,omitempty"`
		Seconds          int    `json:"seconds"`
		Format           string `json:"format"`
	}
	tracks := make([]tr, 0, len(rel.Tracks))
	for _, t := range rel.Tracks {
		f := t.Codec
		if t.SampleRate > 0 {
			f = fmt.Sprintf("%s %d-bit %.1f kHz", t.Codec, t.Bits, float64(t.SampleRate)/1000)
		}
		a := t.Artist
		if a == rel.AlbumArtist {
			a = ""
		}
		tracks = append(tracks, tr{t.ID, t.Disc, t.TrackNo, t.TrackLabel, t.Title, a,
			t.TitleOriginal, t.TitleTranslated, t.ArtistOriginal, t.ArtistTranslated, int(t.DurationMs / 1000), f})
	}
	return map[string]any{
		"album": detailOf(&rel.Release, s.folders(who)), "variousArtists": rel.IsVarious, "tracks": tracks,
	}, nil
}

// artistTags: an artist's strongest Last.fm tags, by name.
func topTags(tags map[string]float64, n int) []string {
	type tw struct {
		t string
		w float64
	}
	var l []tw
	for t, w := range tags {
		l = append(l, tw{t, w})
	}
	sort.Slice(l, func(i, j int) bool { return l[i].w > l[j].w || (l[i].w == l[j].w && l[i].t < l[j].t) })
	out := []string{}
	for i := 0; i < len(l) && i < n; i++ {
		out = append(out, l[i].t)
	}
	return out
}

func toolListArtists(s *Server, who account, args json.RawMessage) (any, error) {
	var in struct {
		Query, Tag, Sort string
		Limit, Offset    int
	}
	if err := json.Unmarshal(args, &in); err != nil {
		return nil, fmt.Errorf("bad arguments: %v", err)
	}
	rels, err := s.mcpReleases(who)
	if err != nil {
		return nil, err
	}
	tags, _ := s.st.MetaTags("artist")
	type ar struct {
		Name   string   `json:"name"`
		Albums int      `json:"albums"`
		Tracks int      `json:"tracks"`
		Tags   []string `json:"tags,omitempty"`
	}
	by := map[string]*ar{}
	for i := range rels {
		r := &rels[i]
		if r.IsVarious || r.AlbumArtist == "" {
			continue
		}
		a := by[r.AlbumArtist]
		if a == nil {
			a = &ar{Name: r.AlbumArtist}
			by[r.AlbumArtist] = a
		}
		a.Albums++
		a.Tracks += r.TrackCount
	}
	var list []*ar
	for _, a := range by {
		if in.Query != "" && !strings.Contains(fold(a.Name), fold(in.Query)) {
			continue
		}
		a.Tags = topTags(tags[normName(a.Name)], 4)
		if in.Tag != "" {
			found := false
			for t := range tags[normName(a.Name)] {
				found = found || strings.Contains(t, fold(in.Tag))
			}
			if !found {
				continue
			}
		}
		list = append(list, a)
	}
	sort.Slice(list, func(i, j int) bool {
		switch in.Sort {
		case "albums":
			if list[i].Albums != list[j].Albums {
				return list[i].Albums > list[j].Albums
			}
		case "tracks":
			if list[i].Tracks != list[j].Tracks {
				return list[i].Tracks > list[j].Tracks
			}
		}
		return fold(list[i].Name) < fold(list[j].Name)
	})
	limit, off := clampInt(in.Limit, 50, 1, 200), max(0, in.Offset)
	rows := []*ar{}
	for i := off; i < len(list) && len(rows) < limit; i++ {
		rows = append(rows, list[i])
	}
	return map[string]any{"matched": len(list), "offset": off, "artists": rows}, nil
}

func toolGetArtist(s *Server, who account, args json.RawMessage) (any, error) {
	var in struct {
		Name string `json:"name"`
	}
	if json.Unmarshal(args, &in) != nil || strings.TrimSpace(in.Name) == "" {
		return nil, fmt.Errorf("name is required")
	}
	ref := normName(in.Name)
	rels, err := s.mcpReleases(who)
	if err != nil {
		return nil, err
	}
	albums := []albumRow{}
	inLib := map[string]string{} // folded name -> name as filed
	for i := range rels {
		r := &rels[i]
		if r.AlbumArtist != "" && !r.IsVarious {
			inLib[normName(r.AlbumArtist)] = r.AlbumArtist
		}
		if normName(r.AlbumArtist) == ref {
			albums = append(albums, rowOf(r))
		}
	}
	sort.Slice(albums, func(i, j int) bool { return albums[i].Year < albums[j].Year })
	tags, _ := s.st.MetaTags("artist")
	sim, _ := s.st.MetaSimilar("artist", ref)
	type sa struct {
		Name  string  `json:"name"`
		Match float64 `json:"match"`
	}
	here, elsewhere := []sa{}, []sa{}
	for other, sc := range sim {
		if name, ok := inLib[other]; ok {
			here = append(here, sa{name, sc})
		} else {
			elsewhere = append(elsewhere, sa{other, sc})
		}
	}
	bySc := func(l []sa) []sa {
		sort.Slice(l, func(i, j int) bool {
			return l[i].Match > l[j].Match || (l[i].Match == l[j].Match && l[i].Name < l[j].Name)
		})
		if len(l) > 25 {
			l = l[:25]
		}
		return l
	}
	if len(albums) == 0 && len(sim) == 0 && len(tags[ref]) == 0 {
		return nil, fmt.Errorf("no artist called %q in the library (try search_library)", in.Name)
	}
	return map[string]any{
		"name": in.Name, "albums": albums, "lastfmTags": topTags(tags[ref], 8),
		"similarInLibrary": bySc(here), "similarNotInLibrary": bySc(elsewhere),
		"note": "similarNotInLibrary names are folded to lower case without punctuation, as Last.fm data is stored",
	}, nil
}

func toolRadio(s *Server, who account, args json.RawMessage) (any, error) {
	var in struct {
		TrackID int64 `json:"track_id"`
		Limit   int   `json:"limit"`
	}
	if json.Unmarshal(args, &in) != nil || in.TrackID == 0 {
		return nil, fmt.Errorf("track_id is required")
	}
	var st struct {
		Tracks []store.TrackRow `json:"tracks"`
	}
	if err := s.apiGet(who, "/api/radio?names=tagged&track="+strconv.FormatInt(in.TrackID, 10), &st); err != nil {
		return nil, err
	}
	type tr struct {
		ID      int64  `json:"id"`
		Title   string `json:"title"`
		Artist  string `json:"artist"`
		Album   string `json:"album"`
		AlbumID int64  `json:"albumId"`
		Year    int    `json:"year,omitempty"`
	}
	limit := clampInt(in.Limit, 25, 1, 50)
	rows := []tr{}
	for i := range st.Tracks {
		if len(rows) >= limit {
			break
		}
		t := &st.Tracks[i]
		rows = append(rows, tr{t.ID, t.Title, creditOf(t), t.Album, t.ReleaseID, t.Year})
	}
	return map[string]any{"seedTrackId": in.TrackID, "tracks": rows}, nil
}

func toolLookup(s *Server, who account, args json.RawMessage) (any, error) {
	var in struct {
		Source, Artist, Album, Barcode, Catno string
		Limit                                 int
	}
	if err := json.Unmarshal(args, &in); err != nil {
		return nil, fmt.Errorf("bad arguments: %v", err)
	}
	q := meta.Query{Album: in.Album, Artist: in.Artist, Barcode: in.Barcode, CatNo: in.Catno}
	if q == (meta.Query{}) {
		return nil, fmt.Errorf("give at least one of artist, album, barcode, catno")
	}
	var cands []meta.Candidate
	var err error
	src := "mb"
	if in.Source == "discogs" {
		src = "discogs"
		dc := s.discogs()
		if dc.Token == "" {
			return nil, fmt.Errorf("Discogs lookups need a Discogs token in the server's settings")
		}
		cands, err = dc.Search(q)
	} else {
		cands, err = meta.SearchMB(q)
	}
	if err != nil {
		return nil, err
	}
	if limit := clampInt(in.Limit, 10, 1, 25); len(cands) > limit {
		cands = cands[:limit]
	}
	for i := range cands {
		cands[i].Thumb = "" // an image URL is no use to a model
	}
	return map[string]any{"source": src, "results": cands,
		"detail": "GET /api/match/details?source=" + src + "&id=<result id> (via api_request) gives one release in full"}, nil
}

func toolAPIReference(s *Server, who account, args json.RawMessage) (any, error) {
	var in struct {
		Filter string `json:"filter"`
	}
	json.Unmarshal(args, &in)
	return s.apiReference(in.Filter), nil
}

// Routes whose reply is audio or an image: not something to pull into a tool result.
func mediaRoute(path string) bool {
	seg := strings.Split(strings.Trim(strings.TrimPrefix(path, "/api/"), "/"), "/")
	switch {
	case seg[0] == "stream", seg[0] == "art":
		return true
	case seg[0] == "share" && len(seg) > 2 && (seg[2] == "stream" || seg[2] == "art"):
		return true
	}
	return false
}

func toolAPIRequest(s *Server, who account, args json.RawMessage) (any, error) {
	var in struct {
		Method   string          `json:"method"`
		Path     string          `json:"path"`
		Body     json.RawMessage `json:"body"`
		MaxChars int             `json:"max_chars"`
	}
	if err := json.Unmarshal(args, &in); err != nil {
		return nil, fmt.Errorf("bad arguments: %v", err)
	}
	method := strings.ToUpper(strings.TrimSpace(in.Method))
	switch method {
	case "GET", "POST", "PUT", "PATCH", "DELETE":
	default:
		return nil, fmt.Errorf("method must be GET, POST, PUT, PATCH or DELETE")
	}
	u, err := url.Parse(in.Path)
	if err != nil || u.Host != "" || !strings.HasPrefix(u.Path, "/api/") {
		return nil, fmt.Errorf("path must begin with /api/")
	}
	if u.Path == "/api/login" {
		return nil, fmt.Errorf("signing in is not something a token does")
	}
	if strings.HasPrefix(u.Path, "/api/uploads/") && strings.HasSuffix(u.Path, "/file") {
		return nil, fmt.Errorf("file uploads are not available through this tool")
	}
	if method == "GET" && mediaRoute(u.Path) {
		return map[string]any{"note": "this route returns audio or an image, which is not fetched here; a person (or a player) can open it with a session",
			"path": u.RequestURI()}, nil
	}
	var body []byte
	if b := bytes.TrimSpace(in.Body); len(b) > 0 && string(b) != "null" {
		body = b
	}
	code, reply := s.apiCall(who, method, u.RequestURI(), body)
	text := string(bytes.TrimSpace(reply))
	limit := clampInt(in.MaxChars, 20000, 200, 200000)
	cut := false
	if len(text) > limit {
		// (cut on a character boundary)
		for limit > 0 && limit < len(text) && text[limit]&0xC0 == 0x80 {
			limit--
		}
		text, cut = text[:limit], true
	}
	out := fmt.Sprintf("HTTP %d\n%s", code, text)
	if cut {
		out += fmt.Sprintf("\n… cut at %d of %d characters. Ask for less (a narrower route or one of the specific tools), or raise max_chars.", limit, len(bytes.TrimSpace(reply)))
	}
	if code >= 400 {
		return nil, fmt.Errorf("%s", out)
	}
	return out, nil
}
