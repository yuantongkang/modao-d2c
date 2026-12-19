# modao-d2c

**墨刀设计稿精确还原工具 · 零浏览器 CLI + MCP 服务**

`modao-d2c` 的重点是**精确还原设计稿**：给定一个墨刀分享链接和目标画板或节点 ID，它会把画板里的精确信息——字号、字重、行高、颜色、圆角、阴影、间距、坐标、文案与图层树——连同 React/Vue/HTML + CSS 参考代码、整板 PNG、任意图层 1×/2×/3× PNG 与 SVG 素材输出到本地，供前端开发者和 AI Agent（Codex、Claude Code、Cursor 等）按节点逐项对齐、像素级还原页面，并在设计走查和改版时继续核对。

- **核心目标**：让页面实现与设计稿**精确对齐**，而不是只“看着像”。字号、字重、间距、颜色、阴影、圆角、图标透明边缘和切图倍率都有明确的数据与素材依据；内置 MCP 服务（`stdio` / `Streamable HTTP`）让 Agent 在对话中直接调用这些能力。
- **输入**：墨刀分享链接（可带 `item-id` / `node-id`），也支持 Pixso `.pix` / `.pixkw`、墨刀设计快照和公开原型链接。
- **输出**：量化设计规范、图层树 `dsl.json`、React/Vue/HTML + CSS 参考代码、整板 PNG、任意图层 1×/2×/3× PNG 与 SVG 素材、设计版本差异。
- **给谁用**：做像素级页面还原、设计走查和图标/素材提取的前端开发者；Codex、Claude Code、Cursor 等 AI Agent；需要批量采稿、改版复核或离线渲染的自动化脚本。
- **怎么用**：终端直接运行 `modao-d2c` 子命令；或通过 `modao-d2c mcp` 让 Agent 在对话中直接传入分享链接，完成定位画板、读规范、取代码、切图和对比版本。
- **和浏览器方案的区别**：登录一次后，画板查询、规范提取、切图与 PNG 渲染默认全程不启动浏览器，由纯 Go 渲染（macOS/Windows 自动启用 GPU 加速），并可用 `--offline` 复用本地快照。

Apple M3 实测，预热后重绘并导出一张 1440 × 900 的 1× PNG 耗时中位数为 **62.90 ms**。独立进程查询含 18 个直属子项的分区，命中本地子集缓存时耗时中位数为 **7.15 ms**。[查看测试条件与完整对照](#性能基准)

[下载 CLI](https://github.com/yuantongkang/modao-d2c/releases/latest) · [npm](https://www.npmjs.com/package/@yuantongkang/modao-d2c) · [实际用途](#实际用途) · [快速开始](#快速开始) · [常用任务](#常用任务) · [批量采稿](#批量采稿) · [MCP 服务](#mcp-服务) · [反馈问题](https://github.com/yuantongkang/modao-d2c/issues)

## 实际用途

**核心用途是精确还原设计稿。** 围绕这件事，`modao-d2c` 参与三个环节：**实现前取设计依据、实现中取图标/规范/代码、改完后按走查或改版复核**。拿到带 `item-id` 的分享链接后，Agent 需要快速定位到正确画板，拿到字号、字重、间距、颜色、阴影、文案和切图，再对照页面截图逐项核对。

| 你正在做的事 | 工具如何支持 | 常用入口 |
| --- | --- | --- |
| **按设计稿实现页面，像素级对齐** | 定位页面与画板；提取字号、字重、行高、色值、圆角、阴影、间距与坐标；导出 React/Vue/HTML 参考代码和整板 PNG；按图层取 2×/3× PNG 核对细节 | `boards`、`inspect`、`capture`、`slice` |
| **设计走查与多轮批注整改** | 一次读取走查分区内的批注文字、截图/画板子项、全局坐标与类型；展开分区逐板采集；确认最新一轮并量化新旧版本差异 | `boards --find <分区ID> --children --text`、`capture --expand-section`、`check`、`history`、`diff` |
| **从设计稿取图标、插图和 SVG** | 任意画板或子图层导出 1×/2×/3× PNG（保留透明边缘与阴影/模糊外扩）；批量下载画板内位图原图与全部矢量图标；单节点无损导出 SVG | `slice`、`assets --svg`、`svg` |
| **跟进设计师改版** | 检查线上版本指纹与本地缓存状态；列出历史版本；对比同一画板两个版本的结构、样式与文案差异，输出 `diff.md` / `diff.json` | `check`、`history`、`diff` |
| **让 AI Agent 直接调用设计稿** | 内置 MCP 工具：传入分享链接即可查询画板、提取规范、采稿、切图、提素材和对比版本；可按需内联返回 PNG 供多模态对照 | `mcp`、`modao_*` 工具 |
| **高频批量与跨机采稿** | 热守护进程复用渲染；离线快照与已验证 PNG 复用；manifest 批量采集与断点续采；HTTPS 服务端托管登录态和渲染，另一台机器通过 `remote` 拉取校验后的 ZIP | `daemon`、`--offline`、`capture`、`server` / `remote`（见 [SERVER.md](SERVER.md)） |

### 为什么需要它

设计依据不只是一张截图。几个实际容易出错的地方：

- **图标透明留白**：工具栏图标占据 24 × 24 px 的图层，实际图形只有 16 × 16 px。仅凭截图，很难判断四周的 4 px 来自素材透明边缘还是容器内边距，也容易随手用图标库的同名图标替代，导致线宽、圆角和位置都不对。对照图层树、容器尺寸与独立切图，才能确定留白应由哪一层负责，并把设计稿里的图标原样取出来。
- **走查稿混排批注和截图**：设计师常把一轮走查做成一个分区（SECTION），里面混排红字批注、设计画板、局部截图和备注。只看其中一张图容易漏批注，旧稿或同名画板也可能被误当最新依据；需要先按分区 ID 列出全部可见子项、文字与坐标，再逐板取原图或切图。
- **多轮改版**：设计师更新设计稿后，字号、间距、字重、文案或图标都可能变化。继续按旧截图或旧采稿包实现会返工；`check`、`history` 和 `diff` 用来确认最新一轮和具体改动。
- **Agent 需要结构化结果**：相比只给一张 PNG，`dsl.json` 提供图层树和原始属性，`design-spec.json` 提供量化参数，`raw.txt` / `raw.css` 可作为组件实现参考，整板与多倍率 PNG/SVG 用来复核和复用素材。

`modao-d2c` 以画板或节点 ID 组织这些资料，让开发、设计走查和 AI Agent 在实现、检查、改版各环节都引用同一份设计依据。

## 快速开始

支持 macOS、Windows 和 Linux。首次认证使用 `modao-d2c auth login` 打开独立 Chrome 完成登录。画板定位与 PNG 渲染默认使用 Go（macOS/Windows 自动启用 GPU 硬件加速），生成 JSX/CSS 需要访问墨刀服务。

### 1. 定位目标画板

`modao-d2c auth import-chrome --url "$url"` 会打开独立 Chrome 窗口，用户登录后保存本次会话并验证分享稿。省略 `--url` 只登录。此入口不读取日常 Chrome 配置，旧版的配置目录和存储提取选项已停用。

以下示例使用 fish。将 `url` 设为已获访问权限的墨刀分享链接。Bash 和 Zsh 使用 `url='…'` 赋值。

```fish
set url 'https://modao.cc/design/share/REPLACE_WITH_SHARE_ID'
modao-d2c auth ensure --url "$url"
modao-d2c boards --url "$url" --all-pages --filter '首页'
```

在 `result.boards` 中核对名称和页面归属，提取目标画板的 `id`。若目标为分区（`SECTION`），可先[查询分区直属子项](#定位画板分区与批注)。

### 2. 导出设计资料

以「首页」画板为例，使用上一步返回的 ID 替换 `1:2`。`--pack-dir` 指定采稿包目录。

```fish
modao-d2c capture --url "$url" --board-id 1:2 --name 首页 --pack-dir ./out/home
```

如果分享链接中的 `item-id` 或 `node-id` 已经指向目标画板，可以省略 `--board-id`。

### 3. 核验采稿结果

采集成功后，`out/home/pack.json` 的 `status` 为 `ok`。主要产物按画板名称与 ID 组织。

```text
out/home/
├── pack.json                    采稿状态、目标画板和耗时
├── design/
│   └── 首页--1_2.png             整板预览图
└── d2c/首页--1_2/
    ├── raw.txt                  JSX 代码
    ├── raw.css                  样式
    ├── design-spec.md           便于阅读的设计规范
    ├── design-spec.json         供脚本和 Agent 读取的设计参数
    ├── dsl.json                 图层树与原始属性
    └── meta.json                画板标识、代码来源和内容哈希
```

AI Agent 可直接将采稿包目录作为任务输入。通过 `pack.json` 确认采集状态与目标 ID，从 `design-spec.json` 提取样式参数，结合 `dsl.json` 解析父子关系。生成的 JSX/CSS 可作为组件实现参考，整板 PNG 用于最终视觉核对。

## 常用任务

### 定位画板、分区与批注

`--filter` 按名称或 ID 子串筛选，`--find` 按完整节点 ID 定位。追加 `--children` 可按图层顺序列出可见直属子项，包括画板（`FRAME`）和文字（`TEXT`）。

```fish
modao-d2c boards --url "$url" --find '1:1' --children
```

单个节点读取 `result.node.children`。批量查询可传 `--find '1:1,1:2'`，从 `result.nodes[].children` 按输入顺序读取。`childCount` 包含隐藏项和内部项，因此可能大于可见子项数。

走查分区里经常混排批注文案、设计画板和截图。追加 `--text`，一次取得每个直属子项的全局坐标和可见文字。文字按图层树顺序列在 `texts` 中，保留图层 ID、原文换行及组件实例覆盖后的文案。纯位图返回空数组；图中的红框和像素文字仍需查看切图。

```fish
modao-d2c boards --url "$url" --find '1:1' --children --text \
  | jq '.result.node.children[] | {id, name, globalLeft, globalTop, texts}'
```

### 提取设计规范与代码

`inspect` 直接提取图层位置、字号、颜色、圆角和阴影，省去整板渲染。追加 `--code --lang react` 可同时导出代码，目标语言支持 `react`、`vue` 和 `html`。

```fish
modao-d2c inspect --url "$url" --board-id 1:2 --out ./out/spec
```

给 Agent 或脚本使用时可加 `--summary`。终端只输出画板、统计与 `specFiles` 路径，完整图层树继续写入 `design-spec.json`，可按批注对应的节点 ID 按需读取。

```fish
modao-d2c inspect --url "$url" --board-id 1:2 --summary --code --out ./out/spec
```

### 导出图标、插图和 SVG

`slice` 按图层 ID 导出指定倍率的 PNG，无需预设切图规格。`assets --svg` 批量提取画板内的位图原图与矢量图标，`svg` 可单独导出单个矢量节点或整板全部图标。示例中 `1:2` 为画板 ID，`1:3` 为图标 ID。

```fish
modao-d2c slice --url "$url" --board-id 1:2 --layer-id 1:3 \
  --format png --scale 3 --out ./out/icon@3x.png
modao-d2c svg --url "$url" --node-id 1:3 --out ./out/icon.svg
modao-d2c assets --url "$url" --board-id 1:2 --svg --out ./out/assets
```

整板批量导出示例如下（`svg --board-id` 将画板内全部矢量图标导出到目录）：

```fish
modao-d2c svg --url "$url" --board-id 1:2 --out ./out/icons
```

单独导出 SVG 时使用 `--format svg` 和 `.svg` 文件名。复杂效果可能以内嵌 PNG 的方式保留，查看回执中的 `sourcePath` 可确认实际输出形式。

纯 Go PNG 回执的 `renderBounds` 使用设计逻辑像素。`offsetX` 和 `offsetY` 相对于图层在直接父容器中的变换锚点，`width` 和 `height` 是含效果外扩的画布尺寸。例如图层锚点为 `(100, 60)`，回执偏移为 `(-4, -6)`，切图左上角应放在 `(96, 54)`。图层原尺寸仍可从 `logicalWidth`、`logicalHeight` 读取。带阴影或模糊的装饰通常不传 `--layer-size`，以保留效果外缘。该参数用于要求输出严格匹配指定尺寸。旧缓存中缺少 `renderBounds` 时，可加 `--no-cache` 重新导出。

大分区导出 PNG 时，传入已量测的整板 `--size WxH` 或子图层 `--layer-size WxH`。超出 PNG 像素预算时，CLI 在渲染前给出建议倍率。若分区包含纯 Go 引擎无法处理的光栅或组件，可在已安装原生渲染组件的环境用相同倍率追加 `--native-only`。

### 对比设计版本与历史

`check` 检查线上版本指针与本地缓存状态；`history` 列出历史版本，或导出指定版本的画板规范与代码；`diff` 将最近一次保存的历史版本与当前画板进行对比，`diff.md` 汇总结构、样式和文案变化，`diff.json` 供自动化检查使用。

```fish
modao-d2c check --url "$url"
modao-d2c history --url "$url" --limit 10 --out ./out/history
modao-d2c history --url "$url" --board-id 1:2 --version '#5' --code --out ./out/history-v5
modao-d2c diff --url "$url" --board-id 1:2 --from latest --to current --out ./out/diff
```

### 展开多画板走查分区

采稿或切图目标命中分区（`SECTION`）时，用 `--expand-section` 自动展开为子画板队列逐个采集：

```fish
modao-d2c capture --url "$url" --board-id 1:1 --expand-section --pack-dir ./out/walkthrough
```

走查稿中的单个批注文字或组件可先通过 `boards --children --text` 核对 ID、坐标和层级，再用 `slice` 按图层导出对应切图。

### Pixso、墨刀设计快照和原型预览

`boards` 和 `slice` 可读取本地 `.pix` 归档、`.pixkw` 快照或公开的 Pixso 文件直链。`.pix` 使用归档内的 schema。裸快照可用 `--schema` 指定对应版本，图片与字体需要本机已有缓存。墨刀设计分享链接继续使用 `--url`。

```fish
modao-d2c boards --input design.pix --all-pages
modao-d2c slice --input design.pix --board-id 2:100 --out board.png
modao-d2c boards --input design.pixkw --schema pixso.binary --find 2:100 --children
```

墨刀公开原型支持社区详情、`p2mkt_view` 预览链接及本地 `.pak`、`.flpak`。用 `boards` 查询画布 ID，按 `pageName` 区分同名画布。渲染本地原型时也可能联网下载墨刀图片。

```fish
set link 'https://modao.cc/p2mkt_view/mtmfnraivolqqpnk'
modao-d2c boards --url "$link" --filter 监视画面
modao-d2c slice --url "$link" --board-id rcUwG22lUx0qycsurAOW1l --out monitor.png
```

原型仅导出整张画布的静态 PNG，部分组件、动画、矢量和字体效果仍有差异。检查 `result.warnings` 了解降级情况。`pngValidated` 和 `dimensionsValidated` 分别表示文件完整性和尺寸校验，视觉一致性需要单独比对。

## 批量采稿

将需要定期复核的画板保存为 `boards.yaml`。`size` 支持自动识别（`auto`）或已确认的逻辑宽高。

```yaml
targets:
  - name: 首页
    id: '1:2'
    size: auto
  - name: 详情页
    id: '1:4'
    size: 1440x900
```

`--dry-run` 仅校验参数与清单。采集中断后，可在原采集命令中追加 `--resume`，复用已通过完整性校验的结果。

```fish
modao-d2c capture --url "$url" --manifest boards.yaml --dry-run
modao-d2c capture --url "$url" --manifest boards.yaml --pack-dir ./out/review
```

需要在另一台机器上复用墨刀登录态与渲染环境时，使用 `modao-d2c server` 常驻服务，并在调用端用 `remote` 和配对文件访问。配对、`server` 与 `remote` 示例见 [SERVER.md](SERVER.md)。

## MCP 服务

`modao-d2c mcp` 内置标准 Model Context Protocol 服务，支持 `stdio`（默认）和 `Streamable HTTP` 两种传输方式，可在 Codex、Claude Code、Cursor 等客户端中直接调用墨刀采稿能力。首次使用前先在终端完成一次 `modao-d2c auth login`。

在对话里直接给出墨刀分享链接，Agent 可以按 `modao_status` → `modao_boards`（定位画板/看走查分区）→ `modao_inspect` 或 `modao_capture`（取规范/代码/PNG）→ `modao_slice`（切图对照）→ `modao_diff`（复核改版）的流程工作，不需要手工导出文件。

### 工具清单

| 工具名 | 覆盖场景 | 主要参数 |
| --- | --- | --- |
| `modao_status` | 检查登录态、渲染环境与守护进程，可选对分享稿快速验活 | `url`、`verify`、`nativeProbe` |
| `modao_check` | 检查设计稿线上版本指纹与本地缓存状态 | `url`、`timeoutSeconds` |
| `modao_boards` | 枚举页面与画板、关键词筛选、批量精确定位、分区直属子项与走查文字坐标 | `url`、`allPages`、`filter`、`find`、`children`、`text`、`offline` |
| `modao_inspect` | 提取量化设计规范（字号、行高、颜色、圆角、阴影），可选生成 React/Vue/HTML 代码 | `url`、`boardId`、`code`、`lang`、`outDir`、`includeTree`、`offline` |
| `modao_capture` | 单板或内联 `targets` 批量采集整板 PNG、JSX/CSS 与证据包，支持分区展开与续采 | `url`、`boardId`、`targets`、`expandSection`、`packDir`、`includeImage` |
| `modao_slice` | 任意画板或子图层 1×/2×/3× PNG 与 SVG 切图，支持离线复用与内联 PNG 预览 | `url`、`boardId`、`layerId`、`format`、`scale`、`out`、`includeImage` |
| `modao_assets` | 批量下载画板内无损位图原图，可选同时导出全部矢量图标 | `url`、`boardId`、`svg`、`outDir`、`offline` |
| `modao_svg` | 无损导出单个矢量节点或整板全部图标为 SVG | `url`、`nodeId`、`boardId`、`out`、`offline` |
| `modao_history` | 列出历史版本，或导出指定历史版本的画板规范与代码 | `url`、`boardId`、`version`、`limit`、`code` |
| `modao_diff` | 对比同一画板两个版本的结构、样式与文案差异 | `url`、`boardId`、`from`、`to`、`outDir` |

在 `modao_slice` 和单板 `modao_capture` 中传入 `includeImage: true`，服务会将不超过 4 MiB 的 PNG 以 MCP 图片内容一并返回，方便多模态 Agent 直接查看渲染结果。

服务端默认不绑定单个设计稿。配置完成后，在对话中直接给出任意墨刀分享链接，Agent 会在调用工具时将其作为 `url` 参数传入，支持随时切换不同设计稿。

### stdio 配置示例

全局安装 `@yuantongkang/modao-d2c` 后，客户端可直接启动 `modao-d2c mcp`。

**Codex**（命令行或 `~/.codex/config.toml`）

```fish
codex mcp add modao-d2c -- modao-d2c mcp
```

```toml
[mcp_servers.modao-d2c]
command = "modao-d2c"
args = ["mcp"]
```

**Claude Code**

```fish
claude mcp add modao-d2c -- modao-d2c mcp
```

**Cursor / Claude Desktop / 通用 JSON**（`.cursor/mcp.json` 或 `.mcp.json`）

```json
{
  "mcpServers": {
    "modao-d2c": {
      "command": "modao-d2c",
      "args": ["mcp"]
    }
  }
}
```

如需将某个实例固定为默认分享稿或默认输出目录，可在 `args` 中直接追加 `--url` 或 `--out` 参数，单次工具调用传入的 `url` 始终优先。

### Streamable HTTP 配置示例

需要多个客户端共享同一个本地服务实例，或通过 HTTP 接入时，使用 `--transport http` 启动服务。服务默认仅绑定 `127.0.0.1:8788`，端点为 `/mcp`，健康检查位于 `/health`，并校验请求 `Origin`。

```fish
modao-d2c mcp --transport http --bind 127.0.0.1:8788
```

**Codex**（命令行或 `~/.codex/config.toml`）

```fish
codex mcp add modao-d2c --url http://127.0.0.1:8788/mcp
```

```toml
[mcp_servers.modao-d2c]
url = "http://127.0.0.1:8788/mcp"
```

**Claude Code**

```fish
claude mcp add --transport http modao-d2c http://127.0.0.1:8788/mcp
```

**Cursor / 通用 HTTP MCP 客户端**（`.cursor/mcp.json`）

```json
{
  "mcpServers": {
    "modao-d2c": {
      "url": "http://127.0.0.1:8788/mcp"
    }
  }
}
```

绑定非本机回环地址时，需通过 `--token` 启用 Bearer 鉴权，并在客户端补充 `Authorization: Bearer <token>` 请求头。

## 性能基准

### 整板 PNG 导出

在 Apple M3 上，使用同一份本地设计文档和预热后的守护进程，对比纯 Go 与 FusionCore WASM 两条渲染路径。每轮执行 `slice --offline --no-cache --format png`，重新绘制、编码并校验 PNG。表中为命令启动至文件写入完成的耗时中位数，降幅以 FusionCore WASM 为基准。

| 画板尺寸 | 倍率 | 纯 Go | FusionCore WASM | 耗时降低 |
| --- | ---: | ---: | ---: | ---: |
| 1440 × 900 | 1× | **62.90 ms** | 76.88 ms | 18.2% |
| 1440 × 900 | 2× | **131.12 ms** | 195.64 ms | 33.0% |
| 1440 × 900 | 3× | **270.42 ms** | 365.70 ms | 26.1% |
| 1440 × 1340 | 1× | **102.15 ms** | 153.49 ms | 33.4% |
| 1440 × 1340 | 2× | **271.79 ms** | 372.40 ms | 27.0% |
| 1440 × 1340 | 3× | **569.31 ms** | 637.79 ms | 10.7% |

1440 × 900 画板每组采样 9 次，1440 × 1340 画板每组采样 5 次。六组输出逐像素比较，两个引擎之间的严格 RGBA 差异率为 **0.91%–1.81%**。字体、滤镜、抗锯齿与边界取整均可能影响结果。[原始渲染测试记录](https://github.com/yuantongkang/modao-d2c/releases/tag/v0.6.3)

### 分区查询与内存占用

在 Apple M3 上使用同一份离线快照，执行 `boards --offline --no-daemon --find <分区ID> --children`。每次启动独立 CLI 进程，每组预热 3 次、计时 15 次。下表列出进程耗时和峰值常驻内存（RSS）各自的中位数。

| 读取方式 | 进程耗时 | 峰值 RSS |
| --- | ---: | ---: |
| 完整解码文档（`--no-cache`） | 129.16 ms | 203.0 MiB |
| 命中节点子集缓存 | **7.15 ms** | **20.3 MiB** |

两种方式返回的节点信息完全一致，均包含 12 个画板和 6 个文字图层。该样本中，缓存命中时查询耗时降低 **94.5%**，峰值内存降低 **90.0%**。计时范围仅覆盖本地 CLI 进程从启动到输出查询结果的全过程。

### 纯 Go GPU 硬件加速

纯 Go 渲染引擎内置原生 GPU 计算着色器加速，覆盖背景模糊融合（3-pass 2D 分块滑窗盒式模糊 + 遮罩合成）、高斯模糊/阴影卷积管线与大图 Porter-Duff Alpha 合成，并自动保留 CPU 降级路径。

- **macOS**：原生 Apple Metal Compute（统一内存缓冲池 + `MTLBinaryArchive` 管线磁盘缓存）。
- **Windows**：纯 Go Direct3D 11 Compute（HLSL `cs_5_0`，直调 `d3d11.dll` 与 `d3dcompiler_47.dll`，零 CGO、零额外 DLL 依赖）。
- **验证与开关**：运行 `modao-d2c doctor --gpu` 执行实时 GPU 与 CPU 逐像素校验；设置 `MODAO_GO_GPU=0` 可强制切回纯 CPU。

Apple M3 实测 `BenchmarkApplyGoBackdrop1440x900Radius144`（1440 × 900、半径 144 背景模糊合成）：

| 平台与路径 | 耗时/次 | 堆分配 | 分配次数 | 像素最大偏差 |
| --- | ---: | ---: | ---: | ---: |
| macOS Apple M3 纯 Go CPU（`MODAO_GO_GPU=0`） | 20.54 ms | 15.56 MB | 73 | 基准 |
| macOS Apple M3 纯 Go Metal GPU（默认） | **2.86 ms** | **5.19 MB** | **3** | **0（box/gaussian/composite）** |
| Windows AMD Ryzen 7 7840H 纯 Go CPU（`MODAO_GO_GPU=0`） | 58.03 ms | 15.56 MB | 84 | 基准 |
| Windows AMD Radeon 780M 纯 Go D3D11 GPU（默认） | **27.88 ms** | **5.19 MB** | **31** | **0（box/gaussian/composite）** |

## 使用提示

| 场景 | 做法 |
| --- | --- |
| 检查纯 Go GPU 硬件加速 | 运行 `modao-d2c doctor` 查看 `result.goGPU`，运行 `modao-d2c doctor --gpu` 执行实时 GPU/CPU 像素一致性自检；设置 `MODAO_GO_GPU=0` 可关闭 GPU 加速。 |
| 分享稿无法访问 | 用 `modao-d2c auth verify --fast --url "$url"` 核对登录态和访问权限。 |
| 离线读取与渲染 | 预先缓存文档、图片与字体。`boards`、`inspect` 和 `slice` 支持 `--offline`。代码生成仍需联网。 |
| 重复导出同一张 PNG | `slice --offline --reuse-offline` 校验快照、参数和文件哈希后复用成品。字体或图片更新后，使用 `--no-cache` 重新渲染。 |
| 检查设计稿更新 | 运行 `modao-d2c check --url "$url"`，查看线上版本和本地缓存状态。 |
| 走查分区漏批注 | 先运行 `modao-d2c boards --url "$url" --find <分区ID> --children --text` 看全文字与坐标，再按子板或图层 `capture` / `slice`。 |
| 检查与自动升级 CLI | 运行 `modao-d2c update --check` 检查新版本，运行 `modao-d2c update` 自动升级（优先按 `npm`/`pnpm`/`bun` 升级，独立二进制通过 GitHub Release 校验 SHA-256 后自替换）。日常命令每 20 小时后台刷新一次本地版本缓存，发现新版本时在 `stderr` 提示；可通过 `modao-d2c update --dismiss` 跳过当前版本提示或设置 `MODAO_NO_UPDATE_CHECK=1` 关闭自动提示。 |

登录文件和缓存默认保存在 `~/.modao-d2c-cli/`。反馈问题时请附操作系统、`modao-d2c version` 输出和脱敏后的错误信息，移除凭证、私有链接和设计内容。

## 支持作者

如果这个项目对你有帮助，欢迎扫码支持作者。

<p align="center">
  <img src="assets/wechat-pay.png" alt="微信支付" width="240" />
  &nbsp;&nbsp;
  <img src="assets/alipay-pay.png" alt="支付宝" width="240" />
</p>

## 许可

项目采用 [MIT 许可证](LICENSE)。Go 模块依赖遵循各自的许可证。PNG 解码测试中的两个灰阶样本来自 Go 标准库，详见[上游许可证](internal/imageops/testdata/LICENSE)。
