package store

import (
	"database/sql"
	"fmt"
)

// API tokens: long-lived credentials for programs (an MCP client, a script)
// rather than people. Each belongs to an account and carries its own access
// level, which can be lower than the account's but never higher. Only a hash
// of the token is stored.

func applyTokenSchema(db *sql.DB) error {
	_, err := db.Exec(`
		CREATE TABLE IF NOT EXISTS api_token(
		  id         INTEGER PRIMARY KEY AUTOINCREMENT,
		  name       TEXT NOT NULL,
		  hash       TEXT UNIQUE NOT NULL,           -- hex SHA-256 of the token
		  hint       TEXT NOT NULL DEFAULT '',       -- its last few characters, to tell tokens apart
		  user_id    INTEGER NOT NULL REFERENCES app_user(id) ON DELETE CASCADE,
		  role       TEXT NOT NULL,
		  created_at INTEGER NOT NULL DEFAULT 0,
		  expires_at INTEGER NOT NULL DEFAULT 0,     -- 0 = never
		  last_used  INTEGER NOT NULL DEFAULT 0
		);`)
	if err != nil {
		return fmt.Errorf("apply token schema: %w", err)
	}
	return nil
}

type APIToken struct {
	ID        int64  `json:"id"`
	Name      string `json:"name"`
	Hint      string `json:"hint"`
	Username  string `json:"username"`
	Role      string `json:"role"`
	CreatedAt int64  `json:"createdAt"`
	ExpiresAt int64  `json:"expiresAt"`
	LastUsed  int64  `json:"lastUsed"`
}

func (s *Store) CreateAPIToken(name, hash, hint string, userID int64, role string, now, expiresAt int64) (int64, error) {
	res, err := s.db.Exec(`INSERT INTO api_token(name, hash, hint, user_id, role, created_at, expires_at) VALUES(?,?,?,?,?,?,?)`,
		name, hash, hint, userID, role, now, expiresAt)
	if err != nil {
		return 0, err
	}
	return res.LastInsertId()
}

// APITokenAccount resolves a token hash to the account it acts as, the
// account's own access level and the token's. ok is false for an unknown or
// expired token. Use is noted at most once a minute.
func (s *Store) APITokenAccount(hash string, now int64) (tokenID, userID int64, username, userRole, tokenRole string, ok bool) {
	var last int64
	err := s.db.QueryRow(`SELECT t.id, u.id, u.username, u.role, t.role, t.last_used FROM api_token t
		JOIN app_user u ON u.id = t.user_id
		WHERE t.hash=? AND (t.expires_at = 0 OR t.expires_at > ?)`, hash, now).
		Scan(&tokenID, &userID, &username, &userRole, &tokenRole, &last)
	if err != nil {
		return 0, 0, "", "", "", false
	}
	if now-last > 60 {
		s.db.Exec(`UPDATE api_token SET last_used=? WHERE id=?`, now, tokenID)
	}
	return tokenID, userID, username, userRole, tokenRole, true
}

func (s *Store) ListAPITokens() ([]APIToken, error) {
	rows, err := s.db.Query(`SELECT t.id, t.name, t.hint, u.username, t.role, t.created_at, t.expires_at, t.last_used
		FROM api_token t JOIN app_user u ON u.id = t.user_id ORDER BY t.created_at DESC, t.id DESC`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := []APIToken{}
	for rows.Next() {
		var t APIToken
		if err := rows.Scan(&t.ID, &t.Name, &t.Hint, &t.Username, &t.Role, &t.CreatedAt, &t.ExpiresAt, &t.LastUsed); err != nil {
			return nil, err
		}
		out = append(out, t)
	}
	return out, rows.Err()
}

// DeleteAPIToken revokes a token. It reports whether there was one.
func (s *Store) DeleteAPIToken(id int64) (bool, error) {
	res, err := s.db.Exec(`DELETE FROM api_token WHERE id=?`, id)
	if err != nil {
		return false, err
	}
	n, _ := res.RowsAffected()
	return n > 0, nil
}

// APITokenOwner: the account a token acts as.
func (s *Store) APITokenOwner(id int64) (userID int64, ok bool) {
	err := s.db.QueryRow(`SELECT user_id FROM api_token WHERE id=?`, id).Scan(&userID)
	return userID, err == nil
}
