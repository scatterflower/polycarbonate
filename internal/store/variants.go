package store

import (
	"database/sql"
	"strings"
	"unicode"
)

// VariantMember is one release's summary for side-by-side variant comparison:
// provenance, format, and (when analyzed) album-level quality aggregates.
type VariantMember struct {
	ReleaseID      int64    `json:"releaseId"`
	Dir            string   `json:"-"`
	Source         string   `json:"source"`
	Album          string   `json:"album"`
	AlbumArtist    string   `json:"albumArtist"`
	Year           int      `json:"year"`
	Codecs         string   `json:"codecs"`
	Media          string   `json:"media"`
	Label          string   `json:"label"`
	TrackCount     int      `json:"trackCount"`
	TotalMs        int64    `json:"totalMs"`
	TotalBytes     int64    `json:"totalBytes"`
	HasArt         bool     `json:"hasArt"`
	MinBits        int      `json:"minBits"`
	MaxBits        int      `json:"maxBits"`
	SampleRate     int      `json:"sampleRate"` // highest among tracks
	AnalyzedTracks int      `json:"analyzedTracks"`
	AvgDR          *float64 `json:"avgDr"`
	AvgLUFS        *float64 `json:"avgLufs"`
	MaxTruePeakDb  *float64 `json:"maxTruePeakDb"`
	MinCutoffHz    *float64 `json:"minCutoffHz"`
}

// VariantKey folds artist+album into a loose match key (lowercased letters and
// digits only) used to propose candidate variant groups.
func VariantKey(artist, album string) string {
	fold := func(s string) string {
		var b strings.Builder
		for _, r := range s {
			if unicode.IsLetter(r) || unicode.IsDigit(r) {
				b.WriteRune(unicode.ToLower(r))
			}
		}
		return b.String()
	}
	return fold(artist) + "\x00" + fold(album)
}

// VariantMembers returns one summary row per release.
func (s *Store) VariantMembers() ([]VariantMember, error) {
	rows, err := s.db.Query(`
		SELECT r.id, r.dir, r.source, r.album, r.album_artist, r.year, r.codecs, r.media, r.label,
		       r.track_count, r.total_ms, r.total_bytes, r.art,
		       MIN(t.bits), MAX(t.bits), MAX(t.sample_rate),
		       COUNT(a.path), AVG(a.dr), AVG(a.lufs), MAX(a.true_peak_db), MIN(a.cutoff_hz)
		FROM release r
		JOIN track t ON t.release_id = r.id
		LEFT JOIN analysis a ON a.path = t.path
		GROUP BY r.id
		ORDER BY r.is_various, r.sort_key, r.year`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []VariantMember
	for rows.Next() {
		var m VariantMember
		var art string
		var minB, maxB, maxSR sql.NullInt64
		var dr, lufs, tp, cut sql.NullFloat64
		if err := rows.Scan(&m.ReleaseID, &m.Dir, &m.Source, &m.Album, &m.AlbumArtist, &m.Year,
			&m.Codecs, &m.Media, &m.Label, &m.TrackCount, &m.TotalMs, &m.TotalBytes, &art,
			&minB, &maxB, &maxSR, &m.AnalyzedTracks, &dr, &lufs, &tp, &cut); err != nil {
			return nil, err
		}
		m.HasArt = art != ""
		m.MinBits, m.MaxBits, m.SampleRate = int(minB.Int64), int(maxB.Int64), int(maxSR.Int64)
		m.AvgDR, m.AvgLUFS, m.MaxTruePeakDb, m.MinCutoffHz = nullF(dr), nullF(lufs), nullF(tp), nullF(cut)
		out = append(out, m)
	}
	return out, rows.Err()
}

func nullF(n sql.NullFloat64) *float64 {
	if n.Valid {
		v := n.Float64
		return &v
	}
	return nil
}

// --- confirmed variant groups (persistent, keyed by directory) ---

type ConfirmedGroup struct {
	GID        int64
	PrimaryDir string
	Dirs       []string
}

func (s *Store) ListConfirmedGroups() (map[int64]*ConfirmedGroup, error) {
	rows, err := s.db.Query(`SELECT g.gid, g.primary_dir, m.dir
		FROM variant_group g JOIN variant_member m ON m.gid = g.gid`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	groups := map[int64]*ConfirmedGroup{}
	for rows.Next() {
		var gid int64
		var pdir, dir string
		if err := rows.Scan(&gid, &pdir, &dir); err != nil {
			return nil, err
		}
		g := groups[gid]
		if g == nil {
			g = &ConfirmedGroup{GID: gid, PrimaryDir: pdir}
			groups[gid] = g
		}
		g.Dirs = append(g.Dirs, dir)
	}
	return groups, rows.Err()
}

// DirGroup marks a release directory's group membership for the catalog list.
type DirGroup struct {
	GID     int64
	Primary bool
}

func (s *Store) DirGroups() (map[string]DirGroup, error) {
	rows, err := s.db.Query(`SELECT m.dir, m.gid, (m.dir = g.primary_dir)
		FROM variant_member m JOIN variant_group g ON g.gid = m.gid`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := map[string]DirGroup{}
	for rows.Next() {
		var dir string
		var gid int64
		var primary bool
		if err := rows.Scan(&dir, &gid, &primary); err != nil {
			return nil, err
		}
		out[dir] = DirGroup{GID: gid, Primary: primary}
	}
	return out, rows.Err()
}

// CreateVariantGroup records a confirmed group. Each directory belongs to at
// most one group, so any prior memberships for these dirs are replaced; empty
// groups left behind are cleaned up.
func (s *Store) CreateVariantGroup(dirs []string, primaryDir string, now int64) (int64, error) {
	tx, err := s.db.Begin()
	if err != nil {
		return 0, err
	}
	defer tx.Rollback()
	for _, d := range dirs {
		if _, err := tx.Exec(`DELETE FROM variant_member WHERE dir=?`, d); err != nil {
			return 0, err
		}
	}
	res, err := tx.Exec(`INSERT INTO variant_group(primary_dir, created_at) VALUES(?,?)`, primaryDir, now)
	if err != nil {
		return 0, err
	}
	gid, _ := res.LastInsertId()
	for _, d := range dirs {
		if _, err := tx.Exec(`INSERT INTO variant_member(gid, dir) VALUES(?,?)`, gid, d); err != nil {
			return 0, err
		}
	}
	if _, err := tx.Exec(`DELETE FROM variant_group WHERE gid NOT IN (SELECT gid FROM variant_member)`); err != nil {
		return 0, err
	}
	return gid, tx.Commit()
}

func (s *Store) DissolveVariantGroup(gid int64) error {
	_, err := s.db.Exec(`DELETE FROM variant_group WHERE gid=?`, gid) // cascade drops members
	return err
}
