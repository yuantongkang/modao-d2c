package modao

import (
	"encoding/base64"
	"encoding/json"
	"fmt"
	"html"
	"math"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"unicode"
)

// CodegenTargets lists all 12 supported code generation targets (10 外部设计工具
// targets plus Vue and Vue+Tailwind).
var CodegenTargets = []string{
	"html",
	"react",
	"vue",
	"svelte",
	"styled-components",
	"tailwind",
	"react-tailwind",
	"vue-tailwind",
	"twig",
	"flutter",
	"swiftui",
	"compose",
}

// ProjectFormats lists all supported starter project export formats.
var ProjectFormats = []string{
	"html",
	"vite",
	"vue-vite",
	"nextjs",
	"svelte",
	"styled-components",
	"twig",
	"flutter",
	"swiftui",
	"compose",
}

const (
	DefaultConvertTarget = "react-tailwind"
	MaxConvertLayers     = 4000
	MaxConvertDepth      = 100
	MaxHTTPConvertBytes  = 2 << 20
	MaxProjectImageBytes = 25 << 20
)

// CodegenOptions controls multi-target code generation and starter project packaging.
type CodegenOptions struct {
	Target              string            `json:"target,omitempty"`
	LayerID             string            `json:"layerId,omitempty"`
	Responsive          bool              `json:"responsive,omitempty"`
	Assets              map[string][]byte `json:"-"`
	AssetPrefix         string            `json:"assetPrefix,omitempty"`
	EmbedImages         bool              `json:"embedImages,omitempty"`
	EmbedVectors        bool              `json:"embedVectors,omitempty"`
	ShowLayerNames      bool              `json:"showLayerNames,omitempty"`
	UseColorVariables   bool              `json:"useColorVariables,omitempty"`
	TailwindV4          *bool             `json:"useTailwind4,omitempty"`
	TailwindPrefix      string            `json:"customTailwindPrefix,omitempty"`
	TailwindSpacing     string            `json:"tailwindSpacing,omitempty"`
	BaseFontSize        float64           `json:"baseFontSize,omitempty"`
	RoundTailwindValues bool              `json:"roundTailwindValues,omitempty"`
	RoundTailwindColors bool              `json:"roundTailwindColors,omitempty"`
	ThresholdPercent    float64           `json:"thresholdPercent,omitempty"`
	FlutterMode         string            `json:"flutterGenerationMode,omitempty"` // snippet | stateless | fullApp
	SwiftUIMode         string            `json:"swiftUIGenerationMode,omitempty"` // snippet | struct | preview
	ComposeMode         string            `json:"composeGenerationMode,omitempty"` // snippet | composable | screen
	ProjectFormat       string            `json:"projectFormat,omitempty"`
	ProjectName         string            `json:"projectName,omitempty"`
}

func (o CodegenOptions) useTailwind4() bool {
	if o.TailwindV4 == nil {
		return true
	}
	return *o.TailwindV4
}

func (o CodegenOptions) baseFontSize() float64 {
	if o.BaseFontSize > 0 && !math.IsNaN(o.BaseFontSize) && !math.IsInf(o.BaseFontSize, 0) {
		return o.BaseFontSize
	}
	return 16
}

func (o CodegenOptions) thresholdPercent() float64 {
	if o.ThresholdPercent > 0 && !math.IsNaN(o.ThresholdPercent) && !math.IsInf(o.ThresholdPercent, 0) {
		return o.ThresholdPercent
	}
	return 15
}

func (o CodegenOptions) flutterMode() string {
	switch strings.TrimSpace(o.FlutterMode) {
	case "stateless", "fullApp", "snippet":
		return strings.TrimSpace(o.FlutterMode)
	default:
		return "snippet"
	}
}

func (o CodegenOptions) swiftUIMode() string {
	switch strings.TrimSpace(o.SwiftUIMode) {
	case "struct", "preview", "snippet":
		return strings.TrimSpace(o.SwiftUIMode)
	default:
		return "snippet"
	}
}

func (o CodegenOptions) composeMode() string {
	switch strings.TrimSpace(o.ComposeMode) {
	case "composable", "screen", "snippet":
		return strings.TrimSpace(o.ComposeMode)
	default:
		return "snippet"
	}
}

func NormalizeCodegenTarget(raw string) (string, error) {
	t := strings.ToLower(strings.TrimSpace(raw))
	if t == "" {
		return DefaultConvertTarget, nil
	}
	if slices.Contains(CodegenTargets, t) {
		return t, nil
	}
	return "", fmt.Errorf("不支持的目标格式 %q；可选：%s", raw, strings.Join(CodegenTargets, ", "))
}

func IsValidProjectFormat(raw string) bool {
	return slices.Contains(ProjectFormats, strings.ToLower(strings.TrimSpace(raw)))
}

type GeneratedFile struct {
	Name string `json:"name"`
	Code string `json:"code"`
}

type LayerInfo struct {
	ID          string  `json:"id"`
	Name        string  `json:"name"`
	Type        string  `json:"type"`
	ParentID    string  `json:"parentId,omitempty"`
	Width       float64 `json:"width"`
	Height      float64 `json:"height"`
	ComponentID string  `json:"componentId,omitempty"`
}

type AssetRef struct {
	NodeID   string `json:"nodeId"`
	ImageRef string `json:"imageRef"`
	URL      string `json:"url,omitempty"`
}

type ExtractedTokens struct {
	Colors     []string          `json:"colors"`
	Spacing    []float64         `json:"spacing"`
	Typography []string          `json:"typography"`
	Radii      []string          `json:"radii,omitempty"`
	Variables  map[string]string `json:"variables,omitempty"`
}

type PaletteColor struct {
	Hex           string  `json:"hex"`
	Opacity       float64 `json:"opacity,omitempty"`
	TailwindName  string  `json:"tailwindName,omitempty"`
	ContrastWhite float64 `json:"contrastWhite"`
	ContrastBlack float64 `json:"contrastBlack"`
}

type PaletteGradient struct {
	Type       string `json:"type"`
	CSSPreview string `json:"cssPreview"`
}

type ColorPalette struct {
	Colors    []PaletteColor    `json:"colors"`
	Gradients []PaletteGradient `json:"gradients,omitempty"`
}

type FlutterDependencies struct {
	Material bool `json:"material"`
	Grid     bool `json:"grid"`
	Launcher bool `json:"launcher"`
}

type ProjectMetadata struct {
	Kind         string               `json:"kind"`
	Entry        string               `json:"entry,omitempty"`
	Dependencies *FlutterDependencies `json:"dependencies,omitempty"`
}

type InspectResult struct {
	Layers      []LayerInfo          `json:"layers"`
	Components  []SpecComponentUsage `json:"components"`
	Assets      []AssetRef           `json:"assets"`
	Tokens      ExtractedTokens      `json:"tokens"`
	Palette     ColorPalette         `json:"palette"`
	Diagnostics []string             `json:"diagnostics"`
}

type ConvertResult struct {
	Target      string               `json:"target"`
	Code        string               `json:"code"`
	CSS         string               `json:"css,omitempty"`
	TextStyles  string               `json:"textStyles"`
	Files       []GeneratedFile      `json:"files"`
	Layers      []LayerInfo          `json:"layers"`
	Components  []SpecComponentUsage `json:"components"`
	Assets      []AssetRef           `json:"assets"`
	Tokens      ExtractedTokens      `json:"tokens"`
	Palette     ColorPalette         `json:"palette"`
	Diagnostics []string             `json:"diagnostics"`
	Nodes       int                  `json:"nodes"`
	Project     *ProjectMetadata     `json:"project,omitempty"`
	BinaryFiles map[string][]byte    `json:"-"`
}

type CapabilitiesInfo struct {
	Targets           []string `json:"targets"`
	ProjectFormats    []string `json:"projectFormats"`
	DefaultTarget     string   `json:"defaultTarget"`
	MaxLayers         int      `json:"maxLayers"`
	MaxDepth          int      `json:"maxDepth"`
	MaxRequestBytes   int      `json:"maxRequestBytes"`
	Inputs            []string `json:"inputs"`
	ResponsivePattern string   `json:"responsivePattern"`
	Limitations       []string `json:"limitations"`
	GoRenderer        string   `json:"goRenderer"`
}

func Capabilities() CapabilitiesInfo {
	return CapabilitiesInfo{
		Targets:         slices.Clone(CodegenTargets),
		ProjectFormats:  slices.Clone(ProjectFormats),
		DefaultTarget:   DefaultConvertTarget,
		MaxLayers:       MaxConvertLayers,
		MaxDepth:        MaxConvertDepth,
		MaxRequestBytes: MaxHTTPConvertBytes,
		Inputs: []string{
			"modao design-spec.json (schemaVersion=1)",
			"modao dsl.json (pixTreeDslNodes)",
			"Figma REST node",
			"Figma node array (supports Name @ 360 / Name @ 768 responsive variants)",
			"Figma JSON_REST_V1 export",
			"Figma GET /v1/files/:key/nodes response",
		},
		ResponsivePattern: "Name @ <width>[px] (e.g. Card @ 360, Card @ 768, Card @ 1200)",
		Limitations: []string{
			"未提供本地切图时，图片填充使用占位图；可用 --asset 或 modao-d2c assets / slice 导出真实资源。",
			"请结合 diagnostics 与目标平台实测核对网格轨道、变量绑定、混合文本、阴影扩散与矢量路径。",
		},
		GoRenderer: GoPNGRenderer,
	}
}

// --- Shared color, math, formatting, and SVG helpers ---

type rgbaColor struct {
	R, G, B int
	A       float64
}

var (
	reHex6 = regexp.MustCompile(`^#([0-9a-fA-F]{6})$`)
	reHex8 = regexp.MustCompile(`^#([0-9a-fA-F]{8})$`)
	reRGBA = regexp.MustCompile(`^rgba?\(\s*([0-9.]+)\s*,\s*([0-9.]+)\s*,\s*([0-9.]+)(?:\s*,\s*([0-9.]+))?\s*\)$`)
)

func parseColorString(s string) (rgbaColor, bool) {
	s = strings.TrimSpace(s)
	if m := reHex6.FindStringSubmatch(s); m != nil {
		v, err := strconv.ParseUint(m[1], 16, 32)
		if err != nil {
			return rgbaColor{}, false
		}
		return rgbaColor{R: int((v >> 16) & 0xff), G: int((v >> 8) & 0xff), B: int(v & 0xff), A: 1}, true
	}
	if m := reHex8.FindStringSubmatch(s); m != nil {
		v, err := strconv.ParseUint(m[1], 16, 32)
		if err != nil {
			return rgbaColor{}, false
		}
		return rgbaColor{
			R: int((v >> 24) & 0xff),
			G: int((v >> 16) & 0xff),
			B: int((v >> 8) & 0xff),
			A: float64(v&0xff) / 255.0,
		}, true
	}
	if m := reRGBA.FindStringSubmatch(s); m != nil {
		r, err1 := strconv.ParseFloat(m[1], 64)
		g, err2 := strconv.ParseFloat(m[2], 64)
		b, err3 := strconv.ParseFloat(m[3], 64)
		if err1 != nil || err2 != nil || err3 != nil {
			return rgbaColor{}, false
		}
		a := 1.0
		if m[4] != "" {
			if parsed, err := strconv.ParseFloat(m[4], 64); err == nil {
				a = clamp01(parsed)
			}
		}
		return rgbaColor{R: clamp255(int(math.Round(r))), G: clamp255(int(math.Round(g))), B: clamp255(int(math.Round(b))), A: a}, true
	}
	switch strings.ToLower(s) {
	case "white":
		return rgbaColor{R: 255, G: 255, B: 255, A: 1}, true
	case "black":
		return rgbaColor{R: 0, G: 0, B: 0, A: 1}, true
	}
	return rgbaColor{}, false
}

func (c rgbaColor) hex6() string {
	return fmt.Sprintf("#%02X%02X%02X", clamp255(c.R), clamp255(c.G), clamp255(c.B))
}

func (c rgbaColor) hex6Lower() string {
	return fmt.Sprintf("#%02x%02x%02x", clamp255(c.R), clamp255(c.G), clamp255(c.B))
}

func (c rgbaColor) css() string {
	if c.A >= 0.995 {
		return c.hex6()
	}
	return fmt.Sprintf("rgba(%d, %d, %d, %s)", clamp255(c.R), clamp255(c.G), clamp255(c.B), fmtCodeNum(round2(c.A)))
}

func (c rgbaColor) argbHex() string {
	a := clamp255(int(math.Round(clamp01(c.A) * 255)))
	return fmt.Sprintf("0x%02X%02X%02X%02X", a, clamp255(c.R), clamp255(c.G), clamp255(c.B))
}

func relativeLuminance(c rgbaColor) float64 {
	channel := func(v int) float64 {
		s := float64(clamp255(v)) / 255.0
		if s <= 0.03928 {
			return s / 12.92
		}
		return math.Pow((s+0.055)/1.055, 2.4)
	}
	return 0.2126*channel(c.R) + 0.7152*channel(c.G) + 0.0722*channel(c.B)
}

func contrastRatio(a, b rgbaColor) float64 {
	l1 := relativeLuminance(a)
	l2 := relativeLuminance(b)
	if l1 < l2 {
		l1, l2 = l2, l1
	}
	return round2((l1 + 0.05) / (l2 + 0.05))
}

func fmtCodeNum(v float64) string {
	if math.IsNaN(v) || math.IsInf(v, 0) {
		return "0"
	}
	r := round2(v)
	if r == 0 {
		return "0"
	}
	return strconv.FormatFloat(r, 'f', -1, 64)
}

func toPascalIdent(raw, fallback string) string {
	var parts []string
	var cur strings.Builder
	for _, r := range raw {
		if unicode.IsLetter(r) || unicode.IsDigit(r) {
			if r <= 127 {
				cur.WriteRune(r)
			}
		} else if cur.Len() > 0 {
			parts = append(parts, cur.String())
			cur.Reset()
		}
	}
	if cur.Len() > 0 {
		parts = append(parts, cur.String())
	}
	var out strings.Builder
	for _, p := range parts {
		if p == "" {
			continue
		}
		out.WriteString(strings.ToUpper(p[:1]))
		if len(p) > 1 {
			out.WriteString(p[1:])
		}
	}
	res := out.String()
	if res == "" {
		res = fallback
	}
	if res[0] >= '0' && res[0] <= '9' {
		res = "Component" + res
	}
	if res == "React" {
		res = "ReactComponent"
	}
	return res
}

func toKebabIdent(raw, fallback string) string {
	var out strings.Builder
	prevDash := false
	for _, r := range strings.ToLower(raw) {
		if (r >= 'a' && r <= 'z') || (r >= '0' && r <= '9') {
			out.WriteRune(r)
			prevDash = false
		} else if !prevDash && out.Len() > 0 {
			out.WriteByte('-')
			prevDash = true
		}
	}
	res := strings.Trim(out.String(), "-")
	if res == "" {
		return fallback
	}
	if res[0] >= '0' && res[0] <= '9' {
		res = fallback + "-" + res
	}
	return res
}

func indentLines(s string, spaces int) string {
	if s == "" || spaces <= 0 {
		return s
	}
	pad := strings.Repeat(" ", spaces)
	lines := strings.Split(s, "\n")
	for i, l := range lines {
		if l != "" {
			lines[i] = pad + l
		}
	}
	return strings.Join(lines, "\n")
}

func escapeQuotedString(s string) string {
	b, _ := json.Marshal(s)
	return string(b)
}

func escapeDartString(s string) string {
	r := strings.NewReplacer(
		`\`, `\\`,
		`'`, `\'`,
		`$`, `\$`,
		"\n", `\n`,
		"\r", `\r`,
		"\t", `\t`,
	)
	return "'" + r.Replace(s) + "'"
}

func escapeSwiftString(s string) string {
	r := strings.NewReplacer(
		`\`, `\\`,
		`"`, `\"`,
		"\n", `\n`,
		"\r", `\r`,
		"\t", `\t`,
	)
	return `"` + r.Replace(s) + `"`
}

func escapeKotlinString(s string) string {
	r := strings.NewReplacer(
		`\`, `\\`,
		`"`, `\"`,
		`$`, `\$`,
		"\n", `\n`,
		"\r", `\r`,
		"\t", `\t`,
	)
	return `"` + r.Replace(s) + `"`
}

func parseRadiusValues(radius string) (tl, tr, br, bl float64, uniform bool, ok bool) {
	radius = strings.TrimSpace(radius)
	if radius == "" {
		return 0, 0, 0, 0, false, false
	}
	fields := strings.Fields(radius)
	parsePx := func(s string) (float64, bool) {
		s = strings.TrimSuffix(strings.TrimSpace(s), "px")
		v, err := strconv.ParseFloat(s, 64)
		if err != nil || math.IsNaN(v) || v < 0 {
			return 0, false
		}
		return round2(v), true
	}
	switch len(fields) {
	case 1:
		v, valid := parsePx(fields[0])
		if !valid || v == 0 {
			return 0, 0, 0, 0, false, false
		}
		return v, v, v, v, true, true
	case 4:
		v1, ok1 := parsePx(fields[0])
		v2, ok2 := parsePx(fields[1])
		v3, ok3 := parsePx(fields[2])
		v4, ok4 := parsePx(fields[3])
		if !ok1 || !ok2 || !ok3 || !ok4 {
			return 0, 0, 0, 0, false, false
		}
		if v1 == 0 && v2 == 0 && v3 == 0 && v4 == 0 {
			return 0, 0, 0, 0, false, false
		}
		return v1, v2, v3, v4, v1 == v2 && v2 == v3 && v3 == v4, true
	}
	return 0, 0, 0, 0, false, false
}

func primaryFillPaint(n *SpecNode) *SpecPaint {
	if len(n.FillPaints) > 0 {
		return &n.FillPaints[0]
	}
	if len(n.Fills) > 0 {
		c := n.Fills[0]
		if strings.HasPrefix(c, "image:") {
			return &SpecPaint{Type: "IMAGE", ImageHash: strings.TrimPrefix(c, "image:")}
		}
		if _, ok := parseColorString(c); ok {
			return &SpecPaint{Type: "SOLID", Color: c}
		}
	}
	return nil
}

func primaryStroke(n *SpecNode) (weight float64, color string, align string, dashed bool) {
	if sd := n.StrokeDetails; sd != nil && len(sd.Paints) > 0 {
		weight = sd.Weight
		if weight == 0 {
			weight = max(sd.Top, sd.Right, sd.Bottom, sd.Left)
		}
		if sd.Paints[0].Color != "" {
			color = sd.Paints[0].Color
		} else if len(sd.Paints[0].Stops) > 0 {
			color = sd.Paints[0].Stops[0].Color
		}
		align = sd.Align
		dashed = len(sd.DashPattern) > 0
		return weight, color, align, dashed
	}
	if len(n.Strokes) > 0 {
		wStr, c, ok := strings.Cut(n.Strokes[0], " ")
		if ok {
			if w, err := strconv.ParseFloat(strings.TrimSuffix(wStr, "px"), 64); err == nil {
				weight = round2(w)
			}
			color = c
		} else if _, valid := parseColorString(n.Strokes[0]); valid {
			weight = 1
			color = n.Strokes[0]
		}
	}
	return weight, color, align, dashed
}

func paintToCSSGradient(p SpecPaint) string {
	if len(p.Stops) == 0 {
		return ""
	}
	stops := make([]string, 0, len(p.Stops))
	for _, st := range p.Stops {
		stops = append(stops, fmt.Sprintf("%s %s%%", st.Color, fmtCodeNum(st.Position*100)))
	}
	joined := strings.Join(stops, ", ")
	switch p.Type {
	case "GRADIENT_LINEAR":
		return fmt.Sprintf("linear-gradient(%sdeg, %s)", fmtCodeNum(p.Angle), joined)
	case "GRADIENT_RADIAL":
		return fmt.Sprintf("radial-gradient(circle, %s)", joined)
	case "GRADIENT_ANGULAR":
		return fmt.Sprintf("conic-gradient(from %sdeg, %s)", fmtCodeNum(p.Angle), joined)
	case "GRADIENT_DIAMOND":
		return fmt.Sprintf("radial-gradient(closest-side, %s)", joined)
	default:
		return ""
	}
}

func paintToCSSColor(p SpecPaint, useVars bool) string {
	if p.Type == "SOLID" {
		if useVars && p.VariableName != "" {
			return fmt.Sprintf("var(--%s, %s)", toKebabIdent(p.VariableName, "color"), p.Color)
		}
		return p.Color
	}
	if strings.HasPrefix(p.Type, "GRADIENT_") {
		return paintToCSSGradient(p)
	}
	return ""
}

func nodeHasImage(n *SpecNode) bool {
	if len(n.ImageHashes) > 0 {
		return true
	}
	for _, p := range n.FillPaints {
		if p.Type == "IMAGE" {
			return true
		}
	}
	return false
}

func placeholderImageURL(n *SpecNode, opts CodegenOptions) string {
	if data, ok := opts.Assets[n.ID]; ok {
		if opts.EmbedImages {
			return "data:image/png;base64," + base64.StdEncoding.EncodeToString(data)
		}
		if opts.AssetPrefix != "" {
			return opts.AssetPrefix + "layer-" + SafeName(n.ID) + ".png"
		}
		return "./layer-" + SafeName(n.ID) + ".png"
	}
	if opts.AssetPrefix != "" && opts.AssetPrefix != "remote" {
		return opts.AssetPrefix + "image-" + SafeName(n.ID) + ".png"
	}
	w := max(1, int(math.Round(n.W)))
	h := max(1, int(math.Round(n.H)))
	return fmt.Sprintf("https://placehold.co/%dx%d", w, h)
}

func renderNodeSVG(n *SpecNode, jsx bool) string {
	if strings.TrimSpace(n.SVG) != "" {
		svg := strings.TrimSpace(n.SVG)
		if jsx {
			svg = strings.ReplaceAll(svg, "fill-rule=", "fillRule=")
			svg = strings.ReplaceAll(svg, "clip-rule=", "clipRule=")
			svg = strings.ReplaceAll(svg, "stroke-width=", "strokeWidth=")
			svg = strings.ReplaceAll(svg, "stroke-linecap=", "strokeLinecap=")
			svg = strings.ReplaceAll(svg, "stroke-linejoin=", "strokeLinejoin=")
			svg = strings.ReplaceAll(svg, "stroke-dasharray=", "strokeDasharray=")
		}
		return svg
	}
	if len(n.FillGeometry) == 0 && len(n.StrokeGeometry) == 0 {
		return ""
	}
	w := fmtCodeNum(max(1, n.W))
	h := fmtCodeNum(max(1, n.H))
	fillColor := "currentColor"
	if p := primaryFillPaint(n); p != nil && p.Color != "" {
		fillColor = p.Color
	}
	strokeW, strokeColor, _, _ := primaryStroke(n)
	var b strings.Builder
	fmt.Fprintf(&b, `<svg width="%s" height="%s" viewBox="0 0 %s %s" fill="none" xmlns="http://www.w3.org/2000/svg">`, w, h, w, h)
	for _, d := range n.FillGeometry {
		fmt.Fprintf(&b, `<path d="%s" fill="%s" />`, html.EscapeString(d), html.EscapeString(fillColor))
	}
	for _, d := range n.StrokeGeometry {
		sc := strokeColor
		if sc == "" {
			sc = fillColor
		}
		sw := strokeW
		if sw <= 0 {
			sw = 1
		}
		if jsx {
			fmt.Fprintf(&b, `<path d="%s" stroke="%s" strokeWidth="%s" />`, html.EscapeString(d), html.EscapeString(sc), fmtCodeNum(sw))
		} else {
			fmt.Fprintf(&b, `<path d="%s" stroke="%s" stroke-width="%s" />`, html.EscapeString(d), html.EscapeString(sc), fmtCodeNum(sw))
		}
	}
	b.WriteString(`</svg>`)
	return b.String()
}

func isVectorLikeNode(n *SpecNode) bool {
	return n.Type == "VECTOR" || n.SVGSha != "" || n.Type == "STAR" ||
		n.Type == "BOOLEAN_OPERATION" || n.Type == "REGULAR_POLYGON" ||
		n.Type == "POLYGON" || n.Type == "LINE"
}

func cssBlendMode(mode string) string {
	switch strings.ToUpper(strings.TrimSpace(mode)) {
	case "", "NORMAL", "PASS_THROUGH":
		return ""
	case "DARKEN":
		return "darken"
	case "MULTIPLY":
		return "multiply"
	case "COLOR_BURN":
		return "color-burn"
	case "LIGHTEN":
		return "lighten"
	case "SCREEN":
		return "screen"
	case "COLOR_DODGE":
		return "color-dodge"
	case "OVERLAY":
		return "overlay"
	case "SOFT_LIGHT":
		return "soft-light"
	case "HARD_LIGHT":
		return "hard-light"
	case "DIFFERENCE":
		return "difference"
	case "EXCLUSION":
		return "exclusion"
	case "HUE":
		return "hue"
	case "SATURATION":
		return "saturation"
	case "COLOR":
		return "color"
	case "LUMINOSITY":
		return "luminosity"
	default:
		return ""
	}
}
