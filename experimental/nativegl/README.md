# 实验：原生离屏渲染

这是独立的 Node-API 扩展与 NDJSON worker。macOS 后端用系统 OpenGL 和 ImageIO，Windows 后端用 ANGLE 的 D3D11 GLES 上下文和 Windows Imaging Component。已在 Apple M3 和 Windows x64 Radeon 780M 验证探针运行；该实验尚未接入本仓库的 Go CLI。

Windows 构建入口为 `CMakeLists.txt`，须自行准备同架构的 Node.js 头文件及导入库、同一 ANGLE 构建的头文件、导入库和运行时 DLL。将它们的绝对路径传给 `NODE_INCLUDE_DIR`、`NODE_IMPORT_LIBRARY`、`ANGLE_INCLUDE_DIR`、`ANGLE_EGL_LIBRARY`、`ANGLE_GLES_LIBRARY`、`ANGLE_RUNTIME_DIR`。安装后在扩展所在目录运行 `node render_worker.mjs --probe`，验证离屏像素及 PNG/JPEG 编解码。

本实验不分发 ANGLE DLL、FusionCore JS/WASM、设计文件或登录数据。独立探针不需要这些设计文件或登录数据。外部组件适用各自的许可及使用条件。
