package modao

import (
	"fmt"
	"regexp"
	"sort"
	"strconv"
	"strings"
)

var reResponsiveVariant = regexp.MustCompile(`^(.+?)\s+@\s*(\d{1,5})(?:px)?$`)

type ResponsiveVariant struct {
	Node  *SpecNode
	Width int
}

type ResponsiveSelection struct {
	Name     string
	Variants []ResponsiveVariant
}

// DetectResponsiveSelection checks whether sibling root frames follow the
// "Name @ 360", "Name @ 768", "Name @ 1200" responsive breakpoint convention.
func DetectResponsiveSelection(nodes []*SpecNode) *ResponsiveSelection {
	if len(nodes) < 2 {
		return nil
	}
	var variants []ResponsiveVariant
	widths := map[int]bool{}
	baseName := ""
	for _, n := range nodes {
		if n == nil {
			return nil
		}
		switch n.Type {
		case "FRAME", "COMPONENT", "INSTANCE", "RECTANGLE":
		default:
			return nil
		}
		m := reResponsiveVariant.FindStringSubmatch(strings.TrimSpace(n.Name))
		if m == nil {
			return nil
		}
		name := strings.TrimSpace(m[1])
		if baseName != "" && baseName != name {
			return nil
		}
		w, err := strconv.Atoi(m[2])
		if err != nil || w <= 0 || widths[w] {
			return nil
		}
		baseName = name
		widths[w] = true
		variants = append(variants, ResponsiveVariant{Node: n, Width: w})
	}
	sort.Slice(variants, func(i, j int) bool { return variants[i].Width < variants[j].Width })
	return &ResponsiveSelection{Name: baseName, Variants: variants}
}

func responsiveVariantID(sel *ResponsiveSelection) string {
	var parts []string
	for _, v := range sel.Variants {
		parts = append(parts, strconv.Itoa(v.Width))
	}
	return "mdc-" + SHA256Bytes([]byte(sel.Variants[0].Node.ID+"-"+strings.Join(parts, "-")))[:10]
}

// RenderResponsiveWeb wraps multi-width variants in CSS Container Queries so
// layouts switch by parent container width (smallest variant is the fallback).
func RenderResponsiveWeb(sel *ResponsiveSelection, render func(*SpecNode) string) (markup, css string) {
	id := responsiveVariantID(sel)
	rootSel := fmt.Sprintf(`[data-mdc-responsive="%s"]`, id)
	itemSel := rootSel + ` > [data-mdc-breakpoint]`
	variantSel := func(w int) string {
		return fmt.Sprintf(`%s > [data-mdc-breakpoint="%d"]`, rootSel, w)
	}

	var views []string
	for _, v := range sel.Variants {
		views = append(views, fmt.Sprintf(`<div data-mdc-breakpoint="%d">%s</div>`, v.Width, render(v.Node)))
	}

	var rules []string
	rules = append(rules,
		fmt.Sprintf(`%s { container: %s / inline-size; width: 100%%; min-width: 0; }`, rootSel, id),
		fmt.Sprintf(`%s { display: none; }`, itemSel),
		fmt.Sprintf(`%s > :first-child { box-sizing: border-box; }`, itemSel),
		fmt.Sprintf(`%s { display: block; }`, variantSel(sel.Variants[0].Width)),
	)
	for i := 1; i < len(sel.Variants); i++ {
		prev := sel.Variants[i-1].Width
		curr := sel.Variants[i].Width
		rules = append(rules, fmt.Sprintf(
			"@container %s (min-width: %dpx) {\n  %s { display: none; }\n  %s { display: block; }\n}",
			id, curr, variantSel(prev), variantSel(curr),
		))
	}

	markup = fmt.Sprintf("<div data-mdc-responsive=\"%s\">\n%s\n</div>", id, strings.Join(views, "\n"))
	css = strings.Join(rules, "\n")
	return markup, css
}

func RenderResponsiveFlutter(sel *ResponsiveSelection, render func(*SpecNode) string) string {
	var b strings.Builder
	b.WriteString("LayoutBuilder(\n  builder: (context, constraints) {\n")
	for i := len(sel.Variants) - 1; i >= 1; i-- {
		v := sel.Variants[i]
		fmt.Fprintf(&b, "    if (constraints.maxWidth >= %d) {\n      return %s;\n    }\n", v.Width, indentLines(render(v.Node), 6)[6:])
	}
	fmt.Fprintf(&b, "    return %s;\n  },\n)", indentLines(render(sel.Variants[0].Node), 4)[4:])
	return b.String()
}

func RenderResponsiveSwiftUI(sel *ResponsiveSelection, render func(*SpecNode) string) string {
	var parts []string
	for i := len(sel.Variants) - 1; i >= 0; i-- {
		v := sel.Variants[i]
		view := render(v.Node)
		if i > 0 {
			view += fmt.Sprintf("\n  .frame(minWidth: %d, idealWidth: %d, maxWidth: .infinity, alignment: .topLeading)", v.Width, v.Width)
		}
		parts = append(parts, indentLines(view, 2))
	}
	return "ViewThatFits(in: .horizontal) {\n" + strings.Join(parts, "\n") + "\n}"
}

func RenderResponsiveCompose(sel *ResponsiveSelection, render func(*SpecNode) string) string {
	var b strings.Builder
	b.WriteString("BoxWithConstraints(modifier = Modifier.fillMaxWidth()) {\n  when {\n")
	for i := len(sel.Variants) - 1; i >= 1; i-- {
		v := sel.Variants[i]
		fmt.Fprintf(&b, "    maxWidth >= %d.dp -> {\n%s\n    }\n", v.Width, indentLines(render(v.Node), 6))
	}
	fmt.Fprintf(&b, "    else -> {\n%s\n    }\n  }\n}", indentLines(render(sel.Variants[0].Node), 6))
	return b.String()
}
