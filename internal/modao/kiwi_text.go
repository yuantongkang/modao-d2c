package modao

import (
	"encoding/hex"
	"fmt"
)

func (s *KiwiSchema) decodeFontName(bb *KiwiByteBuffer) (KiwiFontName, error) {
	def := s.ByName["FontName"]
	var fn KiwiFontName
	for {
		id, err := bb.ReadVarUint()
		if err != nil || id == 0 {
			return fn, err
		}
		f := def.ByVal[id]
		if f == nil {
			return fn, fmt.Errorf("FontName 未知字段 %d", id)
		}
		switch f.Name {
		case "family":
			fn.Family, err = bb.ReadString()
		case "style":
			fn.Style, err = bb.ReadString()
		case "postscript":
			fn.Postscript, err = bb.ReadString()
		default:
			err = s.skipField(bb, f)
		}
		if err != nil {
			return fn, err
		}
	}
}

func (s *KiwiSchema) decodeNumber(bb *KiwiByteBuffer) (KiwiNumber, error) {
	def := s.ByName["Number"]
	var num KiwiNumber
	for {
		id, err := bb.ReadVarUint()
		if err != nil || id == 0 {
			return num, err
		}
		f := def.ByVal[id]
		if f == nil {
			return num, fmt.Errorf("Number 未知字段 %d", id)
		}
		switch f.Name {
		case "value":
			fv, e := bb.ReadVarFloat()
			num.Value, err = float64(fv), e
		case "units":
			num.Units, err = s.readEnum(bb, f.Type)
		default:
			err = s.skipField(bb, f)
		}
		if err != nil {
			return num, err
		}
	}
}

func (s *KiwiSchema) decodeFontMetaData(bb *KiwiByteBuffer) (KiwiFontMetaData, error) {
	def := s.ByName["FontMetaData"]
	var fm KiwiFontMetaData
	for {
		id, err := bb.ReadVarUint()
		if err != nil || id == 0 {
			return fm, err
		}
		f := def.ByVal[id]
		if f == nil {
			return fm, fmt.Errorf("FontMetaData 未知字段 %d", id)
		}
		switch f.Name {
		case "key":
			fm.Key, err = s.decodeFontName(bb)
		case "fontLineHeight":
			fv, e := bb.ReadVarFloat()
			fm.FontLineHeight, err = float64(fv), e
		case "fontDigest":
			raw, e := bb.ReadByteArray()
			if e != nil {
				return fm, e
			}
			fm.FontDigest = hex.EncodeToString(raw)
		case "fontStyle":
			fm.FontStyle, err = s.readEnum(bb, f.Type)
		case "fontWeight":
			fm.FontWeight, err = bb.ReadVarInt()
		default:
			err = s.skipField(bb, f)
		}
		if err != nil {
			return fm, err
		}
	}
}

func (s *KiwiSchema) decodeTextStyleOverride(bb *KiwiByteBuffer, typeName string) (KiwiTextStyleOverride, error) {
	def := s.ByName[typeName]
	var ov KiwiTextStyleOverride
	if def == nil {
		return ov, fmt.Errorf("缺少类型 %s", typeName)
	}
	for {
		id, err := bb.ReadVarUint()
		if err != nil || id == 0 {
			return ov, err
		}
		f := def.ByVal[id]
		if f == nil {
			return ov, fmt.Errorf("%s 未知字段 %d", typeName, id)
		}
		switch f.Name {
		case "styleID":
			ov.StyleID, err = bb.ReadVarInt()
		case "fontName":
			fn, e := s.decodeFontName(bb)
			ov.FontName, err = &fn, e
		case "fontSize":
			fv, e := bb.ReadVarFloat()
			ov.FontSize, err = float64(fv), e
		case "letterSpacing":
			num, e := s.decodeNumber(bb)
			ov.LetterSpacing, err = &num, e
		case "lineHeight":
			num, e := s.decodeNumber(bb)
			ov.LineHeight, err = &num, e
		case "fillPaints":
			n, e := readKiwiArrayLen(bb, "fillPaints")
			if e != nil {
				return ov, e
			}
			ov.FillPaints = make([]KiwiPaint, 0, n)
			for i := 0; i < n; i++ {
				p, e2 := s.decodePaint(bb)
				if e2 != nil {
					return ov, e2
				}
				ov.FillPaints = append(ov.FillPaints, p)
			}
		case "textCase":
			ov.TextCase, err = s.readEnum(bb, f.Type)
		case "textDecoration":
			ov.TextDecoration, err = s.readEnum(bb, f.Type)
		default:
			err = s.skipField(bb, f)
		}
		if err != nil {
			return ov, err
		}
	}
}

func (s *KiwiSchema) decodeTextData(bb *KiwiByteBuffer) (*KiwiTextData, error) {
	def := s.ByName["TextData"]
	td := &KiwiTextData{}
	for {
		id, err := bb.ReadVarUint()
		if err != nil || id == 0 {
			return td, err
		}
		f := def.ByVal[id]
		if f == nil {
			return td, fmt.Errorf("TextData 未知字段 %d", id)
		}
		switch f.Name {
		case "characters":
			td.Characters, err = bb.ReadString()
		case "characterStyleIDs":
			n, e := readKiwiArrayLen(bb, "characterStyleIDs")
			if e != nil {
				return td, e
			}
			td.CharacterStyleIDs = make([]int32, n)
			for i := 0; i < n; i++ {
				td.CharacterStyleIDs[i], err = bb.ReadVarInt()
				if err != nil {
					return td, err
				}
			}
		case "styleOverrideTable":
			n, e := readKiwiArrayLen(bb, "styleOverrideTable")
			if e != nil {
				return td, e
			}
			td.StyleOverrideTable = make([]KiwiTextStyleOverride, 0, n)
			for i := 0; i < n; i++ {
				ov, e2 := s.decodeTextStyleOverride(bb, f.Type)
				if e2 != nil {
					return td, e2
				}
				td.StyleOverrideTable = append(td.StyleOverrideTable, ov)
			}
		case "fontMetaData":
			n, e := readKiwiArrayLen(bb, "fontMetaData")
			if e != nil {
				return td, e
			}
			td.FontMetaData = make([]KiwiFontMetaData, 0, n)
			for i := 0; i < n; i++ {
				fm, e2 := s.decodeFontMetaData(bb)
				if e2 != nil {
					return td, e2
				}
				td.FontMetaData = append(td.FontMetaData, fm)
			}
		default:
			err = s.skipField(bb, f)
		}
		if err != nil {
			return td, err
		}
	}
}
