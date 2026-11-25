package nav

import (
	"database/sql"
	"encoding/json"
	"path/filepath"
	"reflect"
	"testing"
)

func TestMigrateLegacyLibrary(t *testing.T) {
	ctx := t.Context()
	dir := t.TempDir()
	// Build a pre-upgrade database, including the original credentials tables.
	store := openTestStore(t, dir)
	if err := store.SetOwner(ctx, "owner", "migration-test-password"); err != nil {
		t.Fatal(err)
	}
	sessionToken, err := store.signIn(ctx, "owner", "migration-test-password")
	if err != nil {
		t.Fatal(err)
	}
	_, extensionToken, err := store.issueExtensionKey(ctx, "Browser")
	if err != nil {
		t.Fatal(err)
	}
	store.Close()
	db, err := sql.Open("sqlite", filepath.Join(dir, "navbargo.sqlite"))
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	_, err = db.Exec(`DROP TABLE collection; DROP TABLE bookmarks; DROP TABLE icons; DROP TABLE pins; DROP TABLE folders; DROP TABLE folder_counts; PRAGMA user_version=0;
 CREATE TABLE library(id INTEGER PRIMARY KEY,revision INTEGER,payload TEXT); INSERT INTO library VALUES(1,23,'broken')`)
	if err != nil {
		t.Fatal(err)
	}
	if s, err := Open(ctx, dir); err == nil {
		s.Close()
		t.Fatal("corrupt legacy database accepted")
	}
	var original string
	if err = db.QueryRow("SELECT payload FROM library").Scan(&original); err != nil || original != "broken" {
		t.Fatal(original, err)
	}
	var tables, version int
	if err = db.QueryRow("SELECT count(*) FROM sqlite_master WHERE name IN ('collection','folders','bookmarks')").Scan(&tables); err != nil || tables != 0 {
		t.Fatal(tables, err)
	}
	if err = db.QueryRow("PRAGMA user_version").Scan(&version); err != nil || version != 0 {
		t.Fatal(version, err)
	}
	want := Snapshot{Revision: 23, Library: Library{Folders: []Folder{{ID: "deep", Name: "子", Parent: "r"}, {ID: "r", Name: "根", Emoji: "📂"}}, Bookmarks: []Bookmark{{ID: "a", Title: "A", URL: "https://example.org/", Note: "说明", Icon: "data:image/png;base64,YQ==", Folder: "deep"}, {ID: "b", Title: "B", URL: "https://example.org/"}}, Pins: []string{"b", "a"}}}
	payload, _ := json.Marshal(want.Library)
	if _, err = db.Exec("UPDATE library SET payload=?", payload); err != nil {
		t.Fatal(err)
	}
	for range 2 {
		s := openTestStore(t, dir)
		got, err := s.Snapshot(ctx)
		if err != nil || !reflect.DeepEqual(want, got) {
			t.Fatal(got, err)
		}
		if _, err = s.session(ctx, sessionToken); err != nil {
			t.Fatal(err)
		}
		if err = s.checkExtensionKey(ctx, extensionToken); err != nil {
			t.Fatal(err)
		}
		if _, err = s.signIn(ctx, "owner", "migration-test-password"); err != nil {
			t.Fatal(err)
		}
		s.Close()
	}
}
