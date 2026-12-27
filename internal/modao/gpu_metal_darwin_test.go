//go:build darwin && cgo

package modao

import (
	"bytes"
	"image"
	"image/png"
	"runtime"
	"testing"
)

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
		packed := scene.sharedPNGRows(src, ssaa)
		if len(packed) != (size.X*4+1)*size.Y {
			t.Fatal("扫描行长度错误")
		}
		var out bytes.Buffer
		if err := encodePNGBands(t.Context(), &out, size, nil, true, packed); err != nil {
			t.Fatal(err)
		}
		scene.pool.releaseBytes(packed)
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
