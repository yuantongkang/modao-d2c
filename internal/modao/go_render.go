package modao

import (
	"context"
	"errors"
	"fmt"
	"image"
	"image/draw"
	"image/png"
	"math"
	"os"
	"slices"

	"github.com/yuantongkang/modao-d2c/internal/session"
)

const GoPNGRenderer = "go:kiwi-v7"
const GoSVGRenderer = "go:svg-v1"
const GoEmbeddedSVGRenderer = "go:svg-embedded-png-v7"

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
	config     Config
	auth       *session.Document
	offline    bool
	images     goImageCache
	imagePaths map[string]string
	fonts      goFontCache
	doc        *KiwiDoc
	scale      float64
	remaining  int
	nodes      int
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
	if scene.supersampleTextFrame(root) {
		// 小画框先在两倍画布合成文字与底色，最后统一缩小。场景缓存中的倍率保持独立。
		window.supersampled = true
		scene = &kiwiScene{doc: doc, config: scene.config, auth: scene.auth, offline: scene.offline, scale: 2 * scale}
	}
	scene.nodes, scene.remaining = 0, 8*maxRasterPixels
	if scene.offline {
		scene.imagePaths = EnsureCachedImages(ctx, scene.config, scene.auth, CollectSubtreeImageHashes(doc, id), true)
	}
	pixels, left, top, err := scene.renderClipped(ctx, root, 0, nil, window)
	if err != nil {
		return err
	}
	if window.supersampled {
		pixels = downsampleText2(pixels)
	}
	if matrix := root.Transform; matrix != nil && (matrix.M00 != 1 || matrix.M01 != 0 || matrix.M10 != 0 || matrix.M11 != 1) {
		var minX, minY float64
		pixels, minX, minY, err = rotateRoot(pixels, *matrix)
		if err != nil {
			return err
		}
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
	scene.nodes++
	if depth > 64 || scene.nodes > 16384 || !node.IsVisible() || node.InternalOnly || node.IsStateGroup {
		return nil, 0, 0, fmt.Errorf("%w：图层结构、可见性或嵌套深度", ErrGoRenderUnsupported)
	}
	if node.BlendMode != "" && node.BlendMode != "NORMAL" && node.BlendMode != "PASS_THROUGH" {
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
		if master == nil || master.Size == nil || node.Size == nil || !isFinitePositive(master.Size.X) || !isFinitePositive(master.Size.Y) {
			return nil, 0, 0, fmt.Errorf("%w：找不到组件母版或尺寸", ErrGoRenderUnsupported)
		}
		overrides = append(append([]*KiwiNode(nil), node.SymbolData.SymbolOverrides...), overrides...)
		childScaleX, childScaleY = node.Size.X/master.Size.X, node.Size.Y/master.Size.Y
		master, overrides = instanceChild(master, overrides)
		if !master.IsVisible() || master.EffectiveOpacity() == 0 {
			mask, err := shapeMask(ctx, node, scene.scale)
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
		if !local.HasCornerRadius {
			local.CornerRadius = master.CornerRadius
		}
		if !local.HasFrameMask {
			local.FrameMaskDisabled = master.FrameMaskDisabled
		}
		local.HasOpacity, local.Opacity = true, node.EffectiveOpacity()*master.EffectiveOpacity()
	}
	if local.Type == "BOOLEAN_OPERATION" && len(local.FillGeometry) > 0 {
		children = nil
	}
	if len(local.FillPaints) == 0 {
		local.FillPaints = local.BackgroundPaints
	}
	if len(local.FillPaints) == 0 && !node.InheritFillStyle.IsZero() {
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
	if node.Type == "TEXT" {
		pixels, err = scene.renderTextAt(ctx, &local, window)
	} else {
		if local.Type != "LINE" && !(local.Type == "VECTOR" && len(local.FillGeometry) == 0 && len(local.StrokePaints) > 0) {
			mask, left, top, err = scene.mask(ctx, &local)
			if err == nil {
				pixels, err = scene.fill(ctx, &local, mask, left, top, window)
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
			err = scene.composite(ctx, pixels, &local, children, depth, overrides, childScaleX, childScaleY, childWindow)
			left += float64(pixels.Rect.Min.X) / scene.scale
			top += float64(pixels.Rect.Min.Y) / scene.scale
			pixels.Rect = pixels.Rect.Sub(pixels.Rect.Min)
			if err == nil && !local.FrameMaskDisabled && (local.CornerRadius > 0 || local.CornerIndependent || local.CornerToolIndependent) {
				multiplyAlpha(pixels, mask, 1)
			}
		}
		if err == nil && hasVisibleStroke(&local) {
			outline, sx, sy, strokeErr := scene.strokeMask(ctx, &local, mask, left, top)
			if strokeErr != nil {
				return nil, 0, 0, fmt.Errorf("描边 %s：%w", node.ID(), strokeErr)
			}
			local.FillPaints = local.StrokePaints
			window.backdrop = nil
			stroke, strokeErr := scene.fill(ctx, &local, outline, sx, sy, window)
			if strokeErr != nil {
				return nil, 0, 0, strokeErr
			}
			if pixels == nil {
				pixels, left, top = stroke, sx, sy
			} else {
				pos := image.Pt(int(math.Round((sx-left)*scene.scale)), int(math.Round((sy-top)*scene.scale)))
				compositePixels(pixels, stroke, stroke.Rect.Add(pos))
			}
		}
	}
	if err != nil {
		return nil, 0, 0, fmt.Errorf("图层 %s：%w", node.ID(), err)
	}
	if pixels == nil {
		return nil, 0, 0, fmt.Errorf("%w：没有可绘制的内容", ErrGoRenderUnsupported)
	}
	if hasForegroundEffect(node.Effects) {
		if innerShadow {
			if groupOutline != nil {
				groupOutline.Rect = groupOutline.Rect.Sub(image.Pt(int(math.Round(left*scene.scale)), int(math.Round(top*scene.scale))))
			}
			err = applyEffectShadow(ctx, pixels, local.Effects[0], scene.scale, groupOutline)
		} else if (local.Type == "GROUP" || left == 0 && top == 0) && largeForegroundBlur(local.Effects, scene.scale) {
			origin := image.Pt(int(math.Round(left*scene.scale)), int(math.Round(top*scene.scale)))
			window.clip = window.clip.Sub(origin)
			window.canvas = window.canvas.Sub(origin)
			pixels, err = scene.blurForeground(ctx, pixels, &local, window)
		} else {
			pixels, err = applyGoEffects(ctx, pixels, node.Effects, scene.scale)
		}
		if err != nil {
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
		if (!effect.HasVisible || effect.Visible) && effect.Type != effectBackdropBlur {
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
	scene.remaining -= len(mask.Pix) * max(1, len(node.FillPaints))
	if scene.remaining < 0 || len(node.FillPaints) > 64 {
		return nil, fmt.Errorf("%w：合成总面积或填充层数超限", ErrGoRenderUnsupported)
	}
	if len(node.FillPaints) == 0 {
		return image.NewNRGBA(mask.Rect), nil
	}
	if len(node.FillPaints) == 1 && node.FillPaints[0].Type == "GRADIENT_LINEAR" && !window.canvas.Empty() && !largeForegroundBlur(node.Effects, scene.scale) {
		return paintLinearGradient(ctx, node, mask, left, top, scene.scale, window)
	}
	if !slices.ContainsFunc(node.FillPaints, func(p KiwiPaint) bool { return p.Type == "IMAGE" || p.Type == "GIF" }) {
		return paintKiwiMask(ctx, node, mask, left, top, scene.scale)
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
			part, err = paintKiwiMask(ctx, &local, mask, left, top, scene.scale)
		}
		if err != nil {
			return nil, err
		}
		if result == nil {
			result = part
		} else {
			draw.Draw(result, result.Rect, part, image.Point{}, draw.Over)
		}
	}
	if result == nil {
		result = image.NewNRGBA(mask.Rect)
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

func (scene *kiwiScene) mask(ctx context.Context, node *KiwiNode) (*image.Alpha, float64, float64, error) {
	paths := node.FillGeometry
	if node.Type == "FRAME" || node.Type == "INSTANCE" || node.Type == "SYMBOL" || node.Type == "GROUP" {
		paths = nil
	}
	if len(paths) == 1 {
		return scene.pathMask(ctx, node, paths[0])
	}
	if len(paths) > 1 || node.Size == nil {
		return nil, 0, 0, fmt.Errorf("%w：多条路径或缺少尺寸", ErrGoRenderUnsupported)
	}
	switch node.Type {
	case "REGULAR_POLYGON", "STAR":
		mask, err := polygonMask(ctx, node, scene.scale)
		return mask, 0, 0, err
	case "RECTANGLE", "ROUNDED_RECTANGLE", "FRAME", "GROUP", "ELLIPSE", "INSTANCE", "SYMBOL", "COMPONENT", "SECTION":
		mask, err := shapeMask(ctx, node, scene.scale)
		return mask, 0, 0, err
	default:
		return nil, 0, 0, fmt.Errorf("%w：%s 缺少轮廓", ErrGoRenderUnsupported, node.Type)
	}
}

// 椭圆按隐式曲线计算覆盖率，圆角矩形按每个采样行的左右交点填充。
func shapeMask(ctx context.Context, node *KiwiNode, scale float64) (*image.Alpha, error) {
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
	mask := image.NewAlpha(image.Rect(0, 0, int(math.Ceil(width)), int(math.Ceil(height))))
	if node.Type == "ELLIPSE" {
		for y := range mask.Rect.Dy() {
			if err := ctx.Err(); err != nil {
				return nil, err
			}
			for x := range mask.Rect.Dx() {
				mask.Pix[y*mask.Stride+x] = paintClampByte(255 * ellipseCoverage(width/2, height/2, x, y, image.Point{}))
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
