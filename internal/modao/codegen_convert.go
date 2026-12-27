package modao

import (
	"bytes"
	"context"
	"fmt"
	"maps"
	"reflect"
	"slices"
	"strings"
	"sync/atomic"
)

// 常驻服务中只保留最近一次无外部切图的成功转换。数据和选项必须逐项一致，
// 不能按图层 ID 或输入切片地址复用，调用方也可能在返回后修改结果。
type conversionSnapshot struct {
	data   []byte
	opts   CodegenOptions
	result *ConvertResult
}

var lastConversion atomic.Pointer[conversionSnapshot]

func (r *ConvertResult) clone() *ConvertResult {
	c := *r
	c.Files = slices.Clone(r.Files)
	c.Layers = slices.Clone(r.Layers)
	c.Components = slices.Clone(r.Components)
	c.Assets = slices.Clone(r.Assets)
	c.Tokens.Colors = slices.Clone(r.Tokens.Colors)
	c.Tokens.Spacing = slices.Clone(r.Tokens.Spacing)
	c.Tokens.Typography = slices.Clone(r.Tokens.Typography)
	c.Tokens.Radii = slices.Clone(r.Tokens.Radii)
	c.Tokens.Variables = maps.Clone(r.Tokens.Variables)
	c.Palette.Colors = slices.Clone(r.Palette.Colors)
	c.Palette.Gradients = slices.Clone(r.Palette.Gradients)
	c.Diagnostics = slices.Clone(r.Diagnostics)
	c.BinaryFiles = maps.Clone(r.BinaryFiles)
	if r.Project != nil {
		project := *r.Project
		if project.Dependencies != nil {
			deps := *project.Dependencies
			project.Dependencies = &deps
		}
		c.Project = &project
	}
	return &c
}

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
	cacheable := len(data) <= MaxHTTPConvertBytes && len(opts.Assets) == 0
	if cacheable {
		opts.Assets = nil
		if prev := lastConversion.Load(); prev != nil && bytes.Equal(data, prev.data) && reflect.DeepEqual(opts, prev.opts) {
			return prev.result.clone(), nil
		}
	}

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
	res, err := ConvertSpecNodes(ctx, roots, inputDiag, opts)
	if err != nil {
		return nil, err
	}
	if cacheable && len(res.BinaryFiles) == 0 && len(res.Layers) <= MaxConvertLayers && len(res.Code)+len(res.CSS)+len(res.TextStyles) <= 8<<20 {
		if opts.TailwindV4 != nil {
			v4 := *opts.TailwindV4
			opts.TailwindV4 = &v4
		}
		lastConversion.Store(&conversionSnapshot{data: bytes.Clone(data), opts: opts, result: res.clone()})
	}
	return res, nil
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

	meta := extractInspectMetadata(roots, inputDiag, &opts)

	res := &ConvertResult{
		Target:      target,
		Files:       []GeneratedFile{},
		Layers:      meta.Layers,
		Components:  meta.Components,
		Assets:      meta.Assets,
		Tokens:      meta.Tokens,
		Palette:     meta.Palette,
		Diagnostics: meta.Diagnostics,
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
