# 墨刀 HTTPS 采稿服务

`server` 在 Windows x64 等主机上常驻，使用该主机的墨刀登录态、文档缓存与渲染环境。Mac 上的 `remote` 仅需配对文件。下文以 Windows x64 和 Apple Silicon Mac 为例。两端的 `version` 应显示同一版号。使用源码构建时，在对应平台执行 `go build -o modao-d2c ./cmd/modao-d2c`，Windows 输出名加 `.exe`。

## 连接架构

```mermaid
flowchart LR
    subgraph MAC["Mac 客户端（remote）"]
        C1["modao-d2c remote<br/>校验 ZIP 并发布到本地"]
    end
    subgraph WIN["Windows 主机（server）"]
        S1["modao-d2c server<br/>登录态 / 文档缓存 / 纯 Go 渲染"]
        S2["墨刀文档 / 图片 / 字体服务"]
    end
    C1 -->|HTTPS + Bearer| S1
    S1 -->|按需拉取| S2
```

## 在 Windows 上启动

将 `modao-d2c.exe` 放到当前 Windows 用户的独立目录。使用该用户的 PowerShell，在程序所在目录执行以下命令。将示例 IP 替换为 Mac 可达的 Windows 网卡地址，分享链接替换为实际地址。登录时在独立 Chrome 中完成扫码或帐号登录，按终端提示确认。

```powershell
$share = 'https://modao.cc/design/share/REPLACE_WITH_SHARE_ID'
./modao-d2c.exe auth ensure --url $share
./modao-d2c.exe auth verify --fast --url $share
./modao-d2c.exe server --bind 192.168.1.20:8787 --url $share
```

`server` 在前台运行，按 `Ctrl+C` 停止。默认只监听 `127.0.0.1:8787`。跨机访问需要两台机器之间已能访问选定 IP 和 TCP 端口。多个文档可重复传 `--url`。服务按分享 ID 和站点匹配，使用 `--board-id` 和 `--layer-id` 指定节点。要登录后常驻，可在 Windows 任务计划程序中用同一个 Windows 用户设置“登录时”启动，操作使用程序绝对路径和相同的 `server --bind … --url …` 参数，选择“仅当用户登录时运行”，保留 Chrome 和 GPU 所需的交互会话。

首次启动会在 `%USERPROFILE%\.modao-d2c-cli\server` 生成两个文件。通过受信任的文件传输渠道只将 `client.json` 交给 Mac，保管好其中的访问令牌。`server.json` 包含服务端私钥，保留在 Windows 用户私有目录。墨刀会话和浏览器配置也留在服务端。证书绑定具体 IP，换地址或轮换凭证时先停止旧服务，指定新的空 `--state-dir` 启动，再重新配对。

Windows 使用 Chrome 完成首次登录。服务端默认通过 Go 进行查询、规范提取、切图和画板渲染，首次采稿时会按需加载授权范围内的图片和字体。独立程序只需 `modao-d2c.exe` 即可启动服务。

## 从 Mac 调用

把配对文件放在自己的私有目录中。以下 fish 示例在客户端程序所在目录执行，环境变量仅对当前终端会话及其子进程生效。

```fish
chmod 600 ~/private/client.json
set -gx MODAO_SERVER_PROFILE ~/private/client.json
set -gx MODAO_SERVER_URL https://192.168.1.20:8787
./modao-d2c remote health
./modao-d2c remote check
./modao-d2c remote boards --all-pages
```

`health` 中的 `sessionReady` 表示本地会话文件可读，`nativeAvailable` 表示已找到原生渲染组件。`check` 会实时访问墨刀验证分享权限。服务登记多份稿件时，每条业务命令都需附上 `--url`。从 `boards` 结果选取真实节点 ID，替换示例中的 `1:2` 和 `1:3`。

```fish
./modao-d2c remote boards --find '1:2,1:3'
./modao-d2c remote inspect --board-id 1:2 --out spec.zip
./modao-d2c remote capture --board-id 1:2 --out capture.zip
./modao-d2c remote capture --manifest ./boards.yaml --skip-screens --out code.zip
./modao-d2c remote slice --board-id 1:2 --layer-id 1:3 --scale 2 --out slice.zip
./modao-d2c remote slice --go-only --board-id 1:2 --layer-id 1:3 --scale 3 --out vector.zip
./modao-d2c remote assets --board-id 1:2 --svg --out assets.zip
./modao-d2c remote svg --board-id 1:2 --out vectors.zip
./modao-d2c remote history --out history.zip
./modao-d2c remote diff --board-id 1:2 --from prev --to latest --out diff.zip
```

也可以逐次使用 `--profile` 和 `--server`。`--manifest` 由客户端读取，传递分享稿、页面、展开路径、画板列表及 `skipScreens`。每批最多 32 个画板。请为每次导出选择一个新的本地 ZIP 文件名。客户端校验归档长度、SHA-256 和各文件 CRC 后才将 ZIP 发布到指定路径；使用支持硬链接的文件系统，例如 NTFS 或 APFS。压缩包以 `result.json` 为入口，清单路径相对于解压根目录。任务结束后，服务端释放本次临时文件，保留文档和渲染缓存。

## HTTP 接口

`GET /v1/health` 返回的 `goRenderer` 标识纯 Go PNG 渲染器版本。`remote slice` 和 `remote capture` 默认使用纯 Go，带截图的任务也可显式传 `--go-only`，对应请求字段 `"goOnly":true`。遇到不支持的图层返回 HTTP 422。PNG 引擎标识见 `result.json` 中的 `sourcePath` 或采稿包 `pair.json` 中的 `screenshot.renderer`。

客户端信任 `client.json` 内的证书，并在 HTTPS 请求中使用 `Authorization: Bearer <token>`。`GET /v1/health` 与所有业务接口均需鉴权。业务请求为 `POST /v1/<操作名>`，请求体为 JSON 对象，字段使用 `url`、`boardId`、`allPages`、`layerId`、`skipScreens` 等驼峰名称。例如 `POST /v1/inspect` 可发送 `{"boardId":"1:2","code":true,"lang":"react"}`。服务端只接受已登记的分享稿，输出路径由服务端生成。

`health`、`check`、`boards` 返回 JSON。`inspect`、`capture`、`slice`、`assets`、`svg`、`history`、`diff` 返回 ZIP 和 `X-Content-SHA256`。单次请求上限 1 MiB，ZIP 上限 512 MiB，展开总量上限 1 GiB，单任务时限 10 分钟。服务串行处理采稿任务，忙时返回 HTTP 429；健康检查始终可用。HTTP 401 时按响应提示检查配对或在服务端重新登录，403 时核对服务端登记的分享稿。
