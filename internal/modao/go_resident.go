package modao

import (
	"bytes"
	"context"
	"image"
	"slices"
	"sync"
	"sync/atomic"
)

// GPU 原图和编码结果各自有独立的生命周期。Metal 直接暴露共享页，
// D3D11 用影子副本检测变化，只把需要重新过滤的行写入设备。
type residentSurface interface {
	bytes() []byte
	upload() bool
	draw(pixelParams, pixelPlane, pixelPlane) bool
	filter(dst []byte, stride, y, h, factor, sourceWidth int) bool
	close()
}
type residentGPU interface{ newSurface(int) residentSurface }

type sharedFrameUpdater interface {
	update(*image.NRGBA, image.Rectangle, int, []bool) bool
}

const (
	residentLimit = 192 << 20
	layerLimit    = 32 << 20
	surfaceLimit  = 96 << 20
)

type boardKey struct {
	home, document, id, capture string
	gpu                         residentGPU
	scale                       float64
	ssaa, offline               bool
}

type residentFrame struct {
	key       boardKey
	plan      *framePlan
	surface   residentSurface
	size      image.Point
	left, top float64
	bands     []pngBand
	layers    map[layerKey]savedLayer
	texts     map[layerKey]savedText
	memory    int
	done      chan struct{}
	discard   bool
}

// 已借出的画板不参与淘汰。同一画板的更新串行，不同画板可以并行绘制。
type boardCache struct {
	mu     sync.Mutex
	idle   []*residentFrame
	busy   map[boardKey]*residentFrame
	memory int
}

var boards = boardCache{busy: make(map[boardKey]*residentFrame)}

func (c *boardCache) take(ctx context.Context, key boardKey) *residentFrame {
	for {
		c.mu.Lock()
		if active := c.busy[key]; active != nil {
			done := active.done
			c.mu.Unlock()
			select {
			case <-ctx.Done():
				return nil
			case <-done:
				continue
			}
		}
		frame := &residentFrame{key: key}
		for i, f := range c.idle {
			if f.key == key {
				c.idle = slices.Delete(c.idle, i, i+1)
				c.memory -= f.memory
				frame = f
				break
			}
		}
		frame.done = make(chan struct{})
		c.busy[key] = frame
		c.mu.Unlock()
		return frame
	}
}

func (c *boardCache) put(f *residentFrame) {
	c.mu.Lock()
	defer c.mu.Unlock()
	delete(c.busy, f.key)
	close(f.done)
	if f.surface == nil {
		return
	}
	if f.plan == nil || f.discard || f.memory > residentLimit {
		f.surface.close()
		return
	}
	for len(c.idle) >= 8 || c.memory+f.memory > residentLimit {
		old := c.idle[0]
		c.idle[0] = nil
		c.idle = c.idle[1:]
		c.memory -= old.memory
		old.surface.close()
	}
	c.idle = append(c.idle, f)
	c.memory += f.memory
}

func (c *boardCache) clearHome(home string) {
	c.mu.Lock()
	defer c.mu.Unlock()
	for _, f := range c.busy {
		if f.key.home == home {
			f.discard = true
		}
	}
	keep := c.idle[:0]
	for _, f := range c.idle {
		if f.key.home == home {
			c.memory -= f.memory
			f.surface.close()
		} else {
			keep = append(keep, f)
		}
	}
	clear(c.idle[len(keep):])
	c.idle = keep
}

type frameUpdate struct {
	frame  *residentFrame
	plan   *framePlan
	damage image.Rectangle
	mu     sync.Mutex
	saved  map[layerKey]savedLayer
	texts  map[layerKey]savedText
	used   int
}

func (s *kiwiScene) beginFrame(ctx context.Context, root *KiwiNode, capture string, ssaa bool) *frameUpdate {
	gpu, ok := activeGoGPU().(residentGPU)
	if !ok || s.noCache || s.disableBatch {
		return nil
	}
	plan := s.planFrame(ctx, root)
	if plan == nil {
		return nil
	}
	key := boardKey{nativeCacheHome(s.config), s.document, root.ID(), capture, gpu, s.scale, ssaa, s.offline}
	frame := boards.take(ctx, key)
	if frame == nil {
		return nil
	}
	u := &frameUpdate{frame: frame, plan: plan, saved: make(map[layerKey]savedLayer), texts: make(map[layerKey]savedText)}
	if frame.plan != nil && !plan.sameResources(frame.plan) {
		// CapturePack 会重复使用同一场景。替换磁盘资源后也要丢掉场景内按路径缓存的旧解码结果。
		s.fonts = goFontCache{paths: s.fonts.paths}
		s.sharedImages = &goImageCache{}
		frame.layers = nil
		frame.texts = nil
	}
	u.damage = plan.damage(frame.plan).Intersect(image.Rectangle{Max: frame.size})
	return u
}

func (u *frameUpdate) unchanged() bool {
	old := u.frame.plan
	return old != nil && old.root == u.plan.root && u.plan.sameResources(old)
}

func (u *frameUpdate) visible(children []*KiwiNode) []*KiwiNode {
	if u == nil || u.damage.Empty() {
		return children
	}
	visible := make([]*KiwiNode, 0, len(children))
	for i, layer := range u.plan.flat {
		if layer.rect.Overlaps(u.damage) {
			visible = append(visible, children[i])
		}
	}
	return visible
}

// 相交图层按原顺序重放。脏区以外的临时画布可能没有绘制，绝不能覆盖常驻像素。
func (u *frameUpdate) encode(ctx context.Context, s *kiwiScene, pixels *image.NRGBA, left, top float64) ([]pngBand, error) {
	f := u.frame
	size := pixels.Rect.Size()
	n := size.X * size.Y * 4
	factor := 1
	if f.key.ssaa {
		factor = 2
	}
	out := size.Div(factor)
	if out.X <= 0 || out.Y <= 0 || n > surfaceLimit || pixels.Stride != size.X*4 || len(pixels.Pix) < n {
		return nil, nil
	}
	full := f.surface == nil || f.size != size
	if full {
		if f.surface != nil {
			f.surface.close()
		}
		f.surface = f.key.gpu.newSurface(n)
		f.bands = nil
		if f.surface == nil {
			return nil, nil
		}
	}
	// 设备错误或取消时，put 丢弃更新到一半的画布，后续请求重新生成。
	f.plan = nil
	src, dst := pixels.Pix[:n], f.surface.bytes()
	stride := 4*out.X + 1
	rows := max(1, pngBandBytes/stride)
	var dirty []bool
	if full {
		copy(dst, src)
	} else {
		dirty = make([]bool, len(f.bands))
		area := u.damage
		if area.Empty() {
			area = image.Rectangle{Max: size}
		}
		updater, ok := f.surface.(sharedFrameUpdater)
		if !ok || area.Dx()*area.Dy() < 256<<10 || !updater.update(pixels, area, rows*factor, dirty) {
			for y := area.Min.Y; y < area.Max.Y; y++ {
				start := y*pixels.Stride + area.Min.X*4
				end := start + 4*area.Dx()
				if bytes.Equal(src[start:end], dst[start:end]) {
					continue
				}
				copy(dst[start:end], src[start:end])
				if y < out.Y*factor {
					dirty[y/factor/rows] = true
				}
			}
		}
	}
	bands, err := s.compressBands(ctx, out, f.bands, dirty, func(buf []byte, y, h int) bool {
		return f.surface.filter(buf, stride, y, h, factor, size.X)
	})
	if err != nil || bands == nil || ctx.Err() != nil {
		if !u.damage.Empty() {
			copy(src, dst)
		}
		return nil, err
	}
	f.plan, f.size, f.left, f.top, f.bands, f.layers = u.plan, size, left, top, bands, u.saved
	f.texts = u.texts
	f.memory = n + u.used + len(u.plan.trees)*192
	if gpu := activeGoGPU(); gpu != nil && gpu.Info().Backend != "metal" {
		f.memory += n
	}
	for i := range bands {
		f.memory += bands[i].data.Cap()
	}
	return bands, nil
}

// 复用独立离屏子树时，仍向本次渲染收取相同的节点数与像素预算。
type layerTally struct {
	parent        *layerTally
	nodes, pixels atomic.Int64
}

type layerKey struct {
	digest       renderDigest
	canvas, clip image.Rectangle
	offset       pathPoint
	depth        int
	supersampled bool
}
type savedLayer struct {
	rect          image.Rectangle
	pix           []byte
	left, top     float64
	nodes, pixels int
}

// 直绘文字依赖当前底板，只缓存排版后的落点和字形键。换页后重新解析
// 图集偏移；底板透明度也必须在当前帧重新判定。
type savedText struct {
	bounds, visible image.Rectangle
	boxes           []image.Rectangle
	keys            []glyphKey
	paint           KiwiPaint
}

func (u *frameUpdate) saveText(key layerKey, text savedText) {
	u.mu.Lock()
	defer u.mu.Unlock()
	n := cap(text.keys)*32 + cap(text.boxes)*32 + 512
	if _, ok := u.texts[key]; !ok && n+u.used <= layerLimit {
		u.texts[key] = text
		u.used += n
	}
}

func (s *kiwiScene) replayText(w renderWindow) bool {
	text, ok := s.update.frame.texts[*w.textKey]
	if !ok {
		return false
	}
	area := text.bounds.Add(w.backdropOrigin)
	if w.canExpand && !area.In(w.backdrop.Rect) {
		return false
	}
	visible := text.bounds.Intersect(w.backdrop.Rect.Sub(w.backdropOrigin))
	if !w.clip.Empty() {
		visible = visible.Intersect(w.clip)
	}
	if visible != text.visible {
		return false
	}
	b := glyphBatch{boxes: text.boxes, bytes: 20 * len(text.boxes), spans: make([]coverageSpans, len(text.boxes))}
	for i, box := range text.boxes {
		cell := s.atlas.lookup(text.keys[i], box.Size())
		if cell.alpha == nil {
			return false
		}
		b.spans[i].atlasWord = cell.word
		b.bounds = b.bounds.Union(box)
	}
	b.atlas = s.atlas.page.buffer
	target := *w.backdrop.SubImage(visible.Add(w.backdropOrigin)).(*image.NRGBA)
	target.Rect = visible
	if !b.drawOnBackdrop(&target, text.paint, w, area) {
		return false
	}
	s.update.saveText(*w.textKey, text)
	return true
}

func (u *frameUpdate) save(key layerKey, l savedLayer, clone bool) {
	u.mu.Lock()
	defer u.mu.Unlock()
	if _, ok := u.saved[key]; ok || len(l.pix)+u.used > layerLimit {
		return
	}
	if clone {
		l.pix = bytes.Clone(l.pix)
	}
	u.saved[key] = l
	u.used += len(l.pix)
}

func (s *kiwiScene) renderResolved(ctx context.Context, n *KiwiNode, depth int, res *resolvedNode, w renderWindow) (*image.NRGBA, float64, float64, error) {
	u := s.update
	if u == nil || depth == 0 || w.backdrop != nil || w.derivedInstance || res.derivedInstance || len(res.overrides) != 0 || s.doc.ByID[n.ID()] != n {
		return s.rasterResolved(ctx, n, depth, res, w)
	}
	digest, ok := u.plan.trees[n.ID()]
	if !ok {
		return s.rasterResolved(ctx, n, depth, res, w)
	}
	key := layerKey{digest, w.canvas, w.clip, w.offset, depth, w.supersampled}
	if l, ok := u.frame.layers[key]; ok {
		if s.incNodes(l.nodes) > 16384 || s.consumePixels(l.pixels) < 0 {
			return nil, 0, 0, ErrGoRenderUnsupported
		}
		img := s.pool.allocNRGBARaw(l.rect)
		copy(img.Pix, l.pix)
		u.save(key, l, false)
		return img, l.left, l.top, ctx.Err()
	}
	tally := &layerTally{parent: s.tally}
	s.tally = tally
	img, x, y, err := s.rasterResolved(ctx, n, depth, res, w)
	s.tally = tally.parent
	if err == nil && img != nil && img.Stride == 4*img.Rect.Dx() && len(img.Pix) == img.Stride*img.Rect.Dy() {
		u.save(key, savedLayer{img.Rect, img.Pix, x, y, int(tally.nodes.Load()), int(tally.pixels.Load())}, true)
	}
	return img, x, y, err
}
