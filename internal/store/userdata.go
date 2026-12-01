package store

import (
	"database/sql"
	"errors"
	"fmt"
	"strings"
	"time"
)

// Per-account data: settings, the personal library and playlists.
//
// The catalogue tables (release, track) are a rebuildable index whose row ids
// change when the library is rescanned from scratch, so nothing here refers to
// them by id. A track is remembered by its file path, an album by its
// directory and an artist by name; they are joined back to the catalogue when
// read. An entry whose file has gone simply does not show up (and comes back
// if the file does).

func applyUserDataSchema(db *sql.DB) error {
	_, err := db.Exec(`
		CREATE TABLE IF NOT EXISTS user_setting(
		  user_id    INTEGER NOT NULL REFERENCES app_user(id) ON DELETE CASCADE,
		  key        TEXT NOT NULL,
		  value      TEXT NOT NULL,
		  updated_at INTEGER NOT NULL DEFAULT 0,
		  PRIMARY KEY(user_id, key)
		);
		CREATE TABLE IF NOT EXISTS library_item(
		  user_id  INTEGER NOT NULL REFERENCES app_user(id) ON DELETE CASCADE,
		  kind     TEXT NOT NULL,            -- 'album' | 'track' | 'artist'
		  ref      TEXT NOT NULL,            -- release dir | track path | artist name
		  added_at INTEGER NOT NULL DEFAULT 0,
		  PRIMARY KEY(user_id, kind, ref)
		);
		CREATE TABLE IF NOT EXISTS playlist(
		  id         INTEGER PRIMARY KEY AUTOINCREMENT,
		  user_id    INTEGER NOT NULL REFERENCES app_user(id) ON DELETE CASCADE,
		  name       TEXT NOT NULL,
		  created_at INTEGER NOT NULL DEFAULT 0,
		  updated_at INTEGER NOT NULL DEFAULT 0
		);
		CREATE INDEX IF NOT EXISTS playlist_user ON playlist(user_id);
		CREATE TABLE IF NOT EXISTS playlist_item(
		  id          INTEGER PRIMARY KEY AUTOINCREMENT,
		  playlist_id INTEGER NOT NULL REFERENCES playlist(id) ON DELETE CASCADE,
		  pos         INTEGER NOT NULL,
		  path        TEXT NOT NULL,
		  added_at    INTEGER NOT NULL DEFAULT 0
		);
		CREATE INDEX IF NOT EXISTS playlist_item_list ON playlist_item(playlist_id, pos);
		CREATE TABLE IF NOT EXISTS name_override(
		  user_id INTEGER NOT NULL REFERENCES app_user(id) ON DELETE CASCADE,
		  kind    TEXT NOT NULL,             -- 'album' | 'track' | 'artist'
		  ref     TEXT NOT NULL,             -- release dir | track path | artist name
		  form    TEXT NOT NULL,             -- 'original' | 'translated' | 'tagged'
		  PRIMARY KEY(user_id, kind, ref)
		);`)
	if err != nil {
		return fmt.Errorf("apply user data schema: %w", err)
	}
	return nil
}

// ErrNotFound: no such thing, or it belongs to another account.
var ErrNotFound = errors.New("not found")

// --- settings ---

func (s *Store) UserSettings(uid int64) (map[string]string, error) {
	rows, err := s.db.Query(`SELECT key, value FROM user_setting WHERE user_id=?`, uid)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := map[string]string{}
	for rows.Next() {
		var k, v string
		if err := rows.Scan(&k, &v); err != nil {
			return nil, err
		}
		out[k] = v
	}
	return out, rows.Err()
}

// SetUserSettings merges the given keys; a nil value removes the key.
func (s *Store) SetUserSettings(uid int64, kv map[string]*string) error {
	tx, err := s.db.Begin()
	if err != nil {
		return err
	}
	defer tx.Rollback()
	now := time.Now().Unix()
	for k, v := range kv {
		if v == nil {
			_, err = tx.Exec(`DELETE FROM user_setting WHERE user_id=? AND key=?`, uid, k)
		} else {
			_, err = tx.Exec(`INSERT INTO user_setting(user_id, key, value, updated_at) VALUES(?,?,?,?)
				ON CONFLICT(user_id, key) DO UPDATE SET value=excluded.value, updated_at=excluded.updated_at`, uid, k, *v, now)
		}
		if err != nil {
			return err
		}
	}
	return tx.Commit()
}

// --- personal library ---

// UserLibrary is what an account has saved, in current catalogue terms.
type UserLibrary struct {
	Albums  []int64  `json:"albums"`  // release ids
	Tracks  []int64  `json:"tracks"`  // track ids
	Artists []string `json:"artists"` // album-artist names
	// TrackAlbums: the releases the saved tracks belong to, so an album list can
	// be narrowed to "mine" without loading every track.
	TrackAlbums []int64 `json:"trackAlbums"`
	// Owned: albums this account owns. They count as part of "my library"
	// without being saved one by one.
	Owned []int64 `json:"owned"`
}

func (s *Store) Library(uid int64) (UserLibrary, error) {
	lib := UserLibrary{Albums: []int64{}, Tracks: []int64{}, Artists: []string{}, TrackAlbums: []int64{}, Owned: []int64{}}
	ids := func(q string, dst *[]int64) error {
		rows, err := s.db.Query(q, uid)
		if err != nil {
			return err
		}
		defer rows.Close()
		for rows.Next() {
			var id int64
			if err := rows.Scan(&id); err != nil {
				return err
			}
			*dst = append(*dst, id)
		}
		return rows.Err()
	}
	if err := ids(`SELECT r.id FROM library_item l JOIN release r ON r.dir = l.ref WHERE l.user_id=? AND l.kind='album'`, &lib.Albums); err != nil {
		return lib, err
	}
	if err := ids(`SELECT t.id FROM library_item l JOIN track t ON t.path = l.ref WHERE l.user_id=? AND l.kind='track'`, &lib.Tracks); err != nil {
		return lib, err
	}
	if err := ids(`SELECT DISTINCT t.release_id FROM library_item l JOIN track t ON t.path = l.ref WHERE l.user_id=? AND l.kind='track'`, &lib.TrackAlbums); err != nil {
		return lib, err
	}
	owned, err := s.OwnedReleases(uid)
	if err != nil {
		return lib, err
	}
	lib.Owned = owned
	rows, err := s.db.Query(`SELECT ref FROM library_item WHERE user_id=? AND kind='artist' ORDER BY ref COLLATE NOCASE`, uid)
	if err != nil {
		return lib, err
	}
	defer rows.Close()
	for rows.Next() {
		var n string
		if err := rows.Scan(&n); err != nil {
			return lib, err
		}
		lib.Artists = append(lib.Artists, n)
	}
	return lib, rows.Err()
}

// SetLibrary adds or removes one saved item.
func (s *Store) SetLibrary(uid int64, kind, ref string, on bool) error {
	if on {
		_, err := s.db.Exec(`INSERT OR IGNORE INTO library_item(user_id, kind, ref, added_at) VALUES(?,?,?,?)`, uid, kind, ref, time.Now().Unix())
		return err
	}
	_, err := s.db.Exec(`DELETE FROM library_item WHERE user_id=? AND kind=? AND ref=?`, uid, kind, ref)
	return err
}

// --- playlists ---

type Playlist struct {
	ID        int64   `json:"id"`
	Name      string  `json:"name"`
	Count     int     `json:"count"`
	TotalMs   int64   `json:"totalMs"`
	CreatedAt int64   `json:"createdAt"`
	UpdatedAt int64   `json:"updatedAt"`
	Art       []int64 `json:"art"` // up to four releases with cover art, for a mosaic
}

// PlaylistItem is one entry: its own id (an entry can appear twice) and the track.
type PlaylistItem struct {
	ItemID int64 `json:"itemId"`
	TrackRow
}

func (s *Store) Playlists(uid int64) ([]Playlist, error) {
	rows, err := s.db.Query(`SELECT p.id, p.name, p.created_at, p.updated_at,
		COUNT(t.id), COALESCE(SUM(t.duration_ms), 0)
		FROM playlist p
		LEFT JOIN playlist_item i ON i.playlist_id = p.id
		LEFT JOIN track t ON t.path = i.path
		WHERE p.user_id=? GROUP BY p.id ORDER BY p.updated_at DESC, p.id DESC`, uid)
	if err != nil {
		return nil, err
	}
	out := []Playlist{}
	for rows.Next() {
		p := Playlist{Art: []int64{}}
		if err := rows.Scan(&p.ID, &p.Name, &p.CreatedAt, &p.UpdatedAt, &p.Count, &p.TotalMs); err != nil {
			rows.Close()
			return nil, err
		}
		out = append(out, p)
	}
	rows.Close()
	if err := rows.Err(); err != nil {
		return nil, err
	}
	for k := range out {
		ar, err := s.db.Query(`SELECT r.id FROM playlist_item i JOIN track t ON t.path = i.path JOIN release r ON r.id = t.release_id
			WHERE i.playlist_id=? AND r.art <> '' GROUP BY r.id ORDER BY MIN(i.pos) LIMIT 4`, out[k].ID)
		if err != nil {
			return nil, err
		}
		for ar.Next() {
			var id int64
			if err := ar.Scan(&id); err != nil {
				ar.Close()
				return nil, err
			}
			out[k].Art = append(out[k].Art, id)
		}
		ar.Close()
	}
	return out, nil
}

func (s *Store) ownsPlaylist(uid, pid int64) error {
	var n int
	if err := s.db.QueryRow(`SELECT COUNT(*) FROM playlist WHERE id=? AND user_id=?`, pid, uid).Scan(&n); err != nil {
		return err
	}
	if n == 0 {
		return ErrNotFound
	}
	return nil
}

func (s *Store) CreatePlaylist(uid int64, name string) (int64, error) {
	now := time.Now().Unix()
	res, err := s.db.Exec(`INSERT INTO playlist(user_id, name, created_at, updated_at) VALUES(?,?,?,?)`, uid, name, now, now)
	if err != nil {
		return 0, err
	}
	return res.LastInsertId()
}

func (s *Store) RenamePlaylist(uid, pid int64, name string) error {
	res, err := s.db.Exec(`UPDATE playlist SET name=?, updated_at=? WHERE id=? AND user_id=?`, name, time.Now().Unix(), pid, uid)
	if err != nil {
		return err
	}
	if n, _ := res.RowsAffected(); n == 0 {
		return ErrNotFound
	}
	return nil
}

func (s *Store) DeletePlaylist(uid, pid int64) error {
	res, err := s.db.Exec(`DELETE FROM playlist WHERE id=? AND user_id=?`, pid, uid)
	if err != nil {
		return err
	}
	if n, _ := res.RowsAffected(); n == 0 {
		return ErrNotFound
	}
	return nil
}

// AddToPlaylist appends tracks (by file path) and returns how many were added.
func (s *Store) AddToPlaylist(uid, pid int64, paths []string) (int, error) {
	if err := s.ownsPlaylist(uid, pid); err != nil {
		return 0, err
	}
	tx, err := s.db.Begin()
	if err != nil {
		return 0, err
	}
	defer tx.Rollback()
	var pos int64
	if err := tx.QueryRow(`SELECT COALESCE(MAX(pos), 0) FROM playlist_item WHERE playlist_id=?`, pid).Scan(&pos); err != nil {
		return 0, err
	}
	now := time.Now().Unix()
	for _, p := range paths {
		pos++
		if _, err := tx.Exec(`INSERT INTO playlist_item(playlist_id, pos, path, added_at) VALUES(?,?,?,?)`, pid, pos, p, now); err != nil {
			return 0, err
		}
	}
	if _, err := tx.Exec(`UPDATE playlist SET updated_at=? WHERE id=?`, now, pid); err != nil {
		return 0, err
	}
	return len(paths), tx.Commit()
}

// SetPlaylistOrder makes the playlist exactly the given entries, in that
// order: entries left out are removed. Ids that are not in the playlist are
// ignored.
func (s *Store) SetPlaylistOrder(uid, pid int64, itemIDs []int64) error {
	if err := s.ownsPlaylist(uid, pid); err != nil {
		return err
	}
	tx, err := s.db.Begin()
	if err != nil {
		return err
	}
	defer tx.Rollback()
	if _, err := tx.Exec(`UPDATE playlist_item SET pos = -1 WHERE playlist_id=?`, pid); err != nil {
		return err
	}
	for k, id := range itemIDs {
		if _, err := tx.Exec(`UPDATE playlist_item SET pos=? WHERE id=? AND playlist_id=?`, k+1, id, pid); err != nil {
			return err
		}
	}
	// Entries whose file is currently missing were never offered to the client;
	// they keep their place at the end rather than being dropped by a reorder.
	if _, err := tx.Exec(`UPDATE playlist_item SET pos = 1000000 + id WHERE playlist_id=? AND pos = -1
		AND path NOT IN (SELECT path FROM track)`, pid); err != nil {
		return err
	}
	if _, err := tx.Exec(`DELETE FROM playlist_item WHERE playlist_id=? AND pos = -1`, pid); err != nil {
		return err
	}
	if _, err := tx.Exec(`UPDATE playlist SET updated_at=? WHERE id=?`, time.Now().Unix(), pid); err != nil {
		return err
	}
	return tx.Commit()
}

// PlaylistItems returns the playlist's name and its playable entries in order.
func (s *Store) PlaylistItems(uid, pid int64) (string, []PlaylistItem, error) {
	var name string
	if err := s.db.QueryRow(`SELECT name FROM playlist WHERE id=? AND user_id=?`, pid, uid).Scan(&name); err != nil {
		if errors.Is(err, sql.ErrNoRows) {
			return "", nil, ErrNotFound
		}
		return "", nil, err
	}
	rows, err := s.db.Query(`SELECT i.id, t.id, t.release_id, t.disc, t.trackno, t.title, t.artist,
		t.duration_ms, t.codec, t.sample_rate, t.bits, t.channels, t.size,
		r.album, r.album_artist, r.album_artist_sort, r.year, r.genre, r.media, r.label, r.source,
		r.discogs_id, r.mb_id, r.is_various,
		CASE WHEN r.art <> '' THEN 1 ELSE 0 END AS has_art
		FROM playlist_item i JOIN track t ON t.path = i.path JOIN release r ON r.id = t.release_id
		WHERE i.playlist_id=? ORDER BY i.pos, i.id`, pid)
	if err != nil {
		return "", nil, err
	}
	defer rows.Close()
	out := []PlaylistItem{}
	for rows.Next() {
		var it PlaylistItem
		t := &it.TrackRow
		if err := rows.Scan(&it.ItemID, &t.ID, &t.ReleaseID, &t.Disc, &t.TrackNo, &t.Title, &t.Artist,
			&t.DurationMs, &t.Codec, &t.SampleRate, &t.Bits, &t.Channels, &t.Size,
			&t.Album, &t.AlbumArtist, &t.AlbumArtistSort, &t.Year, &t.Genre, &t.Media, &t.Label, &t.Source,
			&t.DiscogsID, &t.MBID, &t.IsVarious, &t.HasArt); err != nil {
			return "", nil, err
		}
		out = append(out, it)
	}
	return name, out, rows.Err()
}

// TrackPaths maps track ids to file paths, keeping the order given (unknown
// ids are skipped).
func (s *Store) TrackPaths(ids []int64) ([]string, error) {
	if len(ids) == 0 {
		return nil, nil
	}
	byID := make(map[int64]string, len(ids))
	const chunk = 500
	for i := 0; i < len(ids); i += chunk {
		part := ids[i:min(i+chunk, len(ids))]
		args := make([]any, len(part))
		for k, id := range part {
			args[k] = id
		}
		rows, err := s.db.Query(`SELECT id, path FROM track WHERE id IN (?`+strings.Repeat(",?", len(part)-1)+`)`, args...)
		if err != nil {
			return nil, err
		}
		for rows.Next() {
			var id int64
			var p string
			if err := rows.Scan(&id, &p); err != nil {
				rows.Close()
				return nil, err
			}
			byID[id] = p
		}
		rows.Close()
	}
	out := make([]string, 0, len(ids))
	for _, id := range ids {
		if p, ok := byID[id]; ok {
			out = append(out, p)
		}
	}
	return out, nil
}

// ReleaseTrackPaths lists an album's tracks in playing order.
func (s *Store) ReleaseTrackPaths(releaseID int64) ([]string, error) {
	rows, err := s.db.Query(`SELECT path FROM track WHERE release_id=? ORDER BY disc, trackno, path`, releaseID)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []string
	for rows.Next() {
		var p string
		if err := rows.Scan(&p); err != nil {
			return nil, err
		}
		out = append(out, p)
	}
	return out, rows.Err()
}

// --- which form of a name to show, for one artist, album or track ---

// NameOverride is one account's choice for one thing. ID is the album's or
// track's present id (0 for an artist, or if the files are gone).
type NameOverride struct {
	Kind, Ref, Form string
	ID              int64
}

func (s *Store) NameOverrides(uid int64) ([]NameOverride, error) {
	rows, err := s.db.Query(`
		SELECT o.kind, o.ref, o.form, COALESCE(CASE o.kind WHEN 'album' THEN r.id WHEN 'track' THEN t.id END, 0)
		FROM name_override o
		LEFT JOIN release r ON o.kind='album' AND r.dir=o.ref
		LEFT JOIN track t ON o.kind='track' AND t.path=o.ref
		WHERE o.user_id=?`, uid)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []NameOverride
	for rows.Next() {
		var o NameOverride
		if err := rows.Scan(&o.Kind, &o.Ref, &o.Form, &o.ID); err != nil {
			return nil, err
		}
		out = append(out, o)
	}
	return out, rows.Err()
}

// SetNameOverride records the choice; an empty form removes it.
func (s *Store) SetNameOverride(uid int64, kind, ref, form string) error {
	if form == "" {
		_, err := s.db.Exec(`DELETE FROM name_override WHERE user_id=? AND kind=? AND ref=?`, uid, kind, ref)
		return err
	}
	_, err := s.db.Exec(`INSERT INTO name_override(user_id, kind, ref, form) VALUES(?,?,?,?)
		ON CONFLICT(user_id, kind, ref) DO UPDATE SET form=excluded.form`, uid, kind, ref, form)
	return err
}
