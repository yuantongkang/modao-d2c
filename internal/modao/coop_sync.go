package modao

import (
	"context"
	"encoding/base64"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"sync"
	"time"

	"github.com/gorilla/websocket"

	"github.com/yuantongkang/modao-d2c/internal/securefs"
	"github.com/yuantongkang/modao-d2c/internal/session"
)

// ZeroBrowserDocResult holds a decoded zero-browser Modao document along with
// live revision metadata and timing diagnostics.
type ZeroBrowserDocResult struct {
	Doc       *KiwiDoc
	Revision  DocumentRevision
	CacheHit  bool
	MemHit    bool
	FetchMS   int64
	DecodeMS  int64
	TotalMS   int64
	RawBytes  int
	CachePath string
}

type ZeroBrowserDocOptions struct {
	index         *sliceDecodeIndex
	Scope         *KiwiScope
	NoCache       bool
	Offline       bool
	Transient     bool
	PixOrigin     string
	ModOrigin     string
	PrecheckedRev *DocumentRevision
}

type memDocEntry struct {
	key      string
	doc      *KiwiDoc
	rawBytes int
	lastUsed time.Time
}

var (
	memDocMu    sync.Mutex
	memDocCache = map[string]*memDocEntry{}
)

const (
	maxMemDocs            = 4
	maxDiskRevsPerFileKey = 4
)

func getMemDoc(key string) (*KiwiDoc, int, bool) {
	memDocMu.Lock()
	defer memDocMu.Unlock()
	if ent, ok := memDocCache[key]; ok && ent.doc != nil {
		ent.lastUsed = time.Now()
		return ent.doc, ent.rawBytes, true
	}
	return nil, 0, false
}

func putMemDoc(key string, doc *KiwiDoc, rawBytes int) {
	if key == "" || doc == nil {
		return
	}
	memDocMu.Lock()
	defer memDocMu.Unlock()
	if len(memDocCache) >= maxMemDocs {
		var oldestKey string
		var oldest time.Time
		for k, v := range memDocCache {
			if oldestKey == "" || v.lastUsed.Before(oldest) {
				oldestKey, oldest = k, v.lastUsed
			}
		}
		if oldestKey != "" {
			delete(memDocCache, oldestKey)
		}
	}
	memDocCache[key] = &memDocEntry{key: key, doc: doc, rawBytes: rawBytes, lastUsed: time.Now()}
}

func findMemoizedDoc(opts ZeroBrowserDocOptions, key string) (*KiwiDoc, int, bool) {
	if opts.Transient || opts.NoCache {
		return nil, 0, false
	}
	return getMemDoc(key)
}

func memoizeDoc(opts ZeroBrowserDocOptions, key string, doc *KiwiDoc, rawBytes int) {
	if !opts.Transient && !opts.NoCache {
		putMemDoc(key, doc, rawBytes)
	}
}

func docMemKey(config Config, rev DocumentRevision) string {
	return filepath.Clean(docBinaryCacheDir(config)) + "|" + rev.FileKey + "|" + rev.RevisionKey
}

func docBinaryCacheDir(config Config) string {
	home := strings.TrimSpace(config.Paths.Home)
	if home == "" {
		home = filepath.Dir(filepath.Dir(config.Paths.Session))
	}
	return filepath.Join(home, "cache", "docs")
}

func docBinaryCachePath(config Config, fileKey, revisionKey string) string {
	revShort := revisionKey
	if len(revShort) > 16 {
		revShort = revShort[:16]
	}
	return filepath.Join(docBinaryCacheDir(config), SafeName(fileKey)+"--"+SafeName(revShort)+".pixkw")
}

func pruneOldDocCacheFiles(dir, fileKey string) {
	prefix := SafeName(fileKey) + "--"
	entries, err := os.ReadDir(dir)
	if err != nil {
		return
	}
	type item struct {
		path string
		mod  time.Time
	}
	var matching []item
	for _, e := range entries {
		if e.IsDir() || !strings.HasPrefix(e.Name(), prefix) || !strings.HasSuffix(e.Name(), ".pixkw") {
			continue
		}
		// Never prune historical version files (tagged --ver-).
		if strings.Contains(e.Name(), "--ver-") {
			continue
		}
		if info, err := e.Info(); err == nil {
			matching = append(matching, item{path: filepath.Join(dir, e.Name()), mod: info.ModTime()})
		}
	}
	if len(matching) <= maxDiskRevsPerFileKey {
		return
	}
	sort.Slice(matching, func(i, j int) bool { return matching[i].mod.After(matching[j].mod) })
	for _, old := range matching[maxDiskRevsPerFileKey:] {
		_ = os.Remove(old.path)
	}
}

// FetchDocumentZeroBrowser fetches the full Modao FIC_DOCUMENT without launching Chrome:
//  1. Resolves live (fileKey, object_point, wsToken) via /api/pix/file/<key>/access (~150-300ms).
//  2. Checks process-wide RAM cache (<1ms) and version-pinned local .pixkw disk cache (~60ms decode).
//  3. On miss, streams FIC_DOCUMENT directly over wss://ps.modao.cc/ws/coop (~1.6-2.4s for the entire doc)
//     and persists the compressed ZSTD blob to 0600 disk cache keyed by RevisionKey.
func FetchDocumentZeroBrowser(
	ctx context.Context,
	config Config,
	auth *session.Document,
	shareURL string,
	opts ZeroBrowserDocOptions,
) (*ZeroBrowserDocResult, error) {
	started := time.Now()
	if strings.TrimSpace(shareURL) == "" {
		shareURL = config.Browser.ShareURL
	}
	if auth == nil {
		loaded, err := LoadAuth(config)
		if err != nil {
			return nil, fmt.Errorf("读取墨刀登录态失败：%w", err)
		}
		auth = loaded
	}
	if err := auth.Validate(SessionPolicy(config)); err != nil {
		return nil, err
	}

	fc := DefaultFreshnessClient()
	if opts.ModOrigin != "" {
		fc.ModaoOrigin = opts.ModOrigin
	}
	if opts.PixOrigin != "" {
		fc.PixOrigin = opts.PixOrigin
	}

	// Offline mode: reuse most recent local cached .pixkw for the fileKey without network.
	if opts.Offline {
		raw, path, rev, err := offlineDocumentSnapshot(config, shareURL)
		if err != nil {
			return nil, err
		}
		memKey := docMemKey(config, rev)
		if doc, n, hit := findMemoizedDoc(opts, memKey); hit {
			return &ZeroBrowserDocResult{
				Doc: doc, Revision: rev,
				CacheHit: true, MemHit: true, RawBytes: n, CachePath: path,
				TotalMS: time.Since(started).Milliseconds(),
			}, nil
		}
		tDec := time.Now()
		schema, err := loadSchemaForDoc(ctx, config, "")
		if err != nil {
			return nil, fmt.Errorf("加载 Kiwi schema 失败：%w", err)
		}
		doc, err := decodeScopedDoc(config, schema, raw, rev, opts)
		if err != nil {
			return nil, fmt.Errorf("解码 FIC_DOCUMENT 失败：%w", err)
		}
		memoizeDoc(opts, memKey, doc, len(raw))
		return &ZeroBrowserDocResult{
			Doc: doc, Revision: rev, CacheHit: true,
			RawBytes: len(raw), CachePath: path,
			DecodeMS: time.Since(tDec).Milliseconds(),
			TotalMS:  time.Since(started).Milliseconds(),
		}, nil
	}

	var rev DocumentRevision
	if opts.PrecheckedRev != nil && opts.PrecheckedRev.Cacheable() {
		rev = *opts.PrecheckedRev
	} else {
		var err error
		rev, err = fc.Check(ctx, config, auth, shareURL)
		if err != nil {
			return nil, err
		}
	}
	cachePath := docBinaryCachePath(config, rev.FileKey, rev.RevisionKey)
	memKey := docMemKey(config, rev)

	if !opts.NoCache {
		// Fast path 1: Process-wide RAM LRU cache (<1ms decode!).
		if doc, n, hit := findMemoizedDoc(opts, memKey); hit {
			return &ZeroBrowserDocResult{
				Doc: doc, Revision: rev, CacheHit: true, MemHit: true,
				RawBytes: n, CachePath: cachePath,
				TotalMS: time.Since(started).Milliseconds(),
			}, nil
		}
		// Fast path 2: Version-pinned local .pixkw disk cache (~60ms ZSTD+Kiwi decode!).
		if raw, readErr := os.ReadFile(cachePath); readErr == nil && len(raw) > 32 {
			tDec := time.Now()
			schema, _ := loadSchemaForDoc(ctx, config, "")
			doc, decErr := decodeScopedDoc(config, schema, raw, rev, opts)
			if decErr == nil && len(doc.Nodes) > 0 {
				memoizeDoc(opts, memKey, doc, len(raw))
				return &ZeroBrowserDocResult{
					Doc: doc, Revision: rev, CacheHit: true,
					RawBytes: len(raw), CachePath: cachePath,
					DecodeMS: time.Since(tDec).Milliseconds(),
					TotalMS:  time.Since(started).Milliseconds(),
				}, nil
			}
		}
	}

	// Live WebSocket FIC_DOCUMENT sync!
	tFetch := time.Now()
	wsToken := strings.TrimSpace(rev.wsToken)
	if wsToken == "" {
		// Re-query /access directly if token was not populated.
		freshRev, tokErr := fc.Check(ctx, config, auth, shareURL)
		if tokErr != nil {
			return nil, tokErr
		}
		rev = freshRev
		cachePath = docBinaryCachePath(config, rev.FileKey, rev.RevisionKey)
		memKey = docMemKey(config, rev)
		wsToken = strings.TrimSpace(rev.wsToken)
	}
	if wsToken == "" {
		return nil, fmt.Errorf("file/access 未返回 WebSocket token，无法零浏览器拉取文档")
	}

	pixOrigin := strings.TrimRight(fc.PixOrigin, "/")
	rawDoc, schema, err := downloadDocViaCoopWS(ctx, config, auth, pixOrigin, rev.FileKey, wsToken)
	if err != nil {
		return nil, err
	}
	fetchMS := time.Since(tFetch).Milliseconds()

	tDec := time.Now()
	doc, err := decodeScopedDoc(config, schema, rawDoc, rev, opts)
	if err != nil {
		return nil, fmt.Errorf("解码 FIC_DOCUMENT 失败：%w", err)
	}
	decodeMS := time.Since(tDec).Milliseconds()

	// Persist version-pinned compressed blob (0600) and prune old snapshots.
	if err := os.MkdirAll(filepath.Dir(cachePath), 0o700); err == nil {
		if securefs.WriteFileAtomic(cachePath, rawDoc, 0o600) == nil {
			pruneOldDocCacheFiles(filepath.Dir(cachePath), rev.FileKey)
		}
	}
	memoizeDoc(opts, memKey, doc, len(rawDoc))

	return &ZeroBrowserDocResult{
		Doc: doc, Revision: rev, CacheHit: false,
		FetchMS: fetchMS, DecodeMS: decodeMS,
		TotalMS:  time.Since(started).Milliseconds(),
		RawBytes: len(rawDoc), CachePath: cachePath,
	}, nil
}

func loadNewestCachedDoc(config Config, fileKey string) ([]byte, string, bool) {
	dir := docBinaryCacheDir(config)
	prefix := SafeName(fileKey) + "--"
	entries, err := os.ReadDir(dir)
	if err != nil {
		return nil, "", false
	}
	var bestPath string
	var bestMod time.Time
	for _, e := range entries {
		if e.IsDir() || !strings.HasPrefix(e.Name(), prefix) || !strings.HasSuffix(e.Name(), ".pixkw") || strings.Contains(e.Name(), "--ver-") {
			continue
		}
		if info, err := e.Info(); err == nil && (bestPath == "" || info.ModTime().After(bestMod)) {
			bestPath = filepath.Join(dir, e.Name())
			bestMod = info.ModTime()
		}
	}
	if bestPath == "" {
		return nil, "", false
	}
	raw, err := os.ReadFile(bestPath)
	if err != nil || len(raw) < 32 {
		return nil, "", false
	}
	return raw, bestPath, true
}

func offlineDocumentSnapshot(config Config, shareURL string) (raw []byte, path string, rev DocumentRevision, err error) {
	if strings.TrimSpace(shareURL) == "" {
		shareURL = config.Browser.ShareURL
	}
	shareID, err := ExtractShareID(shareURL)
	if err != nil {
		return nil, "", DocumentRevision{}, err
	}
	fileKey := strings.TrimSpace(OpenDocCache(config).LookupFileKey(shareID))
	if fileKey == "" {
		return nil, "", DocumentRevision{}, fmt.Errorf("离线快照缺少分享链接与文档的映射，请核对 --config 和 --url，首次使用请联网运行 boards --url <分享链接>")
	}
	raw, path, ok := loadNewestCachedDoc(config, fileKey)
	if !ok {
		return nil, "", DocumentRevision{}, fmt.Errorf("离线快照缺少本地文档，请核对 --config 下的缓存目录，或联网运行 boards --url <分享链接> 更新快照")
	}
	return raw, path, DocumentRevision{
		ShareID:     shareID,
		FileKey:     fileKey,
		RevisionKey: "offline-sha256:" + SHA256Bytes(raw),
	}, nil
}

var (
	cachedSchemasMu sync.RWMutex
	cachedSchemas   = map[string]*KiwiSchema{}
)

func loadSchemaForDoc(ctx context.Context, config Config, serverVersion string) (*KiwiSchema, error) {
	def, err := DefaultKiwiSchema()
	if err != nil {
		return nil, err
	}
	serverVersion = strings.TrimSpace(serverVersion)
	if serverVersion == "" {
		// Check if a newer cached schema-*.binary exists on disk (e.g. after server upgrade).
		cacheDir := docBinaryCacheDir(config)
		cacheKey := "newest:" + cacheDir
		cachedSchemasMu.RLock()
		if s, ok := cachedSchemas[cacheKey]; ok && s != nil {
			cachedSchemasMu.RUnlock()
			return s, nil
		}
		cachedSchemasMu.RUnlock()

		best := def
		if entries, rErr := os.ReadDir(cacheDir); rErr == nil {
			var newestPath string
			var newestMod time.Time
			for _, e := range entries {
				name := e.Name()
				if e.IsDir() || !strings.HasPrefix(name, "schema-") || !strings.HasSuffix(name, ".binary") {
					continue
				}
				if info, iErr := e.Info(); iErr == nil && (newestPath == "" || info.ModTime().After(newestMod)) {
					newestPath = filepath.Join(cacheDir, name)
					newestMod = info.ModTime()
				}
			}
			if newestPath != "" {
				if raw, fErr := os.ReadFile(newestPath); fErr == nil && len(raw) > 100 {
					if parsed, pErr := ParseKiwiBinarySchema(raw); pErr == nil && parsed != nil {
						if parsed.Version != def.Version {
							best = parsed
						}
					}
				}
			}
		}
		cachedSchemasMu.Lock()
		cachedSchemas[cacheKey] = best
		cachedSchemasMu.Unlock()
		return best, nil
	}
	if serverVersion == def.Version {
		return def, nil
	}
	cachedSchemasMu.RLock()
	if s, ok := cachedSchemas[serverVersion]; ok && s != nil {
		cachedSchemasMu.RUnlock()
		return s, nil
	}
	cachedSchemasMu.RUnlock()
	// Check cached dynamic schema on disk first.
	schemaPath := filepath.Join(docBinaryCacheDir(config), "schema-"+SafeName(serverVersion)+".binary")
	if raw, err := os.ReadFile(schemaPath); err == nil && len(raw) > 100 {
		if parsed, pErr := ParseKiwiBinarySchema(raw); pErr == nil {
			cachedSchemasMu.Lock()
			cachedSchemas[serverVersion] = parsed
			cachedSchemasMu.Unlock()
			return parsed, nil
		}
	}
	// Fetch latest public pixso.binary from allowlisted ps.modao.cc (no credentials needed).
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, "https://ps.modao.cc/app/pixso.binary", nil)
	if err != nil {
		return def, nil
	}
	req.Header.Set("User-Agent", "Mozilla/5.0")
	resp, err := sharedModaoHTTPClient(10 * time.Second).Do(req)
	if err != nil {
		return def, nil
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		return def, nil
	}
	var buf []byte
	buf, err = io.ReadAll(io.LimitReader(resp.Body, 4<<20))
	if err != nil {
		return def, nil
	}
	parsed, err := ParseKiwiBinarySchema(buf)
	if err != nil {
		return def, nil
	}
	_ = os.MkdirAll(filepath.Dir(schemaPath), 0o700)
	_ = securefs.WriteFileAtomic(schemaPath, buf, 0o600)
	cachedSchemasMu.Lock()
	cachedSchemas[serverVersion] = parsed
	delete(cachedSchemas, "newest:"+docBinaryCacheDir(config))
	cachedSchemasMu.Unlock()
	return parsed, nil
}

func downloadDocViaCoopWS(
	ctx context.Context,
	config Config,
	auth *session.Document,
	pixOrigin string,
	fileKey string,
	wsToken string,
) ([]byte, *KiwiSchema, error) {
	parsed, err := url.Parse(pixOrigin)
	if err != nil || parsed.Host == "" {
		return nil, nil, fmt.Errorf("无效的 pixOrigin")
	}
	wsScheme := "wss"
	if parsed.Scheme == "http" {
		wsScheme = "ws"
	}
	connID := fmt.Sprintf("%s-%s-%s-%s-%s", randomHex(4), randomHex(2), randomHex(2), randomHex(2), randomHex(6))
	connParam := base64.StdEncoding.EncodeToString([]byte(wsToken))
	qs := url.Values{}
	qs.Set("file_key", fileKey)
	qs.Set("conn_id", connID)
	qs.Set("conn_param", connParam)
	wsURL := fmt.Sprintf("%s://%s/ws/coop?%s", wsScheme, parsed.Host, qs.Encode())

	headers := http.Header{}
	headers.Set("Origin", pixOrigin)
	headers.Set("User-Agent", "Mozilla/5.0 (Macintosh; Intel Mac OS X 10_15_7) AppleWebKit/537.36 Chrome/140.0.0.0 Safari/537.36")
	host := strings.ToLower(parsed.Hostname())
	var ckParts []string
	if auth != nil {
		for _, ck := range auth.Cookies {
			dom := strings.TrimPrefix(strings.ToLower(strings.TrimSpace(ck.Domain)), ".")
			if dom != "" && (host == dom || strings.HasSuffix(host, "."+dom) || host == "127.0.0.1" || host == "localhost") {
				ckParts = append(ckParts, ck.Name+"="+ck.Value)
			}
		}
	}
	if len(ckParts) > 0 {
		headers.Set("Cookie", strings.Join(ckParts, "; "))
	}

	dialer := websocket.Dialer{
		HandshakeTimeout: 15 * time.Second,
		ReadBufferSize:   256 * 1024,
		WriteBufferSize:  16 * 1024,
	}
	conn, resp, err := dialer.DialContext(ctx, wsURL, headers)
	if err != nil {
		status := 0
		if resp != nil {
			status = resp.StatusCode
		}
		return nil, nil, fmt.Errorf("连接墨刀 coop WebSocket 失败（HTTP %d）：%w", status, err)
	}
	defer conn.Close()
	conn.SetReadLimit(256 << 20) // Allow large multi-page design files up to 256MB.

	// Propagate context cancellation cleanly into WebSocket reads.
	stopWatch := make(chan struct{})
	defer close(stopWatch)
	go func() {
		select {
		case <-ctx.Done():
			_ = conn.SetReadDeadline(time.Now())
		case <-stopWatch:
		}
	}()
	if dl, ok := ctx.Deadline(); ok {
		_ = conn.SetReadDeadline(dl)
	} else {
		_ = conn.SetReadDeadline(time.Now().Add(45 * time.Second))
	}

	schema, err := DefaultKiwiSchema()
	if err != nil {
		return nil, nil, err
	}
	sentInit := false
	for frameIdx := 0; frameIdx < 64; frameIdx++ {
		msgType, raw, readErr := conn.ReadMessage()
		if readErr != nil {
			return nil, nil, fmt.Errorf("读取 coop WebSocket 帧失败：%w", readErr)
		}
		if msgType != websocket.BinaryMessage && msgType != websocket.TextMessage {
			continue
		}
		// Peek message type & signal without decoding 80k nodes twice.
		unwrapped, uErr := UnwrapPixsoFrame(raw)
		if uErr != nil {
			return nil, nil, fmt.Errorf("解包 coop 帧失败：%w", uErr)
		}
		// Fast check: if this is the initial SIGNAL frame (small, <4KB), respond with FileInit!
		if !sentInit && len(unwrapped) < 16384 {
			msg, decErr := schema.DecodePixsoMsg(unwrapped)
			if decErr == nil && msg.Type == "SIGNAL" {
				sentInit = true
				var sig struct {
					SchemaVersion string `json:"schema_version"`
				}
				_ = json.Unmarshal([]byte(msg.SignalPayload), &sig)
				if sig.SchemaVersion != "" && sig.SchemaVersion != schema.Version {
					if dynamicSchema, sErr := loadSchemaForDoc(ctx, config, sig.SchemaVersion); sErr == nil && dynamicSchema != nil {
						schema = dynamicSchema
					}
				}
				replyPayload, _ := json.Marshal(map[string]any{
					"is_initial":           true,
					"is_reconnect":         false,
					"access":               "LoadAll",
					"check_schema_version": true,
					"schema_version":       schema.Version,
				})
				encodedInit, encErr := schema.EncodeFileInitSignal(string(replyPayload), 0, 0)
				if encErr != nil {
					return nil, nil, fmt.Errorf("编码 FileInit 握手失败：%w", encErr)
				}
				if wErr := conn.WriteMessage(websocket.BinaryMessage, encodedInit); wErr != nil {
					return nil, nil, fmt.Errorf("发送 FileInit 握手失败：%w", wErr)
				}
				continue
			}
		}

		// Any large FIC_DOCUMENT / PIX_DOCUMENT / JOIN_START frame with nodes is our full document!
		if isPixsoDocumentFrame(schema, unwrapped) {
			_ = conn.WriteControl(
				websocket.CloseMessage,
				websocket.FormatCloseMessage(websocket.CloseNormalClosure, "done"),
				time.Now().Add(time.Second),
			)
			return raw, schema, nil
		}
	}
	return nil, nil, fmt.Errorf("coop WebSocket 未收到 FIC_DOCUMENT 帧")
}

// isPixsoDocumentFrame quickly inspects the first message type field (field 1) of a Kiwi PixsoMsg.
func isPixsoDocumentFrame(schema *KiwiSchema, unwrapped []byte) bool {
	if len(unwrapped) < 4 {
		return false
	}
	bb := NewKiwiByteBuffer(unwrapped)
	id, err := bb.ReadVarUint()
	if err != nil || id != 1 {
		return false
	}
	t, err := schema.readEnum(bb, "PixsoMsgType")
	if err != nil {
		return false
	}
	return t == "FIC_DOCUMENT" || t == "PIX_DOCUMENT" || t == "JOIN_START" || t == "JOIN_START_SKIP_RELOAD"
}
