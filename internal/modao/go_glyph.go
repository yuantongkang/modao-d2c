package modao

import (
	"cmp"
	"fmt"
	"image"
	"math"
	"slices"

	tfont "github.com/go-text/typesetting/font"
	ot "github.com/go-text/typesetting/font/opentype"
	"github.com/go-text/typesetting/shaping"
)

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
	var p pathParser
	var start, last pathPoint
	curvature := func(a, b, c pathPoint) float64 {
		return math.Hypot(a.x-2*b.x+c.x, a.y-2*b.y+c.y)
	}
	for _, segment := range outline.Segments {
		var pts [3]pathPoint
		for i, v := range segment.ArgsSlice() {
			pts[i] = pathPoint{origin.x + float64(v.X)*scale, origin.y - float64(v.Y)*scale}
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
	grid   int
	levels int // 独立分块切图用 8 位定点，画板内用归一化的 8 位通道。
}

// 每组四个旋转采样点。逐边只访问其覆盖的采样行，非零环绕填充保留字腔。
func sampleGlyph(mask *image.Alpha, edges []pathEdge, sampling glyphSampling) error {
	samples := sampling.grid
	rows := make([][]crossing, mask.Rect.Dy()*4*samples)
	budget := 4 << 20
	for _, e := range edges {
		// 在设备坐标中按八位定点对齐顶点，再与采样行求交。
		grid := float64(256 * samples)
		e.x0, e.y0 = math.Round(e.x0*grid)/grid, math.Round(e.y0*grid)/grid
		e.x1, e.y1 = math.Round(e.x1*grid)/grid, math.Round(e.y1*grid)/grid
		lo := max(0, int(math.Ceil(min(e.y0, e.y1)*float64(4*samples)-0.5)))
		hi := min(len(rows), int(math.Ceil(max(e.y0, e.y1)*float64(4*samples)-0.5)))
		budget -= max(0, hi-lo)
		if budget < 0 {
			return fmt.Errorf("%w：字形交点过多", ErrGoRenderUnsupported)
		}
		for i := lo; i < hi; i++ {
			y := (float64(i) + 0.5) / float64(4*samples)
			x := e.x0 + (y-e.y0)*(e.x1-e.x0)/(e.y1-e.y0)
			rows[i] = append(rows[i], crossing{x, cmp.Compare(e.y1, e.y0)})
		}
	}
	for row, xs := range rows {
		slices.SortFunc(xs, func(a, b crossing) int { return cmp.Compare(a.x, b.x) })
		offset := [...]float64{0.375, 0.875, 0.125, 0.625}[row%4]
		wind := 0
		base := row / (4 * samples) * mask.Stride
		for i := 0; i+1 < len(xs); i++ {
			wind += xs[i].delta
			if wind == 0 {
				continue
			}
			lo := max(0, int(math.Ceil(xs[i].x*float64(samples)-offset)))
			hi := min(mask.Rect.Dx()*samples, int(math.Ceil(xs[i+1].x*float64(samples)-offset)))
			for j := lo; j < hi; j++ {
				mask.Pix[base+j/samples]++
			}
		}
	}
	count := 4 * samples * samples
	for i, v := range mask.Pix {
		mask.Pix[i] = byte(min(255, (int(v)*sampling.levels+count/2)/count))
	}
	return nil
}
