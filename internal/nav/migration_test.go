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
	_, err = db.Exec(`DROP TABLE collection; DROP TABLE bookmarks; DROP TABLE icons; DROP TABLE pins; DROP TABLE folders; DROP TABLE folder_counts; DROP TABLE icon_states; DROP TABLE icon_cache_stats; DROP TABLE icon_job; PRAGMA user_version=0;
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
	if err = db.QueryRow("SELECT count(*) FROM sqlite_master WHERE name IN ('collection','folders','bookmarks','icon_states','icon_cache_stats','icon_job')").Scan(&tables); err != nil || tables != 0 {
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
		if err = s.db.QueryRowContext(ctx, "PRAGMA user_version").Scan(&version); err != nil || version != 2 {
			t.Fatalf("unexpected schema version after legacy migration: %d, %v", version, err)
		}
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
		items, existing, cleared, err := s.iconCandidates(ctx)
		if err != nil || existing != 1 || cleared != 0 || len(items) != 1 || items[0].ID != "b" || items[0].Generation == "" {
			t.Fatalf("unexpected icon candidates after legacy migration: items=%+v existing=%d cleared=%d err=%v", items, existing, cleared, err)
		}
		s.Close()
	}
}

func TestMigrateEmptyAndV1ToV2(t *testing.T) {
	ctx := t.Context()

	// 1. Fresh empty database starts at schema version 2 and stays idempotent on reopen.
	emptyDir := t.TempDir()
	emptyStore := openTestStore(t, emptyDir)
	var version int
	if err := emptyStore.db.QueryRowContext(ctx, "PRAGMA user_version").Scan(&version); err != nil || version != 2 {
		t.Fatalf("fresh DB version=%d, err=%v", version, err)
	}
	if items, existing, cleared, err := emptyStore.iconCandidates(ctx); err != nil || len(items) != 0 || existing != 0 || cleared != 0 {
		t.Fatalf("fresh DB candidates=%+v existing=%d cleared=%d err=%v", items, existing, cleared, err)
	}
	if payload, err := emptyStore.loadIconJob(ctx); err != nil || payload != nil {
		t.Fatalf("fresh DB icon_job=%v err=%v", payload, err)
	}
	emptyStore.Close()
	emptyStore = openTestStore(t, emptyDir)
	if err := emptyStore.db.QueryRowContext(ctx, "PRAGMA user_version").Scan(&version); err != nil || version != 2 {
		t.Fatalf("reopened empty DB version=%d, err=%v", version, err)
	}
	emptyStore.Close()

	// 2. Authentic version 1 database -> rollback on failure -> clean migration to version 2.
	v1Dir := t.TempDir()
	setup := openTestStore(t, v1Dir)
	if err := setup.SetOwner(ctx, "owner", "v1-migration-password"); err != nil {
		t.Fatal(err)
	}
	sessionToken, err := setup.signIn(ctx, "owner", "v1-migration-password")
	if err != nil {
		t.Fatal(err)
	}
	_, extensionToken, err := setup.issueExtensionKey(ctx, "Desktop Browser")
	if err != nil {
		t.Fatal(err)
	}
	want := Snapshot{
		Revision: 42,
		Library: Library{
			Folders: []Folder{
				{ID: "root", Name: "根目录", Emoji: "📁"},
				{ID: "sub", Name: "子目录", Parent: "root"},
			},
			Bookmarks: []Bookmark{
				{ID: "emb", Title: "内嵌", URL: "https://emb.example.test/", Folder: "root", Note: "note-1", Icon: "data:image/png;base64,YQ=="},
				{ID: "remote", Title: "远程", URL: "https://remote.example.test/page", Folder: "sub", Icon: "https://cdn.example.test/favicon.png"},
				{ID: "empty", Title: "空图", URL: "https://empty.example.test/"},
			},
			Pins: []string{"empty", "emb"},
		},
	}
	setup.Close()

	db, err := sql.Open("sqlite", filepath.Join(v1Dir, "navbargo.sqlite"))
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	// Downgrade schema to exact version 1 state (no icon_states, no icon_cache_stats, no icon_job, no v2 trigger).
	if _, err = db.Exec(`DROP TRIGGER remove_bookmark_icon_state; DROP TABLE icon_states; DROP TABLE icon_cache_stats; DROP TABLE icon_job; PRAGMA user_version=1;`); err != nil {
		t.Fatal(err)
	}
	tx, err := db.BeginTx(ctx, nil)
	if err != nil {
		t.Fatal(err)
	}
	for i, f := range want.Library.Folders {
		if err = putFolder(ctx, tx, f, int64(i+1)*positionStep); err != nil {
			t.Fatal(err)
		}
	}
	for i, b := range want.Library.Bookmarks {
		if err = putBookmark(ctx, tx, b, int64(i+1)*positionStep); err != nil {
			t.Fatal(err)
		}
	}
	for i, id := range want.Library.Pins {
		if _, err = tx.ExecContext(ctx, "INSERT INTO pins VALUES(?,?)", id, (i+1)*positionStep); err != nil {
			t.Fatal(err)
		}
	}
	if _, err = tx.ExecContext(ctx, "UPDATE collection SET revision=?", want.Revision); err != nil {
		t.Fatal(err)
	}
	if err = tx.Commit(); err != nil {
		t.Fatal(err)
	}

	// Simulate a mid-migration failure: conflicting icon_job table prevents iconSchema from completing.
	if _, err = db.Exec("CREATE TABLE icon_job(bad INTEGER)"); err != nil {
		t.Fatal(err)
	}
	if bad, err := Open(ctx, v1Dir); err == nil {
		bad.Close()
		t.Fatal("expected v1->v2 migration to fail on conflicting icon_job table")
	}
	// Rollback must preserve user_version=1 and must not leave icon_states behind.
	if err = db.QueryRow("PRAGMA user_version").Scan(&version); err != nil || version != 1 {
		t.Fatalf("v1 rollback version=%d, err=%v", version, err)
	}
	var iconTablesCount int
	if err = db.QueryRow("SELECT count(*) FROM sqlite_master WHERE name IN ('icon_states','icon_cache_stats')").Scan(&iconTablesCount); err != nil || iconTablesCount != 0 {
		t.Fatalf("v2 icon tables leaked after rollback: %d, %v", iconTablesCount, err)
	}
	var revAfterRollback int64
	if err = db.QueryRow("SELECT revision FROM collection").Scan(&revAfterRollback); err != nil || revAfterRollback != want.Revision {
		t.Fatalf("revision altered on rollback: %d, %v", revAfterRollback, err)
	}

	// Remove obstacle and run v1 -> v2 migration, then verify repeated startups are no-ops.
	if _, err = db.Exec("DROP TABLE icon_job"); err != nil {
		t.Fatal(err)
	}
	var firstGenerations map[string]string
	for run := range 2 {
		s := openTestStore(t, v1Dir)
		if err = s.db.QueryRowContext(ctx, "PRAGMA user_version").Scan(&version); err != nil || version != 2 {
			t.Fatalf("run %d: version=%d, err=%v", run, version, err)
		}
		var cacheBytes int64
		if err = s.db.QueryRowContext(ctx, "SELECT bytes FROM icon_cache_stats WHERE id=1").Scan(&cacheBytes); err != nil || cacheBytes != 0 {
			t.Fatalf("run %d: icon_cache_stats.bytes=%d, err=%v", run, cacheBytes, err)
		}
		got, err := s.Snapshot(ctx)
		if err != nil || !reflect.DeepEqual(want, got) {
			t.Fatalf("run %d: snapshot mismatch got=%+v err=%v", run, got, err)
		}
		if _, err = s.session(ctx, sessionToken); err != nil {
			t.Fatalf("run %d: session lost: %v", run, err)
		}
		if err = s.checkExtensionKey(ctx, extensionToken); err != nil {
			t.Fatalf("run %d: extension key lost: %v", run, err)
		}
		if _, err = s.signIn(ctx, "owner", "v1-migration-password"); err != nil {
			t.Fatalf("run %d: signIn failed: %v", run, err)
		}
		items, existing, cleared, err := s.iconCandidates(ctx)
		if err != nil || existing != 1 || cleared != 0 || len(items) != 2 {
			t.Fatalf("run %d: candidates=%+v existing=%d cleared=%d err=%v", run, items, existing, cleared, err)
		}
		if items[0].ID != "empty" || items[0].Icon != "" || items[1].ID != "remote" || items[1].Icon != "https://cdn.example.test/favicon.png" {
			t.Fatalf("run %d: unexpected candidates order/values: %+v", run, items)
		}
		gens := map[string]string{}
		for _, item := range items {
			if item.Generation == "" {
				t.Fatalf("run %d: empty generation for %s", run, item.ID)
			}
			gens[item.ID] = item.Generation
		}
		if run == 0 {
			firstGenerations = gens
		} else if !reflect.DeepEqual(firstGenerations, gens) {
			t.Fatalf("generations changed across restart: before=%v after=%v", firstGenerations, gens)
		}
		// Embedded bookmark must have a safe iconVersion in views.
		vtx, err := s.db.BeginTx(ctx, nil)
		if err != nil {
			t.Fatal(err)
		}
		view, err := readView(ctx, vtx, "home", "", 0, nil)
		vtx.Rollback()
		if err != nil || len(view.Bookmarks) != 2 {
			t.Fatalf("run %d: readView=%+v err=%v", run, view, err)
		}
		if view.Bookmarks[0].ID != "empty" || view.Bookmarks[0].IconVersion != "" {
			t.Fatalf("run %d: empty bookmark unexpected iconVersion: %+v", run, view.Bookmarks[0])
		}
		if view.Bookmarks[1].ID != "emb" || view.Bookmarks[1].Icon != "/api/icons/emb" || view.Bookmarks[1].IconVersion == "" {
			t.Fatalf("run %d: embedded bookmark unexpected view: %+v", run, view.Bookmarks[1])
		}
		s.Close()
	}

	// 3. Unknown future schema version is rejected.
	if _, err = db.Exec("PRAGMA user_version=3"); err != nil {
		t.Fatal(err)
	}
	if future, err := Open(ctx, v1Dir); err == nil {
		future.Close()
		t.Fatal("accepted unsupported schema version 3")
	}
}
