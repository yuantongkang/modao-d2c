# modao-d2c

**墨刀设计稿命令行工具 · 纯 Go 渲染 · 设计规范提取 · 多倍率切图**

`modao-d2c` 通过墨刀分享链接和画板 ID，将整板 PNG、JSX/CSS、图层树与设计规范导出到同一目录。前端开发者可据此核对布局与样式，AI Agent 可直接读取结构化属性、按图层提取素材并追踪设计变更。

默认渲染路径无需启动浏览器。Apple M3 实测，预热后重绘并导出一张 1440 × 900 的 1× PNG 耗时中位数为 **62.90 ms**。独立进程查询含 18 个直属子项的分区，命中本地子集缓存时耗时中位数为 **7.15 ms**。[查看测试条件与完整对照](#性能基准)

[下载 CLI](https://github.com/yuantongkang/modao-d2c/releases/latest) · [npm](https://www.npmjs.com/package/@yuantongkang/modao-d2c) · [快速开始](#快速开始) · [常用任务](#常用任务) · [批量采稿](#批量采稿) · [反馈问题](https://github.com/yuantongkang/modao-d2c/issues)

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

## 快速开始

支持 macOS、Windows 和 Linux。首次登录通过独立 Chrome 窗口完成。画板定位与 PNG 渲染默认使用纯 Go，生成 JSX/CSS 需要访问墨刀服务。

### 1. 定位目标画板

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

### 导出图标和图片

`slice` 按图层 ID 导出指定倍率的 PNG，无需预设切图规格。`assets --svg` 批量提取画板内的位图原图与矢量图标。示例中 `1:2` 为画板 ID，`1:3` 为图标 ID。

```fish
modao-d2c slice --url "$url" --board-id 1:2 --layer-id 1:3 \
  --format png --scale 3 --out ./out/icon@3x.png
modao-d2c assets --url "$url" --board-id 1:2 --svg --out ./out/assets
```

单独导出 SVG 时使用 `--format svg` 和 `.svg` 文件名。复杂效果可能以内嵌 PNG 的方式保留，查看回执中的 `sourcePath` 可确认实际输出形式。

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

## 使用提示

| 场景 | 做法 |
| --- | --- |
| 分享稿无法访问 | 用 `modao-d2c auth verify --fast --url "$url"` 核对登录态和访问权限。 |
| 离线读取与渲染 | 预先缓存文档、图片与字体。`boards`、`inspect` 和 `slice` 支持 `--offline`。代码生成仍需联网。 |
| 重复导出同一张 PNG | `slice --offline --reuse-offline` 校验快照、参数和文件哈希后复用成品。字体或图片更新后，使用 `--no-cache` 重新渲染。 |
| 检查设计稿更新 | 运行 `modao-d2c check --url "$url"`，查看线上版本和本地缓存状态。 |

登录文件和缓存默认保存在 `~/.modao-d2c-cli/`。反馈问题时请附操作系统、`modao-d2c version` 输出和脱敏后的错误信息，移除凭证、私有链接和设计内容。

## 许可

项目采用 [MIT 许可证](LICENSE)。Go 模块依赖遵循各自的许可证。PNG 解码测试中的两个灰阶样本来自 Go 标准库，详见[上游许可证](internal/imageops/testdata/LICENSE)。
