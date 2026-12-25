<img src="assets/modao-d2c-icon.png" alt="" width="88" align="right">

# modao-d2c

**将墨刀设计稿、墨刀原型、Pixso 图层与 Figma REST JSON 转换为精确设计规范、高保真切图与 12 种 Web / 移动端前端代码。**

零浏览器纯 Go 单二进制引擎（Go 1.27+），内置原生 Metal / Direct3D 11 GPU 加速渲染与离线多目标 D2C 代码生成，面向前端开发者与 AI 编程助手（Codex / Claude Code / Cursor / OpenCode）。

[npm](https://www.npmjs.com/package/@yuantongkang/modao-d2c) · [AI 助手与 MCP](#面向-ai-助手与开发者) · [架构与流程](#工作原理与架构) · [输出目标矩阵](#输出目标矩阵) · [响应式变体](#响应式断点变体) · [使用参考](GUIDE.md) · [已知边界](KNOWN_GAPS.md) · [远程采稿](SERVER.md) · [反馈问题](https://github.com/yuantongkang/modao-d2c/issues)

---

## 为什么选择 modao-d2c

- **零浏览器纯 Go 渲染引擎**：直接解析墨刀 / Pixso 原生 Kiwi 二进制快照，内置矢量光栅化、字形塑形、阴影/模糊滤镜与 PNG/SVG 编码，日常查图、量距、切图无需启动 Chrome。
- **原生 GPU 硬件加速**：macOS 内置 Apple Metal 计算着色器（附带原生 Metal-GL 后端），Windows 支持 Direct3D 11，大半径高斯模糊与背景毛玻璃直接卸载到 GPU 执行，Apple M3 上 3× 整板（4320 × 3693）重绘约 343 ms，同快照复用可降至约 7 ms。
- **离线多目标 D2C 引擎**：支持将墨刀 `design-spec.json` / `dsl.json` 及 **Figma REST JSON / 链接** 离线转换为 **12 种目标代码**（含 HTML、React、Vue、Svelte、styled-components、Tailwind v3/v4、Twig、Flutter、SwiftUI、Jetpack Compose）与 **10 种可运行 Starter 工程 / ZIP**，100+ 图层转换耗时 < 0.3 ms。
- **像素级真实图层量距**：读取设计稿真实图层框、透明留白（`inkBounds`）与边到边间距（`relativeToPrevious`），避免按截图目测导致的 `gap` 与图标尺寸偏差。

---

## 面向 AI 助手与开发者

### 1. 无需安装直接运行（Node.js 22+）

```sh
npx -y @yuantongkang/modao-d2c version
```

长期使用建议全局安装：

```sh
npm install -g @yuantongkang/modao-d2c
```

### 2. 注册 MCP 服务（stdio / Streamable HTTP）

完成首次登录后，直接在客户端挂载内置 MCP 服务（共 13 个工具，涵盖采稿、切图、版本对比、能力查询、Token 提取与离线多目标代码生成）：

```sh
# Codex
codex mcp add modao-d2c -- modao-d2c mcp

# Claude Code
claude mcp add modao-d2c -- modao-d2c mcp
```

也可以启动本机离线转换 HTTP API（兼容 `/api/v1/capabilities`、`/api/v1/inspect`、`/api/v1/convert`）：

```sh
modao-d2c serve --port 8787
```

详见 [MCP 工具清单与 HTTP 配置](GUIDE.md#mcp-服务) 与 [公开技能说明](skill/modao-d2c/SKILL.md)。

### 3. 离线转换一行命令体验

支持读取墨刀 `design-spec.json`、`dsl.json`、Figma REST JSON（单节点、节点数组、`JSON_REST_V1` 或 `GET /v1/files/:key/nodes` 响应）、标准输入 `-` 或带 `node-id` 的 Figma 链接（需设置 `FIGMA_TOKEN`）：

```fish
# 查看全部支持目标、工程模板与限制
modao-d2c capabilities

# 提取颜色、间距与排版 Token
modao-d2c tokens --input ./out/spec/design-spec.json

# 离线转换为 React + Tailwind v4（输出结构化 JSON，含 code / palette / tokens / diagnostics）
modao-d2c codegen --input ./out/spec/design-spec.json --target react-tailwind --json

# 导出完整可运行 Starter 工程并打包为 ZIP
modao-d2c codegen --input ./out/spec/design-spec.json --project vite --zip --out ./out/starter.zip
```

---

## 快速开始：从墨刀设计稿到精确还原

以下示例使用 fish（Bash/Zsh 请将首行改为 `url='…'`）：

```fish
set url 'https://modao.cc/design/share/REPLACE_WITH_SHARE_ID?item-id=1:2'
modao-d2c auth ensure --url "$url"
modao-d2c capture --url "$url" --pack-dir ./out/home
```

`auth ensure` 仅在首次需要登录时打开独立 Chrome；后续查询画板、读取评论、提取规范、渲染 PNG/SVG 与离线代码生成均无需浏览器。

打开 `out/home/pack.json` 确认 `status` 为 `ok` 后，按需核对对应产物：

| 要核对什么 | 查看文件 / 命令 |
| --- | --- |
| 字号、字重、行高、颜色、圆角与阴影 | `design-spec.md`（脚本可读 `design-spec.json`） |
| 整板 PNG 与状态预览 | `design/*.png` |
| 图层树、自动布局与原始属性 | `dsl.json` |
| 墨刀官方参考代码 | `raw.txt`、`raw.css`（`inspect --code`） |
| 全部设计评审评论与回复（支持无桌面环境） | `modao-d2c comments --url "$url" --out ./out/comments.md` |

只有文档链接时，先用 `modao-d2c boards --url "$url" --all-pages --filter '首页'` 定位画板 ID，再传给 `--board-id`。

### 精确量距、切图与透明边界核验

例如图标肉眼看只有 `16 × 16 px`，但设计图层实际为 `24 × 24 px`（每侧 4 px 透明留白），图层到文字的真实间距只有 `8 px`。直接用 `inspect --layer-id` 读取边到边间距，再用 `slice` 与 `image inspect` 核验切图与透明边界：

```fish
# 从左到右传入图层 ID，读取 relativeToPrevious.horizontalGap
modao-d2c inspect --url "$url" --board-id 1:2 --layer-id 1:3 --layer-id 1:4 --out ./out/spec

# 无需设计师预设切图，按图层 ID 直接导出 3× PNG 或无损 SVG
modao-d2c slice --url "$url" --board-id 1:2 --layer-id 1:3 --format png --scale 3 --out ./out/search@3x.png
modao-d2c svg --url "$url" --node-id 1:3 --out ./out/search.svg

# 检查实际非透明像素边界 inkBounds 与像素裁剪
modao-d2c image inspect --src ./out/search@3x.png
modao-d2c image crop --in ./out/board.png --roi 20,30,48,48 --out ./out/detail.png
```

---

## 输出目标矩阵

`modao-d2c codegen` 支持 **12 种代码目标** 与 **10 种可运行 Starter 工程模板**（均在纯 Go 引擎内离线完成）：

| 类别 | `--target` 目标值 | 输出内容 | 对应 `--project` 工程模板 |
| --- | --- | --- | --- |
| Web (CSS) | `html`、`react`、`vue`、`svelte`、`styled-components` | 语义化结构 + 独立 CSS / SFC / styled-components | `html`、`vite`、`vue-vite`、`nextjs`、`svelte`、`styled-components` |
| Tailwind CSS | `tailwind`、`react-tailwind`（默认）、`vue-tailwind`、`twig` | Tailwind v4（默认）或 v3 工具类、Symfony `<twig:…>` | `html`、`vite`、`vue-vite`、`nextjs`、`twig` |
| Flutter | `flutter` | `snippet` / `stateless` / `fullApp` Dart 代码 | `flutter`（含 `pubspec.yaml`、`lib/main.dart`） |
| SwiftUI | `swiftui` | `snippet` / `struct` / `preview` Swift 代码 | `swiftui`（含 `ContentView.swift`、`Assets.xcassets`） |
| Jetpack Compose | `compose` | `snippet` / `composable` / `screen` Kotlin 代码 | `compose`（含 Gradle 配置与 `MainActivity.kt`） |

### 常用代码生成选项

- **Tailwind v3 / v4 与主题适配**：默认输出 Tailwind v4；加 `--tailwind-v3` 切换 v3；支持 `--tailwind-prefix`（v3 如 `tw-`，v4 如 `tw`）、`--tailwind-spacing`（如 `0.5rem` / `8px`）、`--round-values` 与 `--round-colors`。
- **资源与变量**：支持 `--asset 图层ID=file.png` 替换真实切图、`--embed-images` 内联 Base64、`--embed-vectors` 内联矢量 SVG、`--use-color-variables` 输出 CSS 变量、`--show-layer-names` 保留图层名。
- **向下兼容**：不传 `--target` / `--project` / `--json` / `--stdout` 且输入为墨刀 `design-spec.json` 时，保持原有的经典离线多文件包输出（`index.html`、`Design.jsx`、`Design.vue`、`styles.css`、`tokens.json`）。

---

## 响应式断点变体

支持两种响应式模式：

1. **单画板约束响应式（`--responsive`）**：将根节点宽度设为 `100%`，自动布局填充项随容器伸缩，绝对定位项按 `MIN` / `MAX` / `CENTER` / `STRETCH` / `SCALE` 约束定位。
2. **多画板断点变体（`Name @ <width>`）**：将同一组件的不同宽度画板命名为 `Catalog @ 360`、`Catalog @ 768`、`Catalog @ 1200` 并作为节点数组传入，引擎自动按父容器宽度切换布局：
   - **Web / Tailwind**：生成 CSS Container Queries（`@container (min-width: ...)`）
   - **Flutter**：生成 `LayoutBuilder` 宽度分支
   - **SwiftUI**：生成 `ViewThatFits(in: .horizontal)`
   - **Jetpack Compose**：生成 `BoxWithConstraints`

---

## 工作原理与架构

```mermaid
flowchart TB
    subgraph SRC["数据来源"]
        A1["墨刀设计<br/>Kiwi 快照 / design-spec / dsl"]
        A2["墨刀原型与公开原型<br/>网页链接 / .flpak / .pak"]
        A3["Pixso<br/>网页图层 / .pix / .pixkw / 远程 MCP"]
        A4["Figma<br/>REST JSON / 带 node-id 链接"]
    end

    subgraph LOCAL["本地纯 Go 引擎（零浏览器）"]
        B1["解析与统一规范树<br/>DesignSpec / SpecNode"]
        B2["渲染管线<br/>矢量光栅化 / 文本塑形 / 阴影与模糊 / GPU 加速"]
        B3["巡检与提取<br/>layers / palette / tokens / diagnostics"]
        B4["离线 D2C 生成器<br/>12 目标 · 10 种 Starter 工程模板"]
        B1 --> B2
        B1 --> B3
        B1 --> B4
    end

    CLOUD["墨刀官方 dsl2code 云端服务"]

    subgraph OUT["输出"]
        O1["PNG 1×/2×/3× 与无损 SVG"]
        O2["design-spec.json / design-spec.md / dsl.json"]
        O3["前端代码 / Starter ZIP"]
        O4["官方参考代码<br/>raw.txt / raw.css"]
    end

    A1 --> B1
    A2 --> B1
    A3 --> B1
    A4 --> B1
    A1 -->|联网| CLOUD
    CLOUD --> O4
    B2 --> O1
    B3 --> O2
    B4 --> O3
```

- **多源读取**：支持墨刀设计分享稿、墨刀原型编辑链接（默认纯 Go 零浏览器解析）、Pixso 网页图层/官方远程 MCP/`.pix`/`.pixkw`、以及 Figma REST JSON/URL。
- **双路径 D2C**：`codegen` 的 12 目标与 Starter 工程在本地纯 Go 离线完成；`inspect --code` / `capture` 需要的墨刀官方参考代码由云端 `dsl2code` 接口生成（需联网与登录态）。
- **上线前核对**：请结合回执中的 `diagnostics`、目标浏览器或移动端模拟器实测结果，补充真实交互状态、无障碍语义与业务组件复用。详细能力边界见 [KNOWN_GAPS.md](KNOWN_GAPS.md)。

### 离线 D2C 代码生成流程

```mermaid
flowchart LR
    IN["输入<br/>design-spec.json / dsl.json / Figma REST JSON / stdin -"]
    PARSE["ParseDesignInput<br/>解析与校验"]
    SPEC["SpecNode 规范树"]
    TARGET{"选择 --target"}
    META["元数据提取<br/>layers / components / assets / tokens / palette"]
    DIAG["转换诊断<br/>diagnostics"]
    WEB["Web / Rich<br/>html / react / vue / svelte / styled-components"]
    TW["Tailwind<br/>tailwind / react-tailwind / vue-tailwind / twig"]
    FL["Flutter"]
    SW["SwiftUI"]
    CO["Jetpack Compose"]
    PROJ["Starter 工程<br/>--project · --zip"]
    RESULT["ConvertResult<br/>code / css / files / diagnostics"]

    IN --> PARSE --> SPEC
    SPEC --> META --> RESULT
    SPEC --> DIAG --> RESULT
    SPEC --> TARGET
    TARGET --> WEB --> RESULT
    TARGET --> TW --> RESULT
    TARGET --> FL --> RESULT
    TARGET --> SW --> RESULT
    TARGET --> CO --> RESULT
    WEB --> PROJ
    TW --> PROJ
    FL --> PROJ
    SW --> PROJ
    CO --> PROJ
    PROJ --> RESULT
```

> [!NOTE]
> 本地 `codegen` 不调用墨刀云端接口；未传 `--asset` 的图片填充使用占位地址，复杂遮罩、多层样式等限制会进入 `diagnostics`，详见 [KNOWN_GAPS.md](KNOWN_GAPS.md)。

---

## 性能基准

在 Apple M3（Go 1.27.5）上，对包含 25 张卡片（101 个图层，含 Auto Layout、圆角、描边、阴影与排版）的典型页面执行离线 D2C 转换对比：

| 引擎 / 目标 | 耗时 / 次 | 堆分配 / 次 | 分配次数 | 说明 |
| --- | ---: | ---: | ---: | --- |
| 旧版 `GenerateWebCode`（HTML+JSX+Vue） | 236.5 µs | 389.9 KB | 3,843 | 经典离线 CSS 变量包 |
| 新版 `ConvertSpecNodes`（`react-tailwind`） | **226.5 µs** | **229.8 KB** | **3,823** | 含 Token + 色板对比度 + 诊断，内存降 41% |
| 新版 `ConvertSpecNodes`（`vue-tailwind`） | **228.1 µs** | **267.5 KB** | **3,753** | Vue 3 SFC + Tailwind v4 |
| 新版 `ConvertSpecNodes`（`html`） | 241.1 µs | 338.8 KB | 5,996 | 独立 CSS 类 + 完整诊断 |
| 新版 `ConvertSpecNodes`（`compose`） | 339.1 µs | 866.5 KB | 6,085 | 完整 Compose Screen |
| 新版 `ConvertSpecNodes`（`swiftui`） | 442.9 µs | 1,299.5 KB | 7,394 | 完整 SwiftUI Preview |
| 新版 `ConvertSpecNodes`（`flutter`） | 642.2 µs | 1,893.1 KB | 11,318 | 完整 Flutter App |
| 端到端 JSON 解析 + `react-tailwind` | 804.9 µs | 569.6 KB | 11,117 | 含完整 JSON 反序列化，全程 < 1 ms |
| Starter 工程 + ZIP 打包（Vite） | **63.2 µs** | **93.6 KB** | **271** | 确定性归档输出 |

更多渲染与 GPU 硬件加速基准（整板 PNG 导出、节点子集缓存、Metal / D3D11 毛玻璃对比）见 [GUIDE.md#性能基准](GUIDE.md#性能基准)。

---

## 更多用法

| 任务 | 入口 |
| --- | --- |
| 逐条核对走查批注、列出分区文字与坐标 | [定位画板分区与批注](GUIDE.md#定位画板分区与批注) |
| 设计师改稿后对比两个版本的样式与文案差异 | [对比设计版本与历史](GUIDE.md#对比设计版本与历史) |
| 一次导出多张画板并支持断点续采 | [批量采稿](GUIDE.md#批量采稿) |
| 打开 Pixso 文件或预览墨刀原型 | [网页编辑链接](GUIDE.md#网页编辑链接) · [快照与原型预览](GUIDE.md#pixso墨刀设计快照和原型预览) |
| 跨机复用登录态与 GPU 渲染环境 | [HTTPS 远程采稿服务](SERVER.md) |
| 已知能力边界与平台差异 | [KNOWN_GAPS.md](KNOWN_GAPS.md) |

---

## 本地开发与验证

需要 **Go 1.27.5+** 与 **Node.js 22+**（仅用于 npm 打包脚本测试）：

```sh
go vet ./...
go test -race ./...
go test -bench='BenchmarkD2C_' -benchmem ./internal/modao -run '^$'
node --test scripts/pack-npm.test.mjs
```

---

## 支持作者

如果这个项目对你有帮助，欢迎扫码支持作者。

<p align="center">
  <img src="assets/wechat-pay.png" alt="微信支付" width="240" />
  &nbsp;&nbsp;
  <img src="assets/alipay-pay.png" alt="支付宝" width="240" />
</p>

## 许可

项目采用 [MIT 许可证](LICENSE)。Go 模块依赖遵循各自的许可证。PNG 解码测试中的两个灰阶样本来自 Go 标准库，详见[上游许可证](internal/imageops/testdata/LICENSE)。
