# modao-d2c

**把墨刀画板导出为整板 PNG、JSX/CSS 和结构化设计规范。**

`modao-d2c` 是一款面向前端开发者和 AI Agent 的命令行工具。通过墨刀分享链接，你可以定位画板、按图层切图，也可以对比两次改稿之间的差异。

[下载 CLI](https://github.com/yuantongkang/modao-d2c/releases/latest) · [为什么做这个工具](#为什么做这个工具) · [快速开始](#快速开始) · [常用任务](#常用任务) · [批量采稿](#批量采稿) · [反馈问题](https://github.com/yuantongkang/modao-d2c/issues)

## 为什么做这个工具

“按墨刀里的首页做一下。”

打开链接，画布上有三张都叫「首页」的画板，分别是桌面版、移动版和上一轮评审稿。群里发过一张截图，图标在另一个压缩包里。**手里的截图、样式参数和图标，来自同一张画板吗？**

把任务交给 AI Agent 时，这个问题更明显。截图能说明卡片怎么排列，却很难看出标题的行高，也很难判断图标四周的留白来自图片本身，还是外层容器的内边距。只要猜错一处，换一段文案或换一个屏幕宽度，布局就可能偏离设计。

`modao-d2c` 用**画板 ID** 把开发和走查时需要的资料关联起来。

- **开发前**，按名称找到候选画板，核对所在页面、尺寸和图层层级，再用 ID 选定这次要实现的稿件。
- **实现时**，对照整板 PNG 看布局，从设计规范读取行高，再对照图层树里的图标和容器尺寸，确定留白该写在哪里。
- **改稿后**，对比同一画板的历史版本和当前稿，查看哪些文案、样式或图层发生了变化，再决定要更新哪些组件和素材。

把确认过的画板 ID 保存到清单里，下一轮走查就能用同一条命令重新采集。接手的人和 Agent 也能从输出目录查到每份代码和预览图对应的设计来源。

## 快速开始

CLI 支持 macOS、Windows 和 Linux。默认使用纯 Go 读取和渲染画板。首次登录时会打开独立的 Chrome 窗口，生成代码时需要访问墨刀服务。

### 1. 找到目标画板

将示例地址换成你有权限访问的墨刀设计稿分享链接。以下示例使用 fish，在 Bash 或 Zsh 中可用 `url='…'` 设置同一个变量。

```fish
set url 'https://modao.cc/design/share/REPLACE_WITH_SHARE_ID'
modao-d2c auth ensure --url "$url"
modao-d2c boards --url "$url" --all-pages --filter '首页'
```

在 `result.boards` 中核对名称和所在页面，记下目标的 `id`。如果搜到的是分区（`SECTION`），先[查看分区里的画板](#查看分区里的画板)。

### 2. 导出设计资料

假设选中的「首页」画板 ID 是 `1:2`。将它替换成上一步的实际 ID，运行一次 `capture`。

```fish
modao-d2c capture --url "$url" --board-id 1:2 --name 首页 --pack-dir ./out/home
```

如果分享链接中的 `item-id` 或 `node-id` 已经指向目标画板，可以省略 `--board-id`。

### 3. 查看结果

打开 `out/home/pack.json`，确认 `status` 为 `ok`。以下是这次采稿的主要文件。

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

**交给 AI Agent 时**，可以直接指定输出目录，并说明它应该如何使用这些文件。

> 根据 `out/home` 里的首页设计稿实现页面。先看整板 PNG 确认布局，再从 `design-spec.json` 读取尺寸、字体和颜色。参考 `raw.txt` 和 `raw.css`，优先复用项目现有组件。完成后对照 PNG 检查差异。

## 常用任务

### 查看分区里的画板

按名称搜索用 `--filter`，已知节点 ID 用 `--find`。下面的命令只列出分区 `1:1` 的可见直属子项，方便区分画板（`FRAME`）和文字（`TEXT`）。

```fish
modao-d2c boards --url "$url" --find '1:1' --children
```

单个节点读取 `result.node.children`。批量查询可传 `--find '1:1,1:2'`，从 `result.nodes[].children` 按输入顺序读取。`childCount` 包含隐藏项和内部项，因此可能大于可见子项数。

### 只查设计参数

用 `inspect` 导出图层位置、字号、颜色、圆角和阴影。需要代码时加 `--code --lang react`，也可将 `react` 换成 `vue` 或 `html`。

```fish
modao-d2c inspect --url "$url" --board-id 1:2 --out ./out/spec
```

### 导出图标和图片

假设首页里的图标 ID 是 `1:3`。用 `slice` 单独导出 3 倍 PNG，或用 `assets --svg` 一次提取整张画板的位图原图和矢量图标。

```fish
modao-d2c slice --url "$url" --board-id 1:2 --layer-id 1:3 \
  --format png --scale 3 --out ./out/icon@3x.png
modao-d2c assets --url "$url" --board-id 1:2 --svg --out ./out/assets
```

单独导出 SVG 时使用 `--format svg` 和 `.svg` 文件名。复杂效果可能以内嵌 PNG 的方式保留，查看回执中的 `sourcePath` 可确认实际输出形式。

### 查看设计改动

将最近一次保存的历史版本与当前画板对比。打开 `diff.md` 阅读结构、样式和文案变化，或用 `diff.json` 做自动化检查。

```fish
modao-d2c diff --url "$url" --board-id 1:2 --from latest --to current --out ./out/diff
```

## 批量采稿

需要反复核对同一组页面时，把目标保存为 `boards.yaml`。画板尺寸可填 `auto`，也可以写入已确认的逻辑宽高。

```yaml
targets:
  - name: 首页
    id: '1:2'
    size: auto
  - name: 详情页
    id: '1:4'
    size: 1440x900
```

先用 `--dry-run` 校验清单，再执行采集。中断后，在第二条命令末尾加 `--resume`，复用已通过完整性校验的结果。

```fish
modao-d2c capture --url "$url" --manifest boards.yaml --dry-run
modao-d2c capture --url "$url" --manifest boards.yaml --pack-dir ./out/review
```

## 使用提示

| 场景 | 做法 |
| --- | --- |
| 分享稿无法访问 | 用 `modao-d2c auth verify --fast --url "$url"` 核对登录态和访问权限。 |
| 需要离线工作 | 先联网缓存文档及所需图片、字体。`boards`、`inspect` 读取规范和 `slice` 切图可加 `--offline`。代码生成仍需联网。 |
| 反复导出相同的 PNG | 在 `slice` 命令中加 `--offline --reuse-offline`。工具会校验快照、参数和文件哈希。字体或图片更新后用 `--no-cache` 重新渲染。 |
| 想确认设计稿是否更新 | 运行 `modao-d2c check --url "$url"`，查看线上版本和本地缓存状态。 |

登录文件和缓存默认保存在 `~/.modao-d2c-cli/`。反馈问题时请附操作系统、`modao-d2c version` 输出和脱敏后的错误信息，移除凭证、私有链接和设计内容。

## 许可

项目采用 [MIT 许可证](LICENSE)。Go 模块依赖遵循各自的许可证。PNG 解码测试中的两个灰阶样本来自 Go 标准库，详见[上游许可证](internal/imageops/testdata/LICENSE)。
