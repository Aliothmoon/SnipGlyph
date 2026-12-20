<div align="center">

<img src="winres/icon.png" width="96" alt="SnipGlyph" />

# SnipGlyph

**零 Electron、单文件原生 Windows 10/11 桌面效率套件。**

支持截图贴图 · 全盘高速搜索 · 表格与公式识别 · AI 翻译 · 剪贴板 OCR · 录屏与托盘收纳

[![CI](https://img.shields.io/github/actions/workflow/status/Aliothmoon/SnipGlyph/ci.yml?branch=main&style=flat-square&label=CI)](https://github.com/Aliothmoon/SnipGlyph/actions/workflows/ci.yml)
[![Release](https://img.shields.io/github/v/release/Aliothmoon/SnipGlyph?style=flat-square&color=2563eb)](https://github.com/Aliothmoon/SnipGlyph/releases/latest)
[![Platform](https://img.shields.io/badge/platform-Windows%20x64-0078d4?style=flat-square)](https://github.com/Aliothmoon/SnipGlyph/releases/latest)
[![License](https://img.shields.io/badge/license-MIT-16a34a?style=flat-square)](LICENSE)

**简体中文** · [English](README.en.md)

<br />

<img src="docs/images/workspace.png" width="840" alt="SnipGlyph 统一工作台" />

</div>

---

## 实机界面

<table>
  <tr>
    <td width="50%" align="center">
      <img src="docs/images/launcher.png" alt="快捷启动器" />
      <br /><sub><b>快捷启动器</b>（<code>Alt+Space</code>）</sub>
    </td>
    <td width="50%" align="center">
      <img src="docs/images/filesearch.png" alt="全盘高速搜索" />
      <br /><sub><b>全盘高速搜索</b>与实时预览</sub>
    </td>
  </tr>
  <tr>
    <td width="50%" align="center">
      <img src="docs/images/table-editor.png" alt="表格识别与编辑" />
      <br /><sub><b>表格识别与编辑</b>（直接改格 / 导出 XLSX）</sub>
    </td>
    <td width="50%" align="center">
      <img src="docs/images/formula-editor.png" alt="公式识别与编辑" />
      <br /><sub><b>公式识别</b>（LaTeX / Word OMML / Typst）</sub>
    </td>
  </tr>
  <tr>
    <td width="50%" align="center">
      <img src="docs/images/translate-popup.png" alt="截图翻译" />
      <br /><sub><b>截图与划词翻译</b>（内置免费 + 流式 AI 翻译）</sub>
    </td>
    <td width="50%" align="center">
      <img src="docs/images/clipboard-ocr.png" alt="剪贴板 OCR 搜索" />
      <br /><sub><b>剪贴板历史与离线 OCR</b>（<code>Alt+V</code>）</sub>
    </td>
  </tr>
</table>

## 核心功能

- **原生单文件** — Go + Rust 静态链接，自研 Direct3D 11 / Direct2D Fluent 界面，零 Electron、零外部运行库。
- **快捷启动与全盘高速搜索（`Alt+Space`）** — 内置 NTFS 索引，毫秒级搜文件并支持内容实时预览。
- **截图、贴图、长截图与 60fps 录屏（`Ctrl+F1` / `F3`）** — 窗口吸附、标注与智能打码、桌面悬浮贴图（支持图内 OCR 划词）、纵/横向长截图、60fps 跟鼠 MP4/GIF 录屏，以及图片工作台（拼图、切图、转 PDF、批量压缩）。
- **离线 OCR、表格编辑、公式与翻译** — 离线 OneOCR，没有时自动改用内置 PP-OCRv6 引擎；截图表格直接改单元格并导出 `XLSX / CSV`；复杂公式转 **LaTeX / Word OMML / Typst / MathML**；内置免费翻译与 OpenAI 兼容流式 AI 翻译（默认预填 DeepSeek，支持 Ollama / LM Studio、百度、有道）。
- **剪贴板历史（`Alt+V`）与托盘收纳（`Win+Shift+Z`）** — 20,000 条 SQLite FTS5 历史，后台自动为截图建 OCR 索引；任意窗口一键收纳到系统托盘并支持 DWM 实时预览。
- **零端口本地 MCP 与便携模式** — 内置 stdio MCP（`snipglyph.exe --mcp-server`，不占 TCP 端口）、内置检查更新、中英文切换与 `--portable` 便携模式。

## 快速开始

1. 从 [GitHub Releases](https://github.com/Aliothmoon/SnipGlyph/releases/latest) 下载 `snipglyph-v*-windows-amd64.exe`（或便携包 `-portable.zip`）。
2. 双击运行 `snipglyph.exe`（首次若触发 Windows SmartScreen 提示，点 **更多信息 → 仍要运行** 即可）。
3. 点击系统托盘图标，或直接按 `Alt+Space` / `Ctrl+F1` / `Alt+V` 使用。

## 快捷键与进阶配置

<details>
<summary><b>默认快捷键</b>（均可在「托盘 → 设置」自定义）</summary>

| 功能 | 默认快捷键 |
|---|---|
| 快捷启动与文件搜索 | `Alt+Space` |
| 交互截图 / 自定义截图 / 截图并复制 | `Ctrl+F1` / `Alt+1` / `Ctrl+Alt+1` |
| 贴图 / 恢复关闭的贴图 / 切换分组 | `F3` / `Ctrl+3` / `Ctrl+` `` ` `` |
| 剪贴板历史（支持截图 OCR 搜索） | `Alt+V` |
| 收纳当前窗口到托盘 | `Win+Shift+Z` |
| 截图 OCR / 静默 OCR | `Win+Alt+Shift+C` / `Win+Alt+C` |
| 截图翻译 / 划词翻译 / 输入翻译 | `Win+Alt+S` / `Win+Alt+X` / `Win+Alt+I` |

剪贴板面板（`Alt+V`）内：直接打字搜索（含截图文字），`Enter` 粘贴、`Shift+Enter` 纯文本粘贴、`Ctrl+C` 复制、`Ctrl+P` 置顶、`F2` 编辑、`Del` 删除、`Ctrl+Tab` 切标签。

</details>

<details>
<summary><b>零端口本地 MCP 服务</b>（Claude / Codex / Cursor）</summary>

通过 stdio + 当前用户隔离命名管道通信，不监听任何 TCP 端口：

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

内置工具：`capture_region`、`capture_window`、`ocr_image`、`clipboard_search`、`pin_content`、`search_files`。

</details>

<details>
<summary><b>OneOCR 与便携模式</b></summary>

- **OneOCR 查找顺序**：`ocr.dir` / `SNIPGLYPH_ONEOCR_DIR` → 程序同目录 `oneocr\`（放置 `oneocr.dll`、`oneocr.onemodel`、`onnxruntime.dll`）→ 系统已安装的 Windows 11 截图工具。建议放在纯 ASCII 路径下。
- **内置引擎**：都找不到时改用编进 exe 的 PaddleOCR PP-OCRv6（中、日、英，含繁体与竖排），无需任何文件；比 OneOCR 慢一些，不支持韩文等。配置 `ocr.engine` 可固定为 `oneocr` 或 `builtin`，默认 `auto`。
- **便携模式**：传参 `--portable`、设置 `SNIPGLYPH_PORTABLE=1`，或在 `snipglyph.exe` 同目录放一个名为 `portable` 的空文件，所有数据保存在 `data\`（API 密钥采用 Windows DPAPI 绑定用户/机器加密）。

</details>

<details>
<summary><b>从源码构建</b></summary>

需要 Python 3.9+、Go 1.27+、Rust stable（`x86_64-pc-windows-gnu` + `llvm-tools-preview`）与 Zig 0.17+：

```sh
python build.py
go test -count=1 ./internal/...
```

</details>

---

> 本仓库不包含也不会再分发微软 OneOCR 文件，仅在运行时加载用户本地或系统已有组件。内置 OCR 引擎使用 [PaddleOCR](https://github.com/PaddlePaddle/PaddleOCR) PP-OCRv6 模型（[Apache-2.0](https://www.apache.org/licenses/LICENSE-2.0)，© PaddlePaddle Authors）与 [rten](https://github.com/robertknight/rten)（MIT / Apache-2.0）。基于 [MIT 许可证](LICENSE) 开源。
