package modao

import (
	"context"
	"encoding/binary"
	"image"
	"math"
	"testing"
)

func rasterKiwiPath(ctx context.Context, blob []byte, winding string, scale float64) (*image.Alpha, float64, float64, error) {
	return rasterPathAt(ctx, blob, winding, scale, pathPoint{})
}

func TestCoverageClipsAndAccumulatesFractionalEdges(t *testing.T) {
	var row [5]float64
	addCoverage(row[:], -2, 3.25, .5)
	addCoverage(row[:], 1.75, 7, .5)
	addCoverage(row[:], 4.25, 4.5, .5)
	addCoverage(row[:], 5, 8, 1)
	if row != [5]float64{.5, .625, 1, .625, .625} {
		t.Fatalf("扫描行裁剪或边缘覆盖错误 %v", row)
	}
}

func TestRoundedFrameKeepsFractionalEdgeOnFlatRows(t *testing.T) {
	node := &KiwiNode{Type: "FRAME", Size: &KiwiVec2{X: 20.25, Y: 16}, CornerRadius: 3.5}
	mask, err := shapeMask(t.Context(), node, 1)
	if err != nil {
		t.Fatal(err)
	}
	if mask.AlphaAt(20, 8).A != 64 || mask.AlphaAt(19, 8).A != 255 || mask.AlphaAt(20, 0).A != 0 {
		t.Fatal("圆角画框的边缘被错误填满")
	}
}

func TestPathSpanPreservesFractionalOrigin(t *testing.T) {
	for _, scale := range []float64{1, 3} {
		if got := math.Ceil(pathSpan(31884.999894, 0, 14.00021267, scale)); got != 14*scale {
			t.Fatalf("整数对齐图层多出透明列 %v", got)
		}
		if got := math.Ceil(pathSpan(-427.807127, 0, 3.0000004768, scale)); got != 3*scale+1 {
			t.Fatalf("分数位置图层丢失边界 %v", got)
		}
	}
}

func TestQuadraticUsesCurveExtremum(t *testing.T) {
	blob := encodePath(byte(1), float32(0), float32(0), byte(3), float32(2), float32(8), float32(4), float32(0), byte(0))
	mask, _, _, err := rasterKiwiPath(context.Background(), blob, "ODD", 1)
	if err != nil {
		t.Fatal(err)
	}
	assertMaskSize(t, mask.Rect.Dx(), mask.Rect.Dy(), 4, 4)
}

func encodePath(commands ...any) []byte {
	var data []byte
	for _, command := range commands {
		switch value := command.(type) {
		case byte:
			data = append(data, value)
		case float32:
			data = binary.LittleEndian.AppendUint32(data, math.Float32bits(value))
		}
	}
	return data
}

func assertMaskSize(t *testing.T, maskAlpha int, maskHeight int, wantWidth, wantHeight int) {
	t.Helper()
	if maskAlpha != wantWidth || maskHeight != wantHeight {
		t.Fatalf("尺寸 = %dx%d，期望 %dx%d", maskAlpha, maskHeight, wantWidth, wantHeight)
	}
}

func TestRasterKiwiPathSquare(t *testing.T) {
	blob := encodePath(byte(1), float32(0), float32(0), byte(2), float32(2), float32(0), byte(2), float32(2), float32(2), byte(2), float32(0), float32(2), byte(0))
	mask, left, top, err := rasterKiwiPath(context.Background(), blob, "NONZERO", 2)
	if err != nil {
		t.Fatal(err)
	}
	assertMaskSize(t, mask.Bounds().Dx(), mask.Bounds().Dy(), 4, 4)
	if left != 0 || top != 0 {
		t.Fatalf("原点 = %v,%v", left, top)
	}
	for _, alpha := range mask.Pix {
		if alpha != 255 {
			t.Fatalf("alpha = %d", alpha)
		}
	}
}

func TestRasterKiwiPathEvenOddHole(t *testing.T) {
	blob := encodePath(
		byte(1), float32(0), float32(0), byte(2), float32(4), float32(0), byte(2), float32(4), float32(4), byte(2), float32(0), float32(4), byte(0),
		byte(1), float32(1), float32(1), byte(2), float32(3), float32(1), byte(2), float32(3), float32(3), byte(2), float32(1), float32(3), byte(0),
	)
	mask, _, _, err := rasterKiwiPath(context.Background(), blob, "ODD", 1)
	if err != nil {
		t.Fatal(err)
	}
	if got := mask.AlphaAt(2, 2).A; got != 0 {
		t.Fatalf("孔洞 alpha = %d", got)
	}
	if got := mask.AlphaAt(0, 0).A; got != 255 {
		t.Fatalf("外框 alpha = %d", got)
	}
}

func TestRasterKiwiPathNonZeroKeepsSameDirectionHole(t *testing.T) {
	blob := encodePath(
		byte(1), float32(0), float32(0), byte(2), float32(4), float32(0), byte(2), float32(4), float32(4), byte(2), float32(0), float32(4), byte(0),
		byte(1), float32(1), float32(1), byte(2), float32(3), float32(1), byte(2), float32(3), float32(3), byte(2), float32(1), float32(3), byte(0),
	)
	mask, _, _, err := rasterKiwiPath(context.Background(), blob, "NON_ZERO", 1)
	if err != nil {
		t.Fatal(err)
	}
	if got := mask.AlphaAt(2, 2).A; got != 255 {
		t.Fatalf("同向内框 alpha = %d", got)
	}
}

func TestRasterKiwiPathUsesFractionalTightBounds(t *testing.T) {
	blob := encodePath(byte(1), float32(0.2), float32(0.4), byte(2), float32(1.2001), float32(0.4), byte(2), float32(1.2001), float32(1.4), byte(2), float32(0.2), float32(1.4), byte(0))
	mask, left, top, err := rasterKiwiPath(context.Background(), blob, "", 3)
	if err != nil {
		t.Fatal(err)
	}
	assertMaskSize(t, mask.Bounds().Dx(), mask.Bounds().Dy(), 4, 3)
	if math.Abs(left-0.2) > 1e-6 || math.Abs(top-0.4) > 1e-6 {
		t.Fatalf("原点 = %v,%v", left, top)
	}
}

func TestRasterKiwiPathCurveBoundsAndCoverage(t *testing.T) {
	const kappa = float32(0.5522848)
	blob := encodePath(
		byte(1), float32(2), float32(0),
		byte(4), float32(2+2*kappa), float32(0), float32(4), float32(2-2*kappa), float32(4), float32(2),
		byte(4), float32(4), float32(2+2*kappa), float32(2+2*kappa), float32(4), float32(4), float32(4),
		byte(4), float32(2-2*kappa), float32(4), float32(0), float32(2+2*kappa), float32(0), float32(2),
		byte(4), float32(0), float32(2-2*kappa), float32(2-2*kappa), float32(0), float32(2), float32(0),
		byte(0),
	)
	mask, _, _, err := rasterKiwiPath(context.Background(), blob, "NONZERO", 2)
	if err != nil {
		t.Fatal(err)
	}
	assertMaskSize(t, mask.Bounds().Dx(), mask.Bounds().Dy(), 8, 8)
	if got := mask.AlphaAt(4, 4).A; got != 255 {
		t.Fatalf("圆心 alpha = %d", got)
	}
	if got := mask.AlphaAt(0, 0).A; got != 0 {
		t.Fatalf("圆角 alpha = %d", got)
	}
}

func TestRasterKiwiPathRejectsInvalidInput(t *testing.T) {
	valid := encodePath(byte(1), float32(0), float32(0), byte(2), float32(1), float32(0), byte(2), float32(1), float32(1), byte(0))
	cases := []struct {
		name   string
		blob   []byte
		scale  float64
		rule   string
		cancel bool
	}{
		{name: "empty", scale: 1},
		{name: "truncated", blob: valid[:len(valid)-4], scale: 1},
		{name: "unknown opcode", blob: []byte{9}, scale: 1},
		{name: "bad scale", blob: valid, scale: 0},
		{name: "nan scale", blob: valid, scale: math.NaN()},
		{name: "bad rule", blob: valid, scale: 1, rule: "weird"},
		{name: "too large", blob: valid, scale: 100_000},
		{name: "canceled", blob: valid, scale: 1, cancel: true},
	}
	for _, testCase := range cases {
		t.Run(testCase.name, func(t *testing.T) {
			ctx := context.Background()
			if testCase.cancel {
				canceled, cancel := context.WithCancel(ctx)
				cancel()
				ctx = canceled
			}
			if _, _, _, err := rasterKiwiPath(ctx, testCase.blob, testCase.rule, testCase.scale); err == nil {
				t.Fatal("期望错误")
			}
		})
	}
}
