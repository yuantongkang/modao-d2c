package modao

import (
	"context"
	"fmt"
	"image"
	"math"
)

// 直接在滤镜的预乘颜色缓冲中绘制实色椭圆，避免逐层取整和二次重采样。
type ellipseLayer struct {
	center       pathPoint
	rx, ry       float64
	fill, stroke fillSource
	weight       float64
}

func (scene *kiwiScene) renderEllipseGroup(ctx context.Context, node *KiwiNode, layers []ellipseLayer, window renderWindow, opacity float64) (*image.NRGBA, float64, float64, error) {
	width, height := node.Size.X*scene.scale, node.Size.Y*scene.scale
	if !isFinitePositive(width) || !isFinitePositive(height) || max(width, height) > 32768 || width*height > maxRasterPixels {
		return nil, 0, 0, fmt.Errorf("%w：模糊编组尺寸无效", ErrGoRenderUnsupported)
	}
	bounds := image.Rect(int(math.Floor(window.offset.x+1e-3)), int(math.Floor(window.offset.y+1e-3)), int(math.Ceil(window.offset.x+width-1e-3)), int(math.Ceil(window.offset.y+height-1e-3)))
	for _, layer := range layers {
		rect := layer.bounds()
		bounds = bounds.Union(rect)
		scene.consumePixels(rect.Dx() * rect.Dy())
		if layer.weight > 0 {
			scene.consumePixels(rect.Dx() * rect.Dy())
		}
	}
	if scene.incNodes(len(layers)) > 16384 || max(bounds.Dx(), bounds.Dy()) > 32768 || scene.consumePixels(bounds.Dx()*bounds.Dy()) < 0 {
		return nil, 0, 0, fmt.Errorf("%w：模糊编组超限", ErrGoRenderUnsupported)
	}
	return scene.renderBlurredEllipses(ctx, node, bounds, layers, nil, window, opacity)
}

func (scene *kiwiScene) renderBlurredEllipses(ctx context.Context, node *KiwiNode, bounds image.Rectangle, layers []ellipseLayer, paint *fillSource, window renderWindow, opacity float64) (*image.NRGBA, float64, float64, error) {
	img, err := scene.blurRegion(ctx, nil, bounds, layers, paint, node, window)
	if err != nil {
		return nil, 0, 0, err
	}
	if opacity != 1 {
		multiplyAlpha(img, nil, opacity)
	}
	if err := ctx.Err(); err != nil {
		scene.pool.releaseNRGBA(img)
		return nil, 0, 0, err
	}
	origin := img.Rect.Min
	img.Rect = img.Rect.Sub(origin)
	return img, float64(origin.X) / scene.scale, float64(origin.Y) / scene.scale, nil
}

func (scene *kiwiScene) ellipseLayers(node *KiwiNode, children, overrides []*KiwiNode, window renderWindow) []ellipseLayer {
	if node.Type != "GROUP" || node.Size == nil || !node.FrameMaskDisabled || len(children) == 0 || len(children) > 64 || len(overrides) > 0 || len(node.FillPaints) > 0 || hasVisibleStroke(node) || !largeForegroundBlur(node.Effects, scene.scale) {
		return nil
	}
	layers := make([]ellipseLayer, 0, len(children))
	for i := range children {
		index := len(children) - 1 - i
		if node.AutoLayoutReverseDraw {
			index = i
		}
		child := children[index]
		if !child.IsVisible() || child.InternalOnly {
			continue
		}
		if child.Type != "ELLIPSE" || child.Size == nil || child.Mask || child.IsStateGroup || child.EffectiveOpacity() != 1 || len(scene.doc.Children[child.ID()]) != 0 {
			return nil
		}
		if len(child.Effects) > 0 || len(child.FillGeometry) > 0 || len(child.StrokeGeometry) > 0 || len(child.DashPattern) > 0 || len(child.FillPaints) != 1 || len(child.StrokePaints) > 1 {
			return nil
		}
		if child.BlendMode != "" && child.BlendMode != "NORMAL" && child.BlendMode != "PASS_THROUGH" {
			return nil
		}
		width, height := child.Size.X*scene.scale, child.Size.Y*scene.scale
		if !isFinitePositive(width) || !isFinitePositive(height) || min(width, height) < 3 || max(width, height) > 32768 || width*height > maxRasterPixels {
			return nil
		}
		x, y := window.offset.x, window.offset.y
		if m := child.Transform; m != nil {
			if !paintMatrixFinite(*m) || m.M00 != 1 || m.M11 != 1 || m.M01 != 0 || m.M10 != 0 {
				return nil
			}
			x += m.M02 * scene.scale
			y += m.M12 * scene.scale
		}
		if math.Abs(x) > 1e8 || math.Abs(y) > 1e8 {
			return nil
		}
		paint := child.FillPaints[0]
		if paint.HasVisible && !paint.Visible {
			return nil
		}
		fill, err := makeFillSource(paint, child)
		if err != nil || fill.kind != "SOLID" {
			return nil
		}
		layer := ellipseLayer{center: pathPoint{x + width/2, y + height/2}, rx: width / 2, ry: height / 2, fill: fill}
		if hasVisibleStroke(child) {
			if child.StrokeAlign != "" && child.StrokeAlign != "INSIDE" {
				return nil
			}
			layer.stroke, err = makeFillSource(child.StrokePaints[0], child)
			if err != nil || layer.stroke.kind != "SOLID" {
				return nil
			}
			layer.weight = child.StrokeWeight * scene.scale
			if !child.HasStrokeWeight && layer.weight == 0 {
				layer.weight = scene.scale
			}
			if !isFinitePositive(layer.weight) || layer.weight >= min(layer.rx, layer.ry) {
				return nil
			}
		}
		layers = append(layers, layer)
	}
	return layers
}

func (l ellipseLayer) bounds() image.Rectangle {
	return image.Rect(int(math.Floor(l.center.x-l.rx+1e-3)), int(math.Floor(l.center.y-l.ry+1e-3)), int(math.Ceil(l.center.x+l.rx-1e-3)), int(math.Ceil(l.center.y+l.ry-1e-3)))
}

// 沿椭圆法线内移描边宽度。离心率大的椭圆直接缩短两轴会产生不等宽描边。
func (l ellipseLayer) strokeMask(rect image.Rectangle) (*image.Alpha, error) {
	n := 1
	for float64(n*n) < 4*max(l.rx, l.ry) {
		n *= 2
	}
	edges := make([]pathEdge, 0, n*8)
	for _, inset := range []float64{0, l.weight} {
		var prev pathPoint
		for j := 0; j <= 4*n; j++ {
			u := float64(j%n) / float64(n)
			const k = 0.5522847498307936
			v := 1 - u
			cx := v*v*v + 3*v*v*u + 3*k*v*u*u
			cy := u*u*u + 3*u*u*v + 3*k*u*v*v
			for q := 0; q < j/n; q++ {
				cx, cy = -cy, cx
			}
			if inset != 0 {
				cy = -cy
			}
			nx, ny := cx/l.rx, cy/l.ry
			shift := inset / math.Hypot(nx, ny)
			p := pathPoint{l.center.x - float64(rect.Min.X) + l.rx*cx - nx*shift, l.center.y - float64(rect.Min.Y) + l.ry*cy - ny*shift}
			if j > 0 {
				edges = append(edges, pathEdge{prev.x, prev.y, p.x, p.y})
			}
			prev = p
		}
	}
	mask := image.NewAlpha(rect.Sub(rect.Min))
	return mask, sampleGlyph(mask, edges, glyphSampling{grid: 1, levels: 255})
}

func (l ellipseLayer) draw(ctx context.Context, dst *image.RGBA, region image.Rectangle) error {
	area := region.Intersect(l.bounds())
	if area.Empty() {
		return nil
	}
	if area.Dx()*area.Dy() > maxRasterPixels {
		return fmt.Errorf("%w：椭圆图层面积超限", ErrGoRenderUnsupported)
	}
	var stroke *image.Alpha
	if l.weight > 0 {
		var err error
		stroke, err = l.strokeMask(area)
		if err != nil {
			return err
		}
	}
	// 圆角着色器在相邻四分之一圆弧之间保留 1/16 像素的直线段。
	const inset = 1.0 / 32
	rx, ry := l.rx-inset, l.ry-inset
	for y := area.Min.Y; y < area.Max.Y; y++ {
		if err := ctx.Err(); err != nil {
			return err
		}
		dy := float64(y) + .5 - l.center.y
		dy -= math.Copysign(inset, dy)
		dfy := math.Abs(2 * (dy + .5 - float64((y-region.Min.Y)&1)) / (ry * ry))
		for x := area.Min.X; x < area.Max.X; x++ {
			dx := float64(x) + .5 - l.center.x
			dx -= math.Copysign(inset, dx)
			dfx := math.Abs(2 * (dx + .5 - float64((x-region.Min.X)&1)) / (rx * rx))
			f := dx*dx/(rx*rx) + dy*dy/(ry*ry) - 1
			coverage := paintClamp01(.5 - f/max(1e-12, dfx+dfy))
			i := dst.PixOffset(x-region.Min.X, y-region.Min.Y)
			blendEllipse(dst.Pix[i:i+4], l.fill, coverage)
			if stroke != nil {
				blendEllipse(dst.Pix[i:i+4], l.stroke, float64(stroke.AlphaAt(x-area.Min.X, y-area.Min.Y).A)/255)
			}
		}
	}
	return nil
}

func blendEllipse(pixel []byte, paint fillSource, coverage float64) {
	if coverage == 0 {
		return
	}
	a := math.Round(paint.alpha*255) / 255 * coverage
	for c, v := range [4]byte{paint.color.R, paint.color.G, paint.color.B, 255} {
		pixel[c] = byte(math.Round(float64(v)*a + float64(pixel[c])*(1-a)))
	}
}
