package api

import (
	"encoding/json"
	"fmt"
	"log"
	"net/http"
	"net/url"
	"sort"
	"strings"
	"sync"
	"time"

	"polycarbonate/internal/meta"
	"polycarbonate/internal/store"
	"polycarbonate/internal/tags"
)

// Bulk matching: look every unmatched album up on MusicBrainz or Discogs,
// score the best candidate against what is on disk, and keep the result as a
// proposal for a person to review. Nothing is written to a file until a
// proposal is applied, and every write goes through the tag journal.
//
// Confidence comes from things that are hard to get right by accident: the
// same number of tracks, the same titles in the same order, the same lengths,
// and (for Bandcamp downloads) the source linking to the same Bandcamp page
// the files name in their COMMENT tag.

type amJob struct {
	mu      sync.Mutex
	running bool
	stop    bool
	source  string
	total   int
	done    int
	current string
	lastErr string
}

type amChange struct {
	Key  string `json:"key"`
	Cur  string `json:"cur"`
	New  string `json:"new"`
	Kind string `json:"kind"` // fill | change
}

type amSummary struct {
	Cand         *meta.Candidate `json:"cand,omitempty"`
	Reasons      []string        `json:"reasons"`      // what speaks for the match
	Flags        []string        `json:"flags"`        // what a person should look at
	Changes      []amChange      `json:"changes"`      // album-level tags that would be written
	TitleChanges [][2]string     `json:"titleChanges"` // track titles that differ: [current, proposed]
	LocalTracks  int             `json:"localTracks"`
	RemoteTracks int             `json:"remoteTracks"`
	Bandcamp     string          `json:"bandcamp,omitempty"` // the Bandcamp page the files name
}

func (s *Server) automatchRoutes() {
	s.route("GET /api/automatch", s.amList)
	s.route("POST /api/automatch/start", s.amStart)
	s.route("POST /api/automatch/stop", s.amStop)
	s.route("POST /api/automatch/apply", s.amApply)
	s.route("POST /api/automatch/reject", s.amReject)
}

// simText scores two names 0..1 after folding (case, punctuation, brackets).
func simText(a, b string) float64 {
	a, b = normName(a), normName(b)
	if a == "" || b == "" {
		return 0
	}
	if a == b {
		return 1
	}
	ra, rb := []rune(a), []rune(b)
	if len(ra) > 80 {
		ra = ra[:80]
	}
	if len(rb) > 80 {
		rb = rb[:80]
	}
	// Levenshtein distance, as a ratio of the longer name.
	prev := make([]int, len(rb)+1)
	for j := range prev {
		prev[j] = j
	}
	for i := 1; i <= len(ra); i++ {
		cur := make([]int, len(rb)+1)
		cur[0] = i
		for j := 1; j <= len(rb); j++ {
			cost := 1
			if ra[i-1] == rb[j-1] {
				cost = 0
			}
			cur[j] = min(prev[j]+1, cur[j-1]+1, prev[j-1]+cost)
		}
		prev = cur
	}
	longest := max(len(ra), len(rb))
	return 1 - float64(prev[len(rb)])/float64(longest)
}

// bandcampHost extracts "artist.bandcamp.com" from a COMMENT like
// "Visit https://artist.bandcamp.com".
func bandcampHost(tags [][2]string) string {
	for _, t := range tags {
		if !strings.EqualFold(t[0], "COMMENT") {
			continue
		}
		for _, w := range strings.Fields(t[1]) {
			if !strings.Contains(w, "bandcamp.com") {
				continue
			}
			if !strings.Contains(w, "://") {
				w = "https://" + w
			}
			if u, err := url.Parse(strings.TrimRight(w, ".,)")); err == nil && strings.HasSuffix(u.Hostname(), ".bandcamp.com") {
				return strings.ToLower(u.Hostname())
			}
		}
	}
	return ""
}

func tagFirst(tags [][2]string, key string) string {
	var vals []string
	for _, t := range tags {
		if strings.EqualFold(t[0], key) {
			vals = append(vals, t[1])
		}
	}
	if key == "GENRE" {
		return strings.Join(vals, "; ")
	}
	if len(vals) > 0 {
		return vals[0]
	}
	return ""
}

// The album-level tags a match can supply (the same set the one-album Match
// dialog offers).
// errStopped: the lookup was told to stop part-way through an album.
var errStopped = fmt.Errorf("stopped")

func (s *Server) amStopping() bool {
	s.am.mu.Lock()
	defer s.am.mu.Unlock()
	return s.am.running && s.am.stop // (only the bulk lookup can be stopped)
}

var amFields = []struct {
	key string
	get func(d *meta.Details) string
}{
	{"ALBUM", func(d *meta.Details) string { return d.Album }},
	{"ALBUMARTIST", func(d *meta.Details) string { return d.AlbumArtist }},
	{"ALBUMARTISTSORT", func(d *meta.Details) string { return d.AlbumArtistSort }},
	{"DATE", func(d *meta.Details) string { return d.Date }},
	{"ORIGINALDATE", func(d *meta.Details) string { return d.OriginalDate }},
	{"LABEL", func(d *meta.Details) string { return d.Label }},
	{"CATALOGNUMBER", func(d *meta.Details) string { return d.CatNo }},
	{"BARCODE", func(d *meta.Details) string { return d.Barcode }},
	{"MEDIA", func(d *meta.Details) string { return tagMedia(d.Media) }},
	{"RELEASECOUNTRY", func(d *meta.Details) string { return d.Country }},
	{"GENRE", func(d *meta.Details) string { return strings.Join(d.Genres, "; ") }},
}

// isDownload: the source calls this edition a download rather than a disc or tape.
func isDownload(media string) bool {
	m := strings.ToLower(media)
	return strings.Contains(m, "digital") || strings.Contains(m, "file") || m == "web"
}

// tagMedia puts a source's format name into the library's MEDIA vocabulary
// (docs/TAGS.md): CD, WEB, Vinyl, SACD, Cassette.
func tagMedia(media string) string {
	m := strings.ToLower(media)
	switch {
	case media == "":
		return ""
	case isDownload(media):
		return "WEB"
	case strings.Contains(m, "sacd"):
		return "SACD"
	case strings.Contains(m, "vinyl"):
		return "Vinyl"
	case strings.Contains(m, "cassette"):
		return "Cassette"
	}
	return media
}

func idKey(source string) string {
	if source == "discogs" {
		return "DISCOGS_RELEASE_ID"
	}
	return "MUSICBRAINZ_ALBUMID"
}

// scoreMatch compares one candidate's full details with the album on disk.
func scoreMatch(rel *store.ReleaseWithTracks, d *meta.Details, bcHost string, download bool) (score float64, tier string, sum amSummary) {
	sum.Reasons, sum.Flags, sum.Changes, sum.TitleChanges = []string{}, []string{}, []amChange{}, [][2]string{}
	sum.LocalTracks, sum.RemoteTracks = len(rel.Tracks), len(d.Tracks)
	album := simText(rel.Album, d.Album)
	artist := 1.0
	if !rel.IsVarious {
		artist = simText(rel.AlbumArtist, d.AlbumArtist)
	}
	sameCount := len(rel.Tracks) == len(d.Tracks) && len(rel.Tracks) > 0
	titles, durs, haveDur := 0.0, 0.0, 0
	if sameCount {
		okT, okD := 0, 0
		for i, t := range rel.Tracks {
			rt := d.Tracks[i]
			if simText(t.Title, rt.Title) >= 0.86 {
				okT++
			}
			if t.Title != rt.Title {
				sum.TitleChanges = append(sum.TitleChanges, [2]string{t.Title, rt.Title})
			}
			if rt.DurationMs > 0 && t.DurationMs > 0 {
				haveDur++
				if diff := t.DurationMs - rt.DurationMs; diff > -3500 && diff < 3500 {
					okD++
				}
			}
		}
		titles = float64(okT) / float64(len(rel.Tracks))
		if haveDur > 0 {
			durs = float64(okD) / float64(haveDur)
		}
	}
	urlOK := false
	if bcHost != "" {
		for _, l := range d.Links {
			if strings.Contains(strings.ToLower(l), bcHost) {
				urlOK = true
			}
		}
	}
	// Weighted: titles and lengths carry it; names alone are weak evidence.
	if haveDur > 0 {
		score = 0.22*album + 0.13*artist + 0.35*titles + 0.30*durs
	} else {
		score = 0.30*album + 0.18*artist + 0.52*titles
	}
	if urlOK {
		score = score + (1-score)*0.6
	}

	if album >= 0.99 {
		sum.Reasons = append(sum.Reasons, "album title matches")
	} else if album < 0.8 {
		sum.Flags = append(sum.Flags, fmt.Sprintf("album title differs (%q)", d.Album))
	}
	if !rel.IsVarious && artist < 0.8 {
		sum.Flags = append(sum.Flags, fmt.Sprintf("artist differs (%q)", d.AlbumArtist))
	}
	if sameCount {
		n := len(rel.Tracks)
		sum.Reasons = append(sum.Reasons, fmt.Sprintf("%d of %d track titles match", int(titles*float64(n)+0.5), n))
		if haveDur > 0 {
			sum.Reasons = append(sum.Reasons, fmt.Sprintf("%d of %d track lengths match", int(durs*float64(haveDur)+0.5), haveDur))
			if durs < 0.9 {
				sum.Flags = append(sum.Flags, "some track lengths differ (another edition?)")
			}
		} else {
			sum.Flags = append(sum.Flags, "the source lists no track lengths to compare")
		}
		if titles < 0.9 {
			sum.Flags = append(sum.Flags, "some track titles differ")
		}
	} else {
		sum.Flags = append(sum.Flags, fmt.Sprintf("track count differs (%d here, %d there)", len(rel.Tracks), len(d.Tracks)))
	}
	if urlOK {
		sum.Reasons = append(sum.Reasons, "links to the same Bandcamp page")
	}

	// The right album but another edition: its label, catalogue number, barcode
	// and medium would be wrong for these files.
	wrongEdition := download && d.Media != "" && !isDownload(d.Media) && !urlOK
	if wrongEdition {
		sum.Flags = append(sum.Flags, fmt.Sprintf("this is the %s edition; these files are a download", d.Media))
	}
	switch {
	case wrongEdition && score >= 0.5:
		tier = "review"
	case sameCount && album >= 0.9 && artist >= 0.85 && titles >= 0.9 && (durs >= 0.9 || (haveDur == 0 && urlOK)):
		tier = "high"
	case score >= 0.5:
		tier = "review"
	default:
		tier = "none"
	}
	return
}

// amLookup finds the best candidate for one album and stores the proposal.
func (s *Server) amLookup(rel *store.ReleaseWithTracks, source string) error {
	best, err := s.amFind(rel, source, "", s.amStopping)
	if err != nil {
		return err
	}
	return s.st.SaveProposal(best)
}

// amFind looks one album up and returns the proposal without storing it. With
// forceID it skips the search and scores exactly that release (a candidate a
// person picked by hand).
//
// stop, when given, is asked between requests whether to give up (the bulk
// lookup's Stop button). Uploads pass nil: stopping the bulk lookup must not
// touch them.
func (s *Server) amFind(rel *store.ReleaseWithTracks, source, forceID string, stop func() bool) (store.MatchProposal, error) {
	none := store.MatchProposal{}
	stopped := func() bool { return stop != nil && stop() }
	var localTags [][2]string
	if len(rel.Tracks) > 0 && tags.Supported(rel.Tracks[0].Path) {
		localTags, _ = tags.Read(rel.Tracks[0].Path)
	}
	bc := bandcampHost(localTags)
	isBandcamp := bc != "" || rel.Source == "bandcamp"
	q := meta.Query{Album: rel.Album}
	if !rel.IsVarious {
		q.Artist = rel.AlbumArtist
	}
	if stopped() {
		return none, errStopped
	}
	var cands []meta.Candidate
	var err error
	switch {
	case forceID != "":
		cands = []meta.Candidate{{Source: source, ID: forceID, Title: rel.Album, Artist: rel.AlbumArtist, Tracks: len(rel.Tracks)}}
	case source == "discogs":
		cands, err = s.discogs().Search(q)
	case !rel.IsVarious && rel.AlbumArtist != "" && s.mbArtistCached(normName(rel.AlbumArtist), rel.Album):
		// this artist's releases are in hand and include something like this album
	default:
		cands, err = meta.SearchMB(q)
	}
	if err != nil {
		return none, err
	}
	// MusicBrainz, one named artist: fetch that artist's whole discography once
	// (a handful of requests) and score against it. Every further album by the
	// same artist is then matched without touching the network at all.
	var known []*meta.Details // full records already in hand, by id
	if source == "mb" && forceID == "" && !rel.IsVarious && rel.AlbumArtist != "" {
		aid := ""
		for _, c := range cands {
			if c.ArtistID != "" && simText(rel.AlbumArtist, c.Artist) >= 0.85 {
				aid = c.ArtistID
				break
			}
		}
		var fromList []meta.Candidate
		for _, d := range s.mbArtistReleases(normName(rel.AlbumArtist), aid) {
			if simText(rel.Album, d.Album) >= 0.6 {
				known = append(known, d)
				fromList = append(fromList, meta.Candidate{Source: "mb", ID: d.ID, Title: d.Album, Artist: d.AlbumArtist, Date: d.Date,
					Label: d.Label, Format: d.Media, Tracks: len(d.Tracks), URL: d.URL, Country: d.Country, CatNo: d.CatNo, Barcode: d.Barcode})
			}
		}
		if len(fromList) > 0 {
			cands = fromList // (otherwise keep the search's own results and look those up one by one)
		}
	}
	knownByID := map[string]*meta.Details{}
	for _, d := range known {
		knownByID[d.ID] = d
	}
	// Cheap pre-ranking from the search rows, to choose which few to fetch in full.
	type ranked struct {
		c meta.Candidate
		p float64
	}
	var rs []ranked
	for _, c := range cands {
		p := 0.5*simText(rel.Album, c.Title) + 0.25*simText(rel.AlbumArtist, c.Artist)
		if c.Tracks == len(rel.Tracks) {
			p += 0.2
		}
		f := strings.ToLower(c.Format)
		if isBandcamp && (strings.Contains(f, "digital") || strings.Contains(f, "file")) {
			p += 0.08
		}
		if forceID != "" || simText(rel.Album, c.Title) >= 0.6 {
			rs = append(rs, ranked{c, p})
		}
	}
	sort.SliceStable(rs, func(i, j int) bool { return rs[i].p > rs[j].p })
	if len(known) == 0 && len(rs) > 3 {
		rs = rs[:3] // each of these costs a request; records already in hand are all scored
	}
	best := store.MatchProposal{Dir: rel.Dir, Source: source, Tier: "none", Status: "pending"}
	bestSum := amSummary{Reasons: []string{}, Flags: []string{"nothing close was found"}, Changes: []amChange{}, TitleChanges: [][2]string{}, LocalTracks: len(rel.Tracks)}
	if len(cands) > 0 && len(rs) == 0 {
		bestSum.Flags = []string{"search results did not resemble this album"}
	}
	var bestDet *meta.Details
	tierRank := map[string]int{"none": 0, "review": 1, "high": 2}
	for _, r := range rs {
		if stopped() {
			return none, errStopped
		}
		var d *meta.Details
		if kd := knownByID[r.c.ID]; kd != nil {
			d = kd
		} else if source == "discogs" {
			d, err = s.discogs().Details(r.c.ID, false)
		} else {
			d, err = meta.DetailsMB(r.c.ID)
		}
		if err != nil {
			return none, err
		}
		sc, tier, sum := scoreMatch(rel, d, bc, isBandcamp)
		if bestDet == nil || tierRank[tier] > tierRank[best.Tier] || (tier == best.Tier && sc > best.Score) {
			c := r.c
			if forceID != "" { // the search row is a stand-in: describe it from the release itself
				c = meta.Candidate{Source: source, ID: d.ID, Title: d.Album, Artist: d.AlbumArtist, Date: d.Date, Label: d.Label, Format: d.Media, Tracks: len(d.Tracks), URL: d.URL, Country: d.Country, CatNo: d.CatNo}
			}
			sum.Cand = &c
			best.CandID, best.Score, best.Tier = d.ID, sc, tier
			bestSum, bestDet = sum, d
		}
		if tier == "high" && len(known) == 0 {
			break // good enough; spare the source further requests
		}
	}
	if bestDet != nil {
		for _, f := range amFields {
			nv := strings.TrimSpace(f.get(bestDet))
			if nv == "" {
				continue
			}
			cur := tagFirst(localTags, f.key)
			switch {
			case cur == "":
				bestSum.Changes = append(bestSum.Changes, amChange{f.key, "", nv, "fill"})
			case cur != nv:
				bestSum.Changes = append(bestSum.Changes, amChange{f.key, cur, nv, "change"})
			}
		}
		db, _ := json.Marshal(bestDet)
		best.Details = string(db)
	}
	if bc != "" {
		bestSum.Bandcamp = bc
	}
	sb, _ := json.Marshal(bestSum)
	best.Summary = string(sb)
	return best, nil
}

// amRun looks albums up. owner > 0 limits it to that account's albums (a
// library account matching its own); 0 means the whole library (an admin).
// dry looks albums up without storing anything (for timing the lookup).
func (s *Server) amRun(source string, redo bool, limit int, owner int64, dry bool) {
	j := &s.am
	defer func() {
		j.mu.Lock()
		j.running, j.current = false, ""
		j.mu.Unlock()
	}()
	rels, err := s.st.ListReleases()
	if err != nil {
		j.mu.Lock()
		j.lastErr = err.Error()
		j.mu.Unlock()
		return
	}
	have := map[string]bool{}
	if !redo {
		ps, _ := s.st.Proposals(source)
		for _, p := range ps {
			have[p.Dir] = true
		}
	}
	var todo []store.Release
	for _, r := range rels {
		linked := r.MBID != ""
		if source == "discogs" {
			linked = r.DiscogsID != ""
		}
		if dry {
			linked, have[r.Dir] = false, false
		}
		if !linked && !have[r.Dir] && (owner == 0 || s.st.OwnerID(r.Dir) == owner) {
			todo = append(todo, r)
		}
	}
	if limit > 0 && len(todo) > limit {
		todo = todo[:limit] // a trial run
	}
	j.mu.Lock()
	j.total, j.done = len(todo), 0
	j.mu.Unlock()
	for _, r := range todo {
		j.mu.Lock()
		if j.stop {
			j.mu.Unlock()
			return
		}
		j.current = r.Album
		j.mu.Unlock()
		full, err := s.st.GetRelease(r.ID)
		if err == nil {
			full.Dir = r.Dir
			// The sources answer "busy" now and then: wait and try again.
			for attempt := 0; ; attempt++ {
				if dry {
					_, err = s.amFind(full, source, "", s.amStopping)
				} else {
					err = s.amLookup(full, source)
				}
				if err == nil || attempt >= 3 || !(strings.Contains(err.Error(), "503") || strings.Contains(err.Error(), "429")) {
					break
				}
				// wait before trying again, but give up the wait at once if stopped
				for w := 0; w < 4*(attempt+1)*4 && !s.amStopping(); w++ {
					time.Sleep(250 * time.Millisecond)
				}
			}
		}
		if err == errStopped {
			return // the album it was on stays un-looked-up and is picked up next time
		}
		j.mu.Lock()
		if err != nil {
			j.lastErr = fmt.Sprintf("%s: %v", r.Album, err)
			log.Printf("automatch: %s", j.lastErr)
		}
		j.done++
		j.mu.Unlock()
	}
}

func amSource(v string) string {
	if v == "discogs" {
		return "discogs"
	}
	return "mb"
}

// amStart: {"source": "mb"|"discogs", "redo": false}. Looks up every album
// that has no ID from that source and no proposal yet (redo: all unlinked).
func (s *Server) amStart(w http.ResponseWriter, r *http.Request) {
	var in struct {
		Source string `json:"source"`
		Redo   bool   `json:"redo"`
		Limit  int    `json:"limit"` // look up only this many (a trial run)
		Dry    bool   `json:"dry"`   // look up but store nothing
	}
	readBody(r, &in)
	src := amSource(in.Source)
	if src == "discogs" && s.st.Setting("discogs_token") == "" {
		httpErr(w, http.StatusConflict, fmt.Errorf("Discogs needs a token. An admin can add one in Settings."))
		return
	}
	j := &s.am
	j.mu.Lock()
	if j.running {
		j.mu.Unlock()
		httpErr(w, http.StatusConflict, fmt.Errorf("a lookup is already running"))
		return
	}
	j.running, j.stop, j.source, j.lastErr, j.total, j.done = true, false, src, "", 0, 0
	j.mu.Unlock()
	var owner int64
	if caller(r).role != RoleAdmin {
		owner = caller(r).id
	}
	go s.amRun(src, in.Redo, in.Limit, owner, in.Dry)
	writeJSON(w, map[string]any{"ok": true})
}

func (s *Server) amStop(w http.ResponseWriter, r *http.Request) {
	s.am.mu.Lock()
	s.am.stop = true
	s.am.mu.Unlock()
	writeJSON(w, map[string]any{"ok": true})
}

// amList: GET /api/automatch?source=mb returns the job state and every
// proposal for albums still in the library.
func (s *Server) amList(w http.ResponseWriter, r *http.Request) {
	src := amSource(r.URL.Query().Get("source"))
	rels, err := s.st.ListReleases()
	if err != nil {
		httpErr(w, 500, err)
		return
	}
	byDir := make(map[string]*store.Release, len(rels))
	unlinked, mine := 0, 0
	admin := caller(r).role == RoleAdmin
	for i := range rels {
		if !admin && s.st.OwnerID(rels[i].Dir) != caller(r).id {
			continue // a library account sees and matches only its own albums
		}
		mine++
		byDir[rels[i].Dir] = &rels[i]
		if (src == "mb" && rels[i].MBID == "") || (src == "discogs" && rels[i].DiscogsID == "") {
			unlinked++
		}
	}
	ps, err := s.st.Proposals(src)
	if err != nil {
		httpErr(w, 500, err)
		return
	}
	type item struct {
		Release *store.Release  `json:"release"`
		Score   float64         `json:"score"`
		Tier    string          `json:"tier"`
		Status  string          `json:"status"`
		Summary json.RawMessage `json:"summary"`
	}
	items := []item{}
	for _, p := range ps {
		rel := byDir[p.Dir]
		if rel == nil {
			continue
		}
		// Applied and then reverted from the album's History: it is open again.
		if p.Status == "applied" && ((src == "mb" && rel.MBID == "") || (src == "discogs" && rel.DiscogsID == "")) {
			p.Status = "pending"
			s.st.SetProposalStatus(p.Dir, src, "pending")
		}
		items = append(items, item{rel, p.Score, p.Tier, p.Status, json.RawMessage(p.Summary)})
	}
	sort.Slice(items, func(a, b int) bool {
		if items[a].Score != items[b].Score {
			return items[a].Score > items[b].Score
		}
		return items[a].Release.Album < items[b].Release.Album
	})
	j := &s.am
	j.mu.Lock()
	job := map[string]any{"running": j.running, "stopping": j.running && j.stop, "source": j.source, "total": j.total, "done": j.done, "current": j.current, "error": j.lastErr}
	j.mu.Unlock()
	writeJSON(w, map[string]any{"job": job, "items": items, "unlinked": unlinked, "albums": mine,
		"discogsReady": s.st.Setting("discogs_token") != ""})
}

type amSelection struct {
	Source   string  `json:"source"`
	Releases []int64 `json:"releases"`
	// What to write when applying. The source's ID is always written.
	Fill      bool `json:"fill"`      // tags the files don't have yet
	Overwrite bool `json:"overwrite"` // tags that differ
	Titles    bool `json:"titles"`    // track titles (only when the track count matches)
}

func (s *Server) amApply(w http.ResponseWriter, r *http.Request) {
	var in amSelection
	if readBody(r, &in) != nil || len(in.Releases) == 0 {
		httpErr(w, 400, fmt.Errorf("nothing selected"))
		return
	}
	src := amSource(in.Source)
	applied, skipped := 0, []string{}
	for _, id := range in.Releases {
		rel, err := s.st.GetRelease(id)
		if err != nil {
			continue
		}
		dir, _ := s.st.ReleaseDir(id)
		if !s.mayEditDir(r, dir) {
			continue
		}
		p, err := s.st.Proposal(dir, src)
		if err != nil || p.Details == "" || p.Status == "applied" {
			continue
		}
		var d meta.Details
		if json.Unmarshal([]byte(p.Details), &d) != nil {
			continue
		}
		wrote := false
		for i, t := range rel.Tracks {
			if !tags.Supported(t.Path) {
				continue
			}
			cur, _ := tags.Read(t.Path)
			set := map[string][]string{idKey(src): {d.ID}}
			for _, f := range amFields {
				nv := strings.TrimSpace(f.get(&d))
				if nv == "" {
					continue
				}
				have := tagFirst(cur, f.key)
				if (have == "" && in.Fill) || (have != "" && have != nv && in.Overwrite) {
					if f.key == "GENRE" {
						set[f.key] = d.Genres
					} else {
						set[f.key] = []string{nv}
					}
				}
			}
			if in.Titles && len(d.Tracks) == len(rel.Tracks) && d.Tracks[i].Title != "" && d.Tracks[i].Title != t.Title {
				set["TITLE"] = []string{d.Tracks[i].Title}
			}
			if err := s.editWithJournal(t.Path, set, nil); err != nil {
				log.Printf("automatch apply %s: %v", t.Path, err)
				continue
			}
			wrote = true
		}
		if !wrote {
			skipped = append(skipped, rel.Album) // no files that tags can be written to
			continue
		}
		s.st.SetProposalStatus(dir, src, "applied")
		if _, err := s.sc.RescanDir(dir); err != nil {
			log.Printf("automatch rescan %s: %v", dir, err)
		}
		applied++
	}
	writeJSON(w, map[string]any{"applied": applied, "skipped": skipped})
}

// amReject: {"source", "releases", "undo": false} marks proposals as not
// wanted (or puts them back in the queue).
func (s *Server) amReject(w http.ResponseWriter, r *http.Request) {
	var in struct {
		amSelection
		Undo bool `json:"undo"`
	}
	if readBody(r, &in) != nil {
		httpErr(w, 400, fmt.Errorf("bad request"))
		return
	}
	src := amSource(in.Source)
	status := "rejected"
	if in.Undo {
		status = "pending"
	}
	n := 0
	for _, id := range in.Releases {
		if dir, err := s.st.ReleaseDir(id); err == nil && s.mayEditDir(r, dir) {
			if p, err := s.st.Proposal(dir, src); err == nil && p.Status != "applied" {
				s.st.SetProposalStatus(dir, src, status)
				n++
			}
		}
	}
	writeJSON(w, map[string]any{"changed": n})
}

// --- MusicBrainz discographies, fetched once per artist ---

type mbArtistEntry struct {
	mu   sync.Mutex // held while fetching, so one artist is fetched once however many albums ask
	at   time.Time
	list []*meta.Details
}

const mbArtistTTL = 12 * time.Hour

func (s *Server) mbArtistEntry(key string) *mbArtistEntry {
	s.mbArtistMu.Lock()
	defer s.mbArtistMu.Unlock()
	if s.mbArtists == nil {
		s.mbArtists = map[string]*mbArtistEntry{}
	}
	e := s.mbArtists[key]
	if e == nil {
		e = &mbArtistEntry{}
		s.mbArtists[key] = e
	}
	return e
}

// mbArtistCached reports whether the artist's releases are already in hand and
// contain something resembling this album (in which case no search is needed).
func (s *Server) mbArtistCached(key, album string) bool {
	e := s.mbArtistEntry(key)
	e.mu.Lock()
	defer e.mu.Unlock()
	if e.list == nil || time.Since(e.at) > mbArtistTTL {
		return false
	}
	for _, d := range e.list {
		if simText(album, d.Album) >= 0.6 {
			return true
		}
	}
	return false
}

// mbArtistReleases returns the artist's releases, fetching them (once) if an
// artist id is known. Very prolific artists are capped; a partial list is still
// used, and albums it does not contain fall back to the one-at-a-time lookup.
func (s *Server) mbArtistReleases(key, artistID string) []*meta.Details {
	e := s.mbArtistEntry(key)
	e.mu.Lock()
	defer e.mu.Unlock()
	if e.list != nil && time.Since(e.at) < mbArtistTTL {
		return e.list
	}
	if artistID == "" {
		return nil
	}
	list, _, err := meta.ArtistReleasesMB(artistID, 8)
	if err != nil && len(list) == 0 {
		return nil
	}
	if list == nil {
		list = []*meta.Details{}
	}
	e.list, e.at = list, time.Now()
	return list
}
