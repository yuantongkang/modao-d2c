package modao

import (
	"context"
	"encoding/binary"
	"image"
	"image/color"
	"math"
	"testing"
)

func BenchmarkGroupOpacity1440x900(b *testing.B) {
	pixels := image.NewNRGBA(image.Rect(0, 0, 1440, 900))
	for b.Loop() {
		multiplyAlpha(pixels, nil, 0.65)
	}
}

func TestPrefetchCancellationReleasesChildren(t *testing.T) {
	doc := goSceneFixture()
	scene := kiwiScene{doc: doc, scale: 1, remaining: 1 << 20, pool: &pixelPool{}}
	parent := doc.ByID["1:1"]
	child := *doc.ByID["1:2"]
	child.FillPaints = append(child.FillPaints, child.FillPaints[0])
	children := []*KiwiNode{&child, &child, &child, &child, &child}
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	jobs, stop := scene.preRenderIndependentChildren(ctx, parent, children, 0, nil, 1, 1, renderWindow{})
	if stop == nil {
		t.Fatal("未启动独立子层预取")
	}
	<-jobs[0].ready
	cancel()
	stop()
	for _, job := range jobs {
		if job.part != nil {
			t.Fatal("取消后预渲染画布未归还")
		}
	}
	if scene.sharedNodes.Load() > 3 {
		t.Fatal("预取超过三个未消费任务")
	}
}

func TestLayerMaskSubImage(t *testing.T) {
	parent := image.NewNRGBA(image.Rect(0, 0, 9, 5))
	part := parent.SubImage(image.Rect(2, 1, 6, 4)).(*image.NRGBA)
	part.SetNRGBA(3, 3, color.NRGBA{R: 255, A: 255})
	for kind, want := range map[string]byte{"ALPHA": 255, "LUMINANCE": 54} {
		if got := layerMask(part, kind).AlphaAt(3, 3).A; got != want {
			t.Errorf("%s 子图蒙版：得到 %d，期望 %d", kind, got, want)
		}
	}
}

func TestLayerAlphaMatchesReference(t *testing.T) {
	for _, opacity := range []float64{0, 0.1, 0.5, 0.65, 1} {
		for _, mask := range []*image.Alpha{nil, image.NewAlpha(image.Rect(0, 0, 256, 256)), image.NewAlpha(image.Rect(1, 2, 251, 252))} {
			img := image.NewNRGBA(image.Rect(0, 0, 259, 256)).SubImage(image.Rect(0, 0, 256, 256)).(*image.NRGBA)
			for y := range 256 {
				for x := range 256 {
					img.Pix[y*img.Stride+4*x+3] = byte(x)
					if mask != nil {
						mask.SetAlpha(x, y, color.Alpha{A: byte(y)})
					}
				}
			}
			multiplyAlpha(img, mask, opacity)
			for y := range 256 {
				for x := range 256 {
					v := float64(x) * opacity
					if mask != nil {
						v *= float64(mask.AlphaAt(x, y).A) / 255
					}
					if img.NRGBAAt(x, y).A != paintClampByte(v) {
						t.Fatalf("透明度 %g，坐标 (%d,%d) 的透明通道不一致", opacity, x, y)
					}
				}
			}
		}
	}
}

func TestGoCompositeRotatedMask(t *testing.T) {
	doc := goSceneFixture()
	mask, fill := doc.ByID["1:2"], doc.ByID["1:3"]
	mask.Type, mask.Mask = "RECTANGLE", true
	mask.Size = &KiwiVec2{X: 4, Y: 2}
	mask.Transform = &KiwiMatrix{M01: -1, M02: 5, M10: 1, M12: 1}
	doc.Children["1:1"] = []*KiwiNode{fill, mask}
	scene := kiwiScene{doc: doc, scale: 1, remaining: 10000}
	for _, kind := range []string{"ALPHA", "LUMINANCE", "OUTLINE"} {
		mask.MaskType = kind
		pixels, _, _, err := scene.render(t.Context(), doc.ByID["1:1"], 0, nil)
		if err != nil {
			t.Fatal(err)
		}
		want := uint8(255)
		if kind == "LUMINANCE" {
			want = 54
		}
		if got := pixels.NRGBAAt(4, 2); got.A != want || got.B != 255 || pixels.NRGBAAt(2, 2).A != 0 || pixels.NRGBAAt(4, 5).A != 0 {
			t.Fatalf("%s 蒙版位置或覆盖率错误 %+v", kind, got)
		}
	}
}

func TestIndependentCornersDefaultToSquare(t *testing.T) {
	node := &KiwiNode{Type: "FRAME", Size: &KiwiVec2{X: 40, Y: 20}, CornerRadius: 8, CornerToolIndependent: true, HasCornerTopLeft: true, CornerTopLeft: 8, HasCornerTopRight: true, CornerTopRight: 8}
	mask, err := shapeMask(t.Context(), node, 1)
	if err != nil {
		t.Fatal(err)
	}
	for _, x := range []int{0, 39} {
		if mask.AlphaAt(x, 0).A != 0 || mask.AlphaAt(x, 19).A != 255 {
			t.Fatalf("独立圆角错误，x=%d", x)
		}
	}
}

func TestGoInstanceOverrideAndGroupOpacity(t *testing.T) {
	doc := goSceneFixture()
	master := doc.ByID["1:1"]
	master.Type = "SYMBOL"
	instance := &KiwiNode{GUID: KiwiGUID{SessionID: 2, LocalID: 1}, Type: "INSTANCE", Size: master.Size, HasOpacity: true, Opacity: 0.5, SymbolData: &KiwiSymbolData{SymbolID: master.GUID, SymbolOverrides: []*KiwiNode{{GUIDPath: []KiwiGUID{master.GUID, {SessionID: 1, LocalID: 2}}, FillPaints: []KiwiPaint{{Type: "SOLID", Color: &KiwiColor{G: 1, A: 1}}}}}}}
	scene := kiwiScene{doc: doc, scale: 1, remaining: 10000}
	pixels, _, _, err := scene.render(t.Context(), instance, 0, nil)
	if err != nil {
		t.Fatal(err)
	}
	if got := pixels.NRGBAAt(4, 3); got != (color.NRGBA{G: 255, A: 128}) {
		t.Fatalf("实例覆盖或组透明度错误 %+v", got)
	}
	if doc.ByID["1:2"].FillPaints[0].Color.R != 1 {
		t.Fatal("实例污染了母版")
	}
}

func TestGoInstanceDerivedSymbolDataStrokeAndGeometry(t *testing.T) {
	// 母版 32x32，内部矩形描边 2.3；实例缩放到 16x16 并携带 derivedSymbolData，
	// 描边不应被实例缩放比再次缩小，且 derivedSymbolData 的 StrokeWeight/FillGeometry 应生效。
	master := &KiwiNode{GUID: KiwiGUID{SessionID: 1, LocalID: 1}, Type: "SYMBOL", Size: &KiwiVec2{X: 32, Y: 32}}
	rect := &KiwiNode{
		GUID: KiwiGUID{SessionID: 1, LocalID: 2}, Type: "RECTANGLE", Size: &KiwiVec2{X: 20, Y: 20},
		HasParent: true, ParentGUID: master.GUID, ParentPosition: "a",
		Transform:       &KiwiMatrix{M00: 1, M11: 1, M02: 4, M12: 4},
		StrokeWeight:    2.3,
		HasStrokeWeight: true,
		StrokePaints:    []KiwiPaint{{Type: "SOLID", Color: &KiwiColor{R: 0, G: 0, B: 0, A: 1}}},
	}
	instKeepOverride := &KiwiNode{
		GUID: KiwiGUID{SessionID: 2, LocalID: 1}, Type: "INSTANCE", Size: &KiwiVec2{X: 16, Y: 16},
		SymbolData: &KiwiSymbolData{
			SymbolID: master.GUID,
			SymbolOverrides: []*KiwiNode{{
				GUIDPath:        []KiwiGUID{rect.GUID},
				StrokeWeight:    2,
				HasStrokeWeight: true,
			}},
		},
		DerivedSymbolData: []*KiwiNode{{
			GUIDPath:  []KiwiGUID{rect.GUID},
			Size:      &KiwiVec2{X: 10, Y: 10},
			Transform: &KiwiMatrix{M00: 1, M11: 1, M02: 2, M12: 2},
		}},
	}
	instDerivedWeight := &KiwiNode{
		GUID: KiwiGUID{SessionID: 2, LocalID: 2}, Type: "INSTANCE", Size: &KiwiVec2{X: 16, Y: 16},
		SymbolData: &KiwiSymbolData{
			SymbolID: master.GUID,
			SymbolOverrides: []*KiwiNode{{
				GUIDPath:        []KiwiGUID{rect.GUID},
				StrokeWeight:    1,
				HasStrokeWeight: true,
			}},
		},
		DerivedSymbolData: []*KiwiNode{{
			GUIDPath:        []KiwiGUID{rect.GUID},
			Size:            &KiwiVec2{X: 10, Y: 10},
			Transform:       &KiwiMatrix{M00: 1, M11: 1, M02: 2, M12: 2},
			StrokeWeight:    3,
			HasStrokeWeight: true,
		}},
	}
	doc := BuildKiwiDoc("test", &KiwiMsg{Nodes: []*KiwiNode{master, rect, instKeepOverride, instDerivedWeight}})
	scene := kiwiScene{doc: doc, scale: 1, remaining: 100000}

	countLeftStroke := func(inst *KiwiNode) int {
		pixels, _, _, err := scene.render(t.Context(), inst, 0, nil)
		if err != nil {
			t.Fatal(err)
		}
		n := 0
		for x := 2; x < 7; x++ {
			if pixels.NRGBAAt(x, 7).A > 0 {
				n++
			}
		}
		return n
	}
	// 实例坐标系内描边宽 2px（不被 16/32 再缩成 1px）
	if got := countLeftStroke(instKeepOverride); got != 2 {
		t.Fatalf("derivedSymbolData 未覆盖描边时应保留 symbolOverrides 宽度 2px，实际 %dpx", got)
	}
	// derivedSymbolData 含 StrokeWeight=3 时覆盖 symbolOverrides 的 1px
	if got := countLeftStroke(instDerivedWeight); got != 3 {
		t.Fatalf("derivedSymbolData 描边宽度应优先于 symbolOverrides（期望 3px），实际 %dpx", got)
	}
}

func TestGoInstanceInheritsMasterSizeWhenOmitted(t *testing.T) {
	master := &KiwiNode{GUID: KiwiGUID{SessionID: 1, LocalID: 1}, Type: "SYMBOL", Size: &KiwiVec2{X: 16, Y: 16}}
	child := &KiwiNode{
		GUID: KiwiGUID{SessionID: 1, LocalID: 2}, Type: "RECTANGLE", Size: &KiwiVec2{X: 10, Y: 10},
		HasParent: true, ParentGUID: master.GUID, ParentPosition: "a",
		Transform:  &KiwiMatrix{M00: 1, M11: 1, M02: 3, M12: 3},
		FillPaints: []KiwiPaint{{Type: "SOLID", Color: &KiwiColor{R: 1, A: 1}}},
	}
	inst := &KiwiNode{
		GUID:       KiwiGUID{SessionID: 2, LocalID: 1},
		Type:       "INSTANCE",
		Size:       nil,
		SymbolData: &KiwiSymbolData{SymbolID: master.GUID},
	}
	doc := BuildKiwiDoc("test", &KiwiMsg{Nodes: []*KiwiNode{master, child, inst}})
	dim, err := resolveSliceDimensionsFromDoc(doc, SliceOptions{LayerID: inst.ID(), Format: "png", Scale: 2})
	if err != nil || dim.Width != 16 || dim.Height != 16 || dim.Source != "kiwi-node" {
		t.Fatalf("省略尺寸的实例应回退母版尺寸，实际 %+v err=%v", dim, err)
	}
	scene := kiwiScene{doc: doc, scale: 1, remaining: 100000}
	pixels, _, _, err := scene.render(t.Context(), inst, 0, nil)
	if err != nil {
		t.Fatalf("省略尺寸的实例渲染失败：%v", err)
	}
	if pixels.Bounds() != image.Rect(0, 0, 16, 16) || pixels.NRGBAAt(5, 5) != (color.NRGBA{R: 255, A: 255}) {
		t.Fatalf("省略尺寸的实例渲染结果错误：bounds=%v pixel=%+v", pixels.Bounds(), pixels.NRGBAAt(5, 5))
	}
}

func TestGoOverflowAndClipping(t *testing.T) {
	doc := goSceneFixture()
	parent := doc.ByID["1:1"]
	doc.ByID["1:2"].Transform.M02 = 7
	scene := kiwiScene{doc: doc, scale: 1, remaining: 10000}
	for _, clipDisabled := range []bool{true, false} {
		parent.FrameMaskDisabled = clipDisabled
		pixels, _, _, err := scene.render(t.Context(), parent, 0, nil)
		if err != nil {
			t.Fatal(err)
		}
		want := 8
		if clipDisabled {
			want = 11
		}
		if pixels.Bounds() != image.Rect(0, 0, want, 6) {
			t.Fatalf("画板裁边结果错误 %v", pixels.Bounds())
		}
	}
}

func TestDashedStrokeCarriesPhaseAcrossEdges(t *testing.T) {
	edges := []pathEdge{{0, 0, 3, 0}, {3, 0, 3, 7}, {20, 0, 22, 0}}
	got, err := dashedEdges(t.Context(), edges, []float64{2, 4})
	if err != nil {
		t.Fatal(err)
	}
	want := []pathEdge{{0, 0, 2, 0}, {3, 3, 3, 5}, {20, 0, 22, 0}}
	if len(got) != len(want) {
		t.Fatalf("虚线段数错误 %v", got)
	}
	for i := range want {
		if got[i] != want[i] {
			t.Fatalf("虚线分段错误 %v", got)
		}
	}
	if _, err := dashedEdges(t.Context(), edges, []float64{2, 0}); err == nil {
		t.Fatal("未拒绝无效虚线间距")
	}
}

func TestGoOpenVectorNetwork(t *testing.T) {
	data := make([]byte, 64)
	put := binary.LittleEndian.PutUint32
	put(data, 2)
	put(data[4:], 1)
	put(data[28:], math.Float32bits(6))
	put(data[32:], math.Float32bits(6))
	put(data[52:], 1)
	index := int32(0)
	scene := kiwiScene{doc: &KiwiDoc{Blobs: [][]byte{data}}, scale: 1, remaining: 10000}
	node := &KiwiNode{Type: "VECTOR", Size: &KiwiVec2{X: 6, Y: 6}, VectorSize: &KiwiVec2{X: 6, Y: 6}, VectorNetwork: &index, StrokeWeight: 2, StrokePaints: []KiwiPaint{{Color: &KiwiColor{G: 1, A: 1}}}}
	pixels, _, _, err := scene.render(t.Context(), node, 0, nil)
	if err != nil {
		t.Fatal(err)
	}
	if pixels.NRGBAAt(4, 4).G != 255 || pixels.NRGBAAt(1, 6).A != 0 {
		t.Fatal("开放路径描边错误")
	}
	put(data[52:], 2)
	if _, err := scene.networkEdges(t.Context(), node); err == nil {
		t.Fatal("未拒绝无效顶点")
	}
}
