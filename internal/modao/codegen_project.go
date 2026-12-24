package modao

import (
	"archive/zip"
	"bytes"
	"fmt"
	"sort"
	"strings"
)

// BuildStarterProjectFiles generates a complete runnable starter project file
// tree for the given projectFormat (html, vite, vue-vite, nextjs, svelte,
// styled-components, twig, flutter, swiftui, compose).
func BuildStarterProjectFiles(res *ConvertResult, opts CodegenOptions) (map[string][]byte, error) {
	format := strings.ToLower(strings.TrimSpace(opts.ProjectFormat))
	if format == "" {
		format = defaultProjectFormatForTarget(res.Target)
	}
	if !IsValidProjectFormat(format) {
		return nil, fmt.Errorf("不支持的工程模板 %q；可选：%s", format, strings.Join(ProjectFormats, ", "))
	}
	rootDir := toKebabIdent(opts.ProjectName, "modao-export")
	files := map[string][]byte{}
	put := func(path, content string) {
		files[path] = []byte(content)
	}
	usesTailwind := res.Target == "tailwind" || res.Target == "react-tailwind" || res.Target == "vue-tailwind" || res.Target == "twig"
	twV4 := opts.useTailwind4()
	prefix := normalizedTailwindPrefix(opts)
	twCSS := "@import \"tailwindcss\";\n"
	if twV4 && prefix != "" {
		twCSS = fmt.Sprintf("@import \"tailwindcss\" prefix(%s);\n", prefix)
	}
	if twV4 && strings.TrimSpace(opts.TailwindSpacing) != "" {
		twCSS += fmt.Sprintf("@theme { --spacing: %s; }\n", strings.TrimSpace(opts.TailwindSpacing))
	}
	if !twV4 {
		twCSS = "@tailwind base;\n@tailwind components;\n@tailwind utilities;\n"
	}

	switch format {
	case "html", "twig":
		head := "<style>body{margin:0;font-family:-apple-system,BlinkMacSystemFont,'Segoe UI',sans-serif}</style>"
		if usesTailwind {
			if twV4 {
				head = fmt.Sprintf(`<script src="https://cdn.jsdelivr.net/npm/@tailwindcss/browser@4"></script><style type="text/tailwindcss">%s</style>`, twCSS)
			} else {
				head = `<script src="https://cdn.tailwindcss.com/3.4.17"></script>`
			}
		}
		page := fmt.Sprintf("<!doctype html>\n<html lang=\"zh-CN\">\n<head>\n  <meta charset=\"utf-8\" />\n  <meta name=\"viewport\" content=\"width=device-width, initial-scale=1.0\" />\n  <title>%s</title>\n  %s\n</head>\n<body>\n%s\n</body>\n</html>\n", rootDir, head, res.Code)
		if format == "twig" {
			put("index.twig", page)
		}
		put("index.html", page)
		if res.CSS != "" {
			put("styles.css", res.CSS+"\n")
		}
		put("README.md", fmt.Sprintf("# %s\n\n由 `modao-d2c` 生成的静态预览工程。直接打开 `index.html` 或使用任意静态服务器预览。\n", rootDir))

	case "vite", "styled-components":
		styled := format == "styled-components"
		deps := map[string]string{"react": "^19.0.0", "react-dom": "^19.0.0"}
		if styled {
			deps["styled-components"] = "^6.1.0"
		}
		put("package.json", buildWebPackageJSON(rootDir, "vite", deps, usesTailwind, twV4, false, false))
		put("index.html", "<!doctype html>\n<html lang=\"zh-CN\">\n<head><meta charset=\"utf-8\" /><meta name=\"viewport\" content=\"width=device-width,initial-scale=1\" /><title>"+rootDir+"</title></head>\n<body><div id=\"root\"></div><script type=\"module\" src=\"/src/main.tsx\"></script></body>\n</html>\n")
		if usesTailwind && twV4 {
			put("vite.config.ts", "import { defineConfig } from \"vite\";\nimport react from \"@vitejs/plugin-react\";\nimport tailwindcss from \"@tailwindcss/vite\";\n\nexport default defineConfig({ plugins: [react(), tailwindcss()] });\n")
		} else {
			put("vite.config.ts", "import { defineConfig } from \"vite\";\nimport react from \"@vitejs/plugin-react\";\n\nexport default defineConfig({ plugins: [react()] });\n")
		}
		put("src/main.tsx", "import React from \"react\";\nimport ReactDOM from \"react-dom/client\";\nimport App from \"./App\";\nimport \"./index.css\";\n\nReactDOM.createRoot(document.getElementById(\"root\")!).render(<React.StrictMode><App /></React.StrictMode>);\n")
		if styled {
			put("src/App.tsx", res.Code)
		} else if strings.Contains(res.Code, "export default function") {
			put("src/App.tsx", res.Code)
		} else {
			put("src/App.tsx", "export default function App() {\n  return (\n    <main>\n"+indentLines(res.Code, 6)+"\n    </main>\n  );\n}\n")
		}
		if usesTailwind {
			put("src/index.css", twCSS)
		} else {
			put("src/index.css", "body { margin: 0; }\n")
		}
		if res.CSS != "" {
			put("src/styles.css", res.CSS+"\n")
		}
		put("README.md", fmt.Sprintf("# %s\n\n由 `modao-d2c` 生成的 Vite + React 工程。\n\n```sh\npnpm install\npnpm dev\n```\n", rootDir))

	case "vue-vite":
		put("package.json", buildWebPackageJSON(rootDir, "vite", map[string]string{"vue": "^3.5.0"}, usesTailwind, twV4, false, true))
		put("index.html", "<!doctype html>\n<html lang=\"zh-CN\">\n<head><meta charset=\"utf-8\" /><meta name=\"viewport\" content=\"width=device-width,initial-scale=1\" /><title>"+rootDir+"</title></head>\n<body><div id=\"app\"></div><script type=\"module\" src=\"/src/main.ts\"></script></body>\n</html>\n")
		put("vite.config.ts", "import { defineConfig } from \"vite\";\nimport vue from \"@vitejs/plugin-vue\";\n\nexport default defineConfig({ plugins: [vue()] });\n")
		put("src/main.ts", "import { createApp } from \"vue\";\nimport App from \"./App.vue\";\nimport \"./index.css\";\n\ncreateApp(App).mount(\"#app\");\n")
		put("src/App.vue", res.Code)
		if usesTailwind {
			put("src/index.css", twCSS)
		} else {
			put("src/index.css", "body { margin: 0; }\n")
		}
		put("README.md", fmt.Sprintf("# %s\n\n由 `modao-d2c` 生成的 Vite + Vue 3 工程。\n\n```sh\npnpm install\npnpm dev\n```\n", rootDir))

	case "svelte":
		put("package.json", buildWebPackageJSON(rootDir, "vite", map[string]string{"svelte": "^5.0.0"}, usesTailwind, twV4, true, false))
		put("index.html", "<!doctype html>\n<html lang=\"zh-CN\">\n<head><meta charset=\"utf-8\" /><meta name=\"viewport\" content=\"width=device-width,initial-scale=1\" /><title>"+rootDir+"</title></head>\n<body><div id=\"root\"></div><script type=\"module\" src=\"/src/main.ts\"></script></body>\n</html>\n")
		put("vite.config.ts", "import { defineConfig } from \"vite\";\nimport { svelte } from \"@sveltejs/vite-plugin-svelte\";\n\nexport default defineConfig({ plugins: [svelte()] });\n")
		put("src/main.ts", "import { mount } from \"svelte\";\nimport App from \"./App.svelte\";\n\nmount(App, { target: document.getElementById(\"root\")! });\n")
		put("src/App.svelte", res.Code)
		put("README.md", fmt.Sprintf("# %s\n\n由 `modao-d2c` 生成的 Vite + Svelte 工程。\n\n```sh\npnpm install\npnpm dev\n```\n", rootDir))

	case "nextjs":
		put("package.json", buildWebPackageJSON(rootDir, "next", map[string]string{"next": "^15.0.0", "react": "^19.0.0", "react-dom": "^19.0.0"}, usesTailwind, twV4, false, false))
		put("app/layout.tsx", "import \"./globals.css\";\n\nexport default function RootLayout({ children }: { children: React.ReactNode }) {\n  return <html lang=\"zh-CN\"><body>{children}</body></html>;\n}\n")
		if usesTailwind {
			put("app/globals.css", twCSS)
		} else {
			put("app/globals.css", "body { margin: 0; }\n"+res.CSS+"\n")
		}
		if strings.Contains(res.Code, "export default function") {
			put("app/page.tsx", res.Code)
		} else {
			put("app/page.tsx", "export default function Page() {\n  return (\n    <main>\n"+indentLines(res.Code, 6)+"\n    </main>\n  );\n}\n")
		}
		put("README.md", fmt.Sprintf("# %s\n\n由 `modao-d2c` 生成的 Next.js 工程。\n\n```sh\npnpm install\npnpm dev\n```\n", rootDir))

	case "flutter":
		dartPkg := strings.ReplaceAll(rootDir, "-", "_")
		if len(dartPkg) == 0 || (dartPkg[0] >= '0' && dartPkg[0] <= '9') {
			dartPkg = "app_" + dartPkg
		}
		assetsSection := ""
		if len(res.BinaryFiles) > 0 {
			assetsSection = "  assets:\n    - assets/images/\n"
		}
		put("pubspec.yaml", fmt.Sprintf("name: %s\ndescription: Generated by modao-d2c\npublish_to: \"none\"\nversion: 0.0.1\n\nenvironment:\n  sdk: \">=3.0.0 <4.0.0\"\n\ndependencies:\n  flutter:\n    sdk: flutter\n\nflutter:\n  uses-material-design: true\n%s", dartPkg, assetsSection))
		put("lib/main.dart", res.Code)
		put("README.md", fmt.Sprintf("# %s\n\n由 `modao-d2c` 生成的 Flutter 工程。\n\n```sh\nflutter create --platforms=web --project-name %s .\nflutter pub get\nflutter run -d chrome\n```\n", rootDir, dartPkg))

	case "swiftui":
		put("ModaoExportApp.swift", "import SwiftUI\n\n@main\nstruct ModaoExportApp: App {\n  var body: some Scene {\n    WindowGroup { ContentView() }\n  }\n}\n")
		put("ContentView.swift", res.Code)
		put("Assets.xcassets/Contents.json", "{\n  \"info\": { \"author\": \"xcode\", \"version\": 1 }\n}\n")
		put("README.md", fmt.Sprintf("# %s\n\n由 `modao-d2c` 生成的 SwiftUI 源码工程（目标 iOS 16+）。将 `ContentView.swift` 与 `Assets.xcassets` 导入 Xcode 工程即可运行。\n", rootDir))

	case "compose":
		entry := "GeneratedViewScreen"
		if res.Project != nil && res.Project.Entry != "" {
			entry = res.Project.Entry
		}
		ns := "local.modao.exported"
		put("settings.gradle.kts", "pluginManagement { repositories { google(); mavenCentral(); gradlePluginPortal() } }\ndependencyResolutionManagement { repositories { google(); mavenCentral() } }\nrootProject.name = \"ModaoExport\"\n")
		put("build.gradle.kts", fmt.Sprintf("plugins {\n    id(\"com.android.application\") version \"8.7.0\"\n    id(\"org.jetbrains.kotlin.android\") version \"2.0.21\"\n    id(\"org.jetbrains.kotlin.plugin.compose\") version \"2.0.21\"\n}\nandroid {\n    namespace = %q\n    compileSdk = 35\n    defaultConfig {\n        applicationId = %q\n        minSdk = 24\n        targetSdk = 35\n    }\n    buildFeatures { compose = true }\n}\n", ns, ns))
		put("src/main/kotlin/GeneratedScreen.kt", fmt.Sprintf("package %s\n\n%s\n", ns, res.Code))
		put("src/main/kotlin/MainActivity.kt", fmt.Sprintf("package %s\n\nimport android.os.Bundle\nimport androidx.activity.ComponentActivity\nimport androidx.activity.compose.setContent\nimport androidx.compose.material3.MaterialTheme\n\nclass MainActivity : ComponentActivity() {\n    override fun onCreate(savedInstanceState: Bundle?) {\n        super.onCreate(savedInstanceState)\n        setContent { MaterialTheme { %s() } }\n    }\n}\n", ns, entry))
		put("README.md", fmt.Sprintf("# %s\n\n由 `modao-d2c` 生成的 Jetpack Compose Android 工程，使用 Android Studio 打开即可运行。\n", rootDir))
	}

	// Copy binary assets to target-appropriate asset path
	for name, data := range res.BinaryFiles {
		switch format {
		case "flutter":
			files["assets/images/"+name] = data
		case "swiftui":
			assetName := strings.TrimSuffix(name, ".png")
			files["Assets.xcassets/"+assetName+".imageset/"+name] = data
			files["Assets.xcassets/"+assetName+".imageset/Contents.json"] = []byte(fmt.Sprintf(`{"images":[{"filename":%q,"idiom":"universal","scale":"1x"}],"info":{"author":"xcode","version":1}}`, name))
		case "compose":
			files["src/main/res/drawable-nodpi/"+strings.ReplaceAll(strings.ToLower(name), "-", "_")] = data
		case "html", "twig":
			files[name] = data
		default:
			files["public/"+name] = data
		}
	}

	return files, nil
}

func defaultProjectFormatForTarget(target string) string {
	switch target {
	case "html", "tailwind":
		return "html"
	case "twig":
		return "twig"
	case "vue", "vue-tailwind":
		return "vue-vite"
	case "svelte":
		return "svelte"
	case "styled-components":
		return "styled-components"
	case "flutter":
		return "flutter"
	case "swiftui":
		return "swiftui"
	case "compose":
		return "compose"
	default:
		return "vite"
	}
}

func buildWebPackageJSON(name, kind string, deps map[string]string, tailwind, twV4, svelte, vue bool) string {
	scripts := `"dev": "vite", "build": "vite build", "preview": "vite preview"`
	if kind == "next" {
		scripts = `"dev": "next dev", "build": "next build", "start": "next start"`
	}
	var depLines []string
	var keys []string
	for k := range deps {
		keys = append(keys, k)
	}
	sort.Strings(keys)
	for _, k := range keys {
		depLines = append(depLines, fmt.Sprintf("    %q: %q", k, deps[k]))
	}
	devDeps := map[string]string{"typescript": "^5.7.0"}
	if kind == "vite" {
		devDeps["vite"] = "^6.0.0"
		if svelte {
			devDeps["@sveltejs/vite-plugin-svelte"] = "^5.0.0"
		} else if vue {
			devDeps["@vitejs/plugin-vue"] = "^5.2.0"
		} else {
			devDeps["@vitejs/plugin-react"] = "^4.3.0"
		}
	}
	if tailwind {
		if twV4 {
			devDeps["tailwindcss"] = "^4.0.0"
			if kind == "vite" {
				devDeps["@tailwindcss/vite"] = "^4.0.0"
			} else {
				devDeps["@tailwindcss/postcss"] = "^4.0.0"
			}
		} else {
			devDeps["tailwindcss"] = "^3.4.17"
			devDeps["postcss"] = "^8.4.49"
		}
	}
	var devLines []string
	var devKeys []string
	for k := range devDeps {
		devKeys = append(devKeys, k)
	}
	sort.Strings(devKeys)
	for _, k := range devKeys {
		devLines = append(devLines, fmt.Sprintf("    %q: %q", k, devDeps[k]))
	}
	return fmt.Sprintf("{\n  \"name\": %q,\n  \"private\": true,\n  \"version\": \"0.0.1\",\n  \"type\": \"module\",\n  \"scripts\": { %s },\n  \"dependencies\": {\n%s\n  },\n  \"devDependencies\": {\n%s\n  }\n}\n", name, scripts, strings.Join(depLines, ",\n"), strings.Join(devLines, ",\n"))
}

// PackFilesToZIP packs a map of relative file paths -> bytes into a deterministic ZIP archive.
func PackFilesToZIP(files map[string][]byte) ([]byte, error) {
	var buf bytes.Buffer
	zw := zip.NewWriter(&buf)
	names := make([]string, 0, len(files))
	for name := range files {
		names = append(names, name)
	}
	sort.Strings(names)
	for _, name := range names {
		fw, err := zw.Create(name)
		if err != nil {
			_ = zw.Close()
			return nil, err
		}
		if _, err := fw.Write(files[name]); err != nil {
			_ = zw.Close()
			return nil, err
		}
	}
	if err := zw.Close(); err != nil {
		return nil, err
	}
	return buf.Bytes(), nil
}
