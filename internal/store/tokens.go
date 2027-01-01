// SPDX-License-Identifier: Apache-2.0

package store

import (
	"crypto/rand"
	"database/sql"
	"encoding/base64"
	"errors"
	"fmt"
	"strings"
	"time"
)

// APITokenPrefix starts every API token, so a secret scanner can find a leaked
// one and the server can tell it from a session token without a lookup.
const APITokenPrefix = "opf_"

// tokenSeenEvery is how stale last_used_at may get. It answers "is anything
// still using this?", which does not need a write on every request.
const tokenSeenEvery = time.Hour

// APIToken is a long-lived credential for a script. The token itself is shown
// once and stored as a hash.
type APIToken struct {
	ID         int64      `json:"id"`
	Name       string     `json:"name"`
	ReadOnly   bool       `json:"read_only"`
	CreatedAt  time.Time  `json:"created_at"`
	ExpiresAt  *time.Time `json:"expires_at"` // nil: never
	LastUsedAt *time.Time `json:"last_used_at"`
}

// Expired reports whether the token has stopped working.
func (t APIToken) Expired() bool { return t.ExpiresAt != nil && !t.ExpiresAt.After(now()) }

// CreateAPIToken makes a token and returns its value, which is not stored. A
// ttl of 0 never expires.
func (s *Store) CreateAPIToken(userID int64, name string, readOnly bool, ttl time.Duration) (string, APIToken, error) {
	name = strings.TrimSpace(name)
	if name == "" || len(name) > 100 {
		return "", APIToken{}, errors.New("store: an API token needs a name of 1 to 100 characters")
	}
	if ttl < 0 {
		return "", APIToken{}, errors.New("store: an API token cannot expire in the past")
	}
	raw := make([]byte, 32)
	if _, err := rand.Read(raw); err != nil {
		return "", APIToken{}, fmt.Errorf("store: api token: %w", err)
	}
	value := APITokenPrefix + base64.RawURLEncoding.EncodeToString(raw)
	t := APIToken{Name: name, ReadOnly: readOnly, CreatedAt: now()}
	if ttl > 0 {
		e := t.CreatedAt.Add(ttl)
		t.ExpiresAt = &e
	}
	res, err := s.db.Exec(`INSERT INTO api_tokens (user_id, name, token_hash, read_only, created_at, expires_at)
		VALUES (?, ?, ?, ?, ?, ?)`, userID, name, hashToken(value), boolInt(readOnly), formatTime(t.CreatedAt), timeArg(t.ExpiresAt))
	if err != nil {
		return "", APIToken{}, fmt.Errorf("store: create api token: %w", err)
	}
	t.ID, _ = res.LastInsertId()
	return value, t, nil
}

// UserByAPIToken resolves a token that exists and has not expired.
func (s *Store) UserByAPIToken(value string) (User, APIToken, error) {
	if !strings.HasPrefix(value, APITokenPrefix) {
		return User{}, APIToken{}, ErrNotFound
	}
	var (
		u                 User
		t                 APIToken
		userCreated, ca   string
		readOnly          int
		expires, lastUsed sql.NullString
	)
	err := s.db.QueryRow(`SELECT u.id, u.username, u.created_at,
			t.id, t.name, t.read_only, t.created_at, t.expires_at, t.last_used_at
		FROM api_tokens t JOIN users u ON u.id = t.user_id WHERE t.token_hash = ?`, hashToken(value)).
		Scan(&u.ID, &u.Username, &userCreated, &t.ID, &t.Name, &readOnly, &ca, &expires, &lastUsed)
	if errors.Is(err, sql.ErrNoRows) {
		return User{}, APIToken{}, ErrNotFound
	}
	if err != nil {
		return User{}, APIToken{}, fmt.Errorf("store: api token lookup: %w", err)
	}
	u.CreatedAt, t.CreatedAt, t.ReadOnly = parseTime(userCreated), parseTime(ca), readOnly != 0
	t.ExpiresAt, t.LastUsedAt = parseTimePtr(expires), parseTimePtr(lastUsed)
	if t.Expired() {
		return User{}, APIToken{}, ErrNotFound
	}
	if at := now(); t.LastUsedAt == nil || at.Sub(*t.LastUsedAt) > tokenSeenEvery {
		if _, err := s.db.Exec(`UPDATE api_tokens SET last_used_at = ? WHERE id = ?`, formatTime(at), t.ID); err != nil {
			return User{}, APIToken{}, fmt.Errorf("store: api token use: %w", err)
		}
		t.LastUsedAt = &at
	}
	return u, t, nil
}

// ListAPITokens returns every token, newest first. Expired ones stay listed, so
// a script that stopped has an explanation.
func (s *Store) ListAPITokens() ([]APIToken, error) {
	rows, err := s.db.Query(`SELECT id, name, read_only, created_at, expires_at, last_used_at
		FROM api_tokens ORDER BY id DESC`)
	if err != nil {
		return nil, fmt.Errorf("store: list api tokens: %w", err)
	}
	defer rows.Close()
	out := []APIToken{}
	for rows.Next() {
		var t APIToken
		var ca string
		var readOnly int
		var expires, lastUsed sql.NullString
		if err := rows.Scan(&t.ID, &t.Name, &readOnly, &ca, &expires, &lastUsed); err != nil {
			return nil, fmt.Errorf("store: scan api token: %w", err)
		}
		t.CreatedAt, t.ReadOnly = parseTime(ca), readOnly != 0
		t.ExpiresAt, t.LastUsedAt = parseTimePtr(expires), parseTimePtr(lastUsed)
		out = append(out, t)
	}
	return out, rows.Err()
}

// DeleteAPIToken revokes one token.
func (s *Store) DeleteAPIToken(id int64) error {
	res, err := s.db.Exec(`DELETE FROM api_tokens WHERE id = ?`, id)
	if err != nil {
		return fmt.Errorf("store: delete api token: %w", err)
	}
	if n, _ := res.RowsAffected(); n == 0 {
		return ErrNotFound
	}
	return nil
}
