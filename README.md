# modao-d2c

**零浏览器墨刀采稿 CLI：不启动 Chrome，也能把墨刀画板秒级采成 JSX/CSS、1×/2×/3× 无蓝框 PNG、矢量 SVG、量化设计规范和版本差异。**

从 `0.6.0` 起，Mac、Windows、Linux 的本地 CLI、守护进程和 HTTPS 服务端默认使用纯 Go 渲染。独立二进制可直接执行。npm 入口通过 Node.js 启动对应平台的 Go 二进制。首次 `auth login` 使用独立 Chrome 登录，`capture` 的 JSX/CSS 生成仍需访问墨刀服务。

### 纯 Go 渲染

`slice --format png` 和 `capture` 直接从 Kiwi 读取矢量路径、开放描边、组件母版与实例覆盖，支持旋转、镜像、缩放、透明度、轮廓和亮度蒙版。文字支持字体回退、双向塑形、分段样式、换行、行高、字距、对齐和截断。图片支持 PNG、JPEG、GIF 静态帧、WebP、裁切、平铺、色彩调整、前景和背景模糊及内外阴影。

```fish
modao-d2c slice --url "$share_url" --board-id 1:2 --layer-id 1:3 --format png --scale 3 --out ./out/icon.png
modao-d2c capture --url "$share_url" --board-id 1:2 --out ./out/capture
```

PNG 回执的 `sourcePath` 为 `go:kiwi-v7`。`slice` 省略格式时沿用 SVG，显式加 `--go-only` 且省略格式时输出 PNG。简单矢量 SVG 使用 `go:svg-v1`，复杂合成以 SVG 内嵌 PNG 保存，标记为 `go:svg-embedded-png-v7`。单独切文字时按字形边界输出，画板内的文字和整板截图使用原始排版尺寸。离线切图请先准备已授权的文档、图片与字体缓存，再加 `--offline`。`--no-cache` 强制重新解码文档。

纯 Go 模式遇到不支持的图层会返回错误。字体缺失、竖排、特殊混合、滤镜、抗锯齿和边界取整都可能影响还原精度。本机需要参考引擎时可显式使用 `--native-only`，或使用 `--browser` 选择独立 Chrome。

### 旧版 GPU 基准（v0.2.0）

在同一台 Apple M3 上，针对同一份 **73,068 节点**真实墨刀文档的 `1440×900` 画板实测：

| 场景 | Chrome 渲染路径 | `0.2.0` 零浏览器原生 Metal-GL | 提速 / 质量 |
| --- | ---: | ---: | --- |
| 整板 1× PNG（热守护进程） | ~12,700 ms | **113 ms** | **~112×**，0 Chrome 进程 |
| 跨画板 1× PNG（热守护进程） | ~12,700 ms | **123 ms** | **~103×**，0 Chrome 进程 |
| 2× 高清 PNG（`2880×1800`，热 GPU） | ~14,000–25,000 ms | **251 ms** | **~55×–100×**，无需切图预设 |
| 3× 超清 PNG（`4320×2700`，热 GPU） | ~18,000–35,000 ms | **554 ms** | **~32×–63×**，无需切图预设 |
| 矢量 SVG 导出（1.65 MB，热 GPU） | ~12,000 ms | **136 ms** | **~88×** |
| 版本未变切图缓存命中（`slice`） | ~12,700 ms | **36 ms** | SHA-256 校验通过后直接复用 |
| 单板冷直连截图段（`capture` 并发预热） | ~12,700 ms | **549 ms** | 与 D2C 并发预热（`boot=0ms`） |
| 与 Chrome 像素一致性（`1440×900`） | 基准 | **99.93%–99.95% 逐像素一致** | **`textDiffPixels = 0`**，`maxChannelDelta ≤ 2/255` |

Windows x64（AMD Radeon 780M D3D11 ANGLE）曾实测验证 `0.2.0` 的 GPU 离屏渲染与热守护进程，`1886×543` 画板 1× PNG 热渲染 **72 ms**、2× PNG **204 ms**。

### HTTPS 远程采稿（v0.5.0）

在已登录墨刀的主机运行 `server`，其他电脑使用 `remote` 查询画板、下载采稿包和切图。服务端限定可访问的分享稿，客户端通过配对文件验证服务端证书和身份。见 [Windows 服务端与 Mac 客户端部署说明](SERVER.md)。

### 批量定位与直属子项（v0.7.0）

`boards --find '1:2,1:3,1:2'` 只读取一次文档，每个 ID 定位一次，按输入顺序返回 `nodes`，保留重复项。相同节点集合换序或去重后可复用同一份子集缓存。单个 ID 继续返回 `node`。任一 ID 为空或找不到时整次查询失败。按名称搜索用 `--filter`。

拿到分区或未知类型的节点时，先运行 `modao-d2c boards --url "$share_url" --find '1:2' --children`。单个节点读 `result.node.children`，批量读 `result.nodes[].children`。每组按图层树顺序列出可见的直属子项，包含 ID、名称、类型及取整后的非零宽高。用 `type` 区分画板和独立文字，再将目标 ID 传给 `inspect` 或 `capture`。

`childCount` 统计全部直属子项，`children` 跳过隐藏项和内部项，没有可见子项时返回 `[]`。省略 `--children` 时结果中省略该字段。此选项支持 `--offline`，与页面、过滤、展开及浏览器选项互斥。使用已安装版本时可用 `boards --help` 确认支持情况。

直连模式首次读取快照时提取查询所需的节点、组件和矢量数据。重复读取会校验快照、Kiwi schema 和缓存内容，再按需解码。私有缓存位于工具主目录的 `cache/docs/subsets-v1`，最多 256 个槽位，每个有效载荷上限 2 MiB。缓存损坏或不可写时仍可读取完整文档。在线查询仍检查远端版本，`--offline` 使用本地快照。

### 复用离线 PNG（v0.3.0）

在原有 PNG 切图命令上加 `--offline --reuse-offline`，可重复导出同一份本地文档快照。首次仍需已有本地文档、有效会话与可用的原生渲染环境。再次导出会校验文档、参数和成品 SHA-256：同路径不重写，换 `--out` 则原子复制。源 PNG 缺失或内容变化时会重新渲染。字体、图片或渲染引擎更新后，加 `--no-cache` 强制刷新。该模式不检查线上版本。

Apple M3 单画板（3772×1086）CLI 中位数：强制重渲染 2164 ms（3 次），同路径回放 9.2 ms、换路径回放 13.4 ms（各 10 次）。这是重复导出提速，不是首次渲染提速。

## 为什么做这个工具

设计交接不该只有一个链接和几张散落的截图。前端要知道该做哪张画板，走查要知道拿哪张图做对照，交给 AI 时还要把对应的代码、设计规范和素材一起给齐。少一环，就容易拿错同名画板、混用新旧稿，或者在设计改版后把整套素材手工导一遍。

`modao-d2c` 把这段工作连起来：**分享链接＋画板 ID → 同一目标的 JSX/CSS、量化设计规范、像素级无蓝框 PNG、高清切图与版本差异**。

## 核心命令一览

| 命令 | 零浏览器 | 用途 |
| --- | :---: | --- |
| `auth login\|verify\|status\|ensure` | `verify --fast` 是 | 独立登录态管理与极速验活 |
| `check` | 是 | 检查线上 `object_point` 版本指纹与本地缓存状态 |
| `boards` | 是 | 枚举页面/画板，支持 `--all-pages --filter "<关键词>"` 和 `--find "1:2,1:3" --children` 批量定位并查看直属子项 |
| `inspect` | 是 | 提取精确字号/色值/坐标/圆角/阴影规范（`design-spec.json/.md`），加 `--code --lang react\|vue\|html` 导出代码 |
| `capture` | 是 | 采集画板 JSX/CSS、1× PNG 与哈希绑定证据包，支持 `--manifest` 与 `--expand-section` |
| `slice` | 是 | 画板或子图层 1×/2×/3× PNG 或 SVG，支持版本指纹缓存与 `--no-cache` |
| `assets` / `svg` | 是 | 批量提取画板原图与无损矢量图标 SVG |
| `history` / `diff` | 是 | 历史版本列表、历史代码导出与双版本结构/样式/文案量化差异 |
| `daemon start\|status\|stop` | 是 | 启动常驻零浏览器热渲染守护进程（RAM Kiwi 缓存 + 常驻 Metal-GL 渲染池） |
| `server` / `remote` | 按操作 | [部署 HTTPS 采稿服务](SERVER.md)，在 Windows 上处理任务，Mac 取回 JSON 或已校验的 ZIP |
| `doctor [--native-only]` | 是 | 检查登录态与零浏览器原生 GPU 渲染环境（`--native-only` 直接验证离屏 GPU 像素与 PNG/JPEG 编解码） |

## 安装

| 方式 | 运行环境 | 说明 |
| --- | --- | --- |
| npm registry（推荐） | Node.js 22+（无需装 Go） | [查看 `@yuantongkang/modao-d2c`](https://www.npmjs.com/package/@yuantongkang/modao-d2c)；macOS 内置原生 Metal-GL 渲染组件 |
| Go 安装 | Go 1.26+ | `go install github.com/yuantongkang/modao-d2c/cmd/modao-d2c@v0.7.0` |
| GitHub Actions 安装包 | 同 npm 安装 | 可从 [Actions 构建](https://github.com/yuantongkang/modao-d2c/actions/workflows/npm-publish.yml) 下载 `modao-d2c-npm` tarball 安装 |

```sh
npm install -g @yuantongkang/modao-d2c --registry=https://registry.npmjs.org/
modao-d2c version
modao-d2c doctor --native-only   # macOS 验证原生 Metal-GL 离屏 GPU
```

若在需要 Chrome 回退的平台找不到浏览器，可设置 `MODAO_CHROME_PATH` 指向本机 Chrome 可执行文件。

## 快速开始

把占位链接换成自己的墨刀分享地址。首次运行 `auth login` 时在单独打开的 Chrome 窗口中完成登录；之后日常枚举、查规范、采稿和切图全程无需打开 Chrome。

```sh
share_url='https://modao.cc/design/share/REPLACE_WITH_SHARE_ID'

# 1. 首次登录 & 零浏览器验活
modao-d2c auth ensure --url "$share_url"
modao-d2c auth verify --fast --url "$share_url"

# 2. 推荐：启动后台热渲染守护进程（RAM Kiwi + 常驻原生 GPU，单次渲染 ~113ms）
modao-d2c daemon start --background --idle 20m

# 3. 零浏览器全页枚举与搜索
modao-d2c boards --url "$share_url" --all-pages --filter "首页"
modao-d2c boards --url "$share_url" --find "1:2,1:3"

# 4. 零浏览器提取量化设计规范（+ 可选 React/Vue/HTML 代码）
modao-d2c inspect --url "$share_url" --board-id 1:2 --code --lang react --out ./out/spec

# 5. 零浏览器完整采稿（JSX/CSS + 像素级无蓝框 PNG + 证据清单）
modao-d2c capture --url "$share_url" --board-id 1:2 --out ./out/capture

# 6. 零浏览器任意图层 1×/2×/3× 高清切图或矢量 SVG（免导出预设）
modao-d2c slice --url "$share_url" --board-id 1:2 --layer-id 1:3 --format png --scale 2 --out ./out/icon-2x.png
modao-d2c slice --url "$share_url" --board-id 1:2 --layer-id 1:3 --format svg --out ./out/icon.svg

# 7. 零浏览器版本差异与素材提取
modao-d2c diff --url "$share_url" --board-id 1:2 --from prev --to current --out ./out/diff
modao-d2c assets --url "$share_url" --board-id 1:2 --svg --out ./out/assets
```

### 批量清单采集

把多个目标写到 `boards.yaml`：

```yaml
shareUrl: https://modao.cc/design/share/REPLACE_WITH_SHARE_ID
targets:
  - name: 首页
    id: '1:2'
    size: 1440x900
  - name: 详情页
    id: '1:3'
    size: auto
```

```sh
modao-d2c capture --manifest boards.yaml --dry-run
modao-d2c capture --manifest boards.yaml --pack-dir ./out/review
```

使用 `--no-cache` 跳过版本缓存，`--offline` 使用已缓存文档。

## 平台能力矩阵

| 平台 | 默认 Go 协议与渲染 | 可选 GPU 渲染（`--native-only`） | 显式 Chrome 模式 |
| --- | :---: | :---: | :---: |
| macOS arm64 / x64（npm 安装） | 内置 | **开箱内置**（Apple Metal-GL / ImageIO / zlib） | 支持（`--browser` / `--headed`） |
| Windows x64 | 内置 | 支持自行构建 [`experimental/nativegl/`](experimental/nativegl/)（ANGLE D3D11 + WIC） | 支持 |
| Linux arm64 / x64 | 内置 | — | 支持 |

仓库和安装包都不分发墨刀 WASM、字体文件、ANGLE 运行库、设计文件或登录数据；运行期仅在用户本地私有目录 `~/.modao-d2c-cli/cache/` 按需缓存公开引擎与字体资源（`0700`/`0600` 权限）。公开版不包含评论发布或远程任务分发功能。

## 数据与故障排查

- 日常可直接传 `--url`。配置按 `--config`、`MODAO_D2C_CONFIG`、`~/.modao-d2c-cli/config.yaml` 的顺序选取。不同入口的登录路径不一致时，先用 `auth path` 核对。离线读取同时依赖 `paths.session` 指向的有效登录文件和 `paths.home` 下的文档缓存，首次联网运行 `boards --url "$share_url"` 可准备快照。
- 登录文件、本地缓存、独立浏览器资料与默认输出位于 `~/.modao-d2c-cli/`。`modao-d2c auth path` 只返回登录文件路径。请不要提交登录文件、私有分享链接或采集产物。
- 分享稿打不开时，先用 `auth verify --fast --url` 区分登录失效与稿件权限问题；原生渲染异常时，先用 `modao-d2c doctor --native-only` 确认 GPU 探针通过。
- 各命令均支持 `--help`。报告问题时请附操作系统、`modao-d2c version`、命令和脱敏后的错误，不要附 Cookie、token 或私有稿件。

## 验证和许可

开发验证：`go vet ./...`、`go test -race ./...`。源码采用 [MIT 许可](LICENSE)。Go 模块依赖采用各自许可；PNG 解码测试的两个灰阶样本来自 Go 标准库 `image/png`，附有上游许可 [`internal/imageops/testdata/LICENSE`](internal/imageops/testdata/LICENSE)。

## npm 发布

GitHub Actions 在 PR 和 `main` 推送时会在 `macos-14` 编译 macOS 双架构 `modao_gl.node`、在 `ubuntu-latest` 运行 `go vet` / `go test -race` 并打包验证 tarball，但不会自动发布。要发布到官方 npm registry：

1. 在 npm 包设置中配置 [Trusted Publishing](https://docs.npmjs.com/trusted-publishers/)：GitHub 用户 `yuantongkang`，仓库 `modao-d2c`，工作流文件 `npm-publish.yml`，环境 `npm`，允许 `npm publish`（OIDC 鉴权，无需 `NPM_TOKEN`）。
2. 从 `main` 手动运行 [**npm package**](https://github.com/yuantongkang/modao-d2c/actions/workflows/npm-publish.yml)，勾选 `publish`。
3. 后续发布前先更新 `package.json` 版本号。推送代码不会自动发布。
