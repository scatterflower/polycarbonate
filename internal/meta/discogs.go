package meta

import (
	"encoding/json"
	"fmt"
	"net/http"
	"net/url"
	"regexp"
	"strconv"
	"strings"
	"sync"
	"time"
)

// Discogs requires a (free) personal access token for search.
type Discogs struct{ Token string }

func (dc Discogs) hdr() map[string]string {
	return map[string]string{"Authorization": "Discogs token=" + dc.Token}
}

// Discogs allows 60 requests/minute with a token; pace all calls.
var dcMu sync.Mutex
var dcLast time.Time

func dcGet(u string, hdr map[string]string) (*http.Response, error) {
	dcMu.Lock()
	defer dcMu.Unlock()
	for attempt := 0; ; attempt++ {
		if d := 1050*time.Millisecond - time.Since(dcLast); d > 0 {
			time.Sleep(d)
		}
		dcLast = time.Now()
		resp, err := get(u, hdr)
		if err != nil {
			return nil, err
		}
		if resp.StatusCode == 429 && attempt == 0 {
			resp.Body.Close()
			time.Sleep(3 * time.Second)
			continue
		}
		return resp, nil
	}
}

// Discogs disambiguates artist names like "Nirvana (2)".
var discogsDisambig = regexp.MustCompile(`\s+\(\d+\)$`)

func cleanArtist(s string) string {
	return discogsDisambig.ReplaceAllString(strings.TrimSpace(s), "")
}

// freeText strips punctuation so exotic colons/slashes in tag titles don't
// defeat the search index.
var nonWord = regexp.MustCompile(`[^\p{L}\p{N}]+`)

func freeText(parts ...string) string {
	return strings.TrimSpace(nonWord.ReplaceAllString(strings.Join(parts, " "), " "))
}

// Search tries progressively looser queries until one returns results:
// identifiers are exact; text search degrades from strict title+artist
// down to free text.
func (dc Discogs) Search(query Query) ([]Candidate, error) {
	if dc.Token == "" {
		return nil, fmt.Errorf("no Discogs token configured (Settings, Admin, Discogs token; create one at discogs.com/settings/developers)")
	}
	var attempts []url.Values
	add := func(kv ...string) {
		v := url.Values{"type": {"release"}, "per_page": {"15"}}
		for i := 0; i < len(kv); i += 2 {
			v.Set(kv[i], kv[i+1])
		}
		attempts = append(attempts, v)
	}
	artist := query.Artist
	if strings.EqualFold(artist, "Various Artists") {
		artist = ""
	}
	switch {
	case query.Matrix != "":
		// Discogs' barcode search matches all "Barcode and Other
		// Identifiers", matrix/runout included. Pass it verbatim.
		add("barcode", strings.TrimSpace(query.Matrix))
	case query.Barcode != "":
		add("barcode", strings.Map(keepDigit, query.Barcode))
	case query.CatNo != "":
		add("catno", query.CatNo)
	default:
		if artist != "" {
			add("release_title", query.Album, "artist", artist)
		}
		add("release_title", query.Album)
		if artist != "" {
			add("q", freeText(query.Album, artist))
		}
		add("q", freeText(query.Album))
	}
	for i, v := range attempts {
		out, err := dc.searchOnce(v)
		if err != nil {
			return nil, err
		}
		if len(out) > 0 || i == len(attempts)-1 {
			return out, nil
		}
	}
	return nil, nil
}

func (dc Discogs) searchOnce(v url.Values) ([]Candidate, error) {
	resp, err := dcGet("https://api.discogs.com/database/search?"+v.Encode(), dc.hdr())
	if err != nil {
		return nil, err
	}
	defer resp.Body.Close()
	if resp.StatusCode == 401 {
		return nil, fmt.Errorf("discogs: token rejected (HTTP 401)")
	}
	if resp.StatusCode != 200 {
		return nil, fmt.Errorf("discogs: HTTP %d", resp.StatusCode)
	}
	var body struct {
		Results []struct {
			ID        int      `json:"id"`
			Title     string   `json:"title"` // "Artist - Album"
			Year      string   `json:"year"`
			Country   string   `json:"country"`
			Label     []string `json:"label"`
			CatNo     string   `json:"catno"`
			Barcode   []string `json:"barcode"`
			Format    []string `json:"format"`
			Thumb     string   `json:"thumb"`
			Community struct {
				Have int `json:"have"`
				Want int `json:"want"`
			} `json:"community"`
		} `json:"results"`
	}
	if err := json.NewDecoder(resp.Body).Decode(&body); err != nil {
		return nil, err
	}
	var out []Candidate
	for _, r := range body.Results {
		c := Candidate{
			Source: "discogs", ID: strconv.Itoa(r.ID),
			Date: r.Year, Country: r.Country, CatNo: r.CatNo, Thumb: r.Thumb,
			Format: strings.Join(dedupe(r.Format), ", "),
			Have:   r.Community.Have,
			URL:    "https://www.discogs.com/release/" + strconv.Itoa(r.ID),
		}
		if a, t, ok := strings.Cut(r.Title, " - "); ok {
			c.Artist, c.Title = cleanArtist(a), t
		} else {
			c.Title = r.Title
		}
		// Leading entries are the actual labels; the array goes on to list
		// studios/plants/distributors, which only add noise. Keep three —
		// enough to tell club editions and licensees apart.
		var labels []string
		for _, l := range dedupe(r.Label) {
			labels = append(labels, cleanArtist(l))
		}
		labels = dedupe(labels)
		if len(labels) > 3 {
			labels = append(labels[:3], "…")
		}
		c.Label = strings.Join(labels, " / ")
		for _, b := range r.Barcode {
			b = strings.TrimSpace(b)
			if b != "" {
				c.Barcode = b
				break
			}
		}
		out = append(out, c)
	}
	return out, nil
}

// Details fetches a release. lite skips the extra master-release call
// (original year): used for fast row enrichment in the search UI.
func (dc Discogs) Details(id string, lite bool) (*Details, error) {
	if dc.Token == "" {
		return nil, fmt.Errorf("no Discogs token configured")
	}
	resp, err := dcGet("https://api.discogs.com/releases/"+url.PathEscape(id), dc.hdr())
	if err != nil {
		return nil, err
	}
	defer resp.Body.Close()
	if resp.StatusCode != 200 {
		return nil, fmt.Errorf("discogs: HTTP %d", resp.StatusCode)
	}
	var r struct {
		ID       int    `json:"id"`
		URI      string `json:"uri"`
		Title    string `json:"title"`
		Year     int    `json:"year"`
		Released string `json:"released"`
		Country  string `json:"country"`
		MasterID int    `json:"master_id"`
		Artists  []struct {
			Name string `json:"name"`
		} `json:"artists"`
		Labels []struct {
			Name  string `json:"name"`
			CatNo string `json:"catno"`
		} `json:"labels"`
		Identifiers []struct {
			Type  string `json:"type"`
			Value string `json:"value"`
		} `json:"identifiers"`
		Notes   string `json:"notes"`
		Formats []struct {
			Name         string   `json:"name"`
			Descriptions []string `json:"descriptions"`
			Text         string   `json:"text"`
		} `json:"formats"`
		Genres []string `json:"genres"`
		Styles []string `json:"styles"`
		Images []struct {
			Type string `json:"type"`
			URI  string `json:"uri"`
		} `json:"images"`
		Tracklist []struct {
			Position string `json:"position"`
			Title    string `json:"title"`
			Duration string `json:"duration"`
			Artists  []struct {
				Name string `json:"name"`
			} `json:"artists"`
		} `json:"tracklist"`
	}
	if err := json.NewDecoder(resp.Body).Decode(&r); err != nil {
		return nil, err
	}

	d := &Details{
		Source: "discogs", ID: id,
		URL:     "https://www.discogs.com" + r.URI,
		Album:   r.Title,
		Country: r.Country,
		Genres:  dedupe(append(append([]string{}, r.Genres...), r.Styles...)),
	}
	if r.URI != "" && strings.HasPrefix(r.URI, "http") {
		d.URL = r.URI
	}
	var names []string
	for _, a := range r.Artists {
		names = append(names, cleanArtist(a.Name))
	}
	d.AlbumArtist = strings.Join(names, ", ")
	if r.Released != "" && r.Released != "0" {
		d.Date = strings.ReplaceAll(r.Released, "-00", "")
	} else if r.Year > 0 {
		d.Date = strconv.Itoa(r.Year)
	}
	if len(r.Labels) > 0 {
		d.Label = r.Labels[0].Name
		if r.Labels[0].CatNo != "none" {
			d.CatNo = r.Labels[0].CatNo
		}
	}
	for _, id := range r.Identifiers {
		if strings.EqualFold(id.Type, "Barcode") {
			d.Barcode = strings.TrimSpace(id.Value)
			break
		}
	}
	if len(r.Formats) > 0 {
		d.Media = r.Formats[0].Name
		d.MediaDesc = strings.Join(r.Formats[0].Descriptions, ", ")
		if t := strings.TrimSpace(r.Formats[0].Text); t != "" {
			if d.MediaDesc != "" {
				d.MediaDesc += ", "
			}
			d.MediaDesc += t
		}
	}
	d.Notes = strings.TrimSpace(r.Notes)
	for _, img := range r.Images {
		if d.CoverURL == "" || strings.EqualFold(img.Type, "primary") {
			d.CoverURL = img.URI
		}
		if strings.EqualFold(img.Type, "primary") {
			break
		}
	}
	disc := 1
	lastSide := ""
	for _, t := range r.Tracklist {
		if t.Position == "" && t.Title != "" {
			continue // heading row
		}
		// Multi-disc positions look like "1-01", "2-01" or "CD1-1".
		if a, _, ok := strings.Cut(t.Position, "-"); ok {
			if n, err := strconv.Atoi(strings.TrimLeft(a, "CDcd")); err == nil {
				disc = n
			}
		} else if lastSide != "" && t.Position != "" && lastSide > t.Position {
			// vinyl side rollover heuristic not needed for disc numbers
		}
		lastSide = t.Position
		var tn []string
		for _, a := range t.Artists {
			tn = append(tn, cleanArtist(a.Name))
		}
		d.Tracks = append(d.Tracks, DetailTrack{
			Pos: t.Position, Disc: disc, Title: t.Title,
			Artist:     strings.Join(tn, ", "),
			DurationMs: parseDuration(t.Duration),
		})
	}
	// Original year from the master release, when this is a reissue.
	if r.MasterID > 0 && !lite {
		if resp2, err := dcGet("https://api.discogs.com/masters/"+strconv.Itoa(r.MasterID), dc.hdr()); err == nil {
			defer resp2.Body.Close()
			var m struct {
				Year int `json:"year"`
			}
			if resp2.StatusCode == 200 && json.NewDecoder(resp2.Body).Decode(&m) == nil && m.Year > 0 {
				d.OriginalDate = strconv.Itoa(m.Year)
			}
		}
	}
	return d, nil
}

func parseDuration(s string) int64 {
	parts := strings.Split(strings.TrimSpace(s), ":")
	if len(parts) < 2 {
		return 0
	}
	total := int64(0)
	for _, p := range parts {
		n, err := strconv.Atoi(strings.TrimSpace(p))
		if err != nil {
			return 0
		}
		total = total*60 + int64(n)
	}
	return total * 1000
}

func dedupe(in []string) []string {
	seen := map[string]bool{}
	var out []string
	for _, s := range in {
		s = strings.TrimSpace(s)
		if s != "" && !seen[s] {
			seen[s] = true
			out = append(out, s)
		}
	}
	return out
}
