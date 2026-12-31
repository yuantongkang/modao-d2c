package modao

import (
	"context"
	"encoding/base64"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"runtime/debug"
	"strings"

	"github.com/yuantongkang/modao-d2c/internal/session"
)

// ExportSlice renders any board or sub-layer slice (PNG/SVG, 1x/2x/3x/any scale) with ZERO browser.
func (p *NativeRenderPool) ExportSlice(
	ctx context.Context,
	auth *session.Document,
	docRes *ZeroBrowserDocResult,
	options SliceOptions,
	offline bool,
	log io.Writer,
) (SliceResult, error) {
	return (SliceRenderer{Config: p.config, GPU: p}).ExportSlice(ctx, auth, docRes, options, offline, log)
}

// SliceRenderer uses the decoded document directly. GPU is an optional borrowed pool.
type SliceRenderer struct {
	Config    Config
	NoCache   bool
	GPU       *NativeRenderPool
	transient bool
	snapshot  []byte
}

var ErrGoSlice = errors.New("纯 Go 切图失败")

func (r SliceRenderer) ExportSlice(
	ctx context.Context,
	auth *session.Document,
	docRes *ZeroBrowserDocResult,
	options SliceOptions,
	offline bool,
	log io.Writer,
) (SliceResult, error) {
	if docRes == nil || docRes.Doc == nil {
		return SliceResult{}, fmt.Errorf("缺少零浏览器文档缓存")
	}
	layerID := strings.TrimSpace(options.LayerID)
	if layerID == "" {
		layerID = strings.TrimSpace(options.Board.ID)
	}
	if layerID == "" {
		return SliceResult{}, fmt.Errorf("切图缺少目标 layerID / boardID")
	}
	options.LayerID = layerID
	if options.Scale <= 0 {
		options.Scale = 1
	}
	format := strings.ToLower(strings.TrimSpace(options.Format))
	if format == "" {
		format = "svg"
	}
	options.Format = format
	if options.GoOnly && options.GPUOnly || format != "png" && format != "svg" {
		return SliceResult{}, fmt.Errorf("切图格式或渲染模式无效")
	}

	// Resolve logical dimensions from KiwiDoc directly (no browser needed!).
	dimensions, err := resolveSliceDimensionsFromDoc(docRes.Doc, options)
	if err != nil {
		return SliceResult{}, err
	}
	ext := ".png"
	panelFormat := "PNG"
	if format == "svg" {
		ext = ".svg"
		panelFormat = "SVG"
	}

	tmpDir, err := os.MkdirTemp("", "modao-native-slice-*")
	if err != nil {
		return SliceResult{}, err
	}
	defer os.RemoveAll(tmpDir)
	tmpFile := filepath.Join(tmpDir, SafeName(layerID)+ext)

	pageName := strings.TrimSpace(options.Page)
	if pageName == "" {
		if page, _ := docRes.Doc.AncestorChain(layerID); page != nil {
			pageName = page.Name
		}
	}
	var bounds SliceRenderBounds
	source, err := r.renderSlice(ctx, auth, docRes, options, offline, tmpFile, &bounds, log)
	if err != nil {
		if options.GoOnly && errors.Is(err, ErrGoRenderUnsupported) && NativeRendererAvailable(r.Config) {
			return SliceResult{}, fmt.Errorf("%w；可用 --native-only 按原图层和倍率切图", err)
		}
		return SliceResult{}, err
	}
	if err := ctx.Err(); err != nil {
		return SliceResult{}, err
	}

	out := strings.TrimSpace(options.Out)
	if out == "" {
		out = filepath.Join(r.Config.Paths.OutRoot, "slices", SafeName(layerID)+ext)
	}
	published, err := publishSliceDownload(tmpFile, out, format, dimensions)
	if err != nil {
		if source == GoPNGRenderer {
			return SliceResult{}, fmt.Errorf("%w：%w", ErrGoSlice, err)
		}
		return SliceResult{}, err
	}
	if format == "png" && !published.DimensionsValidated && matchesSlicePixels(dimensions.Width, dimensions.Height, options.Scale, published.Width, published.Height) {
		published.DimensionsValidated = true
		published.Status = SliceValidationPNGVerified
	}

	result := SliceResult{
		LayerID:             layerID,
		BoardID:             options.Board.ID,
		Page:                pageName,
		Scale:               options.Scale,
		AppliedScale:        options.Scale,
		ScaleValidated:      true,
		Format:              format,
		Out:                 out,
		Bytes:               published.Bytes,
		SHA256:              published.SHA256,
		Width:               published.Width,
		Height:              published.Height,
		LogicalWidth:        dimensions.Width,
		LogicalHeight:       dimensions.Height,
		LogicalSizeSource:   dimensions.Source,
		PNGValidated:        published.PNGValidated,
		DimensionsValidated: published.DimensionsValidated,
		FormatValidated:     true,
		ValidationStatus:    published.Status,
		PanelFormat:         panelFormat,
		SourcePath:          source,
		DiagnosticsDir:      options.DiagnosticsDir,
	}
	if source == GoPNGRenderer {
		result.RenderBounds = &bounds
	}
	return result, nil
}

func (r SliceRenderer) renderSlice(ctx context.Context, auth *session.Document, docRes *ZeroBrowserDocResult, options SliceOptions, offline bool, tmpFile string, bounds *SliceRenderBounds, log io.Writer) (string, error) {
	if !options.GPUOnly {
		scene := kiwiScene{
			doc: docRes.Doc, config: r.Config, auth: auth, offline: offline, scale: options.Scale,
			noCache: r.NoCache, singleUse: r.transient, document: docRes.Revision.FileKey,
		}
		if options.Format == "svg" {
			if !canExportVector(docRes.Doc, options.LayerID, 0) {
				// 对矢量导出器不能完整表达的合成保留最终视觉内容，并在回执中标明内嵌位图。
				path := tmpFile + ".png"
				if err := scene.renderPNG(ctx, options.LayerID, path, ""); err != nil {
					return "", fmt.Errorf("%w：%w", ErrGoSlice, err)
				}
				data, err := os.ReadFile(path)
				if err != nil {
					return "", err
				}
				width, height, err := readPNGDimensionsFast(data)
				if err != nil {
					return "", err
				}
				svg := fmt.Sprintf(`<svg xmlns="http://www.w3.org/2000/svg" width="%d" height="%d" viewBox="0 0 %d %d"><image width="%d" height="%d" href="data:image/png;base64,%s"/></svg>`, width, height, width, height, width, height, base64.StdEncoding.EncodeToString(data))
				return GoEmbeddedSVGRenderer, os.WriteFile(tmpFile, []byte(svg), 0o600)
			}
			data, _, _, err := ExportNodeSVG(docRes.Doc, options.LayerID)
			if err != nil {
				return "", fmt.Errorf("%w：%w", ErrGoSlice, err)
			}
			return GoSVGRenderer, os.WriteFile(tmpFile, data, 0o600)
		}
		if err := scene.renderPNGWithBounds(ctx, options.LayerID, tmpFile, "", bounds); err != nil {
			return "", fmt.Errorf("%w：%w", ErrGoSlice, err)
		}
		return GoPNGRenderer, nil
	}
	if r.snapshot != nil {
		docRes.CachePath = filepath.Join(filepath.Dir(tmpFile), "doc.pixkw")
		if err := os.WriteFile(docRes.CachePath, r.snapshot, 0o600); err != nil {
			return "", err
		}
	}
	if !fileExistsNonEmpty(docRes.CachePath) {
		return "", fmt.Errorf("缺少零浏览器文档缓存")
	}
	pool := r.GPU
	if pool == nil {
		var err error
		pool, err = NewNativeRenderPool(r.Config)
		if err != nil {
			return "", err
		}
		defer pool.Close()
	}
	hashes, fontFamilies := CollectSubtreeResources(docRes.Doc, options.LayerID)
	if (len(hashes) == 0 || len(fontFamilies) == 0) && options.Board.ID != "" && options.Board.ID != options.LayerID {
		boardImages, boardFonts := CollectSubtreeResources(docRes.Doc, options.Board.ID)
		if len(hashes) == 0 {
			hashes = boardImages
		}
		if len(fontFamilies) == 0 {
			fontFamilies = boardFonts
		}
	}
	if r.transient {
		docRes.Doc = nil
		debug.FreeOSMemory()
	}
	result, err := pool.RenderLayer(ctx, auth, NativeRenderRequest{
		FileKey: docRes.Revision.FileKey, DocPath: docRes.CachePath,
		GUID: options.LayerID, Format: options.Format, Scale: options.Scale, OutPath: tmpFile,
		ImageHashes: hashes, FontFamilies: fontFamilies, ContentOnly: true, Offline: offline,
	}, log)
	if err != nil {
		return "", err
	}
	return fmt.Sprintf("native-gl:FusionCore(%s)", result.Renderer), nil
}

// ExportSliceZeroBrowser runs a standalone zero-browser slice export (no daemon, no Chrome).
func ExportSliceZeroBrowser(
	ctx context.Context,
	config Config,
	auth *session.Document,
	shareURL string,
	options SliceOptions,
	offline bool,
	log io.Writer,
) (SliceResult, error) {
	return ExportSliceZeroBrowserWithRev(ctx, config, auth, shareURL, options, nil, offline, false, log)
}

// ExportSliceZeroBrowserWithRev runs a standalone zero-browser slice export, reusing a
// pre-checked DocumentRevision when available to avoid duplicate /access HTTP round-trips.
func ExportSliceZeroBrowserWithRev(
	ctx context.Context,
	config Config,
	auth *session.Document,
	shareURL string,
	options SliceOptions,
	precheckedRev *DocumentRevision,
	offline, noCache bool,
	log io.Writer,
) (SliceResult, error) {
	docRes, err := FetchDocumentZeroBrowser(ctx, config, auth, shareURL, ZeroBrowserDocOptions{
		Scope:         sliceScope(options),
		NoCache:       noCache,
		Offline:       offline,
		Transient:     true,
		PrecheckedRev: precheckedRev,
	})
	if err != nil {
		return SliceResult{}, err
	}
	return (SliceRenderer{Config: config, transient: true, NoCache: noCache}).ExportSlice(ctx, auth, docRes, options, offline, log)
}

func sliceScope(options SliceOptions) *KiwiScope {
	if options.GoOnly && options.LayerID != "" {
		return &KiwiScope{Roots: []string{options.LayerID}}
	}
	scope := &KiwiScope{Roots: []string{options.Board.ID}}
	if options.LayerID != "" && options.LayerID != options.Board.ID {
		scope.Roots = append(scope.Roots, options.LayerID)
	}
	return scope
}

func resolveSliceDimensionsFromDoc(doc *KiwiDoc, options SliceOptions) (sliceDimensions, error) {
	if strings.TrimSpace(options.LayerSize) != "" {
		width, height, err := ParseSliceLayerSize(options.LayerSize)
		if err != nil {
			return sliceDimensions{}, err
		}
		if options.Format == "png" {
			return makeSliceDimensions(width, height, "layer-size", options.Scale)
		}
		return sliceDimensions{Width: width, Height: height, Source: "layer-size"}, nil
	}
	if doc != nil {
		if node := doc.ByID[strings.TrimSpace(options.LayerID)]; node != nil {
			size := node.Size
			if (size == nil || size.X <= 0 || size.Y <= 0) && node.Type == "INSTANCE" && node.SymbolData != nil {
				if master := doc.ByID[node.SymbolData.SymbolID.String()]; master != nil {
					size = master.Size
				}
			}
			if size != nil && size.X > 0 && size.Y > 0 {
				return sliceDimensions{Width: size.X, Height: size.Y, Source: "kiwi-node"}, nil
			}
			if flatStroke(node) && hasVisibleStroke(node) && !extendedCap(node) {
				w, h := strokePaintSize(node)
				if isFinitePositive(w) && isFinitePositive(h) {
					return sliceDimensions{Width: w, Height: h, Source: "kiwi-stroke"}, nil
				}
			}
		}
	}
	if strings.TrimSpace(options.LayerID) == strings.TrimSpace(options.Board.ID) && !options.Board.IsAutoSize() {
		if w, h, err := ParseSize(options.Board.Size); err == nil && w > 0 && h > 0 {
			if options.Format == "png" {
				if err := checkSlicePixelBudget(float64(w), float64(h), options.Scale); err != nil {
					return sliceDimensions{}, err
				}
			}
			return sliceDimensions{Width: float64(w), Height: float64(h), Source: "board-size"}, nil
		}
	}
	return sliceDimensions{Source: SliceSizeSourceUnverified}, nil
}

func matchesSlicePixels(width, height, scale float64, pixelsWide, pixelsHigh int) bool {
	expected, err := makeSliceDimensions(width, height, "", scale)
	return err == nil && expected.ExpectedWidth == pixelsWide && expected.ExpectedHeight == pixelsHigh
}
