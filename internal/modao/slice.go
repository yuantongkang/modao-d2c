package modao

import (
	"context"
	"errors"
	"fmt"
	"io"
	"math"
	"math/big"
	"os"
	"path/filepath"
	"sort"
	"strconv"
	"strings"
	"time"

	"github.com/yuantongkang/modao-d2c/internal/imageops"
)

const (
	SliceSizeSourceBoard        = "board-size"
	SliceSizeSourceLayer        = "options-layer-size"
	SliceSizeSourceUnverified   = "unverified"
	SliceValidationPNGVerified  = "png-verified"
	SliceValidationPNGPartial   = "png-verified-dimensions-unverified"
	SliceValidationSVGUnchecked = "svg-format-verified-content-unvalidated"
)

var ErrSliceDownloadMissing = errors.New("切图下载未产生")

type SliceOptions struct {
	GoOnly         bool `json:"goOnly,omitempty"`
	GPUOnly        bool `json:"gpuOnly,omitempty"`
	Board          Target
	Page           string
	LayerID        string
	LayerSize      string
	Scale          float64
	Format         string
	Out            string
	DiagnosticsDir string
}

type SliceResult struct {
	LayerID             string  `json:"layerId"`
	BoardID             string  `json:"boardId"`
	Page                string  `json:"page,omitempty"`
	Scale               float64 `json:"scale"`
	AppliedScale        float64 `json:"appliedScale"`
	ScaleValidated      bool    `json:"scaleValidated"`
	Format              string  `json:"format"`
	Out                 string  `json:"out"`
	Bytes               int64   `json:"bytes"`
	SHA256              string  `json:"sha256"`
	Width               int     `json:"width,omitempty"`
	Height              int     `json:"height,omitempty"`
	LogicalWidth        float64 `json:"logicalWidth,omitempty"`
	LogicalHeight       float64 `json:"logicalHeight,omitempty"`
	LogicalSizeSource   string  `json:"logicalSizeSource"`
	PNGValidated        bool    `json:"pngValidated"`
	DimensionsValidated bool    `json:"dimensionsValidated"`
	FormatValidated     bool    `json:"formatValidated"`
	ValidationStatus    string  `json:"validationStatus"`
	PanelFormat         string  `json:"panelFormat,omitempty"`
	SourcePath          string  `json:"sourcePath,omitempty"`
	DownloadDir         string  `json:"downloadDir,omitempty"`
	DiagnosticsDir      string  `json:"diagnosticsDir,omitempty"`
	PanelTxt            string  `json:"panelText,omitempty"`

	RenderBounds *SliceRenderBounds `json:"renderBounds,omitempty"`
}

type SliceRenderBounds struct {
	OffsetX float64 `json:"offsetX"`
	OffsetY float64 `json:"offsetY"`
	Width   float64 `json:"width"`
	Height  float64 `json:"height"`
}

// findSliceLayer shares the tree lookup between the ordinary and D2C⁺ views.
// It returns a fresh point without clicking or changing the export preset.
func (a *Automation) findSliceLayer(ctx context.Context, options SliceOptions) (Point, error) {
	page := strings.TrimSpace(options.Page)
	if page != "" {
		if err := a.SelectPage(ctx, page); err != nil {
			return Point{}, fmt.Errorf("选择页面 %q 失败：%w", page, err)
		}
	}
	if err := a.ensureDevMode(ctx); err != nil {
		return Point{}, err
	}
	parents := options.Board.ExpansionIDs()
	point, err := a.findExpandedRow(ctx, options.LayerID, "", parents, true)
	if ctxErr := ctx.Err(); ctxErr != nil {
		return Point{}, ctxErr
	}
	if err == nil {
		return point, nil
	}
	// Some deep rows only mount in D2C⁺. Recheck the page before using that tree.
	if plusErr := a.EnsureD2CPlus(ctx); plusErr != nil {
		return Point{}, fmt.Errorf("%w；切换 D2C⁺ 失败：%w", err, plusErr)
	}
	if page != "" {
		if err := a.SelectPage(ctx, page); err != nil {
			return Point{}, fmt.Errorf("切换 D2C⁺ 后复核页面 %q 失败：%w", page, err)
		}
	}
	return a.findExpandedRow(ctx, options.LayerID, "", parents, true)
}

func (a *Automation) ExportSlice(ctx context.Context, options SliceOptions) (result SliceResult, resultErr error) {
	defer func() {
		if resultErr != nil && options.DiagnosticsDir != "" && a.Editor != nil && ctx.Err() == nil {
			resultErr = errors.Join(resultErr, a.saveSliceDiagnostic(ctx, options.DiagnosticsDir, "failed", Point{}))
		}
	}()
	if !targetIDPattern.MatchString(options.LayerID) {
		return SliceResult{}, fmt.Errorf("layer id 必须形如 645:14101")
	}
	if err := validateSliceScale(options.Scale); err != nil {
		return SliceResult{}, err
	}
	if options.Format == "" {
		options.Format = "svg"
	}
	if options.Format != "svg" && options.Format != "png" {
		return SliceResult{}, fmt.Errorf("format 只能是 svg 或 png")
	}
	dimensions, err := resolveSliceDimensions(
		options.Board, options.LayerID, options.LayerSize, options.Scale, options.Format == "png",
	)
	if err != nil {
		return SliceResult{}, err
	}
	// Fast path: direct FusionCore Skia/WASM export works on ANY board or sub-layer
	// at arbitrary scale (1x/2x/3x PNG or SVG) in ~200ms without requiring export presets.
	if _, hasMainWorld := a.Editor.(mainWorldEvaluator); hasMainWorld {
		if wasmRes, wasmErr := a.tryExportSliceWASM(ctx, options, dimensions); wasmErr == nil {
			return wasmRes, nil
		}
	}
	point, err := a.findSliceLayer(ctx, options)
	if err != nil {
		return SliceResult{}, err
	}
	if err := a.Click(ctx, a.Editor, point); err != nil {
		return SliceResult{}, err
	}
	if err := a.waitForSliceNodeSelected(ctx, options.LayerID, 10*time.Second); err != nil {
		return SliceResult{}, fmt.Errorf("图层未被精确选中：%w", err)
	}
	// Focus the selected layer/board into the WebGL viewport so its textures and
	// slice thumbnail finish rendering before clicking Export.
	_ = a.PressShift2(ctx)
	time.Sleep(300 * time.Millisecond)
	if err := a.openSlicePanel(ctx); err != nil {
		return SliceResult{}, err
	}
	panelText, err := a.readSlicePanelText(ctx)
	if err != nil {
		return SliceResult{}, err
	}
	appliedScale, err := a.setSliceScale(ctx, options.Scale)
	if err != nil {
		return SliceResult{}, err
	}
	panelFormat, err := a.requireSlicePanelFormat(ctx, options.Format)
	if err != nil {
		return SliceResult{}, err
	}
	if err := a.requireSliceNodeSelected(ctx, options.LayerID); err != nil {
		return SliceResult{}, fmt.Errorf("导出前图层身份复核失败：%w", err)
	}
	downloadDir, err := a.prepareSliceDownloadDir(ctx)
	if err != nil {
		return SliceResult{}, err
	}
	before, err := snapshotDirectory(downloadDir)
	if err != nil {
		return SliceResult{}, fmt.Errorf("读取私有下载目录快照失败：%w", err)
	}
	button, err := a.waitStableSliceDownloadButton(ctx, 5*time.Second)
	if err != nil {
		return SliceResult{}, err
	}
	if err := a.saveSliceDiagnostic(ctx, options.DiagnosticsDir, "before-download", button); err != nil {
		return SliceResult{}, err
	}
	stopDiagnostics := a.recordSliceDownloadEvents(ctx, options.DiagnosticsDir)
	defer func() {
		resultErr = errors.Join(resultErr, stopDiagnostics())
	}()
	if err := a.Click(ctx, a.Editor, button); err != nil {
		return SliceResult{}, err
	}
	waitBudget := sliceDownloadWait(ctx)
	downloaded, err := waitForNewDownloadWithRetry(ctx, downloadDir, before, waitBudget, options.Format, func() {
		if ctx.Err() != nil {
			return
		}
		// Never re-click if Modao is already showing its exporting overlay.
		if exporting, _ := a.evaluateBool(ctx, a.Editor, `/正在导出/.test(document.body?.innerText || '')`); exporting {
			return
		}
		if a.requireSliceNodeSelected(ctx, options.LayerID) != nil {
			return
		}
		if _, fmtErr := a.requireSlicePanelFormat(ctx, options.Format); fmtErr != nil {
			return
		}
		if retryBtn, btnErr := a.findSliceDownloadButton(ctx); btnErr == nil {
			_ = a.Click(ctx, a.Editor, retryBtn)
		}
	})
	if err != nil {
		if diagnosticErr := a.saveSliceDiagnostic(ctx, options.DiagnosticsDir, "download-failed", button); diagnosticErr != nil {
			return SliceResult{}, fmt.Errorf("%w；采集诊断失败：%v", err, diagnosticErr)
		}
		return SliceResult{}, err
	}
	if _, err := a.requireSlicePanelFormat(ctx, options.Format); err != nil {
		return SliceResult{}, fmt.Errorf("导出后格式复核失败（下载源 %s）：%w", downloaded, err)
	}
	if err := a.requireSliceNodeSelected(ctx, options.LayerID); err != nil {
		return SliceResult{}, fmt.Errorf("导出后图层身份复核失败（下载源 %s）：%w", downloaded, err)
	}
	out := options.Out
	if out == "" {
		out = filepath.Join(a.Config.Paths.OutRoot, "slices", filepath.Base(downloaded))
	}
	published, err := publishSliceDownload(downloaded, out, options.Format, dimensions)
	if err != nil {
		return SliceResult{}, err
	}
	return SliceResult{
		LayerID: options.LayerID, BoardID: options.Board.ID, Page: options.Page, Scale: options.Scale,
		AppliedScale: appliedScale, ScaleValidated: true,
		Format: options.Format, Out: out, Bytes: published.Bytes, SHA256: published.SHA256,
		Width: published.Width, Height: published.Height,
		LogicalWidth: dimensions.Width, LogicalHeight: dimensions.Height,
		LogicalSizeSource: dimensions.Source, PNGValidated: published.PNGValidated,
		DimensionsValidated: published.DimensionsValidated, FormatValidated: true,
		ValidationStatus: published.Status, PanelFormat: panelFormat,
		SourcePath: downloaded, DownloadDir: downloadDir, DiagnosticsDir: options.DiagnosticsDir,
		PanelTxt: panelText,
	}, nil
}

func sliceDownloadWait(ctx context.Context) time.Duration {
	const fallback = 60 * time.Second
	deadline, ok := ctx.Deadline()
	if !ok {
		return fallback
	}
	remaining := time.Until(deadline) - 2*time.Second
	if remaining > fallback {
		return remaining
	}
	if remaining < 5*time.Second {
		if until := time.Until(deadline); until > time.Second {
			return until
		}
		return time.Second
	}
	return remaining
}

func validateSliceScale(scale float64) error {
	if math.IsNaN(scale) || math.IsInf(scale, 0) || scale <= 0 {
		return fmt.Errorf("scale 必须是有限正数，收到 %v", scale)
	}
	return nil
}

type sliceDimensions struct {
	Width          float64
	Height         float64
	ExpectedWidth  int
	ExpectedHeight int
	Known          bool
	Source         string
}

func resolveSliceDimensions(board Target, layerID, layerSize string, scale float64, requireBoardSize bool) (sliceDimensions, error) {
	if err := validateSliceScale(scale); err != nil {
		return sliceDimensions{}, err
	}
	if layerID == board.ID {
		if strings.TrimSpace(board.Size) == "" {
			if requireBoardSize {
				return sliceDimensions{}, fmt.Errorf("PNG 整板导出必须提供可信 Board.Size")
			}
			return sliceDimensions{Source: SliceSizeSourceUnverified}, nil
		}
		width, height, err := ParseSize(board.Size)
		if err != nil {
			return sliceDimensions{}, fmt.Errorf("Board.Size 无效：%w", err)
		}
		return makeSliceDimensions(float64(width), float64(height), SliceSizeSourceBoard, scale)
	}
	if strings.TrimSpace(layerSize) == "" {
		return sliceDimensions{Source: SliceSizeSourceUnverified}, nil
	}
	width, height, err := ParseSliceLayerSize(layerSize)
	if err != nil {
		return sliceDimensions{}, err
	}
	return makeSliceDimensions(width, height, SliceSizeSourceLayer, scale)
}

// ParseSliceLayerSize parses an explicitly measured logical layer size.
func ParseSliceLayerSize(value string) (float64, float64, error) {
	parts := strings.Split(strings.ToLower(strings.TrimSpace(value)), "x")
	if len(parts) != 2 || strings.TrimSpace(parts[0]) == "" || strings.TrimSpace(parts[1]) == "" {
		return 0, 0, fmt.Errorf("layer size 必须形如 96x36.5，收到 %q", value)
	}
	width, err := strconv.ParseFloat(strings.TrimSpace(parts[0]), 64)
	if err != nil || math.IsNaN(width) || math.IsInf(width, 0) || width <= 0 {
		return 0, 0, fmt.Errorf("layer size 宽度必须是有限正数，收到 %q", value)
	}
	height, err := strconv.ParseFloat(strings.TrimSpace(parts[1]), 64)
	if err != nil || math.IsNaN(height) || math.IsInf(height, 0) || height <= 0 {
		return 0, 0, fmt.Errorf("layer size 高度必须是有限正数，收到 %q", value)
	}
	return width, height, nil
}

// CheckDeclaredPNGSize checks a measured target before fetching its design.
// An absent measurement leaves size validation to the renderer and PNG reader.
func CheckDeclaredPNGSize(size string, scale float64) error {
	if size == "" {
		return nil
	}
	width, height, err := ParseSliceLayerSize(size)
	if err != nil {
		return err
	}
	return checkSlicePixelBudget(width, height, scale)
}

func checkSlicePixelBudget(width, height, scale float64) error {
	w, h := roundedSlicePixels(width, scale), roundedSlicePixels(height, scale)
	const limit = float64(imageops.MaxImagePixels)
	if w <= limit && h <= limit && w*h <= limit {
		return nil
	}
	message := fmt.Sprintf("逻辑尺寸乘倍率后像素数超限：%.0fx%.0f > %d", w, h, imageops.MaxImagePixels)
	// Leave room for rounding both the displayed scale and the output dimensions.
	maxScale := min(math.Sqrt(limit/width)/math.Sqrt(height), limit/max(width, height))
	hint := strconv.FormatFloat(maxScale*0.96, 'g', 2, 64)
	suggested, _ := strconv.ParseFloat(hint, 64)
	sw, sh := roundedSlicePixels(width, suggested), roundedSlicePixels(height, suggested)
	if sw >= 1 && sh >= 1 && sw*sh <= limit {
		message += fmt.Sprintf("；可尝试 --scale %s（约 %.0fx%.0f 像素）", hint, sw, sh)
	}
	return errors.New(message)
}

func makeSliceDimensions(width, height float64, source string, scale float64) (sliceDimensions, error) {
	if err := checkSlicePixelBudget(width, height, scale); err != nil {
		return sliceDimensions{}, err
	}
	expectedWidth, err := sliceScaledPixels(width, scale)
	if err != nil {
		return sliceDimensions{}, err
	}
	expectedHeight, err := sliceScaledPixels(height, scale)
	if err != nil {
		return sliceDimensions{}, err
	}
	return sliceDimensions{
		Width: width, Height: height, ExpectedWidth: expectedWidth,
		ExpectedHeight: expectedHeight, Known: true, Source: source,
	}, nil
}

func sliceScaledPixels(value, scale float64) (int, error) {
	scaled := value * scale
	if math.IsNaN(scaled) || math.IsInf(scaled, 0) || scaled <= 0 {
		return 0, fmt.Errorf("逻辑尺寸乘倍率后无效：%g * %g", value, scale)
	}
	rounded := roundedSlicePixels(value, scale)
	if rounded < 1 || rounded > float64(imageops.MaxImagePixels) {
		return 0, fmt.Errorf("逻辑尺寸乘倍率后超出范围：%g * %g", value, scale)
	}
	return int(rounded), nil
}

// Multiply the logical size and scale as their round-trip decimal values.
// A binary product can land on either side of an exact half pixel.
func roundedSlicePixels(value, scale float64) float64 {
	product := value * scale
	if value == 1 || scale == 1 || math.IsNaN(product) || math.IsInf(product, 0) ||
		(math.Trunc(value) == value && math.Trunc(scale) == scale) {
		return math.Round(product)
	}
	length, _ := new(big.Rat).SetString(strconv.FormatFloat(value, 'g', -1, 64))
	factor, _ := new(big.Rat).SetString(strconv.FormatFloat(scale, 'g', -1, 64))
	rounded, _ := strconv.ParseFloat(length.Mul(length, factor).FloatString(0), 64)
	return rounded
}

func (a *Automation) prepareSliceDownloadDir(ctx context.Context) (string, error) {
	if strings.TrimSpace(a.Config.Paths.Downloads) == "" {
		return "", fmt.Errorf("未配置切图下载目录")
	}
	if a.Browser == nil {
		return "", fmt.Errorf("浏览器未初始化，无法设置私有下载目录")
	}
	if err := os.MkdirAll(a.Config.Paths.Downloads, 0o700); err != nil {
		return "", fmt.Errorf("创建切图下载根目录失败：%w", err)
	}
	dir, err := os.MkdirTemp(a.Config.Paths.Downloads, "slice-*")
	if err != nil {
		return "", fmt.Errorf("创建本次切图私有下载目录失败：%w", err)
	}
	if err := a.Browser.Call(ctx, "Browser.setDownloadBehavior", map[string]any{
		"behavior": "allow", "downloadPath": dir, "eventsEnabled": true,
	}, nil); err != nil {
		return "", fmt.Errorf("设置本次切图私有下载目录失败：%w", err)
	}
	return dir, nil
}

type slicePanelTabCandidate struct {
	Index    int     `json:"index"`
	X        float64 `json:"x"`
	Y        float64 `json:"y"`
	Width    float64 `json:"width"`
	Height   float64 `json:"height"`
	Contains []int   `json:"contains"`
}

type slicePanelTabState struct {
	PanelFound bool                     `json:"panelFound"`
	Candidates []slicePanelTabCandidate `json:"candidates"`
}

func (a *Automation) openSlicePanel(ctx context.Context) error {
	var state slicePanelTabState
	if err := a.evaluateInto(ctx, a.Editor, `(() => {
	  const visible = (node) => {
	    if (!node) return false;
	    const rect = node.getBoundingClientRect();
	    return rect.width > 0 && rect.height > 0;
	  };
	  const clean = (value) => (value || '').replace(/\s+/g, ' ').trim();
	  const panel = [...document.querySelectorAll('.right-panel-wrapper, .right-panel')].find(visible);
	  if (!panel) return {panelFound:false,candidates:[]};
	  const matches = [...panel.querySelectorAll('*')].filter((node) =>
	    visible(node) && clean(node.textContent) === '切图'
	  );
	  const candidates = matches.map((node, index) => {
	    const rect = node.getBoundingClientRect();
	    return {
	      index,
	      x:rect.x,
	      y:rect.y,
	      width:rect.width,
	      height:rect.height,
	      contains:[]
	    };
	  });
	  for (const candidate of candidates) {
	    candidate.contains = candidates
	      .filter((other) => other !== candidate && matches[candidate.index].contains(matches[other.index]))
	      .map((other) => other.index);
	  }
	  return {panelFound:true,candidates};
	})()`, &state); err != nil {
		return err
	}
	point, err := selectSlicePanelTab(state)
	if err != nil {
		return err
	}
	if err := a.Click(ctx, a.Editor, point); err != nil {
		return fmt.Errorf("点击右侧面板「切图」tab 失败：%w", err)
	}
	if err := a.waitForSliceScaleControl(ctx, 5*time.Second); err != nil {
		return fmt.Errorf("右侧「切图」面板未就绪：%w", err)
	}
	return nil
}

func selectSlicePanelTab(state slicePanelTabState) (Point, error) {
	if !state.PanelFound {
		return Point{}, fmt.Errorf("找不到可见的右侧面板，无法打开「切图」tab")
	}
	innermost := make([]slicePanelTabCandidate, 0, len(state.Candidates))
	for _, candidate := range state.Candidates {
		containsAnother := false
		for _, other := range state.Candidates {
			if other.Index == candidate.Index {
				continue
			}
			if slicesContainsInt(candidate.Contains, other.Index) {
				containsAnother = true
				break
			}
		}
		if !containsAnother {
			innermost = append(innermost, candidate)
		}
	}
	if len(innermost) != 1 {
		return Point{}, fmt.Errorf("右侧面板「切图」tab 必须唯一，实际命中 %d 个", len(innermost))
	}
	tab := innermost[0]
	if tab.Width <= 0 || tab.Height <= 0 {
		return Point{}, fmt.Errorf("右侧面板「切图」tab 尺寸无效")
	}
	return Point{X: tab.X + tab.Width/2, Y: tab.Y + tab.Height/2}, nil
}

type sliceScaleControlState struct {
	PanelFound     bool `json:"panelFound"`
	CandidateCount int  `json:"candidateCount"`
	PageSlices     bool `json:"pageSlices"`
	ExportButton   bool `json:"exportButton"`
}

const sliceScaleCandidateFilter = `
  const candidates = [...panel.querySelectorAll('input')].filter((input) => {
    if (!visible(input) || input.disabled || input.readOnly) return false;
    if (!['', 'text', 'number'].includes(String(input.type || '').toLowerCase())) return false;
    const semantics = [
      input.getAttribute('aria-label'), input.getAttribute('placeholder'),
      input.getAttribute('title'), input.getAttribute('name'), input.labels?.[0]?.innerText
    ].join(' ');
    return input.classList.contains('export-panel--input__size') ||
      /^\d+(?:\.\d+)?x$/i.test(clean(input.value)) ||
      /(?:倍率|缩放|(?:^|[^a-z])scale(?:[^a-z]|$))/i.test(semantics);
  });`

const missingSlicePresetMessage = "已打开切图面板，但当前图层没有导出预设：只有「查看当前页面所有切图」，没有倍率行或图层导出按钮；请优先检查 D2C raw.css 中的内联 SVG / content-id 原图，或让设计师为该图层添加导出预设"

func (a *Automation) waitForSliceScaleControl(ctx context.Context, timeout time.Duration) error {
	deadline := time.Now().Add(timeout)
	lastCount := -1
	lastMissingPreset := false
	missingPresetStreak := 0
	var lastErr error
	for {
		var state sliceScaleControlState
		err := a.evaluateInto(ctx, a.Editor, `(() => {
		  const visible = (node) => {
		    if (!node) return false;
		    const rect = node.getBoundingClientRect();
		    return rect.width > 0 && rect.height > 0;
		  };
		  const clean = (value) => (value || '').replace(/\s+/g, ' ').trim();
		  const panel = [...document.querySelectorAll('.right-panel-wrapper, .right-panel')].find(visible);
		  if (!panel) return {panelFound:false,candidateCount:0};
		  `+sliceScaleCandidateFilter+`
		  const pageSlices = [...panel.querySelectorAll('button')].some((node) =>
		    visible(node) && clean(node.textContent) === '查看当前页面所有切图');
		  const exportButton = [...panel.querySelectorAll('button.export-panel--export-btn')].some(visible);
		  return {panelFound:true,candidateCount:candidates.length,pageSlices,exportButton};
		})()`, &state)
		if err == nil {
			lastErr = nil
			lastCount = state.CandidateCount
			lastMissingPreset = state.PanelFound && state.PageSlices && !state.ExportButton && state.CandidateCount == 0
			if state.PanelFound && state.CandidateCount == 1 {
				return nil
			}
			if state.CandidateCount > 1 {
				return fmt.Errorf("倍率输入框必须唯一，实际命中 %d 个", state.CandidateCount)
			}
			if lastMissingPreset {
				missingPresetStreak++
				if missingPresetStreak >= 3 {
					return errors.New(missingSlicePresetMessage)
				}
			} else {
				missingPresetStreak = 0
			}
		} else {
			lastErr = err
			lastCount = -1
			lastMissingPreset = false
			missingPresetStreak = 0
		}
		if time.Now().After(deadline) {
			if lastErr != nil {
				return fmt.Errorf("等待切图面板倍率控件超时：%w", lastErr)
			}
			if lastMissingPreset {
				return errors.New(missingSlicePresetMessage)
			}
			return fmt.Errorf("等待切图面板倍率控件超时（最近命中 %d 个）", lastCount)
		}
		select {
		case <-ctx.Done():
			return ctx.Err()
		case <-time.After(200 * time.Millisecond):
		}
	}
}

func (a *Automation) readSlicePanelText(ctx context.Context) (string, error) {
	var state struct {
		Found bool   `json:"found"`
		Text  string `json:"text"`
	}
	if err := a.evaluateInto(ctx, a.Editor, `(() => {
	  const visible = (node) => {
	    if (!node) return false;
	    const rect = node.getBoundingClientRect();
	    return rect.width > 0 && rect.height > 0;
	  };
	  const panel = [...document.querySelectorAll('.right-panel-wrapper, .right-panel')].find(visible);
	  if (!panel) return {found:false,text:''};
	  return {found:true,text:(panel.innerText || '').trim().slice(0, 4000)};
	})()`, &state); err != nil {
		return "", err
	}
	if !state.Found {
		return "", fmt.Errorf("找不到可见的右侧面板")
	}
	return state.Text, nil
}

type sliceScaleMutation struct {
	PanelFound     bool   `json:"panelFound"`
	CandidateCount int    `json:"candidateCount"`
	Before         string `json:"before"`
	InputPoint     *Point `json:"inputPoint"`
	SelectBtnPoint *Point `json:"selectBtnPoint"`
}

func (a *Automation) waitSliceScaleReadback(ctx context.Context, expected float64, timeout time.Duration) (float64, string, error) {
	deadline := time.Now().Add(timeout)
	stable := 0
	var lastValue string
	var lastErr error
	for {
		var readback struct {
			CandidateCount int    `json:"candidateCount"`
			Value          string `json:"value"`
		}
		err := a.evaluateInto(ctx, a.Editor, `(() => {
		  const visible = (node) => {
		    const rect = node.getBoundingClientRect();
		    return rect.width > 0 && rect.height > 0;
		  };
		  const clean = (value) => (value || '').replace(/\s+/g, ' ').trim();
		  const panel = [...document.querySelectorAll('.right-panel-wrapper, .right-panel')].find(visible);
		  if (!panel) return {candidateCount:0,value:''};
		  `+sliceScaleCandidateFilter+`
		  return {candidateCount:candidates.length,value:candidates.length === 1 ? clean(candidates[0].value) : ''};
		})()`, &readback)
		if err != nil {
			lastErr = err
			stable = 0
		} else if readback.CandidateCount != 1 {
			return 0, "", fmt.Errorf("倍率稳定回读时必须唯一，实际命中 %d 个，拒绝继续", readback.CandidateCount)
		} else {
			lastValue = readback.Value
			if valErr := validateSliceScaleReadback(readback.Value, expected); valErr == nil {
				stable++
				if stable >= 2 {
					applied, ok := parseSliceScaleValue(readback.Value)
					if !ok {
						return 0, readback.Value, fmt.Errorf("倍率稳定回读值无法解析：%q", readback.Value)
					}
					return applied, readback.Value, nil
				}
			} else {
				lastErr = valErr
				stable = 0
			}
		}
		if time.Now().After(deadline) {
			if lastErr != nil {
				return 0, lastValue, fmt.Errorf("倍率稳定回读失败：%w", lastErr)
			}
			return 0, lastValue, fmt.Errorf("倍率稳定回读超时")
		}
		select {
		case <-ctx.Done():
			return 0, lastValue, ctx.Err()
		case <-time.After(180 * time.Millisecond):
		}
	}
}

func (a *Automation) applySliceScaleViaCDPInput(ctx context.Context, inputPoint Point, value string) error {
	if err := a.Click(ctx, a.Editor, inputPoint); err != nil {
		return err
	}
	_, _ = a.Editor.Evaluate(ctx, `(() => {
	  const visible = (node) => {
	    if (!node) return false;
	    const rect = node.getBoundingClientRect();
	    return rect.width > 0 && rect.height > 0;
	  };
	  const clean = (v) => (v || '').replace(/\s+/g, ' ').trim();
	  const panel = [...document.querySelectorAll('.right-panel-wrapper, .right-panel')].find(visible);
	  if (!panel) return false;
	  `+sliceScaleCandidateFilter+`
	  if (candidates.length !== 1) return false;
	  const input = candidates[0];
	  input.focus();
	  input.select();
	  return true;
	})()`)
	_ = a.Editor.Call(ctx, "Input.dispatchKeyEvent", map[string]any{
		"type": "keyDown", "key": "Backspace", "code": "Backspace",
		"windowsVirtualKeyCode": 8, "nativeVirtualKeyCode": 8,
	}, nil)
	_ = a.Editor.Call(ctx, "Input.dispatchKeyEvent", map[string]any{
		"type": "keyUp", "key": "Backspace", "code": "Backspace",
		"windowsVirtualKeyCode": 8, "nativeVirtualKeyCode": 8,
	}, nil)
	if err := a.Editor.Call(ctx, "Input.insertText", map[string]any{"text": value}, nil); err != nil {
		return err
	}
	_ = a.Editor.Call(ctx, "Input.dispatchKeyEvent", map[string]any{
		"type": "keyDown", "key": "Enter", "code": "Enter",
		"windowsVirtualKeyCode": 13, "nativeVirtualKeyCode": 13,
	}, nil)
	_ = a.Editor.Call(ctx, "Input.dispatchKeyEvent", map[string]any{
		"type": "keyUp", "key": "Enter", "code": "Enter",
		"windowsVirtualKeyCode": 13, "nativeVirtualKeyCode": 13,
	}, nil)
	_, _ = a.Editor.Evaluate(ctx, `document.activeElement?.blur?.()`)
	return nil
}

func (a *Automation) applySliceScaleViaDropdown(ctx context.Context, selectBtnPoint Point, expected float64) error {
	if err := a.Click(ctx, a.Editor, selectBtnPoint); err != nil {
		return err
	}
	time.Sleep(250 * time.Millisecond)
	var items []struct {
		Text string  `json:"text"`
		X    float64 `json:"x"`
		Y    float64 `json:"y"`
	}
	if err := a.evaluateInto(ctx, a.Editor, fmt.Sprintf(`(() => {
	  const visible = (node) => {
	    if (!node) return false;
	    const rect = node.getBoundingClientRect();
	    return rect.width > 0 && rect.height > 0;
	  };
	  const clean = (v) => (v || '').replace(/\s+/g, ' ').trim();
	  const anchorX = %g, anchorY = %g;
	  const seen = new Set();
	  const out = [];
	  const pushNode = (node) => {
	    if (!node || seen.has(node) || !visible(node)) return;
	    const text = clean(node.textContent);
	    if (!text || text.length > 16) return;
	    const rect = node.getBoundingClientRect();
	    if (rect.width > 260 || rect.height > 60) return;
	    seen.add(node);
	    out.push({text, x: rect.x + rect.width / 2, y: rect.y + rect.height / 2});
	  };
	  for (const node of document.querySelectorAll('.px-select-dropdown--item, .export-panel--select-item, [class*="dropdown"] [class*="item"], [class*="popover"] li, [class*="menu"] [class*="item"], [role="option"]')) {
	    pushNode(node);
	  }
	  if (out.length === 0) {
	    for (const node of document.querySelectorAll('div, li, span')) {
	      if (node.children.length > 1 || !visible(node)) continue;
	      const text = clean(node.textContent);
	      if (!/^\d+(?:\.\d+)?[xX倍]$/.test(text)) continue;
	      const rect = node.getBoundingClientRect();
	      if (Math.abs(rect.x - anchorX) > 220 || rect.y < anchorY - 40 || rect.y > anchorY + 420) continue;
	      pushNode(node);
	    }
	  }
	  return out;
	})()`, selectBtnPoint.X, selectBtnPoint.Y), &items); err != nil {
		return err
	}
	matched := make([]Point, 0, 1)
	for _, item := range items {
		text := strings.TrimSuffix(strings.TrimSpace(item.Text), "倍")
		if parsed, ok := parseSliceScaleValue(text); ok && sliceScaleEqual(parsed, expected) {
			matched = append(matched, Point{X: item.X, Y: item.Y})
		}
	}
	if len(matched) == 0 {
		return fmt.Errorf("倍率下拉菜单中没有匹配 %gx 的选项", expected)
	}
	return a.Click(ctx, a.Editor, matched[0])
}

func (a *Automation) setSliceScale(ctx context.Context, scale float64) (float64, error) {
	if err := validateSliceScale(scale); err != nil {
		return 0, err
	}
	value := strconv.FormatFloat(scale, 'f', -1, 64)
	var mutation sliceScaleMutation
	expression := fmt.Sprintf(`(async () => {
	  const visible = (node) => {
	    if (!node) return false;
	    const rect = node.getBoundingClientRect();
	    return rect.width > 0 && rect.height > 0;
	  };
	  const clean = (value) => (value || '').replace(/\s+/g, ' ').trim();
	  const panel = [...document.querySelectorAll('.right-panel-wrapper, .right-panel')].find(visible);
	  if (!panel) return {panelFound:false,candidateCount:0,before:''};
	  `+sliceScaleCandidateFilter+`
	  if (candidates.length !== 1) {
	    return {panelFound:true,candidateCount:candidates.length,before:''};
	  }
	  const input = candidates[0];
	  const before = clean(input.value);
	  const rect = input.getBoundingClientRect();
	  const row = input.closest('.export-panel--item, .export-panel--row, .export-panel--setting') || input.parentElement;
	  const selectBtn = row?.querySelector('.export-panel--select-btn') || panel.querySelector('.export-panel--select-btn');
	  let selectBtnPoint = null;
	  if (selectBtn && visible(selectBtn)) {
	    const sr = selectBtn.getBoundingClientRect();
	    selectBtnPoint = {x: sr.x + sr.width / 2, y: sr.y + sr.height / 2};
	  }
	  const inputPoint = {x: rect.x + rect.width / 2, y: rect.y + rect.height / 2};
	  // Keep HTMLInputElement setter path when no dropdown button is present (e.g. unit tests or custom inputs).
	  const setter = Object.getOwnPropertyDescriptor(HTMLInputElement.prototype, 'value')?.set;
	  if (setter && !selectBtnPoint) {
	    input.focus();
	    setter.call(input, %q);
	    input.dispatchEvent(new InputEvent('input', {bubbles:true, inputType:'insertText', data:%q}));
	    input.dispatchEvent(new Event('change', {bubbles:true}));
	    input.blur();
	  }
	  return {panelFound:true,candidateCount:1,before,inputPoint,selectBtnPoint};
	})()`, value, value)
	if err := a.evaluateInto(ctx, a.Editor, expression, &mutation); err != nil {
		return 0, err
	}
	if !mutation.PanelFound {
		return 0, fmt.Errorf("找不到可见的右侧面板")
	}
	if mutation.CandidateCount != 1 {
		return 0, fmt.Errorf("倍率输入框必须唯一，实际命中 %d 个", mutation.CandidateCount)
	}
	// If already at target scale (or DOM setter already took effect in mock/simple input), confirm readback.
	if validateSliceScaleReadback(mutation.Before, scale) == nil || mutation.SelectBtnPoint == nil {
		applied, _, rbErr := a.waitSliceScaleReadback(ctx, scale, 900*time.Millisecond)
		if rbErr == nil {
			return applied, nil
		}
	}
	var lastErr error
	// Strategy 1 (preferred for live Modao): Select exact preset from native dropdown (.export-panel--select-btn).
	if mutation.SelectBtnPoint != nil && ctx.Err() == nil {
		if ddErr := a.applySliceScaleViaDropdown(ctx, *mutation.SelectBtnPoint, scale); ddErr == nil {
			if applied, _, err := a.waitSliceScaleReadback(ctx, scale, 1800*time.Millisecond); err == nil {
				return applied, nil
			} else {
				lastErr = err
			}
		} else {
			lastErr = ddErr
		}
	}
	// Strategy 2: Real CDP click + select-all + Backspace + insertText(numeric) + Enter.
	if mutation.InputPoint != nil && ctx.Err() == nil {
		if cdpErr := a.applySliceScaleViaCDPInput(ctx, *mutation.InputPoint, value); cdpErr == nil {
			if applied, _, err := a.waitSliceScaleReadback(ctx, scale, 1800*time.Millisecond); err == nil {
				return applied, nil
			} else {
				lastErr = err
			}
		} else {
			lastErr = cdpErr
		}
	}
	if lastErr != nil {
		return 0, lastErr
	}
	applied, _, err := a.waitSliceScaleReadback(ctx, scale, 1500*time.Millisecond)
	return applied, err
}

func validateSliceScaleReadback(value string, expected float64) error {
	actual, ok := parseSliceScaleValue(value)
	if !ok {
		return fmt.Errorf("输入框值不是有效倍率：%q", value)
	}
	if !sliceScaleEqual(actual, expected) {
		return fmt.Errorf("输入框倍率为 %g，期望 %g", actual, expected)
	}
	return nil
}

func parseSliceScaleValue(value string) (float64, bool) {
	value = strings.TrimSpace(value)
	if strings.HasSuffix(strings.ToLower(value), "x") {
		value = strings.TrimSpace(value[:len(value)-1])
	}
	scale, err := strconv.ParseFloat(value, 64)
	if err != nil || math.IsNaN(scale) || math.IsInf(scale, 0) || scale <= 0 {
		return 0, false
	}
	return scale, true
}

func sliceScaleEqual(left, right float64) bool {
	diff := math.Abs(left - right)
	if diff <= 1e-9 {
		return true
	}
	return diff <= math.Max(math.Abs(left), math.Abs(right))*1e-9
}

type sliceFormatCandidate struct {
	Tag   string `json:"tag"`
	Value string `json:"value"`
}

type sliceFormatState struct {
	PanelFound     bool                   `json:"panelFound"`
	CandidateCount int                    `json:"candidateCount"`
	Current        string                 `json:"current"`
	Candidates     []sliceFormatCandidate `json:"candidates"`
}

func (a *Automation) requireSlicePanelFormat(ctx context.Context, expected string) (string, error) {
	var state sliceFormatState
	if err := a.evaluateInto(ctx, a.Editor, `(() => {
	  const visible = (node) => {
	    if (!node) return false;
	    const rect = node.getBoundingClientRect();
	    return rect.width > 0 && rect.height > 0;
	  };
	  const clean = (value) => (value || '').replace(/\s+/g, ' ').trim();
	  const format = (value) => {
	    const normalized = clean(value).toUpperCase();
	    return normalized === 'PNG' || normalized === 'SVG' ? normalized : '';
	  };
	  const panel = [...document.querySelectorAll('.right-panel-wrapper, .right-panel')].find(visible);
	  if (!panel) return {panelFound:false,candidateCount:0,current:'',candidates:[]};
	  const controls = new Map();
	  const add = (control, value) => {
	    if (!control || !panel.contains(control) || !visible(control)) return;
	    const current = format(value);
	    if (!current) return;
	    controls.set(control, {control, tag:String(control.tagName || '').toLowerCase(), value:current});
	  };
	  for (const input of panel.querySelectorAll('input, select')) {
	    const selected = input.tagName === 'SELECT'
	      ? (input.selectedOptions?.[0]?.textContent || input.value)
	      : input.value;
	    add(input, selected);
	  }
	  for (const control of panel.querySelectorAll(
	    '[role="combobox"], [aria-haspopup], [class*="select"], [class*="dropdown"]'
	  )) {
	    add(control, control.innerText || control.textContent || '');
	  }
	  const entries = [...controls.values()];
	  const distinct = entries.filter((entry) =>
	    !entries.some((other) =>
	      other !== entry && entry.control.contains(other.control) && entry.value === other.value
	    )
	  );
	  distinct.sort((left, right) => (left.tag + left.value).localeCompare(right.tag + right.value));
	  return {
	    panelFound:true,
	    candidateCount:distinct.length,
	    current:distinct.length === 1 ? distinct[0].value : '',
	    candidates:distinct.map((entry) => ({tag:entry.tag,value:entry.value}))
	  };
	})()`, &state); err != nil {
		return "", err
	}
	return validateSlicePanelFormat(state, expected)
}

func validateSlicePanelFormat(state sliceFormatState, expected string) (string, error) {
	if !state.PanelFound {
		return "", fmt.Errorf("找不到可见的右侧面板，无法确认切图格式")
	}
	if state.CandidateCount != 1 || len(state.Candidates) != 1 || state.Current == "" {
		return "", fmt.Errorf("无法唯一确认切图面板格式控件（命中 %d 个），已停止导出", state.CandidateCount)
	}
	if !strings.EqualFold(state.Current, expected) {
		return "", fmt.Errorf("切图面板当前格式为 %s，请求为 %s，已停止导出", state.Current, strings.ToUpper(expected))
	}
	return state.Current, nil
}

type sliceNodeState struct {
	SelectedCount int      `json:"selectedCount"`
	MatchingCount int      `json:"matchingCount"`
	SelectedIDs   []string `json:"selectedIds"`
}

func (a *Automation) waitForSliceNodeSelected(ctx context.Context, layerID string, timeout time.Duration) error {
	deadline := time.Now().Add(timeout)
	var lastErr error
	for {
		state, err := a.readSliceNodeState(ctx, layerID)
		if err == nil {
			lastErr = validateSliceNodeState(state, layerID)
			if lastErr == nil {
				return nil
			}
		} else {
			lastErr = err
		}
		if time.Now().After(deadline) {
			if lastErr == nil {
				lastErr = fmt.Errorf("等待超时")
			}
			return lastErr
		}
		select {
		case <-ctx.Done():
			return ctx.Err()
		case <-time.After(200 * time.Millisecond):
		}
	}
}

func (a *Automation) requireSliceNodeSelected(ctx context.Context, layerID string) error {
	state, err := a.readSliceNodeState(ctx, layerID)
	if err != nil {
		return err
	}
	return validateSliceNodeState(state, layerID)
}

func (a *Automation) readSliceNodeState(ctx context.Context, layerID string) (sliceNodeState, error) {
	var state sliceNodeState
	err := a.evaluateInto(ctx, a.Editor, fmt.Sprintf(`(() => {
	  const wanted = %q;
	  const rows = [...document.querySelectorAll('.object-row')];
	  const selected = rows.filter((row) =>
	    row.classList.contains('object-row__selected') ||
	    [...row.classList].some((name) => name.includes('selected'))
	  );
	  return {
	    selectedCount:selected.length,
	    matchingCount:selected.filter((row) => row.id === wanted).length,
	    selectedIds:selected.map((row) => row.id || '')
	  };
	})()`, layerID), &state)
	return state, err
}

func validateSliceNodeState(state sliceNodeState, layerID string) error {
	if state.SelectedCount != 1 || state.MatchingCount != 1 ||
		len(state.SelectedIDs) != 1 || state.SelectedIDs[0] != layerID {
		return fmt.Errorf(
			"当前选中图层不是唯一精确目标 %s（选中 %d 个，命中目标 %d 个）",
			layerID, state.SelectedCount, state.MatchingCount,
		)
	}
	return nil
}

type sliceDownloadCandidate struct {
	Index    int     `json:"index"`
	Semantic bool    `json:"semantic"`
	Disabled bool    `json:"disabled"`
	Contains []int   `json:"contains"`
	X        float64 `json:"x"`
	Y        float64 `json:"y"`
	Width    float64 `json:"width"`
	Height   float64 `json:"height"`
}

type sliceDownloadButtonState struct {
	PanelFound bool                     `json:"panelFound"`
	Candidates []sliceDownloadCandidate `json:"candidates"`
}

func (a *Automation) waitSlicePreviewReady(ctx context.Context, timeout time.Duration) {
	deadline := time.Now().Add(timeout)
	for {
		ready, err := a.evaluateBool(ctx, a.Editor, `(() => {
		  const visible = (node) => {
		    if (!node) return false;
		    const r = node.getBoundingClientRect();
		    return r.width > 0 && r.height > 0;
		  };
		  const panel = [...document.querySelectorAll('.right-panel-wrapper, .right-panel')].find(visible);
		  if (!panel) return false;
		  const previewImg = [...panel.querySelectorAll('img')].find((node) => {
		    const r = node.getBoundingClientRect();
		    return r.width >= 16 && r.height >= 16 && node.complete && node.naturalWidth > 0;
		  });
		  if (previewImg) return true;
		  const previewCanvas = [...panel.querySelectorAll('canvas')].find((node) => {
		    const r = node.getBoundingClientRect();
		    return r.width >= 16 && r.height >= 16;
		  });
		  if (previewCanvas) return true;
		  const btn = panel.querySelector('button.export-panel--export-btn');
		  if (btn && btn.getBoundingClientRect().y >= 280) return true;
		  return false;
		})()`)
		if err == nil && ready {
			return
		}
		if time.Now().After(deadline) {
			return
		}
		select {
		case <-ctx.Done():
			return
		case <-time.After(250 * time.Millisecond):
		}
	}
}

func (a *Automation) waitStableSliceDownloadButton(ctx context.Context, timeout time.Duration) (Point, error) {
	a.waitSlicePreviewReady(ctx, 20*time.Second)
	deadline := time.Now().Add(timeout)
	var prev Point
	hasPrev := false
	stableCount := 0
	var lastErr error
	for {
		pt, err := a.findSliceDownloadButton(ctx)
		if err == nil {
			lastErr = nil
			if hasPrev && math.Abs(pt.X-prev.X) < 1 && math.Abs(pt.Y-prev.Y) < 1 {
				stableCount++
				if stableCount >= 2 {
					return pt, nil
				}
			} else {
				prev, hasPrev, stableCount = pt, true, 0
			}
		} else {
			lastErr = err
			hasPrev, stableCount = false, 0
		}
		if time.Now().After(deadline) {
			if hasPrev {
				return prev, nil
			}
			return Point{}, lastErr
		}
		select {
		case <-ctx.Done():
			return Point{}, ctx.Err()
		case <-time.After(250 * time.Millisecond):
		}
	}
}

func (a *Automation) findSliceDownloadButton(ctx context.Context) (Point, error) {
	var state sliceDownloadButtonState
	if err := a.evaluateInto(ctx, a.Editor, `(() => {
	  const visible = (node) => {
	    if (!node) return false;
	    const rect = node.getBoundingClientRect();
	    return rect.width > 0 && rect.height > 0;
	  };
	  const clean = (value) => (value || '').replace(/\s+/g, ' ').trim();
	  const panel = [...document.querySelectorAll('.right-panel-wrapper, .right-panel')].find(visible);
	  if (!panel) return {panelFound:false,candidates:[]};
	  const matches = [...panel.querySelectorAll('button, [role="button"], .px-button, [class*="button"]')]
	    .filter((node) => visible(node) && /下载|导出/.test(clean(node.textContent)));
	  const candidates = matches.map((node, index) => {
	    const rect = node.getBoundingClientRect();
	    return {
	      index,
	      semantic:node.matches('button, [role="button"], .px-button'),
	      disabled:node.disabled === true ||
	        node.getAttribute('aria-disabled') === 'true' ||
	        Boolean(node.closest?.('[aria-disabled="true"], [disabled]')),
	      contains:[],
	      x:rect.x,
	      y:rect.y,
	      width:rect.width,
	      height:rect.height
	    };
	  });
	  for (const candidate of candidates) {
	    candidate.contains = candidates
	      .filter((other) => other !== candidate && matches[candidate.index].contains(matches[other.index]))
	      .map((other) => other.index);
	  }
	  return {panelFound:true,candidates};
	})()`, &state); err != nil {
		return Point{}, err
	}
	if !state.PanelFound {
		return Point{}, fmt.Errorf("找不到可见的右侧面板，无法定位下载按钮")
	}
	return selectSliceDownloadButton(state)
}

func selectSliceDownloadButton(state sliceDownloadButtonState) (Point, error) {
	if !state.PanelFound {
		return Point{}, fmt.Errorf("找不到可见的右侧面板，无法定位下载按钮")
	}
	hasSemantic := false
	for _, candidate := range state.Candidates {
		if candidate.Semantic {
			hasSemantic = true
			break
		}
	}
	pool := make([]sliceDownloadCandidate, 0, len(state.Candidates))
	for _, candidate := range state.Candidates {
		if candidate.Disabled || (hasSemantic && !candidate.Semantic) {
			continue
		}
		pool = append(pool, candidate)
	}
	if len(pool) == 0 {
		return Point{}, fmt.Errorf("切图面板没有可用且唯一的下载按钮")
	}
	innermost := pool[:0]
	for _, candidate := range pool {
		containsAnother := false
		for _, other := range pool {
			if other.Index == candidate.Index {
				continue
			}
			if slicesContainsInt(candidate.Contains, other.Index) {
				containsAnother = true
				break
			}
		}
		if !containsAnother {
			innermost = append(innermost, candidate)
		}
	}
	if len(innermost) != 1 {
		return Point{}, fmt.Errorf("切图面板下载按钮必须唯一，实际命中 %d 个", len(innermost))
	}
	button := innermost[0]
	if button.Width <= 0 || button.Height <= 0 {
		return Point{}, fmt.Errorf("切图面板下载按钮尺寸无效")
	}
	return Point{X: button.X + button.Width/2, Y: button.Y + button.Height/2}, nil
}

func slicesContainsInt(values []int, wanted int) bool {
	for _, value := range values {
		if value == wanted {
			return true
		}
	}
	return false
}

type fileSnapshotMarker struct {
	Size    int64
	ModTime int64
}

type fileSnapshot map[string]fileSnapshotMarker

func snapshotDirectory(root string) (fileSnapshot, error) {
	entries, err := os.ReadDir(root)
	if err != nil {
		return nil, err
	}
	snapshot := make(fileSnapshot, len(entries))
	for _, entry := range entries {
		if entry.IsDir() || entry.Type()&os.ModeSymlink != 0 {
			continue
		}
		info, err := entry.Info()
		if err != nil {
			return nil, fmt.Errorf("读取下载条目 %s 失败：%w", entry.Name(), err)
		}
		if !info.Mode().IsRegular() {
			continue
		}
		snapshot[entry.Name()] = fileSnapshotMarker{Size: info.Size(), ModTime: info.ModTime().UnixNano()}
	}
	return snapshot, nil
}

func waitForNewDownload(ctx context.Context, root string, before fileSnapshot, timeout time.Duration, format string) (string, error) {
	return waitForNewDownloadWithRetry(ctx, root, before, timeout, format, nil)
}

func waitForNewDownloadWithRetry(ctx context.Context, root string, before fileSnapshot, timeout time.Duration, format string, onStalled func()) (string, error) {
	started := time.Now()
	deadline := started.Add(timeout)
	extension := "." + strings.ToLower(format)
	retried := false
	for {
		after, err := snapshotDirectory(root)
		if err != nil {
			return "", fmt.Errorf("读取下载目录快照失败：%w", err)
		}
		candidates := make([]string, 0)
		inProgress := false
		for name, marker := range after {
			if previous, existed := before[name]; existed && previous == marker {
				continue
			}
			if strings.HasSuffix(name, ".crdownload") || strings.HasSuffix(name, ".part") {
				inProgress = true
				continue
			}
			if strings.HasPrefix(name, ".") {
				continue
			}
			if !strings.EqualFold(filepath.Ext(name), extension) {
				continue
			}
			candidates = append(candidates, name)
		}
		if len(candidates) > 1 {
			sort.Strings(candidates)
			return "", fmt.Errorf("检测到多个新增 %s 下载，无法绑定本次导出：%s", format, strings.Join(candidates, ", "))
		}
		if len(candidates) == 1 {
			return filepath.Join(root, candidates[0]), nil
		}
		if !retried && !inProgress && onStalled != nil && time.Since(started) >= 8*time.Second && time.Until(deadline) >= 5*time.Second {
			retried = true
			onStalled()
		}
		if time.Now().After(deadline) {
			return "", fmt.Errorf("%w：%s 内没有产生唯一的 %s 切图下载", ErrSliceDownloadMissing, timeout, format)
		}
		select {
		case <-ctx.Done():
			return "", ctx.Err()
		case <-time.After(250 * time.Millisecond):
		}
	}
}

type slicePublishResult struct {
	Width               int
	Height              int
	Bytes               int64
	SHA256              string
	PNGValidated        bool
	DimensionsValidated bool
	Status              string
}

func publishSliceDownload(source, target, format string, dimensions sliceDimensions) (slicePublishResult, error) {
	switch format {
	case "png":
		snapshot, err := imageops.ReadValidatedPNG(source)
		if err != nil {
			return slicePublishResult{}, fmt.Errorf("下载结果 PNG 完整性校验失败（源文件 %s）：%w", source, err)
		}
		if snapshot.Info.Width <= 0 || snapshot.Info.Height <= 0 {
			return slicePublishResult{}, fmt.Errorf("下载结果 PNG 实际尺寸无效：%dx%d", snapshot.Info.Width, snapshot.Info.Height)
		}
		if !snapshot.Info.CRC32Valid || !snapshot.Info.Inflated {
			return slicePublishResult{}, fmt.Errorf("下载结果 PNG 未完成 CRC/解压校验（源文件 %s）", source)
		}
		if dimensions.Known &&
			(snapshot.Info.Width != dimensions.ExpectedWidth || snapshot.Info.Height != dimensions.ExpectedHeight) {
			hint := ""
			if dimensions.Source == SliceSizeSourceLayer {
				hint = "；请核对图层分数坐标与效果外扩。如需检查原始边界，可省略 --layer-size 并另存到新路径，核对 renderBounds 和 dimensionsValidated"
			}
			return slicePublishResult{}, fmt.Errorf(
				"下载结果 PNG 尺寸为 %dx%d，按逻辑尺寸和倍率期望 %dx%d；未替换目标文件（来源 %s）%s",
				snapshot.Info.Width, snapshot.Info.Height,
				dimensions.ExpectedWidth, dimensions.ExpectedHeight, source, hint,
			)
		}
		if err := WritePublicOutputFile(target, snapshot.Bytes); err != nil {
			return slicePublishResult{}, fmt.Errorf("原子写入切图目标失败：%w", err)
		}
		status := SliceValidationPNGPartial
		if dimensions.Known {
			status = SliceValidationPNGVerified
		}
		return slicePublishResult{
			Width: snapshot.Info.Width, Height: snapshot.Info.Height,
			Bytes: int64(len(snapshot.Bytes)), SHA256: snapshot.SHA256,
			PNGValidated: true, DimensionsValidated: dimensions.Known, Status: status,
		}, nil
	case "svg":
		raw, err := readSliceSource(source)
		if err != nil {
			return slicePublishResult{}, err
		}
		if len(raw) == 0 {
			return slicePublishResult{}, fmt.Errorf("下载结果 SVG 为空")
		}
		if err := WritePublicOutputFile(target, raw); err != nil {
			return slicePublishResult{}, fmt.Errorf("原子写入切图目标失败：%w", err)
		}
		return slicePublishResult{
			Bytes: int64(len(raw)), SHA256: SHA256Bytes(raw),
			Status: SliceValidationSVGUnchecked,
		}, nil
	default:
		return slicePublishResult{}, fmt.Errorf("不支持的切图格式：%s", format)
	}
}

func readSliceSource(source string) ([]byte, error) {
	before, err := os.Lstat(source)
	if err != nil {
		return nil, err
	}
	if !before.Mode().IsRegular() || before.Mode()&os.ModeSymlink != 0 {
		return nil, fmt.Errorf("下载结果不是普通文件：%s", source)
	}
	file, err := os.Open(source)
	if err != nil {
		return nil, err
	}
	defer file.Close()
	after, err := file.Stat()
	if err != nil {
		return nil, err
	}
	if !after.Mode().IsRegular() || !os.SameFile(before, after) {
		return nil, fmt.Errorf("下载结果在读取前发生变化：%s", source)
	}
	raw, err := io.ReadAll(io.LimitReader(file, imageops.MaxPNGEncodedBytes+1))
	if err != nil {
		return nil, err
	}
	if int64(len(raw)) > imageops.MaxPNGEncodedBytes {
		return nil, fmt.Errorf("下载结果超过 %d 字节限制：%s", imageops.MaxPNGEncodedBytes, source)
	}
	return raw, nil
}

func copyRegularFile(source, target string) error {
	info, err := os.Lstat(source)
	if err != nil {
		return err
	}
	if !info.Mode().IsRegular() || info.Mode()&os.ModeSymlink != 0 {
		return fmt.Errorf("下载结果不是普通文件：%s", source)
	}
	input, err := os.Open(source)
	if err != nil {
		return err
	}
	defer input.Close()
	output, err := os.OpenFile(target, os.O_CREATE|os.O_TRUNC|os.O_WRONLY, 0o644)
	if err != nil {
		return err
	}
	if _, err := io.Copy(output, input); err != nil {
		output.Close()
		return err
	}
	return output.Close()
}
