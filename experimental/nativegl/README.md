# 原生离屏渲染后端（Native GL）

这是零浏览器离屏渲染所需的 Node-API 原生扩展（`modao_gl.c` / `image_wic.h`）与 NDJSON 渲染 worker（`render_worker.mjs`），已正式接入本仓库的 `modao-d2c` Go CLI（`0.2.0+`）：

- **macOS（arm64 / x64）**：使用系统 OpenGL（Metal-GL 4×MSAA）、ImageIO（零重采样 premultiplied RGBA8）和系统 zlib（原生 C PNG 编码器）。npm 安装包已通过 GitHub Actions `macos-14` 预编译并内置双架构 `dist/darwin-{arm64,x64}/native-gl/`。
- **Windows（x64）**：使用 ANGLE D3D11 GLES 上下文与 Windows Imaging Component（WIC PNG/JPEG 编解码）。通过 `CMakeLists.txt` 自行构建时，需提供同架构的 `NODE_INCLUDE_DIR`、`NODE_IMPORT_LIBRARY`、`ANGLE_INCLUDE_DIR`、`ANGLE_EGL_LIBRARY`、`ANGLE_GLES_LIBRARY`、`ANGLE_RUNTIME_DIR`，将产出的 `modao_gl.node`、`render_worker.mjs` 与 ANGLE 运行库置于可执行文件同级的 `native-gl/` 目录即可被 CLI 自动识别。
- **协议兼容**：完整支持 `FusionCore v3.0.10+`（NovaText `defaultFont`/`uiFont` 双独立句柄握手与 `enumWebFonts` 真实云字体按需加载）及旧版引擎。

在扩展所在目录运行以下命令可独立验证 GPU 离屏像素与 PNG/JPEG 编解码：

```sh
node render_worker.mjs --probe
```

本目录与 npm 包均不分发 ANGLE DLL、FusionCore JS/WASM、字体文件、设计文件或登录数据。外部组件适用各自的许可及使用条件。
