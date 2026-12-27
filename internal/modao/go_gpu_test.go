package modao

import (
	"context"
	"image"
	"image/color"
	"image/draw"
	"runtime"
	"sync"
	"testing"
)

func BenchmarkImagePipeline(b *testing.B) {
	src := image.NewNRGBA(image.Rect(0, 0, 2880, 1800))
	for i := range src.Pix {
		src.Pix[i] = byte(i*37 + i/1031)
	}
	b.Run("SSAA", func(b *testing.B) {
		for b.Loop() {
			downsampleText2(src)
		}
	})
	b.Run("Mipmap", func(b *testing.B) {
		var cache goImageCache
		for b.Loop() {
			if _, err := cache.mipmap(b.Context(), src, 2); err != nil {
				b.Fatal(err)
			}
		}
	})
	b.Run("Fill", func(b *testing.B) {
		scene := kiwiScene{scale: 1}
		for b.Loop() {
			if _, err := scene.rasterizeImage(b.Context(), src, 1800, 1024, 0, 0, KiwiPaint{ImageScaleMode: "FILL"}); err != nil {
				b.Fatal(err)
			}
		}
	})
}

func BenchmarkGaussianBackdrop(b *testing.B) {
	canvas := image.Rect(0, 0, 1440, 900)
	dst := image.NewNRGBA(canvas)
	mask := image.NewAlpha(canvas.Inset(12))
	for _, tc := range []struct {
		name     string
		coverage byte
	}{{"partial", 192}, {"empty", 0}} {
		b.Run(tc.name, func(b *testing.B) {
			draw.Draw(mask, mask.Rect, image.NewUniform(color.Alpha{A: tc.coverage}), image.Point{}, draw.Src)
			for i := range dst.Pix {
				dst.Pix[i] = byte(i*31 + i/577)
			}
			for b.Loop() {
				if err := gaussianBackdrop(b.Context(), dst, mask, canvas, 144*gaussianSigmaFactor); err != nil {
					b.Fatal(err)
				}
			}
		})
	}
}

func TestGoGPUImageResample(t *testing.T) {
	if activeGoGPU() == nil {
		t.Skip("当前设备没有启用 GPU")
	}
	const w, h = 1024, 600
	parent := image.NewNRGBA(image.Rect(0, 0, w+7, h+5))
	for i := range parent.Pix {
		parent.Pix[i] = byte(i*13 + i/67)
	}
	src := parent.SubImage(image.Rect(3, 5, w+3, h+5)).(*image.NRGBA)
	for _, tc := range []struct {
		mode gpuImageMode
		name string
	}{{gpuImageSSAA, "SSAA"}, {gpuImageMipmap, "mipmap"}, {gpuImageFill, "FILL"}, {gpuImageFit, "FIT"}, {gpuImageStretch, "STRETCH"}} {
		t.Run(tc.name, func(t *testing.T) {
			dw, dh := w/2, h/2
			if tc.mode >= gpuImageStretch {
				dw, dh = 651, 413
			}
			got := image.NewNRGBA(image.Rect(0, 0, dw, dh))
			if !gpuImageResample(src, got.Pix, dw, dh, tc.mode) {
				t.Fatal("重采样回退到了 CPU")
			}
			want := image.NewNRGBA(got.Rect)
			tolerance := 0
			switch tc.mode {
			case gpuImageSSAA:
				downsampleText2CPU(src, want)
			case gpuImageMipmap:
				base := image.NewRGBA(image.Rect(0, 0, w, h))
				premulNRGBAToRGBA(base, src)
				want.Pix = blurResize(base, dw, dh, nil).Pix
			default:
				tolerance = 1
				for y := range dh {
					for x := range dw {
						u, v, inside := normalizedImagePoint(tc.name, (float64(x)+.5)/float64(dw), (float64(y)+.5)/float64(dh), dw, dh, w, h)
						if inside {
							sampleGoImageBilinear(want, src, x, y, u, v)
						}
					}
				}
			}
			diff := maxByteDiff(got.Pix, want.Pix)
			t.Logf("最大通道差=%d", diff)
			if diff > tolerance {
				t.Fatalf("重采样误差超过 %d", tolerance)
			}
		})
	}
}

func TestGoGPUFusedGaussianBackdrop(t *testing.T) {
	if activeGoGPU() == nil {
		t.Skip("当前设备没有启用 GPU")
	}
	for _, tc := range []struct {
		w, h              int
		sigma, saturation float64
	}{{193, 111, 2.5, 0}, {192, 128, 24, -0.5}, {301, 125, 13, 0.2}, {1440, 87, 144 * gaussianSigmaFactor, 0}} {
		bounds := image.Rect(0, 0, tc.w, tc.h)
		backing := image.NewNRGBA(bounds.Inset(-3))
		for i := range backing.Pix {
			backing.Pix[i] = 77
		}
		dst := backing.SubImage(bounds).(*image.NRGBA)
		mask := image.NewAlpha(bounds.Inset(-5)).SubImage(bounds).(*image.Alpha)
		for y := range tc.h {
			for x := range tc.w {
				dst.SetNRGBA(x, y, color.NRGBA{R: byte(x * 17), G: byte(y * 9), B: byte(x + y*3), A: byte(110 + (x+y)%146)})
				mask.SetAlpha(x, y, color.Alpha{A: []byte{0, 1, 127, 254, 255}[x%5]})
			}
		}
		want := image.NewNRGBA(backing.Rect)
		copy(want.Pix, backing.Pix)
		input := image.NewRGBA(bounds)
		premulNRGBAToRGBA(input, dst)
		filtered, err := filterGaussianCPU(t.Context(), input, tc.sigma, gaussianBackground)
		if err != nil {
			t.Fatal(err)
		}
		blur := image.NewNRGBA(bounds)
		sx := float64(filtered.Rect.Dx()-2) / float64(tc.w)
		sy := float64(filtered.Rect.Dy()-2) / float64(tc.h)
		for y := range tc.h {
			for x := range tc.w {
				storePremultiplied(blur, x, y, blurSample(filtered, (float64(x)+.5)*sx+.5, (float64(y)+.5)*sy+.5))
			}
		}
		if err := adjustBlurSaturation(t.Context(), blur, mask, tc.saturation); err != nil {
			t.Fatal(err)
		}
		if err := compositeBackdropCPU(t.Context(), want.SubImage(bounds).(*image.NRGBA), blur, mask); err != nil {
			t.Fatal(err)
		}
		if !gpuGaussianBackdrop(dst, mask, tc.sigma, tc.saturation) {
			t.Fatalf("融合高斯回退到 CPU，参数 %+v", tc)
		}
		diff := maxByteDiff(backing.Pix, want.Pix)
		t.Logf("%dx%d，sigma=%g，饱和度=%g，最大通道差=%d", tc.w, tc.h, tc.sigma, tc.saturation, diff)
		if diff > 2 {
			t.Fatalf("融合高斯与 CPU 差异过大，参数 %+v", tc)
		}
		for p := range backing.Rect.Dy() {
			y := p + backing.Rect.Min.Y
			for x := backing.Rect.Min.X; x < backing.Rect.Max.X; x++ {
				if mask.AlphaAt(x, y).A == 0 && backing.NRGBAAt(x, y) != want.NRGBAAt(x, y) {
					t.Fatalf("遮罩外像素被修改 (%d,%d)", x, y)
				}
			}
		}
	}
}

func TestGoGPUProbeAndParity(t *testing.T) {
	info := InspectGoGPU()
	t.Logf("GoGPUInfo: backend=%s device=%q enabled=%v available=%v err=%q", info.Backend, info.Device, info.Enabled, info.Available, info.Error)
	if runtime.GOOS == "darwin" && !info.Available {
		t.Fatalf("expected Metal GPU backend on darwin, got %+v", info)
	}
	if !info.Available {
		t.Skip("no hardware GPU backend available in this environment")
	}
	probe := ProbeGoGPU(context.Background())
	t.Logf("ProbeGoGPU: ok=%v boxDiff=%d gaussDiff=%d compDiff=%d bdDiff=%d boxMs=%.2f gaussMs=%.2f compMs=%.2f",
		probe.OK, probe.BoxBlurMaxDiff, probe.GaussianMaxDiff, probe.CompositeMaxDiff, probe.BackdropMaxDiff,
		probe.BoxBlurMs, probe.GaussianMs, probe.CompositeMs)
	if !probe.OK {
		t.Fatalf("GPU probe failed: %s", probe.Error)
	}
	if probe.BoxBlurMaxDiff != 0 {
		t.Fatalf("expected bit-exact box blur, max diff=%d", probe.BoxBlurMaxDiff)
	}
	if probe.CompositeMaxDiff != 0 {
		t.Fatalf("expected bit-exact composite over, max diff=%d", probe.CompositeMaxDiff)
	}
}

func TestGoGPUGaussianModesAndConcurrentParity(t *testing.T) {
	backend := activeGoGPU()
	if backend == nil {
		t.Skip("no hardware GPU backend available")
	}
	const w, h = 320, 240
	input := image.NewRGBA(image.Rect(0, 0, w, h))
	for y := range h {
		for x := range w {
			i := y*input.Stride + x*4
			a := byte((x*5 + y*7) & 255)
			input.Pix[i] = byte((int((x*3)&255) * int(a) + 127) / 255)
			input.Pix[i+1] = byte((int((y*9)&255) * int(a) + 127) / 255)
			input.Pix[i+2] = byte((int(((x+y)*11)&255) * int(a) + 127) / 255)
			input.Pix[i+3] = a
		}
	}
	cases := []struct {
		name  string
		sigma float64
		mode  gaussianMode
	}{
		{"foreground_small", 2.5, gaussianForeground},
		{"foreground_large", 24.0, gaussianForeground},
		{"background_large", 18.0, gaussianBackground},
		{"shadow_medium", 9.0, gaussianShadow},
	}
	var wg sync.WaitGroup
	for _, tc := range cases {
		wg.Add(1)
		go func() {
			defer wg.Done()
			ctx := context.Background()
			cpuFilt, err := filterGaussianCPU(ctx, input, tc.sigma, tc.mode)
			if err != nil {
				t.Errorf("%s cpu filter: %v", tc.name, err)
				return
			}
			gpuFilt, ok := gpuFilterGaussian(input, tc.sigma, tc.mode)
			if !ok {
				t.Errorf("%s gpu filter fell back", tc.name)
				return
			}
			if diff := maxByteDiff(cpuFilt.Pix, gpuFilt.Pix); diff > 1 {
				t.Errorf("%s filter diff=%d > 1", tc.name, diff)
			}

			// Also verify fused GaussianOutput against CPU output
			bounds := input.Rect
			outRect := image.Rect(16, 12, w-20, h-16)
			cpuOut := image.NewNRGBA(outRect)
			xScale := float64(cpuFilt.Rect.Dx()-2) / float64(bounds.Dx())
			yScale := float64(cpuFilt.Rect.Dy()-2) / float64(bounds.Dy())
			for y := outRect.Min.Y; y < outRect.Max.Y; y++ {
				for x := outRect.Min.X; x < outRect.Max.X; x++ {
					px := blurSample(cpuFilt, (float64(x-bounds.Min.X)+0.5)*xScale+0.5, (float64(y-bounds.Min.Y)+0.5)*yScale+0.5)
					storePremultiplied(cpuOut, x, y, px)
				}
			}
			gpuOut := image.NewNRGBA(outRect)
			if !gpuGaussianOutput(input, gpuOut, bounds, outRect, tc.sigma, tc.mode) {
				t.Errorf("%s gpu output fell back", tc.name)
				return
			}
			if diff := maxByteDiff(cpuOut.Pix, gpuOut.Pix); diff > 2 {
				t.Errorf("%s fused output diff=%d > 2", tc.name, diff)
			}
		}()
	}
	wg.Wait()
}

func TestGoGPUBackdropBlurCompositeParity(t *testing.T) {
	backend := activeGoGPU()
	if backend == nil {
		t.Skip("no hardware GPU backend available")
	}
	const w, h = 400, 260
	base := image.NewNRGBA(image.Rect(0, 0, w, h))
	mask := image.NewAlpha(image.Rect(0, 0, w, h))
	for y := range h {
		for x := range w {
			i := y*base.Stride + x*4
			base.Pix[i] = byte((x*5 + y*3) & 255)
			base.Pix[i+1] = byte((x*7 + y*11 + 40) & 255)
			base.Pix[i+2] = byte((x*13 + y*2 + 90) & 255)
			base.Pix[i+3] = byte(60 + ((x + y*5) % 196))
			switch (x + y) % 5 {
			case 0:
				mask.Pix[y*mask.Stride+x] = 0
			case 1:
				mask.Pix[y*mask.Stride+x] = 255
			default:
				mask.Pix[y*mask.Stride+x] = byte((x*3 + y*7) & 255)
			}
		}
	}
	for _, radius := range []int{12, 52, 140} {
		gpuImg := cloneEffectImage(base)
		if err := backend.BackdropBlurComposite(gpuImg.Pix, gpuImg.Stride, mask.Pix, mask.Stride, w, h, radius); err != nil {
			t.Fatalf("radius=%d BackdropBlurComposite: %v", radius, err)
		}
		cpuBlur, err := blurPremultipliedCPU(context.Background(), base, radius)
		if err != nil {
			t.Fatalf("radius=%d blurPremultipliedCPU: %v", radius, err)
		}
		cpuImg := cloneEffectImage(base)
		if err := compositeBackdropCPU(context.Background(), cpuImg, cpuBlur, mask); err != nil {
			t.Fatalf("radius=%d compositeBackdropCPU: %v", radius, err)
		}
		if diff := maxByteDiff(cpuImg.Pix, gpuImg.Pix); diff > 1 {
			t.Errorf("radius=%d BackdropBlurComposite maxDiff=%d > 1", radius, diff)
		}
	}
}
