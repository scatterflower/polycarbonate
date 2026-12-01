package meta

import (
	"crypto/md5"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"sort"
	"strconv"
	"strings"
	"sync"
	"time"
)

// Last.fm: crowd tags and similarity (used internally by radio) and scrobbling.
// Reads need only the API key; anything on behalf of a listener is signed with
// the shared secret and that listener's session key.

const lastfmRoot = "https://ws.audioscrobbler.com/2.0/"

type LastFM struct {
	Key, Secret string
}

type WeightedName struct {
	Name   string
	Weight float64 // 0..1
}

type SimilarTrack struct {
	Artist, Title string
	Match         float64 // 0..1
}

var (
	lfMu   sync.Mutex
	lfLast time.Time
)

// lfThrottle keeps us well under Last.fm's rate limit across all callers.
func lfThrottle() {
	lfMu.Lock()
	defer lfMu.Unlock()
	if d := 260*time.Millisecond - time.Since(lfLast); d > 0 {
		time.Sleep(d)
	}
	lfLast = time.Now()
}

type lfError struct {
	Code    int    `json:"error"`
	Message string `json:"message"`
}

func (e *lfError) Error() string { return fmt.Sprintf("last.fm: %s (code %d)", e.Message, e.Code) }

// LastFMNotFound reports whether err is Last.fm saying it doesn't know the
// artist or track (as opposed to a failure worth retrying).
func LastFMNotFound(err error) bool {
	e, ok := err.(*lfError)
	return ok && (e.Code == 6 || e.Code == 7)
}

func (l LastFM) sign(p url.Values) string {
	keys := make([]string, 0, len(p))
	for k := range p {
		if k != "format" && k != "callback" {
			keys = append(keys, k)
		}
	}
	sort.Strings(keys)
	var b strings.Builder
	for _, k := range keys {
		b.WriteString(k)
		b.WriteString(p.Get(k))
	}
	b.WriteString(l.Secret)
	sum := md5.Sum([]byte(b.String()))
	return hex.EncodeToString(sum[:])
}

func (l LastFM) call(method string, p url.Values, signed, post bool, out any) error {
	if l.Key == "" {
		return fmt.Errorf("no Last.fm API key is set")
	}
	p.Set("method", method)
	p.Set("api_key", l.Key)
	if signed {
		if l.Secret == "" {
			return fmt.Errorf("no Last.fm shared secret is set")
		}
		p.Set("api_sig", l.sign(p))
	}
	p.Set("format", "json")
	lfThrottle()
	var req *http.Request
	var err error
	if post {
		req, err = http.NewRequest(http.MethodPost, lastfmRoot, strings.NewReader(p.Encode()))
		if err == nil {
			req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
		}
	} else {
		req, err = http.NewRequest(http.MethodGet, lastfmRoot+"?"+p.Encode(), nil)
	}
	if err != nil {
		return err
	}
	req.Header.Set("User-Agent", userAgent)
	resp, err := client.Do(req)
	if err != nil {
		return fmt.Errorf("last.fm: %w", err)
	}
	defer resp.Body.Close()
	body, err := io.ReadAll(io.LimitReader(resp.Body, 4<<20))
	if err != nil {
		return err
	}
	var e lfError
	if json.Unmarshal(body, &e) == nil && e.Code != 0 {
		return &e
	}
	if resp.StatusCode >= 400 {
		return fmt.Errorf("last.fm: HTTP %d", resp.StatusCode)
	}
	if out == nil {
		return nil
	}
	return json.Unmarshal(body, out)
}

// num reads a JSON value that Last.fm sends sometimes as a number and
// sometimes as a string.
type num float64

func (n *num) UnmarshalJSON(b []byte) error {
	s := strings.Trim(string(b), `"`)
	if s == "" || s == "null" {
		return nil
	}
	f, err := strconv.ParseFloat(s, 64)
	if err == nil {
		*n = num(f)
	}
	return nil
}

// ArtistTopTags returns the artist's most used tags, weights 0..1.
func (l LastFM) ArtistTopTags(artist string) ([]WeightedName, error) {
	var r struct {
		TopTags struct {
			Tag []struct {
				Name  string `json:"name"`
				Count num    `json:"count"`
			} `json:"tag"`
		} `json:"toptags"`
	}
	if err := l.call("artist.gettoptags", url.Values{"artist": {artist}, "autocorrect": {"1"}}, false, false, &r); err != nil {
		return nil, err
	}
	var out []WeightedName
	for i, t := range r.TopTags.Tag {
		if i >= 25 || t.Count < 2 {
			break
		}
		out = append(out, WeightedName{strings.ToLower(strings.TrimSpace(t.Name)), float64(t.Count) / 100})
	}
	return out, nil
}

// ArtistSimilar returns similar artists, weights 0..1.
func (l LastFM) ArtistSimilar(artist string) ([]WeightedName, error) {
	var r struct {
		Similar struct {
			Artist []struct {
				Name  string `json:"name"`
				Match num    `json:"match"`
			} `json:"artist"`
		} `json:"similarartists"`
	}
	if err := l.call("artist.getsimilar", url.Values{"artist": {artist}, "autocorrect": {"1"}, "limit": {"100"}}, false, false, &r); err != nil {
		return nil, err
	}
	out := make([]WeightedName, 0, len(r.Similar.Artist))
	for _, a := range r.Similar.Artist {
		out = append(out, WeightedName{a.Name, float64(a.Match)})
	}
	return out, nil
}

// TrackSimilar returns tracks listeners of this one also play.
func (l LastFM) TrackSimilar(artist, title string) ([]SimilarTrack, error) {
	var r struct {
		Similar struct {
			Track []struct {
				Name   string `json:"name"`
				Match  num    `json:"match"`
				Artist struct {
					Name string `json:"name"`
				} `json:"artist"`
			} `json:"track"`
		} `json:"similartracks"`
	}
	if err := l.call("track.getsimilar", url.Values{"artist": {artist}, "track": {title}, "autocorrect": {"1"}, "limit": {"150"}}, false, false, &r); err != nil {
		return nil, err
	}
	out := make([]SimilarTrack, 0, len(r.Similar.Track))
	for _, t := range r.Similar.Track {
		out = append(out, SimilarTrack{t.Artist.Name, t.Name, float64(t.Match)})
	}
	return out, nil
}

// AuthToken starts the web sign-in: the listener approves this token at
// AuthURL, after which AuthSession turns it into a lasting session key.
func (l LastFM) AuthToken() (string, error) {
	var r struct {
		Token string `json:"token"`
	}
	if err := l.call("auth.gettoken", url.Values{}, true, false, &r); err != nil {
		return "", err
	}
	if r.Token == "" {
		return "", fmt.Errorf("last.fm returned no token")
	}
	return r.Token, nil
}

func (l LastFM) AuthURL(token string) string {
	return "https://www.last.fm/api/auth/?api_key=" + url.QueryEscape(l.Key) + "&token=" + url.QueryEscape(token)
}

// AuthSession exchanges an approved token for the account name and session key.
func (l LastFM) AuthSession(token string) (name, key string, err error) {
	var r struct {
		Session struct {
			Name string `json:"name"`
			Key  string `json:"key"`
		} `json:"session"`
	}
	if err = l.call("auth.getsession", url.Values{"token": {token}}, true, false, &r); err != nil {
		return
	}
	if r.Session.Key == "" {
		err = fmt.Errorf("last.fm returned no session")
	}
	return r.Session.Name, r.Session.Key, err
}

// Play is one listen, for now-playing updates and scrobbles.
type Play struct {
	Artist, Title, Album, AlbumArtist string
	DurationSec                       int
	TrackNo                           int
	StartedAt                         int64 // unix seconds (scrobbles only)
}

func (p Play) values(sk string) url.Values {
	v := url.Values{"artist": {p.Artist}, "track": {p.Title}, "sk": {sk}}
	if p.Album != "" {
		v.Set("album", p.Album)
	}
	if p.AlbumArtist != "" && p.AlbumArtist != p.Artist {
		v.Set("albumArtist", p.AlbumArtist)
	}
	if p.DurationSec > 0 {
		v.Set("duration", strconv.Itoa(p.DurationSec))
	}
	if p.TrackNo > 0 {
		v.Set("trackNumber", strconv.Itoa(p.TrackNo))
	}
	return v
}

func (l LastFM) NowPlaying(sk string, p Play) error {
	return l.call("track.updateNowPlaying", p.values(sk), true, true, nil)
}

func (l LastFM) Scrobble(sk string, p Play) error {
	v := p.values(sk)
	v.Set("timestamp", strconv.FormatInt(p.StartedAt, 10))
	return l.call("track.scrobble", v, true, true, nil)
}

// LastFMSessionInvalid: the listener revoked access (or the key is otherwise
// dead); the stored session should be dropped.
func LastFMSessionInvalid(err error) bool {
	e, ok := err.(*lfError)
	return ok && (e.Code == 9 || e.Code == 4 || e.Code == 14)
}
