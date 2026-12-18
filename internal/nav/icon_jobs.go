package nav

import (
	"context"
	"crypto/rand"
	"crypto/sha256"
	"database/sql"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"net"
	"net/http"
	"net/url"
	"strings"
	"sync"
	"time"

	"navbargo/internal/siteicon"
)

const (
	defaultIconQueueSize   = 128
	defaultIconConcurrency = 4
	defaultFetchTimeout    = 10 * time.Second
	batchSaveInterval      = 200 * time.Millisecond

	reasonBlocked     = "地址不在公网允许范围或发生重定向"
	reasonChanged     = "书签状态已变化"
	reasonTimeout     = "获取图标超时"
	reasonInvalidURL  = "图标地址无效"
	reasonFetchFailed = "获取或解析图标失败"
	reasonCacheFull   = "图标缓存空间不足"
	reasonWriteFailed = "保存图标缓存失败"
)

var (
	errCandidatesChanged = errors.New("待补全书签已变化，请重新预览")
	errIconServiceDown   = errors.New("后台图标服务未启动")
)

type iconFetcher interface {
	Candidate(bookmarkURL, iconURL string) (string, error)
	Fetch(ctx context.Context, candidate string) ([]byte, error)
}

type siteIconFetcher struct{}

func (siteIconFetcher) Candidate(bookmarkURL, iconURL string) (string, error) {
	return siteicon.Candidate(bookmarkURL, iconURL)
}

func (siteIconFetcher) Fetch(ctx context.Context, candidate string) ([]byte, error) {
	return siteicon.Fetch(ctx, candidate)
}

type iconPreview struct {
	Candidates int    `json:"candidates"`
	Existing   int    `json:"existing"`
	Cleared    int    `json:"cleared"`
	Digest     string `json:"digest"`
}

type iconJob struct {
	ID        string         `json:"id"`
	Status    string         `json:"status"`
	Total     int            `json:"total"`
	Succeeded int            `json:"succeeded"`
	Skipped   int            `json:"skipped"`
	Failed    int            `json:"failed"`
	Reasons   map[string]int `json:"reasons"`
}

func idleIconJob() iconJob {
	return iconJob{
		Status:  "idle",
		Reasons: map[string]int{},
	}
}

func cloneIconJob(job iconJob) iconJob {
	cloned := job
	cloned.Reasons = make(map[string]int, len(job.Reasons))
	for k, v := range job.Reasons {
		cloned.Reasons[k] = v
	}
	return cloned
}

type hostSlot struct {
	ch   chan struct{}
	refs int
}

type iconService struct {
	store        *Store
	fetcher      iconFetcher
	queueSize    int
	concurrency  int
	fetchTimeout time.Duration

	// Lock ordering: jobMu -> mu (never hold jobMu during network fetches or waits).
	jobMu    sync.Mutex
	mu       sync.Mutex
	started  bool
	stopping bool
	ctx      context.Context
	cancel   context.CancelFunc
	queue    chan iconSource
	sem      chan struct{}
	wg       sync.WaitGroup
	active   *iconJob
	lastSave time.Time

	hostMu sync.Mutex
	hosts  map[string]*hostSlot

	// Optional test hook invoked right after persisting the final batch job and
	// before releasing jobMu / exposing the terminal status.
	beforeFinalPublish func(jobID string)
}

func newIconService(store *Store, fetcher iconFetcher) *iconService {
	if fetcher == nil {
		fetcher = siteIconFetcher{}
	}
	return &iconService{
		store:        store,
		fetcher:      fetcher,
		queueSize:    defaultIconQueueSize,
		concurrency:  defaultIconConcurrency,
		fetchTimeout: defaultFetchTimeout,
		sem:          make(chan struct{}, defaultIconConcurrency),
		hosts:        map[string]*hostSlot{},
	}
}

func (s *iconService) start(parent context.Context) error {
	s.mu.Lock()
	if s.started {
		s.mu.Unlock()
		return nil
	}
	s.mu.Unlock()

	if err := s.recoverInterruptedJob(parent); err != nil {
		return err
	}

	s.mu.Lock()
	defer s.mu.Unlock()
	if s.started {
		return nil
	}
	if parent == nil {
		parent = context.Background()
	}
	ctx, cancel := context.WithCancel(parent)
	s.ctx = ctx
	s.cancel = cancel
	if s.queueSize <= 0 {
		s.queueSize = defaultIconQueueSize
	}
	if s.concurrency <= 0 {
		s.concurrency = defaultIconConcurrency
	}
	if s.fetchTimeout <= 0 {
		s.fetchTimeout = defaultFetchTimeout
	}
	s.queue = make(chan iconSource, s.queueSize)
	s.sem = make(chan struct{}, s.concurrency)
	s.started = true
	s.stopping = false

	for range s.concurrency {
		s.wg.Add(1)
		go s.queueWorker(ctx, s.queue)
	}
	return nil
}

func (s *iconService) recoverInterruptedJob(ctx context.Context) error {
	s.jobMu.Lock()
	defer s.jobMu.Unlock()

	payload, err := s.store.loadIconJob(ctx)
	if err != nil || len(payload) == 0 {
		return err
	}
	var job iconJob
	if err := json.Unmarshal(payload, &job); err != nil {
		return err
	}
	if job.Reasons == nil {
		job.Reasons = map[string]int{}
	}
	if job.Status == "running" {
		job.Status = "interrupted"
		updated, err := json.Marshal(job)
		if err != nil {
			return err
		}
		if err := s.store.saveIconJob(ctx, updated); err != nil {
			return err
		}
	}
	s.mu.Lock()
	if s.active == nil {
		copied := cloneIconJob(job)
		s.active = &copied
	}
	s.mu.Unlock()
	return nil
}

func (s *iconService) stop() {
	s.mu.Lock()
	if !s.started {
		s.mu.Unlock()
		return
	}
	s.stopping = true
	cancel := s.cancel
	s.mu.Unlock()

	if cancel != nil {
		cancel()
	}
	s.wg.Wait()

	s.mu.Lock()
	s.started = false
	s.stopping = false
	s.ctx = nil
	s.cancel = nil
	s.queue = nil
	s.mu.Unlock()
}

func (s *iconService) enqueue(src iconSource) {
	s.mu.Lock()
	if !s.started || s.stopping || s.queue == nil {
		s.mu.Unlock()
		return
	}
	queue := s.queue
	s.mu.Unlock()

	select {
	case queue <- src:
	default:
	}
}

func (s *iconService) queueWorker(ctx context.Context, queue <-chan iconSource) {
	defer s.wg.Done()
	for {
		if ctx.Err() != nil {
			return
		}
		select {
		case <-ctx.Done():
			return
		case src := <-queue:
			if ctx.Err() != nil {
				return
			}
			s.processQueued(ctx, src)
		}
	}
}

func (s *iconService) processQueued(ctx context.Context, src iconSource) {
	candidate, err := s.fetcher.Candidate(src.URL, src.Icon)
	if err != nil {
		return
	}
	release, err := s.acquireFetchSlot(ctx, candidateHost(candidate))
	if err != nil {
		return
	}
	ok, err := s.store.iconCurrent(ctx, src)
	if err != nil || !ok {
		release()
		return
	}
	fetchCtx, cancel := context.WithTimeout(ctx, s.timeout())
	png, err := s.fetcher.Fetch(fetchCtx, candidate)
	cancel()
	release()
	if err != nil || ctx.Err() != nil {
		return
	}
	_, _ = s.store.writeIconCache(ctx, src, png, false)
}

func (s *iconService) timeout() time.Duration {
	s.mu.Lock()
	d := s.fetchTimeout
	s.mu.Unlock()
	if d <= 0 {
		return defaultFetchTimeout
	}
	return d
}

func (s *iconService) acquireFetchSlot(ctx context.Context, host string) (func(), error) {
	releaseHost, err := s.acquireHost(ctx, host)
	if err != nil {
		return nil, err
	}
	releaseSem, err := s.acquireSem(ctx)
	if err != nil {
		releaseHost()
		return nil, err
	}
	return func() {
		releaseSem()
		releaseHost()
	}, nil
}

func (s *iconService) acquireHost(ctx context.Context, host string) (func(), error) {
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	s.hostMu.Lock()
	slot := s.hosts[host]
	if slot == nil {
		slot = &hostSlot{ch: make(chan struct{}, 1)}
		s.hosts[host] = slot
	}
	slot.refs++
	s.hostMu.Unlock()

	select {
	case slot.ch <- struct{}{}:
		return func() {
			<-slot.ch
			s.hostMu.Lock()
			slot.refs--
			if slot.refs == 0 {
				delete(s.hosts, host)
			}
			s.hostMu.Unlock()
		}, nil
	case <-ctx.Done():
		s.hostMu.Lock()
		slot.refs--
		if slot.refs == 0 {
			delete(s.hosts, host)
		}
		s.hostMu.Unlock()
		return nil, ctx.Err()
	}
}

func (s *iconService) acquireSem(ctx context.Context) (func(), error) {
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	s.mu.Lock()
	sem := s.sem
	s.mu.Unlock()
	select {
	case sem <- struct{}{}:
		return func() { <-sem }, nil
	case <-ctx.Done():
		return nil, ctx.Err()
	}
}

func candidateHost(candidate string) string {
	u, err := url.Parse(candidate)
	if err != nil || u.Hostname() == "" {
		return candidate
	}
	return strings.ToLower(u.Hostname())
}

func candidateDigest(items []iconSource) string {
	h := sha256.New()
	for _, it := range items {
		fmt.Fprintf(h, "%d:%s\x00%d:%s\x00%d:%s\x00%d:%s\n",
			len(it.ID), it.ID,
			len(it.URL), it.URL,
			len(it.Icon), it.Icon,
			len(it.Generation), it.Generation,
		)
	}
	return hex.EncodeToString(h.Sum(nil))
}

func (s *iconService) preview(ctx context.Context) (iconPreview, error) {
	items, existing, cleared, err := s.store.iconCandidates(ctx)
	if err != nil {
		return iconPreview{}, err
	}
	return iconPreview{
		Candidates: len(items),
		Existing:   existing,
		Cleared:    cleared,
		Digest:     candidateDigest(items),
	}, nil
}

func (s *iconService) currentJob(ctx context.Context) (iconJob, error) {
	s.mu.Lock()
	if s.active != nil {
		job := cloneIconJob(*s.active)
		s.mu.Unlock()
		return job, nil
	}
	s.mu.Unlock()

	payload, err := s.store.loadIconJob(ctx)
	if err != nil {
		return iconJob{}, err
	}
	if len(payload) == 0 {
		return idleIconJob(), nil
	}
	var job iconJob
	if err := json.Unmarshal(payload, &job); err != nil {
		return iconJob{}, err
	}
	if job.Reasons == nil {
		job.Reasons = map[string]int{}
	}
	if job.Status == "running" {
		job.Status = "interrupted"
	}
	return job, nil
}

func (s *iconService) startBatch(ctx context.Context, expectedDigest string) (iconJob, error) {
	s.mu.Lock()
	if s.active != nil && s.active.Status == "running" {
		job := cloneIconJob(*s.active)
		s.mu.Unlock()
		return job, nil
	}
	s.mu.Unlock()

	s.jobMu.Lock()
	defer s.jobMu.Unlock()

	s.mu.Lock()
	if s.active != nil && s.active.Status == "running" {
		job := cloneIconJob(*s.active)
		s.mu.Unlock()
		return job, nil
	}
	if !s.started || s.stopping {
		s.mu.Unlock()
		return iconJob{}, errIconServiceDown
	}
	s.mu.Unlock()

	items, _, _, err := s.store.iconCandidates(ctx)
	if err != nil {
		return iconJob{}, err
	}
	if candidateDigest(items) != expectedDigest {
		return iconJob{}, errCandidatesChanged
	}

	job := iconJob{
		ID:      rand.Text(),
		Status:  "running",
		Total:   len(items),
		Reasons: map[string]int{},
	}
	if len(items) == 0 {
		job.Status = "completed"
	}
	payload, err := json.Marshal(job)
	if err != nil {
		return iconJob{}, err
	}
	if err := s.store.saveIconJob(ctx, payload); err != nil {
		return iconJob{}, err
	}

	s.mu.Lock()
	if !s.started || s.stopping {
		s.mu.Unlock()
		if job.Status == "running" {
			job.Status = "interrupted"
			if interrupted, mErr := json.Marshal(job); mErr == nil {
				saveCtx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
				_ = s.store.saveIconJob(saveCtx, interrupted)
				cancel()
			}
		}
		return iconJob{}, errIconServiceDown
	}
	copied := cloneIconJob(job)
	s.active = &copied
	s.lastSave = time.Now()
	if len(items) > 0 {
		serviceCtx := s.ctx
		s.wg.Add(1)
		s.mu.Unlock()
		go s.runBatch(serviceCtx, job.ID, items)
		return job, nil
	}
	s.mu.Unlock()
	return job, nil
}

type candidateGroup struct {
	candidate string
	host      string
	items     []iconSource
}

func (s *iconService) saveRunningJob(ctx context.Context, jobID string) {
	if ctx.Err() != nil {
		return
	}
	s.jobMu.Lock()
	defer s.jobMu.Unlock()

	s.mu.Lock()
	if s.active == nil || s.active.ID != jobID || s.active.Status != "running" {
		s.mu.Unlock()
		return
	}
	payload, err := json.Marshal(*s.active)
	s.mu.Unlock()
	if err == nil && ctx.Err() == nil {
		_ = s.store.saveIconJob(ctx, payload)
	}
}

func (s *iconService) runBatch(ctx context.Context, jobID string, items []iconSource) {
	defer s.wg.Done()

	record := func(succeeded, skipped, failed int, reason string) {
		var shouldSave bool
		now := time.Now()
		s.mu.Lock()
		if s.active != nil && s.active.ID == jobID {
			s.active.Succeeded += succeeded
			s.active.Skipped += skipped
			s.active.Failed += failed
			if reason != "" {
				if count := skipped + failed; count > 0 {
					s.active.Reasons[reason] += count
				}
			}
			if now.Sub(s.lastSave) >= batchSaveInterval {
				s.lastSave = now
				shouldSave = true
			}
		}
		s.mu.Unlock()
		if shouldSave {
			s.saveRunningJob(ctx, jobID)
		}
	}

	// Static candidate validation & deduplication by canonical URL.
	groupsByURL := make(map[string]*candidateGroup)
	var groups []*candidateGroup
	for _, src := range items {
		if ctx.Err() != nil {
			break
		}
		candidate, err := s.fetcher.Candidate(src.URL, src.Icon)
		if err != nil {
			skipped, reason := classifyCandidateError(err)
			if skipped {
				record(0, 1, 0, reason)
			} else {
				record(0, 0, 1, reason)
			}
			continue
		}
		g := groupsByURL[candidate]
		if g == nil {
			g = &candidateGroup{
				candidate: candidate,
				host:      candidateHost(candidate),
			}
			groupsByURL[candidate] = g
			groups = append(groups, g)
		}
		g.items = append(g.items, src)
	}

	// Partition candidate groups by host so each host runs strictly serially
	// while up to s.concurrency distinct hosts run in parallel without head-of-line blocking.
	if ctx.Err() == nil && len(groups) > 0 {
		byHost := make(map[string][]*candidateGroup)
		var hostOrder []string
		for _, g := range groups {
			if _, exists := byHost[g.host]; !exists {
				hostOrder = append(hostOrder, g.host)
			}
			byHost[g.host] = append(byHost[g.host], g)
		}

		hostCh := make(chan []*candidateGroup, len(hostOrder))
		for _, host := range hostOrder {
			hostCh <- byHost[host]
		}
		close(hostCh)

		workers := s.concurrency
		if workers <= 0 {
			workers = defaultIconConcurrency
		}
		if len(hostOrder) < workers {
			workers = len(hostOrder)
		}

		var workersWG sync.WaitGroup
		for range workers {
			workersWG.Add(1)
			go func() {
				defer workersWG.Done()
				for hostGroups := range hostCh {
					for _, g := range hostGroups {
						if ctx.Err() != nil {
							return
						}
						s.processBatchGroup(ctx, g, record)
					}
				}
			}()
		}
		workersWG.Wait()
	}

	// Serialize final persistence with startBatch so the terminal status is persisted
	// BEFORE it is exposed and an older batch can never overwrite a newer batch.
	finalStatus := "completed"
	if ctx.Err() != nil {
		finalStatus = "interrupted"
	}
	s.jobMu.Lock()
	defer s.jobMu.Unlock()

	s.mu.Lock()
	if s.active == nil || s.active.ID != jobID {
		s.mu.Unlock()
		return
	}
	finalJob := cloneIconJob(*s.active)
	finalJob.Status = finalStatus
	s.mu.Unlock()

	if payload, err := json.Marshal(finalJob); err == nil {
		saveCtx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
		_ = s.store.saveIconJob(saveCtx, payload)
		cancel()
	}
	if hook := s.beforeFinalPublish; hook != nil {
		hook(jobID)
	}

	s.mu.Lock()
	if s.active != nil && s.active.ID == jobID {
		s.active.Status = finalStatus
	}
	s.mu.Unlock()
}

func (s *iconService) processBatchGroup(
	ctx context.Context,
	g *candidateGroup,
	record func(succeeded, skipped, failed int, reason string),
) {
	if ctx.Err() != nil {
		return
	}
	release, err := s.acquireFetchSlot(ctx, g.host)
	if err != nil {
		return
	}

	// Verify current status only after acquiring host lock & concurrency slot,
	// immediately before Fetch, so items cleared/deleted while queued never hit the site.
	active := make([]iconSource, 0, len(g.items))
	for _, src := range g.items {
		if ctx.Err() != nil {
			release()
			return
		}
		ok, err := s.store.iconCurrent(ctx, src)
		if err != nil {
			if ctx.Err() != nil {
				release()
				return
			}
			record(0, 0, 1, reasonWriteFailed)
			continue
		}
		if !ok {
			record(0, 1, 0, reasonChanged)
			continue
		}
		active = append(active, src)
	}
	if len(active) == 0 || ctx.Err() != nil {
		release()
		return
	}

	fetchCtx, cancel := context.WithTimeout(ctx, s.timeout())
	png, fetchErr := s.fetcher.Fetch(fetchCtx, g.candidate)
	cancel()
	release()

	if ctx.Err() != nil {
		return
	}
	if fetchErr != nil {
		skipped, reason := classifyFetchError(fetchErr)
		if skipped {
			record(0, len(active), 0, reason)
		} else {
			record(0, 0, len(active), reason)
		}
		return
	}

	for _, src := range active {
		if ctx.Err() != nil {
			return
		}
		version, writeErr := s.store.writeIconCache(ctx, src, png, false)
		if ctx.Err() != nil {
			return
		}
		if writeErr != nil {
			record(0, 0, 1, classifyWriteError(writeErr))
			continue
		}
		if version == "" {
			record(0, 1, 0, reasonChanged)
			continue
		}
		record(1, 0, 0, "")
	}
}

func (s *iconService) refresh(reqCtx context.Context, id string, revision int64) (string, int, string, error) {
	if !recordID.MatchString(id) {
		return "", http.StatusUnprocessableEntity, "书签标识无效", nil
	}

	s.mu.Lock()
	if !s.started || s.stopping || s.ctx == nil {
		s.mu.Unlock()
		return "", http.StatusServiceUnavailable, errIconServiceDown.Error(), nil
	}
	serviceCtx := s.ctx
	timeout := s.fetchTimeout
	if timeout <= 0 {
		timeout = defaultFetchTimeout
	}
	s.wg.Add(1)
	s.mu.Unlock()
	defer s.wg.Done()

	baseCtx, cancelBase := mergeCancel(reqCtx, serviceCtx)
	defer cancelBase()

	src, err := s.store.startIconRefresh(baseCtx, id, revision)
	if err != nil {
		if baseCtx.Err() != nil {
			return "", http.StatusServiceUnavailable, "取图已取消", nil
		}
		if errors.Is(err, sql.ErrNoRows) {
			return "", http.StatusNotFound, "书签不存在", nil
		}
		return "", 0, "", err
	}
	candidate, err := s.fetcher.Candidate(src.URL, src.Icon)
	if err != nil {
		_, reason := classifyCandidateError(err)
		return "", http.StatusUnprocessableEntity, reason, nil
	}

	// Bound total refresh duration including waiting for host lock, concurrency slot, check, and fetch.
	opCtx, cancelOp := context.WithTimeout(baseCtx, timeout)
	defer cancelOp()

	release, err := s.acquireFetchSlot(opCtx, candidateHost(candidate))
	if err != nil {
		if baseCtx.Err() != nil {
			return "", http.StatusServiceUnavailable, "取图已取消", nil
		}
		if isTimeoutError(err) || errors.Is(opCtx.Err(), context.DeadlineExceeded) {
			return "", http.StatusGatewayTimeout, reasonTimeout, nil
		}
		return "", http.StatusServiceUnavailable, "取图已取消", nil
	}
	ok, err := s.store.iconCurrent(opCtx, src)
	if err != nil {
		release()
		if baseCtx.Err() != nil {
			return "", http.StatusServiceUnavailable, "取图已取消", nil
		}
		if isTimeoutError(err) || errors.Is(opCtx.Err(), context.DeadlineExceeded) {
			return "", http.StatusGatewayTimeout, reasonTimeout, nil
		}
		return "", 0, "", err
	}
	if !ok {
		release()
		return "", http.StatusConflict, "书签状态已变化，请刷新后重试", nil
	}
	png, fetchErr := s.fetcher.Fetch(opCtx, candidate)
	release()

	if fetchErr != nil {
		if baseCtx.Err() != nil {
			return "", http.StatusServiceUnavailable, "取图已取消", nil
		}
		if errors.Is(fetchErr, siteicon.ErrBlocked) {
			return "", http.StatusUnprocessableEntity, reasonBlocked, nil
		}
		if isTimeoutError(fetchErr) || errors.Is(opCtx.Err(), context.DeadlineExceeded) {
			return "", http.StatusGatewayTimeout, reasonTimeout, nil
		}
		return "", http.StatusBadGateway, reasonFetchFailed, nil
	}

	version, err := s.store.writeIconCache(baseCtx, src, png, true)
	if err != nil {
		if baseCtx.Err() != nil {
			return "", http.StatusServiceUnavailable, "取图已取消", nil
		}
		var invalid invalidLibrary
		if errors.As(err, &invalid) {
			return "", http.StatusUnprocessableEntity, invalid.Error(), nil
		}
		if isCacheFullError(err) {
			return "", http.StatusUnprocessableEntity, reasonCacheFull, nil
		}
		return "", 0, "", err
	}
	if version == "" {
		return "", http.StatusConflict, "书签状态已变化，未覆盖当前图标", nil
	}
	return version, http.StatusOK, "", nil
}

func mergeCancel(parent, other context.Context) (context.Context, context.CancelFunc) {
	ctx, cancel := context.WithCancel(parent)
	if other == nil {
		return ctx, cancel
	}
	stop := context.AfterFunc(other, cancel)
	return ctx, func() {
		stop()
		cancel()
	}
}

func classifyCandidateError(err error) (skipped bool, reason string) {
	if errors.Is(err, siteicon.ErrBlocked) {
		return true, reasonBlocked
	}
	return false, reasonInvalidURL
}

func classifyFetchError(err error) (skipped bool, reason string) {
	if errors.Is(err, siteicon.ErrBlocked) {
		return true, reasonBlocked
	}
	if isTimeoutError(err) {
		return false, reasonTimeout
	}
	return false, reasonFetchFailed
}

func isTimeoutError(err error) bool {
	if errors.Is(err, context.DeadlineExceeded) {
		return true
	}
	var netErr net.Error
	return errors.As(err, &netErr) && netErr.Timeout()
}

func isCacheFullError(err error) bool {
	if err == nil {
		return false
	}
	msg := err.Error()
	return strings.Contains(msg, "容量") || strings.Contains(msg, "空间")
}

func classifyWriteError(err error) string {
	if isCacheFullError(err) {
		return reasonCacheFull
	}
	var invalid invalidLibrary
	if errors.As(err, &invalid) {
		return invalid.Error()
	}
	return reasonWriteFailed
}

func (app *App) queueIcon(src *iconSource) {
	if app == nil || app.icons == nil || src == nil {
		return
	}
	app.icons.enqueue(*src)
}

func (app *App) previewIconJob(w http.ResponseWriter, r *http.Request, _ ownerSession) {
	preview, err := app.icons.preview(r.Context())
	if err != nil {
		fail(w, err)
		return
	}
	writeJSON(w, http.StatusOK, preview)
}

func (app *App) startIconJob(w http.ResponseWriter, r *http.Request, _ ownerSession) {
	var req struct {
		Digest string `json:"digest"`
	}
	if !readJSON(w, r, &req, 4096) {
		return
	}
	if strings.TrimSpace(req.Digest) == "" {
		problem(w, http.StatusBadRequest, "缺少预览摘要")
		return
	}
	job, err := app.icons.startBatch(r.Context(), req.Digest)
	if err != nil {
		switch {
		case errors.Is(err, errCandidatesChanged):
			problem(w, http.StatusConflict, err.Error())
		case errors.Is(err, errIconServiceDown):
			problem(w, http.StatusServiceUnavailable, err.Error())
		default:
			fail(w, err)
		}
		return
	}
	writeJSON(w, http.StatusOK, job)
}

func (app *App) currentIconJob(w http.ResponseWriter, r *http.Request, _ ownerSession) {
	job, err := app.icons.currentJob(r.Context())
	if err != nil {
		fail(w, err)
		return
	}
	writeJSON(w, http.StatusOK, job)
}

func (app *App) refreshIcon(w http.ResponseWriter, r *http.Request, _ ownerSession) {
	var req struct {
		Revision *int64 `json:"revision"`
	}
	if !readJSON(w, r, &req, 4096) {
		return
	}
	if req.Revision == nil {
		problem(w, http.StatusBadRequest, "缺少收藏版本")
		return
	}
	version, status, msg, err := app.icons.refresh(r.Context(), r.PathValue("id"), *req.Revision)
	if err != nil {
		fail(w, err)
		return
	}
	if status != http.StatusOK {
		problem(w, status, msg)
		return
	}
	writeJSON(w, http.StatusOK, map[string]string{"iconVersion": version})
}
