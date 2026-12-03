package api

import (
	"crypto/hmac"
	"crypto/sha256"
	"encoding/base64"
	"encoding/binary"
	"encoding/json"
	"fmt"
	"net/http"
	"strconv"
	"time"

	"polycarbonate/internal/store"
)

// Share links let someone without an account open one track, one album or
// one artist's albums for a limited time.
//
// The token is self-contained: nothing is stored per link. It carries what it
// points at and when it expires, signed with a secret only this server holds:
//
//	version(1) | kind(1) | expiry, unix seconds (4) | target key (8) | HMAC-SHA256, truncated (10)
//
// base64url-encoded (32 characters). The target key is a hash of something
// that survives rescans (a track's file path, a release's directory, an
// artist's name), not a database id. Because links are not stored they can't
// be revoked one at a time: rotating the secret invalidates all of them.

const (
	shareTTL     = 7 * 24 * time.Hour
	shareVersion = 1
	shareMacLen  = 10
)

const (
	shareTrack  = byte('t')
	shareAlbum  = byte('a')
	shareArtist = byte('r')
	// Not a signed token: a listening party open by link. Its address is the
	// credential, and what it opens is whatever is in the party's queue.
	shareParty = byte('p')
)

type shareKey [8]byte

func shareKeyOf(kind byte, stable string) shareKey {
	h := sha256.Sum256([]byte(string(kind) + ":" + stable))
	var k shareKey
	copy(k[:], h[:8])
	return k
}

// shareSecret returns the signing secret, creating it on first use.
func (s *Server) shareSecret() []byte {
	s.shareMu.Lock()
	defer s.shareMu.Unlock()
	if s.shareKeyBytes == nil {
		hexKey := s.st.Setting("share_secret")
		if len(hexKey) < 32 {
			hexKey = mustToken()
			s.st.SetSetting("share_secret", hexKey)
		}
		s.shareKeyBytes = []byte(hexKey)
	}
	return s.shareKeyBytes
}

func (s *Server) signShare(kind byte, key shareKey, expires time.Time) string {
	b := make([]byte, 0, 14+shareMacLen)
	b = append(b, shareVersion, kind)
	b = binary.BigEndian.AppendUint32(b, uint32(expires.Unix()))
	b = append(b, key[:]...)
	m := hmac.New(sha256.New, s.shareSecret())
	m.Write(b)
	b = append(b, m.Sum(nil)[:shareMacLen]...)
	return base64.RawURLEncoding.EncodeToString(b)
}

// scope is what a verified token grants.
type scope struct {
	kind      byte
	trackID   int64  // shareTrack
	releaseID int64  // shareTrack (its release), shareAlbum
	artist    string // shareArtist
	party     string // shareParty
	expires   int64
}

// shareIndex maps target keys to what is in the catalog right now.
type shareIndex struct {
	built   time.Time
	tracks  map[shareKey][2]int64 // track id, release id
	albums  map[shareKey]int64
	artists map[shareKey]string
}

func (s *Server) shareLookup(fresh bool) *shareIndex {
	s.shareMu.Lock()
	defer s.shareMu.Unlock()
	if s.shareIdx != nil && !fresh && time.Since(s.shareIdx.built) < time.Minute {
		return s.shareIdx
	}
	if s.shareIdx != nil && fresh && time.Since(s.shareIdx.built) < 3*time.Second {
		return s.shareIdx // just rebuilt; a miss is a real miss
	}
	idx := &shareIndex{built: time.Now(), tracks: map[shareKey][2]int64{}, albums: map[shareKey]int64{}, artists: map[shareKey]string{}}
	if keys, err := s.st.ShareKeys(); err == nil {
		for _, k := range keys {
			idx.tracks[shareKeyOf(shareTrack, k.Path)] = [2]int64{k.TrackID, k.ReleaseID}
			idx.albums[shareKeyOf(shareAlbum, k.Dir)] = k.ReleaseID
			idx.artists[shareKeyOf(shareArtist, k.Artist)] = k.Artist
		}
	}
	s.shareIdx = idx
	return idx
}

// verifyShare checks a token's signature and expiry and resolves its target.
func (s *Server) verifyShare(token string) (*scope, bool) {
	b, err := base64.RawURLEncoding.DecodeString(token)
	if err != nil || len(b) != 14+shareMacLen || b[0] != shareVersion {
		return nil, false
	}
	m := hmac.New(sha256.New, s.shareSecret())
	m.Write(b[:14])
	if !hmac.Equal(m.Sum(nil)[:shareMacLen], b[14:]) {
		return nil, false
	}
	exp := int64(binary.BigEndian.Uint32(b[2:6]))
	if time.Now().Unix() >= exp {
		return nil, false
	}
	var key shareKey
	copy(key[:], b[6:14])
	sc := &scope{kind: b[1], expires: exp}
	resolve := func(idx *shareIndex) bool {
		switch sc.kind {
		case shareTrack:
			v, ok := idx.tracks[key]
			sc.trackID, sc.releaseID = v[0], v[1]
			return ok
		case shareAlbum:
			id, ok := idx.albums[key]
			sc.releaseID = id
			return ok
		case shareArtist:
			name, ok := idx.artists[key]
			sc.artist = name
			return ok
		}
		return false
	}
	// A miss may just mean the catalog changed since the index was built.
	if resolve(s.shareLookup(false)) || resolve(s.shareLookup(true)) {
		return sc, true
	}
	return nil, false
}

func (sc *scope) allowsRelease(s *Server, releaseID int64) bool {
	switch sc.kind {
	case shareParty:
		return s.parties.partyHolds(sc.party, releaseID, true)
	case shareTrack, shareAlbum:
		return releaseID == sc.releaseID
	case shareArtist:
		a, err := s.st.ReleaseArtist(releaseID)
		return err == nil && a == sc.artist
	}
	return false
}

func (sc *scope) allowsTrack(s *Server, trackID int64) bool {
	if sc.kind == shareParty {
		return s.parties.partyHolds(sc.party, trackID, false)
	}
	if sc.kind == shareTrack {
		return trackID == sc.trackID
	}
	rel, artist, err := s.st.TrackOwner(trackID)
	if err != nil {
		return false
	}
	if sc.kind == shareAlbum {
		return rel == sc.releaseID
	}
	return sc.kind == shareArtist && artist == sc.artist
}

// createShare mints a link for a track, an album or an artist.
func (s *Server) createShare(w http.ResponseWriter, r *http.Request) {
	var req struct {
		Kind   string `json:"kind"` // track | album | artist
		ID     int64  `json:"id"`
		Artist string `json:"artist"`
	}
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
		httpErr(w, 400, err)
		return
	}
	var kind byte
	var stable string
	switch req.Kind {
	case "track":
		p, err := s.st.TrackPath(req.ID)
		if err != nil {
			httpErr(w, 404, fmt.Errorf("no such track"))
			return
		}
		kind, stable = shareTrack, p
	case "album":
		d, err := s.st.ReleaseDir(req.ID)
		if err != nil {
			httpErr(w, 404, fmt.Errorf("no such album"))
			return
		}
		kind, stable = shareAlbum, d
	case "artist":
		// The name may be in the form this account is shown rather than the
		// one the files carry: find the artist by any of their names.
		var ids []int64
		for _, name := range s.names(r).artistForms(req.Artist) {
			if found, err := s.st.ReleaseIDsByArtist(name); err == nil && len(found) > 0 {
				ids = found
				req.Artist = name
				break
			}
		}
		if len(ids) == 0 {
			httpErr(w, 404, fmt.Errorf("no such artist"))
			return
		}
		kind, stable = shareArtist, req.Artist
	default:
		httpErr(w, 400, fmt.Errorf("kind must be track, album or artist"))
		return
	}
	exp := time.Now().Add(shareTTL)
	writeJSON(w, map[string]any{"token": s.signShare(kind, shareKeyOf(kind, stable), exp), "expiresAt": exp.Unix()})
}

// revokeShares invalidates every outstanding link by rotating the secret.
func (s *Server) revokeShares(w http.ResponseWriter, r *http.Request) {
	s.shareMu.Lock()
	hexKey := mustToken()
	err := s.st.SetSetting("share_secret", hexKey)
	if err == nil {
		s.shareKeyBytes = []byte(hexKey)
	}
	s.shareMu.Unlock()
	if err != nil {
		httpErr(w, 500, err)
		return
	}
	writeJSON(w, map[string]bool{"ok": true})
}

// shared verifies the request's token, or answers 404 (the same for forged,
// expired and no-longer-resolvable links) and returns nil.
func (s *Server) shared(w http.ResponseWriter, r *http.Request) *scope {
	sc, ok := s.verifyShare(r.PathValue("token"))
	if !ok {
		if p := s.parties.linkParty(r.PathValue("token")); p != nil {
			return &scope{kind: shareParty, party: p.id}
		}
		httpErr(w, 404, fmt.Errorf("this link has expired or is no longer valid"))
		return nil
	}
	return sc
}

// shareInfo describes what the link opens: the releases in scope with their
// tracks (a track link carries its release cut down to that one track).
func (s *Server) shareInfo(w http.ResponseWriter, r *http.Request) {
	sc := s.shared(w, r)
	if sc == nil {
		return
	}
	if sc.kind == shareParty {
		// Nothing to browse: the party's own stream says what is playing.
		writeJSON(w, map[string]any{"kind": "party", "party": sc.party, "releases": []any{}})
		return
	}
	var ids []int64
	if sc.kind == shareArtist {
		ids, _ = s.st.ReleaseIDsByArtist(sc.artist)
	} else {
		ids = []int64{sc.releaseID}
	}
	rels := []*store.ReleaseWithTracks{}
	for _, id := range ids {
		rel, err := s.st.GetRelease(id)
		if err != nil {
			continue
		}
		if sc.kind == shareTrack {
			var only []store.Track
			for _, t := range rel.Tracks {
				if t.ID == sc.trackID {
					only = append(only, t)
				}
			}
			rel.Tracks = only
		}
		rels = append(rels, rel)
	}
	kind := map[byte]string{shareTrack: "track", shareAlbum: "album", shareArtist: "artist"}[sc.kind]
	writeJSON(w, map[string]any{"kind": kind, "expiresAt": sc.expires, "trackId": sc.trackID, "artist": sc.artist, "releases": rels})
}

// The media handlers are the normal ones, once the id is confirmed in scope.
func (s *Server) shareScoped(inScope func(*scope, *Server, int64) bool, h http.HandlerFunc) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		sc := s.shared(w, r)
		if sc == nil {
			return
		}
		id, err := strconv.ParseInt(r.PathValue("id"), 10, 64)
		if err != nil || !inScope(sc, s, id) {
			httpErr(w, 404, fmt.Errorf("not part of this link"))
			return
		}
		h(w, r)
	}
}
