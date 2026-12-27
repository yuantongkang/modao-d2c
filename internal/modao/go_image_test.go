package modao

import (
	"bytes"
	"context"
	"encoding/base64"
	"errors"
	"image"
	"image/color"
	stddraw "image/draw"
	"image/gif"
	"image/jpeg"
	"image/png"
	"math"
	"os"
	"path/filepath"
	"testing"
)

func encodeGoImageTest(t *testing.T, format string, source image.Image) []byte {
	t.Helper()
	var output bytes.Buffer
	var err error
	switch format {
	case "png":
		err = png.Encode(&output, source)
	case "jpeg":
		err = jpeg.Encode(&output, source, &jpeg.Options{Quality: 100})
	case "gif":
		err = gif.Encode(&output, source, nil)
	default:
		t.Fatalf("unsupported test format %s", format)
	}
	if err != nil {
		t.Fatal(err)
	}
	return output.Bytes()
}

func solidGoImage(width, height int, fill color.NRGBA) *image.NRGBA {
	result := image.NewNRGBA(image.Rect(0, 0, width, height))
	stddraw.Draw(result, result.Bounds(), &image.Uniform{C: fill}, image.Point{}, stddraw.Src)
	return result
}

func quadGoImage() *image.NRGBA {
	result := image.NewNRGBA(image.Rect(0, 0, 4, 2))
	colors := []color.NRGBA{
		{R: 255, A: 255},
		{G: 255, A: 255},
		{B: 255, A: 255},
		{R: 255, G: 255, A: 255},
	}
	for index, rgba := range colors {
		rect := image.Rect(index, 0, index+1, 2)
		stddraw.Draw(result, rect, &image.Uniform{C: rgba}, image.Point{}, stddraw.Src)
	}
	return result
}

func testImageScene(t *testing.T, source []byte, scale float64) *kiwiScene {
	t.Helper()
	return &kiwiScene{
		doc:   &KiwiDoc{Blobs: [][]byte{source}},
		scale: scale,
	}
}

func imageFillNode(size KiwiVec2, hash string, blob int32, mode string) *KiwiNode {
	return &KiwiNode{
		Size: &size,
		FillPaints: []KiwiPaint{{
			Type:           "IMAGE",
			Image:          &KiwiImageRef{Hash: hash, DataBlob: blob},
			ImageScaleMode: mode,
		}},
	}
}

func TestParallelImageRows(t *testing.T) {
	const width, height = 513, 259
	src := image.NewNRGBA(image.Rect(0, 0, width, height))
	for y := range height {
		for x := range width {
			src.SetNRGBA(x, y, color.NRGBA{R: byte(x), G: byte(y), B: byte(x * y), A: 255})
		}
	}
	scene := &kiwiScene{scale: 1}
	got, err := scene.rasterizeImage(t.Context(), src, width, height, 0, 0, KiwiPaint{ImageScaleMode: "FILL"})
	if err != nil || !bytes.Equal(src.Pix, got.Pix) {
		t.Fatalf("并行绘制后像素不匹配：%v", err)
	}
}

func TestGoImageFillDecodesFormats(t *testing.T) {
	webpBytes, err := base64.StdEncoding.DecodeString("UklGRjwAAABXRUJQVlA4IDAAAADQAQCdASoBAAEAAgA0JaACdLoB+AADsAD+8MQL/yC5YXXI1/8gP+QH/ID/+PIAAAA=")
	if err != nil {
		t.Fatal(err)
	}
	formats := map[string][]byte{
		"png":  encodeGoImageTest(t, "png", solidGoImage(1, 1, color.NRGBA{R: 255, A: 255})),
		"jpeg": encodeGoImageTest(t, "jpeg", solidGoImage(1, 1, color.NRGBA{R: 255, A: 255})),
		"gif":  encodeGoImageTest(t, "gif", solidGoImage(1, 1, color.NRGBA{R: 255, A: 255})),
		"webp": webpBytes,
	}
	for format, encoded := range formats {
		t.Run(format, func(t *testing.T) {
			scene := testImageScene(t, encoded, 1)
			node := imageFillNode(KiwiVec2{X: 1, Y: 1}, "", 0, "STRETCH")
			mask := testMask(1, 1, 255)
			result, err := scene.imageFill(context.Background(), node, node.FillPaints[0], mask, 0, 0)
			if err != nil {
				t.Fatal(err)
			}
			if result.NRGBAAt(0, 0).R < 220 {
				t.Fatalf("unexpected decoded pixel %#v", result.NRGBAAt(0, 0))
			}
		})
	}
}

func TestGoImageFillScalingModes(t *testing.T) {
	encoded := encodeGoImageTest(t, "png", quadGoImage())
	t.Run("stretch", func(t *testing.T) {
		scene := testImageScene(t, encoded, 1)
		node := imageFillNode(KiwiVec2{X: 4, Y: 2}, "", 0, "STRETCH")
		result, err := scene.imageFill(context.Background(), node, node.FillPaints[0], testMask(4, 2, 255), 0, 0)
		if err != nil {
			t.Fatal(err)
		}
		if got := result.NRGBAAt(0, 0); got.R != 255 || got.G != 0 {
			t.Fatalf("stretch start %#v", got)
		}
		if got := result.NRGBAAt(3, 0); got.R != 255 || got.G != 255 {
			t.Fatalf("stretch end %#v", got)
		}
	})
	t.Run("fit", func(t *testing.T) {
		scene := testImageScene(t, encoded, 1)
		node := imageFillNode(KiwiVec2{X: 4, Y: 4}, "", 0, "FIT")
		result, err := scene.imageFill(context.Background(), node, node.FillPaints[0], testMask(4, 4, 255), 0, 0)
		if err != nil {
			t.Fatal(err)
		}
		if result.NRGBAAt(0, 0).A != 0 || result.NRGBAAt(0, 2).A == 0 {
			t.Fatalf("fit letterbox is wrong")
		}
	})
	t.Run("fill", func(t *testing.T) {
		scene := testImageScene(t, encoded, 1)
		node := imageFillNode(KiwiVec2{X: 2, Y: 2}, "", 0, "FILL")
		result, err := scene.imageFill(context.Background(), node, node.FillPaints[0], testMask(2, 2, 255), 0, 0)
		if err != nil {
			t.Fatal(err)
		}
		if result.NRGBAAt(0, 0).A == 0 || result.NRGBAAt(1, 1).A == 0 {
			t.Fatalf("fill left gaps")
		}
		paint := node.FillPaints[0]
		paint.Scale = 0.5
		filled, err := scene.imageFill(t.Context(), node, paint, testMask(2, 2, 255), 0, 0)
		if err != nil || !bytes.Equal(filled.Pix, result.Pix) {
			t.Fatalf("平铺倍率影响了图片填充 %v", err)
		}
	})
	t.Run("tile", func(t *testing.T) {
		scene := testImageScene(t, encodeGoImageTest(t, "png", solidGoImage(1, 1, color.NRGBA{B: 255, A: 255})), 1)
		node := imageFillNode(KiwiVec2{X: 3, Y: 3}, "", 0, "TILE")
		result, err := scene.imageFill(context.Background(), node, node.FillPaints[0], testMask(3, 3, 255), 0, 0)
		if err != nil {
			t.Fatal(err)
		}
		if result.NRGBAAt(2, 2).A != 255 || result.NRGBAAt(2, 2).B != 255 {
			t.Fatalf("tile did not cover target %#v", result.NRGBAAt(2, 2))
		}
	})
}

func TestImageMinificationUsesCachedPremultipliedLevels(t *testing.T) {
	source := solidGoImage(8, 8, color.NRGBA{R: 255})
	for y := range 8 {
		for x := range 8 {
			if (x+y)%2 == 0 {
				source.SetNRGBA(x, y, color.NRGBA{B: 255, A: 255})
			}
		}
	}
	scene := kiwiScene{scale: 1}
	scene.images.put("checker", source)
	got, err := scene.rasterizeImage(t.Context(), source, 2, 2, 0, 0, KiwiPaint{ImageScaleMode: "FILL"})
	if err != nil {
		t.Fatal(err)
	}
	if p := got.NRGBAAt(0, 0); p != (color.NRGBA{B: 255, A: 128}) {
		t.Fatalf("透明像素污染缩图颜色 %v", p)
	}
	if scene.images.area != 64+16+4 {
		t.Fatalf("缩图预算计数错误 %d", scene.images.area)
	}
	level, err := scene.images.mipmap(t.Context(), source, 2)
	if err != nil || level != scene.images.mips[source][0] || scene.images.area != 84 {
		t.Fatalf("重复取图未复用缩小层 %v", err)
	}
	ctx, cancel := context.WithCancel(t.Context())
	cancel()
	if _, err := scene.images.mipmap(ctx, source, 8); !errors.Is(err, context.Canceled) || scene.images.area != 84 {
		t.Fatalf("取消后的缓存异常 %v", err)
	}
}

func TestGoImageFillNormalizedTransform(t *testing.T) {
	t.Run("stretch", func(t *testing.T) {
		stripe := image.NewNRGBA(image.Rect(0, 0, 2, 1))
		stripe.SetNRGBA(0, 0, color.NRGBA{R: 255, A: 255})
		stripe.SetNRGBA(1, 0, color.NRGBA{B: 255, A: 255})
		encoded := encodeGoImageTest(t, "png", stripe)
		scene := testImageScene(t, encoded, 1)
		node := imageFillNode(KiwiVec2{X: 2, Y: 1}, "", 0, "STRETCH")
		node.FillPaints[0].Transform = &KiwiMatrix{M00: 1, M11: 0.797948, M12: -0.10494}
		node.FillPaints[0].Scale = 0.5
		result, err := scene.imageFill(context.Background(), node, node.FillPaints[0], testMask(2, 1, 255), 0, 0)
		if err != nil {
			t.Fatal(err)
		}
		left := result.NRGBAAt(0, 0)
		right := result.NRGBAAt(1, 0)
		if left.A != 255 || right.A != 255 || right.B <= left.B {
			t.Fatalf("stretch transform scale mismatch: left=%#v right=%#v", left, right)
		}
	})
	t.Run("crop", func(t *testing.T) {
		encoded := encodeGoImageTest(t, "png", quadGoImage())
		scene := testImageScene(t, encoded, 1)
		node := imageFillNode(KiwiVec2{X: 2, Y: 2}, "", 0, "CROP")
		baseline, err := scene.imageFill(context.Background(), node, node.FillPaints[0], testMask(2, 2, 255), 0, 0)
		if err != nil {
			t.Fatal(err)
		}
		node.FillPaints[0].Transform = &KiwiMatrix{M00: 1, M11: 1, M02: 0.25}
		shifted, err := scene.imageFill(context.Background(), node, node.FillPaints[0], testMask(2, 2, 255), 0, 0)
		if err != nil {
			t.Fatal(err)
		}
		if bytes.Equal(baseline.Pix, shifted.Pix) {
			t.Fatal("normalized crop transform was not applied")
		}
	})
}

func TestGoImageFillRotationAndTileBounds(t *testing.T) {
	t.Run("rotation", func(t *testing.T) {
		scene := testImageScene(t, encodeGoImageTest(t, "png", quadGoImage()), 1)
		node := imageFillNode(KiwiVec2{X: 4, Y: 4}, "", 0, "FILL")
		baseline, err := scene.imageFill(context.Background(), node, node.FillPaints[0], testMask(4, 4, 255), 0, 0)
		if err != nil {
			t.Fatal(err)
		}
		node.FillPaints[0].Rotation = 90
		result, err := scene.imageFill(context.Background(), node, node.FillPaints[0], testMask(4, 4, 255), 0, 0)
		if err != nil {
			t.Fatal(err)
		}
		if bytes.Equal(result.Pix, baseline.Pix) {
			t.Fatal("rotation did not change image sampling")
		}
	})
	t.Run("fractional tile", func(t *testing.T) {
		scene := testImageScene(t, encodeGoImageTest(t, "png", solidGoImage(1, 1, color.NRGBA{B: 255, A: 255})), 1)
		node := imageFillNode(KiwiVec2{X: 8, Y: 8}, "", 0, "TILE")
		node.FillPaints[0].Scale = 0.5
		result, err := scene.imageFill(context.Background(), node, node.FillPaints[0], testMask(8, 8, 255), 17.25, -9.75)
		if err != nil {
			t.Fatal(err)
		}
		for y := 0; y < 8; y++ {
			for x := 0; x < 8; x++ {
				if result.NRGBAAt(x, y).A != 255 {
					t.Fatalf("fractional tile gap at %d,%d", x, y)
				}
			}
		}
	})
	t.Run("overflow", func(t *testing.T) {
		scene := testImageScene(t, encodeGoImageTest(t, "png", solidGoImage(1, 1, color.NRGBA{B: 255, A: 255})), 1)
		node := imageFillNode(KiwiVec2{X: 8, Y: 8}, "", 0, "TILE")
		node.FillPaints[0].Scale = 5000
		if _, err := scene.imageFill(context.Background(), node, node.FillPaints[0], testMask(8, 8, 255), 0, 0); err == nil {
			t.Fatal("expected oversized tile scale error")
		}
	})
	t.Run("oversized canvas", func(t *testing.T) {
		scene := testImageScene(t, encodeGoImageTest(t, "png", solidGoImage(1, 1, color.NRGBA{B: 255, A: 255})), 1)
		paint := imageFillNode(KiwiVec2{X: 5000, Y: 5000}, "", 0, "STRETCH").FillPaints[0]
		source, err := decodeGoImage(context.Background(), scene.doc.Blobs[0])
		if err != nil {
			t.Fatal(err)
		}
		if _, err := scene.rasterizeImage(context.Background(), source, 5000, 5000, 0, 0, paint); !errors.Is(err, ErrGoRenderUnsupported) {
			t.Fatalf("expected oversized canvas error, got %v", err)
		}
	})
}

func TestGoImageFillMaskAndPaintOpacity(t *testing.T) {
	scene := testImageScene(t, encodeGoImageTest(t, "png", solidGoImage(1, 1, color.NRGBA{R: 255, A: 255})), 1)
	node := imageFillNode(KiwiVec2{X: 1, Y: 1}, "", 0, "STRETCH")
	node.FillPaints[0].HasOpacity = true
	node.FillPaints[0].Opacity = 0.5
	result, err := scene.imageFill(context.Background(), node, node.FillPaints[0], testMask(1, 1, 128), 0, 0)
	if err != nil {
		t.Fatal(err)
	}
	if result.NRGBAAt(0, 0).A != 64 {
		t.Fatalf("opacity and mask mismatch %#v", result.NRGBAAt(0, 0))
	}
}

func TestGoImageFillClearsRGBForTransparentMaskPixels(t *testing.T) {
	scene := testImageScene(t, encodeGoImageTest(t, "png", solidGoImage(1, 1, color.NRGBA{R: 30, G: 30, B: 30, A: 255})), 1)
	node := imageFillNode(KiwiVec2{X: 1, Y: 1}, "", 0, "STRETCH")
	result, err := scene.imageFill(context.Background(), node, node.FillPaints[0], testMask(1, 1, 0), 0, 0)
	if err != nil {
		t.Fatal(err)
	}
	if got := result.NRGBAAt(0, 0); got != (color.NRGBA{}) {
		t.Fatalf("透明遮罩仍泄漏 RGB：%#v", got)
	}
}

func TestGoImageFillFilters(t *testing.T) {
	scene := testImageScene(t, encodeGoImageTest(t, "png", solidGoImage(1, 1, color.NRGBA{R: 128, G: 128, B: 128, A: 255})), 1)
	node := imageFillNode(KiwiVec2{X: 1, Y: 1}, "", 0, "STRETCH")
	node.FillPaints[0].PaintFilter = &KiwiPaintFilter{Exposure: 0.5, Contrast: 0.2, Temperature: 0.2}
	result, err := scene.imageFill(context.Background(), node, node.FillPaints[0], testMask(1, 1, 255), 0, 0)
	if err != nil {
		t.Fatal(err)
	}
	pixel := result.NRGBAAt(0, 0)
	if pixel.R <= 128 || pixel.R <= pixel.B || pixel.A != 255 {
		t.Fatalf("filter was not applied %#v", pixel)
	}
}

func TestGoImageFilterFields(t *testing.T) {
	filters := map[string]KiwiPaintFilter{
		"exposure":    {Exposure: 0.3},
		"contrast":    {Contrast: 0.4},
		"vibrance":    {Vibrance: 0.6},
		"temperature": {Temperature: 0.4},
		"tint":        {Tint: 0.4},
		"highlights":  {Highlights: -0.6},
		"shadows":     {Shadows: 0.6},
		"hue":         {Hue: 0.5},
	}
	sourceRed, sourceGreen, sourceBlue := 0.24, 0.55, 0.78
	for name, filter := range filters {
		t.Run(name, func(t *testing.T) {
			red, green, blue := filteredGoRGB(sourceRed, sourceGreen, sourceBlue, filter)
			if math.Abs(red-sourceRed)+math.Abs(green-sourceGreen)+math.Abs(blue-sourceBlue) < 0.005 {
				t.Fatalf("%s filter did not change color: %0.4f,%0.4f,%0.4f", name, red, green, blue)
			}
		})
	}
}

func TestGoImageFillLoadsPrivateCache(t *testing.T) {
	root := t.TempDir()
	hash := "0123456789abcdef0123456789abcdef01234567"
	cacheDir := filepath.Join(root, "cache", "images")
	if err := os.MkdirAll(cacheDir, 0o700); err != nil {
		t.Fatal(err)
	}
	encoded := encodeGoImageTest(t, "png", solidGoImage(1, 1, color.NRGBA{G: 255, A: 255}))
	if err := os.WriteFile(filepath.Join(cacheDir, hash+".bin"), encoded, 0o600); err != nil {
		t.Fatal(err)
	}
	scene := testImageScene(t, nil, 1)
	scene.config = Config{Paths: PathsConfig{Home: root}}
	scene.offline = true
	node := imageFillNode(KiwiVec2{X: 1, Y: 1}, hash, -1, "STRETCH")
	result, err := scene.imageFill(context.Background(), node, node.FillPaints[0], testMask(1, 1, 255), 0, 0)
	if err != nil {
		t.Fatal(err)
	}
	if result.NRGBAAt(0, 0).G != 255 {
		t.Fatalf("cached image mismatch %#v", result.NRGBAAt(0, 0))
	}
}

func TestGoImagePrefetchSharedByWorkers(t *testing.T) {
	scene := testImageScene(t, nil, 1)
	hash := "0123456789abcdef0123456789abcdef01234567"
	path := filepath.Join(t.TempDir(), "image.png")
	encoded := encodeGoImageTest(t, "png", quadGoImage())
	if err := os.WriteFile(path, encoded, 0600); err != nil {
		t.Fatal(err)
	}
	scene.imagePaths = map[string]string{hash: path}
	paint := imageFillNode(KiwiVec2{X: 4, Y: 4}, hash, -1, "STRETCH").FillPaints[0]
	wait := scene.prefetchImages(t.Context())
	if wait == nil {
		t.Fatal("缺少图片预解码任务")
	}
	var results [8]*image.NRGBA
	err := parallelRanges(len(results), func(start, end int) error {
		worker := scene.forkWorker()
		for i := start; i < end; i++ {
			img, err := worker.loadGoImage(t.Context(), paint)
			if err != nil {
				return err
			}
			results[i] = img
		}
		return nil
	})
	wait()
	if err != nil {
		t.Fatal(err)
	}
	if scene.imageLoads != nil || results[0] == nil {
		t.Fatal("预解码没有完成或任务未释放")
	}
	for _, img := range results[1:] {
		if img != results[0] {
			t.Fatal("并行图层没有复用同一份解码结果")
		}
	}
}

func TestGoImageFillRejectsUnsupportedAndCorruptInput(t *testing.T) {
	scene := testImageScene(t, []byte("not an image"), 1)
	node := imageFillNode(KiwiVec2{X: 1, Y: 1}, "", 0, "STRETCH")
	if _, err := scene.imageFill(context.Background(), node, node.FillPaints[0], testMask(1, 1, 255), 0, 0); err == nil {
		t.Fatal("expected corrupt image error")
	}
	node.FillPaints[0].Type = "VIDEO"
	if _, err := scene.imageFill(context.Background(), node, node.FillPaints[0], testMask(1, 1, 255), 0, 0); !errors.Is(err, ErrGoRenderUnsupported) {
		t.Fatalf("expected unsupported error, got %v", err)
	}
}
