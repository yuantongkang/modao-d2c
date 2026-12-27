package modao

import (
	"archive/zip"
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"reflect"
	"strings"
	"sync"
	"testing"
)

const figmaSampleStatusJSON = `{
  "id": "1:1",
  "type": "FRAME",
  "name": "Status",
  "layoutMode": "HORIZONTAL",
  "itemSpacing": 8,
  "counterAxisAlignItems": "CENTER",
  "absoluteBoundingBox": { "x": 0, "y": 0, "width": 112, "height": 32 },
  "children": [
    {
      "id": "1:2",
      "type": "ELLIPSE",
      "name": "Dot",
      "absoluteBoundingBox": { "x": 0, "y": 10, "width": 12, "height": 12 },
      "fills": [
        { "type": "SOLID", "color": { "r": 0, "g": 0.6, "b": 0.4, "a": 1 } }
      ]
    },
    {
      "id": "1:3",
      "type": "TEXT",
      "name": "Label",
      "absoluteBoundingBox": { "x": 20, "y": 6, "width": 84, "height": 20 },
      "characters": "Available",
      "style": {
        "fontFamily": "Inter",
        "fontSize": 16,
        "fontWeight": 500,
        "lineHeightUnit": "PIXELS",
        "lineHeightPx": 20
      },
      "fills": [
        { "type": "SOLID", "color": { "r": 0.1, "g": 0.1, "b": 0.1, "a": 1 } }
      ]
    }
  ]
}`

func TestConvertDesignSnapshotIsolation(t *testing.T) {
	data := []byte(figmaSampleStatusJSON)
	v4 := true
	opts := CodegenOptions{Target: "react-tailwind", TailwindV4: &v4, TailwindPrefix: "tw-"}
	convert := func(data []byte, opts CodegenOptions) *ConvertResult {
		t.Helper()
		res, err := ConvertDesign(t.Context(), data, opts)
		if err != nil {
			t.Fatal(err)
		}
		return res
	}
	first := convert(data, opts)
	first.Layers[0].Name = "修改后的图层"
	first.Tokens.Colors[0] = "修改后的颜色"
	first.Tokens.Variables["--test"] = "#112233"
	first.Palette.Colors[0].Hex = "#123456"
	first.BinaryFiles["extra"] = []byte{1}
	second := convert(data, opts)
	if second.Layers[0].Name != "Status" || second.Tokens.Colors[0] == first.Tokens.Colors[0] || len(second.Tokens.Variables) != 0 || second.Palette.Colors[0].Hex == "#123456" || len(second.BinaryFiles) != 0 {
		t.Fatal("上次调用的修改泄漏到下一次生成")
	}
	v4 = false
	if got := convert(data, opts); !strings.Contains(second.Code, "tw:flex") || !strings.Contains(got.Code, "tw-flex") {
		t.Fatal("Tailwind 版本变更后仍命中旧代码")
	}
	copy(data[bytes.Index(data, []byte("Available")):], "Different")
	if got := convert(data, opts); !strings.Contains(got.Code, "Different") {
		t.Fatal("原地编辑 JSON 后仍命中旧文本")
	}
	ctx, cancel := context.WithCancel(t.Context())
	cancel()
	if _, err := ConvertDesign(ctx, data, opts); err != context.Canceled {
		t.Fatalf("已取消的转换返回 %v", err)
	}
	opts.Assets = map[string][]byte{"1:2": {1, 2, 3}}
	if got := convert(data, opts); len(got.BinaryFiles) != 1 {
		t.Fatal("外部切图未生效")
	}
}

func TestConvertDesignConcurrentTargets(t *testing.T) {
	spec, data := buildBenchmarkSpec(2)
	var wg sync.WaitGroup
	for _, target := range CodegenTargets {
		wg.Go(func() {
			opts := CodegenOptions{Target: target}
			want, err := ConvertSpecNodes(t.Context(), []*SpecNode{spec.Tree}, nil, opts)
			if err != nil {
				t.Error(err)
				return
			}
			for range 3 {
				got, err := ConvertDesign(t.Context(), data, opts)
				if err != nil || !reflect.DeepEqual(got, want) {
					t.Errorf("%s 并发生成结果不一致，错误 %v", target, err)
					return
				}
				got.Layers[0].Name = "此修改只应影响当前调用"
			}
		})
	}
	wg.Wait()
}

func TestConvertMixedTypography(t *testing.T) {
	node := &SpecNode{ID: "t", Type: "TEXT", Text: &SpecText{
		Text: "A <B>!", FontWeight: 400, FontSize: 14,
		Runs: []SpecTextRun{{Text: "A "}, {Text: "<B>", FontWeight: 550, Color: "#123456", Italic: true, Decoration: "UNDERLINE"}},
	}}
	for target, parts := range map[string][]string{
		"html":           {"font-weight: 550", "#123456", "underline", "&lt;B&gt;</span>!"},
		"react":          {"fontWeight: \"550\"", "fontStyle: \"italic\"", "</span>{\"!\"}"},
		"react-tailwind": {"font-[550]", "text-[#123456]", "italic", "underline", "</span>{\"!\"}"},
	} {
		got, err := ConvertSpecNodes(t.Context(), []*SpecNode{node}, nil, CodegenOptions{Target: target})
		if err != nil {
			t.Fatal(err)
		}
		for _, part := range parts {
			if !strings.Contains(got.Code, part) {
				t.Errorf("%s 缺少 %q，得到 %s", target, part, got.Code)
			}
		}
	}
}

func TestConvertDesignAll12Targets(t *testing.T) {
	ctx := t.Context()
	checks := map[string][]string{
		"html":              {"<style>", "Available", "border-radius: 50%"},
		"react":             {"export default function Status", "className=", `"Available"`},
		"vue":               {"<template>", "<style scoped>", "Available"},
		"svelte":            {"<style>", "Available"},
		"styled-components": {"import styled from \"styled-components\"", "export const Status", `"Available"`},
		"tailwind":          {"gap-2", "rounded-full", "Available"},
		"react-tailwind":    {"className=", "gap-2", "rounded-full", `"Available"`},
		"vue-tailwind":      {"<template>", "gap-2", "rounded-full", "Available"},
		"twig":              {"gap-2", "rounded-full", "Available"},
		"flutter":           {"Container(", "Row(", "BoxShape.circle", "'Available'"},
		"swiftui":           {"HStack(", "Circle()", `Text("Available")`},
		"compose":           {"Row(", "CircleShape", `text = "Available"`},
	}

	for _, target := range CodegenTargets {
		t.Run(target, func(t *testing.T) {
			res, err := ConvertDesign(ctx, []byte(figmaSampleStatusJSON), CodegenOptions{Target: target})
			if err != nil {
				t.Fatalf("target %s failed: %v", target, err)
			}
			if res.Target != target {
				t.Fatalf("got target %q want %q", res.Target, target)
			}
			if res.Nodes != 3 {
				t.Fatalf("target %s: got %d nodes want 3", target, res.Nodes)
			}
			if len(res.Tokens.Colors) < 2 || len(res.Tokens.Spacing) < 1 || len(res.Tokens.Typography) < 1 {
				t.Fatalf("target %s: incomplete tokens: %+v", target, res.Tokens)
			}
			for _, want := range checks[target] {
				if !strings.Contains(res.Code, want) {
					t.Fatalf("target %s output missing %q:\n%s", target, want, res.Code)
				}
			}
		})
	}
}

func TestResponsiveVariantsAcrossTargets(t *testing.T) {
	variants := `[
	  {"id":"10:1","type":"FRAME","name":"Catalog @ 360","absoluteBoundingBox":{"x":0,"y":0,"width":360,"height":200},"children":[{"id":"10:2","type":"TEXT","name":"T1","characters":"Mobile","absoluteBoundingBox":{"x":0,"y":0,"width":100,"height":20},"style":{"fontSize":14}}]},
	  {"id":"20:1","type":"FRAME","name":"Catalog @ 768","absoluteBoundingBox":{"x":400,"y":0,"width":768,"height":200},"children":[{"id":"20:2","type":"TEXT","name":"T2","characters":"Tablet","absoluteBoundingBox":{"x":400,"y":0,"width":100,"height":20},"style":{"fontSize":16}}]},
	  {"id":"30:1","type":"FRAME","name":"Catalog @ 1200","absoluteBoundingBox":{"x":1200,"y":0,"width":1200,"height":200},"children":[{"id":"30:2","type":"TEXT","name":"T3","characters":"Desktop","absoluteBoundingBox":{"x":1200,"y":0,"width":100,"height":20},"style":{"fontSize":18}}]}
	]`

	cases := []struct {
		target string
		wants  []string
	}{
		{"react-tailwind", []string{"@container", "min-width: 768px", "min-width: 1200px", "data-mdc-breakpoint=\"360\""}},
		{"html", []string{"@container", "min-width: 768px", "Mobile", "Tablet", "Desktop"}},
		{"flutter", []string{"LayoutBuilder(", "constraints.maxWidth >= 1200", "constraints.maxWidth >= 768"}},
		{"swiftui", []string{"ViewThatFits(in: .horizontal)", "minWidth: 1200", "minWidth: 768"}},
		{"compose", []string{"BoxWithConstraints(", "maxWidth >= 1200.dp", "maxWidth >= 768.dp"}},
	}
	for _, tc := range cases {
		t.Run(tc.target, func(t *testing.T) {
			res, err := ConvertDesign(t.Context(), []byte(variants), CodegenOptions{Target: tc.target})
			if err != nil {
				t.Fatalf("%s failed: %v", tc.target, err)
			}
			for _, w := range tc.wants {
				if !strings.Contains(res.Code, w) {
					t.Fatalf("%s missing %q:\n%s", tc.target, w, res.Code)
				}
			}
		})
	}
}

func TestTailwindPrefixSpacingAndRounding(t *testing.T) {
	v3 := false
	resV3, err := ConvertDesign(t.Context(), []byte(figmaSampleStatusJSON), CodegenOptions{
		Target:              "tailwind",
		TailwindV4:          &v3,
		TailwindPrefix:      "tw-",
		RoundTailwindColors: true,
		RoundTailwindValues: true,
	})
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(resV3.Code, "tw-flex") || !strings.Contains(resV3.Code, "tw-gap-2") {
		t.Fatalf("v3 prefix missing:\n%s", resV3.Code)
	}

	v4 := true
	resV4, err := ConvertDesign(t.Context(), []byte(figmaSampleStatusJSON), CodegenOptions{
		Target:          "tailwind",
		TailwindV4:      &v4,
		TailwindPrefix:  "tw",
		TailwindSpacing: "8px",
	})
	if err != nil {
		t.Fatal(err)
	}
	// With --spacing: 8px, itemSpacing=8 becomes gap-1
	if !strings.Contains(resV4.Code, "tw:flex") || !strings.Contains(resV4.Code, "tw:gap-1") {
		t.Fatalf("v4 prefix/spacing mismatch:\n%s", resV4.Code)
	}
}

func TestStarterProjectFormatsAndZIP(t *testing.T) {
	for _, pf := range ProjectFormats {
		t.Run(pf, func(t *testing.T) {
			opts := CodegenOptions{
				Target:        "react-tailwind",
				ProjectFormat: pf,
				ProjectName:   "Demo Card",
			}
			switch pf {
			case "flutter":
				opts.Target = "flutter"
				opts.FlutterMode = "fullApp"
			case "swiftui":
				opts.Target = "swiftui"
				opts.SwiftUIMode = "preview"
			case "compose":
				opts.Target = "compose"
				opts.ComposeMode = "screen"
			case "svelte":
				opts.Target = "svelte"
			case "vue-vite":
				opts.Target = "vue-tailwind"
			case "styled-components":
				opts.Target = "styled-components"
			case "twig":
				opts.Target = "twig"
			case "html":
				opts.Target = "html"
			}
			res, err := ConvertDesign(t.Context(), []byte(figmaSampleStatusJSON), opts)
			if err != nil {
				t.Fatalf("convert %s failed: %v", pf, err)
			}
			files, err := BuildStarterProjectFiles(res, opts)
			if err != nil {
				t.Fatalf("BuildStarterProjectFiles(%s) failed: %v", pf, err)
			}
			if len(files) < 2 {
				t.Fatalf("expected >= 2 files for %s, got %d", pf, len(files))
			}
			zipData, err := PackFilesToZIP(files)
			if err != nil {
				t.Fatalf("PackFilesToZIP(%s) failed: %v", pf, err)
			}
			zr, err := zip.NewReader(bytes.NewReader(zipData), int64(len(zipData)))
			if err != nil || len(zr.File) != len(files) {
				t.Fatalf("invalid zip for %s: err=%v entries=%d want=%d", pf, err, len(zr.File), len(files))
			}
		})
	}
}

// --- Old vs New D2C Benchmarks ---

func buildBenchmarkSpec(cardCount int) (*DesignSpec, []byte) {
	cards := make([]*SpecNode, 0, cardCount)
	for i := range cardCount {
		y := float64(24 + i*92)
		cards = append(cards, &SpecNode{
			ID:     fmt.Sprintf("card:%d", i),
			Name:   fmt.Sprintf("Metric Card %d", i),
			Type:   "FRAME",
			X:      24,
			Y:      y,
			W:      360,
			H:      80,
			Radius: "12px",
			Fills:  []string{"#FFFFFF"},
			FillPaints: []SpecPaint{
				{Type: "SOLID", Color: "#FFFFFF"},
			},
			Strokes: []string{"1px #E5E7EB"},
			StrokeDetails: &SpecStrokeDetails{
				Weight: 1,
				Align:  "INSIDE",
				Paints: []SpecPaint{{Type: "SOLID", Color: "#E5E7EB"}},
			},
			EffectDetails: []SpecEffect{
				{Type: "DROP_SHADOW", OffsetX: 0, OffsetY: 4, Radius: 12, Color: "rgba(15,23,42,0.08)"},
			},
			Layout: &SpecAutoLayout{
				Mode:       "HORIZONTAL",
				Gap:        12,
				PaddingTop: 16, PaddingR: 16, PaddingB: 16, PaddingL: 16,
				Primary: "flex-start",
				Counter: "center",
			},
			Children: []*SpecNode{
				{
					ID:     fmt.Sprintf("badge:%d", i),
					Name:   "Status Dot",
					Type:   "ELLIPSE",
					X:      40,
					Y:      y + 34,
					W:      12,
					H:      12,
					Fills:  []string{"#10B981"},
					FillPaints: []SpecPaint{
						{Type: "SOLID", Color: "#10B981"},
					},
				},
				{
					ID:   fmt.Sprintf("title:%d", i),
					Name: "Card Title",
					Type: "TEXT",
					X:    64,
					Y:    y + 28,
					W:    200,
					H:    24,
					Text: &SpecText{
						Text:       fmt.Sprintf("Active Users #%d", i),
						FontFamily: "Inter",
						FontSize:   16,
						FontWeight: 600,
						LineHeight: "24px",
						Color:      "#111827",
					},
				},
				{
					ID:   fmt.Sprintf("value:%d", i),
					Name: "Card Value",
					Type: "TEXT",
					X:    276,
					Y:    y + 28,
					W:    80,
					H:    24,
					Text: &SpecText{
						Text:       "12,840",
						FontFamily: "Inter",
						FontSize:   16,
						FontWeight: 700,
						LineHeight: "24px",
						AlignH:     "right",
						Color:      "#2563EB",
					},
				},
			},
		})
	}
	root := &SpecNode{
		ID:    "board:1",
		Name:  "Dashboard",
		Type:  "FRAME",
		X:     0,
		Y:     0,
		W:     408,
		H:     float64(48 + cardCount*92),
		Fills: []string{"#F8FAFC"},
		FillPaints: []SpecPaint{
			{Type: "SOLID", Color: "#F8FAFC"},
		},
		Layout: &SpecAutoLayout{
			Mode:       "VERTICAL",
			Gap:        12,
			PaddingTop: 24, PaddingR: 24, PaddingB: 24, PaddingL: 24,
		},
		Children: cards,
	}
	spec := &DesignSpec{
		SchemaVersion: 1,
		Board:         SpecBoard{ID: "board:1", Name: "Dashboard", Type: "FRAME", Width: root.W, Height: root.H},
		Tree:          root,
	}
	raw, _ := json.Marshal(spec)
	return spec, raw
}

func BenchmarkD2C_Old_GenerateWebCode(b *testing.B) {
	spec, _ := buildBenchmarkSpec(25)
	ctx := b.Context()
	b.ReportAllocs()
	b.ResetTimer()
	for b.Loop() {
		if _, err := GenerateWebCode(ctx, spec, "", nil, true); err != nil {
			b.Fatal(err)
		}
	}
}

func BenchmarkD2C_New_ConvertReactTailwind(b *testing.B) {
	spec, _ := buildBenchmarkSpec(25)
	ctx := b.Context()
	opts := CodegenOptions{Target: "react-tailwind", Responsive: true}
	b.ReportAllocs()
	b.ResetTimer()
	for b.Loop() {
		if _, err := ConvertSpecNodes(ctx, []*SpecNode{spec.Tree}, nil, opts); err != nil {
			b.Fatal(err)
		}
	}
}

func BenchmarkD2C_New_ConvertHTML(b *testing.B) {
	spec, _ := buildBenchmarkSpec(25)
	ctx := b.Context()
	opts := CodegenOptions{Target: "html", Responsive: true}
	b.ReportAllocs()
	b.ResetTimer()
	for b.Loop() {
		if _, err := ConvertSpecNodes(ctx, []*SpecNode{spec.Tree}, nil, opts); err != nil {
			b.Fatal(err)
		}
	}
}

func BenchmarkD2C_New_ConvertVueTailwind(b *testing.B) {
	spec, _ := buildBenchmarkSpec(25)
	ctx := b.Context()
	opts := CodegenOptions{Target: "vue-tailwind", Responsive: true}
	b.ReportAllocs()
	b.ResetTimer()
	for b.Loop() {
		if _, err := ConvertSpecNodes(ctx, []*SpecNode{spec.Tree}, nil, opts); err != nil {
			b.Fatal(err)
		}
	}
}

func BenchmarkD2C_New_ConvertFlutter(b *testing.B) {
	spec, _ := buildBenchmarkSpec(25)
	ctx := b.Context()
	opts := CodegenOptions{Target: "flutter", FlutterMode: "fullApp"}
	b.ReportAllocs()
	b.ResetTimer()
	for b.Loop() {
		if _, err := ConvertSpecNodes(ctx, []*SpecNode{spec.Tree}, nil, opts); err != nil {
			b.Fatal(err)
		}
	}
}

func BenchmarkD2C_New_ConvertSwiftUI(b *testing.B) {
	spec, _ := buildBenchmarkSpec(25)
	ctx := b.Context()
	opts := CodegenOptions{Target: "swiftui", SwiftUIMode: "preview"}
	b.ReportAllocs()
	b.ResetTimer()
	for b.Loop() {
		if _, err := ConvertSpecNodes(ctx, []*SpecNode{spec.Tree}, nil, opts); err != nil {
			b.Fatal(err)
		}
	}
}

func BenchmarkD2C_New_ConvertCompose(b *testing.B) {
	spec, _ := buildBenchmarkSpec(25)
	ctx := b.Context()
	opts := CodegenOptions{Target: "compose", ComposeMode: "screen"}
	b.ReportAllocs()
	b.ResetTimer()
	for b.Loop() {
		if _, err := ConvertSpecNodes(ctx, []*SpecNode{spec.Tree}, nil, opts); err != nil {
			b.Fatal(err)
		}
	}
}

func BenchmarkD2C_New_EndToEndJSONToReactTailwind(b *testing.B) {
	_, raw := buildBenchmarkSpec(25)
	ctx := b.Context()
	opts := CodegenOptions{Target: "react-tailwind", Responsive: true}
	b.ReportAllocs()
	b.ResetTimer()
	for b.Loop() {
		if _, err := ConvertDesign(ctx, raw, opts); err != nil {
			b.Fatal(err)
		}
	}
}

// 交替输入两份不同的设计稿，单独测量重新解析并生成的成本。
func BenchmarkConvertChangedDesign(b *testing.B) {
	_, raw := buildBenchmarkSpec(25)
	inputs := [][]byte{raw, bytes.Replace(raw, []byte("Dashboard"), []byte("Overview"), -1)}
	if bytes.Equal(inputs[0], inputs[1]) {
		b.Fatal("基准需要两份不同的设计稿")
	}
	opts := CodegenOptions{Target: "react-tailwind", Responsive: true}
	i := 0
	for b.Loop() {
		if _, err := ConvertDesign(b.Context(), inputs[i], opts); err != nil {
			b.Fatal(err)
		}
		i ^= 1
	}
}

func BenchmarkD2C_New_BuildStarterProjectZIP(b *testing.B) {
	spec, _ := buildBenchmarkSpec(25)
	ctx := b.Context()
	opts := CodegenOptions{Target: "react-tailwind", ProjectFormat: "vite", ProjectName: "dashboard"}
	res, err := ConvertSpecNodes(ctx, []*SpecNode{spec.Tree}, nil, opts)
	if err != nil {
		b.Fatal(err)
	}
	b.ReportAllocs()
	b.ResetTimer()
	for b.Loop() {
		files, err := BuildStarterProjectFiles(res, opts)
		if err != nil {
			b.Fatal(err)
		}
		if _, err := PackFilesToZIP(files); err != nil {
			b.Fatal(err)
		}
	}
}
