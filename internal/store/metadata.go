package store

import (
	"database/sql"
	"fmt"
	"time"
)

// Listening metadata gathered from outside (Last.fm): tags and similarity for
// artists, similar-track lists for radio seeds. Internal only: it drives radio
// and is never shown. Keyed by normalised names, not catalogue ids.

func applyMetaSchema(db *sql.DB) error {
	_, err := db.Exec(`
		CREATE TABLE IF NOT EXISTS meta_tag(
		  kind   TEXT NOT NULL,   -- 'artist'
		  ref    TEXT NOT NULL,   -- normalised name
		  name   TEXT NOT NULL,
		  weight REAL NOT NULL,
		  PRIMARY KEY(kind, ref, name)
		);
		CREATE TABLE IF NOT EXISTS meta_similar(
		  kind  TEXT NOT NULL,    -- 'artist' | 'track'
		  ref   TEXT NOT NULL,    -- normalised artist, or artist<TAB>title
		  other TEXT NOT NULL,    -- same shape as ref
		  score REAL NOT NULL,
		  PRIMARY KEY(kind, ref, other)
		);
		CREATE TABLE IF NOT EXISTS meta_fetch(
		  kind       TEXT NOT NULL,
		  ref        TEXT NOT NULL,
		  fetched_at INTEGER NOT NULL,
		  found      INTEGER NOT NULL DEFAULT 1,
		  PRIMARY KEY(kind, ref)
		);
		CREATE TABLE IF NOT EXISTS match_proposal(
		  dir        TEXT NOT NULL,     -- release directory
		  source     TEXT NOT NULL,     -- 'mb' | 'discogs'
		  cand_id    TEXT NOT NULL DEFAULT '',
		  score      REAL NOT NULL DEFAULT 0,
		  tier       TEXT NOT NULL,     -- 'high' | 'review' | 'none'
		  status     TEXT NOT NULL DEFAULT 'pending', -- pending | applied | rejected
		  summary    TEXT NOT NULL DEFAULT '{}',      -- JSON shown in the review list
		  details    TEXT NOT NULL DEFAULT '',        -- JSON of the chosen release, for applying
		  updated_at INTEGER NOT NULL DEFAULT 0,
		  PRIMARY KEY(dir, source)
		);
		CREATE TABLE IF NOT EXISTS release_owner(
		  dir     TEXT PRIMARY KEY,
		  user_id INTEGER NOT NULL REFERENCES app_user(id) ON DELETE CASCADE
		);
		CREATE TABLE IF NOT EXISTS user_secret(
		  user_id INTEGER NOT NULL REFERENCES app_user(id) ON DELETE CASCADE,
		  key     TEXT NOT NULL,
		  value   TEXT NOT NULL,
		  PRIMARY KEY(user_id, key)
		);`)
	if err != nil {
		return fmt.Errorf("apply metadata schema: %w", err)
	}
	return nil
}

// Scored is a name with a weight.
type Scored struct {
	Name  string
	Score float64
}

// MetaFetched returns when (unix) the item's metadata was last fetched; 0 = never.
func (s *Store) MetaFetched(kind, ref string) int64 {
	var at int64
	s.db.QueryRow(`SELECT fetched_at FROM meta_fetch WHERE kind=? AND ref=?`, kind, ref).Scan(&at)
	return at
}

// MetaFetchedAll returns the fetch time of everything of one kind.
func (s *Store) MetaFetchedAll(kind string) (map[string]int64, error) {
	rows, err := s.db.Query(`SELECT ref, fetched_at FROM meta_fetch WHERE kind=?`, kind)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := map[string]int64{}
	for rows.Next() {
		var r string
		var at int64
		if err := rows.Scan(&r, &at); err != nil {
			return nil, err
		}
		out[r] = at
	}
	return out, rows.Err()
}

// SetMeta replaces what is known about one item. tags may be nil (tracks).
func (s *Store) SetMeta(kind, ref string, tags, similar []Scored, found bool) error {
	tx, err := s.db.Begin()
	if err != nil {
		return err
	}
	defer tx.Rollback()
	if _, err := tx.Exec(`DELETE FROM meta_tag WHERE kind=? AND ref=?`, kind, ref); err != nil {
		return err
	}
	if _, err := tx.Exec(`DELETE FROM meta_similar WHERE kind=? AND ref=?`, kind, ref); err != nil {
		return err
	}
	for _, t := range tags {
		if _, err := tx.Exec(`INSERT OR REPLACE INTO meta_tag(kind, ref, name, weight) VALUES(?,?,?,?)`, kind, ref, t.Name, t.Score); err != nil {
			return err
		}
	}
	for _, t := range similar {
		if _, err := tx.Exec(`INSERT OR REPLACE INTO meta_similar(kind, ref, other, score) VALUES(?,?,?,?)`, kind, ref, t.Name, t.Score); err != nil {
			return err
		}
	}
	f := 0
	if found {
		f = 1
	}
	if _, err := tx.Exec(`INSERT INTO meta_fetch(kind, ref, fetched_at, found) VALUES(?,?,?,?)
		ON CONFLICT(kind, ref) DO UPDATE SET fetched_at=excluded.fetched_at, found=excluded.found`, kind, ref, time.Now().Unix(), f); err != nil {
		return err
	}
	return tx.Commit()
}

// MetaTags returns every item's tag weights for one kind: ref -> tag -> weight.
func (s *Store) MetaTags(kind string) (map[string]map[string]float64, error) {
	rows, err := s.db.Query(`SELECT ref, name, weight FROM meta_tag WHERE kind=?`, kind)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := map[string]map[string]float64{}
	for rows.Next() {
		var ref, name string
		var w float64
		if err := rows.Scan(&ref, &name, &w); err != nil {
			return nil, err
		}
		if out[ref] == nil {
			out[ref] = map[string]float64{}
		}
		out[ref][name] = w
	}
	return out, rows.Err()
}

// MetaSimilar returns what one item is similar to: other -> score.
func (s *Store) MetaSimilar(kind, ref string) (map[string]float64, error) {
	rows, err := s.db.Query(`SELECT other, score FROM meta_similar WHERE kind=? AND ref=?`, kind, ref)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := map[string]float64{}
	for rows.Next() {
		var o string
		var sc float64
		if err := rows.Scan(&o, &sc); err != nil {
			return nil, err
		}
		out[o] = sc
	}
	return out, rows.Err()
}

// MetaCounts: how many items of a kind have been looked up, and how many were found.
func (s *Store) MetaCounts(kind string) (fetched, found int) {
	s.db.QueryRow(`SELECT COUNT(*), COALESCE(SUM(found), 0) FROM meta_fetch WHERE kind=?`, kind).Scan(&fetched, &found)
	return
}

// MetaSimilarAll returns every item's similar list for one kind: ref -> other -> score.
func (s *Store) MetaSimilarAll(kind string) (map[string]map[string]float64, error) {
	rows, err := s.db.Query(`SELECT ref, other, score FROM meta_similar WHERE kind=?`, kind)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := map[string]map[string]float64{}
	for rows.Next() {
		var ref, o string
		var sc float64
		if err := rows.Scan(&ref, &o, &sc); err != nil {
			return nil, err
		}
		if out[ref] == nil {
			out[ref] = map[string]float64{}
		}
		out[ref][o] = sc
	}
	return out, rows.Err()
}

// LibraryArtists lists every distinct artist credited on an album or a track.
func (s *Store) LibraryArtists() ([]string, error) {
	rows, err := s.db.Query(`SELECT album_artist FROM release WHERE album_artist <> '' AND is_various = 0
		UNION SELECT artist FROM track WHERE artist <> ''`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []string
	for rows.Next() {
		var n string
		if err := rows.Scan(&n); err != nil {
			return nil, err
		}
		out = append(out, n)
	}
	return out, rows.Err()
}

// TrackRowByID returns one track with its album context.
func (s *Store) TrackRowByID(id int64) (TrackRow, error) {
	all, err := s.ListTracks()
	if err != nil {
		return TrackRow{}, err
	}
	for _, t := range all {
		if t.ID == id {
			return t, nil
		}
	}
	return TrackRow{}, ErrNotFound
}

// --- per-account secrets (never sent to the browser) ---

func (s *Store) UserSecret(uid int64, key string) string {
	var v string
	s.db.QueryRow(`SELECT value FROM user_secret WHERE user_id=? AND key=?`, uid, key).Scan(&v)
	return v
}

func (s *Store) SetUserSecret(uid int64, key, value string) error {
	if value == "" {
		_, err := s.db.Exec(`DELETE FROM user_secret WHERE user_id=? AND key=?`, uid, key)
		return err
	}
	_, err := s.db.Exec(`INSERT INTO user_secret(user_id, key, value) VALUES(?,?,?)
		ON CONFLICT(user_id, key) DO UPDATE SET value=excluded.value`, uid, key, value)
	return err
}

// --- bulk matching proposals ---

type MatchProposal struct {
	Dir       string
	Source    string
	CandID    string
	Score     float64
	Tier      string
	Status    string
	Summary   string
	Details   string
	UpdatedAt int64
}

func (s *Store) SaveProposal(p MatchProposal) error {
	_, err := s.db.Exec(`INSERT INTO match_proposal(dir, source, cand_id, score, tier, status, summary, details, updated_at)
		VALUES(?,?,?,?,?,?,?,?,?)
		ON CONFLICT(dir, source) DO UPDATE SET cand_id=excluded.cand_id, score=excluded.score, tier=excluded.tier,
		  status=excluded.status, summary=excluded.summary, details=excluded.details, updated_at=excluded.updated_at`,
		p.Dir, p.Source, p.CandID, p.Score, p.Tier, p.Status, p.Summary, p.Details, time.Now().Unix())
	return err
}

func (s *Store) SetProposalStatus(dir, source, status string) error {
	_, err := s.db.Exec(`UPDATE match_proposal SET status=?, updated_at=? WHERE dir=? AND source=?`, status, time.Now().Unix(), dir, source)
	return err
}

func (s *Store) Proposal(dir, source string) (MatchProposal, error) {
	var p MatchProposal
	err := s.db.QueryRow(`SELECT dir, source, cand_id, score, tier, status, summary, details, updated_at
		FROM match_proposal WHERE dir=? AND source=?`, dir, source).Scan(&p.Dir, &p.Source, &p.CandID, &p.Score, &p.Tier, &p.Status, &p.Summary, &p.Details, &p.UpdatedAt)
	if err != nil {
		return p, ErrNotFound
	}
	return p, nil
}

// Proposals lists every proposal for one source, without the bulky details.
func (s *Store) Proposals(source string) ([]MatchProposal, error) {
	rows, err := s.db.Query(`SELECT dir, source, cand_id, score, tier, status, summary, updated_at
		FROM match_proposal WHERE source=?`, source)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []MatchProposal
	for rows.Next() {
		var p MatchProposal
		if err := rows.Scan(&p.Dir, &p.Source, &p.CandID, &p.Score, &p.Tier, &p.Status, &p.Summary, &p.UpdatedAt); err != nil {
			return nil, err
		}
		out = append(out, p)
	}
	return out, rows.Err()
}

// --- ownership ---
// An album can have an owner: the account named in release_owner for its
// directory. Kept by directory so it survives rescans. There is no default:
// an album nobody has been named for (anything added later) has no owner.

func (s *Store) userIDByName(name string) int64 {
	var id int64
	s.db.QueryRow(`SELECT id FROM app_user WHERE username=?`, name).Scan(&id)
	return id
}

// OwnedReleases lists the albums an account owns.
func (s *Store) OwnedReleases(uid int64) ([]int64, error) {
	rows, err := s.db.Query(`SELECT r.id FROM release r JOIN release_owner o ON o.dir = r.dir WHERE o.user_id = ?`, uid)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := []int64{}
	for rows.Next() {
		var id int64
		if err := rows.Scan(&id); err != nil {
			return nil, err
		}
		out = append(out, id)
	}
	return out, rows.Err()
}

// AssignUnowned makes one account the owner of every album in the catalogue
// that has no owner yet, and reports how many that was.
func (s *Store) AssignUnowned(username string) (int64, error) {
	uid := s.userIDByName(username)
	if uid == 0 {
		return 0, ErrNotFound
	}
	res, err := s.db.Exec(`INSERT INTO release_owner(dir, user_id)
		SELECT r.dir, ? FROM release r WHERE r.dir NOT IN (SELECT dir FROM release_owner)`, uid)
	if err != nil {
		return 0, err
	}
	return res.RowsAffected()
}

// OwnerCounts: how many albums each account owns, and how many have no owner.
func (s *Store) OwnerCounts() (map[string]int, int, error) {
	out := map[string]int{}
	rows, err := s.db.Query(`SELECT u.username, COUNT(*) FROM release r JOIN release_owner o ON o.dir = r.dir JOIN app_user u ON u.id = o.user_id GROUP BY u.id`)
	if err != nil {
		return nil, 0, err
	}
	defer rows.Close()
	for rows.Next() {
		var n string
		var c int
		if err := rows.Scan(&n, &c); err != nil {
			return nil, 0, err
		}
		out[n] = c
	}
	var none int
	s.db.QueryRow(`SELECT COUNT(*) FROM release WHERE dir NOT IN (SELECT dir FROM release_owner)`).Scan(&none)
	return out, none, rows.Err()
}

// SetOwner records an album's owner explicitly ("" removes it).
func (s *Store) SetOwner(dir, username string) error {
	if username == "" {
		_, err := s.db.Exec(`DELETE FROM release_owner WHERE dir=?`, dir)
		return err
	}
	uid := s.userIDByName(username)
	if uid == 0 {
		return ErrNotFound
	}
	_, err := s.db.Exec(`INSERT INTO release_owner(dir, user_id) VALUES(?,?) ON CONFLICT(dir) DO UPDATE SET user_id=excluded.user_id`, dir, uid)
	return err
}

// ReleaseIDByDir finds the album catalogued from a directory.
func (s *Store) ReleaseIDByDir(dir string) (int64, error) {
	var id int64
	if err := s.db.QueryRow(`SELECT id FROM release WHERE dir=?`, dir).Scan(&id); err != nil {
		return 0, ErrNotFound
	}
	return id, nil
}

// OwnerNames maps album directory to its owner's account name.
func (s *Store) OwnerNames() (map[string]string, error) {
	rows, err := s.db.Query(`SELECT o.dir, u.username FROM release_owner o JOIN app_user u ON u.id = o.user_id`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := map[string]string{}
	for rows.Next() {
		var d, n string
		if err := rows.Scan(&d, &n); err != nil {
			return nil, err
		}
		out[d] = n
	}
	return out, rows.Err()
}

// OwnerID returns the id of the account that owns the album in dir (0 = nobody).
func (s *Store) OwnerID(dir string) int64 {
	var id int64
	s.db.QueryRow(`SELECT user_id FROM release_owner WHERE dir=?`, dir).Scan(&id)
	return id
}

// UserExists reports whether an account with this name exists.
func (s *Store) UserExists(name string) bool { return s.userIDByName(name) != 0 }

// TrackFile is one catalogued file and the album directory it belongs to.
type TrackFile struct {
	Dir  string
	Path string
}

func (s *Store) TrackFiles() ([]TrackFile, error) {
	rows, err := s.db.Query(`SELECT r.dir, t.path FROM track t JOIN release r ON r.id = t.release_id`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []TrackFile
	for rows.Next() {
		var t TrackFile
		if err := rows.Scan(&t.Dir, &t.Path); err != nil {
			return nil, err
		}
		out = append(out, t)
	}
	return out, rows.Err()
}

// AlbumSavers lists the accounts (other than notUID) that have this album
// saved in their library, earliest first.
func (s *Store) AlbumSavers(dir string, notUID int64) ([]int64, error) {
	rows, err := s.db.Query(`SELECT user_id FROM library_item WHERE kind='album' AND ref=? AND user_id<>? ORDER BY added_at, user_id`, dir, notUID)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []int64
	for rows.Next() {
		var id int64
		if err := rows.Scan(&id); err != nil {
			return nil, err
		}
		out = append(out, id)
	}
	return out, rows.Err()
}

// TransferAlbum makes uid the album's owner (it no longer needs to be in
// their saved list: owning it puts it in their library).
func (s *Store) TransferAlbum(dir string, uid int64) error {
	tx, err := s.db.Begin()
	if err != nil {
		return err
	}
	defer tx.Rollback()
	if _, err := tx.Exec(`INSERT INTO release_owner(dir, user_id) VALUES(?,?) ON CONFLICT(dir) DO UPDATE SET user_id=excluded.user_id`, dir, uid); err != nil {
		return err
	}
	if _, err := tx.Exec(`DELETE FROM library_item WHERE kind='album' AND ref=? AND user_id=?`, dir, uid); err != nil {
		return err
	}
	return tx.Commit()
}

// DeleteRelease drops an album from the catalogue along with everything
// recorded about its directory (owner, variant membership, proposals, saves).
func (s *Store) DeleteRelease(dir string) error {
	tx, err := s.db.Begin()
	if err != nil {
		return err
	}
	defer tx.Rollback()
	for _, q := range []string{
		`DELETE FROM variant_member WHERE dir=?`,
		`DELETE FROM release_owner WHERE dir=?`,
		`DELETE FROM match_proposal WHERE dir=?`,
		`DELETE FROM library_item WHERE kind='album' AND ref=?`,
		`DELETE FROM library_item WHERE kind='track' AND ref IN (SELECT t.path FROM track t JOIN release r ON r.id=t.release_id WHERE r.dir=?)`,
		`DELETE FROM release WHERE dir=?`,
	} {
		if _, err := tx.Exec(q, dir); err != nil {
			return err
		}
	}
	// a group left with a single member is no longer a group
	if _, err := tx.Exec(`DELETE FROM variant_member WHERE gid IN (SELECT gid FROM variant_member GROUP BY gid HAVING COUNT(*) < 2)`); err != nil {
		return err
	}
	if _, err := tx.Exec(`DELETE FROM variant_group WHERE gid NOT IN (SELECT gid FROM variant_member)`); err != nil {
		return err
	}
	return tx.Commit()
}

// MergeDirs records that the albums in from have been folded into the album
// at into, their files moved as paths says (old path -> new path). Everything
// kept by file path follows the files; everything kept about the emptied
// directories is dropped, except that an account which had one of them saved
// now has the merged album saved. The merged album's own catalogue row is
// renamePathsTx points everything kept per track file (analysis, lyrics,
// playlist entries, saved tracks) at the files' new paths.
func renamePathsTx(tx *sql.Tx, paths map[string]string) error {
	for old, to := range paths {
		for _, q := range []string{
			`UPDATE OR REPLACE analysis SET path=? WHERE path=?`,
			`UPDATE OR REPLACE lyrics SET path=? WHERE path=?`,
			`UPDATE playlist_item SET path=? WHERE path=?`,
			`UPDATE OR REPLACE library_item SET ref=? WHERE kind='track' AND ref=?`,
			`UPDATE OR REPLACE name_override SET ref=? WHERE kind='track' AND ref=?`,
		} {
			if _, err := tx.Exec(q, to, old); err != nil {
				return err
			}
		}
	}
	return nil
}

// MoveDir records that an album's folder is somewhere else now (in another
// source), with its track files at new paths: the album keeps its row, and
// everything kept per album or per track file follows.
func (s *Store) MoveDir(oldDir, newDir, source string, paths map[string]string) error {
	tx, err := s.db.Begin()
	if err != nil {
		return err
	}
	defer tx.Rollback()
	if err := renamePathsTx(tx, paths); err != nil {
		return err
	}
	for old, to := range paths {
		if _, err := tx.Exec(`UPDATE track SET path=? WHERE path=?`, to, old); err != nil {
			return err
		}
	}
	for _, q := range []string{
		`UPDATE release SET dir=?1, source=?3 WHERE dir=?2`,
		`UPDATE variant_member SET dir=?1 WHERE dir=?2 AND ?3 != ''`,
		`UPDATE variant_group SET primary_dir=?1 WHERE primary_dir=?2 AND ?3 != ''`,
		`UPDATE OR REPLACE match_proposal SET dir=?1 WHERE dir=?2 AND ?3 != ''`,
		`UPDATE OR REPLACE release_owner SET dir=?1 WHERE dir=?2 AND ?3 != ''`,
		`UPDATE OR REPLACE library_item SET ref=?1 WHERE kind='album' AND ref=?2 AND ?3 != ''`,
		`UPDATE OR REPLACE name_override SET ref=?1 WHERE kind='album' AND ref=?2 AND ?3 != ''`,
	} {
		if _, err := tx.Exec(q, newDir, oldDir, source); err != nil {
			return err
		}
	}
	return tx.Commit()
}

// RenamePaths records that track files have new paths (see renamePathsTx).
func (s *Store) RenamePaths(paths map[string]string) error {
	tx, err := s.db.Begin()
	if err != nil {
		return err
	}
	defer tx.Rollback()
	if err := renamePathsTx(tx, paths); err != nil {
		return err
	}
	return tx.Commit()
}

// rebuilt by rescanning it afterwards.
func (s *Store) MergeDirs(into string, from []string, paths map[string]string) error {
	tx, err := s.db.Begin()
	if err != nil {
		return err
	}
	defer tx.Rollback()
	if err := renamePathsTx(tx, paths); err != nil {
		return err
	}
	for _, dir := range from {
		for _, q := range []string{
			`UPDATE OR IGNORE library_item SET ref=?1 WHERE kind='album' AND ref=?2`,
			`DELETE FROM library_item WHERE kind='album' AND ref=?2`,
		} {
			if _, err := tx.Exec(q, into, dir); err != nil {
				return err
			}
		}
		for _, q := range []string{
			`DELETE FROM variant_member WHERE dir=?`,
			`DELETE FROM release_owner WHERE dir=?`,
			`DELETE FROM match_proposal WHERE dir=?`,
			`DELETE FROM release WHERE dir=?`,
		} {
			if _, err := tx.Exec(q, dir); err != nil {
				return err
			}
		}
	}
	// (the owner of the merged album does not also need it in their saved list)
	if _, err := tx.Exec(`DELETE FROM library_item WHERE kind='album' AND ref=?1 AND user_id IN (SELECT user_id FROM release_owner WHERE dir=?1)`, into); err != nil {
		return err
	}
	// its own match proposal described a different set of tracks
	if _, err := tx.Exec(`DELETE FROM match_proposal WHERE dir=?`, into); err != nil {
		return err
	}
	if _, err := tx.Exec(`DELETE FROM variant_member WHERE gid IN (SELECT gid FROM variant_member GROUP BY gid HAVING COUNT(*) < 2)`); err != nil {
		return err
	}
	if _, err := tx.Exec(`DELETE FROM variant_group WHERE gid NOT IN (SELECT gid FROM variant_member)`); err != nil {
		return err
	}
	return tx.Commit()
}
