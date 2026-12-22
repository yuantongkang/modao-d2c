package modao

import (
	"bytes"
	_ "embed"
	"encoding/binary"
	"encoding/hex"
	"errors"
	"fmt"
	"math"
	"slices"
	"strconv"
	"strings"
	"sync"

	"github.com/klauspost/compress/zstd"
)

//go:embed pixso.binary
var embeddedPixsoSchema []byte

type kiwiKind byte

const (
	kiwiKindEnum    kiwiKind = 0
	kiwiKindStruct  kiwiKind = 1
	kiwiKindMessage kiwiKind = 2
)

// Primitive Kiwi type indices (negative values in binary schema: ~idx maps into this table).
var kiwiPrimitives = []string{
	"bool",   // -1
	"byte",   // -2
	"int",    // -3
	"uint",   // -4
	"float",  // -5
	"string", // -6
	"int64",  // -7
	"uint64", // -8
}

type kiwiFieldDef struct {
	Name    string
	TypeIdx int
	Type    string
	TypeDef *kiwiTypeDef
	IsArray bool
	Value   uint32
}

type kiwiTypeDef struct {
	Name       string
	Kind       kiwiKind
	Fields     []kiwiFieldDef
	ByVal      map[uint32]*kiwiFieldDef
	ByValSlice []*kiwiFieldDef
	EnumByVal  map[uint32]string
	EnumSlice  []string
	EnumByName map[string]uint32
}

func (d *kiwiTypeDef) fieldByVal(id uint32) *kiwiFieldDef {
	if int(id) < len(d.ByValSlice) {
		return d.ByValSlice[id]
	}
	return d.ByVal[id]
}

// KiwiSchema is a compiled binary Kiwi schema parsed from pixso.binary.
type KiwiSchema struct {
	fingerprint string
	Version     string
	Defs        []*kiwiTypeDef
	ByName      map[string]*kiwiTypeDef

	// Pre-resolved hot type definitions to avoid millions of map lookups during decode.
	tPixsoNode      *kiwiTypeDef
	tGUID           *kiwiTypeDef
	tGUIDPath       *kiwiTypeDef
	tVector         *kiwiTypeDef
	tMatrix         *kiwiTypeDef
	tColor          *kiwiTypeDef
	tParentIndex    *kiwiTypeDef
	tImageMessage   *kiwiTypeDef
	tPaintFilter    *kiwiTypeDef
	tColorStop      *kiwiTypeDef
	tPaint          *kiwiTypeDef
	tEffect         *kiwiTypeDef
	tPath           *kiwiTypeDef
	tFontName       *kiwiTypeDef
	tNumber         *kiwiTypeDef
	tFontMetaData   *kiwiTypeDef
	tTextData       *kiwiTypeDef
	tSymbolData     *kiwiTypeDef
	tExportSettings *kiwiTypeDef
	tArcData        *kiwiTypeDef
	tBlob           *kiwiTypeDef
}

var (
	defaultSchemaOnce sync.Once
	defaultSchemaInst *KiwiSchema
	defaultSchemaErr  error
)

// DefaultKiwiSchema returns the embedded pixso.binary Kiwi schema.
func DefaultKiwiSchema() (*KiwiSchema, error) {
	defaultSchemaOnce.Do(func() {
		defaultSchemaInst, defaultSchemaErr = ParseKiwiBinarySchema(embeddedPixsoSchema)
	})
	return defaultSchemaInst, defaultSchemaErr
}

// KiwiByteBuffer implements Evan Wallace's Kiwi wire format reader/writer.
type KiwiByteBuffer struct {
	data []byte
	pos  int
}

func NewKiwiByteBuffer(data []byte) *KiwiByteBuffer {
	return &KiwiByteBuffer{data: data}
}

func (b *KiwiByteBuffer) Bytes() []byte {
	return b.data
}

func (b *KiwiByteBuffer) ReadByte() (byte, error) {
	if b.pos >= len(b.data) {
		return 0, ioErrBounds("ReadByte")
	}
	v := b.data[b.pos]
	b.pos++
	return v, nil
}

func (b *KiwiByteBuffer) ReadBool() (bool, error) {
	v, err := b.ReadByte()
	return v != 0, err
}

func (b *KiwiByteBuffer) ReadVarUint() (uint32, error) {
	var val uint32
	var shift uint
	for {
		c, err := b.ReadByte()
		if err != nil {
			return 0, err
		}
		val |= uint32(c&0x7f) << shift
		if c&0x80 == 0 || shift >= 28 {
			return val, nil
		}
		shift += 7
	}
}

func (b *KiwiByteBuffer) ReadVarInt() (int32, error) {
	u, err := b.ReadVarUint()
	if err != nil {
		return 0, err
	}
	if u&1 != 0 {
		return int32(^(u >> 1)), nil
	}
	return int32(u >> 1), nil
}

func (b *KiwiByteBuffer) ReadVarUint64() (uint64, error) {
	var val uint64
	var shift uint
	for {
		c, err := b.ReadByte()
		if err != nil {
			return 0, err
		}
		if shift == 56 {
			val |= uint64(c) << shift
			return val, nil
		}
		val |= uint64(c&0x7f) << shift
		if c&0x80 == 0 {
			return val, nil
		}
		shift += 7
	}
}

func (b *KiwiByteBuffer) ReadVarInt64() (int64, error) {
	u, err := b.ReadVarUint64()
	if err != nil {
		return 0, err
	}
	if u&1 != 0 {
		return int64(^(u >> 1)), nil
	}
	return int64(u >> 1), nil
}

func (b *KiwiByteBuffer) ReadVarFloat() (float32, error) {
	if b.pos >= len(b.data) {
		return 0, ioErrBounds("ReadVarFloat")
	}
	first := b.data[b.pos]
	if first == 0 {
		b.pos++
		return 0, nil
	}
	if b.pos+4 > len(b.data) {
		return 0, ioErrBounds("ReadVarFloat4")
	}
	bits := uint32(first) | uint32(b.data[b.pos+1])<<8 | uint32(b.data[b.pos+2])<<16 | uint32(b.data[b.pos+3])<<24
	b.pos += 4
	// Kiwi rotates exponent into the lowest byte for zero-compression; rotate back.
	bits = (bits << 23) | (bits >> 9)
	return math.Float32frombits(bits), nil
}

func (b *KiwiByteBuffer) ReadString() (string, error) {
	idx := bytes.IndexByte(b.data[b.pos:], 0)
	if idx < 0 {
		return "", ioErrBounds("ReadString")
	}
	s := string(b.data[b.pos : b.pos+idx])
	b.pos += idx + 1
	return s, nil
}

func (b *KiwiByteBuffer) ReadByteArray() ([]byte, error) {
	n, err := b.ReadVarUint()
	if err != nil {
		return nil, err
	}
	end := b.pos + int(n)
	if end < b.pos || end > len(b.data) {
		return nil, ioErrBounds("ReadByteArray")
	}
	out := make([]byte, n)
	copy(out, b.data[b.pos:end])
	b.pos = end
	return out, nil
}

func (b *KiwiByteBuffer) SkipString() error {
	idx := bytes.IndexByte(b.data[b.pos:], 0)
	if idx < 0 {
		return ioErrBounds("SkipString")
	}
	b.pos += idx + 1
	return nil
}

func (b *KiwiByteBuffer) SkipByteArray() error {
	n, err := b.ReadVarUint()
	if err != nil {
		return err
	}
	end := b.pos + int(n)
	if end < b.pos || end > len(b.data) {
		return ioErrBounds("SkipByteArray")
	}
	b.pos = end
	return nil
}

func (b *KiwiByteBuffer) WriteByte(v byte) error {
	b.data = append(b.data, v)
	return nil
}

func (b *KiwiByteBuffer) WriteVarUint(v uint32) {
	for {
		c := byte(v & 0x7f)
		v >>= 7
		if v != 0 {
			c |= 0x80
		}
		b.data = append(b.data, c)
		if v == 0 {
			break
		}
	}
}

func (b *KiwiByteBuffer) WriteVarInt(v int32) {
	u := uint32((v << 1) ^ (v >> 31))
	b.WriteVarUint(u)
}

func (b *KiwiByteBuffer) WriteString(s string) {
	b.data = append(b.data, s...)
	b.data = append(b.data, 0)
}

func ioErrBounds(op string) error {
	return fmt.Errorf("kiwi %s: 超出缓冲区边界", op)
}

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

// UnwrapPixsoFrame detects Modao/Pixso binary framing ("pixso-kw" / "pix-flat" v1/v2/v3)
// and decompresses ZSTD payloads in pure Go.
func UnwrapPixsoFrame(raw []byte) ([]byte, error) {
	return unwrapPixsoFrame(raw, nil)
}

func unwrapPixsoFrame(raw, buffer []byte) ([]byte, error) {
	if len(raw) < 10 {
		return raw, nil
	}
	prefix := string(raw[:8])
	if prefix != "pixso-kw" && prefix != "pix-flat" {
		return raw, nil
	}
	ver := int(raw[8]) + int(raw[9])
	switch ver {
	case 3:
		if len(raw) < 15 {
			return nil, fmt.Errorf("pixso-kw v3 帧过短 (%dB)", len(raw))
		}
		off := int(raw[10])
		if off > len(raw) {
			return nil, fmt.Errorf("pixso-kw v3 payload 偏移越界 (%d > %d)", off, len(raw))
		}
		tag := string(raw[11:15])
		payload := raw[off:]
		if tag == "ZSTD" {
			return decompressZstdInto(payload, buffer)
		}
		return payload, nil
	case 2:
		if len(raw) < 11 {
			return nil, fmt.Errorf("pixso-kw v2 帧过短")
		}
		tagLen := int(raw[10])
		if 11+tagLen > len(raw) {
			return nil, fmt.Errorf("pixso-kw v2 header 越界")
		}
		tag := string(raw[11 : 11+tagLen])
		payload := raw[11+tagLen:]
		if tag == "compress:zstd" {
			return decompressZstdInto(payload, buffer)
		}
		return payload, nil
	case 1:
		return raw[10:], nil
	default:
		return raw, nil
	}
}

var (
	zstdDecOnce sync.Once
	zstdDec     *zstd.Decoder
	zstdDecErr  error
)

func decompressZstdInto(src, buffer []byte) ([]byte, error) {
	zstdDecOnce.Do(func() {
		zstdDec, zstdDecErr = zstd.NewReader(nil,
			zstd.WithDecoderConcurrency(0),
			zstd.WithDecoderMaxMemory(256<<20),
		)
	})
	if zstdDecErr != nil {
		return nil, zstdDecErr
	}
	return zstdDec.DecodeAll(src, buffer)
}

func (s *KiwiSchema) skipValueDef(bb *KiwiByteBuffer, typeIdx int, def *kiwiTypeDef) error {
	if typeIdx < 0 {
		switch typeIdx {
		case -1, -2: // bool, byte
			_, err := bb.ReadByte()
			return err
		case -3, -4: // int, uint
			_, err := bb.ReadVarUint()
			return err
		case -7, -8: // int64, uint64
			_, err := bb.ReadVarUint64()
			return err
		case -5: // float
			_, err := bb.ReadVarFloat()
			return err
		case -6: // string
			return bb.SkipString()
		}
		return fmt.Errorf("未知 Kiwi 原始类型 %d", typeIdx)
	}
	if def == nil {
		return fmt.Errorf("未知 Kiwi 类型索引 %d", typeIdx)
	}
	switch def.Kind {
	case kiwiKindEnum:
		_, err := bb.ReadVarUint()
		return err
	case kiwiKindStruct:
		for i := range def.Fields {
			if err := s.skipField(bb, &def.Fields[i]); err != nil {
				return err
			}
		}
		return nil
	case kiwiKindMessage:
		for {
			id, err := bb.ReadVarUint()
			if err != nil {
				return err
			}
			if id == 0 {
				return nil
			}
			f := def.fieldByVal(id)
			if f == nil {
				return fmt.Errorf("未知 Kiwi 字段 %s.%d", def.Name, id)
			}
			if err := s.skipField(bb, f); err != nil {
				return err
			}
		}
	default:
		return fmt.Errorf("非法 Kiwi 定义种类 %d", def.Kind)
	}
}

func (s *KiwiSchema) skipField(bb *KiwiByteBuffer, f *kiwiFieldDef) error {
	if f.IsArray {
		if f.TypeIdx == -2 { // byte[]
			return bb.SkipByteArray()
		}
		n, err := bb.ReadVarUint()
		if err != nil {
			return err
		}
		for i := uint32(0); i < n; i++ {
			if err := s.skipValueDef(bb, f.TypeIdx, f.TypeDef); err != nil {
				return err
			}
		}
		return nil
	}
	return s.skipValueDef(bb, f.TypeIdx, f.TypeDef)
}

// EncodeFileInitSignal builds a Kiwi-encoded PixsoMsg SIGNAL for FileInit handshake.
func (s *KiwiSchema) EncodeFileInitSignal(signalPayload string, cmdRound, cmdCount uint32) ([]byte, error) {
	msgDef := s.ByName["PixsoMsg"]
	typeEnum := s.ByName["PixsoMsgType"]
	cmdDef := s.ByName["CommandNum"]
	if msgDef == nil || typeEnum == nil || cmdDef == nil {
		return nil, errors.New("Kiwi schema 缺少 PixsoMsg/PixsoMsgType/CommandNum")
	}
	fieldVal := func(def *kiwiTypeDef, name string) (uint32, error) {
		for i := range def.Fields {
			if def.Fields[i].Name == name {
				return def.Fields[i].Value, nil
			}
		}
		return 0, fmt.Errorf("Kiwi 类型 %s 缺少字段 %s", def.Name, name)
	}
	sigEnum, ok := typeEnum.EnumByName["SIGNAL"]
	if !ok {
		return nil, errors.New("PixsoMsgType 缺少 SIGNAL")
	}
	fType, err := fieldVal(msgDef, "type")
	if err != nil {
		return nil, err
	}
	fSigName, err := fieldVal(msgDef, "signalName")
	if err != nil {
		return nil, err
	}
	fSigPayload, err := fieldVal(msgDef, "signalPayload")
	if err != nil {
		return nil, err
	}
	fCmdNum, err := fieldVal(msgDef, "cmdNum")
	if err != nil {
		return nil, err
	}

	bb := NewKiwiByteBuffer(make([]byte, 0, len(signalPayload)+64))
	bb.WriteVarUint(fType)
	bb.WriteVarUint(sigEnum)
	bb.WriteVarUint(fSigName)
	bb.WriteString("FileInit")
	bb.WriteVarUint(fSigPayload)
	bb.WriteString(signalPayload)
	bb.WriteVarUint(fCmdNum)
	// Encode CommandNum according to its kind (MESSAGE vs STRUCT).
	if cmdDef.Kind == kiwiKindStruct {
		for i := range cmdDef.Fields {
			if cmdDef.Fields[i].Name == "round" {
				bb.WriteVarUint(cmdRound)
			} else {
				bb.WriteVarUint(cmdCount)
			}
		}
	} else {
		fRound, _ := fieldVal(cmdDef, "round")
		fCount, _ := fieldVal(cmdDef, "count")
		if fRound > 0 {
			bb.WriteVarUint(fRound)
			bb.WriteVarUint(cmdRound)
		}
		if fCount > 0 {
			bb.WriteVarUint(fCount)
			bb.WriteVarUint(cmdCount)
		}
		bb.WriteVarUint(0)
	}
	bb.WriteVarUint(0)
	return bb.Bytes(), nil
}

// --- Typed Kiwi Document Representation (fast, schema-field-driven, low-GC) ---

type KiwiGUID struct {
	SessionID uint32 `json:"sessionID"`
	LocalID   uint32 `json:"localID"`
}

func (g KiwiGUID) String() string {
	var buf [24]byte
	b := strconv.AppendUint(buf[:0], uint64(g.SessionID), 10)
	b = append(b, ':')
	b = strconv.AppendUint(b, uint64(g.LocalID), 10)
	return string(b)
}

func (g KiwiGUID) IsZero() bool {
	return g.SessionID == 0 && g.LocalID == 0
}

type KiwiVec2 struct {
	X float64 `json:"x"`
	Y float64 `json:"y"`
}

type KiwiMatrix struct {
	M00 float64 `json:"m00"`
	M01 float64 `json:"m01"`
	M02 float64 `json:"m02"`
	M10 float64 `json:"m10"`
	M11 float64 `json:"m11"`
	M12 float64 `json:"m12"`
}

type KiwiColor struct {
	R float64 `json:"r"`
	G float64 `json:"g"`
	B float64 `json:"b"`
	A float64 `json:"a"`
}

type KiwiColorStop struct {
	Color    KiwiColor `json:"color"`
	Position float64   `json:"position"`
}

type KiwiImageRef struct {
	Hash     string `json:"hash"`
	Name     string `json:"name,omitempty"`
	DataBlob int32  `json:"dataBlob,omitempty"`
}

type KiwiPaintFilter struct {
	Exposure    float64 `json:"exposure"`
	Contrast    float64 `json:"contrast"`
	Vibrance    float64 `json:"vibrance"`
	Temperature float64 `json:"temperature"`
	Tint        float64 `json:"tint"`
	Highlights  float64 `json:"highlights"`
	Shadows     float64 `json:"shadows"`
	Hue         float64 `json:"hue"`
}

type KiwiPaint struct {
	Type                string           `json:"type"`
	Color               *KiwiColor       `json:"color,omitempty"`
	Opacity             float64          `json:"opacity"`
	HasOpacity          bool             `json:"-"`
	Visible             bool             `json:"visible"`
	HasVisible          bool             `json:"-"`
	BlendMode           string           `json:"blendMode,omitempty"`
	Stops               []KiwiColorStop  `json:"stops,omitempty"`
	Transform           *KiwiMatrix      `json:"transform,omitempty"`
	Image               *KiwiImageRef    `json:"image,omitempty"`
	ImageThumbnail      *KiwiImageRef    `json:"imageThumbnail,omitempty"`
	ImageScaleMode      string           `json:"imageScaleMode,omitempty"`
	Rotation            float64          `json:"rotation,omitempty"`
	Scale               float64          `json:"scale,omitempty"`
	PaintFilter         *KiwiPaintFilter `json:"paintFilter,omitempty"`
	OriginalImageWidth  int32            `json:"originalImageWidth,omitempty"`
	OriginalImageHeight int32            `json:"originalImageHeight,omitempty"`
}

type KiwiEffect struct {
	Type                 string     `json:"type"`
	Color                *KiwiColor `json:"color,omitempty"`
	Offset               *KiwiVec2  `json:"offset,omitempty"`
	Radius               float64    `json:"radius"`
	Visible              bool       `json:"visible"`
	HasVisible           bool       `json:"-"`
	BlendMode            string     `json:"blendMode,omitempty"`
	Spread               float64    `json:"spread"`
	ShowShadowBehindNode bool       `json:"showShadowBehindNode"`
	Saturation           float64    `json:"saturation"`
	BlurOpType           string     `json:"blurOpType,omitempty"`
}

type KiwiPathRef struct {
	BlobIndex   int32  `json:"blobIndex"`
	WindingRule string `json:"windingRule,omitempty"`
}

type KiwiFontName struct {
	Family     string `json:"family"`
	Style      string `json:"style"`
	Postscript string `json:"postscript,omitempty"`
}

type KiwiFontMetaData struct {
	Key            KiwiFontName `json:"key"`
	FontLineHeight float64      `json:"fontLineHeight"`
	FontDigest     string       `json:"fontDigest,omitempty"`
	FontStyle      string       `json:"fontStyle,omitempty"`
	FontWeight     int32        `json:"fontWeight"`
}

type KiwiNumber struct {
	Value float64 `json:"value"`
	Units string  `json:"units"`
}

type KiwiTextStyleOverride struct {
	StyleID        int32         `json:"styleID"`
	FontName       *KiwiFontName `json:"fontName,omitempty"`
	FontSize       float64       `json:"fontSize,omitempty"`
	LetterSpacing  *KiwiNumber   `json:"letterSpacing,omitempty"`
	LineHeight     *KiwiNumber   `json:"lineHeight,omitempty"`
	FillPaints     []KiwiPaint   `json:"fillPaints,omitempty"`
	TextCase       string        `json:"textCase,omitempty"`
	TextDecoration string        `json:"textDecoration,omitempty"`
}

type KiwiTextData struct {
	Characters         string                  `json:"characters"`
	CharacterStyleIDs  []int32                 `json:"characterStyleIDs,omitempty"`
	StyleOverrideTable []KiwiTextStyleOverride `json:"styleOverrideTable,omitempty"`
	FontMetaData       []KiwiFontMetaData      `json:"fontMetaData,omitempty"`
}

type KiwiSymbolData struct {
	SymbolID           KiwiGUID    `json:"symbolID"`
	SymbolOverrides    []*KiwiNode `json:"symbolOverrides,omitempty"`
	UniformScaleFactor float64     `json:"uniformScaleFactor,omitempty"`
}

type KiwiArcData struct {
	StartingAngle float64 `json:"startingAngle"`
	EndingAngle   float64 `json:"endingAngle"`
	InnerRadius   float64 `json:"innerRadius"`
}

type KiwiExportSettings struct {
	Suffix          string  `json:"suffix,omitempty"`
	ImageType       string  `json:"imageType,omitempty"`
	ConstraintType  string  `json:"constraintType,omitempty"`
	ConstraintValue float64 `json:"constraintValue,omitempty"`
}

// KiwiNode holds all geometry, visual, typography, layout, vector, and component
// fields of a Modao/Pixso design node parsed from FIC_DOCUMENT.
type KiwiNode struct {
	GUID              KiwiGUID
	GUIDPath          []KiwiGUID
	ParentGUID        KiwiGUID
	HasParent         bool
	ParentPosition    string
	Phase             string
	Type              string
	Name              string
	AliasName         string
	Transform         *KiwiMatrix
	Size              *KiwiVec2
	Visible           bool
	HasVisible        bool
	Locked            bool
	Opacity           float64
	HasOpacity        bool
	BlendMode         string
	FrameMaskDisabled bool
	HasFrameMask      bool
	Mask              bool
	MaskType          string
	MaskIsOutline     bool
	ShowMask          bool
	InternalOnly      bool
	IsStateGroup      bool
	StyleType         string
	StyleID           int32
	Count             int32
	StarInnerScale    float64
	BooleanOperation  string
	ArcData           *KiwiArcData

	CornerRadius          float64
	CornerSmoothing       float64
	HasCornerRadius       bool
	CornerTopLeft         float64
	HasCornerTopLeft      bool
	CornerTopRight        float64
	HasCornerTopRight     bool
	CornerBottomLeft      float64
	HasCornerBottomLeft   bool
	CornerBottomRight     float64
	HasCornerBottomRight  bool
	CornerIndependent     bool
	CornerToolIndependent bool
	HorizontalConstraint  string
	VerticalConstraint    string
	ScrollBehavior        string
	ScrollDirection       string

	FillPaints       []KiwiPaint
	StrokePaints     []KiwiPaint
	BackgroundPaints []KiwiPaint
	BackgroundColor  *KiwiColor
	StrokeWeight     float64
	HasStrokeWeight  bool
	StrokeAlign      string
	StrokeCap        string
	StrokeJoin       string
	DashPattern      []float64
	BorderTop        float64
	BorderBottom     float64
	BorderLeft       float64
	BorderRight      float64
	BorderIndep      bool
	Effects          []KiwiEffect
	FillGeometry     []KiwiPathRef
	VectorNetwork    *int32
	VectorSize       *KiwiVec2
	StrokeGeometry   []KiwiPathRef

	StackMode               string
	StackSpacing            float64
	StackCounterSpacing     float64
	StackPadding            float64
	StackHorizontalPadding  float64
	StackVerticalPadding    float64
	StackPaddingTop         float64
	StackPaddingBottom      float64
	StackPaddingLeft        float64
	StackPaddingRight       float64
	StackJustify            string
	StackCounterAlign       string
	StackPrimarySizing      string
	StackCounterSizing      string
	StackWidth              string
	StackHeight             string
	StackChildPrimarySizing string
	StackChildCounterSizing string
	StackPrimaryAlignItems  string
	StackCounterAlignItems  string
	StackWrap               string
	AutoLayoutAbsolutePos   bool
	AutoLayoutReverseDraw   bool
	AutoLayoutIncludeBorder bool
	HasAutoLayoutBorder     bool
	MinSize                 *KiwiVec2
	MaxSize                 *KiwiVec2

	FontName            *KiwiFontName
	FontSize            float64
	TextAlignHorizontal string
	TextAlignVertical   string
	TextAutoResize      string
	TextCase            string
	TextDecoration      string
	TextTruncation      string
	MaxLines            int32
	ParagraphIndent     float64
	ParagraphSpacing    float64
	LetterSpacing       *KiwiNumber
	LineHeight          *KiwiNumber
	TextData            *KiwiTextData

	SymbolData        *KiwiSymbolData
	DerivedSymbolData []*KiwiNode
	ExportSettings    []KiwiExportSettings
	InheritFillStyle  KiwiGUID
	InheritTextStyle  KiwiGUID
}

func (n *KiwiNode) ID() string {
	return n.GUID.String()
}

func (n *KiwiNode) IsVisible() bool {
	if !n.HasVisible {
		return true
	}
	return n.Visible
}

func (n *KiwiNode) EffectiveOpacity() float64 {
	if !n.HasOpacity {
		return 1
	}
	return n.Opacity
}

// KiwiMsg represents a decoded PixsoMsg from WebSocket or historical version content.
type KiwiMsg struct {
	Type          string
	SignalName    string
	SignalPayload string
	FileVersion   uint32
	Nodes         []*KiwiNode
	Blobs         [][]byte
}

// KiwiDoc is an indexed zero-browser Modao document with O(1) lookup by node ID,
// page enumeration, sorted child traversal, and automatic expand-path calculation.
type KiwiDoc struct {
	ImportWarnings []string `json:"importWarnings,omitempty"`
	SchemaVersion  string
	FileVersion    uint32
	Nodes          []*KiwiNode
	Blobs          [][]byte
	ByID           map[string]*KiwiNode
	Children       map[string][]*KiwiNode
	Pages          []*KiwiNode
	childCounts    map[string]int
}

func (doc *KiwiDoc) childCount(id string) int {
	if doc.childCounts != nil {
		return doc.childCounts[id]
	}
	return len(doc.Children[id])
}

// DecodePixsoMessage unwraps framing/ZSTD and decodes a PixsoMsg using schema.
func DecodePixsoMessage(schema *KiwiSchema, raw []byte) (*KiwiMsg, error) {
	if schema == nil {
		var err error
		schema, err = DefaultKiwiSchema()
		if err != nil {
			return nil, err
		}
	}
	unwrapped, err := UnwrapPixsoFrame(raw)
	if err != nil {
		return nil, err
	}
	return schema.DecodePixsoMsg(unwrapped)
}

// DecodePixsoDoc unwraps, decodes, and indexes a full FIC_DOCUMENT / version binary.
func DecodePixsoDoc(schema *KiwiSchema, raw []byte) (*KiwiDoc, error) {
	if schema == nil {
		var err error
		schema, err = DefaultKiwiSchema()
		if err != nil {
			return nil, err
		}
	}
	msg, err := DecodePixsoMessage(schema, raw)
	if err != nil {
		return nil, err
	}
	return BuildKiwiDoc(schema.Version, msg), nil
}

// BuildKiwiDoc indexes nodes into ByID, Children (sorted by parentIndex.position descending),
// and Pages (visible non-internal CANVAS nodes plus Internal Only Canvas kept in ByID).
func BuildKiwiDoc(schemaVersion string, msg *KiwiMsg) *KiwiDoc {
	doc := &KiwiDoc{
		SchemaVersion: schemaVersion,
		FileVersion:   msg.FileVersion,
		Nodes:         msg.Nodes,
		Blobs:         msg.Blobs,
		ByID:          make(map[string]*KiwiNode, len(msg.Nodes)),
		Children:      make(map[string][]*KiwiNode, len(msg.Nodes)/4+16),
	}
	for _, n := range msg.Nodes {
		if n == nil || n.Phase == "REMOVED" {
			continue
		}
		doc.ByID[n.ID()] = n
		if n.HasParent {
			pid := n.ParentGUID.String()
			doc.Children[pid] = append(doc.Children[pid], n)
		}
		if n.Type == "CANVAS" && !n.InternalOnly {
			doc.Pages = append(doc.Pages, n)
		}
	}
	byPosition := func(left, right *KiwiNode) int {
		return strings.Compare(right.ParentPosition, left.ParentPosition)
	}
	for _, kids := range doc.Children {
		slices.SortStableFunc(kids, byPosition)
	}
	slices.SortStableFunc(doc.Pages, byPosition)
	return doc
}

// FindPage locates a CANVAS page by exact name, trimmed name, or node ID (e.g. "0:1").
func (d *KiwiDoc) FindPage(query string) *KiwiNode {
	q := strings.TrimSpace(query)
	if q == "" {
		if len(d.Pages) > 0 {
			return d.Pages[0]
		}
		return nil
	}
	// Match by exact ID first
	if n, ok := d.ByID[q]; ok && n.Type == "CANVAS" {
		return n
	}
	// Exact name match
	for _, p := range d.Pages {
		if p.Name == query {
			return p
		}
	}
	// Trimmed name match
	for _, p := range d.Pages {
		if strings.TrimSpace(p.Name) == q {
			return p
		}
	}
	return nil
}

// AncestorChain returns the chain of ancestors from the owning CANVAS down to nodeID's direct parent.
func (d *KiwiDoc) AncestorChain(nodeID string) (page *KiwiNode, expandPath []string) {
	curr := d.ByID[nodeID]
	if curr == nil {
		return nil, nil
	}
	seen := map[string]bool{nodeID: true}
	var rev []string
	for curr.HasParent {
		pid := curr.ParentGUID.String()
		if seen[pid] {
			break
		}
		seen[pid] = true
		p := d.ByID[pid]
		if p == nil {
			break
		}
		if p.Type == "CANVAS" {
			page = p
			break
		}
		if p.Type == "DOCUMENT" {
			break
		}
		rev = append(rev, pid)
		curr = p
	}
	expandPath = make([]string, len(rev))
	for i := range rev {
		expandPath[i] = rev[len(rev)-1-i]
	}
	return page, expandPath
}

// GlobalOrigin computes the node's canvas-space (globalLeft, globalTop) by summing ancestor transforms.
func (d *KiwiDoc) GlobalOrigin(nodeID string) (float64, float64) {
	curr := d.ByID[nodeID]
	if curr == nil {
		return 0, 0
	}
	var gx, gy float64
	seen := map[string]bool{}
	for curr != nil && curr.Type != "CANVAS" && curr.Type != "DOCUMENT" {
		id := curr.ID()
		if seen[id] {
			break
		}
		seen[id] = true
		if curr.Transform != nil {
			gx += curr.Transform.M02
			gy += curr.Transform.M12
		}
		if !curr.HasParent {
			break
		}
		curr = d.ByID[curr.ParentGUID.String()]
	}
	return gx, gy
}

// DecodePathBlob converts a Modao/Pixso binary path blob into an SVG path d string.
// Wire format (from 1820.a58ca223.js iC/iD): 0=Z, 1=M(2f32), 2=L(2f32), 3=Q(4f32), 4=C(6f32).
func DecodePathBlob(blob []byte) string {
	if len(blob) == 0 {
		return ""
	}
	var parts []string
	off := 0
	for off < len(blob) {
		op := blob[off]
		off++
		switch op {
		case 0:
			parts = append(parts, "Z")
		case 1, 2:
			if off+8 > len(blob) {
				return strings.Join(parts, " ")
			}
			cmd := "M"
			if op == 2 {
				cmd = "L"
			}
			x := math.Float32frombits(binary.LittleEndian.Uint32(blob[off : off+4]))
			y := math.Float32frombits(binary.LittleEndian.Uint32(blob[off+4 : off+8]))
			off += 8
			parts = append(parts, fmt.Sprintf("%s %.2f %.2f", cmd, x, y))
		case 3:
			if off+16 > len(blob) {
				return strings.Join(parts, " ")
			}
			x1 := math.Float32frombits(binary.LittleEndian.Uint32(blob[off : off+4]))
			y1 := math.Float32frombits(binary.LittleEndian.Uint32(blob[off+4 : off+8]))
			x2 := math.Float32frombits(binary.LittleEndian.Uint32(blob[off+8 : off+12]))
			y2 := math.Float32frombits(binary.LittleEndian.Uint32(blob[off+12 : off+16]))
			off += 16
			parts = append(parts, fmt.Sprintf("Q %.2f %.2f %.2f %.2f", x1, y1, x2, y2))
		case 4:
			if off+24 > len(blob) {
				return strings.Join(parts, " ")
			}
			x1 := math.Float32frombits(binary.LittleEndian.Uint32(blob[off : off+4]))
			y1 := math.Float32frombits(binary.LittleEndian.Uint32(blob[off+4 : off+8]))
			x2 := math.Float32frombits(binary.LittleEndian.Uint32(blob[off+8 : off+12]))
			y2 := math.Float32frombits(binary.LittleEndian.Uint32(blob[off+12 : off+16]))
			x3 := math.Float32frombits(binary.LittleEndian.Uint32(blob[off+16 : off+20]))
			y3 := math.Float32frombits(binary.LittleEndian.Uint32(blob[off+20 : off+24]))
			off += 24
			parts = append(parts, fmt.Sprintf("C %.2f %.2f %.2f %.2f %.2f %.2f", x1, y1, x2, y2, x3, y3))
		default:
			// Unknown opcode: ignore and continue (matches Modao JS decoder).
		}
	}
	return strings.Join(parts, " ")
}

// --- Schema-driven fast typed decoders ---

func (s *KiwiSchema) DecodePixsoMsg(data []byte) (*KiwiMsg, error) {
	return s.decodeMessage(data, nil)
}

func (s *KiwiSchema) decodeMessage(data []byte, offsets *[]int) (*KiwiMsg, error) {
	return s.decodeIndexedMessage(data, offsets, nil)
}

func (s *KiwiSchema) decodeIndexedMessage(data []byte, offsets *[]int, selection *nodeSelection) (*KiwiMsg, error) {
	def := s.ByName["PixsoMsg"]
	if def == nil {
		return nil, errors.New("Kiwi schema 缺少 PixsoMsg")
	}
	bb := NewKiwiByteBuffer(data)
	msg := &KiwiMsg{}
	for {
		id, err := bb.ReadVarUint()
		if err != nil {
			return nil, err
		}
		if id == 0 {
			return msg, nil
		}
		f, ok := def.ByVal[id]
		if !ok {
			return nil, fmt.Errorf("PixsoMsg 未知字段 id=%d", id)
		}
		switch f.Name {
		case "type":
			v, err := s.readEnum(bb, f.Type)
			if err != nil {
				return nil, err
			}
			msg.Type = v
		case "signalName":
			v, err := bb.ReadString()
			if err != nil {
				return nil, err
			}
			msg.SignalName = v
		case "signalPayload":
			v, err := bb.ReadString()
			if err != nil {
				return nil, err
			}
			msg.SignalPayload = v
		case "fileVersion":
			v, err := bb.ReadVarUint()
			if err != nil {
				return nil, err
			}
			msg.FileVersion = v
		case "pixsoNodes":
			n, err := bb.ReadVarUint()
			if err != nil {
				return nil, err
			}
			if int(n) > len(data)-bb.pos {
				return nil, ioErrBounds("pixsoNodes")
			}
			if selection != nil && bb.pos == selection.start {
				msg.Nodes = make([]*KiwiNode, 0, len(selection.positions))
				for _, pos := range selection.positions {
					bb.pos = pos
					node, err := s.decodeNode(bb)
					if err != nil {
						return nil, err
					}
					msg.Nodes = append(msg.Nodes, node)
				}
				bb.pos = selection.end
				continue
			}
			if offsets != nil {
				*offsets = make([]int, n+1)
				(*offsets)[0] = bb.pos
			}
			msg.Nodes = make([]*KiwiNode, 0, n)
			for i := uint32(0); i < n; i++ {
				node, err := s.decodeNode(bb)
				if err != nil {
					return nil, fmt.Errorf("解码 PixsoNode[%d] 失败：%w", i, err)
				}
				msg.Nodes = append(msg.Nodes, node)
				if offsets != nil {
					(*offsets)[i+1] = bb.pos
				}
			}
		case "blobs":
			n, err := bb.ReadVarUint()
			if err != nil {
				return nil, err
			}
			msg.Blobs = make([][]byte, 0, n)
			for i := uint32(0); i < n; i++ {
				blob, err := s.decodeBlob(bb)
				if err != nil {
					return nil, fmt.Errorf("解码 Blob[%d] 失败：%w", i, err)
				}
				msg.Blobs = append(msg.Blobs, blob)
			}
		default:
			if err := s.skipField(bb, f); err != nil {
				return nil, fmt.Errorf("跳过 PixsoMsg.%s 失败：%w", f.Name, err)
			}
		}
	}
}

func (s *KiwiSchema) readEnumDef(bb *KiwiByteBuffer, def *kiwiTypeDef) (string, error) {
	if def == nil || def.Kind != kiwiKindEnum {
		return "", errors.New("未知 Kiwi 枚举")
	}
	v, err := bb.ReadVarUint()
	if err != nil {
		return "", err
	}
	if int(v) < len(def.EnumSlice) {
		if name := def.EnumSlice[v]; name != "" {
			return name, nil
		}
	}
	if name, ok := def.EnumByVal[v]; ok {
		return name, nil
	}
	return strconv.FormatUint(uint64(v), 10), nil
}

func (s *KiwiSchema) readEnum(bb *KiwiByteBuffer, typeName string) (string, error) {
	def := s.ByName[typeName]
	if def == nil || def.Kind != kiwiKindEnum {
		return "", fmt.Errorf("未知 Kiwi 枚举 %q", typeName)
	}
	return s.readEnumDef(bb, def)
}

func (s *KiwiSchema) decodeBlob(bb *KiwiByteBuffer) ([]byte, error) {
	def := s.ByName["Blob"]
	if def == nil {
		return nil, errors.New("缺少 Blob 定义")
	}
	var out []byte
	if def.Kind == kiwiKindStruct {
		return bb.ReadByteArray()
	}
	for {
		id, err := bb.ReadVarUint()
		if err != nil {
			return nil, err
		}
		if id == 0 {
			return out, nil
		}
		f, ok := def.ByVal[id]
		if !ok {
			return nil, fmt.Errorf("Blob 未知字段 %d", id)
		}
		if f.Name == "bytes" && f.IsArray && f.Type == "byte" {
			out, err = bb.ReadByteArray()
			if err != nil {
				return nil, err
			}
		} else if err := s.skipField(bb, f); err != nil {
			return nil, err
		}
	}
}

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
			n, e := bb.ReadVarUint()
			if e != nil {
				return p, e
			}
			p.Stops = make([]KiwiColorStop, 0, n)
			for i := uint32(0); i < n; i++ {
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
			n, e := bb.ReadVarUint()
			if e != nil {
				return ov, e
			}
			ov.FillPaints = make([]KiwiPaint, 0, n)
			for i := uint32(0); i < n; i++ {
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
			n, e := bb.ReadVarUint()
			if e != nil {
				return td, e
			}
			td.CharacterStyleIDs = make([]int32, n)
			for i := uint32(0); i < n; i++ {
				td.CharacterStyleIDs[i], err = bb.ReadVarInt()
				if err != nil {
					return td, err
				}
			}
		case "styleOverrideTable":
			n, e := bb.ReadVarUint()
			if e != nil {
				return td, e
			}
			td.StyleOverrideTable = make([]KiwiTextStyleOverride, 0, n)
			for i := uint32(0); i < n; i++ {
				ov, e2 := s.decodeTextStyleOverride(bb, f.Type)
				if e2 != nil {
					return td, e2
				}
				td.StyleOverrideTable = append(td.StyleOverrideTable, ov)
			}
		case "fontMetaData":
			n, e := bb.ReadVarUint()
			if e != nil {
				return td, e
			}
			td.FontMetaData = make([]KiwiFontMetaData, 0, n)
			for i := uint32(0); i < n; i++ {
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

func (s *KiwiSchema) decodeSymbolData(bb *KiwiByteBuffer) (*KiwiSymbolData, error) {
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
			n, e := bb.ReadVarUint()
			if e != nil {
				return sd, e
			}
			sd.SymbolOverrides = make([]*KiwiNode, 0, n)
			for i := uint32(0); i < n; i++ {
				ov, e2 := s.decodeNode(bb)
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
			n, e := bb.ReadVarUint()
			if e != nil {
				return out, e
			}
			out = make([]KiwiGUID, 0, n)
			for i := uint32(0); i < n; i++ {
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

func (s *KiwiSchema) decodeNode(bb *KiwiByteBuffer) (*KiwiNode, error) {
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
			n, e := bb.ReadVarUint()
			if e != nil {
				return nil, e
			}
			node.Effects = make([]KiwiEffect, 0, n)
			for i := uint32(0); i < n; i++ {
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
			n, e := bb.ReadVarUint()
			if e != nil {
				return nil, e
			}
			node.FillGeometry = make([]KiwiPathRef, 0, n)
			for i := uint32(0); i < n; i++ {
				pr, e2 := s.decodePathRef(bb)
				if e2 != nil {
					return nil, e2
				}
				node.FillGeometry = append(node.FillGeometry, pr)
			}
		case "strokeGeometry":
			n, e := bb.ReadVarUint()
			if e != nil {
				return nil, e
			}
			node.StrokeGeometry = make([]KiwiPathRef, 0, n)
			for i := uint32(0); i < n; i++ {
				pr, e2 := s.decodePathRef(bb)
				if e2 != nil {
					return nil, e2
				}
				node.StrokeGeometry = append(node.StrokeGeometry, pr)
			}
		case "fillPaints":
			n, e := bb.ReadVarUint()
			if e != nil {
				return nil, e
			}
			node.FillPaints = make([]KiwiPaint, 0, n)
			for i := uint32(0); i < n; i++ {
				p, e2 := s.decodePaint(bb)
				if e2 != nil {
					return nil, e2
				}
				node.FillPaints = append(node.FillPaints, p)
			}
		case "strokePaints":
			n, e := bb.ReadVarUint()
			if e != nil {
				return nil, e
			}
			node.StrokePaints = make([]KiwiPaint, 0, n)
			for i := uint32(0); i < n; i++ {
				p, e2 := s.decodePaint(bb)
				if e2 != nil {
					return nil, e2
				}
				node.StrokePaints = append(node.StrokePaints, p)
			}
		case "backgroundPaints":
			n, e := bb.ReadVarUint()
			if e != nil {
				return nil, e
			}
			node.BackgroundPaints = make([]KiwiPaint, 0, n)
			for i := uint32(0); i < n; i++ {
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
			n, e := bb.ReadVarUint()
			if e != nil {
				return nil, e
			}
			node.DashPattern = make([]float64, n)
			for i := uint32(0); i < n; i++ {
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
			node.SymbolData, err = s.decodeSymbolData(bb)
		case "derivedSymbolData":
			n, e := bb.ReadVarUint()
			if e != nil {
				return nil, e
			}
			node.DerivedSymbolData = make([]*KiwiNode, 0, n)
			for i := uint32(0); i < n; i++ {
				d, e2 := s.decodeNode(bb)
				if e2 != nil {
					return nil, e2
				}
				node.DerivedSymbolData = append(node.DerivedSymbolData, d)
			}
		case "exportSettings":
			n, e := bb.ReadVarUint()
			if e != nil {
				return nil, e
			}
			node.ExportSettings = make([]KiwiExportSettings, 0, n)
			for i := uint32(0); i < n; i++ {
				es, e2 := s.decodeExportSettings(bb)
				if e2 != nil {
					return nil, e2
				}
				node.ExportSettings = append(node.ExportSettings, es)
			}
		case "inheritFillStyleID":
			node.InheritFillStyle, err = s.decodeGUID(bb)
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
