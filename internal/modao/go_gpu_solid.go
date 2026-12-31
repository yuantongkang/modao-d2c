package modao

import (
	"context"
	"fmt"
	"image"
	"math"

	"golang.org/x/image/math/f64"
)

// 纯色层的轮廓可以直接交给最终像素着色器。保留八位覆盖率和填充的两次取整，
// 无需把 Alpha 和 NRGBA 中间图在主机与 GPU 之间往返。
type solidPrimitive struct {
	params    pixelParams
	input     pixelPlane
	size      image.Point
	left, top float64
}

// 已有轮廓时直接把纯色源按有效遮罩写入目标，省掉整张颜色图的写回和再次上传。
func (scene *kiwiScene) drawMaskedSolid(ctx context.Context, dst *image.NRGBA, n *KiwiNode, paint KiwiPaint, mask *image.Alpha, transform f64.Aff3, clip image.Rectangle) (bool, error) {
	if mask == nil || mask.Rect.Empty() || len(mask.Pix) > 64<<20 || (paint.Type != "" && paint.Type != "SOLID") || !isNormalBlendMode(paint.BlendMode) || paint.HasVisible && !paint.Visible {
		return false, nil
	}
	if transform[0] != 1 || transform[4] != 1 || transform[1] != 0 || transform[3] != 0 || transform[2] != math.Round(transform[2]) || transform[5] != math.Round(transform[5]) {
		return false, nil
	}
	gpu := activeGoGPU()
	if gpu == nil {
		return false, nil
	}
	if err := ctx.Err(); err != nil {
		return false, err
	}
	source, err := makeFillSource(paint, n)
	if err != nil {
		return false, nil
	}
	delta := image.Pt(int(transform[2]), int(transform[5]))
	area := mask.Rect.Add(delta).Intersect(dst.Rect)
	if !clip.Empty() {
		area = area.Intersect(clip)
	}
	if scene.consumePixels(len(mask.Pix)) < 0 {
		return true, fmt.Errorf("%w：合成总面积或填充层数超限", ErrGoRenderUnsupported)
	}
	if !area.Empty() {
		part := mask.SubImage(area.Sub(delta)).(*image.Alpha)
		opacity := source.alpha * n.EffectiveOpacity()
		if !scene.disableBatch && area.Dx()*area.Dy() >= maxBatchPixels && dst.Stride%4 == 0 && gpu.Info().Backend == "metal" {
			// 保留完整画布的页对齐起点，让 Metal 直接按偏移和真实步长写入遮罩区域。
			p := pixelParams{op: pixelFill, flags: pixelSharedTarget, color: packedColor(source.color),
				srcWidth: int32(dst.PixOffset(area.Min.X, area.Min.Y) / 4), srcHeight: int32(dst.Stride / 4)}
			p.extra[0] = float32(opacity)
			if !p.submit(pixelPlane{dst.Pix, dst.Stride, area.Dx() * 4, area.Dy()}, pixelPlane{}, alphaPlane(part, part.Rect)) {
				return true, errCanvasBatch
			}
			return true, ctx.Err()
		}
		if !gpuFill(dst, area, source.color, false, part, opacity) {
			scene.consumePixels(-len(mask.Pix))
			return false, nil
		}
	}
	return true, ctx.Err()
}

func (r *resolvedNode) canFuseSolid() bool {
	n := &r.node
	if r.emptyInstance || n.Mask || len(n.FillPaints) != 1 || hasVisibleStroke(n) || len(n.Effects) != 0 {
		return false
	}
	paint := n.FillPaints[0]
	if (paint.Type != "SOLID" && paint.Type != "") || paint.HasVisible && !paint.Visible || !isNormalBlendMode(paint.BlendMode) {
		return false
	}
	switch n.Type {
	case "FRAME", "GROUP", "INSTANCE", "SYMBOL":
		return true
	case "VECTOR", "BOOLEAN_OPERATION":
		return len(n.FillGeometry) == 1
	case "RECTANGLE", "ROUNDED_RECTANGLE", "ELLIPSE", "COMPONENT", "SECTION":
		return len(n.FillGeometry) <= 1
	}
	return false
}

func (scene *kiwiScene) singleFillPath(ctx context.Context, n *KiwiNode) (rasterPath, error) {
	ref := n.FillGeometry[0]
	if ref.BlobIndex < 0 || int(ref.BlobIndex) >= len(scene.doc.Blobs) {
		return rasterPath{}, fmt.Errorf("图层路径索引越界")
	}
	x, y := scene.doc.GlobalOrigin(n.ID())
	return prepareRasterPath(ctx, scene.doc.Blobs[ref.BlobIndex], ref.WindingRule, scene.scale, pathPoint{x, y})
}

func (scene *kiwiScene) prepareSolid(ctx context.Context, n *KiwiNode) (solidPrimitive, bool) {
	var out solidPrimitive
	if activeGoGPU() == nil {
		return out, false
	}
	paint, err := makeFillSource(n.FillPaints[0], n)
	if err != nil {
		return out, false
	}
	if len(n.FillGeometry) == 1 && n.Type != "FRAME" && n.Type != "INSTANCE" && n.Type != "SYMBOL" && n.Type != "GROUP" {
		path, err := scene.singleFillPath(ctx, n)
		if err != nil {
			return out, false
		}
		spans := newCoverageSpans(path.height)
		if scanEdges(ctx, path.edges, path.width, path.height, path.evenOdd, &spans, nil) != nil || spans.data == nil {
			return out, false
		}
		spans.begin(path.height)
		out.input = pixelPlane{spans.data, len(spans.data), len(spans.data), 1}
		out.params.op = pixelCoverage
		out.params.extra[0] = 255.0 / pathSubSamples
		out.size = image.Pt(path.width, path.height)
		out.left, out.top = path.left, path.top
	} else {
		w, h, err := shapeDimensions(n, scene.scale)
		if err != nil {
			return out, false
		}
		radii, err := shapeCorners(n, scene.scale, w, h)
		if err != nil {
			return out, false
		}
		out.params = nodeShapeParams(n, w, h, radii)
		out.size = image.Pt(int(math.Ceil(w)), int(math.Ceil(h)))
	}
	out.params.color = packedColor(paint.color)
	out.params.extra[3] = float32(paint.alpha)
	return out, true
}

// 仅在轮廓不再参与裁剪、描边或效果计算时使用。保留中间颜色图供子层写入。
func (scene *kiwiScene) rasterSolid(ctx context.Context, n *KiwiNode) (*image.NRGBA, float64, float64, error) {
	primitive, ok := scene.prepareSolid(ctx, n)
	if !ok {
		return nil, 0, 0, nil
	}
	bounds := image.Rectangle{Max: primitive.size}
	if err := ctx.Err(); err != nil {
		return nil, 0, 0, err
	}
	count := bounds.Dx() * bounds.Dy()
	if scene.consumePixels(count) < 0 {
		return nil, 0, 0, fmt.Errorf("%w：合成总面积或填充层数超限", ErrGoRenderUnsupported)
	}
	pixels := scene.pool.allocNRGBARaw(bounds)
	primitive.params.flags |= pixelReplace
	if !primitive.params.submit(colorPlane(pixels, bounds), primitive.input, pixelPlane{}) {
		scene.consumePixels(-count)
		scene.pool.releaseNRGBA(pixels)
		return nil, 0, 0, nil
	}
	return pixels, primitive.left, primitive.top, ctx.Err()
}

// 无填充的占位矩形仍需要校验路径和计入画布外扩，但不产生像素。
func (r *resolvedNode) isPlaceholder() bool {
	n := &r.node
	return n.Type == "RECTANGLE" && !n.Mask && len(r.children) == 0 && len(n.FillPaints) == 0 && len(n.FillGeometry) <= 1 && !hasVisibleStroke(n) && len(n.Effects) == 0
}

// 普通叶子图层直接写入父画布。外扩、非普通混合等情况仍由完整合成路径处理。
func (scene *kiwiScene) drawSolidLeaf(ctx context.Context, dst *image.NRGBA, r *resolvedNode, matrix KiwiMatrix, sx, sy float64, clip image.Rectangle, canExpand bool, batch *canvasBatch) (bool, error) {
	if len(r.children) != 0 || r.opacity != 1 || !isNormalBlendMode(r.node.BlendMode) {
		return false, nil
	}
	var primitive solidPrimitive
	empty := r.isPlaceholder()
	if empty {
		if len(r.node.FillGeometry) == 1 {
			path, err := scene.singleFillPath(ctx, &r.node)
			if err != nil {
				return false, err
			}
			primitive.size = image.Pt(path.width, path.height)
			primitive.left, primitive.top = path.left, path.top
		} else {
			rect, err := validatedShapeRect(&r.node, scene.scale)
			if err != nil {
				return false, err
			}
			primitive.size = rect.Size()
		}
	} else if r.canFuseSolid() {
		var ok bool
		primitive, ok = scene.prepareSolid(ctx, &r.node)
		if !ok {
			return false, nil
		}
	} else {
		return false, nil
	}
	m := f64.Aff3{matrix.M00 * sx, matrix.M01 * sx, (matrix.M02 + matrix.M00*primitive.left + matrix.M01*primitive.top) * scene.scale * sx,
		matrix.M10 * sy, matrix.M11 * sy, (matrix.M12 + matrix.M10*primitive.left + matrix.M11*primitive.top) * scene.scale * sy}
	for _, v := range m {
		if !paintFinite(v) || math.Abs(v) > 1e8 {
			return false, nil
		}
	}
	p := primitive.params
	w, h := primitive.size.X, primitive.size.Y
	bounds := transformedRectBounds(m, float64(w), float64(h))
	if canExpand && !bounds.In(dst.Rect) {
		return false, nil
	}
	if empty {
		if scene.incNodes(1) > 16384 || scene.consumePixels(w*h) < 0 {
			return true, fmt.Errorf("%w：图层数量或合成总面积超限", ErrGoRenderUnsupported)
		}
		return true, ctx.Err()
	}
	area := bounds.Intersect(dst.Rect)
	if !clip.Empty() {
		area = area.Intersect(clip)
	}
	if m[0] == 1 && m[1] == 0 && m[3] == 0 && m[4] == 1 && m[2] == math.Round(m[2]) && m[5] == math.Round(m[5]) {
		offset := area.Min.Sub(bounds.Min)
		p.x[2], p.x[3] = float32(offset.X), float32(offset.Y)
	} else {
		// 缩小很多倍时重复求覆盖率得不偿失，使用原来的独立纹理路径。
		det := m[0]*m[4] - m[1]*m[3]
		if p.op != pixelCoverage || math.Abs(det) < 1e-12 {
			return false, nil
		}
		p.setInverse(m, area.Min, det)
		if p.x[3] > 2 || p.y[3] > 2 {
			return false, nil
		}
		p.op = pixelAffine
		p.flags |= pixelPathSource
		p.srcWidth, p.srcHeight = int32(w), int32(h)
	}
	if err := ctx.Err(); err != nil {
		return false, err
	}
	if scene.incNodes(1) > 16384 || scene.consumePixels(w*h) < 0 {
		return true, fmt.Errorf("%w：图层数量或合成总面积超限", ErrGoRenderUnsupported)
	}
	if !area.Empty() && !batch.enqueue(p, area, primitive.input) && !p.submit(colorPlane(dst, area), primitive.input, pixelPlane{}) {
		scene.incNodes(-1)
		scene.consumePixels(-w * h)
		return false, nil
	}
	return true, ctx.Err()
}
