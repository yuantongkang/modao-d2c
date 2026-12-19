package modao

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"time"

	"github.com/yuantongkang/modao-d2c/internal/imageops"
	"github.com/yuantongkang/modao-d2c/internal/report"
	"github.com/yuantongkang/modao-d2c/internal/securefs"
	"github.com/yuantongkang/modao-d2c/internal/version"
)

const docCacheSchemaVersion = 1

type DocCacheIndex struct {
	SchemaVersion  int                           `json:"schemaVersion"`
	ShareToFileKey map[string]string             `json:"shareToFileKey"`
	Boards         map[string]CachedBoardsEntry  `json:"boards"`
	Targets        map[string]CachedTargetEntry  `json:"targets"`
	Slices         map[string]CachedSliceEntry   `json:"slices,omitempty"`
}

type CachedSliceEntry struct {
	RevisionKey string      `json:"revisionKey"`
	FileKey     string      `json:"fileKey"`
	LayerID     string      `json:"layerId"`
	Format      string      `json:"format"`
	Scale       float64     `json:"scale"`
	Result      SliceResult `json:"result"`
	CapturedAt  string      `json:"capturedAt"`
}

type CachedBoardsEntry struct {
	RevisionKey string  `json:"revisionKey"`
	FileKey     string  `json:"fileKey"`
	Page        string  `json:"page"`
	ExpandIDs   []string `json:"expandIds,omitempty"`
	Boards      []Board `json:"boards"`
	CapturedAt  string  `json:"capturedAt"`
}

type CachedTargetEntry struct {
	RevisionKey string `json:"revisionKey"`
	FileKey     string `json:"fileKey"`
	Page        string `json:"page"`
	Target      Target `json:"target"`
	PackDir     string `json:"packDir"`
	D2CDir      string `json:"d2cDir"`
	PNGPath     string `json:"pngPath,omitempty"`
	RawPNGPath  string `json:"rawPngPath,omitempty"`
	CodeSHA256  string `json:"codeSha256"`
	PNGSHA256   string `json:"pngSha256,omitempty"`
	CapturedAt  string `json:"capturedAt"`
}

type DocCache struct {
	mu   sync.Mutex
	path string
}

var docCacheMu sync.Mutex

func OpenDocCache(config Config) *DocCache {
	home := strings.TrimSpace(config.Paths.Home)
	if home == "" {
		if h, err := os.UserHomeDir(); err == nil {
			home = filepath.Join(h, ".modao-d2c-cli")
		}
	}
	return &DocCache{path: filepath.Join(home, "cache", "index.json")}
}

func (c *DocCache) load() DocCacheIndex {
	idx := DocCacheIndex{
		SchemaVersion:  docCacheSchemaVersion,
		ShareToFileKey: map[string]string{},
		Boards:         map[string]CachedBoardsEntry{},
		Targets:        map[string]CachedTargetEntry{},
		Slices:         map[string]CachedSliceEntry{},
	}
	raw, err := os.ReadFile(c.path)
	if err != nil {
		return idx
	}
	if json.Unmarshal(raw, &idx) != nil || idx.SchemaVersion != docCacheSchemaVersion {
		return DocCacheIndex{
			SchemaVersion:  docCacheSchemaVersion,
			ShareToFileKey: map[string]string{},
			Boards:         map[string]CachedBoardsEntry{},
			Targets:        map[string]CachedTargetEntry{},
			Slices:         map[string]CachedSliceEntry{},
		}
	}
	if idx.ShareToFileKey == nil {
		idx.ShareToFileKey = map[string]string{}
	}
	if idx.Boards == nil {
		idx.Boards = map[string]CachedBoardsEntry{}
	}
	if idx.Targets == nil {
		idx.Targets = map[string]CachedTargetEntry{}
	}
	if idx.Slices == nil {
		idx.Slices = map[string]CachedSliceEntry{}
	}
	return idx
}

func (c *DocCache) save(idx DocCacheIndex) error {
	if err := securefs.EnsurePrivateDir(filepath.Dir(c.path)); err != nil {
		return err
	}
	raw, err := json.MarshalIndent(idx, "", "  ")
	if err != nil {
		return err
	}
	return securefs.WriteFileAtomic(c.path, append(raw, '\n'), 0o600)
}

func (c *DocCache) LookupFileKey(shareID string) string {
	docCacheMu.Lock()
	raw, err := os.ReadFile(c.path)
	docCacheMu.Unlock()
	var idx struct {
		SchemaVersion  int               `json:"schemaVersion"`
		ShareToFileKey map[string]string `json:"shareToFileKey"`
	}
	if err != nil || json.Unmarshal(raw, &idx) != nil || idx.SchemaVersion != docCacheSchemaVersion {
		return ""
	}
	return strings.TrimSpace(idx.ShareToFileKey[shareID])
}

func (c *DocCache) RecordFileKey(shareID, fileKey string) error {
	if strings.TrimSpace(shareID) == "" || strings.TrimSpace(fileKey) == "" {
		return nil
	}
	docCacheMu.Lock()
	defer docCacheMu.Unlock()
	idx := c.load()
	if idx.ShareToFileKey[shareID] == fileKey {
		return nil
	}
	idx.ShareToFileKey[shareID] = fileKey
	return c.save(idx)
}

func boardsCacheKey(fileKey, page string, expandIDs []string) string {
	return fileKey + "|" + strings.TrimSpace(page) + "|" + strings.Join(expandIDs, ",")
}

func targetCacheKey(fileKey, page, boardID string) string {
	return fileKey + "|" + strings.TrimSpace(page) + "|" + strings.TrimSpace(boardID)
}

func sliceCacheKey(fileKey, layerID, format string, scale float64) string {
	return fmt.Sprintf("%s|%s|%s|%.4g",
		strings.TrimSpace(fileKey),
		strings.TrimSpace(layerID),
		strings.ToLower(strings.TrimSpace(format)),
		scale,
	)
}

// LookupSlice verifies both revisionKey match and on-disk SHA-256 integrity of a cached slice.
func (c *DocCache) LookupSlice(rev DocumentRevision, layerID, format string, scale float64) (CachedSliceEntry, bool) {
	entry, ok := c.sliceCandidate(rev, layerID, format, scale)
	if !ok || verifyCachedSliceSource(entry.Result.Out, entry.Result.SHA256) != nil {
		return CachedSliceEntry{}, false
	}
	return entry, true
}

// 仅筛选索引；返回给调用方之前必须验证实际文件。
func (c *DocCache) sliceCandidate(rev DocumentRevision, layerID, format string, scale float64) (CachedSliceEntry, bool) {
	if !rev.Cacheable() || strings.TrimSpace(layerID) == "" {
		return CachedSliceEntry{}, false
	}
	if scale <= 0 {
		scale = 1
	}
	key := sliceCacheKey(rev.FileKey, layerID, format, scale)
	docCacheMu.Lock()
	idx := c.load()
	entry, ok := idx.Slices[key]
	docCacheMu.Unlock()
	if !ok || entry.RevisionKey != rev.RevisionKey || entry.Scale != scale || entry.Result.Out == "" || entry.Result.SHA256 == "" {
		return CachedSliceEntry{}, false
	}
	return entry, true
}

func (options SliceOptions) acceptsRenderer(source string) bool {
	if options.GoOnly {
		if options.Format == "svg" {
			return source == GoSVGRenderer || source == GoEmbeddedSVGRenderer
		}
		return source == GoPNGRenderer
	}
	if options.GPUOnly {
		return strings.HasPrefix(source, "native-gl:")
	}
	return !strings.HasPrefix(source, "go:") || source == GoPNGRenderer
}

func (c *DocCache) LookupSliceForOptions(rev DocumentRevision, options SliceOptions) (CachedSliceEntry, bool) {
	entry, ok := c.sliceCandidateForOptions(rev, options)
	if !ok || verifyCachedSliceSource(entry.Result.Out, entry.Result.SHA256) != nil {
		return CachedSliceEntry{}, false
	}
	return entry, true
}

// RestoreSlice 将校验与发布合并，让文件只读一次。独立查询仍需自行验证。
func (c *DocCache) RestoreSlice(rev DocumentRevision, options SliceOptions) (SliceResult, bool) {
	entry, ok := c.sliceCandidateForOptions(rev, options)
	if !ok {
		return SliceResult{}, false
	}
	result, err := MaterializeCachedSlice(entry, options.Out)
	return result, err == nil
}

func (c *DocCache) sliceCandidateForOptions(rev DocumentRevision, options SliceOptions) (CachedSliceEntry, bool) {
	layerID := strings.TrimSpace(options.LayerID)
	if layerID == "" {
		layerID = strings.TrimSpace(options.Board.ID)
	}
	entry, ok := c.sliceCandidate(rev, layerID, options.Format, options.Scale)
	if ok && !options.acceptsRenderer(entry.Result.SourcePath) {
		return CachedSliceEntry{}, false
	}
	if !ok || entry.Format != "png" {
		return entry, ok
	}
	result := &entry.Result
	if strings.TrimSpace(options.LayerSize) != "" {
		width, height, err := ParseSliceLayerSize(options.LayerSize)
		if err != nil || !result.PNGValidated || !matchesSlicePixels(width, height, entry.Scale, result.Width, result.Height) {
			return CachedSliceEntry{}, false
		}
		result.LogicalWidth, result.LogicalHeight, result.LogicalSizeSource = width, height, "layer-size"
	}
	if result.PNGValidated && matchesSlicePixels(result.LogicalWidth, result.LogicalHeight, entry.Scale, result.Width, result.Height) {
		result.DimensionsValidated, result.ValidationStatus = true, SliceValidationPNGVerified
	}
	return entry, true
}

// RecordSlice stores a verified slice artifact keyed by (fileKey, layerID, format, scale) and RevisionKey.
func (c *DocCache) RecordSlice(rev DocumentRevision, res SliceResult) error {
	if !rev.Cacheable() || strings.TrimSpace(res.LayerID) == "" || strings.TrimSpace(res.Out) == "" || strings.TrimSpace(res.SHA256) == "" {
		return nil
	}
	scale := res.Scale
	if scale <= 0 {
		scale = 1
	}
	key := sliceCacheKey(rev.FileKey, res.LayerID, res.Format, scale)
	docCacheMu.Lock()
	defer docCacheMu.Unlock()
	idx := c.load()
	idx.Slices[key] = CachedSliceEntry{
		RevisionKey: rev.RevisionKey,
		FileKey:     rev.FileKey,
		LayerID:     strings.TrimSpace(res.LayerID),
		Format:      strings.ToLower(strings.TrimSpace(res.Format)),
		Scale:       scale,
		Result:      res,
		CapturedAt:  time.Now().UTC().Format(time.RFC3339Nano),
	}
	return c.save(idx)
}

// MaterializeCachedSlice copies a verified cached slice into outPath (if specified and different).
// The bytes actually published are re-verified against entry.Result.SHA256. For the in-place
// case (empty outPath or the same file) the source is hash-checked without rewriting it.
func MaterializeCachedSlice(entry CachedSliceEntry, outPath string) (SliceResult, error) {
	res := entry.Result
	wantSHA := strings.TrimSpace(res.SHA256)
	if strings.TrimSpace(res.Out) == "" {
		return SliceResult{}, fmt.Errorf("缓存切图源路径为空")
	}
	if wantSHA == "" {
		return SliceResult{}, fmt.Errorf("缓存切图缺少 SHA-256：%s", res.Out)
	}
	dst := strings.TrimSpace(outPath)
	if dst == "" {
		dst = res.Out
	}
	absSrc, errSrc := filepath.Abs(res.Out)
	absDst, errDst := filepath.Abs(dst)
	// 两端均与回执匹配时，避免重复创建临时文件和原子替换。
	samePath := errSrc == nil && errDst == nil && absSrc == absDst
	if samePath || verifyCachedSliceSource(dst, wantSHA) == nil {
		if err := verifyCachedSliceSource(res.Out, wantSHA); err != nil {
			return SliceResult{}, err
		}
	} else {
		data, err := readSliceSource(res.Out)
		if err != nil {
			return SliceResult{}, fmt.Errorf("读取缓存切图源文件失败：%w", err)
		}
		if gotSHA := SHA256Bytes(data); gotSHA != wantSHA {
			return SliceResult{}, fmt.Errorf("缓存切图 SHA-256 校验失败：实际 %s，期望 %s", gotSHA, wantSHA)
		}
		if err := WritePublicOutputFile(dst, data); err != nil {
			return SliceResult{}, fmt.Errorf("原子写入切图目标失败：%w", err)
		}
	}
	res.Out = dst
	if !strings.HasPrefix(res.SourcePath, "version-cache:") {
		res.SourcePath = "version-cache:" + res.SourcePath
	}
	return res, nil
}

// verifyCachedSliceSource streams the source through SHA-256 so the common in-place cache
// hit does not retain a second full copy of a potentially large slice in memory.
func verifyCachedSliceSource(path, wantSHA string) error {
	before, err := os.Lstat(path)
	if err != nil {
		return fmt.Errorf("读取缓存切图源文件失败：%w", err)
	}
	if !before.Mode().IsRegular() || before.Mode()&os.ModeSymlink != 0 {
		return fmt.Errorf("缓存切图源不是普通文件：%s", path)
	}
	if before.Size() > imageops.MaxPNGEncodedBytes {
		return fmt.Errorf("缓存切图源超过 %d 字节限制：%s", imageops.MaxPNGEncodedBytes, path)
	}
	file, err := os.Open(path)
	if err != nil {
		return fmt.Errorf("读取缓存切图源文件失败：%w", err)
	}
	defer file.Close()
	opened, err := file.Stat()
	if err != nil {
		return fmt.Errorf("读取缓存切图源状态失败：%w", err)
	}
	if !opened.Mode().IsRegular() || !os.SameFile(before, opened) {
		return fmt.Errorf("缓存切图源在读取前发生变化：%s", path)
	}
	hash := sha256.New()
	written, err := io.Copy(hash, io.LimitReader(file, imageops.MaxPNGEncodedBytes+1))
	if err != nil {
		return fmt.Errorf("读取缓存切图源文件失败：%w", err)
	}
	if written > imageops.MaxPNGEncodedBytes {
		return fmt.Errorf("缓存切图源超过 %d 字节限制：%s", imageops.MaxPNGEncodedBytes, path)
	}
	after, err := file.Stat()
	if err != nil {
		return fmt.Errorf("读取缓存切图源状态失败：%w", err)
	}
	if !os.SameFile(opened, after) || after.Size() != written || !after.ModTime().Equal(opened.ModTime()) {
		return fmt.Errorf("缓存切图源在读取时发生变化：%s", path)
	}
	current, err := os.Lstat(path)
	if err != nil {
		return fmt.Errorf("缓存切图源在读取后消失：%w", err)
	}
	if !current.Mode().IsRegular() || !os.SameFile(opened, current) || current.Size() != written || !current.ModTime().Equal(opened.ModTime()) {
		return fmt.Errorf("缓存切图源在读取时发生变化：%s", path)
	}
	if gotSHA := hex.EncodeToString(hash.Sum(nil)); gotSHA != wantSHA {
		return fmt.Errorf("缓存切图 SHA-256 校验失败：实际 %s，期望 %s", gotSHA, wantSHA)
	}
	return nil
}

func (c *DocCache) LookupBoards(rev DocumentRevision, page string, expandIDs []string) ([]Board, bool) {
	if !rev.Cacheable() {
		return nil, false
	}
	docCacheMu.Lock()
	defer docCacheMu.Unlock()
	idx := c.load()
	entry, ok := idx.Boards[boardsCacheKey(rev.FileKey, page, expandIDs)]
	if !ok || entry.RevisionKey != rev.RevisionKey || len(entry.Boards) == 0 {
		return nil, false
	}
	return append([]Board(nil), entry.Boards...), true
}

func (c *DocCache) RecordBoards(rev DocumentRevision, page string, expandIDs []string, boards []Board) error {
	if !rev.Cacheable() || len(boards) == 0 {
		return nil
	}
	docCacheMu.Lock()
	defer docCacheMu.Unlock()
	idx := c.load()
	idx.Boards[boardsCacheKey(rev.FileKey, page, expandIDs)] = CachedBoardsEntry{
		RevisionKey: rev.RevisionKey,
		FileKey:     rev.FileKey,
		Page:        strings.TrimSpace(page),
		ExpandIDs:   append([]string(nil), expandIDs...),
		Boards:      append([]Board(nil), boards...),
		CapturedAt:  time.Now().UTC().Format(time.RFC3339Nano),
	}
	return c.save(idx)
}

// LookupTarget verifies BOTH that the live document revision key matches AND that every
// cached file on disk still passes full SHA-256 / PNG dimension proof before returning a hit.
func (c *DocCache) LookupTarget(rev DocumentRevision, page string, target Target, skipScreens bool) (CachedTargetEntry, bool) {
	if !rev.Cacheable() || strings.TrimSpace(target.ID) == "" {
		return CachedTargetEntry{}, false
	}
	trimmedPage := strings.TrimSpace(page)
	docCacheMu.Lock()
	idx := c.load()
	var candidates []CachedTargetEntry
	if entry, ok := idx.Targets[targetCacheKey(rev.FileKey, trimmedPage, target.ID)]; ok {
		candidates = append(candidates, entry)
	}
	// Node GUIDs are globally unique within a fileKey: when the caller omits --page
	// (or passes a resolved page name after an unpaged cache write), also check entries
	// recorded for the same (fileKey, revisionKey, target.ID).
	for key, entry := range idx.Targets {
		if key == targetCacheKey(rev.FileKey, trimmedPage, target.ID) {
			continue
		}
		if entry.FileKey != rev.FileKey || entry.RevisionKey != rev.RevisionKey || entry.Target.ID != target.ID {
			continue
		}
		if trimmedPage != "" && entry.Page != "" && entry.Page != trimmedPage {
			continue
		}
		candidates = append(candidates, entry)
	}
	docCacheMu.Unlock()

	for _, entry := range candidates {
		if entry.RevisionKey != rev.RevisionKey || entry.Target.ID != target.ID {
			continue
		}
		if trimmedPage != "" && entry.Page != "" && entry.Page != trimmedPage {
			continue
		}
		if !target.IsAutoSize() && entry.Target.Size != target.Size {
			continue
		}
		codeProof, err := readCaptureCodeProof(entry.D2CDir, entry.Target)
		if err != nil || codeProof.SHA256 != entry.CodeSHA256 {
			continue
		}
		if !skipScreens {
			if entry.PNGPath == "" || entry.RawPNGPath == "" || entry.PNGSHA256 == "" {
				continue
			}
			imgProof, err := readCaptureImageProof(entry.Target, entry.PNGPath, entry.RawPNGPath)
			if err != nil || imgProof.SHA256 != entry.PNGSHA256 {
				continue
			}
		}
		return entry, true
	}
	return CachedTargetEntry{}, false
}

func (c *DocCache) RecordPackTargets(rev DocumentRevision, summary PackSummary) error {
	if !rev.Cacheable() || summary.Status != "ok" || summary.PackDir == "" {
		return nil
	}
	docCacheMu.Lock()
	defer docCacheMu.Unlock()
	idx := c.load()
	for _, target := range summary.Targets {
		d2cDir := filepath.Join(summary.PackDir, "d2c", target.DirName())
		codeProof, err := readCaptureCodeProof(d2cDir, target)
		if err != nil {
			continue
		}
		entry := CachedTargetEntry{
			RevisionKey: rev.RevisionKey,
			FileKey:     rev.FileKey,
			Page:        strings.TrimSpace(target.Page),
			Target:      target,
			PackDir:     summary.PackDir,
			D2CDir:      d2cDir,
			CodeSHA256:  codeProof.SHA256,
			CapturedAt:  time.Now().UTC().Format(time.RFC3339Nano),
		}
		pngPath := filepath.Join(summary.PackDir, "design", target.PNGName())
		rawPath := strings.TrimSuffix(pngPath, filepath.Ext(pngPath)) + "-raw.png"
		if imgProof, err := readCaptureImageProof(target, pngPath, rawPath); err == nil {
			entry.PNGPath = pngPath
			entry.RawPNGPath = rawPath
			entry.PNGSHA256 = imgProof.SHA256
		}
		// Remove any stale entries for the same (fileKey, target.ID) under different page keys
		// (e.g. empty page vs resolved page) so newer captures always win on LookupTarget.
		newKey := targetCacheKey(rev.FileKey, target.Page, target.ID)
		for k, old := range idx.Targets {
			if k != newKey && old.FileKey == rev.FileKey && old.Target.ID == target.ID {
				delete(idx.Targets, k)
			}
		}
		idx.Targets[newKey] = entry
	}
	return c.save(idx)
}

func (c *DocCache) RecordInspectTarget(rev DocumentRevision, page string, target Target, d2cDir string) error {
	if !rev.Cacheable() || strings.TrimSpace(target.ID) == "" || strings.TrimSpace(d2cDir) == "" {
		return nil
	}
	codeProof, err := readCaptureCodeProof(d2cDir, target)
	if err != nil {
		return err
	}
	docCacheMu.Lock()
	defer docCacheMu.Unlock()
	idx := c.load()
	key := targetCacheKey(rev.FileKey, page, target.ID)
	// Preserve existing full-pack screenshot proof if already cached for this exact revision.
	if existing, ok := idx.Targets[key]; ok && existing.RevisionKey == rev.RevisionKey && existing.PNGSHA256 != "" {
		if proof, err := readCaptureCodeProof(existing.D2CDir, existing.Target); err == nil && proof.SHA256 == existing.CodeSHA256 {
			return nil
		}
	}
	idx.Targets[key] = CachedTargetEntry{
		RevisionKey: rev.RevisionKey,
		FileKey:     rev.FileKey,
		Page:        strings.TrimSpace(page),
		Target:      target,
		D2CDir:      d2cDir,
		CodeSHA256:  codeProof.SHA256,
		CapturedAt:  time.Now().UTC().Format(time.RFC3339Nano),
	}
	return c.save(idx)
}

// InspectFileCacheStats summarizes fresh vs stale cached entries for `modao-d2c check`.
func (c *DocCache) InspectFileCacheStats(rev DocumentRevision) map[string]any {
	docCacheMu.Lock()
	defer docCacheMu.Unlock()
	idx := c.load()
	freshTargets := []string{}
	staleTargets := []string{}
	for _, entry := range idx.Targets {
		if entry.FileKey != rev.FileKey {
			continue
		}
		if entry.RevisionKey == rev.RevisionKey {
			freshTargets = append(freshTargets, entry.Target.ID)
		} else {
			staleTargets = append(staleTargets, entry.Target.ID)
		}
	}
	freshBoards := 0
	staleBoards := 0
	for _, entry := range idx.Boards {
		if entry.FileKey != rev.FileKey {
			continue
		}
		if entry.RevisionKey == rev.RevisionKey {
			freshBoards++
		} else {
			staleBoards++
		}
	}
	return map[string]any{
		"freshTargets":     len(freshTargets),
		"staleTargets":     len(staleTargets),
		"freshBoardIds":    freshTargets,
		"freshBoardLists":  freshBoards,
		"staleBoardLists":  staleBoards,
	}
}

// MaterializeCachedPack copies verified version-matched artifacts into a fresh packDir
// so callers receive an identical, self-contained pack layout in <50ms without launching Chrome.
func MaterializeCachedPack(
	manifest Manifest,
	options PackOptions,
	shareURL string,
	rev DocumentRevision,
	hits []CachedTargetEntry,
	started time.Time,
) (PackSummary, error) {
	packDir, err := resolvePackDir(options.OutRoot, options.PackDir, false)
	if err != nil {
		return PackSummary{}, err
	}
	scanDir := filepath.Join(packDir, "d2c")
	designDir := filepath.Join(packDir, "design")
	if err := os.MkdirAll(scanDir, 0o755); err != nil {
		return PackSummary{}, err
	}
	if err := os.MkdirAll(designDir, 0o755); err != nil {
		return PackSummary{}, err
	}
	resolvedTargets := make([]Target, len(manifest.Targets))
	scans := make([]PackResult, len(manifest.Targets))
	screens := make([]PackResult, len(manifest.Targets))
	for i, target := range manifest.Targets {
		hit := hits[i]
		resolved := target
		if resolved.IsAutoSize() {
			resolved.Size = hit.Target.Size
		}
		resolvedTargets[i] = resolved
		dstD2C := filepath.Join(scanDir, resolved.DirName())
		if err := os.MkdirAll(dstD2C, 0o755); err != nil {
			return PackSummary{}, err
		}
		for _, fname := range []string{"raw.txt", "raw.css", "meta.json", "dsl.json", "design-spec.json", "design-spec.md"} {
			src := filepath.Join(hit.D2CDir, fname)
			if data, readErr := os.ReadFile(src); readErr == nil {
				if err := securefs.WriteFileAtomic(filepath.Join(dstD2C, fname), data, 0o644); err != nil {
					return PackSummary{}, err
				}
			}
		}
		// Ensure meta.json reflects requested target name if caller passed a custom alias.
		if hit.Target.Name != resolved.Name {
			if rawMeta, err := os.ReadFile(filepath.Join(dstD2C, "meta.json")); err == nil {
				var meta CaptureMeta
				if json.Unmarshal(rawMeta, &meta) == nil {
					meta.Name = resolved.Name
					_ = report.WriteJSON(filepath.Join(dstD2C, "meta.json"), meta)
				}
			}
		}
		scans[i] = PackResult{
			SchemaVersion: version.SchemaVersion, ToolVersion: version.Version, MetricVersion: version.MetricVersion,
			Name: resolved.Name, ID: resolved.ID, Size: resolved.Size,
			Raw: filepath.Join(dstD2C, "raw.txt"), SHA256: hit.CodeSHA256, OK: true,
		}
		if !options.SkipScreens {
			dstPNG := filepath.Join(designDir, resolved.PNGName())
			dstRaw := strings.TrimSuffix(dstPNG, filepath.Ext(dstPNG)) + "-raw.png"
			pngData, err := os.ReadFile(hit.PNGPath)
			if err != nil {
				return PackSummary{}, err
			}
			rawData, err := os.ReadFile(hit.RawPNGPath)
			if err != nil {
				return PackSummary{}, err
			}
			if err := securefs.WriteFileAtomic(dstPNG, pngData, 0o644); err != nil {
				return PackSummary{}, err
			}
			if err := securefs.WriteFileAtomic(dstRaw, rawData, 0o644); err != nil {
				return PackSummary{}, err
			}
			pairSHA, err := writeCapturePair(resolved, shareURL, dstD2C, dstPNG, dstRaw)
			if err != nil {
				return PackSummary{}, err
			}
			screens[i] = PackResult{
				SchemaVersion: version.SchemaVersion, ToolVersion: version.Version, MetricVersion: version.MetricVersion,
				Name: resolved.Name, ID: resolved.ID, Size: resolved.Size,
				Out: dstPNG, Raw: dstRaw, SHA256: pairSHA, OK: true,
			}
		}
	}

	command := packCommandLabel(manifest)
	summary := PackSummary{
		SchemaVersion: version.SchemaVersion,
		ToolVersion:   version.Version,
		MetricVersion: version.MetricVersion,
		Manifest:      manifest.Path,
		PackDir:       packDir,
		StartedAt:     started.UTC().Format(time.RFC3339Nano),
		Status:        "ok",
		Mode:          "version-cache",
		Targets:       resolvedTargets,
		Scan: ScanSummary{Workers: []ScanWorker{{
			Targets: resolvedTargets, Command: command, Output: filepath.Join(scanDir, "scan-result.json"),
			Result: &ProcessResult{Status: 0},
		}}},
		Screenshots: ScreenshotSummary{
			Command: command, Output: filepath.Join(designDir, "capture-result.json"),
			Result: &ProcessResult{Status: 0, Skipped: options.SkipScreens},
		},
	}
	if err := report.WriteJSON(summary.Scan.Workers[0].Output, scans); err != nil {
		return summary, err
	}
	if !options.SkipScreens {
		if err := report.WriteJSON(summary.Screenshots.Output, map[string]any{
			"schemaVersion": version.SchemaVersion, "toolVersion": version.Version, "metricVersion": version.MetricVersion,
			"results": screens,
		}); err != nil {
			return summary, err
		}
	}
	_ = report.WriteJSON(filepath.Join(packDir, "revision.json"), rev)
	return finishPack(summary, filepath.Join(packDir, "pack.json"), started, nil)
}
