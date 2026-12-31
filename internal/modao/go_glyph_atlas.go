package modao

import (
	"bytes"
	"crypto/sha256"
	"encoding/binary"
	"image"
	"math"
	"os"
	"path/filepath"
	"sync"

	tfont "github.com/go-text/typesetting/font"
	"github.com/yuantongkang/modao-d2c/internal/securefs"
)

const (
	atlasLimit      = 8 << 20
	atlasHeader     = "MDALPHA1"
	atlasRecordSize = sha256.Size + 4
	atlasMaxSide    = 256
)

type glyphKey [sha256.Size]byte

type glyphCell struct {
	size  image.Point
	alpha []byte
	word  uint32
}

type pendingGlyph struct {
	key   glyphKey
	size  image.Point
	spans coverageSpans
	scale float64
}

// 图集仅存储与颜色无关的 8 位覆盖率。快照中没有文字、字体路径或文档 ID。
// 不同字号、变体、亚像素相位和裁切区域直接由实际轮廓与设备坐标区分。
type glyphAtlas struct {
	path    string
	once    sync.Once
	cells   map[glyphKey]glyphCell
	page    *glyphPage
	mu      sync.Mutex
	pending map[glyphKey]pendingGlyph
	used    int
}

func newGlyphAtlas(home string) *glyphAtlas {
	return &glyphAtlas{path: filepath.Join(home, "cache", "glyphs", "alpha-v1.bin"), pending: make(map[glyphKey]pendingGlyph)}
}

func outlineKey(outline tfont.GlyphOutline, origin pathPoint, scaleX, scaleY float64, size image.Point, s glyphSampling) glyphKey {
	var scratch [512]byte
	data := scratch[:0]
	for _, v := range []float64{origin.x, origin.y, scaleX, scaleY} {
		data = binary.LittleEndian.AppendUint64(data, math.Float64bits(v))
	}
	for _, v := range []int{size.X, size.Y, s.grid, s.levels} {
		data = binary.LittleEndian.AppendUint16(data, uint16(v))
	}
	if s.regular {
		data = append(data, 1)
	} else {
		data = append(data, 0)
	}
	for _, seg := range outline.Segments {
		data = append(data, byte(seg.Op))
		for _, p := range seg.ArgsSlice() {
			data = binary.LittleEndian.AppendUint32(data, math.Float32bits(float32(p.X)))
			data = binary.LittleEndian.AppendUint32(data, math.Float32bits(float32(p.Y)))
		}
	}
	return sha256.Sum256(data)
}

// 设备页发布后只读。一个渲染请求持有一代，换页时仍在途的旧批次可继续
// 使用原有偏移。最后一个读者退出后释放旧页，常驻只保留最新一代。
type glyphPage struct {
	path   string
	file   os.FileInfo
	gpu    residentGPU
	buffer residentSurface
	cells  map[glyphKey]glyphCell
	users  int
}

var currentGlyphPage *glyphPage

func (a *glyphAtlas) acquire() {
	atlasWrite.Lock()
	defer atlasWrite.Unlock()
	gpu, ok := activeGoGPU().(residentGPU)
	info, err := os.Lstat(a.path)
	if !ok || err != nil || !info.Mode().IsRegular() {
		return
	}
	page := currentGlyphPage
	if page == nil || page.path != a.path || page.gpu != gpu || !os.SameFile(info, page.file) || info.ModTime() != page.file.ModTime() || info.Size() != page.file.Size() || info.Mode() != page.file.Mode() {
		cells := readGlyphCells(a.path)
		n := 0
		for _, c := range cells {
			n += len(c.alpha)
		}
		if n == 0 {
			return
		}
		buf := gpu.newSurface(n)
		if buf == nil {
			return
		}
		offset := 0
		for k, c := range cells {
			c.word = uint32(offset / 4)
			end := offset + len(c.alpha)
			copy(buf.bytes()[offset:end], c.alpha)
			c.alpha = buf.bytes()[offset:end:end]
			cells[k] = c
			offset = end
		}
		if !buf.upload() {
			buf.close()
			return
		}
		if page != nil && page.users == 0 {
			page.buffer.close()
		}
		page = &glyphPage{path: a.path, file: info, gpu: gpu, buffer: buf, cells: cells}
		currentGlyphPage = page
	}
	page.users++
	a.page, a.cells = page, page.cells
}

func (a *glyphAtlas) release() {
	if a.page == nil {
		return
	}
	atlasWrite.Lock()
	defer atlasWrite.Unlock()
	a.page.users--
	if a.page != currentGlyphPage && a.page.users == 0 {
		a.page.buffer.close()
	}
	a.page = nil
	a.cells = nil
}

func clearGlyphPage(home string) {
	atlasWrite.Lock()
	defer atlasWrite.Unlock()
	if page := currentGlyphPage; page != nil && page.path == newGlyphAtlas(home).path {
		currentGlyphPage = nil
		if page.users == 0 {
			page.buffer.close()
		}
	}
}

func (a *glyphAtlas) lookup(key glyphKey, size image.Point) glyphCell {
	a.once.Do(a.acquire)
	if cell, ok := a.cells[key]; ok && cell.size == size {
		return cell
	}
	return glyphCell{}
}

func (a *glyphAtlas) queue(g pendingGlyph) {
	a.mu.Lock()
	defer a.mu.Unlock()
	n := len(g.spans.data) + g.size.X*g.size.Y + atlasRecordSize
	if _, ok := a.pending[g.key]; ok || a.used+n > atlasLimit || len(a.pending) >= 8192 {
		return
	}
	a.pending[g.key] = g
	a.used += n
}

// 将相同采样密度的字形纵向排成页，重定位每行区间表。复用路径覆盖率
// 内核，一页一次提交，避免按字形同步。原绘制命令仍拥有自己的区间表。
func rasterAtlasPage(page []pendingGlyph, width, height int, cells map[glyphKey]glyphCell) bool {
	spans := newCoverageSpans(height)
	if spans.data == nil {
		return false
	}
	row := 0
	for _, g := range page {
		base := len(spans.data)/4 - g.size.Y - 1
		for y := range g.size.Y {
			start := binary.LittleEndian.Uint32(g.spans.data[y*4:])
			binary.LittleEndian.PutUint32(spans.data[row*4:], uint32(base)+start)
			row++
		}
		spans.data = append(spans.data, g.spans.data[4*(g.size.Y+1):]...)
	}
	atlas := image.NewAlpha(image.Rect(0, 0, width, height))
	if !spans.rasterize(atlas, page[0].scale) {
		return false
	}
	row = 0
	for _, g := range page {
		w, h := g.size.X, g.size.Y
		alpha := make([]byte, (w*h+3)&^3)
		for y := range h {
			copy(alpha[y*w:], atlas.Pix[row*width:][:w])
			row++
		}
		cells[g.key] = glyphCell{size: g.size, alpha: alpha}
	}
	return true
}

// 一个进程中的并发导出合并快照。跨进程使用同目录原子替换，读者只能
// 看到完整的一代；损坏、版本不匹配或权限错误均按未命中处理。
var atlasWrite sync.Mutex

func (a *glyphAtlas) flush() {
	if len(a.pending) == 0 {
		return
	}
	groups := make(map[float64][]pendingGlyph)
	for _, g := range a.pending {
		groups[g.scale] = append(groups[g.scale], g)
	}
	cells := make(map[glyphKey]glyphCell, len(a.pending))
	for _, group := range groups {
		for len(group) > 0 {
			count, w, h := 0, 0, 0
			for _, g := range group {
				if h+g.size.Y > 8192 {
					break
				}
				count++
				w = max(w, g.size.X)
				h += g.size.Y
			}
			if !rasterAtlasPage(group[:count], (w+3)&^3, h, cells) {
				return
			}
			group = group[count:]
		}
	}
	atlasWrite.Lock()
	defer atlasWrite.Unlock()
	prev := readGlyphCells(a.path)
	buf := []byte(atlasHeader)
	for _, set := range []map[glyphKey]glyphCell{cells, prev} {
		for key, cell := range set {
			if len(buf)+atlasRecordSize+len(cell.alpha)+sha256.Size > atlasLimit {
				continue
			}
			buf = append(buf, key[:]...)
			buf = binary.LittleEndian.AppendUint16(buf, uint16(cell.size.X))
			buf = binary.LittleEndian.AppendUint16(buf, uint16(cell.size.Y))
			buf = append(buf, cell.alpha...)
			delete(prev, key)
		}
	}
	sum := sha256.Sum256(buf)
	_ = securefs.WritePrivateFile(a.path, append(buf, sum[:]...))
}

func readGlyphCells(path string) map[glyphKey]glyphCell {
	data, err := securefs.ReadPrivateFile(path, atlasLimit)
	if err != nil || len(data) < len(atlasHeader)+sha256.Size || !bytes.HasPrefix(data, []byte(atlasHeader)) {
		return nil
	}
	end := len(data) - sha256.Size
	sum := sha256.Sum256(data[:end])
	if !bytes.Equal(sum[:], data[end:]) {
		return nil
	}
	cells := make(map[glyphKey]glyphCell)
	for data = data[len(atlasHeader):end]; len(data) > 0; {
		if len(data) < atlasRecordSize {
			return nil
		}
		key := glyphKey(data[:sha256.Size])
		w, h := int(binary.LittleEndian.Uint16(data[32:])), int(binary.LittleEndian.Uint16(data[34:]))
		if w == 0 || h == 0 || max(w, h) > atlasMaxSide {
			return nil
		}
		n := (w*h + 3) &^ 3
		data = data[atlasRecordSize:]
		if n > len(data) {
			return nil
		}
		cells[key] = glyphCell{size: image.Pt(w, h), alpha: data[:n:n]}
		data = data[n:]
	}
	return cells
}
