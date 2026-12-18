package nav

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"net/http"

	"strings"
)

type command struct {
	Revision   *int64   `json:"revision"`
	Kind       string   `json:"kind"`
	ID         string   `json:"id"`
	IDs        []string `json:"ids"`
	Parent     string   `json:"parent"`
	Anchor     string   `json:"anchor"`
	Position   string   `json:"position"`
	Item       Bookmark `json:"item"`
	Folder     Folder   `json:"folder"`
	Pinned     bool     `json:"pinned"`
	KeepIcon   bool     `json:"keepIcon"`
	IconAction string   `json:"iconAction"`
}

type orderList struct{ table, group string }

var bookmarkOrder = orderList{"bookmarks", "folder"}
var folderOrder = orderList{"folders", "parent"}
var pinOrder = orderList{"pins", ""}

func (l orderList) scope(parent string) (string, []any) {
	if l.group == "" {
		return "1=1", nil
	}
	return l.group + "=?", []any{parent}
}
func (l orderList) end(ctx context.Context, tx *sql.Tx) (int64, error) {
	var pos int64
	err := tx.QueryRowContext(ctx, "SELECT coalesce(max(pos),0)+1024 FROM "+l.table).Scan(&pos)
	return pos, err
}

// Reserve a position next to the anchor. Ranks have gaps so most moves touch one row.
func (l orderList) target(ctx context.Context, tx *sql.Tx, c command, parent string) (int64, error) {
	scope, args := l.scope(parent)
	if c.Position == "up" || c.Position == "down" {
		cmp, order := "<", "DESC"
		if c.Position == "down" {
			cmp, order = ">", "ASC"
		}
		q := "SELECT id FROM " + l.table + " WHERE " + scope + " AND pos " + cmp + " (SELECT pos FROM " + l.table + " WHERE id=?) ORDER BY pos " + order + " LIMIT 1"
		if err := tx.QueryRowContext(ctx, q, append(args, c.ID)...).Scan(&c.Anchor); errors.Is(err, sql.ErrNoRows) {
			return 0, invalid("已经在列表边缘")
		} else if err != nil {
			return 0, err
		}
		if c.Position == "up" {
			c.Position = "before"
		} else {
			c.Position = "after"
		}
	}
	if c.Anchor == "" && c.Position == "append" {
		return l.end(ctx, tx)
	}
	if c.ID == c.Anchor || c.Anchor == "" || (c.Position != "before" && c.Position != "after") {
		return 0, invalid("无效排序位置")
	}
	var anchor int64
	err := tx.QueryRowContext(ctx, "SELECT pos FROM "+l.table+" WHERE "+scope+" AND id=?", append(args, c.Anchor)...).Scan(&anchor)
	if err != nil {
		return 0, err
	}
	cmp, fn, step := ">", "min", int64(positionStep)
	if c.Position == "before" {
		cmp, fn, step = "<", "max", -positionStep
	}
	var neighbor sql.NullInt64
	err = tx.QueryRowContext(ctx, "SELECT "+fn+"(pos) FROM "+l.table+" WHERE "+scope+" AND pos"+cmp+"?", append(args, anchor)...).Scan(&neighbor)
	if err != nil {
		return 0, err
	}
	if !neighbor.Valid {
		return anchor + step, nil
	}
	if gap := neighbor.Int64 - anchor; gap > 1 || gap < -1 {
		return anchor + gap/2, nil
	}
	_, err = tx.ExecContext(ctx, "UPDATE "+l.table+" SET pos=pos+? WHERE "+scope+" AND pos"+cmp+"?", append(append([]any{step}, args...), anchor)...)
	return anchor + step/2, err
}

func checkFolder(ctx context.Context, tx *sql.Tx, id string) error {
	if id == "" {
		return nil
	}
	var found int
	return tx.QueryRowContext(ctx, "SELECT 1 FROM folders WHERE id=?", id).Scan(&found)
}
func checkTree(ctx context.Context, tx *sql.Tx, f *Folder, old Folder) error {
	if err := f.validate(); err != nil {
		return invalidLibrary{err}
	}
	if f.Parent == old.Parent {
		return nil
	}
	if err := checkFolder(ctx, tx, f.Parent); err != nil {
		return err
	}
	// Keep both the moved folder and its deepest descendant within the existing depth limit.
	var cyclic bool
	var depth int
	err := tx.QueryRowContext(ctx, `WITH RECURSIVE ancestors(id,parent) AS (
   SELECT id,parent FROM folders WHERE id=? UNION ALL
   SELECT f.id,f.parent FROM folders f JOIN ancestors a ON f.id=a.parent
 ), subtree(id,height) AS (
   SELECT ?,1 UNION ALL SELECT f.id,s.height+1 FROM folders f JOIN subtree s ON f.parent=s.id
 ) SELECT EXISTS(SELECT 1 FROM ancestors WHERE id=?),
 (SELECT count(*) FROM ancestors)+(SELECT max(height) FROM subtree)`, f.Parent, f.ID, f.ID).Scan(&cyclic, &depth)
	if err != nil {
		return err
	}
	if cyclic || depth > 96 {
		return invalidLibrary{errFolder}
	}
	return nil
}

func fetchBookmark(ctx context.Context, tx *sql.Tx, id string) (Bookmark, int64, error) {
	var b Bookmark
	var pos int64
	err := tx.QueryRowContext(ctx, "SELECT b.id,b.title,b.url,b.folder,b.note,coalesce(i.value,''),b.pos FROM bookmarks b LEFT JOIN icons i ON i.id=b.id WHERE b.id=?", id).Scan(&b.ID, &b.Title, &b.URL, &b.Folder, &b.Note, &b.Icon, &pos)
	return b, pos, err
}
func changePin(ctx context.Context, tx *sql.Tx, id string, pinned bool) error {
	if !pinned {
		_, err := tx.ExecContext(ctx, "DELETE FROM pins WHERE id=?", id)
		return err
	}
	_, err := tx.ExecContext(ctx, "INSERT OR IGNORE INTO pins SELECT id,(SELECT coalesce(max(pos),0)+1024 FROM pins) FROM bookmarks WHERE id=?", id)
	return err
}

func saveItem(ctx context.Context, tx *sql.Tx, c command) (*iconSource, error) {
	b := c.Item
	if err := checkFolder(ctx, tx, b.Folder); err != nil {
		return nil, err
	}
	creating := c.Kind == "create-bookmark"
	old, pos, err := fetchBookmark(ctx, tx, b.ID)
	var oldState iconState
	if creating {
		if err == nil {
			return nil, invalid("书签标识已存在")
		}
		if !errors.Is(err, sql.ErrNoRows) {
			return nil, err
		}
		if c.IconAction == "keep" {
			return nil, invalid("新建书签不能保留原图标")
		}
	} else {
		if err != nil {
			return nil, err
		}
		oldState, err = fetchIconState(ctx, tx, b.ID)
		if err != nil && !errors.Is(err, sql.ErrNoRows) {
			return nil, err
		}
	}

	switch c.IconAction {
	case "keep":
		b.Icon = old.Icon
	case "clear":
		b.Icon = ""
	case "set":
		b.Icon = strings.TrimSpace(b.Icon)
		if b.Icon == "" || isEmbeddedIcon(b.Icon) {
			return nil, invalid("请输入有效的图标网址")
		}
	case "upload":
		// Already decoded and normalized to PNG data URI before entering the transaction.
	case "":
		if c.KeepIcon {
			b.Icon = old.Icon
		}
	}

	if err = b.validate(); err != nil {
		return nil, invalidLibrary{err}
	}
	if creating || old.Folder != b.Folder {
		pos, err = bookmarkOrder.end(ctx, tx)
		if err != nil {
			return nil, err
		}
	}
	if err = putBookmark(ctx, tx, b, pos); err != nil {
		return nil, err
	}
	if err = changePin(ctx, tx, b.ID, c.Pinned); err != nil {
		return nil, err
	}

	embedded := isEmbeddedIcon(b.Icon)
	var cleared, reset, queue bool
	switch {
	case creating:
		cleared = c.IconAction == "clear"
		reset = true
		queue = !cleared && !embedded
	case c.IconAction == "clear" || (c.IconAction == "" && b.Icon == "" && old.Icon != ""):
		cleared = true
		reset = true
	case embedded:
		reset = c.IconAction == "upload" || old.Icon != b.Icon || oldState.embeddedVersion == ""
	case c.IconAction == "set" || (c.IconAction == "" && old.Icon != b.Icon):
		reset = old.Icon != b.Icon || old.URL != b.URL || oldState.cleared
		queue = reset
	default:
		cleared = oldState.cleared
		reset = old.URL != b.URL
		queue = reset && !cleared
	}

	if !reset && oldState.generation != "" {
		return nil, nil
	}
	gen := newIconToken()
	if err = resetIconState(ctx, tx, b.ID, gen, cleared, embeddedIconVersion(b.Icon)); err != nil {
		return nil, err
	}
	if !queue {
		return nil, nil
	}
	return &iconSource{ID: b.ID, URL: b.URL, Icon: b.Icon, Generation: gen}, nil
}

func applyCommand(ctx context.Context, tx *sql.Tx, c command) (*iconSource, error) {
	switch c.Kind {
	case "create-bookmark", "edit-bookmark":
		return saveItem(ctx, tx, c)
	case "create-folder", "edit-folder", "order-folder":
		f := c.Folder
		var old Folder
		var pos int64
		id := f.ID
		if c.Kind == "order-folder" {
			id = c.ID
		}
		err := tx.QueryRowContext(ctx, "SELECT id,name,parent,emoji,pos FROM folders WHERE id=?", id).Scan(&old.ID, &old.Name, &old.Parent, &old.Emoji, &pos)
		if c.Kind == "create-folder" {
			if err == nil {
				return nil, invalid("目录标识已存在")
			}
			if !errors.Is(err, sql.ErrNoRows) {
				return nil, err
			}
		} else if err != nil {
			return nil, err
		}
		if c.Kind == "order-folder" {
			f = old
			f.Parent = c.Parent
		}
		if err = checkTree(ctx, tx, &f, old); err != nil {
			return nil, err
		}
		if c.Kind == "order-folder" {
			pos, err = folderOrder.target(ctx, tx, c, f.Parent)
		} else if old.ID == "" || old.Parent != f.Parent {
			pos, err = folderOrder.end(ctx, tx)
		}
		if err != nil {
			return nil, err
		}
		return nil, putFolder(ctx, tx, f, pos)
	case "order-pin", "order-bookmark":
		parent := ""
		l := pinOrder
		if c.Kind == "order-bookmark" {
			l = bookmarkOrder
			if err := tx.QueryRowContext(ctx, "SELECT folder FROM bookmarks WHERE id=?", c.ID).Scan(&parent); err != nil {
				return nil, err
			}
		} else {
			var exists int
			if err := tx.QueryRowContext(ctx, "SELECT 1 FROM pins WHERE id=?", c.ID).Scan(&exists); err != nil {
				return nil, err
			}
		}
		pos, err := l.target(ctx, tx, c, parent)
		if err != nil {
			return nil, err
		}
		_, err = tx.ExecContext(ctx, "UPDATE "+l.table+" SET pos=? WHERE id=?", pos, c.ID)
		return nil, err
	case "unpin":
		return nil, changePin(ctx, tx, c.ID, false)
	case "move":
		if len(c.IDs) == 0 || len(c.IDs) > 30000 {
			return nil, invalid("请选择要移动的书签")
		}
		if err := checkFolder(ctx, tx, c.Parent); err != nil {
			return nil, err
		}
		pos, err := bookmarkOrder.end(ctx, tx)
		if err != nil {
			return nil, err
		}
		for _, id := range c.IDs {
			var current string
			if err = tx.QueryRowContext(ctx, "SELECT folder FROM bookmarks WHERE id=?", id).Scan(&current); err != nil {
				return nil, err
			}
			if current == c.Parent {
				continue
			}
			_, err = tx.ExecContext(ctx, "UPDATE bookmarks SET folder=?,pos=?,bytes=bytes+length(?)-length(folder) WHERE id=?", c.Parent, pos, c.Parent, id)
			if err != nil {
				return nil, err
			}
			pos += positionStep
		}
		return nil, nil
	case "delete":
		if c.ID != "" {
			if err := checkFolder(ctx, tx, c.ID); err != nil {
				return nil, err
			}
			const subtree = "WITH RECURSIVE subtree(id) AS (SELECT ? UNION ALL SELECT f.id FROM folders f JOIN subtree s ON f.parent=s.id) "
			if _, err := tx.ExecContext(ctx, subtree+"DELETE FROM bookmarks WHERE folder IN subtree", c.ID); err != nil {
				return nil, err
			}
			if _, err := tx.ExecContext(ctx, subtree+"DELETE FROM folders WHERE id IN subtree", c.ID); err != nil {
				return nil, err
			}
		}
		if c.ID == "" && len(c.IDs) == 0 || len(c.IDs) > 30000 {
			return nil, invalid("请选择删除对象")
		}
		for _, id := range c.IDs {
			if !recordID.MatchString(id) {
				return nil, invalid("书签标识无效")
			}
		}
		raw, _ := json.Marshal(c.IDs)
		_, err := tx.ExecContext(ctx, "DELETE FROM bookmarks WHERE id IN(SELECT value FROM json_each(?))", string(raw))
		return nil, err
	case "clear":
		_, err := tx.ExecContext(ctx, "DELETE FROM bookmarks; DELETE FROM folders;")
		return nil, err
	default:
		return nil, invalid("未知操作")
	}
}

func (s *Store) mutate(ctx context.Context, c command) (int64, error) {
	rev, _, err := s.mutateWithIcon(ctx, c)
	return rev, err
}

func (s *Store) mutateWithIcon(ctx context.Context, c command) (int64, *iconSource, error) {
	if c.Kind == "create-bookmark" || c.Kind == "edit-bookmark" {
		switch c.IconAction {
		case "", "keep", "set", "clear":
		case "upload":
			normalized, err := decodeUploadedIcon(c.Item.Icon)
			if err != nil {
				return 0, nil, err
			}
			c.Item.Icon = normalized
		default:
			return 0, nil, invalid("无效图标操作")
		}
	} else if c.IconAction != "" {
		return 0, nil, invalid("无效图标操作")
	}

	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return 0, nil, err
	}
	defer tx.Rollback()
	var rev int64
	if err = tx.QueryRowContext(ctx, "SELECT revision FROM collection").Scan(&rev); err != nil {
		return 0, nil, err
	}
	if c.Revision != nil && *c.Revision != rev {
		return 0, nil, errConflict
	}
	src, err := applyCommand(ctx, tx, c)
	if err != nil {
		if errors.Is(err, sql.ErrNoRows) {
			return 0, nil, invalid("目标已不存在")
		}
		if strings.Contains(err.Error(), "UNIQUE constraint failed: bookmarks.folder, bookmarks.url") {
			return 0, nil, invalidLibrary{errDuplicate}
		}
		return 0, nil, err
	}
	if c.Kind != "order-bookmark" && c.Kind != "order-pin" && c.Kind != "delete" && c.Kind != "clear" && c.Kind != "unpin" {
		var nf, nb, total int
		// JSON array separators, object envelope and quoted pin IDs count toward the existing size limit.
		err = tx.QueryRowContext(ctx, `SELECT nf,nb,length('{"folders":[],"bookmarks":[],"pins":[]}')+bytes-(nf>0)-(nb>0)-(np>0) FROM collection`).Scan(&nf, &nb, &total)
		if err != nil {
			return 0, nil, err
		}
		if nf > 5000 || nb > 30000 || total > maxBody-1024 {
			return 0, nil, invalid("收藏数据已超出大小限制")
		}
	}
	if _, err = tx.ExecContext(ctx, "UPDATE collection SET revision=revision+1"); err != nil {
		return 0, nil, err
	}
	if err = tx.Commit(); err != nil {
		return 0, nil, err
	}
	return rev + 1, src, nil
}

func (app *App) command(w http.ResponseWriter, r *http.Request, _ ownerSession) {
	var c command
	if !readJSON(w, r, &c, maxBody) {
		return
	}
	if c.Revision == nil {
		problem(w, 400, "缺少收藏版本")
		return
	}
	rev, src, err := app.store.mutateWithIcon(r.Context(), c)
	if err != nil {
		fail(w, err)
		return
	}
	app.queueIcon(src)
	writeJSON(w, 200, map[string]int64{"revision": rev})
}
