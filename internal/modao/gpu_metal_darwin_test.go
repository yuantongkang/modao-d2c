//go:build darwin && cgo

package modao

import (
	"bytes"
	"image"
	"image/png"
	"runtime"
	"testing"
)

func TestGoGPUResidentMetalUpdate(t *testing.T) {
	gpu, ok := activeGoGPU().(*metalGoGPU)
	if !ok || runtime.GOARCH != "arm64" {
		t.Skip("需要 Apple Silicon 统一内存")
	}
	img := allocNRGBA(image.Rect(0, 0, 1573, 771))
	defer releaseNRGBA(img)
	surface := gpu.newSurface(len(img.Pix)).(*metalSurface)
	defer surface.close()
	const rows = 100
	flags := make([]bool, 8)
	area := image.Rect(11, 29, 1511, 765)
	for _, pt := range []image.Point{{10, 36}, {11, 100}, {1510, 764}, {1511, 410}} {
		img.Pix[img.PixOffset(pt.X, pt.Y)] = 255
	}
	if !surface.update(img, area, rows, flags) {
		t.Fatal("未提交 GPU 差异更新")
	}
	for i, v := range flags {
		if v != (i == 1 || i == 7) {
			t.Fatalf("分带标记错误 %v", flags)
		}
	}
	if surface.pixels[img.PixOffset(10, 36)] != 0 || surface.pixels[img.PixOffset(1510, 764)] != 255 {
		t.Fatal("局部写入边界错误")
	}
	if !surface.update(img, area, rows, flags) {
		t.Fatal("第二次提交失败")
	}
	for _, v := range flags {
		if v {
			t.Fatal("相同源像素未复用")
		}
	}
}

func TestGoGPUSharedCanvas(t *testing.T) {
	gpu, ok := activeGoGPU().(*metalGoGPU)
	if !ok || runtime.GOARCH != "arm64" {
		t.Skip("需要 Apple Silicon 统一内存")
	}
	pool := &pixelPool{}
	frame := image.Rect(0, 0, 789, 581)
	dst, src := pool.allocNRGBA(frame), pool.allocNRGBA(frame)
	for i := range dst.Pix {
		dst.Pix[i] = byte(i*73 + i/17)
		src.Pix[i] = byte(i*89 + i/31)
	}
	want := image.NewNRGBA(frame)
	copy(want.Pix, dst.Pix)
	area := image.Rect(32, 21, 771, 577)
	compositeRows(want, src, src.Rect.Add(image.Pt(25, 10)), area)
	flags, err := gpu.compositeOver(dst.Pix, cap(dst.Pix), dst.Stride, src.Pix, src.Stride, 32, 21, 7, 11, area.Dx(), area.Dy())
	if err != nil || flags != 3 || !bytes.Equal(want.Pix, dst.Pix) {
		t.Fatalf("带步长的共享画布合成错误，映射位 %d，最大差 %d，错误 %v", flags, maxByteDiff(want.Pix, dst.Pix), err)
	}
	// 输入输出别名必须使用快照，避免覆盖 Sub 仍需读取的左邻。
	plane := colorPlane(dst, frame)
	p := pixelParams{op: pixelPNG, width: int32(frame.Dx()), height: int32(frame.Dy()), flags: pixelDiscard}
	flags, err = gpu.drawPixels(p, plane, plane, pixelPlane{})
	if err != nil || flags&1 != 0 {
		t.Fatalf("原地 PNG 过滤错误，映射位 %d，错误 %v", flags, err)
	}
	for i, b := range dst.Pix {
		v := want.Pix[i]
		if i%dst.Stride >= 4 {
			v -= want.Pix[i-4]
		}
		if b != v {
			t.Fatalf("原地过滤在 %d 处错误", i)
		}
	}
}

func TestGoGPUSharedPNGRows(t *testing.T) {
	if gpu := activeGoGPU(); gpu == nil || gpu.Info().Backend != "metal" {
		t.Skip("需要 Metal")
	}
	scene := kiwiScene{pool: &pixelPool{}}
	parent := scene.pool.allocNRGBA(image.Rect(-4, -8, 1061, 712))
	for i := range parent.Pix {
		parent.Pix[i] = byte(37*i + i/41)
	}
	for _, ssaa := range []bool{false, true} {
		src := parent.SubImage(image.Rect(2, 3, 1037, 688)).(*image.NRGBA)
		size := src.Rect.Size()
		want := src
		if ssaa {
			size = size.Div(2)
			want = image.NewNRGBA(image.Rectangle{Max: size})
			downsampleText2CPU(src, want)
		}
		packed, err := scene.sharedPNGBands(t.Context(), src, ssaa)
		if err != nil || len(packed) == 0 {
			t.Fatalf("生成共享扫描行失败 %v", err)
		}
		var out bytes.Buffer
		if err := writePNGBands(t.Context(), &out, size, packed); err != nil {
			t.Fatal(err)
		}
		decoded, err := png.Decode(&out)
		if err != nil {
			t.Fatal(err)
		}
		img := decoded.(*image.NRGBA)
		for y := range size.Y {
			if !bytes.Equal(img.Pix[y*img.Stride:][:4*size.X], want.Pix[y*want.Stride:][:4*size.X]) {
				t.Fatalf("扫描行 %d 与参考不一致，超采样 %t", y, ssaa)
			}
		}
	}
}

func TestGoGPUStreamingPNG(t *testing.T) {
	if gpu := activeGoGPU(); gpu == nil || gpu.Info().Backend != "metal" {
		t.Skip("需要 Metal")
	}
	scene := kiwiScene{pool: &pixelPool{}}
	// 奇数行宽和非整页的分带起点，覆盖两个完整批次和末尾不足一批的行。
	img := scene.pool.allocNRGBA(image.Rect(0, 0, 2053, 2051))
	for i := range img.Pix {
		img.Pix[i] = byte(i*13 + i/2039)
	}
	bands, err := scene.sharedPNGBands(t.Context(), img, false)
	if err != nil || len(bands) <= 32 {
		t.Fatalf("扫描行分带错误 %d %v", len(bands), err)
	}
	var got, want bytes.Buffer
	if err := writePNGBands(t.Context(), &got, img.Rect.Size(), bands); err != nil {
		t.Fatal(err)
	}
	if err := encodeScenePNG(t.Context(), &want, img); err != nil {
		t.Fatal(err)
	}
	if !bytes.Equal(got.Bytes(), want.Bytes()) {
		t.Fatal("流水线与整图编码结果不一致")
	}
}
