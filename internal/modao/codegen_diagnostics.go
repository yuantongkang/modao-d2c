package modao

import (
	"fmt"
	"sort"
	"strings"
)

// InspectDesignInput extracts layer hierarchy, component usage, assets, tokens,
// color palette, and diagnostics from any supported Modao or Figma input JSON.
func InspectDesignInput(data []byte) (*InspectResult, error) {
	roots, _, inputDiag, err := ParseDesignInput(data)
	if err != nil {
		return nil, err
	}
	res := extractInspectMetadata(roots, inputDiag)
	return &res, nil
}

// ExtractDesignTokens returns only the extracted design tokens from any input.
func ExtractDesignTokens(data []byte) (*ExtractedTokens, error) {
	inspected, err := InspectDesignInput(data)
	if err != nil {
		return nil, err
	}
	return &inspected.Tokens, nil
}

func extractInspectMetadata(roots []*SpecNode, initialDiag []string) InspectResult {
	var layers []LayerInfo
	var assets []AssetRef
	colorSet := map[string]struct{}{}
	spacingSet := map[float64]struct{}{}
	typoSet := map[string]struct{}{}
	radiusSet := map[string]struct{}{}
	vars := map[string]string{}
	compMap := map[string]*SpecComponentUsage{}
	seenAsset := map[string]bool{}

	var visit func(n *SpecNode, parentID string)
	visit = func(n *SpecNode, parentID string) {
		if n == nil {
			return
		}
		layers = append(layers, LayerInfo{
			ID:          n.ID,
			Name:        n.Name,
			Type:        n.Type,
			ParentID:    parentID,
			Width:       n.W,
			Height:      n.H,
			ComponentID: n.ComponentID,
		})
		if n.ComponentID != "" {
			c := compMap[n.ComponentID]
			if c == nil {
				c = &SpecComponentUsage{ComponentID: n.ComponentID, Name: n.Name}
				compMap[n.ComponentID] = c
			}
			c.InstanceCount++
		}
		if n.Radius != "" {
			radiusSet[n.Radius] = struct{}{}
		}
		if n.Layout != nil {
			for _, v := range []float64{n.Layout.Gap, n.Layout.CounterGap, n.Layout.PaddingTop, n.Layout.PaddingR, n.Layout.PaddingB, n.Layout.PaddingL, n.Layout.GridColGap, n.Layout.GridRowGap} {
				if v > 0 {
					spacingSet[v] = struct{}{}
				}
			}
		}
		for _, c := range n.Fills {
			if strings.HasPrefix(c, "#") || strings.HasPrefix(c, "rgba(") {
				colorSet[c] = struct{}{}
			}
		}
		for _, p := range n.FillPaints {
			if p.Color != "" {
				colorSet[p.Color] = struct{}{}
				if p.VariableName != "" {
					vars["--"+toKebabIdent(p.VariableName, "color")] = p.Color
				}
			}
			for _, st := range p.Stops {
				if st.Color != "" {
					colorSet[st.Color] = struct{}{}
				}
			}
		}
		if n.StrokeDetails != nil {
			for _, p := range n.StrokeDetails.Paints {
				if p.Color != "" {
					colorSet[p.Color] = struct{}{}
					if p.VariableName != "" {
						vars["--"+toKebabIdent(p.VariableName, "color")] = p.Color
					}
				}
			}
		}
		for _, h := range n.ImageHashes {
			key := n.ID + "|" + h
			if !seenAsset[key] {
				seenAsset[key] = true
				assets = append(assets, AssetRef{
					NodeID:   n.ID,
					ImageRef: h,
				})
			}
		}
		if t := n.Text; t != nil {
			if t.Color != "" {
				colorSet[t.Color] = struct{}{}
			}
			sig := strings.TrimSpace(fmt.Sprintf("%s %spx %s", t.FontFamily, fmtCodeNum(t.FontSize), fmtCodeNum(t.FontWeight)))
			if sig != "" {
				typoSet[sig] = struct{}{}
			}
		}
		for _, ch := range n.Children {
			visit(ch, n.ID)
		}
	}
	for _, r := range roots {
		visit(r, "")
	}

	var spacings []float64
	for sp := range spacingSet {
		spacings = append(spacings, sp)
	}
	sort.Float64s(spacings)

	var comps []SpecComponentUsage
	for _, c := range compMap {
		comps = append(comps, *c)
	}
	sort.Slice(comps, func(i, j int) bool { return comps[i].ComponentID < comps[j].ComponentID })

	if layers == nil {
		layers = []LayerInfo{}
	}
	if comps == nil {
		comps = []SpecComponentUsage{}
	}
	if assets == nil {
		assets = []AssetRef{}
	}
	colors := sortedKeys(colorSet)
	if colors == nil {
		colors = []string{}
	}
	if spacings == nil {
		spacings = []float64{}
	}
	typos := sortedKeys(typoSet)
	if typos == nil {
		typos = []string{}
	}
	diag := append([]string(nil), initialDiag...)
	if diag == nil {
		diag = []string{}
	}

	return InspectResult{
		Layers:     layers,
		Components: comps,
		Assets:     assets,
		Tokens: ExtractedTokens{
			Colors:     colors,
			Spacing:    spacings,
			Typography: typos,
			Radii:      sortedKeys(radiusSet),
			Variables:  vars,
		},
		Palette:     extractColorPalette(roots),
		Diagnostics: diag,
	}
}

func extractColorPalette(roots []*SpecNode) ColorPalette {
	white := rgbaColor{R: 255, G: 255, B: 255, A: 1}
	black := rgbaColor{R: 0, G: 0, B: 0, A: 1}
	seenColors := map[string]bool{}
	seenGrads := map[string]bool{}
	var colors []PaletteColor
	var grads []PaletteGradient

	addColor := func(raw string) {
		c, ok := parseColorString(raw)
		if !ok {
			return
		}
		key := c.css()
		if seenColors[key] {
			return
		}
		seenColors[key] = true
		twName, _ := NearestTailwindColor(c)
		op := round2(c.A)
		if op >= 0.995 {
			op = 0
		}
		colors = append(colors, PaletteColor{
			Hex:           c.hex6(),
			Opacity:       op,
			TailwindName:  twName,
			ContrastWhite: contrastRatio(c, white),
			ContrastBlack: contrastRatio(c, black),
		})
	}
	addGrad := func(p SpecPaint) {
		css := paintToCSSGradient(p)
		if css == "" || seenGrads[css] {
			return
		}
		seenGrads[css] = true
		grads = append(grads, PaletteGradient{Type: p.Type, CSSPreview: css})
	}

	var visit func(*SpecNode)
	visit = func(n *SpecNode) {
		if n == nil {
			return
		}
		for _, c := range n.Fills {
			addColor(c)
		}
		for _, p := range n.FillPaints {
			if p.Type == "SOLID" {
				addColor(p.Color)
			} else if strings.HasPrefix(p.Type, "GRADIENT_") {
				addGrad(p)
			}
		}
		if n.StrokeDetails != nil {
			for _, p := range n.StrokeDetails.Paints {
				if p.Type == "SOLID" {
					addColor(p.Color)
				}
			}
		}
		if n.Text != nil && n.Text.Color != "" {
			addColor(n.Text.Color)
		}
		for _, ch := range n.Children {
			visit(ch)
		}
	}
	for _, r := range roots {
		visit(r)
	}
	if colors == nil {
		colors = []PaletteColor{}
	}
	return ColorPalette{Colors: colors, Gradients: grads}
}

func collectConvertDiagnostics(roots []*SpecNode, opts CodegenOptions) []string {
	target := opts.Target
	isNative := target == "flutter" || target == "swiftui" || target == "compose"
	isTailwind := target == "tailwind" || target == "react-tailwind" || target == "vue-tailwind" || target == "twig"

	seen := map[string]bool{}
	var out []string
	warn := func(n *SpecNode, msg string) {
		label := n.Name
		if label == "" {
			label = n.ID
		}
		full := label + " (" + n.ID + "): " + msg
		if !seen[full] {
			seen[full] = true
			out = append(out, full)
		}
	}

	var visit func(*SpecNode)
	visit = func(n *SpecNode) {
		if n == nil {
			return
		}
		if n.IsMask && isNative {
			warn(n, fmt.Sprintf("%s 不支持完整保留该遮罩（%s），请核对裁切结果", target, n.MaskType))
		}
		if n.Layout != nil && n.Layout.StrokesIncluded {
			warn(n, "自动布局启用了 strokesIncludedInLayout，导出间距可能存在细微差异")
		}
		if nodeHasImage(n) {
			if _, hasAsset := opts.Assets[n.ID]; !hasAsset && opts.AssetPrefix == "" {
				switch target {
				case "compose":
					warn(n, "图片填充使用占位符，导出 Android 工程或传入 --asset 可嵌入 drawable 资源")
				case "swiftui":
					warn(n, "图片填充使用占位符，导出 SwiftUI 工程或传入 --asset 可嵌入 Assets.xcassets")
				default:
					warn(n, "图片填充使用占位图，可通过 --asset 指定本地 PNG 替换")
				}
			}
		}
		if isVectorLikeNode(n) && (!opts.EmbedVectors || (len(n.FillGeometry) == 0 && len(n.StrokeGeometry) == 0 && n.SVG == "")) {
			if _, hasAsset := opts.Assets[n.ID]; !hasAsset {
				warn(n, "矢量图层缺少内联路径或 --asset 切图，已按占位容器导出")
			}
		}
		if len(n.FillPaints) > 1 {
			if isNative {
				warn(n, fmt.Sprintf("%s 简化了多层叠加填充，仅保留主填充", target))
			}
		}
		for _, p := range n.FillPaints {
			if p.Type == "GRADIENT_DIAMOND" && (target == "swiftui" || target == "compose") {
				warn(n, fmt.Sprintf("%s 不直接支持菱形渐变，已降级处理", target))
			}
			if p.Type == "GRADIENT_ANGULAR" && target == "compose" {
				warn(n, "Compose 不直接支持角度渐变，已降级为线性渐变")
			}
		}
		if sd := n.StrokeDetails; sd != nil {
			unequal := (sd.Top != sd.Right || sd.Right != sd.Bottom || sd.Bottom != sd.Left) && (sd.Top > 0 || sd.Right > 0 || sd.Bottom > 0 || sd.Left > 0)
			if unequal && (target == "swiftui" || target == "compose") {
				warn(n, fmt.Sprintf("%s 对不等宽边框使用统一描边近似", target))
			}
			if unequal && isTailwind && (sd.Align == "CENTER" || sd.Align == "OUTSIDE") {
				warn(n, "Tailwind 对不等宽边框按内描边绘制")
			}
		}
		for _, ef := range n.EffectDetails {
			if ef.Type == "INNER_SHADOW" && target == "swiftui" {
				warn(n, "SwiftUI 缺少原生内阴影，请按需补充自定义遮罩")
			}
			if ef.Type == "BACKGROUND_BLUR" && isNative {
				warn(n, fmt.Sprintf("%s 背景毛玻璃需结合目标平台 Material / BlurView 复核", target))
			}
		}
		if n.Text != nil && len(n.FillPaints) > 0 && strings.HasPrefix(n.FillPaints[0].Type, "GRADIENT_") && isNative {
			warn(n, fmt.Sprintf("%s 文本使用渐变首色近似", target))
		}
		for _, ch := range n.Children {
			visit(ch)
		}
	}
	for _, r := range roots {
		visit(r)
	}
	return out
}
