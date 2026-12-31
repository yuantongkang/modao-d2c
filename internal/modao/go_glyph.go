package modao

import (
	"cmp"
	"fmt"
	"image"
	"math"
	"slices"
	"sync"

	tfont "github.com/go-text/typesetting/font"
	ot "github.com/go-text/typesetting/font/opentype"
	"github.com/go-text/typesetting/font/opentype/tables"
	"github.com/go-text/typesetting/shaping"
	"golang.org/x/image/math/fixed"
)

// 有些字体把相邻字对（如空格与标点的两种顺序）分在多个类表中。
// 仅补齐仍为原始字宽的简单水平字对，在换行和额外字距计算前应用一次。
func restorePairKerning(run *shaping.Output, text []rune) {
	if run.Face == nil || run.Face.Upem() == 0 || len(run.Glyphs) < 2 {
		return
	}
	var indices []uint16
	for _, feature := range run.Face.GPOS.Features {
		if feature.Tag != ot.MustNewTag("kern") {
			continue
		}
		// 多套语言特有的字距规则由塑形器选择。
		if indices != nil && !slices.Equal(indices, feature.LookupListIndices) {
			return
		}
		indices = feature.LookupListIndices
	}
	if len(indices) == 0 {
		return
	}
	scale := float64(run.Size) / float64(run.Face.Upem())
	for i := 0; i+1 < len(run.Glyphs); i++ {
		first, second := &run.Glyphs[i], &run.Glyphs[i+1]
		a, b := first.ClusterIndex, second.ClusterIndex
		if a < 0 || b != a+1 || b >= len(text) || text[a] > 127 || text[b] > 127 || first.GlyphID == 0 || second.GlyphID == 0 {
			continue
		}
		nominal := fixed.Int26_6(math.Round(float64(run.Face.HorizontalAdvance(first.GlyphID)) * scale))
		if first.Advance != nominal || nominal <= 0 || first.XOffset != 0 || second.XOffset != 0 {
			continue
		}
		units := classPairAdjustment(run.Face, indices, tables.GlyphID(first.GlyphID), tables.GlyphID(second.GlyphID))
		delta := fixed.Int26_6(math.Round(float64(units) * scale))
		first.Advance += delta
		first.XAdvance += delta
		run.Advance += delta
	}
}

func classPairAdjustment(face *tfont.Face, indices []uint16, first, second tables.GlyphID) int16 {
	for _, index := range indices {
		if int(index) >= len(face.GPOS.Lookups) {
			continue
		}
		for _, sub := range face.GPOS.Lookups[index].Subtables {
			pair, ok := sub.(tables.PairPos)
			if !ok {
				continue
			}
			p, ok := pair.Data.(tables.PairPosData2)
			if !ok || p.ValueFormat1 != tables.XAdvance || p.ValueFormat2 != 0 || p.ClassDef1 == nil || p.ClassDef2 == nil || p.Cov() == nil {
				continue
			}
			if _, covered := p.Cov().Index(first); !covered {
				continue
			}
			left, _ := p.ClassDef1.Class(first)
			right, found := p.ClassDef2.Class(second)
			if found {
				if adjust := p.Record(left, right).ValueRecord1.XAdvance; adjust != 0 {
					return adjust
				}
			}
		}
	}
	return 0
}

// 保留塑形器的字距和定位调整，恢复字宽舍入到 1/64 像素时丢失的小数。
func glyphAdvance(run shaping.Output, glyph shaping.Glyph) float64 {
	advance := float64(glyph.Advance) / 64
	if run.Face == nil || glyph.Advance == 0 || run.Face.Upem() == 0 {
		return advance
	}
	width := float64(run.Face.HorizontalAdvance(glyph.GlyphID)) * float64(run.Size) / (64 * float64(run.Face.Upem()))
	return advance + width - math.Round(width*64)/64
}

// 用二阶差分估计曲线弦高，将误差限制在四分之一个设备像素之内。
func glyphEdges(outline tfont.GlyphOutline, origin pathPoint, scale float64, samples int) ([]pathEdge, error) {
	return glyphEdgesAnisotropic(outline, origin, scale, scale, samples)
}

func glyphEdgesAnisotropic(outline tfont.GlyphOutline, origin pathPoint, scaleX, scaleY float64, samples int) ([]pathEdge, error) {
	var p pathParser
	var start, last pathPoint
	curvature := func(a, b, c pathPoint) float64 {
		return math.Hypot(a.x-2*b.x+c.x, a.y-2*b.y+c.y)
	}
	for _, segment := range outline.Segments {
		var pts [3]pathPoint
		for i, v := range segment.ArgsSlice() {
			pts[i] = pathPoint{origin.x + float64(v.X)*scaleX, origin.y - float64(v.Y)*scaleY}
		}
		var limit float64
		switch segment.Op {
		case ot.SegmentOpMoveTo:
			if err := p.appendEdge(last, start); err != nil {
				return nil, err
			}
			start, last = pts[0], pts[0]
			continue
		case ot.SegmentOpLineTo:
			if err := p.appendEdge(last, pts[0]); err != nil {
				return nil, err
			}
			last = pts[0]
			continue
		case ot.SegmentOpQuadTo:
			limit = curvature(last, pts[0], pts[1])
		case ot.SegmentOpCubeTo:
			limit = 3 * max(curvature(last, pts[0], pts[1]), curvature(pts[0], pts[1], pts[2]))
		}
		steps := 1
		for float64(steps*steps) < limit*float64(samples) && steps < 4096 {
			steps *= 2
		}
		from := last
		for i := 1; i <= steps; i++ {
			t := float64(i) / float64(steps)
			next := quadraticAt(from, pts[0], pts[1], t)
			if segment.Op == ot.SegmentOpCubeTo {
				next = cubicAt(from, pts[0], pts[1], pts[2], t)
			}
			if err := p.appendEdge(last, next); err != nil {
				return nil, err
			}
			last = next
		}
	}
	err := p.appendEdge(last, start)
	return p.edges, err
}

type glyphSampling struct {
	batch         *glyphBatch
	atlas         *glyphAtlas
	key           glyphKey
	quantizePaint bool
	grid          int
	levels        int // 独立分块切图用 8 位定点，画板内用归一化的 8 位通道。
	regular       bool
}

type glyphScratch struct {
	rows    [][]crossing
	storage []crossing
}

var glyphScratchPool = sync.Pool{
	New: func() any {
		return &glyphScratch{}
	},
}

// 每组四个旋转采样点。逐边只访问其覆盖的采样行，非零环绕填充保留字腔。
func sampleGlyph(mask *image.Alpha, edges []pathEdge, sampling glyphSampling) error {
	xSamples, ySamples := sampling.grid, 4*sampling.grid
	grid := float64(256 * sampling.grid)
	// 独立大字形的 16 个采样点均匀排列，保留顶点的小数精度。
	if sampling.regular {
		xSamples, ySamples = 4, 4
		grid = 65536 * 4
	}
	numRows := mask.Rect.Dy() * ySamples
	var rows [][]crossing
	if numRows <= 4096 {
		scratch := glyphScratchPool.Get().(*glyphScratch)
		if cap(scratch.rows) < numRows {
			scratch.rows = make([][]crossing, numRows)
		} else {
			scratch.rows = scratch.rows[:numRows]
		}
		needStorage := 4 * numRows
		if cap(scratch.storage) < needStorage {
			scratch.storage = make([]crossing, needStorage)
		} else {
			scratch.storage = scratch.storage[:needStorage]
		}
		rows = scratch.rows
		for i := range rows {
			rows[i] = scratch.storage[i*4 : i*4 : (i+1)*4]
		}
		defer func() {
			clear(scratch.rows)
			glyphScratchPool.Put(scratch)
		}()
	} else {
		rows = make([][]crossing, numRows)
	}
	budget := 4 << 20
	for _, e := range edges {
		// 在设备坐标中对齐顶点，再与采样行求交。
		e.x0, e.y0 = math.Round(e.x0*grid)/grid, math.Round(e.y0*grid)/grid
		e.x1, e.y1 = math.Round(e.x1*grid)/grid, math.Round(e.y1*grid)/grid
		lo := max(0, int(math.Ceil(min(e.y0, e.y1)*float64(ySamples)-0.5)))
		hi := min(len(rows), int(math.Ceil(max(e.y0, e.y1)*float64(ySamples)-0.5)))
		budget -= max(0, hi-lo)
		if budget < 0 {
			return fmt.Errorf("%w：字形交点过多", ErrGoRenderUnsupported)
		}
		for i := lo; i < hi; i++ {
			y := (float64(i) + 0.5) / float64(ySamples)
			x := e.x0 + (y-e.y0)*(e.x1-e.x0)/(e.y1-e.y0)
			rows[i] = append(rows[i], crossing{x, cmp.Compare(e.y1, e.y0)})
		}
	}
	spans := newCoverageSpans(mask.Rect.Dy())
	if spans.data != nil {
		for row, xs := range rows {
			if row%ySamples == 0 {
				spans.begin(row / ySamples)
			}
			for lo, hi := range glyphIntervals(xs, row, xSamples, mask.Rect.Dx(), sampling.regular) {
				spans.add(float64(lo)/float64(xSamples), float64(hi)/float64(xSamples))
			}
		}
		if sampling.atlas != nil {
			spans.begin(spans.rows)
			sampling.atlas.queue(pendingGlyph{sampling.key, mask.Rect.Size(), spans, float64(sampling.levels) / float64(ySamples)})
		}
		if batch := sampling.batch; batch != nil {
			spans.begin(spans.rows)
			batch.add(mask.Rect, spans, float64(sampling.levels)/float64(ySamples))
			return nil
		}
		if spans.rasterize(mask, float64(sampling.levels)/float64(ySamples)) {
			return nil
		}
	}
	if sampling.batch != nil {
		sampling.batch.failed = true
		return nil
	}
	for row, xs := range rows {
		base := row / ySamples * mask.Stride
		for lo, hi := range glyphIntervals(xs, row, xSamples, mask.Rect.Dx(), sampling.regular) {
			for j := lo; j < hi; j++ {
				mask.Pix[base+j/xSamples]++
			}
		}
	}
	count := xSamples * ySamples
	for i, v := range mask.Pix {
		mask.Pix[i] = byte(min(255, (int(v)*sampling.levels+count/2)/count))
	}
	return nil
}

func glyphIntervals(xs []crossing, row, xSamples, width int, regular bool) func(func(int, int) bool) {
	return func(yield func(int, int) bool) {
		slices.SortFunc(xs, func(a, b crossing) int { return cmp.Compare(a.x, b.x) })
		offset := [...]float64{0.375, 0.875, 0.125, 0.625}[row%4]
		if regular {
			offset = .5
		}
		wind := 0
		for i := 0; i+1 < len(xs); i++ {
			wind += xs[i].delta
			if wind == 0 {
				continue
			}
			lo := max(0, int(math.Ceil(xs[i].x*float64(xSamples)-offset)))
			hi := min(width*xSamples, int(math.Ceil(xs[i+1].x*float64(xSamples)-offset)))
			if hi > lo && !yield(lo, hi) {
				return
			}
		}
	}
}
