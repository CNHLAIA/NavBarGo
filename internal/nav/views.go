package nav

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"net/http"
	"strconv"
	"strings"
)

const pageSize = 48

type viewBookmark struct {
	Bookmark
	IconVersion string `json:"iconVersion,omitempty"`
}

type viewResult struct {
	Revision       int64          `json:"revision"`
	Route          string         `json:"route"`
	Folders        []Folder       `json:"folders"`
	Counts         map[string]int `json:"counts"`
	Total          int            `json:"total"`
	Inbox          int            `json:"inbox"`
	Bookmarks      []viewBookmark `json:"bookmarks"`
	Pins           []string       `json:"pins"`
	MatchedFolders []string       `json:"matchedFolders"`
	BookmarkCount  int            `json:"bookmarkCount"`
	ResultCount    int            `json:"resultCount"`
	Offset         int            `json:"offset"`
}

func listViewBookmarks(ctx context.Context, db reader, query string, args ...any) ([]viewBookmark, error) {
	rows, err := db.QueryContext(ctx, query, args...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	items := []viewBookmark{}
	for rows.Next() {
		var b viewBookmark
		if err = rows.Scan(&b.ID, &b.Title, &b.URL, &b.Folder, &b.Note, &b.Icon, &b.IconVersion); err != nil {
			return nil, err
		}
		items = append(items, b)
	}
	return items, rows.Err()
}

func invalid(message string) error { return invalidLibrary{errors.New(message)} }

func scopeFilter(route, term string) (string, []any) {
	if term != "" {
		return " WHERE instr(b.search,?)>0", []any{strings.ToLower(term)}
	}
	if route == "all" {
		return "", nil
	}
	if route == "inbox" {
		route = ""
	}
	return " WHERE b.folder=?", []any{route}
}

func readView(ctx context.Context, tx *sql.Tx, route, term string, offset int, expected *int64) (viewResult, error) {
	v := viewResult{Route: route, Offset: offset, Counts: map[string]int{}, Pins: []string{}, MatchedFolders: []string{}}
	if err := tx.QueryRowContext(ctx, "SELECT revision FROM collection").Scan(&v.Revision); err != nil {
		return v, err
	}
	if expected != nil && v.Revision != *expected {
		return v, errConflict
	}
	var err error
	if v.Folders, err = listFolders(ctx, tx); err != nil {
		return v, err
	}
	parents := make(map[string]string, len(v.Folders))
	matching := []string{}
	for _, f := range v.Folders {
		parents[f.ID] = f.Parent
		if term != "" && strings.Contains(strings.ToLower(f.Name), strings.ToLower(term)) {
			matching = append(matching, f.ID)
		}
	}
	if _, ok := parents[route]; !ok && route != "all" && route != "inbox" && route != "home" {
		v.Route = "home"
	}
	rows, err := tx.QueryContext(ctx, "SELECT folder,n FROM folder_counts")
	if err != nil {
		return v, err
	}
	for rows.Next() {
		var folder string
		var n int
		if err = rows.Scan(&folder, &n); err != nil {
			rows.Close()
			return v, err
		}
		v.Total += n
		if folder == "" {
			v.Inbox = n
		}
		for id := folder; id != ""; id = parents[id] {
			v.Counts[id] += n
		}
	}
	if err = rows.Err(); err != nil {
		rows.Close()
		return v, err
	}
	rows.Close()
	// Only icon metadata and safe version tokens enter list responses; never image bytes.
	const fields = `SELECT b.id,b.title,b.url,b.folder,b.note,
		CASE WHEN coalesce(i.embedded,0)=1 THEN '/api/icons/'||b.id ELSE coalesce(i.value,'') END,
		CASE
			WHEN coalesce(i.embedded,0)=1 THEN coalesce(s.embedded_version,'')
			WHEN coalesce(s.cleared,0)=0 AND s.png IS NOT NULL AND length(s.png)>0 THEN coalesce(s.version,'')
			ELSE ''
		END `
	if v.Route == "home" && term == "" {
		v.Bookmarks, err = listViewBookmarks(ctx, tx, fields+"FROM pins p JOIN bookmarks b ON b.id=p.id LEFT JOIN icons i ON i.id=b.id LEFT JOIN icon_states s ON s.id=b.id ORDER BY p.pos,p.rowid")
		for _, b := range v.Bookmarks {
			v.Pins = append(v.Pins, b.ID)
		}
		v.BookmarkCount = len(v.Pins)
		v.ResultCount = v.BookmarkCount
		return v, err
	}
	filter, args := scopeFilter(v.Route, term)
	if err = tx.QueryRowContext(ctx, "SELECT count(*) FROM bookmarks b"+filter, args...).Scan(&v.BookmarkCount); err != nil {
		return v, err
	}
	v.ResultCount = v.BookmarkCount + len(matching)
	if offset >= v.ResultCount && v.ResultCount > 0 {
		offset = ((v.ResultCount - 1) / pageSize) * pageSize
	}
	v.Offset = offset
	v.Bookmarks, err = listViewBookmarks(ctx, tx, fields+"FROM bookmarks b LEFT JOIN icons i ON i.id=b.id LEFT JOIN icon_states s ON s.id=b.id"+filter+" ORDER BY b.pos,b.rowid LIMIT ? OFFSET ?", append(args, pageSize, offset)...)
	if err != nil {
		return v, err
	}
	start := min(len(matching), max(0, offset-v.BookmarkCount))
	end := min(len(matching), start+pageSize-len(v.Bookmarks))
	v.MatchedFolders = matching[start:end]
	ids := make([]string, len(v.Bookmarks))
	for i, b := range v.Bookmarks {
		ids[i] = b.ID
	}
	raw, _ := json.Marshal(ids)
	v.Pins, err = listIDs(ctx, tx, "SELECT id FROM pins WHERE id IN(SELECT value FROM json_each(?)) ORDER BY pos", string(raw))
	return v, err
}

func (app *App) view(w http.ResponseWriter, r *http.Request, _ ownerSession) {
	q := r.URL.Query()
	offset := 0
	var expected *int64
	if q.Has("offset") {
		i, e := strconv.Atoi(q.Get("offset"))
		if e != nil || i < 0 || i > 100000 {
			problem(w, 400, "无效分页位置")
			return
		}
		offset = i
	}
	if q.Has("revision") {
		i, e := strconv.ParseInt(q.Get("revision"), 10, 64)
		if e != nil {
			problem(w, 400, "无效版本")
			return
		}
		expected = &i
	}
	ctx := r.Context()
	tx, err := app.store.db.BeginTx(ctx, nil)
	if err != nil {
		fail(w, err)
		return
	}
	defer tx.Rollback()
	route, term := q.Get("route"), strings.TrimSpace(q.Get("q"))
	if q.Get("select") == "1" {
		var rev int64
		if err = tx.QueryRowContext(ctx, "SELECT revision FROM collection").Scan(&rev); err != nil {
			fail(w, err)
			return
		}
		if expected == nil || *expected != rev {
			fail(w, errConflict)
			return
		}
		filter, args := scopeFilter(route, term)
		items, e := listIDs(ctx, tx, "SELECT b.id FROM bookmarks b"+filter+" ORDER BY b.pos,b.rowid", args...)
		if e != nil {
			fail(w, e)
			return
		}
		if err = tx.Commit(); err != nil {
			fail(w, err)
			return
		}
		writeJSON(w, 200, items)
		return
	}
	v, err := readView(ctx, tx, route, term, offset, expected)
	if err != nil {
		fail(w, err)
		return
	}
	if err = tx.Commit(); err != nil {
		fail(w, err)
		return
	}
	writeJSON(w, 200, v)
}

func (app *App) icon(w http.ResponseWriter, r *http.Request, _ ownerSession) {
	mime, image, ok, err := app.store.readIcon(r.Context(), r.PathValue("id"))
	if err != nil {
		fail(w, err)
		return
	}
	if !ok {
		http.NotFound(w, r)
		return
	}
	w.Header().Set("Content-Type", mime)
	w.Write(image)
}

// Full URL strings are fetched only for an explicit copy of off-page bookmarks.
func (app *App) selectionURLs(w http.ResponseWriter, r *http.Request, _ ownerSession) {
	var req struct {
		Revision *int64   `json:"revision"`
		IDs      []string `json:"ids"`
	}
	if !readJSON(w, r, &req, 3<<20) {
		return
	}
	if req.Revision == nil || len(req.IDs) > 30000 {
		problem(w, 400, "选择范围无效")
		return
	}
	ctx := r.Context()
	tx, err := app.store.db.BeginTx(ctx, nil)
	if err != nil {
		fail(w, err)
		return
	}
	defer tx.Rollback()
	var rev int64
	if err = tx.QueryRowContext(ctx, "SELECT revision FROM collection").Scan(&rev); err != nil {
		fail(w, err)
		return
	}
	if rev != *req.Revision {
		fail(w, errConflict)
		return
	}
	raw, _ := json.Marshal(req.IDs)
	urls, err := listIDs(ctx, tx, "SELECT b.url FROM json_each(?) selected JOIN bookmarks b ON b.id=selected.value ORDER BY selected.key", string(raw))
	if err != nil {
		fail(w, err)
		return
	}
	if len(urls) != len(req.IDs) {
		fail(w, invalid("所选书签已不存在"))
		return
	}
	if err = tx.Commit(); err != nil {
		fail(w, err)
		return
	}
	writeJSON(w, 200, urls)
}
