package api

import (
	"encoding/json"
	"fmt"
	"math"
	"net/http"
	"path/filepath"
	"sort"
	"strconv"
	"strings"

	"polycarbonate/internal/store"
)

// MCP tools for looking after the library: reviewing match proposals in
// pieces, genres as a list and as something that can be renamed in one go,
// and albums that were split across folders.

func manageTools() []mcpTool {
	return []mcpTool{
		{"list_match_proposals", "The bulk matcher's proposals (which MusicBrainz or Discogs release each unlinked album probably is), filtered and paged: score, tier, the candidate, the reasons for and against, and the tags applying it would change. Apply with api_request POST /api/automatch/apply {source: mb|discogs, releases: [album ids], fill, overwrite, titles}; reject with POST /api/automatch/reject.",
			RoleLibrary, obj(map[string]any{
				"source":    enum("Which source's proposals (default musicbrainz)", "musicbrainz", "discogs"),
				"status":    enum("Only this status (default pending)", "pending", "applied", "rejected", "any"),
				"tier":      str("Only this confidence tier, e.g. high, medium, low"),
				"min_score": map[string]any{"type": "number", "description": "Score at least this (0 to 1)"},
				"max_score": map[string]any{"type": "number", "description": "Score at most this"},
				"query":     str("Album or artist contains this"),
				"limit":     num("Proposals to return (default 20, at most 100)"),
				"offset":    num("Proposals to skip, for paging"),
			}), toolProposals},
		{"list_genres", "Every genre in the library with how many albums carry it (genres come from the files' GENRE tags; an album can have several).",
			RolePlayback, obj(map[string]any{
				"query":      str("Name contains this"),
				"min_albums": num("Only genres on at least this many albums"),
				"sort":       enum("Order (default albums, most first)", "albums", "name"),
				"limit":      num("Rows to return (default 100, at most 500)"),
				"offset":     num("Rows to skip, for paging"),
			}), toolGenres},
		{"rename_genre", "Rename a genre across the library, or fold one into another (rename to a genre that already exists), or drop it (empty 'to'). Writes the GENRE tag of every track on the albums that carry it (any format but APE and WavPack); each write is journalled and can be reverted per album. Starts as a dry run that reports what would change. Works through the albums in batches: call again until 'remaining' is 0.",
			RoleLibrary, obj(map[string]any{
				"from":    str("The genre as it is now (matched ignoring case)"),
				"to":      str("What it should be; empty removes it"),
				"dry_run": map[string]any{"type": "boolean", "description": "Report only (default true). Set false to write."},
				"limit":   num("Albums to write in this call (default 25, at most 100)"),
			}, "from"), toolRenameGenre},
		{"find_split_albums", "Albums that look like one album stored as several (same artist and title in different folders, usually one folder per disc), with whether they can be merged. Merge with api_request POST /api/releases/merge {into, from: [...], dry: true} first to see the file moves, then without dry.",
			RoleLibrary, obj(map[string]any{
				"limit": num("Groups to return (default 30, at most 200)"),
			}), toolSplitAlbums},
		{"find_convertible_albums", "Albums holding lossless audio that is not FLAC (Apple Lossless, WAV, AIFF, Monkey's Audio, WavPack), largest first, with how much space they take. These can be converted to FLAC with convert_album_to_flac. DSD and lossy files are not listed: converting them would not be lossless.",
			RoleLibrary, obj(map[string]any{
				"limit": num("Albums to return (default 50, at most 500)"),
			}), toolConvertible},
		{"convert_album_to_flac", "Convert one album's lossless non-FLAC tracks to FLAC in place (\"01 Title.wav\" becomes \"01 Title.flac\"), carrying over tags and embedded covers. Each new file is checked to decode to exactly the same audio before anything is replaced; if any track fails, the album is left as it was. The originals go to the trash for 14 days. Starts as a dry run that lists each track and, for any that would be skipped (floating-point, 8- or 32-bit, DSD), why. Track ids change; the album id does not.",
			RoleLibrary, obj(map[string]any{
				"id":      num("Album id"),
				"dry_run": map[string]any{"type": "boolean", "description": "Report only (default true). Set false to convert."},
			}, "id"), toolConvert},
	}
}

// folders maps album id to its folder relative to the library root, for
// callers allowed to see how the library is laid out on disk.
func (s *Server) folders(who account) map[int64]string {
	if roleRank(who.role) < roleRank(RoleLibrary) {
		return nil
	}
	rels, err := s.st.ListReleases()
	if err != nil {
		return nil
	}
	root := filepath.Clean(s.sc.Root())
	out := make(map[int64]string, len(rels))
	for i := range rels {
		if rp, err := filepath.Rel(root, rels[i].Dir); err == nil {
			out[rels[i].ID] = filepath.ToSlash(rp)
		}
	}
	return out
}

// albumDetail is what list_albums adds per row when asked for detail.
type albumDetail struct {
	albumRow
	SortName  string `json:"artistSortName,omitempty"`
	MBID      string `json:"musicbrainzId,omitempty"`
	DiscogsID string `json:"discogsId,omitempty"`
	Label     string `json:"label,omitempty"`
	Media     string `json:"media,omitempty"`
	Megabytes int64  `json:"megabytes"`
	Folder    string `json:"folder,omitempty"`
	GroupID   int64  `json:"variantGroup,omitempty"`
}

func detailOf(r *store.Release, folders map[int64]string) albumDetail {
	return albumDetail{albumRow: rowOf(r), SortName: r.AlbumArtistSort, MBID: r.MBID, DiscogsID: r.DiscogsID,
		Label: r.Label, Media: r.Media, Megabytes: r.TotalBytes >> 20, Folder: folders[r.ID], GroupID: r.GroupID}
}

func toolProposals(s *Server, who account, args json.RawMessage) (any, error) {
	var in struct {
		Source, Status, Tier, Query string
		MinScore                    float64 `json:"min_score"`
		MaxScore                    float64 `json:"max_score"`
		Limit, Offset               int
	}
	if err := json.Unmarshal(args, &in); err != nil {
		return nil, fmt.Errorf("bad arguments: %v", err)
	}
	src := "mb"
	if in.Source == "discogs" {
		src = "discogs"
	}
	var data struct {
		Job   map[string]any `json:"job"`
		Items []struct {
			Release *store.Release `json:"release"`
			Score   float64        `json:"score"`
			Tier    string         `json:"tier"`
			Status  string         `json:"status"`
			Summary amSummary      `json:"summary"`
		} `json:"items"`
		Unlinked int `json:"unlinked"`
	}
	if err := s.apiGet(who, "/api/automatch?source="+src, &data); err != nil {
		return nil, err
	}
	status := in.Status
	if status == "" {
		status = "pending"
	}
	byTier, byStatus := map[string]int{}, map[string]int{}
	type change struct {
		Tag string `json:"tag"`
		Now string `json:"now,omitempty"`
		New string `json:"new"`
	}
	type row struct {
		AlbumID      int64          `json:"albumId"`
		Artist       string         `json:"artist"`
		Album        string         `json:"album"`
		Year         int            `json:"year,omitempty"`
		Tracks       int            `json:"tracks"`
		Score        float64        `json:"score"`
		Tier         string         `json:"tier"`
		Status       string         `json:"status"`
		Match        map[string]any `json:"match,omitempty"`
		Reasons      []string       `json:"reasons,omitempty"`
		Flags        []string       `json:"flags,omitempty"`
		Changes      []change       `json:"wouldChange,omitempty"`
		TitleChanges int            `json:"trackTitlesThatDiffer,omitempty"`
		TitleSample  [][2]string    `json:"titleExamples,omitempty"`
	}
	var rows []row
	matched := 0
	limit, off := clampInt(in.Limit, 20, 1, 100), max(0, in.Offset)
	for _, it := range data.Items {
		if it.Release == nil {
			continue
		}
		byTier[it.Tier]++
		byStatus[it.Status]++
		switch {
		case status != "any" && it.Status != status,
			in.Tier != "" && !strings.EqualFold(it.Tier, in.Tier),
			in.MinScore != 0 && it.Score < in.MinScore,
			in.MaxScore != 0 && it.Score > in.MaxScore,
			in.Query != "" && !strings.Contains(fold(it.Release.AlbumArtist+" "+it.Release.Album), fold(in.Query)):
			continue
		}
		matched++
		if matched <= off || len(rows) >= limit {
			continue
		}
		r := row{AlbumID: it.Release.ID, Artist: it.Release.AlbumArtist, Album: it.Release.Album, Year: it.Release.Year,
			Tracks: it.Release.TrackCount, Score: math.Round(it.Score*100) / 100, Tier: it.Tier, Status: it.Status,
			Reasons: it.Summary.Reasons, Flags: it.Summary.Flags, TitleChanges: len(it.Summary.TitleChanges)}
		if c := it.Summary.Cand; c != nil {
			m := map[string]any{"id": c.ID, "title": c.Title, "artist": c.Artist, "tracks": c.Tracks}
			for k, v := range map[string]string{"date": c.Date, "country": c.Country, "label": c.Label, "catno": c.CatNo, "format": c.Format, "url": c.URL, "note": c.Note} {
				if v != "" {
					m[k] = v
				}
			}
			r.Match = m
		}
		for i, ch := range it.Summary.Changes {
			if i >= 14 {
				break
			}
			r.Changes = append(r.Changes, change{ch.Key, ch.Cur, ch.New})
		}
		for i, tc := range it.Summary.TitleChanges {
			if i >= 4 {
				break
			}
			r.TitleSample = append(r.TitleSample, tc)
		}
		rows = append(rows, r)
	}
	if rows == nil {
		rows = []row{}
	}
	return map[string]any{"source": src, "job": data.Job, "albumsWithoutLink": data.Unlinked,
		"allProposalsByTier": byTier, "allProposalsByStatus": byStatus,
		"matched": matched, "offset": off, "proposals": rows}, nil
}

// splitGenres breaks a GENRE value the way the library's scanner does.
func splitGenres(v string) []string {
	var out []string
	for _, g := range strings.FieldsFunc(v, func(r rune) bool { return r == ';' || r == ',' || r == '/' }) {
		if g = strings.TrimSpace(g); g != "" {
			out = append(out, g)
		}
	}
	return out
}

func toolGenres(s *Server, who account, args json.RawMessage) (any, error) {
	var in struct {
		Query, Sort   string
		MinAlbums     int `json:"min_albums"`
		Limit, Offset int
	}
	if err := json.Unmarshal(args, &in); err != nil {
		return nil, fmt.Errorf("bad arguments: %v", err)
	}
	rels, err := s.mcpReleases(who)
	if err != nil {
		return nil, err
	}
	type g struct {
		Name   string `json:"name"`
		Albums int    `json:"albums"`
	}
	count := map[string]int{}
	none := 0
	for i := range rels {
		gs := splitGenres(rels[i].Genre)
		if len(gs) == 0 {
			none++
		}
		for _, name := range gs {
			count[name]++
		}
	}
	var list []g
	for name, n := range count {
		if n >= in.MinAlbums && (in.Query == "" || strings.Contains(fold(name), fold(in.Query))) {
			list = append(list, g{name, n})
		}
	}
	sort.Slice(list, func(i, j int) bool {
		if in.Sort != "name" && list[i].Albums != list[j].Albums {
			return list[i].Albums > list[j].Albums
		}
		return fold(list[i].Name) < fold(list[j].Name)
	})
	limit, off := clampInt(in.Limit, 100, 1, 500), max(0, in.Offset)
	rows := []g{}
	for i := off; i < len(list) && len(rows) < limit; i++ {
		rows = append(rows, list[i])
	}
	return map[string]any{"distinctGenres": len(count), "albumsWithoutGenre": none, "matched": len(list), "offset": off, "genres": rows,
		"note": "names differing only in case or spelling are separate genres here; rename_genre folds one into another"}, nil
}

func toolRenameGenre(s *Server, who account, args json.RawMessage) (any, error) {
	in := struct {
		From, To string
		DryRun   *bool `json:"dry_run"`
		Limit    int
	}{}
	if err := json.Unmarshal(args, &in); err != nil {
		return nil, fmt.Errorf("bad arguments: %v", err)
	}
	from, to := strings.TrimSpace(in.From), strings.TrimSpace(in.To)
	if from == "" {
		return nil, fmt.Errorf("from is required")
	}
	if from == to {
		return nil, fmt.Errorf("from and to are the same")
	}
	if strings.ContainsAny(to, ";,/") {
		return nil, fmt.Errorf("a genre name can't contain ; , or / (those separate genres)")
	}
	dry := in.DryRun == nil || *in.DryRun
	rels, err := s.mcpReleases(who)
	if err != nil {
		return nil, err
	}
	var hit []*store.Release
	for i := range rels {
		for _, g := range splitGenres(rels[i].Genre) {
			if strings.EqualFold(g, from) {
				hit = append(hit, &rels[i])
				break
			}
		}
	}
	if len(hit) == 0 {
		return nil, fmt.Errorf("no album has the genre %q (see list_genres)", from)
	}
	what := fmt.Sprintf("%q becomes %q", from, to)
	if to == "" {
		what = fmt.Sprintf("%q is removed", from)
	}
	if dry {
		rows := []albumRow{}
		notFlac := 0
		for i, r := range hit {
			writable := false
			for _, c := range strings.Split(fold(r.Codecs), ";") {
				switch strings.TrimSpace(c) {
				case "flac", "mp3", "opus", "vorbis", "pcm":
					writable = true
				}
			}
			if !writable {
				notFlac++
			}
			if i < 40 {
				rows = append(rows, rowOf(r))
			}
		}
		return map[string]any{"dryRun": true, "change": what, "albums": len(hit), "albumsThatCantBeWritten": notFlac,
			"sample": rows, "note": "nothing was written. Call again with dry_run false to write; tracks in APE or WavPack files can't be written, and a library-level token writes only on albums its account owns."}, nil
	}

	type skip struct {
		AlbumID int64  `json:"albumId"`
		Album   string `json:"album"`
		Why     string `json:"why"`
	}
	limit := clampInt(in.Limit, 25, 1, 100)
	written, tracksWritten, tried := 0, 0, 0
	skipped := []skip{}
	for _, r := range hit {
		if tried >= limit {
			break
		}
		tried++
		path := "/api/releases/" + strconv.FormatInt(r.ID, 10) + "/tags"
		var cur struct {
			Tracks []struct {
				ID       int64       `json:"id"`
				Editable bool        `json:"editable"`
				Tags     [][2]string `json:"tags"`
			} `json:"tracks"`
		}
		if err := s.apiGet(who, path, &cur); err != nil {
			skipped = append(skipped, skip{r.ID, r.Album, err.Error()})
			continue
		}
		type edit struct {
			ID  int64               `json:"id"`
			Set map[string][]string `json:"set"`
		}
		var edits []edit
		for _, t := range cur.Tracks {
			if !t.Editable {
				continue
			}
			var next []string
			seen := map[string]bool{}
			found := false
			for _, kv := range t.Tags {
				if !strings.EqualFold(kv[0], "GENRE") {
					continue
				}
				for _, g := range splitGenres(kv[1]) {
					if strings.EqualFold(g, from) {
						found = true
						g = to
					}
					if g != "" && !seen[fold(g)] {
						seen[fold(g)] = true
						next = append(next, g)
					}
				}
			}
			if found {
				if next == nil {
					next = []string{}
				}
				edits = append(edits, edit{t.ID, map[string][]string{"GENRE": next}})
			}
		}
		if len(edits) == 0 {
			skipped = append(skipped, skip{r.ID, r.Album, "no writable track carries it (APE and WavPack files can't be written)"})
			continue
		}
		body, _ := json.Marshal(map[string]any{"tracks": edits})
		if code, reply := s.apiCall(who, http.MethodPut, path, body); code != http.StatusOK {
			var e struct {
				Error string `json:"error"`
			}
			json.Unmarshal(reply, &e)
			skipped = append(skipped, skip{r.ID, r.Album, fmt.Sprintf("%s (HTTP %d)", e.Error, code)})
			continue
		}
		written++
		tracksWritten += len(edits)
	}
	return map[string]any{"change": what, "albumsWritten": written, "tracksWritten": tracksWritten, "skipped": skipped,
		"remaining": len(hit) - tried,
		"note":      "skipped albums still carry the old genre and will be offered again; if 'remaining' is not 0, call again"}, nil
}

func toolSplitAlbums(s *Server, who account, args json.RawMessage) (any, error) {
	var in struct {
		Limit int `json:"limit"`
	}
	json.Unmarshal(args, &in)
	rels, err := s.mcpReleases(who)
	if err != nil {
		return nil, err
	}
	var tracks []store.TrackRow
	if err := s.apiGet(who, "/api/tracks?names=tagged", &tracks); err != nil {
		return nil, err
	}
	type slot struct {
		disc, no int
		suffix   string
	}
	slots := map[int64][]slot{}
	for i := range tracks {
		slots[tracks[i].ReleaseID] = append(slots[tracks[i].ReleaseID], slot{max(1, tracks[i].Disc), tracks[i].TrackNo, tracks[i].TrackLabel}) // (no disc number = disc one)
	}
	folders := s.folders(who)
	groups := map[string][]*store.Release{}
	for i := range rels {
		r := &rels[i]
		if r.Album == "" {
			continue
		}
		k := normName(r.AlbumArtist) + "\t" + normName(r.Album)
		groups[k] = append(groups[k], r)
	}
	type part struct {
		AlbumID int64  `json:"albumId"`
		Folder  string `json:"folder,omitempty"`
		Tracks  int    `json:"tracks"`
		Discs   []int  `json:"discs"`
		Owner   string `json:"owner,omitempty"`
	}
	type group struct {
		Artist    string `json:"artist"`
		Album     string `json:"album"`
		Parts     []part `json:"parts"`
		Mergeable bool   `json:"mergeable"`
		Why       string `json:"why,omitempty"`
		Into      int64  `json:"suggestedInto,omitempty"`
	}
	var out []group
	for _, members := range groups {
		if len(members) < 2 {
			continue
		}
		// Copies already grouped as variants of one another are accounted for.
		grouped := members[0].GroupID != 0
		for _, m := range members {
			grouped = grouped && m.GroupID == members[0].GroupID
		}
		if grouped {
			continue
		}
		g := group{Artist: members[0].AlbumArtist, Album: members[0].Album, Mergeable: true}
		taken := map[slot]bool{}
		sort.Slice(members, func(i, j int) bool { return members[i].ID < members[j].ID })
		firstDisc := 1 << 30
		for _, m := range members {
			discs := map[int]bool{}
			for _, sl := range slots[m.ID] {
				discs[sl.disc] = true
				if sl.no != 0 && taken[sl] {
					g.Mergeable, g.Why = false, "the same disc and track numbers are in more than one of them: these are copies (variants), not parts"
				}
				taken[sl] = true
			}
			p := part{AlbumID: m.ID, Folder: folders[m.ID], Tracks: m.TrackCount, Owner: m.Owner}
			for d := range discs {
				p.Discs = append(p.Discs, d)
			}
			sort.Ints(p.Discs)
			if len(p.Discs) > 0 && p.Discs[0] < firstDisc {
				firstDisc, g.Into = p.Discs[0], m.ID
			}
			g.Parts = append(g.Parts, p)
		}
		if !g.Mergeable {
			g.Into = 0
		}
		out = append(out, g)
	}
	sort.Slice(out, func(i, j int) bool {
		if out[i].Mergeable != out[j].Mergeable {
			return out[i].Mergeable
		}
		return fold(out[i].Artist+out[i].Album) < fold(out[j].Artist+out[j].Album)
	})
	total, mergeable := len(out), 0
	for _, g := range out {
		if g.Mergeable {
			mergeable++
		}
	}
	if limit := clampInt(in.Limit, 30, 1, 200); len(out) > limit {
		out = out[:limit]
	}
	if out == nil {
		out = []group{}
	}
	return map[string]any{"groups": total, "mergeable": mergeable, "shown": len(out), "albums": out}, nil
}

func toolConvertible(s *Server, who account, args json.RawMessage) (any, error) {
	var in struct {
		Limit int `json:"limit"`
	}
	json.Unmarshal(args, &in)
	var out struct {
		Albums    []convertibleAlbum `json:"albums"`
		Megabytes int64              `json:"megabytes"`
	}
	if err := s.apiGet(who, "/api/convertible", &out); err != nil {
		return nil, err
	}
	limit := in.Limit
	if limit <= 0 {
		limit = 50
	}
	limit = min(limit, 500, len(out.Albums))
	return map[string]any{"albums": len(out.Albums), "megabytes": out.Megabytes, "shown": limit, "list": out.Albums[:limit]}, nil
}

func toolConvert(s *Server, who account, args json.RawMessage) (any, error) {
	in := struct {
		ID     int64 `json:"id"`
		DryRun *bool `json:"dry_run"`
	}{}
	if err := json.Unmarshal(args, &in); err != nil || in.ID == 0 {
		return nil, fmt.Errorf("give the album's id")
	}
	dry := in.DryRun == nil || *in.DryRun
	body, _ := json.Marshal(map[string]any{"dry": dry})
	code, resp := s.apiCall(who, http.MethodPost, fmt.Sprintf("/api/releases/%d/convert", in.ID), body)
	var out map[string]any
	json.Unmarshal(resp, &out)
	if code != http.StatusOK {
		msg, _ := out["error"].(string)
		if msg == "" {
			msg = http.StatusText(code)
		}
		return nil, fmt.Errorf("%s (HTTP %d)", msg, code)
	}
	delete(out, "release") // (get_album has it)
	if dry {
		out["note"] = "nothing was changed. Call again with dry_run false to convert."
	}
	return out, nil
}
