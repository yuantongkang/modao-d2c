package modao

import (
	"context"
	"errors"
	"fmt"
	"image"
	"image/color"
	_ "image/jpeg"
	_ "image/png"
	"math"
	"os"
	"path/filepath"
	"runtime"
	"slices"
	"sort"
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
	"golang.org/x/image/math/fixed"
)

const (
	goTextMaxPixels = 16_777_216
	goTextMaxGlyphs = 200_000
	// FusionCore 对整像素外接矩形的面积使用 16 位上限。
	goTextAtlasMaxArea = 65535
)

type goTextFontKey struct {
	path   string
	weight int
	style  string
}

// goFontCache is shared by a scene. Its zero value is ready for use.
type goFontCache struct {
	mu       sync.Mutex
	faces    map[goTextFontKey]*tfont.Face
	faceSets map[goTextFontKey][]*tfont.Face
	files    map[string]*tfont.Font
	filesAll map[string][]*tfont.Font
	paths    map[string]string
	sources  map[textSourceKey]textSources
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
	scaleX   float64
}

// renderText shapes and rasterizes one Modao text node into a local alpha canvas.
// Node opacity is intentionally not applied; the scene compositor owns layer opacity.
func (scene *kiwiScene) renderText(ctx context.Context, node *KiwiNode) (*image.NRGBA, error) {
	return scene.renderTextAt(ctx, node, renderWindow{})
}

// offset 由合成层传入局部画布的分数像素位移。
func (scene *kiwiScene) renderTextAt(ctx context.Context, node *KiwiNode, window renderWindow) (*image.NRGBA, error) {
	return scene.renderTextLayer(ctx, node, window, false)
}

// direct 只用于可原位合成的普通子层。成功直绘时返回空图，调用方跳过离屏合成。
func (scene *kiwiScene) renderTextLayer(ctx context.Context, node *KiwiNode, window renderWindow, direct bool) (*image.NRGBA, error) {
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
	fontMaps, err := scene.textFontMaps(ctx, node, runs, styledRunes)
	if err != nil {
		return nil, err
	}

	// 独立文字单块导出在两倍分辨率塑形。字体仍由原场景持有并加锁。
	baseSize := max(width, height, window.canvas.Dx(), window.canvas.Dy())
	regular := window.textInk && (scene.scale != 1 || baseSize > filterTileSize)
	downsample := regular && baseSize <= 2*filterTileSize
	if downsample {
		scene = &kiwiScene{scale: scene.scale * 2, atlas: scene.atlas}
		window.offset = pathPoint{x: window.offset.x * 2, y: window.offset.y * 2}
		width, height = 2*width, 2*height
	}
	paragraphs := splitTextParagraphs(styledRunes)
	lines, _, err := scene.layoutTextParagraphs(ctx, node, styledRunes, paragraphs, styles, runs, fontMaps)
	if err != nil {
		return nil, err
	}
	if len(lines) == 0 {
		return image.NewNRGBA(image.Rect(0, 0, width, height)), nil
	}

	// 自动高度的文档已经包含字体上下留白。等高多行只在样式统一且没有段间距时均分。
	autoHeight := node.TextAutoResize == "HEIGHT" || node.TextAutoResize == "WIDTH_AND_HEIGHT"
	uniform := len(runs) == 1 && node.ParagraphSpacing == 0 && node.LineHeight != nil && node.LineHeight.Units == "RAW"
	if autoHeight && (len(lines) == 1 || uniform) {
		for i := range lines {
			lines[i].height = float64(height) / float64(len(lines))
		}
	}
	verticalOffset := textVerticalOffset(node.TextAlignVertical, float64(height), textLinesHeight(lines))
	var ink pathBounds
	for i, line := range lines {
		if err := ctx.Err(); err != nil {
			return nil, err
		}
		naturalHeight := scene.textNaturalLineHeight(line)
		baseline := verticalOffset + line.baseline + (line.height-naturalHeight)/2
		// 单一样式的自动行盒由首选字体确定。回退的汉字、表情仅替换字形，
		// 不能让更高的回退字体挪动整行的基线。
		if autoHeight && len(runs) == 1 && len(line.runs) > 0 && line.runs[0].Face != nil {
			style := runs[0].style
			primary := fontMaps[keyTextStyle(style)].ResolveFace('M')
			// 行首恰好是表情时，使用同一行已塑形正文的度量，避免把
			// 自动行盒的额外留白叠加到正文基线上。
			if index := slices.IndexFunc(line.runs, func(run shaping.Output) bool { return run.Face == primary }); index > 0 && primary != nil {
				bounds := line.runs[index].LineBounds
				baseline = verticalOffset + (line.height+float64(bounds.Ascent+bounds.Descent)/64)/2
			} else if uniform && naturalHeight > line.height+scene.scale && textFamilyKey(line.runs[0].Face.Describe().Family) != textFamilyKey(style.fontName.Family) {
				baseline = verticalOffset + line.height*line.baseline/naturalHeight
			} else if primary != nil && primary.Upem() != 0 && primary != line.runs[0].Face {
				if metrics, ok := primary.FontHExtents(); ok {
					em := style.fontSize * scene.scale / float64(primary.Upem())
					baseline = verticalOffset + (line.height+float64(metrics.Ascender+metrics.Descender)*em)/2
					if style.hasLineHeight {
						baseline += max(0, line.height-style.lineHeight*scene.scale) / 2
					}
				}
			}
		}
		// 在逻辑坐标内对齐字形基线，使各导出倍率采用相同的行内位置。
		lines[i].baseline = math.Round(baseline/scene.scale)*scene.scale + window.offset.y
		if !window.textInk {
			fitEmojiToLine(lines[i], verticalOffset+window.offset.y)
		}
		if window.textInk || width*height > goTextAtlasMaxArea {
			addLineInk(&ink, lines[i], textLineX(node, line, scene.scale))
		}
		verticalOffset += line.height
	}
	// 单独切文字时，原点和输出尺寸由塑形后的字形几何决定。画板内仍使用排版行盒。
	largePath := !window.textInk && ink.exceedsTextAtlas()
	var origin pathPoint
	if window.textInk && ink.set {
		origin = ink.min
		w, h := math.Ceil(ink.max.x-ink.min.x), math.Ceil(ink.max.y-ink.min.y)
		if downsample {
			w, h = math.Ceil(w/2)*2, math.Ceil(h/2)*2
		}
		if !isFinitePositive(w) || !isFinitePositive(h) || max(w, h) > 32768 || w*h > goTextMaxPixels {
			return nil, errors.New("文字切图尺寸无效或过大")
		}
		width, height = int(w), int(h)
	}
	samples := glyphSampling{grid: 1, levels: 255, regular: regular}
	if window.textInk || !window.canvas.Empty() && baseSize <= 2*filterTileSize {
		samples.grid = 2
	}
	if window.textInk && baseSize > 2*filterTileSize {
		samples.levels = 256
	}
	if window.supersampled {
		samples = glyphSampling{grid: 1, levels: 255, quantizePaint: true}
	} else if largePath {
		// 超出图集容量的字形按 4×4 规则网格覆盖，绘制前先量化填充透明度。
		samples = glyphSampling{grid: 2, levels: 256, regular: true, quantizePaint: true}
	}
	samples.atlas = scene.atlas
	bounds := image.Rect(0, 0, width, height)
	if direct && window.canExpand && window.backdrop != nil {
		// 整数平移的文字框与离屏合成阶段使用同一外扩范围。先扩容，
		// 后续只需光栅化裁剪框可见的字形，不再生成整段临时位图。
		area := bounds.Add(window.backdropOrigin)
		if !area.In(window.backdrop.Rect) {
			window.batch.flush()
			if err := scene.expandCanvasForBounds(window.backdrop, area); err != nil {
				return nil, err
			}
		}
	}
	if direct && !window.textInk && len(runs) == 1 && scene.drawTextOnBackdrop(window, bounds, lines, node, runs[0].style, scene.scale, samples) {
		return nil, ctx.Err()
	}
	canvas := scene.pool.allocNRGBA(bounds)
	if !window.textInk && !window.supersampled {
		window.copyOpaqueBackdrop(canvas)
	}
	for _, line := range lines {
		if err := ctx.Err(); err != nil {
			scene.pool.releaseNRGBA(canvas)
			return nil, err
		}
		if err := drawTextLine(canvas, line, node, styles, window.offset.x-origin.x, line.baseline-origin.y, scene.scale, samples); err != nil {
			scene.pool.releaseNRGBA(canvas)
			return nil, err
		}
	}
	if downsample {
		down := downsampleText2(canvas)
		scene.pool.releaseNRGBA(canvas)
		canvas = down
	}
	return canvas, nil
}

func (ink pathBounds) exceedsTextAtlas() bool {
	width := math.Ceil(ink.max.x) - math.Floor(ink.min.x)
	height := math.Ceil(ink.max.y) - math.Floor(ink.min.y)
	return ink.set && width*height > goTextAtlasMaxArea
}

// 彩色字体的位图可能占满整个 em，直接套用正文基线会切掉顶部。
// 仅移动超出行盒且能完整放入的独立位图，保留组合字形的塑形偏移。
func fitEmojiToLine(line goTextLine, top float64) {
	for _, run := range line.runs {
		if run.Face == nil || len(run.Face.BitmapSizes()) == 0 || !strings.Contains(strings.ToLower(run.Face.Describe().Family), "emoji") {
			continue
		}
		for i := range run.Glyphs {
			g := &run.Glyphs[i]
			h := -float64(g.Height) / 64
			y := line.baseline - float64(g.YBearing)/64
			if g.YOffset != 0 || h <= 0 || h > line.height || (y >= top && y+h <= top+line.height) {
				continue
			}
			g.YOffset = fixed.Int26_6(math.Round((y - top - (line.height-h)/2) * 64))
		}
	}
}

func addLineInk(bounds *pathBounds, line goTextLine, x float64) {
	for _, run := range line.runs {
		for _, glyph := range run.Glyphs {
			if glyph.Width != 0 && glyph.Height != 0 {
				left := x + (float64(glyph.XOffset)+float64(glyph.XBearing))/64
				top := line.baseline - (float64(glyph.YOffset)+float64(glyph.YBearing))/64
				width, height := float64(glyph.Width)/64, float64(glyph.Height)/64
				if run.Face != nil && run.Face.Upem() != 0 {
					if ext, ok := run.Face.GlyphExtents(glyph.GlyphID); ok {
						unit := float64(run.Size) / (64 * float64(run.Face.Upem()))
						left = x + float64(glyph.XOffset)/64 + float64(ext.XBearing)*unit
						top = line.baseline - float64(glyph.YOffset)/64 - float64(ext.YBearing)*unit
						width, height = float64(ext.Width)*unit, float64(ext.Height)*unit
					}
				}
				bounds.add(pathPoint{left, top})
				bounds.add(pathPoint{left + width, top - height})
			}
			x += glyphAdvance(run, glyph)
		}
	}
}

func (cache *goFontCache) init() {
	if cache.faces == nil {
		cache.faces = make(map[goTextFontKey]*tfont.Face)
	}
	if cache.files == nil {
		cache.files = make(map[string]*tfont.Font)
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

func (scene *kiwiScene) textFontMaps(ctx context.Context, node *KiwiNode, runs []goTextRun, text []rune) (map[string]*fontscan.FontMap, error) {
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
		covered := false
		var missing map[rune]bool
		for _, source := range prioritizeTextFontSources(paths, families) {
			// 主字体仅缺少少数字符时，先按 cmap 判定候选是否能补字。
			// 例如中文段落中的一个表情，无需展开几套完整的中文轮廓表。
			if len(missing) > 0 && len(source.families) == 0 && !collectionMayCover(source.path, missing) {
				continue
			}
			// 大型彩色字体会挤出已解析的中文字体。仅在已有字形完整覆盖普通
			// 文本时省掉系统兜底字体，保留显式指定的字体和表情序列。
			if covered && len(source.families) == 0 && isEmojiFallback(source.path) && !needsEmojiFont(text, families) {
				continue
			}
			faces, err := scene.fonts.facesForText(source, families, run.style, text, node.MaxLines > 0)
			if err != nil {
				continue
			}
			for index, face := range faces {
				loaded = true
				description := face.Describe()
				location := fontscan.Location{File: source.path, Index: uint16(index)}
				if len(source.families) == 0 {
					// 表情字体通常只有 Regular。列入精确回退族，避免中文正文的
					// Medium/Bold 字重过滤掉唯一能绘制该字符的字体。
					if isEmojiFallback(source.path) && !slices.Contains(families, description.Family) {
						families = append(families, description.Family)
					}
					// 系统字体按自身 family/weight/style 注册，TTC 中多个字重可被字体查询正确选中。
					fontMap.AddFace(face, location, description)
					continue
				}
				description.Aspect.Weight = tfont.Weight(clampTextWeight(run.style.fontWeight))
				description.Aspect.Style = textFontStyle(run.style.fontName.Style)
				for family := range source.families {
					alias := description
					alias.Family = family
					fontMap.AddFace(face, location, alias)
				}
			}
			matchesFamily := source.families[run.style.fontName.Family]
			if (matchesFamily || !covered) && coversText(faces[0], text, node.MaxLines > 0) {
				if matchesFamily {
					break
				}
				covered = true
			} else if matchesFamily && len(faces) == 1 {
				missing = missingGlyphs(faces, text, node.MaxLines > 0)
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

func isEmojiFallback(path string) bool {
	switch filepath.Base(path) {
	case "Apple Color Emoji.ttc", "seguiemj.ttf", "NotoColorEmoji.ttf":
		return true
	}
	return false
}

func needsEmojiFont(text []rune, families []string) bool {
	for _, family := range families {
		if strings.Contains(strings.ToLower(family), "emoji") {
			return true
		}
	}
	for _, r := range text {
		if r <= unicode.MaxASCII || unicode.Is(unicode.Han, r) || (0xff01 <= r && r <= 0xff5e) {
			continue
		}
		if !unicode.IsLetter(r) && !unicode.IsSpace(r) && !strings.ContainsRune("。，、：；！？‘’“”《》【】（）—…·", r) {
			return true
		}
	}
	return false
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

func coversText(face *tfont.Face, text []rune, ellipsis bool) bool {
	for _, char := range text {
		if _, covered := face.NominalGlyph(char); !covered && char != '\n' && char != '\r' {
			return false
		}
	}
	if ellipsis {
		_, ok := face.NominalGlyph('…')
		return ok
	}
	return true
}

var familyKeyReplacer = strings.NewReplacer(" ", "", "-", "", "_", "")

func textFamilyKey(value string) string {
	value = strings.ToLower(strings.TrimSpace(value))
	return familyKeyReplacer.Replace(value)
}

type goTextFontSource struct {
	path     string
	families map[string]bool
}

type textSourceKey struct {
	name     KiwiFontName
	metadata KiwiFontMetaData
	weight   int
}

type textSources struct {
	paths []goTextFontSource
	hints []string
}

func (scene *kiwiScene) textFontSources(ctx context.Context, node *KiwiNode) ([]goTextFontSource, []string) {
	if node.FontName == nil || len(node.TextData.FontMetaData) != 1 {
		return scene.resolveTextSources(ctx, node)
	}
	key := textSourceKey{*node.FontName, node.TextData.FontMetaData[0], nodeTextWeight(node)}
	if sources, ok := scene.fonts.sources[key]; ok {
		return sources.paths, sources.hints
	}
	paths, hints := scene.resolveTextSources(ctx, node)
	if scene.fonts.sources == nil {
		scene.fonts.sources = make(map[textSourceKey]textSources)
	}
	scene.fonts.sources[key] = textSources{paths, hints}
	return paths, hints
}

func (scene *kiwiScene) resolveTextSources(ctx context.Context, node *KiwiNode) ([]goTextFontSource, []string) {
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

// 只在系统集合中按字体族筛选。显式别名和无法匹配的集合沿用完整回退链。
func (cache *goFontCache) facesForText(source goTextFontSource, families []string, style goTextStyle, text []rune, ellipsis bool) ([]*tfont.Face, error) {
	path := source.path
	if len(source.families) != 0 || !strings.EqualFold(filepath.Ext(path), ".ttc") {
		return cache.cachedTextFaces(path, style.fontWeight, style.fontName.Style)
	}
	stem := textFamilyKey(strings.TrimSuffix(filepath.Base(path), filepath.Ext(path)))
	// 彩色字体集合的常规和 UI 字体可共享一张很大的位图表。按请求优先级
	// 选族，缺字时仍由下方的 cmap 检查决定是否需要展开其余字体。
	if isEmojiFallback(path) {
		families = append(append([]string(nil), families...), strings.TrimSuffix(filepath.Base(path), filepath.Ext(path)))
	}
	for _, family := range families {
		if !strings.HasPrefix(strings.TrimPrefix(textFamilyKey(family), "."), stem) {
			continue
		}
		faces, err := cache.cachedFamilyFaces(path, tfont.NormalizeFamily(family), style.fontWeight, style.fontName.Style)
		if err != nil {
			break
		}
		missing := missingGlyphs(faces, text, ellipsis)
		if len(missing) == 0 || !collectionMayCover(path, missing) {
			return faces, nil
		}
		break
	}
	return cache.cachedTextFaces(path, style.fontWeight, style.fontName.Style)
}

func missingGlyphs(faces []*tfont.Face, text []rune, ellipsis bool) map[rune]bool {
	missing := make(map[rune]bool)
	for _, face := range faces {
		for _, r := range text {
			if _, ok := face.NominalGlyph(r); !ok && r != '\n' && r != '\r' {
				missing[r] = true
			}
		}
		if ellipsis {
			if _, ok := face.NominalGlyph('…'); !ok {
				missing['…'] = true
			}
		}
	}
	return missing
}

func (cache *goFontCache) cachedTextFaces(path string, weight int, style string) ([]*tfont.Face, error) {
	return cache.cachedFamilyFaces(path, "", weight, style)
}

func (cache *goFontCache) cachedFamilyFaces(path, family string, weight int, style string) ([]*tfont.Face, error) {
	cache.init()
	fileKey := path
	if family != "" {
		fileKey += "\x00" + family
	}
	bases := cache.filesAll[fileKey]
	if bases == nil {
		var err error
		bases, err = parsedFonts.loadFamily(path, family)
		if err != nil {
			return nil, err
		}
		if cache.filesAll == nil {
			cache.filesAll = make(map[string][]*tfont.Font)
		}
		cache.filesAll[fileKey] = bases
		cache.files[fileKey] = bases[0]
	}
	key := goTextFontKey{path: fileKey, weight: int(clampTextWeight(weight)), style: strings.ToLower(strings.TrimSpace(style))}
	if cached := cache.faceSets[key]; cached != nil {
		return cached, nil
	}
	faces := make([]*tfont.Face, 0, len(bases))
	for _, base := range bases {
		face := tfont.NewFace(base)
		face.SetVariations([]tfont.Variation{{Tag: ot.MustNewTag("wght"), Value: clampTextWeight(weight)}})
		faces = append(faces, face)
	}
	if cache.faceSets == nil {
		cache.faceSets = make(map[goTextFontKey][]*tfont.Face)
	}
	cache.faceSets[key] = faces
	return faces, nil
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
	if node.TextAutoResize == "WIDTH_AND_HEIGHT" {
		// 自动宽度量化到逻辑像素，给字形 advance 留出不足一个逻辑像素的舍入余量。
		maxWidth = textFixed((node.Size.X + 1) * scene.scale)
	}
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
		// 仅对单行高度文本盒（放不下第二行或显式限 1 行）启用缺失字体轻微横向压缩，
		// 避免正常多行段落被强行压成单行。
		wrapWidth := maxWidth
		scaleX := 1.0
		naturalAdvance := fixed.Int26_6(0)
		for _, output := range outputs {
			naturalAdvance += output.Advance
		}
		estLineH := scene.textLineHeight(node.Size.Y, paragraphRunes, styles, paragraph.start, paragraph.end)
		singleLineBox := (node.MaxLines == 1) || (estLineH > 0 && node.Size.Y*scene.scale < estLineH*1.65)
		if singleLineBox && naturalAdvance > maxWidth && naturalAdvance <= fixed.Int26_6(float64(maxWidth)*1.25) {
			wrapWidth = naturalAdvance + 64
			if naturalAdvance > 0 {
				scaleX = float64(maxWidth) / float64(naturalAdvance)
			}
		}
		wrapper := &shaping.LineWrapper{}
		lines, truncated := wrapper.WrapParagraphF(config, wrapWidth, paragraphRunes, shaping.NewSliceIterator(outputs))
		if truncated > 0 {
			truncatedAny = true
		}
		if len(lines) == 0 {
			line := goTextLine{height: scene.textLineHeight(node.Size.Y, paragraphRunes, styles, paragraph.start, paragraph.end)}
			line.baseline = line.height * 0.82
			allLines = append(allLines, line)
		} else {
			for _, line := range lines {
				lineScaleX := 1.0
				if len(lines) == 1 && scaleX < 1 {
					lineScaleX = scaleX
				}
				allLines = append(allLines, goTextLine{
					start:    paragraph.start,
					runs:     line,
					height:   scene.textLineHeightForRuns(node, line, styles, paragraph.start),
					baseline: scene.textBaseline(line),
					scaleX:   lineScaleX,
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
			restorePairKerning(&output, paragraph)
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

func textLineX(node *KiwiNode, line goTextLine, scale float64) float64 {
	width := math.Round(node.Size.X * scale)
	total := 0.0
	scaleX := lineScaleXValue(line)
	for _, output := range line.runs {
		total += float64(output.Advance) / 64 * scaleX
	}
	align := strings.ToUpper(strings.TrimSpace(node.TextAlignHorizontal))
	x := 0.0
	switch align {
	case "CENTER", "CENTRE":
		x = (width - total) / 2
	case "RIGHT", "END":
		x = width - total
	}
	return x
}

func lineScaleXValue(line goTextLine) float64 {
	if line.scaleX > 0 {
		return line.scaleX
	}
	return 1
}

func drawTextLine(canvas *image.NRGBA, line goTextLine, node *KiwiNode, styles []goTextStyle, shiftX, baseline, scale float64, samples glyphSampling) error {
	x := textLineX(node, line, scale) + shiftX
	lineScaleX := lineScaleXValue(line)
	for _, output := range line.runs {
		style := styles[min(len(styles)-1, max(0, line.start+output.Runes.Offset))]
		paints := sceneTextPaints(node, style)
		if samples.quantizePaint {
			paints = quantizedTextPaints(paints)
		}
		if err := drawShapedOutput(canvas, output, x, baseline, paints, node, scale, lineScaleX, samples); err != nil {
			return err
		}
		if strings.Contains(strings.ToUpper(style.decoration), "UNDERLINE") {
			drawTextDecoration(canvas, x, x+float64(output.Advance)/64*lineScaleX, baseline+style.fontSize*scale*0.12, style, paints, canvas.Bounds().Dx())
		}
		if strings.Contains(strings.ToUpper(style.decoration), "STRIKE") {
			drawTextDecoration(canvas, x, x+float64(output.Advance)/64*lineScaleX, baseline-style.fontSize*scale*0.3, style, paints, canvas.Bounds().Dx())
		}
		for _, glyph := range output.Glyphs {
			x += glyphAdvance(output, glyph) * lineScaleX
		}
	}
	return nil
}

func quantizedTextPaints(paints []KiwiPaint) []KiwiPaint {
	result := append([]KiwiPaint(nil), paints...)
	for i, p := range result {
		if p.Color == nil || p.Type != "SOLID" {
			continue
		}
		color := *p.Color
		alpha := textPaintAlpha(color, textPaintOpacity(p))
		color.A = 255
		result[i].Color = &color
		result[i].HasOpacity = true
		result[i].Opacity = math.Round(float64(float32(alpha)*255)) / 255
	}
	return result
}

func canBatchGlyphs(paints []KiwiPaint) bool {
	return len(paints) == 1 && paints[0].Color != nil && (paints[0].Type == "SOLID" || paints[0].Type == "") && (!paints[0].HasVisible || paints[0].Visible) && activeGoGPU() != nil
}

func (scene *kiwiScene) drawTextOnBackdrop(window renderWindow, bounds image.Rectangle, lines []goTextLine, node *KiwiNode, style goTextStyle, scale float64, samples glyphSampling) bool {
	area := bounds.Add(window.backdropOrigin)
	if window.backdrop == nil {
		return false
	}
	visible := bounds.Intersect(window.backdrop.Rect.Sub(window.backdropOrigin))
	if !window.clip.Empty() {
		visible = visible.Intersect(window.clip)
	}
	if visible.Empty() {
		return true
	}
	decoration := strings.ToUpper(style.decoration)
	if strings.Contains(decoration, "UNDERLINE") || strings.Contains(decoration, "STRIKE") {
		return false
	}
	paints := sceneTextPaints(node, style)
	if !canBatchGlyphs(paints) {
		return false
	}
	if samples.quantizePaint {
		paints = quantizedTextPaints(paints)
	}
	target := *window.backdrop.SubImage(visible.Add(window.backdropOrigin)).(*image.NRGBA)
	target.Rect = visible
	var batch glyphBatch
	if window.textKey != nil {
		batch.keys = make([]glyphKey, 0, 16)
	}
	for _, line := range lines {
		x := textLineX(node, line, scale) + window.offset.x
		hscale := lineScaleXValue(line)
		for _, output := range line.runs {
			if output.Face == nil || output.Size == 0 || len(batch.boxes)+len(output.Glyphs) > 4096 {
				return false
			}
			var err error
			x, err = batch.collect(&target, output, x, line.baseline, paints, node, scale, hscale, samples)
			if err != nil || batch.failed {
				return false
			}
		}
	}
	if !batch.drawOnBackdrop(&target, paints[0], window, area) {
		return false
	}
	if window.textKey != nil && len(batch.keys) > 0 && len(batch.keys) == len(batch.boxes) {
		ink := *paints[0].Color
		paint := KiwiPaint{Color: &ink, Opacity: paints[0].Opacity, HasOpacity: paints[0].HasOpacity}
		scene.update.saveText(*window.textKey, savedText{bounds, visible, batch.boxes, batch.keys, paint})
	}
	return true
}

func (batch *glyphBatch) drawOnBackdrop(target *image.NRGBA, paint KiwiPaint, window renderWindow, area image.Rectangle) bool {
	// 透明背景和 SSAA 下先按原先的透明离屏层量化，再与目标像素合成。
	// 普通 Over 不会把不透明像素变成半透明。透明底板则要先确认
	// 待提交的图层是否已将整个文字区域覆盖为不透明。
	// 原离屏层按整个文字框判断底板是否可复制，超出画布时必须先在透明层量化。
	isolated := window.supersampled || !area.In(window.backdrop.Rect)
	if !isolated {
		window.batch.wait()
		backdrop := window.backdrop.SubImage(area).(*image.NRGBA)
		isolated = !backdrop.Opaque()
		if b := window.batch; isolated && b != nil && b.bounds.Overlaps(area.Sub(window.backdrop.Rect.Min)) {
			b.flush()
			isolated = !backdrop.Opaque()
		}
	}
	return batch.draw(target, paint, isolated, window.batch, window.backdropOrigin)
}

func (batch *glyphBatch) collect(canvas *image.NRGBA, output shaping.Output, pen, baseline float64, paints []KiwiPaint, node *KiwiNode, scale, hscale float64, samples glyphSampling) (float64, error) {
	pixelScale := float64(output.Size) / 64 / float64(output.Face.Upem())
	samples.batch = batch
	for _, glyph := range output.Glyphs {
		if glyph.GlyphID != 0 && (glyph.Width != 0 || glyph.Height != 0) {
			outline, ok := output.Face.GlyphData(glyph.GlyphID).(tfont.GlyphOutline)
			if !ok {
				batch.failed = true
				break
			}
			dotX := pen + float64(glyph.XOffset)/64*hscale
			dotY := baseline - float64(glyph.YOffset)/64
			if err := drawGlyphOutline(canvas, outline, dotX, dotY, pixelScale, hscale, paints, node, scale, samples); err != nil {
				return pen, err
			}
			if batch.failed {
				break
			}
		}
		pen += glyphAdvance(output, glyph) * hscale
	}
	return pen, nil
}

func drawShapedOutput(canvas *image.NRGBA, output shaping.Output, x, baseline float64, paints []KiwiPaint, node *KiwiNode, scale, hscale float64, samples glyphSampling) error {
	if output.Face == nil || output.Size == 0 {
		return errors.New("塑形结果缺少字体")
	}
	if hscale <= 0 {
		hscale = 1
	}
	pixelScale := float64(output.Size) / 64 / float64(output.Face.Upem())
	if len(output.Glyphs) > 0 && len(output.Glyphs) <= 128 && canBatchGlyphs(paints) {
		batch := glyphBatch{}
		if _, err := batch.collect(canvas, output, x, baseline, paints, node, scale, hscale, samples); err != nil {
			return err
		}
		if !batch.failed && batch.draw(canvas, paints[0], false, nil, image.Point{}) {
			return nil
		}
	}
	for _, glyph := range output.Glyphs {
		if glyph.GlyphID == 0 || (glyph.Width == 0 && glyph.Height == 0) {
			x += glyphAdvance(output, glyph) * hscale
			continue
		}
		dotX := x + float64(glyph.XOffset)/64*hscale
		dotY := baseline - float64(glyph.YOffset)/64
		if err := drawGlyphData(canvas, output.Face.GlyphData(glyph.GlyphID), glyph, output, dotX, dotY, pixelScale, hscale, paints, node, scale, samples); err != nil {
			return err
		}
		x += glyphAdvance(output, glyph) * hscale
	}
	return nil
}

func drawGlyphData(canvas *image.NRGBA, data tfont.GlyphData, glyph shaping.Glyph, output shaping.Output, originX, originY, scale, hscale float64, paints []KiwiPaint, node *KiwiNode, sceneScale float64, samples glyphSampling) error {
	switch value := data.(type) {
	case tfont.GlyphOutline:
		return drawGlyphOutline(canvas, value, originX, originY, scale, hscale, paints, node, sceneScale, samples)
	case tfont.GlyphBitmap:
		// sbix 同时提供的轮廓可能仅用于占位，彩色位图优先。
		colorBitmap := value.Format == tfont.PNG || value.Format == tfont.JPG || value.Format == tfont.TIFF
		if colorBitmap && drawGlyphBitmap(canvas, value, glyph, output, originX, originY) == nil {
			return nil
		}
		if value.Outline != nil && len(value.Outline.Segments) > 0 {
			if err := drawGlyphOutline(canvas, *value.Outline, originX, originY, scale, hscale, paints, node, sceneScale, samples); err == nil {
				return nil
			}
		}
		if colorBitmap || drawGlyphBitmap(canvas, value, glyph, output, originX, originY) != nil {
			drawMissingGlyph(canvas, glyph, output, originX, originY, paints, node, sceneScale)
		}
		return nil
	case tfont.GlyphSVG:
		if value.Outline.Segments != nil {
			return drawGlyphOutline(canvas, value.Outline, originX, originY, scale, hscale, paints, node, sceneScale, samples)
		}
		drawMissingGlyph(canvas, glyph, output, originX, originY, paints, node, sceneScale)
		return nil
	default:
		drawMissingGlyph(canvas, glyph, output, originX, originY, paints, node, sceneScale)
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
		decoded, err := decodeRenderBitmap(bitmap.Data)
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
	rect := image.Rect(left, top, left+width, top+height)
	if !rect.Overlaps(canvas.Rect) {
		return nil
	}
	// 保持完整字形的采样比例，只裁剪目标写入区域。
	scaleRenderImage(canvas, rect, source, source.Bounds(), true)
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

func drawMissingGlyph(canvas *image.NRGBA, glyph shaping.Glyph, output shaping.Output, originX, originY float64, paints []KiwiPaint, node *KiwiNode, scale float64) {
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
	drawTextMask(canvas, mask, rect.Min, paints, node, scale)
}

// FusionCore 的 512..1024 文字块先在两倍画布采样，再把四个像素按预乘
// 覆盖率合并。高值正好半格时使用向下舍入，形成原生图中的 131/135/... 档。
func downsampleText2(source *image.NRGBA) *image.NRGBA {
	width, height := source.Rect.Dx()/2, source.Rect.Dy()/2
	result := image.NewNRGBA(image.Rect(0, 0, width, height))
	if gpuImageResample(source, result.Pix, width, height, gpuImageSSAA) {
		return result
	}
	downsampleText2CPU(source, result)
	return result
}

func downsampleText2CPU(source, result *image.NRGBA) {
	width, height := result.Rect.Dx(), result.Rect.Dy()
	for y := 0; y < height; y++ {
		for x := 0; x < width; x++ {
			var premul [3]int
			alpha := 0
			for dy := 0; dy < 2; dy++ {
				for dx := 0; dx < 2; dx++ {
					sourceOffset := (2*y+dy)*source.Stride + (2*x+dx)*4
					a := int(source.Pix[sourceOffset+3])
					alpha += a
					premul[0] += int(source.Pix[sourceOffset]) * a / 255
					premul[1] += int(source.Pix[sourceOffset+1]) * a / 255
					premul[2] += int(source.Pix[sourceOffset+2]) * a / 255
				}
			}
			outAlpha := int(averageFour(alpha))
			destinationOffset := result.PixOffset(x, y)
			result.Pix[destinationOffset+3] = uint8(outAlpha)
			if outAlpha != 0 {
				for channel := 0; channel < 3; channel++ {
					outPremul := (premul[channel] + 2) / 4
					result.Pix[destinationOffset+channel] = uint8(min(255, (outPremul*255+outAlpha/2)/outAlpha))
				}
			}
		}
	}
}

func drawGlyphOutline(canvas *image.NRGBA, outline tfont.GlyphOutline, originX, originY, scale, hscale float64, paints []KiwiPaint, node *KiwiNode, sceneScale float64, samples glyphSampling) error {
	if len(outline.Segments) == 0 {
		return nil
	}
	if hscale <= 0 {
		hscale = 1
	}
	scaleX := scale * hscale
	minX, minY := math.Inf(1), math.Inf(1)
	maxX, maxY := math.Inf(-1), math.Inf(-1)
	for _, segment := range outline.Segments {
		for _, point := range segment.ArgsSlice() {
			x := originX + float64(point.X)*scaleX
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
	quality := samples.grid
	if samples.regular {
		quality = 4
	}
	box := image.Rect(left, top, right, bottom)
	origin := pathPoint{originX - float64(left), originY - float64(top)}
	if max(box.Dx(), box.Dy()) > atlasMaxSide {
		samples.atlas = nil
	}
	if samples.atlas != nil {
		samples.key = outlineKey(outline, origin, scaleX, scale, box.Size(), samples)
		if samples.batch != nil && samples.batch.keys != nil {
			samples.batch.keys = append(samples.batch.keys, samples.key)
		}
		if cell := samples.atlas.lookup(samples.key, box.Size()); cell.alpha != nil {
			if samples.batch != nil {
				samples.batch.atlas = samples.atlas.page.buffer
				samples.batch.add(box, coverageSpans{data: cell.alpha[:0], atlasWord: cell.word}, 0)
			} else {
				mask := &image.Alpha{Pix: cell.alpha, Stride: box.Dx(), Rect: box.Sub(box.Min)}
				drawTextMask(canvas, mask, box.Min, paints, node, sceneScale)
			}
			return nil
		}
	}
	edges, err := glyphEdgesAnisotropic(outline, origin, scaleX, scale, quality)
	if err != nil {
		return err
	}
	if samples.batch != nil {
		return sampleGlyph(&image.Alpha{Rect: image.Rect(left, top, right, bottom)}, edges, samples)
	}
	mask := image.NewAlpha(image.Rect(0, 0, right-left, bottom-top))
	if err := sampleGlyph(mask, edges, samples); err != nil {
		return err
	}
	drawTextMask(canvas, mask, image.Pt(left, top), paints, node, sceneScale)
	return nil
}

func drawTextMask(canvas *image.NRGBA, mask *image.Alpha, offset image.Point, paints []KiwiPaint, node *KiwiNode, scale float64) {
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
			drawMaskColor(canvas, mask, offset, *paint.Color, opacity)
		case "GRADIENT_LINEAR", "GRADIENT_RADIAL":
			drawMaskGradient(canvas, mask, offset, paint, node, scale)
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

func drawMaskColor(canvas *image.NRGBA, mask *image.Alpha, offset image.Point, fill KiwiColor, opacity float64) {
	red, green, blue := normalizeKiwiRGB(fill)
	value := color.NRGBA{R: paintClampByte(red), G: paintClampByte(green), B: paintClampByte(blue)}
	strength := float64(float32(textPaintAlpha(fill, opacity)))
	// 实心区域与背景混合时先量化剩余透射率，边缘覆盖率仍按最近值量化。
	fullAlpha := 255 - byte(math.Round(255*(1-strength)))
	area := mask.Rect.Sub(mask.Rect.Min).Add(offset).Intersect(canvas.Rect)
	if area.Empty() {
		return
	}
	value.A = fullAlpha
	p := pixelParams{op: pixelGlyph, color: packedColor(value)}
	p.extra[0] = float32(strength)
	if p.submit(colorPlane(canvas, area), pixelPlane{}, alphaPlane(mask, area.Sub(offset).Add(mask.Rect.Min))) {
		return
	}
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
			dst := canvas.NRGBAAt(px, py)
			if dst.A == 255 {
				// 图集覆盖率与油墨透明度相乘后直接混合，最后才写回八位颜色。
				a := float64(alpha) * strength / 255
				dst.R = byte(math.RoundToEven(float64(dst.R)*(1-a) + float64(value.R)*a))
				dst.G = byte(math.RoundToEven(float64(dst.G)*(1-a) + float64(value.G)*a))
				dst.B = byte(math.RoundToEven(float64(dst.B)*(1-a) + float64(value.B)*a))
				canvas.SetNRGBA(px, py, dst)
				continue
			}
			source := value
			if alpha == 255 {
				source.A = fullAlpha
			} else {
				source.A = byte(math.Round(float64(alpha) * strength))
			}
			canvas.SetNRGBA(px, py, goTextBlendNRGBA(dst, source))
		}
	}
}

func drawMaskGradient(canvas *image.NRGBA, mask *image.Alpha, offset image.Point, paint KiwiPaint, node *KiwiNode, scale float64) {
	stops := paint.Stops
	if len(stops) < 2 {
		if paint.Color != nil {
			drawMaskColor(canvas, mask, offset, *paint.Color, textPaintOpacity(paint))
		}
		return
	}
	source, err := makeFillSource(paint, node)
	if err != nil || source.ramp == nil {
		drawMaskColor(canvas, mask, offset, stops[0].Color, textPaintOpacity(paint))
		return
	}
	for y := 0; y < mask.Bounds().Dy(); y++ {
		for x := 0; x < mask.Bounds().Dx(); x++ {
			alpha := mask.AlphaAt(x, y).A
			if alpha == 0 {
				continue
			}
			px, py := offset.X+x, offset.Y+y
			red, green, blue, opacity := source.sample((float64(px)+0.5)/scale, (float64(py)+0.5)/scale)
			blendNRGBA(canvas, px, py, red, green, blue, opacity*float64(alpha)/255)
		}
	}
}

func textPaintAlpha(value KiwiColor, opacity float64) float64 {
	alpha := value.A
	if alpha > 1 {
		alpha /= 255
	}
	if opacity > 1 {
		opacity /= 255
	}
	return paintClamp01(alpha) * paintClamp01(opacity)
}

func textPaintColor(value KiwiColor, opacity float64) color.NRGBA {
	red, green, blue := normalizeKiwiRGB(value)
	return color.NRGBA{R: paintClampByte(red), G: paintClampByte(green), B: paintClampByte(blue), A: paintClampByte(255 * textPaintAlpha(value, opacity))}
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
		fillRenderRect(canvas, rect, color.NRGBA{A: 255}, false)
		return
	}
	value := paint[0]
	if value.Color == nil {
		return
	}
	colorValue := textPaintColor(*value.Color, 1)
	fillRenderRect(canvas, rect, colorValue, false)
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
		}
		// 新版 macOS 将苹方放在 AssetsV2（MobileAsset）中，原生 CoreText 能直接读取。
		if matches, _ := filepath.Glob("/System/Library/AssetsV2/com_apple_MobileAsset_Font*/*/AssetData/PingFang.ttc"); len(matches) > 0 {
			sort.Strings(matches)
			candidates = append(candidates, matches...)
		}
		candidates = append(candidates,
			"/System/Library/Fonts/Supplemental/Arial Unicode.ttf",
			"/System/Library/Fonts/Supplemental/NotoSansCJK-Regular.ttc",
			"/System/Library/Fonts/Apple Color Emoji.ttc",
		)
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
