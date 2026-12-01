package api

import (
	"fmt"
	"log"
	"net/http"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"sync"

	"polycarbonate/internal/store"
)

// Merging albums.
//
// The library takes one folder to be one album. A multi-disc set that arrived
// as a folder per disc therefore shows up as several albums with the same
// name, even though the files' own tags (album, disc and track numbers) are
// right. There is nothing to fix in the tags: the files have to be in one
// folder. Merging moves them there.

var mergeMu sync.Mutex

type mergeMove struct {
	From string `json:"from"` // paths relative to the library root
	To   string `json:"to"`
	abs  [2]string
}

// POST /api/releases/merge: {"into": id, "from": [ids], "dry": false}.
// The files of every "from" album move into the "into" album's folder (a
// moved track's name gains its disc number in front, "2-01 Title.flac", so
// that discs with the same file names can share a folder), the emptied folders
// are removed, and the merged album is read afresh. Refused if the albums
// overlap (the same disc and track number in two of them): those are copies
// of one album, which is what variants are for. "dry" returns the plan only.
func (s *Server) mergeReleases(w http.ResponseWriter, r *http.Request) {
	var in struct {
		Into int64   `json:"into"`
		From []int64 `json:"from"`
		Dry  bool    `json:"dry"`
	}
	if readBody(r, &in) != nil || in.Into == 0 || len(in.From) == 0 {
		httpErr(w, 400, fmt.Errorf("give the album to keep (into) and the albums to fold into it (from)"))
		return
	}
	mergeMu.Lock()
	defer mergeMu.Unlock()

	root := filepath.Clean(s.sc.Root())
	rel := func(p string) string {
		if r, err := filepath.Rel(root, p); err == nil {
			return filepath.ToSlash(r)
		}
		return p
	}
	load := func(id int64) (*store.ReleaseWithTracks, bool) {
		full, err := s.st.GetRelease(id)
		if err != nil {
			httpErr(w, 404, fmt.Errorf("no album %d", id))
			return nil, false
		}
		if rp, err := filepath.Rel(root, full.Dir); err != nil || strings.HasPrefix(rp, "..") || rp == "." {
			httpErr(w, 400, fmt.Errorf("album %d is not inside the library", id))
			return nil, false
		}
		if !s.mayEditDir(r, full.Dir) {
			httpErr(w, 403, fmt.Errorf("album %d (%s) is not yours to change", id, full.Album))
			return nil, false
		}
		return full, true
	}
	into, ok := load(in.Into)
	if !ok {
		return
	}
	seen := map[int64]bool{in.Into: true}
	var from []*store.ReleaseWithTracks
	for _, id := range in.From {
		if seen[id] {
			httpErr(w, 400, fmt.Errorf("album %d is listed twice", id))
			return
		}
		seen[id] = true
		f, ok := load(id)
		if !ok {
			return
		}
		from = append(from, f)
	}

	// Parts of one album do not overlap. (A file with no disc number is on
	// disc one, as far as this goes: otherwise an untagged copy and a tagged
	// one would look like two different discs.)
	type slot struct {
		disc, no int
		suffix   string
	}
	taken := map[slot]string{}
	for _, t := range into.Tracks {
		taken[slot{max(1, t.Disc), t.TrackNo, t.TrackSuffix}] = into.Album
	}
	for _, f := range from {
		for _, t := range f.Tracks {
			k := slot{max(1, t.Disc), t.TrackNo, t.TrackSuffix}
			if t.TrackNo != 0 && taken[k] != "" {
				httpErr(w, 409, fmt.Errorf("disc %d track %d is in more than one of these albums: they look like copies of the same album, not parts of one (copies are grouped as variants instead)", t.Disc, t.TrackNo))
				return
			}
			taken[k] = f.Album
		}
	}

	// Plan every move before making any.
	names := map[string]bool{} // (lower-cased) names in the destination folder
	entries, err := os.ReadDir(into.Dir)
	if err != nil {
		httpErr(w, 500, err)
		return
	}
	for _, e := range entries {
		names[strings.ToLower(e.Name())] = true
	}
	free := func(name string) string {
		ext := filepath.Ext(name)
		stem := strings.TrimSuffix(name, ext)
		for n := 2; names[strings.ToLower(name)]; n++ {
			name = fmt.Sprintf("%s (%d)%s", stem, n, ext)
		}
		names[strings.ToLower(name)] = true
		return name
	}
	var moves []mergeMove
	trackPaths := map[string]string{}
	for _, f := range from {
		discOf := map[string]int{}
		for _, t := range f.Tracks {
			discOf[t.Path] = t.Disc
		}
		ents, err := os.ReadDir(f.Dir)
		if err != nil {
			httpErr(w, 500, err)
			return
		}
		stems := map[string]string{} // an audio file's old stem -> its new one, for files that go with it (lyrics)
		var rest []string
		sort.Slice(ents, func(i, j int) bool { return ents[i].Name() < ents[j].Name() })
		for _, e := range ents {
			if e.IsDir() {
				httpErr(w, 409, fmt.Errorf("%s has a folder inside it (%s); move that by hand first", rel(f.Dir), e.Name()))
				return
			}
			old := filepath.Join(f.Dir, e.Name())
			disc, isTrack := discOf[old]
			if !isTrack {
				rest = append(rest, e.Name())
				continue
			}
			name := e.Name()
			if disc > 0 {
				name = fmt.Sprintf("%d-%s", disc, name)
			}
			name = free(name)
			stems[strings.TrimSuffix(e.Name(), filepath.Ext(e.Name()))] = strings.TrimSuffix(name, filepath.Ext(name))
			to := filepath.Join(into.Dir, name)
			moves = append(moves, mergeMove{rel(old), rel(to), [2]string{old, to}})
			trackPaths[old] = to
		}
		for _, name := range rest {
			ext := filepath.Ext(name)
			newName := name
			if st, ok := stems[strings.TrimSuffix(name, ext)]; ok {
				newName = st + ext
			}
			old, to := filepath.Join(f.Dir, name), filepath.Join(into.Dir, free(newName))
			moves = append(moves, mergeMove{rel(old), rel(to), [2]string{old, to}})
		}
	}
	plan := map[string]any{"into": rel(into.Dir), "moves": moves, "tracksAfter": len(into.Tracks) + len(trackPaths)}
	if in.Dry {
		plan["dry"] = true
		writeJSON(w, plan)
		return
	}

	// Move. If anything fails part-way, put back what was moved.
	done := 0
	for ; done < len(moves); done++ {
		m := moves[done]
		if _, err := os.Lstat(m.abs[1]); err == nil {
			err = fmt.Errorf("%s already exists", m.To)
		} else if err = os.Rename(m.abs[0], m.abs[1]); err == nil {
			continue
		}
		for i := done - 1; i >= 0; i-- {
			os.Rename(moves[i].abs[1], moves[i].abs[0])
		}
		httpErr(w, 500, fmt.Errorf("could not move %s: nothing was changed", m.From))
		return
	}
	var dirs []string
	for _, f := range from {
		dirs = append(dirs, f.Dir)
		if err := os.Remove(f.Dir); err != nil {
			log.Printf("merge: leaving %s: %v", f.Dir, err)
		}
	}
	if err := s.st.MergeDirs(into.Dir, dirs, trackPaths); err != nil {
		log.Printf("merge: records for %s: %v", into.Dir, err)
	}
	if err := s.jl.Rename(trackPaths); err != nil {
		log.Printf("merge: history for %s: %v", into.Dir, err)
	}
	merged, err := s.sc.RescanDir(into.Dir)
	if err != nil {
		httpErr(w, 500, fmt.Errorf("the files were moved, but reading the merged album failed: %v", err))
		return
	}
	writeJSON(w, map[string]any{"release": merged, "moved": len(moves), "into": rel(into.Dir)})
}
