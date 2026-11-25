package nav

import (
	"context"
	"crypto/rand"
	"crypto/sha256"
	"crypto/subtle"
	"database/sql"
	"errors"
	"strings"
	"time"
	"unicode/utf8"

	"golang.org/x/crypto/argon2"
)

const sessionLifetime = 30 * 24 * time.Hour

func passwordHash(password string, salt []byte) []byte {
	return argon2.IDKey([]byte(password), salt, 2, 32*1024, 1, 32)
}

func (store *Store) SetOwner(ctx context.Context, name, password string) error {
	name = strings.TrimSpace(name)
	if name == "" || len(name) > 128 || utf8.RuneCountInString(password) < 11 || len(password) > 1024 {
		return errors.New("账号不能为空，密码需包含至少 11 个字符")
	}
	salt := make([]byte, 16)
	rand.Read(salt)
	hash := passwordHash(password, salt)
	tx, err := store.db.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer tx.Rollback()
	if _, err := tx.ExecContext(ctx, "INSERT OR REPLACE INTO owner VALUES (1, ?, ?, ?)", name, salt, hash); err != nil {
		return err
	}
	if _, err := tx.ExecContext(ctx, "DELETE FROM sessions; DELETE FROM extension_keys"); err != nil {
		return err
	}
	return tx.Commit()
}

func digest(value string) []byte {
	hash := sha256.Sum256([]byte(value))
	return hash[:]
}

type ownerSession struct {
	csrf string
}

var errCredentials = errors.New("账号或密码不正确")

func (store *Store) signIn(ctx context.Context, name, password string) (string, error) {
	var owner string
	var salt, hash []byte
	err := store.db.QueryRowContext(ctx, "SELECT name, salt, hash FROM owner WHERE id = 1").Scan(&owner, &salt, &hash)
	if errors.Is(err, sql.ErrNoRows) {
		return "", errCredentials
	}
	if err != nil {
		return "", err
	}
	calculated := passwordHash(password, salt)
	if subtle.ConstantTimeCompare(calculated, hash) != 1 || owner != name {
		return "", errCredentials
	}
	token := rand.Text()
	// The credential hash also guards against password rotation during sign-in.
	tx, err := store.db.BeginTx(ctx, nil)
	if err != nil {
		return "", err
	}
	defer tx.Rollback()
	now := time.Now()
	if _, err := tx.ExecContext(ctx, "DELETE FROM sessions WHERE expires <= ?", now.Unix()); err != nil {
		return "", err
	}
	result, err := tx.ExecContext(ctx, `INSERT INTO sessions
		SELECT ?, ?, ? FROM owner WHERE id = 1 AND hash = ?`, digest(token), rand.Text(), now.Add(sessionLifetime).Unix(), hash)
	if err != nil {
		return "", err
	}
	count, err := result.RowsAffected()
	if err != nil || count != 1 {
		return "", errCredentials
	}
	return token, tx.Commit()
}

func (store *Store) session(ctx context.Context, token string) (ownerSession, error) {
	if len(token) == 0 || len(token) > 128 {
		return ownerSession{}, sql.ErrNoRows
	}
	var session ownerSession
	err := store.db.QueryRowContext(ctx, "SELECT csrf FROM sessions WHERE digest = ? AND expires > ?", digest(token), time.Now().Unix()).Scan(&session.csrf)
	return session, err
}

func (store *Store) signOut(ctx context.Context, token string) error {
	_, err := store.db.ExecContext(ctx, "DELETE FROM sessions WHERE digest = ?", digest(token))
	return err
}

type ExtensionKey struct {
	ID      string `json:"id"`
	Name    string `json:"name"`
	Created int64  `json:"created"`
}

func (store *Store) extensionKeys(ctx context.Context) ([]ExtensionKey, error) {
	rows, err := store.db.QueryContext(ctx, "SELECT id, name, created FROM extension_keys ORDER BY created, id")
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	keys := []ExtensionKey{}
	for rows.Next() {
		var key ExtensionKey
		if err := rows.Scan(&key.ID, &key.Name, &key.Created); err != nil {
			return nil, err
		}
		keys = append(keys, key)
	}
	return keys, rows.Err()
}

func (store *Store) issueExtensionKey(ctx context.Context, name string) (ExtensionKey, string, error) {
	token := "nbg_" + rand.Text()
	key := ExtensionKey{ID: rand.Text(), Name: name, Created: time.Now().Unix()}
	_, err := store.db.ExecContext(ctx, "INSERT INTO extension_keys VALUES (?, ?, ?, ?)", key.ID, key.Name, digest(token), key.Created)
	return key, token, err
}

func (store *Store) revokeExtensionKey(ctx context.Context, id string) error {
	_, err := store.db.ExecContext(ctx, "DELETE FROM extension_keys WHERE id = ?", id)
	return err
}

func (store *Store) checkExtensionKey(ctx context.Context, token string) error {
	if !strings.HasPrefix(token, "nbg_") || len(token) > 128 {
		return sql.ErrNoRows
	}
	var id string
	return store.db.QueryRowContext(ctx, "SELECT id FROM extension_keys WHERE digest = ?", digest(token)).Scan(&id)
}
