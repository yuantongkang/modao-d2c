package modao

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/binary"
	"encoding/gob"
	"hash"
	"image"
	"maps"
	"math"
	"os"
	"path/filepath"
	"slices"
	"strings"

	"github.com/yuantongkang/modao-d2c/internal/securefs"
)

type renderDigest [sha256.Size]byte

// 一帧只保留内容摘要，不能假定 KiwiDoc 不会原地修改，也不保留文档指针。
type framePlan struct {
	root, resources renderDigest
	trees           map[string]renderDigest
	flat            []flatLayer
	base            renderDigest
	fonts           []os.FileInfo
}

func (p *framePlan) sameResources(old *framePlan) bool {
	return p.resources == old.resources && slices.EqualFunc(p.fonts, old.fonts, os.SameFile)
}

type flatLayer struct {
	id     string
	digest renderDigest
	rect   image.Rectangle
}

type framePlanner struct {
	scene    *kiwiScene
	ctx      context.Context
	plan     framePlan
	visiting map[string]bool
	blobs    map[int32]renderDigest
	images   map[string]bool
	text     bool
	buf      bytes.Buffer
	enc      *gob.Encoder
}

func (s *kiwiScene) planFrame(ctx context.Context, root *KiwiNode) *framePlan {
	p := framePlanner{scene: s, ctx: ctx, visiting: make(map[string]bool), blobs: make(map[int32]renderDigest), images: make(map[string]bool)}
	p.plan.trees = make(map[string]renderDigest)
	// 先发出类型表，随后每个节点的编码与之前遍历过的节点无关。gob 保留
	// JSON 忽略的 HasOpacity、HasVisible 等标志。零值指针另行标记。
	p.enc = gob.NewEncoder(&p.buf)
	if p.enc.Encode(KiwiNode{}) != nil {
		return nil
	}
	digest, ok := p.visit(root, 0)
	if !ok {
		return nil
	}
	p.plan.root = digest
	if !p.resourceDigest() {
		return nil
	}
	p.plan.flat = s.flatLayers(root, p.plan.trees)
	return &p.plan
}

func (p *framePlanner) visit(n *KiwiNode, depth int) (renderDigest, bool) {
	id := n.ID()
	if v, ok := p.plan.trees[id]; ok {
		return v, true
	}
	if depth > 64 || p.visiting[id] || p.scene.doc.ByID[id] != n || len(p.plan.trees) >= 16384 || p.ctx.Err() != nil {
		return renderDigest{}, false
	}
	p.visiting[id] = true
	defer delete(p.visiting, id)
	h := sha256.New()
	if !p.dependencies(h, n, depth) {
		return renderDigest{}, false
	}
	p.buf.Reset()
	if p.enc.Encode(n) != nil {
		return renderDigest{}, false
	}
	h.Write(p.buf.Bytes())
	x, y := p.scene.doc.GlobalOrigin(id)
	_ = binary.Write(h, binary.LittleEndian, [2]float64{x, y})
	if depth == 0 {
		h.Sum(p.plan.base[:0])
	}
	for _, child := range p.scene.doc.Children[id] {
		if child == nil {
			return renderDigest{}, false
		}
		v, ok := p.visit(child, depth+1)
		if !ok {
			return renderDigest{}, false
		}
		h.Write(v[:])
	}
	var result renderDigest
	h.Sum(result[:0])
	p.plan.trees[id] = result
	return result, true
}

func (p *framePlanner) dependencies(h hash.Hash, n *KiwiNode, depth int) bool {
	if n == nil || depth > 64 {
		return false
	}
	refs := []KiwiGUID{n.InheritFillStyle, n.InheritStrokeStyle, n.InheritEffectStyle, n.InheritBackgroundStyle, n.InheritTextStyle}
	if n.SymbolData != nil {
		refs = append(refs, n.SymbolData.SymbolID)
		for _, o := range n.SymbolData.SymbolOverrides {
			if !p.dependencies(h, o, depth+1) {
				return false
			}
		}
	}
	for _, o := range n.DerivedSymbolData {
		if !p.dependencies(h, o, depth+1) {
			return false
		}
	}
	for _, ref := range refs {
		if ref.IsUnset() {
			continue
		}
		dep := p.scene.doc.ByID[ref.String()]
		if dep == nil {
			return false
		}
		v, ok := p.visit(dep, depth+1)
		if !ok {
			return false
		}
		h.Write(v[:])
	}
	if n.VectorNetwork != nil {
		h.Write([]byte{1})
		p.blob(h, *n.VectorNetwork)
	} else {
		h.Write([]byte{0})
	}
	for _, paths := range [][]KiwiPathRef{n.FillGeometry, n.StrokeGeometry} {
		for _, r := range paths {
			p.blob(h, r.BlobIndex)
		}
	}
	p.paints(h, n.FillPaints)
	p.paints(h, n.StrokePaints)
	p.paints(h, n.BackgroundPaints)
	if n.TextData != nil {
		p.text = true
		for _, style := range n.TextData.StyleOverrideTable {
			p.paints(h, style.FillPaints)
		}
	}
	return true
}

func (p *framePlanner) paints(h hash.Hash, paints []KiwiPaint) {
	for _, paint := range paints {
		for _, ref := range []*KiwiImageRef{paint.Image, paint.ImageThumbnail} {
			if ref == nil {
				continue
			}
			if ref.DataBlob > 0 || ref.Hash == "" {
				p.blob(h, ref.DataBlob)
			}
			if key := strings.ToLower(strings.TrimSpace(ref.Hash)); assetHashPattern.MatchString(key) {
				p.images[key] = true
			}
		}
	}
}

func (p *framePlanner) blob(h hash.Hash, i int32) {
	v, ok := p.blobs[i]
	if !ok && i >= 0 && int(i) < len(p.scene.doc.Blobs) {
		v = sha256.Sum256(p.scene.doc.Blobs[i])
		p.blobs[i] = v
	}
	h.Write(v[:])
}

func (p *framePlanner) resourceDigest() bool {
	h := sha256.New()
	root := filepath.Join(nativeCacheHome(p.scene.config), "cache")
	var files []string
	if p.text {
		dir := filepath.Join(root, "fonts")
		entries, err := os.ReadDir(dir)
		if err != nil && !os.IsNotExist(err) {
			return false
		}
		for _, f := range entries {
			if !f.IsDir() {
				files = append(files, filepath.Join(dir, f.Name()))
			}
		}
		files = append(files, goTextSystemFontPaths()...)
		for _, name := range slices.Sorted(maps.Keys(p.scene.fonts.paths)) {
			path := p.scene.fonts.paths[name]
			files = append(files, path)
			h.Write([]byte(name + "\x00" + path + "\x00"))
		}
		for _, path := range files {
			info, err := os.Stat(path)
			if os.IsNotExist(err) {
				continue
			}
			if err != nil {
				return false
			}
			p.plan.fonts = append(p.plan.fonts, info)
			h.Write([]byte(path + "\x00"))
			_ = binary.Write(h, binary.LittleEndian, [2]int64{info.Size(), info.ModTime().UnixNano()})
		}
	}
	var keys []string
	for key := range p.images {
		keys = append(keys, key)
	}
	slices.Sort(keys)
	for _, key := range keys {
		data, err := securefs.ReadPrivateFile(filepath.Join(root, "images", key+".bin"), goMaxEncodedImageBytes)
		if err != nil && !os.IsNotExist(err) {
			return false
		}
		h.Write([]byte(key))
		sum := sha256.Sum256(data)
		h.Write(sum[:])
	}
	h.Sum(p.plan.resources[:0])
	return true
}

// 仅对无跨层采样、固定裁切的平面画板缩小重放区域。离屏特效、蒙版、
// 背景读取、复杂变换等由原合成器重放，仍可复用独立子树与未变的 PNG 带。
func (s *kiwiScene) flatLayers(root *KiwiNode, trees map[string]renderDigest) []flatLayer {
	if root.Type != "FRAME" || root.FrameMaskDisabled || root.Size == nil || len(root.Effects) > 0 ||
		!root.InheritEffectStyle.IsUnset() || hasVisibleStroke(root) || !root.InheritStrokeStyle.IsUnset() ||
		root.CornerRadius != 0 || root.CornerIndependent || root.CornerToolIndependent || root.EffectiveOpacity() != 1 || len(root.FillGeometry) != 0 {
		return nil
	}
	layers := make([]flatLayer, 0, len(s.doc.Children[root.ID()]))
	for _, n := range s.doc.Children[root.ID()] {
		switch n.Type {
		case "TEXT":
			// 文字在透明底板上会根据整个行框的透明度决定混合次序。
			if !canSkipSolidRectMask(root, s.scale) || !root.InheritFillStyle.IsUnset() {
				return nil
			}
			paint := root.FillPaints[0]
			if paint.Color == nil || paint.Color.A != 1 || paint.HasOpacity && paint.Opacity != 1 || paint.HasVisible && !paint.Visible {
				return nil
			}
		case "RECTANGLE", "ROUNDED_RECTANGLE", "ELLIPSE":
		default:
			return nil
		}
		if n.Size == nil || n.Mask || n.IsStateGroup || n.SymbolData != nil || len(s.doc.Children[n.ID()]) != 0 ||
			len(n.FillGeometry) != 0 || len(n.Effects) != 0 || !n.InheritEffectStyle.IsUnset() ||
			!n.InheritStrokeStyle.IsUnset() || hasVisibleStroke(n) || !isNormalBlendMode(n.BlendMode) {
			return nil
		}
		x, y := 0., 0.
		if m := n.Transform; m != nil {
			if !paintMatrixFinite(*m) || m.M00 != 1 || m.M11 != 1 || m.M01 != 0 || m.M10 != 0 {
				return nil
			}
			x, y = m.M02*s.scale, m.M12*s.scale
		}
		w, h := n.Size.X*s.scale, n.Size.Y*s.scale
		if !isFinitePositive(w) || !isFinitePositive(h) || w > 32768 || h > 32768 || math.Abs(x) > 1e8 || math.Abs(y) > 1e8 {
			return nil
		}
		r := image.Rect(int(math.Floor(x)), int(math.Floor(y)), int(math.Ceil(x+w)), int(math.Ceil(y+h))).Inset(-2)
		layers = append(layers, flatLayer{n.ID(), trees[n.ID()], r})
	}
	return layers
}

func (p *framePlan) damage(old *framePlan) image.Rectangle {
	if old == nil || old.flat == nil || p.flat == nil || p.base != old.base || !p.sameResources(old) {
		return image.Rectangle{}
	}
	var dirty image.Rectangle
	for i := range max(len(old.flat), len(p.flat)) {
		if i < len(old.flat) && i < len(p.flat) && old.flat[i] == p.flat[i] {
			continue
		}
		if i < len(old.flat) {
			dirty = dirty.Union(old.flat[i].rect)
		}
		if i < len(p.flat) {
			dirty = dirty.Union(p.flat[i].rect)
		}
	}
	return dirty
}
