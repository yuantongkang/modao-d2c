package modao

import (
	"encoding/binary"
	"image"
	"image/color"
	"math"

	"golang.org/x/image/draw"
	"golang.org/x/image/math/f64"
)

// 与 draw_pixels 的常量和 16 字节对齐的参数块逐项对应。
type pixelOp int32

const (
	pixelComposite pixelOp = iota
	pixelFill
	pixelOpacity
	pixelAffine
	pixelCubic
	pixelExtract
	pixelGlyph
	pixelConvert
	pixelShape
	pixelCoverage
	pixelPNG
	pixelFilter
	pixelMorphology
	pixelTexture
	pixelGradient
	pixelUnfilter
	pixelLanczos
	pixelBatch
	pixelBlurEllipse
	pixelOpCount
)

const (
	pixelHasMask = 1 << iota
	pixelReplace
	pixelAlphaOut
	pixelAlphaIn
	pixelPremultiplied
	pixelDiscard
	pixelPathSource
	pixelIsolatedGlyphs
	pixelSharedTarget
)

type pixelParams struct {
	op                        pixelOp
	width, height, flags      int32
	srcWidth, srcHeight, mode int32
	color                     uint32
	x, y, extra, corners      [4]float32
}

// GPU 只接收裁剪后的有效行，支持任意原点、父图步长和末行无填充的子图。
type pixelPlane struct {
	pix                    []byte
	stride, rowBytes, rows int
}

func (p pixelPlane) valid() bool {
	return p.rowBytes > 0 && p.rows > 0 && p.stride >= p.rowBytes && p.stride <= math.MaxInt32 &&
		int64(p.rowBytes)*int64(p.rows) <= 256<<20 && int64(p.rows-1)*int64(p.stride)+int64(p.rowBytes) <= int64(len(p.pix))
}

func colorPlane(img *image.NRGBA, area image.Rectangle) pixelPlane {
	return pixelPlane{img.Pix[img.PixOffset(area.Min.X, area.Min.Y):], img.Stride, area.Dx() * 4, area.Dy()}
}

func alphaPlane(img *image.Alpha, area image.Rectangle) pixelPlane {
	return pixelPlane{img.Pix[img.PixOffset(area.Min.X, area.Min.Y):], img.Stride, area.Dx(), area.Dy()}
}

func packedColor(c color.NRGBA) uint32 {
	return uint32(c.R) | uint32(c.G)<<8 | uint32(c.B)<<16 | uint32(c.A)<<24
}

// 每行的有向边求交、排序和绕组判定只做一次。GPU 对行内区间与像素求交
// 并累计覆盖率，字形和矢量路径共用同一内核。限制临时区间存储以保护大路径。
type coverageSpans struct {
	data      []byte
	rows      int
	atlasWord uint32
}

func newCoverageSpans(height int) coverageSpans {
	if height <= 0 || height > 32768 || activeGoGPU() == nil {
		return coverageSpans{}
	}
	return coverageSpans{data: make([]byte, 4*(height+1), 4*(height+1)+height*16), rows: height}
}

func (s *coverageSpans) begin(row int) {
	if s.data != nil {
		binary.LittleEndian.PutUint32(s.data[row*4:], uint32(len(s.data)/4))
	}
}

func (s *coverageSpans) add(left, right float64) {
	if s.data == nil || right <= left {
		return
	}
	if len(s.data) >= 8<<20 {
		s.data = nil
		return
	}
	s.data = binary.LittleEndian.AppendUint32(s.data, math.Float32bits(float32(left)))
	s.data = binary.LittleEndian.AppendUint32(s.data, math.Float32bits(float32(right)))
}

func (s *coverageSpans) rasterize(mask *image.Alpha, scale float64) bool {
	if s.data == nil {
		return false
	}
	s.begin(s.rows)
	p := pixelParams{op: pixelCoverage, flags: pixelAlphaOut}
	p.extra[0] = float32(scale)
	return p.submit(alphaPlane(mask, mask.Rect), pixelPlane{s.data, len(s.data), len(s.data), 1}, pixelPlane{})
}

// 同一塑形结果的字形共享颜色和覆盖率标尺，按原绘制顺序一次提交。
// 字形可以重叠，着色器按各自的覆盖率逐个合成，保留字距和字腔。
type glyphBatch struct {
	atlas  residentSurface
	keys   []glyphKey
	bounds image.Rectangle
	boxes  []image.Rectangle
	spans  []coverageSpans
	scale  float64
	bytes  int
	failed bool
}

func (b *glyphBatch) add(box image.Rectangle, spans coverageSpans, scale float64) {
	b.bytes += len(spans.data) + 20
	b.bounds = b.bounds.Union(box)
	if spans.data == nil || b.bytes > 8<<20 || b.bounds.Dx()*b.bounds.Dy() > maxRasterPixels {
		b.failed = true
		return
	}
	b.boxes = append(b.boxes, box)
	b.spans = append(b.spans, spans)
	if spans.rows > 0 {
		b.scale = scale
	}
}

func (b *glyphBatch) draw(canvas *image.NRGBA, paint KiwiPaint, isolated bool, batch *canvasBatch, origin image.Point) bool {
	if b.bounds.Empty() {
		return true
	}
	// 二维块索引同时剔除其它行和列的字形。每块保留原绘制次序，兼容 RTL 与叠字。
	cols, rows := 0, 0
	if len(b.boxes) > 8 {
		cols = (b.bounds.Dx() + canvasTile - 1) / canvasTile
		rows = (b.bounds.Dy() + canvasTile - 1) / canvasTile
	}
	tiles := cols * rows
	data := acquirePixelBytes(b.bytes+tiles*4, false)
	defer releasePixelBytes(data)
	index := data[20*len(b.boxes):][:tiles*4]
	clear(index)
	offset := 20*len(b.boxes) + len(index)
	for i, box := range b.boxes {
		rel := box.Sub(b.bounds.Min)
		for y := rel.Min.Y / canvasTile; y < rows && y*canvasTile < rel.Max.Y; y++ {
			for x := rel.Min.X / canvasTile; x*canvasTile < rel.Max.X; x++ {
				entry := index[(y*cols+x)*4:][:4]
				if binary.LittleEndian.Uint16(entry[2:]) == 0 {
					binary.LittleEndian.PutUint16(entry, uint16(i))
				}
				binary.LittleEndian.PutUint16(entry[2:], uint16(i+1))
			}
		}
		for j, v := range []int{rel.Min.X, rel.Min.Y, rel.Max.X, rel.Max.Y, offset / 4} {
			binary.LittleEndian.PutUint32(data[20*i+4*j:], uint32(v))
		}
		// 高位区分紧凑的 A8 图集单元与待栅格化的行区间，二者可以同批绘制。
		if b.spans[i].rows == 0 {
			binary.LittleEndian.PutUint32(data[20*i+16:], b.spans[i].atlasWord|0x80000000)
		}
		offset += copy(data[offset:], b.spans[i].data)
	}
	strength := float32(textPaintAlpha(*paint.Color, textPaintOpacity(paint)))
	ink := paintNRGBA(*paint.Color, 255-byte(math.Round(255*(1-float64(strength)))))
	p := pixelParams{op: pixelGlyph, color: packedColor(ink), mode: int32(len(b.boxes)), srcWidth: int32(cols)}
	if isolated {
		p.flags |= pixelIsolatedGlyphs
	}
	p.extra = [4]float32{strength, float32(b.scale)}
	src := pixelPlane{data, len(data), len(data), 1}
	area := b.bounds.Add(origin)
	if batch != nil && b.atlas != nil {
		batch.atlas = b.atlas
	}
	if batch.enqueue(p, area, src) {
		return true
	}
	if batch != nil && batch.shared && area.In(batch.dst.Rect) && area.Dx()*area.Dy() > maxBatchPixels {
		p.flags |= pixelSharedTarget
		p.srcHeight = int32(batch.dst.PixOffset(area.Min.X, area.Min.Y) / 4)
		p.x[0] = float32(batch.dst.Stride / 4)
		if !p.submitAtlas(pixelPlane{batch.dst.Pix, batch.dst.Stride, area.Dx() * 4, area.Dy()}, src, pixelPlane{}, b.atlas) {
			batch.failed = true
		}
		return true
	}
	return p.submitAtlas(colorPlane(canvas, b.bounds), src, pixelPlane{}, b.atlas)
}

func gpuOpacity(img *image.NRGBA, mask *image.Alpha, opacity float64, clearTransparent bool) bool {
	if img.Rect.Empty() || opacity < 0 || opacity > 1 || activeGoGPU() == nil {
		return false
	}
	var coverage pixelPlane
	if mask != nil {
		bounds := img.Rect.Sub(img.Rect.Min)
		if !bounds.In(mask.Rect) {
			padded := allocAlpha(bounds)
			defer releaseAlpha(padded)
			overlap := bounds.Intersect(mask.Rect)
			for y := overlap.Min.Y; y < overlap.Max.Y; y++ {
				start := mask.PixOffset(overlap.Min.X, y)
				copy(padded.Pix[padded.PixOffset(overlap.Min.X, y):], mask.Pix[start:start+overlap.Dx()])
			}
			mask = padded
		}
		coverage = alphaPlane(mask, bounds)
	}
	p := pixelParams{op: pixelOpacity}
	if clearTransparent {
		p.mode = 1
	}
	// 精确保留 Go 的 float64 乘法顺序。查找表与图层面积无关，逐像素应用在 GPU 进行。
	var lut pixelPlane
	if opacity != 1 {
		rows := 1
		if mask != nil {
			rows = 256
		}
		table := acquirePixelBytes(256*rows, false)
		defer releasePixelBytes(table)
		for row := range rows {
			factor := 1.0
			if mask != nil {
				factor = float64(row) / 255
			}
			for a := range 256 {
				v := float64(a) * opacity * factor
				if clearTransparent {
					v = float64(a) * factor * opacity
				}
				table[row*256+a] = paintClampByte(v)
			}
		}
		p.srcHeight = int32(rows)
		lut = pixelPlane{table, 256, 256, rows}
	}
	return p.submit(colorPlane(img, img.Rect), lut, coverage)
}

func gpuExtractMask(mask *image.Alpha, src *image.NRGBA, luminance bool) bool {
	if src.Rect.Empty() {
		return true
	}
	p := pixelParams{op: pixelExtract, flags: pixelAlphaOut}
	if luminance {
		p.mode = 1
	}
	return p.submit(alphaPlane(mask, mask.Rect), colorPlane(src, src.Rect), pixelPlane{})
}

func shapeParams(width, height float64, radii [4]float64) pixelParams {
	p := pixelParams{op: pixelShape}
	p.x[0], p.x[1] = float32(width), float32(height)
	for i, r := range radii {
		p.corners[i] = float32(r)
	}
	return p
}

func gpuShape(mask *image.Alpha, node *KiwiNode, width, height float64, radii [4]float64) bool {
	p := nodeShapeParams(node, width, height, radii)
	p.flags = pixelAlphaOut
	return p.submit(alphaPlane(mask, mask.Rect), pixelPlane{}, pixelPlane{})
}

func nodeShapeParams(node *KiwiNode, width, height float64, radii [4]float64) pixelParams {
	p := shapeParams(width, height, radii)
	if node.Type == "ELLIPSE" {
		p.mode = 1
		if arc := node.ArcData; hasActiveArcData(arc) {
			p.mode = 2
			inner := paintClamp01(arc.InnerRadius)
			start := math.Mod(arc.StartingAngle, 2*math.Pi)
			if start < 0 {
				start += 2 * math.Pi
			}
			sweep := arc.EndingAngle - arc.StartingAngle
			if sweep <= 0 || sweep >= 2*math.Pi-1e-4 {
				sweep = 2 * math.Pi
			}
			p.extra = [4]float32{float32(inner * inner), float32(start), float32(sweep)}
		}
	}
	return p
}

func fillRenderRect(dst *image.NRGBA, area image.Rectangle, c color.NRGBA, replace bool) {
	area = area.Intersect(dst.Rect)
	if gpuFill(dst, area, c, replace, nil, 1) {
		return
	}
	op := draw.Over
	if replace {
		op = draw.Src
	}
	draw.Draw(dst, area, image.NewUniform(c), image.Point{}, op)
}

func scaleRenderImage(dst *image.NRGBA, dr image.Rectangle, src image.Image, sr image.Rectangle, cubic bool) {
	if dr.Empty() || sr.Empty() || !dr.Overlaps(dst.Rect) {
		return
	}
	pixels := renderPixels(src)
	sr = sr.Sub(src.Bounds().Min).Add(pixels.Rect.Min)
	if !sr.In(pixels.Rect) {
		return
	}
	part := pixels.SubImage(sr).(*image.NRGBA)
	sx, sy := float64(dr.Dx())/float64(sr.Dx()), float64(dr.Dy())/float64(sr.Dy())
	m := f64.Aff3{sx, 0, float64(dr.Min.X) - sx*float64(sr.Min.X), 0, sy, float64(dr.Min.Y) - sy*float64(sr.Min.Y)}
	if gpuTransform(dst, part, m, nil, dr, false, cubic) {
		return
	}
	kernel := draw.BiLinear
	if cubic {
		kernel = draw.CatmullRom
	}
	kernel.Scale(dst, dr, part, sr, draw.Over, nil)
}

// 位流解码后的原始通道直接交给 GPU；对色度子采样只打包各平面，不在 CPU 上逐像素展开。
func gpuConvertImage(dst *image.NRGBA, src image.Image) bool {
	if dst.Rect.Empty() || activeGoGPU() == nil {
		return false
	}
	w, h := dst.Rect.Dx(), dst.Rect.Dy()
	p := pixelParams{op: pixelConvert}
	var in pixelPlane
	switch img := src.(type) {
	case *image.RGBA:
		in = pixelPlane{img.Pix, img.Stride, w * 4, h}
	case *image.Gray:
		p.mode = 1
		in = pixelPlane{img.Pix, img.Stride, w, h}
	case *image.Paletted:
		p.mode = 2
		data := acquirePixelBytes(1024+w*h, true)
		defer releasePixelBytes(data)
		for i, c := range img.Palette {
			if i >= 256 {
				break
			}
			binary.LittleEndian.PutUint32(data[i*4:], packedColor(color.NRGBAModel.Convert(c).(color.NRGBA)))
		}
		for y := range h {
			copy(data[1024+y*w:], img.Pix[y*img.Stride:][:w])
		}
		in = pixelPlane{data, len(data), len(data), 1}
	case *image.YCbCr:
		if img.Rect.Min != (image.Point{}) {
			return false
		}
		xdiv, ydiv := 1, 1
		switch img.SubsampleRatio {
		case image.YCbCrSubsampleRatio422:
			xdiv = 2
		case image.YCbCrSubsampleRatio420:
			xdiv, ydiv = 2, 2
		case image.YCbCrSubsampleRatio440:
			ydiv = 2
		case image.YCbCrSubsampleRatio411:
			xdiv = 4
		case image.YCbCrSubsampleRatio410:
			xdiv, ydiv = 4, 2
		}
		cw, ch := (w+xdiv-1)/xdiv, (h+ydiv-1)/ydiv
		data := acquirePixelBytes(w*h+2*cw*ch, false)
		defer releasePixelBytes(data)
		for y := range h {
			copy(data[y*w:], img.Y[y*img.YStride:][:w])
		}
		for y := range ch {
			copy(data[w*h+y*cw:], img.Cb[y*img.CStride:][:cw])
			copy(data[w*h+cw*ch+y*cw:], img.Cr[y*img.CStride:][:cw])
		}
		p.mode, p.srcWidth, p.srcHeight = 3, int32(cw), int32(ch)
		p.extra = [4]float32{float32(xdiv), float32(ydiv)}
		in = pixelPlane{data, len(data), len(data), 1}
	case *image.NRGBA64:
		p.mode = 4
		in = pixelPlane{img.Pix, img.Stride, w * 8, h}
	case *image.RGBA64:
		p.mode = 5
		in = pixelPlane{img.Pix, img.Stride, w * 8, h}
	case *image.Gray16:
		p.mode = 6
		in = pixelPlane{img.Pix, img.Stride, w * 2, h}
	default:
		return false
	}
	return p.submit(colorPlane(dst, dst.Rect), in, pixelPlane{})
}

func gpuTexture(dst, src *image.NRGBA, mip *image.RGBA, mode string, transform *KiwiMatrix, cosine, sine, scale, left, top, tileW, tileH float64) bool {
	if activeGoGPU() == nil {
		return false
	}
	w, h := dst.Rect.Dx(), dst.Rect.Dy()
	sw, sh := src.Rect.Dx(), src.Rect.Dy()
	// 归一化坐标对中心的线性系数，包含 FILL 裁边和 FIT 留白。
	u, v, _ := normalizedImagePoint(mode, 1, 1, w, h, sw, sh)
	p := pixelParams{op: pixelTexture}
	p.x = [4]float32{float32(transform.M00), float32(transform.M01), float32(transform.M02), float32(2*u - 1)}
	p.y = [4]float32{float32(transform.M10), float32(transform.M11), float32(transform.M12), float32(2*v - 1)}
	p.corners = [4]float32{float32(cosine / scale), float32(sine / scale)}
	if mode == "TILE" {
		p.mode = 1
		p.extra = [4]float32{float32(positiveRemainder(left, tileW)), float32(positiveRemainder(top, tileH)), float32(tileW), float32(tileH)}
	} else if mode == "FIT" {
		p.mode = 2
	}
	input := colorPlane(src, src.Rect)
	if mip != nil {
		sw, sh = mip.Rect.Dx(), mip.Rect.Dy()
		input = pixelPlane{mip.Pix, mip.Stride, sw * 4, sh}
		p.flags |= pixelPremultiplied
	}
	p.srcWidth, p.srcHeight = int32(sw), int32(sh)
	return p.submit(colorPlane(dst, dst.Rect), input, pixelPlane{})
}

func gpuGradient(dst *image.NRGBA, mask *image.Alpha, source fillSource, left, top, scale, opacity float64) bool {
	if source.ramp == nil || len(source.ramp.stops) < 2 || activeGoGPU() == nil {
		return false
	}
	p := pixelParams{op: pixelGradient, srcWidth: int32(len(source.ramp.stops))}
	switch source.kind {
	case "GRADIENT_RADIAL":
		p.mode = 1
	case "GRADIENT_ANGULAR":
		p.mode = 2
	case "GRADIENT_DIAMOND":
		p.mode = 3
	}
	m := source.ramp.matrix
	p.x = [4]float32{float32(m.M00 / scale), float32(m.M01 / scale), float32(m.M00*left + m.M01*top + m.M02)}
	p.y = [4]float32{float32(m.M10 / scale), float32(m.M11 / scale), float32(m.M10*left + m.M11*top + m.M12)}
	p.extra[0] = float32(source.alpha * opacity)
	stops := packGradientStops(source.ramp.stops)
	return p.submit(colorPlane(dst, dst.Rect), pixelPlane{stops, len(stops), len(stops), 1}, alphaPlane(mask, mask.Rect))
}

func packGradientStops(colors []paintStop) []byte {
	stops := make([]byte, 0, 20*len(colors))
	for _, s := range colors {
		for _, v := range []float64{s.position, s.red, s.green, s.blue, s.alpha} {
			stops = binary.LittleEndian.AppendUint32(stops, math.Float32bits(float32(v)))
		}
	}
	return stops
}

func gpuMorphology(src *image.Alpha, radius int, dilate bool) *image.Alpha {
	if src.Rect.Empty() || activeGoGPU() == nil {
		return nil
	}
	result := image.NewAlpha(src.Rect)
	p := pixelParams{op: pixelMorphology, flags: pixelAlphaOut, srcWidth: int32(radius)}
	if dilate {
		p.mode = 1
	}
	if !p.submit(alphaPlane(result, result.Rect), alphaPlane(src, src.Rect), pixelPlane{}) {
		return nil
	}
	return result
}

// 两个后端按同一计划编码命令。形态学滤波交替读写两个设备缓冲区，PNG
// 的 Sub/Up 则在原地依次还原行、列。各阶段之间无需主机读回。
func (p pixelParams) passes() []pixelParams {
	if p.op == pixelUnfilter && p.mode == pngSubUp {
		horizontal, vertical := p, p
		horizontal.mode, vertical.mode = pngSub, pngUp
		return []pixelParams{horizontal, vertical}
	}
	if p.op != pixelMorphology {
		return []pixelParams{p}
	}
	passes := make([]pixelParams, 0, 14)
	for axis, length := range []int32{p.width, p.height} {
		radius := min(p.srcWidth, length-1)
		step := p
		step.mode += int32(2 * axis)
		step.srcWidth = min(radius, 4)
		passes = append(passes, step)
		// 半径 r 的结果在 -d、0、+d 处求极值，d<=2r+1 时三个区间
		// 完整覆盖半径 r+d。末步取剩余半径，任意尺寸和非整次幂都精确。
		step.mode |= 4
		for r := step.srcWidth; r < radius; {
			step.srcWidth = min(2*r+1, radius-r)
			passes = append(passes, step)
			r += step.srcWidth
		}
	}
	return passes
}

// 完全覆盖的目标无需整张上传。仿射变换可能跳过平行四边形外的像素，仍须保留底图。
func (p pixelParams) overwritesTarget() bool {
	switch p.op {
	case pixelComposite, pixelFill, pixelCoverage, pixelShape:
		return p.flags&(pixelReplace|pixelAlphaOut) != 0
	case pixelExtract, pixelConvert, pixelPNG, pixelMorphology, pixelTexture, pixelGradient, pixelLanczos, pixelBlurEllipse:
		return true
	}
	return false
}

func (p pixelParams) dispatchWidth() int {
	if p.op == pixelBatch {
		return min(64, int(p.srcWidth)) * canvasTile
	}
	if p.op == pixelUnfilter && (p.mode == pngSub || p.mode == pngWave) {
		return 1
	}
	if p.flags&pixelAlphaOut != 0 || p.op == pixelPNG && p.mode != 0 {
		return (int(p.width) + 3) / 4
	}
	return int(p.width)
}

func (p pixelParams) dispatchHeight() int {
	if p.op == pixelBatch {
		return ((int(p.srcWidth) + 63) / 64) * canvasTile
	}
	if p.op == pixelUnfilter && p.mode != pngSub {
		return 1
	}
	return int(p.height)
}

func (p pixelParams) submit(dst, src, mask pixelPlane) bool {
	return p.submitAtlas(dst, src, mask, nil)
}

func (p pixelParams) submitAtlas(dst, src, mask pixelPlane, atlas residentSurface) bool {
	if !dst.valid() || src.pix != nil && !src.valid() || mask.pix != nil && !mask.valid() {
		return false
	}
	p.width, p.height = int32(dst.rowBytes/4), int32(dst.rows)
	if p.flags&pixelAlphaOut != 0 {
		p.width = int32(dst.rowBytes)
	}
	if p.overwritesTarget() {
		p.flags |= pixelDiscard
	}
	if mask.pix != nil {
		if mask.rowBytes != int(p.width) || mask.rows != dst.rows {
			return false
		}
		p.flags |= pixelHasMask
	}
	if atlas != nil && (p.op == pixelGlyph || p.op == pixelBatch) {
		return atlas.draw(p, dst, src)
	}
	backend := activeGoGPU()
	return backend != nil && backend.DrawPixels(p, dst, src, mask) == nil
}

func gpuCompositeLayer(dst, src *image.NRGBA, mask *image.Alpha, rect, area image.Rectangle, mode string) bool {
	p := pixelParams{op: pixelComposite, mode: gpuBlendModes[mode]}
	if p.mode == 0 && !isNormalBlendMode(mode) {
		return false
	}
	sr := area.Sub(rect.Min).Add(src.Rect.Min)
	if !sr.In(src.Rect) || !area.In(dst.Rect) {
		return false
	}
	var coverage pixelPlane
	if mask != nil {
		coverage = alphaPlane(mask, area)
	}
	return p.submit(colorPlane(dst, area), colorPlane(src, sr), coverage)
}

var gpuBlendModes = map[string]int32{
	"DARKEN": 1, "MULTIPLY": 2, "COLOR_BURN": 3, "LINEAR_BURN": 4,
	"LIGHTEN": 5, "SCREEN": 6, "COLOR_DODGE": 7, "LINEAR_DODGE": 8,
	"OVERLAY": 9, "SOFT_LIGHT": 10, "HARD_LIGHT": 11, "DIFFERENCE": 12,
	"EXCLUSION": 13, "HUE": 14, "SATURATION": 15, "COLOR": 16, "LUMINOSITY": 17,
}

func gpuFill(dst *image.NRGBA, area image.Rectangle, c color.NRGBA, replace bool, mask *image.Alpha, opacity float64) bool {
	if area.Empty() {
		return true
	}
	p := pixelParams{op: pixelFill, color: packedColor(c)}
	if replace {
		p.flags |= pixelReplace
	}
	p.extra[0] = float32(opacity)
	var coverage pixelPlane
	if mask != nil {
		coverage = alphaPlane(mask, mask.Rect)
	}
	return p.submit(colorPlane(dst, area), pixelPlane{}, coverage)
}

// 矩阵从源坐标映射到目标坐标。先用 float64 抵消画板偏移，着色器只处理
// 局部像素中心。缩小时拓宽滤波核，边界处按实际落入源图的权重归一化。
func gpuTransform(dst, src image.Image, m f64.Aff3, mask *image.Alpha, clip image.Rectangle, replace, cubic bool) bool {
	sr := src.Bounds()
	det := m[0]*m[4] - m[1]*m[3]
	if math.Abs(det) < 1e-12 || !paintFinite(det) || sr.Empty() {
		return false
	}
	m[2] += m[0]*float64(sr.Min.X) + m[1]*float64(sr.Min.Y)
	m[5] += m[3]*float64(sr.Min.X) + m[4]*float64(sr.Min.Y)
	area := transformedRectBounds(m, float64(sr.Dx()), float64(sr.Dy())).Intersect(dst.Bounds())
	if !clip.Empty() {
		area = area.Intersect(clip)
	}
	if mask != nil {
		area = area.Intersect(mask.Rect)
	}
	if area.Empty() {
		return true
	}
	p := pixelParams{op: pixelAffine, srcWidth: int32(sr.Dx()), srcHeight: int32(sr.Dy())}
	if cubic {
		p.op = pixelCubic
	}
	if replace {
		p.flags |= pixelReplace
	}
	var output, input, coverage pixelPlane
	switch img := dst.(type) {
	case *image.NRGBA:
		output = colorPlane(img, area)
	case *image.Alpha:
		output = alphaPlane(img, area)
		p.flags |= pixelAlphaOut
	default:
		return false
	}
	switch img := src.(type) {
	case *image.NRGBA:
		input = colorPlane(img, sr)
	case *image.Alpha:
		input = alphaPlane(img, sr)
		p.flags |= pixelAlphaIn
	default:
		return false
	}
	if mask != nil {
		coverage = alphaPlane(mask, area)
	}
	p.setInverse(m, area.Min, det)
	return p.submit(output, input, coverage)
}

func (p *pixelParams) setInverse(m f64.Aff3, origin image.Point, det float64) {
	dx, dy := float64(origin.X)+.5-m[2], float64(origin.Y)+.5-m[5]
	axis := func(a, b float64) [4]float32 {
		a, b = a/det, b/det
		return [4]float32{float32(a), float32(b), float32(a*dx + b*dy), float32(max(1, math.Abs(a), math.Abs(b)))}
	}
	p.x, p.y = axis(m[4], -m[1]), axis(-m[3], m[0])
}
