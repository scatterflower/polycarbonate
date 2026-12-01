package meta

import (
	"os"
	"testing"
	"time"
)

// Talks to MusicBrainz; run by hand with MB_LIVE=1.
func TestArtistReleasesLive(t *testing.T) {
	if os.Getenv("MB_LIVE") == "" {
		t.Skip("set MB_LIVE=1 to run")
	}
	t0 := time.Now()
	list, complete, err := ArtistReleasesMB("0c751690-c784-4a4f-b1e4-c1de27d47581", 8) // Animal Collective
	if err != nil {
		t.Fatal(err)
	}
	withTracks, withLinks := 0, 0
	var skiffs *Details
	for _, d := range list {
		if len(d.Tracks) > 0 {
			withTracks++
		}
		if len(d.Links) > 0 {
			withLinks++
		}
		if d.Album == "Time Skiffs" && d.Media == "Digital Media" && skiffs == nil {
			skiffs = d
		}
	}
	t.Logf("%d releases in %s, complete=%v, %d with tracks, %d with links", len(list), time.Since(t0).Round(time.Millisecond), complete, withTracks, withLinks)
	if len(list) < 100 || !complete || withTracks < len(list)*9/10 {
		t.Errorf("discography looks short or trackless")
	}
	if skiffs == nil {
		t.Fatal("Time Skiffs (digital) not in the list")
	}
	t.Logf("Time Skiffs: %d tracks, first %q %d ms, label %q, date %s", len(skiffs.Tracks), skiffs.Tracks[0].Title, skiffs.Tracks[0].DurationMs, skiffs.Label, skiffs.Date)
	if len(skiffs.Tracks) != 9 || skiffs.Tracks[0].DurationMs == 0 || skiffs.AlbumArtist != "Animal Collective" {
		t.Errorf("unexpected record: %+v", skiffs)
	}
}
