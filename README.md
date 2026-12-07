# modao-d2c

本地 Go 命令行工具，用于从你有权访问的墨刀分享稿枚举画板、采集研发模式的 JSX/CSS 和截图、预览历史版本，以及使用设计稿已有的切图预设导出素材。

## 安装

需要 Google Chrome。从源码安装需要 Go 1.26 或更新版本。

```sh
go install github.com/yuantongkang/modao-d2c/cmd/modao-d2c@v0.1.0
```

npm 包首次发布后，也可以在 Node.js 22 或更新版本上安装，无需安装 Go。包内附带 macOS、Linux（x64 和 arm64）及 Windows x64 的 CLI 二进制。

```sh
npm install -g @yuantongkang/modao-d2c
modao-d2c version
```

`experimental/nativegl/` 是离屏渲染后端实验源码，与当前 CLI 的浏览器采集流程分开。npm 包不包含该实验后端、ANGLE DLL 或第三方 WASM。

## 采集

以下命令使用占位链接和节点 ID。请替换成你的分享稿和 `boards` 返回的节点。

```sh
share_url='https://modao.cc/design/share/REPLACE_WITH_SHARE_ID'
modao-d2c auth login --url "$share_url"
modao-d2c boards --url "$share_url"
modao-d2c capture --url "$share_url" --board-id 1:2 --out ./capture
```

按需传入 `--page` 和有序的 `--expand-path`。`capture --dry-run` 验证参数而无需启动浏览器。截图尺寸使用 1× 逻辑宽高，无法推导时请用 `--size WIDTHxHEIGHT` 明确指定。只需要 JSX/CSS 时可以用 `--skip-screens`。

```sh
modao-d2c history --url "$share_url" --board-id 1:2 --out ./out/history
modao-d2c slice --url "$share_url" --board-id 1:2 --layer-id 1:3 \
  --layer-size 24x24 --format png --scale 3 --out ./out/icon.png
```

登录使用独立 Chrome 配置。登录文件和默认产物存放在 `~/.modao-d2c-cli/`。请用有查看与导出权限的账户操作，并私下保管登录文件和采集产物。历史预览可附加 `--version`，历史代码导出依赖页面提供与所选版本对应的绑定响应。

## 验证和许可

运行 `go test -race ./...` 和 `go vet ./...`。浏览器测试使用本机 Chrome 和测试页面。源码采用 [MIT 许可](LICENSE)。Go 模块依赖使用各自的许可证。PNG 解码测试的两个灰阶样本来自 Go 标准库 `image/png`，附带其[上游许可](internal/imageops/testdata/LICENSE)。

## npm 发布

GitHub Actions 在 PR 和 `main` 推送时构建、测试并上传 tarball，不会自动发布。在 npm 上取得 `@yuantongkang/modao-d2c` 的发布权限后，为它配置 [Trusted Publishing](https://docs.npmjs.com/trusted-publishers/)：组织或用户 `yuantongkang`，仓库 `modao-d2c`，工作流 `npm-publish.yml`，环境 `npm`。如果 npm 要求先创建包，由维护者将构建产物首发一次，再启用 OIDC。此后先更新版本，再从 `main` 手动运行 **npm package**，勾选 `publish`。发布任务不读取长期 npm token。
