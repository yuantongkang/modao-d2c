package modao

import (
	"fmt"
)

const maxKiwiNodeDepth = 128

func readKiwiArrayLen(bb *KiwiByteBuffer, field string) (int, error) {
	n, err := bb.ReadVarUint()
	if err != nil {
		return 0, err
	}
	if uint64(n) > uint64(bb.Remaining()) {
		return 0, fmt.Errorf("Kiwi 数组 %s 长度 %d 超出剩余字节 %d", field, n, bb.Remaining())
	}
	return int(n), nil
}

func (s *KiwiSchema) decodeNode(bb *KiwiByteBuffer) (*KiwiNode, error) {
	return s.decodeNodeDepth(bb, 0)
}

func (s *KiwiSchema) decodeNodeDepth(bb *KiwiByteBuffer, depth int) (*KiwiNode, error) {
	if depth > maxKiwiNodeDepth {
		return nil, fmt.Errorf("PixsoNode 嵌套深度超过上限 %d", maxKiwiNodeDepth)
	}
	def := s.tPixsoNode
	node := &KiwiNode{Visible: true, Opacity: 1}
	for {
		id, err := bb.ReadVarUint()
		if err != nil {
			return nil, err
		}
		if id == 0 {
			return node, nil
		}
		f := def.fieldByVal(id)
		if f == nil {
			return nil, fmt.Errorf("PixsoNode 未知字段 %d", id)
		}
		switch f.Name {
		case "guid":
			node.GUID, err = s.decodeGUID(bb)
		case "guidPath":
			node.GUIDPath, err = s.decodeGUIDPath(bb)
		case "parentIndex":
			node.ParentGUID, node.ParentPosition, err = s.decodeParentIndex(bb)
			node.HasParent = true
		case "phase":
			node.Phase, err = s.readEnumDef(bb, f.TypeDef)
		case "transform":
			m, e := s.decodeMatrix(bb)
			node.Transform, err = &m, e
		case "type":
			node.Type, err = s.readEnumDef(bb, f.TypeDef)
		case "name":
			node.Name, err = bb.ReadString()
		case "aliasName":
			node.AliasName, err = bb.ReadString()
		case "visible":
			v, e := bb.ReadBool()
			node.Visible, node.HasVisible, err = v, true, e
		case "locked":
			node.Locked, err = bb.ReadBool()
		case "count":
			node.Count, err = bb.ReadVarInt()
		case "size":
			v, e := s.decodeVec2(bb)
			node.Size, err = &v, e
		case "booleanOperation":
			node.BooleanOperation, err = s.readEnum(bb, f.Type)
		case "arcData":
			arc, e := s.decodeArcData(bb)
			node.ArcData, err = &arc, e
		case "blendMode":
			node.BlendMode, err = s.readEnum(bb, f.Type)
		case "cornerRadius":
			fv, e := bb.ReadVarFloat()
			node.CornerRadius, node.HasCornerRadius, err = float64(fv), true, e
		case "cornerSmoothing":
			fv, e := bb.ReadVarFloat()
			node.CornerSmoothing, err = float64(fv), e
		case "rectangleTopLeftCornerRadius":
			fv, e := bb.ReadVarFloat()
			node.CornerTopLeft, node.HasCornerTopLeft, err = float64(fv), true, e
		case "rectangleTopRightCornerRadius":
			fv, e := bb.ReadVarFloat()
			node.CornerTopRight, node.HasCornerTopRight, err = float64(fv), true, e
		case "rectangleBottomLeftCornerRadius":
			fv, e := bb.ReadVarFloat()
			node.CornerBottomLeft, node.HasCornerBottomLeft, err = float64(fv), true, e
		case "rectangleBottomRightCornerRadius":
			fv, e := bb.ReadVarFloat()
			node.CornerBottomRight, node.HasCornerBottomRight, err = float64(fv), true, e
		case "rectangleCornerRadiiIndependent":
			node.CornerIndependent, err = bb.ReadBool()
		case "rectangleCornerToolIndependent":
			node.CornerToolIndependent, err = bb.ReadBool()
		case "opacity":
			fv, e := bb.ReadVarFloat()
			node.Opacity, node.HasOpacity, err = float64(fv), true, e
		case "effects":
			n, e := readKiwiArrayLen(bb, "effects")
			if e != nil {
				return nil, e
			}
			node.Effects = make([]KiwiEffect, 0, n)
			for i := 0; i < n; i++ {
				ef, e2 := s.decodeEffect(bb)
				if e2 != nil {
					return nil, e2
				}
				node.Effects = append(node.Effects, ef)
			}
		case "vectorData":
			for err == nil {
				fieldID, readErr := bb.ReadVarUint()
				if readErr != nil {
					return nil, readErr
				}
				if fieldID == 0 {
					break
				}
				field := f.TypeDef.fieldByVal(fieldID)
				if field == nil {
					return nil, fmt.Errorf("VectorData 未知字段 %d", fieldID)
				}
				switch field.Name {
				case "vectorNetworkBlob":
					index, e := bb.ReadVarInt()
					node.VectorNetwork, err = &index, e
				case "normalizedSize":
					size, e := s.decodeVec2(bb)
					node.VectorSize, err = &size, e
				default:
					err = s.skipField(bb, field)
				}
			}
		case "fillGeometry":
			n, e := readKiwiArrayLen(bb, "fillGeometry")
			if e != nil {
				return nil, e
			}
			node.FillGeometry = make([]KiwiPathRef, 0, n)
			for i := 0; i < n; i++ {
				pr, e2 := s.decodePathRef(bb)
				if e2 != nil {
					return nil, e2
				}
				node.FillGeometry = append(node.FillGeometry, pr)
			}
		case "strokeGeometry":
			n, e := readKiwiArrayLen(bb, "strokeGeometry")
			if e != nil {
				return nil, e
			}
			node.StrokeGeometry = make([]KiwiPathRef, 0, n)
			for i := 0; i < n; i++ {
				pr, e2 := s.decodePathRef(bb)
				if e2 != nil {
					return nil, e2
				}
				node.StrokeGeometry = append(node.StrokeGeometry, pr)
			}
		case "fillPaints":
			n, e := readKiwiArrayLen(bb, "fillPaints")
			if e != nil {
				return nil, e
			}
			node.FillPaints = make([]KiwiPaint, 0, n)
			for i := 0; i < n; i++ {
				p, e2 := s.decodePaint(bb)
				if e2 != nil {
					return nil, e2
				}
				node.FillPaints = append(node.FillPaints, p)
			}
		case "strokePaints":
			n, e := readKiwiArrayLen(bb, "strokePaints")
			if e != nil {
				return nil, e
			}
			node.StrokePaints = make([]KiwiPaint, 0, n)
			for i := 0; i < n; i++ {
				p, e2 := s.decodePaint(bb)
				if e2 != nil {
					return nil, e2
				}
				node.StrokePaints = append(node.StrokePaints, p)
			}
		case "backgroundPaints":
			n, e := readKiwiArrayLen(bb, "backgroundPaints")
			if e != nil {
				return nil, e
			}
			node.BackgroundPaints = make([]KiwiPaint, 0, n)
			for i := 0; i < n; i++ {
				p, e2 := s.decodePaint(bb)
				if e2 != nil {
					return nil, e2
				}
				node.BackgroundPaints = append(node.BackgroundPaints, p)
			}
		case "backgroundColor":
			c, e := s.decodeColor(bb)
			node.BackgroundColor, err = &c, e
		case "dashPattern":
			n, e := readKiwiArrayLen(bb, "dashPattern")
			if e != nil {
				return nil, e
			}
			node.DashPattern = make([]float64, n)
			for i := 0; i < n; i++ {
				fv, e2 := bb.ReadVarFloat()
				if e2 != nil {
					return nil, e2
				}
				node.DashPattern[i] = float64(fv)
			}
		case "strokeAlign":
			node.StrokeAlign, err = s.readEnum(bb, f.Type)
		case "strokeCap":
			node.StrokeCap, err = s.readEnum(bb, f.Type)
		case "strokeJoin":
			node.StrokeJoin, err = s.readEnum(bb, f.Type)
		case "strokeWeight":
			fv, e := bb.ReadVarFloat()
			node.StrokeWeight, node.HasStrokeWeight, err = float64(fv), true, e
		case "borderTopWeight":
			fv, e := bb.ReadVarFloat()
			node.BorderTop, err = float64(fv), e
		case "borderBottomWeight":
			fv, e := bb.ReadVarFloat()
			node.BorderBottom, err = float64(fv), e
		case "borderLeftWeight":
			fv, e := bb.ReadVarFloat()
			node.BorderLeft, err = float64(fv), e
		case "borderRightWeight":
			fv, e := bb.ReadVarFloat()
			node.BorderRight, err = float64(fv), e
		case "borderStrokeWeightsIndependent":
			node.BorderIndep, err = bb.ReadBool()
		case "stackMode":
			node.StackMode, err = s.readEnum(bb, f.Type)
		case "stackSpacing":
			fv, e := bb.ReadVarFloat()
			node.StackSpacing, err = float64(fv), e
		case "stackCounterSpacing":
			fv, e := bb.ReadVarFloat()
			node.StackCounterSpacing, err = float64(fv), e
		case "stackPadding":
			fv, e := bb.ReadVarFloat()
			node.StackPadding, err = float64(fv), e
		case "stackHorizontalPadding":
			fv, e := bb.ReadVarFloat()
			node.StackHorizontalPadding, err = float64(fv), e
		case "stackVerticalPadding":
			fv, e := bb.ReadVarFloat()
			node.StackVerticalPadding, err = float64(fv), e
		case "stackPaddingTop":
			fv, e := bb.ReadVarFloat()
			node.StackPaddingTop, err = float64(fv), e
		case "stackPaddingBottom":
			fv, e := bb.ReadVarFloat()
			node.StackPaddingBottom, err = float64(fv), e
		case "stackPaddingLeft":
			fv, e := bb.ReadVarFloat()
			node.StackPaddingLeft, err = float64(fv), e
		case "stackPaddingRight":
			fv, e := bb.ReadVarFloat()
			node.StackPaddingRight, err = float64(fv), e
		case "stackJustify":
			node.StackJustify, err = s.readEnum(bb, f.Type)
		case "stackCounterAlign":
			node.StackCounterAlign, err = s.readEnum(bb, f.Type)
		case "stackPrimarySizing":
			node.StackPrimarySizing, err = s.readEnum(bb, f.Type)
		case "stackCounterSizing":
			node.StackCounterSizing, err = s.readEnum(bb, f.Type)
		case "stackWidth":
			node.StackWidth, err = s.readEnum(bb, f.Type)
		case "stackHeight":
			node.StackHeight, err = s.readEnum(bb, f.Type)
		case "stackChildPrimarySizing":
			node.StackChildPrimarySizing, err = s.readEnum(bb, f.Type)
		case "stackChildCounterSizing":
			node.StackChildCounterSizing, err = s.readEnum(bb, f.Type)
		case "stackPrimaryAlignItems":
			node.StackPrimaryAlignItems, err = s.readEnum(bb, f.Type)
		case "stackCounterAlignItems":
			node.StackCounterAlignItems, err = s.readEnum(bb, f.Type)
		case "stackWrap":
			node.StackWrap, err = s.readEnum(bb, f.Type)
		case "autoLayoutAbsolutePos":
			node.AutoLayoutAbsolutePos, err = bb.ReadBool()
		case "autoLayoutItemReverseDraw":
			node.AutoLayoutReverseDraw, err = bb.ReadBool()
		case "autoLayoutIncludeBorders":
			v, e := bb.ReadBool()
			node.AutoLayoutIncludeBorder, node.HasAutoLayoutBorder, err = v, true, e
		case "minSize":
			v, e := s.decodeVec2(bb)
			node.MinSize, err = &v, e
		case "maxSize":
			v, e := s.decodeVec2(bb)
			node.MaxSize, err = &v, e
		case "fontName":
			fn, e := s.decodeFontName(bb)
			node.FontName, err = &fn, e
		case "fontSize":
			fv, e := bb.ReadVarFloat()
			node.FontSize, err = float64(fv), e
		case "textAlignHorizontal":
			node.TextAlignHorizontal, err = s.readEnum(bb, f.Type)
		case "textAlignVertical":
			node.TextAlignVertical, err = s.readEnum(bb, f.Type)
		case "textAutoResize":
			node.TextAutoResize, err = s.readEnum(bb, f.Type)
		case "textCase":
			node.TextCase, err = s.readEnum(bb, f.Type)
		case "textDecoration":
			node.TextDecoration, err = s.readEnum(bb, f.Type)
		case "textTruncation":
			node.TextTruncation, err = s.readEnum(bb, f.Type)
		case "maxLines":
			node.MaxLines, err = bb.ReadVarInt()
		case "paragraphIndent":
			fv, e := bb.ReadVarFloat()
			node.ParagraphIndent, err = float64(fv), e
		case "paragraphSpacing":
			fv, e := bb.ReadVarFloat()
			node.ParagraphSpacing, err = float64(fv), e
		case "letterSpacing":
			num, e := s.decodeNumber(bb)
			node.LetterSpacing, err = &num, e
		case "lineHeight":
			num, e := s.decodeNumber(bb)
			node.LineHeight, err = &num, e
		case "textData":
			node.TextData, err = s.decodeTextData(bb)
		case "horizontalConstraint":
			node.HorizontalConstraint, err = s.readEnum(bb, f.Type)
		case "verticalConstraint":
			node.VerticalConstraint, err = s.readEnum(bb, f.Type)
		case "scrollBehavior":
			node.ScrollBehavior, err = s.readEnum(bb, f.Type)
		case "scrollDirection":
			node.ScrollDirection, err = s.readEnum(bb, f.Type)
		case "frameMaskDisabled":
			v, e := bb.ReadBool()
			node.FrameMaskDisabled, node.HasFrameMask, err = v, true, e
		case "mask":
			node.Mask, err = bb.ReadBool()
		case "maskType":
			node.MaskType, err = s.readEnum(bb, f.Type)
		case "maskIsOutline":
			node.MaskIsOutline, err = bb.ReadBool()
		case "showMask":
			node.ShowMask, err = bb.ReadBool()
		case "internalOnly":
			node.InternalOnly, err = bb.ReadBool()
		case "isStateGroup":
			node.IsStateGroup, err = bb.ReadBool()
		case "styleType":
			node.StyleType, err = s.readEnum(bb, f.Type)
		case "styleID":
			node.StyleID, err = bb.ReadVarInt()
		case "starInnerScale":
			fv, e := bb.ReadVarFloat()
			node.StarInnerScale, err = float64(fv), e
		case "symbolData":
			node.SymbolData, err = s.decodeSymbolDataDepth(bb, depth+1)
		case "derivedSymbolData":
			n, e := readKiwiArrayLen(bb, "derivedSymbolData")
			if e != nil {
				return nil, e
			}
			node.DerivedSymbolData = make([]*KiwiNode, 0, n)
			for i := 0; i < n; i++ {
				d, e2 := s.decodeNodeDepth(bb, depth+1)
				if e2 != nil {
					return nil, e2
				}
				node.DerivedSymbolData = append(node.DerivedSymbolData, d)
			}
		case "exportSettings":
			n, e := readKiwiArrayLen(bb, "exportSettings")
			if e != nil {
				return nil, e
			}
			node.ExportSettings = make([]KiwiExportSettings, 0, n)
			for i := 0; i < n; i++ {
				es, e2 := s.decodeExportSettings(bb)
				if e2 != nil {
					return nil, e2
				}
				node.ExportSettings = append(node.ExportSettings, es)
			}
		case "inheritFillStyleID":
			node.InheritFillStyle, err = s.decodeGUID(bb)
		case "inheritEffectStyleID":
			node.InheritEffectStyle, err = s.decodeGUID(bb)
		case "inheritStrokeStyleID":
			node.InheritStrokeStyle, err = s.decodeGUID(bb)
		case "inheritFillStyleIDForBackground":
			node.InheritBackgroundStyle, err = s.decodeGUID(bb)
		case "inheritTextStyleID":
			node.InheritTextStyle, err = s.decodeGUID(bb)
		default:
			err = s.skipField(bb, f)
		}
		if err != nil {
			return nil, fmt.Errorf("解码 PixsoNode.%s 失败：%w", f.Name, err)
		}
	}
}
