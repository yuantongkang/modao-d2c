package modao

import (
	"bytes"
	"encoding/json"
	"fmt"
	"io"
	"math"
	"mime/multipart"
	"os"
	"path/filepath"
	"sort"
	"strings"

	"github.com/yuantongkang/modao-d2c/internal/securefs"
)

// SectionChildBoard describes one child artboard discovered inside a Modao Section
// payload when a caller selects a Section instead of an individual artboard.
type SectionChildBoard struct {
	*ChildTextDetails
	ID     string `json:"id"`
	Name   string `json:"name"`
	Type   string `json:"type,omitempty"`
	Width  int    `json:"width,omitempty"`
	Height int    `json:"height,omitempty"`
}

type ChildTextDetails struct {
	GlobalLeft float64    `json:"globalLeft"`
	GlobalTop  float64    `json:"globalTop"`
	Texts      []NodeText `json:"texts"`
}

type NodeText struct {
	ID   string `json:"id"`
	Text string `json:"text"`
}

// SectionNodesError is returned immediately by watchD2C when Modao emits a
// multi-node or SECTION DSL payload instead of waiting 420s until timeout.
type SectionNodesError struct {
	BoardID  string              `json:"boardId"`
	Children []SectionChildBoard `json:"children"`
}

func (e *SectionNodesError) Error() string {
	if e == nil {
		return "目标是分区(Section)，包含多张子画板"
	}
	parts := make([]string, 0, min(len(e.Children), 12))
	for i, child := range e.Children {
		if i >= 12 {
			parts = append(parts, fmt.Sprintf("... 等共 %d 项", len(e.Children)))
			break
		}
		size := ""
		if child.Width > 0 && child.Height > 0 {
			size = fmt.Sprintf(" %dx%d", child.Width, child.Height)
		}
		parts = append(parts, fmt.Sprintf("%s(%s%s)", child.ID, child.Name, size))
	}
	return fmt.Sprintf(
		"%s 是分区(Section)而非单张画板（pixTreeDslNodes 包含 %d 项），请用 boards --find %s --children 查看完整清单，选择子画板或用 capture --expand-section：%s",
		e.BoardID, len(e.Children), e.BoardID, strings.Join(parts, ", "),
	)
}

type dslPayloadInspection struct {
	FileJSON        []byte
	Bound           bool
	InferredWidth   int
	InferredHeight  int
	IsSection       bool
	SectionChildren []SectionChildBoard
}

// extractDSLFilePart unwraps the multipart "file" JSON payload (or raw JSON) once.
func extractDSLFilePart(data []byte) ([]byte, bool) {
	trimmed := bytes.TrimSpace(data)
	if len(trimmed) == 0 {
		return nil, false
	}
	if trimmed[0] == '{' {
		return trimmed, true
	}
	boundary := multipartBoundary(data)
	if boundary == "" {
		if end := bytes.Index(data, []byte("\r\n")); end > 2 && bytes.HasPrefix(data, []byte("--")) {
			boundary = strings.TrimSpace(string(data[2:end]))
		}
	}
	if boundary == "" {
		return nil, false
	}
	reader := multipart.NewReader(bytes.NewReader(data), boundary)
	for partIndex := 0; partIndex < 16; partIndex++ {
		part, err := reader.NextPart()
		if err != nil {
			return nil, false
		}
		if part.FormName() != "file" {
			_ = part.Close()
			continue
		}
		body, err := io.ReadAll(io.LimitReader(part, (16<<20)+1))
		_ = part.Close()
		if err != nil || len(body) > 16<<20 {
			return nil, false
		}
		return body, true
	}
	return nil, false
}

// InspectDSLPayload parses a dsl2code POST payload once and classifies whether it
// binds boardID, represents a multi-board Section (for instant fast-fail), and extracts
// dimensions plus the raw JSON DSL bytes for persistence.
func InspectDSLPayload(data []byte, boardID string) dslPayloadInspection {
	fileJSON, ok := extractDSLFilePart(data)
	if !ok {
		return dslPayloadInspection{}
	}
	var root map[string]any
	if json.Unmarshal(fileJSON, &root) != nil {
		return dslPayloadInspection{}
	}
	result := dslPayloadInspection{FileJSON: fileJSON}
	if nodeValue, exists := root["pixTreeDslNodes"]; exists {
		nodes, ok := nodeValue.([]any)
		if !ok || len(nodes) == 0 {
			return result
		}
		if len(nodes) > 1 {
			children := make([]SectionChildBoard, 0, len(nodes))
			hasBoardParent := false
			for _, rawNode := range nodes {
				node, ok := rawNode.(map[string]any)
				if !ok {
					continue
				}
				child := sectionChildFromNode(node)
				if child.ID != "" {
					children = append(children, child)
				}
				if pg, ok := node["parentGuid"].(string); ok && pg == boardID {
					hasBoardParent = true
				}
				if pgs, ok := node["parentGuids"].([]any); ok {
					for _, p := range pgs {
						if s, ok := p.(string); ok && s == boardID {
							hasBoardParent = true
						}
					}
				}
			}
			// Any multi-node pixTreeDslNodes emission during a single-board capture is a Section
			// or multi-selection that will never bind a single boardID.
			if len(children) > 1 || hasBoardParent {
				result.IsSection = true
				result.SectionChildren = children
			}
			return result
		}
		node, ok := nodes[0].(map[string]any)
		if !ok {
			return result
		}
		guid, _ := node["guid"].(string)
		nodeType, _ := node["type"].(string)
		if guid == boardID && strings.EqualFold(nodeType, "SECTION") {
			children := collectSectionDirectChildren(node)
			if len(children) > 0 {
				result.IsSection = true
				result.SectionChildren = children
				return result
			}
		}
		if guid == boardID {
			result.Bound = true
			result.InferredWidth, result.InferredHeight = extractNodeSize(node)
		}
		return result
	}
	if requestJSONNamesBoard(root, boardID) {
		result.Bound = true
		result.InferredWidth, result.InferredHeight = extractDSLNodeSizeFromJSON(root, boardID)
	}
	return result
}

func sectionChildFromNode(node map[string]any) SectionChildBoard {
	id, _ := node["guid"].(string)
	name, _ := node["name"].(string)
	nodeType, _ := node["type"].(string)
	w, h := extractNodeSize(node)
	return SectionChildBoard{ID: id, Name: name, Type: nodeType, Width: w, Height: h}
}

func collectSectionDirectChildren(section map[string]any) []SectionChildBoard {
	var out []SectionChildBoard
	for _, key := range []string{"childNode", "children"} {
		arr, ok := section[key].([]any)
		if !ok {
			continue
		}
		for _, raw := range arr {
			child, ok := raw.(map[string]any)
			if !ok {
				continue
			}
			info := sectionChildFromNode(child)
			if info.ID != "" {
				out = append(out, info)
			}
		}
	}
	return out
}

// --- Structured Quantized Design Spec built directly from pixTreeDslNodes ---

type DesignSpec struct {
	SchemaVersion int             `json:"schemaVersion"`
	Board         SpecBoard       `json:"board"`
	Summary       SpecSummary     `json:"summary"`
	ImageAssets   []DSLImageAsset `json:"imageAssets,omitempty"`
	Tree          *SpecNode       `json:"tree"`
}

type SpecBoard struct {
	ID         string  `json:"id"`
	Name       string  `json:"name"`
	Type       string  `json:"type,omitempty"`
	Width      float64 `json:"width"`
	Height     float64 `json:"height"`
	GlobalLeft float64 `json:"globalLeft"`
	GlobalTop  float64 `json:"globalTop"`
}

type SpecSummary struct {
	TotalNodes  int                  `json:"totalNodes"`
	TypeCounts  map[string]int       `json:"typeCounts"`
	Colors      []string             `json:"colors,omitempty"`
	Spacing     []float64            `json:"spacing,omitempty"`
	FontStyles  []string             `json:"fontStyles,omitempty"`
	Radii       []string             `json:"radii,omitempty"`
	Components  []SpecComponentUsage `json:"components,omitempty"`
	ImageCount  int                  `json:"imageCount"`
	VectorCount int                  `json:"vectorCount"`
	TextCount   int                  `json:"textCount"`
}

type SpecComponentUsage struct {
	ComponentID   string `json:"componentId"`
	Name          string `json:"name"`
	InstanceCount int    `json:"instanceCount"`
}

type SpecGradientStop struct {
	Color    string  `json:"color"`
	Position float64 `json:"position"`
}

type SpecPaint struct {
	Type           string             `json:"type"` // SOLID, GRADIENT_LINEAR, GRADIENT_RADIAL, GRADIENT_ANGULAR, GRADIENT_DIAMOND, IMAGE
	Color          string             `json:"color,omitempty"`
	Opacity        float64            `json:"opacity,omitempty"`
	Angle          float64            `json:"angle,omitempty"`
	Stops          []SpecGradientStop `json:"stops,omitempty"`
	ImageHash      string             `json:"imageHash,omitempty"`
	ImageScaleMode string             `json:"imageScaleMode,omitempty"`
	VariableName   string             `json:"variableName,omitempty"`
	BlendMode      string             `json:"blendMode,omitempty"`
}

type SpecStrokeDetails struct {
	Weight      float64     `json:"weight,omitempty"`
	Top         float64     `json:"top,omitempty"`
	Right       float64     `json:"right,omitempty"`
	Bottom      float64     `json:"bottom,omitempty"`
	Left        float64     `json:"left,omitempty"`
	Align       string      `json:"align,omitempty"` // INSIDE, CENTER, OUTSIDE
	Cap         string      `json:"cap,omitempty"`
	Join        string      `json:"join,omitempty"`
	DashPattern []float64   `json:"dashPattern,omitempty"`
	Paints      []SpecPaint `json:"paints,omitempty"`
}

type SpecEffect struct {
	Type      string  `json:"type"` // DROP_SHADOW, INNER_SHADOW, LAYER_BLUR, BACKGROUND_BLUR
	Color     string  `json:"color,omitempty"`
	OffsetX   float64 `json:"offsetX,omitempty"`
	OffsetY   float64 `json:"offsetY,omitempty"`
	Radius    float64 `json:"radius,omitempty"`
	Spread    float64 `json:"spread,omitempty"`
	BlendMode string  `json:"blendMode,omitempty"`
}

type SpecTextRun struct {
	Text          string  `json:"text"`
	FontFamily    string  `json:"fontFamily,omitempty"`
	FontStyle     string  `json:"fontStyle,omitempty"`
	FontSize      float64 `json:"fontSize,omitempty"`
	FontWeight    float64 `json:"fontWeight,omitempty"`
	Italic        bool    `json:"italic,omitempty"`
	Color         string  `json:"color,omitempty"`
	LineHeight    string  `json:"lineHeight,omitempty"`
	LetterSpacing string  `json:"letterSpacing,omitempty"`
	Decoration    string  `json:"decoration,omitempty"` // UNDERLINE, STRIKETHROUGH
	TextCase      string  `json:"textCase,omitempty"`   // UPPER, LOWER, TITLE
	Link          string  `json:"link,omitempty"`
}

type DSLImageAsset struct {
	NodeID      string   `json:"nodeId"`
	NodeName    string   `json:"nodeName"`
	ParentGuids []string `json:"parentGuids,omitempty"`
	Width       float64  `json:"width"`
	Height      float64  `json:"height"`
	ImageHash   string   `json:"imageHash"`
	URL         string   `json:"url"`
}

type SpecAutoLayout struct {
	Primary             string   `json:"primary,omitempty"`
	Counter             string   `json:"counter,omitempty"`
	CounterAlignContent string   `json:"counterAlignContent,omitempty"`
	Absolute            bool     `json:"absolute,omitempty"`
	FillWidth           bool     `json:"fillWidth,omitempty"`
	FillHeight          bool     `json:"fillHeight,omitempty"`
	HugWidth            bool     `json:"hugWidth,omitempty"`
	HugHeight           bool     `json:"hugHeight,omitempty"`
	Wrap                bool     `json:"wrap,omitempty"`
	ReverseDraw         bool     `json:"reverseDraw,omitempty"`
	StrokesIncluded     bool     `json:"strokesIncluded,omitempty"`
	Mode                string   `json:"mode,omitempty"`
	Gap                 float64  `json:"gap,omitempty"`
	CounterGap          float64  `json:"counterGap,omitempty"`
	PaddingTop          float64  `json:"paddingTop,omitempty"`
	PaddingR            float64  `json:"paddingRight,omitempty"`
	PaddingB            float64  `json:"paddingBottom,omitempty"`
	PaddingL            float64  `json:"paddingLeft,omitempty"`
	MinWidth            float64  `json:"minWidth,omitempty"`
	MaxWidth            float64  `json:"maxWidth,omitempty"`
	MinHeight           float64  `json:"minHeight,omitempty"`
	MaxHeight           float64  `json:"maxHeight,omitempty"`
	GridColumns         []string `json:"gridColumns,omitempty"`
	GridRows            []string `json:"gridRows,omitempty"`
	GridColGap          float64  `json:"gridColGap,omitempty"`
	GridRowGap          float64  `json:"gridRowGap,omitempty"`
	GridColSpan         int      `json:"gridColSpan,omitempty"`
	GridRowSpan         int      `json:"gridRowSpan,omitempty"`
	GridColAnchor       int      `json:"gridColAnchor,omitempty"`
	GridRowAnchor       int      `json:"gridRowAnchor,omitempty"`
}

type SpecText struct {
	Text             string        `json:"text"`
	FontFamily       string        `json:"fontFamily,omitempty"`
	FontStyle        string        `json:"fontStyle,omitempty"`
	FontSize         float64       `json:"fontSize,omitempty"`
	FontWeight       float64       `json:"fontWeight,omitempty"`
	Italic           bool          `json:"italic,omitempty"`
	LineHeight       string        `json:"lineHeight,omitempty"`
	LetterSpacing    string        `json:"letterSpacing,omitempty"`
	AlignH           string        `json:"alignH,omitempty"`
	AlignV           string        `json:"alignV,omitempty"`
	Color            string        `json:"color,omitempty"`
	Decoration       string        `json:"decoration,omitempty"`
	TextCase         string        `json:"textCase,omitempty"`
	Truncation       string        `json:"truncation,omitempty"`
	MaxLines         int           `json:"maxLines,omitempty"`
	ParagraphIndent  float64       `json:"paragraphIndent,omitempty"`
	ParagraphSpacing float64       `json:"paragraphSpacing,omitempty"`
	Runs             []SpecTextRun `json:"runs,omitempty"`
}

type SpecNode struct {
	HorizontalConstraint string             `json:"horizontalConstraint,omitempty"`
	VerticalConstraint   string             `json:"verticalConstraint,omitempty"`
	ID                   string             `json:"id"`
	Name                 string             `json:"name"`
	Type                 string             `json:"type"`
	ComponentID          string             `json:"componentId,omitempty"`
	ParentGuids          []string           `json:"parentGuids,omitempty"`
	X                    float64            `json:"x"`
	Y                    float64            `json:"y"`
	W                    float64            `json:"w"`
	H                    float64            `json:"h"`
	Rotation             float64            `json:"rotation,omitempty"`
	FlipH                bool               `json:"flipH,omitempty"`
	FlipV                bool               `json:"flipV,omitempty"`
	BlendMode            string             `json:"blendMode,omitempty"`
	ClipsContent         bool               `json:"clipsContent,omitempty"`
	IsMask               bool               `json:"isMask,omitempty"`
	MaskType             string             `json:"maskType,omitempty"`
	Radius               string             `json:"radius,omitempty"`
	Fills                []string           `json:"fills,omitempty"`
	FillPaints           []SpecPaint        `json:"fillPaints,omitempty"`
	Strokes              []string           `json:"strokes,omitempty"`
	StrokeDetails        *SpecStrokeDetails `json:"strokeDetails,omitempty"`
	Effects              []string           `json:"effects,omitempty"`
	EffectDetails        []SpecEffect       `json:"effectDetails,omitempty"`
	Opacity              *float64           `json:"opacity,omitempty"`
	Layout               *SpecAutoLayout    `json:"layout,omitempty"`
	Text                 *SpecText          `json:"text,omitempty"`
	ImageHashes          []string           `json:"imageHashes,omitempty"`
	SVGSha               string             `json:"svgSha,omitempty"`
	FillGeometry         []string           `json:"fillGeometry,omitempty"`
	StrokeGeometry       []string           `json:"strokeGeometry,omitempty"`
	SVG                  string             `json:"svg,omitempty"`
	Children             []*SpecNode        `json:"children,omitempty"`
}

// BuildDesignSpec converts raw Modao pixTreeDslNodes JSON into a compact,
// 100%-quantized layout/typography/color/asset spec in <5ms.
func BuildDesignSpec(rawDSL []byte) (*DesignSpec, error) {
	var root map[string]any
	if err := json.Unmarshal(rawDSL, &root); err != nil {
		return nil, fmt.Errorf("解析 DSL JSON 失败：%w", err)
	}
	return buildDesignSpec(root)
}

func buildDesignSpec(root map[string]any) (*DesignSpec, error) {
	nodes, ok := root["pixTreeDslNodes"].([]any)
	if !ok || len(nodes) == 0 {
		return nil, fmt.Errorf("DSL 缺少 pixTreeDslNodes")
	}
	boardMap, ok := nodes[0].(map[string]any)
	if !ok {
		return nil, fmt.Errorf("DSL 根节点无效")
	}
	originX := round2(floatField(boardMap, "globalLeft", "left"))
	originY := round2(floatField(boardMap, "globalTop", "top"))
	board := SpecBoard{
		ID:         strField(boardMap, "guid", "id"),
		Name:       strField(boardMap, "name"),
		Type:       strField(boardMap, "type"),
		Width:      round2(floatField(boardMap, "width", "w")),
		Height:     round2(floatField(boardMap, "height", "h")),
		GlobalLeft: originX,
		GlobalTop:  originY,
	}

	typeCounts := map[string]int{}
	colorSet := map[string]struct{}{}
	spacingSet := map[float64]struct{}{}
	fontSet := map[string]struct{}{}
	radiusSet := map[string]struct{}{}
	componentMap := map[string]*SpecComponentUsage{}
	var assets []DSLImageAsset
	seenAsset := map[string]struct{}{}
	totalNodes := 0

	var build func(map[string]any) *SpecNode
	build = func(m map[string]any) *SpecNode {
		totalNodes++
		nodeType := strField(m, "type")
		if nodeType == "" {
			nodeType = "UNKNOWN"
		}
		typeCounts[nodeType]++

		gLeft := floatField(m, "globalLeft", "left")
		gTop := floatField(m, "globalTop", "top")
		w := round2(floatField(m, "width", "w"))
		h := round2(floatField(m, "height", "h"))
		rot := round2(floatField(m, "angle", "rotation"))
		flipH, _ := m["flipHorizontally"].(bool)
		flipV, _ := m["flipVertically"].(bool)
		bm := strField(m, "blendMode")
		if bm == "PASS_THROUGH" || bm == "NORMAL" {
			bm = ""
		}
		clipsContent := false
		if v, ok := m["clipsContent"].(bool); ok {
			clipsContent = v
		} else if disabled, ok := m["frameMaskDisabled"].(bool); ok {
			clipsContent = !disabled
		}
		isMask, _ := m["mask"].(bool)
		if !isMask {
			isMask, _ = m["isMask"].(bool)
		}
		compID := strField(m, "componentId")
		node := &SpecNode{
			HorizontalConstraint: strField(m, "horizontalConstraint"),
			VerticalConstraint:   strField(m, "verticalConstraint"),
			ID:                   strField(m, "guid", "id"),
			Name:                 strField(m, "name"),
			Type:                 nodeType,
			ComponentID:          compID,
			ParentGuids:          stringSliceField(m, "parentGuids"),
			X:                    round2(gLeft - originX),
			Y:                    round2(gTop - originY),
			W:                    w,
			H:                    h,
			Rotation:             rot,
			FlipH:                flipH,
			FlipV:                flipV,
			BlendMode:            bm,
			ClipsContent:         clipsContent,
			IsMask:               isMask,
			MaskType:             strField(m, "maskType"),
			Radius:               extractRadiusString(m),
			SVGSha:               strField(m, "svgSha"),
			FillGeometry:         extractGeometryPaths(m, "fillGeometries", "fillGeometry"),
			StrokeGeometry:       extractGeometryPaths(m, "strokeGeometries", "strokeGeometry"),
			SVG:                  strField(m, "svg"),
		}
		if compID != "" {
			entry := componentMap[compID]
			if entry == nil {
				entry = &SpecComponentUsage{ComponentID: compID, Name: node.Name}
				componentMap[compID] = entry
			}
			entry.InstanceCount++
		}
		if node.Radius != "" {
			radiusSet[node.Radius] = struct{}{}
		}
		if op, ok := floatFieldOK(m, "opacity"); ok && op < 0.999 {
			v := round2(op)
			node.Opacity = &v
		}

		// Fills & image assets
		fills, imgHashes := extractPaints(m["fillPaints"])
		node.Fills = fills
		node.FillPaints = extractStructuredPaints(m["fillPaints"])
		for _, c := range fills {
			if strings.HasPrefix(c, "#") || strings.HasPrefix(c, "rgba(") {
				colorSet[c] = struct{}{}
			}
		}
		for _, p := range node.FillPaints {
			for _, st := range p.Stops {
				if st.Color != "" {
					colorSet[st.Color] = struct{}{}
				}
			}
		}
		if len(imgHashes) > 0 {
			node.ImageHashes = imgHashes
			for _, hash := range imgHashes {
				key := node.ID + "|" + hash
				if _, exists := seenAsset[key]; !exists {
					seenAsset[key] = struct{}{}
					assets = append(assets, DSLImageAsset{
						NodeID:      node.ID,
						NodeName:    node.Name,
						ParentGuids: node.ParentGuids,
						Width:       w,
						Height:      h,
						ImageHash:   hash,
						URL:         "https://ps.modao.cc/api/pix/image-url/" + hash,
					})
				}
			}
		}

		// Strokes
		strokes := extractStrokes(m)
		node.Strokes = strokes
		node.StrokeDetails = extractStrokeDetails(m)
		for _, s := range strokes {
			if idx := strings.Index(s, "#"); idx >= 0 {
				colorSet[strings.Fields(s[idx:])[0]] = struct{}{}
			}
		}

		// Effects
		node.Effects = extractEffects(m["effects"])
		node.EffectDetails = extractStructuredEffects(m["effects"])

		// AutoLayout
		node.Layout = extractAutoLayout(m["autoLayout"])
		if node.Layout != nil {
			for _, sp := range []float64{node.Layout.Gap, node.Layout.CounterGap, node.Layout.PaddingTop, node.Layout.PaddingR, node.Layout.PaddingB, node.Layout.PaddingL} {
				if sp > 0 {
					spacingSet[sp] = struct{}{}
				}
			}
		}

		// Typography
		if txt := extractTextSpec(m, fills); txt != nil {
			node.Text = txt
			fontSig := fmt.Sprintf("%s %.0fpx/%.0f %s", txt.FontFamily, txt.FontSize, txt.FontWeight, txt.LineHeight)
			fontSet[strings.TrimSpace(fontSig)] = struct{}{}
		}

		for _, childKey := range []string{"childNode", "children"} {
			if arr, ok := m[childKey].([]any); ok {
				for _, raw := range arr {
					if cm, ok := raw.(map[string]any); ok {
						node.Children = append(node.Children, build(cm))
					}
				}
			}
		}
		return node
	}

	tree := build(boardMap)
	var spacings []float64
	for sp := range spacingSet {
		spacings = append(spacings, sp)
	}
	sort.Float64s(spacings)
	var comps []SpecComponentUsage
	for _, c := range componentMap {
		comps = append(comps, *c)
	}
	sort.Slice(comps, func(i, j int) bool { return comps[i].ComponentID < comps[j].ComponentID })
	summary := SpecSummary{
		TotalNodes:  totalNodes,
		TypeCounts:  typeCounts,
		Colors:      sortedKeys(colorSet),
		Spacing:     spacings,
		FontStyles:  sortedKeys(fontSet),
		Radii:       sortedKeys(radiusSet),
		Components:  comps,
		ImageCount:  len(assets),
		VectorCount: typeCounts["VECTOR"],
		TextCount:   typeCounts["PARAGRAPH"] + typeCounts["TEXT"],
	}
	return &DesignSpec{
		SchemaVersion: 1,
		Board:         board,
		Summary:       summary,
		ImageAssets:   assets,
		Tree:          tree,
	}, nil
}

// FormatDesignSpecMarkdown renders a compact quantized Markdown sheet for fast agent consumption.
func FormatDesignSpecMarkdown(spec *DesignSpec) string {
	if spec == nil {
		return ""
	}
	var b strings.Builder
	fmt.Fprintf(&b, "# Design Spec: %s (`%s`)\n\n", spec.Board.Name, spec.Board.ID)
	fmt.Fprintf(&b, "- **画板尺寸**: `%s × %s px` (节点总数: `%d`, 文本: `%d`, 矢量: `%d`, 图片引用: `%d`)\n",
		fmtPx(spec.Board.Width), fmtPx(spec.Board.Height), spec.Summary.TotalNodes, spec.Summary.TextCount, spec.Summary.VectorCount, spec.Summary.ImageCount)
	if len(spec.Summary.Colors) > 0 {
		fmt.Fprintf(&b, "- **色板 (%d)**: `%s`\n", len(spec.Summary.Colors), strings.Join(limitSlice(spec.Summary.Colors, 24), "`, `"))
	}
	if len(spec.Summary.Radii) > 0 {
		fmt.Fprintf(&b, "- **圆角 (%d)**: `%s`\n", len(spec.Summary.Radii), strings.Join(limitSlice(spec.Summary.Radii, 16), "`, `"))
	}
	if len(spec.Summary.FontStyles) > 0 {
		fmt.Fprintf(&b, "- **字号/排版 (%d)**: `%s`\n", len(spec.Summary.FontStyles), strings.Join(limitSlice(spec.Summary.FontStyles, 16), "`, `"))
	}
	if len(spec.ImageAssets) > 0 {
		b.WriteString("\n## 原图资产（可直接 `modao-d2c assets` 高速下载）\n\n")
		b.WriteString("| Node ID | 名称 | 尺寸 (px) | Image Hash | Expand Path |\n| --- | --- | --- | --- | --- |\n")
		for _, a := range spec.ImageAssets {
			fmt.Fprintf(&b, "| `%s` | %s | `%s×%s` | `%s` | `%s` |\n",
				a.NodeID, escapeMD(a.NodeName), fmtPx(a.Width), fmtPx(a.Height), a.ImageHash, strings.Join(a.ParentGuids, " > "))
		}
	}
	b.WriteString("\n## 量化节点树（相对画板左上角 px）\n\n```text\n")
	lines := 0
	var render func(n *SpecNode, depth int)
	render = func(n *SpecNode, depth int) {
		if n == nil || lines >= 400 {
			return
		}
		lines++
		indent := strings.Repeat("  ", depth)
		fmt.Fprintf(&b, "%s[%s] %s %q pos=(%g,%g) size=%gx%g", indent, n.ID, n.Type, truncateStr(n.Name, 36), n.X, n.Y, n.W, n.H)
		if n.Radius != "" {
			fmt.Fprintf(&b, " r=%s", n.Radius)
		}
		if n.Layout != nil && n.Layout.Mode != "" {
			fmt.Fprintf(&b, " flex=%s(gap=%g,pad=%g/%g/%g/%g)", n.Layout.Mode, n.Layout.Gap, n.Layout.PaddingTop, n.Layout.PaddingR, n.Layout.PaddingB, n.Layout.PaddingL)
		}
		if len(n.Fills) > 0 {
			fmt.Fprintf(&b, " fill=[%s]", strings.Join(limitSlice(n.Fills, 3), ","))
		}
		if len(n.Strokes) > 0 {
			fmt.Fprintf(&b, " stroke=[%s]", strings.Join(limitSlice(n.Strokes, 2), ","))
		}
		if len(n.Effects) > 0 {
			fmt.Fprintf(&b, " fx=[%s]", strings.Join(limitSlice(n.Effects, 2), ","))
		}
		if n.Text != nil {
			fmt.Fprintf(&b, " text=%q font=%s/%gpx/w%g/lh=%s", truncateStr(n.Text.Text, 40), n.Text.FontFamily, n.Text.FontSize, n.Text.FontWeight, n.Text.LineHeight)
		}
		if len(n.ImageHashes) > 0 {
			fmt.Fprintf(&b, " img=%s", n.ImageHashes[0])
		}
		b.WriteByte('\n')
		for _, ch := range n.Children {
			render(ch, depth+1)
		}
	}
	render(spec.Tree, 0)
	if lines >= 400 {
		fmt.Fprintf(&b, "... (truncated at 400 lines; full tree in design-spec.json / dsl.json)\n")
	}
	b.WriteString("```\n")
	return b.String()
}

func fmtPx(v float64) string {
	s := fmt.Sprintf("%.2f", v)
	s = strings.TrimRight(s, "0")
	s = strings.TrimRight(s, ".")
	if s == "" || s == "-0" {
		return "0"
	}
	return s
}

func extractDSLNodeSizeFromJSON(root map[string]any, boardID string) (int, int) {
	if node := findDSLNodeByID(root, boardID); node != nil {
		return extractNodeSize(node)
	}
	return 0, 0
}

func extractNodeSize(node map[string]any) (int, int) {
	if node == nil {
		return 0, 0
	}
	positiveDim := func(v any) int {
		f, ok := numberValue(v)
		if !ok || math.IsNaN(f) || math.IsInf(f, 0) || f <= 0 {
			return 0
		}
		rounded := int(math.Round(f))
		if rounded <= 0 || rounded > 32768 {
			return 0
		}
		return rounded
	}
	for _, nestedKey := range []string{"size", "boundingBox", "frame"} {
		if sub, ok := objectValue(node[nestedKey]); ok {
			w := positiveDim(sub["x"])
			if w <= 0 {
				w = positiveDim(sub["width"])
			}
			if w <= 0 {
				w = positiveDim(sub["w"])
			}
			h := positiveDim(sub["y"])
			if h <= 0 {
				h = positiveDim(sub["height"])
			}
			if h <= 0 {
				h = positiveDim(sub["h"])
			}
			if w > 0 && h > 0 {
				return w, h
			}
		}
	}
	w := positiveDim(node["width"])
	if w <= 0 {
		w = positiveDim(node["w"])
	}
	h := positiveDim(node["height"])
	if h <= 0 {
		h = positiveDim(node["h"])
	}
	return w, h
}

func findDSLNodeByID(value any, boardID string) map[string]any {
	switch cur := value.(type) {
	case map[string]any:
		for _, k := range []string{"guid", "id", "nodeId", "node_id", "frameId", "boardId"} {
			if s, ok := cur[k].(string); ok && s == boardID {
				return cur
			}
		}
		for _, child := range cur {
			if found := findDSLNodeByID(child, boardID); found != nil {
				return found
			}
		}
	case []any:
		for _, item := range cur {
			if found := findDSLNodeByID(item, boardID); found != nil {
				return found
			}
		}
	}
	return nil
}

func extractRadiusString(m map[string]any) string {
	tl, okTL := floatFieldOK(m, "rectangleTopLeftCornerRadius")
	tr, okTR := floatFieldOK(m, "rectangleTopRightCornerRadius")
	br, okBR := floatFieldOK(m, "rectangleBottomRightCornerRadius")
	bl, okBL := floatFieldOK(m, "rectangleBottomLeftCornerRadius")
	if okTL || okTR || okBR || okBL {
		if tl == 0 && tr == 0 && br == 0 && bl == 0 {
			// Fall through to cornerRadius
		} else if tl == tr && tr == br && br == bl {
			return fmt.Sprintf("%gpx", round2(tl))
		} else {
			return fmt.Sprintf("%gpx %gpx %gpx %gpx", round2(tl), round2(tr), round2(br), round2(bl))
		}
	}
	if r, ok := floatFieldOK(m, "cornerRadius"); ok && r > 0 {
		return fmt.Sprintf("%gpx", round2(r))
	}
	return ""
}

func extractPaints(raw any) ([]string, []string) {
	arr, ok := raw.([]any)
	if !ok {
		return nil, nil
	}
	var fills []string
	var imgHashes []string
	for _, item := range arr {
		pm, ok := item.(map[string]any)
		if !ok {
			continue
		}
		if vis, ok := pm["visible"].(bool); ok && !vis {
			continue
		}
		ptype := strField(pm, "type")
		if imgHash := extractImageHashFromPaint(pm); imgHash != "" {
			imgHashes = append(imgHashes, imgHash)
			fills = append(fills, "image:"+imgHash[:min(12, len(imgHash))])
			continue
		}
		if c := formatPaintColor(pm); c != "" {
			fills = append(fills, c)
		} else if ptype != "" {
			fills = append(fills, strings.ToLower(ptype))
		}
	}
	return fills, imgHashes
}

func extractImageHashFromPaint(pm map[string]any) string {
	if img, ok := pm["image"].(map[string]any); ok {
		if h := strField(img, "hash", "sha", "sha1", "id"); len(h) >= 16 {
			return h
		}
		if hashBytes, ok := img["hash"].([]any); ok && len(hashBytes) == 20 {
			var sb strings.Builder
			for _, b := range hashBytes {
				if n, ok := b.(float64); ok {
					fmt.Fprintf(&sb, "%02x", int(n)&0xff)
				}
			}
			if sb.Len() == 40 {
				return sb.String()
			}
		}
	}
	if h := strField(pm, "imageHash", "imageRef"); len(h) >= 16 {
		return h
	}
	if u := strField(pm, "url", "imageUrl"); strings.Contains(u, "/api/pix/image-url/") {
		idx := strings.Index(u, "/api/pix/image-url/")
		tail := u[idx+len("/api/pix/image-url/"):]
		if q := strings.IndexAny(tail, "?#/"); q >= 0 {
			tail = tail[:q]
		}
		if len(tail) >= 16 {
			return tail
		}
	}
	return ""
}

func formatPaintColor(pm map[string]any) string {
	cm, ok := pm["color"].(map[string]any)
	if !ok {
		return ""
	}
	r, okR := floatFieldOK(cm, "r")
	g, okG := floatFieldOK(cm, "g")
	b, okB := floatFieldOK(cm, "b")
	if !okR || !okG || !okB {
		return ""
	}
	a := 1.0
	if ca, ok := floatFieldOK(cm, "a"); ok {
		a = ca
	}
	if op, ok := floatFieldOK(pm, "opacity"); ok {
		a *= op
	}
	ri, gi, bi := colorChannelByte(r), colorChannelByte(g), colorChannelByte(b)
	if a >= 0.995 {
		return fmt.Sprintf("#%02X%02X%02X", ri, gi, bi)
	}
	return fmt.Sprintf("rgba(%d,%d,%d,%.2g)", ri, gi, bi, round2(a))
}

func colorChannelByte(v float64) int {
	if v <= 1.0 {
		v *= 255.0
	}
	iv := int(math.Round(v))
	if iv < 0 {
		return 0
	}
	if iv > 255 {
		return 255
	}
	return iv
}

func extractStrokes(m map[string]any) []string {
	if show, ok := m["isShowStroke"].(bool); ok && !show {
		return nil
	}
	colors, _ := extractPaints(m["strokePaints"])
	if len(colors) == 0 {
		return nil
	}
	weight := round2(floatField(m, "strokeWeight"))
	out := make([]string, 0, len(colors))
	for _, c := range colors {
		if weight > 0 {
			out = append(out, fmt.Sprintf("%gpx %s", weight, c))
		} else {
			out = append(out, c)
		}
	}
	return out
}

func extractEffects(raw any) []string {
	arr, ok := raw.([]any)
	if !ok {
		return nil
	}
	var out []string
	for _, item := range arr {
		em, ok := item.(map[string]any)
		if !ok {
			continue
		}
		if vis, ok := em["visible"].(bool); ok && !vis {
			continue
		}
		et := strField(em, "type")
		radius := round2(floatField(em, "radius"))
		c := formatPaintColor(em)
		var ox, oy float64
		if off, ok := em["offset"].(map[string]any); ok {
			ox = round2(floatField(off, "x"))
			oy = round2(floatField(off, "y"))
		}
		if c != "" {
			out = append(out, fmt.Sprintf("%s(%g,%g,r=%g,%s)", et, ox, oy, radius, c))
		} else if et != "" {
			out = append(out, fmt.Sprintf("%s(r=%g)", et, radius))
		}
	}
	return out
}

func extractAutoLayout(raw any) *SpecAutoLayout {
	am, ok := raw.(map[string]any)
	if !ok {
		return nil
	}
	mode := strField(am, "stackMode", "layoutMode")
	gap := round2(floatField(am, "autoLayoutItemSpacing", "stackSpacing", "itemSpacing", "gap"))
	counterGap := round2(floatField(am, "autoLayoutCounterItemSpacing", "counterAxisSpacing"))
	pt := round2(floatField(am, "autoLayoutPaddingTop", "stackVerticalPadding", "paddingTop"))
	pr := round2(floatField(am, "autoLayoutPaddingRight", "stackPaddingRight", "paddingRight"))
	pb := round2(floatField(am, "autoLayoutPaddingBottom", "stackPaddingBottom", "paddingBottom"))
	pl := round2(floatField(am, "autoLayoutPaddingLeft", "stackHorizontalPadding", "paddingLeft"))
	minW := round2(floatField(am, "minWidth"))
	maxW := round2(floatField(am, "maxWidth"))
	minH := round2(floatField(am, "minHeight"))
	maxH := round2(floatField(am, "maxHeight"))
	absolute, _ := am["autoLayoutItemAbsolutePos"].(bool)
	reverse, _ := am["autoLayoutItemReverseDraw"].(bool)
	strokesInc, _ := am["autoLayoutIncludeBorders"].(bool)
	wResize, hResize := floatField(am, "autoLayoutWidthResize"), floatField(am, "autoLayoutHeightResize")
	fw, fh := wResize == 2, hResize == 2
	hw, hh := wResize == 1, hResize == 1
	if mode == "" || strings.EqualFold(mode, "NONE") {
		if !absolute && !fw && !fh && !hw && !hh && gap == 0 && counterGap == 0 && pt == 0 && pr == 0 && pb == 0 && pl == 0 && minW == 0 && maxW == 0 && minH == 0 && maxH == 0 {
			return nil
		}
	}
	return &SpecAutoLayout{
		Mode: mode, Gap: gap, CounterGap: counterGap,
		PaddingTop: pt, PaddingR: pr, PaddingB: pb, PaddingL: pl,
		Primary: strField(am, "autoLayoutPrimaryAlign"), Counter: strField(am, "autoLayoutCounterAlign"),
		CounterAlignContent: strField(am, "counterAxisAlignContent"),
		Absolute:            absolute, ReverseDraw: reverse, StrokesIncluded: strokesInc,
		FillWidth: fw, FillHeight: fh, HugWidth: hw, HugHeight: hh,
		MinWidth: minW, MaxWidth: maxW, MinHeight: minH, MaxHeight: maxH,
		Wrap: strField(am, "stackWrap") == "WRAP" || floatField(am, "autoLayoutDirection") == 3,
	}
}

func extractGeometryPaths(m map[string]any, multiKey, singleKey string) []string {
	var paths []string
	if arr, ok := m[multiKey].([]any); ok {
		for _, item := range arr {
			switch v := item.(type) {
			case string:
				if s := strings.TrimSpace(v); s != "" {
					paths = append(paths, s)
				}
			case map[string]any:
				if s := strField(v, "path", "data"); s != "" {
					paths = append(paths, s)
				}
			}
		}
	}
	if len(paths) == 0 {
		if s := strField(m, singleKey); s != "" {
			paths = append(paths, s)
		}
	}
	return paths
}

func extractStructuredPaints(raw any) []SpecPaint {
	arr, ok := raw.([]any)
	if !ok {
		return nil
	}
	var out []SpecPaint
	for _, item := range arr {
		pm, ok := item.(map[string]any)
		if !ok {
			continue
		}
		if vis, ok := pm["visible"].(bool); ok && !vis {
			continue
		}
		ptype := strings.ToUpper(strField(pm, "type"))
		if ptype == "" {
			ptype = "SOLID"
		}
		sp := SpecPaint{
			Type:           ptype,
			BlendMode:      strField(pm, "blendMode"),
			VariableName:   strField(pm, "variableColorName", "variableName"),
			ImageScaleMode: strField(pm, "imageScaleMode", "scaleMode"),
		}
		if sp.BlendMode == "NORMAL" || sp.BlendMode == "PASS_THROUGH" {
			sp.BlendMode = ""
		}
		if op, ok := floatFieldOK(pm, "opacity"); ok && op < 0.999 {
			sp.Opacity = round2(op)
		}
		if imgHash := extractImageHashFromPaint(pm); imgHash != "" {
			sp.Type = "IMAGE"
			sp.ImageHash = imgHash
			out = append(out, sp)
			continue
		}
		if strings.HasPrefix(ptype, "GRADIENT_") {
			sp.Angle = extractGradientAngle(pm)
			stopsRaw, _ := pm["stops"].([]any)
			if len(stopsRaw) == 0 {
				stopsRaw, _ = pm["gradientStops"].([]any)
			}
			for _, rawStop := range stopsRaw {
				sm, ok := rawStop.(map[string]any)
				if !ok {
					continue
				}
				c := formatPaintColor(sm)
				pos := round2(floatField(sm, "position"))
				if c != "" {
					sp.Stops = append(sp.Stops, SpecGradientStop{Color: c, Position: pos})
				}
			}
			if len(sp.Stops) > 0 {
				out = append(out, sp)
			}
			continue
		}
		if c := formatPaintColor(pm); c != "" {
			sp.Type = "SOLID"
			sp.Color = c
			out = append(out, sp)
		}
	}
	return out
}

func extractGradientAngle(pm map[string]any) float64 {
	if sp, ok1 := pm["startPt"].(map[string]any); ok1 {
		if ep, ok2 := pm["endPt"].(map[string]any); ok2 {
			dx := floatField(ep, "x") - floatField(sp, "x")
			dy := floatField(ep, "y") - floatField(sp, "y")
			if dx != 0 || dy != 0 {
				deg := math.Atan2(dy, dx)*180/math.Pi + 90
				deg = math.Mod(deg+360, 360)
				return round2(deg)
			}
		}
	}
	if handles, ok := pm["gradientHandlePositions"].([]any); ok && len(handles) >= 2 {
		h0, ok0 := handles[0].(map[string]any)
		h1, ok1 := handles[1].(map[string]any)
		if ok0 && ok1 {
			dx := floatField(h1, "x") - floatField(h0, "x")
			dy := floatField(h1, "y") - floatField(h0, "y")
			if dx != 0 || dy != 0 {
				deg := math.Atan2(dy, dx)*180/math.Pi + 90
				deg = math.Mod(deg+360, 360)
				return round2(deg)
			}
		}
	}
	if r, ok := floatFieldOK(pm, "rotation"); ok {
		return round2(r)
	}
	return 180
}

func extractStrokeDetails(m map[string]any) *SpecStrokeDetails {
	if show, ok := m["isShowStroke"].(bool); ok && !show {
		return nil
	}
	paints := extractStructuredPaints(m["strokePaints"])
	if len(paints) == 0 {
		paints = extractStructuredPaints(m["strokes"])
	}
	if len(paints) == 0 {
		return nil
	}
	sd := &SpecStrokeDetails{
		Weight: round2(floatField(m, "strokeWeight")),
		Top:    round2(floatField(m, "borderTopWeight", "strokeTopWeight")),
		Right:  round2(floatField(m, "borderRightWeight", "strokeRightWeight")),
		Bottom: round2(floatField(m, "borderBottomWeight", "strokeBottomWeight")),
		Left:   round2(floatField(m, "borderLeftWeight", "strokeLeftWeight")),
		Align:  strings.ToUpper(strField(m, "strokeAlign")),
		Cap:    strings.ToUpper(strField(m, "strokeCap")),
		Join:   strings.ToUpper(strField(m, "strokeJoin")),
		Paints: paints,
	}
	if dashes, ok := m["dashPattern"].([]any); ok && len(dashes) > 0 {
		for _, d := range dashes {
			if f, ok := numberValue(d); ok && f >= 0 {
				sd.DashPattern = append(sd.DashPattern, round2(f))
			}
		}
	} else if dashes, ok := m["dashPattern"].([]float64); ok && len(dashes) > 0 {
		sd.DashPattern = append([]float64(nil), dashes...)
	}
	return sd
}

func extractStructuredEffects(raw any) []SpecEffect {
	arr, ok := raw.([]any)
	if !ok {
		return nil
	}
	var out []SpecEffect
	for _, item := range arr {
		em, ok := item.(map[string]any)
		if !ok {
			continue
		}
		if vis, ok := em["visible"].(bool); ok && !vis {
			continue
		}
		et := strings.ToUpper(strField(em, "type"))
		if et == "" {
			continue
		}
		ef := SpecEffect{
			Type:      et,
			Color:     formatPaintColor(em),
			Radius:    round2(floatField(em, "radius")),
			Spread:    round2(floatField(em, "spread")),
			BlendMode: strField(em, "blendMode"),
		}
		if ef.BlendMode == "NORMAL" || ef.BlendMode == "PASS_THROUGH" {
			ef.BlendMode = ""
		}
		if off, ok := em["offset"].(map[string]any); ok {
			ef.OffsetX = round2(floatField(off, "x"))
			ef.OffsetY = round2(floatField(off, "y"))
		}
		out = append(out, ef)
	}
	return out
}

func SaveDesignSpecDirectoryWithSpec(dir string, rawDSL []byte, spec *DesignSpec) (*DesignSpec, error) {
	if len(rawDSL) == 0 {
		return nil, fmt.Errorf("DSL 为空")
	}
	if spec == nil {
		var err error
		spec, err = BuildDesignSpec(rawDSL)
		if err != nil {
			return nil, err
		}
	}
	if err := os.MkdirAll(dir, 0o755); err != nil {
		return spec, err
	}
	if err := securefs.WriteFileAtomic(filepath.Join(dir, "dsl.json"), rawDSL, 0o644); err != nil {
		return spec, err
	}
	if specBytes, mErr := json.MarshalIndent(spec, "", "  "); mErr == nil {
		_ = securefs.WriteFileAtomic(filepath.Join(dir, "design-spec.json"), append(specBytes, '\n'), 0o644)
	}
	_ = securefs.WriteFileAtomic(filepath.Join(dir, "design-spec.md"), []byte(FormatDesignSpecMarkdown(spec)), 0o644)
	return spec, nil
}

// SaveDesignSpecDirectory writes dsl.json, design-spec.json, and design-spec.md atomically.
func SaveDesignSpecDirectory(dir string, rawDSL []byte) (*DesignSpec, error) {
	return SaveDesignSpecDirectoryWithSpec(dir, rawDSL, nil)
}

func extractTextSpec(m map[string]any, fills []string) *SpecText {
	nodeType := strField(m, "type")
	text := strField(m, "nodeText", "characters")
	fontSize, hasSize := floatFieldOK(m, "fontSize")
	if text == "" && !hasSize && nodeType != "PARAGRAPH" && nodeType != "TEXT" {
		return nil
	}
	lh := ""
	if n, ok := floatFieldOK(m, "lineHeightNumber"); ok && n > 0 {
		unit := strField(m, "lineHeightUnit")
		if strings.EqualFold(unit, "PERCENT") {
			lh = fmt.Sprintf("%g%%", round2(n))
		} else {
			lh = fmt.Sprintf("%gpx", round2(n))
		}
	}
	ls := ""
	if n, ok := floatFieldOK(m, "letterSpacingNumber"); ok && n != 0 {
		unit := strField(m, "letterSpacingUnit")
		if strings.EqualFold(unit, "PERCENT") {
			ls = fmt.Sprintf("%g%%", round2(n))
		} else {
			ls = fmt.Sprintf("%gpx", round2(n))
		}
	}
	color := ""
	if len(fills) > 0 {
		color = fills[0]
	}
	fontStyle := strField(m, "fontStyle")
	italic := strings.Contains(strings.ToLower(fontStyle), "italic") || strings.Contains(strings.ToLower(fontStyle), "oblique")
	if b, ok := m["italic"].(bool); ok && b {
		italic = true
	}
	dec := strings.ToUpper(strField(m, "textDecoration"))
	if dec == "NONE" {
		dec = ""
	}
	tcase := strings.ToUpper(strField(m, "textCase"))
	if tcase == "ORIGIN" || tcase == "ORIGINAL" {
		tcase = ""
	}
	trunc := strings.ToUpper(strField(m, "textTruncation"))
	if trunc == "DISABLED" {
		trunc = ""
	}
	maxLines := int(round2(floatField(m, "maxLines")))
	var runs []SpecTextRun
	if rawRuns, ok := m["textRuns"].([]any); ok && len(rawRuns) > 0 {
		for _, item := range rawRuns {
			rm, ok := item.(map[string]any)
			if !ok {
				continue
			}
			rFills, _ := extractPaints(rm["fillPaints"])
			rColor := color
			if len(rFills) > 0 {
				rColor = rFills[0]
			}
			rStyle := strField(rm, "fontStyle")
			rItalic := strings.Contains(strings.ToLower(rStyle), "italic") || strings.Contains(strings.ToLower(rStyle), "oblique")
			rDec := strings.ToUpper(strField(rm, "textDecoration"))
			if rDec == "NONE" {
				rDec = ""
			}
			rCase := strings.ToUpper(strField(rm, "textCase"))
			if rCase == "ORIGIN" || rCase == "ORIGINAL" {
				rCase = ""
			}
			runText, _ := rm["text"].(string)
			runs = append(runs, SpecTextRun{
				Text:       runText,
				FontFamily: strField(rm, "fontFamily"),
				FontStyle:  rStyle,
				FontSize:   round2(floatField(rm, "fontSize")),
				FontWeight: round2(floatField(rm, "fontWeight")),
				Italic:     rItalic,
				Color:      rColor,
				Decoration: rDec,
				TextCase:   rCase,
				Link:       strField(rm, "link"),
			})
		}
	}
	return &SpecText{
		Text:             text,
		FontFamily:       strField(m, "fontFamily"),
		FontStyle:        fontStyle,
		FontSize:         round2(fontSize),
		FontWeight:       round2(floatField(m, "fontWeight")),
		Italic:           italic,
		LineHeight:       lh,
		LetterSpacing:    ls,
		AlignH:           strField(m, "textAlignHorizontal"),
		AlignV:           strField(m, "textAlignVertical"),
		Color:            color,
		Decoration:       dec,
		TextCase:         tcase,
		Truncation:       trunc,
		MaxLines:         maxLines,
		ParagraphIndent:  round2(floatField(m, "paragraphIndent")),
		ParagraphSpacing: round2(floatField(m, "paragraphSpacing")),
		Runs:             runs,
	}
}

func strField(m map[string]any, keys ...string) string {
	for _, k := range keys {
		if s, ok := m[k].(string); ok && strings.TrimSpace(s) != "" {
			return strings.TrimSpace(s)
		}
	}
	return ""
}

func floatField(m map[string]any, keys ...string) float64 {
	v, _ := floatFieldOK(m, keys...)
	return v
}

func floatFieldOK(m map[string]any, keys ...string) (float64, bool) {
	for _, k := range keys {
		var value float64
		switch v := m[k].(type) {
		case float64:
			value = v
		case float32:
			value = float64(v)
		case int:
			value = float64(v)
		case int64:
			value = float64(v)
		case json.Number:
			parsed, err := v.Float64()
			if err != nil {
				continue
			}
			value = parsed
		default:
			continue
		}
		if !math.IsNaN(value) && !math.IsInf(value, 0) {
			return value, true
		}
	}
	return 0, false
}

func stringSliceField(m map[string]any, key string) []string {
	if values, ok := m[key].([]string); ok && len(values) > 0 {
		return append([]string(nil), values...)
	}
	arr, ok := m[key].([]any)
	if !ok || len(arr) == 0 {
		return nil
	}
	out := make([]string, 0, len(arr))
	for _, item := range arr {
		if s, ok := item.(string); ok && s != "" {
			out = append(out, s)
		}
	}
	return out
}

func round2(v float64) float64 {
	return math.Round(v*100) / 100
}

func sortedKeys(set map[string]struct{}) []string {
	if len(set) == 0 {
		return nil
	}
	out := make([]string, 0, len(set))
	for k := range set {
		out = append(out, k)
	}
	sort.Strings(out)
	return out
}

func limitSlice(items []string, n int) []string {
	if len(items) <= n {
		return items
	}
	return items[:n]
}

func truncateStr(s string, maxRunes int) string {
	s = strings.ReplaceAll(strings.ReplaceAll(s, "\r", " "), "\n", " ")
	runes := []rune(s)
	if len(runes) <= maxRunes {
		return s
	}
	return string(runes[:maxRunes]) + "..."
}

func escapeMD(s string) string {
	return strings.ReplaceAll(strings.ReplaceAll(s, "|", `\|`), "\n", " ")
}
