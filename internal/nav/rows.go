package nav

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"reflect"
	"strings"
)

const rowSchema = `
CREATE TABLE collection (id INTEGER PRIMARY KEY CHECK(id=1), revision INTEGER NOT NULL, bytes INTEGER NOT NULL DEFAULT 0, nb INTEGER NOT NULL DEFAULT 0, nf INTEGER NOT NULL DEFAULT 0, np INTEGER NOT NULL DEFAULT 0);
INSERT INTO collection(id,revision) VALUES(1,0);
CREATE TABLE folders (id TEXT PRIMARY KEY, name TEXT NOT NULL, parent TEXT NOT NULL, emoji TEXT NOT NULL, pos INTEGER NOT NULL, bytes INTEGER NOT NULL);
CREATE INDEX folders_by_pos ON folders(pos);
CREATE INDEX folders_by_parent ON folders(parent,pos);
CREATE TABLE bookmarks (id TEXT PRIMARY KEY, title TEXT NOT NULL, url TEXT NOT NULL, folder TEXT NOT NULL, note TEXT NOT NULL, search TEXT NOT NULL, pos INTEGER NOT NULL, bytes INTEGER NOT NULL, UNIQUE(folder,url));
CREATE INDEX bookmarks_by_folder ON bookmarks(folder,pos);
CREATE INDEX bookmarks_by_pos ON bookmarks(pos);
CREATE TABLE icons (id TEXT PRIMARY KEY, value TEXT NOT NULL, embedded INTEGER NOT NULL);
CREATE TABLE folder_counts (folder TEXT PRIMARY KEY, n INTEGER NOT NULL);
CREATE TRIGGER count_new AFTER INSERT ON bookmarks BEGIN INSERT INTO folder_counts VALUES(NEW.folder,1) ON CONFLICT(folder) DO UPDATE SET n=n+1; END;
CREATE TRIGGER count_removed AFTER DELETE ON bookmarks BEGIN UPDATE folder_counts SET n=n-1 WHERE folder=OLD.folder; DELETE FROM folder_counts WHERE folder=OLD.folder AND n=0; END;
CREATE TRIGGER count_moved AFTER UPDATE OF folder ON bookmarks WHEN OLD.folder<>NEW.folder BEGIN
 UPDATE folder_counts SET n=n-1 WHERE folder=OLD.folder; DELETE FROM folder_counts WHERE folder=OLD.folder AND n=0;
 INSERT INTO folder_counts VALUES(NEW.folder,1) ON CONFLICT(folder) DO UPDATE SET n=n+1;
END;
CREATE TABLE pins (id TEXT PRIMARY KEY,pos INTEGER NOT NULL);
CREATE INDEX pins_by_pos ON pins(pos);
CREATE TRIGGER size_bookmarks_INSERT AFTER INSERT ON bookmarks BEGIN UPDATE collection SET nb=nb+1,bytes=bytes+(NEW.bytes+1); END;
CREATE TRIGGER size_bookmarks_DELETE AFTER DELETE ON bookmarks BEGIN UPDATE collection SET nb=nb-1,bytes=bytes-(OLD.bytes+1); END;
CREATE TRIGGER size_bookmarks_update AFTER UPDATE OF bytes ON bookmarks BEGIN UPDATE collection SET bytes=bytes+NEW.bytes-OLD.bytes; END;
CREATE TRIGGER size_folders_INSERT AFTER INSERT ON folders BEGIN UPDATE collection SET nf=nf+1,bytes=bytes+(NEW.bytes+1); END;
CREATE TRIGGER size_folders_DELETE AFTER DELETE ON folders BEGIN UPDATE collection SET nf=nf-1,bytes=bytes-(OLD.bytes+1); END;
CREATE TRIGGER size_folders_update AFTER UPDATE OF bytes ON folders BEGIN UPDATE collection SET bytes=bytes+NEW.bytes-OLD.bytes; END;
CREATE TRIGGER size_pins_INSERT AFTER INSERT ON pins BEGIN UPDATE collection SET np=np+1,bytes=bytes+(length(NEW.id)+3); END;
CREATE TRIGGER size_pins_DELETE AFTER DELETE ON pins BEGIN UPDATE collection SET np=np-1,bytes=bytes-(length(OLD.id)+3); END;
CREATE TRIGGER remove_bookmark AFTER DELETE ON bookmarks BEGIN DELETE FROM icons WHERE id=OLD.id; DELETE FROM pins WHERE id=OLD.id; END;
`

func (s *Store) migrate(ctx context.Context) error {
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer tx.Rollback()
	var version int
	if err = tx.QueryRowContext(ctx, "PRAGMA user_version").Scan(&version); err != nil {
		return err
	}
	if version == 2 {
		return nil
	}
	if version != 0 && version != 1 {
		return fmt.Errorf("unsupported schema version %d", version)
	}
	if version == 0 {
		if _, err = tx.ExecContext(ctx, rowSchema); err != nil {
			return err
		}
		if _, err = tx.ExecContext(ctx, iconSchema); err != nil {
			return err
		}
		var legacy bool
		if err = tx.QueryRowContext(ctx, "SELECT EXISTS(SELECT 1 FROM sqlite_master WHERE type='table' AND name='library')").Scan(&legacy); err != nil {
			return err
		}
		if legacy {
			var old Snapshot
			var payload []byte
			if err = tx.QueryRowContext(ctx, "SELECT revision,payload FROM library WHERE id=1").Scan(&old.Revision, &payload); err != nil {
				return err
			}
			if err = json.Unmarshal(payload, &old.Library); err != nil {
				return err
			}
			if err = validateLibrary(&old.Library); err != nil {
				return err
			}
			if err = replaceRows(ctx, tx, old, false); err != nil {
				return err
			}
			copied, err := rowSnapshot(ctx, tx)
			if err != nil {
				return err
			}
			var original Library
			if err = json.Unmarshal(payload, &original); err != nil {
				return err
			}
			if copied.Revision != old.Revision || !reflect.DeepEqual(copied.Library, original) {
				return errors.New("migrated records differ from legacy library")
			}
			if _, err = tx.ExecContext(ctx, "DROP TABLE library"); err != nil {
				return err
			}
		}
	} else {
		if _, err = tx.ExecContext(ctx, iconSchema); err != nil {
			return err
		}
		if err = backfillIconStates(ctx, tx); err != nil {
			return err
		}
	}
	if _, err = tx.ExecContext(ctx, "PRAGMA user_version=2"); err != nil {
		return err
	}
	return tx.Commit()
}

type reader interface {
	QueryContext(context.Context, string, ...any) (*sql.Rows, error)
	QueryRowContext(context.Context, string, ...any) *sql.Row
}

func listFolders(ctx context.Context, db reader) ([]Folder, error) {
	rows, err := db.QueryContext(ctx, "SELECT id,name,parent,emoji FROM folders ORDER BY pos,rowid")
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	folders := []Folder{}
	for rows.Next() {
		var f Folder
		if err = rows.Scan(&f.ID, &f.Name, &f.Parent, &f.Emoji); err != nil {
			return nil, err
		}
		folders = append(folders, f)
	}
	return folders, rows.Err()
}

func listBookmarks(ctx context.Context, db reader, query string, args ...any) ([]Bookmark, error) {
	rows, err := db.QueryContext(ctx, query, args...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	items := []Bookmark{}
	for rows.Next() {
		var b Bookmark
		if err = rows.Scan(&b.ID, &b.Title, &b.URL, &b.Folder, &b.Note, &b.Icon); err != nil {
			return nil, err
		}
		items = append(items, b)
	}
	return items, rows.Err()
}

func listIDs(ctx context.Context, db reader, query string, args ...any) ([]string, error) {
	rows, err := db.QueryContext(ctx, query, args...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	ids := []string{}
	for rows.Next() {
		var id string
		if err = rows.Scan(&id); err != nil {
			return nil, err
		}
		ids = append(ids, id)
	}
	return ids, rows.Err()
}

func rowSnapshot(ctx context.Context, tx *sql.Tx) (Snapshot, error) {
	var s Snapshot
	var err error
	if err = tx.QueryRowContext(ctx, "SELECT revision FROM collection").Scan(&s.Revision); err != nil {
		return s, err
	}
	if s.Library.Folders, err = listFolders(ctx, tx); err != nil {
		return s, err
	}
	if s.Library.Bookmarks, err = listBookmarks(ctx, tx, "SELECT b.id,b.title,b.url,b.folder,b.note,coalesce(i.value,'') FROM bookmarks b LEFT JOIN icons i ON i.id=b.id ORDER BY b.pos,b.rowid"); err != nil {
		return s, err
	}
	s.Library.Pins, err = listIDs(ctx, tx, "SELECT id FROM pins ORDER BY pos,rowid")
	return s, err
}

func recordBytes(value any) int { data, _ := json.Marshal(value); return len(data) }

func putFolder(ctx context.Context, tx *sql.Tx, f Folder, pos int64) error {
	_, err := tx.ExecContext(ctx, `INSERT INTO folders(id,name,parent,emoji,pos,bytes) VALUES(?,?,?,?,?,?)
 ON CONFLICT(id) DO UPDATE SET name=excluded.name,parent=excluded.parent,emoji=excluded.emoji,pos=excluded.pos,bytes=excluded.bytes`, f.ID, f.Name, f.Parent, f.Emoji, pos, recordBytes(f))
	return err
}

func putBookmark(ctx context.Context, tx *sql.Tx, b Bookmark, pos int64) error {
	_, err := tx.ExecContext(ctx, `INSERT INTO bookmarks(id,title,url,folder,note,search,pos,bytes) VALUES(?,?,?,?,?,?,?,?)
 ON CONFLICT(id) DO UPDATE SET title=excluded.title,url=excluded.url,folder=excluded.folder,note=excluded.note,search=excluded.search,pos=excluded.pos,bytes=excluded.bytes`, b.ID, b.Title, b.URL, b.Folder, b.Note, strings.ToLower(strings.Join([]string{b.Title, b.URL, b.Note}, "\x00")), pos, recordBytes(b))
	if err != nil {
		return err
	}
	if b.Icon == "" {
		_, err = tx.ExecContext(ctx, "DELETE FROM icons WHERE id=?", b.ID)
	} else {
		_, err = tx.ExecContext(ctx, "INSERT OR REPLACE INTO icons VALUES(?,?,?)", b.ID, b.Icon, strings.HasPrefix(b.Icon, "data:"))
	}
	return err
}

const positionStep = 1024

func replaceRows(ctx context.Context, tx *sql.Tx, s Snapshot, preserveIcons bool) error {
	if recordBytes(s.Library) > maxBody-1024 {
		return invalidLibrary{errors.New("收藏数据已超出大小限制")}
	}
	if preserveIcons {
		if _, err := tx.ExecContext(ctx, `DROP TABLE IF EXISTS temp._saved_icon_states;
CREATE TEMP TABLE _saved_icon_states AS
SELECT b.id, b.url, coalesce(i.value,'') AS icon, s.generation, s.cleared, s.png, s.version, s.embedded_version
FROM bookmarks b
JOIN icon_states s ON s.id=b.id
LEFT JOIN icons i ON i.id=b.id`); err != nil {
			return err
		}
	}
	if _, err := tx.ExecContext(ctx, "DELETE FROM bookmarks; DELETE FROM folders; DELETE FROM pins; DELETE FROM icon_states;"); err != nil {
		return err
	}
	for index, f := range s.Library.Folders {
		if err := putFolder(ctx, tx, f, int64(index+1)*positionStep); err != nil {
			return err
		}
	}
	for index, b := range s.Library.Bookmarks {
		if err := putBookmark(ctx, tx, b, int64(index+1)*positionStep); err != nil {
			return err
		}
	}
	for index, id := range s.Library.Pins {
		if _, err := tx.ExecContext(ctx, "INSERT INTO pins VALUES(?,?)", id, (index+1)*positionStep); err != nil {
			return err
		}
	}
	if preserveIcons {
		if _, err := tx.ExecContext(ctx, `INSERT INTO icon_states(id,generation,cleared,png,version,embedded_version)
SELECT saved.id, saved.generation, saved.cleared, saved.png, saved.version, saved.embedded_version
FROM temp._saved_icon_states saved
JOIN bookmarks b ON b.id=saved.id
LEFT JOIN icons i ON i.id=saved.id
WHERE b.url=saved.url AND coalesce(i.value,'')=saved.icon;
DROP TABLE temp._saved_icon_states;`); err != nil {
			return err
		}
	}
	for _, b := range s.Library.Bookmarks {
		if _, err := tx.ExecContext(ctx, `INSERT OR IGNORE INTO icon_states(id,generation,cleared,png,version,embedded_version) VALUES(?,?,0,NULL,'',?)`,
			b.ID, newIconToken(), embeddedIconVersion(b.Icon)); err != nil {
			return err
		}
	}
	_, err := tx.ExecContext(ctx, "UPDATE collection SET revision=?", s.Revision)
	return err
}
