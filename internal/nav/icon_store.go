package nav

import (
	"context"
	"crypto/rand"
	"crypto/sha256"
	"database/sql"
	"encoding/base64"
	"errors"
	"strings"

	"navbargo/internal/siteicon"
)

const (
	maxCachedIconBytes = 32 << 10
	maxIconCacheBytes  = 128 << 20
	maxUploadIconBytes = 512 << 10
)

var errIconCacheFull = invalid("图标缓存已达到容量上限")

const iconSchema = `
CREATE TABLE icon_states (
	id TEXT PRIMARY KEY,
	generation TEXT NOT NULL,
	cleared INTEGER NOT NULL DEFAULT 0,
	png BLOB,
	version TEXT NOT NULL DEFAULT '',
	embedded_version TEXT NOT NULL DEFAULT ''
);
CREATE TABLE icon_cache_stats (
	id INTEGER PRIMARY KEY CHECK(id=1),
	bytes INTEGER NOT NULL DEFAULT 0
);
INSERT INTO icon_cache_stats(id, bytes) VALUES(1, 0);
CREATE TABLE icon_job (
	id INTEGER PRIMARY KEY CHECK(id=1),
	payload BLOB NOT NULL
);
CREATE TRIGGER remove_bookmark_icon_state AFTER DELETE ON bookmarks BEGIN
	DELETE FROM icon_states WHERE id=OLD.id;
END;
CREATE TRIGGER icon_cache_bytes_insert AFTER INSERT ON icon_states WHEN NEW.png IS NOT NULL BEGIN
	UPDATE icon_cache_stats SET bytes=bytes+length(NEW.png) WHERE id=1;
END;
CREATE TRIGGER icon_cache_bytes_delete AFTER DELETE ON icon_states WHEN OLD.png IS NOT NULL BEGIN
	UPDATE icon_cache_stats SET bytes=bytes-length(OLD.png) WHERE id=1;
END;
CREATE TRIGGER icon_cache_bytes_update AFTER UPDATE OF png ON icon_states BEGIN
	UPDATE icon_cache_stats SET bytes=bytes+coalesce(length(NEW.png),0)-coalesce(length(OLD.png),0) WHERE id=1;
END;
`

type iconSource struct {
	ID         string
	URL        string
	Icon       string
	Generation string
}

type iconState struct {
	generation      string
	cleared         bool
	embeddedVersion string
}

func newIconToken() string {
	return rand.Text()
}

func isEmbeddedIcon(value string) bool {
	return strings.HasPrefix(value, "data:")
}

func embeddedIconVersion(value string) string {
	if !isEmbeddedIcon(value) {
		return ""
	}
	sum := sha256.Sum256([]byte(value))
	return "e_" + base64.RawURLEncoding.EncodeToString(sum[:12])
}

func decodeUploadedIcon(value string) (string, error) {
	if !strings.HasPrefix(value, "data:") {
		return "", invalid("请上传有效的图片文件")
	}
	header, encoded, ok := strings.Cut(value, ",")
	if !ok || len(encoded) == 0 {
		return "", invalid("请上传有效的图片文件")
	}
	switch strings.ToLower(header) {
	case "data:image/png;base64", "data:image/jpeg;base64", "data:image/gif;base64", "data:image/webp;base64", "data:image/x-icon;base64", "data:image/vnd.microsoft.icon;base64":
	default:
		return "", invalid("不支持的图标图片格式")
	}
	if base64.StdEncoding.DecodedLen(len(encoded)) > maxUploadIconBytes+4 {
		return "", invalid("上传的图标大小超过限制")
	}
	raw, err := base64.StdEncoding.DecodeString(encoded)
	if err != nil || len(raw) == 0 {
		return "", invalid("请上传有效的图片文件")
	}
	if len(raw) > maxUploadIconBytes {
		return "", invalid("上传的图标大小超过限制")
	}
	normalized, err := siteicon.Normalize(raw)
	if err != nil || len(normalized) == 0 {
		return "", invalid("上传的图标无法解码或超出尺寸限制")
	}
	return "data:image/png;base64," + base64.StdEncoding.EncodeToString(normalized), nil
}

func backfillIconStates(ctx context.Context, tx *sql.Tx) error {
	type seed struct {
		id              string
		embeddedVersion string
	}
	rows, err := tx.QueryContext(ctx, `SELECT b.id, CASE WHEN coalesce(i.embedded,0)=1 THEN i.value ELSE '' END
FROM bookmarks b
LEFT JOIN icons i ON i.id=b.id
LEFT JOIN icon_states s ON s.id=b.id
WHERE s.id IS NULL`)
	if err != nil {
		return err
	}
	var seeds []seed
	for rows.Next() {
		var id, value string
		if err = rows.Scan(&id, &value); err != nil {
			rows.Close()
			return err
		}
		seeds = append(seeds, seed{id: id, embeddedVersion: embeddedIconVersion(value)})
	}
	if err = rows.Err(); err != nil {
		rows.Close()
		return err
	}
	rows.Close()

	for _, item := range seeds {
		if _, err = tx.ExecContext(ctx, `INSERT INTO icon_states(id,generation,cleared,png,version,embedded_version) VALUES(?,?,0,NULL,'',?)`,
			item.id, newIconToken(), item.embeddedVersion); err != nil {
			return err
		}
	}
	return nil
}

func fetchIconState(ctx context.Context, tx *sql.Tx, id string) (iconState, error) {
	var state iconState
	var cleared int
	err := tx.QueryRowContext(ctx, "SELECT generation, cleared, embedded_version FROM icon_states WHERE id=?", id).
		Scan(&state.generation, &cleared, &state.embeddedVersion)
	state.cleared = cleared != 0
	return state, err
}

func resetIconState(ctx context.Context, tx *sql.Tx, id, generation string, cleared bool, embeddedVersion string) error {
	clearedInt := 0
	if cleared {
		clearedInt = 1
	}
	_, err := tx.ExecContext(ctx, `INSERT INTO icon_states(id,generation,cleared,png,version,embedded_version)
VALUES(?,?,?,NULL,'',?)
ON CONFLICT(id) DO UPDATE SET generation=excluded.generation,cleared=excluded.cleared,png=NULL,version='',embedded_version=excluded.embedded_version`,
		id, generation, clearedInt, embeddedVersion)
	return err
}

func (s *Store) iconCacheLimit() int64 {
	if s.maxIconCacheBytes > 0 {
		return s.maxIconCacheBytes
	}
	return maxIconCacheBytes
}

func (s *Store) iconCandidates(ctx context.Context) (items []iconSource, existing int, cleared int, err error) {
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return nil, 0, 0, err
	}
	defer tx.Rollback()

	rows, err := tx.QueryContext(ctx, `SELECT b.id, b.url,
	CASE WHEN coalesce(i.embedded,0)=1 THEN '' ELSE coalesce(i.value,'') END,
	coalesce(i.embedded,0),
	coalesce(s.generation,''),
	coalesce(s.cleared,0),
	CASE WHEN s.png IS NOT NULL AND length(s.png)>0 THEN 1 ELSE 0 END
FROM bookmarks b
LEFT JOIN icons i ON i.id=b.id
LEFT JOIN icon_states s ON s.id=b.id
ORDER BY b.id`)
	if err != nil {
		return nil, 0, 0, err
	}
	defer rows.Close()

	items = []iconSource{}
	for rows.Next() {
		var src iconSource
		var embedded, isCleared, hasPNG int
		if err = rows.Scan(&src.ID, &src.URL, &src.Icon, &embedded, &src.Generation, &isCleared, &hasPNG); err != nil {
			return nil, 0, 0, err
		}
		if embedded != 0 || hasPNG != 0 {
			existing++
			continue
		}
		if isCleared != 0 {
			cleared++
			continue
		}
		items = append(items, src)
	}
	if err = rows.Err(); err != nil {
		return nil, 0, 0, err
	}
	return items, existing, cleared, nil
}

func (s *Store) iconCurrent(ctx context.Context, src iconSource) (bool, error) {
	if src.ID == "" || src.Generation == "" {
		return false, nil
	}
	var currentURL, currentIcon, generation string
	var embedded, cleared int
	err := s.db.QueryRowContext(ctx, `SELECT b.url,
	CASE WHEN coalesce(i.embedded,0)=1 THEN '' ELSE coalesce(i.value,'') END,
	coalesce(i.embedded,0),
	s.generation,
	s.cleared
FROM bookmarks b
JOIN icon_states s ON s.id=b.id
LEFT JOIN icons i ON i.id=b.id
WHERE b.id=?`, src.ID).Scan(&currentURL, &currentIcon, &embedded, &generation, &cleared)
	if errors.Is(err, sql.ErrNoRows) {
		return false, nil
	}
	if err != nil {
		return false, err
	}
	if embedded != 0 || cleared != 0 {
		return false, nil
	}
	return generation == src.Generation && currentURL == src.URL && currentIcon == src.Icon, nil
}

func (s *Store) startIconRefresh(ctx context.Context, id string, revision int64) (iconSource, error) {
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return iconSource{}, err
	}
	defer tx.Rollback()

	var rev int64
	if err = tx.QueryRowContext(ctx, "SELECT revision FROM collection").Scan(&rev); err != nil {
		return iconSource{}, err
	}
	if rev != revision {
		return iconSource{}, errConflict
	}

	var currentURL, currentIcon string
	var embedded int
	err = tx.QueryRowContext(ctx, `SELECT b.url, coalesce(i.value,''), coalesce(i.embedded,0)
FROM bookmarks b
LEFT JOIN icons i ON i.id=b.id
WHERE b.id=?`, id).Scan(&currentURL, &currentIcon, &embedded)
	if err != nil {
		return iconSource{}, err
	}
	if embedded != 0 {
		return iconSource{}, invalid("已有内嵌图标，无法自动刷新")
	}

	generation := newIconToken()
	if _, err = tx.ExecContext(ctx, `INSERT INTO icon_states(id,generation,cleared,png,version,embedded_version)
VALUES(?,?,0,NULL,'','')
ON CONFLICT(id) DO UPDATE SET generation=excluded.generation,cleared=0`, id, generation); err != nil {
		return iconSource{}, err
	}
	if err = tx.Commit(); err != nil {
		return iconSource{}, err
	}
	return iconSource{
		ID:         id,
		URL:        currentURL,
		Icon:       currentIcon,
		Generation: generation,
	}, nil
}

func (s *Store) writeIconCache(ctx context.Context, src iconSource, png []byte, replace bool) (string, error) {
	if len(png) == 0 {
		return "", invalid("图标内容为空")
	}
	if src.ID == "" || src.Generation == "" {
		return "", nil
	}

	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return "", err
	}
	defer tx.Rollback()

	var currentURL, currentIcon, generation string
	var embedded, cleared, oldLen int
	err = tx.QueryRowContext(ctx, `SELECT b.url,
	CASE WHEN coalesce(i.embedded,0)=1 THEN '' ELSE coalesce(i.value,'') END,
	coalesce(i.embedded,0),
	s.generation,
	s.cleared,
	coalesce(length(s.png),0)
FROM bookmarks b
JOIN icon_states s ON s.id=b.id
LEFT JOIN icons i ON i.id=b.id
WHERE b.id=?`, src.ID).Scan(&currentURL, &currentIcon, &embedded, &generation, &cleared, &oldLen)
	if errors.Is(err, sql.ErrNoRows) {
		return "", nil
	}
	if err != nil {
		return "", err
	}
	if embedded != 0 || cleared != 0 || generation != src.Generation || currentURL != src.URL || currentIcon != src.Icon {
		return "", nil
	}
	if oldLen > 0 && !replace {
		return "", nil
	}
	if len(png) > maxCachedIconBytes {
		return "", invalid("图标缓存超过单条大小限制")
	}

	var totalBytes int64
	if err = tx.QueryRowContext(ctx, "SELECT bytes FROM icon_cache_stats WHERE id=1").Scan(&totalBytes); err != nil {
		return "", err
	}
	if totalBytes-int64(oldLen)+int64(len(png)) > s.iconCacheLimit() {
		return "", errIconCacheFull
	}

	version := "c_" + newIconToken()
	if _, err = tx.ExecContext(ctx, "UPDATE icon_states SET png=?, version=? WHERE id=? AND generation=?", png, version, src.ID, src.Generation); err != nil {
		return "", err
	}
	if err = tx.Commit(); err != nil {
		return "", err
	}
	return version, nil
}

func (s *Store) saveIconJob(ctx context.Context, payload []byte) error {
	if len(payload) == 0 {
		_, err := s.db.ExecContext(ctx, "DELETE FROM icon_job WHERE id=1")
		return err
	}
	_, err := s.db.ExecContext(ctx, `INSERT INTO icon_job(id,payload) VALUES(1,?)
ON CONFLICT(id) DO UPDATE SET payload=excluded.payload`, payload)
	return err
}

func (s *Store) loadIconJob(ctx context.Context) ([]byte, error) {
	var payload []byte
	err := s.db.QueryRowContext(ctx, "SELECT payload FROM icon_job WHERE id=1").Scan(&payload)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	return payload, nil
}

func (s *Store) readIcon(ctx context.Context, id string) (mime string, data []byte, ok bool, err error) {
	if !recordID.MatchString(id) {
		return "", nil, false, nil
	}
	var embedded, cleared int
	var embeddedValue string
	var cachedPNG []byte
	err = s.db.QueryRowContext(ctx, `SELECT coalesce(i.embedded,0),
	CASE WHEN coalesce(i.embedded,0)=1 THEN i.value ELSE '' END,
	coalesce(s.cleared,0),
	s.png
FROM bookmarks b
LEFT JOIN icons i ON i.id=b.id
LEFT JOIN icon_states s ON s.id=b.id
WHERE b.id=?`, id).Scan(&embedded, &embeddedValue, &cleared, &cachedPNG)
	if errors.Is(err, sql.ErrNoRows) {
		return "", nil, false, nil
	}
	if err != nil {
		return "", nil, false, err
	}
	if embedded == 1 {
		header, encoded, _ := strings.Cut(embeddedValue, ",")
		mime, _, _ = strings.Cut(strings.TrimPrefix(header, "data:"), ";")
		image, err := base64.StdEncoding.DecodeString(encoded)
		if err != nil {
			return "", nil, false, err
		}
		return mime, image, true, nil
	}
	if cleared == 0 && len(cachedPNG) > 0 {
		return "image/png", cachedPNG, true, nil
	}
	return "", nil, false, nil
}
