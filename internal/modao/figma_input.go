package modao

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"math"
	"net/http"
	"net/url"
	"regexp"
	"sort"
	"strconv"
	"strings"
	"time"
)

// ParseDesignInput normalizes Modao design-spec.json, Modao raw dsl.json, and
// Figma REST JSON (single node, node array, JSON_REST_V1 wrapper, or GET file
// nodes response) into a slice of root SpecNodes plus optional DesignSpec and
// input diagnostics.
func ParseDesignInput(data []byte) ([]*SpecNode, *DesignSpec, []string, error) {
	trimmed := bytes.TrimSpace(data)
	if len(trimmed) == 0 {
		return nil, nil, nil, fmt.Errorf("输入 JSON 为空")
	}

	// Array of Figma REST nodes (commonly used for Name @ 360 / Name @ 768 variants).
	if trimmed[0] == '[' {
		var arr []any
		if err := json.Unmarshal(trimmed, &arr); err != nil {
			return nil, nil, nil, fmt.Errorf("解析 JSON 数组失败：%w", err)
		}
		return parseFigmaNodes(arr)
	}

	// 标准设计稿直接解码到强类型树。格式不匹配或字段有误时，仍走原有
	// 分流逻辑，以保留 DSL、Figma 包装对象和旧版错误信息。
	if bytes.Contains(trimmed, []byte(`"schemaVersion"`)) && bytes.Contains(trimmed, []byte(`"tree"`)) {
		var spec DesignSpec
		if err := json.Unmarshal(trimmed, &spec); err == nil && spec.SchemaVersion == 1 && spec.Tree != nil {
			return []*SpecNode{spec.Tree}, &spec, nil, nil
		}
	}

	var obj map[string]any
	if err := json.Unmarshal(trimmed, &obj); err != nil {
		return nil, nil, nil, fmt.Errorf("解析 JSON 对象失败：%w", err)
	}

	// 1. Modao DesignSpec (schemaVersion == 1 && tree != nil)
	if _, hasTree := obj["tree"]; hasTree {
		if sv, ok := floatFieldOK(obj, "schemaVersion"); ok && int(sv) == 1 {
			var spec DesignSpec
			if err := json.Unmarshal(trimmed, &spec); err != nil {
				return nil, nil, nil, fmt.Errorf("解析 design-spec.json 失败：%w", err)
			}
			if spec.Tree == nil {
				return nil, nil, nil, fmt.Errorf("design-spec.json 缺少 tree 根节点")
			}
			return []*SpecNode{spec.Tree}, &spec, nil, nil
		}
	}

	// 2. Modao raw DSL JSON (pixTreeDslNodes)
	if _, hasPix := obj["pixTreeDslNodes"]; hasPix {
		spec, err := buildDesignSpec(obj)
		if err != nil {
			return nil, nil, nil, err
		}
		return []*SpecNode{spec.Tree}, spec, nil, nil
	}

	// 3. Figma GET /v1/files/:key/nodes response ({nodes: {id: {document: ...}}})
	if nodesMap, ok := obj["nodes"].(map[string]any); ok && len(nodesMap) > 0 {
		keys := make([]string, 0, len(nodesMap))
		for k := range nodesMap {
			keys = append(keys, k)
		}
		sort.Strings(keys)
		items := make([]any, 0, len(keys))
		for _, k := range keys {
			items = append(items, nodesMap[k])
		}
		return parseFigmaNodes(items)
	}

	// 4. Figma single REST node or JSON_REST_V1 {document: ...}
	return parseFigmaNodes([]any{obj})
}

func parseFigmaNodes(items []any) ([]*SpecNode, *DesignSpec, []string, error) {
	if len(items) == 0 {
		return nil, nil, nil, fmt.Errorf("输入缺少可见图层")
	}
	var roots []*SpecNode
	var diagnostics []string
	diagSeen := map[string]bool{}
	addDiag := func(msg string) {
		if !diagSeen[msg] {
			diagSeen[msg] = true
			diagnostics = append(diagnostics, msg)
		}
	}
	count := 0
	var visit func(raw any, depth int, originX, originY float64, parentIDs []string, isRoot bool) (*SpecNode, error)
	visit = func(raw any, depth int, originX, originY float64, parentIDs []string, isRoot bool) (*SpecNode, error) {
		count++
		if count > MaxConvertLayers || depth > MaxConvertDepth {
			return nil, fmt.Errorf("选区超过限制（最多 %d 个图层、%d 层嵌套）", MaxConvertLayers, MaxConvertDepth)
		}
		m, ok := raw.(map[string]any)
		if !ok || m == nil {
			return nil, fmt.Errorf("缺少有效的 Figma 节点对象")
		}
		if doc, ok := m["document"].(map[string]any); ok {
			m = doc
		}
		id, okID := m["id"].(string)
		name, okName := m["name"].(string)
		nodeType, okType := m["type"].(string)
		if !okID || !okName || !okType || id == "" || nodeType == "" {
			return nil, fmt.Errorf("期望包含 id、name 和 type 的 Figma REST 节点")
		}
		if vis, ok := m["visible"].(bool); ok && !vis {
			return nil, nil
		}
		if nodeType == "SLICE" {
			return nil, nil
		}
		box, okBox := m["absoluteBoundingBox"].(map[string]any)
		if !okBox {
			return nil, fmt.Errorf("节点 %s 缺少 absoluteBoundingBox，请选择画板而非整个页面或文件", id)
		}
		bx, okX := floatFieldOK(box, "x")
		by, okY := floatFieldOK(box, "y")
		bw, okW := floatFieldOK(box, "width")
		bh, okH := floatFieldOK(box, "height")
		if !okX || !okY || !okW || !okH || bw < 0 || bh < 0 {
			return nil, fmt.Errorf("节点 %s 的 absoluteBoundingBox 无效", id)
		}
		w, h := bw, bh
		hasExplicitSize := false
		if sz, ok := m["size"].(map[string]any); ok {
			if sx, okSX := floatFieldOK(sz, "x"); okSX && sx >= 0 {
				w = sx
				hasExplicitSize = true
			}
			if sy, okSY := floatFieldOK(sz, "y"); okSY && sy >= 0 {
				h = sy
				hasExplicitSize = true
			}
		}
		if isRoot {
			originX, originY = bx, by
		}

		rot := 0.0
		flipH, flipV := false, false
		if rt, ok := m["relativeTransform"].([]any); ok && len(rt) >= 2 {
			row0, ok0 := rt[0].([]any)
			row1, ok1 := rt[1].([]any)
			if ok0 && ok1 && len(row0) >= 2 && len(row1) >= 2 {
				a, _ := numberValue(row0[0])
				c, _ := numberValue(row0[1])
				b, _ := numberValue(row1[0])
				d, _ := numberValue(row1[1])
				det := a*d - b*c
				if det < 0 {
					if a < 0 {
						flipH = true
					} else {
						flipV = true
					}
				}
				deg := math.Atan2(b, a) * 180 / math.Pi
				if math.Abs(deg) > 0.01 && math.Abs(math.Abs(deg)-180) > 0.01 {
					rot = round2(deg)
				}
			}
		} else if r, ok := floatFieldOK(m, "rotation"); ok && math.Abs(r) > 0.01 {
			rot = round2(r)
		}
		if rot != 0 && !hasExplicitSize {
			addDiag(id + ": 旋转图层的边界为近似值，建议使用 geometry=paths 重新拉取。")
		}

		mappedType := nodeType
		if mappedType == "REGULAR_POLYGON" {
			mappedType = "POLYGON"
		}

		var hConstraint, vConstraint string
		if cons, ok := m["constraints"].(map[string]any); ok {
			hConstraint = strings.ToUpper(strField(cons, "horizontal"))
			vConstraint = strings.ToUpper(strField(cons, "vertical"))
		}
		if hConstraint == "LEFT" {
			hConstraint = "MIN"
		} else if hConstraint == "RIGHT" {
			hConstraint = "MAX"
		} else if hConstraint == "LEFT_RIGHT" {
			hConstraint = "STRETCH"
		}
		if vConstraint == "TOP" {
			vConstraint = "MIN"
		} else if vConstraint == "BOTTOM" {
			vConstraint = "MAX"
		} else if vConstraint == "TOP_BOTTOM" {
			vConstraint = "STRETCH"
		}

		bm := strings.ToUpper(strField(m, "blendMode"))
		if bm == "PASS_THROUGH" || bm == "NORMAL" {
			bm = ""
		}
		clipsContent, _ := m["clipsContent"].(bool)
		isMask, _ := m["isMask"].(bool)
		maskType := strings.ToUpper(strField(m, "maskType"))

		node := &SpecNode{
			HorizontalConstraint: hConstraint,
			VerticalConstraint:   vConstraint,
			ID:                   id,
			Name:                 name,
			Type:                 mappedType,
			ComponentID:          strField(m, "componentId"),
			ParentGuids:          append([]string(nil), parentIDs...),
			X:                    round2(bx - originX),
			Y:                    round2(by - originY),
			W:                    round2(w),
			H:                    round2(h),
			Rotation:             rot,
			FlipH:                flipH,
			FlipV:                flipV,
			BlendMode:            bm,
			ClipsContent:         clipsContent,
			IsMask:               isMask,
			MaskType:             maskType,
			Radius:               extractFigmaRadius(m),
			FillGeometry:         extractGeometryPaths(m, "fillGeometry", "fillGeometry"),
			StrokeGeometry:       extractGeometryPaths(m, "strokeGeometry", "strokeGeometry"),
			SVG:                  strField(m, "svg"),
		}
		if op, ok := floatFieldOK(m, "opacity"); ok && op < 0.999 {
			v := round2(op)
			node.Opacity = &v
		}

		// Fills
		fills, imgHashes := extractPaints(m["fills"])
		node.Fills = fills
		node.FillPaints = extractStructuredPaints(m["fills"])
		node.ImageHashes = imgHashes

		// Strokes
		node.StrokeDetails = extractStrokeDetails(m)
		if node.StrokeDetails != nil && len(node.StrokeDetails.Paints) > 0 {
			for _, sp := range node.StrokeDetails.Paints {
				c := sp.Color
				if c == "" && len(sp.Stops) > 0 {
					c = sp.Stops[0].Color
				}
				if c != "" {
					if node.StrokeDetails.Weight > 0 {
						node.Strokes = append(node.Strokes, fmt.Sprintf("%gpx %s", node.StrokeDetails.Weight, c))
					} else {
						node.Strokes = append(node.Strokes, c)
					}
				}
			}
		}

		// Effects
		node.Effects = extractEffects(m["effects"])
		node.EffectDetails = extractStructuredEffects(m["effects"])

		// Auto Layout / Grid
		node.Layout = extractFigmaLayout(m, addDiag)

		// Text
		if mappedType == "TEXT" {
			node.Text = extractFigmaText(m, fills)
		}

		// Children
		if rawChildren, ok := m["children"].([]any); ok {
			nextParents := append(append([]string(nil), parentIDs...), id)
			for _, rc := range rawChildren {
				child, err := visit(rc, depth+1, originX, originY, nextParents, false)
				if err != nil {
					return nil, err
				}
				if child != nil {
					node.Children = append(node.Children, child)
				}
			}
		}
		return node, nil
	}

	for _, item := range items {
		root, err := visit(item, 0, 0, 0, nil, true)
		if err != nil {
			return nil, nil, nil, err
		}
		if root != nil {
			roots = append(roots, root)
		}
	}
	if len(roots) == 0 {
		return nil, nil, nil, fmt.Errorf("请至少选择一个可见图层")
	}

	first := roots[0]
	spec := &DesignSpec{
		SchemaVersion: 1,
		Board: SpecBoard{
			ID:     first.ID,
			Name:   first.Name,
			Type:   first.Type,
			Width:  first.W,
			Height: first.H,
		},
		Tree: first,
	}
	return roots, spec, diagnostics, nil
}

func extractFigmaRadius(m map[string]any) string {
	if radii, ok := m["rectangleCornerRadii"].([]any); ok && len(radii) == 4 {
		tl, _ := numberValue(radii[0])
		tr, _ := numberValue(radii[1])
		br, _ := numberValue(radii[2])
		bl, _ := numberValue(radii[3])
		if tl > 0 || tr > 0 || br > 0 || bl > 0 {
			if tl == tr && tr == br && br == bl {
				return fmt.Sprintf("%gpx", round2(tl))
			}
			return fmt.Sprintf("%gpx %gpx %gpx %gpx", round2(tl), round2(tr), round2(br), round2(bl))
		}
	}
	if r, ok := floatFieldOK(m, "cornerRadius"); ok && r > 0 {
		return fmt.Sprintf("%gpx", round2(r))
	}
	return ""
}

func extractFigmaLayout(m map[string]any, addDiag func(string)) *SpecAutoLayout {
	mode := strings.ToUpper(strField(m, "layoutMode"))
	if mode == "NONE" {
		mode = ""
	}
	layoutPos := strings.ToUpper(strField(m, "layoutPositioning"))
	absolute := layoutPos == "ABSOLUTE"
	sizingH := strings.ToUpper(strField(m, "layoutSizingHorizontal"))
	sizingV := strings.ToUpper(strField(m, "layoutSizingVertical"))
	fillW := sizingH == "FILL"
	fillH := sizingV == "FILL"
	hugW := sizingH == "HUG"
	hugH := sizingV == "HUG"
	if lg, ok := floatFieldOK(m, "layoutGrow"); ok && lg > 0 {
		if !fillW && !fillH {
			fillW = true
		}
	}
	if strings.ToUpper(strField(m, "layoutAlign")) == "STRETCH" {
		if !fillW && !fillH {
			fillW = true
		}
	}
	gap := round2(floatField(m, "itemSpacing"))
	counterGap := round2(floatField(m, "counterAxisSpacing"))
	pt := round2(floatField(m, "paddingTop"))
	pr := round2(floatField(m, "paddingRight"))
	pb := round2(floatField(m, "paddingBottom"))
	pl := round2(floatField(m, "paddingLeft"))
	minW := round2(floatField(m, "minWidth"))
	maxW := round2(floatField(m, "maxWidth"))
	minH := round2(floatField(m, "minHeight"))
	maxH := round2(floatField(m, "maxHeight"))
	wrap := strings.ToUpper(strField(m, "layoutWrap")) == "WRAP"
	reverseDraw, _ := m["itemReverseZIndex"].(bool)
	strokesInc, _ := m["strokesIncludedInLayout"].(bool)

	mapAlign := func(v string) string {
		switch strings.ToUpper(v) {
		case "MIN":
			return "flex-start"
		case "CENTER":
			return "center"
		case "MAX":
			return "flex-end"
		case "SPACE_BETWEEN":
			return "space-between"
		case "BASELINE":
			return "baseline"
		default:
			return ""
		}
	}
	primary := mapAlign(strField(m, "primaryAxisAlignItems"))
	counter := mapAlign(strField(m, "counterAxisAlignItems"))
	counterContent := strings.ToUpper(strField(m, "counterAxisAlignContent"))

	var gridCols, gridRows []string
	var gridColGap, gridRowGap float64
	if mode == "GRID" {
		id := strField(m, "id")
		warnGrid := func() {
			addDiag(id + ": 网格轨道为近似推断，请对照设计稿核对位置。")
		}
		gridCols = parseGridTracks(strField(m, "gridColumnsSizing"), int(floatField(m, "gridColumnCount")), warnGrid)
		gridRows = parseGridTracks(strField(m, "gridRowsSizing"), int(floatField(m, "gridRowCount")), warnGrid)
		gridColGap = round2(floatField(m, "gridColumnGap"))
		gridRowGap = round2(floatField(m, "gridRowGap"))
	}
	colSpan := int(floatField(m, "gridColumnSpan"))
	rowSpan := int(floatField(m, "gridRowSpan"))
	colAnchor := int(floatField(m, "gridColumnAnchorIndex"))
	rowAnchor := int(floatField(m, "gridRowAnchorIndex"))

	if mode == "" && !absolute && !fillW && !fillH && !hugW && !hugH && gap == 0 && counterGap == 0 &&
		pt == 0 && pr == 0 && pb == 0 && pl == 0 && minW == 0 && maxW == 0 && minH == 0 && maxH == 0 &&
		colSpan == 0 && rowSpan == 0 {
		return nil
	}

	return &SpecAutoLayout{
		Mode:                mode,
		Primary:             primary,
		Counter:             counter,
		CounterAlignContent: counterContent,
		Absolute:            absolute,
		FillWidth:           fillW,
		FillHeight:          fillH,
		HugWidth:            hugW,
		HugHeight:           hugH,
		Wrap:                wrap,
		ReverseDraw:         reverseDraw,
		StrokesIncluded:     strokesInc,
		Gap:                 gap,
		CounterGap:          counterGap,
		PaddingTop:          pt,
		PaddingR:            pr,
		PaddingB:            pb,
		PaddingL:            pl,
		MinWidth:            minW,
		MaxWidth:            maxW,
		MinHeight:           minH,
		MaxHeight:           maxH,
		GridColumns:         gridCols,
		GridRows:            gridRows,
		GridColGap:          gridColGap,
		GridRowGap:          gridRowGap,
		GridColSpan:         colSpan,
		GridRowSpan:         rowSpan,
		GridColAnchor:       colAnchor,
		GridRowAnchor:       rowAnchor,
	}
}

var (
	reGridMinmax = regexp.MustCompile(`minmax\(0(?:px)?,\s*([\d.]+fr)\)`)
	reGridRepeat = regexp.MustCompile(`repeat\((\d+),\s*([^\s)]+)\)`)
	reGridUnit   = regexp.MustCompile(`^(\d+(?:\.\d+)?)(px|fr)$`)
)

func parseGridTracks(css string, count int, warn func()) []string {
	var out []string
	if strings.TrimSpace(css) != "" {
		norm := reGridMinmax.ReplaceAllString(css, "$1")
		norm = reGridRepeat.ReplaceAllString(norm, "repeat($1,$2)")
		for _, tok := range strings.Fields(norm) {
			n := 1
			size := tok
			if m := reGridRepeat.FindStringSubmatch(tok); m != nil {
				n, _ = strconv.Atoi(m[1])
				size = m[2]
			}
			if n <= 0 || n+len(out) > 1000 {
				break
			}
			track := "fit-content(100%)"
			if m := reGridUnit.FindStringSubmatch(size); m != nil {
				if m[2] == "px" {
					track = m[1] + "px"
				} else {
					track = "minmax(0," + m[1] + "fr)"
				}
			} else if size != "auto" && size != "max-content" && size != "fit-content(100%)" {
				warn()
			}
			for range n {
				out = append(out, track)
			}
		}
	}
	if len(out) == 0 {
		warn()
		if count <= 0 || count > 1000 {
			count = 1
		}
		for range count {
			out = append(out, "minmax(0,1fr)")
		}
	}
	return out
}

func extractFigmaText(m map[string]any, fills []string) *SpecText {
	chars, _ := m["characters"].(string)
	style, _ := m["style"].(map[string]any)
	if style == nil {
		style = map[string]any{}
	}
	fam := strField(style, "fontFamily")
	if fam == "" {
		fam = "Inter"
	}
	size := round2(floatField(style, "fontSize"))
	if size <= 0 {
		size = 16
	}
	weight := round2(floatField(style, "fontWeight"))
	if weight <= 0 {
		weight = 400
	}
	italic, _ := style["italic"].(bool)
	lh := ""
	switch strings.ToUpper(strField(style, "lineHeightUnit")) {
	case "PIXELS":
		if px, ok := floatFieldOK(style, "lineHeightPx"); ok && px > 0 {
			lh = fmt.Sprintf("%gpx", round2(px))
		}
	case "FONT_SIZE_%":
		if pct, ok := floatFieldOK(style, "lineHeightPercentFontSize"); ok && pct > 0 {
			lh = fmt.Sprintf("%g%%", round2(pct))
		}
	}
	ls := ""
	if v, ok := floatFieldOK(style, "letterSpacing"); ok && v != 0 {
		ls = fmt.Sprintf("%gpx", round2(v))
	}
	color := ""
	if len(fills) > 0 {
		color = fills[0]
	}
	dec := strings.ToUpper(strField(style, "textDecoration"))
	if dec == "NONE" {
		dec = ""
	}
	tc := strings.ToUpper(strField(style, "textCase"))
	if tc == "ORIGINAL" || tc == "ORIGIN" {
		tc = ""
	}
	trunc := strings.ToUpper(strField(m, "textTruncation"))
	if trunc == "DISABLED" {
		trunc = ""
	}
	maxLines := int(floatField(m, "maxLines"))

	var runs []SpecTextRun
	if rawOverrides, ok := m["characterStyleOverrides"].([]any); ok && len(rawOverrides) > 0 && len(chars) > 0 {
		table, _ := m["styleOverrideTable"].(map[string]any)
		runes := []rune(chars)
		idAt := func(i int) int {
			if i < len(rawOverrides) {
				v, _ := numberValue(rawOverrides[i])
				return int(v)
			}
			return 0
		}
		for start := 0; start < len(runes); {
			sid := idAt(start)
			end := start + 1
			for end < len(runes) && idAt(end) == sid {
				end++
			}
			ov, _ := table[strconv.Itoa(sid)].(map[string]any)
			rFam, rSize, rWeight, rItalic, rColor, rDec, rCase := fam, size, weight, italic, color, dec, tc
			if ov != nil {
				if f := strField(ov, "fontFamily"); f != "" {
					rFam = f
				}
				if s, ok := floatFieldOK(ov, "fontSize"); ok && s > 0 {
					rSize = round2(s)
				}
				if w, ok := floatFieldOK(ov, "fontWeight"); ok && w > 0 {
					rWeight = round2(w)
				}
				if it, ok := ov["italic"].(bool); ok {
					rItalic = it
				}
				if rf, _ := extractPaints(ov["fills"]); len(rf) > 0 {
					rColor = rf[0]
				}
				if d := strings.ToUpper(strField(ov, "textDecoration")); d != "" && d != "NONE" {
					rDec = d
				}
				if c := strings.ToUpper(strField(ov, "textCase")); c != "" && c != "ORIGINAL" {
					rCase = c
				}
			}
			runs = append(runs, SpecTextRun{
				Text:       string(runes[start:end]),
				FontFamily: rFam,
				FontSize:   rSize,
				FontWeight: rWeight,
				Italic:     rItalic,
				Color:      rColor,
				Decoration: rDec,
				TextCase:   rCase,
			})
			start = end
		}
		if len(runs) <= 1 {
			runs = nil
		}
	}

	return &SpecText{
		Text:             chars,
		FontFamily:       fam,
		FontSize:         size,
		FontWeight:       weight,
		Italic:           italic,
		LineHeight:       lh,
		LetterSpacing:    ls,
		AlignH:           strings.ToLower(strField(style, "textAlignHorizontal")),
		AlignV:           strings.ToLower(strField(style, "textAlignVertical")),
		Color:            color,
		Decoration:       dec,
		TextCase:         tc,
		Truncation:       trunc,
		MaxLines:         maxLines,
		ParagraphIndent:  round2(floatField(style, "paragraphIndent")),
		ParagraphSpacing: round2(floatField(style, "paragraphSpacing")),
		Runs:             runs,
	}
}

// --- Figma URL & REST API fetcher ---

var reFigmaDesignPath = regexp.MustCompile(`^/(?:design|file)/([a-zA-Z0-9]+)/`)

func IsFigmaURL(raw string) bool {
	parsed, err := url.Parse(strings.TrimSpace(raw))
	if err != nil || parsed.Scheme != "https" {
		return false
	}
	host := strings.ToLower(parsed.Host)
	return (host == "figma.com" || host == "www.figma.com") && reFigmaDesignPath.MatchString(parsed.Path)
}

func ParseFigmaURL(raw string) (fileKey, nodeID string, err error) {
	parsed, err := url.Parse(strings.TrimSpace(raw))
	if err != nil || parsed.Scheme != "https" {
		return "", "", fmt.Errorf("请提供有效的 Figma HTTPS 设计链接（含 node-id）")
	}
	host := strings.ToLower(parsed.Host)
	if host != "figma.com" && host != "www.figma.com" {
		return "", "", fmt.Errorf("仅支持 figma.com / www.figma.com 链接")
	}
	m := reFigmaDesignPath.FindStringSubmatch(parsed.Path)
	id := strings.ReplaceAll(strings.TrimSpace(parsed.Query().Get("node-id")), "-", ":")
	if m == nil || id == "" {
		return "", "", fmt.Errorf("请复制包含 node-id 参数的 Figma 画板链接")
	}
	return m[1], id, nil
}

func figmaAPIRequest(ctx context.Context, apiPath, token string) ([]byte, error) {
	if strings.TrimSpace(token) == "" {
		return nil, fmt.Errorf("访问 Figma 链接需要设置环境变量 FIGMA_TOKEN，或改用本地 JSON 文件")
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, "https://api.figma.com/v1/files/"+apiPath, nil)
	if err != nil {
		return nil, err
	}
	req.Header.Set("X-Figma-Token", strings.TrimSpace(token))
	client := &http.Client{
		Timeout: 30 * time.Second,
		CheckRedirect: func(*http.Request, []*http.Request) error {
			return http.ErrUseLastResponse
		},
	}
	resp, err := client.Do(req)
	if err != nil {
		return nil, fmt.Errorf("请求 Figma API 失败：%w", err)
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		return nil, fmt.Errorf("Figma API 返回 HTTP %d", resp.StatusCode)
	}
	return io.ReadAll(io.LimitReader(resp.Body, 32<<20))
}

func FetchFigmaDesign(ctx context.Context, figmaURL, token string) ([]byte, error) {
	key, id, err := ParseFigmaURL(figmaURL)
	if err != nil {
		return nil, err
	}
	q := url.Values{}
	q.Set("ids", id)
	q.Set("geometry", "paths")
	return figmaAPIRequest(ctx, key+"/nodes?"+q.Encode(), token)
}

func FetchFigmaAssets(ctx context.Context, figmaURL, token string) ([]AssetRef, error) {
	key, _, err := ParseFigmaURL(figmaURL)
	if err != nil {
		return nil, err
	}
	raw, err := FetchFigmaDesign(ctx, figmaURL, token)
	if err != nil {
		return nil, err
	}
	inspected, err := InspectDesignInput(raw)
	if err != nil {
		return nil, err
	}
	if len(inspected.Assets) == 0 {
		return inspected.Assets, nil
	}
	imgBody, err := figmaAPIRequest(ctx, key+"/images", token)
	if err != nil {
		return nil, err
	}
	var payload struct {
		Meta struct {
			Images map[string]string `json:"images"`
		} `json:"meta"`
	}
	if err := json.Unmarshal(imgBody, &payload); err != nil {
		return nil, err
	}
	for i := range inspected.Assets {
		inspected.Assets[i].URL = payload.Meta.Images[inspected.Assets[i].ImageRef]
	}
	return inspected.Assets, nil
}
