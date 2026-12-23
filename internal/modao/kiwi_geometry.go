package modao

import (
	"fmt"
)

func (s *KiwiSchema) decodeGUID(bb *KiwiByteBuffer) (KiwiGUID, error) {
	def := s.tGUID
	var g KiwiGUID
	if def != nil && def.Kind == kiwiKindStruct {
		for i := range def.Fields {
			v, err := bb.ReadVarUint()
			if err != nil {
				return g, err
			}
			if def.Fields[i].Name == "sessionID" {
				g.SessionID = v
			} else if def.Fields[i].Name == "localID" {
				g.LocalID = v
			}
		}
		return g, nil
	}
	for {
		id, err := bb.ReadVarUint()
		if err != nil || id == 0 {
			return g, err
		}
		f := def.fieldByVal(id)
		if f == nil {
			return g, fmt.Errorf("GUID 未知字段 %d", id)
		}
		switch f.Name {
		case "sessionID":
			g.SessionID, err = bb.ReadVarUint()
		case "localID":
			g.LocalID, err = bb.ReadVarUint()
		default:
			err = s.skipField(bb, f)
		}
		if err != nil {
			return g, err
		}
	}
}

func (s *KiwiSchema) decodeVec2(bb *KiwiByteBuffer) (KiwiVec2, error) {
	def := s.tVector
	var v KiwiVec2
	if def != nil && def.Kind == kiwiKindStruct {
		for i := range def.Fields {
			f, err := bb.ReadVarFloat()
			if err != nil {
				return v, err
			}
			if def.Fields[i].Name == "x" {
				v.X = float64(f)
			} else if def.Fields[i].Name == "y" {
				v.Y = float64(f)
			}
		}
		return v, nil
	}
	for {
		id, err := bb.ReadVarUint()
		if err != nil || id == 0 {
			return v, err
		}
		f := def.fieldByVal(id)
		if f == nil {
			return v, fmt.Errorf("Vector 未知字段 %d", id)
		}
		switch f.Name {
		case "x":
			fv, e := bb.ReadVarFloat()
			v.X, err = float64(fv), e
		case "y":
			fv, e := bb.ReadVarFloat()
			v.Y, err = float64(fv), e
		default:
			err = s.skipField(bb, f)
		}
		if err != nil {
			return v, err
		}
	}
}

func (s *KiwiSchema) decodeMatrix(bb *KiwiByteBuffer) (KiwiMatrix, error) {
	def := s.tMatrix
	var m KiwiMatrix
	if def != nil && def.Kind == kiwiKindStruct {
		for i := range def.Fields {
			fv, err := bb.ReadVarFloat()
			if err != nil {
				return m, err
			}
			switch def.Fields[i].Name {
			case "m00":
				m.M00 = float64(fv)
			case "m01":
				m.M01 = float64(fv)
			case "m02":
				m.M02 = float64(fv)
			case "m10":
				m.M10 = float64(fv)
			case "m11":
				m.M11 = float64(fv)
			case "m12":
				m.M12 = float64(fv)
			}
		}
		return m, nil
	}
	for {
		id, err := bb.ReadVarUint()
		if err != nil || id == 0 {
			return m, err
		}
		f := def.fieldByVal(id)
		if f == nil {
			return m, fmt.Errorf("Matrix 未知字段 %d", id)
		}
		fv, e := bb.ReadVarFloat()
		if e != nil {
			return m, e
		}
		switch f.Name {
		case "m00":
			m.M00 = float64(fv)
		case "m01":
			m.M01 = float64(fv)
		case "m02":
			m.M02 = float64(fv)
		case "m10":
			m.M10 = float64(fv)
		case "m11":
			m.M11 = float64(fv)
		case "m12":
			m.M12 = float64(fv)
		}
	}
}

func (s *KiwiSchema) decodeColor(bb *KiwiByteBuffer) (KiwiColor, error) {
	def := s.tColor
	var c KiwiColor
	if def != nil && def.Kind == kiwiKindStruct {
		for i := range def.Fields {
			fv, err := bb.ReadVarFloat()
			if err != nil {
				return c, err
			}
			switch def.Fields[i].Name {
			case "r":
				c.R = float64(fv)
			case "g":
				c.G = float64(fv)
			case "b":
				c.B = float64(fv)
			case "a":
				c.A = float64(fv)
			}
		}
		return c, nil
	}
	for {
		id, err := bb.ReadVarUint()
		if err != nil || id == 0 {
			return c, err
		}
		f := def.fieldByVal(id)
		if f == nil {
			return c, fmt.Errorf("Color 未知字段 %d", id)
		}
		fv, e := bb.ReadVarFloat()
		if e != nil {
			return c, e
		}
		switch f.Name {
		case "r":
			c.R = float64(fv)
		case "g":
			c.G = float64(fv)
		case "b":
			c.B = float64(fv)
		case "a":
			c.A = float64(fv)
		}
	}
}

func (s *KiwiSchema) decodeParentIndex(bb *KiwiByteBuffer) (KiwiGUID, string, error) {
	def := s.tParentIndex
	var g KiwiGUID
	var pos string
	if def != nil && def.Kind == kiwiKindStruct {
		for i := range def.Fields {
			var err error
			if def.Fields[i].Name == "guid" {
				g, err = s.decodeGUID(bb)
			} else if def.Fields[i].Name == "position" {
				pos, err = bb.ReadString()
			} else {
				err = s.skipField(bb, &def.Fields[i])
			}
			if err != nil {
				return g, pos, err
			}
		}
		return g, pos, nil
	}
	for {
		id, err := bb.ReadVarUint()
		if err != nil || id == 0 {
			return g, pos, err
		}
		f := def.fieldByVal(id)
		if f == nil {
			return g, pos, fmt.Errorf("ParentIndex 未知字段 %d", id)
		}
		switch f.Name {
		case "guid":
			g, err = s.decodeGUID(bb)
		case "position":
			pos, err = bb.ReadString()
		default:
			err = s.skipField(bb, f)
		}
		if err != nil {
			return g, pos, err
		}
	}
}
