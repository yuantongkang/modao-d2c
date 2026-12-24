# Known Gaps（已知边界与限制）

本文档说明 `modao-d2c` 在离线代码生成、多端目标转换与零浏览器渲染中的已知边界，帮助开发者和 AI 助手在上线前做好核对。

## 布局（Layout）

- **多画板响应式断点**：`Name @ 360` / `Name @ 768` 依赖同级画板命名约定，按父容器宽度切换视图；每个断点变体生成独立子树，跨断点共享的交互状态需由父组件自行管理。
- **网格布局（CSS Grid / 原生 Grid）**：支持从 Figma REST 的 `gridColumnsSizing` / `gridRowsSizing` 推断轨道；在 Flutter / SwiftUI / Compose 中对复杂跨列叠加层和自适应行高仍为近似表达，需结合 `diagnostics` 核对。
- **Auto Layout 换行与描边计入**：`strokesIncludedInLayout` 会触发诊断提示；复杂换行与混合绝对定位重叠时可能回退为相对父层的绝对定位。
- **从右到左（RTL）语言环境**：导出坐标按物理左/上边计算，RTL 镜像和双向文本需在目标平台复核。

## 图形、填充与特效（Shapes, Paint & Effects）

- **多层叠加填充与混合模式**：Web 端支持主填充、渐变与混合模式；Flutter、SwiftUI、Compose 会将多层叠加填充简化为主填充，并在 `diagnostics` 中给出提示。
- **复杂渐变**：Web 端支持线性、径向、角度渐变，菱形渐变使用径向近似；SwiftUI 与 Compose 对菱形渐变或非对称径向手柄存在平台级近似。
- **遮罩（Mask）与布尔运算**：纯 Go PNG 渲染管线完整支持遮罩、多路径与混合模式；离线代码生成中原生移动端（Flutter / SwiftUI / Compose）不保留复杂矢量遮罩，需导出 PNG/SVG 资源替代。
- **内阴影与背景毛玻璃**：Web 端输出标准 `box-shadow: inset ...` 与 `backdrop-filter: blur(...)`；SwiftUI 缺少原生内阴影，原生端背景毛玻璃需结合目标平台 Material / BlurView 调整。
- **矢量图标**：启用 `--embed-vectors` 且规范包含 `fillGeometry` / `strokeGeometry` 或 `svg` 时自动内联 SVG；否则建议通过 `modao-d2c svg` 或 `modao-d2c slice --scale 3` 导出真实素材并配合 `--asset` 替换。

## 排版与语义（Typography & Semantics）

- **字体文件**：导出代码不打包字体文件，依赖目标系统或项目已注册的字体族与回退字体。
- **富文本与段落格式**：支持多段样式（`runs`）、行高、字距、下划线/删除线、大小写转换与多行截断（`maxLines`）；嵌套列表与悬挂缩进在移动端目标中仍需手工微调。
- **无障碍与交互**：设计稿无法可靠表达表单控件语义、键盘焦点顺序、ARIA 标签、路由跳转与业务状态，集成到生产项目前需补充交互逻辑并复用现有组件库。

## 导出与多源采集工作流

- **图片资源**：离线转换未提供 `--asset` 时，图片填充默认使用 `https://placehold.co/WxH` 占位图；墨刀稿件请用 `modao-d2c assets` 或 `modao-d2c slice` 获取无损原图，Figma 链接需设置 `FIGMA_TOKEN`。
- **Tailwind v4 自定义间距**：`--tailwind-spacing` 仅接受静态 `rem` 或 `px` 数值；在代码片段模式下假设目标工程已配置一致的 `@theme { --spacing: ... }`。
- **Starter 工程依赖**：导出的 Web / Flutter / SwiftUI / Compose 工程不包含锁文件与设备签名配置，需本机已安装对应工具链（pnpm / Flutter SDK / Xcode / Android SDK）。
- **HTTP 离线转换服务（`modao-d2c serve`）**：默认仅监听本机回环地址，单次请求体上限 2 MiB，最多处理 4,000 个图层、100 层嵌套。
- **墨刀原型与 Pixso 网页链接**：墨刀原型仅导出静态画布预览（动态交互组件与部分矢量字体可能与编辑器有差异）；Pixso 官方远程 MCP 的 `get_screenshot` 最长边上限 2048 px，原始倍率切图请优先使用 `.pix` 归档。
