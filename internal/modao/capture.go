package modao

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"time"

	"github.com/yuantongkang/modao-d2c/internal/browser/cdp"
	"github.com/yuantongkang/modao-d2c/internal/imageops"
	"github.com/yuantongkang/modao-d2c/internal/report"
	"github.com/yuantongkang/modao-d2c/internal/securefs"
	"github.com/yuantongkang/modao-d2c/internal/session"
	"github.com/yuantongkang/modao-d2c/internal/version"
)

type PackOptions struct {
	OutRoot        string
	PackDir        string
	Resume         bool
	Serial         bool
	Workers        int
	TimeoutSeconds int
	SkipScreens    bool
	Headless       bool
	Tag            string
	Viewport       string
	Log            io.Writer
	Auth           *session.Document
	Automation     *Automation
	KeepAutomation bool
	backend        captureBackend
}

type captureBackend interface {
	CaptureD2C(context.Context, Target, time.Duration) (D2CCapture, error)
	CaptureScreenshot(context.Context, Target, string) (string, error)
}

type capturePageSelector interface {
	SelectPage(context.Context, string) error
}

// ResolvePackRequest applies manifest inheritance and option precedence once so
// dry-run and runtime cannot report different effective settings.
func ResolvePackRequest(config Config, manifest Manifest, options PackOptions) (Manifest, Config, PackOptions, error) {
	manifest = cloneCaptureManifest(manifest)
	if options.Viewport != "" {
		manifest.Viewport = options.Viewport
	}
	if err := manifest.Validate(); err != nil {
		return Manifest{}, Config{}, PackOptions{}, err
	}
	options.Resume = options.Resume || manifest.Options.Resume
	options.Serial = options.Serial || manifest.Options.Serial
	options.SkipScreens = options.SkipScreens || manifest.Options.SkipScreens
	if options.Workers < 0 || options.Workers > 4 || options.TimeoutSeconds < 0 {
		return Manifest{}, Config{}, PackOptions{}, fmt.Errorf("workers 或 timeoutSeconds 超出范围")
	}
	if manifest.ShareURL != "" {
		config.Browser.ShareURL = manifest.ShareURL
	}
	config.Browser.ShareURL = strings.TrimSpace(config.Browser.ShareURL)
	if err := config.validateShareURL(); err != nil {
		return Manifest{}, Config{}, PackOptions{}, err
	}
	if options.TimeoutSeconds > 0 {
		config.Capture.TimeoutSeconds = options.TimeoutSeconds
	} else if manifest.Options.TimeoutSeconds > 0 {
		config.Capture.TimeoutSeconds = manifest.Options.TimeoutSeconds
	}
	for index := range manifest.Targets {
		if manifest.Targets[index].Page == "" {
			manifest.Targets[index].Page = manifest.Page
		}
		if len(manifest.Targets[index].ExpandPath) == 0 {
			manifest.Targets[index].ExpandPath = cloneStringSlice(manifest.ExpandPath)
		}
		if manifest.Targets[index].ExpandID == "" {
			manifest.Targets[index].ExpandID = manifest.ExpandID
		}
	}
	if options.OutRoot == "" {
		options.OutRoot = config.Paths.OutRoot
	}
	if options.Workers == 0 {
		options.Workers = manifest.Options.Workers
	}
	if options.Workers == 0 {
		options.Workers = config.Capture.Workers
	}
	if options.Serial {
		options.Workers = 1
	}
	if options.Workers < 1 || options.Workers > 4 {
		return Manifest{}, Config{}, PackOptions{}, fmt.Errorf("workers 必须在 1 到 4")
	}
	if options.TimeoutSeconds <= 0 {
		options.TimeoutSeconds = config.Capture.TimeoutSeconds
	}
	if options.Viewport == "" {
		options.Viewport = manifest.Viewport
	}
	if err := config.Validate(); err != nil {
		return Manifest{}, Config{}, PackOptions{}, err
	}
	return manifest, config, options, nil
}

func cloneCaptureManifest(manifest Manifest) Manifest {
	manifest.ExpandPath = cloneStringSlice(manifest.ExpandPath)
	targets := make([]Target, len(manifest.Targets))
	for index, target := range manifest.Targets {
		targets[index] = target
		targets[index].ExpandPath = cloneStringSlice(target.ExpandPath)
	}
	manifest.Targets = targets
	return manifest
}

func cloneStringSlice(values []string) []string {
	if values == nil {
		return nil
	}
	return append([]string{}, values...)
}

func CapturePack(ctx context.Context, config Config, manifest Manifest, options PackOptions) (PackSummary, error) {
	manifest, config, options, err := ResolvePackRequest(config, manifest, options)
	if err != nil {
		return PackSummary{}, err
	}
	selector := any(options.Automation)
	if options.backend != nil {
		selector = options.backend
	}
	if selector != nil {
		for _, target := range manifest.Targets {
			if target.Page != "" {
				if _, ok := selector.(capturePageSelector); !ok {
					return PackSummary{}, fmt.Errorf("manifest 指定 page=%q，但当前运行时不支持真实 SelectPage；拒绝忽略页面定位", target.Page)
				}
			}
		}
	}
	if options.Automation != nil {
		if documentSHA256(options.Automation.Config.Browser.ShareURL) != documentSHA256(config.Browser.ShareURL) {
			return PackSummary{}, fmt.Errorf("已有浏览器与请求的 shareUrl 不属于同一文档，拒绝复用错误文档")
		}
	}
	packDir, err := resolvePackDir(options.OutRoot, options.PackDir, options.Resume)
	if err != nil {
		return PackSummary{}, err
	}
	scanDir := filepath.Join(packDir, "d2c")
	designDir := filepath.Join(packDir, "design")
	for _, dir := range []string{packDir, scanDir, designDir, filepath.Join(packDir, "shards")} {
		if err := os.MkdirAll(dir, 0o755); err != nil {
			return PackSummary{}, err
		}
	}
	commandLabel := packCommandLabel(manifest)
	summary := PackSummary{
		SchemaVersion: version.SchemaVersion,
		ToolVersion:   version.Version,
		MetricVersion: version.MetricVersion,
		Manifest:      manifest.Path,
		PackDir:       packDir,
		StartedAt:     time.Now().UTC().Format(time.RFC3339Nano),
		Status:        "running",
		Mode:          "serial",
		Targets:       manifest.Targets,
		Scan: ScanSummary{Workers: []ScanWorker{{
			Targets: manifest.Targets,
			Command: commandLabel,
			Output:  filepath.Join(scanDir, "scan-result.json"),
		}}},
		Screenshots: ScreenshotSummary{
			Command: commandLabel,
			Output:  filepath.Join(designDir, "capture-result.json"),
		},
	}
	summaryPath := filepath.Join(packDir, "pack.json")
	if options.Resume {
		if previous, readErr := ReadPackSummary(packDir); readErr == nil {
			summary.PreviousRun = previous
		}
	}
	if err := report.WriteJSON(summaryPath, summary); err != nil {
		return summary, err
	}
	started := time.Now()
	logf(options.Log, "[pack] %d 个画板；D2C 与高分辨率截图串行执行", len(manifest.Targets))

	scanResults := make([]PackResult, 0, len(manifest.Targets))
	screenResults := make([]PackResult, 0, len(manifest.Targets))
	complete := make(map[string]bool, len(manifest.Targets))
	resolvedTargets := make(map[string]Target, len(manifest.Targets))
	needScan := false
	needScreens := false
	for _, target := range manifest.Targets {
		dir := filepath.Join(scanDir, target.DirName())
		if options.Resume {
			if resolved, ok := verifiedCaptureTarget(packDir, dir, target, config.Browser.ShareURL); ok {
				complete[target.ID] = true
				resolvedTargets[target.ID] = resolved
			}
		}
		if !complete[target.ID] {
			needScan = true
			if !options.SkipScreens {
				needScreens = true
			}
		}
	}
	for index, target := range manifest.Targets {
		if resolved, ok := resolvedTargets[target.ID]; ok {
			manifest.Targets[index] = resolved
		}
	}
	summary.Targets = manifest.Targets
	summary.Scan.Workers[0].Targets = manifest.Targets
	if !needScan && !needScreens {
		return finishPack(summary, summaryPath, started, fmt.Errorf("全部结果均来自 resume，没有执行新的采集或截图"))
	}
	var automation captureBackend
	ownsAutomation := false
	if needScan || needScreens {
		viewport := options.Viewport
		if viewport == "" {
			viewport = manifest.Viewport
		}
		width, height, sizeErr := ParseSize(viewport)
		if sizeErr != nil {
			return finishPack(summary, summaryPath, started, fmt.Errorf("viewport: %w", sizeErr))
		}
		tag := options.Tag
		if tag == "" {
			tag = "pack"
		}
		if options.backend != nil {
			automation = options.backend
		} else if options.Automation != nil {
			automation = options.Automation
		} else {
			for _, target := range manifest.Targets {
				if tw, th, tErr := ParseSize(target.Size); tErr == nil {
					width, height = RequiredCaptureViewport(width, height, tw, th)
				}
			}
			automation, err = Open(ctx, config, options.Auth, OpenOptions{
				Tag: tag, Headless: options.Headless,
				Viewport: &cdp.Viewport{Width: width, Height: height, DeviceScaleFactor: 1},
			})
			if err != nil {
				return finishPack(summary, summaryPath, started, err)
			}
			ownsAutomation = true
		}
		if ownsAutomation && !options.KeepAutomation {
			if closer, ok := automation.(interface{ Close() }); ok {
				defer closer.Close()
			}
		}
	}

	var firstErr error
	selectedPage := ""
	selectPage := func(target Target) error {
		if target.Page == "" || target.Page == selectedPage {
			return nil
		}
		selector, ok := any(automation).(capturePageSelector)
		if !ok {
			return fmt.Errorf("manifest 指定 page=%q，但当前运行时不支持真实 SelectPage；拒绝忽略页面定位", target.Page)
		}
		if err := selector.SelectPage(ctx, target.Page); err != nil {
			return fmt.Errorf("选择页面 %q 失败：%w", target.Page, err)
		}
		selectedPage = target.Page
		return nil
	}
	for targetIndex := range manifest.Targets {
		target := manifest.Targets[targetIndex]
		targetStart := time.Now()
		dir := filepath.Join(scanDir, target.DirName())
		if complete[target.ID] {
			target = resolvedTargets[target.ID]
			manifest.Targets[targetIndex] = target
			summary.Targets = manifest.Targets
			summary.Scan.Workers[0].Targets = manifest.Targets
			result := PackResult{Name: target.Name, ID: target.ID, Size: target.Size,
				OK: true, Skipped: true, Raw: filepath.Join(dir, "raw.txt")}
			scanResults = append(scanResults, result)
			logf(options.Log, "↷ %s 已有 epoch/hash 绑定的完整证据对，跳过", target.Name)
			continue
		}
		if err := os.Remove(capturePairPath(dir)); err != nil && !os.IsNotExist(err) {
			scanResults = append(scanResults, PackResult{
				Name: target.Name, ID: target.ID, Size: target.Size, Error: err.Error(),
			})
			if firstErr == nil {
				firstErr = err
			}
			continue
		}
		result := PackResult{Name: target.Name, ID: target.ID, Size: target.Size}
		if err := selectPage(target); err != nil {
			result.Error = err.Error()
			scanResults = append(scanResults, result)
			if firstErr == nil {
				firstErr = fmt.Errorf("%s: %w", target.Name, err)
			}
			continue
		}
		capture, captureErr := automation.CaptureD2C(ctx, target, time.Duration(config.Capture.TimeoutSeconds)*time.Second)
		if captureErr != nil {
			result.Error = captureErr.Error()
			result.Duration = time.Since(targetStart).Milliseconds()
			scanResults = append(scanResults, result)
			if firstErr == nil {
				firstErr = fmt.Errorf("%s: %w", target.Name, captureErr)
			}
			logf(options.Log, "✗ %s: %v", target.Name, captureErr)
			continue
		}
		if target.IsAutoSize() {
			if resolved, sizeErr := target.ResolveInferredSize(capture.InferredWidth, capture.InferredHeight); sizeErr == nil {
				target = resolved
				result.Size = target.Size
				logf(options.Log, "ℹ %s 自动推导逻辑尺寸为 %s", target.Name, target.Size)
			} else {
				logf(options.Log, "⚠ %s %v", target.Name, sizeErr)
			}
		}
		manifest.Targets[targetIndex] = target
		summary.Targets = manifest.Targets
		summary.Scan.Workers[0].Targets = manifest.Targets
		if writeErr := writeCaptureDir(dir, target, capture); writeErr != nil {
			result.Error = writeErr.Error()
			result.Duration = time.Since(targetStart).Milliseconds()
			scanResults = append(scanResults, result)
			if firstErr == nil {
				firstErr = fmt.Errorf("%s: %w", target.Name, writeErr)
			}
			continue
		}
		result.OK = true
		result.Raw = filepath.Join(dir, "raw.txt")
		result.SHA256 = capture.Package.CombinedHash
		result.Duration = time.Since(targetStart).Milliseconds()
		scanResults = append(scanResults, result)
		logf(options.Log, "✓ %s D2C（%dms）", target.Name, result.Duration)
	}
	summary.Scan.Workers[0].Result = processResult(scanResults, "scan-failed")
	decoratePackResults(scanResults)
	if err := report.WriteJSON(summary.Scan.Workers[0].Output, scanResults); err != nil && firstErr == nil {
		firstErr = err
	}

	scanFailed := summary.Scan.Workers[0].Result == nil || summary.Scan.Workers[0].Result.Status != 0
	if options.SkipScreens {
		summary.Screenshots.Result = &ProcessResult{Status: 1, Skipped: true, Reason: "skip-screens"}
	} else if scanFailed {
		summary.Screenshots.Result = &ProcessResult{Status: 1, Skipped: true, Reason: "scan-failed"}
	} else {
		for _, target := range manifest.Targets {
			targetStart := time.Now()
			outPath := filepath.Join(designDir, target.PNGName())
			result := PackResult{Name: target.Name, ID: target.ID, Size: target.Size, Out: outPath}
			if complete[target.ID] {
				result.OK = true
				result.Skipped = true
				screenResults = append(screenResults, result)
				continue
			}
			scanOK := false
			for _, scanResult := range scanResults {
				if scanResult.ID == target.ID && scanResult.OK && !scanResult.Skipped {
					scanOK = true
					break
				}
			}
			if !scanOK {
				continue
			}
			if target.IsAutoSize() {
				_, sizeErr := target.ResolveInferredSize(0, 0)
				sizeErr = fmt.Errorf("D2C 已保存 JSX/CSS，但截图未执行：%w", sizeErr)
				result.Error = sizeErr.Error()
				screenResults = append(screenResults, result)
				if firstErr == nil {
					firstErr = fmt.Errorf("%s 截图：%w", target.Name, sizeErr)
				}
				logf(options.Log, "✗ %s 截图: %v", target.Name, sizeErr)
				continue
			}
			if err := selectPage(target); err != nil {
				result.Error = err.Error()
				screenResults = append(screenResults, result)
				if firstErr == nil {
					firstErr = fmt.Errorf("%s 截图：%w", target.Name, err)
				}
				continue
			}
			rawPath, screenErr := automation.CaptureScreenshot(ctx, target, outPath)
			if screenErr != nil {
				result.Error = screenErr.Error()
				result.Duration = time.Since(targetStart).Milliseconds()
				screenResults = append(screenResults, result)
				if firstErr == nil {
					firstErr = fmt.Errorf("%s 截图：%w", target.Name, screenErr)
				}
				logf(options.Log, "✗ %s 截图: %v", target.Name, screenErr)
				continue
			}
			result.OK = true
			result.Raw = rawPath
			result.Duration = time.Since(targetStart).Milliseconds()
			result.SHA256, _ = FileSHA256(outPath)
			screenResults = append(screenResults, result)
			if pairErr := writeCapturePair(target, config.Browser.ShareURL, dirForTarget(scanDir, target), outPath, rawPath); pairErr != nil {
				result.OK = false
				result.Error = pairErr.Error()
				if firstErr == nil {
					firstErr = fmt.Errorf("%s 证据对写入失败：%w", target.Name, pairErr)
				}
				screenResults[len(screenResults)-1] = result
				continue
			}
			logf(options.Log, "✓ %s 截图（%dms）", target.Name, result.Duration)
		}
		summary.Screenshots.Result = processResult(screenResults, "screenshot-failed")
		decoratePackResults(screenResults)
		if err := report.WriteJSON(summary.Screenshots.Output, map[string]any{
			"schemaVersion": version.SchemaVersion,
			"toolVersion":   version.Version,
			"metricVersion": version.MetricVersion,
			"results":       screenResults,
		}); err != nil && firstErr == nil {
			firstErr = err
		}
	}
	if summary.Scan.Workers[0].Result.Status != 0 && firstErr == nil {
		firstErr = fmt.Errorf("D2C 扫描失败")
	}
	if summary.Screenshots.Result != nil && summary.Screenshots.Result.Status != 0 && firstErr == nil {
		firstErr = fmt.Errorf("截图失败")
	}
	return finishPack(summary, summaryPath, started, firstErr)
}

func resolvePackDir(outRoot, explicit string, resume bool) (string, error) {
	if strings.TrimSpace(explicit) != "" {
		path, err := filepath.Abs(explicit)
		if err != nil {
			return "", err
		}
		return path, os.MkdirAll(path, 0o755)
	}
	if resume {
		entries, err := os.ReadDir(outRoot)
		if err == nil {
			names := make([]string, 0)
			for _, entry := range entries {
				if entry.IsDir() && strings.HasPrefix(entry.Name(), "pack-") {
					names = append(names, entry.Name())
				}
			}
			if len(names) > 0 {
				sort.Strings(names)
				return filepath.Join(outRoot, names[len(names)-1]), nil
			}
		}
	}
	return NewRunDir(outRoot)
}

func writeCaptureDir(dir string, target Target, capture D2CCapture) error {
	if strings.TrimSpace(capture.Package.JSX) == "" || strings.TrimSpace(capture.Package.CSS) == "" {
		return fmt.Errorf("拒绝写入空 JSX/CSS")
	}
	if err := capture.Package.Binding.Validate(); err != nil {
		return err
	}
	if capture.Package.Binding.BoardID != target.ID || capture.Package.Source != "dsl2code-response" ||
		capture.Package.CombinedHash != SHA256Bytes([]byte(capture.Package.JSX), []byte(capture.Package.CSS)) {
		return fmt.Errorf("D2C 画板、来源或内容 hash 不匹配，拒绝写入")
	}
	if err := os.MkdirAll(dir, 0o755); err != nil {
		return err
	}
	if err := securefs.WriteFileAtomic(filepath.Join(dir, "raw.txt"), []byte(capture.Package.JSX), 0o644); err != nil {
		return err
	}
	if err := securefs.WriteFileAtomic(filepath.Join(dir, "raw.css"), []byte(capture.Package.CSS), 0o644); err != nil {
		return err
	}
	meta := NewCaptureMeta(target, capture.Package, time.Now().UTC().Format(time.RFC3339Nano))
	if err := report.WriteJSON(filepath.Join(dir, "meta.json"), meta); err != nil {
		return err
	}
	return nil
}

func SaveCaptureDirectory(dir string, target Target, capture D2CCapture) error {
	return writeCaptureDir(dir, target, capture)
}

func ReadPackSummary(packDir string) (PackSummary, error) {
	raw, err := os.ReadFile(filepath.Join(packDir, "pack.json"))
	if err != nil {
		return PackSummary{}, err
	}
	var summary PackSummary
	if err := json.Unmarshal(raw, &summary); err != nil {
		return PackSummary{}, fmt.Errorf("pack.json 损坏：%w", err)
	}
	if summary.Status == "" {
		return PackSummary{}, fmt.Errorf("pack.json 缺少 status")
	}
	return summary, nil
}

func verifyCaptureDir(dir string, target Target, requirePNG bool) bool {
	raw, err := os.ReadFile(filepath.Join(dir, "raw.txt"))
	if err != nil || len(strings.TrimSpace(string(raw))) == 0 {
		return false
	}
	css, err := os.ReadFile(filepath.Join(dir, "raw.css"))
	if err != nil || len(strings.TrimSpace(string(css))) == 0 {
		return false
	}
	metaRaw, err := os.ReadFile(filepath.Join(dir, "meta.json"))
	if err != nil {
		return false
	}
	var meta CaptureMeta
	if err := json.Unmarshal(metaRaw, &meta); err != nil {
		return false
	}
	if meta.Name != target.Name || meta.ID != target.ID ||
		meta.ExportSource != "dsl2code-response" || meta.SHA256 == "" {
		return false
	}
	binding := Binding{TargetID: meta.TargetID, RequestID: meta.RequestID, BoardID: meta.BoardID, CaptureEpoch: meta.CaptureEpoch}
	if err := binding.Validate(); err != nil || binding.BoardID != target.ID {
		return false
	}
	digest := SHA256Bytes(raw, css)
	if digest != meta.SHA256 {
		return false
	}
	if requirePNG {
		// raw.txt/raw.css and meta.json are the D2C scan evidence. A PNG is not
		// required in the scan directory; shot.png is optional diagnostic output.
		_ = requirePNG
	}
	return true
}

func verifyScreenshot(path string, target Target) bool {
	width, height, err := ParseSize(target.Size)
	if err != nil {
		return false
	}
	_, err = imageops.ValidatePNG(path, width, height)
	return err == nil
}

const capturePairSchemaVersion = 1

type capturePair struct {
	SchemaVersion int                   `json:"schemaVersion"`
	Target        Target                `json:"target"`
	DocumentHash  string                `json:"documentSha256"`
	D2C           capturePairD2C        `json:"d2c"`
	Screenshot    capturePairScreenshot `json:"screenshot"`
}

type capturePairD2C struct {
	CaptureEpoch string `json:"captureEpoch"`
	SHA256       string `json:"sha256"`
	MetaSHA256   string `json:"metaSha256"`
	CapturedAt   string `json:"capturedAt"`
}

type capturePairScreenshot struct {
	SHA256     string `json:"sha256"`
	RawSHA256  string `json:"rawSha256"`
	CapturedAt string `json:"capturedAt"`
}

func capturePairPath(dir string) string {
	return filepath.Join(dir, "pair.json")
}

func dirForTarget(root string, target Target) string {
	return filepath.Join(root, target.DirName())
}

func documentSHA256(shareURL string) string {
	return SHA256Bytes([]byte(strings.TrimSpace(shareURL)))
}

func writeCapturePair(target Target, shareURL, d2cDir, screenshotPath, rawScreenshotPath string) error {
	metaPath := filepath.Join(d2cDir, "meta.json")
	metaRaw, err := os.ReadFile(metaPath)
	if err != nil {
		return err
	}
	var meta CaptureMeta
	if err := json.Unmarshal(metaRaw, &meta); err != nil {
		return err
	}
	if !verifyCaptureDir(d2cDir, target, true) {
		return fmt.Errorf("D2C 证据不完整，拒绝写入证据对")
	}
	if !verifyScreenshot(screenshotPath, target) {
		return fmt.Errorf("最终截图不完整，拒绝写入证据对")
	}
	screenshotHash, err := FileSHA256(screenshotPath)
	if err != nil {
		return err
	}
	rawHash, err := FileSHA256(rawScreenshotPath)
	if err != nil {
		return err
	}
	metaHash, err := FileSHA256(metaPath)
	if err != nil {
		return err
	}
	pair := capturePair{
		SchemaVersion: capturePairSchemaVersion,
		Target:        target,
		DocumentHash:  documentSHA256(shareURL),
		D2C: capturePairD2C{
			CaptureEpoch: meta.CaptureEpoch,
			SHA256:       meta.SHA256,
			MetaSHA256:   metaHash,
			CapturedAt:   meta.CapturedAt,
		},
		Screenshot: capturePairScreenshot{
			SHA256:     screenshotHash,
			RawSHA256:  rawHash,
			CapturedAt: time.Now().UTC().Format(time.RFC3339Nano),
		},
	}
	if pair.D2C.CaptureEpoch == "" || pair.D2C.SHA256 == "" ||
		pair.D2C.MetaSHA256 == "" || pair.Screenshot.SHA256 == "" || pair.Screenshot.RawSHA256 == "" {
		return fmt.Errorf("证据对缺少 epoch 或 hash")
	}
	return report.WriteJSON(capturePairPath(d2cDir), pair)
}

func verifyCapturePair(packDir, d2cDir string, target Target, shareURL string) bool {
	_, ok := verifiedCaptureTarget(packDir, d2cDir, target, shareURL)
	return ok
}

func verifiedCaptureTarget(packDir, d2cDir string, target Target, shareURL string) (Target, bool) {
	raw, err := os.ReadFile(capturePairPath(d2cDir))
	if err != nil {
		return Target{}, false
	}
	var pair capturePair
	if err := json.Unmarshal(raw, &pair); err != nil {
		return Target{}, false
	}
	if pair.SchemaVersion != capturePairSchemaVersion || !target.AcceptsResolved(pair.Target) ||
		pair.DocumentHash != documentSHA256(shareURL) {
		return Target{}, false
	}
	if pair.D2C.CaptureEpoch == "" || pair.D2C.SHA256 == "" || pair.D2C.MetaSHA256 == "" ||
		pair.Screenshot.SHA256 == "" || pair.Screenshot.RawSHA256 == "" {
		return Target{}, false
	}
	if !verifyCaptureDir(d2cDir, pair.Target, true) {
		return Target{}, false
	}
	metaPath := filepath.Join(d2cDir, "meta.json")
	metaHash, err := FileSHA256(metaPath)
	if err != nil || metaHash != pair.D2C.MetaSHA256 {
		return Target{}, false
	}
	metaRaw, err := os.ReadFile(metaPath)
	if err != nil {
		return Target{}, false
	}
	var meta CaptureMeta
	if err := json.Unmarshal(metaRaw, &meta); err != nil {
		return Target{}, false
	}
	if meta.CaptureEpoch != pair.D2C.CaptureEpoch || meta.SHA256 != pair.D2C.SHA256 {
		return Target{}, false
	}
	screenshotPath := filepath.Join(packDir, "design", target.PNGName())
	if !verifyScreenshot(screenshotPath, pair.Target) {
		return Target{}, false
	}
	screenshotHash, err := FileSHA256(screenshotPath)
	if err != nil || screenshotHash != pair.Screenshot.SHA256 {
		return Target{}, false
	}
	rawScreenshotPath := strings.TrimSuffix(screenshotPath, filepath.Ext(screenshotPath)) + "-raw.png"
	rawHash, err := FileSHA256(rawScreenshotPath)
	if err != nil || rawHash != pair.Screenshot.RawSHA256 {
		return Target{}, false
	}
	return pair.Target, true
}

func processResult(results []PackResult, reason string) *ProcessResult {
	ok := len(results) > 0
	var duration int64
	for _, result := range results {
		duration += result.Duration
		if !result.OK {
			ok = false
		}
	}
	status := 0
	if !ok {
		status = 1
	}
	return &ProcessResult{Status: status, DurationMS: duration, Reason: func() string {
		if ok {
			return ""
		}
		return reason
	}()}
}

func decoratePackResults(results []PackResult) {
	for index := range results {
		results[index].SchemaVersion = version.SchemaVersion
		results[index].ToolVersion = version.Version
		results[index].MetricVersion = version.MetricVersion
	}
}

func finishPack(summary PackSummary, summaryPath string, started time.Time, err error) (PackSummary, error) {
	summary.CompletedAt = time.Now().UTC().Format(time.RFC3339Nano)
	summary.DurationMS = time.Since(started).Milliseconds()
	if err != nil {
		summary.Status = "failed"
		summary.Error = err.Error()
	} else {
		summary.Status = "ok"
	}
	if writeErr := report.WriteJSON(summaryPath, summary); writeErr != nil {
		if err != nil {
			return summary, fmt.Errorf("%w；写 pack.json 失败：%v", err, writeErr)
		}
		return summary, writeErr
	}
	if err != nil {
		return summary, err
	}
	return summary, nil
}

func logf(writer io.Writer, format string, args ...any) {
	if writer != nil {
		fmt.Fprintf(writer, format+"\n", args...)
	}
}

func quotePath(path string) string {
	if strings.ContainsAny(path, " \t") {
		return fmt.Sprintf("%q", path)
	}
	return path
}

func packCommandLabel(manifest Manifest) string {
	if strings.TrimSpace(manifest.Path) != "" {
		return "modao-d2c capture --manifest " + quotePath(manifest.Path)
	}
	if len(manifest.Targets) == 1 {
		return "modao-d2c capture --board-id " + manifest.Targets[0].ID
	}
	return "modao-d2c capture"
}
