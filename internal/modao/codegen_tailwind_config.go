package modao

import (
	"math"
	"regexp"
	"strconv"
	"strings"
)

var tailwindColorPalette = map[string]string{
	"#000000": "black",
	"#ffffff": "white",
	"#f8fafc": "slate-50", "#f1f5f9": "slate-100", "#e2e8f0": "slate-200", "#cbd5e1": "slate-300", "#94a3b8": "slate-400", "#64748b": "slate-500", "#475569": "slate-600", "#334155": "slate-700", "#1e293b": "slate-800", "#0f172a": "slate-900", "#020617": "slate-950",
	"#f9fafb": "gray-50", "#f3f4f6": "gray-100", "#e5e7eb": "gray-200", "#d1d5db": "gray-300", "#9ca3af": "gray-400", "#6b7280": "gray-500", "#4b5563": "gray-600", "#374151": "gray-700", "#1f2937": "gray-800", "#111827": "gray-900", "#030712": "gray-950",
	"#fafafa": "neutral-50", "#f5f5f5": "neutral-100", "#e5e5e5": "neutral-200", "#d4d4d4": "neutral-300", "#a3a3a3": "neutral-400", "#737373": "neutral-500", "#525252": "neutral-600", "#404040": "neutral-700", "#262626": "neutral-800", "#171717": "neutral-900", "#0a0a0a": "neutral-950",
	"#fef2f2": "red-50", "#fee2e2": "red-100", "#fecaca": "red-200", "#fca5a5": "red-300", "#f87171": "red-400", "#ef4444": "red-500", "#dc2626": "red-600", "#b91c1c": "red-700", "#991b1b": "red-800", "#7f1d1d": "red-900", "#450a0a": "red-950",
	"#fff7ed": "orange-50", "#ffedd5": "orange-100", "#fed7aa": "orange-200", "#fdba74": "orange-300", "#fb923c": "orange-400", "#f97316": "orange-500", "#ea580c": "orange-600", "#c2410c": "orange-700", "#9a3412": "orange-800", "#7c2d12": "orange-900", "#431407": "orange-950",
	"#fffbeb": "amber-50", "#fef3c7": "amber-100", "#fde68a": "amber-200", "#fcd34d": "amber-300", "#fbbf24": "amber-400", "#f59e0b": "amber-500", "#d97706": "amber-600", "#b45309": "amber-700", "#92400e": "amber-800", "#78350f": "amber-900", "#451a03": "amber-950",
	"#fefce8": "yellow-50", "#fef9c3": "yellow-100", "#fef08a": "yellow-200", "#fde047": "yellow-300", "#facc15": "yellow-400", "#eab308": "yellow-500", "#ca8a04": "yellow-600", "#a16207": "yellow-700", "#854d0e": "yellow-800", "#713f12": "yellow-900", "#422006": "yellow-950",
	"#f0fdf4": "green-50", "#dcfce7": "green-100", "#bbf7d0": "green-200", "#86efac": "green-300", "#4ade80": "green-400", "#22c55e": "green-500", "#16a34a": "green-600", "#15803d": "green-700", "#166534": "green-800", "#14532d": "green-900", "#052e16": "green-950",
	"#ecfdf5": "emerald-50", "#d1fae5": "emerald-100", "#a7f3d0": "emerald-200", "#6ee7b7": "emerald-300", "#34d399": "emerald-400", "#10b981": "emerald-500", "#059669": "emerald-600", "#047857": "emerald-700", "#065f46": "emerald-800", "#064e3b": "emerald-900", "#022c22": "emerald-950",
	"#f0fdfa": "teal-50", "#ccfbf1": "teal-100", "#99f6e4": "teal-200", "#5eead4": "teal-300", "#2dd4bf": "teal-400", "#14b8a6": "teal-500", "#0d9488": "teal-600", "#0f766e": "teal-700", "#115e59": "teal-800", "#134e4a": "teal-900", "#042f2e": "teal-950",
	"#ecfeff": "cyan-50", "#cffafe": "cyan-100", "#a5f3fc": "cyan-200", "#67e8f9": "cyan-300", "#22d3ee": "cyan-400", "#06b6d4": "cyan-500", "#0891b2": "cyan-600", "#0e7490": "cyan-700", "#155e75": "cyan-800", "#164e63": "cyan-900", "#083344": "cyan-950",
	"#f0f9ff": "sky-50", "#e0f2fe": "sky-100", "#bae6fd": "sky-200", "#7dd3fc": "sky-300", "#38bdf8": "sky-400", "#0ea5e9": "sky-500", "#0284c7": "sky-600", "#0369a1": "sky-700", "#075985": "sky-800", "#0c4a6e": "sky-900", "#082f49": "sky-950",
	"#eff6ff": "blue-50", "#dbeafe": "blue-100", "#bfdbfe": "blue-200", "#93c5fd": "blue-300", "#60a5fa": "blue-400", "#3b82f6": "blue-500", "#2563eb": "blue-600", "#1d4ed8": "blue-700", "#1e40af": "blue-800", "#1e3a8a": "blue-900", "#172554": "blue-950",
	"#eef2ff": "indigo-50", "#e0e7ff": "indigo-100", "#c7d2fe": "indigo-200", "#a5b4fc": "indigo-300", "#818cf8": "indigo-400", "#6366f1": "indigo-500", "#4f46e5": "indigo-600", "#4338ca": "indigo-700", "#3730a3": "indigo-800", "#312e81": "indigo-900", "#1e1b4b": "indigo-950",
	"#f5f3ff": "violet-50", "#ede9fe": "violet-100", "#ddd6fe": "violet-200", "#c4b5fd": "violet-300", "#a78bfa": "violet-400", "#8b5cf6": "violet-500", "#7c3aed": "violet-600", "#6d28d9": "violet-700", "#5b21b6": "violet-800", "#4c1d95": "violet-900", "#2e1065": "violet-950",
	"#faf5ff": "purple-50", "#f3e8ff": "purple-100", "#e9d5ff": "purple-200", "#d8b4fe": "purple-300", "#c084fc": "purple-400", "#a855f7": "purple-500", "#9333ea": "purple-600", "#7e22ce": "purple-700", "#6b21a8": "purple-800", "#581c87": "purple-900", "#3b0764": "purple-950",
	"#fdf2f8": "pink-50", "#fce7f3": "pink-100", "#fbcfe8": "pink-200", "#f9a8d4": "pink-300", "#f472b6": "pink-400", "#ec4899": "pink-500", "#db2777": "pink-600", "#be185d": "pink-700", "#9d174d": "pink-800", "#831843": "pink-900", "#500724": "pink-950",
	"#fff1f2": "rose-50", "#ffe4e6": "rose-100", "#fecdd3": "rose-200", "#fda4af": "rose-300", "#fb7185": "rose-400", "#f43f5e": "rose-500", "#e11d48": "rose-600", "#be123c": "rose-700", "#9f1239": "rose-800", "#881337": "rose-900", "#4c0519": "rose-950",
}

type twColorEntry struct {
	hex  string
	name string
	rgb  rgbaColor
}

var twColorList []twColorEntry

func init() {
	twColorList = make([]twColorEntry, 0, len(tailwindColorPalette))
	for hex, name := range tailwindColorPalette {
		if c, ok := parseColorString(hex); ok {
			twColorList = append(twColorList, twColorEntry{hex: hex, name: name, rgb: c})
		}
	}
}

// NearestTailwindColor finds the closest Tailwind color name and hex for an RGB color.
func NearestTailwindColor(c rgbaColor) (name, hex string) {
	if c.R == 0 && c.G == 0 && c.B == 0 {
		return "black", "#000000"
	}
	if c.R == 255 && c.G == 255 && c.B == 255 {
		return "white", "#ffffff"
	}
	bestDist := math.MaxInt
	bestName, bestHex := "black", "#000000"
	for _, entry := range twColorList {
		dr := c.R - entry.rgb.R
		dg := c.G - entry.rgb.G
		db := c.B - entry.rgb.B
		d := dr*dr + dg*dg + db*db
		if d < bestDist || (d == bestDist && entry.name < bestName) {
			bestDist = d
			bestName = entry.name
			bestHex = entry.hex
		}
	}
	return bestName, bestHex
}

var (
	reTwSpacing = regexp.MustCompile(`^(\d+(?:\.\d+)?|\.\d+)(rem|px)$`)
	reTwV4Pref  = regexp.MustCompile(`[^a-z]`)
	reTwV3Pref  = regexp.MustCompile(`[^a-zA-Z0-9_-]`)
)

func parseTailwindSpacingPixels(opts CodegenOptions) float64 {
	root := opts.baseFontSize()
	if opts.TailwindSpacing == "" {
		return root / 4
	}
	raw := strings.ToLower(strings.TrimSpace(opts.TailwindSpacing))
	if m := reTwSpacing.FindStringSubmatch(raw); m != nil {
		amount, err := strconv.ParseFloat(m[1], 64)
		if err == nil && amount > 0 && !math.IsNaN(amount) && !math.IsInf(amount, 0) {
			if m[2] == "rem" {
				return amount * root
			}
			return amount
		}
	}
	return root / 4.0
}

func normalizedTailwindPrefix(opts CodegenOptions) string {
	raw := strings.TrimSpace(opts.TailwindPrefix)
	if raw == "" {
		return ""
	}
	if opts.useTailwind4() {
		return reTwV4Pref.ReplaceAllString(strings.ToLower(raw), "")
	}
	raw = strings.TrimSuffix(raw, ":")
	if strings.HasSuffix(strings.TrimSpace(opts.TailwindPrefix), ":") {
		raw += "-"
	}
	return reTwV3Pref.ReplaceAllString(raw, "")
}

func applyTailwindPrefix(classes []string, opts CodegenOptions) []string {
	prefix := normalizedTailwindPrefix(opts)
	if prefix == "" {
		return classes
	}
	v4 := opts.useTailwind4()
	out := make([]string, 0, len(classes))
	for _, cls := range classes {
		for _, tok := range strings.Fields(cls) {
			if v4 {
				out = append(out, prefix+":"+tok)
			} else if strings.HasPrefix(tok, "-") {
				out = append(out, "-"+prefix+tok[1:])
			} else {
				out = append(out, prefix+tok)
			}
		}
	}
	return out
}

type twScaleEntry struct {
	val  float64
	name string
}

var (
	twLayoutSizeV3 = []twScaleEntry{
		{0, "0"}, {1, "px"}, {2, "0.5"}, {4, "1"}, {6, "1.5"}, {8, "2"}, {10, "2.5"},
		{12, "3"}, {14, "3.5"}, {16, "4"}, {20, "5"}, {24, "6"}, {28, "7"}, {32, "8"},
		{36, "9"}, {40, "10"}, {44, "11"}, {48, "12"}, {56, "14"}, {64, "16"}, {80, "20"},
		{96, "24"}, {112, "28"}, {128, "32"}, {144, "36"}, {160, "40"}, {176, "44"},
		{192, "48"}, {208, "52"}, {224, "56"}, {240, "60"}, {256, "64"}, {288, "72"},
		{320, "80"}, {384, "96"},
	}
	twRadiusV3 = []twScaleEntry{
		{0, "none"}, {0.125, "sm"}, {0.25, ""}, {0.375, "md"}, {0.5, "lg"},
		{0.75, "xl"}, {1.0, "2xl"}, {1.5, "3xl"},
	}
	twRadiusV4 = []twScaleEntry{
		{0, "none"}, {0.125, "xs"}, {0.25, "sm"}, {0.375, "md"}, {0.5, "lg"},
		{0.75, "xl"}, {1.0, "2xl"}, {1.5, "3xl"},
	}
	twFontSizeScale = []twScaleEntry{
		{0.75, "xs"}, {0.875, "sm"}, {1, "base"}, {1.125, "lg"}, {1.25, "xl"},
		{1.5, "2xl"}, {1.875, "3xl"}, {2.25, "4xl"}, {3, "5xl"}, {3.75, "6xl"},
		{4.5, "7xl"}, {6, "8xl"}, {8, "9xl"},
	}
	twBlurV3 = []twScaleEntry{
		{0, "none"}, {4, "sm"}, {8, ""}, {12, "md"}, {16, "lg"}, {24, "xl"}, {40, "2xl"}, {64, "3xl"},
	}
	twBlurV4 = []twScaleEntry{
		{0, "none"}, {4, "xs"}, {8, "sm"}, {12, "md"}, {16, "lg"}, {24, "xl"}, {40, "2xl"}, {64, "3xl"},
	}
	twOpacityScale = []float64{0, 5, 10, 20, 25, 30, 40, 50, 60, 70, 75, 80, 90, 95, 100}
)

func matchTailwindScale(goal float64, entries []twScaleEntry, round bool, threshold float64) (string, bool) {
	bestIdx := -1
	bestDiff := math.Inf(1)
	for i, e := range entries {
		diff := math.Abs(e.val - goal)
		if diff <= 1e-9 {
			return e.name, true
		}
		if diff < bestDiff {
			bestDiff = diff
			bestIdx = i
		}
	}
	if round && bestIdx >= 0 {
		pct := math.Inf(1)
		if goal == 0 {
			if bestDiff == 0 {
				pct = 0
			}
		} else {
			pct = (bestDiff / math.Abs(goal)) * 100
		}
		if pct <= threshold {
			return entries[bestIdx].name, true
		}
	}
	return "", false
}

func pxToTailwindSize(opts CodegenOptions, px float64) string {
	if px == 0 {
		return "0"
	}
	if opts.useTailwind4() {
		if px == 1 {
			return "px"
		}
		step := parseTailwindSpacingPixels(opts) / 4.0
		count := px / step
		if count >= 0 && count < 1e7 {
			lo, hi := math.Floor(count), math.Ceil(count)
			if math.Abs(count-lo) <= 1e-9 {
				return fmtCodeNum(lo / 4.0)
			}
			if math.Abs(count-hi) <= 1e-9 {
				return fmtCodeNum(hi / 4.0)
			}
			if opts.RoundTailwindValues {
				nearest := lo
				if math.Abs(hi-count) < math.Abs(lo-count) {
					nearest = hi
				}
				if (math.Abs(nearest-count)/math.Abs(count))*100 <= opts.thresholdPercent() {
					return fmtCodeNum(nearest / 4.0)
				}
			}
		}
		return "[" + fmtCodeNum(px) + "px]"
	}
	if px == 1 && opts.baseFontSize() == 16 {
		return "px"
	}
	scale := opts.baseFontSize() / 16.0
	if name, ok := matchTailwindScale(px/scale, twLayoutSizeV3, opts.RoundTailwindValues, opts.thresholdPercent()); ok {
		if name == "px" && scale != 1 {
			return "[" + fmtCodeNum(px) + "px]"
		}
		return name
	}
	return "[" + fmtCodeNum(px) + "px]"
}

func pxToTailwindFontSize(opts CodegenOptions, px float64) string {
	rel := px / opts.baseFontSize()
	if name, ok := matchTailwindScale(rel, twFontSizeScale, opts.RoundTailwindValues, opts.thresholdPercent()); ok {
		return "text-" + name
	}
	return "text-[" + fmtCodeNum(px) + "px]"
}

func pxToTailwindRadius(opts CodegenOptions, px float64) string {
	if px >= 9999 {
		return "rounded-full"
	}
	table := twRadiusV3
	if opts.useTailwind4() {
		table = twRadiusV4
	}
	rel := px / opts.baseFontSize()
	if name, ok := matchTailwindScale(rel, table, opts.RoundTailwindValues, opts.thresholdPercent()); ok {
		if name == "" {
			return "rounded"
		}
		return "rounded-" + name
	}
	return "rounded-[" + fmtCodeNum(px) + "px]"
}

func pxToTailwindBlur(opts CodegenOptions, px float64, backdrop bool) string {
	prefix := "blur"
	if backdrop {
		prefix = "backdrop-blur"
	}
	table := twBlurV3
	if opts.useTailwind4() {
		table = twBlurV4
	}
	if name, ok := matchTailwindScale(px, table, opts.RoundTailwindValues, opts.thresholdPercent()); ok {
		if name == "" {
			return prefix
		}
		return prefix + "-" + name
	}
	return prefix + "-[" + fmtCodeNum(px) + "px]"
}

func tailwindColorClass(opts CodegenOptions, kind string, raw string, varName string) string {
	c, ok := parseColorString(raw)
	if !ok {
		return ""
	}
	if opts.UseColorVariables && varName != "" {
		return kind + "-[var(--" + toKebabIdent(varName, "color") + "," + c.hex6() + ")]"
	}
	alphaSuffix := ""
	if c.A < 0.995 {
		pct := round2(c.A * 100)
		alphaSuffix = "/" + fmtCodeNum(pct)
	}
	if c.R == 0 && c.G == 0 && c.B == 0 {
		return kind + "-black" + alphaSuffix
	}
	if c.R == 255 && c.G == 255 && c.B == 255 {
		return kind + "-white" + alphaSuffix
	}
	if opts.RoundTailwindColors {
		name, _ := NearestTailwindColor(c)
		return kind + "-" + name + alphaSuffix
	}
	hex := c.hex6()
	if !opts.useTailwind4() {
		if name, ok := tailwindColorPalette[strings.ToLower(hex)]; ok {
			return kind + "-" + name + alphaSuffix
		}
	}
	return kind + "-[" + hex + "]" + alphaSuffix
}

func tailwindFontWeight(w float64) string {
	switch w {
	case 100:
		return "font-thin"
	case 200:
		return "font-extralight"
	case 300:
		return "font-light"
	case 400:
		return "font-normal"
	case 500:
		return "font-medium"
	case 600:
		return "font-semibold"
	case 700:
		return "font-bold"
	case 800:
		return "font-extrabold"
	case 900:
		return "font-black"
	default:
		if w > 0 {
			return "font-[" + fmtCodeNum(w) + "]"
		}
		return ""
	}
}

func tailwindOpacityClass(opts CodegenOptions, op float64) string {
	pct := round2(clamp01(op) * 100)
	for _, v := range twOpacityScale {
		if math.Abs(v-pct) <= 1e-6 {
			return "opacity-" + fmtCodeNum(v)
		}
	}
	if opts.RoundTailwindValues {
		best := twOpacityScale[0]
		bestDiff := math.Abs(best - pct)
		for _, v := range twOpacityScale[1:] {
			if d := math.Abs(v - pct); d < bestDiff {
				best = v
				bestDiff = d
			}
		}
		if pct > 0 && (bestDiff/pct)*100 <= opts.thresholdPercent() {
			return "opacity-" + fmtCodeNum(best)
		}
	}
	return "opacity-[" + fmtCodeNum(pct) + "%]"
}
