package design

import (
	"strconv"
)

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

// IsUnset 判断未设置样式引用：Kiwi 同时使用 0:0 与 0xFFFFFFFF:0xFFFFFFFF 作为空引用哨兵。
func (g KiwiGUID) IsUnset() bool {
	return g.IsZero() || (g.SessionID == ^uint32(0) && g.LocalID == ^uint32(0))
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
	Type                 string      `json:"type"`
	Color                *KiwiColor  `json:"color,omitempty"`
	Offset               *KiwiVec2   `json:"offset,omitempty"`
	Radius               float64     `json:"radius"`
	Visible              bool        `json:"visible"`
	HasVisible           bool        `json:"-"`
	BlendMode            string      `json:"blendMode,omitempty"`
	Spread               float64     `json:"spread"`
	ShowShadowBehindNode bool        `json:"showShadowBehindNode"`
	Saturation           float64     `json:"saturation"`
	BlurOpType           string      `json:"blurOpType,omitempty"`
	RefractionRadius     float64     `json:"refractionRadius,omitempty"`
	SpecularAngle        float64     `json:"specularAngle,omitempty"`
	SpecularIntensity    float64     `json:"specularIntensity,omitempty"`
	ChromaticAberration  float64     `json:"chromaticAberration,omitempty"`
	RefractionIntensity  float64     `json:"refractionIntensity,omitempty"`
	Brightness           float64     `json:"brightness,omitempty"`
	UniformLight         bool        `json:"uniformLight,omitempty"`
	StartRadius          float64     `json:"startRadius,omitempty"`
	Transform            *KiwiMatrix `json:"transform,omitempty"`
	BevelSize            float64     `json:"bevelSize,omitempty"`
	NoiseSize            *KiwiVec2   `json:"noiseSize,omitempty"`
	Density              float64     `json:"density,omitempty"`
	NoiseType            string      `json:"noiseType,omitempty"`
	Opacity              float64     `json:"opacity,omitempty"`
	SecondaryColor       *KiwiColor  `json:"secondaryColor,omitempty"`
	ClipToShape          bool        `json:"clipToShape,omitempty"`
	Seed                 int32       `json:"seed,omitempty"`
	IsImpact             bool        `json:"isImpact,omitempty"`
	SamplingRange        float64     `json:"samplingRange,omitempty"`
	Splay                float64     `json:"splay,omitempty"`
	IsConvex             bool        `json:"isConvex,omitempty"`
	Center               *KiwiVec2   `json:"center,omitempty"`
	MotionAngle          float64     `json:"motionAngle,omitempty"`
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

	SymbolData             *KiwiSymbolData
	DerivedSymbolData      []*KiwiNode
	ExportSettings         []KiwiExportSettings
	InheritFillStyle       KiwiGUID
	InheritEffectStyle     KiwiGUID
	InheritStrokeStyle     KiwiGUID
	InheritBackgroundStyle KiwiGUID
	InheritTextStyle       KiwiGUID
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
