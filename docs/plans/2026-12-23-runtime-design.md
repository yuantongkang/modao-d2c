# ADR：命令分发、运行环境与采稿核心的模块边界

状态：本地实现，待评审。

## 问题

CLI 与 Go 加载器各自选择配置文件，缓存、守护进程、渲染器和浏览器各自推导用户目录。只覆盖 `paths.home` 时，预先生成的子路径仍指向原环境。服务缺少用户目录时，私有文件还可能写入工作目录。

## 决策

```text
CLI / MCP / remote → cli.App.Invoke → 命令处理函数 → modao 业务编排
                        │                           ├─ design：节点、绘制属性、消息
                  每次调用独立的输入输出             ├─ kiwiwire：二进制读写、帧解压
                                                    ├─ daemonrpc：HTTP 路由常量、JSON 传输
配置发现 / CDP 临时 profile ──────────────────────────┴─ runtimepaths：运行目录
```

1. 20 个命令共享一份注册表。初始化后只读，处理函数显式接收调用方的上下文与流；`version` 保留快速入口。服务端仍先校验远程操作白名单，`inspect` 的专用路径不变。
2. 设计模型不依赖浏览器、协议和渲染器。`modao` 保留类型别名。Kiwi 解析器通过 `Position`、`Remaining` 和带边界检查的 `SetPosition` 读取索引，避免直接改写游标。
3. 守护进程的 JSON 编解码、路由常量由客户端和服务端共用。鉴权、活动计数和资源关闭归服务端，具体操作分别放在 `daemon_{boards,capture,inspect,slice}.go`。浏览器采集、切图和原生渲染按处理阶段分文件；它们仍属于同一 Go 包，便于保留现有的内部状态和调用关系。
4. CLI 通过 `DefaultConfigPath` 发现默认文件，直接调用 `LoadConfig` 仍不自动读取用户配置。`MODAO_D2C_HOME` 仅改变默认目录，YAML 逐字段覆盖。不同进程可使用不同根目录；同一进程内不通过切换环境变量实现多租户。

## 影响与验证

保留默认安装目录、显式挂载和 CLI 参数。无用户主目录的服务应显式指定绝对路径，避免工作目录随启动方式变化，见 [使用参考](../../GUIDE.md#多环境配置)。不自动复制登录文件，不更改远端服务或监听地址。

`TestAuthPathEnvironmentIsolation`、`TestRuntimeConfig`、`TestHeadlessRuntimeDirectory` 覆盖配置兼容性。`TestWorkerStreamsAreIndependent` 检查并发输出，`TestV1Transport` 固定六条路由，`TestIndexedRead` 覆盖越界定位。`BenchmarkAppWorker` 仅测执行环境创建，不代表采稿耗时。跨平台构建只确认编译兼容性，目标系统的权限、GPU 和浏览器行为需要实机验证。
