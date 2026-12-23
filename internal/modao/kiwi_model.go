package modao

import "github.com/yuantongkang/modao-d2c/internal/design"

// Keep existing consumers source compatible with the independent design model.
type (
	KiwiGUID              = design.KiwiGUID
	KiwiVec2              = design.KiwiVec2
	KiwiMatrix            = design.KiwiMatrix
	KiwiColor             = design.KiwiColor
	KiwiColorStop         = design.KiwiColorStop
	KiwiImageRef          = design.KiwiImageRef
	KiwiPaintFilter       = design.KiwiPaintFilter
	KiwiPaint             = design.KiwiPaint
	KiwiEffect            = design.KiwiEffect
	KiwiPathRef           = design.KiwiPathRef
	KiwiFontName          = design.KiwiFontName
	KiwiFontMetaData      = design.KiwiFontMetaData
	KiwiNumber            = design.KiwiNumber
	KiwiTextStyleOverride = design.KiwiTextStyleOverride
	KiwiTextData          = design.KiwiTextData
	KiwiSymbolData        = design.KiwiSymbolData
	KiwiArcData           = design.KiwiArcData
	KiwiExportSettings    = design.KiwiExportSettings
	KiwiNode              = design.KiwiNode
	KiwiMsg               = design.KiwiMsg
)
