package modao

import (
	"fmt"
)

// ParseKiwiBinarySchema decodes a Kiwi binary schema file (pixso.binary).
func ParseKiwiBinarySchema(raw []byte) (*KiwiSchema, error) {
	bb := NewKiwiByteBuffer(raw)
	count, err := bb.ReadVarUint()
	if err != nil {
		return nil, fmt.Errorf("解析 Kiwi schema 数量失败：%w", err)
	}
	defs := make([]*kiwiTypeDef, 0, count)
	for i := uint32(0); i < count; i++ {
		name, err := bb.ReadString()
		if err != nil {
			return nil, fmt.Errorf("解析 Kiwi schema 定义名 #%d 失败：%w", i, err)
		}
		kb, err := bb.ReadByte()
		if err != nil {
			return nil, err
		}
		kind := kiwiKind(kb)
		fc, err := bb.ReadVarUint()
		if err != nil {
			return nil, err
		}
		fields := make([]kiwiFieldDef, 0, fc)
		for j := uint32(0); j < fc; j++ {
			fn, err := bb.ReadString()
			if err != nil {
				return nil, err
			}
			ft, err := bb.ReadVarInt()
			if err != nil {
				return nil, err
			}
			arrB, err := bb.ReadByte()
			if err != nil {
				return nil, err
			}
			fv, err := bb.ReadVarUint()
			if err != nil {
				return nil, err
			}
			fdef := kiwiFieldDef{
				Name:    fn,
				TypeIdx: int(ft),
				IsArray: (arrB & 1) != 0,
				Value:   fv,
			}
			if kind == kiwiKindEnum {
				fdef.TypeIdx = -999
			}
			fields = append(fields, fdef)
		}
		defs = append(defs, &kiwiTypeDef{Name: name, Kind: kind, Fields: fields})
	}
	version := ""
	if len(defs) > 0 && defs[0].Name == "schemaInfo" {
		if len(defs[0].Fields) > 0 {
			version = defs[0].Fields[0].Name
		}
		defs = defs[1:]
	}
	byName := make(map[string]*kiwiTypeDef, len(defs))
	for _, def := range defs {
		if def.Kind == kiwiKindEnum {
			def.EnumByVal = make(map[uint32]string, len(def.Fields))
			def.EnumByName = make(map[string]uint32, len(def.Fields))
			var maxEnum uint32
			for i := range def.Fields {
				f := &def.Fields[i]
				def.EnumByVal[f.Value] = f.Name
				def.EnumByName[f.Name] = f.Value
				if f.Value > maxEnum && f.Value < 1024 {
					maxEnum = f.Value
				}
			}
			def.EnumSlice = make([]string, maxEnum+1)
			for i := range def.Fields {
				f := &def.Fields[i]
				if f.Value <= maxEnum {
					def.EnumSlice[f.Value] = f.Name
				}
			}
		} else {
			def.ByVal = make(map[uint32]*kiwiFieldDef, len(def.Fields))
			var maxID uint32
			for i := range def.Fields {
				f := &def.Fields[i]
				if f.TypeIdx < 0 {
					pIdx := ^f.TypeIdx
					if pIdx < 0 || pIdx >= len(kiwiPrimitives) {
						return nil, fmt.Errorf("无效的 Kiwi 原始类型索引 %d (%s.%s)", f.TypeIdx, def.Name, f.Name)
					}
					f.Type = kiwiPrimitives[pIdx]
				} else {
					if f.TypeIdx >= len(defs) {
						return nil, fmt.Errorf("无效的 Kiwi 自定义类型索引 %d (%s.%s)", f.TypeIdx, def.Name, f.Name)
					}
					f.TypeDef = defs[f.TypeIdx]
					f.Type = f.TypeDef.Name
				}
				def.ByVal[f.Value] = f
				if f.Value > maxID && f.Value < 1024 {
					maxID = f.Value
				}
			}
			def.ByValSlice = make([]*kiwiFieldDef, maxID+1)
			for i := range def.Fields {
				f := &def.Fields[i]
				if f.Value <= maxID {
					def.ByValSlice[f.Value] = f
				}
			}
		}
		byName[def.Name] = def
	}
	schema := &KiwiSchema{
		fingerprint:     SHA256Bytes(raw),
		Version:         version,
		Defs:            defs,
		ByName:          byName,
		tPixsoNode:      byName["PixsoNode"],
		tGUID:           byName["GUID"],
		tGUIDPath:       byName["GUIDPath"],
		tVector:         byName["Vector"],
		tMatrix:         byName["Matrix"],
		tColor:          byName["Color"],
		tParentIndex:    byName["ParentIndex"],
		tImageMessage:   byName["ImageMessage"],
		tPaintFilter:    byName["PaintFilterMessage"],
		tColorStop:      byName["ColorStop"],
		tPaint:          byName["Paint"],
		tEffect:         byName["Effect"],
		tPath:           byName["Path"],
		tFontName:       byName["FontName"],
		tNumber:         byName["Number"],
		tFontMetaData:   byName["FontMetaData"],
		tTextData:       byName["TextData"],
		tSymbolData:     byName["SymbolData"],
		tExportSettings: byName["ExportSettings"],
		tArcData:        byName["ArcData"],
		tBlob:           byName["Blob"],
	}
	return schema, nil
}
