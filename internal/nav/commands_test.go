package nav

import (
	"errors"
	"reflect"
	"testing"
)

func TestRelativeWritesAndImport(t *testing.T) {
	dir := t.TempDir()
	s := openTestStore(t, dir)
	ctx := t.Context()
	lib := Library{Folders: []Folder{{ID: "a", Name: "A"}, {ID: "b", Name: "B"}, {ID: "c", Name: "C", Parent: "a"}}, Bookmarks: []Bookmark{{ID: "one", URL: "https://x.test/1", Folder: "a"}, {ID: "two", URL: "https://x.test/2", Folder: "a"}, {ID: "three", URL: "https://x.test/3", Folder: "a"}, {ID: "dup", URL: "https://x.test/2", Folder: "b"}}, Pins: []string{"one", "two"}}
	state, err := s.Replace(ctx, Snapshot{Library: lib})
	if err != nil {
		t.Fatal(err)
	}
	rev := state.Revision
	write := func(c command) {
		t.Helper()
		c.Revision = &rev
		next, err := s.mutate(ctx, c)
		if err != nil {
			t.Fatal(c, err)
		}
		if next != rev+1 {
			t.Fatal(next)
		}
		rev = next
	}
	write(command{Kind: "order-pin", ID: "two", Anchor: "one", Position: "before"})
	write(command{Kind: "order-bookmark", ID: "one", Anchor: "two", Position: "after"})
	write(command{Kind: "order-folder", ID: "c", Parent: "b", Position: "append"})
	s.Close()
	s = openTestStore(t, dir)
	before, err := s.Snapshot(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if !reflect.DeepEqual(before.Library.Pins, []string{"two", "one"}) || before.Library.Bookmarks[0].ID != "two" || before.Library.Folders[2].Parent != "b" {
		t.Fatal(before)
	}
	stale := rev - 1
	for _, bad := range []command{{Kind: "move", Revision: &rev, Parent: "b", IDs: []string{"one", "two"}}, {Kind: "order-folder", Revision: &rev, ID: "b", Parent: "c", Position: "append"}, {Kind: "order-pin", ID: "one", Revision: &stale, Position: "down"}} {
		if _, err = s.mutate(ctx, bad); err == nil {
			t.Fatal("accepted", bad)
		}
		after, _ := s.Snapshot(ctx)
		if !reflect.DeepEqual(before, after) {
			t.Fatal("partial write", after)
		}
	}
	write(command{Kind: "move", Parent: "b", IDs: []string{"one", "three"}})
	in := importRequest{Revision: &rev, Folders: []Folder{{ID: "new", Name: "B"}}, Bookmarks: []Bookmark{{ID: "incoming", Folder: "new", URL: "https://x.test/2"}, {ID: "fresh", Folder: "new", URL: "https://y.test/"}}}
	result, err := s.importItems(ctx, in)
	if err != nil || result.Skipped != 1 || result.Bookmarks != 1 || result.Folders != 0 {
		t.Fatal(result, err)
	}
	if _, err = s.importItems(ctx, in); !errors.Is(err, errConflict) {
		t.Fatal(err)
	}
	in.Overwrite = true
	in.Revision = &result.Revision
	if _, err = s.importItems(ctx, in); err != nil {
		t.Fatal(err)
	}
	end, _ := s.Snapshot(ctx)
	if len(end.Library.Pins) != 0 || len(end.Library.Bookmarks) != 2 {
		t.Fatal(end)
	}
}
