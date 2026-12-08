# modao-d2c

把有权访问的墨刀分享稿采成可核对、可重复生成的本地交付物：**画板和图层清单、研发模式 JSX/CSS、PNG 截图、历史预览，以及 PNG/SVG 切图**。适合做设计走查、交付取证，或把同一批画板反复交给开发和自动化流程。

公开版是本地 Go CLI，操作独立的 Chrome 配置，不接入日常浏览器，也不替代墨刀授权。导出的是设计源和采集证据，不是可以直接上线的应用代码。

## 功能对比

| 任务 | 在墨刀中手动做 | 用 `modao-d2c` | 输出与限制 |
| --- | --- | --- | --- |
| 找画板或图层 | 切页、逐层展开后找目标 | `boards` 按页枚举，支持名称/ID 过滤和有序展开父层 | JSON 清单；用实际节点 ID 采集，不靠同名猜测 |
| 取单个画板 | 打开研发模式，分别保存代码和截图 | `d2c` 或 `capture --board-id` 一次采集；`--skip-screens` 只取代码 | `raw.txt`（JSX）、`raw.css`、`meta.json`；完整采集另有 PNG |
| 批量交付 | 对每张画板重复操作 | `capture --manifest` 按 YAML/JSON 清单采集；支持 `--dry-run`、`--resume` 和 `--workers` | `pack.json` 记录目标及结果；只复用已完整且绑定一致的证据 |
| 看旧版画板 | 打开时光轴，逐个切换验证 | `history` 列出历史，`--version` 保存指定版本的预览 | JSON 与预览 PNG；`--code` 只在拿到该版本绑定的 D2C 响应时导出 |
| 导出画板或图层 | 打开切图面板、选格式和倍率、核对下载 | `slice` 指定画板/图层、格式和倍率；`--preset hd` 提供 3× PNG 快捷选项 | PNG/SVG 和校验结果；公开版需要设计稿为目标配置导出预设 |
| 核对访问 | 打开分享链接看是否有权限 | `auth status` 检查本地登录文件，`auth verify` 验证指定分享稿，`auth ensure` 在失效时引导登录 | 本地登录文件存在，不代表有权访问某份稿件或导出该图层 |

## 安装

| 方式 | 需要什么 | 当前状态 |
| --- | --- | --- |
| Go 安装 | Go 1.26+、Google Chrome | 可直接安装 `v0.1.0` |
| GitHub Actions 安装包 | Node.js 22+、Google Chrome；无需装 Go | 可从成功的 [Actions 构建](https://github.com/yuantongkang/modao-d2c/actions/workflows/npm-publish.yml) 下载 `modao-d2c-npm`，解压后安装 `.tgz` |
| npm registry | 同上 | 首次发布待完成；当前请用 Go 或 Actions 安装包 |

```sh
go install github.com/yuantongkang/modao-d2c/cmd/modao-d2c@v0.1.0
modao-d2c version
```

Actions 安装包包含 macOS、Linux（x64 和 arm64）及 Windows x64 的 CLI 二进制。下载解压后可在安装包所在目录运行：

```sh
npm install -g ./yuantongkang-modao-d2c-0.1.0.tgz
modao-d2c version
```

若找不到 Chrome，可设置 `MODAO_CHROME_PATH` 指向本机的 Chrome 可执行文件。

## 快速开始

把占位链接换成自己的墨刀分享地址。首次运行 `auth login` 时在单独打开的 Chrome 窗口中完成登录。`1:2`、`1:3` 是示例节点 ID，实际以 `boards` 返回的 ID 为准。

```sh
share_url='https://modao.cc/design/share/REPLACE_WITH_SHARE_ID'
modao-d2c auth login --url "$share_url"
modao-d2c auth verify --url "$share_url"
modao-d2c boards --url "$share_url"
modao-d2c capture --url "$share_url" --board-id 1:2 --out ./capture
```

PowerShell 下把第一行换成 `$share_url = 'https://modao.cc/design/share/REPLACE_WITH_SHARE_ID'`；其余单行命令也可直接运行。

目标跨页或藏在嵌套分组中时，用 `--page` 指定准确页名，或按父层顺序重复传 `--expand-path`。`capture` 和 `d2c` 默认尝试推导画板尺寸；需要手动填写时，用设计稿的 **1× 逻辑尺寸**，例如 `--size 1440x900`，不要填高倍截图的尺寸。

### 只拿代码，或一次采多个画板

```sh
modao-d2c d2c --url "$share_url" --board-id 1:2 --skip-screens --out ./out/code
```

把多个目标写到 `boards.yaml`，每个目标都可以单独指定 `page` 和 `expandPath`：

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
modao-d2c capture --manifest boards.yaml --pack-dir ./out/review --serial
```

`--dry-run` 只检查参数和清单，不打开 Chrome。中断后可对同一 `--pack-dir` 加 `--resume`；它不是检查线上是否改版的命令。完成后从 `pack.json` 查目标和状态，再到 `d2c/` 看代码与元数据、到 `design/` 看截图。

### 历史预览与切图

```sh
modao-d2c history --url "$share_url" --board-id 1:2 --size 1440x900 --out ./out/history
modao-d2c history --url "$share_url" --board-id 1:2 --size 1440x900 --version '版本列表中的文本' --out ./out/history
modao-d2c slice --url "$share_url" --board-id 1:2 --layer-id 1:3 --layer-size 24x24 --format png --scale 3 --out ./out/icon.png
modao-d2c slice --url "$share_url" --board-id 1:2 --layer-id 1:3 --format svg --out ./out/icon.svg
```

历史代码在指定 `--version` 后再加 `--code`。如果页面没有提供与该版本绑定的代码响应，就不要把当前版代码当成历史版。切图省略 `--layer-id` 则指向整板，此时请提供真实 `--size`；若提示没有导出预设，请先在墨刀为目标图层配置预设，而不是把低倍 PNG 放大当作高清原图。

## 公开 CLI vs. 原生渲染实验

| 能力 | 公开 CLI / npm 安装包 | [`experimental/nativegl/`](experimental/nativegl/) |
| --- | --- | --- |
| 用途 | 墨刀登录、画板定位、D2C、历史与切图 | 独立验证不启动 Chrome 的离屏渲染后端 |
| 运行依赖 | Google Chrome；npm 安装方式另需 Node.js | Node worker；macOS 走系统 OpenGL/ImageIO，Windows 走 ANGLE D3D11/WIC |
| 验证范围 | 打包安装已在 macOS、Linux CI 和 Windows x64 验证 | GPU 与 PNG/JPEG 探针已在 Apple M3 和 Windows x64 Radeon 780M 上实测；不等同于完整在线采稿 |
| 获取方式 | Go 安装或 Actions `.tgz` | 仓库仅提供实验源码和[构建说明](experimental/nativegl/README.md)，**未接入公开 CLI，也未打进 npm 包** |

仓库和安装包都不分发墨刀 WASM、ANGLE 运行库、设计文件或登录数据。公开版不提供零浏览器采集、评论发布或远程任务分发。

## 数据与故障排查

- 日常可以直接传 `--url`，不必写配置文件；复杂场景可通过 `--config` 指定 YAML。
- 登录文件、独立浏览器资料和默认输出位于 `~/.modao-d2c-cli/`。`modao-d2c auth path` 只返回登录文件路径。请不要提交登录文件、私有分享链接或采集产物。
- 分享稿打不开时，先用 `auth verify --url` 区分登录问题和目标稿件权限；找不到节点时，先用 `boards` 核对页名、节点 ID 和父层路径。
- 各命令可用 `--help` 查看参数。报告问题时请附操作系统、`modao-d2c version`、命令和脱敏后的错误，不要附 Cookie、token 或私有稿件。

## 验证和许可

开发验证：`go test -race ./...`、`go vet ./...`。源码采用 [MIT 许可](LICENSE)。Go 模块依赖采用各自许可；PNG 解码测试的两个灰阶样本来自 Go 标准库 `image/png`，附有[上游许可](internal/imageops/testdata/LICENSE)。

## npm 发布

GitHub Actions 在 PR 和 `main` 推送时构建、测试并上传 tarball，不会自动发布。要发布到官方 npm registry：

1. 在 GitHub 仓库 **Settings → Environments → npm** 下添加环境保密变量 `NPM_TOKEN`。使用有权发布 `@yuantongkang/modao-d2c` 的 npm 细粒度令牌；首次发布时令牌也必须有权在 `@yuantongkang` 作用域创建包，并符合 npm 的双重验证策略。
2. 从 `main` 手动运行 [**npm package**](https://github.com/yuantongkang/modao-d2c/actions/workflows/npm-publish.yml)，勾选 `publish`。发布任务只发布同次构建通过安装验证的 tarball，令牌只传给发布步骤。
3. 后续发布前先更新 `package.json` 的版本。不要把令牌写进仓库、配置示例或日志。
