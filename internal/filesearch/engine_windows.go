//go:build windows

package filesearch

import (
	"context"
	"errors"
	"sync"
	"time"
)

// SearchResult wraps a file search response with source metadata.
type SearchResult struct {
	SearchResp
	UsingFallback bool
}

// Engine unifies the privileged Rust `snipglyph-idx` NTFS service with an
// automatic non-admin portable FallbackIndex when the service isn't installed.
type Engine struct {
	client   *Client
	fallback *FallbackIndex
	mainExe  string

	mu            sync.Mutex
	probeMu       sync.Mutex
	opts          SearchOptions
	useService    bool
	serviceOnline bool
	lastProbe     time.Time
}

func NewEngine(mainExe string, extraFolders []string) *Engine {
	return &Engine{
		client:     NewClient(),
		fallback:   NewFallbackIndex(extraFolders),
		mainExe:    mainExe,
		useService: true,
		opts:       SearchOptions{Pinyin: true},
	}
}

// SearchOptions are user preferences applied to every search.
type SearchOptions struct {
	HideHidden bool
	HideSystem bool
	Pinyin     bool
	// Exclude lists folders whose contents never show up.
	Exclude []string
}

// SetSearchOptions replaces the preferences applied to every search.
func (e *Engine) SetSearchOptions(o SearchOptions) {
	o.Exclude = append([]string(nil), o.Exclude...)
	e.mu.Lock()
	e.opts = o
	e.mu.Unlock()
}

// applyOptions folds the user preferences into a request.
func (e *Engine) applyOptions(req *SearchReq) {
	e.mu.Lock()
	o := e.opts
	e.mu.Unlock()
	if o.HideHidden {
		req.Flags |= SearchHideHidden
	}
	if o.HideSystem {
		req.Flags |= SearchHideSystem
	}
	if o.Pinyin {
		req.Flags |= SearchPinyin
	}
	if len(o.Exclude) > 0 {
		req.Exclude = append(append([]string(nil), req.Exclude...), o.Exclude...)
	}
}

// SetUseService toggles whether to query the privileged NTFS service or stick to portable fallback.
func (e *Engine) SetUseService(on bool) {
	e.mu.Lock()
	changed := e.useService != on
	e.useService = on
	if on {
		e.lastProbe = time.Time{}
	} else {
		e.serviceOnline = false
	}
	e.mu.Unlock()
	if changed && !on {
		e.fallback.StartAsync()
	}
}

func (e *Engine) UseService() bool {
	e.mu.Lock()
	defer e.mu.Unlock()
	return e.useService
}

// StartAsync probes the index service and warms the fallback index if needed.
func (e *Engine) StartAsync() {
	if HasEmbeddedIndexService() {
		go sweepIdxStaging()
	}
	go func() {
		if !e.UseService() {
			e.fallback.StartAsync()
			return
		}
		ctx, cancel := context.WithTimeout(context.Background(), 500*time.Millisecond)
		err := e.client.Ping(ctx)
		cancel()

		e.mu.Lock()
		e.serviceOnline = (err == nil) && e.useService
		e.lastProbe = time.Now()
		online := e.serviceOnline
		e.mu.Unlock()

		if online {
			e.fallback.Clear()
		} else {
			e.fallback.StartAsync()
		}
	}()
}

func (e *Engine) Close() {
	e.fallback.Close()
	e.client.Close()
}

func (e *Engine) ServiceOnline() bool {
	e.mu.Lock()
	if !e.useService {
		e.mu.Unlock()
		return false
	}
	online := e.serviceOnline
	stale := time.Since(e.lastProbe) > 5*time.Second
	e.mu.Unlock()

	if !online && stale {
		e.probeMu.Lock()
		defer e.probeMu.Unlock()
		// Re-check inside probeMu so concurrent callers coalesce into a single ping.
		e.mu.Lock()
		if !e.useService {
			e.mu.Unlock()
			return false
		}
		if e.serviceOnline || time.Since(e.lastProbe) <= 5*time.Second {
			online = e.serviceOnline
			e.mu.Unlock()
			return online
		}
		e.mu.Unlock()

		ctx, cancel := context.WithTimeout(context.Background(), 250*time.Millisecond)
		err := e.client.Ping(ctx)
		cancel()
		e.mu.Lock()
		e.serviceOnline = (err == nil) && e.useService
		e.lastProbe = time.Now()
		online = e.serviceOnline
		e.mu.Unlock()
		if online {
			// Reclaim fallback RAM once service is confirmed online.
			e.fallback.Clear()
		}
	}
	return online
}

// ForceProbe immediately re-checks whether the background NTFS index service is reachable.
func (e *Engine) ForceProbe() bool {
	e.mu.Lock()
	e.lastProbe = time.Time{}
	e.mu.Unlock()
	return e.ServiceOnline()
}

func (e *Engine) ServiceExePath() string {
	return FindIndexServiceExe(e.mainExe)
}

func (e *Engine) ServiceExeReady() bool {
	return HasInstallableServiceBinary(e.mainExe)
}

func (e *Engine) ServiceUninstallReady() bool {
	return HasUninstallableServiceBinary(e.mainExe)
}

func (e *Engine) InstallService() error {
	return installServiceForMain(e.mainExe)
}

func (e *Engine) UninstallService() error {
	err := uninstallServiceForMain(e.mainExe)
	e.mu.Lock()
	e.serviceOnline = false
	e.lastProbe = time.Time{}
	e.mu.Unlock()
	return err
}

func (e *Engine) Status(ctx context.Context) (StatusResp, bool, error) {
	if e.ServiceOnline() {
		st, err := e.client.Status(ctx)
		if err == nil {
			return st, false, nil
		}
		// Never treat caller context timeout/cancel as service death!
		if ctx.Err() != nil {
			return StatusResp{}, false, ctx.Err()
		}
		e.mu.Lock()
		e.serviceOnline = false
		e.lastProbe = time.Now()
		e.mu.Unlock()
	}
	cnt, scanning := e.fallback.Stats()
	state := SyncInSync
	if scanning {
		state = SyncBuilding
	}
	return StatusResp{
		SyncState:    state,
		TotalEntries: uint64(cnt),
	}, true, nil
}

func (e *Engine) Search(ctx context.Context, req SearchReq) (SearchResult, error) {
	e.applyOptions(&req)
	if rest, needles := splitContentTerms(req.Query); len(needles) > 0 {
		req.Query = rest
		return e.searchContent(ctx, req, needles)
	}
	return e.searchNames(ctx, req)
}

// ErrWatchUnsupported reports results that cannot follow changes: the fallback index,
// content: queries, or results without a change sequence number.
var ErrWatchUnsupported = errors.New("live updates need the index service")

// Watch waits until an entry matching req's results changes after since (a
// SearchResp.ChangeSeq), or the timeout passes.
func (e *Engine) Watch(ctx context.Context, req SearchReq, since uint64, timeout time.Duration) (WatchResp, error) {
	e.applyOptions(&req)
	if _, needles := splitContentTerms(req.Query); len(needles) > 0 || since == 0 {
		return WatchResp{}, ErrWatchUnsupported
	}
	if !e.ServiceOnline() {
		return WatchResp{}, ErrServiceUnavailable
	}
	ctx, cancel := context.WithTimeout(ctx, timeout+5*time.Second)
	defer cancel()
	return e.client.Watch(ctx, WatchReq{Since: since, TimeoutMs: uint32(timeout.Milliseconds()), Search: req})
}

// searchNames runs a name query on the index service, or the fallback index without it.
func (e *Engine) searchNames(ctx context.Context, req SearchReq) (SearchResult, error) {
	if e.ServiceOnline() {
		resp, err := e.client.Search(ctx, req)
		if err == nil {
			return SearchResult{SearchResp: resp, UsingFallback: false}, nil
		}
		if ctx.Err() != nil {
			return SearchResult{}, ctx.Err()
		}
		e.mu.Lock()
		e.serviceOnline = false
		e.lastProbe = time.Now()
		e.mu.Unlock()
		e.fallback.StartAsync()
	}

	if cnt, scanning := e.fallback.Stats(); cnt == 0 && !scanning {
		e.fallback.StartAsync()
	}
	resp := e.fallback.Search(req)
	return SearchResult{SearchResp: resp, UsingFallback: true}, nil
}

func (e *Engine) UpdateFallbackFolders(folders []string) {
	e.fallback.SetFolders(folders)
	if !e.ServiceOnline() {
		e.fallback.StartAsync()
	}
}
