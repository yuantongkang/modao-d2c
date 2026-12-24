package modao

import (
	"context"
	"errors"
	"fmt"
	"math"
)

// resolvedNode 是对 Kiwi 节点完成组件实例覆盖、样式继承与效果分类后的只读视图。
// 所有渲染路径（Direct-to-Canvas 与离屏 SaveLayer）共用同一份解析结果，
// 避免样式合并、效果优先级或边界校验在不同路径间漂移。
type resolvedNode struct {
	node              KiwiNode
	children          []*KiwiNode
	overrides         []*KiwiNode
	childScaleX       float64
	childScaleY       float64
	derivedInstance   bool
	opacity           float64
	emptyInstance     bool
	backdropEffect    *KiwiEffect
	dropShadows       []KiwiEffect
	innerShadows      []KiwiEffect
	foregroundEffects []KiwiEffect
}

func (r *resolvedNode) hasBackdrop() bool {
	return r.backdropEffect != nil
}

func (r *resolvedNode) hasGlass() bool {
	return r.backdropEffect != nil && r.backdropEffect.Type == effectGlass
}

func (r *resolvedNode) hasVisibleFill() bool {
	for _, p := range r.node.FillPaints {
		if (!p.HasVisible || p.Visible) && (!p.HasOpacity || p.Opacity > 0) {
			return true
		}
	}
	return false
}

func (r *resolvedNode) hasNonNormalFillBlend() bool {
	for _, p := range r.node.FillPaints {
		if p.HasVisible && !p.Visible {
			continue
		}
		if !isNormalBlendMode(p.BlendMode) {
			return true
		}
	}
	return false
}

// resolveNode 统一解析节点类型、可见性、组件实例母版与派生覆盖、继承样式以及效果管线分层。
func (scene *kiwiScene) resolveNode(ctx context.Context, node *KiwiNode, depth int, overrides []*KiwiNode, window renderWindow) (*resolvedNode, error) {
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	if node == nil {
		return nil, fmt.Errorf("%w：缺少节点", ErrGoRenderUnsupported)
	}
	switch node.Type {
	case "VECTOR", "BOOLEAN_OPERATION", "STAR", "LINE", "REGULAR_POLYGON", "RECTANGLE", "ROUNDED_RECTANGLE", "ELLIPSE", "FRAME", "GROUP", "TEXT", "INSTANCE", "SYMBOL", "COMPONENT", "SECTION":
	default:
		return nil, fmt.Errorf("%w：节点类型 %s", ErrGoRenderUnsupported, node.Type)
	}
	if depth > 64 || !node.IsVisible() || (depth > 0 && (node.InternalOnly || node.IsStateGroup)) {
		return nil, fmt.Errorf("%w：图层结构、可见性或嵌套深度", ErrGoRenderUnsupported)
	}
	if !isSupportedBlendMode(node.BlendMode) {
		return nil, fmt.Errorf("%w：混合模式 %s", ErrGoRenderUnsupported, node.BlendMode)
	}

	res := &resolvedNode{
		node:            *node,
		children:        scene.doc.Children[node.ID()],
		overrides:       overrides,
		childScaleX:     1,
		childScaleY:     1,
		derivedInstance: window.derivedInstance,
	}
	local := &res.node

	// 普通编组不裁切子图层的阴影和模糊外扩。
	if local.Type == "GROUP" && !local.HasFrameMask {
		local.FrameMaskDisabled = true
	}

	if node.Type == "INSTANCE" {
		if node.SymbolData == nil {
			return nil, fmt.Errorf("%w：实例缺少组件信息", ErrGoRenderUnsupported)
		}
		master := scene.doc.ByID[node.SymbolData.SymbolID.String()]
		if master == nil || master.Size == nil || !isFinitePositive(master.Size.X) || !isFinitePositive(master.Size.Y) {
			return nil, fmt.Errorf("%w：找不到组件母版或尺寸", ErrGoRenderUnsupported)
		}
		instanceSize := node.Size
		if instanceSize == nil || !isFinitePositive(instanceSize.X) || !isFinitePositive(instanceSize.Y) {
			instanceSize = master.Size
			local.Size = master.Size
		}
		// 合并顺序：内层 symbolOverrides -> 内层 derivedSymbolData -> 外层 overrides（含外层 derivedSymbolData）。
		// 派生数据已将子图层几何、尺寸、描边与圆角换算到实例坐标系，此时不再额外乘以实例缩放比。
		merged := make([]*KiwiNode, 0, len(node.SymbolData.SymbolOverrides)+len(node.DerivedSymbolData)+len(overrides))
		merged = append(merged, node.SymbolData.SymbolOverrides...)
		merged = append(merged, node.DerivedSymbolData...)
		merged = append(merged, overrides...)
		res.overrides = merged
		if len(node.DerivedSymbolData) > 0 || window.derivedInstance {
			res.childScaleX, res.childScaleY = 1, 1
			res.derivedInstance = true
		} else {
			res.childScaleX, res.childScaleY = instanceSize.X/master.Size.X, instanceSize.Y/master.Size.Y
		}
		master, res.overrides = instanceChild(master, res.overrides)
		if !master.IsVisible() || master.EffectiveOpacity() == 0 {
			res.emptyInstance = true
			res.children = nil
			return res, nil
		}
		res.children = scene.doc.Children[master.ID()]
		if len(local.FillPaints) == 0 {
			local.FillPaints = master.FillPaints
		}
		if len(local.BackgroundPaints) == 0 {
			local.BackgroundPaints = master.BackgroundPaints
		}
		if len(local.StrokePaints) == 0 {
			local.StrokePaints = master.StrokePaints
		}
		if !local.HasStrokeWeight && master.HasStrokeWeight {
			local.StrokeWeight, local.HasStrokeWeight = master.StrokeWeight, true
		}
		if local.StrokeAlign == "" {
			local.StrokeAlign = master.StrokeAlign
		}
		if local.StrokeCap == "" {
			local.StrokeCap = master.StrokeCap
		}
		if local.StrokeJoin == "" {
			local.StrokeJoin = master.StrokeJoin
		}
		if len(local.DashPattern) == 0 {
			local.DashPattern = master.DashPattern
		}
		if !local.BorderIndep && local.BorderTop == 0 && local.BorderBottom == 0 && local.BorderLeft == 0 && local.BorderRight == 0 {
			local.BorderIndep = master.BorderIndep
			local.BorderTop, local.BorderBottom = master.BorderTop, master.BorderBottom
			local.BorderLeft, local.BorderRight = master.BorderLeft, master.BorderRight
		}
		if !local.HasCornerRadius {
			local.CornerRadius = master.CornerRadius
		}
		if !local.CornerIndependent && !local.CornerToolIndependent && !local.HasCornerTopLeft && !local.HasCornerTopRight && !local.HasCornerBottomLeft && !local.HasCornerBottomRight {
			local.CornerIndependent = master.CornerIndependent
			local.CornerToolIndependent = master.CornerToolIndependent
			local.CornerTopLeft, local.HasCornerTopLeft = master.CornerTopLeft, master.HasCornerTopLeft
			local.CornerTopRight, local.HasCornerTopRight = master.CornerTopRight, master.HasCornerTopRight
			local.CornerBottomLeft, local.HasCornerBottomLeft = master.CornerBottomLeft, master.HasCornerBottomLeft
			local.CornerBottomRight, local.HasCornerBottomRight = master.CornerBottomRight, master.HasCornerBottomRight
		}
		if local.ArcData == nil {
			local.ArcData = master.ArcData
		}
		if len(local.Effects) == 0 {
			local.Effects = master.Effects
		}
		if !local.HasFrameMask {
			local.FrameMaskDisabled = master.FrameMaskDisabled
		}
		local.HasOpacity, local.Opacity = true, node.EffectiveOpacity()*master.EffectiveOpacity()
	}

	if !local.InheritEffectStyle.IsUnset() {
		style := scene.doc.ByID[local.InheritEffectStyle.String()]
		if style == nil {
			return nil, fmt.Errorf("%w：缺少引用的效果样式 %s（图层 %s）", ErrGoRenderUnsupported, local.InheritEffectStyle.String(), local.ID())
		}
		local.Effects = style.Effects
	}
	if local.Type == "BOOLEAN_OPERATION" && len(local.FillGeometry) > 0 {
		res.children = nil
	}
	if len(local.FillPaints) == 0 {
		local.FillPaints = local.BackgroundPaints
	}
	if !local.InheritFillStyle.IsUnset() {
		style := scene.doc.ByID[local.InheritFillStyle.String()]
		if style == nil || len(style.FillPaints) == 0 {
			return nil, fmt.Errorf("%w：缺少引用的填充样式", ErrGoRenderUnsupported)
		}
		local.FillPaints = style.FillPaints
	}
	if !local.InheritStrokeStyle.IsUnset() {
		if style := scene.doc.ByID[local.InheritStrokeStyle.String()]; style != nil && len(style.StrokePaints) > 0 {
			local.StrokePaints = style.StrokePaints
		}
	}

	opacity := local.EffectiveOpacity()
	if !paintFinite(opacity) || opacity < 0 || opacity > 1 {
		return nil, errors.New("图层透明度无效")
	}
	res.opacity = opacity
	local.HasOpacity = false

	if window.supersampled && depth == 0 && len(local.FillPaints) == 1 {
		paint := local.FillPaints[0]
		if paint.HasOpacity && paint.Opacity >= 0 && paint.Opacity <= 1 {
			paint.Opacity = math.Round(255*paint.Opacity) / 255
			local.FillPaints = []KiwiPaint{paint}
		}
	}

	// 按 FusionCore/Figma 渲染语义将可见效果分层归类：
	// Backdrop (BACKGROUND_BLUR / GLASS 互斥取首) -> DropShadow -> Fill -> Children -> InnerShadow -> Stroke -> Glass Pass 1 -> ForegroundEffect。
	for _, effect := range local.Effects {
		if effect.HasVisible && !effect.Visible {
			continue
		}
		switch effect.Type {
		case effectBackdropBlur, effectGlass:
			if res.backdropEffect == nil {
				copied := effect
				res.backdropEffect = &copied
			}
		case effectDropShadow:
			res.dropShadows = append(res.dropShadows, effect)
		case effectInnerShadow:
			res.innerShadows = append(res.innerShadows, effect)
		case effectForegroundBlur, effectLayerBlur, effectSaturation:
			res.foregroundEffects = append(res.foregroundEffects, effect)
		default:
			return nil, fmt.Errorf("%w：效果 %s", ErrGoRenderUnsupported, effect.Type)
		}
	}

	return res, nil
}
