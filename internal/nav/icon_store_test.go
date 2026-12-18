package nav

import (
	"bytes"
	"database/sql"
	"encoding/base64"
	"encoding/json"
	"errors"
	"image"
	"image/color"
	"image/gif"
	"image/jpeg"
	"image/png"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"path/filepath"
	"reflect"
	"regexp"
	"strings"
	"testing"
	"testing/fstest"
)

var safeIconVersionPattern = regexp.MustCompile(`^[A-Za-z0-9_-]+$`)

func assertIconCacheBytesAccurate(t *testing.T, store *Store) int64 {
	t.Helper()
	ctx := t.Context()
	var tracked, actual int64
	if err := store.db.QueryRowContext(ctx, "SELECT bytes FROM icon_cache_stats WHERE id=1").Scan(&tracked); err != nil {
		t.Fatalf("read icon_cache_stats: %v", err)
	}
	if err := store.db.QueryRowContext(ctx, "SELECT coalesce(sum(length(png)),0) FROM icon_states").Scan(&actual); err != nil {
		t.Fatalf("sum icon_states.png: %v", err)
	}
	if tracked != actual {
		t.Fatalf("icon_cache_stats.bytes drifted: tracked=%d actual=%d", tracked, actual)
	}
	return tracked
}

func sampleIconPNG(t *testing.T, r, g, b uint8, size int) []byte {
	t.Helper()
	img := image.NewNRGBA(image.Rect(0, 0, size, size))
	c := color.NRGBA{R: r, G: g, B: b, A: 255}
	for y := range size {
		for x := range size {
			img.SetNRGBA(x, y, c)
		}
	}
	var buf bytes.Buffer
	if err := png.Encode(&buf, img); err != nil {
		t.Fatal(err)
	}
	return buf.Bytes()
}

func sampleIconJPEG(t *testing.T, r, g, b uint8, size int) []byte {
	t.Helper()
	img := image.NewRGBA(image.Rect(0, 0, size, size))
	c := color.RGBA{R: r, G: g, B: b, A: 255}
	for y := range size {
		for x := range size {
			img.SetRGBA(x, y, c)
		}
	}
	var buf bytes.Buffer
	if err := jpeg.Encode(&buf, img, &jpeg.Options{Quality: 85}); err != nil {
		t.Fatal(err)
	}
	return buf.Bytes()
}

func sampleIconGIF(t *testing.T, r, g, b uint8, size int) []byte {
	t.Helper()
	pal := color.Palette{color.RGBA{R: r, G: g, B: b, A: 255}}
	img := image.NewPaletted(image.Rect(0, 0, size, size), pal)
	var buf bytes.Buffer
	if err := gif.Encode(&buf, img, nil); err != nil {
		t.Fatal(err)
	}
	return buf.Bytes()
}

func TestIconCacheLifecycleAndCapacity(t *testing.T) {
	ctx := t.Context()
	store := openTestStore(t, t.TempDir())

	embPNG := sampleIconPNG(t, 10, 20, 30, 8)
	embURI := "data:image/png;base64," + base64.StdEncoding.EncodeToString(embPNG)
	saved, err := store.Replace(ctx, Snapshot{Library: Library{
		Bookmarks: []Bookmark{
			{ID: "b_url", Title: "Remote", URL: "https://remote.example.test/p", Icon: "https://cdn.example.test/i.png"},
			{ID: "a_emb", Title: "Embedded", URL: "https://emb.example.test/", Icon: embURI},
			{ID: "c_none", Title: "None", URL: "https://none.example.test/"},
		},
	}})
	if err != nil {
		t.Fatal(err)
	}
	revBefore := saved.Revision

	// Candidates are sorted by ID and exclude embedded icons.
	items, existing, cleared, err := store.iconCandidates(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if existing != 1 || cleared != 0 || len(items) != 2 || items[0].ID != "b_url" || items[1].ID != "c_none" {
		t.Fatalf("unexpected candidates: items=%+v existing=%d cleared=%d", items, existing, cleared)
	}
	if items[0].Icon != "https://cdn.example.test/i.png" || items[1].Icon != "" {
		t.Fatalf("unexpected candidate icons: %+v", items)
	}

	// iconCurrent checks generation, URL, icon, non-embedded, non-cleared.
	if ok, err := store.iconCurrent(ctx, items[0]); err != nil || !ok {
		t.Fatalf("expected b_url current, got ok=%v err=%v", ok, err)
	}
	badGen := items[0]
	badGen.Generation = "stale-gen"
	if ok, err := store.iconCurrent(ctx, badGen); err != nil || ok {
		t.Fatalf("expected stale generation rejected, got ok=%v err=%v", ok, err)
	}
	if ok, err := store.iconCurrent(ctx, iconSource{ID: "a_emb", URL: "https://emb.example.test/", Generation: items[0].Generation}); err != nil || ok {
		t.Fatalf("expected embedded bookmark rejected, got ok=%v err=%v", ok, err)
	}

	// Write cache does NOT increment collection.revision or alter icons.value.
	if got := assertIconCacheBytesAccurate(t, store); got != 0 {
		t.Fatalf("expected 0 cached bytes initially, got %d", got)
	}
	png1 := sampleIconPNG(t, 200, 10, 10, 16)
	v1, err := store.writeIconCache(ctx, items[0], png1, false)
	if err != nil || !safeIconVersionPattern.MatchString(v1) {
		t.Fatalf("writeIconCache failed: v=%q err=%v", v1, err)
	}
	if got := assertIconCacheBytesAccurate(t, store); got != int64(len(png1)) {
		t.Fatalf("expected %d cached bytes, got %d", len(png1), got)
	}
	snapAfter, err := store.Snapshot(ctx)
	if err != nil || snapAfter.Revision != revBefore || snapAfter.Library.Bookmarks[0].Icon != "https://cdn.example.test/i.png" {
		t.Fatalf("cache write altered snapshot: %+v, err=%v", snapAfter, err)
	}

	// Non-replace write on already-cached bookmark returns "", nil and keeps original PNG.
	png2 := sampleIconPNG(t, 10, 200, 10, 16)
	if vDup, err := store.writeIconCache(ctx, items[0], png2, false); err != nil || vDup != "" {
		t.Fatalf("expected empty version on non-replace duplicate, got v=%q err=%v", vDup, err)
	}
	// Stale generation write returns "", nil even with replace=true.
	if vStale, err := store.writeIconCache(ctx, badGen, png2, true); err != nil || vStale != "" {
		t.Fatalf("expected stale write ignored, got v=%q err=%v", vStale, err)
	}
	mime, gotPNG, ok, err := store.readIcon(ctx, "b_url")
	if err != nil || !ok || mime != "image/png" || !bytes.Equal(gotPNG, png1) {
		t.Fatalf("original cached PNG altered: ok=%v mime=%q len=%d err=%v", ok, mime, len(gotPNG), err)
	}

	// startIconRefresh checks revision, rejects embedded/missing, rotates generation and preserves old cache.
	if _, err = store.startIconRefresh(ctx, "b_url", revBefore-1); !errors.Is(err, errConflict) {
		t.Fatalf("expected errConflict on stale revision, got %v", err)
	}
	if _, err = store.startIconRefresh(ctx, "a_emb", revBefore); err == nil {
		t.Fatal("expected embedded bookmark refresh rejected")
	}
	if _, err = store.startIconRefresh(ctx, "missing", revBefore); !errors.Is(err, sql.ErrNoRows) {
		t.Fatalf("expected sql.ErrNoRows for missing bookmark, got %v", err)
	}
	refreshedSrc, err := store.startIconRefresh(ctx, "b_url", revBefore)
	if err != nil || refreshedSrc.Generation == "" || refreshedSrc.Generation == items[0].Generation {
		t.Fatalf("startIconRefresh failed to rotate generation: %+v err=%v", refreshedSrc, err)
	}
	// Old generation is now rejected while old cached PNG is still readable.
	if ok, err := store.iconCurrent(ctx, items[0]); err != nil || ok {
		t.Fatalf("old generation should be stale after startIconRefresh")
	}
	if _, gotPNG, ok, err := store.readIcon(ctx, "b_url"); err != nil || !ok || !bytes.Equal(gotPNG, png1) {
		t.Fatalf("old cached PNG must be retained during refresh: ok=%v err=%v", ok, err)
	}
	// Over-limit single icon (> 32 KiB) fails and retains old PNG.
	if _, err = store.writeIconCache(ctx, refreshedSrc, bytes.Repeat([]byte{1}, maxCachedIconBytes+1), true); err == nil {
		t.Fatal("accepted cached icon larger than 32 KiB")
	}
	if _, gotPNG, ok, err := store.readIcon(ctx, "b_url"); err != nil || !ok || !bytes.Equal(gotPNG, png1) {
		t.Fatalf("old cached PNG lost after oversize error")
	}

	// Capacity limit: check post-replacement total and retain old image when exceeded.
	store.maxIconCacheBytes = int64(len(png1) + len(png2) - 1)
	// Adding a second icon for c_none would exceed maxIconCacheBytes -> must fail.
	if _, err = store.writeIconCache(ctx, items[1], png2, false); err == nil {
		t.Fatal("expected cache full error for c_none")
	}
	if _, _, ok, err := store.readIcon(ctx, "c_none"); err != nil || ok {
		t.Fatalf("c_none should remain uncached after capacity failure")
	}
	// Replacing b_url with png2 (which fits alone within maxIconCacheBytes) succeeds!
	v2, err := store.writeIconCache(ctx, refreshedSrc, png2, true)
	if err != nil || v2 == "" || v2 == v1 {
		t.Fatalf("expected replacement within limit to succeed with new version, got v2=%q v1=%q err=%v", v2, v1, err)
	}
	if got := assertIconCacheBytesAccurate(t, store); got != int64(len(png2)) {
		t.Fatalf("expected %d cached bytes after replace, got %d", len(png2), got)
	}
	if _, gotPNG, ok, err := store.readIcon(ctx, "b_url"); err != nil || !ok || !bytes.Equal(gotPNG, png2) {
		t.Fatalf("expected replaced PNG after refresh")
	}
	// Replacing b_url with a larger PNG that exceeds the total limit fails and retains png2.
	largerPNG := make([]byte, store.maxIconCacheBytes+1)
	copy(largerPNG, png2)
	refreshedSrc2, err := store.startIconRefresh(ctx, "b_url", revBefore)
	if err != nil {
		t.Fatal(err)
	}
	if _, err = store.writeIconCache(ctx, refreshedSrc2, largerPNG, true); err == nil {
		t.Fatal("expected cache full error when replacement exceeds limit")
	}
	if got := assertIconCacheBytesAccurate(t, store); got != int64(len(png2)) {
		t.Fatalf("cache bytes drifted after failed replacement: got %d want %d", got, len(png2))
	}
	if _, gotPNG, ok, err := store.readIcon(ctx, "b_url"); err != nil || !ok || !bytes.Equal(gotPNG, png2) {
		t.Fatalf("expected png2 retained after replacement capacity failure")
	}

	// saveIconJob / loadIconJob round-trip.
	if raw, err := store.loadIconJob(ctx); err != nil || raw != nil {
		t.Fatalf("expected nil icon job initially, got %q err=%v", raw, err)
	}
	jobJSON := []byte(`{"id":"job1","status":"completed","total":2,"succeeded":1,"skipped":0,"failed":1,"reasons":{"获取失败":1}}`)
	if err = store.saveIconJob(ctx, jobJSON); err != nil {
		t.Fatal(err)
	}
	gotJob, err := store.loadIconJob(ctx)
	if err != nil || !bytes.Equal(gotJob, jobJSON) {
		t.Fatalf("icon job mismatch: got=%q err=%v", gotJob, err)
	}
	if err = store.saveIconJob(ctx, nil); err != nil {
		t.Fatal(err)
	}
	if raw, err := store.loadIconJob(ctx); err != nil || raw != nil {
		t.Fatalf("expected nil icon job after clear, got %q err=%v", raw, err)
	}
}

func TestIconStateMaintenanceAcrossMutationsAndExports(t *testing.T) {
	ctx := t.Context()
	store := openTestStore(t, t.TempDir())

	embPNG := sampleIconPNG(t, 1, 2, 3, 8)
	embURI := "data:image/png;base64," + base64.StdEncoding.EncodeToString(embPNG)
	pngA := sampleIconPNG(t, 100, 20, 30, 12)
	pngB := sampleIconPNG(t, 20, 100, 30, 12)
	pngC := sampleIconPNG(t, 20, 30, 100, 12)

	state, err := store.Replace(ctx, Snapshot{Library: Library{
		Folders: []Folder{
			{ID: "f1", Name: "主目录"},
			{ID: "f2", Name: "子目录", Parent: "f1"},
			{ID: "f3", Name: "保留目录"},
		},
		Bookmarks: []Bookmark{
			{ID: "b_emb", Title: "内嵌", URL: "https://emb.example.test/", Folder: "f3", Icon: embURI},
			{ID: "b_url", Title: "远程", URL: "https://url.example.test/", Folder: "f3", Icon: "https://cdn.example.test/a.png"},
			{ID: "b_none", Title: "空图", URL: "https://none.example.test/", Folder: "f3"},
			{ID: "b_sub", Title: "子树", URL: "https://sub.example.test/", Folder: "f2"},
			{ID: "b_clear", Title: "停用", URL: "https://clear.example.test/", Folder: "f3", Icon: "https://cdn.example.test/c.png"},
		},
		Pins: []string{"b_emb", "b_url"},
	}})
	if err != nil {
		t.Fatal(err)
	}
	rev := state.Revision

	// Populate cached PNGs for b_url, b_none, b_sub.
	items, _, _, err := store.iconCandidates(ctx)
	if err != nil {
		t.Fatal(err)
	}
	byID := map[string]iconSource{}
	for _, it := range items {
		byID[it.ID] = it
	}
	if v, err := store.writeIconCache(ctx, byID["b_url"], pngA, false); err != nil || v == "" {
		t.Fatalf("cache b_url: %q %v", v, err)
	}
	if v, err := store.writeIconCache(ctx, byID["b_none"], pngB, false); err != nil || v == "" {
		t.Fatalf("cache b_none: %q %v", v, err)
	}
	if v, err := store.writeIconCache(ctx, byID["b_sub"], pngC, false); err != nil || v == "" {
		t.Fatalf("cache b_sub: %q %v", v, err)
	}
	if v, err := store.writeIconCache(ctx, byID["b_clear"], pngC, false); err != nil || v == "" {
		t.Fatalf("cache b_clear: %q %v", v, err)
	}
	assertIconCacheBytesAccurate(t, store)

	// Explicitly clear b_clear via iconAction="clear" (must also decrement tracked cache bytes).
	rev, src, err := store.mutateWithIcon(ctx, command{
		Revision:   &rev,
		Kind:       "edit-bookmark",
		IconAction: "clear",
		Item:       Bookmark{ID: "b_clear", Title: "停用", URL: "https://clear.example.test/", Folder: "f3"},
	})
	if err != nil || src != nil {
		t.Fatalf("clear bookmark failed: src=%+v err=%v", src, err)
	}
	if got := assertIconCacheBytesAccurate(t, store); got != int64(len(pngA)+len(pngB)+len(pngC)) {
		t.Fatalf("cache bytes after clearing b_clear: got %d", got)
	}
	// Stale write for cleared bookmark must be ignored.
	if v, err := store.writeIconCache(ctx, byID["b_clear"], pngC, true); err != nil || v != "" {
		t.Fatalf("cleared bookmark accepted stale write: %q %v", v, err)
	}

	// Editing only title / note / pin / moving folder preserves cache and cleared state with zero re-queue.
	rev, src, err = store.mutateWithIcon(ctx, command{
		Revision:   &rev,
		Kind:       "edit-bookmark",
		IconAction: "keep",
		Pinned:     true,
		Item:       Bookmark{ID: "b_url", Title: "改标题", URL: "https://url.example.test/", Folder: "f3", Note: "新备注"},
	})
	if err != nil || src != nil {
		t.Fatalf("title-only edit should not re-queue: src=%+v err=%v", src, err)
	}
	if _, got, ok, err := store.readIcon(ctx, "b_url"); err != nil || !ok || !bytes.Equal(got, pngA) {
		t.Fatalf("title-only edit lost cached PNG: ok=%v err=%v", ok, err)
	}
	rev, src, err = store.mutateWithIcon(ctx, command{
		Revision: &rev,
		Kind:     "move",
		Parent:   "",
		IDs:      []string{"b_none"},
	})
	if err != nil || src != nil {
		t.Fatalf("move failed: src=%+v err=%v", src, err)
	}
	if _, got, ok, err := store.readIcon(ctx, "b_none"); err != nil || !ok || !bytes.Equal(got, pngB) {
		t.Fatalf("move lost cached PNG: ok=%v err=%v", ok, err)
	}

	// Verify both HTML exports ignore cached PNGs and keep original icon fields only.
	snap, err := store.Snapshot(ctx)
	if err != nil {
		t.Fatal(err)
	}
	for _, display := range []bool{false, true} {
		var out bytes.Buffer
		writeExport(&out, snap.Library, display)
		htmlStr := out.String()
		if strings.Contains(htmlStr, "/api/icons/") {
			t.Fatalf("export (display=%v) leaked private /api/icons/ URL", display)
		}
		if !strings.Contains(htmlStr, embURI) {
			t.Fatalf("export (display=%v) missing original embedded icon", display)
		}
		if !strings.Contains(htmlStr, "https://cdn.example.test/a.png") {
			t.Fatalf("export (display=%v) missing original remote icon URL", display)
		}
		if strings.Contains(htmlStr, base64.StdEncoding.EncodeToString(pngB)) {
			t.Fatalf("export (display=%v) unexpectedly embedded cached PNG", display)
		}
	}

	// Deleting folder subtree removes b_sub icon cache; recreating b_sub with same ID gets new generation.
	rev, err = store.DeleteItems(ctx, rev, nil, "f1")
	if err != nil {
		t.Fatal(err)
	}
	if got := assertIconCacheBytesAccurate(t, store); got != int64(len(pngA)+len(pngB)) {
		t.Fatalf("cache bytes after subtree delete: got %d", got)
	}
	if _, _, ok, err := store.readIcon(ctx, "b_sub"); err != nil || ok {
		t.Fatalf("deleted subtree bookmark icon still readable: ok=%v err=%v", ok, err)
	}
	if v, err := store.writeIconCache(ctx, byID["b_sub"], pngC, true); err != nil || v != "" {
		t.Fatalf("deleted bookmark accepted stale cache write: %q %v", v, err)
	}
	rev, recreatedSrc, err := store.mutateWithIcon(ctx, command{
		Revision: &rev,
		Kind:     "create-bookmark",
		Item:     Bookmark{ID: "b_sub", Title: "同名重建", URL: "https://sub.example.test/", Folder: "f3"},
	})
	if err != nil || recreatedSrc == nil || recreatedSrc.Generation == byID["b_sub"].Generation {
		t.Fatalf("recreated bookmark should get fresh generation: old=%q new=%+v err=%v", byID["b_sub"].Generation, recreatedSrc, err)
	}
	if v, err := store.writeIconCache(ctx, byID["b_sub"], pngC, true); err != nil || v != "" {
		t.Fatalf("old generation wrote into recreated same-ID bookmark: %q %v", v, err)
	}

	// Append import preserves existing cached PNGs and cleared states; failed append rolls back cleanly.
	badRev := rev - 1
	if _, err = store.importItems(ctx, importRequest{
		Revision:  &badRev,
		Bookmarks: []Bookmark{{ID: "b_new", URL: "https://new.example.test/"}},
	}); !errors.Is(err, errConflict) {
		t.Fatalf("expected conflict on stale append import, got %v", err)
	}
	res, err := store.importItems(ctx, importRequest{
		Revision:  &rev,
		Overwrite: false,
		Bookmarks: []Bookmark{{ID: "b_new", Title: "新导入", URL: "https://new.example.test/"}},
	})
	if err != nil || res.Bookmarks != 1 {
		t.Fatalf("append import failed: %+v %v", res, err)
	}
	rev = res.Revision
	if got := assertIconCacheBytesAccurate(t, store); got != int64(len(pngA)+len(pngB)) {
		t.Fatalf("cache bytes after append import: got %d", got)
	}
	if _, got, ok, err := store.readIcon(ctx, "b_url"); err != nil || !ok || !bytes.Equal(got, pngA) {
		t.Fatalf("append import lost b_url cache: ok=%v err=%v", ok, err)
	}
	if _, got, ok, err := store.readIcon(ctx, "b_none"); err != nil || !ok || !bytes.Equal(got, pngB) {
		t.Fatalf("append import lost b_none cache: ok=%v err=%v", ok, err)
	}
	cands, existing, clearedCount, err := store.iconCandidates(ctx)
	if err != nil || existing != 3 || clearedCount != 1 || len(cands) != 2 {
		t.Fatalf("after append import unexpected counts: cands=%+v existing=%d cleared=%d err=%v", cands, existing, clearedCount, err)
	}

	// Compatible Replace preserves unchanged (id, url, icon) and invalidates changed URL/icon.
	curSnap, err := store.Snapshot(ctx)
	if err != nil {
		t.Fatal(err)
	}
	for i := range curSnap.Library.Bookmarks {
		if curSnap.Library.Bookmarks[i].ID == "b_none" {
			curSnap.Library.Bookmarks[i].URL = "https://none-changed.example.test/"
		}
	}
	curSnap, err = store.Replace(ctx, curSnap)
	if err != nil {
		t.Fatal(err)
	}
	rev = curSnap.Revision
	if got := assertIconCacheBytesAccurate(t, store); got != int64(len(pngA)) {
		t.Fatalf("cache bytes after compatible Replace: got %d", got)
	}
	if _, got, ok, err := store.readIcon(ctx, "b_url"); err != nil || !ok || !bytes.Equal(got, pngA) {
		t.Fatalf("Replace lost unchanged b_url cache")
	}
	if _, _, ok, err := store.readIcon(ctx, "b_none"); err != nil || ok {
		t.Fatalf("Replace should invalidate cache when URL changed")
	}

	// Explicit Overwrite import does NOT inherit old cache or cleared state even for identical ID/URL/icon.
	overRes, err := store.importItems(ctx, importRequest{
		Revision:  &rev,
		Overwrite: true,
		Bookmarks: []Bookmark{
			{ID: "b_url", Title: "覆盖后", URL: "https://url.example.test/", Icon: "https://cdn.example.test/a.png"},
			{ID: "b_clear", Title: "覆盖停用", URL: "https://clear.example.test/"},
		},
	})
	if err != nil {
		t.Fatal(err)
	}
	rev = overRes.Revision
	if got := assertIconCacheBytesAccurate(t, store); got != 0 {
		t.Fatalf("cache bytes after overwrite import: got %d want 0", got)
	}
	if _, _, ok, err := store.readIcon(ctx, "b_url"); err != nil || ok {
		t.Fatalf("overwrite import inherited old b_url cache")
	}
	if _, _, ok, err := store.readIcon(ctx, "b_emb"); err != nil || ok {
		t.Fatalf("overwrite import left removed b_emb icon accessible")
	}
	cands, existing, clearedCount, err = store.iconCandidates(ctx)
	if err != nil || existing != 0 || clearedCount != 0 || len(cands) != 2 {
		t.Fatalf("overwrite import should reset cache and cleared flags: cands=%+v existing=%d cleared=%d err=%v", cands, existing, clearedCount, err)
	}

	// Clear library removes all icon states and resets cache bytes to 0.
	if _, err = store.writeIconCache(ctx, cands[0], pngA, false); err != nil {
		t.Fatal(err)
	}
	if _, err = store.writeIconCache(ctx, cands[1], pngB, false); err != nil {
		t.Fatal(err)
	}
	assertIconCacheBytesAccurate(t, store)
	// Single bookmark deletion decrements cache bytes cleanly.
	rev, err = store.DeleteItems(ctx, rev, []string{cands[1].ID}, "")
	if err != nil {
		t.Fatal(err)
	}
	if got := assertIconCacheBytesAccurate(t, store); got != int64(len(pngA)) {
		t.Fatalf("cache bytes after single delete: got %d want %d", got, len(pngA))
	}
	rev, err = store.mutate(ctx, command{Revision: &rev, Kind: "clear"})
	if err != nil {
		t.Fatal(err)
	}
	if got := assertIconCacheBytesAccurate(t, store); got != 0 {
		t.Fatalf("cache bytes after clear library: got %d want 0", got)
	}
	if _, _, ok, err := store.readIcon(ctx, cands[0].ID); err != nil || ok {
		t.Fatalf("clear library left cached icon readable")
	}
}

func TestIconUploadAndCommandActions(t *testing.T) {
	ctx := t.Context()
	store := openTestStore(t, t.TempDir())
	var rev int64

	// Reject iconAction="keep" on create.
	if _, src, err := store.mutateWithIcon(ctx, command{
		Revision:   &rev,
		Kind:       "create-bookmark",
		IconAction: "keep",
		Item:       Bookmark{ID: "k1", URL: "https://keep.example.test/"},
	}); err == nil || src != nil {
		t.Fatalf("expected create with keep rejected, got src=%+v err=%v", src, err)
	}

	// Reject iconAction="set" with empty or data URI.
	for _, bad := range []string{"", "data:image/png;base64,YQ=="} {
		if _, src, err := store.mutateWithIcon(ctx, command{
			Revision:   &rev,
			Kind:       "create-bookmark",
			IconAction: "set",
			Item:       Bookmark{ID: "s1", URL: "https://set.example.test/", Icon: bad},
		}); err == nil || src != nil {
			t.Fatalf("expected set with %q rejected, got src=%+v err=%v", bad, src, err)
		}
	}

	// Create without icon -> queued.
	rev, src, err := store.mutateWithIcon(ctx, command{
		Revision: &rev,
		Kind:     "create-bookmark",
		Item:     Bookmark{ID: "u1", Title: "初始", URL: "https://u1.example.test/"},
	})
	if err != nil || src == nil || src.ID != "u1" || src.Icon != "" || src.Generation == "" {
		t.Fatalf("create without icon failed: src=%+v err=%v", src, err)
	}
	// Cache an icon for u1 first.
	cachedPNG := sampleIconPNG(t, 40, 50, 60, 16)
	if v, err := store.writeIconCache(ctx, *src, cachedPNG, false); err != nil || v == "" {
		t.Fatalf("cache u1: %q %v", v, err)
	}

	// Invalid uploads must fail before changing revision or existing cache.
	oversize := "data:image/png;base64," + base64.StdEncoding.EncodeToString(bytes.Repeat([]byte{0x41}, maxUploadIconBytes+1))
	svgData := "data:image/svg+xml;base64," + base64.StdEncoding.EncodeToString([]byte(`<svg xmlns="http://www.w3.org/2000/svg"/>`))
	htmlAsPNG := "data:image/png;base64," + base64.StdEncoding.EncodeToString([]byte(`<html>not an image</html>`))
	for _, badUpload := range []string{"", "https://example.test/a.png", svgData, htmlAsPNG, "data:image/png;base64,***not-base64***", oversize} {
		if _, gotSrc, err := store.mutateWithIcon(ctx, command{
			Revision:   &rev,
			Kind:       "edit-bookmark",
			IconAction: "upload",
			Item:       Bookmark{ID: "u1", Title: "改", URL: "https://u1.example.test/", Icon: badUpload},
		}); err == nil || gotSrc != nil {
			t.Fatalf("bad upload %q accepted: src=%+v err=%v", badUpload[:min(len(badUpload), 40)], gotSrc, err)
		}
	}
	if _, got, ok, err := store.readIcon(ctx, "u1"); err != nil || !ok || !bytes.Equal(got, cachedPNG) {
		t.Fatalf("failed upload altered existing cache")
	}

	// Valid JPEG upload is normalized to PNG embedded icon, clears old cache, does not queue.
	jpegUpload := "data:image/jpeg;base64," + base64.StdEncoding.EncodeToString(sampleIconJPEG(t, 220, 40, 20, 96))
	rev, src, err = store.mutateWithIcon(ctx, command{
		Revision:   &rev,
		Kind:       "edit-bookmark",
		IconAction: "upload",
		Item:       Bookmark{ID: "u1", Title: "已上传", URL: "https://u1.example.test/", Icon: jpegUpload},
	})
	if err != nil || src != nil {
		t.Fatalf("valid JPEG upload failed: src=%+v err=%v", src, err)
	}
	if got := assertIconCacheBytesAccurate(t, store); got != 0 {
		t.Fatalf("cache bytes not cleared after upload: got %d", got)
	}
	mime, imgBytes, ok, err := store.readIcon(ctx, "u1")
	if err != nil || !ok || mime != "image/png" {
		t.Fatalf("uploaded icon not stored as PNG: ok=%v mime=%q err=%v", ok, mime, err)
	}
	cfg, err := png.DecodeConfig(bytes.NewReader(imgBytes))
	if err != nil || cfg.Width > 64 || cfg.Height > 64 {
		t.Fatalf("uploaded PNG not resized within 64px: %dx%d err=%v", cfg.Width, cfg.Height, err)
	}

	// Upload a different GIF image -> embedded icon & iconVersion both change.
	vtx, err := store.db.BeginTx(ctx, nil)
	if err != nil {
		t.Fatal(err)
	}
	viewBefore, err := readView(ctx, vtx, "all", "", 0, nil)
	vtx.Rollback()
	if err != nil || len(viewBefore.Bookmarks) != 1 || viewBefore.Bookmarks[0].IconVersion == "" {
		t.Fatalf("unexpected view before second upload: %+v %v", viewBefore, err)
	}
	gifUpload := "data:image/gif;base64," + base64.StdEncoding.EncodeToString(sampleIconGIF(t, 20, 200, 40, 32))
	rev, src, err = store.mutateWithIcon(ctx, command{
		Revision:   &rev,
		Kind:       "edit-bookmark",
		IconAction: "upload",
		Item:       Bookmark{ID: "u1", Title: "换图", URL: "https://u1.example.test/", Icon: gifUpload},
	})
	if err != nil || src != nil {
		t.Fatalf("valid GIF upload failed: src=%+v err=%v", src, err)
	}
	vtx, err = store.db.BeginTx(ctx, nil)
	if err != nil {
		t.Fatal(err)
	}
	viewAfter, err := readView(ctx, vtx, "all", "", 0, nil)
	vtx.Rollback()
	if err != nil || viewAfter.Bookmarks[0].IconVersion == "" || viewAfter.Bookmarks[0].IconVersion == viewBefore.Bookmarks[0].IconVersion {
		t.Fatalf("iconVersion did not change after replacing uploaded icon: before=%q after=%q", viewBefore.Bookmarks[0].IconVersion, viewAfter.Bookmarks[0].IconVersion)
	}

	// Legacy keepIcon=true preserves embedded icon; legacy keepIcon=false with empty icon clears & disables auto-fetch.
	rev, src, err = store.mutateWithIcon(ctx, command{
		Revision: &rev,
		Kind:     "edit-bookmark",
		KeepIcon: true,
		Item:     Bookmark{ID: "u1", Title: "旧客户端保留", URL: "https://u1.example.test/"},
	})
	if err != nil || src != nil {
		t.Fatalf("legacy keepIcon=true failed: src=%+v err=%v", src, err)
	}
	if _, _, ok, err := store.readIcon(ctx, "u1"); err != nil || !ok {
		t.Fatalf("legacy keepIcon=true lost embedded icon")
	}
	rev, src, err = store.mutateWithIcon(ctx, command{
		Revision: &rev,
		Kind:     "edit-bookmark",
		KeepIcon: false,
		Item:     Bookmark{ID: "u1", Title: "旧客户端清除", URL: "https://u1.example.test/", Icon: ""},
	})
	if err != nil || src != nil {
		t.Fatalf("legacy clear failed: src=%+v err=%v", src, err)
	}
	cands, existing, cleared, err := store.iconCandidates(ctx)
	if err != nil || len(cands) != 0 || existing != 0 || cleared != 1 {
		t.Fatalf("legacy clear should mark cleared=1: cands=%+v existing=%d cleared=%d err=%v", cands, existing, cleared, err)
	}

	// Setting a new remote URL via iconAction="set" lifts cleared state and returns iconSource.
	rev, src, err = store.mutateWithIcon(ctx, command{
		Revision:   &rev,
		Kind:       "edit-bookmark",
		IconAction: "set",
		Item:       Bookmark{ID: "u1", Title: "恢复网址", URL: "https://u1.example.test/", Icon: "https://cdn.example.test/new.png"},
	})
	if err != nil || src == nil || src.Icon != "https://cdn.example.test/new.png" {
		t.Fatalf("set remote URL failed to lift cleared or queue: src=%+v err=%v", src, err)
	}

	// Duplicate bookmark creation fails and returns nil iconSource.
	if _, dupSrc, err := store.mutateWithIcon(ctx, command{
		Revision: &rev,
		Kind:     "create-bookmark",
		Item:     Bookmark{ID: "u2", URL: "https://u1.example.test/"},
	}); err == nil || dupSrc != nil {
		t.Fatalf("duplicate create should fail with nil source: src=%+v err=%v", dupSrc, err)
	}
}

func TestIconBackupAndRestore(t *testing.T) {
	ctx := t.Context()
	srcDir := t.TempDir()
	store := openTestStore(t, srcDir)

	embPNG := sampleIconPNG(t, 12, 34, 56, 8)
	embURI := "data:image/png;base64," + base64.StdEncoding.EncodeToString(embPNG)
	cached1 := sampleIconPNG(t, 99, 88, 77, 16)
	cached2 := sampleIconPNG(t, 77, 88, 99, 16)

	state, err := store.Replace(ctx, Snapshot{Library: Library{
		Folders: []Folder{{ID: "f1", Name: "常用", Emoji: "📌"}},
		Bookmarks: []Bookmark{
			{ID: "emb", Title: "内嵌", URL: "https://emb.example.test/", Folder: "f1", Icon: embURI},
			{ID: "cached_url", Title: "远程缓存", URL: "https://cu.example.test/", Folder: "f1", Icon: "https://cdn.example.test/cu.png"},
			{ID: "cached_none", Title: "根缓存", URL: "https://cn.example.test/"},
			{ID: "cleared_bm", Title: "已清除", URL: "https://cl.example.test/", Icon: "https://cdn.example.test/cl.png"},
			{ID: "pending_bm", Title: "待补全", URL: "https://pd.example.test/"},
		},
		Pins: []string{"cached_url", "emb"},
	}})
	if err != nil {
		t.Fatal(err)
	}
	rev := state.Revision
	items, _, _, err := store.iconCandidates(ctx)
	if err != nil {
		t.Fatal(err)
	}
	byID := map[string]iconSource{}
	for _, it := range items {
		byID[it.ID] = it
	}
	if _, err = store.writeIconCache(ctx, byID["cached_url"], cached1, false); err != nil {
		t.Fatal(err)
	}
	if _, err = store.writeIconCache(ctx, byID["cached_none"], cached2, false); err != nil {
		t.Fatal(err)
	}
	rev, _, err = store.mutateWithIcon(ctx, command{
		Revision:   &rev,
		Kind:       "edit-bookmark",
		IconAction: "clear",
		Item:       Bookmark{ID: "cleared_bm", Title: "已清除", URL: "https://cl.example.test/"},
	})
	if err != nil {
		t.Fatal(err)
	}
	jobPayload := []byte(`{"id":"bjob","status":"completed","total":2,"succeeded":2,"skipped":0,"failed":0,"reasons":{}}`)
	if err = store.saveIconJob(ctx, jobPayload); err != nil {
		t.Fatal(err)
	}
	wantSnap, err := store.Snapshot(ctx)
	if err != nil {
		t.Fatal(err)
	}

	backupPath := filepath.Join(t.TempDir(), "navbargo-backup.sqlite")
	if err = store.Backup(ctx, backupPath); err != nil {
		t.Fatal(err)
	}
	backupBytes, err := os.ReadFile(backupPath)
	if err != nil {
		t.Fatal(err)
	}
	restoredDir := t.TempDir()
	if err = os.WriteFile(filepath.Join(restoredDir, "navbargo.sqlite"), backupBytes, 0600); err != nil {
		t.Fatal(err)
	}
	store.Close()

	restored := openTestStore(t, restoredDir)
	if got := assertIconCacheBytesAccurate(t, restored); got != int64(len(cached1)+len(cached2)) {
		t.Fatalf("restored cache bytes mismatch: got %d want %d", got, len(cached1)+len(cached2))
	}
	gotSnap, err := restored.Snapshot(ctx)
	if err != nil || !reflect.DeepEqual(wantSnap, gotSnap) {
		t.Fatalf("restored snapshot mismatch: got=%+v err=%v", gotSnap, err)
	}
	for id, wantBytes := range map[string][]byte{"emb": embPNG, "cached_url": cached1, "cached_none": cached2} {
		mime, got, ok, err := restored.readIcon(ctx, id)
		if err != nil || !ok || mime != "image/png" || !bytes.Equal(got, wantBytes) {
			t.Fatalf("restored icon %s mismatch: ok=%v mime=%q err=%v", id, ok, mime, err)
		}
	}
	if _, _, ok, err := restored.readIcon(ctx, "cleared_bm"); err != nil || ok {
		t.Fatalf("cleared_bm unexpectedly has icon after restore")
	}
	restoredCands, existing, cleared, err := restored.iconCandidates(ctx)
	if err != nil || existing != 3 || cleared != 1 || len(restoredCands) != 1 || restoredCands[0].ID != "pending_bm" {
		t.Fatalf("restored candidates mismatch: cands=%+v existing=%d cleared=%d err=%v", restoredCands, existing, cleared, err)
	}
	gotJob, err := restored.loadIconJob(ctx)
	if err != nil || !bytes.Equal(gotJob, jobPayload) {
		t.Fatalf("restored icon job mismatch: %q %v", gotJob, err)
	}
}

func TestViewIconVersionAndProtectedIconRead(t *testing.T) {
	ctx := t.Context()
	store := openTestStore(t, t.TempDir())
	if err := store.SetOwner(ctx, "owner", "icon-view-test-password"); err != nil {
		t.Fatal(err)
	}
	_, extToken, err := store.issueExtensionKey(ctx, "Ext")
	if err != nil {
		t.Fatal(err)
	}

	embPNG := sampleIconPNG(t, 5, 10, 15, 8)
	embURI := "data:image/png;base64," + base64.StdEncoding.EncodeToString(embPNG)
	cachedPNG := sampleIconPNG(t, 150, 200, 250, 16)
	cachedPNG2 := sampleIconPNG(t, 250, 100, 50, 16)

	state, err := store.Replace(ctx, Snapshot{Library: Library{
		Bookmarks: []Bookmark{
			{ID: "emb", Title: "内嵌", URL: "https://emb.example.test/", Icon: embURI},
			{ID: "cached_url", Title: "远程有缓存", URL: "https://cu.example.test/", Icon: "https://cdn.example.test/icon.png"},
			{ID: "remote_only", Title: "仅网址", URL: "https://ro.example.test/", Icon: "https://cdn.example.test/missing.png"},
			{ID: "empty_cached", Title: "空网址有缓存", URL: "https://ec.example.test/"},
			{ID: "no_icon", Title: "无图", URL: "https://ni.example.test/"},
		},
		Pins: []string{"emb", "cached_url", "remote_only", "empty_cached", "no_icon"},
	}})
	if err != nil {
		t.Fatal(err)
	}
	cands, _, _, err := store.iconCandidates(ctx)
	if err != nil {
		t.Fatal(err)
	}
	byID := map[string]iconSource{}
	for _, it := range cands {
		byID[it.ID] = it
	}
	vCached, err := store.writeIconCache(ctx, byID["cached_url"], cachedPNG, false)
	if err != nil || !safeIconVersionPattern.MatchString(vCached) {
		t.Fatalf("write cached_url: %q %v", vCached, err)
	}
	vEmpty, err := store.writeIconCache(ctx, byID["empty_cached"], cachedPNG, false)
	if err != nil || !safeIconVersionPattern.MatchString(vEmpty) {
		t.Fatalf("write empty_cached: %q %v", vEmpty, err)
	}

	// Simulate an embedded bookmark that also somehow has a stale png row in icon_states: embedded must still win.
	if _, err = store.db.ExecContext(ctx, "UPDATE icon_states SET png=?, version='c_should_not_win' WHERE id='emb'", cachedPNG2); err != nil {
		t.Fatal(err)
	}

	const origin = "https://nav.example.test"
	handler, err := Handler(store, fstest.MapFS{"index.html": {Data: []byte("ok")}}, origin, "")
	if err != nil {
		t.Fatal(err)
	}
	doReq := func(method, path, body, bearer string, cookie *http.Cookie) *httptest.ResponseRecorder {
		t.Helper()
		req := httptest.NewRequest(method, origin+path, strings.NewReader(body)).WithContext(ctx)
		req.Header.Set("Origin", origin)
		if bearer != "" {
			req.Header.Set("Authorization", "Bearer "+bearer)
		}
		if path == "/login" {
			req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
		}
		if cookie != nil {
			req.AddCookie(cookie)
		}
		rec := httptest.NewRecorder()
		handler.ServeHTTP(rec, req)
		return rec
	}

	form := url.Values{"name": {"owner"}, "password": {"icon-view-test-password"}}
	loginResp := doReq("POST", "/login", form.Encode(), "", nil)
	if loginResp.Code != http.StatusSeeOther {
		t.Fatalf("login returned %d", loginResp.Code)
	}
	cookie := loginResp.Result().Cookies()[0]

	// Unauthenticated and extension-bearer requests must be rejected.
	for _, p := range []string{"/api/icons/emb", "/api/icons/cached_url?v=" + vCached, "/api/view?route=home"} {
		if code := doReq("GET", p, "", "", nil).Code; code != http.StatusUnauthorized {
			t.Fatalf("unauthenticated GET %s returned %d, want 401", p, code)
		}
		if code := doReq("GET", p, "", extToken, nil).Code; code != http.StatusUnauthorized {
			t.Fatalf("extension GET %s returned %d, want 401", p, code)
		}
	}

	// GET /api/view returns original icon semantics + safe iconVersion, and never embeds image bytes.
	viewResp := doReq("GET", "/api/view?route=home", "", "", cookie)
	if viewResp.Code != http.StatusOK {
		t.Fatalf("GET /api/view returned %d: %s", viewResp.Code, viewResp.Body)
	}
	rawView := viewResp.Body.String()
	if strings.Contains(rawView, base64.StdEncoding.EncodeToString(embPNG)) || strings.Contains(rawView, base64.StdEncoding.EncodeToString(cachedPNG)) {
		t.Fatal("view JSON leaked image bytes")
	}
	var vr viewResult
	if err = json.Unmarshal(viewResp.Body.Bytes(), &vr); err != nil {
		t.Fatal(err)
	}
	gotByID := map[string]viewBookmark{}
	for _, b := range vr.Bookmarks {
		gotByID[b.ID] = b
	}
	if gotByID["emb"].Icon != "/api/icons/emb" || !safeIconVersionPattern.MatchString(gotByID["emb"].IconVersion) || gotByID["emb"].IconVersion == "c_should_not_win" {
		t.Fatalf("unexpected emb view entry: %+v", gotByID["emb"])
	}
	if gotByID["cached_url"].Icon != "https://cdn.example.test/icon.png" || gotByID["cached_url"].IconVersion != vCached {
		t.Fatalf("unexpected cached_url view entry: %+v", gotByID["cached_url"])
	}
	if gotByID["remote_only"].Icon != "https://cdn.example.test/missing.png" || gotByID["remote_only"].IconVersion != "" {
		t.Fatalf("unexpected remote_only view entry: %+v", gotByID["remote_only"])
	}
	if gotByID["empty_cached"].Icon != "" || gotByID["empty_cached"].IconVersion != vEmpty {
		t.Fatalf("unexpected empty_cached view entry: %+v", gotByID["empty_cached"])
	}
	if gotByID["no_icon"].Icon != "" || gotByID["no_icon"].IconVersion != "" {
		t.Fatalf("unexpected no_icon view entry: %+v", gotByID["no_icon"])
	}

	// GET /api/icons/{id} serves embedded first, cached second, and 404 when absent.
	embResp := doReq("GET", "/api/icons/emb?v="+gotByID["emb"].IconVersion, "", "", cookie)
	if embResp.Code != http.StatusOK || embResp.Header().Get("Content-Type") != "image/png" || !bytes.Equal(embResp.Body.Bytes(), embPNG) {
		t.Fatalf("embedded icon response unexpected: code=%d ct=%q len=%d", embResp.Code, embResp.Header().Get("Content-Type"), embResp.Body.Len())
	}
	cachedResp := doReq("GET", "/api/icons/cached_url?v="+vCached, "", "", cookie)
	if cachedResp.Code != http.StatusOK || cachedResp.Header().Get("Content-Type") != "image/png" || !bytes.Equal(cachedResp.Body.Bytes(), cachedPNG) {
		t.Fatalf("cached icon response unexpected: code=%d ct=%q len=%d", cachedResp.Code, cachedResp.Header().Get("Content-Type"), cachedResp.Body.Len())
	}
	for _, missingID := range []string{"remote_only", "no_icon", "does_not_exist"} {
		if code := doReq("GET", "/api/icons/"+missingID, "", "", cookie).Code; code != http.StatusNotFound {
			t.Fatalf("GET /api/icons/%s returned %d, want 404", missingID, code)
		}
	}

	// Replacing cached PNG changes iconVersion in GET /api/view and serves new bytes.
	refSrc, err := store.startIconRefresh(ctx, "cached_url", state.Revision)
	if err != nil {
		t.Fatal(err)
	}
	vCached2, err := store.writeIconCache(ctx, refSrc, cachedPNG2, true)
	if err != nil || vCached2 == "" || vCached2 == vCached {
		t.Fatalf("expected new version after replace: v1=%q v2=%q err=%v", vCached, vCached2, err)
	}
	viewResp2 := doReq("GET", "/api/view?route=home", "", "", cookie)
	var vr2 viewResult
	if err = json.Unmarshal(viewResp2.Body.Bytes(), &vr2); err != nil {
		t.Fatal(err)
	}
	var gotCU2 viewBookmark
	for _, b := range vr2.Bookmarks {
		if b.ID == "cached_url" {
			gotCU2 = b
		}
	}
	if gotCU2.IconVersion != vCached2 {
		t.Fatalf("view did not reflect updated iconVersion: got=%q want=%q", gotCU2.IconVersion, vCached2)
	}
	cachedResp2 := doReq("GET", "/api/icons/cached_url?v="+vCached2, "", "", cookie)
	if cachedResp2.Code != http.StatusOK || !bytes.Equal(cachedResp2.Body.Bytes(), cachedPNG2) {
		t.Fatalf("refreshed icon did not return new PNG")
	}
}
