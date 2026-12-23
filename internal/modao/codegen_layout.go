package modao

import (
	"math"
	"strconv"
)

// 约束相对直接父层的设计尺寸计算；独立导出时不继承原父层的定位。
func webPlacement(n, parent *SpecNode, flow string, responsive bool, prop func(string, string)) {
	width, height := webPx(n.W), webPx(n.H)
	l := n.Layout
	switch {
	case parent == nil:
		if responsive {
			width = "100%"
		}
	case flow == "" || l != nil && l.Absolute:
		prop("position", "absolute")
		if responsive {
			width = webAxis(n.HorizontalConstraint, "left", "right", n.X-parent.X, n.W, parent.W, prop)
			height = webAxis(n.VerticalConstraint, "top", "bottom", n.Y-parent.Y, n.H, parent.H, prop)
		} else {
			prop("left", webPx(n.X-parent.X))
			prop("top", webPx(n.Y-parent.Y))
		}
	case responsive && l != nil:
		if flow == "row" && l.FillWidth || flow == "column" && l.FillHeight {
			prop("flex", "1 1 auto")
			prop("min-block-size", "0")
		}
		if flow == "row" && l.FillHeight {
			height = "auto"
			prop("align-self", "stretch")
		}
		if flow == "column" && l.FillWidth {
			width = "auto"
			prop("align-self", "stretch")
		}
	}
	prop("inline-size", width)
	prop("block-size", height)
}

func webAxis(mode, start, end string, offset, size, span float64, prop func(string, string)) string {
	switch mode {
	case "MAX":
		prop(end, webPx(span-offset-size))
	case "STRETCH":
		prop(start, webPx(offset))
		prop(end, webPx(span-offset-size))
		return "auto"
	case "CENTER":
		delta := offset - span/2
		sign := " + "
		if delta < 0 {
			sign = " - "
		}
		prop(start, "calc(50%"+sign+webPx(math.Abs(delta))+")")
	case "SCALE":
		if span > 0 {
			pct := func(v float64) string { return strconv.FormatFloat(v/span*100, 'f', 6, 64) + "%" }
			prop(start, pct(offset))
			return pct(size)
		}
		prop(start, webPx(offset))
	default:
		prop(start, webPx(offset))
	}
	return webPx(size)
}
