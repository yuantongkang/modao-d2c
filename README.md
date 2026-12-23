<img src="assets/modao-d2c-icon.png" alt="" width="88" align="right">

# modao-d2c

**让前端开发者和 AI 编程助手读取墨刀设计稿、墨刀原型和 Pixso 图层。**

使用 [Pixso 图层链接和墨刀原型编辑链接](GUIDE.md#网页编辑链接) 时，`boards`、`inspect` 和 `slice` 会按站点选择读取方式。墨刀原型默认零浏览器纯 Go 解析整份项目页面、图层与静态 PNG，可按需加 `--browser` 回退独立 Chrome；Pixso 支持独立登录核对节点，或通过官方远程 MCP 获取结构数据及 PNG 预览。

给 `modao-d2c` 一个墨刀画板链接，就能拿到整板 PNG、图层坐标、文字样式和前端参考代码。需要复用图标或装饰时，按图层 ID 导出 PNG 或 SVG，无需设计师提前设置切图。

例如，图标肉眼看只有 16 × 16 px，离右侧文字大约 12 px；但设计稿里图标图层实际是 24 × 24 px（每侧带 4 px 透明留白），图层到文字的真实间距只有 8 px。若按截图目测写 `gap: 12px`，放进导出的 24 × 24 px 完整切图后视觉间距会变成 16 px；若强行把切图缩成 16 × 16 px，图标本体又会被压小。用 `modao-d2c` 读取真实图层尺寸、透明边界与边到边间距，就能直接按 24 × 24 px 占位配 `gap: 8px` 一次对齐。

**为什么这么快且不需要浏览器？**

- **零浏览器纯 Go 渲染引擎**：直接解析墨刀 / Pixso 原生 Kiwi 二进制快照，内置矢量光栅化、字形塑形、阴影/模糊滤镜与 PNG/SVG 编码，日常查图和切图无需拉起 Chrome。
- **原生 GPU 硬件加速**：macOS 内置 Metal 计算着色器（附带原生 Metal-GL 后端），Windows 支持 Direct3D 11，大半径高斯模糊与背景毛玻璃直接卸载到 GPU 执行。
- **游戏引擎级渲染管线**：采用单帧缓冲直绘 + Scissor 裁剪、透明容器 SaveLayer 消除、AABB 视锥裁剪、瞬态 Render Target 内存池与多核并行子树渲染，Apple M3 上 3× 整板（4320 × 3693）完整重绘约 343 ms，内存分配下降 80%。
- **按需解码与离线成品复用**：本地 `.pixkw` 按查询范围缓存节点子集，配合 `--reuse-offline` 校验快照与成品 SHA-256，同快照重复导出可降至约 7 ms。

[npm](https://www.npmjs.com/package/@yuantongkang/modao-d2c) · [接入 AI 助手](#接入-ai-助手) · [使用参考](GUIDE.md) · [远程采稿](SERVER.md) · [反馈问题](https://github.com/yuantongkang/modao-d2c/issues)

## 快速开始

无需安装，直接运行（推荐，Node.js 22+）：

```sh
npx -y @yuantongkang/modao-d2c version
```

需要在终端长期使用 `modao-d2c` 命令时再全局安装：

```sh
npm install -g @yuantongkang/modao-d2c
```

在墨刀中选中目标画板，复制有权访问的分享链接。以下示例使用 fish；Bash 或 Zsh 请把第一行改成 `url='…'`。

```fish
set url 'https://modao.cc/design/share/REPLACE_WITH_SHARE_ID?item-id=1:2'
npx -y @yuantongkang/modao-d2c auth ensure --url "$url"
npx -y @yuantongkang/modao-d2c capture --url "$url" --pack-dir ./out/home
```

全局安装后，下文示例可省略 `npx -y @yuantongkang/modao-d2c` 前缀，直接使用 `modao-d2c`。

`auth ensure` 会检查权限，需要登录时打开独立 Chrome。之后查询图层和渲染 PNG 默认无需启动浏览器。`capture` 会访问墨刀服务生成参考代码。

打开 `out/home/pack.json`，确认 `status` 为 `ok` 且画板 ID 正确。先看 `design/` 下的 PNG 确认页面和交互状态，再到 `d2c/` 下对应的画板目录查看：

| 要核对什么 | 看哪个文件 |
| --- | --- |
| 字号、字重、行高、颜色、圆角和阴影 | `design-spec.md`，脚本可读 `design-spec.json` |
| 图层 ID、父子关系与原始属性 | `dsl.json` |
| 组件结构与 CSS 写法 | `raw.txt`、`raw.css`，默认生成 React 参考代码 |
| 画板标识、代码来源和内容哈希 | `meta.json` |

只有文档链接时，用 `modao-d2c boards --url "$url" --all-pages --filter '首页'` 查找画板，再给 `capture` 加上 `--board-id 1:2`。示例中的 ID 请替换成查询结果。

## 读取全部评论（含无桌面环境）

先执行 `modao-d2c comments --help`。该命令从 0.15.0 起可用。无桌面环境的会话挂载和 `MT_NOT_FOUND` 排查步骤见[公开技能说明](skill/modao-d2c/SKILL.md)。

```fish
modao-d2c auth verify --fast --url "$url"
modao-d2c comments --url "$url" --out ~/.modao-d2c-cli/out/comments.md
```

命令读取整份设计稿，保留主评论和回复。需要机器处理的原文和坐标时，把输出扩展名改成 `.json`。只有退出码为 0 且本次回执 `total` 为 0 才能报告无可见评论。

## 精确还原一个组件

以搜索框为例，先确认当前画板是默认态还是聚焦态。只需要设计参数时，用 `inspect` 跳过整板渲染和代码生成：

```fish
modao-d2c inspect --url "$url" --board-id 1:2 --layer-id 1:3 --layer-id 1:4 --out ./out/spec
```

1. **算间距。** 将图标和文字的图层 ID 从左到右传给 `--layer-id`，读取第二个图层的 `relativeToPrevious.horizontalGap`。例如图标左边距为 12 px、宽 24 px，文字从 44 px 开始，则间距为 `44 − 12 − 24 = 8 px`。
2. **取素材。** 用图标实例的 ID 导出整个图层，保留透明边缘。3× 图片在页面上仍按设计逻辑尺寸显示。带阴影的素材还要核对 [renderBounds 的偏移和外扩](GUIDE.md#导出图标插图和-svg)。
3. **验实现。** 在浏览器里复现同一状态，比较组件尺寸、文字位置和截图。默认态、聚焦态分别核对，最后再看整页。`modao-d2c` 提供设计侧数据；网页截图和像素差异需要另行测量。

```fish
modao-d2c slice --url "$url" --board-id 1:2 --layer-id 1:3 \
  --format png --scale 3 --out ./out/search@3x.png
```

检查图标透明边缘，或从画板 PNG 裁出局部（坐标和宽高均为实际像素，左上角从 0 开始）：

```fish
modao-d2c image inspect --src ./out/search@3x.png
modao-d2c image crop --in ./out/board.png --roi 20,30,48,48 --out ./out/detail.png
```

`inkBounds` 是透明度通道值大于 0 的最小包围框，全透明时为 `null`。同尺寸图可用 `alpha8SHA256` 比较逐行排列的 8 位透明度，颜色另查；`sha256` 对应完整文件。裁剪拒绝越界、覆盖源图和 16 位输入，输出重新编码，不保留颜色配置等附加信息。

## 离线生成 HTML、React 和 Vue

已有 `inspect` 导出的 `design-spec.json` 时，可直接生成整板或单个组件，无需再访问墨刀或配置模型密钥：

```fish
modao-d2c codegen --input ./out/spec/design-spec.json --out ./out/web --asset 1:3=./out/search@3x.png
```

打开 `out/web/index.html` 看静态预览，或将 `Design.jsx`、`Design.vue` 中所需的组件连同 `styles.css` 和 PNG 复制到项目。`tokens.json` 列出每个 CSS 变量的值和来源图层。只生成搜索框时，追加 `--layer-id` 和搜索框容器的 ID。详见[布局与素材限制](GUIDE.md#离线生成组件)。

从 `0.22.0` 起，可加 `--responsive` 让组件跟随容器宽度。例如，工具栏两端的按钮保持各自尺寸，右上角的角标按设计约束贴右定位，不占用按钮之间的间距。请用新版 `inspect` 重新生成规范来保留这些约束。

## 接入 AI 助手

能运行终端命令的助手可以直接使用 CLI。也可以在完成登录后，选择对应客户端注册 MCP 服务：

```sh
# Codex
codex mcp add modao-d2c -- modao-d2c mcp

# Claude Code
claude mcp add modao-d2c -- modao-d2c mcp
```

把分享链接和页面入口一起发给助手，例如：

> 用 modao-d2c 读取这份墨刀稿，找出搜索框默认态和聚焦态的画板。按图层核对字重、间距和阴影，图标用设计稿的 3× 切图。修改后在浏览器中逐态截图，列出设计值、页面实测值和差值。缺少依据的地方单独标明。

[MCP 工具清单、Cursor 配置与 HTTP 接入](GUIDE.md#mcp-服务)

## 更多用法

| 任务 | 入口 |
| --- | --- |
| 逐条核对走查批注，找出截图中的红框 | [列出分区文字和坐标](GUIDE.md#定位画板分区与批注)，再查看对应图片；纯位图需自行读图 |
| 设计师改稿后，确认哪些文字和样式变了 | [对比同一画板的两个设计版本](GUIDE.md#对比设计版本与历史) |
| 一次导出多张画板，中断后继续 | [批量采稿与断点续采](GUIDE.md#批量采稿) |
| 打开 Pixso 文件或预览墨刀原型 | [文件格式和静态预览限制](GUIDE.md#pixso墨刀设计快照和原型预览) |
| 重复切图、离线使用或排查登录问题 | [加速重复导出](GUIDE.md#加速重复查询和导出) · [使用提示](GUIDE.md#使用提示) · [渲染性能基准](GUIDE.md#性能基准) |

## 支持作者

如果这个项目对你有帮助，欢迎扫码支持作者。

<p align="center">
  <img src="assets/wechat-pay.png" alt="微信支付" width="240" />
  &nbsp;&nbsp;
  <img src="assets/alipay-pay.png" alt="支付宝" width="240" />
</p>

## 许可

项目采用 [MIT 许可证](LICENSE)。Go 模块依赖遵循各自的许可证。PNG 解码测试中的两个灰阶样本来自 Go 标准库，详见[上游许可证](internal/imageops/testdata/LICENSE)。
