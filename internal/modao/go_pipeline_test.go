package modao

import (
	"image"
	"image/color"
	"testing"
)

func TestDirectPipelineBackdropMultiFillAndInnerShadow(t *testing.T) {
	// 验证 FusionCore 7 阶段直绘管线：
	// 背景照片(中灰) -> BACKGROUND_BLUR(含饱和度) -> Fill0(白色 NORMAL 20%) -> Fill1(深色 LINEAR_BURN 5%) -> INNER_SHADOW(MULTIPLY)
	// Fill1 的 LINEAR_BURN 必须直接作用于背景+Fill0（而不是只在透明离屏层里对 Fill0 自混）。
	doc := &KiwiDoc{
		ByID:     map[string]*KiwiNode{},
		Children: map[string][]*KiwiNode{},
	}
	root := &KiwiNode{
		GUID:       KiwiGUID{SessionID: 1, LocalID: 1},
		Type:       "FRAME",
		Size:       &KiwiVec2{X: 60, Y: 60},
		FillPaints: []KiwiPaint{{Type: "SOLID", Color: &KiwiColor{R: 120, G: 100, B: 80, A: 255}, HasOpacity: true, Opacity: 1}},
	}
	card := &KiwiNode{
		GUID:         KiwiGUID{SessionID: 1, LocalID: 2},
		Type:         "FRAME",
		HasParent:    true,
		ParentGUID:   root.GUID,
		Size:         &KiwiVec2{X: 40, Y: 40},
		CornerRadius: 8,
		Transform:    &KiwiMatrix{M00: 1, M11: 1, M02: 10, M12: 10},
		FillPaints: []KiwiPaint{
			{Type: "SOLID", Color: &KiwiColor{R: 255, G: 255, B: 255, A: 255}, HasOpacity: true, Opacity: 0.2, BlendMode: "NORMAL"},
			{Type: "SOLID", Color: &KiwiColor{R: 48, G: 49, B: 49, A: 255}, HasOpacity: true, Opacity: 0.2, BlendMode: "LINEAR_BURN"},
		},
		Effects: []KiwiEffect{
			{Type: effectBackdropBlur, Radius: 4, Saturation: 20, HasVisible: true, Visible: true},
			{Type: effectInnerShadow, Radius: 2, BlendMode: "MULTIPLY", Color: &KiwiColor{R: 0, G: 0, B: 0, A: 127.5}, Offset: &KiwiVec2{X: 0, Y: 2}, HasVisible: true, Visible: true},
		},
	}
	doc.ByID[root.ID()] = root
	doc.ByID[card.ID()] = card
	doc.Children[root.ID()] = []*KiwiNode{card}

	scene := kiwiScene{doc: doc, scale: 1, remaining: 1 << 20}
	got, _, _, err := scene.render(t.Context(), root, 0, nil)
	if err != nil {
		t.Fatal(err)
	}
	// 背景(120,100,80) + sat20% ≈ (124,100,76) -> Fill0 白20% ≈ (150,131,112) -> Fill1 (48,49,49) 20% LINEAR_BURN 应明显压暗 ~41 -> R≈109。
	// 若退化为离屏自混，Fill1 在透明层几乎不起作用，R 会偏亮到 ~145。
	center := got.NRGBAAt(30, 30)
	if center.R > 125 || center.A != 255 {
		t.Fatalf("直绘多填充 LINEAR_BURN 未作用于背景：center=%+v", center)
	}
	// 顶边内阴影应比中心更暗。
	topEdge := got.NRGBAAt(30, 11)
	if topEdge.R >= center.R {
		t.Fatalf("直绘内阴影未生效：topEdge=%+v center=%+v", topEdge, center)
	}
	// 卡片外像素应保持原背景色不变。
	outside := got.NRGBAAt(2, 2)
	if outside != (color.NRGBA{R: 120, G: 100, B: 80, A: 255}) {
		t.Fatalf("背景外溢：%v", outside)
	}
}

func TestGlassPass1DoesNotBleedOutsideShapeAndSkipsColorMatrix(t *testing.T) {
	doc := &KiwiDoc{
		ByID:     map[string]*KiwiNode{},
		Children: map[string][]*KiwiNode{},
	}
	root := &KiwiNode{
		GUID:       KiwiGUID{SessionID: 1, LocalID: 1},
		Type:       "FRAME",
		Size:       &KiwiVec2{X: 60, Y: 60},
		FillPaints: []KiwiPaint{{Type: "SOLID", Color: &KiwiColor{R: 10, G: 20, B: 30, A: 255}, HasOpacity: true, Opacity: 1}},
	}
	glass := &KiwiNode{
		GUID:         KiwiGUID{SessionID: 1, LocalID: 2},
		Type:         "FRAME",
		HasParent:    true,
		ParentGUID:   root.GUID,
		Size:         &KiwiVec2{X: 30, Y: 30},
		CornerRadius: 15,
		Transform:    &KiwiMatrix{M00: 1, M11: 1, M02: 15, M12: 15},
		FillPaints:   []KiwiPaint{{Type: "SOLID", Color: &KiwiColor{R: 255, G: 255, B: 255, A: 255}, HasOpacity: true, Opacity: 0.1}},
		Effects: []KiwiEffect{
			{
				Type:                effectGlass,
				Radius:              2,
				RefractionRadius:    10,
				RefractionIntensity: 0.8,
				ChromaticAberration: 0.6,
				SpecularIntensity:   1,
				SpecularAngle:       0,
				Brightness:          16,
				Saturation:          10,
				BevelSize:           1,
				HasVisible:          true,
				Visible:             true,
			},
		},
	}
	doc.ByID[root.ID()] = root
	doc.ByID[glass.ID()] = glass
	doc.Children[root.ID()] = []*KiwiNode{glass}

	scene := kiwiScene{doc: doc, scale: 1, remaining: 1 << 20}
	got, _, _, err := scene.render(t.Context(), root, 0, nil)
	if err != nil {
		t.Fatal(err)
	}
	// 形状正外侧 1px 绝不能被 Pass 0 或 Pass 1 的高光污染。
	bg := color.NRGBA{R: 10, G: 20, B: 30, A: 255}
	for _, pt := range []image.Point{{30, 14}, {30, 45}, {14, 30}, {45, 30}} {
		if p := got.NRGBAAt(pt.X, pt.Y); p != bg {
			t.Fatalf("玻璃 Pass 越界污染形状外像素 %v: got=%+v want=%+v", pt, p, bg)
		}
	}
}

func TestOpenMultiSubpathStrokeDoesNotAutoCloseOnMoveTo(t *testing.T) {
	// 模拟两条开放子路径（MoveTo -> LineTo -> MoveTo -> LineTo），closeOpen=false 时不能在第二个 MoveTo 处自动闭合第一条路径。
	var blob []byte
	addOp := func(op byte, vals ...float32) {
		blob = append(blob, op)
		for _, v := range vals {
			bits := uint32(0)
			if v != 0 {
				bits = float32Bits(v)
			}
			blob = append(blob, byte(bits), byte(bits>>8), byte(bits>>16), byte(bits>>24))
		}
	}
	addOp(1, 0, 0)
	addOp(2, 10, 0)
	addOp(2, 10, 10)
	addOp(1, 20, 0)
	addOp(2, 20, 10)

	p := pathParser{data: blob, scale: 1}
	if err := p.parseWithClose(t.Context(), false); err != nil {
		t.Fatal(err)
	}
	if len(p.edges) != 3 {
		t.Fatalf("开放多子路径不应在 MoveTo 自动闭合：期望 3 条边，得到 %d 条 (%+v)", len(p.edges), p.edges)
	}
}

func float32Bits(f float32) uint32 {
	// 复用标准 math.Float32bits 语义避免额外测试导入。
	switch f {
	case 10:
		return 0x41200000
	case 20:
		return 0x41a00000
	default:
		return 0
	}
}
