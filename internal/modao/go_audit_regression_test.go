package modao

import (
	"context"
	"errors"
	"image"
	"image/color"
	"math"
	"strings"
	"testing"
)

func TestDirectPipelineEmptyClipDoesNotEscape(t *testing.T) {
	// 外层裁剪区为 [0,0)-(20,20)；clippedCard 位于 (30,0) 20x20（完全在父裁剪区外），
	// 且带 BACKGROUND_BLUR 走 drawNodeDirect 整数平移直绘路径；
	// 其子节点反向偏移 (-25, 5) 落在父画布 (5, 5) 处。
	// 若空 subClip 被误当“无裁剪”下传，子节点会越界绘到 (5, 5)。
	doc := &KiwiDoc{
		ByID:     map[string]*KiwiNode{},
		Children: map[string][]*KiwiNode{},
	}
	root := &KiwiNode{
		GUID:       KiwiGUID{SessionID: 1, LocalID: 1},
		Type:       "FRAME",
		Size:       &KiwiVec2{X: 40, Y: 40},
		FillPaints: []KiwiPaint{{Type: "SOLID", Color: &KiwiColor{R: 10, G: 20, B: 30, A: 255}, HasOpacity: true, Opacity: 1}},
	}
	clipBox := &KiwiNode{
		GUID:       KiwiGUID{SessionID: 1, LocalID: 2},
		Type:       "FRAME",
		HasParent:  true,
		ParentGUID: root.GUID,
		Size:       &KiwiVec2{X: 20, Y: 20},
		Transform:  &KiwiMatrix{M00: 1, M11: 1, M02: 0, M12: 0},
	}
	offscreenCard := &KiwiNode{
		GUID:       KiwiGUID{SessionID: 1, LocalID: 3},
		Type:       "FRAME",
		HasParent:  true,
		ParentGUID: clipBox.GUID,
		Size:       &KiwiVec2{X: 20, Y: 20},
		Transform:  &KiwiMatrix{M00: 1, M11: 1, M02: 30, M12: 0},
		FillPaints: []KiwiPaint{{Type: "SOLID", Color: &KiwiColor{R: 255, G: 255, B: 255, A: 255}, HasOpacity: true, Opacity: 0.5, BlendMode: "MULTIPLY"}},
		Effects:    []KiwiEffect{{Type: effectBackdropBlur, Radius: 2, HasVisible: true, Visible: true}},
	}
	leakedChild := &KiwiNode{
		GUID:       KiwiGUID{SessionID: 1, LocalID: 4},
		Type:       "RECTANGLE",
		HasParent:  true,
		ParentGUID: offscreenCard.GUID,
		Size:       &KiwiVec2{X: 10, Y: 10},
		Transform:  &KiwiMatrix{M00: 1, M11: 1, M02: -25, M12: 5},
		FillPaints: []KiwiPaint{{Type: "SOLID", Color: &KiwiColor{R: 250, G: 10, B: 10, A: 255}, HasOpacity: true, Opacity: 1}},
	}
	for _, n := range []*KiwiNode{root, clipBox, offscreenCard, leakedChild} {
		doc.ByID[n.ID()] = n
	}
	doc.Children[root.ID()] = []*KiwiNode{clipBox}
	doc.Children[clipBox.ID()] = []*KiwiNode{offscreenCard}
	doc.Children[offscreenCard.ID()] = []*KiwiNode{leakedChild}

	scene := kiwiScene{doc: doc, scale: 1, remaining: 1 << 20}
	got, _, _, err := scene.render(t.Context(), root, 0, nil)
	if err != nil {
		t.Fatal(err)
	}
	want := color.NRGBA{R: 10, G: 20, B: 30, A: 255}
	if p := got.NRGBAAt(8, 8); p != want {
		t.Fatalf("被裁剪容器的子节点逃逸绘制到父画布：got=%+v want=%+v", p, want)
	}
}

func TestDirectSolidFrameEmptyClipDoesNotEscape(t *testing.T) {
	// 验证 canDirectSolidFrame 路径：当纯色裁剪 FRAME 与父裁剪区不相交时，子节点不能因为空 subClip 逃逸绘制。
	// 给 offscreenFrame 挂 1px 宽位于 (21,0) 且父 clip 为 [0,20)，利用 childClippedOut 的 2px 安全边让其进入 canDirectSolidFrame。
	doc := &KiwiDoc{
		ByID:     map[string]*KiwiNode{},
		Children: map[string][]*KiwiNode{},
	}
	root := &KiwiNode{
		GUID:       KiwiGUID{SessionID: 1, LocalID: 1},
		Type:       "FRAME",
		Size:       &KiwiVec2{X: 40, Y: 40},
		FillPaints: []KiwiPaint{{Type: "SOLID", Color: &KiwiColor{R: 15, G: 25, B: 35, A: 255}, HasOpacity: true, Opacity: 1}},
	}
	clipBox := &KiwiNode{
		GUID:       KiwiGUID{SessionID: 1, LocalID: 2},
		Type:       "FRAME",
		HasParent:  true,
		ParentGUID: root.GUID,
		Size:       &KiwiVec2{X: 20, Y: 20},
		Transform:  &KiwiMatrix{M00: 1, M11: 1, M02: 0, M12: 0},
	}
	// M02=21：aabb 左边界 21 - marginX(2) = 19 < 20，绕过 childClippedOut，但 nodeRect=[21,31) 与 clip=[0,20) 不相交。
	offscreenFrame := &KiwiNode{
		GUID:       KiwiGUID{SessionID: 1, LocalID: 3},
		Type:       "FRAME",
		HasParent:  true,
		ParentGUID: clipBox.GUID,
		Size:       &KiwiVec2{X: 10, Y: 10},
		Transform:  &KiwiMatrix{M00: 1, M11: 1, M02: 21, M12: 0},
		FillPaints: []KiwiPaint{{Type: "SOLID", Color: &KiwiColor{R: 0, G: 200, B: 0, A: 255}, HasOpacity: true, Opacity: 1}},
	}
	leakedChild := &KiwiNode{
		GUID:       KiwiGUID{SessionID: 1, LocalID: 4},
		Type:       "RECTANGLE",
		HasParent:  true,
		ParentGUID: offscreenFrame.GUID,
		Size:       &KiwiVec2{X: 10, Y: 10},
		Transform:  &KiwiMatrix{M00: 1, M11: 1, M02: -16, M12: 5},
		FillPaints: []KiwiPaint{{Type: "SOLID", Color: &KiwiColor{R: 250, G: 10, B: 10, A: 255}, HasOpacity: true, Opacity: 1}},
	}
	for _, n := range []*KiwiNode{root, clipBox, offscreenFrame, leakedChild} {
		doc.ByID[n.ID()] = n
	}
	doc.Children[root.ID()] = []*KiwiNode{clipBox}
	doc.Children[clipBox.ID()] = []*KiwiNode{offscreenFrame}
	doc.Children[offscreenFrame.ID()] = []*KiwiNode{leakedChild}

	scene := kiwiScene{doc: doc, scale: 1, remaining: 1 << 20}
	got, _, _, err := scene.render(t.Context(), root, 0, nil)
	if err != nil {
		t.Fatal(err)
	}
	want := color.NRGBA{R: 15, G: 25, B: 35, A: 255}
	if p := got.NRGBAAt(8, 8); p != want {
		t.Fatalf("canDirectSolidFrame 空交集裁剪逃逸：got=%+v want=%+v", p, want)
	}
}

func TestEmptyBooleanOperationRejectsOversizedMask(t *testing.T) {
	node := &KiwiNode{
		GUID: KiwiGUID{SessionID: 1, LocalID: 10},
		Type: "BOOLEAN_OPERATION",
		Size: &KiwiVec2{X: 1e9, Y: 1e9},
	}
	doc := &KiwiDoc{
		ByID:     map[string]*KiwiNode{node.ID(): node},
		Children: map[string][]*KiwiNode{},
	}
	scene := kiwiScene{doc: doc, scale: 1, remaining: 1 << 20}
	_, _, _, err := scene.mask(t.Context(), node)
	if !errors.Is(err, ErrGoRenderUnsupported) {
		t.Fatalf("超大空 BOOLEAN_OPERATION 应返回 ErrGoRenderUnsupported，实际：%v", err)
	}
}

func TestShapeMaskPoolHandlesCancelAndInvalidCorner(t *testing.T) {
	var pool pixelPool
	invalidCorner := &KiwiNode{
		Type:              "RECTANGLE",
		Size:              &KiwiVec2{X: 20, Y: 20},
		CornerIndependent: true,
		HasCornerTopLeft:  true,
		CornerTopLeft:     -5,
	}
	if mask, err := shapeMaskPool(t.Context(), invalidCorner, 1, &pool); err == nil || mask != nil {
		t.Fatalf("非法独立圆角应返回错误且 mask 为 nil：mask=%v err=%v", mask, err)
	}
	canceledCtx, cancel := context.WithCancel(t.Context())
	cancel()
	validRect := &KiwiNode{
		Type: "RECTANGLE",
		Size: &KiwiVec2{X: 20, Y: 20},
	}
	if mask, err := shapeMaskPool(canceledCtx, validRect, 1, &pool); !errors.Is(err, context.Canceled) || mask != nil {
		t.Fatalf("取消上下文时应返回 nil 与 context.Canceled：mask=%v err=%v", mask, err)
	}
}

func TestKiwiDecodeRejectsOversizedArrayAndExcessiveDepth(t *testing.T) {
	schema, err := ParseKiwiBinarySchema(embeddedPixsoSchema)
	if err != nil {
		t.Fatal(err)
	}
	var effectsFieldID, derivedFieldID uint32
	for _, f := range schema.tPixsoNode.Fields {
		switch f.Name {
		case "effects":
			effectsFieldID = f.Value
		case "derivedSymbolData":
			derivedFieldID = f.Value
		}
	}
	if effectsFieldID == 0 || derivedFieldID == 0 {
		t.Fatalf("schema 缺少目标字段：effects=%d derivedSymbolData=%d", effectsFieldID, derivedFieldID)
	}

	// 1. 畸形 varuint 数组长度（0x7fffffff），不能触发 OOM，必须立刻报错。
	oversized := NewKiwiByteBuffer(nil)
	oversized.WriteVarUint(effectsFieldID)
	oversized.WriteVarUint(0x7fffffff)
	if _, err := schema.decodeNode(NewKiwiByteBuffer(oversized.Bytes())); err == nil {
		t.Fatal("超大 effects 数组长度应被拒绝")
	}

	// 2. 深度超过 maxKiwiNodeDepth 的 derivedSymbolData 嵌套，不能栈溢出，必须返回错误。
	deep := NewKiwiByteBuffer(nil)
	for range maxKiwiNodeDepth + 5 {
		deep.WriteVarUint(derivedFieldID)
		deep.WriteVarUint(1)
	}
	deep.WriteVarUint(0)
	if _, err := schema.decodeNode(NewKiwiByteBuffer(deep.Bytes())); err == nil {
		t.Fatal("超过最大嵌套深度的 PixsoNode 应被拒绝")
	}
}

func TestParseProtoIconPathPropagatesEdgeLimitError(t *testing.T) {
	var b strings.Builder
	b.WriteString("M0 0")
	for i := 1; i <= maxPathEdges+10; i++ {
		b.WriteString(" L1 1 L0 0")
	}
	rect := image.Rect(0, 0, 10, 10)
	_, err := parseProtoIconPath(b.String(), 0, 0, 1, 1, rect, rect, false)
	if err == nil {
		t.Fatal("超过 maxPathEdges 的 SVG path 必须返回错误，不能静默截断")
	}
}

func TestProtoChartRejectsInfAndNaN(t *testing.T) {
	for _, bad := range []any{math.Inf(1), math.Inf(-1), math.NaN(), "Inf", "-Inf", "NaN"} {
		if _, ok := protoChartScalarNumber(bad); ok {
			t.Fatalf("protoChartScalarNumber(%v) 应返回 false", bad)
		}
	}
	dst := image.NewNRGBA(image.Rect(0, 0, 10, 10))
	drawProtoChart(dst, image.Rect(0, 0, 10, 10), map[string]any{"N": "pie"}, math.NaN())
	drawProtoChart(dst, image.Rect(0, 0, 10, 10), map[string]any{"N": "pie"}, math.Inf(1))
}
