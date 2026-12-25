package modao

import (
	"encoding/hex"
	"fmt"
)

func (s *KiwiSchema) decodeImageRef(bb *KiwiByteBuffer) (KiwiImageRef, error) {
	def := s.ByName["ImageMessage"]
	var ref KiwiImageRef
	for {
		id, err := bb.ReadVarUint()
		if err != nil || id == 0 {
			return ref, err
		}
		f := def.ByVal[id]
		if f == nil {
			return ref, fmt.Errorf("ImageMessage 未知字段 %d", id)
		}
		switch f.Name {
		case "hash":
			raw, e := bb.ReadByteArray()
			if e != nil {
				return ref, e
			}
			ref.Hash = hex.EncodeToString(raw)
		case "name":
			ref.Name, err = bb.ReadString()
		case "dataBlob":
			ref.DataBlob, err = bb.ReadVarInt()
		default:
			err = s.skipField(bb, f)
		}
		if err != nil {
			return ref, err
		}
	}
}

func (s *KiwiSchema) decodePaintFilter(bb *KiwiByteBuffer) (KiwiPaintFilter, error) {
	def := s.ByName["PaintFilterMessage"]
	var pf KiwiPaintFilter
	for {
		id, err := bb.ReadVarUint()
		if err != nil || id == 0 {
			return pf, err
		}
		f := def.ByVal[id]
		if f == nil {
			return pf, fmt.Errorf("PaintFilterMessage 未知字段 %d", id)
		}
		fv, e := bb.ReadVarFloat()
		if e != nil {
			return pf, e
		}
		switch f.Name {
		case "exposure":
			pf.Exposure = float64(fv)
		case "contrast":
			pf.Contrast = float64(fv)
		case "vibrance":
			pf.Vibrance = float64(fv)
		case "temperature":
			pf.Temperature = float64(fv)
		case "tint":
			pf.Tint = float64(fv)
		case "highlights":
			pf.Highlights = float64(fv)
		case "shadows":
			pf.Shadows = float64(fv)
		case "hue":
			pf.Hue = float64(fv)
		}
	}
}

func (s *KiwiSchema) decodeColorStop(bb *KiwiByteBuffer) (KiwiColorStop, error) {
	def := s.ByName["ColorStop"]
	var st KiwiColorStop
	for {
		id, err := bb.ReadVarUint()
		if err != nil || id == 0 {
			return st, err
		}
		f := def.ByVal[id]
		if f == nil {
			return st, fmt.Errorf("ColorStop 未知字段 %d", id)
		}
		switch f.Name {
		case "color":
			st.Color, err = s.decodeColor(bb)
		case "position":
			fv, e := bb.ReadVarFloat()
			st.Position, err = float64(fv), e
		default:
			err = s.skipField(bb, f)
		}
		if err != nil {
			return st, err
		}
	}
}

func (s *KiwiSchema) decodePaint(bb *KiwiByteBuffer) (KiwiPaint, error) {
	def := s.tPaint
	p := KiwiPaint{Opacity: 1, Visible: true, BlendMode: "NORMAL"}
	for {
		id, err := bb.ReadVarUint()
		if err != nil || id == 0 {
			return p, err
		}
		f := def.fieldByVal(id)
		if f == nil {
			return p, fmt.Errorf("Paint 未知字段 %d", id)
		}
		switch f.Name {
		case "type":
			p.Type, err = s.readEnumDef(bb, f.TypeDef)
		case "color":
			c, e := s.decodeColor(bb)
			p.Color, err = &c, e
		case "opacity":
			fv, e := bb.ReadVarFloat()
			p.Opacity, p.HasOpacity, err = float64(fv), true, e
		case "visible":
			v, e := bb.ReadBool()
			p.Visible, p.HasVisible, err = v, true, e
		case "blendMode":
			p.BlendMode, err = s.readEnum(bb, f.Type)
		case "stops":
			n, e := readKiwiArrayLen(bb, "stops")
			if e != nil {
				return p, e
			}
			p.Stops = make([]KiwiColorStop, 0, n)
			for i := 0; i < n; i++ {
				st, e2 := s.decodeColorStop(bb)
				if e2 != nil {
					return p, e2
				}
				p.Stops = append(p.Stops, st)
			}
		case "transform":
			m, e := s.decodeMatrix(bb)
			p.Transform, err = &m, e
		case "image":
			ref, e := s.decodeImageRef(bb)
			p.Image, err = &ref, e
		case "imageThumbnail":
			ref, e := s.decodeImageRef(bb)
			p.ImageThumbnail, err = &ref, e
		case "imageScaleMode":
			p.ImageScaleMode, err = s.readEnum(bb, f.Type)
		case "rotation":
			fv, e := bb.ReadVarFloat()
			p.Rotation, err = float64(fv), e
		case "scale":
			fv, e := bb.ReadVarFloat()
			p.Scale, err = float64(fv), e
		case "paintFilter":
			pf, e := s.decodePaintFilter(bb)
			p.PaintFilter, err = &pf, e
		case "originalImageWidth":
			p.OriginalImageWidth, err = bb.ReadVarInt()
		case "originalImageHeight":
			p.OriginalImageHeight, err = bb.ReadVarInt()
		default:
			err = s.skipField(bb, f)
		}
		if err != nil {
			return p, err
		}
	}
}

func (s *KiwiSchema) decodeEffect(bb *KiwiByteBuffer) (KiwiEffect, error) {
	def := s.ByName["Effect"]
	ef := KiwiEffect{Visible: true, BlendMode: "NORMAL"}
	for {
		id, err := bb.ReadVarUint()
		if err != nil || id == 0 {
			return ef, err
		}
		f := def.ByVal[id]
		if f == nil {
			return ef, fmt.Errorf("Effect 未知字段 %d", id)
		}
		switch f.Name {
		case "type":
			ef.Type, err = s.readEnum(bb, f.Type)
		case "color":
			c, e := s.decodeColor(bb)
			ef.Color, err = &c, e
		case "offset":
			v, e := s.decodeVec2(bb)
			ef.Offset, err = &v, e
		case "radius":
			fv, e := bb.ReadVarFloat()
			ef.Radius, err = float64(fv), e
		case "visible":
			v, e := bb.ReadBool()
			ef.Visible, ef.HasVisible, err = v, true, e
		case "blendMode":
			ef.BlendMode, err = s.readEnum(bb, f.Type)
		case "spread":
			fv, e := bb.ReadVarFloat()
			ef.Spread, err = float64(fv), e
		case "showShadowBehindNode":
			ef.ShowShadowBehindNode, err = bb.ReadBool()
		case "saturation":
			fv, e := bb.ReadVarFloat()
			ef.Saturation, err = float64(fv), e
		case "blurOpType":
			ef.BlurOpType, err = s.readEnum(bb, f.Type)
		case "refractionRadius":
			fv, e := bb.ReadVarFloat()
			ef.RefractionRadius, err = float64(fv), e
		case "specularAngle":
			fv, e := bb.ReadVarFloat()
			ef.SpecularAngle, err = float64(fv), e
		case "specularIntensity":
			fv, e := bb.ReadVarFloat()
			ef.SpecularIntensity, err = float64(fv), e
		case "chromaticAberration":
			fv, e := bb.ReadVarFloat()
			ef.ChromaticAberration, err = float64(fv), e
		case "refractionIntensity":
			fv, e := bb.ReadVarFloat()
			ef.RefractionIntensity, err = float64(fv), e
		case "brightness":
			fv, e := bb.ReadVarFloat()
			ef.Brightness, err = float64(fv), e
		case "uniformLight":
			ef.UniformLight, err = bb.ReadBool()
		case "startRadius":
			fv, e := bb.ReadVarFloat()
			ef.StartRadius, err = float64(fv), e
		case "transform":
			m, e := s.decodeMatrix(bb)
			ef.Transform, err = &m, e
		case "bevelSize":
			fv, e := bb.ReadVarFloat()
			ef.BevelSize, err = float64(fv), e
		case "noiseSize":
			v, e := s.decodeVec2(bb)
			ef.NoiseSize, err = &v, e
		case "density":
			fv, e := bb.ReadVarFloat()
			ef.Density, err = float64(fv), e
		case "noiseType":
			ef.NoiseType, err = s.readEnum(bb, f.Type)
		case "opacity":
			fv, e := bb.ReadVarFloat()
			ef.Opacity, err = float64(fv), e
		case "secondaryColor":
			c, e := s.decodeColor(bb)
			ef.SecondaryColor, err = &c, e
		case "clipToShape":
			ef.ClipToShape, err = bb.ReadBool()
		case "seed":
			ef.Seed, err = bb.ReadVarInt()
		case "isImpact":
			ef.IsImpact, err = bb.ReadBool()
		case "samplingRange":
			fv, e := bb.ReadVarFloat()
			ef.SamplingRange, err = float64(fv), e
		case "splay":
			fv, e := bb.ReadVarFloat()
			ef.Splay, err = float64(fv), e
		case "isConvex":
			ef.IsConvex, err = bb.ReadBool()
		case "center":
			v, e := s.decodeVec2(bb)
			ef.Center, err = &v, e
		case "motionAngle":
			fv, e := bb.ReadVarFloat()
			ef.MotionAngle, err = float64(fv), e
		default:
			err = s.skipField(bb, f)
		}
		if err != nil {
			return ef, err
		}
	}
}

func (s *KiwiSchema) decodePathRef(bb *KiwiByteBuffer) (KiwiPathRef, error) {
	def := s.ByName["Path"]
	var pr KiwiPathRef
	for {
		id, err := bb.ReadVarUint()
		if err != nil || id == 0 {
			return pr, err
		}
		f := def.ByVal[id]
		if f == nil {
			return pr, fmt.Errorf("Path 未知字段 %d", id)
		}
		switch f.Name {
		case "blobIndex":
			pr.BlobIndex, err = bb.ReadVarInt()
		case "windingRule":
			pr.WindingRule, err = s.readEnum(bb, f.Type)
		default:
			err = s.skipField(bb, f)
		}
		if err != nil {
			return pr, err
		}
	}
}
