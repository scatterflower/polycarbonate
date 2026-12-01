package meta

import (
	"encoding/json"
	"fmt"
	"net/url"
)

// LRCLIB (lrclib.net): open synced-lyrics API, no auth. Exact signature
// lookup first (duration-matched), then search as fallback.

type LrcResult struct {
	Synced string
	Plain  string
}

type lrclibItem struct {
	TrackName    string  `json:"trackName"`
	ArtistName   string  `json:"artistName"`
	Duration     float64 `json:"duration"`
	PlainLyrics  string  `json:"plainLyrics"`
	SyncedLyrics string  `json:"syncedLyrics"`
}

// LyricsLRCLIB fetches lyrics for a track; returns nil when none found.
func LyricsLRCLIB(artist, title, album string, durationSec float64) (*LrcResult, error) {
	q := url.Values{
		"artist_name": {artist},
		"track_name":  {title},
	}
	if album != "" {
		q.Set("album_name", album)
	}
	if durationSec > 0 {
		q.Set("duration", fmt.Sprintf("%.0f", durationSec))
	}
	resp, err := get("https://lrclib.net/api/get?"+q.Encode(), nil)
	if err != nil {
		return nil, err
	}
	defer resp.Body.Close()
	if resp.StatusCode == 200 {
		var it lrclibItem
		if err := json.NewDecoder(resp.Body).Decode(&it); err != nil {
			return nil, err
		}
		if it.SyncedLyrics != "" || it.PlainLyrics != "" {
			return &LrcResult{Synced: it.SyncedLyrics, Plain: it.PlainLyrics}, nil
		}
		return nil, nil
	}
	if resp.StatusCode != 404 {
		return nil, fmt.Errorf("lrclib: HTTP %d", resp.StatusCode)
	}

	// Fallback: search and pick the closest duration match.
	sq := url.Values{"artist_name": {artist}, "track_name": {title}}
	resp2, err := get("https://lrclib.net/api/search?"+sq.Encode(), nil)
	if err != nil {
		return nil, err
	}
	defer resp2.Body.Close()
	if resp2.StatusCode != 200 {
		return nil, nil
	}
	var items []lrclibItem
	if err := json.NewDecoder(resp2.Body).Decode(&items); err != nil {
		return nil, err
	}
	var best *lrclibItem
	bestD := 1e9
	for i := range items {
		it := &items[i]
		if it.SyncedLyrics == "" && it.PlainLyrics == "" {
			continue
		}
		d := 0.0
		if durationSec > 0 && it.Duration > 0 {
			d = it.Duration - durationSec
			if d < 0 {
				d = -d
			}
			if d > 5 {
				continue // wrong edit of the song
			}
		}
		// Prefer synced over plain, then closest duration.
		score := d
		if it.SyncedLyrics == "" {
			score += 100
		}
		if score < bestD {
			bestD = score
			best = it
		}
	}
	if best == nil {
		return nil, nil
	}
	return &LrcResult{Synced: best.SyncedLyrics, Plain: best.PlainLyrics}, nil
}
