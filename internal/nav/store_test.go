package nav

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"reflect"
	"testing"
)

func openTestStore(t *testing.T, dir string) *Store {
	t.Helper()
	store, err := Open(context.Background(), dir)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { store.Close() })
	return store
}

func TestLibraryTransactionAndRecovery(t *testing.T) {
	ctx := t.Context()
	dir := t.TempDir()
	store := openTestStore(t, dir)
	want := Library{
		Folders: []Folder{{ID: "parent", Name: "项目", Emoji: "📂"}, {ID: "child", Name: "参考", Parent: "parent"}},
		Bookmarks: []Bookmark{
			{ID: "first", Title: "A&B", URL: "https://example.com/#one", Note: "测试", Icon: "data:image/png;base64,YQ=="},
			{ID: "second", Title: "同一网址", URL: "https://example.com/#one", Folder: "child"},
		},
		Pins: []string{"second", "first"},
	}

	saved, err := store.Replace(ctx, Snapshot{Library: want})
	if err != nil {
		t.Fatal(err)
	}
	if saved.Revision != 1 || !reflect.DeepEqual(saved.Library, want) {
		t.Fatalf("unexpected snapshot: %+v", saved)
	}
	if _, err := store.Replace(ctx, Snapshot{Library: Library{}}); !errors.Is(err, errConflict) {
		t.Fatalf("expected version conflict, got %v", err)
	}
	for _, bad := range []Library{
		{Folders: []Folder{{ID: "a", Name: "a", Parent: "b"}, {ID: "b", Name: "b", Parent: "a"}}},
		{Bookmarks: []Bookmark{{ID: "a", URL: "file:///folder"}, {ID: "b", URL: "https://example.com/"}}},
		{Bookmarks: []Bookmark{{ID: "a", URL: "HTTPS://EXAMPLE.COM"}, {ID: "b", URL: "https://example.com:443/"}}},
		{Pins: []string{"missing"}},
	} {
		_, err := store.Replace(ctx, Snapshot{Revision: saved.Revision, Library: bad})
		var invalid invalidLibrary
		if !errors.As(err, &invalid) {
			t.Fatalf("expected validation error, got %v", err)
		}
	}
	backup := filepath.Join(t.TempDir(), "backup.sqlite")
	if err := store.Backup(ctx, backup); err != nil {
		t.Fatal(err)
	}
	backupBytes, err := os.ReadFile(backup)
	if err != nil {
		t.Fatal(err)
	}
	restoredDir := t.TempDir()
	if err := os.WriteFile(filepath.Join(restoredDir, "navbargo.sqlite"), backupBytes, 0600); err != nil {
		t.Fatal(err)
	}
	store.Close()
	for _, dir := range []string{dir, restoredDir} {
		after, err := openTestStore(t, dir).Snapshot(ctx)
		if err != nil || !reflect.DeepEqual(after, saved) {
			t.Fatalf("snapshot differs after reopen/restore: %+v, %v", after, err)
		}
	}
}

func TestDeleteItemsKeepsUnrelatedDataAndRejectsStaleRevision(t *testing.T) {
	ctx := t.Context()
	store := openTestStore(t, t.TempDir())
	saved, err := store.Replace(ctx, Snapshot{Library: Library{
		Folders: []Folder{
			{ID: "child", Name: "子目录", Parent: "parent"},
			{ID: "parent", Name: "父目录"},
			{ID: "keep", Name: "保留目录"},
		},
		Bookmarks: []Bookmark{
			{ID: "one", URL: "https://example.com/one", Folder: "parent"},
			{ID: "two", URL: "https://example.com/two", Folder: "child"},
			{ID: "three", URL: "https://example.com/three"},
			{ID: "four", URL: "https://example.com/four", Folder: "keep", Note: "保留备注", Icon: "data:image/png;base64,YQ=="},
			{ID: "five", URL: "https://example.com/five"},
		},
		Pins: []string{"two", "four", "three", "five"},
	}})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := store.DeleteItems(ctx, saved.Revision-1, []string{"four"}, "keep"); !errors.Is(err, errConflict) {
		t.Fatalf("stale deletion: %v", err)
	}
	revision, err := store.DeleteItems(ctx, saved.Revision, []string{"three", "five"}, "")
	if err != nil {
		t.Fatal(err)
	}
	revision, err = store.DeleteItems(ctx, revision, nil, "parent")
	if err != nil {
		t.Fatal(err)
	}
	got, err := store.Snapshot(ctx)
	if err != nil {
		t.Fatal(err)
	}
	want := Snapshot{Revision: saved.Revision + 2, Library: Library{
		Folders:   saved.Library.Folders[2:],
		Bookmarks: saved.Library.Bookmarks[3:4],
		Pins:      []string{"four"},
	}}
	if revision != want.Revision || !reflect.DeepEqual(got, want) {
		t.Fatalf("unexpected snapshot: %+v", got)
	}
}
