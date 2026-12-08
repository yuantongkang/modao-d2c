# modao-d2c

**零浏览器采稿候选版：不启动 Chrome，也能把墨刀画板采成 JSX/CSS、PNG 和采集记录。**

在同一台 Apple M3 上，串行采集同一张 `1886×543` 的真实画板，候选版的**进程树峰值内存从 2,930 MiB 降到 817 MiB（约 −72%）**，采集耗时从 **19.2 秒降到 3.9 秒**。两版都成功生成代码和截图；候选版采样期间没有 Chrome 子进程。

| 采集方式 | 进程树峰值 RSS | 采集耗时 |
| --- | ---: | ---: |
| 零浏览器候选版（Go + Node 原生渲染 worker） | **817 MiB** | **3.9 秒** |
| npm 公开版 `0.1.0`（Go + 独立 Chrome） | 2,930 MiB | 19.2 秒 |

这是单画板、各一次成功运行的对照：约每 200 ms 采样并加总进程树 RSS，可能重复计算共享页，不代表整机内存增量或批量采集的结果。Windows x64 已验证离线渲染真实画板的 1×/2×/3× PNG 和 SVG，完整在线采稿尚未验收。零浏览器指**采集与渲染阶段**不启动 Chrome，不等于免登录、免授权或零依赖。

**怎么试用：** [查看原生渲染实验源码和构建说明](https://github.com/yuantongkang/modao-d2c/tree/main/experimental/nativegl)。完整零浏览器候选版尚未接入公开 CLI；**npm 稳定版仍需 Chrome**。[安装 npm 稳定版](#安装) · [两版功能对比](#公开-cli-vs-原生渲染实验)

## 为什么做这个工具

设计交接不该只有一个链接和几张散落的截图。前端要知道该做哪张画板，走查要知道拿哪张图做对照，交给 AI 时还要把对应的代码和素材一起给齐。少一环，就容易拿错同名画板、混用新旧稿，或者在设计改版后把整套素材手工导一遍。

`modao-d2c` 把这段工作连起来：**分享链接＋画板 ID → 同一目标的 JSX/CSS、PNG 截图和采集记录**。需要图标时可以单独导 PNG/SVG；需要回看旧稿时可以留历史预览。同一轮涉及多张画板，就把目标写成清单，下次按清单重采，不用重新找一遍。

[安装与试用](#安装) · [采一次真实画板](#快速开始) · [公开版与原生实验的区别](#公开-cli-vs-原生渲染实验)

## 它替你做哪段工作

| 如果你正在…… | 你可以拿它做什么 |
| --- | --- |
| **做设计交接** | 把约定好的画板按 ID 采成一批，交给开发时一起附上截图、研发模式代码和结果清单，不再逐张发图、逐个解释哪张是目标。 |
| **做前端还原，或请 AI 写页面** | 把实际画板的 PNG、JSX/CSS 和需要的切图交给实现方。截图用来对照视觉，代码用来读布局和样式；不必只靠截图猜，也不用把生成代码原样搬进项目。 |
| **做设计走查或改版复验** | 把本轮要看的画板固定在 YAML 清单里。下一轮按同一清单采集，查看 `pack.json` 确认哪些目标成功；需要回看旧稿时，单独留下对应版本预览。 |

**例如：** 设计师改了登录页和详情页。与其再发两张截图、让开发从长分享稿里重找画板，不如按两张画板的 ID 采一包。开发看 `design/` 对照页面、看 `d2c/` 读样式，走查的人用 `pack.json` 确认交付范围。下一轮改稿时重跑同一份清单即可。

工具解决的是**定位、采集和交接**，不替代设计评审、自动检查实现是否还原，也不生成可直接上线的应用。公开版在本机通过独立的 Chrome 配置运行，只能采集你有权访问的稿件。

## 和手工采稿相比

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
| npm registry | Node.js 22+、Google Chrome；无需装 Go | [查看已发布版本](https://www.npmjs.com/package/@yuantongkang/modao-d2c) |
| Go 安装 | Go 1.26+、Google Chrome | 可直接安装 `v0.1.0` |
| GitHub Actions 安装包 | 同 npm 安装 | 可从成功的 [Actions 构建](https://github.com/yuantongkang/modao-d2c/actions/workflows/npm-publish.yml) 下载 `modao-d2c-npm`，解压后安装 `.tgz` |

用 npm 安装后，可以直接运行 `modao-d2c`：

```sh
npm install -g @yuantongkang/modao-d2c --registry=https://registry.npmjs.org/
modao-d2c version
```

也可以用 Go 安装：

```sh
go install github.com/yuantongkang/modao-d2c/cmd/modao-d2c@v0.1.0
modao-d2c version
```

Actions 安装包包含 macOS、Linux（x64 和 arm64）及 Windows x64 的 CLI 二进制。下载解压后，在安装包所在目录运行（文件名以实际下载版本为准）：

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
| 验证范围 | 打包安装已在 macOS、Linux CI 和 Windows x64 验证 | 完整候选版在 Apple M3 上跑通单板采集，Windows x64 Radeon 780M 上跑通离线真稿切图；仓库中的独立后端可运行探针 |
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

1. 在 npm 包设置中配置 [Trusted Publishing](https://docs.npmjs.com/trusted-publishers/)：GitHub 用户 `yuantongkang`，仓库 `modao-d2c`，工作流文件 `npm-publish.yml`，环境 `npm`，允许 `npm publish`。发布任务通过 OIDC 鉴权，不需要 `NPM_TOKEN`。
2. 从 `main` 手动运行 [**npm package**](https://github.com/yuantongkang/modao-d2c/actions/workflows/npm-publish.yml)，勾选 `publish`。发布任务只发布同次构建通过安装验证的 tarball。
3. 后续发布前先更新 `package.json` 的版本。推送代码不会自动发布。
