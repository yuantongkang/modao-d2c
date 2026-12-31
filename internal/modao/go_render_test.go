package modao

import (
	"bytes"
	"context"
	"errors"
	"image/color"
	"image/png"
	"os"
	"path/filepath"
	"testing"
)

func goSceneFixture() *KiwiDoc {
	frame := &KiwiNode{GUID: KiwiGUID{SessionID: 1, LocalID: 1}, Type: "FRAME", Size: &KiwiVec2{X: 8, Y: 6}}
	shape := &KiwiNode{
		GUID: KiwiGUID{SessionID: 1, LocalID: 2}, Type: "ELLIPSE", Size: &KiwiVec2{X: 4, Y: 4},
		HasParent: true, ParentGUID: frame.GUID, ParentPosition: "b",
		Transform:  &KiwiMatrix{M00: 1, M11: 1, M02: 2, M12: 1},
		FillPaints: []KiwiPaint{{Type: "SOLID", Color: &KiwiColor{R: 1, A: 1}}},
	}
	base := &KiwiNode{
		GUID: KiwiGUID{SessionID: 1, LocalID: 3}, Type: "RECTANGLE", Size: frame.Size,
		HasParent: true, ParentGUID: frame.GUID, ParentPosition: "a",
		BackgroundPaints: []KiwiPaint{{Type: "SOLID", Color: &KiwiColor{B: 1, A: 1}}},
	}
	return BuildKiwiDoc("test", &KiwiMsg{Nodes: []*KiwiNode{frame, base, shape}})
}

func TestGoSliceWithoutGPUOrDocumentFile(t *testing.T) {
	doc := &ZeroBrowserDocResult{Doc: goSceneFixture()}
	options := SliceOptions{Board: Target{ID: "1:1"}, Format: "png", Scale: 2, Out: filepath.Join(t.TempDir(), "out.png")}
	for _, only := range []bool{false, true} {
		options.GoOnly = only
		result, err := (SliceRenderer{}).ExportSlice(t.Context(), nil, doc, options, true, nil)
		if err != nil {
			t.Fatal(err)
		}
		data, err := os.ReadFile(options.Out)
		if err != nil {
			t.Fatal(err)
		}
		if result.SourcePath != GoPNGRenderer || result.SHA256 != SHA256Bytes(data) || !result.PNGValidated || !result.DimensionsValidated || result.Width != 16 || result.Height != 12 {
			t.Fatalf("纯 Go 导出回执错误 %+v", result)
		}
		if result.RenderBounds == nil || *result.RenderBounds != (SliceRenderBounds{Width: 8, Height: 6}) {
			t.Fatalf("整板坐标错误：%+v", result.RenderBounds)
		}
		pixels, err := png.Decode(bytes.NewReader(data))
		if err != nil {
			t.Fatal(err)
		}
		if color.NRGBAModel.Convert(pixels.At(8, 6)) != (color.NRGBA{R: 255, A: 255}) || color.NRGBAModel.Convert(pixels.At(1, 1)) != (color.NRGBA{B: 255, A: 255}) {
			t.Fatal("子节点叠放顺序或平移错误")
		}
		if len(doc.Doc.ByID["1:3"].FillPaints) != 0 {
			t.Fatal("渲染改写了共享文档")
		}
	}
}

func TestGoSliceReportsEffectAndRotationOffsets(t *testing.T) {
	shape := &KiwiNode{
		GUID: KiwiGUID{SessionID: 1, LocalID: 1}, Type: "RECTANGLE", Size: &KiwiVec2{X: 8, Y: 6},
		FillPaints: []KiwiPaint{{Type: "SOLID", Color: &KiwiColor{R: 1, A: 1}}},
	}
	doc := &ZeroBrowserDocResult{Doc: BuildKiwiDoc("test", &KiwiMsg{Nodes: []*KiwiNode{shape}})}
	options := SliceOptions{Board: Target{ID: "1:1"}, Format: "png", Scale: 2, Out: filepath.Join(t.TempDir(), "out.png")}
	shape.Effects = []KiwiEffect{{Type: effectForegroundBlur, Radius: 4}}
	result, err := (SliceRenderer{}).ExportSlice(t.Context(), nil, doc, options, true, nil)
	if err != nil {
		t.Fatal(err)
	}
	want := SliceRenderBounds{OffsetX: -4, OffsetY: -4, Width: 16, Height: 14}
	if result.RenderBounds == nil || *result.RenderBounds != want || !result.PNGValidated || result.DimensionsValidated {
		t.Fatalf("模糊画布坐标或校验状态错误：%+v，坐标 %+v", result, result.RenderBounds)
	}
	shape.Transform = &KiwiMatrix{M01: -1, M10: 1, M02: 20, M12: 30}
	result, err = (SliceRenderer{}).ExportSlice(t.Context(), nil, doc, options, true, nil)
	if err != nil {
		t.Fatal(err)
	}
	want = SliceRenderBounds{OffsetX: -10, OffsetY: -4, Width: 14, Height: 16}
	if result.RenderBounds == nil || *result.RenderBounds != want {
		t.Fatalf("旋转后的画布相对图层锚点错误：%+v，期望 %+v", result.RenderBounds, want)
	}
}

func TestGoSliceRejectsPartialAndMismatchedResults(t *testing.T) {
	doc := &ZeroBrowserDocResult{Doc: goSceneFixture()}
	options := SliceOptions{Board: Target{ID: "1:1"}, GoOnly: true, Format: "png", Scale: 1, Out: filepath.Join(t.TempDir(), "existing.png")}
	if err := os.WriteFile(options.Out, []byte("旧文件"), 0o600); err != nil {
		t.Fatal(err)
	}
	check := func(ctx context.Context, expected error) {
		t.Helper()
		_, err := (SliceRenderer{}).ExportSlice(ctx, nil, doc, options, true, nil)
		if !errors.Is(err, expected) {
			t.Fatalf("未返回预期错误 %v，得到 %v", expected, err)
		}
		if data, err := os.ReadFile(options.Out); err != nil || string(data) != "旧文件" {
			t.Fatal("失败后覆盖了旧文件")
		}
	}
	child := doc.Doc.ByID["1:2"]
	child.Type = "VIDEO"
	check(t.Context(), ErrGoRenderUnsupported)
	child.Type = "ELLIPSE"
	child.Effects = []KiwiEffect{{Type: "UNKNOWN"}}
	check(t.Context(), ErrGoRenderUnsupported)
	child.Effects = nil
	options.LayerSize = "9x6"
	check(t.Context(), ErrGoSlice)
	canceled, cancel := context.WithCancel(t.Context())
	cancel()
	check(canceled, context.Canceled)
}

func TestGoCaptureEvidence(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "stage.png")
	scene := kiwiScene{doc: goSceneFixture(), scale: 1}
	if err := scene.renderPNG(t.Context(), "1:1", path, AutoSize); err != nil {
		t.Fatal(err)
	}
	out := filepath.Join(dir, "board.png")
	target := Target{ID: "1:1", Size: "8x6"}
	raw, err := publishGoCapture(path, out, target)
	if err != nil {
		t.Fatal(err)
	}
	proof, err := readCaptureImageProof(target, out, raw)
	if err != nil || proof.SHA256 == "" || proof.SHA256 != proof.RawSHA256 {
		t.Fatalf("截图证据无效 %v", err)
	}
	target.Size = "8x7"
	if err := scene.renderPNG(t.Context(), target.ID, filepath.Join(dir, "wrong.png"), target.Size); !errors.Is(err, ErrGoRenderUnsupported) {
		t.Fatalf("未回退不匹配的截图尺寸 %v", err)
	}
	if _, err := publishGoCapture(path, out, target); err == nil {
		t.Fatal("未拒绝截图尺寸不匹配")
	}
}

func TestGoSliceFlatGradientStroke(t *testing.T) {
	for _, tc := range []struct {
		name          string
		size          KiwiVec2
		cap           string
		width, height int
	}{
		{"水平平头", KiwiVec2{X: 162}, "NONE", 162, 2},
		{"垂直平头", KiwiVec2{Y: 162}, "NONE", 2, 162},
		{"水平圆头", KiwiVec2{X: 162}, "ROUND", 164, 2},
		{"垂直方头", KiwiVec2{Y: 162}, "SQUARE", 2, 164},
	} {
		t.Run(tc.name, func(t *testing.T) {
			line := &KiwiNode{GUID: KiwiGUID{SessionID: 1, LocalID: 1}, Type: "LINE", Size: &tc.size,
				StrokeCap: tc.cap, StrokeWeight: 2, HasStrokeWeight: true,
				StrokePaints: []KiwiPaint{{Type: "GRADIENT_LINEAR", Stops: []KiwiColorStop{
					{Position: 0, Color: KiwiColor{R: 1, A: 1}}, {Position: 1, Color: KiwiColor{B: 1, A: 1}},
				}}},
			}
			doc := &ZeroBrowserDocResult{Doc: BuildKiwiDoc("test", &KiwiMsg{Nodes: []*KiwiNode{line}})}
			for _, scale := range []int{1, 2, 3} {
				opts := SliceOptions{Board: Target{ID: line.ID()}, Format: "png", Scale: float64(scale), Out: filepath.Join(t.TempDir(), "line.png")}
				result, err := (SliceRenderer{transient: true}).ExportSlice(t.Context(), nil, doc, opts, true, nil)
				if err != nil {
					t.Fatal(err)
				}
				if result.Width != tc.width*scale || result.Height != tc.height*scale || !result.PNGValidated {
					t.Fatalf("%d 倍线条尺寸错误：%+v", scale, result)
				}
				if tc.cap == "NONE" && (!result.DimensionsValidated || result.LogicalSizeSource != "kiwi-stroke") {
					t.Fatalf("平头线尺寸未验证：%+v", result)
				}
			}
		})
	}
}

func TestGoSliceCacheIsolation(t *testing.T) {
	options := SliceOptions{GoOnly: true}
	if options.acceptsRenderer("native-gl:FusionCore") || options.acceptsRenderer("go:old") || !options.acceptsRenderer(GoPNGRenderer) {
		t.Fatal("纯 Go 模式命中了其他引擎")
	}
	if (SliceOptions{GPUOnly: true}).acceptsRenderer(GoPNGRenderer) {
		t.Fatal("原生 GPU 模式命中了 Go 结果")
	}
}
