package modao

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"math"
	"mime/multipart"
	"net/http"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"time"

	"github.com/yuantongkang/modao-d2c/internal/securefs"
	"github.com/yuantongkang/modao-d2c/internal/session"
)

// KiwiPageSummary describes one top-level page (CANVAS) inside a Modao document.
type KiwiPageSummary struct {
	ID         string `json:"id"`
	Name       string `json:"name"`
	BoardCount int    `json:"boardCount"`
}

// KiwiNodeLocation gives O(1) resolution of any node's page, expand path, and bounding box.
type KiwiNodeLocation struct {
	ID               string   `json:"id"`
	Name             string   `json:"name"`
	Type             string   `json:"type"`
	PageID           string   `json:"pageId"`
	PageName         string   `json:"pageName"`
	ExpandPath       []string `json:"expandPath"`
	Width            float64  `json:"width"`
	Height           float64  `json:"height"`
	GlobalLeft       float64  `json:"globalLeft"`
	GlobalTop        float64  `json:"globalTop"`
	ChildCount       int      `json:"childCount"`
	HasExportPresets bool     `json:"hasExportPresets"`
}

// ListPagesFromKiwiDoc returns all non-internal pages in document order.
func ListPagesFromKiwiDoc(doc *KiwiDoc) []KiwiPageSummary {
	if doc == nil {
		return nil
	}
	out := make([]KiwiPageSummary, 0, len(doc.Pages))
	for _, p := range doc.Pages {
		out = append(out, KiwiPageSummary{
			ID:         p.ID(),
			Name:       p.Name,
			BoardCount: doc.childCount(p.ID()),
		})
	}
	return out
}

// LocateNodeInKiwiDoc finds any node across all pages and computes its exact page + expandPath.
func LocateNodeInKiwiDoc(doc *KiwiDoc, nodeID string) (*KiwiNodeLocation, error) {
	if doc == nil {
		return nil, fmt.Errorf("文档为空")
	}
	n := doc.ByID[strings.TrimSpace(nodeID)]
	if n == nil {
		return nil, fmt.Errorf("文档中找不到节点 %s", nodeID)
	}
	page, expandPath := doc.AncestorChain(n.ID())
	gx, gy := doc.GlobalOrigin(n.ID())
	w, h := 0.0, 0.0
	if n.Size != nil {
		w, h = n.Size.X, n.Size.Y
	}
	loc := &KiwiNodeLocation{
		ID:               n.ID(),
		Name:             n.Name,
		Type:             n.Type,
		ExpandPath:       expandPath,
		Width:            round6(w),
		Height:           round6(h),
		GlobalLeft:       round6(gx),
		GlobalTop:        round6(gy),
		ChildCount:       doc.childCount(n.ID()),
		HasExportPresets: len(n.ExportSettings) > 0,
	}
	if page != nil {
		loc.PageID = page.ID()
		loc.PageName = page.Name
	}
	return loc, nil
}

// BoardsFromKiwiDoc enumerates boards on a page (matching Modao's tree expansion semantics)
// with zero browser launch. When allPages is true, enumerates top-level nodes of every page.
func BoardsFromKiwiDoc(doc *KiwiDoc, pageQuery string, expandIDs []string, filter string, allPages bool) ([]Board, string, error) {
	if doc == nil {
		return nil, "", fmt.Errorf("Kiwi 文档为空")
	}
	expandSet := make(map[string]bool, len(expandIDs))
	for _, id := range expandIDs {
		id = strings.TrimSpace(id)
		if id != "" {
			expandSet[id] = true
		}
	}
	filter = strings.TrimSpace(filter)
	matches := func(n *KiwiNode) bool {
		if filter == "" {
			return true
		}
		return strings.Contains(n.Name, filter) || strings.Contains(n.ID(), filter)
	}

	var out []Board
	var appendNode func(n *KiwiNode, pagePrefix string, depth int)
	appendNode = func(n *KiwiNode, pagePrefix string, depth int) {
		if n == nil || n.InternalOnly || n.StyleType != "" || n.Type == "VARIABLE" || n.Type == "VARIABLE_SET" {
			return
		}
		id := n.ID()
		if matches(n) {
			layerTag := n.Type
			if n.Size != nil && (n.Size.X > 0 || n.Size.Y > 0) {
				layerTag = fmt.Sprintf("%s %dx%d", n.Type, int(math.Round(n.Size.X)), int(math.Round(n.Size.Y)))
			}
			if pagePrefix != "" {
				layerTag = pagePrefix + " | " + layerTag
			}
			if count := doc.childCount(id); count > 0 {
				layerTag += fmt.Sprintf(" (%d children)", count)
			}
			out = append(out, Board{
				ID:    id,
				Name:  n.Name,
				Layer: layerTag,
			})
		}
		if expandSet[id] && depth < 16 {
			for _, child := range doc.Children[id] {
				appendNode(child, pagePrefix, depth+1)
			}
		}
	}

	if allPages {
		for _, p := range doc.Pages {
			for _, child := range doc.Children[p.ID()] {
				appendNode(child, p.Name, 0)
			}
		}
		return out, "", nil
	}

	var targetPage *KiwiNode
	if strings.TrimSpace(pageQuery) != "" {
		targetPage = doc.FindPage(pageQuery)
		if targetPage == nil {
			var names []string
			for _, p := range doc.Pages {
				names = append(names, fmt.Sprintf("%s(%s)", p.Name, p.ID()))
			}
			return nil, "", fmt.Errorf("找不到页面 %q；可用页面：%s", pageQuery, strings.Join(names, ", "))
		}
	} else if len(expandIDs) > 0 {
		// Infer page from the first expandID if caller omitted --page.
		if p, _ := doc.AncestorChain(expandIDs[0]); p != nil {
			targetPage = p
		}
	}
	if targetPage == nil {
		targetPage = doc.FindPage("")
	}
	if targetPage == nil {
		return nil, "", fmt.Errorf("文档中没有任何页面")
	}

	// If caller passed expandIDs that are NOT directly top-level under targetPage,
	// auto-include their intermediate ancestors so nested boards appear cleanly.
	for _, eid := range expandIDs {
		_, chain := doc.AncestorChain(eid)
		for _, anc := range chain {
			expandSet[anc] = true
		}
	}

	for _, child := range doc.Children[targetPage.ID()] {
		appendNode(child, "", 0)
	}
	return out, targetPage.Name, nil
}

// --- Pure Go Kiwi -> Modao D2C DSL converter (matches 1820.a58ca223.js) ---

// KiwiToDSLResult holds the generated dsl.json bytes plus resolved board metadata.
type KiwiToDSLResult struct {
	spec       *DesignSpec
	DSLBytes   []byte
	BoardID    string
	BoardName  string
	PageName   string
	Width      int
	Height     int
	NodeCount  int
	ExpandPath []string
}

// KiwiToDSL converts a single board subtree in doc into Modao's official D2C DSL JSON
// (`pixTreeDslNodes`, `pixComponentTreeDslNodes`, `variableMap`, etc.) in pure Go (<5ms).
// If boardID points to a SECTION container, returns *SectionNodesError immediately with
// all direct child boards so callers can stop fast or use --expand-section.
func KiwiToDSL(doc *KiwiDoc, boardID string) (*KiwiToDSLResult, error) {
	result, payload, err := kiwiToDSLPayload(doc, boardID)
	if err != nil {
		return nil, err
	}
	rawJSON, err := json.Marshal(payload)
	if err != nil {
		return nil, fmt.Errorf("序列化 DSL JSON 失败：%w", err)
	}
	result.DSLBytes = rawJSON
	return result, nil
}

func KiwiToDesignSpec(doc *KiwiDoc, boardID string) (*KiwiToDSLResult, *DesignSpec, error) {
	result, payload, err := kiwiToDSLPayload(doc, boardID)
	if err != nil {
		return nil, nil, err
	}
	spec, err := buildDesignSpec(payload)
	if err != nil {
		return nil, nil, err
	}
	rawJSON, err := json.Marshal(payload)
	if err != nil {
		return nil, nil, fmt.Errorf("序列化 DSL JSON 失败：%w", err)
	}
	result.DSLBytes = rawJSON
	result.spec = spec
	return result, spec, nil
}

func isSection(doc *KiwiDoc, id string) bool {
	node := doc.ByID[strings.TrimSpace(id)]
	return node != nil && strings.EqualFold(node.Type, "SECTION")
}

func (doc *KiwiDoc) VisibleChildren(id string) []SectionChildBoard {
	children := make([]SectionChildBoard, 0, len(doc.Children[id]))
	for _, child := range doc.Children[id] {
		if !child.IsVisible() || child.InternalOnly {
			continue
		}
		item := SectionChildBoard{ID: child.ID(), Name: child.Name, Type: child.Type}
		if child.Size != nil {
			item.Width = int(math.Round(child.Size.X))
			item.Height = int(math.Round(child.Size.Y))
		}
		children = append(children, item)
	}
	return children
}

// ChildText locates the child and uses the same visible text and instance
// overrides as inspect. Each child is converted independently to bound memory.
func (doc *KiwiDoc) ChildText(id string) *ChildTextDetails {
	x, y := doc.GlobalOrigin(id)
	details := &ChildTextDetails{GlobalLeft: round6(x), GlobalTop: round6(y), Texts: []NodeText{}}
	converter := kiwiDSLConverter{doc: doc, rootBoardID: id, visitedSymbols: map[string]bool{}}
	root := converter.convertNode(doc.ByID[id], nil, nil, x, y, true, nil)
	var collect func(map[string]any)
	collect = func(node map[string]any) {
		if text, ok := node["nodeText"].(string); ok && text != "" {
			nodeID, _ := node["guid"].(string)
			details.Texts = append(details.Texts, NodeText{ID: nodeID, Text: text})
		}
		children, _ := node["childNode"].([]any)
		for _, child := range children {
			item, _ := child.(map[string]any)
			collect(item)
		}
	}
	collect(root)
	return details
}

func kiwiToDSLPayload(doc *KiwiDoc, boardID string) (*KiwiToDSLResult, map[string]any, error) {
	if doc == nil {
		return nil, nil, fmt.Errorf("Kiwi 文档为空")
	}
	boardID = strings.TrimSpace(boardID)
	root := doc.ByID[boardID]
	if root == nil {
		return nil, nil, fmt.Errorf("Kiwi 文档中找不到目标画板 %s", boardID)
	}
	if strings.EqualFold(root.Type, "SECTION") {
		return nil, nil, &SectionNodesError{BoardID: boardID, Children: doc.VisibleChildren(boardID)}
	}

	page, expandPath := doc.AncestorChain(boardID)
	pageID := "0:1"
	pageName := ""
	if page != nil {
		pageID = page.ID()
		pageName = page.Name
	}
	gx, gy := doc.GlobalOrigin(boardID)

	conv := &kiwiDSLConverter{
		doc:            doc,
		rootBoardID:    boardID,
		rootPageID:     pageID,
		visitedSymbols: map[string]bool{},
	}
	dslRoot := conv.convertNode(root, nil, []string{pageID}, gx, gy, true, nil)
	if dslRoot == nil {
		return nil, nil, fmt.Errorf("无法转换画板 %s 为 DSL", boardID)
	}
	dslRoot["depth"] = 1
	dslRoot["parentGuid"] = pageID
	dslRoot["parentGuids"] = []string{pageID}
	dslRoot["left"] = 0.0
	dslRoot["top"] = 0.0
	dslRoot["globalLeft"] = round6(gx)
	dslRoot["globalTop"] = round6(gy)

	payload := map[string]any{
		"variableMap":              map[string]any{},
		"variableSetMap":           map[string]any{},
		"localStyleMap":            map[string]any{},
		"pixComponentTreeDslNodes": []any{},
		"pixTreeDslNodes":          []any{dslRoot},
		"isContainFixed":           conv.isContainFixed,
	}
	w, h := 0, 0
	if root.Size != nil {
		w, h = int(math.Round(root.Size.X)), int(math.Round(root.Size.Y))
	}
	return &KiwiToDSLResult{
		BoardID:    boardID,
		BoardName:  root.Name,
		PageName:   pageName,
		Width:      w,
		Height:     h,
		NodeCount:  conv.nodeCount,
		ExpandPath: expandPath,
	}, payload, nil
}

type kiwiDSLConverter struct {
	doc            *KiwiDoc
	rootBoardID    string
	rootPageID     string
	isContainFixed bool
	nodeCount      int
	visitedSymbols map[string]bool
}

func (c *kiwiDSLConverter) convertNode(
	n *KiwiNode,
	parent *KiwiNode,
	parentGuids []string,
	globalLeft, globalTop float64,
	isRoot bool,
	overrideMap map[string]*KiwiNode,
) map[string]any {
	if n == nil || n.InternalOnly || n.StyleType != "" || n.Type == "VARIABLE" || n.Type == "VARIABLE_SET" {
		return nil
	}
	if !isRoot && !n.IsVisible() {
		return nil
	}

	// Merge any symbolOverride matching this node's GUID if inside an INSTANCE expansion.
	eff := n
	if len(overrideMap) > 0 {
		if ov := overrideMap[n.ID()]; ov != nil {
			eff = mergeNodeOverride(n, ov)
			if !eff.IsVisible() {
				return nil
			}
		}
	}

	c.nodeCount++

	w, h := 0.0, 0.0
	if eff.Size != nil {
		w, h = eff.Size.X, eff.Size.Y
	}
	if (eff.Type == "VECTOR" || eff.Type == "LINE") && h < 0.1 {
		if eff.StrokeWeight > 0 {
			h = eff.StrokeWeight
		} else {
			h = 1
		}
	}

	left, top, angle, flipH, flipV := decomposeTransform(eff, parent, w, h, isRoot)
	curGlobalLeft := globalLeft
	curGlobalTop := globalTop
	if !isRoot {
		curGlobalLeft = globalLeft + left
		curGlobalTop = globalTop + top
	}

	dslType := eff.Type
	if eff.Mask && !eff.ShowMask {
		dslType = "MASK"
	} else if eff.IsStateGroup {
		dslType = "StateGroup"
	} else if eff.Type == "TEXT" {
		dslType = "PARAGRAPH"
	} else if eff.Type == "INSTANCE" {
		// Expand instances cleanly as FRAME containers with resolved symbol children so
		// server-side dsl2code generates complete React JSX/CSS without missing symbols!
		dslType = "FRAME"
	}

	parentGuid := c.rootPageID
	if !isRoot && parent != nil {
		parentGuid = parent.ID()
	}

	frameMaskDisabled := true
	if eff.Type == "FRAME" || eff.Type == "GROUP" || eff.Type == "SYMBOL" || eff.Type == "INSTANCE" {
		if eff.HasFrameMask {
			frameMaskDisabled = eff.FrameMaskDisabled
		} else {
			frameMaskDisabled = false
		}
	}

	blendMode := eff.BlendMode
	if blendMode == "" {
		blendMode = "PASS_THROUGH"
	}
	hConstraint := eff.HorizontalConstraint
	if hConstraint == "" {
		hConstraint = "MIN"
	}
	vConstraint := eff.VerticalConstraint
	if vConstraint == "" {
		vConstraint = "MIN"
	}

	out := map[string]any{
		"name":                 eff.Name,
		"guid":                 eff.ID(),
		"type":                 dslType,
		"parentGuid":           parentGuid,
		"parentGuids":          append([]string(nil), parentGuids...),
		"position":             eff.ParentPosition,
		"width":                round6(w),
		"height":               round6(h),
		"left":                 round6(left),
		"top":                  round6(top),
		"globalLeft":           round6(curGlobalLeft),
		"globalTop":            round6(curGlobalTop),
		"frameMaskDisabled":    frameMaskDisabled,
		"mask":                 eff.Mask,
		"showMask":             eff.ShowMask,
		"blendMode":            blendMode,
		"horizontalConstraint": hConstraint,
		"verticalConstraint":   vConstraint,
	}
	if eff.Mask && eff.MaskType != "" {
		out["maskType"] = eff.MaskType
	}
	if eff.Type == "INSTANCE" && eff.SymbolData != nil && !eff.SymbolData.SymbolID.IsZero() {
		out["componentId"] = eff.SymbolData.SymbolID.String()
	}
	if eff.AliasName != "" {
		out["aliasName"] = eff.AliasName
	}
	if eff.HasOpacity && math.Abs(eff.Opacity-1) > 1e-4 {
		out["opacity"] = round6(eff.Opacity)
	}
	if math.Abs(angle) > 1e-4 {
		out["angle"] = round6(angle)
	}
	if flipH {
		out["flipHorizontally"] = true
	}
	if flipV {
		out["flipVertically"] = true
	}
	if eff.ScrollBehavior != "" {
		out["scrollBehavior"] = eff.ScrollBehavior
		c.isContainFixed = true
	}
	if eff.ScrollDirection != "" {
		out["scrollDirection"] = eff.ScrollDirection
	}

	// Bottom / Right offsets relative to parent box.
	if !isRoot && parent != nil && parent.Size != nil {
		out["bottom"] = round6(parent.Size.Y - top - h)
		out["right"] = round6(parent.Size.X - left - w)
	}

	// Corner radii.
	tl, tr, bl, br := eff.CornerTopLeft, eff.CornerTopRight, eff.CornerBottomLeft, eff.CornerBottomRight
	if !eff.HasCornerTopLeft && eff.HasCornerRadius {
		tl = eff.CornerRadius
	}
	if !eff.HasCornerTopRight && eff.HasCornerRadius {
		tr = eff.CornerRadius
	}
	if !eff.HasCornerBottomLeft && eff.HasCornerRadius {
		bl = eff.CornerRadius
	}
	if !eff.HasCornerBottomRight && eff.HasCornerRadius {
		br = eff.CornerRadius
	}
	if tl > 0 || tr > 0 || bl > 0 || br > 0 || eff.HasCornerRadius {
		out["rectangleTopLeftCornerRadius"] = round6(tl)
		out["rectangleTopRightCornerRadius"] = round6(tr)
		out["rectangleBottomLeftCornerRadius"] = round6(bl)
		out["rectangleBottomRightCornerRadius"] = round6(br)
		if !eff.CornerToolIndependent {
			cr := eff.CornerRadius
			if cr == 0 && bl > 0 {
				cr = bl
			}
			out["cornerRadius"] = round6(cr)
		}
	}

	// Fill paints (fallback to backgroundPaints if fillPaints empty on FRAME).
	paints := eff.FillPaints
	if len(paints) == 0 && len(eff.BackgroundPaints) > 0 {
		paints = eff.BackgroundPaints
	}
	out["fillPaints"] = convertPaints(paints, w, h)

	// Strokes.
	if len(eff.StrokePaints) > 0 {
		out["strokePaints"] = convertPaints(eff.StrokePaints, w, h)
		out["isShowStroke"] = true
		if eff.StrokeWeight > 0 {
			out["strokeWeight"] = round6(eff.StrokeWeight)
		}
		if eff.BorderTop > 0 {
			out["borderTopWeight"] = round6(eff.BorderTop)
		}
		if eff.BorderBottom > 0 {
			out["borderBottomWeight"] = round6(eff.BorderBottom)
		}
		if eff.BorderLeft > 0 {
			out["borderLeftWeight"] = round6(eff.BorderLeft)
		}
		if eff.BorderRight > 0 {
			out["borderRightWeight"] = round6(eff.BorderRight)
		}
		align := eff.StrokeAlign
		if align == "" {
			align = "INSIDE"
		}
		out["strokeAlign"] = align
		capVal := eff.StrokeCap
		if capVal == "" {
			capVal = "NONE"
		}
		out["strokeCap"] = capVal
		joinVal := eff.StrokeJoin
		if joinVal == "" {
			joinVal = "MITER"
		}
		out["strokeJoin"] = joinVal
		if len(eff.DashPattern) > 0 {
			out["dashPattern"] = eff.DashPattern
		}
	}

	// Effects (shadows, blurs).
	if len(eff.Effects) > 0 {
		out["effects"] = convertEffects(eff.Effects)
	}

	// AutoLayout (matches 1820.a58ca223.js getNodeAutoLayout + nx fillAutoLayoutResize).
	out["autoLayout"] = buildAutoLayoutDSL(eff, parent)
	if parent != nil && parent.StackMode != "" && parent.StackMode != "NONE" && !eff.AutoLayoutAbsolutePos {
		out["autoLayoutByParent"] = true
	}

	// Vector / Geometry paths.
	if eff.Type == "VECTOR" || eff.Type == "BOOLEAN_OPERATION" || eff.Type == "STAR" || eff.Type == "LINE" || eff.Type == "ELLIPSE" || eff.Type == "REGULAR_POLYGON" {
		if len(eff.FillGeometry) > 0 {
			var geoms []map[string]any
			for i, fg := range eff.FillGeometry {
				idx := int(fg.BlobIndex)
				if idx < 0 || idx >= len(c.doc.Blobs) {
					continue
				}
				if d := DecodePathBlob(c.doc.Blobs[idx]); d != "" {
					if i == 0 {
						out["fillGeometry"] = d
						if fg.WindingRule != "" {
							out["fillGeometryWindingRule"] = fg.WindingRule
						}
					}
					geoms = append(geoms, map[string]any{"path": d, "windingRule": fg.WindingRule})
				}
			}
			if len(geoms) > 1 {
				out["fillGeometries"] = geoms
			}
		}
		if len(eff.StrokeGeometry) > 0 {
			var geoms []map[string]any
			for i, sg := range eff.StrokeGeometry {
				idx := int(sg.BlobIndex)
				if idx < 0 || idx >= len(c.doc.Blobs) {
					continue
				}
				if d := DecodePathBlob(c.doc.Blobs[idx]); d != "" {
					if i == 0 {
						out["strokeGeometry"] = d
					}
					geoms = append(geoms, map[string]any{"path": d, "windingRule": sg.WindingRule})
				}
			}
			if len(geoms) > 1 {
				out["strokeGeometries"] = geoms
			}
		}
		if eff.Type == "VECTOR" {
			out["svgSha"] = "Vector_" + strings.ReplaceAll(eff.ID(), ":", "_") + ".svg"
			out["originWidth"] = round6(w)
			out["originHeight"] = round6(h)
			out["inset"] = []int{0, 0, 0, 0}
			if _, ok := out["angle"]; !ok {
				out["angle"] = 0
			}
		}
	}

	// Text / Paragraph fields.
	if eff.Type == "TEXT" {
		attachTextDSL(out, eff)
	}

	// Children (normal children OR resolved master SYMBOL children for INSTANCE nodes).
	childParentGuids := append(append([]string(nil), parentGuids...), eff.ID())
	var rawKids []*KiwiNode
	childOverrides := overrideMap
	if eff.Type == "INSTANCE" && eff.SymbolData != nil && !eff.SymbolData.SymbolID.IsZero() {
		symID := eff.SymbolData.SymbolID.String()
		if !c.visitedSymbols[symID] {
			if sym := c.doc.ByID[symID]; sym != nil {
				c.visitedSymbols[symID] = true
				defer delete(c.visitedSymbols, symID)
				// Inherit master symbol fills/cornerRadius if instance didn't override them.
				if len(eff.FillPaints) == 0 && len(sym.FillPaints) > 0 {
					out["fillPaints"] = convertPaints(sym.FillPaints, w, h)
				}
				if !eff.HasCornerRadius && sym.HasCornerRadius {
					out["cornerRadius"] = round6(sym.CornerRadius)
					out["rectangleTopLeftCornerRadius"] = round6(sym.CornerRadius)
					out["rectangleTopRightCornerRadius"] = round6(sym.CornerRadius)
					out["rectangleBottomLeftCornerRadius"] = round6(sym.CornerRadius)
					out["rectangleBottomRightCornerRadius"] = round6(sym.CornerRadius)
				}
				// Merge symbolOverrides keyed by target node GUID.
				mergedOv := make(map[string]*KiwiNode, len(overrideMap)+len(eff.SymbolData.SymbolOverrides))
				for k, v := range overrideMap {
					mergedOv[k] = v
				}
				for _, ov := range eff.SymbolData.SymbolOverrides {
					if ov == nil {
						continue
					}
					if len(ov.GUIDPath) > 0 {
						last := ov.GUIDPath[len(ov.GUIDPath)-1]
						mergedOv[last.String()] = ov
					} else if !ov.GUID.IsZero() {
						mergedOv[ov.GUID.String()] = ov
					}
				}
				childOverrides = mergedOv
				rawKids = c.doc.Children[symID]
			}
		}
	} else {
		rawKids = c.doc.Children[eff.ID()]
	}

	childNodes := make([]any, 0, len(rawKids))
	for _, kid := range rawKids {
		if converted := c.convertNode(kid, eff, childParentGuids, curGlobalLeft, curGlobalTop, false, childOverrides); converted != nil {
			childNodes = append(childNodes, converted)
		}
	}
	out["childNode"] = childNodes
	return out
}

func mergeNodeOverride(base, ov *KiwiNode) *KiwiNode {
	cp := *base
	if ov.HasVisible {
		cp.Visible = ov.Visible
		cp.HasVisible = true
	}
	if ov.HasOpacity {
		cp.Opacity = ov.Opacity
		cp.HasOpacity = true
	}
	if ov.Name != "" {
		cp.Name = ov.Name
	}
	if ov.Size != nil {
		cp.Size = ov.Size
	}
	if len(ov.FillPaints) > 0 {
		cp.FillPaints = ov.FillPaints
	}
	if len(ov.StrokePaints) > 0 {
		cp.StrokePaints = ov.StrokePaints
	}
	if ov.TextData != nil && ov.TextData.Characters != "" {
		td := *ov.TextData
		if len(td.FontMetaData) == 0 && base.TextData != nil {
			td.FontMetaData = base.TextData.FontMetaData
		}
		cp.TextData = &td
	}
	if ov.FontName != nil {
		cp.FontName = ov.FontName
	}
	if ov.FontSize > 0 {
		cp.FontSize = ov.FontSize
	}
	return &cp
}

func decomposeTransform(n, parent *KiwiNode, w, h float64, isRoot bool) (left, top, angle float64, flipH, flipV bool) {
	if isRoot || n.Transform == nil {
		return 0, 0, 0, false, false
	}
	m := n.Transform
	left, top = m.M02, m.M12
	// Detect rotation/flip from 2x2 upper-left submatrix.
	det := m.M00*m.M11 - m.M01*m.M10
	if det < 0 {
		if m.M00 < 0 {
			flipH = true
		} else {
			flipV = true
		}
	}
	rad := math.Atan2(m.M10, m.M00)
	deg := rad * 180.0 / math.Pi
	if math.Abs(deg) > 0.01 && math.Abs(math.Abs(deg)-180) > 0.01 {
		angle = deg
	}
	_ = parent
	_ = w
	_ = h
	return left, top, angle, flipH, flipV
}

func normalizeKiwiRGB(c KiwiColor) (float64, float64, float64) {
	r, g, b := c.R, c.G, c.B
	if r <= 1 && g <= 1 && b <= 1 && c.A <= 1 {
		return math.Round(r * 255), math.Round(g * 255), math.Round(b * 255)
	}
	return math.Round(r), math.Round(g), math.Round(b)
}

func convertColor(c *KiwiColor, visible bool, opacity float64) map[string]any {
	if c == nil {
		return map[string]any{"r": 0, "g": 0, "b": 0, "a": 1}
	}
	r, g, b := normalizeKiwiRGB(*c)
	a := 0.0
	if visible {
		a = opacity
		if a == 0 && c.A > 0 {
			if c.A > 1 {
				a = c.A / 255.0
			} else {
				a = c.A
			}
		}
	}
	return map[string]any{
		"r": round6(r),
		"g": round6(g),
		"b": round6(b),
		"a": round6(a),
	}
}

func convertPaints(paints []KiwiPaint, w, h float64) []any {
	out := make([]any, 0, len(paints))
	for _, p := range paints {
		vis := true
		if p.HasVisible {
			vis = p.Visible
		}
		op := 1.0
		if p.HasOpacity {
			op = p.Opacity
		}
		bm := p.BlendMode
		if bm == "" {
			bm = "NORMAL"
		}
		pt := p.Type
		if pt == "" {
			pt = "SOLID"
		}
		stops := make([]any, 0, len(p.Stops))
		for _, st := range p.Stops {
			sr, sg, sb := normalizeKiwiRGB(st.Color)
			sa := st.Color.A
			if sa > 1 {
				sa = (sa / 255.0) * op
			} else {
				sa = sa * op
			}
			if !vis {
				sa = 0
			}
			stops = append(stops, map[string]any{
				"color": map[string]any{
					"r": round6(sr),
					"g": round6(sg),
					"b": round6(sb),
					"a": round6(sa),
				},
				"position": round6(st.Position),
			})
		}
		item := map[string]any{
			"blendMode": bm,
			"color":     convertColor(p.Color, vis, op),
			"opacity":   round6(op),
			"type":      pt,
			"visible":   vis,
			"stops":     stops,
		}
		if p.Transform != nil {
			item["transform"] = map[string]any{
				"m00": round6(p.Transform.M00), "m01": round6(p.Transform.M01), "m02": round6(p.Transform.M02),
				"m10": round6(p.Transform.M10), "m11": round6(p.Transform.M11), "m12": round6(p.Transform.M12),
			}
			if w > 0 || h > 0 {
				lp, sp, ep := computeGradientPoints(pt, w, h, *p.Transform)
				item["leftPt"] = map[string]any{"x": round6(lp.X), "y": round6(lp.Y)}
				item["startPt"] = map[string]any{"x": round6(sp.X), "y": round6(sp.Y)}
				item["endPt"] = map[string]any{"x": round6(ep.X), "y": round6(ep.Y)}
			}
		}
		if p.Rotation != 0 {
			item["rotation"] = round6(p.Rotation)
		}
		if pt == "IMAGE" || pt == "GIF" || pt == "VIDEO" {
			if p.Image != nil && p.Image.Hash != "" {
				item["image"] = map[string]any{
					"name": p.Image.Name,
					"hash": p.Image.Hash,
				}
			}
			if p.ImageScaleMode != "" {
				item["imageScaleMode"] = p.ImageScaleMode
			}
			if p.Scale != 0 {
				item["scale"] = round6(p.Scale)
			}
			if p.OriginalImageWidth > 0 {
				item["originalImageWidth"] = p.OriginalImageWidth
			}
			if p.OriginalImageHeight > 0 {
				item["originalImageHeight"] = p.OriginalImageHeight
			}
			if p.PaintFilter != nil {
				pf := map[string]any{
					"tint": round6(p.PaintFilter.Tint), "shadows": round6(p.PaintFilter.Shadows),
					"highlights": round6(p.PaintFilter.Highlights), "exposure": round6(p.PaintFilter.Exposure),
					"temperature": round6(p.PaintFilter.Temperature), "vibrance": round6(p.PaintFilter.Vibrance),
					"contrast": round6(p.PaintFilter.Contrast), "hue": round6(p.PaintFilter.Hue),
				}
				item["paintFilter"] = pf
				item["filters"] = pf
			}
		}
		out = append(out, item)
	}
	return out
}

// computeGradientPoints reproduces 1820.a58ca223.js nX():
// diag(w,h,1) * inv(transform) * (nM for linear | nI for radial/angular/diamond).
func computeGradientPoints(paintType string, w, h float64, m KiwiMatrix) (KiwiVec2, KiwiVec2, KiwiVec2) {
	if math.Abs(w) < 1.0/4096.0 {
		w = 1
	}
	if math.Abs(h) < 1.0/4096.0 {
		h = 1
	}
	var basis [3][3]float64
	if paintType == "GRADIENT_LINEAR" {
		basis = [3][3]float64{{0, 0, 1}, {1, 0.5, 0.5}, {1, 1, 1}}
	} else {
		basis = [3][3]float64{{0.5, 0.5, 1}, {1, 0.5, 0.5}, {1, 1, 1}}
	}
	inv, ok := invert3x3([3][3]float64{
		{m.M00, m.M01, m.M02},
		{m.M10, m.M11, m.M12},
		{0, 0, 1},
	})
	if !ok {
		return KiwiVec2{}, KiwiVec2{}, KiwiVec2{}
	}
	scale := [3][3]float64{{w, 0, 0}, {0, h, 0}, {0, 0, 1}}
	prod := mul3x3(mul3x3(scale, inv), basis)
	return KiwiVec2{X: prod[0][0], Y: prod[1][0]},
		KiwiVec2{X: prod[0][1], Y: prod[1][1]},
		KiwiVec2{X: prod[0][2], Y: prod[1][2]}
}

func mul3x3(a, b [3][3]float64) [3][3]float64 {
	var r [3][3]float64
	for i := 0; i < 3; i++ {
		for j := 0; j < 3; j++ {
			r[i][j] = a[i][0]*b[0][j] + a[i][1]*b[1][j] + a[i][2]*b[2][j]
		}
	}
	return r
}

func invert3x3(m [3][3]float64) ([3][3]float64, bool) {
	inv := [3][3]float64{{1, 0, 0}, {0, 1, 0}, {0, 0, 1}}
	for col := 0; col < 3; col++ {
		pivotRow := col
		maxVal := math.Abs(m[col][col])
		for r := col + 1; r < 3; r++ {
			if v := math.Abs(m[r][col]); v > maxVal {
				maxVal = v
				pivotRow = r
			}
		}
		if maxVal < 1e-12 {
			return [3][3]float64{}, false
		}
		if pivotRow != col {
			m[col], m[pivotRow] = m[pivotRow], m[col]
			inv[col], inv[pivotRow] = inv[pivotRow], inv[col]
		}
		piv := m[col][col]
		for j := 0; j < 3; j++ {
			m[col][j] /= piv
			inv[col][j] /= piv
		}
		for r := 0; r < 3; r++ {
			if r == col {
				continue
			}
			factor := m[r][col]
			if factor == 0 {
				continue
			}
			for j := 0; j < 3; j++ {
				m[r][j] -= factor * m[col][j]
				inv[r][j] -= factor * inv[col][j]
			}
		}
	}
	return inv, true
}

func convertEffects(effects []KiwiEffect) []any {
	out := make([]any, 0, len(effects))
	for _, ef := range effects {
		vis := true
		if ef.HasVisible {
			vis = ef.Visible
		}
		bm := ef.BlendMode
		if bm == "" {
			bm = "NORMAL"
		}
		item := map[string]any{
			"type":       ef.Type,
			"visible":    vis,
			"blendMode":  bm,
			"radius":     round6(ef.Radius),
			"saturation": round6(ef.Saturation),
		}
		if ef.Type == "DROP_SHADOW" || ef.Type == "INNER_SHADOW" {
			a := 0.0
			if vis && ef.Color != nil {
				a = ef.Color.A
				if a > 1 {
					a /= 255.0
				}
			}
			r, g, b := 0.0, 0.0, 0.0
			if ef.Color != nil {
				r, g, b = normalizeKiwiRGB(*ef.Color)
			}
			item["color"] = map[string]any{"r": round6(r), "g": round6(g), "b": round6(b), "a": round6(a)}
			ox, oy := 0.0, 0.0
			if ef.Offset != nil {
				ox, oy = ef.Offset.X, ef.Offset.Y
			}
			item["offset"] = map[string]any{"x": round6(ox), "y": round6(oy)}
			item["spread"] = round6(ef.Spread)
			item["showShadowBehindNode"] = ef.ShowShadowBehindNode
		} else if ef.BlurOpType != "" {
			item["blurOpType"] = ef.BlurOpType
		}
		out = append(out, item)
	}
	return out
}

func mapStackAlignToCSS(mode string) string {
	switch mode {
	case "MIN":
		return "flex-start"
	case "CENTER":
		return "center"
	case "MAX":
		return "flex-end"
	case "SPACE_EVENLY":
		return "space-between"
	default:
		return ""
	}
}

func alignTypeToLayoutAlign(align string) (int, bool) {
	switch align {
	case "flex-start":
		return 0, true
	case "center", "space-around":
		return 1, true
	case "flex-end":
		return 2, true
	case "space-between", "space-evenly":
		return 3, true
	default:
		return 0, false
	}
}

// computeAutoLayoutResize mirrors 1820.a58ca223.js nx(node, parent, isWidth):
// returns 0=FIXED, 1=HUG (RESIZE_TO_FIT on self), 2=FILL (child stretch), -1=none.
func computeAutoLayoutResize(n, parent *KiwiNode, isWidth bool) int {
	hasSelf := false
	hasParent := false
	selected := -1
	if n.StackMode != "" && n.StackMode != "NONE" {
		hasSelf = true
		sizing := n.StackCounterSizing
		if (isWidth && n.StackMode == "HORIZONTAL") || (!isWidth && n.StackMode == "VERTICAL") {
			sizing = n.StackPrimarySizing
		}
		if sizing != "" && sizing != "FIXED" {
			selected = 1
		}
	}
	if parent != nil && parent.Type != "CANVAS" && parent.StackMode != "" && parent.StackMode != "NONE" {
		hasParent = true
		sizing := n.StackChildCounterSizing
		if (isWidth && parent.StackMode == "HORIZONTAL") || (!isWidth && parent.StackMode == "VERTICAL") {
			sizing = n.StackChildPrimarySizing
		}
		if sizing != "" && sizing != "FIXED" {
			selected = 2
		}
	}
	if hasSelf || hasParent {
		if selected == -1 {
			return 0
		}
		return selected
	}
	return -1
}

func buildAutoLayoutDSL(n, parent *KiwiNode) map[string]any {
	al := map[string]any{
		"autoLayoutItemAbsolutePos": n.AutoLayoutAbsolutePos,
		"minHeight":                 0.0,
		"minWidth":                  0.0,
		"autoLayoutWidthResize":     computeAutoLayoutResize(n, parent, true),
		"autoLayoutHeightResize":    computeAutoLayoutResize(n, parent, false),
	}
	if n.MinSize != nil {
		al["minWidth"] = round6(n.MinSize.X)
		al["minHeight"] = round6(n.MinSize.Y)
	}
	if n.MaxSize != nil {
		if n.MaxSize.X > 0 {
			al["maxWidth"] = round6(n.MaxSize.X)
		}
		if n.MaxSize.Y > 0 {
			al["maxHeight"] = round6(n.MaxSize.Y)
		}
	}
	if n.StackChildCounterSizing != "" {
		al["stackChildCounterSizing"] = n.StackChildCounterSizing
	}
	if n.StackChildPrimarySizing != "" {
		al["stackChildPrimarySizing"] = n.StackChildPrimarySizing
	}
	if n.StackMode != "" {
		al["stackMode"] = n.StackMode
	}
	if n.StackMode != "" && n.StackMode != "NONE" {
		spacing := n.StackSpacing
		dir := 1 // HORIZONTAL
		if n.StackWrap == "WRAP" {
			dir = 3
			if n.StackCounterAlign == "SPACE_BETWEEN" {
				spacing = 0
			}
		} else if n.StackMode == "VERTICAL" {
			dir = 2
			if n.StackPrimaryAlignItems == "SPACE_EVENLY" {
				spacing = 0
			}
		} else if n.StackPrimaryAlignItems == "SPACE_EVENLY" {
			spacing = 0
		}
		al["autoLayoutDirection"] = dir
		al["autoLayoutItemSpacing"] = round6(spacing)
		al["autoLayoutCounterItemSpacing"] = round6(n.StackCounterSpacing)
		al["autoLayoutItemReverseDraw"] = n.AutoLayoutReverseDraw
		al["autoLayoutIncludeBorders"] = n.HasAutoLayoutBorder && n.AutoLayoutIncludeBorder

		primaryAlign := mapStackAlignToCSS(n.StackPrimaryAlignItems)
		counterAlign := mapStackAlignToCSS(n.StackCounterAlignItems)
		if primaryAlign != "" {
			al["autoLayoutPrimaryAlign"] = primaryAlign
		}
		if counterAlign != "" {
			al["autoLayoutCounterAlign"] = counterAlign
		}
		isVertOrWrap := dir == 2 || dir == 3
		horiSrc, vertSrc := primaryAlign, counterAlign
		if isVertOrWrap {
			horiSrc, vertSrc = counterAlign, primaryAlign
		}
		if v, ok := alignTypeToLayoutAlign(horiSrc); ok {
			al["autoLayoutItemHoriAlign"] = v
		}
		if v, ok := alignTypeToLayoutAlign(vertSrc); ok {
			al["autoLayoutItemVertAlign"] = v
		}
		if primaryAlign == "space-between" {
			al["autoLayoutAlignType"] = "space-between"
		} else {
			al["autoLayoutAlignType"] = "center"
		}

		pt := n.StackPaddingTop
		pb := n.StackPaddingBottom
		pl := n.StackPaddingLeft
		pr := n.StackPaddingRight
		if pt == 0 && pb == 0 && n.StackVerticalPadding > 0 {
			pt, pb = n.StackVerticalPadding, n.StackVerticalPadding
		}
		if pl == 0 && pr == 0 && n.StackHorizontalPadding > 0 {
			pl, pr = n.StackHorizontalPadding, n.StackHorizontalPadding
		}
		if pt == 0 && pb == 0 && pl == 0 && pr == 0 && n.StackPadding > 0 {
			pt, pb, pl, pr = n.StackPadding, n.StackPadding, n.StackPadding, n.StackPadding
		}
		al["autoLayoutPaddingTop"] = round6(pt)
		al["autoLayoutPaddingBottom"] = round6(pb)
		al["autoLayoutPaddingLeft"] = round6(pl)
		al["autoLayoutPaddingRight"] = round6(pr)
		if n.StackPrimarySizing != "" {
			al["stackPrimarySizing"] = n.StackPrimarySizing
		}
		if n.StackCounterSizing != "" {
			al["stackCounterSizing"] = n.StackCounterSizing
		}
		if n.StackWrap != "" && n.StackWrap != "NO_WRAP" {
			al["stackWrap"] = n.StackWrap
		}
	}
	return al
}

func attachTextDSL(out map[string]any, n *KiwiNode) {
	if n.TextData != nil {
		out["nodeText"] = n.TextData.Characters
	}
	fontFamily := ""
	fontStyle := ""
	if n.FontName != nil {
		fontFamily = n.FontName.Family
		fontStyle = n.FontName.Style
	}
	fontSize := n.FontSize
	if fontSize <= 0 {
		fontSize = 14
	}
	out["fontFamily"] = fontFamily
	out["fontStyle"] = fontStyle
	out["fontSize"] = round6(fontSize)
	out["fontWeight"] = resolveKiwiFontWeight(n)
	if n.TextData != nil {
		for _, fm := range n.TextData.FontMetaData {
			if fm.Key.Family == fontFamily && fm.Key.Style == fontStyle && fm.FontDigest != "" {
				out["fontHash"] = fm.FontDigest
				break
			}
		}
	}
	if n.LineHeight != nil && n.LineHeight.Units != "" && n.LineHeight.Units != "RAW" {
		val := n.LineHeight.Value
		if n.LineHeight.Units == "PERCENT" {
			val *= 100
		}
		out["lineHeightUnit"] = n.LineHeight.Units
		out["lineHeightNumber"] = round6(val)
	}
	if n.LetterSpacing != nil && n.LetterSpacing.Units != "" && n.LetterSpacing.Units != "RAW" {
		val := n.LetterSpacing.Value
		if n.LetterSpacing.Units == "PERCENT" {
			val *= 100
		}
		out["letterSpacingUnit"] = n.LetterSpacing.Units
		out["letterSpacingNumber"] = round6(val)
	}
	alignH := strings.ToLower(n.TextAlignHorizontal)
	if alignH == "" {
		alignH = "left"
	}
	alignV := strings.ToLower(n.TextAlignVertical)
	if alignV == "" {
		alignV = "top"
	}
	out["textAlignHorizontal"] = alignH
	out["textAlignVertical"] = alignV
	if n.TextAutoResize != "" {
		out["textAutoResize"] = n.TextAutoResize
	} else {
		out["textAutoResize"] = "NONE"
	}
	textCase := strings.ToLower(n.TextCase)
	if textCase == "" || textCase == "original" {
		textCase = "origin"
	}
	out["textCase"] = textCase
	textDec := strings.ToLower(n.TextDecoration)
	if textDec == "" {
		textDec = "none"
	}
	out["textDecoration"] = textDec
	trunc := n.TextTruncation
	if trunc == "" {
		trunc = "DISABLED"
	}
	out["textTruncation"] = trunc
	out["maxLines"] = n.MaxLines
	if n.ParagraphIndent != 0 {
		out["paragraphIndent"] = round6(n.ParagraphIndent)
	}
	if n.ParagraphSpacing > 0 {
		out["paragraphSpacing"] = round6(n.ParagraphSpacing)
	}
	if runs := extractKiwiTextRuns(n, fontFamily, fontStyle, fontSize); len(runs) > 1 {
		out["textRuns"] = runs
	}
	out["inheritTextStyleID"] = n.InheritTextStyle.String()
}

func extractKiwiTextRuns(n *KiwiNode, baseFamily, baseStyle string, baseSize float64) []map[string]any {
	if n == nil || n.TextData == nil || len(n.TextData.CharacterStyleIDs) == 0 || len(n.TextData.StyleOverrideTable) == 0 {
		return nil
	}
	runes := []rune(n.TextData.Characters)
	if len(runes) == 0 {
		return nil
	}
	overrides := make(map[int32]KiwiTextStyleOverride, len(n.TextData.StyleOverrideTable))
	for _, ov := range n.TextData.StyleOverrideTable {
		overrides[ov.StyleID] = ov
	}
	baseWeight := resolveKiwiFontWeight(n)
	styleAt := func(i int) int32 {
		if i < len(n.TextData.CharacterStyleIDs) {
			return n.TextData.CharacterStyleIDs[i]
		}
		return 0
	}
	var runs []map[string]any
	for start := 0; start < len(runes); {
		sid := styleAt(start)
		end := start + 1
		for end < len(runes) && styleAt(end) == sid {
			end++
		}
		fam, sty, sz, weight := baseFamily, baseStyle, baseSize, baseWeight
		textCase, textDec := strings.ToLower(n.TextCase), strings.ToLower(n.TextDecoration)
		paints := n.FillPaints
		if ov, ok := overrides[sid]; ok {
			if ov.FontName != nil {
				if ov.FontName.Family != "" {
					fam = ov.FontName.Family
				}
				if ov.FontName.Style != "" {
					sty = ov.FontName.Style
					if w := parseFontWeightFromStyle(sty); w > 0 {
						weight = w
					}
				}
			}
			if ov.FontSize > 0 {
				sz = ov.FontSize
			}
			if len(ov.FillPaints) > 0 {
				paints = ov.FillPaints
			}
			if ov.TextCase != "" {
				textCase = strings.ToLower(ov.TextCase)
			}
			if ov.TextDecoration != "" {
				textDec = strings.ToLower(ov.TextDecoration)
			}
		}
		run := map[string]any{
			"text":       string(runes[start:end]),
			"fontFamily": fam,
			"fontStyle":  sty,
			"fontSize":   round6(sz),
			"fontWeight": weight,
		}
		if len(paints) > 0 {
			run["fillPaints"] = convertPaints(paints, 0, 0)
		}
		if textCase != "" && textCase != "original" && textCase != "origin" {
			run["textCase"] = textCase
		}
		if textDec != "" && textDec != "none" {
			run["textDecoration"] = textDec
		}
		runs = append(runs, run)
		start = end
	}
	return runs
}

func resolveKiwiFontWeight(n *KiwiNode) int {
	if n.TextData != nil && n.FontName != nil {
		faces := n.TextData.FontMetaData
		for _, fm := range faces {
			if fm.Key.Family == n.FontName.Family && fm.Key.Style == n.FontName.Style && fm.FontWeight > 0 {
				return int(fm.FontWeight)
			}
		}
		// A paragraph can list several faces. A missing weight for its named
		// face must be inferred from that style, not borrowed from another face.
		if n.FontName.Family == "" && n.FontName.Style == "" && len(faces) > 0 && faces[0].FontWeight > 0 {
			return int(faces[0].FontWeight)
		}
	}
	if n.FontName == nil {
		return 400
	}
	return parseFontWeightFromStyle(n.FontName.Style)
}

func parseFontWeightFromStyle(raw string) int {
	style := strings.ToLower(raw)
	switch {
	case strings.Contains(style, "black") || strings.Contains(style, "heavy"):
		return 900
	case strings.Contains(style, "extrabold") || strings.Contains(style, "ultrabold"):
		return 800
	case strings.Contains(style, "semibold") || strings.Contains(style, "demibold"):
		return 600
	case strings.Contains(style, "bold"):
		return 700
	case strings.Contains(style, "medium"):
		return 500
	case strings.Contains(style, "extralight") || strings.Contains(style, "ultralight"):
		return 200
	case strings.Contains(style, "light"):
		return 300
	case strings.Contains(style, "thin") || strings.Contains(style, "hairline"):
		return 100
	default:
		return 400
	}
}

func round6(v float64) float64 {
	if math.IsNaN(v) || math.IsInf(v, 0) {
		return 0
	}
	r := math.Round(v*1e6) / 1e6
	if r == 0 {
		return 0
	}
	return r
}

// --- Zero-Browser Official Server-Side D2C (POST /api/pix/d2c/dsl2code) ---

type ZeroBrowserD2COptions struct {
	Language  string // "react" (default), "vue", "html"
	NoCache   bool
	Offline   bool
	PixOrigin string
	ModOrigin string
}

// CallDSL2CodeZeroBrowser submits a generated DSL JSON payload directly to Modao's
// official /api/pix/d2c/dsl2code endpoint using the OAuth2 Bearer token (~150-350ms,
// ZERO Chrome!) and validates the response via BindD2CResponse.
func CallDSL2CodeZeroBrowser(
	ctx context.Context,
	config Config,
	auth *session.Document,
	shareURL string,
	boardID string,
	dslRes *KiwiToDSLResult,
	opts ZeroBrowserD2COptions,
) (D2CCapture, error) {
	if dslRes == nil || len(dslRes.DSLBytes) == 0 {
		return D2CCapture{}, fmt.Errorf("DSL 为空，无法调用 dsl2code")
	}
	lang := strings.TrimSpace(strings.ToLower(opts.Language))
	if lang == "" {
		lang = "react"
	}
	oauth := DefaultPixsoOAuthClient()
	if opts.ModOrigin != "" {
		oauth.ModaoOrigin = opts.ModOrigin
	}
	if opts.PixOrigin != "" {
		oauth.PixOrigin = opts.PixOrigin
	}
	pixOrigin := strings.TrimRight(oauth.PixOrigin, "/")

	callOnce := func(forceRefresh bool) ([]byte, int, error) {
		tok, err := oauth.AcquireBearerToken(ctx, config, auth, shareURL, forceRefresh)
		if err != nil {
			return nil, 0, err
		}
		var buf bytes.Buffer
		mw := multipart.NewWriter(&buf)
		fw, err := mw.CreateFormFile("file", "blob")
		if err != nil {
			return nil, 0, err
		}
		if _, err := fw.Write(dslRes.DSLBytes); err != nil {
			return nil, 0, err
		}
		_ = mw.WriteField("language", lang)
		_ = mw.WriteField("type", "json")
		metaData, _ := json.Marshal(map[string]any{
			"mode":       lang,
			"d2c_source": "dev",
			"d2c_action": "generate",
		})
		_ = mw.WriteField("data", string(metaData))
		_ = mw.WriteField("is_detach_instance", "false")
		if err := mw.Close(); err != nil {
			return nil, 0, err
		}
		return doModaoAuthedRequest(
			ctx,
			sharedModaoHTTPClient(30*time.Second),
			auth,
			config.Browser.Origins,
			http.MethodPost,
			pixOrigin+"/api/pix/d2c/dsl2code",
			buf.Bytes(),
			map[string]string{
				"Authorization": "Bearer " + tok,
				"Origin":        pixOrigin,
				"Content-Type":  mw.FormDataContentType(),
			},
			16<<20,
		)
	}

	respBody, status, err := callOnce(false)
	if err == nil && (status == http.StatusUnauthorized || status == http.StatusForbidden) {
		// Cached Bearer token may have expired server-side; refresh once and retry.
		respBody, status, err = callOnce(true)
	}
	if err != nil {
		return D2CCapture{}, fmt.Errorf("零浏览器调用 dsl2code 失败：%w", err)
	}
	epoch := fmt.Sprintf("zb-%d", time.Now().UnixNano())
	reqID := "zb-" + randomHex(6)
	binding := Binding{
		TargetID:     kiwiDSLTargetID,
		RequestID:    reqID,
		BoardID:      boardID,
		CaptureEpoch: epoch,
	}
	evidence := D2CResponseEvidence{
		Binding:        binding,
		HTTPStatus:     status,
		Body:           respBody,
		URL:            pixOrigin + "/api/pix/d2c/dsl2code",
		InferredWidth:  dslRes.Width,
		InferredHeight: dslRes.Height,
		RawDSL:         dslRes.DSLBytes,
	}
	pkg, err := BindD2CResponse(evidence, binding)
	if err != nil {
		// For vue/html modes where extensions are .vue/.html instead of .jsx/.tsx, try fallback extraction.
		if lang != "react" {
			if altPkg, altErr := bindNonReactDSL2Code(respBody, status, binding); altErr == nil {
				pkg = altPkg
				err = nil
			}
		}
		if err != nil {
			return D2CCapture{}, err
		}
	}
	return D2CCapture{
		spec:           dslRes.spec,
		Package:        pkg,
		InferredWidth:  dslRes.Width,
		InferredHeight: dslRes.Height,
		RawDSL:         dslRes.DSLBytes,
	}, nil
}

func bindNonReactDSL2Code(body []byte, status int, expected Binding) (D2CPackage, error) {
	if status != http.StatusOK {
		return D2CPackage{}, fmt.Errorf("HTTP %d", status)
	}
	var root map[string]any
	if err := json.Unmarshal(body, &root); err != nil {
		return D2CPackage{}, err
	}
	data, ok := objectValue(root["data"])
	if !ok {
		return D2CPackage{}, fmt.Errorf("缺少 data")
	}
	codeObj, ok := objectValue(data["code"])
	if !ok {
		return D2CPackage{}, fmt.Errorf("缺少 data.code")
	}
	pages := objectSlice(codeObj["pages"])
	extras := objectSlice(codeObj["extraPages"])
	var mainCode, cssCode string
	if len(pages) > 0 {
		mainCode, _ = stringValue(pages[0]["code"])
	}
	for _, p := range append(pages, extras...) {
		pName := strings.ToLower(fieldString(p, "path", "fileName", "file_name", "name"))
		if strings.HasSuffix(pName, ".css") {
			if c, _ := stringValue(p["code"]); len(c) > len(cssCode) {
				cssCode = c
			}
		}
	}
	if strings.TrimSpace(mainCode) == "" {
		return D2CPackage{}, fmt.Errorf("未返回代码")
	}
	if strings.TrimSpace(cssCode) == "" {
		cssCode = "/* inline/scoped styles in main template */\n"
	}
	taskID, _ := stringValue(data["taskId"])
	return D2CPackage{
		JSX: mainCode, CSS: cssCode, Source: "dsl2code-response", TaskID: taskID, Binding: expected,
		JSXBytes: len(mainCode), CSSBytes: len(cssCode),
		JSXHash: SHA256Bytes([]byte(mainCode)), CSSHash: SHA256Bytes([]byte(cssCode)),
		CombinedHash: SHA256Bytes([]byte(mainCode), []byte(cssCode)),
	}, nil
}

// CaptureD2CZeroBrowser runs the complete zero-browser D2C flow for a board:
// FetchDocumentZeroBrowser -> KiwiToDSL -> CallDSL2CodeZeroBrowser.
func CaptureD2CZeroBrowser(
	ctx context.Context,
	config Config,
	auth *session.Document,
	shareURL string,
	boardID string,
	opts ZeroBrowserD2COptions,
) (D2CCapture, *KiwiToDSLResult, *ZeroBrowserDocResult, error) {
	docRes, err := FetchDocumentZeroBrowser(ctx, config, auth, shareURL, ZeroBrowserDocOptions{
		NoCache:   opts.NoCache,
		Offline:   opts.Offline,
		PixOrigin: opts.PixOrigin,
		ModOrigin: opts.ModOrigin,
	})
	if err != nil {
		return D2CCapture{}, nil, nil, err
	}
	dslRes, err := KiwiToDSL(docRes.Doc, boardID)
	if err != nil {
		return D2CCapture{}, nil, docRes, err
	}
	capRes, err := CallDSL2CodeZeroBrowser(ctx, config, auth, shareURL, boardID, dslRes, opts)
	if err != nil {
		return D2CCapture{}, dslRes, docRes, err
	}
	return capRes, dslRes, docRes, nil
}

// --- Pure Go Zero-Browser Lossless Vector SVG Exporter (<1ms per icon/vector!) ---

type ExportedSVGAsset struct {
	NodeID   string  `json:"nodeId"`
	Name     string  `json:"name"`
	Type     string  `json:"type"`
	Width    float64 `json:"width"`
	Height   float64 `json:"height"`
	Path     string  `json:"path"`
	Bytes    int     `json:"bytes"`
	SHA256   string  `json:"sha256"`
}

// ExportNodeSVG renders any vector node (or subtree containing vector shapes) from KiwiDoc
// into a standalone lossless SVG document without Chrome or export presets.
func ExportNodeSVG(doc *KiwiDoc, nodeID string) ([]byte, float64, float64, error) {
	if doc == nil {
		return nil, 0, 0, fmt.Errorf("Kiwi 文档为空")
	}
	root := doc.ByID[strings.TrimSpace(nodeID)]
	if root == nil {
		return nil, 0, 0, fmt.Errorf("找不到节点 %s", nodeID)
	}
	w, h := 0.0, 0.0
	if root.Size != nil {
		w, h = root.Size.X, root.Size.Y
	}
	viewOrigin := "0 0"
	if flatStroke(root) && hasVisibleStroke(root) && isFinitePositive(strokeWidth(root)) {
		w, h = strokePaintSize(root)
		if extendedCap(root) {
			w, h = root.Size.X+strokeWidth(root), root.Size.Y+strokeWidth(root)
		}
		viewOrigin = fmt.Sprintf("%.2f %.2f", (root.Size.X-w)/2, (root.Size.Y-h)/2)
	}
	if w <= 0 {
		w = 24
	}
	if h <= 0 {
		h = 24
	}
	var defs []string
	var body []string
	gradCounter := 0

	var paintAttr func(paints []KiwiPaint, nw, nh float64) (string, float64)
	paintAttr = func(paints []KiwiPaint, nw, nh float64) (string, float64) {
		for _, p := range paints {
			if p.HasVisible && !p.Visible {
				continue
			}
			op := 1.0
			if p.HasOpacity {
				op = p.Opacity
			}
			if p.Type == "SOLID" || p.Type == "" {
				if p.Color != nil {
					rr, gg, bb := normalizeKiwiRGB(*p.Color)
					r, g, b := int(rr), int(gg), int(bb)
					a := op
					if p.Color.A > 0 && p.Color.A <= 1 {
						a *= p.Color.A
					} else if p.Color.A > 1 {
						a *= p.Color.A / 255.0
					}
					return fmt.Sprintf("#%02X%02X%02X", clamp255(r), clamp255(g), clamp255(b)), clamp01(a)
				}
			} else if p.Type == "GRADIENT_LINEAR" && len(p.Stops) >= 2 {
				gradCounter++
				gid := fmt.Sprintf("g%d", gradCounter)
				x1, y1, x2, y2 := 0.0, 0.0, nw, nh
				if p.Transform != nil {
					_, sp, ep := computeGradientPoints(p.Type, nw, nh, *p.Transform)
					x1, y1, x2, y2 = sp.X, sp.Y, ep.X, ep.Y
				}
				var sb strings.Builder
				fmt.Fprintf(&sb, `<linearGradient id="%s" gradientUnits="userSpaceOnUse" x1="%.2f" y1="%.2f" x2="%.2f" y2="%.2f">`, gid, x1, y1, x2, y2)
				for _, st := range p.Stops {
					sr, sg, sbVal := normalizeKiwiRGB(st.Color)
					sa := st.Color.A
					if sa > 1 {
						sa = (sa / 255.0) * op
					} else {
						sa *= op
					}
					fmt.Fprintf(&sb, `<stop offset="%.4f" stop-color="#%02X%02X%02X" stop-opacity="%.4f"/>`,
						clamp01(st.Position), clamp255(int(sr)), clamp255(int(sg)), clamp255(int(sbVal)), clamp01(sa))
				}
				sb.WriteString(`</linearGradient>`)
				defs = append(defs, sb.String())
				return "url(#" + gid + ")", 1.0
			}
		}
		return "none", 1.0
	}

	var renderNode func(n *KiwiNode, isRoot bool)
	renderNode = func(n *KiwiNode, isRoot bool) {
		if n == nil || (!isRoot && !n.IsVisible()) || n.InternalOnly {
			return
		}
		nw, nh := 0.0, 0.0
		if n.Size != nil {
			nw, nh = n.Size.X, n.Size.Y
		}
		tx, ty := 0.0, 0.0
		if !isRoot && n.Transform != nil {
			tx, ty = n.Transform.M02, n.Transform.M12
		}
		gOpen := ""
		if tx != 0 || ty != 0 || (n.HasOpacity && n.Opacity < 0.999) {
			var attrs []string
			if tx != 0 || ty != 0 {
				attrs = append(attrs, fmt.Sprintf(`transform="translate(%.2f %.2f)"`, tx, ty))
			}
			if n.HasOpacity && n.Opacity < 0.999 {
				attrs = append(attrs, fmt.Sprintf(`opacity="%.4f"`, clamp01(n.Opacity)))
			}
			gOpen = "<g " + strings.Join(attrs, " ") + ">"
			body = append(body, gOpen)
		}

		fill, fillOp := paintAttr(n.FillPaints, nw, nh)
		stroke, strokeOp := paintAttr(n.StrokePaints, nw, nh)
		strokeAttrs := ""
		weight := n.StrokeWeight
		if flatStroke(n) {
			weight = strokeWidth(n)
		}
		if stroke != "none" && isFinitePositive(weight) {
			strokeAttrs = fmt.Sprintf(` stroke="%s" stroke-width="%.2f"`, stroke, weight)
			if extendedCap(n) {
				strokeAttrs += fmt.Sprintf(` stroke-linecap="%s"`, strings.ToLower(n.StrokeCap))
			}
			if strokeOp < 0.999 {
				strokeAttrs += fmt.Sprintf(` stroke-opacity="%.4f"`, strokeOp)
			}
		}
		fillAttrs := fmt.Sprintf(` fill="%s"`, fill)
		if fill != "none" && fillOp < 0.999 {
			fillAttrs += fmt.Sprintf(` fill-opacity="%.4f"`, fillOp)
		}

		emittedGeom := false
		for _, fg := range n.FillGeometry {
			idx := int(fg.BlobIndex)
			if idx < 0 || idx >= len(doc.Blobs) {
				continue
			}
			d := DecodePathBlob(doc.Blobs[idx])
			if d == "" {
				continue
			}
			rule := ""
			if strings.EqualFold(fg.WindingRule, "ODD") {
				rule = ` fill-rule="evenodd"`
			}
			body = append(body, fmt.Sprintf(`  <path d="%s"%s%s%s/>`, d, fillAttrs, rule, strokeAttrs))
			emittedGeom = true
		}
		if !emittedGeom && len(n.StrokeGeometry) > 0 {
			for _, sg := range n.StrokeGeometry {
				idx := int(sg.BlobIndex)
				if idx < 0 || idx >= len(doc.Blobs) {
					continue
				}
				d := DecodePathBlob(doc.Blobs[idx])
				if d == "" {
					continue
				}
				// 零面积路径是描边中心线，按填充输出会得到一张透明图。
				if flatStroke(n) && strokeAttrs != "" {
					body = append(body, fmt.Sprintf(`  <path d="%s" fill="none"%s/>`, d, strokeAttrs))
					emittedGeom = true
					continue
				}
				sFill := stroke
				if sFill == "none" {
					sFill = fill
				}
				body = append(body, fmt.Sprintf(`  <path d="%s" fill="%s"/>`, d, sFill))
				emittedGeom = true
			}
		}
		if !emittedGeom && (fill != "none" || stroke != "none") {
			switch n.Type {
			case "RECTANGLE", "ROUNDED_RECTANGLE", "FRAME":
				rx := n.CornerRadius
				if rx == 0 {
					rx = n.CornerTopLeft
				}
				rxAttr := ""
				if rx > 0 {
					rxAttr = fmt.Sprintf(` rx="%.2f"`, rx)
				}
				body = append(body, fmt.Sprintf(`  <rect width="%.2f" height="%.2f"%s%s%s/>`, nw, nh, rxAttr, fillAttrs, strokeAttrs))
			case "ELLIPSE":
				body = append(body, fmt.Sprintf(`  <ellipse cx="%.2f" cy="%.2f" rx="%.2f" ry="%.2f"%s%s/>`, nw/2, nh/2, nw/2, nh/2, fillAttrs, strokeAttrs))
			case "LINE":
				body = append(body, fmt.Sprintf(`  <line x1="0" y1="0" x2="%.2f" y2="%.2f"%s/>`, nw, nh, strokeAttrs))
			}
		}

		// Render children (in reverse z-order so bottom layers draw first in SVG).
		kids := doc.Children[n.ID()]
		for i := len(kids) - 1; i >= 0; i-- {
			renderNode(kids[i], false)
		}
		if gOpen != "" {
			body = append(body, "</g>")
		}
	}

	renderNode(root, true)
	if len(body) == 0 {
		return nil, w, h, fmt.Errorf("节点 %s (%s) 没有可导出的矢量几何路径", nodeID, root.Type)
	}
	var svg strings.Builder
	fmt.Fprintf(&svg, `<svg xmlns="http://www.w3.org/2000/svg" width="%.2f" height="%.2f" viewBox="%s %.2f %.2f">`+"\n", w, h, viewOrigin, w, h)
	if len(defs) > 0 {
		svg.WriteString("<defs>\n")
		for _, d := range defs {
			svg.WriteString("  " + d + "\n")
		}
		svg.WriteString("</defs>\n")
	}
	for _, line := range body {
		svg.WriteString(line + "\n")
	}
	svg.WriteString("</svg>\n")
	return []byte(svg.String()), w, h, nil
}

// ExportBoardVectorSVGs finds all vector/shape nodes inside boardID and exports each as
// a lossless standalone .svg file in outDir (zero browser, <10ms).
func ExportBoardVectorSVGs(doc *KiwiDoc, boardID, outDir string) ([]ExportedSVGAsset, error) {
	if doc == nil {
		return nil, fmt.Errorf("Kiwi 文档为空")
	}
	if err := os.MkdirAll(outDir, 0o755); err != nil {
		return nil, err
	}
	var targets []*KiwiNode
	var walk func(id string)
	walk = func(id string) {
		n := doc.ByID[id]
		if n == nil || !n.IsVisible() || n.InternalOnly {
			return
		}
		if len(n.FillGeometry) > 0 || len(n.StrokeGeometry) > 0 ||
			n.Type == "VECTOR" || n.Type == "BOOLEAN_OPERATION" || n.Type == "STAR" || n.Type == "REGULAR_POLYGON" {
			targets = append(targets, n)
		}
		for _, kid := range doc.Children[id] {
			walk(kid.ID())
		}
	}
	walk(strings.TrimSpace(boardID))
	sort.SliceStable(targets, func(i, j int) bool { return targets[i].ID() < targets[j].ID() })

	assets := make([]ExportedSVGAsset, 0, len(targets))
	for _, n := range targets {
		svgBytes, w, h, err := ExportNodeSVG(doc, n.ID())
		if err != nil {
			continue
		}
		base := SafeName(n.Name)
		if base == "" {
			base = "vector"
		}
		fileName := fmt.Sprintf("%s--%s.svg", base, SafeName(n.ID()))
		dst := filepath.Join(outDir, fileName)
		if err := SaveSVG(dst, svgBytes); err != nil {
			return assets, err
		}
		assets = append(assets, ExportedSVGAsset{
			NodeID: n.ID(),
			Name:   n.Name,
			Type:   n.Type,
			Width:  round6(w),
			Height: round6(h),
			Path:   dst,
			Bytes:  len(svgBytes),
			SHA256: SHA256Bytes(svgBytes),
		})
	}
	return assets, nil
}

func SaveSVG(path string, data []byte) error {
	info, err := os.Lstat(path)
	if err == nil && info.Mode().IsRegular() && info.Size() == int64(len(data)) {
		if current, err := os.ReadFile(path); err == nil && bytes.Equal(current, data) {
			return nil
		}
	}
	return securefs.WriteFileAtomic(path, data, 0o644)
}

func clamp255(v int) int {
	if v < 0 {
		return 0
	}
	if v > 255 {
		return 255
	}
	return v
}

func clamp01(v float64) float64 {
	if v < 0 {
		return 0
	}
	if v > 1 {
		return 1
	}
	return v
}
