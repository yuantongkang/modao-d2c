# modao-d2c

**墨刀设计稿 CLI 与 MCP 服务 · 纯 Go 渲染 · 设计规范提取 · 多倍率切图**

`modao-d2c` 提供命令行与内置 MCP 服务（支持 `stdio` 和 `Streamable HTTP`）。通过墨刀分享链接和画板 ID，可将整板 PNG、JSX/CSS、图层树与设计规范导出到同一目录，供前端开发者核对布局与样式，也让 AI Agent 直接调用工具读取结构化属性、切图并追踪设计变更。

默认渲染路径无需启动浏览器。Apple M3 实测，预热后重绘并导出一张 1440 × 900 的 1× PNG 耗时中位数为 **62.90 ms**。独立进程查询含 18 个直属子项的分区，命中本地子集缓存时耗时中位数为 **7.15 ms**。[查看测试条件与完整对照](#性能基准)

[下载 CLI](https://github.com/yuantongkang/modao-d2c/releases/latest) · [npm](https://www.npmjs.com/package/@yuantongkang/modao-d2c) · [快速开始](#快速开始) · [MCP 服务](#mcp-服务) · [常用任务](#常用任务) · [批量采稿](#批量采稿) · [反馈问题](https://github.com/yuantongkang/modao-d2c/issues)

## 为什么做这个工具

设计交接中，画板、标注、截图和切图往往分散在不同位置。同一份设计稿可能同时保留桌面端、移动端和多轮评审稿。按名称选取画板容易混淆状态，单独传递的截图与素材也缺少可供核对的来源信息。

这种信息缺失会直接影响实现。例如，工具栏中的图标占据 24 × 24 px，实际图形仅占 16 × 16 px。仅凭截图，很难判断四周的 4 px 来自素材透明边缘还是容器内边距。对照图层树、容器尺寸与独立切图，才能确定留白应由哪一层负责，避免在 CSS 中重复添加间距。

`modao-d2c` 以画板 ID 关联设计资料，在开发、自动化和走查环节保留同一份设计依据。

| 工作场景 | 设计依据 | 对应命令 |
| --- | --- | --- |
| 确认目标画板 | 页面归属、父级路径、节点类型、逻辑尺寸 | `boards` |
| 实现页面与组件 | 整板 PNG、JSX/CSS、字号、行高、颜色和图层坐标 | `capture`、`inspect` |
| 提取设计资产 | 指定图层的多倍率 PNG、SVG 与位图原图 | `slice`、`svg`、`assets` |
| 复核设计变更 | 同一画板在两个版本之间的结构、样式和文案差异 | `history`、`diff` |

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

在 `result.boards` 中核对名称和页面归属，提取目标画板的 `id`。若目标为分区（`SECTION`），可先[查询直属子项](#查询分区直属子项)。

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

### 查询分区直属子项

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

### 提取设计规范

`inspect` 直接提取图层位置、字号、颜色、圆角和阴影，省去整板渲染。追加 `--code --lang react` 可同时导出代码，目标语言支持 `react`、`vue` 和 `html`。

```fish
modao-d2c inspect --url "$url" --board-id 1:2 --out ./out/spec
```

给 Agent 或脚本使用时可加 `--summary`。终端只输出画板、统计与 `specFiles` 路径，完整图层树继续写入 `design-spec.json`，可按批注对应的节点 ID 按需读取。

```fish
modao-d2c inspect --url "$url" --board-id 1:2 --summary --code --out ./out/spec
```

### 导出图标和图片

`slice` 按图层 ID 导出指定倍率的 PNG，无需预设切图规格。`assets --svg` 批量提取画板内的位图原图与矢量图标。示例中 `1:2` 为画板 ID，`1:3` 为图标 ID。

```fish
modao-d2c slice --url "$url" --board-id 1:2 --layer-id 1:3 \
  --format png --scale 3 --out ./out/icon@3x.png
modao-d2c assets --url "$url" --board-id 1:2 --svg --out ./out/assets
```

单独导出 SVG 时使用 `--format svg` 和 `.svg` 文件名。复杂效果可能以内嵌 PNG 的方式保留，查看回执中的 `sourcePath` 可确认实际输出形式。

纯 Go PNG 回执的 `renderBounds` 使用设计逻辑像素。`offsetX` 和 `offsetY` 相对于图层在直接父容器中的变换锚点，`width` 和 `height` 是含效果外扩的画布尺寸。例如图层锚点为 `(100, 60)`，回执偏移为 `(-4, -6)`，切图左上角应放在 `(96, 54)`。图层原尺寸仍可从 `logicalWidth`、`logicalHeight` 读取。带阴影或模糊的装饰通常不传 `--layer-size`，以保留效果外缘。该参数用于要求输出严格匹配指定尺寸。旧缓存中缺少 `renderBounds` 时，可加 `--no-cache` 重新导出。

大分区导出 PNG 时，传入已量测的整板 `--size WxH` 或子图层 `--layer-size WxH`。超出 PNG 像素预算时，CLI 在渲染前给出建议倍率。若分区包含纯 Go 引擎无法处理的光栅或组件，可在已安装原生渲染组件的环境用相同倍率追加 `--native-only`。

### 对比设计版本

`diff` 将最近一次保存的历史版本与当前画板进行对比。`diff.md` 汇总结构、样式和文案变化，`diff.json` 供自动化检查使用。

```fish
modao-d2c diff --url "$url" --board-id 1:2 --from latest --to current --out ./out/diff
```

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

## MCP 服务

`modao-d2c mcp` 内置标准 Model Context Protocol 服务，支持 `stdio`（默认）和 `Streamable HTTP` 两种传输方式，可在 Codex、Claude Code、Cursor 等客户端中直接调用墨刀采稿能力。首次使用前先在终端完成一次 `modao-d2c auth login`。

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

## 使用提示

| 场景 | 做法 |
| --- | --- |
| 检查纯 Go GPU 硬件加速 | 运行 `modao-d2c doctor` 查看 `result.goGPU`，运行 `modao-d2c doctor --gpu` 执行实时 GPU/CPU 像素一致性自检；设置 `MODAO_GO_GPU=0` 可关闭 GPU 加速。 |
| 分享稿无法访问 | 用 `modao-d2c auth verify --fast --url "$url"` 核对登录态和访问权限。 |
| 离线读取与渲染 | 预先缓存文档、图片与字体。`boards`、`inspect` 和 `slice` 支持 `--offline`。代码生成仍需联网。 |
| 重复导出同一张 PNG | `slice --offline --reuse-offline` 校验快照、参数和文件哈希后复用成品。字体或图片更新后，使用 `--no-cache` 重新渲染。 |
| 检查设计稿更新 | 运行 `modao-d2c check --url "$url"`，查看线上版本和本地缓存状态。 |
| 检查与自动升级 CLI | 运行 `modao-d2c update --check` 检查新版本，运行 `modao-d2c update` 自动升级（优先按 `npm`/`pnpm`/`bun` 升级，独立二进制通过 GitHub Release 校验 SHA-256 后自替换）。日常命令每 20 小时后台刷新一次本地版本缓存，发现新版本时在 `stderr` 提示；可通过 `modao-d2c update --dismiss` 跳过当前版本提示或设置 `MODAO_NO_UPDATE_CHECK=1` 关闭自动提示。 |

登录文件和缓存默认保存在 `~/.modao-d2c-cli/`。反馈问题时请附操作系统、`modao-d2c version` 输出和脱敏后的错误信息，移除凭证、私有链接和设计内容。

## 许可

项目采用 [MIT 许可证](LICENSE)。Go 模块依赖遵循各自的许可证。PNG 解码测试中的两个灰阶样本来自 Go 标准库，详见[上游许可证](internal/imageops/testdata/LICENSE)。
