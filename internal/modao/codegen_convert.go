package modao

import (
	"context"
	"fmt"
	"strings"
)

// ConvertDesign converts any supported Modao (design-spec.json / dsl.json) or
// Figma REST JSON input into code for any of the 12 supported targets.
func ConvertDesign(ctx context.Context, data []byte, opts CodegenOptions) (*ConvertResult, error) {
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	target, err := NormalizeCodegenTarget(opts.Target)
	if err != nil {
		return nil, err
	}
	opts.Target = target

	roots, _, inputDiag, err := ParseDesignInput(data)
	if err != nil {
		return nil, err
	}
	if id := strings.TrimSpace(opts.LayerID); id != "" {
		found, err := selectSingleLayer(roots, id)
		if err != nil {
			return nil, err
		}
		roots = []*SpecNode{found}
	}
	return ConvertSpecNodes(ctx, roots, inputDiag, opts)
}

func selectSingleLayer(roots []*SpecNode, id string) (*SpecNode, error) {
	var found *SpecNode
	var visit func(*SpecNode) error
	visit = func(n *SpecNode) error {
		if n == nil {
			return nil
		}
		if n.ID == id {
			if found != nil {
				return fmt.Errorf("图层 ID %s 匹配多个实例", id)
			}
			found = n
		}
		for _, ch := range n.Children {
			if err := visit(ch); err != nil {
				return err
			}
		}
		return nil
	}
	for _, r := range roots {
		if err := visit(r); err != nil {
			return nil, err
		}
	}
	if found == nil {
		return nil, fmt.Errorf("找不到图层 %s", id)
	}
	return found, nil
}

// ConvertSpecNodes runs the selected target generator on normalized SpecNodes
// and attaches layer hierarchy, tokens, palette, and conversion diagnostics.
func ConvertSpecNodes(ctx context.Context, roots []*SpecNode, inputDiag []string, opts CodegenOptions) (*ConvertResult, error) {
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	target, err := NormalizeCodegenTarget(opts.Target)
	if err != nil {
		return nil, err
	}
	opts.Target = target
	if len(roots) == 0 {
		return nil, fmt.Errorf("请至少提供一个可见图层")
	}

	meta := extractInspectMetadata(roots, inputDiag)
	convDiag := collectConvertDiagnostics(roots, opts)
	diagnostics := append([]string(nil), meta.Diagnostics...)
	diagSeen := map[string]bool{}
	for _, d := range diagnostics {
		diagSeen[d] = true
	}
	for _, d := range convDiag {
		if !diagSeen[d] {
			diagSeen[d] = true
			diagnostics = append(diagnostics, d)
		}
	}
	if diagnostics == nil {
		diagnostics = []string{}
	}

	res := &ConvertResult{
		Target:      target,
		Files:       []GeneratedFile{},
		Layers:      meta.Layers,
		Components:  meta.Components,
		Assets:      meta.Assets,
		Tokens:      meta.Tokens,
		Palette:     meta.Palette,
		Diagnostics: diagnostics,
		BinaryFiles: map[string][]byte{},
	}

	switch target {
	case "tailwind", "react-tailwind", "vue-tailwind", "twig":
		res.Code, res.TextStyles, res.Nodes, res.BinaryFiles = generateTailwindCode(roots, opts)
	case "html", "react", "vue", "svelte", "styled-components":
		var entry string
		res.Code, res.CSS, res.TextStyles, entry, res.Nodes, res.BinaryFiles = generateRichWebCode(roots, opts)
		if res.CSS != "" && (target == "react" || target == "html") {
			res.Files = append(res.Files, GeneratedFile{Name: "styles.css", Code: res.CSS})
		}
		if target == "styled-components" && entry != "" {
			res.Project = &ProjectMetadata{Kind: "styled-components", Entry: entry}
		}
	case "flutter":
		res.Code, res.TextStyles, res.Project, res.Nodes, res.BinaryFiles = generateFlutterCode(roots, opts)
	case "swiftui":
		res.Code, res.TextStyles, res.Project, res.Nodes, res.BinaryFiles = generateSwiftUICode(roots, opts)
	case "compose":
		res.Code, res.TextStyles, res.Project, res.Nodes, res.BinaryFiles = generateComposeCode(roots, opts)
	default:
		return nil, fmt.Errorf("不支持的目标格式：%s", target)
	}

	return res, nil
}
