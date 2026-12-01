package api

import (
	"encoding/json"
	"fmt"
	"net/http"
	"sort"
	"strconv"
	"strings"
	"time"

	"polycarbonate/internal/store"
)

type variantGroupOut struct {
	GID       int64                 `json:"gid"`       // 0 = unconfirmed candidate
	Confirmed bool                  `json:"confirmed"` // persisted (user-confirmed) group
	Title     string                `json:"title"`
	Artist    string                `json:"artist"`
	PrimaryID int64                 `json:"primaryId"`
	Members   []store.VariantMember `json:"members"`
}

func isLossless(codecs string) bool {
	c := strings.ToLower(codecs)
	for _, x := range []string{"flac", "alac", "wav", "aiff", "aif", "ape", "wavpack", "tak", "dsd", "dsf"} {
		if strings.Contains(c, x) {
			return true
		}
	}
	return false
}

// primaryScore ranks a candidate's default-primary suitability: lossless and
// higher-resolution wins, with bytes/art as tiebreaks toward the fuller copy.
func primaryScore(m store.VariantMember) int {
	s := 0
	if isLossless(m.Codecs) {
		s += 100000
	}
	s += m.MaxBits * 1000
	s += m.SampleRate / 100
	if m.HasArt {
		s += 500
	}
	s += int(m.TotalBytes >> 20) // MiB
	return s
}

func setGroupTitle(g *variantGroupOut) {
	for _, m := range g.Members {
		if m.ReleaseID == g.PrimaryID {
			g.Title, g.Artist = m.Album, m.AlbumArtist
			return
		}
	}
	if len(g.Members) > 0 {
		g.Title, g.Artist = g.Members[0].Album, g.Members[0].AlbumArtist
	}
}

// listVariants returns confirmed variant groups plus auto-detected candidates
// (releases sharing a folded artist+album key), each with comparison data.
func (s *Server) listVariants(w http.ResponseWriter, r *http.Request) {
	members, err := s.st.VariantMembers()
	if err != nil {
		httpErr(w, 500, err)
		return
	}
	confirmed, err := s.st.ListConfirmedGroups()
	if err != nil {
		httpErr(w, 500, err)
		return
	}
	byDir := make(map[string]store.VariantMember, len(members))
	for _, m := range members {
		byDir[m.Dir] = m
	}

	inGroup := map[string]bool{}
	out := []variantGroupOut{}
	for gid, g := range confirmed {
		grp := variantGroupOut{GID: gid, Confirmed: true}
		for _, d := range g.Dirs {
			m, ok := byDir[d]
			if !ok {
				continue // release vanished since it was confirmed
			}
			inGroup[d] = true
			grp.Members = append(grp.Members, m)
			if d == g.PrimaryDir {
				grp.PrimaryID = m.ReleaseID
			}
		}
		if len(grp.Members) == 0 {
			continue
		}
		if grp.PrimaryID == 0 {
			grp.PrimaryID = grp.Members[0].ReleaseID
		}
		setGroupTitle(&grp)
		out = append(out, grp)
	}

	// Candidates: releases not already in a confirmed group, sharing a key.
	cand := map[string][]store.VariantMember{}
	for _, m := range members {
		if inGroup[m.Dir] {
			continue
		}
		cand[store.VariantKey(m.AlbumArtist, m.Album)] = append(cand[store.VariantKey(m.AlbumArtist, m.Album)], m)
	}
	for _, ms := range cand {
		if len(ms) < 2 {
			continue
		}
		grp := variantGroupOut{Members: ms, PrimaryID: ms[0].ReleaseID}
		best := ms[0]
		for _, m := range ms[1:] {
			if primaryScore(m) > primaryScore(best) {
				best = m
			}
		}
		grp.PrimaryID = best.ReleaseID
		setGroupTitle(&grp)
		out = append(out, grp)
	}

	sort.Slice(out, func(i, j int) bool {
		if out[i].Confirmed != out[j].Confirmed {
			return out[i].Confirmed // confirmed groups first
		}
		if c := strings.Compare(strings.ToLower(out[i].Artist), strings.ToLower(out[j].Artist)); c != 0 {
			return c < 0
		}
		return strings.ToLower(out[i].Title) < strings.ToLower(out[j].Title)
	})
	writeJSON(w, out)
}

// confirmVariant persists a user-confirmed group from release ids.
func (s *Server) confirmVariant(w http.ResponseWriter, r *http.Request) {
	var req struct {
		IDs       []int64 `json:"ids"`
		PrimaryID int64   `json:"primaryId"`
	}
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
		httpErr(w, 400, err)
		return
	}
	if len(req.IDs) < 2 {
		httpErr(w, 400, fmt.Errorf("a group needs at least two releases"))
		return
	}
	var dirs []string
	var primaryDir string
	for _, id := range req.IDs {
		dir, err := s.st.ReleaseDir(id)
		if err != nil {
			httpErr(w, 400, fmt.Errorf("release %d not found", id))
			return
		}
		dirs = append(dirs, dir)
		if id == req.PrimaryID {
			primaryDir = dir
		}
	}
	if primaryDir == "" {
		primaryDir = dirs[0]
	}
	gid, err := s.st.CreateVariantGroup(dirs, primaryDir, time.Now().Unix())
	if err != nil {
		httpErr(w, 500, err)
		return
	}
	writeJSON(w, map[string]any{"gid": gid})
}

func (s *Server) dissolveVariant(w http.ResponseWriter, r *http.Request) {
	gid, err := strconv.ParseInt(r.PathValue("gid"), 10, 64)
	if err != nil {
		httpErr(w, 400, fmt.Errorf("bad gid"))
		return
	}
	if err := s.st.DissolveVariantGroup(gid); err != nil {
		httpErr(w, 500, err)
		return
	}
	writeJSON(w, map[string]bool{"ok": true})
}
