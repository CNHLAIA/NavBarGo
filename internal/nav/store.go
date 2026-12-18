package nav

import (
	"context"
	"database/sql"

	"errors"
	"fmt"
	"net/url"
	"os"
	"path/filepath"

	"strings"

	_ "modernc.org/sqlite"
)

type Store struct {
	db                *sql.DB
	maxIconCacheBytes int64
}

func Open(ctx context.Context, directory string) (*Store, error) {
	if err := os.MkdirAll(directory, 0700); err != nil {
		return nil, err
	}
	path, err := filepath.Abs(filepath.Join(directory, "navbargo.sqlite"))
	if err != nil {
		return nil, err
	}
	path = filepath.ToSlash(path)
	if !strings.HasPrefix(path, "/") {
		path = "/" + path
	}
	dsn := url.URL{Scheme: "file", Path: path}
	dsn.RawQuery = "_pragma=busy_timeout%285000%29&_pragma=journal_mode%28WAL%29"
	db, err := sql.Open("sqlite", dsn.String())
	if err != nil {
		return nil, err
	}
	db.SetMaxOpenConns(1)
	_, err = db.ExecContext(ctx, `
		CREATE TABLE IF NOT EXISTS owner (
			id INTEGER PRIMARY KEY CHECK (id = 1),
			name TEXT NOT NULL, salt BLOB NOT NULL, hash BLOB NOT NULL
		);
		CREATE TABLE IF NOT EXISTS sessions (
			digest BLOB PRIMARY KEY, csrf TEXT NOT NULL, expires INTEGER NOT NULL
		);
		CREATE TABLE IF NOT EXISTS extension_keys (
			id TEXT PRIMARY KEY, name TEXT NOT NULL, digest BLOB NOT NULL UNIQUE, created INTEGER NOT NULL
		);
	`)
	if err != nil {
		db.Close()
		return nil, fmt.Errorf("initialize database: %w", err)
	}
	store := &Store{db: db}
	if err := store.migrate(ctx); err != nil {
		db.Close()
		return nil, fmt.Errorf("migrate library: %w", err)
	}
	return store, nil
}

func (store *Store) Close() error { return store.db.Close() }

func (store *Store) Snapshot(ctx context.Context) (Snapshot, error) {
	tx, err := store.db.BeginTx(ctx, nil)
	if err != nil {
		return Snapshot{}, err
	}
	defer tx.Rollback()
	return rowSnapshot(ctx, tx)
}

func (store *Store) update(ctx context.Context, apply func(*Snapshot) error) (Snapshot, error) {
	return store.updateWithMode(ctx, true, apply)
}

func (store *Store) updateWithMode(ctx context.Context, preserveIcons bool, apply func(*Snapshot) error) (Snapshot, error) {
	tx, err := store.db.BeginTx(ctx, nil)
	if err != nil {
		return Snapshot{}, err
	}
	defer tx.Rollback()
	state, err := rowSnapshot(ctx, tx)
	if err != nil {
		return Snapshot{}, err
	}
	if err = apply(&state); err != nil {
		return Snapshot{}, err
	}
	state.Revision++
	if err = replaceRows(ctx, tx, state, preserveIcons); err != nil {
		return Snapshot{}, err
	}
	return state, tx.Commit()
}

type invalidLibrary struct{ error }

func validateLibrary(library *Library) error {
	if err := library.validate(); err != nil {
		return invalidLibrary{err}
	}
	return nil
}

func (store *Store) Replace(ctx context.Context, submitted Snapshot) (Snapshot, error) {
	return store.update(ctx, func(current *Snapshot) error {
		if current.Revision != submitted.Revision {
			return errConflict
		}
		current.Library = submitted.Library
		return validateLibrary(&current.Library)
	})
}

func (store *Store) DeleteItems(ctx context.Context, revision int64, ids []string, folder string) (int64, error) {
	return store.mutate(ctx, command{Kind: "delete", Revision: &revision, IDs: ids, ID: folder})
}

func (store *Store) Backup(ctx context.Context, path string) error {
	if _, err := os.Stat(path); !errors.Is(err, os.ErrNotExist) {
		if err != nil {
			return err
		}
		return errors.New("backup output already exists")
	}
	_, err := store.db.ExecContext(ctx, "VACUUM INTO ?", path)
	return err
}
