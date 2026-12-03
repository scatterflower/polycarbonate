// Package store is the SQLite catalog. The catalog is derived data (files
// own their metadata), so schema migrations may simply rebuild it.
package store

import (
	"database/sql"
	"fmt"
	"strconv"
	"strings"

	_ "modernc.org/sqlite"
)

const schemaVersion = 5

type Release struct {
	ID              int64  `json:"id"`
	Dir             string `json:"-"` // absolute server path; never leaked to clients
	Source          string `json:"source"`
	Album           string `json:"album"`
	AlbumArtist     string `json:"albumArtist"`
	AlbumArtistSort string `json:"albumArtistSort"`
	// The other forms of the album's name and its artist's, where the files
	// give them (ALBUM_ORIGINAL, ALBUM_TRANSLATED and so on; see tags.Names).
	// As stored these are the raw companion tags; the API fills both in
	// whenever the two forms differ.
	AlbumOriginal         string `json:"albumOriginal,omitempty"`
	AlbumTranslated       string `json:"albumTranslated,omitempty"`
	AlbumArtistOriginal   string `json:"albumArtistOriginal,omitempty"`
	AlbumArtistTranslated string `json:"albumArtistTranslated,omitempty"`
	// What to order by, in the form of the names the account sorts by (which
	// need not be the form it is shown). Filled in by the API.
	SortArtist string `json:"sortArtist,omitempty"`
	SortAlbum  string `json:"sortAlbum,omitempty"`
	IsVarious  bool   `json:"isVarious"`
	SortKey    string `json:"-"`
	Year       int    `json:"year"`
	DiscogsID  string `json:"discogsId"`
	MBID       string `json:"mbid"`
	Genre      string `json:"genre"`  // "; "-joined distinct GENRE values
	Media      string `json:"media"`  // MEDIA tag (CD, Blu-Ray, WEB, Vinyl…)
	Label      string `json:"label"`  // LABEL tag
	Codecs     string `json:"codecs"` // "; "-joined distinct track codecs
	Art        string `json:"-"`
	HasArt     bool   `json:"hasArt"`
	ArtV       string `json:"artV,omitempty"` // art file version token (set by the API layer)
	TrackCount int    `json:"trackCount"`
	TotalMs    int64  `json:"totalMs"`
	TotalBytes int64  `json:"totalBytes"`
	// Variant grouping, filled in by the API from confirmed groups (not scanned).
	// Owner: the account that owns the album ("" = nobody). Filled in by the API.
	Owner        string `json:"owner"`
	GroupID      int64  `json:"groupId,omitempty"`
	GroupPrimary bool   `json:"groupPrimary,omitempty"`
}

type Track struct {
	ID        int64  `json:"id"`
	ReleaseID int64  `json:"releaseId"`
	Path      string `json:"-"`
	Disc      int    `json:"disc"`
	TrackNo   int    `json:"trackNo"`
	// TrackSuffix is what follows the number in a track number like "11a":
	// parts of one track, or tracks slotted in between. TrackLabel is the two
	// together, present only when there is a suffix.
	TrackSuffix      string `json:"-"`
	TrackLabel       string `json:"trackLabel,omitempty"`
	Title            string `json:"title"`
	Artist           string `json:"artist"`
	TitleOriginal    string `json:"titleOriginal,omitempty"`
	TitleTranslated  string `json:"titleTranslated,omitempty"`
	ArtistOriginal   string `json:"artistOriginal,omitempty"`
	ArtistTranslated string `json:"artistTranslated,omitempty"`
	DurationMs       int64  `json:"durationMs"`
	Codec            string `json:"codec"`
	SampleRate       int    `json:"sampleRate"`
	Bits             int    `json:"bits"`
	Channels         int    `json:"channels"`
	Size             int64  `json:"size"`
	Editable         bool   `json:"editable"` // tags can be written to this kind of file
}

type ReleaseWithTracks struct {
	Release
	Tracks []Track `json:"tracks"`
}

// TrackRow is one track joined with its release's context, for the flat
// tracks view (every selectable column lives here).
type TrackRow struct {
	ID                    int64  `json:"id"`
	ReleaseID             int64  `json:"releaseId"`
	Disc                  int    `json:"disc"`
	TrackNo               int    `json:"trackNo"`
	TrackSuffix           string `json:"-"`
	TrackLabel            string `json:"trackLabel,omitempty"`
	Title                 string `json:"title"`
	Artist                string `json:"artist"`
	TitleOriginal         string `json:"titleOriginal,omitempty"`
	TitleTranslated       string `json:"titleTranslated,omitempty"`
	ArtistOriginal        string `json:"artistOriginal,omitempty"`
	ArtistTranslated      string `json:"artistTranslated,omitempty"`
	AlbumOriginal         string `json:"albumOriginal,omitempty"`
	AlbumTranslated       string `json:"albumTranslated,omitempty"`
	AlbumArtistOriginal   string `json:"albumArtistOriginal,omitempty"`
	AlbumArtistTranslated string `json:"albumArtistTranslated,omitempty"`
	SortTitle             string `json:"sortTitle,omitempty"`
	SortArtist            string `json:"sortArtist,omitempty"`
	SortAlbum             string `json:"sortAlbum,omitempty"`
	SortAlbumArtist       string `json:"sortAlbumArtist,omitempty"`
	DurationMs            int64  `json:"durationMs"`
	Codec                 string `json:"codec"`
	SampleRate            int    `json:"sampleRate"`
	Bits                  int    `json:"bits"`
	Channels              int    `json:"channels"`
	Size                  int64  `json:"size"`
	Album                 string `json:"album"`
	AlbumArtist           string `json:"albumArtist"`
	AlbumArtistSort       string `json:"albumArtistSort"`
	Year                  int    `json:"year"`
	Genre                 string `json:"genre"`
	Media                 string `json:"media"`
	Label                 string `json:"label"`
	Source                string `json:"source"`
	DiscogsID             string `json:"discogsId"`
	MBID                  string `json:"mbid"`
	IsVarious             bool   `json:"isVarious"`
	HasArt                bool   `json:"hasArt"`
}

type Store struct{ db *sql.DB }

const schema = `
CREATE TABLE IF NOT EXISTS release(
  id                INTEGER PRIMARY KEY,
  dir               TEXT UNIQUE NOT NULL,
  source            TEXT NOT NULL,
  album             TEXT NOT NULL DEFAULT '',
  album_artist      TEXT NOT NULL DEFAULT '',
  album_artist_sort TEXT NOT NULL DEFAULT '',
  is_various        INTEGER NOT NULL DEFAULT 0,
  sort_key          TEXT NOT NULL DEFAULT '',
  year              INTEGER NOT NULL DEFAULT 0,
  discogs_id        TEXT NOT NULL DEFAULT '',
  mb_id             TEXT NOT NULL DEFAULT '',
  genre             TEXT NOT NULL DEFAULT '',
  media             TEXT NOT NULL DEFAULT '',
  label             TEXT NOT NULL DEFAULT '',
  codecs            TEXT NOT NULL DEFAULT '',
  art               TEXT NOT NULL DEFAULT '',
  track_count       INTEGER NOT NULL DEFAULT 0,
  total_ms          INTEGER NOT NULL DEFAULT 0,
  total_bytes       INTEGER NOT NULL DEFAULT 0
);
CREATE TABLE IF NOT EXISTS track(
  id          INTEGER PRIMARY KEY,
  release_id  INTEGER NOT NULL REFERENCES release(id) ON DELETE CASCADE,
  path        TEXT UNIQUE NOT NULL,
  disc        INTEGER NOT NULL DEFAULT 0,
  trackno     INTEGER NOT NULL DEFAULT 0,
  title       TEXT NOT NULL DEFAULT '',
  artist      TEXT NOT NULL DEFAULT '',
  duration_ms INTEGER NOT NULL DEFAULT 0,
  codec       TEXT NOT NULL DEFAULT '',
  sample_rate INTEGER NOT NULL DEFAULT 0,
  bits        INTEGER NOT NULL DEFAULT 0,
  channels    INTEGER NOT NULL DEFAULT 0,
  size        INTEGER NOT NULL DEFAULT 0,
  editable    INTEGER NOT NULL DEFAULT 0
);
CREATE INDEX IF NOT EXISTS track_release ON track(release_id, disc, trackno);
CREATE TABLE IF NOT EXISTS setting(
  key   TEXT PRIMARY KEY,
  value TEXT NOT NULL
);
CREATE TABLE IF NOT EXISTS analysis(
  path           TEXT PRIMARY KEY,
  size           INTEGER NOT NULL,
  analyzed_at    INTEGER NOT NULL,
  dr             REAL,
  lufs           REAL,
  sample_peak_db REAL,
  true_peak_db   REAL,
  rms_db         REAL,
  crest_db       REAL,
  dc_offset      REAL,
  clip_runs      INTEGER NOT NULL DEFAULT 0,
  corr           REAL,
  corr_hf        REAL,
  azimuth_us     REAL,
  azimuth_conf   REAL,
  cutoff_hz      REAL,
  cutoff_slope   REAL,
  ultra_db       REAL,
  noise_floor_db REAL,
  sample_rate    INTEGER NOT NULL DEFAULT 0,
  channels       INTEGER NOT NULL DEFAULT 0
);
`

func Open(path string) (*Store, error) {
	db, err := sql.Open("sqlite",
		"file:"+path+"?_pragma=journal_mode(WAL)&_pragma=foreign_keys(1)&_pragma=busy_timeout(5000)")
	if err != nil {
		return nil, err
	}
	// modernc/sqlite: serialize access through one connection.
	db.SetMaxOpenConns(1)

	var v int
	if err := db.QueryRow(`PRAGMA user_version`).Scan(&v); err != nil {
		return nil, err
	}
	if v != schemaVersion {
		// Catalog is a rebuildable index: drop and rescan on schema change.
		if _, err := db.Exec(`DROP TABLE IF EXISTS track; DROP TABLE IF EXISTS release;`); err != nil {
			return nil, err
		}
	}
	if _, err := db.Exec(schema); err != nil {
		return nil, fmt.Errorf("apply schema: %w", err)
	}
	if _, err := db.Exec(fmt.Sprintf(`PRAGMA user_version=%d`, schemaVersion)); err != nil {
		return nil, err
	}
	if _, err := db.Exec(`CREATE TABLE IF NOT EXISTS lyrics(
		path TEXT PRIMARY KEY,
		synced TEXT NOT NULL DEFAULT '',
		plain TEXT NOT NULL DEFAULT '',
		source TEXT NOT NULL DEFAULT '',
		fetched_at INTEGER NOT NULL DEFAULT 0
	)`); err != nil {
		return nil, err
	}
	// Additive migrations for the persistent analysis cache (never dropped).
	var hasFp int
	db.QueryRow(`SELECT COUNT(*) FROM pragma_table_info('analysis') WHERE name='fingerprint'`).Scan(&hasFp)
	if hasFp == 0 {
		if _, err := db.Exec(`ALTER TABLE analysis ADD COLUMN fingerprint TEXT NOT NULL DEFAULT ''`); err != nil {
			return nil, fmt.Errorf("migrate analysis.fingerprint: %w", err)
		}
	}
	// Other forms of names, and track-number suffixes: added to a catalog that
	// may predate them. They fill in as albums are next scanned.
	for _, c := range [][2]string{
		{"release", "album_o"}, {"release", "album_t"}, {"release", "album_artist_o"}, {"release", "album_artist_t"},
		{"track", "title_o"}, {"track", "title_t"}, {"track", "artist_o"}, {"track", "artist_t"}, {"track", "trackno_sfx"},
	} {
		var has int
		db.QueryRow(`SELECT COUNT(*) FROM pragma_table_info(?) WHERE name=?`, c[0], c[1]).Scan(&has)
		if has == 0 {
			if _, err := db.Exec(`ALTER TABLE ` + c[0] + ` ADD COLUMN ` + c[1] + ` TEXT NOT NULL DEFAULT ''`); err != nil {
				return nil, fmt.Errorf("migrate %s.%s: %w", c[0], c[1], err)
			}
		}
	}
	// Auth tables (persistent, independent of the rebuildable catalog).
	if _, err := db.Exec(`
		CREATE TABLE IF NOT EXISTS app_user(
		  id         INTEGER PRIMARY KEY,
		  username   TEXT UNIQUE NOT NULL,
		  pass_hash  TEXT NOT NULL,
		  created_at INTEGER NOT NULL DEFAULT 0
		);
		CREATE TABLE IF NOT EXISTS session(
		  token      TEXT PRIMARY KEY,
		  user_id    INTEGER NOT NULL REFERENCES app_user(id) ON DELETE CASCADE,
		  created_at INTEGER NOT NULL DEFAULT 0,
		  expires_at INTEGER NOT NULL DEFAULT 0
		);`); err != nil {
		return nil, fmt.Errorf("apply auth schema: %w", err)
	}
	// Access levels. Accounts that predate roles were the single shared login,
	// which could do everything: they become admins.
	var hasRole int
	db.QueryRow(`SELECT COUNT(*) FROM pragma_table_info('app_user') WHERE name='role'`).Scan(&hasRole)
	if hasRole == 0 {
		if _, err := db.Exec(`ALTER TABLE app_user ADD COLUMN role TEXT NOT NULL DEFAULT 'admin'`); err != nil {
			return nil, fmt.Errorf("migrate app_user.role: %w", err)
		}
	}
	// (Share links are stateless signed tokens; an early version kept them in
	// a table, which is no longer used.)
	db.Exec(`DROP TABLE IF EXISTS share`)
	// Variant groups (confirmed duplicate/variant sets). Keyed by release
	// directory so they survive catalog rebuilds; resolved to ids on read.
	if _, err := db.Exec(`
		CREATE TABLE IF NOT EXISTS variant_group(
		  gid         INTEGER PRIMARY KEY AUTOINCREMENT,
		  primary_dir TEXT NOT NULL,
		  created_at  INTEGER NOT NULL DEFAULT 0
		);
		CREATE TABLE IF NOT EXISTS variant_member(
		  gid INTEGER NOT NULL REFERENCES variant_group(gid) ON DELETE CASCADE,
		  dir TEXT NOT NULL UNIQUE
		);`); err != nil {
		return nil, fmt.Errorf("apply variant schema: %w", err)
	}
	if err := applyUserDataSchema(db); err != nil {
		return nil, err
	}
	if err := applyMetaSchema(db); err != nil {
		return nil, err
	}
	if err := applyTokenSchema(db); err != nil {
		return nil, err
	}
	return &Store{db: db}, nil
}

// --- auth ---

// UserByName returns the user's id and bcrypt hash; sql.ErrNoRows if absent.
func (s *Store) UserByName(name string) (id int64, passHash string, err error) {
	err = s.db.QueryRow(`SELECT id, pass_hash FROM app_user WHERE username=?`, name).Scan(&id, &passHash)
	return
}

func (s *Store) CreateUser(name, passHash, role string, now int64) error {
	_, err := s.db.Exec(`INSERT INTO app_user(username, pass_hash, role, created_at) VALUES(?,?,?,?)
		ON CONFLICT(username) DO NOTHING`, name, passHash, role, now)
	return err
}

func (s *Store) CreateSession(token string, userID, createdAt, expiresAt int64) error {
	_, err := s.db.Exec(`INSERT INTO session(token, user_id, created_at, expires_at) VALUES(?,?,?,?)`,
		token, userID, createdAt, expiresAt)
	return err
}

// SessionUser resolves a non-expired token to its username.
func (s *Store) SessionUser(token string, now int64) (username string, ok bool) {
	_, username, ok = s.SessionInfo(token, now)
	return
}

// User is an account as the admin UI sees it (never the password hash).
type User struct {
	ID        int64  `json:"-"`
	Username  string `json:"username"`
	Role      string `json:"role"`
	CreatedAt int64  `json:"createdAt"`
}

func (s *Store) ListUsers() ([]User, error) {
	rows, err := s.db.Query(`SELECT id, username, role, created_at FROM app_user ORDER BY username COLLATE NOCASE`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := []User{}
	for rows.Next() {
		var u User
		if err := rows.Scan(&u.ID, &u.Username, &u.Role, &u.CreatedAt); err != nil {
			return nil, err
		}
		out = append(out, u)
	}
	return out, rows.Err()
}

// UserRecord returns the account's id, bcrypt hash and role; sql.ErrNoRows if absent.
func (s *Store) UserRecord(name string) (id int64, passHash, role string, err error) {
	err = s.db.QueryRow(`SELECT id, pass_hash, role FROM app_user WHERE username=?`, name).Scan(&id, &passHash, &role)
	return
}

func (s *Store) SetUserRole(userID int64, role string) error {
	_, err := s.db.Exec(`UPDATE app_user SET role=? WHERE id=?`, role, userID)
	return err
}

// DeleteUser removes the account; its sessions go with it (ON DELETE CASCADE).
func (s *Store) DeleteUser(userID int64) error {
	_, err := s.db.Exec(`DELETE FROM app_user WHERE id=?`, userID)
	return err
}

func (s *Store) DeleteUserSessions(userID int64) error {
	_, err := s.db.Exec(`DELETE FROM session WHERE user_id=?`, userID)
	return err
}

func (s *Store) CountRole(role string) (n int) {
	s.db.QueryRow(`SELECT COUNT(*) FROM app_user WHERE role=?`, role).Scan(&n)
	return
}

// SessionAccount resolves a non-expired token to its account and role.
func (s *Store) SessionAccount(token string, now int64) (userID int64, username, role string, ok bool) {
	if token == "" {
		return 0, "", "", false
	}
	err := s.db.QueryRow(`SELECT u.id, u.username, u.role FROM session s
		JOIN app_user u ON u.id = s.user_id
		WHERE s.token=? AND s.expires_at > ?`, token, now).Scan(&userID, &username, &role)
	return userID, username, role, err == nil
}

// SessionInfo resolves a non-expired token to its user id and username.
func (s *Store) SessionInfo(token string, now int64) (userID int64, username string, ok bool) {
	if token == "" {
		return 0, "", false
	}
	err := s.db.QueryRow(`SELECT u.id, u.username FROM session s
		JOIN app_user u ON u.id = s.user_id
		WHERE s.token=? AND s.expires_at > ?`, token, now).Scan(&userID, &username)
	return userID, username, err == nil
}

func (s *Store) DeleteSession(token string) error {
	_, err := s.db.Exec(`DELETE FROM session WHERE token=?`, token)
	return err
}

// UpdateUserPassword sets a new bcrypt hash for the user.
func (s *Store) UpdateUserPassword(userID int64, passHash string) error {
	_, err := s.db.Exec(`UPDATE app_user SET pass_hash=? WHERE id=?`, passHash, userID)
	return err
}

// DeleteUserSessionsExcept drops every session for a user but the given token
// (used on password change to sign out everywhere else).
func (s *Store) DeleteUserSessionsExcept(userID int64, keep string) error {
	_, err := s.db.Exec(`DELETE FROM session WHERE user_id=? AND token<>?`, userID, keep)
	return err
}

// PurgeExpiredSessions removes sessions past their expiry.
func (s *Store) PurgeExpiredSessions(now int64) {
	s.db.Exec(`DELETE FROM session WHERE expires_at <= ?`, now)
}

func (s *Store) Setting(key string) string {
	var v string
	s.db.QueryRow(`SELECT value FROM setting WHERE key=?`, key).Scan(&v)
	return v
}

func (s *Store) SetSetting(key, value string) error {
	_, err := s.db.Exec(`INSERT INTO setting(key,value) VALUES(?,?)
		ON CONFLICT(key) DO UPDATE SET value=excluded.value`, key, value)
	return err
}

func (s *Store) ReleaseCount() int {
	var n int
	s.db.QueryRow(`SELECT COUNT(*) FROM release`).Scan(&n)
	return n
}

const releaseCols = `id, dir, source, album, album_artist, album_artist_sort,
	is_various, year, discogs_id, mb_id, genre, media, label, codecs, art,
	track_count, total_ms, total_bytes, album_o, album_t, album_artist_o, album_artist_t`

func scanRelease(row interface{ Scan(...any) error }) (Release, error) {
	var r Release
	err := row.Scan(&r.ID, &r.Dir, &r.Source, &r.Album, &r.AlbumArtist, &r.AlbumArtistSort,
		&r.IsVarious, &r.Year, &r.DiscogsID, &r.MBID, &r.Genre, &r.Media, &r.Label, &r.Codecs,
		&r.Art, &r.TrackCount, &r.TotalMs, &r.TotalBytes,
		&r.AlbumOriginal, &r.AlbumTranslated, &r.AlbumArtistOriginal, &r.AlbumArtistTranslated)
	r.HasArt = r.Art != ""
	return r, err
}

func (s *Store) insertReleaseTx(tx *sql.Tx, r *ReleaseWithTracks) error {
	res, err := tx.Exec(`INSERT INTO release
		(dir, source, album, album_artist, album_artist_sort, is_various, sort_key,
		 year, discogs_id, mb_id, genre, media, label, codecs, art, track_count, total_ms, total_bytes,
		 album_o, album_t, album_artist_o, album_artist_t)
		VALUES(?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?)`,
		r.Dir, r.Source, r.Album, r.AlbumArtist, r.AlbumArtistSort, r.IsVarious, r.SortKey,
		r.Year, r.DiscogsID, r.MBID, r.Genre, r.Media, r.Label, r.Codecs, r.Art,
		len(r.Tracks), r.TotalMs, r.TotalBytes,
		r.AlbumOriginal, r.AlbumTranslated, r.AlbumArtistOriginal, r.AlbumArtistTranslated)
	if err != nil {
		return fmt.Errorf("release %s: %w", r.Dir, err)
	}
	relID, _ := res.LastInsertId()
	r.ID = relID
	for _, t := range r.Tracks {
		if err := insertTrackTx(tx, relID, &t); err != nil {
			return fmt.Errorf("track %s: %w", t.Path, err)
		}
	}
	return nil
}

func insertTrackTx(tx *sql.Tx, relID int64, t *Track) error {
	_, err := tx.Exec(`INSERT INTO track
		(release_id, path, disc, trackno, title, artist, duration_ms, codec,
		 sample_rate, bits, channels, size, editable, title_o, title_t, artist_o, artist_t, trackno_sfx)
		VALUES(?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?)`,
		relID, t.Path, t.Disc, t.TrackNo, t.Title, t.Artist, t.DurationMs, t.Codec,
		t.SampleRate, t.Bits, t.Channels, t.Size, t.Editable,
		t.TitleOriginal, t.TitleTranslated, t.ArtistOriginal, t.ArtistTranslated, t.TrackSuffix)
	return err
}

// trackLabel is a track number with its suffix ("11a"), or "" without one.
func trackLabel(no int, suffix string) string {
	if suffix == "" {
		return ""
	}
	return strconv.Itoa(no) + suffix
}

// ReplaceLibrary swaps the entire catalog atomically.
func (s *Store) ReplaceLibrary(rels []ReleaseWithTracks) error {
	tx, err := s.db.Begin()
	if err != nil {
		return err
	}
	defer tx.Rollback()
	if _, err := tx.Exec(`DELETE FROM track`); err != nil {
		return err
	}
	if _, err := tx.Exec(`DELETE FROM release`); err != nil {
		return err
	}
	for i := range rels {
		if err := s.insertReleaseTx(tx, &rels[i]); err != nil {
			return err
		}
	}
	return tx.Commit()
}

// ReplaceRelease re-indexes a single release directory in place, keeping
// the existing release ID stable so URLs (art, API) stay valid.
func (s *Store) ReplaceRelease(rel *ReleaseWithTracks) error {
	tx, err := s.db.Begin()
	if err != nil {
		return err
	}
	defer tx.Rollback()

	var id int64
	err = tx.QueryRow(`SELECT id FROM release WHERE dir=?`, rel.Dir).Scan(&id)
	switch {
	case err == sql.ErrNoRows:
		if err := s.insertReleaseTx(tx, rel); err != nil {
			return err
		}
	case err != nil:
		return err
	default:
		rel.ID = id
		if _, err := tx.Exec(`UPDATE release SET source=?, album=?, album_artist=?,
			album_artist_sort=?, is_various=?, sort_key=?, year=?, discogs_id=?, mb_id=?,
			genre=?, media=?, label=?, codecs=?, art=?, track_count=?, total_ms=?, total_bytes=?,
			album_o=?, album_t=?, album_artist_o=?, album_artist_t=? WHERE id=?`,
			rel.Source, rel.Album, rel.AlbumArtist, rel.AlbumArtistSort, rel.IsVarious,
			rel.SortKey, rel.Year, rel.DiscogsID, rel.MBID, rel.Genre, rel.Media, rel.Label,
			rel.Codecs, rel.Art, len(rel.Tracks), rel.TotalMs, rel.TotalBytes,
			rel.AlbumOriginal, rel.AlbumTranslated, rel.AlbumArtistOriginal, rel.AlbumArtistTranslated, id); err != nil {
			return err
		}
		if _, err := tx.Exec(`DELETE FROM track WHERE release_id=?`, id); err != nil {
			return err
		}
		for _, t := range rel.Tracks {
			if err := insertTrackTx(tx, id, &t); err != nil {
				return err
			}
		}
	}
	return tx.Commit()
}

func (s *Store) ListReleases() ([]Release, error) {
	rows, err := s.db.Query(`SELECT ` + releaseCols + ` FROM release
		ORDER BY is_various, sort_key, year, album COLLATE NOCASE`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []Release
	for rows.Next() {
		r, err := scanRelease(rows)
		if err != nil {
			return nil, err
		}
		out = append(out, r)
	}
	return out, rows.Err()
}

func (s *Store) GetRelease(id int64) (*ReleaseWithTracks, error) {
	var r ReleaseWithTracks
	rel, err := scanRelease(s.db.QueryRow(`SELECT `+releaseCols+` FROM release WHERE id=?`, id))
	if err != nil {
		return nil, err
	}
	r.Release = rel
	rows, err := s.db.Query(`SELECT id, release_id, path, disc, trackno, title, artist,
		duration_ms, codec, sample_rate, bits, channels, size, editable,
		title_o, title_t, artist_o, artist_t, trackno_sfx FROM track
		WHERE release_id=? ORDER BY disc, trackno, trackno_sfx, path`, id)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	for rows.Next() {
		var t Track
		if err := rows.Scan(&t.ID, &t.ReleaseID, &t.Path, &t.Disc, &t.TrackNo, &t.Title,
			&t.Artist, &t.DurationMs, &t.Codec, &t.SampleRate, &t.Bits, &t.Channels,
			&t.Size, &t.Editable,
			&t.TitleOriginal, &t.TitleTranslated, &t.ArtistOriginal, &t.ArtistTranslated, &t.TrackSuffix); err != nil {
			return nil, err
		}
		t.TrackLabel = trackLabel(t.TrackNo, t.TrackSuffix)
		r.Tracks = append(r.Tracks, t)
	}
	return &r, rows.Err()
}

func (s *Store) ListTracks() ([]TrackRow, error) {
	rows, err := s.db.Query(`SELECT t.id, t.release_id, t.disc, t.trackno, t.title, t.artist,
		t.duration_ms, t.codec, t.sample_rate, t.bits, t.channels, t.size,
		r.album, r.album_artist, r.album_artist_sort, r.year, r.genre, r.media, r.label, r.source,
		r.discogs_id, r.mb_id, r.is_various,
		CASE WHEN r.art <> '' THEN 1 ELSE 0 END AS has_art,
		t.title_o, t.title_t, t.artist_o, t.artist_t, t.trackno_sfx,
		r.album_o, r.album_t, r.album_artist_o, r.album_artist_t
		FROM track t JOIN release r ON r.id = t.release_id
		ORDER BY r.album_artist COLLATE NOCASE, r.year, r.album COLLATE NOCASE, t.disc, t.trackno, t.trackno_sfx, t.path`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []TrackRow
	for rows.Next() {
		var t TrackRow
		if err := rows.Scan(&t.ID, &t.ReleaseID, &t.Disc, &t.TrackNo, &t.Title, &t.Artist,
			&t.DurationMs, &t.Codec, &t.SampleRate, &t.Bits, &t.Channels, &t.Size,
			&t.Album, &t.AlbumArtist, &t.AlbumArtistSort, &t.Year, &t.Genre, &t.Media, &t.Label, &t.Source,
			&t.DiscogsID, &t.MBID, &t.IsVarious, &t.HasArt,
			&t.TitleOriginal, &t.TitleTranslated, &t.ArtistOriginal, &t.ArtistTranslated, &t.TrackSuffix,
			&t.AlbumOriginal, &t.AlbumTranslated, &t.AlbumArtistOriginal, &t.AlbumArtistTranslated); err != nil {
			return nil, err
		}
		t.TrackLabel = trackLabel(t.TrackNo, t.TrackSuffix)
		out = append(out, t)
	}
	return out, rows.Err()
}

func (s *Store) ReleaseArt(id int64) (string, error) {
	var art string
	err := s.db.QueryRow(`SELECT art FROM release WHERE id=?`, id).Scan(&art)
	return art, err
}

func (s *Store) ReleaseDir(id int64) (string, error) {
	var dir string
	err := s.db.QueryRow(`SELECT dir FROM release WHERE id=?`, id).Scan(&dir)
	return dir, err
}

// TrackMeta is what a lyrics lookup needs to identify a recording.
type TrackMeta struct {
	Path        string
	Title       string
	Artist      string
	Album       string
	AlbumArtist string
	DurationMs  int64
}

func (s *Store) TrackMeta(id int64) (*TrackMeta, error) {
	var m TrackMeta
	err := s.db.QueryRow(`SELECT t.path, t.title, t.artist, r.album, r.album_artist, t.duration_ms
		FROM track t JOIN release r ON r.id = t.release_id WHERE t.id=?`, id).
		Scan(&m.Path, &m.Title, &m.Artist, &m.Album, &m.AlbumArtist, &m.DurationMs)
	if err != nil {
		return nil, err
	}
	return &m, nil
}

// --- share links (stateless tokens: only lookups live here) ---

// ShareKeys lists what a share link can point at: every track (by file path),
// every release (by directory) and each release's album artist.
type ShareKey struct {
	TrackID   int64
	ReleaseID int64
	Path      string // track file
	Dir       string // release directory
	Artist    string // release album artist
}

func (s *Store) ShareKeys() ([]ShareKey, error) {
	rows, err := s.db.Query(`SELECT t.id, r.id, t.path, r.dir, r.album_artist FROM track t JOIN release r ON r.id = t.release_id`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []ShareKey
	for rows.Next() {
		var k ShareKey
		if err := rows.Scan(&k.TrackID, &k.ReleaseID, &k.Path, &k.Dir, &k.Artist); err != nil {
			return nil, err
		}
		out = append(out, k)
	}
	return out, rows.Err()
}

// ReleaseIDsByArtist lists the releases credited to an album artist, oldest first.
func (s *Store) ReleaseIDsByArtist(name string) ([]int64, error) {
	rows, err := s.db.Query(`SELECT id FROM release WHERE album_artist=? ORDER BY year, album COLLATE NOCASE`, name)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var ids []int64
	for rows.Next() {
		var id int64
		if err := rows.Scan(&id); err != nil {
			return nil, err
		}
		ids = append(ids, id)
	}
	return ids, rows.Err()
}

// TrackOwner returns the release a track belongs to and that release's album artist.
func (s *Store) TrackOwner(trackID int64) (releaseID int64, artist string, err error) {
	err = s.db.QueryRow(`SELECT r.id, r.album_artist FROM track t JOIN release r ON r.id = t.release_id WHERE t.id=?`, trackID).
		Scan(&releaseID, &artist)
	return
}

func (s *Store) ReleaseArtist(id int64) (string, error) {
	var a string
	err := s.db.QueryRow(`SELECT album_artist FROM release WHERE id=?`, id).Scan(&a)
	return a, err
}

func (s *Store) TrackPath(id int64) (string, error) {
	var p string
	err := s.db.QueryRow(`SELECT path FROM track WHERE id=?`, id).Scan(&p)
	return p, err
}

// Analysis rows are keyed by file path (stable across rescans); nil pointers
// mean "undetermined" and serialize as JSON null.
type Analysis struct {
	Path         string   `json:"-"`
	Size         int64    `json:"-"`
	AnalyzedAt   int64    `json:"analyzedAt"`
	DR           *float64 `json:"dr"`
	LUFS         *float64 `json:"lufs"`
	SamplePeakDb *float64 `json:"samplePeakDb"`
	TruePeakDb   *float64 `json:"truePeakDb"`
	RmsDb        *float64 `json:"rmsDb"`
	CrestDb      *float64 `json:"crestDb"`
	DcOffset     *float64 `json:"dcOffset"`
	ClipRuns     int64    `json:"clipRuns"`
	Corr         *float64 `json:"corr"`
	CorrHF       *float64 `json:"corrHf"`
	AzimuthUs    *float64 `json:"azimuthUs"`
	AzimuthConf  *float64 `json:"azimuthConf"`
	CutoffHz     *float64 `json:"cutoffHz"`
	CutoffSlope  *float64 `json:"cutoffSlope"`
	UltraDb      *float64 `json:"ultraDb"`
	NoiseFloorDb *float64 `json:"noiseFloorDb"`
	SampleRate   int      `json:"sampleRate"`
	Channels     int      `json:"channels"`
	Fingerprint  string   `json:"-"` // chromaprint; large, not for the UI payload
}

func (s *Store) SaveAnalysis(a *Analysis) error {
	_, err := s.db.Exec(`INSERT INTO analysis
		(path, size, analyzed_at, dr, lufs, sample_peak_db, true_peak_db, rms_db,
		 crest_db, dc_offset, clip_runs, corr, corr_hf, azimuth_us, azimuth_conf,
		 cutoff_hz, cutoff_slope, ultra_db, noise_floor_db, sample_rate, channels, fingerprint)
		VALUES(?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?)
		ON CONFLICT(path) DO UPDATE SET
		 size=excluded.size, analyzed_at=excluded.analyzed_at, dr=excluded.dr,
		 lufs=excluded.lufs, sample_peak_db=excluded.sample_peak_db,
		 true_peak_db=excluded.true_peak_db, rms_db=excluded.rms_db,
		 crest_db=excluded.crest_db, dc_offset=excluded.dc_offset,
		 clip_runs=excluded.clip_runs, corr=excluded.corr, corr_hf=excluded.corr_hf,
		 azimuth_us=excluded.azimuth_us, azimuth_conf=excluded.azimuth_conf,
		 cutoff_hz=excluded.cutoff_hz, cutoff_slope=excluded.cutoff_slope,
		 ultra_db=excluded.ultra_db, noise_floor_db=excluded.noise_floor_db,
		 sample_rate=excluded.sample_rate, channels=excluded.channels,
		 fingerprint=CASE WHEN excluded.fingerprint='' THEN analysis.fingerprint ELSE excluded.fingerprint END`,
		a.Path, a.Size, a.AnalyzedAt, a.DR, a.LUFS, a.SamplePeakDb, a.TruePeakDb,
		a.RmsDb, a.CrestDb, a.DcOffset, a.ClipRuns, a.Corr, a.CorrHF, a.AzimuthUs,
		a.AzimuthConf, a.CutoffHz, a.CutoffSlope, a.UltraDb, a.NoiseFloorDb,
		a.SampleRate, a.Channels, a.Fingerprint)
	return err
}

func (s *Store) AnalysisFor(path string) (*Analysis, error) {
	row := s.db.QueryRow(`SELECT path, size, analyzed_at, dr, lufs, sample_peak_db,
		true_peak_db, rms_db, crest_db, dc_offset, clip_runs, corr, corr_hf,
		azimuth_us, azimuth_conf, cutoff_hz, cutoff_slope, ultra_db,
		noise_floor_db, sample_rate, channels, fingerprint FROM analysis WHERE path=?`, path)
	var a Analysis
	err := row.Scan(&a.Path, &a.Size, &a.AnalyzedAt, &a.DR, &a.LUFS, &a.SamplePeakDb,
		&a.TruePeakDb, &a.RmsDb, &a.CrestDb, &a.DcOffset, &a.ClipRuns, &a.Corr,
		&a.CorrHF, &a.AzimuthUs, &a.AzimuthConf, &a.CutoffHz, &a.CutoffSlope,
		&a.UltraDb, &a.NoiseFloorDb, &a.SampleRate, &a.Channels, &a.Fingerprint)
	if err == sql.ErrNoRows {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	return &a, nil
}

type Lyrics struct {
	Path      string `json:"-"`
	Synced    string `json:"synced"`
	Plain     string `json:"plain"`
	Source    string `json:"source"`
	FetchedAt int64  `json:"-"`
}

func (s *Store) LyricsFor(path string) (*Lyrics, error) {
	var l Lyrics
	err := s.db.QueryRow(`SELECT path, synced, plain, source, fetched_at
		FROM lyrics WHERE path=?`, path).
		Scan(&l.Path, &l.Synced, &l.Plain, &l.Source, &l.FetchedAt)
	if err == sql.ErrNoRows {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	return &l, nil
}

func (s *Store) SaveLyrics(l *Lyrics) error {
	_, err := s.db.Exec(`INSERT INTO lyrics(path, synced, plain, source, fetched_at)
		VALUES(?,?,?,?,?)
		ON CONFLICT(path) DO UPDATE SET synced=excluded.synced, plain=excluded.plain,
		 source=excluded.source, fetched_at=excluded.fetched_at`,
		l.Path, l.Synced, l.Plain, l.Source, l.FetchedAt)
	return err
}

// SearchIDs returns ids of releases whose album/artist fields, track titles
// or track artists contain the query (case-insensitive).
func (s *Store) SearchIDs(q string) ([]int64, error) {
	pat := "%" + q + "%"
	rows, err := s.db.Query(`
		SELECT id FROM release
		 WHERE album LIKE ?1 OR album_artist LIKE ?1 OR album_artist_sort LIKE ?1
		    OR album_o LIKE ?1 OR album_t LIKE ?1 OR album_artist_o LIKE ?1 OR album_artist_t LIKE ?1
		UNION
		SELECT release_id FROM track WHERE title LIKE ?1 OR artist LIKE ?1
		    OR title_o LIKE ?1 OR title_t LIKE ?1 OR artist_o LIKE ?1 OR artist_t LIKE ?1`, pat)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var ids []int64
	for rows.Next() {
		var id int64
		if err := rows.Scan(&id); err != nil {
			return nil, err
		}
		ids = append(ids, id)
	}
	return ids, rows.Err()
}

// TracksOf returns id->path for all tracks of a release.
func (s *Store) TracksOf(releaseID int64) (map[int64]string, error) {
	rows, err := s.db.Query(`SELECT id, path FROM track WHERE release_id=?`, releaseID)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	m := map[int64]string{}
	for rows.Next() {
		var id int64
		var p string
		if err := rows.Scan(&id, &p); err != nil {
			return nil, err
		}
		m[id] = p
	}
	return m, rows.Err()
}

// ArtistForms lists every way an artist's name is given together with its
// other forms: (as tagged, original, translated), for album artists and track
// artists that have at least one companion tag.
func (s *Store) ArtistForms() ([][3]string, error) {
	rows, err := s.db.Query(`SELECT album_artist, album_artist_o, album_artist_t, COUNT(*) FROM release
		WHERE album_artist_o <> '' OR album_artist_t <> '' GROUP BY 1, 2, 3
		UNION ALL
		SELECT artist, artist_o, artist_t, COUNT(*) FROM track
		WHERE artist <> '' AND (artist_o <> '' OR artist_t <> '') GROUP BY 1, 2, 3
		ORDER BY 4 DESC`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out [][3]string
	for rows.Next() {
		var f [3]string
		var n int
		if err := rows.Scan(&f[0], &f[1], &f[2], &n); err != nil {
			return nil, err
		}
		out = append(out, f)
	}
	return out, rows.Err()
}

// TrackRowsByIDs returns tracks joined with their albums, in the order asked
// for; ids the catalog does not have are left out.
func (s *Store) TrackRowsByIDs(ids []int64) ([]TrackRow, error) {
	byID := make(map[int64]TrackRow, len(ids))
	const chunk = 500
	for i := 0; i < len(ids); i += chunk {
		part := ids[i:min(i+chunk, len(ids))]
		args := make([]any, len(part))
		for k, id := range part {
			args[k] = id
		}
		rows, err := s.db.Query(`SELECT t.id, t.release_id, t.disc, t.trackno, t.title, t.artist,
			t.duration_ms, t.codec, t.sample_rate, t.bits, t.channels, t.size,
			r.album, r.album_artist, r.album_artist_sort, r.year, r.genre, r.media, r.label, r.source,
			r.discogs_id, r.mb_id, r.is_various,
			CASE WHEN r.art <> '' THEN 1 ELSE 0 END AS has_art,
			t.title_o, t.title_t, t.artist_o, t.artist_t, t.trackno_sfx,
			r.album_o, r.album_t, r.album_artist_o, r.album_artist_t
			FROM track t JOIN release r ON r.id = t.release_id
			WHERE t.id IN (?`+strings.Repeat(",?", len(part)-1)+`)`, args...)
		if err != nil {
			return nil, err
		}
		for rows.Next() {
			var t TrackRow
			if err := rows.Scan(&t.ID, &t.ReleaseID, &t.Disc, &t.TrackNo, &t.Title, &t.Artist,
				&t.DurationMs, &t.Codec, &t.SampleRate, &t.Bits, &t.Channels, &t.Size,
				&t.Album, &t.AlbumArtist, &t.AlbumArtistSort, &t.Year, &t.Genre, &t.Media, &t.Label, &t.Source,
				&t.DiscogsID, &t.MBID, &t.IsVarious, &t.HasArt,
				&t.TitleOriginal, &t.TitleTranslated, &t.ArtistOriginal, &t.ArtistTranslated, &t.TrackSuffix,
				&t.AlbumOriginal, &t.AlbumTranslated, &t.AlbumArtistOriginal, &t.AlbumArtistTranslated); err != nil {
				rows.Close()
				return nil, err
			}
			t.TrackLabel = trackLabel(t.TrackNo, t.TrackSuffix)
			byID[t.ID] = t
		}
		if err := rows.Err(); err != nil {
			rows.Close()
			return nil, err
		}
		rows.Close()
	}
	out := make([]TrackRow, 0, len(ids))
	for _, id := range ids {
		if t, ok := byID[id]; ok {
			out = append(out, t)
		}
	}
	return out, nil
}
