package api

import (
	"math/rand"
	"testing"

	"polycarbonate/internal/store"
)

func TestNormName(t *testing.T) {
	for in, want := range map[string]string{
		"The Beatles":                 "beatles",
		"Simon & Garfunkel":           "simon and garfunkel",
		"Peacebone (Remastered 2019)": "peacebone",
		"Song [feat. Someone]":        "song",
		"Track feat. Guest":           "track",
		"AC/DC":                       "ac dc",
		"  Björk  ":                   "björk",
		"(´･ω･`)":                     "ω",
		"愛情のある関係":                     "愛情のある関係",
		"#1":                          "1",
	} {
		if got := normName(in); got != want {
			t.Errorf("normName(%q) = %q, want %q", in, got, want)
		}
	}
}

func TestCosine(t *testing.T) {
	a := map[string]float64{"shoegaze": 1, "dream pop": .5}
	if c := cosine(a, a); c < 0.999 {
		t.Errorf("self cosine = %v", c)
	}
	if c := cosine(a, map[string]float64{"death metal": 1}); c != 0 {
		t.Errorf("disjoint cosine = %v", c)
	}
	if c := cosine(a, nil); c != 0 {
		t.Errorf("empty cosine = %v", c)
	}
}

func TestSimText(t *testing.T) {
	if s := simText("Time Skiffs", "Time Skiffs (Deluxe Edition)"); s != 1 {
		t.Errorf("bracket suffix: %v", s)
	}
	if s := simText("Strawberry Jam", "Strawbery Jam"); s < 0.9 {
		t.Errorf("typo: %v", s)
	}
	if s := simText("Deep Nausea", "Feels"); s > 0.4 {
		t.Errorf("unrelated: %v", s)
	}
}

func TestBandcampHost(t *testing.T) {
	if h := bandcampHost([][2]string{{"COMMENT", "Visit https://geometriclullaby.bandcamp.com"}}); h != "geometriclullaby.bandcamp.com" {
		t.Errorf("got %q", h)
	}
	if h := bandcampHost([][2]string{{"COMMENT", "ripped with care"}}); h != "" {
		t.Errorf("got %q", h)
	}
}

// A small library around a seed: one artist Last.fm lists beside it, one that
// only shares its neighbours, one that only shares a broad tag, one unrelated.
func radioFixture() (*store.TrackRow, []store.TrackRow, radioData) {
	var all []store.TrackRow
	id := int64(0)
	add := func(artist string, release int64, titles ...string) {
		for _, t := range titles {
			id++
			all = append(all, store.TrackRow{ID: id, ReleaseID: release, Artist: artist, Title: t})
		}
	}
	add("Seed", 1, "Start", "Second", "Third")
	add("Seed;Guest", 1, "Joint")
	add("Beside", 2, "B1", "B2", "B3")
	add("Beside", 3, "B1 (Remastered)", "B4")
	add("Cousin", 4, "C1", "C2")
	add("Broad", 5, "R1", "R2", "R3")
	add("Elsewhere", 6, "E1", "E2")
	add("Stranger", 7, "Known Hit", "Deep Cut")
	d := radioData{
		similar: map[string]map[string]float64{
			"seed":   {"beside": 0.8, "x": 0.6, "y": 0.5, "z": 0.4},
			"cousin": {"x": 0.7, "y": 0.6, "z": 0.3, "w": 0.2},
		},
		tags: map[string]map[string]float64{
			"seed":      {"shoegaze": 1, "rock": 0.3},
			"beside":    {"shoegaze": 0.9, "dream pop": 0.5},
			"broad":     {"rock": 1, "pop": 0.8},
			"elsewhere": {"death metal": 1},
			"pad1":      {"rock": 1}, "pad2": {"rock": 1}, "pad3": {"rock": 1}, "pad4": {"pop": 1},
		},
		simTracks: map[string]float64{"stranger\tknown hit": 0.9},
	}
	return &all[0], all, d
}

func TestNearArtists(t *testing.T) {
	_, all, d := radioFixture()
	artists := map[string]bool{}
	for i := range all {
		artists[normName(creditOf(&all[i]))] = true
	}
	near := nearArtists("seed", artists, d)
	if near["beside"] <= near["cousin"] || near["cousin"] <= 0 {
		t.Errorf("listed-similar should beat shared-neighbours, both should be in: %v", near)
	}
	for _, out := range []string{"broad", "elsewhere", "stranger", "seed"} {
		if _, ok := near[out]; ok {
			t.Errorf("%q should not be near the seed: %v", out, near)
		}
	}
}

func TestBuildStation(t *testing.T) {
	seed, all, d := radioFixture()
	for run := int64(0); run < 50; run++ {
		out := buildStation(seed, all, d, rand.New(rand.NewSource(run)))
		if len(out) < 2 || out[0].ID != seed.ID {
			t.Fatalf("station should start with the seed: %v", out)
		}
		if normName(creditOf(&out[1])) == normName(creditOf(seed)) {
			t.Errorf("run %d: the track after the seed is by the same artist", run)
		}
		songs, hit := map[string]bool{}, false
		for i, tr := range out {
			a := normName(creditOf(&tr))
			if a == "broad" || a == "elsewhere" {
				t.Fatalf("run %d: %s does not belong in the station", run, tr.Artist)
			}
			if a == "stranger" && tr.Title != "Known Hit" {
				t.Fatalf("run %d: only the track listeners share should come from an artist that is not near", run)
			}
			hit = hit || tr.Title == "Known Hit"
			song := a + "\t" + normName(tr.Title)
			if songs[song] {
				t.Fatalf("run %d: %q is in the station twice", run, song)
			}
			songs[song] = true
			if i > 1 && i < len(out)-1 && a == normName(creditOf(&out[i-1])) && a == normName(creditOf(&out[i+1])) {
				// (back-to-back is avoided where another artist is left to swap in; three in a row means it was not tried)
				t.Errorf("run %d: three in a row by %s", run, tr.Artist)
			}
		}
		if !hit {
			t.Errorf("run %d: the track the seed's listeners also play is missing", run)
		}
	}
}

func TestCreditOf(t *testing.T) {
	if c := creditOf(&store.TrackRow{Artist: "Gorillaz;Lou Reed", AlbumArtist: "Gorillaz"}); c != "Gorillaz" {
		t.Errorf("joint credit: %q", c)
	}
	if c := creditOf(&store.TrackRow{AlbumArtist: "Radiohead"}); c != "Radiohead" {
		t.Errorf("album artist fallback: %q", c)
	}
}
