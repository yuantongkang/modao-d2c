package modao

import (
	"context"
	"encoding/binary"
	"image"
	"math"
	"testing"
)

func TestKiwiSchemaResolvesArcData(t *testing.T) {
	schema, err := DefaultKiwiSchema()
	if err != nil {
		t.Fatal(err)
	}
	if schema.tArcData == nil {
		t.Fatal("DefaultKiwiSchema 未解析到 ArcData 类型定义")
	}
	seen := map[string]bool{}
	for _, f := range schema.tArcData.Fields {
		seen[f.Name] = true
	}
	for _, want := range []string{"startingAngle", "endingAngle", "innerRadius"} {
		if !seen[want] {
			t.Fatalf("ArcData 缺少字段 %s，已有字段：%v", want, seen)
		}
	}
}

func TestEllipseArcDataRingAndPie(t *testing.T) {
	ctx := context.Background()
	ring := &KiwiNode{
		GUID: KiwiGUID{SessionID: 1, LocalID: 1},
		Type: "ELLIPSE",
		Size: &KiwiVec2{X: 40, Y: 40},
		ArcData: &KiwiArcData{
			StartingAngle: 0,
			EndingAngle:   2 * math.Pi,
			InnerRadius:   0.5,
		},
		FillPaints: []KiwiPaint{{Type: "SOLID", Color: &KiwiColor{R: 1, G: 0, B: 0, A: 1}}},
	}
	mask, err := shapeMask(ctx, ring, 1)
	if err != nil {
		t.Fatal(err)
	}
	if got := mask.AlphaAt(20, 20).A; got != 0 {
		t.Fatalf("圆环中心应透明，实际 alpha=%d", got)
	}
	if got := mask.AlphaAt(35, 20).A; got != 255 {
		t.Fatalf("圆环实体区应不透明，实际 alpha=%d", got)
	}
	if got := mask.AlphaAt(1, 1).A; got != 0 {
		t.Fatalf("圆环外角应透明，实际 alpha=%d", got)
	}

	pie := &KiwiNode{
		GUID: KiwiGUID{SessionID: 1, LocalID: 2},
		Type: "ELLIPSE",
		Size: &KiwiVec2{X: 40, Y: 40},
		ArcData: &KiwiArcData{
			StartingAngle: 0,
			EndingAngle:   math.Pi / 2,
			InnerRadius:   0,
		},
	}
	pieMask, err := shapeMask(ctx, pie, 1)
	if err != nil {
		t.Fatal(err)
	}
	if got := pieMask.AlphaAt(28, 28).A; got != 255 {
		t.Fatalf("0..π/2 扇形右下象限应不透明，实际 alpha=%d", got)
	}
	if got := pieMask.AlphaAt(12, 12).A; got != 0 {
		t.Fatalf("0..π/2 扇形左上象限应透明，实际 alpha=%d", got)
	}
}

func TestAngularAndDiamondGradients(t *testing.T) {
	ctx := context.Background()
	mask := testMask(20, 20, 255)
	stops := []KiwiColorStop{
		{Position: 0, Color: KiwiColor{R: 1, G: 0, B: 0, A: 1}},
		{Position: 1, Color: KiwiColor{R: 0, G: 0, B: 1, A: 1}},
	}
	angular := &KiwiNode{
		Type:       "RECTANGLE",
		Size:       &KiwiVec2{X: 20, Y: 20},
		FillPaints: []KiwiPaint{{Type: "GRADIENT_ANGULAR", Stops: stops}},
	}
	img, err := paintKiwiMask(ctx, angular, mask, 0, 0, 1)
	if err != nil {
		t.Fatal(err)
	}
	// (+X, slightly +Y) is near angle 0 -> red; (+X, slightly -Y) is near 2π -> blue.
	pStart := img.NRGBAAt(18, 11)
	pEnd := img.NRGBAAt(18, 8)
	if pStart.R <= pStart.B {
		t.Fatalf("角度渐变起始处应偏红，得到 %#v", pStart)
	}
	if pEnd.B <= pEnd.R {
		t.Fatalf("角度渐变末尾处应偏蓝，得到 %#v", pEnd)
	}

	diamond := &KiwiNode{
		Type:       "RECTANGLE",
		Size:       &KiwiVec2{X: 20, Y: 20},
		FillPaints: []KiwiPaint{{Type: "GRADIENT_DIAMOND", Stops: stops}},
	}
	dImg, err := paintKiwiMask(ctx, diamond, mask, 0, 0, 1)
	if err != nil {
		t.Fatal(err)
	}
	center := dImg.NRGBAAt(10, 10)
	corner := dImg.NRGBAAt(0, 0)
	if center.R <= 200 || corner.B <= 200 {
		t.Fatalf("菱形渐变中心应偏红、外角应偏蓝，center=%#v corner=%#v", center, corner)
	}
}

func TestAnalyticStrokeAlignmentInsideCenterOutside(t *testing.T) {
	ctx := context.Background()
	makeScene := func(align string) (*image.NRGBA, float64, float64) {
		node := &KiwiNode{
			GUID:            KiwiGUID{SessionID: 1, LocalID: 10},
			Type:            "RECTANGLE",
			Size:            &KiwiVec2{X: 20, Y: 20},
			FillPaints:      []KiwiPaint{{Type: "SOLID", Color: &KiwiColor{R: 0, G: 1, B: 0, A: 1}}},
			StrokePaints:    []KiwiPaint{{Type: "SOLID", Color: &KiwiColor{R: 1, G: 0, B: 0, A: 1}}},
			StrokeWeight:    4,
			HasStrokeWeight: true,
			StrokeAlign:     align,
		}
		doc := &KiwiDoc{ByID: map[string]*KiwiNode{node.ID(): node}, Children: map[string][]*KiwiNode{}}
		scene := &kiwiScene{doc: doc, scale: 1, remaining: 4 << 20}
		scene.ensureSharedCounters()
		img, left, top, err := scene.render(ctx, node, 0, nil)
		if err != nil {
			t.Fatalf("align=%s 渲染失败：%v", align, err)
		}
		return img, left, top
	}

	inImg, inL, inT := makeScene("INSIDE")
	if inImg.Rect.Dx() != 20 || inImg.Rect.Dy() != 20 || inL != 0 || inT != 0 {
		t.Fatalf("INSIDE 尺寸/原点不对：rect=%v left=%v top=%v", inImg.Rect, inL, inT)
	}
	if p := inImg.NRGBAAt(1, 1); p.R != 255 || p.G != 0 {
		t.Fatalf("INSIDE 边缘应为红色描边，得到 %#v", p)
	}
	if p := inImg.NRGBAAt(10, 10); p.G != 255 || p.R != 0 {
		t.Fatalf("INSIDE 中心应为绿色填充，得到 %#v", p)
	}

	cImg, cL, cT := makeScene("CENTER")
	if cImg.Rect.Dx() != 24 || cImg.Rect.Dy() != 24 || cL != -2 || cT != -2 {
		t.Fatalf("CENTER 尺寸/原点不对：rect=%v left=%v top=%v", cImg.Rect, cL, cT)
	}
	if p := cImg.NRGBAAt(0, 12); p.R != 255 {
		t.Fatalf("CENTER 外扩像素应为红色描边，得到 %#v", p)
	}
	if p := cImg.NRGBAAt(12, 12); p.G != 255 {
		t.Fatalf("CENTER 中心应为绿色填充，得到 %#v", p)
	}

	outImg, outL, outT := makeScene("OUTSIDE")
	if outImg.Rect.Dx() != 28 || outImg.Rect.Dy() != 28 || outL != -4 || outT != -4 {
		t.Fatalf("OUTSIDE 尺寸/原点不对：rect=%v left=%v top=%v", outImg.Rect, outL, outT)
	}
	if p := outImg.NRGBAAt(0, 14); p.R != 255 {
		t.Fatalf("OUTSIDE 外扩边缘应为红色描边，得到 %#v", p)
	}
	if p := outImg.NRGBAAt(5, 5); p.G != 255 || p.R != 0 {
		t.Fatalf("OUTSIDE 原始图形内角应保留绿色填充，得到 %#v", p)
	}
}

func encodeRectPathBlob(x0, y0, x1, y1 float32) []byte {
	var out []byte
	addPt := func(op byte, x, y float32) {
		out = append(out, op)
		out = binary.LittleEndian.AppendUint32(out, math.Float32bits(x))
		out = binary.LittleEndian.AppendUint32(out, math.Float32bits(y))
	}
	addPt(1, x0, y0)
	addPt(2, x1, y0)
	addPt(2, x1, y1)
	addPt(2, x0, y1)
	out = append(out, 0)
	return out
}

func TestMultiPathFillGeometry(t *testing.T) {
	ctx := context.Background()
	node := &KiwiNode{
		GUID: KiwiGUID{SessionID: 1, LocalID: 20},
		Type: "VECTOR",
		Size: &KiwiVec2{X: 30, Y: 10},
		FillGeometry: []KiwiPathRef{
			{BlobIndex: 0, WindingRule: "NONZERO"},
			{BlobIndex: 1, WindingRule: "NONZERO"},
		},
		FillPaints: []KiwiPaint{{Type: "SOLID", Color: &KiwiColor{R: 0, G: 0, B: 1, A: 1}}},
	}
	doc := &KiwiDoc{
		Blobs: [][]byte{
			encodeRectPathBlob(0, 0, 10, 10),
			encodeRectPathBlob(20, 0, 30, 10),
		},
		ByID:     map[string]*KiwiNode{node.ID(): node},
		Children: map[string][]*KiwiNode{},
	}
	scene := &kiwiScene{doc: doc, scale: 1, remaining: 4 << 20}
	scene.ensureSharedCounters()
	img, _, _, err := scene.render(ctx, node, 0, nil)
	if err != nil {
		t.Fatal(err)
	}
	if img.Rect.Dx() != 30 || img.Rect.Dy() != 10 {
		t.Fatalf("组合路径尺寸错误：%v", img.Rect)
	}
	if img.NRGBAAt(5, 5).B != 255 || img.NRGBAAt(25, 5).B != 255 {
		t.Fatalf("两个子路径都应被填充")
	}
	if img.NRGBAAt(15, 5).A != 0 {
		t.Fatalf("两条路径之间空隙应透明，实际 alpha=%d", img.NRGBAAt(15, 5).A)
	}
}

func TestInstanceInheritsMasterStrokeAndEffects(t *testing.T) {
	ctx := context.Background()
	master := &KiwiNode{
		GUID:            KiwiGUID{SessionID: 1, LocalID: 30},
		Type:            "SYMBOL",
		Size:            &KiwiVec2{X: 20, Y: 20},
		FillPaints:      []KiwiPaint{{Type: "SOLID", Color: &KiwiColor{R: 1, G: 1, B: 1, A: 1}}},
		StrokePaints:    []KiwiPaint{{Type: "SOLID", Color: &KiwiColor{R: 1, G: 0, B: 0, A: 1}}},
		StrokeWeight:    2,
		HasStrokeWeight: true,
		StrokeAlign:     "INSIDE",
		Effects: []KiwiEffect{{
			Type:       effectDropShadow,
			Visible:    true,
			HasVisible: true,
			Radius:     3,
			Offset:     &KiwiVec2{X: 0, Y: 4},
			Color:      &KiwiColor{R: 0, G: 0, B: 0, A: 0.5},
		}},
	}
	inst := &KiwiNode{
		GUID:       KiwiGUID{SessionID: 1, LocalID: 31},
		Type:       "INSTANCE",
		Size:       &KiwiVec2{X: 20, Y: 20},
		SymbolData: &KiwiSymbolData{SymbolID: master.GUID},
	}
	doc := &KiwiDoc{
		ByID:     map[string]*KiwiNode{master.ID(): master, inst.ID(): inst},
		Children: map[string][]*KiwiNode{},
	}
	scene := &kiwiScene{doc: doc, scale: 1, remaining: 4 << 20}
	scene.ensureSharedCounters()
	img, _, top, err := scene.render(ctx, inst, 0, nil)
	if err != nil {
		t.Fatal(err)
	}
	// Drop shadow expands canvas beyond 20x20.
	if img.Rect.Dy() <= 20 {
		t.Fatalf("INSTANCE 应继承母版投影效果并外扩画布，实际 rect=%v top=%v", img.Rect, top)
	}
	// Border pixel inside instance box (offset by -left, -top).
	bx := int(math.Round(-top))
	_ = bx
	if p := img.NRGBAAt(img.Rect.Dx()/2, int(math.Round(-top))); p.R < 200 || p.G > 50 {
		t.Fatalf("INSTANCE 顶边应继承母版红色描边，得到 %#v", p)
	}
}

func TestBlendModesLayerAndMultiFill(t *testing.T) {
	ctx := context.Background()
	mask := testMask(4, 4, 255)
	node := &KiwiNode{
		Type: "RECTANGLE",
		Size: &KiwiVec2{X: 4, Y: 4},
		FillPaints: []KiwiPaint{
			{Type: "SOLID", Color: &KiwiColor{R: 1, G: 0.5, B: 0, A: 1}},
			{Type: "SOLID", BlendMode: "MULTIPLY", Color: &KiwiColor{R: 0.5, G: 1, B: 1, A: 1}},
		},
	}
	img, err := paintKiwiMask(ctx, node, mask, 0, 0, 1)
	if err != nil {
		t.Fatal(err)
	}
	p := img.NRGBAAt(1, 1)
	if p.R < 126 || p.R > 129 || p.G < 126 || p.G > 129 || p.B != 0 || p.A != 255 {
		t.Fatalf("MULTIPLY 多层填充结果不符，期望 (~128,~128,0,255)，得到 %#v", p)
	}

	// Layer-level SCREEN blend mode over dark backdrop.
	bg := &KiwiNode{
		GUID:       KiwiGUID{SessionID: 1, LocalID: 40},
		Type:       "FRAME",
		Size:       &KiwiVec2{X: 10, Y: 10},
		FillPaints: []KiwiPaint{{Type: "SOLID", Color: &KiwiColor{R: 0.5, G: 0, B: 0, A: 1}}},
	}
	fg := &KiwiNode{
		GUID:       KiwiGUID{SessionID: 1, LocalID: 41},
		Type:       "RECTANGLE",
		Size:       &KiwiVec2{X: 10, Y: 10},
		BlendMode:  "SCREEN",
		FillPaints: []KiwiPaint{{Type: "SOLID", Color: &KiwiColor{R: 0.5, G: 0.5, B: 0, A: 1}}},
	}
	doc := &KiwiDoc{
		ByID:     map[string]*KiwiNode{bg.ID(): bg, fg.ID(): fg},
		Children: map[string][]*KiwiNode{bg.ID(): {fg}},
	}
	scene := &kiwiScene{doc: doc, scale: 1, remaining: 4 << 20}
	scene.ensureSharedCounters()
	out, _, _, err := scene.render(ctx, bg, 0, nil)
	if err != nil {
		t.Fatal(err)
	}
	sp := out.NRGBAAt(5, 5)
	// SCREEN(0.5, 0.5) = 0.75 -> ~191; SCREEN(0, 0.5) = 0.5 -> ~128.
	if sp.R < 189 || sp.R > 193 || sp.G < 126 || sp.G > 130 || sp.B != 0 || sp.A != 255 {
		t.Fatalf("SCREEN 图层混合结果不符，期望 (~191,~128,0,255)，得到 %#v", sp)
	}
}
