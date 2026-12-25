# modao-d2c 使用参考

[快速开始](README.md) · [工作流总览](#工作流总览) · [批量采稿](#批量采稿) · [MCP 服务](#mcp-服务) · [性能基准](#性能基准) · [使用提示](#使用提示)

以下示例使用 fish。将 `$url` 设为有权访问的墨刀分享链接，节点 ID 和尺寸请用实际值替换。

## 工作流总览

```mermaid
flowchart LR
    SRC["设计稿链接 / 本地快照"] --> BOARDS["boards<br/>定位画板 / 分区与批注"]
    BOARDS --> READ["inspect / capture<br/>规范 · 参考代码 · PNG 证据包"]
    READ --> ASSETS["slice / assets / svg<br/>切图 · 原图 · 矢量"]
    READ --> CODEGEN["codegen<br/>离线多目标代码 / Starter 工程"]
    READ --> VERSION["check / history / diff<br/>版本与改版对比"]
```

## 多环境配置

默认使用用户主目录下的 `.modao-d2c-cli`。开发、CI、MCP 或独立服务可分别设置 `MODAO_D2C_HOME`，使用各自可写的私有绝对路径。无需改系统 `HOME`。先用 `auth path` 核对登录文件位置，该命令不会登录。

```fish
env MODAO_D2C_HOME="$HOME/.modao-dev" modao-d2c auth path
```

```powershell
$env:MODAO_D2C_HOME = Join-Path $env:USERPROFILE '.modao-dev'
modao-d2c auth path
```

配置文件按 `--config` → `MODAO_D2C_CONFIG` → 运行目录下的 `config.yaml` 选择，仅读取首个选项。显式指定的文件缺失或包含未知字段时会报错。无用户主目录的服务建议设置 `MODAO_D2C_HOME`，以免沿用工作目录下的 `.modao-d2c-cli`。

```yaml
paths:
  session: /run/secrets/modao/session.json
```

登录文件、浏览器 profile、输出和下载默认位于运行目录下的 `auth/session.json`、`profiles`、`out/runs/latest` 和 `downloads`。YAML 逐项覆盖这些默认值，`~` 仍指系统用户主目录。示例中的登录文件由服务私密挂载，缓存和守护进程状态留在可写目录。并行服务需另外分配不同的监听端口。

**兼容性**：仅配置 `paths.home` 仍只影响使用该字段的缓存、守护进程等，不会改写其余路径。要整体隔离，设置 `MODAO_D2C_HOME` 并核对 YAML 中的显式覆盖。已有文件不会自动迁移。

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

只核对几个红框目标时，重复传入 `--layer-id`。`result.layers` 只返回选定图层，不展开子树；`fills: []`、`strokes: []` 表示该图层没有提取到填充或描边。完整设计规范和源码仍写入 `--out`。

```fish
modao-d2c inspect --url "$url" --board-id 1:2 --layer-id 1:3 --layer-id 1:4 --out ./out/spec
```

从第二个图层开始，`relativeToPrevious` 报告相对于前一个指定图层的左边和顶边差，以及从前一图层右／下边到当前左／上边的带符号距离，单位为画板逻辑 px。负值表示当前左／上边位于参照右／下边之前。要查水平间距，按从左到右的顺序传入；要查垂直间距，按从上到下。这里量的是设计图层框，不是阴影外缘、网页实际换行或未绘制的 hover 状态。

MCP 的 `modao_inspect` 可传 `"layerIds": ["1:3", "1:4"]`，按输入顺序返回 `layers` 和间距。支持 1 至 128 个非空 ID，与 `includeTree: true` 互斥。

### 离线生成组件

```fish
modao-d2c codegen --input ./out/spec/design-spec.json --out ./out/page
modao-d2c codegen --input ./out/spec/design-spec.json --layer-id 1:5 --asset 1:3=./out/icon@3x.png --out ./out/component
```

输入为 `inspect` 或 `capture` 生成的 v1 规范文件，输出目录必须尚不存在。示例中 `1:5` 是容器，`1:3` 是其中的图标。选择图层会保留整棵子树，遇到重名 ID 会报错。输出包括静态 `index.html`、`Design.jsx`、`Design.vue`、共享 `styles.css` 和 `tokens.json`。变量按类别和值去重，名称按本次遍历顺序编号，`layers` 记录来源 ID。

- 横排和竖排会核对图层位置、间距、内边距和对齐方式。单轴 Flexbox 无法复现时，使用相对父层的绝对定位。尺寸沿用设计稿逻辑像素，未推断响应式断点或交互。
- 可重复传 `--asset 图层ID=路径`。完整 PNG 替代对应子树，按图层框显示。请用无外扩的切图，带阴影外扩的图片需要另行处理偏移。缺失素材和复杂样式见回执 `warnings`。单层描边按内描边近似，字体需本机可用。
- 仅处理本地文件，规范与全部 PNG 各限 64 MiB。需要墨刀官方参考代码时仍用 `inspect --code`。

#### 按设计约束生成响应式组件

```fish
modao-d2c inspect --url "$url" --board-id 1:2 --out ./out/spec-v22 --no-cache
modao-d2c codegen --input ./out/spec-v22/design-spec.json --responsive --out ./out/fluid
```

默认保留根节点的设计宽度。`--responsive` 将根宽度设为父容器的 100%，高度沿用设计值。横排或竖排中的填充项随可用空间伸缩；绝对定位项按 `MIN`、`MAX`、`CENTER`、`STRETCH`、`SCALE` 分别保持起边距离、末边距离、中心偏移、两侧距离或尺寸与位置比例。没有约束时保留起边距离和原尺寸。旧规范仍可读取，缺失的约束需用新版重新提取。

两种模式都会单独处理自动布局中的绝对定位图层，并核对主轴居中、末端及两端对齐。换行布局和无法复现的排列回退到坐标定位，详见 `warnings`。不会自动创建移动端画板或断点。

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

`slice` 的目标取决于链接。链接指向画板时，可省略 `--board-id`；链接指向子图层时，请用 `--board-id` 指定所属画板。显式传入的 `--layer-id` 优先，设为画板 ID 可强制导出整板。MCP 的 `boardId`、`layerId` 遵循同样的规则。不同文档可能复用节点 ID，跨文档导出请分别指定 `out` 路径。

```fish
# 链接指向画板；尺寸请替换为实测值
modao-d2c slice --url "$url" --format png --size 1440x900 --out ./out/board.png
```

使用 `slice --format svg` 时，复杂效果可能以内嵌 PNG 保留，回执中的 `sourcePath` 标明实际输出形式。上面的 `svg` 子命令直接导出矢量节点，无需 `--format`。

纯 Go PNG 回执的 `renderBounds` 使用设计逻辑像素。`offsetX` 和 `offsetY` 相对于图层在直接父容器中的变换锚点，`width` 和 `height` 是含效果外扩的画布尺寸。例如图层锚点为 `(100, 60)`，回执偏移为 `(-4, -6)`，切图左上角应放在 `(96, 54)`。图层原尺寸仍可从 `logicalWidth`、`logicalHeight` 读取。带阴影或模糊的装饰通常不传 `--layer-size`，以保留效果外缘。该参数用于要求输出严格匹配指定尺寸。旧缓存中缺少 `renderBounds` 时，可加 `--no-cache` 重新导出。

大分区导出 PNG 时，传入已量测的整板 `--size WxH` 或子图层 `--layer-size WxH`。超出 PNG 像素预算时，CLI 在渲染前给出建议倍率。若分区包含纯 Go 引擎无法处理的光栅或组件，可在已安装原生渲染组件的环境用相同倍率追加 `--native-only`。

### 对比设计版本与历史

`check` 检查线上版本和本地缓存；`history` 列出历史版本或导出指定版本的画板。`diff` 默认比较 `prev` 与 `current`。下面显式指定 `latest`，比较最近保存的版本与当前画板。结果写入 `diff.md` 和 `diff.json`。

```fish
modao-d2c check --url "$url"
modao-d2c history --url "$url" --limit 10 --out ./out/history
modao-d2c history --url "$url" --board-id 1:2 --version '#5' --code --out ./out/history-v5
modao-d2c diff --url "$url" --board-id 1:2 --from latest --to current --out ./out/diff
```

### 展开多画板走查分区

当目标是分区（`SECTION`）时，给 `capture` 加上 `--expand-section`，逐个采集子画板：

```fish
modao-d2c capture --url "$url" --board-id 1:1 --expand-section --pack-dir ./out/walkthrough
```

用 `boards --find 1:1 --children --text` 核对批注位置。单独的文字层和截图也要逐项查看，避免只采集画板而遗漏旁边的说明。

### 网页编辑链接

**Pixso**：复制 `https://pixso.cn/app/design/<文件标识>?page-id=1%3A2&item-id=1%3A3` 形式的图层链接。`item-id` 和显式节点必须一致。

```fish
modao-d2c boards --url "$pixso" --headed
modao-d2c inspect --url "$pixso" --browser --out ./out/node
```

首次在独立 Chrome 中登录。浏览器模式核对文件、页面参数和实际选中行，返回节点、页面名称和属性面板中按顺序可见的 `geometryFields` 原值。未选中、未加载或无权限会失败。登录数据留在工具目录下的 `pixso-profile`，与墨刀和日常浏览器分开。

如果已在本地环境设置 [Pixso 个人访问令牌](https://pixso.cn/developer/zh/mcp/remote-mcp.html) `PIXSO_TOKEN`，默认使用 `https://pixso.cn/mcp`。`boards` 查询链接节点的 `get_metadata`，`inspect` 调用 `get_node_dsl`，`--out` 目录下生成 `pixso.json`。远程查询依据文件标识与节点 ID，页面参数仅作来源记录。`slice --url "$pixso" --out ./out/preview.png` 调用 `get_screenshot`，只接受内嵌 PNG，最长边请求上限 2048，不能作为原始倍率切图。需要原尺寸渲染时可用下方 `.pix` 导入。请勿将令牌放入链接、命令参数或项目文件。

**墨刀原型编辑器**：使用原始 `https://modao.cc/proto/design/<项目标识>` 链接和已有墨刀会话。即使含 `mt` 参数也始终读取当前真实项目。默认零浏览器纯 Go 执行：

```fish
modao-d2c boards --url "$proto" --all-pages
modao-d2c inspect --url "$proto" --board-id "$canvas" --out ./out/proto
modao-d2c slice --url "$proto" --board-id "$canvas" --scale 2 --out ./out/proto.png
```

`boards` 直连项目元数据与 `ww-p2meta`，一次枚举全部页面目录和画布（含多级文件夹路径 `pagePath`，支持 `--page`、`--filter`、`--find`）。`inspect` 拉取并解析完整 `flpak`，返回画布文字、尺寸和全部图层相对坐标、填充与图片地址，写入 `prototype.json`。`slice` 默认走纯 Go 静态渲染（动态组件与部分矢量字体效果可能与编辑器有差异）；如需编辑器原样渲染，可显式追加 `--browser` 走独立 Chrome 截图（隐藏交互标记，校验连续三帧和 PNG 尺寸）。两种网页链接均不支持墨刀设计稿的 `capture` 代码包。

### Pixso、墨刀设计快照和原型预览

`boards` 和 `slice` 可读取本地 `.pix` 归档、`.pixkw` 快照或公开的 Pixso 文件直链。`.pix` 使用归档内的 schema。裸快照可用 `--schema` 指定对应版本，图片与字体需要本机已有缓存。墨刀设计分享链接继续使用 `--url`。

```fish
modao-d2c boards --input design.pix --all-pages
modao-d2c slice --input design.pix --board-id 2:100 --out board.png
modao-d2c boards --input design.pixkw --schema pixso.binary --find 2:100 --children
```

### 加速重复查询和导出

裸 `.pixkw` 快照默认按文件内容、schema 和查询范围缓存节点。首次查询需要解码全文，之后相同范围可直接读取节点子集。`slice` 默认仍会重新绘制，`--no-cache` 可跳过节点缓存。`.pix` 归档始终执行完整解析和内嵌资源检查。

同一画板需要反复导出，且图片和字体保持不变时，可以显式复用上次通过校验的 PNG：

```fish
modao-d2c slice --input design.pixkw --board-id 2:100 --scale 3 \
  --reuse-offline --out board@3x.png
```

首次执行会渲染并保存回执。再次执行会核对快照内容、schema、目标、倍率、渲染器和 PNG 的 SHA-256。命中后 `result.sourcePath` 以 `offline-replay:` 开头。已有目标文件内容一致时保留原文件；换到新路径会复制已校验的成品。若源文件被修改或丢失，将重新渲染。

- `--reuse-offline` 用于本地 `.pixkw` 时无需再加 `--offline`。墨刀分享链接仍需同时传 `--offline --reuse-offline --format png`。
- **本机字体或外部图片更新后**，在原复用命令上追加 `--no-cache` 强制重绘并刷新回执。外部资源变化不会改变快照哈希。
- 阴影或模糊可能让切图超过原图层尺寸。若 `dimensionsValidated` 为 `false`，不会复用该 PNG；可通过 `renderBounds` 核对实际绘制范围。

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

在对话里直接给出墨刀分享链接，Agent 无需手工导出文件，可按以下链路工作：

```mermaid
flowchart LR
    STATUS["modao_status<br/>检查登录态与渲染环境"] --> BOARDS["modao_boards<br/>定位画板与分区"]
    BOARDS --> READ["modao_inspect / modao_capture<br/>规范 / 代码 / PNG"]
    READ --> SLICE["modao_slice<br/>切图对照"]
    READ --> DIFF["modao_diff<br/>复核改版"]
```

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

多个客户端可以通过 HTTP 共享服务。默认地址为 `127.0.0.1:8788`，端点为 `/mcp`，健康检查位于 `/health`，服务会校验请求 `Origin`。如果 `daemon` 已占用默认端口，请把下方服务端和客户端的端口一起改为 `8789`。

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

以下为历史测试记录。整板导出、缓存查询和单个特效的计时范围不同，均不包含首次登录及在线获取文档的时间。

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

`BenchmarkApplyGoBackdrop1440x900Radius144`（1440 × 900、半径 144 背景模糊合成）：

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
