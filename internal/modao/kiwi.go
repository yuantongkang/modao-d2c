package modao

import (
	_ "embed"
	"sync"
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
