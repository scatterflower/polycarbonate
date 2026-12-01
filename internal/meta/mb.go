package meta

import (
	"encoding/json"
	"fmt"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"sync"
	"time"
)

// MusicBrainz allows 1 request/second per client; serialize and pace all
// MB calls, retrying once when we still get throttled.
var mbMu sync.Mutex
var mbLast time.Time

func mbGet(u string) (*http.Response, error) {
	mbMu.Lock()
	defer mbMu.Unlock()
	for attempt := 0; ; attempt++ {
		if d := 1100*time.Millisecond - time.Since(mbLast); d > 0 {
			time.Sleep(d)
		}
		mbLast = time.Now()
		resp, err := get(u, nil)
		if err != nil {
			return nil, err
		}
		// "Busy" is MusicBrainz shedding load (or pacing us): back off and try
		// again a few times before giving up on the request.
		if resp.StatusCode == 503 && attempt < 4 {
			resp.Body.Close()
			time.Sleep(time.Duration(2<<attempt) * time.Second) // 2, 4, 8, 16 s
			continue
		}
		return resp, nil
	}
}

type mbRelease struct {
	Relations []struct {
		URL struct {
			Resource string `json:"resource"`
		} `json:"url"`
	} `json:"relations"`
	ID             string `json:"id"`
	Title          string `json:"title"`
	Date           string `json:"date"`
	Country        string `json:"country"`
	Barcode        string `json:"barcode"`
	Disambiguation string `json:"disambiguation"`
	Packaging      string `json:"packaging"`
	Status         string `json:"status"`
	ArtistCredit   []struct {
		Name   string `json:"name"`
		Artist struct {
			ID       string `json:"id"`
			SortName string `json:"sort-name"`
		} `json:"artist"`
	} `json:"artist-credit"`
	LabelInfo []struct {
		CatalogNumber string `json:"catalog-number"`
		Label         struct {
			Name string `json:"name"`
		} `json:"label"`
	} `json:"label-info"`
	ReleaseGroup struct {
		ID               string `json:"id"`
		FirstReleaseDate string `json:"first-release-date"`
	} `json:"release-group"`
	Media []struct {
		Format     string `json:"format"`
		TrackCount int    `json:"track-count"`
		Position   int    `json:"position"`
		Tracks     []struct {
			Position     json.Number `json:"position"`
			Title        string      `json:"title"`
			Length       int64       `json:"length"`
			ArtistCredit []struct {
				Name string `json:"name"`
			} `json:"artist-credit"`
		} `json:"tracks"`
	} `json:"media"`
}

func (r *mbRelease) artistNames() (name, sort string) {
	var names, sorts []string
	for _, a := range r.ArtistCredit {
		names = append(names, a.Name)
		if a.Artist.SortName != "" {
			sorts = append(sorts, a.Artist.SortName)
		}
	}
	return strings.Join(names, ", "), strings.Join(sorts, "; ")
}

// SearchMB queries MusicBrainz for releases. A barcode or catalog number
// takes precedence over text search.
func SearchMB(query Query) ([]Candidate, error) {
	if query.Matrix != "" {
		return nil, fmt.Errorf("matrix/runout search is Discogs-only: switch the source dropdown")
	}
	artist := query.Artist
	if strings.EqualFold(artist, "Various Artists") {
		artist = ""
	}
	var attempts []string
	switch {
	case query.Barcode != "":
		attempts = append(attempts, "barcode:"+strings.Map(keepDigit, query.Barcode))
	case query.CatNo != "":
		attempts = append(attempts, fmt.Sprintf(`catno:%q`, query.CatNo))
	default:
		if artist != "" {
			attempts = append(attempts, fmt.Sprintf(`release:%q AND artist:%q`, query.Album, artist))
		}
		attempts = append(attempts,
			fmt.Sprintf(`release:%q`, query.Album),
			// Loosest: bare keywords, ranked by relevance.
			"release:("+freeText(query.Album)+")")
	}
	for i, q := range attempts {
		out, err := searchMBOnce(q)
		if err != nil {
			return nil, err
		}
		if len(out) > 0 || i == len(attempts)-1 {
			return out, nil
		}
	}
	return nil, nil
}

func searchMBOnce(q string) ([]Candidate, error) {
	u := "https://musicbrainz.org/ws/2/release?fmt=json&limit=15&query=" + url.QueryEscape(q)
	resp, err := mbGet(u)
	if err != nil {
		return nil, err
	}
	defer resp.Body.Close()
	if resp.StatusCode != 200 {
		return nil, fmt.Errorf("musicbrainz: HTTP %d", resp.StatusCode)
	}
	var body struct {
		Releases []mbRelease `json:"releases"`
	}
	if err := json.NewDecoder(resp.Body).Decode(&body); err != nil {
		return nil, err
	}
	var out []Candidate
	for _, r := range body.Releases {
		name, _ := r.artistNames()
		c := Candidate{
			Source: "mb", ID: r.ID, Title: r.Title, Artist: name,
			Date: r.Date, Country: r.Country, Barcode: r.Barcode,
			Thumb: "https://coverartarchive.org/release/" + r.ID + "/front-250",
			URL:   "https://musicbrainz.org/release/" + r.ID,
		}
		if len(r.ArtistCredit) == 1 {
			c.ArtistID = r.ArtistCredit[0].Artist.ID // a single credited artist: its releases can be fetched in bulk
		}
		var notes []string
		if r.Disambiguation != "" {
			notes = append(notes, r.Disambiguation)
		}
		if r.Packaging != "" {
			notes = append(notes, r.Packaging)
		}
		if r.Status != "" && !strings.EqualFold(r.Status, "Official") {
			notes = append(notes, r.Status)
		}
		c.Note = strings.Join(notes, ", ")
		var labels, catnos []string
		for _, li := range r.LabelInfo {
			if li.Label.Name != "" {
				labels = append(labels, li.Label.Name)
			}
			if li.CatalogNumber != "" {
				catnos = append(catnos, li.CatalogNumber)
			}
		}
		c.Label = strings.Join(dedupe(labels), " / ")
		c.CatNo = strings.Join(dedupe(catnos), " / ")
		for _, m := range r.Media {
			if c.Format == "" {
				c.Format = m.Format
			}
			c.Tracks += m.TrackCount
		}
		out = append(out, c)
	}
	return out, nil
}

func keepDigit(r rune) rune {
	if r >= '0' && r <= '9' {
		return r
	}
	return -1
}

// DetailsMB fetches the full normalized view of one MusicBrainz release.
func DetailsMB(mbid string) (*Details, error) {
	u := "https://musicbrainz.org/ws/2/release/" + url.PathEscape(mbid) +
		"?fmt=json&inc=recordings+artist-credits+labels+release-groups+url-rels"
	resp, err := mbGet(u)
	if err != nil {
		return nil, err
	}
	defer resp.Body.Close()
	if resp.StatusCode != 200 {
		return nil, fmt.Errorf("musicbrainz: HTTP %d", resp.StatusCode)
	}
	var r mbRelease
	if err := json.NewDecoder(resp.Body).Decode(&r); err != nil {
		return nil, err
	}
	return r.details(), nil
}

// details turns one MusicBrainz release record into the common shape.
func (r *mbRelease) details() *Details {
	name, sort := r.artistNames()
	d := &Details{
		Source: "mb", ID: r.ID,
		URL:             "https://musicbrainz.org/release/" + r.ID,
		Album:           r.Title,
		AlbumArtist:     name,
		AlbumArtistSort: sort,
		Date:            r.Date,
		OriginalDate:    r.ReleaseGroup.FirstReleaseDate,
		Country:         r.Country,
		Barcode:         r.Barcode,
		CoverURL:        "https://coverartarchive.org/release/" + r.ID + "/front",
	}
	if len(r.LabelInfo) > 0 {
		d.Label = r.LabelInfo[0].Label.Name
		d.CatNo = r.LabelInfo[0].CatalogNumber
	}
	for _, m := range r.Media {
		if d.Media == "" {
			d.Media = m.Format
		}
		disc := m.Position
		if disc == 0 {
			disc = 1
		}
		for _, t := range m.Tracks {
			var artist string
			var names []string
			for _, a := range t.ArtistCredit {
				names = append(names, a.Name)
			}
			artist = strings.Join(names, ", ")
			d.Tracks = append(d.Tracks, DetailTrack{
				Pos: t.Position.String(), Disc: disc, Title: t.Title,
				Artist: artist, DurationMs: t.Length,
			})
		}
	}
	for _, rl := range r.Relations {
		if rl.URL.Resource != "" {
			d.Links = append(d.Links, rl.URL.Resource)
		}
	}
	return d
}

// ArtistReleasesMB fetches an artist's releases with their track lists, in as
// few requests as MusicBrainz allows (it returns a page of roughly 500 tracks'
// worth at a time). One call replaces a search and several lookups for every
// album by that artist. It stops after maxPages; complete reports whether the
// whole list was fetched.
func ArtistReleasesMB(artistID string, maxPages int) (out []*Details, complete bool, err error) {
	offset, total := 0, -1
	for page := 0; page < maxPages; page++ {
		u := "https://musicbrainz.org/ws/2/release?artist=" + url.QueryEscape(artistID) +
			"&fmt=json&limit=100&offset=" + strconv.Itoa(offset) +
			"&inc=recordings+artist-credits+labels+release-groups+url-rels+media"
		resp, gerr := mbGet(u)
		if gerr != nil {
			return out, false, gerr
		}
		if resp.StatusCode != 200 {
			resp.Body.Close()
			return out, false, fmt.Errorf("musicbrainz: HTTP %d", resp.StatusCode)
		}
		var body struct {
			Count    int         `json:"release-count"`
			Releases []mbRelease `json:"releases"`
		}
		derr := json.NewDecoder(resp.Body).Decode(&body)
		resp.Body.Close()
		if derr != nil {
			return out, false, derr
		}
		total = body.Count
		for i := range body.Releases {
			out = append(out, body.Releases[i].details())
		}
		offset += len(body.Releases)
		if len(body.Releases) == 0 || offset >= total {
			return out, true, nil
		}
	}
	return out, total >= 0 && offset >= total, nil
}

// DiscMatch is one candidate release for a physical disc TOC.
type DiscMatch struct {
	MBID        string   `json:"mbid"`
	RGID        string   `json:"rgid"` // release-group, for cover art fallback
	Title       string   `json:"title"`
	Artist      string   `json:"artist"`
	Date        string   `json:"date"`
	Country     string   `json:"country"`
	Barcode     string   `json:"barcode"`
	TrackTitles []string `json:"trackTitles"`
}

// DiscByTOC runs a MusicBrainz fuzzy TOC lookup for an audio CD.
func DiscByTOC(toc string, nTracks int) ([]DiscMatch, error) {
	u := "https://musicbrainz.org/ws/2/discid/-?toc=" + url.QueryEscape(toc) +
		"&fmt=json&inc=artist-credits+recordings+release-groups"
	resp, err := mbGet(u)
	if err != nil {
		return nil, err
	}
	defer resp.Body.Close()
	if resp.StatusCode == 404 {
		return nil, nil
	}
	if resp.StatusCode != 200 {
		return nil, fmt.Errorf("musicbrainz: HTTP %d", resp.StatusCode)
	}
	var body struct {
		Releases []mbRelease `json:"releases"`
	}
	if err := json.NewDecoder(resp.Body).Decode(&body); err != nil {
		return nil, err
	}
	var out []DiscMatch
	for _, r := range body.Releases {
		name, _ := r.artistNames()
		m := DiscMatch{
			MBID: r.ID, RGID: r.ReleaseGroup.ID, Title: r.Title, Artist: name,
			Date: r.Date, Country: r.Country, Barcode: r.Barcode,
		}
		for _, med := range r.Media {
			if len(med.Tracks) != nTracks {
				continue
			}
			for _, t := range med.Tracks {
				m.TrackTitles = append(m.TrackTitles, t.Title)
			}
			break
		}
		if len(m.TrackTitles) == nTracks {
			out = append(out, m)
		}
	}
	return out, nil
}

// DownloadFrontCAA fetches the Cover Art Archive front cover for a release.
func DownloadFrontCAA(mbid, dir string) (string, error) {
	return DownloadImage("https://coverartarchive.org/release/"+url.PathEscape(mbid)+"/front", dir, nil)
}
