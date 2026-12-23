package modao

import (
	"context"
	"errors"
	"fmt"
	"path/filepath"
	"strings"
	"time"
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
