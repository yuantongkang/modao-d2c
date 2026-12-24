package modao

import (
	"image"
	"image/color"
	"math"
	"strconv"
	"strings"
	"sync"
	"unicode"

	"github.com/go-text/typesetting/di"
	tfont "github.com/go-text/typesetting/font"
	"github.com/go-text/typesetting/shaping"
	"golang.org/x/image/math/fixed"
)

type protoTextStyle struct {
	family        string
	weight        int
	size          int
	lineHeight    int
	align         int
	letterSpacing float64
	color         color.NRGBA
}

var protoFontBaseCache sync.Map

func protoSelectBaseFont(family string, weight int, text string) *tfont.Font {
	normalized := strings.ToLower(strings.TrimSpace(family))
	normalized = strings.NewReplacer(" ", "", "-", "", "_", "").Replace(normalized)
	if weight <= 0 {
		weight = 400
	}
	// Latin-only text in Arial/Roboto uses the matching system face when available;
	// mixed CJK text falls back to PingFang SC like the browser stack.
	latinOnly := true
	for _, r := range text {
		if r > 0x2e80 {
			latinOnly = false
			break
		}
	}
	if latinOnly && (strings.Contains(normalized, "arial") || strings.Contains(normalized, "roboto")) {
		path := "/System/Library/Fonts/Supplemental/Arial.ttf"
		if weight >= 600 {
			path = "/System/Library/Fonts/Supplemental/Arial Bold.ttf"
		}
		if base := protoFindFontInFile(path, "", weight); base != nil {
			return base
		}
	}
	region := "SC"
	switch {
	case strings.Contains(normalized, "pingfangtc"), strings.Contains(normalized, "harmonyos_sans_tc"):
		region = "TC"
	case strings.Contains(normalized, "pingfanghk"):
		region = "HK"
	}
	familyKey := "PingFang " + region
	key := familyKey + "|" + strconv.Itoa(weight)
	if cached, ok := protoFontBaseCache.Load(key); ok {
		return cached.(*tfont.Font)
	}
	var base *tfont.Font
	for _, path := range goTextSystemFontPaths() {
		if strings.HasSuffix(strings.ToLower(path), "pingfang.ttc") {
			base = protoFindFontInFile(path, familyKey, weight)
			if base != nil {
				break
			}
		}
	}
	if base == nil {
		for _, path := range goTextSystemFontPaths() {
			if fonts, err := parsedFonts.loadAll(path); err == nil && len(fonts) > 0 {
				base = fonts[0]
				break
			}
		}
	}
	if base != nil {
		protoFontBaseCache.Store(key, base)
	}
	return base
}

func protoFindFontInFile(path, family string, weight int) *tfont.Font {
	fonts, err := parsedFonts.loadAll(path)
	if err != nil || len(fonts) == 0 {
		return nil
	}
	want := int(clampTextWeight(weight))
	var best *tfont.Font
	bestDistance := math.MaxInt
	for _, candidate := range fonts {
		desc := candidate.Describe()
		if family != "" && !strings.EqualFold(strings.TrimSpace(desc.Family), family) {
			continue
		}
		distance := int(desc.Aspect.Weight) - want
		if distance < 0 {
			distance = -distance
		}
		if desc.Aspect.Style != 1 {
			distance += 1000
		}
		if distance < bestDistance {
			bestDistance = distance
			best = candidate
		}
	}
	return best
}

func protoTextFace(style protoTextStyle, text string, sizePx int) *tfont.Face {
	if sizePx <= 0 {
		return nil
	}
	base := protoSelectBaseFont(style.family, style.weight, text)
	if base == nil {
		return nil
	}
	face := tfont.NewFace(base)
	ppem := uint16(sizePx)
	if ppem == 0 {
		ppem = 1
	}
	face.SetPpem(ppem, ppem)
	return face
}

func drawProtoText(dst *image.NRGBA, text string, style protoTextStyle, rect image.Rectangle, scale float64) bool {
	if dst == nil || text == "" || rect.Empty() || scale <= 0 {
		return false
	}
	sizePx := max(1, int(math.Round(float64(style.size)*scale)))
	lineHeightPx := float64(style.lineHeight) * scale
	if lineHeightPx <= 0 {
		lineHeightPx = float64(sizePx) * 1.4
	}
	face := protoTextFace(style, text, sizePx)
	if face == nil {
		return false
	}
	var shaper shaping.HarfbuzzShaper
	lines := strings.Split(strings.ReplaceAll(text, "\r\n", "\n"), "\n")
	type protoTextLine struct {
		output shaping.Output
		width  float64
	}
	shaped := make([]protoTextLine, 0, len(lines))
	for _, line := range lines {
		runes := []rune(line)
		if len(runes) == 0 {
			shaped = append(shaped, protoTextLine{})
			continue
		}
		output := shaper.Shape(shaping.Input{
			Text:      runes,
			RunEnd:    len(runes),
			Direction: di.DirectionLTR,
			Face:      face,
			Size:      fixed.Int26_6(sizePx * 64),
		})
		if style.letterSpacing != 0 {
			extra := fixed.Int26_6(math.Round(style.letterSpacing * scale * 64))
			output.AddLetterSpacing(extra, true, true)
		}
		width := float64(output.Advance) / 64
		shaped = append(shaped, protoTextLine{output: output, width: width})
	}
	if len(shaped) == 0 {
		return false
	}
	paint := KiwiPaint{
		Type:       "SOLID",
		Visible:    true,
		HasVisible: true,
		Opacity:    1,
		HasOpacity: true,
		Color: &KiwiColor{
			R: float64(style.color.R) / 255,
			G: float64(style.color.G) / 255,
			B: float64(style.color.B) / 255,
			A: float64(style.color.A) / 255,
		},
	}
	centerY := float64(rect.Min.Y) + float64(rect.Dy())/2
	blockHeight := float64(len(shaped)) * lineHeightPx
	// Sketch text boxes vertically center the first baseline inside the line box.
	firstBaseline := centerY - blockHeight/2 + (lineHeightPx-float64(sizePx))/2 + float64(sizePx)*0.87
	drawn := false
	for index, line := range shaped {
		if line.output.Face == nil {
			continue
		}
		x := float64(rect.Min.X)
		switch style.align {
		case 1:
			x += (float64(rect.Dx()) - line.width) / 2
		case 2:
			x += float64(rect.Dx()) - line.width
		}
		baseline := firstBaseline + float64(index)*lineHeightPx
		if err := drawShapedOutput(dst, line.output, x, baseline, []KiwiPaint{paint}, &KiwiNode{}, 1, 1, glyphSampling{grid: 1, levels: 255, regular: true}); err == nil {
			drawn = true
		}
	}
	return drawn
}

func parseProtoCSSColor(raw string) (color.NRGBA, bool) {
	value := strings.TrimSpace(raw)
	value = strings.Trim(value, `"'`)
	if value == "" {
		return color.NRGBA{}, false
	}
	lower := strings.ToLower(value)
	switch lower {
	case "black":
		return color.NRGBA{A: 255}, true
	case "white":
		return color.NRGBA{R: 255, G: 255, B: 255, A: 255}, true
	case "transparent", "none", "unset":
		return color.NRGBA{}, false
	}
	if strings.HasPrefix(lower, "#") {
		hex := strings.TrimPrefix(lower, "#")
		switch len(hex) {
		case 3:
			r, errR := strconv.ParseUint(hex[:1]+hex[:1], 16, 8)
			g, errG := strconv.ParseUint(hex[1:2]+hex[1:2], 16, 8)
			b, errB := strconv.ParseUint(hex[2:3]+hex[2:3], 16, 8)
			if errR == nil && errG == nil && errB == nil {
				return color.NRGBA{R: uint8(r), G: uint8(g), B: uint8(b), A: 255}, true
			}
		case 6:
			v, err := strconv.ParseUint(hex, 16, 32)
			if err == nil {
				return color.NRGBA{R: uint8(v >> 16), G: uint8(v >> 8), B: uint8(v), A: 255}, true
			}
		case 8:
			v, err := strconv.ParseUint(hex, 16, 64)
			if err == nil {
				return color.NRGBA{R: uint8(v >> 24), G: uint8(v >> 16), B: uint8(v >> 8), A: uint8(v)}, true
			}
		}
		return color.NRGBA{}, false
	}
	if strings.HasPrefix(lower, "rgb(") || strings.HasPrefix(lower, "rgba(") {
		start := strings.IndexByte(lower, '(')
		end := strings.LastIndexByte(lower, ')')
		if start < 0 || end <= start {
			return color.NRGBA{}, false
		}
		parts := strings.FieldsFunc(lower[start+1:end], func(r rune) bool {
			return r == ',' || unicode.IsSpace(r) || r == '/'
		})
		if len(parts) < 3 {
			return color.NRGBA{}, false
		}
		channel := func(token string) (uint8, bool) {
			if strings.HasSuffix(token, "%") {
				v, err := strconv.ParseFloat(strings.TrimSuffix(token, "%"), 64)
				if err != nil {
					return 0, false
				}
				return uint8(math.Round(math.Max(0, math.Min(100, v)) * 2.55)), true
			}
			v, err := strconv.ParseFloat(token, 64)
			if err != nil {
				return 0, false
			}
			return uint8(math.Round(math.Max(0, math.Min(255, v)))), true
		}
		r, okR := channel(parts[0])
		g, okG := channel(parts[1])
		b, okB := channel(parts[2])
		if !okR || !okG || !okB {
			return color.NRGBA{}, false
		}
		alpha := uint8(255)
		if len(parts) >= 4 {
			v, err := strconv.ParseFloat(parts[3], 64)
			if err == nil {
				if v > 1 {
					v = math.Min(1, v/255)
				}
				alpha = uint8(math.Round(math.Max(0, math.Min(1, v)) * 255))
			}
		}
		return color.NRGBA{R: r, G: g, B: b, A: alpha}, true
	}
	if v, err := strconv.ParseUint(lower, 10, 32); err == nil {
		return color.NRGBA{R: uint8(v >> 24), G: uint8(v >> 16), B: uint8(v >> 8), A: uint8(v)}, true
	}
	if v, ok := protoNumber(value); ok && len(value) == 5 && v <= 0xffffffff {
		return color.NRGBA{R: uint8(v >> 24), G: uint8(v >> 16), B: uint8(v >> 8), A: uint8(v)}, true
	}
	return color.NRGBA{}, false
}
