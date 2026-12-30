package modao

import (
	"context"
	"errors"
	"image"
	"testing"
)

func testMask(width, height int, alpha uint8) *image.Alpha {
	mask := image.NewAlpha(image.Rect(0, 0, width, height))
	for index := range mask.Pix {
		mask.Pix[index] = alpha
	}
	return mask
}

func TestPaintKiwiMaskSolidAndLayerOpacity(t *testing.T) {
	mask := testMask(2, 2, 255)
	node := &KiwiNode{
		HasOpacity: true,
		Opacity:    0.5,
		FillPaints: []KiwiPaint{{
			Type:       "SOLID",
			HasOpacity: true,
			Opacity:    1,
			Color:      &KiwiColor{R: 1, G: 0, B: 0, A: 1},
		}},
	}
	result, err := paintKiwiMask(context.Background(), node, mask, 0, 0, 1)
	if err != nil {
		t.Fatal(err)
	}
	pixel := result.NRGBAAt(0, 0)
	if pixel.R != 255 || pixel.G != 0 || pixel.B != 0 || pixel.A != 128 {
		t.Fatalf("纯色像素错误 %#v", pixel)
	}
}

func TestPaintKiwiMaskLinearGradientAndMask(t *testing.T) {
	mask := testMask(4, 1, 255)
	mask.Pix[2] = 128
	node := &KiwiNode{
		Size: &KiwiVec2{X: 4, Y: 1},
		FillPaints: []KiwiPaint{{
			Type:  "GRADIENT_LINEAR",
			Color: &KiwiColor{},
			Transform: &KiwiMatrix{
				M00: 1,
				M11: 1,
			},
			Stops: []KiwiColorStop{
				{Position: 0, Color: KiwiColor{R: 1, A: 1}},
				{Position: 1, Color: KiwiColor{B: 1, A: 1}},
			},
		}},
	}
	result, err := paintKiwiMask(context.Background(), node, mask, 0, 0, 1)
	if err != nil {
		t.Fatal(err)
	}
	start := result.NRGBAAt(0, 0)
	end := result.NRGBAAt(3, 0)
	if start.R <= start.B || end.B <= end.R {
		t.Fatalf("渐变方向错误，起点 %#v，终点 %#v", start, end)
	}
	if result.NRGBAAt(2, 0).A != 128 {
		t.Fatalf("蒙版透明度错误 %#v", result.NRGBAAt(2, 0))
	}
}

func TestGradientOnFlatStroke(t *testing.T) {
	paint := KiwiPaint{Type: "GRADIENT_LINEAR", Stops: []KiwiColorStop{
		{Position: 0, Color: KiwiColor{R: 1, A: 1}},
		{Position: 1, Color: KiwiColor{B: 1, A: 1}},
	}}
	for _, kind := range []string{"LINE", "VECTOR"} {
		node := &KiwiNode{Type: kind, Size: &KiwiVec2{X: 162}, StrokeWeight: 2}
		source, err := makeFillSource(paint, node)
		if err != nil {
			t.Fatal(err)
		}
		matrix := source.ramp.matrix
		if matrix.M00 != 1.0/162 || matrix.M11 != .5 || matrix.M12 != .5 || node.Size.Y != 0 {
			t.Fatalf("%s 水平描边坐标错误：%+v", kind, matrix)
		}
		node.Size = &KiwiVec2{Y: 32}
		source, err = makeFillSource(paint, node)
		if err != nil {
			t.Fatal(err)
		}
		matrix = source.ramp.matrix
		if matrix.M11 != 1.0/32 || matrix.M00 != .5 || matrix.M02 != .5 {
			t.Fatalf("%s 垂直描边坐标错误：%+v", kind, matrix)
		}
	}
	for _, node := range []*KiwiNode{{Type: "VECTOR", Size: &KiwiVec2{}}, {Type: "FRAME", Size: &KiwiVec2{X: 10}}} {
		if _, err := makeFillSource(paint, node); err == nil {
			t.Fatalf("误接受无效尺寸：%s", node.Type)
		}
	}
}

func TestPaintKiwiMaskSourceOver(t *testing.T) {
	mask := testMask(1, 1, 255)
	node := &KiwiNode{
		FillPaints: []KiwiPaint{
			{Type: "SOLID", Color: &KiwiColor{R: 1, A: 1}},
			{
				Type:       "SOLID",
				HasOpacity: true,
				Opacity:    0.5,
				Color:      &KiwiColor{B: 1, A: 1},
			},
		},
	}
	result, err := paintKiwiMask(context.Background(), node, mask, 0, 0, 1)
	if err != nil {
		t.Fatal(err)
	}
	pixel := result.NRGBAAt(0, 0)
	if pixel.R != 128 || pixel.B < 127 || pixel.B > 128 || pixel.A != 255 {
		t.Fatalf("叠加结果错误 %#v", pixel)
	}
}

func TestLinearGradientKeepsPerPixelDither(t *testing.T) {
	mask := testMask(12, 8, 255)
	canvas := image.Rect(-508, -510, 940, 942)
	for _, matrix := range []KiwiMatrix{{M00: 1, M11: 1}, {M01: 1, M10: -1}, {M00: .5, M01: .5, M11: 1}} {
		paint := KiwiPaint{Type: "GRADIENT_LINEAR", Transform: &matrix, Stops: []KiwiColorStop{
			{Position: 0, Color: KiwiColor{R: 230, G: 201, B: 255, A: 255}},
			{Position: 1, Color: KiwiColor{R: 255, G: 255, B: 255, A: 255}},
		}}
		node := &KiwiNode{Size: &KiwiVec2{X: 12, Y: 8}, FillPaints: []KiwiPaint{paint}}
		got, err := paintLinearGradient(t.Context(), node, mask, 0, 0, 1, renderWindow{canvas: canvas})
		if err != nil {
			t.Fatal(err)
		}
		source, err := makeFillSource(paint, node)
		if err != nil {
			t.Fatal(err)
		}
		for y := range 8 {
			for x := range 12 {
				noise := gradientNoise(gradientCoordinate(508+x, canvas.Dx()), gradientCoordinate(510+y, canvas.Dy()))
				want := source.gradientAt(float64(x)+.5, float64(y)+.5).pixel(noise, 1)
				i := got.PixOffset(x, y)
				if [4]byte(got.Pix[i:i+4]) != want {
					t.Fatalf("渐变位置 (%d,%d) 错误，矩阵 %v", x, y, matrix)
				}
			}
		}
	}
}

func TestPaintKiwiRadialGradient(t *testing.T) {
	node := &KiwiNode{Size: &KiwiVec2{X: 5, Y: 3}, FillPaints: []KiwiPaint{{
		Type: "GRADIENT_RADIAL", Stops: []KiwiColorStop{{Color: KiwiColor{R: 255, A: 255}}, {Position: 1, Color: KiwiColor{B: 255, A: 255}}},
	}}}
	result, err := paintKiwiMask(t.Context(), node, testMask(5, 3, 255), 0, 0, 1)
	if err != nil {
		t.Fatal(err)
	}
	if result.NRGBAAt(2, 1).R != 255 || result.NRGBAAt(0, 0).B != 255 {
		t.Fatal("径向渐变中心或边缘颜色错误")
	}
}

func TestPaintKiwiMaskAppliesLayerOpacityAfterFills(t *testing.T) {
	mask := testMask(1, 1, 255)
	node := &KiwiNode{
		HasOpacity: true,
		Opacity:    0.5,
		FillPaints: []KiwiPaint{
			{Type: "SOLID", Color: &KiwiColor{R: 1, A: 1}},
			{Type: "SOLID", Color: &KiwiColor{B: 1, A: 1}},
		},
	}
	result, err := paintKiwiMask(context.Background(), node, mask, 0, 0, 1)
	if err != nil {
		t.Fatal(err)
	}
	if pixel := result.NRGBAAt(0, 0); pixel.A != 128 {
		t.Fatalf("图层透明度应在填充合成后应用 %#v", pixel)
	}
}

func TestPaintKiwiMaskRejectsUnsupportedFill(t *testing.T) {
	mask := testMask(1, 1, 255)
	node := &KiwiNode{FillPaints: []KiwiPaint{{Type: "IMAGE"}}}
	if _, err := paintKiwiMask(context.Background(), node, mask, 0, 0, 1); !errors.Is(err, ErrGoRenderUnsupported) {
		t.Fatalf("未拒绝不支持的填充 %v", err)
	}
}

func TestPaintKiwiMaskRejectsInvalidMask(t *testing.T) {
	node := &KiwiNode{FillPaints: []KiwiPaint{{Type: "SOLID", Color: &KiwiColor{R: 1, A: 1}}}}
	if _, err := paintKiwiMask(context.Background(), node, image.NewAlpha(image.Rect(1, 0, 2, 1)), 0, 0, 1); err == nil {
		t.Fatal("应拒绝非零原点蒙版")
	}
}
