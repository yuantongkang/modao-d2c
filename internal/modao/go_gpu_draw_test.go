package modao

import (
	"bytes"
	"fmt"
	"image"
	"image/color"
	"image/png"
	"os"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"

	"github.com/yuantongkang/modao-d2c/internal/imageops"
	"golang.org/x/image/draw"
	"golang.org/x/image/math/f64"
)

// 只统计设备成功完成的派发；任何后端错误即使随后 CPU 能画出同样的图也要报错。
type checkedDrawGPU struct {
	goGPUBackend
	t     *testing.T
	calls [pixelOpCount]atomic.Int64
}

func (b *checkedDrawGPU) DrawPixels(p pixelParams, dst, src, mask pixelPlane) error {
	err := b.goGPUBackend.DrawPixels(p, dst, src, mask)
	if err != nil {
		b.t.Errorf("GPU 操作 %d 回退，%v", p.op, err)
	} else {
		b.calls[p.op].Add(1)
	}
	return err
}

func TestGoGPUUnfilterRows(t *testing.T) {
	if activeGoGPU() == nil {
		t.Skip("当前没有可用的图形设备")
	}
	// 混合全部 5 种行过滤器，覆盖跨行依赖、Paeth 平局和字节溢出。
	filters := []byte{0, 1, 2, 3, 4, 0, 4}
	encoded := [][3]byte{{3, 5, 7}, {10, 20, 240}, {1, 2, 3}, {2, 3, 4}, {1, 2, 3}, {5, 6, 7}, {8, 9, 10}}
	img := image.NewNRGBA(image.Rect(0, 0, 3, len(filters)))
	want := image.NewNRGBA(img.Rect)
	for y, row := range encoded {
		for x, b := range row {
			img.SetNRGBA(x, y, color.NRGBA{b, b, b, b})
			left, up, diag := int(want.NRGBAAt(x-1, y).R), int(want.NRGBAAt(x, y-1).R), int(want.NRGBAAt(x-1, y-1).R)
			v := int(b)
			switch filters[y] {
			case 1:
				v += left
			case 2:
				v += up
			case 3:
				v += (left + up) / 2
			case 4:
				best := 1 << 20
				for _, candidate := range []int{left, up, diag} {
					delta := left + up - diag - candidate
					if delta*delta < best {
						v = int(b) + candidate
						best = delta * delta
					}
				}
			}
			want.SetNRGBA(x, y, color.NRGBA{byte(v), byte(v), byte(v), byte(v)})
		}
	}
	if !(sceneImageBackend{}).Unfilter(img, filters) || !bytes.Equal(img.Pix, want.Pix) {
		t.Fatalf("PNG 反过滤结果不一致 %v，期望 %v", img.Pix, want.Pix)
	}
}

func TestGoGPUUnfilterAcrossBands(t *testing.T) {
	if activeGoGPU() == nil {
		t.Skip("当前没有可用的图形设备")
	}
	const w, h = 2049, 2051
	img := image.NewNRGBA(image.Rect(0, 0, w, h))
	for i := range img.Pix {
		img.Pix[i] = 1
	}
	filters := bytes.Repeat([]byte{2}, h)
	// 第一带混合 Sub 和 Up，第二带只含 Up 并读取第一带末行。
	filters[0] = 1
	clear(img.Pix[4:img.Stride])
	if !(sceneImageBackend{}).Unfilter(img, filters) {
		t.Fatal("跨带 PNG 反过滤未走 GPU")
	}
	for y := range h {
		row := img.Pix[y*img.Stride:][:img.Stride]
		if row[0] != byte(y+1) || !bytes.Equal(row[:len(row)-1], row[1:]) {
			t.Fatalf("跨带还原第 %d 行错误", y)
		}
	}
}

func TestGoGPUMorphologyExact(t *testing.T) {
	if activeGoGPU() == nil {
		t.Skip("当前没有可用的图形设备")
	}
	for _, size := range []image.Point{{1, 37}, {4, 1}, {65, 1}, {57, 39}, {64, 79}, {103, 87}} {
		bounds := image.Rect(-5, 3, size.X-5, size.Y+3)
		parent := image.NewAlpha(bounds.Inset(-3))
		src := parent.SubImage(bounds).(*image.Alpha)
		for i := range parent.Pix {
			parent.Pix[i] = byte(i*71 + i/61)
		}
		for _, radius := range []int{1, 4, 5, 13, 14, 40, 41, 1024} {
			for _, dilate := range []bool{false, true} {
				got := gpuMorphology(src, radius, dilate)
				if got == nil {
					t.Fatal("形态学运算未走 GPU")
				}
				want, err := effectMorphologyCPU(t.Context(), src, radius, dilate)
				if err != nil {
					t.Fatal(err)
				}
				if !bytes.Equal(got.Pix, want.Pix) {
					t.Fatalf("形态学运算结果不一致，尺寸 %v 半径 %d 膨胀 %t", size, radius, dilate)
				}
			}
		}
	}
}

func BenchmarkGPUMorphology(b *testing.B) {
	if activeGoGPU() == nil {
		b.Skip("当前没有可用的图形设备")
	}
	src := image.NewAlpha(image.Rect(0, 0, 1024, 512))
	for i := range src.Pix {
		src.Pix[i] = byte(i*71 + i/61)
	}
	for _, radius := range []int{4, 64, 256} {
		b.Run(fmt.Sprintf("radius%d", radius), func(b *testing.B) {
			b.SetBytes(int64(len(src.Pix)))
			for b.Loop() {
				if gpuMorphology(src, radius, true) == nil {
					b.Fatal("形态学运算未走 GPU")
				}
			}
		})
	}
}

func TestGoGPUResolvePNG(t *testing.T) {
	if activeGoGPU() == nil {
		t.Skip("当前没有可用的图形设备")
	}
	var scene kiwiScene
	for _, size := range []image.Point{{2, 2}, {7, 5}, {8, 10}, {19, 15}, {35, 18}} {
		bounds := image.Rectangle{Max: size}.Add(image.Pt(-5, 8))
		parent := image.NewNRGBA(bounds.Inset(-2))
		for i := range parent.Pix {
			parent.Pix[i] = byte(i*37 + i/19)
		}
		src := parent.SubImage(bounds).(*image.NRGBA)
		initial := bytes.Clone(parent.Pix)
		want := image.NewNRGBA(image.Rect(0, 0, size.X/2, size.Y/2))
		downsampleText2CPU(src, want)
		got, filtered := scene.resolvePNG(src, true)
		if !filtered || !bytes.Equal(initial, parent.Pix) {
			t.Fatalf("%v 融合降采样未生效或修改了原图", size)
		}
		var out bytes.Buffer
		if err := encodeFinalPNG(t.Context(), &out, got, filtered); err != nil {
			t.Fatal(err)
		}
		scene.pool.releaseNRGBA(got)
		decoded, err := png.Decode(&out)
		if err != nil {
			t.Fatal(err)
		}
		if decoded.Bounds() != want.Rect || !bytes.Equal(decoded.(*image.NRGBA).Pix, want.Pix) {
			t.Fatalf("%v 融合降采样与 PNG 回读不一致", size)
		}
	}
}

func TestGoGPUSolidLeaf(t *testing.T) {
	if activeGoGPU() == nil {
		t.Skip("当前没有可用的图形设备")
	}
	scene := kiwiScene{doc: goSceneFixture(), scale: 1, remaining: 1 << 20}
	scene.doc.Blobs = [][]byte{encodeRectPathBlob(.25, .125, 13.75, 8.5)}
	for _, kind := range []string{"ROUNDED_RECTANGLE", "ELLIPSE", "VECTOR"} {
		n := *scene.doc.ByID["1:2"]
		n.Type = kind
		n.Size = &KiwiVec2{X: 14.25, Y: 9.5}
		n.CornerRadius = 3.5
		n.FillPaints = []KiwiPaint{{Type: "SOLID", Color: &KiwiColor{R: .8, G: .5, B: .7, A: .63}}}
		m := KiwiMatrix{M00: 1, M11: 1, M02: -1, M12: 3}
		if kind == "VECTOR" {
			n.FillGeometry = []KiwiPathRef{{WindingRule: "NONZERO"}}
			m.M01, m.M10, m.M02 = .2, -.15, 1.75
		}
		mask, x, y, err := scene.mask(t.Context(), &n)
		if err != nil {
			t.Fatal(err)
		}
		layer, err := scene.fill(t.Context(), &n, mask, x, y, renderWindow{})
		if err != nil {
			t.Fatal(err)
		}
		frame := image.Rect(-4, -2, 25, 19)
		clip := image.Rect(2, 1, 17, 11)
		want, got := image.NewNRGBA(frame), image.NewNRGBA(frame)
		for i := range want.Pix {
			want.Pix[i] = byte(i*31 + i/7)
		}
		copy(got.Pix, want.Pix)
		transform := f64.Aff3{m.M00, m.M01, m.M02 + m.M00*x + m.M01*y, m.M10, m.M11, m.M12 + m.M10*x + m.M11*y}
		drawLayerClipped(want, layer, transform, nil, clip)
		r := resolvedNode{node: n, opacity: 1}
		ok, err := scene.drawSolidLeaf(t.Context(), got, &r, m, 1, 1, clip, false, nil)
		if err != nil || !ok || !bytes.Equal(want.Pix, got.Pix) {
			t.Fatalf("%s 直绘命中 %t，最大差 %d，错误 %v", kind, ok, maxByteDiff(want.Pix, got.Pix), err)
		}
		scene.pool.releaseAlpha(mask)
		scene.pool.releaseNRGBA(layer)
	}
}

func TestGoGPUTextBackdrop(t *testing.T) {
	if activeGoGPU() == nil {
		t.Skip("当前没有可用的图形设备")
	}
	scene := testTextScene(t, 1)
	node := &KiwiNode{Type: "TEXT", Size: &KiwiVec2{X: 195, Y: 23}, FontSize: 15, FontName: &KiwiFontName{Family: "Go", Style: "Regular"},
		TextData: &KiwiTextData{Characters: "GPU glyphs 12345"}, FillPaints: []KiwiPaint{{Type: "SOLID", Color: &KiwiColor{R: .9, G: .4, B: .1, A: .7}}}}
	for _, alpha := range []byte{0, 127, 255} {
		for _, ssaa := range []bool{false, true} {
			frame := image.Rect(-1, -3, 221, 43)
			want, got := image.NewNRGBA(frame), image.NewNRGBA(frame)
			fillRenderRect(want, frame, color.NRGBA{R: 180, G: 104, B: 79, A: alpha}, true)
			copy(got.Pix, want.Pix)
			window := renderWindow{canvas: frame, backdrop: want, backdropOrigin: image.Pt(4, 5), supersampled: ssaa}
			layer, err := scene.renderTextAt(t.Context(), node, window)
			if err != nil {
				t.Fatal(err)
			}
			compositePixels(want, layer, layer.Rect.Add(window.backdropOrigin))
			scene.pool.releaseNRGBA(layer)
			window.backdrop = got
			window.batch = &canvasBatch{dst: got}
			part, err := scene.renderTextLayer(t.Context(), node, window, true)
			// 在字形后面覆盖一层半透明色，确保批次执行顺序与单次绘制一致。
			overlay := solidGoImage(80, 20, color.NRGBA{R: 28, G: 39, B: 171, A: 85})
			m := f64.Aff3{1, 0, 23, 0, 1, 8}
			drawLayer(want, overlay, m, nil)
			if !window.batch.composite(overlay, m, frame) || len(window.batch.layers) != 2 || !window.batch.dispatch() {
				t.Fatal("字形与覆盖层合批失败")
			}
			if err != nil || part != nil || !bytes.Equal(want.Pix, got.Pix) {
				t.Fatalf("底板透明度 %d，超采样 %t，直绘命中 %t，最大差 %d，错误 %v", alpha, ssaa, part == nil, maxByteDiff(want.Pix, got.Pix), err)
			}
		}
	}
}

func TestGoGPUClippedParagraph(t *testing.T) {
	backend := activeGoGPU()
	if backend == nil {
		t.Skip("当前没有可用的图形设备")
	}
	scene := testTextScene(t, 2)
	scene.remaining = 8 * maxRasterPixels
	node := &KiwiNode{Type: "TEXT", Size: &KiwiVec2{X: 360, Y: 480}, FontSize: 16, FontName: &KiwiFontName{Family: "Go", Style: "Regular"},
		TextData:   &KiwiTextData{Characters: strings.Repeat("A clipped block of glyphs 12345\n", 21)},
		FillPaints: []KiwiPaint{{Type: "SOLID", Color: &KiwiColor{R: .7, G: .3, B: .2, A: .61}}}}
	frame := image.Rect(-24, -30, 704, 601)
	want, got := allocNRGBA(frame), allocNRGBA(frame)
	defer releaseNRGBA(want)
	defer releaseNRGBA(got)
	fillRenderRect(want, frame, color.NRGBA{R: 222, G: 199, B: 77, A: 255}, true)
	copy(got.Pix, want.Pix)
	w := renderWindow{canvas: frame, backdrop: want, backdropOrigin: image.Pt(-7, 31), clip: image.Rect(13, 11, 587, 725), canExpand: true}
	layer, err := scene.renderTextAt(t.Context(), node, w)
	if err != nil {
		t.Fatal(err)
	}
	defer releaseNRGBA(layer)
	area := layer.Rect.Add(w.backdropOrigin)
	if err := scene.expandCanvasForBounds(want, area); err != nil {
		t.Fatal(err)
	}
	compositePixelsClipped(want, layer, area, w.clip.Add(w.backdropOrigin))
	checked := &checkedDrawGPU{goGPUBackend: backend, t: t}
	goGPUEngine = checked
	t.Cleanup(func() { goGPUEngine = backend })
	w.backdrop = got
	w.batch = acquireCanvasBatch(got, checked)
	defer w.batch.release()
	part, err := scene.renderTextLayer(t.Context(), node, w, true)
	w.batch.flush()
	if err != nil || part != nil || w.batch.failed || checked.calls[pixelGlyph].Load() != 1 {
		t.Fatalf("长段落未单次直绘，提交 %d 次，错误 %v", checked.calls[pixelGlyph].Load(), err)
	}
	if got.Rect != want.Rect || !bytes.Equal(got.Pix, want.Pix) {
		t.Fatalf("裁剪段落不一致，范围 %v / %v，最大差 %d", got.Rect, want.Rect, maxByteDiff(got.Pix, want.Pix))
	}
}

// 模拟尚未完成的共享写入，强制触发下一层已准备好而上一层仍在执行的顺序。
type pendingCanvasGPU struct {
	goGPUBackend
	resume chan struct{}
}

func (g *pendingCanvasGPU) CompositeCanvas(dst, src *image.NRGBA, area, sr image.Rectangle) error {
	<-g.resume
	copyNRGBARect(dst, src, area, sr.Min)
	return nil
}

func TestGoGPUAsyncCanvasOrdering(t *testing.T) {
	backend := activeGoGPU()
	if backend == nil {
		t.Skip("当前没有可用的图形设备")
	}
	device := &pendingCanvasGPU{goGPUBackend: backend, resume: make(chan struct{})}
	goGPUEngine = device
	t.Cleanup(func() { goGPUEngine = backend })
	pool := &pixelPool{}
	frame := image.Rect(0, 0, 640, 480)
	dst, src := pool.allocNRGBA(frame), pool.allocNRGBA(frame)
	src.SetNRGBA(20, 20, color.NRGBA{B: 255, A: 255})
	b := canvasBatch{dst: dst, shared: true}
	if !b.startOver(src, f64.Aff3{1, 0, 0, 0, 1, 0}, frame, pool) {
		t.Fatal("共享画布未异步提交")
	}
	dst.Rect = frame.Sub(image.Pt(5, 5))
	overlay := solidGoImage(2, 2, color.NRGBA{R: 255, A: 128})
	queued := b.composite(overlay, f64.Aff3{1, 0, 15, 0, 1, 15}, dst.Rect)
	dst.Rect = frame
	close(device.resume)
	b.flush()
	if !queued || b.failed || b.pending != nil || src.Pix != nil || dst.NRGBAAt(20, 20) != (color.NRGBA{R: 128, B: 127, A: 255}) {
		t.Fatalf("写入顺序、坐标或缓冲归还异常，结果 %v", dst.NRGBAAt(20, 20))
	}
}

type failingBatchGPU struct {
	goGPUBackend
	failed atomic.Bool
}

func (g *failingBatchGPU) DrawPixels(p pixelParams, dst, src, mask pixelPlane) error {
	if p.op == pixelBatch {
		g.failed.Store(true)
	}
	if g.failed.Load() {
		return errCanvasBatch
	}
	return g.goGPUBackend.DrawPixels(p, dst, src, mask)
}

func TestGoGPUBatchFailureRepaints(t *testing.T) {
	backend := activeGoGPU()
	if backend == nil {
		t.Skip("当前没有可用的图形设备")
	}
	failing := &failingBatchGPU{goGPUBackend: backend}
	goGPUEngine = failing
	t.Cleanup(func() { goGPUEngine = backend })
	scene := kiwiScene{doc: goSceneFixture(), scale: 2}
	path := filepath.Join(t.TempDir(), "retry.png")
	if err := scene.renderPNG(t.Context(), "1:1", path, ""); err != nil {
		t.Fatal(err)
	}
	if !failing.failed.Load() {
		t.Fatal("未触发批次故障")
	}
	data, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	got, err := png.Decode(bytes.NewReader(data))
	if err != nil {
		t.Fatal(err)
	}
	if color.NRGBAModel.Convert(got.At(8, 6)) != (color.NRGBA{R: 255, A: 255}) || color.NRGBAModel.Convert(got.At(1, 1)) != (color.NRGBA{B: 255, A: 255}) {
		t.Fatal("设备故障后画布未完整重绘")
	}
}

// 同一张 1440×900 画布上的分散小图层。走相同的直绘入口，
// 对照单次提交与合批，保留裁剪、透明度、圆角和部分重叠。
func drawSmallLayers(tb testing.TB, dst *image.NRGBA, count int, batched bool) {
	tb.Helper()
	scene := kiwiScene{scale: 1, remaining: 1 << 24}
	node := KiwiNode{Type: "RECTANGLE", Size: &KiwiVec2{X: 28.5, Y: 23}, CornerRadius: 5,
		FillPaints: []KiwiPaint{{Type: "SOLID", Color: &KiwiColor{R: .7, G: .3, B: .2, A: .63}}}}
	var batch *canvasBatch
	if batched {
		batch = acquireCanvasBatch(dst, activeGoGPU())
		defer batch.release()
	}
	for i := range count {
		at := image.Pt((i/2*173)%1420+i%2*14, (i/2*71)%887+i%2*5)
		node.FillPaints[0].Color.R = float64(i%7) / 7
		if _, ok, err := drawDirectSolidNode(&scene, dst, &node, at, dst.Rect, false, batch); err != nil || !ok {
			tb.Fatalf("直绘失败 %v", err)
		}
	}
	batch.flush()
	if batch != nil && batch.failed {
		tb.Fatal("小图层合批失败")
	}
}

func TestGoGPUSparseCanvas(t *testing.T) {
	backend := activeGoGPU()
	if backend == nil {
		t.Skip("当前没有可用的图形设备")
	}
	checked := &checkedDrawGPU{goGPUBackend: backend, t: t}
	goGPUEngine = checked
	t.Cleanup(func() { goGPUEngine = backend })
	frame := image.Rect(0, 0, 1440, 900)
	want, got := allocNRGBA(frame), allocNRGBA(frame)
	defer releaseNRGBA(want)
	defer releaseNRGBA(got)
	drawSmallLayers(t, want, 512, false)
	drawSmallLayers(t, got, 512, true)
	if backend.Info().Backend == "metal" && (checked.calls[pixelBatch].Load() != 1 || checked.calls[pixelShape].Load() != 512) {
		t.Fatalf("绘制次数异常，单层 %d，合批 %d", checked.calls[pixelShape].Load(), checked.calls[pixelBatch].Load())
	}
	if !bytes.Equal(want.Pix, got.Pix) {
		t.Fatalf("稀疏合成最大差 %d", maxByteDiff(want.Pix, got.Pix))
	}
}

func BenchmarkGPUSparseCanvas(b *testing.B) {
	if activeGoGPU() == nil {
		b.Skip("当前没有可用的图形设备")
	}
	for _, count := range []int{128, 512} {
		for _, mode := range []string{"single", "batch"} {
			b.Run(fmt.Sprintf("layers%d/%s", count, mode), func(b *testing.B) {
				img := allocNRGBA(image.Rect(0, 0, 1440, 900))
				defer releaseNRGBA(img)
				for b.Loop() {
					drawSmallLayers(b, img, count, mode == "batch")
				}
			})
		}
	}
}

func TestGoGPUImageConversions(t *testing.T) {
	if activeGoGPU() == nil {
		t.Skip("当前没有可用的图形设备")
	}
	r := image.Rect(0, 0, 17, 11)
	for _, src := range []draw.Image{image.NewRGBA(r), image.NewGray16(r), image.NewNRGBA64(r), image.NewRGBA64(r), image.NewPaletted(r, color.Palette{color.Black, color.White, color.Transparent})} {
		for y := range r.Dy() {
			for x := range r.Dx() {
				src.Set(x, y, color.NRGBA{byte(x * 11), byte(y * 19), byte(x + y), byte(x*13 + y)})
			}
		}
		got, want := image.NewNRGBA(r), image.NewNRGBA(r)
		draw.Draw(want, r, src, image.Point{}, draw.Src)
		if !gpuConvertImage(got, src) || !bytes.Equal(got.Pix, want.Pix) {
			t.Errorf("%T 转换差异 %d", src, maxByteDiff(got.Pix, want.Pix))
		}
	}
	for _, ratio := range []image.YCbCrSubsampleRatio{image.YCbCrSubsampleRatio444, image.YCbCrSubsampleRatio422, image.YCbCrSubsampleRatio420, image.YCbCrSubsampleRatio440, image.YCbCrSubsampleRatio411, image.YCbCrSubsampleRatio410} {
		src := image.NewYCbCr(r, ratio)
		for i := range src.Y {
			src.Y[i] = byte(i * 27)
		}
		for i := range src.Cb {
			src.Cb[i] = byte(i * 53)
			src.Cr[i] = byte(i * 39)
		}
		got, want := image.NewNRGBA(r), image.NewNRGBA(r)
		draw.Draw(want, r, src, image.Point{}, draw.Src)
		if !gpuConvertImage(got, src) || !bytes.Equal(got.Pix, want.Pix) {
			t.Errorf("%s 转换差异 %d", ratio, maxByteDiff(got.Pix, want.Pix))
		}
	}
}

func TestGoGPUDrawProduction(t *testing.T) {
	backend := activeGoGPU()
	if backend == nil {
		t.Skip("当前没有可用的图形设备")
	}
	checked := &checkedDrawGPU{goGPUBackend: backend, t: t}
	goGPUEngine = checked
	t.Cleanup(func() { goGPUEngine = backend })
	area := image.Rect(3, 2, 26, 19)
	parent := image.NewNRGBA(image.Rect(0, 0, 31, 21))
	src := parent.SubImage(area).(*image.NRGBA)
	for y := area.Min.Y; y < area.Max.Y; y++ {
		for x := area.Min.X; x < area.Max.X; x++ {
			src.SetNRGBA(x, y, color.NRGBA{R: byte(x * 7), G: byte(y * 11), B: byte(240 - x), A: byte(128 + (x+y)%111)})
		}
	}
	frame := image.Rect(-4, -2, 34, 29)
	dst := image.NewNRGBA(frame)
	fillRenderRect(dst, frame, color.NRGBA{R: 10, G: 20, B: 30, A: 255}, true)
	mask, err := shapeMask(t.Context(), &KiwiNode{Type: "RECTANGLE", Size: &KiwiVec2{X: 30.25, Y: 23}, CornerRadius: 5}, 1)
	if err != nil {
		t.Fatal(err)
	}
	defer releaseAlpha(mask)
	if mask.AlphaAt(30, 10).A != 64 {
		t.Fatal("小尺寸圆角遮罩分数边缘错误")
	}
	clip := image.Rect(5, 3, 27, 18)
	for mode := range gpuBlendModes {
		fillRenderRect(dst, frame, color.NRGBA{R: 71, G: 113, B: 167, A: 192}, true)
		want := image.NewNRGBA(frame)
		copy(want.Pix, dst.Pix)
		for y := area.Min.Y; y < area.Max.Y; y++ {
			for x := area.Min.X; x < area.Max.X; x++ {
				s := src.NRGBAAt(x, y)
				i := want.PixOffset(x, y)
				blendNRGBAMode(want.Pix[i:i+4], float64(s.R), float64(s.G), float64(s.B), float64(s.A)/255*float64(mask.AlphaAt(x, y).A)/255, mode)
			}
		}
		compositeBlendedPixelsClipped(dst, src, mask, area, image.Rectangle{}, mode)
		if diff := maxByteDiff(want.Pix, dst.Pix); diff > 1 {
			t.Fatalf("混合模式 %s 最大通道差 %d", mode, diff)
		}
	}
	for _, m := range []f64.Aff3{{1, .18, 1.21, -.12, 1, 3.8}, {-1, 0, 29, 0, 1, 0}, {.42, 0, 5, 0, .37, 4}} {
		want := image.NewNRGBA(frame)
		copy(want.Pix, dst.Pix)
		draw.BiLinear.Transform(want.SubImage(clip).(*image.NRGBA), m, src, area, draw.Over, &draw.Options{DstMask: mask})
		drawLayerClipped(dst, src, m, mask, clip)
		if diff := maxByteDiff(want.Pix, dst.Pix); diff > 1 {
			t.Fatalf("仿射变换 %v 最大通道差 %d", m, diff)
		}
	}
	for _, cubic := range []bool{false, true} {
		want := image.NewNRGBA(frame)
		copy(want.Pix, dst.Pix)
		kernel := draw.BiLinear
		if cubic {
			kernel = draw.CatmullRom
		}
		dr := image.Rect(-7, 1, 8, 11)
		kernel.Scale(want, dr, src, area, draw.Over, nil)
		scaleRenderImage(dst, dr, src, area, cubic)
		if diff := maxByteDiff(want.Pix, dst.Pix); diff > 1 {
			t.Fatalf("缩放 cubic=%v 最大通道差 %d", cubic, diff)
		}
	}
	multiplyAlpha(dst, mask, .65)
	extracted := layerMask(dst, "ALPHA")
	defer releaseAlpha(extracted)
	for y := frame.Min.Y; y < frame.Max.Y; y++ {
		for x := frame.Min.X; x < frame.Max.X; x++ {
			if extracted.AlphaAt(x, y).A != dst.NRGBAAt(x, y).A {
				t.Fatalf("遮罩提取错误，坐标 %d %d", x, y)
			}
		}
	}
	edges := []pathEdge{{1, 1, 1, 8}, {9, 8, 9, 1}}
	path, err := rasterEdges(t.Context(), edges, 11, 9, false)
	if err != nil || path.AlphaAt(5, 3).A != 255 {
		t.Fatalf("路径覆盖率异常 %v", err)
	}
	drawMaskColor(dst, path, image.Pt(1, 1), KiwiColor{R: 1, A: 1}, 1)
	gray := image.NewGray(area)
	gray.Pix[0] = 119
	if got := renderPixels(gray).NRGBAAt(0, 0); got != (color.NRGBA{119, 119, 119, 255}) {
		t.Fatalf("灰度转换 %v", got)
	}
	var encoded bytes.Buffer
	if err := encodeScenePNG(t.Context(), &encoded, dst); err != nil {
		t.Fatal(err)
	}
	raw := encoded.Bytes()
	decoded, err := png.Decode(&encoded)
	if err != nil || !bytes.Equal(decoded.(*image.NRGBA).Pix, dst.Pix) {
		t.Fatalf("PNG 无损回读失败 %v", err)
	}
	fromGPU, err := imageops.DecodePNGBytes(raw)
	if err != nil || !bytes.Equal(fromGPU.(*image.NRGBA).Pix, dst.Pix) {
		t.Fatalf("GPU 反过滤无损回读失败 %v", err)
	}
	thumb := imageops.ResizeImage(src, 12, 9)
	if thumb.Rect != image.Rect(0, 0, 12, 9) || thumb.NRGBAAt(5, 4).A == 0 {
		t.Fatal("GPU Lanczos 缩图结果异常")
	}
	filter := KiwiPaintFilter{Exposure: .3, Contrast: -.2, Vibrance: .5, Hue: .15, Highlights: -.25, Shadows: .3, Temperature: .3, Tint: -.2}
	applyGoPaintFilter(dst, filter)
	if _, err := effectMorphology(t.Context(), mask, 2, true); err != nil {
		t.Fatal(err)
	}
	scene := kiwiScene{scale: 1}
	if _, err := scene.rasterizeImage(t.Context(), src, 11, 8, 1, 1, KiwiPaint{ImageScaleMode: "TILE", Rotation: 15}); err != nil {
		t.Fatal(err)
	}
	gradient := &KiwiNode{Type: "FRAME", Size: &KiwiVec2{X: 31, Y: 23}, FillPaints: []KiwiPaint{{Type: "GRADIENT_RADIAL", Stops: []KiwiColorStop{{Color: KiwiColor{A: 1}}, {Position: 1, Color: KiwiColor{R: 1, A: 1}}}}}}
	painted, err := paintKiwiMask(t.Context(), gradient, mask, 0, 0, 1)
	if err != nil {
		t.Fatal(err)
	}
	defer releaseNRGBA(painted)
	oval := &KiwiNode{Type: "ELLIPSE", Size: &KiwiVec2{X: 31, Y: 23}, FillPaints: []KiwiPaint{{Type: "GRADIENT_LINEAR", Stops: gradient.FillPaints[0].Stops}}}
	scene.doc = goSceneFixture()
	paint, err := scene.blurEllipsePaint(oval)
	if err != nil || paint == nil {
		t.Fatalf("模糊椭圆填充无效 %v", err)
	}
	p, stops := ellipseBlurInput(oval, paint, 1, painted.Rect, painted.Rect)
	if !p.submit(colorPlane(painted, painted.Rect), pixelPlane{stops, len(stops), len(stops), 1}, pixelPlane{}) {
		t.Fatal("GPU 椭圆输入生成失败")
	}
	for y := range painted.Rect.Dy() {
		for x := range painted.Rect.Dx() {
			want := blurEllipsePixel(oval, paint, x, y, image.Point{}, 1)
			i := painted.PixOffset(x, y)
			if diff := maxByteDiff(want[:], painted.Pix[i:i+4]); diff > 1 {
				t.Fatalf("椭圆预乘颜色偏差 %d，坐标 %d,%d", diff, x, y)
			}
		}
	}
	result := image.NewNRGBA(painted.Rect)
	if !gpuBlurEllipse(result, oval, paint, 1, 12, painted.Rect, painted.Rect, painted.Rect) {
		t.Fatal("融合椭圆高斯管线未命中 GPU")
	}
	ref := image.NewNRGBA(painted.Rect)
	if !gpuGaussianPixels(painted.Pix, painted.Stride, false, ref, painted.Rect, painted.Rect, 12, gaussianForeground) || !bytes.Equal(result.Pix, ref.Pix) {
		t.Fatalf("融合与两阶段高斯模糊不一致，最大差 %d", maxByteDiff(result.Pix, ref.Pix))
	}
	batch := canvasBatch{dst: dst}
	reference := image.NewNRGBA(dst.Rect)
	copy(reference.Pix, dst.Pix)
	for i, m := range []f64.Aff3{{1, 0, 0, 0, 1, 0}, {1, .2, 1, 0, 1, 0}} {
		// 透传组平移坐标原点，绘制后恢复。源图回收前必须完成快照。
		delta := image.Pt(i*3, i*2)
		dst.Rect, reference.Rect = frame.Sub(delta), frame.Sub(delta)
		drawLayerClipped(reference, src, m, nil, clip)
		if !batch.composite(src, m, clip) {
			t.Fatal("小图层未加入绘制批次")
		}
	}
	clear(src.Pix)
	dst.Rect = frame
	batch.flush()
	if batch.failed || !bytes.Equal(dst.Pix, reference.Pix) {
		t.Fatalf("图层合批发生偏移或乱序，最大差 %d", maxByteDiff(dst.Pix, reference.Pix))
	}
	for op := range checked.calls {
		if checked.calls[op].Load() == 0 {
			t.Errorf("GPU 操作 %d 未命中", op)
		}
	}
	t.Logf("后端 %s 已检查 %d 类绘制派发，含 %d 种混合模式", backend.Info().Backend, len(checked.calls), len(gpuBlendModes))
}
