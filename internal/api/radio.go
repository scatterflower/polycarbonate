package api

import (
	"fmt"
	"log"
	"math"
	"math/rand"
	"net/http"
	"sort"
	"strconv"
	"strings"
	"sync"
	"time"
	"unicode"

	"polycarbonate/internal/meta"
	"polycarbonate/internal/store"
)

// Song radio, and the Last.fm plumbing behind it.
//
// Radio is built from data that never reaches the UI: for every artist in the
// library, Last.fm's tags and similar-artist list (gathered slowly in the
// background); and, for the track a station starts from, Last.fm's list of
// tracks its listeners also play. Scrobbling shares the same API key.

const (
	metaMaxAge   = 120 * 24 * time.Hour // refresh artist data after this long
	metaRetryAge = 14 * 24 * time.Hour  // try again for artists Last.fm didn't know
	radioLength  = 50
)

func (s *Server) lastfm() meta.LastFM {
	return meta.LastFM{Key: s.st.Setting("lastfm_key"), Secret: s.st.Setting("lastfm_secret")}
}

func (s *Server) radioRoutes() {
	s.route("GET /api/radio", s.radio)
	s.route("GET /api/me/lastfm", s.lastfmStatus)
	s.route("POST /api/me/lastfm/connect", s.lastfmConnect)
	s.route("POST /api/me/lastfm/finish", s.lastfmFinish)
	s.route("DELETE /api/me/lastfm", s.lastfmDisconnect)
	s.route("POST /api/me/scrobble", s.scrobble)
	s.enrichKick = make(chan struct{}, 1)
	go s.enrichLoop()
}

// normName folds a name for matching: lower case, no punctuation, no
// bracketed suffixes ("(Remastered)", "[feat. X]"), "&" as "and".
func normName(v string) string {
	v = strings.ToLower(v)
	for _, pair := range [][2]rune{{'(', ')'}, {'[', ']'}} {
		for {
			i := strings.IndexRune(v, pair[0])
			if i <= 0 {
				break
			}
			j := strings.IndexRune(v[i:], pair[1])
			if j < 0 {
				v = v[:i]
				break
			}
			v = v[:i] + v[i+j+1:]
		}
	}
	if i := strings.Index(v, " feat. "); i > 0 {
		v = v[:i]
	}
	if i := strings.Index(v, " ft. "); i > 0 {
		v = v[:i]
	}
	v = strings.ReplaceAll(v, "&", " and ")
	var b strings.Builder
	space := false
	for _, r := range v {
		if unicode.IsLetter(r) || unicode.IsDigit(r) {
			if space && b.Len() > 0 {
				b.WriteByte(' ')
			}
			space = false
			b.WriteRune(r)
		} else {
			space = true
		}
	}
	out := b.String()
	return strings.TrimPrefix(out, "the ")
}

// --- background gathering of artist data ---

func (s *Server) kickEnrich() {
	select {
	case s.enrichKick <- struct{}{}:
	default:
	}
}

func (s *Server) enrichLoop() {
	time.Sleep(20 * time.Second) // let startup settle
	for {
		if n, err := s.enrichArtists(); err != nil {
			log.Printf("metadata: %v", err)
		} else if n > 0 {
			log.Printf("metadata: fetched Last.fm data for %d artists", n)
		}
		select {
		case <-s.enrichKick:
		case <-time.After(6 * time.Hour):
		}
	}
}

// fetchArtist looks one artist up and stores the result (including "unknown").
func (s *Server) fetchArtist(lf meta.LastFM, name string) error {
	ref := normName(name)
	if ref == "" {
		return nil
	}
	tags, err := lf.ArtistTopTags(name)
	if err != nil && !meta.LastFMNotFound(err) {
		return err
	}
	notFound := err != nil
	var sim []meta.WeightedName
	if !notFound {
		if sim, err = lf.ArtistSimilar(name); err != nil && !meta.LastFMNotFound(err) {
			return err
		}
	}
	st := make([]store.Scored, 0, len(tags))
	for _, t := range tags {
		st = append(st, store.Scored{Name: t.Name, Score: t.Weight})
	}
	ss := make([]store.Scored, 0, len(sim))
	for _, a := range sim {
		if n := normName(a.Name); n != "" && n != ref {
			ss = append(ss, store.Scored{Name: n, Score: a.Weight})
		}
	}
	return s.st.SetMeta("artist", ref, st, ss, !notFound && (len(st) > 0 || len(ss) > 0))
}

func (s *Server) enrichArtists() (int, error) {
	lf := s.lastfm()
	if lf.Key == "" {
		return 0, nil
	}
	artists, err := s.st.LibraryArtists()
	if err != nil {
		return 0, err
	}
	seen, err := s.st.MetaFetchedAll("artist")
	if err != nil {
		return 0, err
	}
	now := time.Now()
	done := map[string]bool{}
	n := 0
	for _, a := range artists {
		ref := normName(a)
		if ref == "" || done[ref] {
			continue
		}
		done[ref] = true
		if at, ok := seen[ref]; ok && now.Sub(time.Unix(at, 0)) < metaRetryAge {
			continue
		}
		if err := s.fetchArtist(lf, a); err != nil {
			return n, err // key problem or network: stop, try again later
		}
		n++
	}
	return n, nil
}

// --- radio ---

func cosine(a, b map[string]float64) float64 {
	if len(a) == 0 || len(b) == 0 {
		return 0
	}
	var dot, na, nb float64
	for k, v := range a {
		na += v * v
		if w, ok := b[k]; ok {
			dot += v * w
		}
	}
	for _, v := range b {
		nb += v * v
	}
	if na == 0 || nb == 0 {
		return 0
	}
	return dot / math.Sqrt(na*nb)
}

var radioMu sync.Mutex // one station is built at a time (it can call out to Last.fm)

// radioData is everything a station is built from.
type radioData struct {
	tags      map[string]map[string]float64 // artist -> Last.fm tag -> weight
	similar   map[string]map[string]float64 // artist -> artists Last.fm lists beside it -> match
	simTracks map[string]float64            // "artist\ttitle" that the seed's listeners also play -> match
	alias     map[string]string             // an artist's other name (folded as normName does) -> the name it is filed under
}

// ref is the key an artist is known by: its normalised name, or the name it
// is filed under when the library knows this one as another form of it.
func (d radioData) ref(name string) string {
	n := normName(name)
	if to, ok := d.alias[n]; ok {
		return to
	}
	return n
}

// creditOf is the artist a track is filed under for radio: the first name of
// a joint credit ("Gorillaz;Lou Reed" is a Gorillaz track), else the album's.
func creditOf(t *store.TrackRow) string {
	a := t.Artist
	if a == "" {
		a = t.AlbumArtist
	}
	if i := strings.IndexByte(a, ';'); i > 0 {
		a = a[:i]
	}
	return strings.TrimSpace(a)
}

// Tags that say nothing about how an artist sounds.
var radioStopTags = map[string]bool{
	"seen live": true, "favorites": true, "favourites": true, "albums i own": true, "all": true,
	"american": true, "british": true, "english": true, "japanese": true, "german": true, "french": true,
	"swedish": true, "canadian": true, "uk": true, "usa": true,
	"female vocalists": true, "male vocalists": true,
}

// tagVectors reweights every artist's tags by how telling each tag is in this
// library: one that half the artists carry ("electronic", "rock") counts for
// little, one that a handful share ("doom metal", "footwork") for a lot.
func tagVectors(tags map[string]map[string]float64) map[string]map[string]float64 {
	df := map[string]int{}
	for _, v := range tags {
		for t := range v {
			df[t]++
		}
	}
	n := float64(len(tags))
	out := make(map[string]map[string]float64, len(tags))
	for ref, v := range tags {
		m := make(map[string]float64, len(v))
		for t, w := range v {
			if !radioStopTags[t] {
				m[t] = w * math.Log(1+n/float64(df[t]))
			}
		}
		out[ref] = m
	}
	return out
}

// withSelf is an artist's similar list with the artist itself added, so two
// artists that list each other also count as sharing neighbours.
func withSelf(ref string, sim map[string]float64) map[string]float64 {
	m := make(map[string]float64, len(sim)+1)
	for k, v := range sim {
		m[k] = v
	}
	m[ref] = 1
	return m
}

const (
	radioFloor      = 0.3  // an artist has to be at least this close to be played
	radioThinFloor  = 0.12 // ...unless the neighbourhood is very small
	radioThinCount  = 6
	radioMaxArtists = 30
)

// nearArtists scores the library's artists against the seed's and keeps the
// ones that are really beside it. Three signals, in order of trust:
//
//   - Last.fm lists one as similar to the other (either way round);
//   - the two share neighbours: their similar lists overlap, even though
//     neither names the other;
//   - their tags agree, which only counts when it is a strong agreement, since
//     most tags are broad and a loose match on "rock" or "electronic" is how a
//     station ends up all over the place.
func nearArtists(seedRef string, artists map[string]bool, d radioData) map[string]float64 {
	tagv := tagVectors(d.tags)
	seedSim, seedTags := d.similar[seedRef], tagv[seedRef]
	seedNeigh := withSelf(seedRef, seedSim)
	type near struct {
		ref   string
		score float64
	}
	var list []near
	for a := range artists {
		if a == "" || a == seedRef {
			continue
		}
		direct := math.Max(seedSim[a], d.similar[a][seedRef])
		shared := 0.0
		if len(d.similar[a]) > 0 {
			shared = cosine(seedNeigh, withSelf(a, d.similar[a]))
		}
		tag := cosine(seedTags, tagv[a])
		if direct <= 0 && shared < 0.06 && tag < 0.6 {
			continue
		}
		sc := 2.0*direct + 1.5*shared
		if tag >= 0.35 {
			sc += 0.6 * tag
		}
		if sc > 0 {
			list = append(list, near{a, sc})
		}
	}
	sort.Slice(list, func(i, j int) bool {
		if list[i].score != list[j].score {
			return list[i].score > list[j].score
		}
		return list[i].ref < list[j].ref
	})
	out := map[string]float64{}
	for i, n := range list {
		if i >= radioMaxArtists || (n.score < radioFloor && (i >= radioThinCount || n.score < radioThinFloor)) {
			break
		}
		out[n.ref] = n.score
	}
	return out
}

// buildStation picks and orders a station for the seed: the seed first, then
// up to radioLength-1 tracks from the artists beside it (and any track that
// the seed's own listeners are known to play). A seed with few neighbours
// gets a shorter station rather than a padded one.
func buildStation(seed *store.TrackRow, all []store.TrackRow, d radioData, rng *rand.Rand) []store.TrackRow {
	seedRef := d.ref(creditOf(seed))
	refs := make([]string, len(all))
	artists := map[string]bool{}
	for i := range all {
		refs[i] = d.ref(creditOf(&all[i]))
		artists[refs[i]] = true
	}
	near := nearArtists(seedRef, artists, d)
	best := 0.0
	for _, sc := range near {
		best = math.Max(best, sc)
	}
	// More by the same artist belongs in the station, a little behind the closest neighbour.
	near[seedRef] = math.Max(0.8*best, radioFloor)

	type cand struct {
		t     *store.TrackRow
		ref   string
		score float64
	}
	var pool []cand
	inPool := map[string]bool{}
	for i := range all {
		t := &all[i]
		if t.ID == seed.ID {
			continue
		}
		sc := near[refs[i]] + 3.0*d.simTracks[refs[i]+"\t"+normName(t.Title)]
		if sc > 0 {
			pool = append(pool, cand{t, refs[i], sc})
			inPool[refs[i]] = true
		}
	}
	// Few artists to draw on: let each have more of the station.
	perArtistMax, perAlbumMax := 4, 2
	if n := len(inPool); n > 0 && n < 13 {
		perArtistMax = min(8, max(4, (radioLength+n-1)/n))
		perAlbumMax = 3
	}

	// Weighted draw without replacement (Efraimidis-Spirakis): the closer the
	// artist, the likelier each of its tracks, steeply.
	keys := make([]float64, len(pool))
	order := make([]int, len(pool))
	for i, c := range pool {
		keys[i] = math.Pow(rng.Float64(), 1/math.Pow(c.score, 2.5))
		order[i] = i
	}
	sort.Slice(order, func(i, j int) bool { return keys[order[i]] > keys[order[j]] })
	var picked []cand
	perArtist := map[string]int{seedRef: 1}
	perAlbum := map[int64]int{seed.ReleaseID: 1}
	heard := map[string]bool{seedRef + "\t" + normName(seed.Title): true} // one copy of a song, however many albums it is on
	for _, i := range order {
		if len(picked) >= radioLength-1 {
			break
		}
		c := pool[i]
		song := c.ref + "\t" + normName(c.t.Title)
		if perArtist[c.ref] >= perArtistMax || perAlbum[c.t.ReleaseID] >= perAlbumMax || heard[song] {
			continue
		}
		heard[song] = true
		perArtist[c.ref]++
		perAlbum[c.t.ReleaseID]++
		picked = append(picked, c)
	}
	// Running order: the closest tend to come first and the station widens as
	// it goes, loosely enough that it is not one artist after another in rank.
	rank := make([]float64, len(picked))
	for i, c := range picked {
		rank[i] = math.Sqrt(c.score) * (0.5 + rng.Float64())
	}
	idx := make([]int, len(picked))
	for i := range idx {
		idx[i] = i
	}
	sort.Slice(idx, func(i, j int) bool { return rank[idx[i]] > rank[idx[j]] })
	out := []store.TrackRow{*seed}
	outRef := []string{seedRef}
	for _, i := range idx {
		out = append(out, *picked[i].t)
		outRef = append(outRef, picked[i].ref)
	}
	// Spread artists out so the same one doesn't play back to back (the seed's
	// own artist included: the track after the seed should be someone else).
	for i := 1; i < len(out); i++ {
		if outRef[i] != outRef[i-1] {
			continue
		}
		for j := i + 1; j < len(out); j++ {
			if outRef[j] != outRef[i-1] {
				out[i], out[j] = out[j], out[i]
				outRef[i], outRef[j] = outRef[j], outRef[i]
				break
			}
		}
	}
	return out
}

// radio: GET /api/radio?track=ID returns a station seeded from that track:
// the seed first, then tracks from the library that sit near it.
func (s *Server) radio(w http.ResponseWriter, r *http.Request) {
	id, err := strconv.ParseInt(r.URL.Query().Get("track"), 10, 64)
	if err != nil {
		httpErr(w, http.StatusBadRequest, fmt.Errorf("which track?"))
		return
	}
	lf := s.lastfm()
	if lf.Key == "" {
		httpErr(w, http.StatusConflict, fmt.Errorf("Radio needs a Last.fm API key. An admin can add one in Settings."))
		return
	}
	all, err := s.st.ListTracks()
	if err != nil {
		httpErr(w, http.StatusInternalServerError, err)
		return
	}
	var seed *store.TrackRow
	for i := range all {
		if all[i].ID == id {
			seed = &all[i]
			break
		}
	}
	if seed == nil {
		httpErr(w, http.StatusNotFound, fmt.Errorf("no such track"))
		return
	}
	radioMu.Lock()
	defer radioMu.Unlock()

	seedArtist := creditOf(seed)
	seedRef := normName(seedArtist)

	// Make sure the seed's own artist has been looked up (the background pass
	// may not have reached it yet).
	if at := s.st.MetaFetched("artist", seedRef); at == 0 {
		if err := s.fetchArtist(lf, seedArtist); err != nil {
			log.Printf("radio: artist lookup: %v", err)
		}
	}
	// Tracks that listeners of the seed also play (cached).
	trackRef := seedRef + "\t" + normName(seed.Title)
	if at := s.st.MetaFetched("track", trackRef); at == 0 || time.Since(time.Unix(at, 0)) > metaMaxAge {
		sim, err := lf.TrackSimilar(seedArtist, seed.Title)
		if err == nil || meta.LastFMNotFound(err) {
			ss := make([]store.Scored, 0, len(sim))
			for _, t := range sim {
				ss = append(ss, store.Scored{Name: normName(t.Artist) + "\t" + normName(t.Title), Score: t.Match})
			}
			s.st.SetMeta("track", trackRef, nil, ss, len(ss) > 0)
		} else {
			log.Printf("radio: similar tracks: %v", err)
		}
	}
	var d radioData
	d.simTracks, _ = s.st.MetaSimilar("track", trackRef)
	d.similar, _ = s.st.MetaSimilarAll("artist")
	d.tags, _ = s.st.MetaTags("artist")
	// An artist tagged under two names (original and translated) is one
	// artist: file both under the original, with what is known about either.
	view := s.names(r)
	d.alias = map[string]string{}
	for trans, orig := range view.toOrig {
		from, to := normName(trans), normName(orig)
		if from == "" || to == "" || from == to {
			continue
		}
		d.alias[from] = to
		for _, m := range []map[string]map[string]float64{d.similar, d.tags} {
			if m[to] == nil {
				m[to] = map[string]float64{}
			}
			for k, v := range m[from] {
				if v > m[to][k] {
					m[to][k] = v
				}
			}
		}
	}

	out := buildStation(seed, all, d, rand.New(rand.NewSource(time.Now().UnixNano())))
	if len(out) < 2 {
		httpErr(w, http.StatusNotFound, fmt.Errorf("Nothing in the library is close enough to start a station from this track yet."))
		return
	}
	s.kickEnrich()
	for i := range out {
		view.trackRow(&out[i])
	}
	writeJSON(w, map[string]any{"seed": seed.ID, "tracks": out})
}

// --- Last.fm account link and scrobbling (per account) ---

func (s *Server) lastfmStatus(w http.ResponseWriter, r *http.Request) {
	lf := s.lastfm()
	uid := caller(r).id
	fetched, found := s.st.MetaCounts("artist")
	writeJSON(w, map[string]any{
		"configured": lf.Key != "" && lf.Secret != "",
		"radio":      lf.Key != "",
		"connected":  s.st.UserSecret(uid, "lastfm_sk") != "",
		"username":   s.st.UserSecret(uid, "lastfm_user"),
		"artists":    map[string]int{"lookedUp": fetched, "known": found},
	})
}

// lastfmConnect starts the link: the browser opens the returned URL, the
// listener approves, and the page then calls /finish with the same token.
func (s *Server) lastfmConnect(w http.ResponseWriter, r *http.Request) {
	lf := s.lastfm()
	tok, err := lf.AuthToken()
	if err != nil {
		httpErr(w, http.StatusBadGateway, err)
		return
	}
	writeJSON(w, map[string]string{"token": tok, "url": lf.AuthURL(tok)})
}

func (s *Server) lastfmFinish(w http.ResponseWriter, r *http.Request) {
	var in struct {
		Token string `json:"token"`
	}
	if readBody(r, &in) != nil || in.Token == "" {
		httpErr(w, http.StatusBadRequest, fmt.Errorf("bad request"))
		return
	}
	name, key, err := s.lastfm().AuthSession(in.Token)
	if err != nil {
		httpErr(w, http.StatusConflict, fmt.Errorf("Last.fm hasn't approved the link yet. Approve it in the page that opened, then try again."))
		return
	}
	uid := caller(r).id
	if err := s.st.SetUserSecret(uid, "lastfm_sk", key); err != nil {
		httpErr(w, http.StatusInternalServerError, err)
		return
	}
	s.st.SetUserSecret(uid, "lastfm_user", name)
	s.lastfmStatus(w, r)
}

func (s *Server) lastfmDisconnect(w http.ResponseWriter, r *http.Request) {
	uid := caller(r).id
	s.st.SetUserSecret(uid, "lastfm_sk", "")
	s.st.SetUserSecret(uid, "lastfm_user", "")
	s.lastfmStatus(w, r)
}

// scrobble: {"track": id, "event": "now" | "scrobble", "startedAt": unix}.
// The browser decides when a listen counts; the server signs and sends it.
func (s *Server) scrobble(w http.ResponseWriter, r *http.Request) {
	var in struct {
		Track     int64  `json:"track"`
		Event     string `json:"event"`
		StartedAt int64  `json:"startedAt"`
	}
	if readBody(r, &in) != nil {
		httpErr(w, http.StatusBadRequest, fmt.Errorf("bad request"))
		return
	}
	uid := caller(r).id
	sk := s.st.UserSecret(uid, "lastfm_sk")
	if sk == "" {
		httpErr(w, http.StatusConflict, fmt.Errorf("not connected to Last.fm"))
		return
	}
	t, err := s.st.TrackRowByID(in.Track)
	if err != nil {
		httpErr(w, http.StatusNotFound, fmt.Errorf("no such track"))
		return
	}
	artist := t.Artist
	if artist == "" {
		artist = t.AlbumArtist
	}
	p := meta.Play{Artist: artist, Title: t.Title, Album: t.Album, AlbumArtist: t.AlbumArtist,
		DurationSec: int(t.DurationMs / 1000), TrackNo: t.TrackNo, StartedAt: in.StartedAt}
	if p.Artist == "" || p.Title == "" {
		writeJSON(w, map[string]any{"ok": false})
		return
	}
	lf := s.lastfm()
	switch in.Event {
	case "now":
		err = lf.NowPlaying(sk, p)
	case "scrobble":
		now := time.Now().Unix()
		if p.StartedAt <= 0 || p.StartedAt > now+60 || p.StartedAt < now-14*24*3600 {
			p.StartedAt = now - int64(p.DurationSec)
		}
		err = lf.Scrobble(sk, p)
	default:
		httpErr(w, http.StatusBadRequest, fmt.Errorf("event must be now or scrobble"))
		return
	}
	if err != nil {
		if meta.LastFMSessionInvalid(err) {
			s.st.SetUserSecret(uid, "lastfm_sk", "")
			httpErr(w, http.StatusConflict, fmt.Errorf("Last.fm no longer accepts this link. Connect again in Settings."))
			return
		}
		httpErr(w, http.StatusBadGateway, err)
		return
	}
	writeJSON(w, map[string]any{"ok": true})
}
