package api

import (
	"fmt"
	"log"
	"net/http"
	"os"
	"path/filepath"
	"sort"
	"strconv"
	"strings"
)

// Sources.
//
// The library's top-level folders say where music came from (rips, bandcamp,
// downloads...). A source is nothing more than such a folder, so there is no
// list to keep: the ones the program has always had, plus every folder found
// at the top of the library. Making a new one makes the folder; moving an
// album to another source moves its folder across, keeping the artist and
// album folders under it.

// sources lists every source: the built-in ones first, then the rest by name.
func (s *Server) sources() []string {
	out := append([]string(nil), uploadSources...)
	have := map[string]bool{}
	for _, x := range out {
		have[x] = true
	}
	var more []string
	entries, _ := os.ReadDir(s.sc.Root())
	for _, e := range entries {
		if e.IsDir() && !strings.HasPrefix(e.Name(), ".") && !have[e.Name()] {
			more = append(more, e.Name())
		}
	}
	sort.Slice(more, func(i, j int) bool { return strings.ToLower(more[i]) < strings.ToLower(more[j]) })
	return append(out, more...)
}

// validSource is the source by that name, or the first one if there is none.
func (s *Server) validSource(v string) string {
	all := s.sources()
	for _, x := range all {
		if v == x {
			return x
		}
	}
	return all[0]
}

// cleanSourceName makes a folder name of what was typed, or says why not.
func cleanSourceName(v string) (string, error) {
	v = strings.Join(strings.Fields(v), " ")
	switch {
	case v == "":
		return "", fmt.Errorf("give the source a name")
	case len([]rune(v)) > 40:
		return "", fmt.Errorf("that name is too long (40 characters at most)")
	case strings.HasPrefix(v, "."), strings.ContainsAny(v, `/\:*?"<>|`), strings.ContainsRune(v, 0):
		return "", fmt.Errorf(`a source's name can't start with a dot or contain / \ : * ? " < > |`)
	}
	return v, nil
}

// GET /api/sources: {sources: [{name, albums}]}.
func (s *Server) listSources(w http.ResponseWriter, r *http.Request) {
	rels, err := s.st.ListReleases()
	if err != nil {
		httpErr(w, 500, err)
		return
	}
	n := map[string]int{}
	for _, rel := range rels {
		n[rel.Source]++
	}
	type row struct {
		Name   string `json:"name"`
		Albums int    `json:"albums"`
	}
	out := []row{}
	for _, name := range s.sources() {
		out = append(out, row{name, n[name]})
	}
	writeJSON(w, map[string]any{"sources": out})
}

// POST /api/sources: {name}. Makes a new source (a folder at the top of the
// library). Naming one that exists, in any capitalisation, returns that one.
func (s *Server) createSource(w http.ResponseWriter, r *http.Request) {
	var in struct {
		Name string `json:"name"`
	}
	if readBody(r, &in) != nil {
		httpErr(w, 400, fmt.Errorf("bad request"))
		return
	}
	name, err := cleanSourceName(in.Name)
	if err != nil {
		httpErr(w, 400, err)
		return
	}
	for _, have := range s.sources() {
		if strings.EqualFold(have, name) {
			writeJSON(w, map[string]any{"name": have, "created": false})
			return
		}
	}
	if err := os.Mkdir(filepath.Join(s.sc.Root(), name), 0o755); err != nil && !os.IsExist(err) {
		httpErr(w, 500, fmt.Errorf("could not make the folder: %v", err))
		return
	}
	writeJSON(w, map[string]any{"name": name, "created": true})
}

// POST /api/releases/{id}/move: {"source": name, "dry": false}. Moves the
// album's folder to another source, keeping the folders under it
// ("bandcamp/Artist/Album" becomes "rips/Artist/Album"). Everything recorded
// about the album and its tracks follows: saved albums and tracks, playlists,
// ownership, variants, analysis, history. Track ids change; the album id does not.
func (s *Server) moveRelease(w http.ResponseWriter, r *http.Request) {
	id, err := strconv.ParseInt(r.PathValue("id"), 10, 64)
	if err != nil {
		httpErr(w, 400, fmt.Errorf("bad album id"))
		return
	}
	var in struct {
		Source string `json:"source"`
		Dry    bool   `json:"dry"`
	}
	readBody(r, &in)
	mergeMu.Lock() // (one change to the library's files at a time)
	defer mergeMu.Unlock()

	full, err := s.st.GetRelease(id)
	if err != nil {
		httpErr(w, 404, fmt.Errorf("no album %d", id))
		return
	}
	root := filepath.Clean(s.sc.Root())
	rp, err := filepath.Rel(root, full.Dir)
	parts := strings.Split(filepath.ToSlash(rp), "/")
	if err != nil || strings.HasPrefix(rp, "..") || len(parts) < 2 {
		httpErr(w, 400, fmt.Errorf("album %d is not in a source folder", id))
		return
	}
	if !s.mayEditDir(r, full.Dir) {
		httpErr(w, 403, fmt.Errorf("album %d (%s) is not yours to change", id, full.Album))
		return
	}
	to := ""
	for _, name := range s.sources() {
		if name == in.Source {
			to = name
		}
	}
	if to == "" {
		httpErr(w, 400, fmt.Errorf("there is no source called %q", in.Source))
		return
	}
	if to == parts[0] {
		httpErr(w, 409, fmt.Errorf("%s is already in %s", full.Album, to))
		return
	}
	newDir := filepath.Join(append([]string{root, to}, parts[1:]...)...)
	if _, err := os.Lstat(newDir); err == nil {
		httpErr(w, 409, fmt.Errorf("%s already has a folder %s", to, filepath.ToSlash(filepath.Join(parts[1:]...))))
		return
	}
	plan := map[string]any{"album": full.Album, "from": filepath.ToSlash(rp), "to": filepath.ToSlash(filepath.Join(append([]string{to}, parts[1:]...)...))}
	if in.Dry {
		plan["dry"] = true
		writeJSON(w, plan)
		return
	}
	if err := os.MkdirAll(filepath.Dir(newDir), 0o755); err != nil {
		httpErr(w, 500, fmt.Errorf("could not make the folder: %v", err))
		return
	}
	if err := os.Rename(full.Dir, newDir); err != nil {
		httpErr(w, 500, fmt.Errorf("could not move the folder: nothing was changed"))
		return
	}
	paths := map[string]string{}
	for _, t := range full.Tracks {
		if rel, err := filepath.Rel(full.Dir, t.Path); err == nil {
			paths[t.Path] = filepath.Join(newDir, rel)
		}
	}
	if err := s.st.MoveDir(full.Dir, newDir, to, paths); err != nil {
		// The records still name the old place: put the folder back where they say it is.
		if back := os.Rename(newDir, full.Dir); back != nil {
			log.Printf("move: %s is at %s but recorded at %s: %v", full.Album, newDir, full.Dir, err)
		}
		httpErr(w, 500, fmt.Errorf("could not record the move: nothing was changed"))
		return
	}
	if err := s.jl.Rename(paths); err != nil {
		log.Printf("move: history for %s: %v", newDir, err)
	}
	for d := filepath.Dir(full.Dir); d != root && len(d) > len(root); d = filepath.Dir(d) {
		if os.Remove(d) != nil { // the artist folder, if that was its last album
			break
		}
	}
	rel, err := s.sc.RescanDir(newDir)
	if err != nil {
		httpErr(w, 500, fmt.Errorf("the album was moved, but reading it again failed: %v", err))
		return
	}
	plan["release"] = rel
	writeJSON(w, plan)
}
