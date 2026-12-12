package modao

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"image"
	"image/color"
	"image/draw"
	_ "image/jpeg"
	_ "image/png"
	"math"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"sync"
	"unicode"
	"unicode/utf16"

	"github.com/go-text/typesetting/di"
	tfont "github.com/go-text/typesetting/font"
	ot "github.com/go-text/typesetting/font/opentype"
	"github.com/go-text/typesetting/fontscan"
	"github.com/go-text/typesetting/language"
	"github.com/go-text/typesetting/shaping"
	ximage "golang.org/x/image/draw"
	"golang.org/x/image/math/fixed"
	"golang.org/x/image/vector"
)

const (
	goTextMaxPixels = 16_777_216
	goTextMaxGlyphs = 200_000
)

type goTextFontKey struct {
	path   string
	weight int
	style  string
}

// goFontCache is shared by a scene. Its zero value is ready for use.
type goFontCache struct {
	mu    sync.Mutex
	faces map[goTextFontKey]*tfont.Face
	files map[string]*tfont.Face
	paths map[string]string
}

type goTextQuietLogger struct{}

func (goTextQuietLogger) Printf(string, ...any) {}

type goTextStyle struct {
	fontName      KiwiFontName
	fontSize      float64
	fontWeight    int
	letterSpacing fixed.Int26_6
	lineHeight    float64
	hasLineHeight bool
	paintKey      string
	decoration    string
	textCase      string
}

type goTextRun struct {
	start int
	end   int
	style goTextStyle
}

type goTextLine struct {
	start    int
	runs     shaping.Line
	height   float64
	baseline float64
}

// renderText shapes and rasterizes one Modao text node into a local alpha canvas.
// Node opacity is intentionally not applied; the scene compositor owns layer opacity.
func (scene *kiwiScene) renderText(ctx context.Context, node *KiwiNode) (*image.NRGBA, error) {
	if scene == nil || node == nil || node.TextData == nil {
		return nil, errors.New("文字节点为空")
	}
	if scene.scale <= 0 || math.IsNaN(scene.scale) || math.IsInf(scene.scale, 0) {
		return nil, errors.New("文字渲染倍率无效")
	}
	if node.Size == nil || node.Size.X <= 0 || node.Size.Y <= 0 {
		return nil, errors.New("文字节点缺少有效尺寸")
	}
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	width := int(math.Round(node.Size.X * scene.scale))
	height := int(math.Round(node.Size.Y * scene.scale))
	if width <= 0 || height <= 0 || width > 32768 || height > 32768 || int64(width)*int64(height) > goTextMaxPixels {
		return nil, fmt.Errorf("文字画布尺寸无效或过大：%dx%d", width, height)
	}

	scene.fonts.mu.Lock()
	defer scene.fonts.mu.Unlock()
	scene.fonts.init()

	styledRunes, styles, err := textStyledRunes(node)
	if err != nil {
		return nil, err
	}
	if len(styledRunes) == 0 {
		return image.NewNRGBA(image.Rect(0, 0, width, height)), nil
	}
	runs := splitTextStyleRuns(styles)
	fontMaps, err := scene.textFontMaps(ctx, node, runs)
	if err != nil {
		return nil, err
	}

	paragraphs := splitTextParagraphs(styledRunes)
	lines, _, err := scene.layoutTextParagraphs(ctx, node, styledRunes, paragraphs, styles, runs, fontMaps)
	if err != nil {
		return nil, err
	}
	if len(lines) == 0 {
		return image.NewNRGBA(image.Rect(0, 0, width, height)), nil
	}

	canvas := image.NewNRGBA(image.Rect(0, 0, width, height))
	verticalOffset := textVerticalOffset(node.TextAlignVertical, float64(height), textLinesHeight(lines))
	for _, line := range lines {
		if err := ctx.Err(); err != nil {
			return nil, err
		}
		baseline := verticalOffset + line.baseline + (line.height-scene.textNaturalLineHeight(line))/2
		if err := drawTextLine(canvas, line, node, styles, baseline, scene.scale); err != nil {
			return nil, err
		}
		verticalOffset += line.height
	}
	return canvas, nil
}

func (cache *goFontCache) init() {
	if cache.faces == nil {
		cache.faces = make(map[goTextFontKey]*tfont.Face)
	}
	if cache.files == nil {
		cache.files = make(map[string]*tfont.Face)
	}
	if cache.paths == nil {
		cache.paths = make(map[string]string)
	}
}

func textStyledRunes(node *KiwiNode) ([]rune, []goTextStyle, error) {
	base, err := textBaseStyle(node)
	if err != nil {
		return nil, nil, err
	}
	runes := []rune(node.TextData.Characters)
	if len(runes) == 0 {
		return nil, nil, nil
	}
	if len(runes) > goTextMaxGlyphs {
		return nil, nil, fmt.Errorf("文字字符数量过多：%d", len(runes))
	}
	overrides := make(map[int32]KiwiTextStyleOverride, len(node.TextData.StyleOverrideTable))
	for _, override := range node.TextData.StyleOverrideTable {
		overrides[override.StyleID] = override
	}
	styles := make([]goTextStyle, len(runes))
	unitIndex := 0
	for index, value := range runes {
		styleID := int32(0)
		if unitIndex < len(node.TextData.CharacterStyleIDs) {
			styleID = node.TextData.CharacterStyleIDs[unitIndex]
		}
		styles[index] = mergeTextStyle(base, overrides[styleID], node)
		if !textFinite(styles[index].fontSize) || styles[index].fontSize <= 0 || styles[index].fontSize > 512 {
			return nil, nil, errors.New("文字样式字号无效")
		}
		if styles[index].hasLineHeight && (!textFinite(styles[index].lineHeight) || styles[index].lineHeight > 4096) {
			return nil, nil, errors.New("文字样式行高无效")
		}
		if width := utf16.RuneLen(value); width > 0 {
			unitIndex += width
		} else {
			unitIndex++
		}
	}
	for index, value := range runes {
		runes[index] = applyTextCase(value, styles[index].textCase)
	}
	return runes, styles, nil
}

func textBaseStyle(node *KiwiNode) (goTextStyle, error) {
	style := goTextStyle{
		fontSize:   node.FontSize,
		fontWeight: nodeTextWeight(node),
		paintKey:   textPaintsKey(node.FillPaints),
		decoration: node.TextDecoration,
		textCase:   node.TextCase,
	}
	if node.FontName != nil {
		style.fontName = *node.FontName
	}
	if style.fontSize <= 0 {
		style.fontSize = 14
	}
	if !textFinite(style.fontSize) || style.fontSize > 512 {
		return goTextStyle{}, errors.New("文字字号无效")
	}
	if node.LetterSpacing != nil {
		style.letterSpacing = textFixedSpacing(node.LetterSpacing, style.fontSize)
	}
	if node.LineHeight != nil {
		style.lineHeight, style.hasLineHeight = textLineHeight(node.LineHeight, style.fontSize)
	}
	return style, nil
}

func mergeTextStyle(base goTextStyle, override KiwiTextStyleOverride, node *KiwiNode) goTextStyle {
	style := base
	if override.FontName != nil {
		style.fontName = *override.FontName
	}
	if override.FontSize > 0 {
		style.fontSize = override.FontSize
	}
	if override.LetterSpacing != nil {
		style.letterSpacing = textFixedSpacing(override.LetterSpacing, style.fontSize)
	}
	if override.LineHeight != nil {
		style.lineHeight, style.hasLineHeight = textLineHeight(override.LineHeight, style.fontSize)
	}
	if len(override.FillPaints) > 0 {
		style.paintKey = textPaintsKey(override.FillPaints)
	}
	if override.TextDecoration != "" {
		style.decoration = override.TextDecoration
	}
	if override.TextCase != "" {
		style.textCase = override.TextCase
	}
	if style.paintKey == "" && node.BackgroundColor != nil {
		background := []KiwiPaint{{Type: "SOLID", Color: node.BackgroundColor, Visible: true, HasVisible: true, Opacity: 1, HasOpacity: true}}
		style.paintKey = textPaintsKey(background)
	}
	return style
}

func splitTextStyleRuns(styles []goTextStyle) []goTextRun {
	if len(styles) == 0 {
		return nil
	}
	var runs []goTextRun
	start := 0
	for index := 1; index <= len(styles); index++ {
		if index < len(styles) && sameTextStyle(styles[start], styles[index]) {
			continue
		}
		runs = append(runs, goTextRun{start: start, end: index, style: styles[start]})
		start = index
	}
	return runs
}

func sameTextStyle(left, right goTextStyle) bool {
	return left.fontName == right.fontName &&
		left.fontSize == right.fontSize &&
		left.fontWeight == right.fontWeight &&
		left.letterSpacing == right.letterSpacing &&
		left.lineHeight == right.lineHeight &&
		left.hasLineHeight == right.hasLineHeight &&
		left.decoration == right.decoration &&
		left.paintKey == right.paintKey
}

func keyTextStyle(style goTextStyle) string {
	return fmt.Sprintf("%s|%s|%g|%d|%d|%g|%t|%s|%s",
		style.fontName.Family,
		style.fontName.Style,
		style.fontSize,
		style.fontWeight,
		style.letterSpacing,
		style.lineHeight,
		style.hasLineHeight,
		style.decoration,
		style.paintKey,
	)
}

func textPaintsKey(paints []KiwiPaint) string {
	var builder strings.Builder
	for _, paint := range paints {
		fmt.Fprintf(&builder, "%s:%v:%g;", paint.Type, paint.Visible, paint.Opacity)
		if paint.Color != nil {
			fmt.Fprintf(&builder, "%.6g,%.6g,%.6g,%.6g;", paint.Color.R, paint.Color.G, paint.Color.B, paint.Color.A)
		}
		for _, stop := range paint.Stops {
			fmt.Fprintf(&builder, "%g:%.6g,%.6g,%.6g,%.6g;", stop.Position, stop.Color.R, stop.Color.G, stop.Color.B, stop.Color.A)
		}
	}
	return builder.String()
}

type goTextParagraph struct {
	start int
	end   int
}

func splitTextParagraphs(runes []rune) []goTextParagraph {
	var paragraphs []goTextParagraph
	start := 0
	for index, value := range runes {
		if value == '\n' {
			paragraphs = append(paragraphs, goTextParagraph{start: start, end: index})
			start = index + 1
		}
	}
	paragraphs = append(paragraphs, goTextParagraph{start: start, end: len(runes)})
	return paragraphs
}

func (scene *kiwiScene) textFontMaps(ctx context.Context, node *KiwiNode, runs []goTextRun) (map[string]*fontscan.FontMap, error) {
	paths, hints := scene.textFontSources(ctx, node)
	maps := make(map[string]*fontscan.FontMap)
	for _, run := range runs {
		key := keyTextStyle(run.style)
		if _, exists := maps[key]; exists {
			continue
		}
		fontMap := fontscan.NewFontMap(goTextQuietLogger{})
		families := append([]string{run.style.fontName.Family}, hints...)
		families = compactTextFamilies(families)
		loaded := false
		for _, source := range prioritizeTextFontSources(paths, families) {
			faces, err := scene.fonts.cachedTextFaces(source.path, run.style.fontWeight, run.style.fontName.Style)
			if err != nil {
				continue
			}
			for index, face := range faces {
				loaded = true
				description := face.Describe()
				description.Aspect.Weight = tfont.Weight(clampTextWeight(run.style.fontWeight))
				description.Aspect.Style = textFontStyle(run.style.fontName.Style)
				location := fontscan.Location{File: source.path, Index: uint16(index)}
				if len(source.families) == 0 {
					fontMap.AddFace(face, location, description)
					continue
				}
				for family := range source.families {
					alias := description
					alias.Family = family
					fontMap.AddFace(face, location, alias)
				}
			}
		}
		if !loaded {
			return nil, fmt.Errorf("%w：没有可用的本机或缓存字体", ErrGoRenderUnsupported)
		}
		fontMap.SetQuery(fontscan.Query{
			Families: families,
			Aspect: tfont.Aspect{
				Style:  textFontStyle(run.style.fontName.Style),
				Weight: tfont.Weight(clampTextWeight(run.style.fontWeight)),
			},
		})
		if err := ctx.Err(); err != nil {
			return nil, err
		}
		maps[key] = fontMap
	}
	return maps, nil
}

func prioritizeTextFontSources(sources []goTextFontSource, families []string) []goTextFontSource {
	ordered := make([]goTextFontSource, 0, len(sources))
	used := make(map[string]bool, len(sources))
	for _, family := range families {
		key := textFamilyKey(family)
		for _, source := range sources {
			if used[source.path] {
				continue
			}
			matched := source.families[family]
			if !matched && key != "" {
				matched = strings.Contains(textFamilyKey(filepath.Base(source.path)), key)
			}
			if matched {
				ordered = append(ordered, source)
				used[source.path] = true
			}
		}
	}
	for _, source := range sources {
		if !used[source.path] {
			ordered = append(ordered, source)
		}
	}
	return ordered
}

func textFamilyKey(value string) string {
	value = strings.ToLower(strings.TrimSpace(value))
	return strings.NewReplacer(" ", "", "-", "", "_", "").Replace(value)
}

type goTextFontSource struct {
	path     string
	families map[string]bool
}

func (scene *kiwiScene) textFontSources(ctx context.Context, node *KiwiNode) ([]goTextFontSource, []string) {
	var sources []goTextFontSource
	index := make(map[string]int)
	add := func(path string, families ...string) {
		path = strings.TrimSpace(path)
		if path == "" {
			return
		}
		if info, err := os.Stat(path); err != nil || !info.Mode().IsRegular() {
			return
		}
		position, exists := index[path]
		if !exists {
			position = len(sources)
			index[path] = position
			sources = append(sources, goTextFontSource{path: path, families: make(map[string]bool)})
		}
		for _, family := range families {
			family = strings.TrimSpace(family)
			if family != "" {
				sources[position].families[family] = true
			}
		}
	}
	for family, path := range scene.fonts.paths {
		add(path, family)
	}
	for _, metadata := range node.TextData.FontMetaData {
		for _, fontID := range []string{metadata.FontDigest, metadata.Key.Postscript} {
			if cached, ok := EnsureCachedFont(ctx, scene.config, fontID, scene.offline); ok {
				add(cached, metadata.Key.Family)
				break
			}
		}
	}
	if node.FontName != nil {
		if cached, ok := EnsureCachedFont(ctx, scene.config, node.FontName.Postscript, scene.offline); ok {
			add(cached, node.FontName.Family)
		}
	}
	defaults := EnsureDefaultFonts(ctx, scene.config, scene.offline)
	add(defaults.DefaultPath)
	add(defaults.UIPath)
	for _, path := range goTextSystemFontPaths() {
		add(path)
	}
	hints := []string{"HarmonyOS Sans SC", "Noto Sans SC", "PingFang SC", "Inter", "Arial Unicode MS", "DejaVu Sans"}
	type hintedFont struct {
		family string
		weight int
	}
	hintedWeights := make(map[hintedFont]bool)
	metadataWeight := func(family string, weight int) {
		if weight <= 0 {
			return
		}
		style := map[int]string{100: "thin", 200: "extralight", 300: "light", 400: "regular", 500: "medium", 600: "semibold", 700: "bold", 800: "extrabold", 900: "black"}[weight]
		if style == "" {
			return
		}
		for _, entry := range loadWebFontCatalog().byFamily[strings.ToLower(strings.TrimSpace(family))] {
			name := textFamilyKey(entry.BaseName)
			if strings.HasPrefix(name, textFamilyKey(family)+style) {
				if cached, ok := EnsureCachedFont(ctx, scene.config, entry.SHA1, scene.offline); ok {
					add(cached, family)
				}
				break
			}
		}
	}
	for _, metadata := range node.TextData.FontMetaData {
		hints = append(hints, metadata.Key.Family)
		key := hintedFont{family: metadata.Key.Family, weight: int(metadata.FontWeight)}
		if hintedWeights[key] || metadata.FontWeight <= 0 {
			continue
		}
		hintedWeights[key] = true
		metadataWeight(metadata.Key.Family, int(metadata.FontWeight))
	}
	if node.FontName != nil {
		hints = append(hints, node.FontName.Family)
		metadataWeight(node.FontName.Family, nodeTextWeight(node))
	}
	return sources, compactTextFamilies(hints)
}

func (cache *goFontCache) cachedTextFaces(path string, weight int, style string) ([]*tfont.Face, error) {
	cache.init()
	base := cache.files[path]
	if base == nil {
		file, err := os.Open(path)
		if err != nil {
			return nil, err
		}
		faces, parseErr := tfont.ParseTTC(file)
		_ = file.Close()
		if parseErr != nil {
			file, err = os.Open(path)
			if err != nil {
				return nil, err
			}
			face, singleErr := tfont.ParseTTF(file)
			_ = file.Close()
			if singleErr != nil {
				return nil, parseErr
			}
			faces = []*tfont.Face{face}
		}
		for _, face := range faces {
			if face != nil && face.Font != nil {
				base = face
				break
			}
		}
		if base == nil {
			return nil, errors.New("字体文件不含可用字形")
		}
		cache.files[path] = base
	}
	key := goTextFontKey{path: path, weight: int(clampTextWeight(weight)), style: strings.ToLower(strings.TrimSpace(style))}
	if cached := cache.faces[key]; cached != nil {
		return []*tfont.Face{cached}, nil
	}
	face := tfont.NewFace(base.Font)
	face.SetVariations([]tfont.Variation{{Tag: ot.MustNewTag("wght"), Value: clampTextWeight(weight)}})
	cache.faces[key] = face
	return []*tfont.Face{face}, nil
}

func (scene *kiwiScene) layoutTextParagraphs(
	ctx context.Context,
	node *KiwiNode,
	text []rune,
	paragraphs []goTextParagraph,
	styles []goTextStyle,
	styleRuns []goTextRun,
	fontMaps map[string]*fontscan.FontMap,
) ([]goTextLine, bool, error) {
	maxWidth := textFixed(node.Size.X * scene.scale)
	allLines := make([]goTextLine, 0, len(paragraphs))
	remaining := int(node.MaxLines)
	limitedLines := remaining > 0
	truncatedAny := false
	for paragraphIndex, paragraph := range paragraphs {
		if err := ctx.Err(); err != nil {
			return nil, false, err
		}
		if limitedLines && remaining == 0 {
			break
		}
		paragraphRunes := text[paragraph.start:paragraph.end]
		outputs, err := scene.shapeTextParagraph(paragraphRunes, paragraph.start, styleRuns, fontMaps)
		if err != nil {
			return nil, false, err
		}
		config := shaping.WrapConfig{Direction: textDirection(paragraphRunes), BreakPolicy: shaping.WhenNecessary}
		if config.Direction.IsVertical() {
			return nil, false, errors.New("暂不支持竖排文字")
		}
		if limitedLines {
			config.TruncateAfterLines = remaining
			config.TextContinues = paragraphIndex < len(paragraphs)-1
			if truncator, ok := scene.textEllipsis(node, outputs, fontMaps); ok {
				config.Truncator = truncator
			}
		}
		wrapper := &shaping.LineWrapper{}
		lines, truncated := wrapper.WrapParagraphF(config, maxWidth, paragraphRunes, shaping.NewSliceIterator(outputs))
		if truncated > 0 {
			truncatedAny = true
		}
		if len(lines) == 0 {
			line := goTextLine{height: scene.textLineHeight(node.Size.Y, paragraphRunes, styles, paragraph.start, paragraph.end)}
			line.baseline = line.height * 0.82
			allLines = append(allLines, line)
		} else {
			for _, line := range lines {
				allLines = append(allLines, goTextLine{
					start:    paragraph.start,
					runs:     line,
					height:   scene.textLineHeightForRuns(node, line, styles, paragraph.start),
					baseline: scene.textBaseline(line),
				})
			}
		}
		if limitedLines {
			remaining -= max(1, len(lines))
			if remaining < 0 {
				remaining = 0
			}
		}
		if paragraphIndex < len(paragraphs)-1 && node.ParagraphSpacing > 0 {
			allLines[len(allLines)-1].height += node.ParagraphSpacing * scene.scale
		}
	}
	return allLines, truncatedAny, nil
}

func (scene *kiwiScene) shapeTextParagraph(paragraph []rune, globalStart int, styleRuns []goTextRun, fontMaps map[string]*fontscan.FontMap) ([]shaping.Output, error) {
	direction := textDirection(paragraph)
	languageTag := language.NewLanguage("zh-CN")
	var outputs []shaping.Output
	for _, run := range styleRuns {
		start := max(run.start-globalStart, 0)
		end := min(run.end-globalStart, len(paragraph))
		if start >= end {
			continue
		}
		fontMap := fontMaps[keyTextStyle(run.style)]
		if fontMap == nil || run.style.fontSize <= 0 {
			return nil, errors.New("文字样式缺少可用字体")
		}
		var segmenter shaping.Segmenter
		inputs := segmenter.Split(shaping.Input{
			Text:      paragraph,
			RunStart:  start,
			RunEnd:    end,
			Direction: direction,
			Size:      textFixed(run.style.fontSize * scene.scale),
			Language:  languageTag,
		}, fontMap)
		var shaper shaping.HarfbuzzShaper
		for _, input := range inputs {
			if input.Face != nil {
				ppem := input.Size / 64
				if ppem > 0 {
					input.Face.SetPpem(clampTextPpem(ppem), clampTextPpem(ppem))
				}
			}
			output := shaper.Shape(input)
			letterSpacing := fixed.Int26_6(float64(run.style.letterSpacing) * scene.scale)
			output.AddLetterSpacing(letterSpacing, start == 0, end == len(paragraph))
			outputs = append(outputs, output)
		}
	}
	if len(outputs) > goTextMaxGlyphs {
		return nil, fmt.Errorf("文字字形数量过多：%d", len(outputs))
	}
	return outputs, nil
}

func (scene *kiwiScene) textEllipsis(node *KiwiNode, outputs []shaping.Output, maps map[string]*fontscan.FontMap) (shaping.Output, bool) {
	if len(outputs) == 0 || node.MaxLines == 0 {
		return shaping.Output{}, false
	}
	base := outputs[len(outputs)-1]
	fontMap := maps[keyTextStyle(textStyleForOutput(node, base))]
	if fontMap == nil {
		return shaping.Output{}, false
	}
	var segmenter shaping.Segmenter
	inputs := segmenter.Split(shaping.Input{
		Text:      []rune("…"),
		RunEnd:    1,
		Direction: base.Direction,
		Size:      base.Size,
		Language:  language.NewLanguage("zh-CN"),
	}, fontMap)
	if len(inputs) == 0 {
		return shaping.Output{}, false
	}
	var shaper shaping.HarfbuzzShaper
	return shaper.Shape(inputs[0]), true
}

func textStyleForOutput(node *KiwiNode, output shaping.Output) goTextStyle {
	style, _ := textBaseStyle(node)
	if node.TextData == nil || len(node.TextData.CharacterStyleIDs) == 0 {
		return style
	}
	offset := output.Runes.Offset
	if offset >= 0 && offset < len(node.TextData.CharacterStyleIDs) {
		styleID := node.TextData.CharacterStyleIDs[offset]
		for _, override := range node.TextData.StyleOverrideTable {
			if override.StyleID == styleID {
				return mergeTextStyle(style, override, node)
			}
		}
	}
	return style
}

func (scene *kiwiScene) textLineHeight(canvasHeight float64, paragraph []rune, styles []goTextStyle, start, end int) float64 {
	height := 0.0
	for index := start; index < end && index < len(styles); index++ {
		style := styles[index]
		lineHeight := style.fontSize * 1.2 * scene.scale
		if style.hasLineHeight {
			lineHeight = style.lineHeight * scene.scale
		}
		if lineHeight > height {
			height = lineHeight
		}
	}
	if height <= 0 {
		height = math.Max(scene.scale, canvasHeight*0.1)
	}
	return height
}

func (scene *kiwiScene) textLineHeightForRuns(node *KiwiNode, line shaping.Line, styles []goTextStyle, globalStart int) float64 {
	height := 0.0
	for _, output := range line {
		styleIndex := min(globalStart+output.Runes.Offset, len(styles)-1)
		if styleIndex >= 0 && styleIndex < len(styles) {
			style := styles[styleIndex]
			lineHeight := style.fontSize * 1.2 * scene.scale
			if style.hasLineHeight {
				lineHeight = style.lineHeight * scene.scale
			}
			if lineHeight > height {
				height = lineHeight
			}
		}
	}
	if height <= 0 {
		return scene.textLineHeight(node.Size.Y, nil, nil, 0, 0)
	}
	return height
}

func (scene *kiwiScene) textBaseline(line shaping.Line) float64 {
	ascent := fixed.Int26_6(0)
	for _, output := range line {
		if output.LineBounds.Ascent > ascent {
			ascent = output.LineBounds.Ascent
		}
	}
	if ascent <= 0 {
		return 0.82 * 16 * scene.scale
	}
	return float64(ascent) / 64
}

func (scene *kiwiScene) textNaturalLineHeight(line goTextLine) float64 {
	ascent := fixed.Int26_6(0)
	descent := fixed.Int26_6(0)
	for _, output := range line.runs {
		if output.LineBounds.Ascent > ascent {
			ascent = output.LineBounds.Ascent
		}
		if output.LineBounds.Descent < descent {
			descent = output.LineBounds.Descent
		}
	}
	if ascent <= 0 {
		return line.height
	}
	return float64(ascent-descent) / 64
}

func drawTextLine(canvas *image.NRGBA, line goTextLine, node *KiwiNode, styles []goTextStyle, baseline, scale float64) error {
	width := float64(canvas.Bounds().Dx())
	total := 0.0
	for _, output := range line.runs {
		total += float64(output.Advance) / 64
	}
	align := strings.ToUpper(strings.TrimSpace(node.TextAlignHorizontal))
	x := 0.0
	switch align {
	case "CENTER", "CENTRE":
		x = (width - total) / 2
	case "RIGHT", "END":
		x = width - total
	}
	for _, output := range line.runs {
		style := styles[min(len(styles)-1, max(0, line.start+output.Runes.Offset))]
		paints := sceneTextPaints(node, style)
		if err := drawShapedOutput(canvas, output, x, baseline, style, paints); err != nil {
			return err
		}
		if strings.Contains(strings.ToUpper(style.decoration), "UNDERLINE") {
			drawTextDecoration(canvas, x, x+float64(output.Advance)/64, baseline+style.fontSize*scale*0.12, style, paints, canvas.Bounds().Dx())
		}
		if strings.Contains(strings.ToUpper(style.decoration), "STRIKE") {
			drawTextDecoration(canvas, x, x+float64(output.Advance)/64, baseline-style.fontSize*scale*0.3, style, paints, canvas.Bounds().Dx())
		}
		x += float64(output.Advance) / 64
	}
	return nil
}

func drawShapedOutput(canvas *image.NRGBA, output shaping.Output, x, baseline float64, style goTextStyle, paints []KiwiPaint) error {
	if output.Face == nil || output.Size == 0 {
		return errors.New("塑形结果缺少字体")
	}
	pixelScale := float64(output.Size) / 64 / float64(output.Face.Upem())
	for _, glyph := range output.Glyphs {
		if glyph.GlyphID == 0 || (glyph.Width == 0 && glyph.Height == 0) {
			x += float64(glyph.Advance) / 64
			continue
		}
		dotX := x + float64(glyph.XOffset)/64
		dotY := baseline - float64(glyph.YOffset)/64
		if err := drawGlyphData(canvas, output.Face.GlyphData(glyph.GlyphID), glyph, output, dotX, dotY, pixelScale, paints); err != nil {
			return err
		}
		x += float64(glyph.Advance) / 64
	}
	return nil
}

func drawGlyphData(canvas *image.NRGBA, data tfont.GlyphData, glyph shaping.Glyph, output shaping.Output, originX, originY, scale float64, paints []KiwiPaint) error {
	switch value := data.(type) {
	case tfont.GlyphOutline:
		return drawGlyphOutline(canvas, value, originX, originY, scale, paints, output)
	case tfont.GlyphBitmap:
		if value.Outline != nil {
			if err := drawGlyphOutline(canvas, *value.Outline, originX, originY, scale, paints, output); err == nil {
				return nil
			}
		}
		if err := drawGlyphBitmap(canvas, value, glyph, output, originX, originY); err != nil {
			drawMissingGlyph(canvas, glyph, output, originX, originY, paints)
		}
		return nil
	case tfont.GlyphSVG:
		if value.Outline.Segments != nil {
			return drawGlyphOutline(canvas, value.Outline, originX, originY, scale, paints, output)
		}
		drawMissingGlyph(canvas, glyph, output, originX, originY, paints)
		return nil
	default:
		drawMissingGlyph(canvas, glyph, output, originX, originY, paints)
		return nil
	}
}

func drawGlyphBitmap(canvas *image.NRGBA, bitmap tfont.GlyphBitmap, glyph shaping.Glyph, output shaping.Output, originX, originY float64) error {
	if bitmap.Width <= 0 || bitmap.Height <= 0 || len(bitmap.Data) == 0 {
		return errors.New("字体位图为空")
	}
	source := image.Image(nil)
	switch bitmap.Format {
	case tfont.PNG, tfont.JPG, tfont.TIFF:
		decoded, _, err := image.Decode(bytes.NewReader(bitmap.Data))
		if err != nil {
			return err
		}
		source = decoded
	case tfont.BlackAndWhite, tfont.BlackAndWhiteByteAligned:
		source = decodeGlyphBitmap(bitmap)
	default:
		return errors.New("不支持的字体位图格式")
	}
	if source == nil {
		return errors.New("字体位图为空")
	}
	width := max(1, int(math.Round(float64(glyph.Width)/64)))
	height := max(1, int(math.Round(-float64(glyph.Height)/64)))
	left := int(math.Round(originX + float64(glyph.XBearing)/64))
	top := int(math.Round(originY - float64(glyph.YBearing)/64))
	rect := image.Rect(left, top, left+width, top+height).Intersect(canvas.Bounds())
	if rect.Empty() {
		return nil
	}
	sourcePoint := image.Point{
		X: int(float64(rect.Min.X-left) * float64(source.Bounds().Dx()) / float64(width)),
		Y: int(float64(rect.Min.Y-top) * float64(source.Bounds().Dy()) / float64(height)),
	}
	scaled := image.NewNRGBA(rect)
	ximage.CatmullRom.Scale(scaled, scaled.Bounds(), source, source.Bounds().Add(sourcePoint), draw.Over, nil)
	draw.Draw(canvas, rect, scaled, image.Point{}, draw.Over)
	return nil
}

func decodeGlyphBitmap(bitmap tfont.GlyphBitmap) image.Image {
	result := image.NewNRGBA(image.Rect(0, 0, bitmap.Width, bitmap.Height))
	for y := 0; y < bitmap.Height; y++ {
		for x := 0; x < bitmap.Width; x++ {
			bit := y*bitmap.Width + x
			enabled := false
			if bitmap.Format == tfont.BlackAndWhiteByteAligned {
				enabled = (bitmap.Data[y*((bitmap.Width+7)/8)+x/8] & (1 << (7 - uint(x%8)))) != 0
			} else if bit/8 < len(bitmap.Data) {
				enabled = (bitmap.Data[bit/8] & (1 << (7 - uint(bit%8)))) != 0
			}
			if enabled {
				result.SetNRGBA(x, y, color.NRGBA{A: 255})
			}
		}
	}
	return result
}

func drawMissingGlyph(canvas *image.NRGBA, glyph shaping.Glyph, output shaping.Output, originX, originY float64, paints []KiwiPaint) {
	em := float64(output.Size) / 64
	width := em * 0.55
	height := em * 0.72
	if glyph.Width > 0 {
		width = float64(glyph.Width) / 64
	}
	if glyph.Height < 0 {
		height = -float64(glyph.Height) / 64
	}
	left := int(math.Round(originX + em*0.1))
	top := int(math.Round(originY - height))
	right, bottom := left+max(1, int(math.Round(width))), top+max(1, int(math.Round(height)))
	rect := image.Rect(left, top, right, bottom).Intersect(canvas.Bounds())
	if rect.Empty() {
		return
	}
	mask := image.NewAlpha(image.Rect(0, 0, rect.Dx(), rect.Dy()))
	thickness := max(1, int(math.Round(em/12)))
	for y := 0; y < mask.Bounds().Dy(); y++ {
		for x := 0; x < mask.Bounds().Dx(); x++ {
			if x < thickness || y < thickness || x >= mask.Bounds().Dx()-thickness || y >= mask.Bounds().Dy()-thickness {
				mask.SetAlpha(x, y, color.Alpha{A: 255})
			}
		}
	}
	drawTextMask(canvas, mask, rect.Min, paints, output)
}

func drawGlyphOutline(canvas *image.NRGBA, outline tfont.GlyphOutline, originX, originY, scale float64, paints []KiwiPaint, output shaping.Output) error {
	if len(outline.Segments) == 0 {
		return nil
	}
	minX, minY := math.Inf(1), math.Inf(1)
	maxX, maxY := math.Inf(-1), math.Inf(-1)
	for _, segment := range outline.Segments {
		for _, point := range segment.ArgsSlice() {
			x := originX + float64(point.X)*scale
			y := originY - float64(point.Y)*scale
			minX, minY = math.Min(minX, x), math.Min(minY, y)
			maxX, maxY = math.Max(maxX, x), math.Max(maxY, y)
		}
	}
	if math.IsInf(minX, 0) || math.IsInf(minY, 0) {
		return nil
	}
	left, top := int(math.Floor(minX))-1, int(math.Floor(minY))-1
	right, bottom := int(math.Ceil(maxX))+1, int(math.Ceil(maxY))+1
	clip := canvas.Bounds()
	left, top = max(left, clip.Min.X), max(top, clip.Min.Y)
	right, bottom = min(right, clip.Max.X), min(bottom, clip.Max.Y)
	if right <= left || bottom <= top {
		return nil
	}
	mask := image.NewAlpha(image.Rect(0, 0, right-left, bottom-top))
	rasterizer := vector.NewRasterizer(mask.Bounds().Dx(), mask.Bounds().Dy())
	hasContour := false
	for _, segment := range outline.Segments {
		points := segment.ArgsSlice()
		if len(points) == 0 {
			continue
		}
		first := transformTextPoint(points[0], originX-float64(left), originY-float64(top), scale)
		switch segment.Op {
		case ot.SegmentOpMoveTo:
			if hasContour {
				rasterizer.ClosePath()
			}
			rasterizer.MoveTo(first.x, first.y)
			hasContour = true
		case ot.SegmentOpLineTo:
			rasterizer.LineTo(first.x, first.y)
		case ot.SegmentOpQuadTo:
			if len(points) == 2 {
				second := transformTextPoint(points[1], originX-float64(left), originY-float64(top), scale)
				rasterizer.QuadTo(first.x, first.y, second.x, second.y)
			}
		case ot.SegmentOpCubeTo:
			if len(points) == 3 {
				second := transformTextPoint(points[1], originX-float64(left), originY-float64(top), scale)
				third := transformTextPoint(points[2], originX-float64(left), originY-float64(top), scale)
				rasterizer.CubeTo(first.x, first.y, second.x, second.y, third.x, third.y)
			}
		}
	}
	if hasContour {
		rasterizer.ClosePath()
	}
	white := image.NewUniform(color.Alpha{255})
	rasterizer.Draw(mask, mask.Bounds(), white, image.Point{})
	drawTextMask(canvas, mask, image.Pt(left, top), paints, output)
	return nil
}

type textPoint struct {
	x float32
	y float32
}

func transformTextPoint(point ot.SegmentPoint, originX, originY, scale float64) textPoint {
	return textPoint{x: float32(originX + float64(point.X)*scale), y: float32(originY - float64(point.Y)*scale)}
}

func drawTextMask(canvas *image.NRGBA, mask *image.Alpha, offset image.Point, paints []KiwiPaint, output shaping.Output) {
	if len(paints) == 0 {
		paints = []KiwiPaint{{Type: "SOLID", Color: &KiwiColor{R: 0, G: 0, B: 0, A: 1}, Visible: true, HasVisible: true, Opacity: 1, HasOpacity: true}}
	}
	for _, paint := range paints {
		visible := paint.Visible
		if !paint.HasVisible {
			visible = true
		}
		if !visible {
			continue
		}
		opacity := textPaintOpacity(paint)
		switch strings.ToUpper(strings.TrimSpace(paint.Type)) {
		case "", "SOLID":
			if paint.Color == nil {
				continue
			}
			drawMaskColor(canvas, mask, offset, textPaintColor(*paint.Color, opacity))
		case "GRADIENT_LINEAR", "GRADIENT_RADIAL":
			drawMaskGradient(canvas, mask, offset, paint, opacity, output)
		}
	}
}

func textPaintOpacity(paint KiwiPaint) float64 {
	if paint.HasOpacity && paint.Opacity == 0 {
		return 0
	}
	if paint.Color != nil && textEmbeddedAlpha(paint.Color.A) {
		return 1
	}
	for _, stop := range paint.Stops {
		if textEmbeddedAlpha(stop.Color.A) {
			return 1
		}
	}
	if paint.HasOpacity && paint.Opacity > 0 && paint.Opacity <= 1 {
		return paint.Opacity
	}
	return 1
}

func textEmbeddedAlpha(value float64) bool {
	if value > 1 {
		value /= 255
	}
	return value > 0 && value < 1
}

func drawMaskColor(canvas *image.NRGBA, mask *image.Alpha, offset image.Point, value color.NRGBA) {
	for y := 0; y < mask.Bounds().Dy(); y++ {
		for x := 0; x < mask.Bounds().Dx(); x++ {
			alpha := mask.AlphaAt(x, y).A
			if alpha == 0 {
				continue
			}
			px, py := offset.X+x, offset.Y+y
			if !image.Pt(px, py).In(canvas.Bounds()) {
				continue
			}
			source := value
			source.A = uint8(uint16(source.A) * uint16(alpha) / 255)
			canvas.SetNRGBA(px, py, goTextBlendNRGBA(canvas.NRGBAAt(px, py), source))
		}
	}
}

func drawMaskGradient(canvas *image.NRGBA, mask *image.Alpha, offset image.Point, paint KiwiPaint, opacity float64, output shaping.Output) {
	stops := paint.Stops
	if len(stops) < 2 {
		if paint.Color != nil {
			drawMaskColor(canvas, mask, offset, textPaintColor(*paint.Color, opacity))
		}
		return
	}
	start, end := textGradientPoints(&paint)
	dx, dy := end.X-start.X, end.Y-start.Y
	lengthSquared := dx*dx + dy*dy
	if lengthSquared <= 0 || math.IsNaN(lengthSquared) {
		drawMaskColor(canvas, mask, offset, textPaintColor(stops[0].Color, opacity))
		return
	}
	for y := 0; y < mask.Bounds().Dy(); y++ {
		for x := 0; x < mask.Bounds().Dx(); x++ {
			alpha := mask.AlphaAt(x, y).A
			if alpha == 0 {
				continue
			}
			px, py := offset.X+x, offset.Y+y
			t := ((float64(px)-start.X)*dx + (float64(py)-start.Y)*dy) / lengthSquared
			t = math.Max(0, math.Min(1, t))
			value := textGradientAt(stops, t, opacity)
			value.A = uint8(uint16(value.A) * uint16(alpha) / 255)
			canvas.SetNRGBA(px, py, goTextBlendNRGBA(canvas.NRGBAAt(px, py), value))
		}
	}
}

func textGradientPoints(paint *KiwiPaint) (KiwiVec2, KiwiVec2) {
	if paint.Transform == nil {
		return KiwiVec2{X: 0, Y: 0}, KiwiVec2{X: 1, Y: 0}
	}
	matrix := paint.Transform
	return KiwiVec2{X: matrix.M02, Y: matrix.M12}, KiwiVec2{X: matrix.M00 + matrix.M02, Y: matrix.M10 + matrix.M12}
}

func textGradientAt(stops []KiwiColorStop, position, opacity float64) color.NRGBA {
	position = math.Max(0, math.Min(1, position))
	for index := 1; index < len(stops); index++ {
		if position > stops[index].Position && index+1 < len(stops) {
			continue
		}
		left, right := stops[index-1], stops[index]
		span := right.Position - left.Position
		if span <= 0 {
			return textPaintColor(right.Color, opacity)
		}
		ratio := math.Max(0, math.Min(1, (position-left.Position)/span))
		return textPaintColor(KiwiColor{
			R: left.Color.R + (right.Color.R-left.Color.R)*ratio,
			G: left.Color.G + (right.Color.G-left.Color.G)*ratio,
			B: left.Color.B + (right.Color.B-left.Color.B)*ratio,
			A: left.Color.A + (right.Color.A-left.Color.A)*ratio,
		}, opacity)
	}
	return textPaintColor(stops[len(stops)-1].Color, opacity)
}

func textPaintColor(value KiwiColor, opacity float64) color.NRGBA {
	red, green, blue := normalizeKiwiRGB(value)
	alpha := value.A
	if alpha > 1 {
		alpha /= 255
	}
	alpha = math.Max(0, math.Min(1, alpha))
	if opacity > 1 {
		opacity /= 255
	}
	opacity = math.Max(0, math.Min(1, opacity))
	return color.NRGBA{R: paintClampByte(red), G: paintClampByte(green), B: paintClampByte(blue), A: paintClampByte(255 * alpha * opacity)}
}

func goTextBlendNRGBA(destination, source color.NRGBA) color.NRGBA {
	if source.A == 255 || destination.A == 0 {
		return source
	}
	sourceAlpha := float64(source.A) / 255
	destinationAlpha := float64(destination.A) / 255
	outAlpha := sourceAlpha + destinationAlpha*(1-sourceAlpha)
	if outAlpha <= 0 {
		return color.NRGBA{}
	}
	blend := func(src, dst uint8) uint8 {
		value := (float64(src)*sourceAlpha + float64(dst)*destinationAlpha*(1-sourceAlpha)) / outAlpha
		return uint8(math.Round(value))
	}
	return color.NRGBA{R: blend(source.R, destination.R), G: blend(source.G, destination.G), B: blend(source.B, destination.B), A: uint8(math.Round(outAlpha * 255))}
}

func drawTextDecoration(canvas *image.NRGBA, left, right, y float64, style goTextStyle, paints []KiwiPaint, canvasWidth int) {
	thickness := int(math.Max(1, style.fontSize*0.06))
	x0, x1 := max(0, int(math.Floor(left))), min(canvasWidth, int(math.Ceil(right)))
	y0 := max(0, int(math.Round(y))-thickness/2)
	if x1 <= x0 {
		return
	}
	rect := image.Rect(x0, y0, x1, min(canvas.Bounds().Dy(), y0+thickness))
	paint := paints
	if len(paint) == 0 {
		draw.Draw(canvas, rect, image.NewUniform(color.NRGBA{A: 255}), image.Point{}, draw.Over)
		return
	}
	value := paint[0]
	if value.Color == nil {
		return
	}
	colorValue := textPaintColor(*value.Color, 1)
	draw.Draw(canvas, rect, image.NewUniform(colorValue), image.Point{}, draw.Over)
}

func sceneTextPaints(node *KiwiNode, style goTextStyle) []KiwiPaint {
	if style.paintKey == "" {
		return nil
	}
	if style.paintKey == textPaintsKey(node.FillPaints) {
		return node.FillPaints
	}
	for _, override := range node.TextData.StyleOverrideTable {
		if style.paintKey == textPaintsKey(override.FillPaints) {
			return override.FillPaints
		}
	}
	if node.BackgroundColor != nil {
		background := []KiwiPaint{{Type: "SOLID", Color: node.BackgroundColor, Visible: true, HasVisible: true, Opacity: 1, HasOpacity: true}}
		if style.paintKey == textPaintsKey(background) {
			return background
		}
	}
	return node.FillPaints
}

func textDirection(runes []rune) di.Direction {
	for _, value := range runes {
		if unicode.Is(unicode.Hebrew, value) || unicode.Is(unicode.Arabic, value) {
			return di.DirectionRTL
		}
		if unicode.IsLetter(value) {
			return di.DirectionLTR
		}
	}
	return di.DirectionLTR
}

func textLinesHeight(lines []goTextLine) float64 {
	height := 0.0
	for _, line := range lines {
		height += line.height
	}
	return height
}

func textVerticalOffset(align string, canvasHeight, contentHeight float64) float64 {
	switch strings.ToUpper(strings.TrimSpace(align)) {
	case "CENTER", "CENTRE":
		return math.Max(0, (canvasHeight-contentHeight)/2)
	case "BOTTOM", "END":
		return math.Max(0, canvasHeight-contentHeight)
	default:
		return 0
	}
}

func textFixed(value float64) fixed.Int26_6 {
	return fixed.Int26_6(math.Round(value * 64))
}

func textFixedSpacing(number *KiwiNumber, fontSize float64) fixed.Int26_6 {
	if number == nil || !textFinite(number.Value) {
		return 0
	}
	value := number.Value
	switch strings.ToUpper(strings.TrimSpace(number.Units)) {
	case "PERCENT", "EM", "RAW":
		value *= fontSize
	case "PIXELS", "PX":
	default:
		value *= fontSize
	}
	return textFixed(value)
}

func textLineHeight(number *KiwiNumber, fontSize float64) (float64, bool) {
	if number == nil || !textFinite(number.Value) || number.Value <= 0 {
		return 0, false
	}
	value := number.Value
	switch strings.ToUpper(strings.TrimSpace(number.Units)) {
	case "PERCENT", "EM", "RAW":
		value *= fontSize
	case "PIXELS", "PX":
	default:
		value *= fontSize
	}
	if value <= 0 {
		return 0, false
	}
	return value, true
}

func nodeTextWeight(node *KiwiNode) int {
	if node.TextData != nil {
		family, style := "", ""
		if node.FontName != nil {
			family, style = node.FontName.Family, node.FontName.Style
		}
		for _, metadata := range node.TextData.FontMetaData {
			if equalTextFamily(metadata.Key.Family, family) && equalTextFamily(metadata.Key.Style, style) && metadata.FontWeight > 0 {
				return int(metadata.FontWeight)
			}
		}
		for _, metadata := range node.TextData.FontMetaData {
			if metadata.FontWeight > 0 && family == "" {
				return int(metadata.FontWeight)
			}
		}
	}
	style := ""
	if node.FontName != nil {
		style = strings.ToLower(node.FontName.Style)
	}
	switch {
	case strings.Contains(style, "black"):
		return 900
	case strings.Contains(style, "bold"):
		return 700
	case strings.Contains(style, "medium"):
		return 500
	default:
		return 400
	}
}

func clampTextWeight(value int) float32 {
	if value < 100 {
		return 400
	}
	if value > 900 {
		return 900
	}
	return float32(value)
}

func textFontStyle(value string) tfont.Style {
	if strings.Contains(strings.ToLower(value), "italic") {
		return tfont.StyleItalic
	}
	return tfont.StyleNormal
}

func applyTextCase(value rune, mode string) rune {
	switch strings.ToUpper(strings.TrimSpace(mode)) {
	case "UPPER", "UPPERCASE":
		return unicode.ToUpper(value)
	case "LOWER", "LOWERCASE":
		return unicode.ToLower(value)
	default:
		return value
	}
}

func compactTextFamilies(values []string) []string {
	seen := make(map[string]bool)
	out := make([]string, 0, len(values))
	for _, value := range values {
		value = strings.TrimSpace(value)
		key := strings.ToLower(value)
		if value == "" || seen[key] {
			continue
		}
		seen[key] = true
		out = append(out, value)
	}
	return out
}

func textFinite(value float64) bool {
	return !math.IsNaN(value) && !math.IsInf(value, 0)
}

func clampTextPpem(value fixed.Int26_6) uint16 {
	if value <= 0 {
		return 0
	}
	if int64(value) > 65535 {
		return 65535
	}
	return uint16(value)
}

func equalTextFamily(left, right string) bool {
	return strings.EqualFold(strings.ReplaceAll(strings.TrimSpace(left), " ", ""), strings.ReplaceAll(strings.TrimSpace(right), " ", ""))
}

func goTextSystemFontPaths() []string {
	var candidates []string
	switch runtime.GOOS {
	case "darwin":
		candidates = []string{
			"/System/Library/Fonts/PingFang.ttc",
			"/System/Library/Fonts/Supplemental/Arial Unicode.ttf",
			"/System/Library/Fonts/Supplemental/NotoSansCJK-Regular.ttc",
			"/System/Library/Fonts/Apple Color Emoji.ttc",
		}
	case "windows":
		root := os.Getenv("WINDIR")
		if root == "" {
			root = `C:\Windows`
		}
		candidates = []string{
			filepath.Join(root, "Fonts", "msyh.ttc"),
			filepath.Join(root, "Fonts", "segoeui.ttf"),
			filepath.Join(root, "Fonts", "arial.ttf"),
			filepath.Join(root, "Fonts", "seguiemj.ttf"),
		}
	default:
		candidates = []string{
			"/usr/share/fonts/opentype/noto/NotoSansCJK-Regular.ttc",
			"/usr/share/fonts/truetype/noto/NotoSansCJK-Regular.ttc",
			"/usr/share/fonts/truetype/dejavu/DejaVuSans.ttf",
			"/usr/share/fonts/truetype/noto/NotoColorEmoji.ttf",
		}
	}
	out := candidates[:0]
	for _, candidate := range candidates {
		if info, err := os.Stat(candidate); err == nil && info.Mode().IsRegular() {
			out = append(out, candidate)
		}
	}
	return out
}
