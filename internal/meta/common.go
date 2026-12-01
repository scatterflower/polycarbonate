// Package meta talks to external metadata sources (MusicBrainz, Cover Art
// Archive, Discogs) and normalizes them into common shapes.
package meta

import (
	"fmt"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"time"
)

// Generic client identity only: never user-identifying.
const userAgent = "polycarbonate/0.1 (self-hosted music library)"

var client = &http.Client{Timeout: 25 * time.Second}

// imageClient downloads cover art, following redirects only within the art
// host allowlist: an allowed host can't bounce the fetch to an internal
// address, and the Cover Art Archive's legitimate redirect to archive.org
// still works.
var imageClient = &http.Client{
	Timeout: 25 * time.Second,
	CheckRedirect: func(req *http.Request, via []*http.Request) error {
		if len(via) >= 10 {
			return fmt.Errorf("too many redirects")
		}
		if !AllowedImageHost(strings.ToLower(req.URL.Hostname())) {
			return fmt.Errorf("redirect to disallowed host %q", req.URL.Hostname())
		}
		return nil
	},
}

// AllowedImageHost allowlists the hosts cover art may be fetched from (the
// single source of truth, shared with the API's initial URL check).
func AllowedImageHost(host string) bool {
	switch {
	case host == "discogs.com" || host == "i.discogs.com" || host == "img.discogs.com" ||
		strings.HasSuffix(host, ".discogs.com"):
		return true
	case host == "coverartarchive.org" || strings.HasSuffix(host, ".coverartarchive.org"):
		return true
	case host == "archive.org" || strings.HasSuffix(host, ".archive.org"):
		return true
	}
	return false
}

func get(u string, hdr map[string]string) (*http.Response, error) {
	req, err := http.NewRequest("GET", u, nil)
	if err != nil {
		return nil, err
	}
	req.Header.Set("User-Agent", userAgent)
	for k, v := range hdr {
		req.Header.Set(k, v)
	}
	return client.Do(req)
}

// Query is a release search: identifiers win over text when present
// (matrix > barcode > catno > album/artist).
type Query struct {
	Album   string
	Artist  string
	Barcode string
	CatNo   string
	Matrix  string // matrix/runout imprint; Discogs only
}

// Candidate is one search result from any source, with enough issue-level
// detail to tell pressings apart.
type Candidate struct {
	Source  string `json:"source"` // "mb" | "discogs"
	ID      string `json:"id"`
	Title   string `json:"title"`
	Artist  string `json:"artist"`
	Date    string `json:"date"`
	Country string `json:"country"`
	Label   string `json:"label"`
	CatNo   string `json:"catno"`
	Barcode string `json:"barcode"`
	Format  string `json:"format"`
	Tracks  int    `json:"tracks"`
	Thumb   string `json:"thumb"`
	Note    string `json:"note"` // disambiguation / packaging hints
	Have    int    `json:"have"` // Discogs community "have" count
	URL     string `json:"url"`  // source page for eyeballing the entry
	// ArtistID: the source's id for the (single) credited artist, when known.
	ArtistID string `json:"-"`
}

// DetailTrack is one tracklist entry of a release.
type DetailTrack struct {
	Pos        string `json:"pos"`
	Disc       int    `json:"disc"`
	Title      string `json:"title"`
	Artist     string `json:"artist"`
	DurationMs int64  `json:"durationMs"`
}

// Details is the normalized full view of one release from one source.
type Details struct {
	Source          string        `json:"source"`
	ID              string        `json:"id"`
	URL             string        `json:"url"`
	Album           string        `json:"album"`
	AlbumArtist     string        `json:"albumArtist"`
	AlbumArtistSort string        `json:"albumArtistSort"`
	Date            string        `json:"date"`
	OriginalDate    string        `json:"originalDate"`
	Country         string        `json:"country"`
	Label           string        `json:"label"`
	CatNo           string        `json:"catno"`
	Barcode         string        `json:"barcode"`
	Media           string        `json:"media"`
	MediaDesc       string        `json:"mediaDesc"`
	Genres          []string      `json:"genres"`
	CoverURL        string        `json:"coverUrl"`
	Notes           string        `json:"notes"`
	Tracks          []DetailTrack `json:"tracks"`
	Links           []string      `json:"links,omitempty"` // pages the source links this release to (shop, Bandcamp…)
}

// DownloadImage fetches an image URL and writes it into dir as
// cover.jpg/cover.png. Returns the saved path.
func DownloadImage(u, dir string, hdr map[string]string) (string, error) {
	req, err := http.NewRequest("GET", u, nil)
	if err != nil {
		return "", err
	}
	req.Header.Set("User-Agent", userAgent)
	for k, v := range hdr {
		req.Header.Set(k, v)
	}
	resp, err := imageClient.Do(req) // redirect-checked against the allowlist
	if err != nil {
		return "", err
	}
	defer resp.Body.Close()
	if resp.StatusCode != 200 {
		return "", fmt.Errorf("image fetch: HTTP %d", resp.StatusCode)
	}
	data, err := io.ReadAll(io.LimitReader(resp.Body, 50<<20))
	if err != nil {
		return "", err
	}
	if len(data) < 100 {
		return "", fmt.Errorf("image fetch: empty response")
	}
	name := "cover.jpg"
	if strings.Contains(resp.Header.Get("Content-Type"), "png") ||
		(len(data) > 4 && string(data[1:4]) == "PNG") {
		name = "cover.png"
	}
	dest := filepath.Join(dir, name)
	if err := os.WriteFile(dest, data, 0o644); err != nil {
		return "", err
	}
	return dest, nil
}
