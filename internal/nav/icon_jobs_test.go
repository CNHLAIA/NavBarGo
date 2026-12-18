package nav

import (
	"bytes"
	"context"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"image"
	"image/color"
	"image/png"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"testing/fstest"
	"time"

	"navbargo/internal/siteicon"
)

func makeTestPNG(t *testing.T, r, g, b uint8) []byte {
	t.Helper()
	img := image.NewRGBA(image.Rect(0, 0, 4, 4))
	c := color.RGBA{R: r, G: g, B: b, A: 255}
	for y := 0; y < 4; y++ {
		for x := 0; x < 4; x++ {
			img.SetRGBA(x, y, c)
		}
	}
	var buf bytes.Buffer
	if err := png.Encode(&buf, img); err != nil {
		t.Fatal(err)
	}
	return buf.Bytes()
}

func makeTestDataPNG(t *testing.T, r, g, b uint8) string {
	t.Helper()
	return "data:image/png;base64," + base64.StdEncoding.EncodeToString(makeTestPNG(t, r, g, b))
}

type mockIconFetcher struct {
	candidateFn func(bookmarkURL, iconURL string) (string, error)
	fetchFn     func(ctx context.Context, candidate string) ([]byte, error)

	mu            sync.Mutex
	calls         []string
	activeGlobal  int
	maxGlobal     int
	activeByHost  map[string]int
	maxByHost     map[string]int
	fetchCountMap map[string]int
}

func newMockIconFetcher(fetchFn func(ctx context.Context, candidate string) ([]byte, error)) *mockIconFetcher {
	return &mockIconFetcher{
		fetchFn:       fetchFn,
		activeByHost:  map[string]int{},
		maxByHost:     map[string]int{},
		fetchCountMap: map[string]int{},
	}
}

func (m *mockIconFetcher) Candidate(bookmarkURL, iconURL string) (string, error) {
	if m.candidateFn != nil {
		return m.candidateFn(bookmarkURL, iconURL)
	}
	return siteicon.Candidate(bookmarkURL, iconURL)
}

func (m *mockIconFetcher) Fetch(ctx context.Context, candidate string) ([]byte, error) {
	host := candidateHost(candidate)
	m.mu.Lock()
	m.calls = append(m.calls, candidate)
	m.fetchCountMap[candidate]++
	m.activeGlobal++
	if m.activeGlobal > m.maxGlobal {
		m.maxGlobal = m.activeGlobal
	}
	m.activeByHost[host]++
	if m.activeByHost[host] > m.maxByHost[host] {
		m.maxByHost[host] = m.activeByHost[host]
	}
	m.mu.Unlock()

	defer func() {
		m.mu.Lock()
		m.activeGlobal--
		m.activeByHost[host]--
		m.mu.Unlock()
	}()

	if m.fetchFn != nil {
		return m.fetchFn(ctx, candidate)
	}
	return nil, errors.New("unexpected fetch")
}

func (m *mockIconFetcher) totalCalls() int {
	m.mu.Lock()
	defer m.mu.Unlock()
	return len(m.calls)
}

func (m *mockIconFetcher) stats() (total, maxGlobal int, maxPerHost int, counts map[string]int) {
	m.mu.Lock()
	defer m.mu.Unlock()
	counts = make(map[string]int, len(m.fetchCountMap))
	for k, v := range m.fetchCountMap {
		counts[k] = v
	}
	for _, v := range m.maxByHost {
		if v > maxPerHost {
			maxPerHost = v
		}
	}
	return len(m.calls), m.maxGlobal, maxPerHost, counts
}

type iconTestClient struct {
	t      *testing.T
	origin string
	app    *App
	cookie *http.Cookie
	csrf   string
	bearer string
}

func newIconTestEnv(t *testing.T, store *Store, fetcher iconFetcher, start bool) (*App, *iconTestClient) {
	t.Helper()
	const origin = "https://nav.example.test"
	app, err := newAppWithFetcher(store, fstest.MapFS{"index.html": {Data: []byte("收藏主页")}}, origin, "", fetcher)
	if err != nil {
		t.Fatal(err)
	}
	if start {
		if err := app.StartIcons(t.Context()); err != nil {
			t.Fatal(err)
		}
		t.Cleanup(app.StopIcons)
	}
	client := loginIconTestClient(t, app, store, origin)
	return app, client
}

func loginIconTestClient(t *testing.T, app *App, store *Store, origin string) *iconTestClient {
	t.Helper()
	ctx := t.Context()
	// Ensure owner exists (only set if no owner yet so reopening store keeps existing owner).
	var existing int
	if err := store.db.QueryRowContext(ctx, "SELECT count(*) FROM owner").Scan(&existing); err != nil {
		t.Fatal(err)
	}
	if existing == 0 {
		if err := store.SetOwner(ctx, "owner", "a-long-test-password"); err != nil {
			t.Fatal(err)
		}
	}
	c := &iconTestClient{t: t, origin: origin, app: app}
	form := url.Values{"name": {"owner"}, "password": {"a-long-test-password"}}
	resp := c.raw(http.MethodPost, "/login", form.Encode(), origin, "", "", nil, "application/x-www-form-urlencoded")
	if resp.Code != http.StatusSeeOther {
		t.Fatalf("login returned %d: %s", resp.Code, resp.Body)
	}
	c.cookie = resp.Result().Cookies()[0]
	sessResp := c.ownerGet("/api/session")
	if sessResp.Code != http.StatusOK {
		t.Fatalf("session returned %d: %s", sessResp.Code, sessResp.Body)
	}
	var sess map[string]string
	if err := json.Unmarshal(sessResp.Body.Bytes(), &sess); err != nil {
		t.Fatal(err)
	}
	c.csrf = sess["csrf"]
	_, token, err := store.issueExtensionKey(ctx, "test-ext")
	if err != nil {
		t.Fatal(err)
	}
	c.bearer = "Bearer " + token
	return c
}

func (c *iconTestClient) raw(method, path, body, originHeader, csrf, bearer string, cookie *http.Cookie, contentType string) *httptest.ResponseRecorder {
	c.t.Helper()
	req := httptest.NewRequest(method, c.origin+path, strings.NewReader(body)).WithContext(c.t.Context())
	if originHeader != "" {
		req.Header.Set("Origin", originHeader)
	}
	if csrf != "" {
		req.Header.Set("X-CSRF-Token", csrf)
	}
	if bearer != "" {
		req.Header.Set("Authorization", bearer)
	}
	if contentType != "" {
		req.Header.Set("Content-Type", contentType)
	}
	if cookie != nil {
		req.AddCookie(cookie)
	}
	rec := httptest.NewRecorder()
	c.app.ServeHTTP(rec, req)
	return rec
}

func (c *iconTestClient) ownerGet(path string) *httptest.ResponseRecorder {
	return c.raw(http.MethodGet, path, "", c.origin, "", "", c.cookie, "")
}

func (c *iconTestClient) ownerPost(path string, payload any) *httptest.ResponseRecorder {
	body, err := json.Marshal(payload)
	if err != nil {
		c.t.Fatal(err)
	}
	return c.raw(http.MethodPost, path, string(body), c.origin, c.csrf, "", c.cookie, "application/json")
}

func (c *iconTestClient) extPost(path string, payload any) *httptest.ResponseRecorder {
	body, err := json.Marshal(payload)
	if err != nil {
		c.t.Fatal(err)
	}
	return c.raw(http.MethodPost, path, string(body), "", "", c.bearer, nil, "application/json")
}

type viewBookmarkJSON struct {
	ID          string `json:"id"`
	Title       string `json:"title"`
	URL         string `json:"url"`
	Folder      string `json:"folder"`
	Note        string `json:"note"`
	Icon        string `json:"icon"`
	IconVersion string `json:"iconVersion"`
}

type viewJSON struct {
	Revision      int64              `json:"revision"`
	Bookmarks     []viewBookmarkJSON `json:"bookmarks"`
	BookmarkCount int                `json:"bookmarkCount"`
	Total         int                `json:"total"`
}

func (c *iconTestClient) mustView(query string) viewJSON {
	c.t.Helper()
	resp := c.ownerGet("/api/view?" + query)
	if resp.Code != http.StatusOK {
		c.t.Fatalf("GET /api/view?%s returned %d: %s", query, resp.Code, resp.Body)
	}
	var out viewJSON
	if err := json.Unmarshal(resp.Body.Bytes(), &out); err != nil {
		c.t.Fatal(err)
	}
	return out
}

func (c *iconTestClient) mustPreview() iconPreview {
	c.t.Helper()
	resp := c.ownerGet("/api/icon-jobs/preview")
	if resp.Code != http.StatusOK {
		c.t.Fatalf("preview returned %d: %s", resp.Code, resp.Body)
	}
	var p iconPreview
	if err := json.Unmarshal(resp.Body.Bytes(), &p); err != nil {
		c.t.Fatal(err)
	}
	return p
}

func (c *iconTestClient) mustCurrentJob() iconJob {
	c.t.Helper()
	resp := c.ownerGet("/api/icon-jobs/current")
	if resp.Code != http.StatusOK {
		c.t.Fatalf("current job returned %d: %s", resp.Code, resp.Body)
	}
	var j iconJob
	if err := json.Unmarshal(resp.Body.Bytes(), &j); err != nil {
		c.t.Fatal(err)
	}
	return j
}

func waitForCondition(t *testing.T, timeout time.Duration, desc string, cond func() bool) {
	t.Helper()
	deadline := time.Now().Add(timeout)
	for time.Now().Before(deadline) {
		if cond() {
			return
		}
		time.Sleep(10 * time.Millisecond)
	}
	t.Fatalf("timed out waiting for %s", desc)
}

func waitForJobTerminal(t *testing.T, c *iconTestClient, timeout time.Duration) iconJob {
	t.Helper()
	var job iconJob
	waitForCondition(t, timeout, "icon batch job to finish", func() bool {
		job = c.mustCurrentJob()
		return job.Status != "running"
	})
	return job
}

func TestIconQueueAsyncNonBlockingAndOverflow(t *testing.T) {
	store := openTestStore(t, t.TempDir())
	iconPNG := makeTestPNG(t, 12, 120, 220)
	started := make(chan string, 16)
	release := make(chan struct{})

	fetcher := newMockIconFetcher(func(ctx context.Context, candidate string) ([]byte, error) {
		started <- candidate
		select {
		case <-release:
			return iconPNG, nil
		case <-ctx.Done():
			return nil, ctx.Err()
		}
	})

	app, err := newAppWithFetcher(store, fstest.MapFS{"index.html": {Data: []byte("home")}}, "https://nav.example.test", "", fetcher)
	if err != nil {
		t.Fatal(err)
	}
	// Small queue & single worker to deterministically exercise queue-full drop behavior.
	app.icons.concurrency = 1
	app.icons.queueSize = 1
	if err := app.StartIcons(t.Context()); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(app.StopIcons)
	client := loginIconTestClient(t, app, store, "https://nav.example.test")

	// 1. Create bookmark via Web command while fetch blocks -> must return immediately.
	resp := client.ownerPost("/api/command", map[string]any{
		"revision": 0,
		"kind":     "create-bookmark",
		"item": map[string]any{
			"id":    "web1",
			"title": "Web One",
			"url":   "https://one.example.test/path?q=1#frag",
			"icon":  "https://cdn.example.test/one.png",
		},
	})
	if resp.Code != http.StatusOK {
		t.Fatalf("web create returned %d: %s", resp.Code, resp.Body)
	}
	select {
	case got := <-started:
		if got != "https://cdn.example.test/one.png" {
			t.Fatalf("unexpected first candidate: %s", got)
		}
	case <-time.After(2 * time.Second):
		t.Fatal("expected worker to start fetching web1")
	}

	// 2. While worker is blocked on web1, DB remains readable and writable!
	v := client.mustView("route=all")
	if v.Total != 1 || v.Revision != 1 {
		t.Fatalf("unexpected view during blocked fetch: %+v", v)
	}
	editResp := client.ownerPost("/api/command", map[string]any{
		"revision": 1,
		"kind":     "edit-bookmark",
		"keepIcon": true,
		"item": map[string]any{
			"id":    "web1",
			"title": "Web One Edited",
			"url":   "https://one.example.test/path?q=1#frag",
		},
	})
	if editResp.Code != http.StatusOK {
		t.Fatalf("edit while fetch blocked returned %d: %s", editResp.Code, editResp.Body)
	}

	// 3. Extension bookmark enters queue (fills queueSize=1); another extension bookmark overflows queue but STILL succeeds!
	ext1 := client.extPost("/api/extension/bookmarks", map[string]any{
		"url":   "https://two.example.test/page?secret=1",
		"title": "Ext Two",
	})
	if ext1.Code != http.StatusCreated {
		t.Fatalf("ext1 returned %d: %s", ext1.Code, ext1.Body)
	}
	ext2 := client.extPost("/api/extension/bookmarks", map[string]any{
		"url":   "https://three.example.test/page",
		"title": "Ext Three Overflow",
	})
	if ext2.Code != http.StatusCreated {
		t.Fatalf("ext2 (overflow) returned %d: %s", ext2.Code, ext2.Body)
	}

	// 4. Duplicate extension bookmark, invalid command, stale revision, and import MUST NOT trigger fetches.
	dupResp := client.extPost("/api/extension/bookmarks", map[string]any{
		"url": "https://three.example.test/page",
	})
	if dupResp.Code != http.StatusUnprocessableEntity {
		t.Fatalf("expected 422 on duplicate extension bookmark, got %d", dupResp.Code)
	}
	staleResp := client.ownerPost("/api/command", map[string]any{
		"revision": 0,
		"kind":     "create-bookmark",
		"item": map[string]any{
			"id":  "stale1",
			"url": "https://stale.example.test/",
		},
	})
	if staleResp.Code != http.StatusConflict {
		t.Fatalf("expected 409 on stale create, got %d", staleResp.Code)
	}
	snapBeforeImport, err := store.Snapshot(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	impResp := client.ownerPost("/api/import", map[string]any{
		"revision": snapBeforeImport.Revision,
		"bookmarks": []map[string]any{
			{"id": "imp1", "title": "Imported", "url": "https://imported.example.test/"},
		},
	})
	if impResp.Code != http.StatusOK {
		t.Fatalf("import returned %d: %s", impResp.Code, impResp.Body)
	}

	// Release blocked fetches; web1 and ext1 complete, while ext2 (overflow) and imp1 (imported) were NOT fetched.
	close(release)
	waitForCondition(t, 2*time.Second, "web1 and ext1 cached", func() bool {
		view := client.mustView("route=all")
		cached := 0
		for _, b := range view.Bookmarks {
			if b.IconVersion != "" {
				cached++
			}
		}
		return cached == 2
	})
	// Give workers a brief moment to settle and confirm no extra fetches occurred.
	time.Sleep(50 * time.Millisecond)
	if calls := fetcher.totalCalls(); calls != 2 {
		t.Fatalf("expected exactly 2 fetches (web1 + ext1), got %d", calls)
	}

	// Verify overflow bookmark + imported bookmark are still persisted and appear in preview as candidates.
	preview := client.mustPreview()
	if preview.Candidates != 2 || preview.Existing != 2 || preview.Cleared != 0 {
		t.Fatalf("unexpected preview after queue overflow + import: %+v", preview)
	}

	// Verify revision did not bump due to background caching, and original remote icon URL is preserved.
	snapAfter, err := store.Snapshot(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	if snapAfter.Revision != snapBeforeImport.Revision+1 {
		t.Fatalf("background cache unexpectedly changed revision: got %d, want %d", snapAfter.Revision, snapBeforeImport.Revision+1)
	}
	var foundWeb1 bool
	for _, b := range snapAfter.Library.Bookmarks {
		if b.ID == "web1" {
			foundWeb1 = true
			if b.Icon != "https://cdn.example.test/one.png" {
				t.Fatalf("original icon URL lost: %q", b.Icon)
			}
		}
	}
	if !foundWeb1 {
		t.Fatal("web1 missing")
	}

	// Verify cached icon is served via /api/icons/{id}?v={iconVersion}.
	viewAfter := client.mustView("route=all")
	for _, b := range viewAfter.Bookmarks {
		if b.ID == "web1" {
			if b.IconVersion == "" {
				t.Fatal("web1 missing iconVersion")
			}
			iconResp := client.ownerGet("/api/icons/web1?v=" + b.IconVersion)
			if iconResp.Code != http.StatusOK || !bytes.Equal(iconResp.Body.Bytes(), iconPNG) {
				t.Fatalf("cached icon mismatch: status=%d len=%d", iconResp.Code, iconResp.Body.Len())
			}
		}
	}
}

func TestLegacyHandlerNoBackgroundFetch(t *testing.T) {
	store := openTestStore(t, t.TempDir())
	var fetchCalls atomic.Int32
	fetcher := newMockIconFetcher(func(ctx context.Context, candidate string) ([]byte, error) {
		fetchCalls.Add(1)
		return makeTestPNG(t, 1, 2, 3), nil
	})
	// start=false simulates nav.Handler(...) usage where StartIcons is not called.
	_, client := newIconTestEnv(t, store, fetcher, false)

	if resp := client.extPost("/api/extension/bookmarks", map[string]any{
		"url": "https://legacy.example.test/",
	}); resp.Code != http.StatusCreated {
		t.Fatalf("ext create returned %d: %s", resp.Code, resp.Body)
	}
	if resp := client.ownerPost("/api/command", map[string]any{
		"revision": 1,
		"kind":     "create-bookmark",
		"item":     map[string]any{"id": "b1", "url": "https://legacy2.example.test/"},
	}); resp.Code != http.StatusOK {
		t.Fatalf("web create returned %d: %s", resp.Code, resp.Body)
	}
	time.Sleep(50 * time.Millisecond)
	if fetchCalls.Load() != 0 {
		t.Fatalf("expected 0 fetches when service is not started, got %d", fetchCalls.Load())
	}

	// Preview and current still work read-only, while starting a batch returns 503.
	preview := client.mustPreview()
	if preview.Candidates != 2 {
		t.Fatalf("expected 2 candidates, got %+v", preview)
	}
	if job := client.mustCurrentJob(); job.Status != "idle" {
		t.Fatalf("expected idle job, got %+v", job)
	}
	if resp := client.ownerPost("/api/icon-jobs", map[string]any{"digest": preview.Digest}); resp.Code != http.StatusServiceUnavailable {
		t.Fatalf("expected 503 when icon service not started, got %d: %s", resp.Code, resp.Body)
	}
	if fetchCalls.Load() != 0 {
		t.Fatalf("expected 0 fetches total, got %d", fetchCalls.Load())
	}
}

func TestIconQueueShutdownCancelsInFlightAndWaits(t *testing.T) {
	store := openTestStore(t, t.TempDir())
	inFetch := make(chan struct{}, 1)
	canceled := make(chan struct{}, 1)

	fetcher := newMockIconFetcher(func(ctx context.Context, candidate string) ([]byte, error) {
		select {
		case inFetch <- struct{}{}:
		default:
		}
		<-ctx.Done()
		select {
		case canceled <- struct{}{}:
		default:
		}
		return nil, ctx.Err()
	})

	app, client := newIconTestEnv(t, store, fetcher, true)
	if resp := client.extPost("/api/extension/bookmarks", map[string]any{
		"url": "https://slow.example.test/",
	}); resp.Code != http.StatusCreated {
		t.Fatalf("ext create returned %d: %s", resp.Code, resp.Body)
	}
	select {
	case <-inFetch:
	case <-time.After(2 * time.Second):
		t.Fatal("worker did not enter Fetch")
	}

	done := make(chan struct{})
	go func() {
		app.StopIcons()
		close(done)
	}()
	select {
	case <-canceled:
	case <-time.After(2 * time.Second):
		t.Fatal("StopIcons did not cancel in-flight Fetch")
	}
	select {
	case <-done:
	case <-time.After(2 * time.Second):
		t.Fatal("StopIcons did not return promptly")
	}
}

func TestIconBatchLifecycleDedupConcurrencyAndErrors(t *testing.T) {
	store := openTestStore(t, t.TempDir())
	goodPNG := makeTestPNG(t, 40, 180, 90)
	embedded := makeTestDataPNG(t, 200, 30, 30)

	// Seed diverse bookmarks via store.Replace (zero fetches during seed).
	bookmarks := []Bookmark{
		{ID: "emb1", Title: "Embedded", URL: "https://emb.example.test/", Icon: embedded},
		// Shared canonical CDN URL (3 bookmarks -> 1 fetch).
		{ID: "shared1", Title: "Shared 1", URL: "https://s1.example.test/", Icon: "https://shared-cdn.example.test/logo.png"},
		{ID: "shared2", Title: "Shared 2", URL: "https://s2.example.test/", Icon: "https://shared-cdn.example.test/logo.png"},
		{ID: "shared3", Title: "Shared 3", URL: "https://s3.example.test/", Icon: "https://shared-cdn.example.test/logo.png"},
		// Same host, different paths (3 distinct URLs on samehost -> MUST run serially!).
		{ID: "same1", Title: "Same 1", URL: "https://a.example.test/", Icon: "https://samehost.example.test/1.png"},
		{ID: "same2", Title: "Same 2", URL: "https://b.example.test/", Icon: "https://samehost.example.test/2.png"},
		{ID: "same3", Title: "Same 3", URL: "https://c.example.test/", Icon: "https://samehost.example.test/3.png"},
		// 6 distinct hosts to verify global concurrency up to 4 and never > 4.
		{ID: "h1", Title: "H1", URL: "https://h1.example.test/"},
		{ID: "h2", Title: "H2", URL: "https://h2.example.test/"},
		{ID: "h3", Title: "H3", URL: "https://h3.example.test/"},
		{ID: "h4", Title: "H4", URL: "https://h4.example.test/"},
		{ID: "h5", Title: "H5", URL: "https://h5.example.test/"},
		{ID: "h6", Title: "H6", URL: "https://h6.example.test/"},
		// Policy blocked statically (private IP) -> skipped.
		{ID: "priv1", Title: "Private", URL: "http://192.168.1.10/admin"},
		// Policy blocked on Fetch (redirect) -> skipped.
		{ID: "redir1", Title: "Redirect", URL: "https://redir.example.test/secret?token=abc"},
		// Failure: timeout -> failed.
		{ID: "to1", Title: "Timeout", URL: "https://timeout.example.test/page?pw=123"},
		// Failure: 401/HTML/corrupt -> failed.
		{ID: "fail1", Title: "Fail", URL: "https://fail.example.test/panel"},
	}
	if _, err := store.Replace(t.Context(), Snapshot{Library: Library{Bookmarks: bookmarks}}); err != nil {
		t.Fatal(err)
	}

	gate := make(chan struct{})
	var firstEntered sync.Once
	entered := make(chan struct{})
	fetcher := newMockIconFetcher(func(ctx context.Context, candidate string) ([]byte, error) {
		firstEntered.Do(func() { close(entered) })
		select {
		case <-gate:
		case <-ctx.Done():
			return nil, ctx.Err()
		}
		time.Sleep(25 * time.Millisecond)
		switch {
		case strings.Contains(candidate, "redir.example.test"):
			return nil, fmt.Errorf("blocked redirect to %s: %w", candidate, siteicon.ErrBlocked)
		case strings.Contains(candidate, "timeout.example.test"):
			return nil, fmt.Errorf("request %s timed out: %w", candidate, context.DeadlineExceeded)
		case strings.Contains(candidate, "fail.example.test"):
			return nil, fmt.Errorf("status 401 from %s", candidate)
		default:
			return goodPNG, nil
		}
	})

	_, client := newIconTestEnv(t, store, fetcher, true)

	// Initial current job is idle.
	if job := client.mustCurrentJob(); job.Status != "idle" {
		t.Fatalf("expected idle job initially, got %+v", job)
	}

	// Preview must not fetch anything.
	preview := client.mustPreview()
	if preview.Candidates != 16 || preview.Existing != 1 || preview.Cleared != 0 || preview.Digest == "" {
		t.Fatalf("unexpected preview: %+v", preview)
	}
	if fetcher.totalCalls() != 0 {
		t.Fatalf("preview triggered %d fetches", fetcher.totalCalls())
	}

	// Wrong digest -> 409 Conflict.
	if resp := client.ownerPost("/api/icon-jobs", map[string]any{"digest": "stale-digest"}); resp.Code != http.StatusConflict {
		t.Fatalf("expected 409 for stale digest, got %d: %s", resp.Code, resp.Body)
	}

	// Start batch with valid digest.
	startResp := client.ownerPost("/api/icon-jobs", map[string]any{"digest": preview.Digest})
	if startResp.Code != http.StatusOK {
		t.Fatalf("start batch returned %d: %s", startResp.Code, startResp.Body)
	}
	var firstJob iconJob
	if err := json.Unmarshal(startResp.Body.Bytes(), &firstJob); err != nil {
		t.Fatal(err)
	}
	if firstJob.ID == "" || firstJob.Status != "running" || firstJob.Total != 16 {
		t.Fatalf("unexpected started job: %+v", firstJob)
	}

	<-entered

	// Duplicate submit while running MUST return the SAME running job and not launch a second scan.
	dupStart := client.ownerPost("/api/icon-jobs", map[string]any{"digest": preview.Digest})
	if dupStart.Code != http.StatusOK {
		t.Fatalf("duplicate start returned %d: %s", dupStart.Code, dupStart.Body)
	}
	var dupJob iconJob
	if err := json.Unmarshal(dupStart.Body.Bytes(), &dupJob); err != nil {
		t.Fatal(err)
	}
	if dupJob.ID != firstJob.ID || dupJob.Status != "running" {
		t.Fatalf("duplicate start returned different job: %+v vs %+v", dupJob, firstJob)
	}

	close(gate)
	finalJob := waitForJobTerminal(t, client, 5*time.Second)

	// Verify exact totals: 12 succeeded, 2 skipped (priv1 + redir1), 2 failed (to1 + fail1).
	if finalJob.Status != "completed" || finalJob.Total != 16 {
		t.Fatalf("unexpected final job: %+v", finalJob)
	}
	if finalJob.Succeeded != 12 || finalJob.Skipped != 2 || finalJob.Failed != 2 {
		t.Fatalf("unexpected counts: %+v", finalJob)
	}
	if finalJob.Succeeded+finalJob.Skipped+finalJob.Failed != finalJob.Total {
		t.Fatalf("counts do not sum to total: %+v", finalJob)
	}

	// Verify reasons are sanitized Chinese phrases with zero URLs/secrets.
	for reason := range finalJob.Reasons {
		if strings.Contains(reason, "http") || strings.Contains(reason, "example.test") || strings.Contains(reason, "token") || strings.Contains(reason, "pw=") {
			t.Fatalf("unsanitized reason leaked URL/secret: %q", reason)
		}
	}
	if finalJob.Reasons[reasonBlocked] != 2 || finalJob.Reasons[reasonTimeout] != 1 || finalJob.Reasons[reasonFetchFailed] != 1 {
		t.Fatalf("unexpected reasons map: %+v", finalJob.Reasons)
	}

	// Verify deduplication and concurrency bounds.
	_, maxGlobal, maxPerHost, counts := fetcher.stats()
	if counts["https://shared-cdn.example.test/logo.png"] != 1 {
		t.Fatalf("expected shared URL fetched once, got %d", counts["https://shared-cdn.example.test/logo.png"])
	}
	if maxGlobal > 4 || maxGlobal < 2 {
		t.Fatalf("expected global concurrency in [2, 4], got %d", maxGlobal)
	}
	if maxPerHost != 1 {
		t.Fatalf("expected same-host serialization (max 1), got %d", maxPerHost)
	}

	// Second preview only sees the 4 remaining unfilled candidates (2 skipped + 2 failed).
	preview2 := client.mustPreview()
	if preview2.Candidates != 4 || preview2.Existing != 13 || preview2.Cleared != 0 {
		t.Fatalf("unexpected second preview: %+v", preview2)
	}
}

func TestIconBatchShutdownInterruptAndRestart(t *testing.T) {
	dir := t.TempDir()
	store := openTestStore(t, dir)
	goodPNG := makeTestPNG(t, 15, 95, 195)

	var bookmarks []Bookmark
	for i := 0; i < 6; i++ {
		bookmarks = append(bookmarks, Bookmark{
			ID:  fmt.Sprintf("item%d", i),
			URL: fmt.Sprintf("https://host%d.example.test/", i),
		})
	}
	if _, err := store.Replace(t.Context(), Snapshot{Library: Library{Bookmarks: bookmarks}}); err != nil {
		t.Fatal(err)
	}

	firstDone := make(chan struct{}, 2)
	blockRest := make(chan struct{})
	fetcher1 := newMockIconFetcher(func(ctx context.Context, candidate string) ([]byte, error) {
		if strings.Contains(candidate, "host0.") || strings.Contains(candidate, "host1.") {
			select {
			case firstDone <- struct{}{}:
			default:
			}
			return goodPNG, nil
		}
		<-ctx.Done()
		select {
		case <-blockRest:
		default:
		}
		return nil, ctx.Err()
	})

	app1, client1 := newIconTestEnv(t, store, fetcher1, true)
	preview1 := client1.mustPreview()
	if preview1.Candidates != 6 {
		t.Fatalf("expected 6 candidates, got %+v", preview1)
	}
	if resp := client1.ownerPost("/api/icon-jobs", map[string]any{"digest": preview1.Digest}); resp.Code != http.StatusOK {
		t.Fatalf("start batch returned %d: %s", resp.Code, resp.Body)
	}
	// Wait until host0 and host1 have succeeded and written to DB.
	waitForCondition(t, 2*time.Second, "2 icons persisted before shutdown", func() bool {
		return client1.mustCurrentJob().Succeeded >= 2
	})

	// Stop service mid-batch, then close DB.
	app1.StopIcons()
	if err := store.Close(); err != nil {
		t.Fatal(err)
	}

	// Reopen DB (simulating restart) with a strict fetcher that fails on any unexpected fetch.
	store2 := openTestStore(t, dir)
	var restartFetches atomic.Int32
	fetcher2 := newMockIconFetcher(func(ctx context.Context, candidate string) ([]byte, error) {
		restartFetches.Add(1)
		return goodPNG, nil
	})
	_, client2 := newIconTestEnv(t, store2, fetcher2, true)
	time.Sleep(50 * time.Millisecond)
	if restartFetches.Load() != 0 {
		t.Fatalf("restart triggered %d automatic fetches", restartFetches.Load())
	}

	// Current job MUST show interrupted with partial progress preserved.
	jobAfterRestart := client2.mustCurrentJob()
	if jobAfterRestart.Status != "interrupted" || jobAfterRestart.Succeeded != 2 || jobAfterRestart.Total != 6 {
		t.Fatalf("unexpected job after restart: %+v", jobAfterRestart)
	}

	// Remaining preview MUST only list the 4 remaining items.
	preview2 := client2.mustPreview()
	if preview2.Candidates != 4 || preview2.Existing != 2 {
		t.Fatalf("unexpected preview after restart: %+v", preview2)
	}

	// Confirming the second preview completes the remaining 4 items.
	if resp := client2.ownerPost("/api/icon-jobs", map[string]any{"digest": preview2.Digest}); resp.Code != http.StatusOK {
		t.Fatalf("second batch returned %d: %s", resp.Code, resp.Body)
	}
	job2 := waitForJobTerminal(t, client2, 3*time.Second)
	if job2.Status != "completed" || job2.Total != 4 || job2.Succeeded != 4 || restartFetches.Load() != 4 {
		t.Fatalf("unexpected second batch result: %+v fetches=%d", job2, restartFetches.Load())
	}
}

func TestIconUncleanCrashRecoveryMarksInterrupted(t *testing.T) {
	dir := t.TempDir()
	store := openTestStore(t, dir)
	// Simulate an unclean crash that left a "running" job persisted in SQLite.
	raw, err := json.Marshal(iconJob{
		ID:        "crashed-job",
		Status:    "running",
		Total:     10,
		Succeeded: 3,
		Reasons:   map[string]int{},
	})
	if err != nil {
		t.Fatal(err)
	}
	if err := store.saveIconJob(t.Context(), raw); err != nil {
		t.Fatal(err)
	}
	store.Close()

	store2 := openTestStore(t, dir)
	fetcher := newMockIconFetcher(func(ctx context.Context, candidate string) ([]byte, error) {
		t.Errorf("unexpected fetch on crash recovery: %s", candidate)
		return nil, errors.New("unexpected")
	})
	_, client := newIconTestEnv(t, store2, fetcher, true)
	job := client.mustCurrentJob()
	if job.ID != "crashed-job" || job.Status != "interrupted" || job.Succeeded != 3 || job.Total != 10 {
		t.Fatalf("expected crashed running job marked interrupted, got %+v", job)
	}
}

func TestIconEndpointsAuthCSRFOriginAndValidation(t *testing.T) {
	store := openTestStore(t, t.TempDir())
	embedded := makeTestDataPNG(t, 10, 20, 30)
	if _, err := store.Replace(t.Context(), Snapshot{Library: Library{Bookmarks: []Bookmark{
		{ID: "bm1", Title: "One", URL: "https://one.example.test/"},
		{ID: "emb", Title: "Emb", URL: "https://emb.example.test/", Icon: embedded},
	}}}); err != nil {
		t.Fatal(err)
	}
	fetcher := newMockIconFetcher(func(ctx context.Context, candidate string) ([]byte, error) {
		t.Errorf("unexpected fetch during auth/validation tests: %s", candidate)
		return nil, errors.New("unexpected")
	})
	_, client := newIconTestEnv(t, store, fetcher, true)

	// Unauthenticated and extension-bearer requests must all be rejected with 401.
	for _, tc := range []struct {
		method, path string
	}{
		{http.MethodGet, "/api/icon-jobs/preview"},
		{http.MethodPost, "/api/icon-jobs"},
		{http.MethodGet, "/api/icon-jobs/current"},
		{http.MethodPost, "/api/icons/bm1/refresh"},
		{http.MethodGet, "/api/icons/bm1"},
	} {
		if r := client.raw(tc.method, tc.path, "{}", client.origin, "", "", nil, "application/json"); r.Code != http.StatusUnauthorized {
			t.Fatalf("%s %s unauthenticated: got %d, want 401", tc.method, tc.path, r.Code)
		}
		if r := client.raw(tc.method, tc.path, "{}", client.origin, "", client.bearer, nil, "application/json"); r.Code != http.StatusUnauthorized {
			t.Fatalf("%s %s with extension bearer: got %d, want 401", tc.method, tc.path, r.Code)
		}
	}

	// Cross-origin and bad/missing CSRF on POST must be rejected with 403.
	for _, path := range []string{"/api/icon-jobs", "/api/icons/bm1/refresh"} {
		if r := client.raw(http.MethodPost, path, "{}", "https://evil.example.test", client.csrf, "", client.cookie, "application/json"); r.Code != http.StatusForbidden {
			t.Fatalf("POST %s cross-origin: got %d, want 403", path, r.Code)
		}
		if r := client.raw(http.MethodPost, path, "{}", client.origin, "", "", client.cookie, "application/json"); r.Code != http.StatusForbidden {
			t.Fatalf("POST %s missing CSRF: got %d, want 403", path, r.Code)
		}
		if r := client.raw(http.MethodPost, path, "{}", client.origin, "wrong-csrf", "", client.cookie, "application/json"); r.Code != http.StatusForbidden {
			t.Fatalf("POST %s wrong CSRF: got %d, want 403", path, r.Code)
		}
	}

	// Bad JSON / missing fields / stale revision / embedded icon refresh rejection.
	if r := client.ownerPost("/api/icon-jobs", map[string]any{}); r.Code != http.StatusBadRequest {
		t.Fatalf("missing digest: got %d, want 400", r.Code)
	}
	if r := client.ownerPost("/api/icons/bm1/refresh", map[string]any{}); r.Code != http.StatusBadRequest {
		t.Fatalf("missing revision: got %d, want 400", r.Code)
	}
	if r := client.ownerPost("/api/icons/bm1/refresh", map[string]any{"revision": 999}); r.Code != http.StatusConflict {
		t.Fatalf("stale revision refresh: got %d, want 409: %s", r.Code, r.Body)
	}
	if r := client.ownerPost("/api/icons/emb/refresh", map[string]any{"revision": 1}); r.Code != http.StatusUnprocessableEntity {
		t.Fatalf("embedded icon refresh: got %d, want 422: %s", r.Code, r.Body)
	}
	if fetcher.totalCalls() != 0 {
		t.Fatalf("expected 0 fetches on rejected requests, got %d", fetcher.totalCalls())
	}
}

func TestIconSingleRefreshUploadClearAndRecovery(t *testing.T) {
	store := openTestStore(t, t.TempDir())
	pngV1 := makeTestPNG(t, 10, 100, 200)
	pngV2 := makeTestPNG(t, 200, 100, 10)
	pngUploaded := makeTestPNG(t, 99, 55, 222)

	if _, err := store.Replace(t.Context(), Snapshot{Library: Library{Bookmarks: []Bookmark{
		{ID: "bm1", Title: "One", URL: "https://one.example.test/", Icon: "https://cdn.example.test/v1.png"},
	}}}); err != nil {
		t.Fatal(err)
	}

	var mode atomic.Int32 // 1=pngV1, 2=fail, 3=pngV2
	mode.Store(1)
	fetcher := newMockIconFetcher(func(ctx context.Context, candidate string) ([]byte, error) {
		switch mode.Load() {
		case 1:
			return pngV1, nil
		case 2:
			return nil, fmt.Errorf("upstream 500 for %s", candidate)
		default:
			return pngV2, nil
		}
	})

	_, client := newIconTestEnv(t, store, fetcher, true)

	// 1. First single refresh populates cache with pngV1.
	r1 := client.ownerPost("/api/icons/bm1/refresh", map[string]any{"revision": 1})
	if r1.Code != http.StatusOK {
		t.Fatalf("first refresh returned %d: %s", r1.Code, r1.Body)
	}
	var res1 map[string]string
	if err := json.Unmarshal(r1.Body.Bytes(), &res1); err != nil || res1["iconVersion"] == "" {
		t.Fatalf("unexpected first refresh body: %s", r1.Body)
	}
	v1 := res1["iconVersion"]
	if imgResp := client.ownerGet("/api/icons/bm1?v=" + v1); imgResp.Code != http.StatusOK || !bytes.Equal(imgResp.Body.Bytes(), pngV1) {
		t.Fatalf("expected pngV1, got status=%d len=%d", imgResp.Code, imgResp.Body.Len())
	}

	// 2. Failing refresh returns non-2xx sanitized message and PRESERVES old cached icon pngV1!
	mode.Store(2)
	rFail := client.ownerPost("/api/icons/bm1/refresh", map[string]any{"revision": 1})
	if rFail.Code == http.StatusOK {
		t.Fatalf("expected non-2xx on failed refresh, got 200: %s", rFail.Body)
	}
	if strings.Contains(rFail.Body.String(), "cdn.example.test") {
		t.Fatalf("refresh error leaked URL: %s", rFail.Body)
	}
	if imgResp := client.ownerGet("/api/icons/bm1?v=" + v1); imgResp.Code != http.StatusOK || !bytes.Equal(imgResp.Body.Bytes(), pngV1) {
		t.Fatalf("failed refresh lost previous cached icon: status=%d", imgResp.Code)
	}

	// 3. Successful refresh replaces cache with pngV2 and changes iconVersion, keeping original icon URL.
	mode.Store(3)
	r2 := client.ownerPost("/api/icons/bm1/refresh", map[string]any{"revision": 1})
	if r2.Code != http.StatusOK {
		t.Fatalf("second refresh returned %d: %s", r2.Code, r2.Body)
	}
	var res2 map[string]string
	if err := json.Unmarshal(r2.Body.Bytes(), &res2); err != nil || res2["iconVersion"] == "" || res2["iconVersion"] == v1 {
		t.Fatalf("expected new iconVersion != %q, got %s", v1, r2.Body)
	}
	if imgResp := client.ownerGet("/api/icons/bm1?v=" + res2["iconVersion"]); imgResp.Code != http.StatusOK || !bytes.Equal(imgResp.Body.Bytes(), pngV2) {
		t.Fatalf("expected pngV2, got status=%d", imgResp.Code)
	}
	snap, err := store.Snapshot(t.Context())
	if err != nil || snap.Library.Bookmarks[0].Icon != "https://cdn.example.test/v1.png" || snap.Revision != 1 {
		t.Fatalf("refresh altered original icon or revision: %+v, %v", snap, err)
	}

	// 4. Explicit clear via POST /api/command removes icon and marks cleared so batch skips it.
	clearResp := client.ownerPost("/api/command", map[string]any{
		"revision":   1,
		"kind":       "edit-bookmark",
		"iconAction": "clear",
		"item": map[string]any{
			"id":    "bm1",
			"title": "One",
			"url":   "https://one.example.test/",
		},
	})
	if clearResp.Code != http.StatusOK {
		t.Fatalf("clear command returned %d: %s", clearResp.Code, clearResp.Body)
	}
	if imgResp := client.ownerGet("/api/icons/bm1"); imgResp.Code != http.StatusNotFound {
		t.Fatalf("expected 404 after clear, got %d", imgResp.Code)
	}
	pClear := client.mustPreview()
	if pClear.Candidates != 0 || pClear.Cleared != 1 || pClear.Existing != 0 {
		t.Fatalf("expected cleared=1 candidates=0 after clear, got %+v", pClear)
	}

	// 5. Manual refresh lifts cleared state and restores cached icon.
	rRecover := client.ownerPost("/api/icons/bm1/refresh", map[string]any{"revision": 2})
	if rRecover.Code != http.StatusOK {
		t.Fatalf("manual recovery refresh returned %d: %s", rRecover.Code, rRecover.Body)
	}
	if imgResp := client.ownerGet("/api/icons/bm1"); imgResp.Code != http.StatusOK || !bytes.Equal(imgResp.Body.Bytes(), pngV2) {
		t.Fatalf("expected recovered pngV2, got status=%d", imgResp.Code)
	}

	// 6. Invalid upload fails without altering current bookmark/icon; valid upload replaces with embedded PNG.
	badUpload := client.ownerPost("/api/command", map[string]any{
		"revision":   2,
		"kind":       "edit-bookmark",
		"iconAction": "upload",
		"item": map[string]any{
			"id":    "bm1",
			"title": "One",
			"url":   "https://one.example.test/",
			"icon":  "data:image/png;base64," + base64.StdEncoding.EncodeToString([]byte("not-a-valid-png")),
		},
	})
	if badUpload.Code != http.StatusUnprocessableEntity {
		t.Fatalf("expected 422 for corrupt upload, got %d: %s", badUpload.Code, badUpload.Body)
	}
	if imgResp := client.ownerGet("/api/icons/bm1"); imgResp.Code != http.StatusOK || !bytes.Equal(imgResp.Body.Bytes(), pngV2) {
		t.Fatalf("corrupt upload changed existing icon: status=%d", imgResp.Code)
	}

	goodUpload := client.ownerPost("/api/command", map[string]any{
		"revision":   2,
		"kind":       "edit-bookmark",
		"iconAction": "upload",
		"item": map[string]any{
			"id":    "bm1",
			"title": "One",
			"url":   "https://one.example.test/",
			"icon":  "data:image/png;base64," + base64.StdEncoding.EncodeToString(pngUploaded),
		},
	})
	if goodUpload.Code != http.StatusOK {
		t.Fatalf("valid upload returned %d: %s", goodUpload.Code, goodUpload.Body)
	}
	// Embedded icon now refuses automatic refresh.
	if rEmb := client.ownerPost("/api/icons/bm1/refresh", map[string]any{"revision": 3}); rEmb.Code != http.StatusUnprocessableEntity {
		t.Fatalf("expected 422 refreshing uploaded embedded icon, got %d: %s", rEmb.Code, rEmb.Body)
	}
	// View exposes iconVersion and /api/icons/bm1 returns valid PNG.
	vUp := client.mustView("route=all")
	if len(vUp.Bookmarks) != 1 || vUp.Bookmarks[0].IconVersion == "" {
		t.Fatalf("expected iconVersion after upload, got %+v", vUp.Bookmarks)
	}
	if imgResp := client.ownerGet("/api/icons/bm1?v=" + vUp.Bookmarks[0].IconVersion); imgResp.Code != http.StatusOK || imgResp.Header().Get("Content-Type") != "image/png" {
		t.Fatalf("expected image/png after upload, got status=%d ct=%q", imgResp.Code, imgResp.Header().Get("Content-Type"))
	}
}

func TestIconStaleWhileQueuedSkipsFetch(t *testing.T) {
	t.Run("batch_group_all_stale_while_waiting_for_slot", func(t *testing.T) {
		store := openTestStore(t, t.TempDir())
		goodPNG := makeTestPNG(t, 10, 200, 100)
		if _, err := store.Replace(t.Context(), Snapshot{Library: Library{Bookmarks: []Bookmark{
			{ID: "stale1", Title: "Stale 1", URL: "https://s1.example.test/", Icon: "https://stale-group.example.test/icon.png"},
			{ID: "stale2", Title: "Stale 2", URL: "https://s2.example.test/", Icon: "https://stale-group.example.test/icon.png"},
		}}}); err != nil {
			t.Fatal(err)
		}

		blockerInFetch := make(chan struct{}, 1)
		releaseBlocker := make(chan struct{})
		fetcher := newMockIconFetcher(func(ctx context.Context, candidate string) ([]byte, error) {
			if strings.Contains(candidate, "blocker.example.test") {
				select {
				case blockerInFetch <- struct{}{}:
				default:
				}
				select {
				case <-releaseBlocker:
					return goodPNG, nil
				case <-ctx.Done():
					return nil, ctx.Err()
				}
			}
			return goodPNG, nil
		})

		app, err := newAppWithFetcher(store, fstest.MapFS{"index.html": {Data: []byte("home")}}, "https://nav.example.test", "", fetcher)
		if err != nil {
			t.Fatal(err)
		}
		app.icons.concurrency = 1
		if err := app.StartIcons(t.Context()); err != nil {
			t.Fatal(err)
		}
		t.Cleanup(app.StopIcons)
		client := loginIconTestClient(t, app, store, "https://nav.example.test")

		// Take preview of stale1+stale2 before occupying the single concurrency slot.
		preview := client.mustPreview()
		if preview.Candidates != 2 {
			t.Fatalf("expected 2 candidates, got %+v", preview)
		}

		// Occupy the single global concurrency slot with a queued blocker bookmark.
		// First capture preview after adding blocker so digest matches, or hold sem directly via an in-flight blocker:
		// Create blocker -> enters Fetch -> now start batch with only stale1 & stale2 (blocker already in flight, wait until blocker starts).
		if r := client.ownerPost("/api/command", map[string]any{
			"revision": 1,
			"kind":     "create-bookmark",
			"item":     map[string]any{"id": "blocker", "url": "https://blocker.example.test/"},
		}); r.Code != http.StatusOK {
			t.Fatalf("create blocker returned %d: %s", r.Code, r.Body)
		}
		select {
		case <-blockerInFetch:
		case <-time.After(2 * time.Second):
			t.Fatal("blocker did not enter Fetch")
		}

		// Preview now includes blocker, stale1, stale2 (3 candidates); start batch while blocker holds sem=1.
		// Because blocker holds the single global sem slot, the batch worker blocks inside acquireFetchSlot.
		previewWithBlocker := client.mustPreview()
		if r := client.ownerPost("/api/icon-jobs", map[string]any{"digest": previewWithBlocker.Digest}); r.Code != http.StatusOK {
			t.Fatalf("start batch returned %d: %s", r.Code, r.Body)
		}

		// Wait until batch worker is queued on host slot (or sem) by checking hosts map has stale-group or blocker refs >= 2.
		waitForCondition(t, 2*time.Second, "batch worker waiting on fetch slot", func() bool {
			app.icons.hostMu.Lock()
			defer app.icons.hostMu.Unlock()
			if slot := app.icons.hosts["stale-group.example.test"]; slot != nil && slot.refs > 0 {
				return true
			}
			if slot := app.icons.hosts["blocker.example.test"]; slot != nil && slot.refs >= 2 {
				return true
			}
			return false
		})

		// While batch worker is waiting for the concurrency slot, clear stale1 and delete stale2!
		if r := client.ownerPost("/api/command", map[string]any{
			"revision":   2,
			"kind":       "edit-bookmark",
			"iconAction": "clear",
			"item":       map[string]any{"id": "stale1", "title": "Stale 1", "url": "https://s1.example.test/"},
		}); r.Code != http.StatusOK {
			t.Fatalf("clear stale1 returned %d: %s", r.Code, r.Body)
		}
		if r := client.ownerPost("/api/command", map[string]any{
			"revision": 3,
			"kind":     "delete",
			"ids":      []string{"stale2"},
		}); r.Code != http.StatusOK {
			t.Fatalf("delete stale2 returned %d: %s", r.Code, r.Body)
		}

		// Release blocker -> batch acquires slot, re-checks iconCurrent right before Fetch, and skips the whole stale group!
		close(releaseBlocker)
		job := waitForJobTerminal(t, client, 3*time.Second)

		_, _, _, counts := fetcher.stats()
		if counts["https://stale-group.example.test/icon.png"] != 0 {
			t.Fatalf("stale group still triggered %d fetches", counts["https://stale-group.example.test/icon.png"])
		}
		if job.Status != "completed" || job.Skipped < 2 || job.Reasons[reasonChanged] < 2 {
			t.Fatalf("expected stale1+stale2 skipped as changed, got %+v", job)
		}
	})

	t.Run("queue_item_deleted_while_waiting_for_slot", func(t *testing.T) {
		store := openTestStore(t, t.TempDir())
		goodPNG := makeTestPNG(t, 20, 120, 220)
		firstInFetch := make(chan struct{}, 1)
		releaseFirst := make(chan struct{})

		fetcher := newMockIconFetcher(func(ctx context.Context, candidate string) ([]byte, error) {
			if candidate == "https://samehost.example.test/first.png" {
				select {
				case firstInFetch <- struct{}{}:
				default:
				}
				select {
				case <-releaseFirst:
					return goodPNG, nil
				case <-ctx.Done():
					return nil, ctx.Err()
				}
			}
			return goodPNG, nil
		})

		app, err := newAppWithFetcher(store, fstest.MapFS{"index.html": {Data: []byte("home")}}, "https://nav.example.test", "", fetcher)
		if err != nil {
			t.Fatal(err)
		}
		app.icons.concurrency = 2
		if err := app.StartIcons(t.Context()); err != nil {
			t.Fatal(err)
		}
		t.Cleanup(app.StopIcons)
		client := loginIconTestClient(t, app, store, "https://nav.example.test")

		// Worker 1 holds samehost.example.test host slot.
		if r := client.ownerPost("/api/command", map[string]any{
			"revision": 0,
			"kind":     "create-bookmark",
			"item":     map[string]any{"id": "first", "url": "https://a.example.test/", "icon": "https://samehost.example.test/first.png"},
		}); r.Code != http.StatusOK {
			t.Fatalf("create first returned %d: %s", r.Code, r.Body)
		}
		<-firstInFetch

		// Worker 2 picks up second bookmark on samehost.example.test and blocks waiting in acquireFetchSlot.
		if r := client.ownerPost("/api/command", map[string]any{
			"revision": 1,
			"kind":     "create-bookmark",
			"item":     map[string]any{"id": "second", "url": "https://b.example.test/", "icon": "https://samehost.example.test/second.png"},
		}); r.Code != http.StatusOK {
			t.Fatalf("create second returned %d: %s", r.Code, r.Body)
		}
		waitForCondition(t, 2*time.Second, "worker 2 waiting on samehost", func() bool {
			app.icons.hostMu.Lock()
			defer app.icons.hostMu.Unlock()
			slot := app.icons.hosts["samehost.example.test"]
			return slot != nil && slot.refs >= 2
		})

		// Delete second while worker 2 is waiting for the host lock.
		if r := client.ownerPost("/api/command", map[string]any{
			"revision": 2,
			"kind":     "delete",
			"ids":      []string{"second"},
		}); r.Code != http.StatusOK {
			t.Fatalf("delete second returned %d: %s", r.Code, r.Body)
		}

		close(releaseFirst)
		waitForCondition(t, 2*time.Second, "first cached", func() bool {
			return client.ownerGet("/api/icons/first").Code == http.StatusOK
		})
		time.Sleep(50 * time.Millisecond)

		_, _, _, counts := fetcher.stats()
		if counts["https://samehost.example.test/second.png"] != 0 {
			t.Fatalf("deleted queued bookmark still triggered %d fetches", counts["https://samehost.example.test/second.png"])
		}
	})

	t.Run("refresh_cleared_while_waiting_for_slot", func(t *testing.T) {
		store := openTestStore(t, t.TempDir())
		goodPNG := makeTestPNG(t, 30, 130, 230)
		if _, err := store.Replace(t.Context(), Snapshot{Library: Library{Bookmarks: []Bookmark{
			{ID: "target", Title: "Target", URL: "https://target.example.test/"},
		}}}); err != nil {
			t.Fatal(err)
		}

		blockerInFetch := make(chan struct{}, 1)
		releaseBlocker := make(chan struct{})
		fetcher := newMockIconFetcher(func(ctx context.Context, candidate string) ([]byte, error) {
			if strings.Contains(candidate, "blocker.example.test") {
				select {
				case blockerInFetch <- struct{}{}:
				default:
				}
				select {
				case <-releaseBlocker:
					return goodPNG, nil
				case <-ctx.Done():
					return nil, ctx.Err()
				}
			}
			return goodPNG, nil
		})

		app, err := newAppWithFetcher(store, fstest.MapFS{"index.html": {Data: []byte("home")}}, "https://nav.example.test", "", fetcher)
		if err != nil {
			t.Fatal(err)
		}
		app.icons.concurrency = 1
		if err := app.StartIcons(t.Context()); err != nil {
			t.Fatal(err)
		}
		t.Cleanup(app.StopIcons)
		client := loginIconTestClient(t, app, store, "https://nav.example.test")

		if r := client.ownerPost("/api/command", map[string]any{
			"revision": 1,
			"kind":     "create-bookmark",
			"item":     map[string]any{"id": "blocker", "url": "https://blocker.example.test/"},
		}); r.Code != http.StatusOK {
			t.Fatalf("create blocker returned %d: %s", r.Code, r.Body)
		}
		<-blockerInFetch

		refreshDone := make(chan *httptest.ResponseRecorder, 1)
		go func() {
			refreshDone <- client.ownerPost("/api/icons/target/refresh", map[string]any{"revision": 2})
		}()

		// Wait until refresh has passed startIconRefresh and is waiting for the concurrency slot.
		waitForCondition(t, 2*time.Second, "refresh waiting for fetch slot", func() bool {
			app.icons.hostMu.Lock()
			defer app.icons.hostMu.Unlock()
			slot := app.icons.hosts["target.example.test"]
			return slot != nil && slot.refs > 0
		})

		// Clear target while refresh is waiting for sem.
		if r := client.ownerPost("/api/command", map[string]any{
			"revision":   2,
			"kind":       "edit-bookmark",
			"iconAction": "clear",
			"item":       map[string]any{"id": "target", "title": "Target", "url": "https://target.example.test/"},
		}); r.Code != http.StatusOK {
			t.Fatalf("clear target returned %d: %s", r.Code, r.Body)
		}

		close(releaseBlocker)
		resp := <-refreshDone
		if resp.Code != http.StatusConflict {
			t.Fatalf("expected 409 when target cleared while waiting, got %d: %s", resp.Code, resp.Body)
		}
		_, _, _, counts := fetcher.stats()
		if counts["https://target.example.test/favicon.ico"] != 0 {
			t.Fatalf("cleared refresh target still triggered %d fetches", counts["https://target.example.test/favicon.ico"])
		}
	})
}

func TestIconBatchFinalPublishSerializedWithNextStart(t *testing.T) {
	store := openTestStore(t, t.TempDir())
	goodPNG := makeTestPNG(t, 88, 177, 66)
	if _, err := store.Replace(t.Context(), Snapshot{Library: Library{Bookmarks: []Bookmark{
		{ID: "ok1", Title: "OK 1", URL: "https://ok1.example.test/"},
		{ID: "fail1", Title: "Fail 1", URL: "https://fail1.example.test/"},
	}}}); err != nil {
		t.Fatal(err)
	}

	var app *App
	var lockHeldDuringFetch atomic.Bool
	fetcher := newMockIconFetcher(func(ctx context.Context, candidate string) ([]byte, error) {
		// Verify jobMu is NEVER held during network fetches.
		if app != nil {
			if !app.icons.jobMu.TryLock() {
				lockHeldDuringFetch.Store(true)
			} else {
				app.icons.jobMu.Unlock()
			}
		}
		if strings.Contains(candidate, "fail1.") {
			return nil, errors.New("simulated failure")
		}
		return goodPNG, nil
	})

	var err error
	app, err = newAppWithFetcher(store, fstest.MapFS{"index.html": {Data: []byte("home")}}, "https://nav.example.test", "", fetcher)
	if err != nil {
		t.Fatal(err)
	}

	inFinalPublish := make(chan string, 1)
	releaseFinalPublish := make(chan struct{})
	var hookedOnce sync.Once
	app.icons.beforeFinalPublish = func(jobID string) {
		hookedOnce.Do(func() {
			inFinalPublish <- jobID
			<-releaseFinalPublish
		})
	}
	if err := app.StartIcons(t.Context()); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(app.StopIcons)
	client := loginIconTestClient(t, app, store, "https://nav.example.test")

	p1 := client.mustPreview()
	start1 := client.ownerPost("/api/icon-jobs", map[string]any{"digest": p1.Digest})
	if start1.Code != http.StatusOK {
		t.Fatalf("start1 returned %d: %s", start1.Code, start1.Body)
	}
	var job1 iconJob
	if err := json.Unmarshal(start1.Body.Bytes(), &job1); err != nil {
		t.Fatal(err)
	}

	// Pause right after batch 1 has persisted "completed" to SQLite and before exposing it in memory.
	gotID := <-inFinalPublish
	if gotID != job1.ID {
		t.Fatalf("unexpected jobID in hook: %s vs %s", gotID, job1.ID)
	}

	// 1. Before final publish completes, GET /api/icon-jobs/current MUST still report "running".
	if cur := client.mustCurrentJob(); cur.ID != job1.ID || cur.Status != "running" {
		t.Fatalf("final status exposed before publish completed: %+v", cur)
	}
	// 2. SQLite already holds batch 1's completed state.
	rawDB, err := store.loadIconJob(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	var dbJob1 iconJob
	if err := json.Unmarshal(rawDB, &dbJob1); err != nil || dbJob1.ID != job1.ID || dbJob1.Status != "completed" {
		t.Fatalf("expected persisted completed job1 before publish, got %+v, %v", dbJob1, err)
	}
	// 3. A concurrent POST /api/icon-jobs while finalizing MUST NOT start a racing batch 2 yet.
	p2 := client.mustPreview()
	if p2.Candidates != 1 {
		t.Fatalf("expected 1 remaining candidate (fail1), got %+v", p2)
	}
	concurrentStart := client.ownerPost("/api/icon-jobs", map[string]any{"digest": p2.Digest})
	if concurrentStart.Code != http.StatusOK {
		t.Fatalf("concurrent start returned %d: %s", concurrentStart.Code, concurrentStart.Body)
	}
	var concurrentJob iconJob
	if err := json.Unmarshal(concurrentStart.Body.Bytes(), &concurrentJob); err != nil || concurrentJob.ID != job1.ID || concurrentJob.Status != "running" {
		t.Fatalf("expected concurrent start during finalize to return running job1, got %+v", concurrentJob)
	}

	// Release final publish -> batch 1 exposes completed; immediately start batch 2 and verify batch 1 never overwrites batch 2!
	close(releaseFinalPublish)
	waitForJobTerminal(t, client, 2*time.Second)

	start2 := client.ownerPost("/api/icon-jobs", map[string]any{"digest": p2.Digest})
	if start2.Code != http.StatusOK {
		t.Fatalf("start2 returned %d: %s", start2.Code, start2.Body)
	}
	var job2 iconJob
	if err := json.Unmarshal(start2.Body.Bytes(), &job2); err != nil || job2.ID == "" || job2.ID == job1.ID {
		t.Fatalf("expected distinct job2, got %+v vs job1=%+v", job2, job1)
	}
	final2 := waitForJobTerminal(t, client, 3*time.Second)
	if final2.ID != job2.ID || final2.Status != "completed" || final2.Total != 1 || final2.Failed != 1 {
		t.Fatalf("unexpected final job2: %+v", final2)
	}
	rawDB2, err := store.loadIconJob(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	var dbJob2 iconJob
	if err := json.Unmarshal(rawDB2, &dbJob2); err != nil || dbJob2.ID != job2.ID || dbJob2.Status != "completed" {
		t.Fatalf("DB job was overwritten or wrong: %+v vs job2=%+v", dbJob2, job2)
	}
	if lockHeldDuringFetch.Load() {
		t.Fatal("jobMu was held during network Fetch")
	}
}

func TestIconRefreshRejectedWhenStoppedAndBoundedWaitTimeout(t *testing.T) {
	t.Run("rejected_when_not_started_and_after_stop", func(t *testing.T) {
		store := openTestStore(t, t.TempDir())
		if _, err := store.Replace(t.Context(), Snapshot{Library: Library{Bookmarks: []Bookmark{
			{ID: "bm1", Title: "One", URL: "https://one.example.test/"},
		}}}); err != nil {
			t.Fatal(err)
		}
		var calls atomic.Int32
		fetcher := newMockIconFetcher(func(ctx context.Context, candidate string) ([]byte, error) {
			calls.Add(1)
			return makeTestPNG(t, 1, 2, 3), nil
		})
		app, client := newIconTestEnv(t, store, fetcher, false)

		// Mark bm1 cleared first so we can verify rejected refresh does NOT mutate cleared state.
		if r := client.ownerPost("/api/command", map[string]any{
			"revision":   1,
			"kind":       "edit-bookmark",
			"iconAction": "clear",
			"item":       map[string]any{"id": "bm1", "title": "One", "url": "https://one.example.test/"},
		}); r.Code != http.StatusOK {
			t.Fatalf("clear returned %d: %s", r.Code, r.Body)
		}

		// Not started -> 503, 0 fetches, cleared state preserved.
		if r := client.ownerPost("/api/icons/bm1/refresh", map[string]any{"revision": 2}); r.Code != http.StatusServiceUnavailable {
			t.Fatalf("refresh before StartIcons: got %d, want 503: %s", r.Code, r.Body)
		}
		if p := client.mustPreview(); p.Cleared != 1 || p.Candidates != 0 {
			t.Fatalf("rejected refresh mutated cleared state: %+v", p)
		}

		// Start then stop -> 503, 0 fetches, cleared state preserved.
		if err := app.StartIcons(t.Context()); err != nil {
			t.Fatal(err)
		}
		app.StopIcons()
		if r := client.ownerPost("/api/icons/bm1/refresh", map[string]any{"revision": 2}); r.Code != http.StatusServiceUnavailable {
			t.Fatalf("refresh after StopIcons: got %d, want 503: %s", r.Code, r.Body)
		}
		if p := client.mustPreview(); p.Cleared != 1 || p.Candidates != 0 {
			t.Fatalf("rejected refresh after stop mutated cleared state: %+v", p)
		}
		if calls.Load() != 0 {
			t.Fatalf("expected 0 fetches when service down, got %d", calls.Load())
		}
	})

	t.Run("bounded_total_timeout_including_slot_wait", func(t *testing.T) {
		store := openTestStore(t, t.TempDir())
		if _, err := store.Replace(t.Context(), Snapshot{Library: Library{Bookmarks: []Bookmark{
			{ID: "target", Title: "Target", URL: "https://target.example.test/"},
		}}}); err != nil {
			t.Fatal(err)
		}

		blockerInFetch := make(chan struct{}, 1)
		fetcher := newMockIconFetcher(func(ctx context.Context, candidate string) ([]byte, error) {
			if strings.Contains(candidate, "blocker.example.test") {
				select {
				case blockerInFetch <- struct{}{}:
				default:
				}
				<-ctx.Done()
				return nil, ctx.Err()
			}
			return makeTestPNG(t, 9, 9, 9), nil
		})

		app, err := newAppWithFetcher(store, fstest.MapFS{"index.html": {Data: []byte("home")}}, "https://nav.example.test", "", fetcher)
		if err != nil {
			t.Fatal(err)
		}
		app.icons.concurrency = 1
		app.icons.fetchTimeout = 120 * time.Millisecond
		if err := app.StartIcons(t.Context()); err != nil {
			t.Fatal(err)
		}
		t.Cleanup(app.StopIcons)
		client := loginIconTestClient(t, app, store, "https://nav.example.test")

		// Hold the single concurrency slot with a slow blocker (wait long enough to exceed 120ms).
		// Give blocker a longer fetch timeout? Actually blocker shares s.fetchTimeout=120ms, so instead
		// occupy the slot by temporarily setting a longer timeout for blocker and tightening before refresh,
		// OR hold the target host slot directly!
		app.icons.fetchTimeout = 2 * time.Second
		if r := client.ownerPost("/api/command", map[string]any{
			"revision": 1,
			"kind":     "create-bookmark",
			"item":     map[string]any{"id": "blocker", "url": "https://blocker.example.test/"},
		}); r.Code != http.StatusOK {
			t.Fatalf("create blocker returned %d: %s", r.Code, r.Body)
		}
		<-blockerInFetch

		// Now tighten fetchTimeout for the refresh call and verify waiting for the busy slot times out cleanly!
		app.icons.mu.Lock()
		app.icons.fetchTimeout = 120 * time.Millisecond
		app.icons.mu.Unlock()

		start := time.Now()
		resp := client.ownerPost("/api/icons/target/refresh", map[string]any{"revision": 2})
		elapsed := time.Since(start)

		if resp.Code != http.StatusGatewayTimeout {
			t.Fatalf("expected 504 GatewayTimeout while waiting on busy slot, got %d: %s", resp.Code, resp.Body)
		}
		if elapsed < 90*time.Millisecond || elapsed > 1*time.Second {
			t.Fatalf("refresh wait duration out of expected bounds: %v", elapsed)
		}
		_, _, _, counts := fetcher.stats()
		if counts["https://target.example.test/favicon.ico"] != 0 {
			t.Fatalf("timed-out refresh still called Fetch %d times", counts["https://target.example.test/favicon.ico"])
		}
	})

	t.Run("stop_cancels_inflight_refresh_and_waits", func(t *testing.T) {
		store := openTestStore(t, t.TempDir())
		if _, err := store.Replace(t.Context(), Snapshot{Library: Library{Bookmarks: []Bookmark{
			{ID: "target", Title: "Target", URL: "https://target.example.test/"},
		}}}); err != nil {
			t.Fatal(err)
		}

		inFetch := make(chan struct{}, 1)
		fetcher := newMockIconFetcher(func(ctx context.Context, candidate string) ([]byte, error) {
			select {
			case inFetch <- struct{}{}:
			default:
			}
			<-ctx.Done()
			return nil, ctx.Err()
		})
		app, client := newIconTestEnv(t, store, fetcher, true)

		respCh := make(chan *httptest.ResponseRecorder, 1)
		go func() {
			respCh <- client.ownerPost("/api/icons/target/refresh", map[string]any{"revision": 1})
		}()
		<-inFetch

		stopDone := make(chan struct{})
		go func() {
			app.StopIcons()
			close(stopDone)
		}()

		resp := <-respCh
		if resp.Code != http.StatusServiceUnavailable {
			t.Fatalf("expected 503 when stopped mid-refresh, got %d: %s", resp.Code, resp.Body)
		}
		select {
		case <-stopDone:
		case <-time.After(2 * time.Second):
			t.Fatal("StopIcons did not finish after refresh canceled")
		}
	})
}
