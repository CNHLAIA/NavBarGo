package nav

import (
	"bytes"
	"context"
	"encoding/base64"
	"encoding/json"
	"fmt"
	"net/http"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"navbargo/internal/siteicon"
)

// TestIconIntegration426SyntheticSample reproduces the 426-bookmark snapshot
// (249 embedded + 70 remote icon URLs + 107 without icons = 177 candidates)
// using a fully controlled offline fetcher and verifies preview, deduplication,
// concurrency limits, byte-for-byte preservation, restart/cross-device visibility,
// HTML exports, and second-run skipping.
func TestIconIntegration426SyntheticSample(t *testing.T) {
	dir := t.TempDir()
	store := openTestStore(t, dir)

	folders := []Folder{
		{ID: "work", Name: "工作", Emoji: "💼"},
		{ID: "ops", Name: "运维面板", Parent: "work", Emoji: "🛠️"},
		{ID: "dev", Name: "开发文档", Emoji: "📚"},
		{ID: "read", Name: "日常阅读", Emoji: "📰"},
	}

	var bookmarks []Bookmark
	var pins []string
	embeddedOriginal := make(map[string][]byte, 249)
	originalIcons := make(map[string]string, 426)

	// 1) 249 bookmarks with unique embedded PNG icons.
	for i := 0; i < 249; i++ {
		id := fmt.Sprintf("emb_%03d", i)
		pngBytes := makeTestPNG(t, uint8(i%251), uint8((i*7)%251), uint8((i*13)%251))
		dataURI := "data:image/png;base64," + base64.StdEncoding.EncodeToString(pngBytes)
		embeddedOriginal[id] = pngBytes
		folder := folders[i%len(folders)].ID
		if i%10 == 0 {
			folder = ""
		}
		b := Bookmark{
			ID:     id,
			Title:  fmt.Sprintf("已内嵌书签 %03d", i),
			URL:    fmt.Sprintf("https://embedded-%03d.example.test/app", i),
			Folder: folder,
			Note:   "sample embedded",
			Icon:   dataURI,
		}
		bookmarks = append(bookmarks, b)
		originalIcons[id] = b.Icon
		if i < 6 {
			pins = append(pins, id)
		}
	}

	// 2) 70 bookmarks with remote icon URLs:
	//    - 24 sharing 6 CDN URLs (4 each -> 6 fetches, 24 successes)
	//    - 20 distinct CDN URLs across 5 hosts (4 each -> 20 fetches, 20 successes)
	//    - 10 policy-blocked (5 private/non-standard static + 5 redirect on fetch -> 10 skipped)
	//    - 16 failing (8 timeout + 8 auth/404/HTML -> 16 failed)
	expectedSucceededIDs := map[string]bool{}
	for i := 0; i < 24; i++ {
		id := fmt.Sprintf("url_shared_%02d", i)
		cdnGroup := i % 6
		b := Bookmark{
			ID:     id,
			Title:  fmt.Sprintf("共享图标 %02d", i),
			URL:    fmt.Sprintf("https://shared-app-%02d.example.test/page?tab=1", i),
			Folder: "dev",
			Icon:   fmt.Sprintf("https://cdn%d.example.test/assets/shared.png?v=1", cdnGroup),
		}
		bookmarks = append(bookmarks, b)
		originalIcons[id] = b.Icon
		expectedSucceededIDs[id] = true
		if i < 3 {
			pins = append(pins, id)
		}
	}
	for i := 0; i < 20; i++ {
		id := fmt.Sprintf("url_dist_%02d", i)
		hostIdx := i % 5
		b := Bookmark{
			ID:     id,
			Title:  fmt.Sprintf("独立图标 %02d", i),
			URL:    fmt.Sprintf("https://dist-app-%02d.example.test/home", i),
			Folder: "work",
			Icon:   fmt.Sprintf("https://static%d.example.test/icons/icon-%02d.png", hostIdx, i),
		}
		bookmarks = append(bookmarks, b)
		originalIcons[id] = b.Icon
		expectedSucceededIDs[id] = true
	}
	for i := 0; i < 10; i++ {
		id := fmt.Sprintf("url_block_%02d", i)
		iconURL := fmt.Sprintf("https://redirect-%02d.example.test/icon.png", i)
		if i < 5 {
			iconURL = fmt.Sprintf("http://192.168.10.%d/favicon.png", 10+i)
		}
		b := Bookmark{
			ID:     id,
			Title:  fmt.Sprintf("受限图标 %02d", i),
			URL:    fmt.Sprintf("https://public-panel-%02d.example.test/", i),
			Folder: "ops",
			Icon:   iconURL,
		}
		bookmarks = append(bookmarks, b)
		originalIcons[id] = b.Icon
	}
	for i := 0; i < 16; i++ {
		id := fmt.Sprintf("url_fail_%02d", i)
		iconURL := fmt.Sprintf("https://auth-fail-%02d.example.test/icon.png?secret=no", i)
		if i < 8 {
			iconURL = fmt.Sprintf("https://slow-timeout-%02d.example.test/icon.png", i)
		}
		b := Bookmark{
			ID:     id,
			Title:  fmt.Sprintf("失败图标 %02d", i),
			URL:    fmt.Sprintf("https://fail-site-%02d.example.test/", i),
			Folder: "ops",
			Icon:   iconURL,
		}
		bookmarks = append(bookmarks, b)
		originalIcons[id] = b.Icon
	}

	// 3) 107 bookmarks without icons:
	//    - 36 on 12 public sites (3 per site with different paths/queries/fragments -> 12 /favicon.ico fetches, 36 successes)
	//    - 25 on distinct public sites -> 25 /favicon.ico fetches, 25 successes
	//    - 26 on intranet/localhost/local/non-standard port -> 26 skipped (ErrBlocked)
	//    - 20 on public sites failing (10 timeout + 10 HTML/401) -> 20 failed
	for i := 0; i < 36; i++ {
		id := fmt.Sprintf("none_shared_%02d", i)
		siteIdx := i % 12
		b := Bookmark{
			ID:     id,
			Title:  fmt.Sprintf("同站无图 %02d", i),
			URL:    fmt.Sprintf("https://portal%02d.example.test/section/%d?q=abc#top", siteIdx, i),
			Folder: "read",
		}
		bookmarks = append(bookmarks, b)
		originalIcons[id] = b.Icon
		expectedSucceededIDs[id] = true
		if i < 3 {
			pins = append(pins, id)
		}
	}
	for i := 0; i < 25; i++ {
		id := fmt.Sprintf("none_dist_%02d", i)
		b := Bookmark{
			ID:     id,
			Title:  fmt.Sprintf("公网无图 %02d", i),
			URL:    fmt.Sprintf("https://site-%02d.example.test/docs/index.html?lang=zh", i),
			Folder: "dev",
		}
		bookmarks = append(bookmarks, b)
		originalIcons[id] = b.Icon
		expectedSucceededIDs[id] = true
	}
	for i := 0; i < 26; i++ {
		id := fmt.Sprintf("none_priv_%02d", i)
		var target string
		switch i % 4 {
		case 0:
			target = fmt.Sprintf("http://192.168.1.%d/login", 20+i)
		case 1:
			target = fmt.Sprintf("http://10.0.0.%d/dashboard", 20+i)
		case 2:
			target = fmt.Sprintf("http://panel%d.local/admin", i)
		default:
			target = fmt.Sprintf("https://customport%d.example.test:8443/app", i)
		}
		b := Bookmark{
			ID:     id,
			Title:  fmt.Sprintf("内网面板 %02d", i),
			URL:    target,
			Folder: "ops",
		}
		bookmarks = append(bookmarks, b)
		originalIcons[id] = b.Icon
	}
	for i := 0; i < 20; i++ {
		id := fmt.Sprintf("none_fail_%02d", i)
		target := fmt.Sprintf("https://html-only-%02d.example.test/home", i)
		if i < 10 {
			target = fmt.Sprintf("https://timeout-site-%02d.example.test/home", i)
		}
		b := Bookmark{
			ID:     id,
			Title:  fmt.Sprintf("无图失败 %02d", i),
			URL:    target,
			Folder: "read",
		}
		bookmarks = append(bookmarks, b)
		originalIcons[id] = b.Icon
	}

	if len(bookmarks) != 426 {
		t.Fatalf("expected 426 synthetic bookmarks, got %d", len(bookmarks))
	}

	cachedPNGByCandidate := sync.Map{}
	makeControlledFetcher := func() *mockIconFetcher {
		return newMockIconFetcher(func(ctx context.Context, candidate string) ([]byte, error) {
			// Verify no page query/path leaked when falling back to /favicon.ico.
			if strings.Contains(candidate, "section/") || strings.Contains(candidate, "docs/index.html") {
				return nil, fmt.Errorf("unexpected page URL fetch: %s", candidate)
			}
			// Tiny delay to exercise real concurrency and host serialization.
			time.Sleep(5 * time.Millisecond)
			switch {
			case strings.Contains(candidate, "redirect-"):
				return nil, fmt.Errorf("redirect denied for %s: %w", candidate, siteicon.ErrBlocked)
			case strings.Contains(candidate, "slow-timeout-") || strings.Contains(candidate, "timeout-site-"):
				return nil, fmt.Errorf("timeout fetching %s: %w", candidate, context.DeadlineExceeded)
			case strings.Contains(candidate, "auth-fail-") || strings.Contains(candidate, "html-only-"):
				return nil, fmt.Errorf("invalid response from %s", candidate)
			default:
				if cached, ok := cachedPNGByCandidate.Load(candidate); ok {
					return cached.([]byte), nil
				}
				var sum int
				for i := 0; i < len(candidate); i++ {
					sum += int(candidate[i])
				}
				data := makeTestPNG(t, uint8(sum%251), uint8((sum*3)%251), uint8((sum*11)%251))
				cachedPNGByCandidate.Store(candidate, data)
				return data, nil
			}
		})
	}

	fetcher1 := makeControlledFetcher()
	app1, client1 := newIconTestEnv(t, store, fetcher1, true)

	// Seed 426 bookmarks via PUT /api/library -> must trigger 0 fetches.
	seedResp := client1.raw(http.MethodPut, "/api/library", mustJSON(t, Snapshot{
		Revision: 0,
		Library:  Library{Folders: folders, Bookmarks: bookmarks, Pins: pins},
	}), client1.origin, client1.csrf, "", client1.cookie, "application/json")
	if seedResp.Code != http.StatusOK {
		t.Fatalf("seed 426 bookmarks returned %d: %s", seedResp.Code, seedResp.Body)
	}
	snapBefore, err := store.Snapshot(t.Context())
	if err != nil {
		t.Fatal(err)
	}

	// Read views (home, folder, search, pagination) + preview -> ZERO fetches!
	_ = client1.mustView("route=home")
	_ = client1.mustView("route=ops&offset=0")
	_ = client1.mustView("route=all&offset=48")
	_ = client1.mustView("route=all&q=内网面板")
	if r404 := client1.ownerGet("/api/icons/url_shared_00"); r404.Code != http.StatusNotFound {
		t.Fatalf("expected 404 for uncached bookmark icon, got %d", r404.Code)
	}
	preview1 := client1.mustPreview()
	if preview1.Candidates != 177 || preview1.Existing != 249 || preview1.Cleared != 0 || preview1.Digest == "" {
		t.Fatalf("unexpected 426 preview: %+v", preview1)
	}
	if fetcher1.totalCalls() != 0 {
		t.Fatalf("reads/seed/preview triggered %d outbound fetches", fetcher1.totalCalls())
	}

	// Confirm batch completion.
	startResp := client1.ownerPost("/api/icon-jobs", map[string]any{"digest": preview1.Digest})
	if startResp.Code != http.StatusOK {
		t.Fatalf("start batch returned %d: %s", startResp.Code, startResp.Body)
	}
	job1 := waitForJobTerminal(t, client1, 15*time.Second)

	const (
		wantTotal     = 177
		wantSucceeded = 105 // 24 + 20 + 36 + 25
		wantSkipped   = 36  // 10 + 26
		wantFailed    = 36  // 16 + 20
	)
	if job1.Status != "completed" || job1.Total != wantTotal || job1.Succeeded != wantSucceeded || job1.Skipped != wantSkipped || job1.Failed != wantFailed {
		t.Fatalf("unexpected 426 batch result: %+v", job1)
	}
	if job1.Succeeded+job1.Skipped+job1.Failed != job1.Total {
		t.Fatalf("sum mismatch: %+v", job1)
	}
	for reason := range job1.Reasons {
		if strings.Contains(reason, "http") || strings.Contains(reason, "example.test") || strings.Contains(reason, "secret") {
			t.Fatalf("reason leaked URL or secret: %q", reason)
		}
	}

	totalFetches, maxGlobal, maxPerHost, counts := fetcher1.stats()
	// Unique network fetches: 6 (shared CDN) + 20 (dist CDN) + 5 (redirect) + 16 (url fail) + 12 (shared favicon) + 25 (dist favicon) + 20 (none fail) = 104
	if totalFetches != 104 {
		t.Fatalf("expected 104 deduplicated network fetches (static blocked never fetched), got %d", totalFetches)
	}
	if maxGlobal > 4 || maxGlobal < 2 {
		t.Fatalf("expected global concurrency in [2,4], got %d", maxGlobal)
	}
	if maxPerHost != 1 {
		t.Fatalf("expected same-host serialization max=1, got %d", maxPerHost)
	}
	if counts["https://cdn0.example.test/assets/shared.png?v=1"] != 1 || counts["https://portal00.example.test/favicon.ico"] != 1 {
		t.Fatalf("deduplication failed: cdn0=%d portal00=%d", counts["https://cdn0.example.test/assets/shared.png?v=1"], counts["https://portal00.example.test/favicon.ico"])
	}

	// Verify revision, all 426 original icon fields, and all 249 embedded icons byte-for-byte!
	snapAfter, err := store.Snapshot(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	if snapAfter.Revision != snapBefore.Revision {
		t.Fatalf("batch modified collection revision: before=%d after=%d", snapBefore.Revision, snapAfter.Revision)
	}
	for _, b := range snapAfter.Library.Bookmarks {
		if b.Icon != originalIcons[b.ID] {
			t.Fatalf("bookmark %s original Icon changed", b.ID)
		}
	}
	for id, wantBytes := range embeddedOriginal {
		resp := client1.ownerGet("/api/icons/" + id)
		if resp.Code != http.StatusOK || !bytes.Equal(resp.Body.Bytes(), wantBytes) {
			t.Fatalf("embedded icon %s altered: status=%d equal=%v", id, resp.Code, bytes.Equal(resp.Body.Bytes(), wantBytes))
		}
	}

	// Verify both HTML exports do not leak /api/icons/ paths.
	for _, format := range []string{"standard", "display"} {
		exp := client1.ownerGet("/api/library/export?format=" + format)
		if exp.Code != http.StatusOK {
			t.Fatalf("export %s returned %d", format, exp.Code)
		}
		if strings.Contains(exp.Body.String(), "/api/icons/") {
			t.Fatalf("export %s leaked private /api/icons/ URL", format)
		}
	}

	// Restart instance & login on a second device (fresh session).
	app1.StopIcons()
	if err := store.Close(); err != nil {
		t.Fatal(err)
	}

	store2 := openTestStore(t, dir)
	fetcher2 := makeControlledFetcher()
	_, client2 := newIconTestEnv(t, store2, fetcher2, true)

	// Zero fetches on restart, current job read, all view pages, and icon reads.
	persistedJob := client2.mustCurrentJob()
	if persistedJob.ID != job1.ID || persistedJob.Status != "completed" || persistedJob.Succeeded != wantSucceeded {
		t.Fatalf("persisted job mismatch after restart: %+v vs %+v", persistedJob, job1)
	}

	seenVersions := map[string]string{}
	for offset := 0; offset < 426; offset += pageSize {
		v := client2.mustView(fmt.Sprintf("route=all&offset=%d", offset))
		for _, b := range v.Bookmarks {
			if b.IconVersion != "" {
				seenVersions[b.ID] = b.IconVersion
			}
		}
	}
	if len(seenVersions) != 249+wantSucceeded {
		t.Fatalf("expected %d bookmarks with iconVersion after restart, got %d", 249+wantSucceeded, len(seenVersions))
	}
	for id := range expectedSucceededIDs {
		ver := seenVersions[id]
		if ver == "" {
			t.Fatalf("succeeded bookmark %s missing iconVersion after restart", id)
		}
		r := client2.ownerGet("/api/icons/" + id + "?v=" + ver)
		if r.Code != http.StatusOK || r.Header().Get("Content-Type") != "image/png" || r.Body.Len() == 0 {
			t.Fatalf("cached icon %s unreadable after restart: status=%d ct=%q len=%d", id, r.Code, r.Header().Get("Content-Type"), r.Body.Len())
		}
	}
	if fetcher2.totalCalls() != 0 {
		t.Fatalf("restart/cross-device reads triggered %d fetches", fetcher2.totalCalls())
	}

	// Second preview and batch MUST ONLY process the 72 remaining items (36 skipped + 36 failed).
	preview2 := client2.mustPreview()
	if preview2.Candidates != 72 || preview2.Existing != 249+wantSucceeded || preview2.Cleared != 0 {
		t.Fatalf("unexpected second preview: %+v", preview2)
	}
	if resp := client2.ownerPost("/api/icon-jobs", map[string]any{"digest": preview2.Digest}); resp.Code != http.StatusOK {
		t.Fatalf("second batch start returned %d: %s", resp.Code, resp.Body)
	}
	job2 := waitForJobTerminal(t, client2, 15*time.Second)
	if job2.Status != "completed" || job2.Total != 72 || job2.Succeeded != 0 || job2.Skipped != 36 || job2.Failed != 36 {
		t.Fatalf("unexpected second batch result: %+v", job2)
	}
	total2, _, _, counts2 := fetcher2.stats()
	// Remaining network calls: 5 redirect + 16 url fail + 20 none fail = 41; zero already-succeeded URLs re-fetched!
	if total2 != 41 {
		t.Fatalf("expected 41 fetches on second run (only non-static remaining items), got %d", total2)
	}
	for u := range counts2 {
		if strings.HasPrefix(u, "https://cdn") || strings.HasPrefix(u, "https://static") || strings.HasPrefix(u, "https://portal") || strings.HasPrefix(u, "https://site-") {
			t.Fatalf("second batch re-fetched already succeeded URL: %s", u)
		}
	}

	t.Logf("426 sample evidence: total=426 embedded=249 candidates=%d run1(succeeded=%d skipped=%d failed=%d reasons=%v uniqueFetches=%d maxGlobal=%d maxPerHost=%d) run2(remaining=%d fetches=%d)",
		preview1.Candidates, job1.Succeeded, job1.Skipped, job1.Failed, job1.Reasons, totalFetches, maxGlobal, maxPerHost, preview2.Candidates, total2)
}

// TestIconConcurrencyAndZeroOutboundOnRead verifies Task 5.2 on the server side:
//  1. Zero outbound fetches across home, folders, search, pagination, missing local icons, and view refresh.
//  2. Concurrent batch completion alongside live edits, deletes, clears, uploads, URL edits, and reorders
//     causes zero spurious revision conflicts and zero stale overwrites.
func TestIconConcurrencyAndZeroOutboundOnRead(t *testing.T) {
	store := openTestStore(t, t.TempDir())
	batchPNG := makeTestPNG(t, 33, 144, 211)
	newURLPNG := makeTestPNG(t, 77, 200, 55)
	uploadedPNG := makeTestPNG(t, 211, 44, 88)
	embeddedData := makeTestDataPNG(t, 50, 60, 70)

	bookmarks := []Bookmark{
		{ID: "stay1", Title: "Stay 1", URL: "https://stay1.example.test/"},
		{ID: "stay2", Title: "Stay 2", URL: "https://stay2.example.test/"},
		{ID: "edit_title", Title: "Before Title", URL: "https://edittitle.example.test/", Note: "needle"},
		{ID: "clear_mid", Title: "Clear Mid", URL: "https://clearmid.example.test/"},
		{ID: "upload_mid", Title: "Upload Mid", URL: "https://uploadmid.example.test/"},
		{ID: "url_mid", Title: "URL Mid", URL: "https://urlmid-old.example.test/"},
		{ID: "del_mid", Title: "Delete Mid", URL: "https://delmid.example.test/"},
		{ID: "emb_pin", Title: "Embedded Pin", URL: "https://embpin.example.test/", Icon: embeddedData},
	}
	if _, err := store.Replace(t.Context(), Snapshot{Library: Library{
		Bookmarks: bookmarks,
		Pins:      []string{"stay1", "emb_pin"},
	}}); err != nil {
		t.Fatal(err)
	}

	var fetchCalls atomic.Int32
	midEntered := make(chan string, 16)
	releaseMid := make(chan struct{})
	fetcher := newMockIconFetcher(func(ctx context.Context, candidate string) ([]byte, error) {
		fetchCalls.Add(1)
		if strings.Contains(candidate, "urlmid-new.") {
			return newURLPNG, nil
		}
		if strings.Contains(candidate, "clearmid.") ||
			strings.Contains(candidate, "uploadmid.") ||
			strings.Contains(candidate, "urlmid-old.") ||
			strings.Contains(candidate, "delmid.") {
			midEntered <- candidate
			select {
			case <-releaseMid:
			case <-ctx.Done():
				return nil, ctx.Err()
			}
		}
		return batchPNG, nil
	})

	_, client := newIconTestEnv(t, store, fetcher, true)

	// 1. Read-only / view / missing-icon endpoints must trigger 0 outbound fetches.
	for _, path := range []string{
		"/api/view?route=home",
		"/api/view?route=all&offset=0",
		"/api/view?route=inbox&offset=0",
		"/api/view?route=all&q=needle",
		"/api/icons/stay1",
		"/api/icons/nonexistent",
		"/api/icons/emb_pin",
		"/api/icon-jobs/preview",
		"/api/icon-jobs/current",
	} {
		resp := client.ownerGet(path)
		if strings.HasPrefix(path, "/api/icons/stay1") || strings.HasPrefix(path, "/api/icons/nonexistent") {
			if resp.Code != http.StatusNotFound {
				t.Fatalf("GET %s: got %d, want 404", path, resp.Code)
			}
		} else if resp.Code != http.StatusOK {
			t.Fatalf("GET %s: got %d: %s", path, resp.Code, resp.Body)
		}
	}
	if fetchCalls.Load() != 0 {
		t.Fatalf("read/view/404 paths triggered %d outbound fetches", fetchCalls.Load())
	}

	// 2. Start batch completion while performing concurrent edits, reorder, clear, upload, URL change, and delete.
	preview := client.mustPreview()
	if preview.Candidates != 7 || preview.Existing != 1 {
		t.Fatalf("unexpected preview: %+v", preview)
	}
	if resp := client.ownerPost("/api/icon-jobs", map[string]any{"digest": preview.Digest}); resp.Code != http.StatusOK {
		t.Fatalf("start batch returned %d: %s", resp.Code, resp.Body)
	}

	// Wait until at least one of the gated mid-flight fetches has started (and stay1/stay2 may already have written!).
	select {
	case <-midEntered:
	case <-time.After(3 * time.Second):
		t.Fatal("timed out waiting for gated batch fetch to enter")
	}

	// Starting from pre-batch revision=1, perform sequential mutations — none may hit a spurious 409 from background caching!
	rev := int64(1)
	mustCommand := func(payload map[string]any) {
		t.Helper()
		payload["revision"] = rev
		resp := client.ownerPost("/api/command", payload)
		if resp.Code != http.StatusOK {
			t.Fatalf("concurrent command %v returned %d: %s", payload["kind"], resp.Code, resp.Body)
		}
		var out map[string]int64
		if err := json.Unmarshal(resp.Body.Bytes(), &out); err != nil {
			t.Fatal(err)
		}
		rev = out["revision"]
	}

	// Edit title only (keepIcon) -> must not lose cache or trigger conflict.
	mustCommand(map[string]any{
		"kind":       "edit-bookmark",
		"iconAction": "keep",
		"item":       map[string]any{"id": "edit_title", "title": "After Title", "url": "https://edittitle.example.test/", "note": "needle"},
	})
	// Reorder pins and bookmarks -> must succeed cleanly.
	mustCommand(map[string]any{"kind": "order-pin", "id": "emb_pin", "anchor": "stay1", "position": "before"})
	mustCommand(map[string]any{"kind": "order-bookmark", "id": "stay2", "anchor": "stay1", "position": "before"})
	// Clear clear_mid mid-fetch -> stale batch result MUST NOT restore cache.
	mustCommand(map[string]any{
		"kind":       "edit-bookmark",
		"iconAction": "clear",
		"item":       map[string]any{"id": "clear_mid", "title": "Clear Mid", "url": "https://clearmid.example.test/"},
	})
	// Upload custom icon to upload_mid mid-fetch -> stale batch result MUST NOT overwrite it.
	mustCommand(map[string]any{
		"kind":       "edit-bookmark",
		"iconAction": "upload",
		"item": map[string]any{
			"id":    "upload_mid",
			"title": "Upload Mid",
			"url":   "https://uploadmid.example.test/",
			"icon":  "data:image/png;base64," + base64.StdEncoding.EncodeToString(uploadedPNG),
		},
	})
	// Change URL of url_mid mid-fetch -> old generation batch result MUST NOT write,
	// while the new URL triggers background queue fetch returning newURLPNG.
	mustCommand(map[string]any{
		"kind":       "edit-bookmark",
		"iconAction": "keep",
		"item":       map[string]any{"id": "url_mid", "title": "URL Mid", "url": "https://urlmid-new.example.test/"},
	})
	// Delete del_mid mid-fetch -> must NOT write cache and /api/icons/del_mid must return 404.
	mustCommand(map[string]any{"kind": "delete", "ids": []string{"del_mid"}})

	// Release gated fetches and wait for batch to finish.
	close(releaseMid)
	job := waitForJobTerminal(t, client, 5*time.Second)
	if job.Status != "completed" || job.Total != 7 || job.Succeeded+job.Skipped+job.Failed != 7 {
		t.Fatalf("unexpected concurrent batch job result: %+v", job)
	}
	if job.Skipped < 4 || job.Reasons[reasonChanged] < 4 {
		t.Fatalf("expected at least 4 state-changed skips (clear/upload/url/delete), got %+v", job)
	}

	// Verify invariants on every bookmark after batch completes.
	if r := client.ownerGet("/api/icons/clear_mid"); r.Code != http.StatusNotFound {
		t.Fatalf("cleared bookmark was overwritten by stale batch fetch: status=%d", r.Code)
	}
	if r := client.ownerGet("/api/icons/del_mid"); r.Code != http.StatusNotFound {
		t.Fatalf("deleted bookmark leaked icon after batch fetch: status=%d", r.Code)
	}
	if r := client.ownerGet("/api/icons/upload_mid"); r.Code != http.StatusOK || r.Header().Get("Content-Type") != "image/png" {
		t.Fatalf("uploaded bookmark icon missing: status=%d", r.Code)
	} else if bytes.Equal(r.Body.Bytes(), batchPNG) {
		t.Fatal("uploaded bookmark icon was overwritten by stale batch PNG")
	}
	// url_mid must eventually have newURLPNG (never the stale batchPNG from urlmid-old).
	waitForCondition(t, 2*time.Second, "url_mid refreshed with newURLPNG", func() bool {
		r := client.ownerGet("/api/icons/url_mid")
		return r.Code == http.StatusOK && bytes.Equal(r.Body.Bytes(), newURLPNG)
	})
	for _, id := range []string{"stay1", "stay2", "edit_title"} {
		if r := client.ownerGet("/api/icons/" + id); r.Code != http.StatusOK || !bytes.Equal(r.Body.Bytes(), batchPNG) {
			t.Fatalf("expected cached batch icon for %s, got status=%d", id, r.Code)
		}
	}
}

func mustJSON(t *testing.T, v any) string {
	t.Helper()
	b, err := json.Marshal(v)
	if err != nil {
		t.Fatal(err)
	}
	return string(b)
}
