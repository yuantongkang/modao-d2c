package modao

import (
	"encoding/binary"
	"errors"
	"image"
	"math"
	"slices"
	"sync"

	"golang.org/x/image/math/f64"
)

// 同一画布上的小图层按画家顺序记录。每个 16×16 块只遍历相交的图层，
// 一个线程独占一个输出像素，逐层保留八位量化，重叠图层也无需原子写。
const (
	canvasTile     = 16
	maxBatchPixels = 256 << 10
	maxBatchSource = 2 << 20
	maxBatchLayers = 512
	maxTileRefs    = 8192
)

var errCanvasBatch = errors.New("GPU 图层批次提交失败")

// 只有未发布、可以整体重绘的画布允许设备原地写入。其余调用仍走
// 成功后写回的 CompositeOver，失败时可安全地在 CPU 上继续合成。
type sharedCanvasGPU interface {
	CompositeCanvas(dst, src *image.NRGBA, area, sr image.Rectangle) error
}

type canvasLayer struct {
	params         pixelParams
	area           image.Rectangle // 相对于底层像素起点，不受透传组临时平移 Rect 的影响
	offset, length int
}

type canvasBatch struct {
	atlas      residentSurface
	dst        *image.NRGBA
	layers     []canvasLayer
	bounds     image.Rectangle
	data       []byte
	refs       []uint64
	tileBudget int
	shared     bool
	failed     bool
	pending    <-chan error
}

// 复用指令、块索引与输入快照的存储，归还时断开对目标画布的引用。
var canvasBatches = sync.Pool{New: func() any { return new(canvasBatch) }}

func acquireCanvasBatch(dst *image.NRGBA, gpu goGPUBackend) *canvasBatch {
	b := canvasBatches.Get().(*canvasBatch)
	b.dst = dst
	b.shared = dst.Stride%4 == 0 && gpu.Info().Backend == "metal"
	return b
}

func (b *canvasBatch) release() {
	b.wait()
	if cap(b.data) > maxBatchSource {
		b.data = nil
	}
	*b = canvasBatch{layers: b.layers[:0], refs: b.refs[:0], data: b.data[:0]}
	canvasBatches.Put(b)
}

// 只接收不依赖外部遮罩、无中途读回的普通合成。输入可能在返回时就被
// 像素池复用，因此在这里保存有效行。单张大图使用原来的连续内存路径。
func (b *canvasBatch) enqueue(p pixelParams, area image.Rectangle, src pixelPlane) bool {
	if b == nil {
		return false
	}
	pixels := area.Dx() * area.Dy()
	size := src.rowBytes * src.rows
	if area.Empty() || !area.In(b.dst.Rect) || pixels > maxBatchPixels || size > maxBatchSource || size%4 != 0 || (src.pix != nil && !src.valid()) {
		b.flush()
		return false
	}
	area = area.Sub(b.dst.Rect.Min)
	union := b.bounds.Union(area)
	// 对齐到批次原点后，每个方向最多额外跨一块。限制最坏情况下的指令数。
	tiles := ((area.Dx()+canvasTile-2)/canvasTile + 1) * ((area.Dy()+canvasTile-2)/canvasTile + 1)
	if tiles > maxTileRefs {
		b.flush()
		return false
	}
	if len(b.layers) >= maxBatchLayers || len(b.data)+size > maxBatchSource || b.tileBudget+tiles > maxTileRefs || (!b.shared && union.Dx()*union.Dy() > maxBatchPixels) {
		b.flush()
		union = area
	}
	b.tileBudget += tiles
	p.width, p.height = int32(area.Dx()), int32(area.Dy())
	b.bounds = union
	b.layers = append(b.layers, canvasLayer{p, area, len(b.data), size})
	if size != 0 {
		if src.stride == src.rowBytes {
			b.data = append(b.data, src.pix[:size]...)
		} else {
			b.data = slices.Grow(b.data, size)
			for y := range src.rows {
				b.data = append(b.data, src.pix[y*src.stride:][:src.rowBytes]...)
			}
		}
	}
	return true
}

// 每张画布只保留一次在途合成。Metal 同步调用由独立协程持有，直至
// 命令完成再归还源图；主协程同时准备下一层的几何与文字指令。
func (b *canvasBatch) startOver(src *image.NRGBA, m f64.Aff3, clip image.Rectangle, pool *pixelPool) bool {
	if b == nil || !b.shared || src.Rect.Dx()*src.Rect.Dy() <= maxBatchPixels ||
		m[0] != 1 || m[1] != 0 || m[3] != 0 || m[4] != 1 || m[2] != math.Round(m[2]) || m[5] != math.Round(m[5]) {
		return false
	}
	delta := image.Pt(int(m[2]), int(m[5]))
	area := src.Rect.Add(delta).Intersect(b.dst.Rect)
	if !clip.Empty() {
		area = area.Intersect(clip)
	}
	gpu, ok := activeGoGPU().(sharedCanvasGPU)
	if !ok || area.Dx()*area.Dy() <= maxBatchPixels {
		return false
	}
	b.flush()
	// 透传分组可能临时平移 b.dst.Rect，提交前固定图像描述符。
	dst := *b.dst
	done := make(chan error, 1)
	b.pending = done
	go func() {
		err := gpu.CompositeCanvas(&dst, src, area, area.Sub(delta))
		pool.releaseNRGBA(src)
		done <- err
	}()
	return true
}

func (b *canvasBatch) wait() {
	if b != nil && b.pending != nil {
		if err := <-b.pending; err != nil {
			b.failed = true
		}
		b.pending = nil
	}
}

// 图片和已栅格化的子层也可以混入同一批次。整数平移沿用直接 Over，
// 其它仿射变换使用和独立纹理相同的预乘采样核与裁剪坐标。
func (b *canvasBatch) composite(src *image.NRGBA, m f64.Aff3, clip image.Rectangle) bool {
	if b == nil || src.Rect.Empty() {
		return false
	}
	w, h := src.Rect.Dx(), src.Rect.Dy()
	m[2] += m[0]*float64(src.Rect.Min.X) + m[1]*float64(src.Rect.Min.Y)
	m[5] += m[3]*float64(src.Rect.Min.X) + m[4]*float64(src.Rect.Min.Y)
	area := transformedRectBounds(m, float64(w), float64(h)).Intersect(b.dst.Rect)
	if !clip.Empty() {
		area = area.Intersect(clip)
	}
	if area.Empty() {
		return true
	}
	if m[0] == 1 && m[1] == 0 && m[3] == 0 && m[4] == 1 && m[2] == math.Round(m[2]) && m[5] == math.Round(m[5]) {
		sr := area.Sub(image.Pt(int(m[2]), int(m[5]))).Add(src.Rect.Min)
		return b.enqueue(pixelParams{op: pixelComposite}, area, colorPlane(src, sr))
	}
	det := m[0]*m[4] - m[1]*m[3]
	if !paintFinite(det) || math.Abs(det) < 1e-12 {
		return false
	}
	p := pixelParams{op: pixelAffine, srcWidth: int32(w), srcHeight: int32(h)}
	p.setInverse(m, area.Min, det)
	return b.enqueue(p, area, colorPlane(src, src.Rect))
}

func (b *canvasBatch) flush() {
	b.wait()
	if b == nil || len(b.layers) == 0 {
		return
	}
	if len(b.layers) == 1 || !b.dispatch() {
		// 批次失败不会写回目标。按原顺序重试独立内核，设备不可用时
		// 交由整板入口从干净画布重绘，避免把半成品作为下一层的背景。
		for _, layer := range b.layers {
			var src pixelPlane
			if layer.length > 0 {
				data := b.data[layer.offset:][:layer.length]
				src = pixelPlane{data, len(data), len(data), 1}
			}
			dst := colorPlane(b.dst, layer.area.Add(b.dst.Rect.Min))
			if !layer.params.submitAtlas(dst, src, pixelPlane{}, b.atlas) {
				b.failed = true
				break
			}
		}
	}
	b.layers = b.layers[:0]
	b.tileBudget = 0
	b.data = b.data[:0]
	b.bounds = image.Rectangle{}
}

// 着色器的地址以 uint 为单位。源像素之后依次是每层的 4 个定位字和
// 24 个 DrawParams 字、非空块的坐标和起止位置、按顺序排列的指令地址。
func (b *canvasBatch) dispatch() bool {
	const layerWords = 28
	first := len(b.data) / 4
	table := first + len(b.layers)*layerWords
	b.data = slices.Grow(b.data, 4*(table-first+2+b.tileBudget*3))
	b.refs = slices.Grow(b.refs[:0], b.tileBudget)
	for index, layer := range b.layers {
		p := layer.params
		rect := layer.area.Sub(b.bounds.Min)
		at := rect.Min
		// 高位按块坐标分组，低位是递增的指令地址，排序后各块仍按画家顺序绘制。
		for y := at.Y / canvasTile; y*canvasTile < rect.Max.Y; y++ {
			for x := at.X / canvasTile; x*canvasTile < rect.Max.X; x++ {
				key := uint64(y)<<48 | uint64(x)<<32 | uint64(first+index*layerWords)
				b.refs = append(b.refs, key)
			}
		}
		for _, v := range []uint32{uint32(at.X), uint32(at.Y), uint32(layer.offset / 4), 0,
			uint32(p.op), uint32(p.width), uint32(p.height), uint32(p.flags), uint32(p.srcWidth), uint32(p.srcHeight), uint32(p.mode), p.color} {
			b.data = binary.LittleEndian.AppendUint32(b.data, v)
		}
		for _, vec := range [4][4]float32{p.x, p.y, p.extra, p.corners} {
			for _, v := range vec {
				b.data = binary.LittleEndian.AppendUint32(b.data, math.Float32bits(v))
			}
		}
	}
	slices.Sort(b.refs)
	count := 0
	for i, key := range b.refs {
		if i == 0 || key>>32 != b.refs[i-1]>>32 {
			b.data = binary.LittleEndian.AppendUint32(b.data, uint32(key>>32))
			b.data = binary.LittleEndian.AppendUint32(b.data, uint32(i))
			count++
		}
	}
	b.data = binary.LittleEndian.AppendUint32(b.data, 0)
	b.data = binary.LittleEndian.AppendUint32(b.data, uint32(len(b.refs)))
	for _, key := range b.refs {
		b.data = binary.LittleEndian.AppendUint32(b.data, uint32(key))
	}
	p := pixelParams{op: pixelBatch, srcWidth: int32(count), srcHeight: int32(table), mode: int32(len(b.layers))}
	area := b.bounds.Add(b.dst.Rect.Min)
	dst := colorPlane(b.dst, area)
	if b.shared && b.bounds.Dx()*b.bounds.Dy() > maxBatchPixels {
		// 直接寻址原画布，两个相距很远的图标之间无需准备整幅中间图。
		p.flags |= pixelSharedTarget
		p.color = uint32(b.dst.PixOffset(area.Min.X, area.Min.Y) / 4)
		p.x[0] = float32(b.dst.Stride / 4)
		dst.pix = b.dst.Pix
	}
	ok := p.submitAtlas(dst, pixelPlane{b.data, len(b.data), len(b.data), 1}, pixelPlane{}, b.atlas)
	if !ok && p.flags&pixelSharedTarget != 0 {
		// 原地写入可能已部分完成，必须从头重绘。
		b.failed = true
		return true
	}
	return ok
}
