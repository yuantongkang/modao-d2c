package modao

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"image"
	"os"
	"path/filepath"
	"sync"
	"testing"
)

func residentFixture(t *testing.T) (Config, *KiwiDoc) {
	t.Helper()
	if _, ok := activeGoGPU().(residentGPU); !ok {
		t.Skip("当前设备没有常驻画布后端")
	}
	home := t.TempDir()
	t.Cleanup(func() { boards.clearHome(home); clearGlyphPage(home) })
	doc := goSceneFixture()
	*doc.ByID["1:1"].Size = KiwiVec2{X: 517, Y: 527}
	shape := doc.ByID["1:2"]
	shape.Size = &KiwiVec2{X: 53, Y: 39}
	shape.Transform.M02 = 24.25
	shape.Transform.M12 = 16.5
	extra := *shape
	extra.GUID.LocalID = 4
	extra.Transform = &KiwiMatrix{M00: 1, M11: 1, M02: 11, M12: 470}
	extra.FillPaints = []KiwiPaint{{Type: "SOLID", Color: &KiwiColor{G: 1, A: 1}}}
	doc.ByID[extra.ID()] = &extra
	doc.Children["1:1"] = append([]*KiwiNode{&extra}, doc.Children["1:1"]...)
	return Config{Paths: PathsConfig{Home: home}}, doc
}

func cachedBoard(t *testing.T, c Config) *residentFrame {
	t.Helper()
	boards.mu.Lock()
	defer boards.mu.Unlock()
	for _, f := range boards.idle {
		if f.key.home == c.Paths.Home {
			return f
		}
	}
	t.Fatal("导出后未找到常驻画布")
	return nil
}

func TestGoGPUResidentFrame(t *testing.T) {
	for _, scale := range []float64{1, 1.5, 3} {
		t.Run(fmt.Sprint(scale), func(t *testing.T) {
			c, doc := residentFixture(t)
			opts := SliceOptions{Board: Target{ID: "1:1"}, GoOnly: true, Format: "png", Scale: scale, Out: filepath.Join(c.Paths.Home, "board.png")}
			render := func(bypass bool) SliceResult {
				t.Helper()
				result, err := (SliceRenderer{Config: c, NoCache: bypass}).ExportSlice(t.Context(), nil, &ZeroBrowserDocResult{Doc: doc}, opts, true, nil)
				if err != nil || !result.PNGValidated {
					t.Fatalf("导出失败 %v", err)
				}
				return result
			}
			initial := render(false)
			f := cachedBoard(t, c)
			firstPlan, surface := f.plan, f.surface
			if len(f.bands) < 2 || len(surface.bytes()) != f.size.X*f.size.Y*4 {
				t.Fatal("画布或分带尺寸无效")
			}
			if got := render(false); got.SHA256 != initial.SHA256 || cachedBoard(t, c).plan != firstPlan {
				t.Fatal("未变画板没有直接复用")
			}
			last := &f.bands[len(f.bands)-1]
			tail := bytes.Clone(last.data.Bytes())
			shape := doc.ByID["1:2"]
			shape.Transform.M02 += 47
			shape.FillPaints[0].Color.R = .35
			changed := render(false)
			if changed.SHA256 == initial.SHA256 || f.surface != surface || !bytes.Equal(tail, last.data.Bytes()) || f.plan.damage(firstPlan).Empty() {
				t.Fatal("移动后未保留画布和未变行")
			}
			if ref := render(true); ref.SHA256 != changed.SHA256 || *ref.RenderBounds != *changed.RenderBounds {
				t.Fatal("移动后的增量帧和全量帧不一致")
			}
			kids := doc.Children["1:1"]
			for _, edit := range []func(){
				func() { shape.FillPaints[0].HasOpacity = true },
				func() { shape.FillPaints[0].HasOpacity = false; kids[1], kids[2] = kids[2], kids[1] },
				func() { kids[1], kids[2] = kids[2], kids[1]; shape.Mask = true },
				func() { shape.Mask = false; doc.Children["1:1"] = kids[1:] },
				func() { doc.Children["1:1"] = kids; doc.ByID["1:1"].Size.Y += 37 },
			} {
				edit()
				if got, want := render(false), render(true); got.SHA256 != want.SHA256 {
					t.Fatalf("增量帧与全量帧不一致 %s / %s", got.SHA256, want.SHA256)
				}
			}
		})
	}
}

func TestGoGPUResidentConcurrency(t *testing.T) {
	c, doc := residentFixture(t)
	var wg sync.WaitGroup
	var results [4]SliceResult
	for i := range results {
		wg.Go(func() {
			opts := SliceOptions{Board: Target{ID: "1:1"}, GoOnly: true, Format: "png", Scale: 1, Out: filepath.Join(c.Paths.Home, fmt.Sprintf("board%d.png", i))}
			res, err := (SliceRenderer{Config: c}).ExportSlice(t.Context(), nil, &ZeroBrowserDocResult{Doc: doc}, opts, true, nil)
			if err != nil {
				t.Error(err)
				return
			}
			results[i] = res
		})
	}
	wg.Wait()
	for _, v := range results[1:] {
		if results[0].SHA256 != v.SHA256 {
			t.Fatal("并发切图不一致")
		}
	}
	f := boards.take(t.Context(), cachedBoard(t, c).key)
	defer boards.put(f)
	ctx, cancel := context.WithCancel(t.Context())
	cancel()
	if boards.take(ctx, f.key) != nil {
		t.Fatal("取消后仍取得在用画布")
	}
	scene := kiwiScene{doc: doc, config: c, scale: 1}
	if err := scene.renderPNG(ctx, "1:1", filepath.Join(c.Paths.Home, "canceled.png"), ""); !errors.Is(err, context.Canceled) {
		t.Fatalf("取消失败 %v", err)
	}
}

func TestGoGPUResidentTextReplay(t *testing.T) {
	c, doc := residentFixture(t)
	scene := testTextScene(t, 2)
	scene.doc, scene.config = doc, c
	text := &KiwiNode{
		GUID: KiwiGUID{SessionID: 1, LocalID: 5}, Type: "TEXT", Size: &KiwiVec2{X: 191, Y: 43},
		Transform: &KiwiMatrix{M00: 1, M11: 1, M02: 7.25, M12: 13.5}, FontName: &KiwiFontName{Family: "Go", Style: "Regular"}, FontSize: 19,
		TextData: &KiwiTextData{Characters: "Go B08 and 79"}, FillPaints: []KiwiPaint{{Type: "SOLID", Color: &KiwiColor{G: .7, R: .3, A: .64}}},
	}
	doc.ByID[text.ID()] = text
	doc.Children["1:1"] = append([]*KiwiNode{text}, doc.Children["1:1"]...)
	render := func(name string, bypass bool) []byte {
		t.Helper()
		scene.noCache = bypass
		path := filepath.Join(c.Paths.Home, name+".png")
		if err := scene.renderPNG(t.Context(), "1:1", path, ""); err != nil {
			t.Fatal(err)
		}
		raw, err := os.ReadFile(path)
		if err != nil {
			t.Fatal(err)
		}
		return raw
	}
	orig := render("first", false)
	frame := cachedBoard(t, c)
	var saved savedText
	for _, v := range frame.texts {
		saved = v
	}
	if len(saved.keys) == 0 {
		t.Fatal("未记录可重放的文字落点")
	}
	doc.ByID["1:3"].BackgroundPaints[0].Color.A = .5
	got := render("updated", false)
	if bytes.Equal(orig, got) || !bytes.Equal(got, render("ref", true)) {
		t.Fatal("底板透明度变化后文字重放错误")
	}
	reused := false
	for _, v := range frame.texts {
		reused = reused || &saved.keys[0] == &v.keys[0]
	}
	if !reused {
		t.Fatal("未复用原排版结果")
	}
}

func TestGoGPUAtlasPersistence(t *testing.T) {
	c, _ := residentFixture(t)
	scene := testTextScene(t, 2)
	scene.config = c
	node := &KiwiNode{Type: "TEXT", Size: &KiwiVec2{X: 200, Y: 55}, FontName: &KiwiFontName{Family: "Go", Style: "Regular"}, FontSize: 21, TextData: &KiwiTextData{Characters: "Go OO 823"}, FillPaints: []KiwiPaint{{Type: "SOLID", Color: &KiwiColor{R: .8, A: .73}}}}
	render := func(a *glyphAtlas) *image.NRGBA {
		t.Helper()
		scene.atlas = a
		img, err := scene.renderTextAt(t.Context(), node, renderWindow{offset: pathPoint{-.25, .5}})
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { scene.pool.releaseNRGBA(img) })
		return img
	}
	first := newGlyphAtlas(c.Paths.Home)
	cold := render(first)
	first.flush()
	first.release()
	if len(readGlyphCells(first.path)) == 0 {
		t.Fatal("没有写入覆盖率图集")
	}
	clearGlyphPage(c.Paths.Home)
	warm := newGlyphAtlas(c.Paths.Home)
	defer warm.release()
	got := render(warm)
	if !bytes.Equal(cold.Pix, got.Pix) || warm.page == nil || len(warm.pending) != 0 {
		t.Fatal("重载后未直接使用同一字形覆盖率")
	}
	node.FillPaints[0].Color.G = .67
	if got, want := render(warm), render(nil); len(warm.pending) != 0 || !bytes.Equal(got.Pix, want.Pix) || bytes.Equal(got.Pix, cold.Pix) {
		t.Fatal("字形换色错误")
	}
	node.TextData.Characters += " X"
	if got, want := render(warm), render(nil); len(warm.pending) == 0 || !bytes.Equal(got.Pix, want.Pix) {
		t.Fatal("图集和新增字形混合绘制错误")
	}
	warm.flush()
	next := newGlyphAtlas(c.Paths.Home)
	defer next.release()
	if got, want := render(next), render(warm); next.page == warm.page || !bytes.Equal(got.Pix, want.Pix) {
		t.Fatal("换页时旧字形失效")
	}
	if err := os.WriteFile(first.path, []byte("broken"), 0600); err != nil {
		t.Fatal(err)
	}
	broken := newGlyphAtlas(c.Paths.Home)
	defer broken.release()
	if got, want := render(broken), render(nil); !bytes.Equal(got.Pix, want.Pix) || len(broken.pending) == 0 {
		t.Fatal("损坏图集未回退")
	}
	broken.flush()
	if len(readGlyphCells(first.path)) == 0 {
		t.Fatal("图集未恢复")
	}
}

func TestFramePlanResources(t *testing.T) {
	doc := goSceneFixture()
	s := kiwiScene{doc: doc, scale: 2, config: Config{Paths: PathsConfig{Home: t.TempDir()}}}
	style := &KiwiNode{GUID: KiwiGUID{LocalID: 71}, FillPaints: []KiwiPaint{{Type: "SOLID", Color: &KiwiColor{A: 1}}}}
	doc.ByID[style.ID()] = style
	shape := doc.ByID["1:2"]
	shape.InheritFillStyle = style.GUID
	doc.Blobs = [][]byte{{3, 5, 7}}
	shape.DerivedSymbolData = []*KiwiNode{{FillGeometry: []KiwiPathRef{{BlobIndex: 0}}}}
	digest := func() renderDigest {
		p := s.planFrame(t.Context(), doc.ByID["1:1"])
		if p == nil {
			t.Fatal("未得到画板依赖摘要")
		}
		return p.root
	}
	before := digest()
	for _, edit := range []func(){func() { doc.Blobs[0][2]++ }, func() { style.FillPaints[0].HasVisible = true }, func() { shape.VectorNetwork = new(int32) }, func() { doc.ByID["1:1"].AutoLayoutReverseDraw = true }} {
		edit()
		after := digest()
		if before == after {
			t.Fatal("画板依赖变化后未失效")
		}
		before = after
	}
}
