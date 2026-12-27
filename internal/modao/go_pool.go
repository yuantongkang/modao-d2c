package modao

import (
	"image"
	"math/bits"
	"os"
	"runtime"
	"sync"
	"unsafe"
)

const (
	poolMinShift          = 12 // 4 KiB
	poolMaxShift          = 26 // 64 MiB
	poolBuckets           = poolMaxShift - poolMinShift + 1
	globalPoolMaxRetained = 192 << 20 // 192 MiB 上限，兼顾常驻守护进程内存占用与零 madvise 复用
)

// pixelPool 是按 2 的幂次分桶的瞬态 Render Target 内存池，不会被 Go GC 在帧中途清空。
type pixelPool struct {
	mu          sync.Mutex
	buckets     [poolBuckets][][]byte
	retained    int64
	maxRetained int64
}

var globalPixelPool = &pixelPool{maxRetained: globalPoolMaxRetained}

// Metal 只能映射完整的虚拟内存页。额外预留不足一页的对齐空间，
// 三下标切片保留原有桶容量和 Go 所有权，子图仍可正常使用 Pix 和 Stride。
func newPixelStorage(n, capacity int) []byte {
	if runtime.GOOS != "darwin" || capacity < 256<<10 || capacity > 256<<20 {
		return make([]byte, n, capacity)
	}
	page := os.Getpagesize()
	capacity = (capacity + page - 1) & -page
	buf := make([]byte, capacity+page-1)
	start := int(-uintptr(unsafe.Pointer(unsafe.SliceData(buf))) & uintptr(page-1))
	return buf[start : start+n : start+capacity]
}

func (p *pixelPool) acquire(n int, zero bool) []byte {
	if p == nil {
		p = globalPixelPool
	}
	if n <= 0 {
		return nil
	}
	bucket, capSize := pixelPoolBucket(n)
	if bucket < 0 {
		return newPixelStorage(n, n)
	}
	p.mu.Lock()
	if list := p.buckets[bucket]; len(list) > 0 {
		buf := list[len(list)-1]
		p.buckets[bucket] = list[:len(list)-1]
		p.retained -= int64(cap(buf))
		p.mu.Unlock()
		res := buf[:n]
		if zero {
			clear(res)
		}
		return res
	}
	p.mu.Unlock()
	return newPixelStorage(n, capSize)
}

func (p *pixelPool) releaseBytes(buf []byte) {
	if p == nil {
		p = globalPixelPool
	}
	c := cap(buf)
	if c < (1<<poolMinShift) || c > (1<<poolMaxShift) || c&(c-1) != 0 {
		return
	}
	bucket := bits.TrailingZeros(uint(c)) - poolMinShift
	if bucket < 0 || bucket >= poolBuckets {
		return
	}
	p.mu.Lock()
	limit := p.maxRetained
	if len(p.buckets[bucket]) < 16 && (limit <= 0 || p.retained+int64(c) <= limit) {
		p.buckets[bucket] = append(p.buckets[bucket], buf[:c])
		p.retained += int64(c)
	}
	p.mu.Unlock()
}

func (p *pixelPool) allocNRGBA(r image.Rectangle) *image.NRGBA {
	w, h := r.Dx(), r.Dy()
	if w <= 0 || h <= 0 {
		return &image.NRGBA{Rect: r}
	}
	return &image.NRGBA{
		Pix:    p.acquire(w*h*4, true),
		Stride: w * 4,
		Rect:   r,
	}
}

func (p *pixelPool) allocNRGBARaw(r image.Rectangle) *image.NRGBA {
	w, h := r.Dx(), r.Dy()
	if w <= 0 || h <= 0 {
		return &image.NRGBA{Rect: r}
	}
	return &image.NRGBA{
		Pix:    p.acquire(w*h*4, false),
		Stride: w * 4,
		Rect:   r,
	}
}

func (p *pixelPool) releaseNRGBA(img *image.NRGBA) {
	if img == nil || len(img.Pix) == 0 {
		return
	}
	pix := img.Pix
	img.Pix = nil
	p.releaseBytes(pix)
}

func (p *pixelPool) allocAlpha(r image.Rectangle) *image.Alpha {
	w, h := r.Dx(), r.Dy()
	if w <= 0 || h <= 0 {
		return &image.Alpha{Rect: r}
	}
	return &image.Alpha{
		Pix:    p.acquire(w*h, true),
		Stride: w,
		Rect:   r,
	}
}

func (p *pixelPool) releaseAlpha(img *image.Alpha) {
	if img == nil || len(img.Pix) == 0 {
		return
	}
	pix := img.Pix
	img.Pix = nil
	p.releaseBytes(pix)
}

func pixelPoolBucket(n int) (int, int) {
	if n <= 0 || n > (1<<poolMaxShift) {
		return -1, n
	}
	if n <= (1 << poolMinShift) {
		return 0, 1 << poolMinShift
	}
	shift := bits.Len(uint(n - 1))
	if shift > poolMaxShift {
		return -1, n
	}
	return shift - poolMinShift, 1 << shift
}

func acquirePixelBytes(n int, zero bool) []byte {
	return globalPixelPool.acquire(n, zero)
}

func releasePixelBytes(buf []byte) {
	globalPixelPool.releaseBytes(buf)
}

func allocNRGBA(r image.Rectangle) *image.NRGBA {
	w, h := r.Dx(), r.Dy()
	if w <= 0 || h <= 0 {
		return &image.NRGBA{Rect: r}
	}
	return &image.NRGBA{
		Pix:    acquirePixelBytes(w*h*4, true),
		Stride: w * 4,
		Rect:   r,
	}
}

func allocNRGBARaw(r image.Rectangle) *image.NRGBA {
	w, h := r.Dx(), r.Dy()
	if w <= 0 || h <= 0 {
		return &image.NRGBA{Rect: r}
	}
	return &image.NRGBA{
		Pix:    acquirePixelBytes(w*h*4, false),
		Stride: w * 4,
		Rect:   r,
	}
}

func releaseNRGBA(img *image.NRGBA) {
	if img == nil || len(img.Pix) == 0 {
		return
	}
	pix := img.Pix
	img.Pix = nil
	releasePixelBytes(pix)
}

func allocAlpha(r image.Rectangle) *image.Alpha {
	w, h := r.Dx(), r.Dy()
	if w <= 0 || h <= 0 {
		return &image.Alpha{Rect: r}
	}
	return &image.Alpha{
		Pix:    acquirePixelBytes(w*h, true),
		Stride: w,
		Rect:   r,
	}
}

func releaseAlpha(img *image.Alpha) {
	if img == nil || len(img.Pix) == 0 {
		return
	}
	pix := img.Pix
	img.Pix = nil
	releasePixelBytes(pix)
}

func allocRGBA(r image.Rectangle) *image.RGBA {
	w, h := r.Dx(), r.Dy()
	if w <= 0 || h <= 0 {
		return &image.RGBA{Rect: r}
	}
	return &image.RGBA{
		Pix:    acquirePixelBytes(w*h*4, true),
		Stride: w * 4,
		Rect:   r,
	}
}

func releaseRGBA(img *image.RGBA) {
	if img == nil || len(img.Pix) == 0 {
		return
	}
	pix := img.Pix
	img.Pix = nil
	releasePixelBytes(pix)
}

// copyNRGBARect 将 src 在 area 内的像素逐行拷贝到 dst，避免 image/draw.Draw 的通用接口分派。
func copyNRGBARect(dst, src *image.NRGBA, dstRect image.Rectangle, srcMin image.Point) {
	area := dstRect.Intersect(dst.Rect)
	if area.Empty() {
		return
	}
	dx := area.Min.X - dstRect.Min.X
	dy := area.Min.Y - dstRect.Min.Y
	srcArea := image.Rect(srcMin.X+dx, srcMin.Y+dy, srcMin.X+dx+area.Dx(), srcMin.Y+dy+area.Dy()).Intersect(src.Rect)
	if srcArea.Empty() {
		return
	}
	w, h := srcArea.Dx(), srcArea.Dy()
	rowBytes := w * 4
	dstX := area.Min.X + (srcArea.Min.X - (srcMin.X + dx))
	dstY := area.Min.Y + (srcArea.Min.Y - (srcMin.Y + dy))
	for y := range h {
		di := dst.PixOffset(dstX, dstY+y)
		si := src.PixOffset(srcArea.Min.X, srcArea.Min.Y+y)
		copy(dst.Pix[di:di+rowBytes], src.Pix[si:si+rowBytes])
	}
}
