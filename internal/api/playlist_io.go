package api

import (
	"fmt"
	"net/http"
	"strings"
	"time"
	"unicode"

	"polycarbonate/internal/store"
)

// Playlists as files: a playlist can be taken out of one server as JSON and
// brought into another (or back into the same one later). Nothing in the file
// is a database id or a file path, neither of which means anything elsewhere:
// each track is described the way a person would name it, and bringing a
// playlist in looks each one up in this library.

const (
	playlistFormat    = "polycarbonate-playlist"
	maxImportedTracks = 20000
)

// portableTrack is one entry of an exported playlist.
type portableTrack struct {
	Title       string `json:"title"`
	Artist      string `json:"artist,omitempty"`
	Album       string `json:"album,omitempty"`
	AlbumArtist string `json:"albumArtist,omitempty"`
	Year        int    `json:"year,omitempty"`
	Disc        int    `json:"disc,omitempty"`
	TrackNo     int    `json:"trackNo,omitempty"`
	DurationMs  int64  `json:"durationMs,omitempty"`
	// The album's identity in the databases the library is matched against,
	// where it has one: the surest way to find the same album elsewhere.
	MBID      string `json:"mbid,omitempty"`
	DiscogsID string `json:"discogsId,omitempty"`
}

type portablePlaylist struct {
	Format     string          `json:"format"`
	Version    int             `json:"version"`
	Name       string          `json:"name"`
	ExportedAt string          `json:"exportedAt,omitempty"`
	Tracks     []portableTrack `json:"tracks"`
}

func (s *Server) exportPlaylist(w http.ResponseWriter, r *http.Request) {
	id, ok := playlistID(r)
	if !ok {
		userDataErr(w, store.ErrNotFound)
		return
	}
	name, items, err := s.st.PlaylistItems(caller(r).id, id)
	if err != nil {
		userDataErr(w, err)
		return
	}
	out := portablePlaylist{Format: playlistFormat, Version: 1, Name: name, ExportedAt: time.Now().UTC().Format(time.RFC3339), Tracks: []portableTrack{}}
	for _, it := range items {
		out.Tracks = append(out.Tracks, portableTrack{
			Title: it.Title, Artist: it.Artist, Album: it.Album, AlbumArtist: it.AlbumArtist, Year: it.Year,
			Disc: it.Disc, TrackNo: it.TrackNo, DurationMs: it.DurationMs, MBID: it.MBID, DiscogsID: it.DiscogsID,
		})
	}
	writeJSON(w, out)
}

// matchKey reduces a name to what two taggings of the same thing agree on:
// its letters and digits, in lower case.
func matchKey(v string) string {
	var b strings.Builder
	for _, c := range strings.ToLower(v) {
		if unicode.IsLetter(c) || unicode.IsDigit(c) {
			b.WriteRune(c)
		}
	}
	return b.String()
}

// trackFinder looks tracks up by how they are named.
type trackFinder struct {
	byTitle map[string][]*store.TrackRow
}

func newTrackFinder(rows []store.TrackRow) *trackFinder {
	f := &trackFinder{byTitle: map[string][]*store.TrackRow{}}
	for i := range rows {
		t := &rows[i]
		seen := map[string]bool{}
		for _, title := range []string{t.Title, t.TitleOriginal, t.TitleTranslated} {
			if k := matchKey(title); k != "" && !seen[k] {
				seen[k] = true
				f.byTitle[k] = append(f.byTitle[k], t)
			}
		}
	}
	return f
}

func anyKey(want string, have ...string) bool {
	if want == "" {
		return false
	}
	for _, h := range have {
		if matchKey(h) == want {
			return true
		}
	}
	return false
}

// find returns the library's track for an entry, or nil. The title has to
// agree, and so does the artist or the album (an entry naming neither is
// taken on its title alone); among several, the closest in album, length and
// position wins.
func (f *trackFinder) find(p portableTrack) *store.TrackRow {
	artist, album, albumArtist := matchKey(p.Artist), matchKey(p.Album), matchKey(p.AlbumArtist)
	var best *store.TrackRow
	bestScore := -1
	for _, t := range f.byTitle[matchKey(p.Title)] {
		artistOK := anyKey(artist, t.Artist, t.ArtistOriginal, t.ArtistTranslated, t.AlbumArtist, t.AlbumArtistOriginal, t.AlbumArtistTranslated) ||
			anyKey(albumArtist, t.AlbumArtist, t.AlbumArtistOriginal, t.AlbumArtistTranslated)
		albumOK := anyKey(album, t.Album, t.AlbumOriginal, t.AlbumTranslated)
		sameRelease := (p.MBID != "" && p.MBID == t.MBID) || (p.DiscogsID != "" && p.DiscogsID == t.DiscogsID)
		if !artistOK && !albumOK && !sameRelease && (artist != "" || album != "" || albumArtist != "") {
			continue
		}
		score := 0
		if sameRelease {
			score += 16
		}
		if artistOK {
			score += 8
		}
		if albumOK {
			score += 4
		}
		if d := p.DurationMs - t.DurationMs; p.DurationMs > 0 && d > -3000 && d < 3000 {
			score += 2
		}
		if p.TrackNo > 0 && p.TrackNo == t.TrackNo && (p.Disc == 0 || p.Disc == t.Disc) {
			score++
		}
		if score > bestScore {
			best, bestScore = t, score
		}
	}
	return best
}

// importPlaylist makes a playlist from an exported one. Body: the exported
// JSON (its name may be changed first). Tracks this library does not have are
// left out and listed in the answer.
func (s *Server) importPlaylist(w http.ResponseWriter, r *http.Request) {
	var in portablePlaylist
	if err := readBody(r, &in); err != nil {
		httpErr(w, http.StatusBadRequest, fmt.Errorf("that is not a playlist file"))
		return
	}
	if in.Format != playlistFormat || in.Version != 1 {
		httpErr(w, http.StatusBadRequest, fmt.Errorf("that is not a playlist file this version can read"))
		return
	}
	if len(in.Tracks) > maxImportedTracks {
		httpErr(w, http.StatusBadRequest, fmt.Errorf("too many tracks at once"))
		return
	}
	name, err := cleanPlaylistName(in.Name)
	if err != nil {
		httpErr(w, http.StatusBadRequest, err)
		return
	}
	rows, err := s.st.ListTracks()
	if err != nil {
		httpErr(w, http.StatusInternalServerError, err)
		return
	}
	finder := newTrackFinder(rows)
	var ids []int64
	missing := []portableTrack{}
	for _, p := range in.Tracks {
		if t := finder.find(p); t != nil {
			ids = append(ids, t.ID)
		} else {
			missing = append(missing, portableTrack{Title: p.Title, Artist: p.Artist, Album: p.Album})
		}
	}
	paths, err := s.st.TrackPaths(ids)
	if err != nil {
		httpErr(w, http.StatusInternalServerError, err)
		return
	}
	uid := caller(r).id
	id, err := s.st.CreatePlaylist(uid, name)
	if err != nil {
		httpErr(w, http.StatusInternalServerError, err)
		return
	}
	if len(paths) > 0 {
		if _, err := s.st.AddToPlaylist(uid, id, paths); err != nil {
			userDataErr(w, err)
			return
		}
	}
	writeJSON(w, map[string]any{"id": id, "name": name, "added": len(paths), "missing": missing})
}
