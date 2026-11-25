package nav

import (
	"encoding/json"
	"errors"
	"fmt"
	"testing"
)

func TestViewSizeAndSearch(t *testing.T) {
	sizes := []int{}
	for _, n := range []int{100, 5000} {
		s := openTestStore(t, t.TempDir())
		lib := Library{Folders: []Folder{{ID: "r", Name: "Folder"}, {ID: "d", Parent: "r", Name: "Nested"}}, Pins: []string{"p"}, Bookmarks: []Bookmark{{ID: "p", Title: "Visible", URL: "https://example.test/", Icon: "data:image/png;base64,YQ=="}}}
		for i := range n {
			lib.Bookmarks = append(lib.Bookmarks, Bookmark{ID: fmt.Sprintf("b%d", i), Folder: "d", URL: fmt.Sprintf("https://test.example/%d", i), Note: "部分 NOTE"})
		}
		if _, err := s.Replace(t.Context(), Snapshot{Library: lib}); err != nil {
			t.Fatal(err)
		}
		tx, err := s.db.BeginTx(t.Context(), nil)
		if err != nil {
			t.Fatal(err)
		}
		home, err := readView(t.Context(), tx, "home", "", 0, nil)
		if err != nil || len(home.Bookmarks) != 1 || home.Bookmarks[0].Icon != "/api/icons/p" || home.Counts["r"] != n {
			t.Fatal(home, err)
		}
		raw, _ := json.Marshal(home)
		sizes = append(sizes, len(raw))
		dir, err := readView(t.Context(), tx, "d", "", 0, nil)
		if err != nil || len(dir.Bookmarks) != pageSize || dir.BookmarkCount != n {
			t.Fatal(dir.BookmarkCount, err)
		}
		next, err := readView(t.Context(), tx, "home", "note", pageSize, &home.Revision)
		if err != nil || len(next.Bookmarks) != pageSize || dir.Bookmarks[0].ID == next.Bookmarks[0].ID {
			t.Fatal(next, err)
		}
		stale := home.Revision - 1
		if _, err = readView(t.Context(), tx, "d", "", pageSize, &stale); !errors.Is(err, errConflict) {
			t.Fatal(err)
		}
		tx.Rollback()
	}
	if sizes[1]-sizes[0] > 8 {
		t.Fatal(sizes)
	}
	t.Log("homepage JSON bytes (100/5000 unrelated records)", sizes)
}
