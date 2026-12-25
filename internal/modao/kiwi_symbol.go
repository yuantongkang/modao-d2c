package modao

import (
	"fmt"
)

func (s *KiwiSchema) decodeSymbolData(bb *KiwiByteBuffer) (*KiwiSymbolData, error) {
	return s.decodeSymbolDataDepth(bb, 0)
}

func (s *KiwiSchema) decodeSymbolDataDepth(bb *KiwiByteBuffer, depth int) (*KiwiSymbolData, error) {
	if depth > maxKiwiNodeDepth {
		return nil, fmt.Errorf("SymbolData 嵌套深度超过上限 %d", maxKiwiNodeDepth)
	}
	def := s.ByName["SymbolData"]
	sd := &KiwiSymbolData{UniformScaleFactor: 1}
	for {
		id, err := bb.ReadVarUint()
		if err != nil || id == 0 {
			return sd, err
		}
		f := def.ByVal[id]
		if f == nil {
			return sd, fmt.Errorf("SymbolData 未知字段 %d", id)
		}
		switch f.Name {
		case "symbolID":
			sd.SymbolID, err = s.decodeGUID(bb)
		case "symbolOverrides":
			n, e := readKiwiArrayLen(bb, "symbolOverrides")
			if e != nil {
				return sd, e
			}
			sd.SymbolOverrides = make([]*KiwiNode, 0, n)
			for i := 0; i < n; i++ {
				ov, e2 := s.decodeNodeDepth(bb, depth+1)
				if e2 != nil {
					return sd, e2
				}
				sd.SymbolOverrides = append(sd.SymbolOverrides, ov)
			}
		case "uniformScaleFactor":
			fv, e := bb.ReadVarFloat()
			sd.UniformScaleFactor, err = float64(fv), e
		default:
			err = s.skipField(bb, f)
		}
		if err != nil {
			return sd, err
		}
	}
}

func (s *KiwiSchema) decodeExportSettings(bb *KiwiByteBuffer) (KiwiExportSettings, error) {
	def := s.ByName["ExportSettings"]
	var es KiwiExportSettings
	for {
		id, err := bb.ReadVarUint()
		if err != nil || id == 0 {
			return es, err
		}
		f := def.ByVal[id]
		if f == nil {
			return es, fmt.Errorf("ExportSettings 未知字段 %d", id)
		}
		switch f.Name {
		case "suffix":
			es.Suffix, err = bb.ReadString()
		case "imageType":
			es.ImageType, err = s.readEnum(bb, f.Type)
		case "constraint":
			cdef := s.ByName[f.Type]
			for {
				cid, cerr := bb.ReadVarUint()
				if cerr != nil || cid == 0 {
					err = cerr
					break
				}
				cf := cdef.ByVal[cid]
				if cf == nil {
					err = fmt.Errorf("ExportConstraint 未知字段 %d", cid)
					break
				}
				switch cf.Name {
				case "type":
					es.ConstraintType, err = s.readEnum(bb, cf.Type)
				case "value":
					fv, e := bb.ReadVarFloat()
					es.ConstraintValue, err = float64(fv), e
				default:
					err = s.skipField(bb, cf)
				}
				if err != nil {
					break
				}
			}
		default:
			err = s.skipField(bb, f)
		}
		if err != nil {
			return es, err
		}
	}
}

func (s *KiwiSchema) decodeArcData(bb *KiwiByteBuffer) (KiwiArcData, error) {
	def := s.tArcData
	var arc KiwiArcData
	if def != nil && def.Kind == kiwiKindStruct {
		for i := range def.Fields {
			fv, err := bb.ReadVarFloat()
			if err != nil {
				return arc, err
			}
			switch def.Fields[i].Name {
			case "startingAngle":
				arc.StartingAngle = float64(fv)
			case "endingAngle":
				arc.EndingAngle = float64(fv)
			case "innerRadius":
				arc.InnerRadius = float64(fv)
			}
		}
		return arc, nil
	}
	for {
		id, err := bb.ReadVarUint()
		if err != nil || id == 0 {
			return arc, err
		}
		f := def.fieldByVal(id)
		if f == nil {
			return arc, fmt.Errorf("ArcData 未知字段 %d", id)
		}
		switch f.Name {
		case "startingAngle":
			fv, e := bb.ReadVarFloat()
			arc.StartingAngle, err = float64(fv), e
		case "endingAngle":
			fv, e := bb.ReadVarFloat()
			arc.EndingAngle, err = float64(fv), e
		case "innerRadius":
			fv, e := bb.ReadVarFloat()
			arc.InnerRadius, err = float64(fv), e
		default:
			err = s.skipField(bb, f)
		}
		if err != nil {
			return arc, err
		}
	}
}

func (s *KiwiSchema) decodeGUIDPath(bb *KiwiByteBuffer) ([]KiwiGUID, error) {
	def := s.ByName["GUIDPath"]
	var out []KiwiGUID
	for {
		id, err := bb.ReadVarUint()
		if err != nil || id == 0 {
			return out, err
		}
		f := def.ByVal[id]
		if f == nil {
			return out, fmt.Errorf("GUIDPath 未知字段 %d", id)
		}
		if f.Name == "guids" {
			n, e := readKiwiArrayLen(bb, "guids")
			if e != nil {
				return out, e
			}
			out = make([]KiwiGUID, 0, n)
			for i := 0; i < n; i++ {
				g, e2 := s.decodeGUID(bb)
				if e2 != nil {
					return out, e2
				}
				out = append(out, g)
			}
		} else if err := s.skipField(bb, f); err != nil {
			return out, err
		}
	}
}
