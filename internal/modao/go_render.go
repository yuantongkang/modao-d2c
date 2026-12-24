package modao

import (
	"context"
	"errors"
	"fmt"
	"image"
	"image/png"
	"math"
	"os"
	"slices"
	"sync/atomic"

	"github.com/yuantongkang/modao-d2c/internal/session"
)

const GoPNGRenderer = "go:kiwi-v8"
const GoSVGRenderer = "go:svg-v1"
const GoEmbeddedSVGRenderer = "go:svg-embedded-png-v8"

func canExportVector(doc *KiwiDoc, id string, depth int) bool {
	node := doc.ByID[id]
	if node == nil || depth > 64 || node.Mask || node.SymbolData != nil || len(node.Effects) > 0 || len(node.FillPaints) > 1 || len(node.StrokePaints) > 1 || len(node.BackgroundPaints) > 0 {
		return false
	}
	if matrix := node.Transform; matrix != nil && (matrix.M00 != 1 || matrix.M01 != 0 || matrix.M10 != 0 || matrix.M11 != 1) {
		return false
	}
	switch node.Type {
	case "FRAME", "RECTANGLE", "ROUNDED_RECTANGLE", "LINE", "ELLIPSE", "GROUP":
	case "VECTOR", "BOOLEAN_OPERATION", "STAR", "REGULAR_POLYGON":
		if len(node.FillGeometry)+len(node.StrokeGeometry) == 0 {
			return false
		}
	default:
		return false
	}
	for _, paints := range [][]KiwiPaint{node.FillPaints, node.StrokePaints} {
		for _, paint := range paints {
			if paint.Type != "" && paint.Type != "SOLID" && paint.Type != "GRADIENT_LINEAR" {
				return false
			}
		}
	}
	for _, child := range doc.Children[id] {
		if child.IsVisible() && !canExportVector(doc, child.ID(), depth+1) {
			return false
		}
	}
	return true
}

var ErrGoRenderUnsupported = errors.New("纯 Go 渲染暂不支持此图层")

type kiwiScene struct {
	config          Config
	auth            *session.Document
	offline         bool
	images          goImageCache
	sharedImages    *goImageCache
	imagePaths      map[string]string
	fonts           goFontCache
	pool            *pixelPool
	doc             *KiwiDoc
	scale           float64
	remaining       int
	nodes           int
	sharedRemaining *atomic.Int64
	sharedNodes     *atomic.Int64
}

func (scene *kiwiScene) incNodes(delta int) int {
	if scene.sharedNodes != nil {
		return int(scene.sharedNodes.Add(int64(delta)))
	}
	scene.nodes += delta
	return scene.nodes
}

func (scene *kiwiScene) consumePixels(delta int) int {
	if scene.sharedRemaining != nil {
		return int(scene.sharedRemaining.Add(-int64(delta)))
	}
	scene.remaining -= delta
	return scene.remaining
}

func (scene *kiwiScene) imageCache() *goImageCache {
	if scene.sharedImages != nil {
		return scene.sharedImages
	}
	return &scene.images
}

func (scene *kiwiScene) ensureSharedCounters() {
	if scene.sharedNodes == nil {
		n := new(atomic.Int64)
		n.Store(int64(scene.nodes))
		scene.sharedNodes = n
	}
	if scene.sharedRemaining == nil {
		r := new(atomic.Int64)
		r.Store(int64(scene.remaining))
		scene.sharedRemaining = r
	}
	if scene.sharedImages == nil {
		scene.sharedImages = &scene.images
	}
	if scene.pool == nil {
		scene.pool = globalPixelPool
	}
}

// forkWorker 创建供并行子树任务使用的轻量场景视图，共享只读文档、线程安全图片缓存、
// 原子预算计数器和瞬态缓冲池，但拥有独立的 goFontCache 以保证 tfont.Face 无数据竞争。
func (scene *kiwiScene) forkWorker() *kiwiScene {
	return &kiwiScene{
		config:          scene.config,
		auth:            scene.auth,
		offline:         scene.offline,
		sharedImages:    scene.imageCache(),
		imagePaths:      scene.imagePaths,
		pool:            scene.pool,
		doc:             scene.doc,
		scale:           scene.scale,
		sharedRemaining: scene.sharedRemaining,
		sharedNodes:     scene.sharedNodes,
	}
}

func (scene *kiwiScene) renderPNG(ctx context.Context, id, path, captureSize string) error {
	return scene.renderPNGWithBounds(ctx, id, path, captureSize, nil)
}

func (scene *kiwiScene) renderPNGWithBounds(ctx context.Context, id, path, captureSize string, bounds *SliceRenderBounds) error {
	doc, scale := scene.doc, scene.scale
	if err := validateSliceScale(scale); err != nil {
		return err
	}
	root := doc.ByID[id]
	if root == nil {
		return fmt.Errorf("%w：未找到目标图层 %s", ErrGoRenderUnsupported, id)
	}
	window := renderWindow{textInk: captureSize == "" && root.Type == "TEXT"}
	ssaa := false
	if scene.supersampleTextFrame(root) {
		// 小画框先在两倍画布合成文字与底色，最后统一缩小。场景缓存中的倍率保持独立。
		window.supersampled = true
		ssaa = true
		scene = &kiwiScene{doc: doc, config: scene.config, auth: scene.auth, offline: scene.offline, scale: 2 * scale}
	} else if scene.supersampleFullPNG(root, scale) {
		// FusionCore 在 1× 导出时内部按 2× 采样再盒式降采样；Go 侧同步两倍栅格以对齐边缘与细节。
		ssaa = true
		scene = &kiwiScene{doc: doc, config: scene.config, auth: scene.auth, offline: scene.offline, scale: 2 * scale}
	}
	scene.nodes, scene.remaining = 0, 8*maxRasterPixels
	scene.sharedNodes, scene.sharedRemaining = nil, nil
	scene.ensureSharedCounters()
	if scene.offline {
		scene.imagePaths = EnsureCachedImages(ctx, scene.config, scene.auth, CollectSubtreeImageHashes(doc, id), true)
		scene.prefetchImages(ctx)
	}
	pixels, left, top, err := scene.renderClipped(ctx, root, 0, nil, window)
	if err != nil {
		return err
	}
	defer func() { scene.pool.releaseNRGBA(pixels) }()
	if ssaa {
		down := downsampleText2(pixels)
		scene.pool.releaseNRGBA(pixels)
		pixels = down
	}
	if matrix := root.Transform; matrix != nil && (matrix.M00 != 1 || matrix.M01 != 0 || matrix.M10 != 0 || matrix.M11 != 1) {
		var minX, minY float64
		rotated, rx, ry, rotErr := rotateRoot(pixels, *matrix)
		if rotErr != nil {
			return rotErr
		}
		scene.pool.releaseNRGBA(pixels)
		pixels, minX, minY = rotated, rx, ry
		left, top = matrix.M00*left+matrix.M01*top+minX/scale, matrix.M10*left+matrix.M11*top+minY/scale
	}
	// 切图使用可见区域，整板截图必须与画板本身同尺寸。
	if captureSize != "" {
		var width, height int
		if captureSize == AutoSize {
			if root.Size != nil {
				width, height = int(math.Round(root.Size.X)), int(math.Round(root.Size.Y))
			}
		} else {
			width, height, err = ParseSize(captureSize)
			if err != nil {
				return err
			}
		}
		if pixels.Rect.Dx() != width || pixels.Rect.Dy() != height {
			return fmt.Errorf("%w：可见区域 %dx%d 与画板尺寸 %dx%d 不一致", ErrGoRenderUnsupported, pixels.Rect.Dx(), pixels.Rect.Dy(), width, height)
		}
	}
	if err := ctx.Err(); err != nil {
		return err
	}
	file, err := os.OpenFile(path, os.O_CREATE|os.O_EXCL|os.O_WRONLY, 0o600)
	if err != nil {
		return err
	}
	if bounds != nil {
		*bounds = SliceRenderBounds{OffsetX: left, OffsetY: top, Width: float64(pixels.Rect.Dx()) / scale, Height: float64(pixels.Rect.Dy()) / scale}
	}
	if pixels.Rect.Dx()*pixels.Rect.Dy() >= 256<<10 {
		return errors.Join(encodeScenePNG(ctx, file, pixels), file.Close(), ctx.Err())
	}
	encoder := png.Encoder{CompressionLevel: png.BestSpeed}
	return errors.Join(encoder.Encode(file, pixels), file.Close(), ctx.Err())
}

func (scene *kiwiScene) supersampleFullPNG(root *KiwiNode, scale float64) bool {
	if root == nil || root.Type == "TEXT" || root.Size == nil || scale != 1 {
		return false
	}
	if root.Transform != nil && (root.Transform.M00 != 1 || root.Transform.M11 != 1 || root.Transform.M01 != 0 || root.Transform.M10 != 0) {
		return false
	}
	if !isFinitePositive(root.Size.X) || !isFinitePositive(root.Size.Y) {
		return false
	}
	w, h := math.Ceil(root.Size.X*scale), math.Ceil(root.Size.Y*scale)
	if w <= 0 || h <= 0 || 2*w > 32768 || 2*h > 32768 {
		return false
	}
	if (2*w)*(2*h) > float64(maxRasterPixels) {
		return false
	}
	return true
}

func (scene *kiwiScene) supersampleTextFrame(root *KiwiNode) bool {
	if root.Type != "FRAME" || root.Size == nil || len(root.Effects) != 0 || hasVisibleStroke(root) || root.EffectiveOpacity() != 1 {
		return false
	}
	w, h := root.Size.X*scene.scale, root.Size.Y*scene.scale
	if w != math.Trunc(w) || h != math.Trunc(h) || max(w, h) > 2*filterTileSize || min(w, h) < 1 {
		return false
	}
	children := scene.doc.Children[root.ID()]
	if len(children) == 0 || len(root.FillPaints) != 1 || root.FillPaints[0].Type != "SOLID" {
		return false
	}
	for _, child := range children {
		if child.Type != "TEXT" || child.Size == nil || child.Mask || len(child.Effects) != 0 {
			return false
		}
		var x, y float64
		if m := child.Transform; m != nil {
			if m.M00 != 1 || m.M11 != 1 || m.M01 != 0 || m.M10 != 0 {
				return false
			}
			x, y = m.M02, m.M12
		}
		if x < 0 || y < 0 || x+child.Size.X > root.Size.X || y+child.Size.Y > root.Size.Y {
			return false
		}
	}
	return true
}

func (scene *kiwiScene) render(ctx context.Context, node *KiwiNode, depth int, overrides []*KiwiNode) (*image.NRGBA, float64, float64, error) {
	return scene.renderClipped(ctx, node, depth, overrides, renderWindow{})
}

func (scene *kiwiScene) renderClipped(ctx context.Context, node *KiwiNode, depth int, overrides []*KiwiNode, window renderWindow) (*image.NRGBA, float64, float64, error) {
	if err := ctx.Err(); err != nil {
		return nil, 0, 0, err
	}
	switch node.Type {
	case "VECTOR", "BOOLEAN_OPERATION", "STAR", "LINE", "REGULAR_POLYGON", "RECTANGLE", "ROUNDED_RECTANGLE", "ELLIPSE", "FRAME", "GROUP", "TEXT", "INSTANCE", "SYMBOL", "COMPONENT", "SECTION":
	default:
		return nil, 0, 0, fmt.Errorf("%w：节点类型 %s", ErrGoRenderUnsupported, node.Type)
	}
	if depth > 64 || scene.incNodes(1) > 16384 || !node.IsVisible() || (depth > 0 && (node.InternalOnly || node.IsStateGroup)) {
		return nil, 0, 0, fmt.Errorf("%w：图层结构、可见性或嵌套深度", ErrGoRenderUnsupported)
	}
	if !isSupportedBlendMode(node.BlendMode) {
		return nil, 0, 0, fmt.Errorf("%w：混合模式 %s", ErrGoRenderUnsupported, node.BlendMode)
	}
	// 热守护进程中的文档由多个请求共享，样式合并只在副本上执行。
	local := *node
	// 普通编组不裁切子图层的阴影和模糊外扩。
	if local.Type == "GROUP" && !local.HasFrameMask {
		local.FrameMaskDisabled = true
	}
	children := scene.doc.Children[node.ID()]
	childScaleX, childScaleY := 1.0, 1.0
	if node.Type == "INSTANCE" {
		if node.SymbolData == nil {
			return nil, 0, 0, fmt.Errorf("%w：实例缺少组件信息", ErrGoRenderUnsupported)
		}
		master := scene.doc.ByID[node.SymbolData.SymbolID.String()]
		if master == nil || master.Size == nil || !isFinitePositive(master.Size.X) || !isFinitePositive(master.Size.Y) {
			return nil, 0, 0, fmt.Errorf("%w：找不到组件母版或尺寸", ErrGoRenderUnsupported)
		}
		instanceSize := node.Size
		if instanceSize == nil || !isFinitePositive(instanceSize.X) || !isFinitePositive(instanceSize.Y) {
			instanceSize = master.Size
			local.Size = master.Size
		}
		// 合并顺序：内层 symbolOverrides -> 内层 derivedSymbolData -> 外层 overrides（含外层 derivedSymbolData）。
		// 派生数据已将子图层几何、尺寸、描边与圆角换算到实例坐标系，此时不再额外乘以实例缩放比。
		merged := make([]*KiwiNode, 0, len(node.SymbolData.SymbolOverrides)+len(node.DerivedSymbolData)+len(overrides))
		merged = append(merged, node.SymbolData.SymbolOverrides...)
		merged = append(merged, node.DerivedSymbolData...)
		merged = append(merged, overrides...)
		overrides = merged
		if len(node.DerivedSymbolData) > 0 || window.derivedInstance {
			childScaleX, childScaleY = 1, 1
			window.derivedInstance = true
		} else {
			childScaleX, childScaleY = instanceSize.X/master.Size.X, instanceSize.Y/master.Size.Y
		}
		master, overrides = instanceChild(master, overrides)
		if !master.IsVisible() || master.EffectiveOpacity() == 0 {
			mask, err := shapeMask(ctx, &local, scene.scale)
			if err != nil {
				return nil, 0, 0, err
			}
			return image.NewNRGBA(mask.Rect), 0, 0, nil
		}
		children = scene.doc.Children[master.ID()]
		if len(local.FillPaints) == 0 {
			local.FillPaints = master.FillPaints
		}
		if len(local.BackgroundPaints) == 0 {
			local.BackgroundPaints = master.BackgroundPaints
		}
		if len(local.StrokePaints) == 0 {
			local.StrokePaints = master.StrokePaints
		}
		if !local.HasStrokeWeight && master.HasStrokeWeight {
			local.StrokeWeight, local.HasStrokeWeight = master.StrokeWeight, true
		}
		if local.StrokeAlign == "" {
			local.StrokeAlign = master.StrokeAlign
		}
		if local.StrokeCap == "" {
			local.StrokeCap = master.StrokeCap
		}
		if local.StrokeJoin == "" {
			local.StrokeJoin = master.StrokeJoin
		}
		if len(local.DashPattern) == 0 {
			local.DashPattern = master.DashPattern
		}
		if !local.BorderIndep && local.BorderTop == 0 && local.BorderBottom == 0 && local.BorderLeft == 0 && local.BorderRight == 0 {
			local.BorderIndep = master.BorderIndep
			local.BorderTop, local.BorderBottom = master.BorderTop, master.BorderBottom
			local.BorderLeft, local.BorderRight = master.BorderLeft, master.BorderRight
		}
		if !local.HasCornerRadius {
			local.CornerRadius = master.CornerRadius
		}
		if !local.CornerIndependent && !local.CornerToolIndependent && !local.HasCornerTopLeft && !local.HasCornerTopRight && !local.HasCornerBottomLeft && !local.HasCornerBottomRight {
			local.CornerIndependent = master.CornerIndependent
			local.CornerToolIndependent = master.CornerToolIndependent
			local.CornerTopLeft, local.HasCornerTopLeft = master.CornerTopLeft, master.HasCornerTopLeft
			local.CornerTopRight, local.HasCornerTopRight = master.CornerTopRight, master.HasCornerTopRight
			local.CornerBottomLeft, local.HasCornerBottomLeft = master.CornerBottomLeft, master.HasCornerBottomLeft
			local.CornerBottomRight, local.HasCornerBottomRight = master.CornerBottomRight, master.HasCornerBottomRight
		}
		if local.ArcData == nil {
			local.ArcData = master.ArcData
		}
		if len(local.Effects) == 0 {
			local.Effects = master.Effects
		}
		if !local.HasFrameMask {
			local.FrameMaskDisabled = master.FrameMaskDisabled
		}
		local.HasOpacity, local.Opacity = true, node.EffectiveOpacity()*master.EffectiveOpacity()
	}
	if !local.InheritEffectStyle.IsUnset() {
		style := scene.doc.ByID[local.InheritEffectStyle.String()]
		if style == nil {
			return nil, 0, 0, fmt.Errorf("%w：缺少引用的效果样式 %s（图层 %s）", ErrGoRenderUnsupported, local.InheritEffectStyle.String(), local.ID())
		}
		local.Effects = style.Effects
	}
	if local.Type == "BOOLEAN_OPERATION" && len(local.FillGeometry) > 0 {
		children = nil
	}
	if len(local.FillPaints) == 0 {
		local.FillPaints = local.BackgroundPaints
	}
	if !node.InheritFillStyle.IsUnset() {
		style := scene.doc.ByID[node.InheritFillStyle.String()]
		if style == nil || len(style.FillPaints) == 0 {
			return nil, 0, 0, fmt.Errorf("%w：缺少引用的填充样式", ErrGoRenderUnsupported)
		}
		local.FillPaints = style.FillPaints
	}
	opacity := local.EffectiveOpacity()
	if !paintFinite(opacity) || opacity < 0 || opacity > 1 {
		return nil, 0, 0, errors.New("图层透明度无效")
	}
	local.HasOpacity = false
	if window.supersampled && depth == 0 && len(local.FillPaints) == 1 {
		paint := local.FillPaints[0]
		if paint.HasOpacity && paint.Opacity >= 0 && paint.Opacity <= 1 {
			paint.Opacity = math.Round(255*paint.Opacity) / 255
			local.FillPaints = []KiwiPaint{paint}
		}
	}
	if layers := scene.ellipseLayers(&local, children, overrides, window); len(layers) > 0 && depth < 64 {
		return scene.renderEllipseGroup(ctx, &local, layers, window, opacity)
	}
	var groupOutline *image.Alpha
	innerShadow := local.Type == "GROUP" && len(local.Effects) == 1 && local.Effects[0].Type == effectInnerShadow && hasForegroundEffect(local.Effects)
	if innerShadow {
		var err error
		groupOutline, err = scene.groupOutline(ctx, &local, children, overrides)
		if err != nil {
			return nil, 0, 0, err
		}
	}
	var pixels *image.NRGBA
	var mask *image.Alpha
	var left, top float64
	var err error
	defer func() {
		scene.pool.releaseAlpha(mask)
		scene.pool.releaseAlpha(groupOutline)
	}()
	if node.Type == "TEXT" {
		pixels, err = scene.renderTextAt(ctx, &local, window)
	} else {
		if local.Type != "LINE" && !(local.Type == "VECTOR" && len(local.FillGeometry) == 0 && len(local.StrokePaints) > 0) {
			if canSkipContainerMask(&local) {
				var rect image.Rectangle
				rect, err = shapeRect(&local, scene.scale)
				if err == nil {
					if scene.consumePixels(rect.Dx()*rect.Dy()) < 0 {
						err = fmt.Errorf("%w：合成总面积或填充层数超限", ErrGoRenderUnsupported)
					} else {
						pixels = scene.pool.allocNRGBA(rect)
					}
				}
			} else if canSkipSolidRectMask(&local, scene.scale) {
				pixels, err = scene.fillSolidRect(ctx, &local)
			} else {
				mask, left, top, err = scene.mask(ctx, &local)
				if err == nil {
					pixels, err = scene.fill(ctx, &local, mask, left, top, window)
				}
			}
		}
		if err == nil && len(children) > 0 && pixels != nil {
			childWindow := window
			// 有独立内阴影轮廓时，子层可逐层与不透明底板混合，避免在透明中间层上重复量化。
			if groupOutline != nil && local.FrameMaskDisabled && len(local.FillPaints) == 0 && !hasVisibleStroke(&local) {
				window.copyOpaqueBackdrop(pixels)
			}
			if depth == 0 && (!local.FrameMaskDisabled || local.Type == "FRAME") {
				childWindow.canvas = pixels.Rect
			}
			if !local.FrameMaskDisabled {
				childWindow.clip = pixels.Rect
			}
			canExpand := local.FrameMaskDisabled && local.Type != "INSTANCE"
			err = scene.composite(ctx, pixels, &local, children, depth, overrides, childScaleX, childScaleY, childWindow, canExpand)
			left += float64(pixels.Rect.Min.X) / scene.scale
			top += float64(pixels.Rect.Min.Y) / scene.scale
			pixels.Rect = pixels.Rect.Sub(pixels.Rect.Min)
			if err == nil && !local.FrameMaskDisabled && mask != nil && (local.CornerRadius > 0 || local.CornerIndependent || local.CornerToolIndependent) {
				multiplyAlpha(pixels, mask, 1)
			}
		}
		if err == nil && hasVisibleStroke(&local) {
			outline, sx, sy, strokeErr := scene.strokeMask(ctx, &local, mask, left, top)
			if strokeErr != nil {
				scene.pool.releaseNRGBA(pixels)
				return nil, 0, 0, fmt.Errorf("描边 %s：%w", node.ID(), strokeErr)
			}
			local.FillPaints = local.StrokePaints
			window.backdrop = nil
			stroke, strokeErr := scene.fill(ctx, &local, outline, sx, sy, window)
			scene.pool.releaseAlpha(outline)
			if strokeErr != nil {
				scene.pool.releaseNRGBA(pixels)
				return nil, 0, 0, strokeErr
			}
			if pixels == nil {
				pixels, left, top = stroke, sx, sy
			} else {
				pos := image.Pt(int(math.Round((sx-left)*scene.scale)), int(math.Round((sy-top)*scene.scale)))
				strokeRect := stroke.Rect.Add(pos)
				union := pixels.Rect.Union(strokeRect)
				if union != pixels.Rect {
					if union.Dx() > 32768 || union.Dy() > 32768 || union.Dx()*union.Dy() > maxRasterPixels {
						scene.pool.releaseNRGBA(stroke)
						scene.pool.releaseNRGBA(pixels)
						return nil, 0, 0, fmt.Errorf("%w：描边外扩画布过大", ErrGoRenderUnsupported)
					}
					expanded := scene.pool.allocNRGBA(image.Rect(0, 0, union.Dx(), union.Dy()))
					copyNRGBARect(expanded, pixels, pixels.Rect.Sub(union.Min), pixels.Rect.Min)
					scene.pool.releaseNRGBA(pixels)
					pixels = expanded
					left += float64(union.Min.X) / scene.scale
					top += float64(union.Min.Y) / scene.scale
					strokeRect = strokeRect.Sub(union.Min)
				}
				compositePixels(pixels, stroke, strokeRect)
				scene.pool.releaseNRGBA(stroke)
			}
		}
	}
	if err != nil {
		scene.pool.releaseNRGBA(pixels)
		return nil, 0, 0, fmt.Errorf("图层 %s：%w", node.ID(), err)
	}
	if pixels == nil {
		return nil, 0, 0, fmt.Errorf("%w：没有可绘制的内容", ErrGoRenderUnsupported)
	}
	if hasForegroundEffect(local.Effects) {
		prevPixels := pixels
		if innerShadow {
			if groupOutline != nil {
				groupOutline.Rect = groupOutline.Rect.Sub(image.Pt(int(math.Round(left*scene.scale)), int(math.Round(top*scene.scale))))
			}
			err = applyEffectShadow(ctx, pixels, local.Effects[0], scene.scale, groupOutline, nil)
		} else if (local.Type == "GROUP" || left == 0 && top == 0) && largeForegroundBlur(local.Effects, scene.scale) {
			origin := image.Pt(int(math.Round(left*scene.scale)), int(math.Round(top*scene.scale)))
			window.clip = window.clip.Sub(origin)
			window.canvas = window.canvas.Sub(origin)
			pixels, err = scene.blurForeground(ctx, pixels, &local, window)
		} else {
			var shape *image.Alpha
			if mask != nil && mask.Bounds() == pixels.Bounds() {
				shape = mask
			}
			pixels, err = applyGoEffectsShape(ctx, pixels, local.Effects, scene.scale, shape)
		}
		if pixels != prevPixels {
			scene.pool.releaseNRGBA(prevPixels)
		}
		if err != nil {
			scene.pool.releaseNRGBA(pixels)
			return nil, 0, 0, err
		}
		left += float64(pixels.Rect.Min.X) / scene.scale
		top += float64(pixels.Rect.Min.Y) / scene.scale
		pixels.Rect = pixels.Rect.Sub(pixels.Rect.Min)
	}
	if opacity != 1 {
		multiplyAlpha(pixels, nil, opacity)
	}
	return pixels, left, top, nil
}

// 包含整幅底板的编组按底板几何轮廓绘制内阴影。渐变填充的透明度、
// 文字和模糊外扩都不参与轮廓计算。
func (scene *kiwiScene) groupOutline(ctx context.Context, group *KiwiNode, children, overrides []*KiwiNode) (*image.Alpha, error) {
	for _, base := range children {
		child, _ := instanceChild(base, overrides)
		if child.Type != "FRAME" || child.Mask || !child.IsVisible() || child.EffectiveOpacity() == 0 || child.Size == nil || group.Size == nil || *child.Size != *group.Size {
			continue
		}
		if child.Transform != nil && *child.Transform != (KiwiMatrix{M00: 1, M11: 1}) {
			continue
		}
		if len(child.FillPaints) > 0 || len(child.BackgroundPaints) > 0 {
			return shapeMask(ctx, child, scene.scale)
		}
	}
	return nil, nil
}

func hasForegroundEffect(effects []KiwiEffect) bool {
	for _, effect := range effects {
		if (!effect.HasVisible || effect.Visible) && effect.Type != effectBackdropBlur && effect.Type != effectGlass {
			return true
		}
	}
	return false
}

func hasVisibleStroke(node *KiwiNode) bool {
	for _, paint := range node.StrokePaints {
		if (!paint.HasVisible || paint.Visible) && (!paint.HasOpacity || paint.Opacity > 0) {
			return true
		}
	}
	return false
}

func (scene *kiwiScene) fill(ctx context.Context, node *KiwiNode, mask *image.Alpha, left, top float64, window renderWindow) (*image.NRGBA, error) {
	if scene.consumePixels(len(mask.Pix)*max(1, len(node.FillPaints))) < 0 || len(node.FillPaints) > 64 {
		return nil, fmt.Errorf("%w：合成总面积或填充层数超限", ErrGoRenderUnsupported)
	}
	if len(node.FillPaints) == 0 {
		return scene.pool.allocNRGBA(mask.Rect), nil
	}
	if len(node.FillPaints) == 1 && node.FillPaints[0].Type == "GRADIENT_LINEAR" && !window.canvas.Empty() && !largeForegroundBlur(node.Effects, scene.scale) {
		return paintLinearGradientPool(ctx, node, mask, left, top, scene.scale, window, scene.pool)
	}
	if !slices.ContainsFunc(node.FillPaints, func(p KiwiPaint) bool { return p.Type == "IMAGE" || p.Type == "GIF" }) {
		return paintKiwiMaskPool(ctx, node, mask, left, top, scene.scale, scene.pool)
	}
	var result *image.NRGBA
	for _, paint := range node.FillPaints {
		if paint.HasVisible && !paint.Visible {
			continue
		}
		var part *image.NRGBA
		var err error
		if paint.Type == "IMAGE" || paint.Type == "GIF" {
			part, err = scene.imageFill(ctx, node, paint, mask, left, top)
		} else {
			local := *node
			local.FillPaints = []KiwiPaint{paint}
			part, err = paintKiwiMaskPool(ctx, &local, mask, left, top, scene.scale, scene.pool)
		}
		if err != nil {
			scene.pool.releaseNRGBA(result)
			return nil, err
		}
		if result == nil {
			result = part
		} else if isNormalBlendMode(paint.BlendMode) {
			compositePixels(result, part, result.Rect)
			scene.pool.releaseNRGBA(part)
		} else {
			compositeBlendedPixelsClipped(result, part, nil, result.Rect, image.Rectangle{}, paint.BlendMode)
			scene.pool.releaseNRGBA(part)
		}
	}
	if result == nil {
		result = scene.pool.allocNRGBA(mask.Rect)
	}
	return result, nil
}

func (scene *kiwiScene) pathMask(ctx context.Context, node *KiwiNode, ref KiwiPathRef) (*image.Alpha, float64, float64, error) {
	if ref.BlobIndex < 0 || int(ref.BlobIndex) >= len(scene.doc.Blobs) {
		return nil, 0, 0, errors.New("图层路径索引越界")
	}
	x, y := scene.doc.GlobalOrigin(node.ID())
	return rasterPathAt(ctx, scene.doc.Blobs[ref.BlobIndex], ref.WindingRule, scene.scale, pathPoint{x, y})
}

func (scene *kiwiScene) combinePathMasks(ctx context.Context, node *KiwiNode, refs []KiwiPathRef) (*image.Alpha, float64, float64, error) {
	if len(refs) == 1 {
		return scene.pathMask(ctx, node, refs[0])
	}
	if len(refs) > 128 {
		return nil, 0, 0, fmt.Errorf("%w：路径数量过多", ErrGoRenderUnsupported)
	}
	type partMask struct {
		mask *image.Alpha
		x    float64
		y    float64
	}
	parts := make([]partMask, 0, len(refs))
	releaseParts := func() {
		for _, p := range parts {
			scene.pool.releaseAlpha(p.mask)
		}
	}
	var minX, minY, maxX, maxY float64
	for i, ref := range refs {
		if err := ctx.Err(); err != nil {
			releaseParts()
			return nil, 0, 0, err
		}
		m, lx, ly, err := scene.pathMask(ctx, node, ref)
		if err != nil {
			releaseParts()
			return nil, 0, 0, err
		}
		parts = append(parts, partMask{mask: m, x: lx, y: ly})
		rx := lx + float64(m.Rect.Dx())/scene.scale
		ry := ly + float64(m.Rect.Dy())/scene.scale
		if i == 0 {
			minX, minY, maxX, maxY = lx, ly, rx, ry
		} else {
			minX, minY = min(minX, lx), min(minY, ly)
			maxX, maxY = max(maxX, rx), max(maxY, ry)
		}
	}
	width := int(math.Ceil((maxX - minX) * scene.scale))
	height := int(math.Ceil((maxY - minY) * scene.scale))
	if width <= 0 || height <= 0 || width > 32768 || height > 32768 || width*height > maxRasterPixels {
		releaseParts()
		return nil, 0, 0, fmt.Errorf("%w：组合路径画布超出限制", ErrGoRenderUnsupported)
	}
	combined := scene.pool.allocAlpha(image.Rect(0, 0, width, height))
	for _, p := range parts {
		off := image.Pt(int(math.Round((p.x-minX)*scene.scale)), int(math.Round((p.y-minY)*scene.scale)))
		compositeAlphaOver(combined, p.mask, p.mask.Rect.Add(off))
	}
	releaseParts()
	return combined, minX, minY, nil
}

func (scene *kiwiScene) mask(ctx context.Context, node *KiwiNode) (*image.Alpha, float64, float64, error) {
	paths := node.FillGeometry
	if node.Type == "FRAME" || node.Type == "INSTANCE" || node.Type == "SYMBOL" || node.Type == "GROUP" {
		paths = nil
	}
	if len(paths) == 1 {
		return scene.pathMask(ctx, node, paths[0])
	}
	if len(paths) > 1 {
		return scene.combinePathMasks(ctx, node, paths)
	}
	if node.Size == nil {
		return nil, 0, 0, fmt.Errorf("%w：缺少尺寸", ErrGoRenderUnsupported)
	}
	switch node.Type {
	case "REGULAR_POLYGON", "STAR":
		mask, err := polygonMask(ctx, node, scene.scale)
		return mask, 0, 0, err
	case "RECTANGLE", "ROUNDED_RECTANGLE", "FRAME", "GROUP", "ELLIPSE", "INSTANCE", "SYMBOL", "COMPONENT", "SECTION":
		mask, err := shapeMaskPool(ctx, node, scene.scale, scene.pool)
		return mask, 0, 0, err
	case "BOOLEAN_OPERATION":
		if len(scene.doc.Children[node.ID()]) == 0 {
			w, h := int(math.Ceil(node.Size.X*scene.scale)), int(math.Ceil(node.Size.Y*scene.scale))
			if w < 0 || h < 0 {
				w, h = 0, 0
			}
			return scene.pool.allocAlpha(image.Rect(0, 0, w, h)), 0, 0, nil
		}
		return nil, 0, 0, fmt.Errorf("%w：%s 缺少轮廓", ErrGoRenderUnsupported, node.Type)
	default:
		return nil, 0, 0, fmt.Errorf("%w：%s 缺少轮廓", ErrGoRenderUnsupported, node.Type)
	}
}

// canSkipSolidRectMask 判断无圆角、整数尺寸、单层纯色填充且无描边的矩形/画框是否可直接填充，
// 跳过整幅 shapeMask 分配（例如 4320×3693 整板可省去 16 MB Alpha 缓冲与扫描）。
func canSkipSolidRectMask(node *KiwiNode, scale float64) bool {
	if node.Size == nil || hasVisibleStroke(node) || len(node.FillPaints) != 1 {
		return false
	}
	switch node.Type {
	case "FRAME", "RECTANGLE", "ROUNDED_RECTANGLE", "INSTANCE", "SYMBOL", "COMPONENT", "SECTION":
	default:
		return false
	}
	if node.Type != "FRAME" && node.Type != "INSTANCE" && node.Type != "SYMBOL" && len(node.FillGeometry) > 0 {
		return false
	}
	if node.CornerRadius > 0 || node.CornerIndependent || node.CornerToolIndependent {
		return false
	}
	p := node.FillPaints[0]
	if p.Type != "" && p.Type != "SOLID" {
		return false
	}
	width, height := node.Size.X*scale, node.Size.Y*scale
	if math.Abs(width-math.Round(width)) >= 1e-4 || math.Abs(height-math.Round(height)) >= 1e-4 {
		return false
	}
	return true
}

func (scene *kiwiScene) fillSolidRect(ctx context.Context, node *KiwiNode) (*image.NRGBA, error) {
	rect, err := shapeRect(node, scene.scale)
	if err != nil {
		return nil, err
	}
	if scene.consumePixels(rect.Dx()*rect.Dy()) < 0 {
		return nil, fmt.Errorf("%w：合成总面积或填充层数超限", ErrGoRenderUnsupported)
	}
	paint := node.FillPaints[0]
	if paint.HasVisible && !paint.Visible {
		return scene.pool.allocNRGBA(rect), ctx.Err()
	}
	source, err := makeFillSource(paint, node)
	if err != nil {
		return nil, fmt.Errorf("填充 0 无效：%w", err)
	}
	fill := source.color
	fill.A = paintClampByte(255 * node.EffectiveOpacity() * source.alpha)
	if fill.A == 0 {
		return scene.pool.allocNRGBA(rect), ctx.Err()
	}
	result := scene.pool.allocNRGBARaw(rect)
	row := result.Pix[:result.Stride]
	for x := 0; x < len(row); x += 4 {
		row[x], row[x+1], row[x+2], row[x+3] = fill.R, fill.G, fill.B, fill.A
	}
	for y := 1; y < rect.Dy(); y++ {
		copy(result.Pix[y*result.Stride:], row)
	}
	return result, ctx.Err()
}

// canSkipContainerMask 判断无填充无描边且无需圆角裁切的容器是否可直接跳过整幅 shapeMask 分配。
func canSkipContainerMask(node *KiwiNode) bool {
	if len(node.FillPaints) != 0 || hasVisibleStroke(node) || node.Size == nil {
		return false
	}
	switch node.Type {
	case "FRAME", "GROUP", "INSTANCE", "SYMBOL", "COMPONENT", "SECTION":
	default:
		return false
	}
	if !node.FrameMaskDisabled && (node.CornerRadius > 0 || node.CornerIndependent || node.CornerToolIndependent) {
		return false
	}
	return true
}

func shapeRect(node *KiwiNode, scale float64) (image.Rectangle, error) {
	if node.Size == nil {
		return image.Rectangle{}, fmt.Errorf("%w：缺少尺寸", ErrGoRenderUnsupported)
	}
	width, height := node.Size.X*scale, node.Size.Y*scale
	if math.Abs(width-math.Round(width)) < 1e-4 {
		width = math.Round(width)
	}
	if math.Abs(height-math.Round(height)) < 1e-4 {
		height = math.Round(height)
	}
	limit := maxRasterPixels
	if node.Type == "FRAME" {
		limit = 24 << 20
	}
	if !isFinitePositive(width) || !isFinitePositive(height) || max(width, height) > 32768 || math.Ceil(width)*math.Ceil(height) > float64(limit) {
		return image.Rectangle{}, fmt.Errorf("%w：形状尺寸超出范围", ErrGoRenderUnsupported)
	}
	return image.Rect(0, 0, int(math.Ceil(width)), int(math.Ceil(height))), nil
}

// 椭圆按隐式曲线计算覆盖率，圆角矩形按每个采样行的左右交点填充。
func shapeMask(ctx context.Context, node *KiwiNode, scale float64) (*image.Alpha, error) {
	return shapeMaskPool(ctx, node, scale, nil)
}

func shapeMaskPool(ctx context.Context, node *KiwiNode, scale float64, pool *pixelPool) (*image.Alpha, error) {
	width, height := node.Size.X*scale, node.Size.Y*scale
	if math.Abs(width-math.Round(width)) < 1e-4 {
		width = math.Round(width)
	}
	if math.Abs(height-math.Round(height)) < 1e-4 {
		height = math.Round(height)
	}
	// 宽画板的三倍图可能超过单个矢量路径的面积上限，仍受场景累计像素预算约束。
	limit := maxRasterPixels
	if node.Type == "FRAME" {
		limit = 24 << 20
	}
	if !isFinitePositive(width) || !isFinitePositive(height) || max(width, height) > 32768 || math.Ceil(width)*math.Ceil(height) > float64(limit) {
		return nil, fmt.Errorf("%w：形状尺寸超出范围", ErrGoRenderUnsupported)
	}
	rx := min(node.CornerRadius*scale, width/2, height/2)
	if math.IsNaN(rx) || rx < 0 {
		return nil, errors.New("图层圆角无效")
	}
	mask := pool.allocAlpha(image.Rect(0, 0, int(math.Ceil(width)), int(math.Ceil(height))))
	if node.Type == "ELLIPSE" {
		if hasActiveArcData(node.ArcData) {
			rx, ry := width/2, height/2
			for y := range mask.Rect.Dy() {
				if err := ctx.Err(); err != nil {
					pool.releaseAlpha(mask)
					return nil, err
				}
				row := mask.Pix[y*mask.Stride : y*mask.Stride+mask.Rect.Dx()]
				for x := range row {
					row[x] = paintClampByte(255 * ellipseArcCoverage(rx, ry, x, y, *node.ArcData))
				}
			}
			return mask, nil
		}
		for y := range mask.Rect.Dy() {
			if err := ctx.Err(); err != nil {
				pool.releaseAlpha(mask)
				return nil, err
			}
			row := mask.Pix[y*mask.Stride : y*mask.Stride+mask.Rect.Dx()]
			for x := range row {
				row[x] = paintClampByte(255 * ellipseCoverage(width/2, height/2, x, y, image.Point{}))
			}
		}
		return mask, nil
	}
	radii := [4]float64{rx, rx, rx, rx}
	// 独立圆角用稀疏字段保存，缺失的角取零，普通圆角才继承统一半径。
	if node.CornerIndependent || node.CornerToolIndependent {
		radii = [4]float64{}
	}
	for index, has := range []bool{node.HasCornerTopLeft, node.HasCornerTopRight, node.HasCornerBottomLeft, node.HasCornerBottomRight} {
		if has {
			value := [4]float64{node.CornerTopLeft, node.CornerTopRight, node.CornerBottomLeft, node.CornerBottomRight}[index]
			if !paintFinite(value) || value < 0 {
				return nil, errors.New("独立圆角无效")
			}
			radii[index] = min(value*scale, width/2, height/2)
		}
	}
	// 上下圆角之间的所有完整扫描行相同，保留最右一列的分数覆盖率。
	flatStart := int(math.Ceil(max(radii[0], radii[1])))
	flatEnd := int(math.Floor(height - max(radii[2], radii[3])))
	if flatEnd > flatStart {
		middle := mask.Pix[flatStart*mask.Stride : flatEnd*mask.Stride]
		middle[0] = 255
		for filled := 1; filled < len(middle); filled *= 2 {
			copy(middle[filled:], middle[:filled])
		}
		if fraction := width - math.Trunc(width); fraction > 0 {
			alpha := paintClampByte(255 * fraction)
			for i := mask.Stride - 1; i < len(middle); i += mask.Stride {
				middle[i] = alpha
			}
		}
		if flatStart == 0 && flatEnd == mask.Rect.Dy() {
			return mask, ctx.Err()
		}
	}
	coverage := make([]float64, mask.Stride)
	for row := 0; row < mask.Rect.Dy(); row++ {
		if row >= flatStart && row < flatEnd {
			continue
		}
		if err := ctx.Err(); err != nil {
			return nil, err
		}
		clear(coverage)
		for sample := 0; sample < pathSubSamples; sample++ {
			y := float64(row) + (float64(sample)+0.5)/pathSubSamples
			if y >= height {
				break
			}
			corner := 0
			if y > height/2 {
				corner = 2
			}
			inset := func(radius float64) float64 {
				edge := min(y, height-y)
				if edge >= radius {
					return 0
				}
				fraction := 1 - edge/radius
				return radius * (1 - math.Sqrt(1-fraction*fraction))
			}
			addCoverage(coverage, inset(radii[corner]), width-inset(radii[corner+1]), 1.0/pathSubSamples)
		}
		for col, value := range coverage {
			mask.Pix[row*mask.Stride+col] = uint8(math.Round(value * 255))
		}
	}
	return mask, nil
}

func hasActiveArcData(arc *KiwiArcData) bool {
	if arc == nil {
		return false
	}
	if !paintFinite(arc.StartingAngle) || !paintFinite(arc.EndingAngle) || !paintFinite(arc.InnerRadius) {
		return false
	}
	if arc.InnerRadius > 1e-6 {
		return true
	}
	sweep := arc.EndingAngle - arc.StartingAngle
	return sweep > 1e-6 && sweep < 2*math.Pi-1e-4
}

// ellipseArcCoverage 用 4×4 子像素采样计算带圆环内径与起止角度的椭圆/圆环/扇形像素覆盖率。
func ellipseArcCoverage(rx, ry float64, x, y int, arc KiwiArcData) float64 {
	if rx <= 0 || ry <= 0 {
		return 0
	}
	inner := paintClamp01(arc.InnerRadius)
	innerSq := inner * inner
	sweep := arc.EndingAngle - arc.StartingAngle
	fullCircle := sweep <= 0 || sweep >= 2*math.Pi-1e-4
	start := math.Mod(arc.StartingAngle, 2*math.Pi)
	if start < 0 {
		start += 2 * math.Pi
	}
	const samples = 4
	hits := 0
	for sy := range samples {
		ny := (float64(y) + (float64(sy)+0.5)/samples - ry) / ry
		nySq := ny * ny
		for sx := range samples {
			nx := (float64(x) + (float64(sx)+0.5)/samples - rx) / rx
			distSq := nx*nx + nySq
			if distSq > 1 || distSq < innerSq {
				continue
			}
			if !fullCircle {
				angle := math.Atan2(ny, nx)
				if angle < 0 {
					angle += 2 * math.Pi
				}
				rel := angle - start
				if rel < 0 {
					rel += 2 * math.Pi
				}
				if rel > sweep {
					continue
				}
			}
			hits++
		}
	}
	return float64(hits) / (samples * samples)
}
