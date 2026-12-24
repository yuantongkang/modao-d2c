package modao

import (
	"context"
	"image"
	"runtime"
	"sync"
	"testing"
)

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
