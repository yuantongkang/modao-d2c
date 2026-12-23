package modao

import (
	"bufio"
	"context"
	"fmt"
	"io"
	"os/exec"
	"sync"
	"sync/atomic"
	"time"
)

// NativeRenderRequest specifies a single zero-browser FusionCore GPU export.
type NativeRenderRequest struct {
	FileKey           string
	DocPath           string
	GUID              string
	Format            string // png | jpg | svg
	Scale             float64
	OutPath           string
	ImageHashes       []string
	FontFamilies      []string
	ContentOnly       bool
	UseAbsoluteBounds bool
	Offline           bool
}

// NativeRenderResult returns pixel/byte metrics from render_worker.mjs.
type NativeRenderResult struct {
	GUID         string `json:"guid"`
	Format       string `json:"format"`
	Width        int    `json:"width"`
	Height       int    `json:"height"`
	Bytes        int64  `json:"bytes"`
	Tiles        int    `json:"tiles"`
	ImagesLoaded int    `json:"imagesLoaded"`
	ExportMS     int64  `json:"exportMs"`
	BootMS       int64  `json:"bootMs,omitempty"`
	WarmHit      bool   `json:"warmHit"`
	Renderer     string `json:"renderer,omitempty"`
}

// NativeRendererStatus summarizes warm zero-browser GPU workers for daemon status.
type NativeRendererStatus struct {
	Available   bool     `json:"available"`
	Renderer    string   `json:"renderer,omitempty"`
	WarmWorkers []string `json:"warmWorkers,omitempty"`
	WASMHash    string   `json:"wasmHash,omitempty"`
}

type nativeWorker struct {
	mu           sync.Mutex
	docKey       string
	fileKey      string
	docPath      string
	renderer     string
	cmd          *exec.Cmd
	stdin        io.WriteCloser
	stdout       *bufio.Reader
	stderr       *cappedBuffer
	nextID       atomic.Int64
	lastUsedUnix atomic.Int64
	dead         atomic.Bool
}

func (w *nativeWorker) isDead() bool {
	return w == nil || w.dead.Load()
}

func (w *nativeWorker) markDead() {
	if w != nil {
		w.dead.Store(true)
	}
}

func (w *nativeWorker) touch(now time.Time) {
	if w != nil {
		w.lastUsedUnix.Store(now.UnixNano())
	}
}

func (w *nativeWorker) lastUsedTime() time.Time {
	if w == nil {
		return time.Time{}
	}
	ns := w.lastUsedUnix.Load()
	if ns == 0 {
		return time.Time{}
	}
	return time.Unix(0, ns)
}

type nativeWorkerBoot struct {
	done   chan struct{}
	worker *nativeWorker
	bootMS int64
	err    error
}

// NativeRenderPool manages warm zero-browser FusionCore Metal-GL worker processes.
type NativeRenderPool struct {
	mu       sync.Mutex
	config   Config
	assets   NativeGLAssets
	workers  map[string]*nativeWorker
	inflight map[string]*nativeWorkerBoot
	renderer string
	wasmHash string
	closed   bool
}

// NewNativeRenderPool initializes a zero-browser GPU render pool if supported on this host.
func NewNativeRenderPool(config Config) (*NativeRenderPool, error) {
	assets, err := ResolveNativeGLAssets(config)
	if err != nil {
		return nil, err
	}
	return &NativeRenderPool{
		config:   config,
		assets:   assets,
		workers:  make(map[string]*nativeWorker),
		inflight: make(map[string]*nativeWorkerBoot),
	}, nil
}

// Status reports live warm workers without touching Chrome.
func (p *NativeRenderPool) Status() NativeRendererStatus {
	if p == nil {
		return NativeRendererStatus{Available: false}
	}
	p.mu.Lock()
	defer p.mu.Unlock()
	keys := make([]string, 0, len(p.workers))
	for k, w := range p.workers {
		if !w.isDead() {
			keys = append(keys, k)
		}
	}
	return NativeRendererStatus{
		Available:   true,
		Renderer:    p.renderer,
		WarmWorkers: keys,
		WASMHash:    p.wasmHash,
	}
}

// Close gracefully terminates all warm native render workers.
func (p *NativeRenderPool) Close() {
	if p == nil {
		return
	}
	p.mu.Lock()
	p.closed = true
	ws := make([]*nativeWorker, 0, len(p.workers))
	for k, w := range p.workers {
		ws = append(ws, w)
		delete(p.workers, k)
	}
	p.mu.Unlock()
	for _, w := range ws {
		w.shutdown()
	}
}

// WarmUp pre-boots a FusionCore.wasm worker for (fileKey, docPath) so subsequent
// RenderLayer calls hit an already-loaded warm worker with 0ms boot latency.
func (p *NativeRenderPool) WarmUp(ctx context.Context, fileKey, docPath string, offline bool, log io.Writer) error {
	if p == nil {
		return nil
	}
	_, _, _, err := p.acquireWorker(ctx, fileKey, docPath, offline, log)
	return err
}

func (p *NativeRenderPool) acquireWorker(ctx context.Context, fileKey, docPath string, offline bool, log io.Writer) (*nativeWorker, bool, int64, error) {
	docKey := fileKey + "|" + docPath
	for {
		p.mu.Lock()
		if p.closed {
			p.mu.Unlock()
			return nil, false, 0, fmt.Errorf("原生渲染池已关闭")
		}
		// Evict dead or idle workers first.
		now := time.Now()
		for k, w := range p.workers {
			if w.isDead() || now.Sub(w.lastUsedTime()) > nativeWorkerIdleTTL {
				delete(p.workers, k)
				go w.shutdown()
			}
		}
		if w, ok := p.workers[docKey]; ok && !w.isDead() {
			w.touch(now)
			p.mu.Unlock()
			return w, true, 0, nil
		}
		// Singleflight: if another goroutine is already booting this docKey, wait for it
		// instead of spawning and leaking a duplicate Node+WASM process.
		if inflight, ok := p.inflight[docKey]; ok {
			p.mu.Unlock()
			select {
			case <-ctx.Done():
				return nil, false, 0, ctx.Err()
			case <-inflight.done:
				if inflight.err != nil {
					return nil, false, 0, inflight.err
				}
				if inflight.worker != nil && !inflight.worker.isDead() {
					inflight.worker.touch(time.Now())
					return inflight.worker, true, 0, nil
				}
				// Retry if the shared boot worker already died.
				continue
			}
		}
		// Evict oldest worker if pool is at capacity.
		if len(p.workers) >= maxNativeWorkers {
			var oldestKey string
			var oldestTime time.Time
			for k, w := range p.workers {
				lu := w.lastUsedTime()
				if oldestKey == "" || lu.Before(oldestTime) {
					oldestKey, oldestTime = k, lu
				}
			}
			if oldestKey != "" {
				evicted := p.workers[oldestKey]
				delete(p.workers, oldestKey)
				go evicted.shutdown()
			}
		}
		boot := &nativeWorkerBoot{done: make(chan struct{})}
		if p.inflight == nil {
			p.inflight = make(map[string]*nativeWorkerBoot)
		}
		p.inflight[docKey] = boot
		p.mu.Unlock()

		var (
			bundle       FusionCoreBundle
			bundleErr    error
			defaultFonts DefaultFontBundle
			prepWG       sync.WaitGroup
		)
		prepWG.Add(2)
		go func() {
			defer prepWG.Done()
			bundle, bundleErr = EnsureFusionCoreWASM(ctx, p.config, offline, log)
		}()
		go func() {
			defer prepWG.Done()
			defaultFonts = EnsureDefaultFonts(ctx, p.config, offline)
		}()
		prepWG.Wait()

		var (
			w      *nativeWorker
			bootMS int64
			err    error
		)
		if bundleErr != nil {
			err = bundleErr
		} else {
			w, bootMS, err = spawnNativeWorker(ctx, p.assets, bundle, defaultFonts, fileKey, docPath)
		}

		p.mu.Lock()
		delete(p.inflight, docKey)
		if err != nil {
			boot.err = err
			close(boot.done)
			p.mu.Unlock()
			return nil, false, 0, err
		}
		if p.closed {
			boot.err = fmt.Errorf("原生渲染池已关闭")
			close(boot.done)
			p.mu.Unlock()
			w.shutdown()
			return nil, false, 0, boot.err
		}
		if w.renderer != "" {
			p.renderer = w.renderer
		}
		if bundle.Hash != "" {
			p.wasmHash = bundle.Hash
		}
		p.workers[docKey] = w
		boot.worker = w
		boot.bootMS = bootMS
		close(boot.done)
		p.mu.Unlock()
		return w, false, bootMS, nil
	}
}

func (p *NativeRenderPool) evictIfDead(w *nativeWorker) {
	if p == nil || w == nil || !w.isDead() {
		return
	}
	p.mu.Lock()
	if cur, ok := p.workers[w.docKey]; ok && cur == w {
		delete(p.workers, w.docKey)
	}
	p.mu.Unlock()
}
