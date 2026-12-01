package api

import (
	"fmt"
	"net/http"
	"strconv"
	"strings"
	"sync"

	"polycarbonate/internal/meta"
)

// Audio CDs are read by the app, in the machine the drive is in: it extracts
// the disc, checks it, and sends the files up like any other upload. The
// server's one part in it is saying what the disc is.

// Lookups by table of contents, kept so that reopening the CD page doesn't
// ask MusicBrainz again.
var cdCache struct {
	mu      sync.Mutex
	matches map[string][]meta.DiscMatch
}

// cdLookup: GET /api/cd/lookup?toc=<first> <last> <lead-out> <offset>...
// (MusicBrainz's TOC form, sectors counted with the 150-sector pregap).
func (s *Server) cdLookup(w http.ResponseWriter, r *http.Request) {
	fields := strings.Fields(r.URL.Query().Get("toc"))
	if len(fields) < 4 || len(fields) > 102 {
		httpErr(w, 400, fmt.Errorf("toc: first track, last track, lead-out, then each track's offset"))
		return
	}
	nums := make([]int, len(fields))
	for i, f := range fields {
		v, err := strconv.Atoi(f)
		if err != nil || v < 0 {
			httpErr(w, 400, fmt.Errorf("toc: %q is not a number", f))
			return
		}
		nums[i] = v
	}
	n := nums[1] - nums[0] + 1
	if n < 1 || n != len(fields)-3 {
		httpErr(w, 400, fmt.Errorf("toc: %d offsets for tracks %d to %d", len(fields)-3, nums[0], nums[1]))
		return
	}
	toc := strings.Join(fields, " ")
	cdCache.mu.Lock()
	matches, ok := cdCache.matches[toc]
	cdCache.mu.Unlock()
	if !ok {
		var err error
		if matches, err = meta.DiscByTOC(toc, n); err != nil {
			httpErr(w, http.StatusBadGateway, err) // not cached: the next try asks again
			return
		}
		cdCache.mu.Lock()
		if cdCache.matches == nil || len(cdCache.matches) > 200 {
			cdCache.matches = map[string][]meta.DiscMatch{}
		}
		cdCache.matches[toc] = matches
		cdCache.mu.Unlock()
	}
	if matches == nil {
		matches = []meta.DiscMatch{}
	}
	writeJSON(w, map[string]any{"matches": matches})
}

// cdSearch: GET /api/cd/search?source=mb|discogs&album=&artist=&barcode=&catno=
// finds releases by name or code, for a disc the table of contents didn't
// identify (or identified as the wrong pressing). The full release, with its
// track titles, then comes from /api/match/details.
func (s *Server) cdSearch(w http.ResponseWriter, r *http.Request) {
	v := r.URL.Query()
	q := meta.Query{Album: v.Get("album"), Artist: v.Get("artist"), Barcode: v.Get("barcode"), CatNo: v.Get("catno")}
	if q.Album == "" && q.Artist == "" && q.Barcode == "" && q.CatNo == "" {
		httpErr(w, 400, fmt.Errorf("something to search for is needed: album, artist, barcode or catno"))
		return
	}
	var cands []meta.Candidate
	var err error
	if v.Get("source") == "discogs" {
		if s.st.Setting("discogs_token") == "" {
			httpErr(w, http.StatusConflict, fmt.Errorf("Discogs needs a token. An admin can add one in Settings."))
			return
		}
		cands, err = s.discogs().Search(q)
	} else {
		cands, err = meta.SearchMB(q)
	}
	if err != nil {
		httpErr(w, http.StatusBadGateway, err)
		return
	}
	if cands == nil {
		cands = []meta.Candidate{}
	}
	writeJSON(w, cands)
}
