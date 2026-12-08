package store

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"strings"
	"time"

	"botcontrolplane/internal/jsonx"
)

var ErrAPIKeyLimit = errors.New("api key limit reached")

type APIKeyCreate struct {
	ID        string
	UserID    string
	Name      string
	Raw       string
	Prefix    string
	Scopes    string
	RateLimit int
}

func hashAPIKey(raw string) string {
	sum := sha256.Sum256([]byte(raw))
	return hex.EncodeToString(sum[:])
}

// CreateAPIKey counts active keys and inserts inside one BEGIN IMMEDIATE
// transaction so simultaneous requests cannot both pass the quota check.
func (db *DB) CreateAPIKey(userID, name, scopes string, rateLimit, limit int) (APIKeyCreate, error) {
	raw := "bp_" + jsonx.RandomURLToken(30)
	prefix := raw
	if len(prefix) > 11 {
		prefix = prefix[:11]
	}
	if scopes == "" {
		scopes = "read"
	}
	if rateLimit <= 0 {
		rateLimit = 60
	}
	id := jsonx.NewID("ak")
	now := Now()

	ctx := context.Background()
	conn, err := db.Conn(ctx)
	if err != nil {
		return APIKeyCreate{}, err
	}
	defer conn.Close()
	if _, err := conn.ExecContext(ctx, "BEGIN IMMEDIATE"); err != nil {
		return APIKeyCreate{}, err
	}
	committed := false
	defer func() {
		if !committed {
			_, _ = conn.ExecContext(ctx, "ROLLBACK")
		}
	}()
	if limit > 0 {
		var active int
		if err := conn.QueryRowContext(ctx,
			"SELECT COUNT(*) FROM api_keys WHERE user_id = ? AND revoked_at IS NULL", userID).Scan(&active); err != nil {
			return APIKeyCreate{}, err
		}
		if active >= limit {
			return APIKeyCreate{}, ErrAPIKeyLimit
		}
	}
	if _, err := conn.ExecContext(ctx,
		"INSERT INTO api_keys (id, user_id, name, prefix, key_hash, scopes, rate_limit_per_min, created_at) "+
			"VALUES (?, ?, ?, ?, ?, ?, ?, ?)",
		id, userID, name, prefix, hashAPIKey(raw), scopes, rateLimit, now); err != nil {
		return APIKeyCreate{}, err
	}
	if _, err := conn.ExecContext(ctx, "COMMIT"); err != nil {
		return APIKeyCreate{}, err
	}
	committed = true
	return APIKeyCreate{ID: id, UserID: userID, Name: name, Raw: raw, Prefix: prefix, Scopes: scopes, RateLimit: rateLimit}, nil
}

func (db *DB) ListAPIKeys(userID string) ([]Row, error) {
	rows, err := db.Query("SELECT id, name, prefix, scopes, rate_limit_per_min, last_used_at, revoked_at, created_at "+
		"FROM api_keys WHERE user_id = ? ORDER BY created_at DESC", userID)
	if err != nil {
		return nil, err
	}
	out := make([]Row, 0, len(rows))
	for _, row := range rows {
		out = append(out, Row{
			"id": row["id"], "name": row["name"], "prefix": row["prefix"], "scopes": row["scopes"],
			"rate_limit_per_min": asInt(row["rate_limit_per_min"]),
			"last_used_at":       nullString(row, "last_used_at"), "revoked_at": nullString(row, "revoked_at"),
			"created_at": row["created_at"],
		})
	}
	return out, nil
}

func (db *DB) RevokeAPIKey(userID, keyID string) error {
	_, err := db.Exec("UPDATE api_keys SET revoked_at = ? WHERE id = ? AND user_id = ? AND revoked_at IS NULL",
		Now(), keyID, userID)
	return err
}

func (db *DB) APIKeyUser(raw string) (Row, error) {
	raw = strings.TrimSpace(raw)
	if raw == "" {
		return nil, nil
	}
	hash := hashAPIKey(raw)
	row, err := db.QueryOne("SELECT k.*, u.id AS user_id, u.username, u.role, u.status, u.deleted_at "+
		"FROM api_keys k JOIN users u ON u.id = k.user_id "+
		"WHERE k.key_hash = ? AND k.revoked_at IS NULL AND u.status = 'active' AND u.deleted_at IS NULL",
		hash)
	if err != nil || row == nil {
		return nil, err
	}
	now := time.Now().UTC().Format(jsonx.TimeFormat)
	_, _ = db.Exec("UPDATE api_keys SET last_used_at = ? WHERE id = ?", now, asString(row["id"]))
	return Row{
		"id": row["user_id"], "username": row["username"], "role": row["role"],
		"status": row["status"], "scopes": row["scopes"], "api_key_id": row["id"],
		"rate_limit_per_min": asInt(row["rate_limit_per_min"]),
	}, nil
}
