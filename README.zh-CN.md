<div align="center">

<img src="winres/icon.png" width="112" alt="SnipGlyph" />

# SnipGlyph

**零 Electron、单文件原生 Windows 10/11 桌面效率套件：截图、贴图、全盘高速搜索、表格与公式识别、流式翻译、跟鼠录屏、剪贴板 OCR 历史与窗口托盘收纳，全装进一个可执行文件。**

[![CI](https://img.shields.io/github/actions/workflow/status/Aliothmoon/SnipGlyph/ci.yml?branch=main&style=flat-square&label=CI)](https://github.com/Aliothmoon/SnipGlyph/actions/workflows/ci.yml)
[![Release](https://img.shields.io/github/v/release/Aliothmoon/SnipGlyph?style=flat-square&color=2563eb)](https://github.com/Aliothmoon/SnipGlyph/releases/latest)
[![Platform](https://img.shields.io/badge/platform-Windows%20x64-0078d4?style=flat-square)](https://github.com/Aliothmoon/SnipGlyph/releases/latest)
[![Go](https://img.shields.io/badge/Go-1.27%2B-00add8?style=flat-square)](go.mod)
[![License](https://img.shields.io/badge/license-MIT-16a34a?style=flat-square)](LICENSE)

[English](README.md) · **简体中文**

<br />

<img src="docs/images/workspace.png" width="880" alt="SnipGlyph 统一工作台实机截图" />

</div>

---

## 实机界面预览

<table>
  <tr>
    <td width="50%" align="center">
      <img src="docs/images/launcher.png" alt="快捷启动与搜索" />
      <br />
      <sub><b>快捷启动器（<code>Alt+Space</code>）</b> — 搜应用、搜文件、搜剪贴板与切换窗口</sub>
    </td>
    <td width="50%" align="center">
      <img src="docs/images/filesearch.png" alt="全盘高速搜索" />
      <br />
      <sub><b>全盘高速搜索</b> — 毫秒级本地文件索引，回车直接预览内容</sub>
    </td>
  </tr>
  <tr>
    <td width="50%" align="center">
      <img src="docs/images/table-editor.png" alt="表格识别与编辑" />
      <br />
      <sub><b>表格识别与编辑</b> — 截下来的表格直接改单元格，支持 Excel 打开或导出 XLSX / CSV</sub>
    </td>
    <td width="50%" align="center">
      <img src="docs/images/formula-editor.png" alt="公式识别与编辑" />
      <br />
      <sub><b>公式识别与编辑</b> — 自动转 LaTeX / Word OMML / Typst / MathML，粘贴进 Word 直接可编辑</sub>
    </td>
  </tr>
  <tr>
    <td width="50%" align="center">
      <img src="docs/images/translate-popup.png" alt="截图与划词翻译" />
      <br />
      <sub><b>截图与划词翻译</b> — 内置免费翻译开箱即用，也支持流式 AI 翻译</sub>
    </td>
    <td width="50%" align="center">
      <img src="docs/images/clipboard-ocr.png" alt="剪贴板 OCR 搜索" />
      <br />
      <sub><b>剪贴板历史与离线 OCR（<code>Alt+V</code>）</b> — 截图文字后台自动索引，随时搜回历史截图</sub>
    </td>
  </tr>
</table>

---

## 一个单文件，替代多个常驻工具

不用再在系统托盘里同时挂七八个后台软件，SnipGlyph 把常用桌面工具整合进单个原生可执行文件：

- **单文件、零 Electron、零外部运行库** — Go 1.27+ 静态链接 Rust 原生核心（`libsnipglyph_native.a`），自研 **Direct3D 11 / DirectComposition / Direct2D / DirectWrite** Mica/Acrylic Fluent 界面与 **AVX2 / SSSE3 SIMD** 像素管线。
- **快捷启动与全盘高速搜索（`Alt+Space`）** — 内置本地 NTFS MFT/USN 索引，支持分类筛选与文本/表格/图片实时预览。
- **截图、贴图、长截图与 60fps 跟鼠录屏（`Ctrl+F1` / `F3`）** — 智能窗口吸附、矢量与光栅标注、敏感信息智能打码、桌面悬浮贴图（图片 / GIF / 文本 / HTML / DWM 实时画中画 / 图内 OCR 划选）、纵/横向长截图（吸顶去重、反向裁剪）、60fps 跟鼠 MP4/GIF/WebP 录屏（键鼠提示 + 双轨 WASAPI 录音），以及图片工作台（拼图、切图、转 PDF、批量压缩、像素坐标）。
- **离线 OneOCR、表格编辑、公式直出 Word 与流式翻译** — 独立子进程运行离线 OneOCR（空闲自动卸载释放内存）；截图表格在线改单元格并导出 `XLSX / CSV`；复杂公式支持 **LaTeX / Word OMML / Typst / MathML / DOCX / SVG**；翻译内置免费引擎，同时支持 **OpenAI 兼容接口（默认预填 DeepSeek，支持 SSE 流式与 Ollama / LM Studio 本地模型）**、**百度** 与 **有道**，支持按引擎独立配置代理。
- **支持截图搜字的剪贴板历史（`Alt+V`）与窗口托盘收纳（`Win+Shift+Z`）** — SQLite + FTS5 垂直分表存储（默认 20,000 条上限可调），截图后台自动 OCR 索引；任意窗口一键收进系统托盘并在面板中通过 DWM 实时预览。
- **零端口本地 MCP 与内置检查更新** — 通过 `snipglyph.exe --mcp-server` 以 stdio + 当前用户隔离命名管道为 Claude / Codex 提供截图、OCR、剪贴板与文件搜索工具，**不占用任何 TCP 端口**；内置 GitHub Releases 检查更新、中英文实时切换与零 `AppData` 便携模式。

---

## 功能与默认快捷键

| 功能 | 说明 | 默认快捷键 |
|---|---|---|
| **快捷启动与文件搜索** | 全盘高速搜索文件、应用、剪贴板与窗口，支持实时预览 | `Alt+Space` |
| **交互截图** | 智能窗口吸附、标注、智能打码、表格/公式识别、长截图与录屏 | `Ctrl+F1` |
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

所有全局快捷键、截图/贴图内置快捷键与鼠标手势、界面语言、主题材质（浅色/深色、Mica/Acrylic、强调色）、AI 与翻译引擎、代理模式（跟随系统 / 直连 / 自定义 HTTP 或 SOCKS5）、保存目录与命名模板、录屏参数、进程忽略名单和开机自启均可在 **托盘菜单 → 设置** 中调整，保存后立即生效。

---

## 快速开始

1. 从 [GitHub Releases](https://github.com/Aliothmoon/SnipGlyph/releases/latest) 下载最新版本：
   - **标准版**：`snipglyph-v*-windows-amd64.exe`（配置存 `%APPDATA%\SnipGlyph`，数据存 `%LOCALAPPDATA%\SnipGlyph`）
   - **便携版**：`snipglyph-v*-windows-amd64-portable.zip`（解压即用，全部文件保存在同目录 `data\` 下）
2. 双击运行 `snipglyph.exe`。由于可执行文件未签名，首次运行可能触发 Windows SmartScreen 提示，点击 **更多信息 → 仍要运行** 即可。
3. 点击系统托盘图标即可打开统一工作台（**剪贴板**、**文件搜索**、**快捷翻译**、**历史记录**、**图片工作台**、**图片压缩**、**公式**、**后台窗口**、**设置**）。

---

## 零端口本地 MCP 服务

SnipGlyph 内置 stdio MCP 服务（`snipglyph.exe --mcp-server`），通过当前用户隔离的本地命名管道将调用转发给运行中的桌面实例，全程**不监听任何 TCP 端口**。

<details>
<summary>查看 MCP 客户端配置与内置工具列表</summary>

在 Claude Desktop、Codex、Cursor 等客户端的 MCP 配置中加入：

```json
{
  "mcpServers": {
    "snipglyph": {
      "command": "C:\\Path\\To\\snipglyph.exe",
      "args": ["--mcp-server"]
    }
  }
}
```

**内置工具：**

| 工具名 | 说明 |
|---|---|
| `capture_region` | 截取指定屏幕区域（或全屏）为 PNG，可选返回 base64 |
| `capture_window` | 截取当前鼠标所在显示器画面 |
| `ocr_image` | 对本地图片或屏幕区域执行离线 OneOCR 识别 |
| `clipboard_search` | 搜索 SQLite FTS5 剪贴板历史（含截图 OCR 文字与备注） |
| `pin_content` | 将文本/Markdown、LaTeX 公式或本地图片悬浮贴图到桌面 |
| `search_files` | 查询本地高速文件索引（NTFS MFT/USN 或目录回退） |

</details>

---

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

---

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

---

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

---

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

---

## 免责声明

本仓库及发行版**不包含**也不会再分发任何微软专有文件。OneOCR 归微软所有，程序仅在运行时加载用户本地放置的文件或系统已安装的 Windows 11 截图工具中的组件。本项目与微软无任何隶属或背书关系。

## 许可证

SnipGlyph 基于 [MIT 许可证](LICENSE) 开源。
