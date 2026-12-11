<div align="center">

<img src="winres/icon.png" width="128" alt="SnipGlyph" />

# SnipGlyph

**高性能、单文件 Windows 10/11 GPU 托盘工具集：截图、标注、贴图、长截图、录屏、图片工作台、离线 OCR、AI 流式翻译、剪贴板历史与窗口托盘收纳。**

[![CI](https://img.shields.io/github/actions/workflow/status/Aliothmoon/SnipGlyph/ci.yml?branch=main&style=flat-square&label=CI)](https://github.com/Aliothmoon/SnipGlyph/actions/workflows/ci.yml)
[![Release](https://img.shields.io/github/v/release/Aliothmoon/SnipGlyph?style=flat-square&color=2563eb)](https://github.com/Aliothmoon/SnipGlyph/releases/latest)
[![Platform](https://img.shields.io/badge/platform-Windows%20x64-0078d4?style=flat-square)](https://github.com/Aliothmoon/SnipGlyph/releases/latest)
[![Go](https://img.shields.io/badge/Go-1.27%2B-00add8?style=flat-square)](go.mod)
[![License](https://img.shields.io/badge/license-MIT-16a34a?style=flat-square)](LICENSE)

[English](README.md) · **简体中文**

</div>

---

## 核心亮点

- **单文件、原生 GPU Fluent 界面、零外部运行库** — Go 1.27+ 静态链接 Rust 原生核心（`libsnipglyph_native.a`），自研 **Direct3D 11 / DirectComposition / Direct2D / DirectWrite** Mica/Acrylic 材质 UI 与 **AVX2 / SSSE3 SIMD** 像素处理管线。
- **全能视觉截图与创作套件** — 交互截图（智能窗口吸附、圆角/阴影、丰富矢量与光栅标注）、悬浮贴图（图片 / 动态 GIF / 文本 / HTML / 实时窗口画中画）、纵向/横向长截图（吸顶去重、反向自动裁剪、超长磁盘溢出）、硬件 H.264 MP4 / GIF / WebP 录屏（双轨 WASAPI 混音 + WSOLA 同步），以及集拼图、切图、PDF 与像素坐标于一体的图片工作台。
- **离线 OneOCR + AI 识别与流式翻译** — 独立子进程运行离线 OneOCR（空闲自动卸载释放内存），支持表格、数学公式（LaTeX / Typst / MathML / OMML）与 BBox 坐标检查；翻译同时支持 **OpenAI 兼容大模型（默认预填 DeepSeek，支持 SSE 流式输出及 Ollama / LM Studio 本地模型）**、**百度** 与 **有道**，支持按引擎独立配置代理与临时切换目标语言。
- **支持截图文字搜索的极速剪贴板历史** — SQLite + FTS5 垂直分表存储（默认 20,000 条上限可手动调整）、首屏按需懒加载、后台 OneOCR 自动索引截图文字（直接按报错码搜回历史截图）、按类型/链接/来源应用/跨标签筛选、动态 GIF 播放、Markdown/JSON 导出，并支持密码管理器与应用忽略名单。
- **托盘收纳任意窗口（Traymond 风格）** — 按 `Win+Shift+Z` 将当前活动窗口收纳到系统托盘，单击托盘图标立即还原，支持在主面板中通过 DWM 实时预览后台画面或转为画中画贴图。
- **双语界面与便携模式** — 默认跟随 Windows 系统语言（简体中文 / English）并支持设置页实时切换，完整支持零 `AppData` 便携模式与加固的当前用户命名管道 IPC 脚本调用。

## 功能与默认快捷键

| 功能 | 说明 | 默认快捷键 |
|---|---|---|
| **交互截图** | 智能窗口吸附、圆角阴影、全套标注、长截图与快捷录屏 | `Ctrl+F1` |
| **自定义截图** | 按预设尺寸与动作直接截图 | `Alt+1` |
| **截图并复制** | 截图后直接写入剪贴板 | `Ctrl+Alt+1` |
| **贴图（剪贴板）** | 将剪贴板图片、动态 GIF、文本或 HTML 悬浮贴在桌面 | `F3` |
| **恢复关闭的贴图** | 恢复最近关闭的贴图窗口 | `Ctrl+3` |
| **切换贴图分组** | 在不同贴图分组间快速切换 | `Ctrl+` `` ` `` |
| **剪贴板历史** | 支持截图 OCR 搜索、多维筛选、GIF 播放与导出的分标签面板 | `Alt+V` |
| **收纳当前窗口到托盘** | 最小化当前窗口到系统托盘，并支持面板内实时 DWM 预览 | `Win+Shift+Z` |
| **截图 OCR** | 框选区域或窗口识别文字，弹窗支持编辑、复制与翻译 | `Win+Alt+Shift+C` |
| **静默 OCR** | 识别后直接复制到剪贴板，屏幕下方轻提示反馈 | `Win+Alt+C` |
| **截图翻译** | 截图识别后立即翻译 | `Win+Alt+S` |
| **划词翻译** | 翻译前台应用选中文字（优先 UI Automation，不可读时回退 `Ctrl+C`） | `Win+Alt+X` |
| **输入翻译** | 弹出快捷流式翻译窗，自动预填当前剪贴板文本 | `Win+Alt+I` |

所有全局快捷键、截图/贴图内置快捷键与鼠标手势、界面语言、主题材质（浅色/深色、Mica/Acrylic、强调色）、AI 与翻译引擎、代理模式（跟随系统 / 直连 / 自定义 HTTP 或 SOCKS5）、保存目录与命名模板、录屏帧率/音频/画质、进程忽略名单和开机自启均可在 **托盘菜单 → 设置** 中调整，保存后立即生效。

## 快速开始

1. 从 [GitHub Releases](https://github.com/Aliothmoon/SnipGlyph/releases/latest) 下载最新版本：
   - **标准版**：`snipglyph-v*-windows-amd64.exe`（配置存 `%APPDATA%\SnipGlyph`，数据存 `%LOCALAPPDATA%\SnipGlyph`）
   - **便携版**：`snipglyph-v*-windows-amd64-portable.zip`（解压即用，全部文件保存在同目录 `data\` 下）
2. 双击运行 `snipglyph.exe`。由于可执行文件未签名，首次运行可能触发 Windows SmartScreen 提示，点击 **更多信息 → 仍要运行** 即可。
3. 点击系统托盘图标即可打开统一工作台（**剪贴板**、**文件搜索**、**快捷翻译**、**历史记录**、**图片工作台**（拼图 / 切图 / PDF / 坐标）、**图片压缩**、**公式**、**后台窗口**、**设置**）。

## OneOCR 引擎配置

SnipGlyph 使用微软离线 **OneOCR** 引擎（x64），按以下优先级自动查找：

1. **自定义目录** *(可选)* — 在 `config.json` 中填写 `ocr.dir`（相对路径以程序目录为基准），或设置环境变量 `SNIPGLYPH_ONEOCR_DIR`。
2. **本地已有文件** *(无需安装 Microsoft Store 或截图工具)* — 将 x64 版本的 `oneocr.dll`、`oneocr.onemodel`、`onnxruntime.dll` 放到 `snipglyph.exe` 同目录的 `oneocr\` 子目录（推荐），或直接与 `snipglyph.exe` 放在一起：
   ```text
   SnipGlyph/
   ├── snipglyph.exe
   └── oneocr/
       ├── oneocr.dll
       ├── oneocr.onemodel
       └── onnxruntime.dll
   ```
3. **Windows 11 截图工具** *(自动回退)* — 自动定位系统已安装的微软商店版截图工具内置文件。

> [!NOTE]
> OneOCR 模型加载接口使用 Windows ANSI 代码页读取路径。SnipGlyph 会在需要时自动回退为 8.3 短路径，但仍建议将程序放在纯 ASCII 路径下，以免在禁用短路径的磁盘卷上加载失败。

## 便携模式

任意 `snipglyph.exe` 均可通过以下方式启用便携模式（按优先级排序）：

1. 启动参数指定 `snipglyph.exe --portable`
2. 设置环境变量 `SNIPGLYPH_PORTABLE=1`
3. 在 `snipglyph.exe` 同目录新建名为 `portable`（或 `portable.txt`）的空文件

所有可写文件均保存在 `<exeDir>\data\` 下，与本地 `<exeDir>\oneocr\` 目录清晰隔离：

```text
SnipGlyph/
├── snipglyph.exe
├── portable
├── oneocr/                 # 可选的本地 OneOCR 文件
└── data/
    ├── config.json         # 设置（API 密钥使用 Windows DPAPI 加密）
    ├── clipboard.db        # 剪贴板历史与图片 OCR 索引（SQLite FTS5）
    ├── history.db          # OCR 与翻译历史（SQLite FTS5）
    ├── pins.db             # 贴图持久化与标注数据（SQLite）
    ├── logs/snipglyph.log  # 限额滚动日志
    └── cache/oneocr/       # 暂存缓存（仅从 MSIX 加载时使用）
```

> [!TIP]
> `config.json` 中的 API 密钥采用 Windows DPAPI 加密（绑定当前 Windows 用户与机器）。将便携目录迁移到其他电脑或账户时，其余设置均会自动保留，仅需在设置中重新填写 API 密钥即可。

## 剪贴板历史快捷键

<details>
<summary>查看剪贴板历史面板（<code>Alt+V</code>）内快捷键</summary>

| 按键 | 作用 |
|---|---|
| 直接输入 | 实时搜索当前标签或所有标签（空格分词，同时匹配截图 OCR 文字） |
| `↑` `↓` / `PgUp` `PgDn` / `Ctrl+Home` `End` | 上下选择条目（滚动至底部自动分页续载） |
| `Enter` / 双击 | 粘贴回上一个活动窗口 |
| `Shift+Enter` | 以纯文本粘贴（剥离 HTML / RTF 格式） |
| `Ctrl+C` | 仅复制到剪贴板，不粘贴 |
| `Ctrl+P` | 置顶 / 取消置顶 |
| `F2` | 编辑文本内容（`Ctrl+S` 保存，`Esc` 取消） |
| `Del`（搜索时 `Shift+Del`） | 删除条目 |
| `Ctrl+Tab` / `Ctrl+Shift+Tab` | 切换标签页 |
| 右键菜单 | 图片提取并复制 OCR 文字、贴图、发送到图片工作台、跨标签移动/复制及标签管理 |

</details>

## 从源码构建

需要 Python 3.9+、Go 1.27+、Rust stable（`x86_64-pc-windows-gnu` 目标与 `llvm-tools-preview`）以及 Zig 0.17+（支持 Windows 本机编译与交叉编译）：

```sh
# 构建单文件 PGO Windows GUI 可执行程序（bin/snipglyph.exe）
python build.py

# 强制重编 Rust 静态库并打包发布产物与 SHA256SUMS
python build.py --rebuild-native --version v0.4.0 --package-release v0.4.0

# 运行单元测试与属性测试
go test -count=1 ./internal/...
```

如果修改了 `winres/winres.json` 或 `winres/icon.png`，请先重新生成嵌入资源：

```sh
go generate ./cmd/snipglyph
```

## 免责声明

本仓库及发行版**不包含**也不会再分发任何微软专有文件。OneOCR 归微软所有，程序仅在运行时加载用户本地放置的文件或系统已安装的 Windows 11 截图工具中的组件。本项目与微软无任何隶属或背书关系。

## 许可证

SnipGlyph 基于 [MIT 许可证](LICENSE) 开源。
