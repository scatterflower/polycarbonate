package api

import (
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"strconv"
	"strings"

	"polycarbonate/internal/store"
)

// Per-account data: /api/me/settings, /api/me/library, /api/me/playlists.
// Every signed-in account, including playback-only ones, may read and change
// its own. Nothing here can reach another account's data: every query is keyed
// on the caller's id.

const (
	maxPlaylistName  = 200
	maxPlaylistBatch = 20000
	maxSettingValue  = 64 << 10
)

func (s *Server) userDataRoutes() {
	s.route("GET /api/me/settings", s.getMySettings)
	s.route("PUT /api/me/settings", s.putMySettings)
	s.route("GET /api/me/library", s.getMyLibrary)
	s.route("POST /api/me/library", s.setMyLibrary)
	s.route("GET /api/me/names", s.getMyNames)
	s.route("PUT /api/me/names", s.setMyName)
	s.route("GET /api/me/playlists", s.listPlaylists)
	s.route("POST /api/me/playlists", s.createPlaylist)
	s.route("GET /api/me/playlists/{id}", s.getPlaylist)
	s.route("PATCH /api/me/playlists/{id}", s.renamePlaylist)
	s.route("DELETE /api/me/playlists/{id}", s.deletePlaylist)
	s.route("POST /api/me/playlists/{id}/items", s.addPlaylistItems)
	s.route("PUT /api/me/playlists/{id}/items", s.orderPlaylistItems)
	s.route("GET /api/me/playlists/{id}/export", s.exportPlaylist)
	s.route("POST /api/me/playlists/import", s.importPlaylist)
}

func userDataErr(w http.ResponseWriter, err error) {
	if errors.Is(err, store.ErrNotFound) {
		httpErr(w, http.StatusNotFound, fmt.Errorf("no such playlist"))
		return
	}
	httpErr(w, http.StatusInternalServerError, err)
}

func readBody(r *http.Request, v any) error {
	return json.NewDecoder(http.MaxBytesReader(nil, r.Body, 4<<20)).Decode(v)
}

// --- settings ---

func (s *Server) getMySettings(w http.ResponseWriter, r *http.Request) {
	m, err := s.st.UserSettings(caller(r).id)
	if err != nil {
		httpErr(w, http.StatusInternalServerError, err)
		return
	}
	writeJSON(w, m)
}

// putMySettings merges {"key": "value" | null}; null removes a key.
func (s *Server) putMySettings(w http.ResponseWriter, r *http.Request) {
	var in map[string]*string
	if err := readBody(r, &in); err != nil {
		httpErr(w, http.StatusBadRequest, fmt.Errorf("expected an object of string values"))
		return
	}
	for k, v := range in {
		if k == "" || len(k) > 100 || (v != nil && len(*v) > maxSettingValue) {
			httpErr(w, http.StatusBadRequest, fmt.Errorf("setting %q is too large", k))
			return
		}
	}
	if err := s.st.SetUserSettings(caller(r).id, in); err != nil {
		httpErr(w, http.StatusInternalServerError, err)
		return
	}
	s.getMySettings(w, r)
}

// --- personal library ---

func (s *Server) getMyLibrary(w http.ResponseWriter, r *http.Request) {
	lib, err := s.st.Library(caller(r).id)
	if err != nil {
		httpErr(w, http.StatusInternalServerError, err)
		return
	}
	// A saved artist is saved under every name they go by: the list carries
	// each form, so it matches whichever one the catalog is showing.
	view := s.names(r)
	seen := map[string]bool{}
	var artists []string
	for _, a := range lib.Artists {
		for _, name := range view.artistForms(view.canonical(a)) {
			if !seen[foldName(name)] {
				seen[foldName(name)] = true
				artists = append(artists, name)
			}
		}
	}
	if artists != nil {
		lib.Artists = artists
	}
	writeJSON(w, lib)
}

// setMyLibrary saves or removes one album, track or artist:
// {"kind": "album"|"track"|"artist", "id": 12 | "name": "...", "on": true}.
func (s *Server) setMyLibrary(w http.ResponseWriter, r *http.Request) {
	var in struct {
		Kind string `json:"kind"`
		ID   int64  `json:"id"`
		Name string `json:"name"`
		On   bool   `json:"on"`
	}
	if err := readBody(r, &in); err != nil {
		httpErr(w, http.StatusBadRequest, err)
		return
	}
	var ref string
	var err error
	switch in.Kind {
	case "album":
		ref, err = s.st.ReleaseDir(in.ID)
	case "track":
		ref, err = s.st.TrackPath(in.ID)
	case "artist":
		ref = strings.TrimSpace(in.Name)
	default:
		httpErr(w, http.StatusBadRequest, fmt.Errorf("kind must be album, track or artist"))
		return
	}
	if err != nil || ref == "" {
		httpErr(w, http.StatusNotFound, fmt.Errorf("no such %s", in.Kind))
		return
	}
	if in.Kind == "artist" {
		// Filed under the artist's original name; removing clears every form
		// (one may have been saved before the pairing was known).
		view := s.names(r)
		canon := view.canonical(ref)
		for _, name := range view.artistForms(canon) {
			if name != canon || !in.On {
				s.st.SetLibrary(caller(r).id, "artist", name, false)
			}
		}
		ref = canon
	}
	if err := s.st.SetLibrary(caller(r).id, in.Kind, ref, in.On); err != nil {
		httpErr(w, http.StatusInternalServerError, err)
		return
	}
	s.getMyLibrary(w, r)
}

// --- which form of a name to show, for one artist, album or track ---

// GET /api/me/names: the account's choices, {artists: {name: form}, albums:
// {id: form}, tracks: {id: form}}.
func (s *Server) getMyNames(w http.ResponseWriter, r *http.Request) {
	list, err := s.st.NameOverrides(caller(r).id)
	if err != nil {
		httpErr(w, http.StatusInternalServerError, err)
		return
	}
	artists, albums, tracks := map[string]string{}, map[string]string{}, map[string]string{}
	for _, o := range list {
		switch {
		case o.Kind == "artist":
			artists[o.Ref] = o.Form
		case o.Kind == "album" && o.ID != 0:
			albums[strconv.FormatInt(o.ID, 10)] = o.Form
		case o.Kind == "track" && o.ID != 0:
			tracks[strconv.FormatInt(o.ID, 10)] = o.Form
		}
	}
	writeJSON(w, map[string]any{"artists": artists, "albums": albums, "tracks": tracks})
}

// PUT /api/me/names: {kind: album|track|artist, id or name, form}. Shows
// that one thing in the given form (original, translated or tagged) whatever
// the account's general choice; an empty form goes back to the general choice.
// An album's choice covers its title and its tracks' titles; an artist's
// covers the name wherever it appears and every title on the artist's albums.
// The narrower choice wins (track, then album, then artist).
func (s *Server) setMyName(w http.ResponseWriter, r *http.Request) {
	var in struct {
		Kind string `json:"kind"`
		ID   int64  `json:"id"`
		Name string `json:"name"`
		Form string `json:"form"`
	}
	if err := readBody(r, &in); err != nil {
		httpErr(w, http.StatusBadRequest, err)
		return
	}
	if in.Form != "" && !validForm(in.Form) {
		httpErr(w, http.StatusBadRequest, fmt.Errorf("form must be original, translated, tagged or empty"))
		return
	}
	var ref string
	var err error
	switch in.Kind {
	case "album":
		ref, err = s.st.ReleaseDir(in.ID)
	case "track":
		ref, err = s.st.TrackPath(in.ID)
	case "artist":
		ref = strings.TrimSpace(in.Name)
	default:
		httpErr(w, http.StatusBadRequest, fmt.Errorf("kind must be album, track or artist"))
		return
	}
	if err != nil || ref == "" {
		httpErr(w, http.StatusNotFound, fmt.Errorf("no such %s", in.Kind))
		return
	}
	uid := caller(r).id
	if in.Kind == "artist" { // kept under one name, whichever was given
		view := s.names(r)
		canon := view.canonical(ref)
		for _, name := range view.artistForms(canon) {
			if name != canon {
				s.st.SetNameOverride(uid, "artist", name, "")
			}
		}
		ref = canon
	}
	if err := s.st.SetNameOverride(uid, in.Kind, ref, in.Form); err != nil {
		httpErr(w, http.StatusInternalServerError, err)
		return
	}
	s.getMyNames(w, r)
}

// --- playlists ---

func playlistID(r *http.Request) (int64, bool) {
	id, err := strconv.ParseInt(r.PathValue("id"), 10, 64)
	return id, err == nil
}

func cleanPlaylistName(n string) (string, error) {
	n = strings.TrimSpace(n)
	if n == "" {
		return "", fmt.Errorf("a playlist needs a name")
	}
	if len(n) > maxPlaylistName {
		return "", fmt.Errorf("that name is too long")
	}
	return n, nil
}

func (s *Server) listPlaylists(w http.ResponseWriter, r *http.Request) {
	ps, err := s.st.Playlists(caller(r).id)
	if err != nil {
		httpErr(w, http.StatusInternalServerError, err)
		return
	}
	writeJSON(w, ps)
}

// playlistSource is what can be put into a playlist: tracks, whole albums, or both.
type playlistSource struct {
	Tracks []int64 `json:"tracks"`
	Albums []int64 `json:"albums"`
}

func (s *Server) sourcePaths(in playlistSource) ([]string, error) {
	var paths []string
	for _, rid := range in.Albums {
		ps, err := s.st.ReleaseTrackPaths(rid)
		if err != nil {
			return nil, err
		}
		paths = append(paths, ps...)
	}
	ps, err := s.st.TrackPaths(in.Tracks)
	if err != nil {
		return nil, err
	}
	paths = append(paths, ps...)
	if len(paths) > maxPlaylistBatch {
		return nil, fmt.Errorf("too many tracks at once")
	}
	return paths, nil
}

// createPlaylist: {"name": "...", "tracks": [...], "albums": [...]}.
func (s *Server) createPlaylist(w http.ResponseWriter, r *http.Request) {
	var in struct {
		Name string `json:"name"`
		playlistSource
	}
	if err := readBody(r, &in); err != nil {
		httpErr(w, http.StatusBadRequest, err)
		return
	}
	name, err := cleanPlaylistName(in.Name)
	if err != nil {
		httpErr(w, http.StatusBadRequest, err)
		return
	}
	paths, err := s.sourcePaths(in.playlistSource)
	if err != nil {
		httpErr(w, http.StatusBadRequest, err)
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
	writeJSON(w, map[string]any{"id": id, "name": name, "added": len(paths)})
}

func (s *Server) getPlaylist(w http.ResponseWriter, r *http.Request) {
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
	view := s.names(r)
	for i := range items {
		view.trackRow(&items[i].TrackRow)
	}
	writeJSON(w, map[string]any{"id": id, "name": name, "items": items})
}

func (s *Server) renamePlaylist(w http.ResponseWriter, r *http.Request) {
	id, ok := playlistID(r)
	var in struct {
		Name string `json:"name"`
	}
	if !ok || readBody(r, &in) != nil {
		httpErr(w, http.StatusBadRequest, fmt.Errorf("bad request"))
		return
	}
	name, err := cleanPlaylistName(in.Name)
	if err != nil {
		httpErr(w, http.StatusBadRequest, err)
		return
	}
	if err := s.st.RenamePlaylist(caller(r).id, id, name); err != nil {
		userDataErr(w, err)
		return
	}
	writeJSON(w, map[string]any{"id": id, "name": name})
}

func (s *Server) deletePlaylist(w http.ResponseWriter, r *http.Request) {
	id, ok := playlistID(r)
	if !ok {
		userDataErr(w, store.ErrNotFound)
		return
	}
	if err := s.st.DeletePlaylist(caller(r).id, id); err != nil {
		userDataErr(w, err)
		return
	}
	writeJSON(w, map[string]any{"ok": true})
}

func (s *Server) addPlaylistItems(w http.ResponseWriter, r *http.Request) {
	id, ok := playlistID(r)
	var in playlistSource
	if !ok || readBody(r, &in) != nil {
		httpErr(w, http.StatusBadRequest, fmt.Errorf("bad request"))
		return
	}
	paths, err := s.sourcePaths(in)
	if err != nil {
		httpErr(w, http.StatusBadRequest, err)
		return
	}
	n, err := s.st.AddToPlaylist(caller(r).id, id, paths)
	if err != nil {
		userDataErr(w, err)
		return
	}
	writeJSON(w, map[string]any{"added": n})
}

// orderPlaylistItems: {"order": [itemId, ...]} is the playlist's new contents,
// in order. Entries left out are removed.
func (s *Server) orderPlaylistItems(w http.ResponseWriter, r *http.Request) {
	id, ok := playlistID(r)
	var in struct {
		Order []int64 `json:"order"`
	}
	if !ok || readBody(r, &in) != nil {
		httpErr(w, http.StatusBadRequest, fmt.Errorf("bad request"))
		return
	}
	if err := s.st.SetPlaylistOrder(caller(r).id, id, in.Order); err != nil {
		userDataErr(w, err)
		return
	}
	writeJSON(w, map[string]any{"ok": true})
}
