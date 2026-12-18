package nav

import (
	"context"
	"net/http"
)

type importRequest struct {
	Revision  *int64     `json:"revision"`
	Overwrite bool       `json:"overwrite"`
	Folders   []Folder   `json:"folders"`
	Bookmarks []Bookmark `json:"bookmarks"`
}
type importResult struct {
	Revision  int64 `json:"revision"`
	Folders   int   `json:"folders"`
	Bookmarks int   `json:"bookmarks"`
	Skipped   int   `json:"skipped"`
}

func (s *Store) importItems(ctx context.Context, in importRequest) (importResult, error) {
	var out importResult
	if in.Revision == nil {
		return out, invalid("缺少导入版本")
	}
	incoming := Library{Folders: in.Folders, Bookmarks: in.Bookmarks}
	if err := validateLibrary(&incoming); err != nil {
		return out, err
	}
	if in.Overwrite && len(in.Folders)+len(in.Bookmarks) == 0 {
		return out, invalid("没有可导入的内容")
	}
	state, err := s.updateWithMode(ctx, !in.Overwrite, func(state *Snapshot) error {
		if state.Revision != *in.Revision {
			return errConflict
		}
		if in.Overwrite {
			state.Library = incoming
			out.Folders = len(in.Folders)
			out.Bookmarks = len(in.Bookmarks)
			return nil
		}
		lib := &state.Library
		type key struct{ parent, name string }
		byName := map[key]string{}
		for _, f := range lib.Folders {
			k := key{f.Parent, f.Name}
			if byName[k] == "" {
				byName[k] = f.ID
			}
		}
		source := map[string]Folder{}
		for _, f := range incoming.Folders {
			source[f.ID] = f
		}
		mapped := map[string]string{"": ""}
		var resolve func(string) string
		resolve = func(id string) string {
			if dest, ok := mapped[id]; ok {
				return dest
			}
			f := source[id]
			f.Parent = resolve(f.Parent)
			k := key{f.Parent, f.Name}
			dest := byName[k]
			if dest == "" {
				lib.Folders = append(lib.Folders, f)
				dest = f.ID
				byName[k] = dest
				out.Folders++
			}
			mapped[id] = dest
			return dest
		}
		for _, f := range incoming.Folders {
			resolve(f.ID)
		}
		seen := map[key]bool{}
		for _, b := range lib.Bookmarks {
			seen[key{b.Folder, b.URL}] = true
		}
		for _, b := range incoming.Bookmarks {
			b.Folder = mapped[b.Folder]
			k := key{b.Folder, b.URL}
			if seen[k] {
				out.Skipped++
				continue
			}
			seen[k] = true
			lib.Bookmarks = append(lib.Bookmarks, b)
			out.Bookmarks++
		}
		return validateLibrary(lib)
	})
	out.Revision = state.Revision
	return out, err
}

func (app *App) importLibrary(w http.ResponseWriter, r *http.Request, _ ownerSession) {
	var in importRequest
	if !readJSON(w, r, &in, maxBody) {
		return
	}
	out, err := app.store.importItems(r.Context(), in)
	if err != nil {
		fail(w, err)
		return
	}
	writeJSON(w, 200, out)
}
