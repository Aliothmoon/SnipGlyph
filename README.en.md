<div align="center">

<img src="winres/icon.png" width="96" alt="SnipGlyph" />

# SnipGlyph

**Single-executable native Windows 10/11 desktop utility suite — zero Electron.**

Capture & Pin · Instant File Search · Tables & Formulas · AI Translate · Clipboard OCR · Recording & Tray Minimize

[![CI](https://img.shields.io/github/actions/workflow/status/Aliothmoon/SnipGlyph/ci.yml?branch=main&style=flat-square&label=CI)](https://github.com/Aliothmoon/SnipGlyph/actions/workflows/ci.yml)
[![Release](https://img.shields.io/github/v/release/Aliothmoon/SnipGlyph?style=flat-square&color=2563eb)](https://github.com/Aliothmoon/SnipGlyph/releases/latest)
[![Platform](https://img.shields.io/badge/platform-Windows%20x64-0078d4?style=flat-square)](https://github.com/Aliothmoon/SnipGlyph/releases/latest)
[![License](https://img.shields.io/badge/license-MIT-16a34a?style=flat-square)](LICENSE)

[简体中文](README.md) · **English**

<br />

<img src="docs/images/workspace.png" width="840" alt="SnipGlyph Workspace" />

</div>

---

## Screenshots

<table>
  <tr>
    <td width="50%" align="center">
      <img src="docs/images/launcher.png" alt="Quick Launcher" />
      <br /><sub><b>Quick Launcher</b> (<code>Alt+Space</code>)</sub>
    </td>
    <td width="50%" align="center">
      <img src="docs/images/filesearch.png" alt="High-Speed File Search" />
      <br /><sub><b>High-Speed File Search</b> &amp; live preview</sub>
    </td>
  </tr>
  <tr>
    <td width="50%" align="center">
      <img src="docs/images/table-editor.png" alt="Editable Table Recognition" />
      <br /><sub><b>Editable Table Recognition</b> (XLSX / CSV / Excel)</sub>
    </td>
    <td width="50%" align="center">
      <img src="docs/images/formula-editor.png" alt="Formula Recognition" />
      <br /><sub><b>Formula Recognition</b> (LaTeX / Word OMML / Typst)</sub>
    </td>
  </tr>
  <tr>
    <td width="50%" align="center">
      <img src="docs/images/translate-popup.png" alt="Screenshot Translation" />
      <br /><sub><b>Screenshot &amp; Selection Translation</b> (Free + AI streaming)</sub>
    </td>
    <td width="50%" align="center">
      <img src="docs/images/clipboard-ocr.png" alt="Clipboard History OCR Search" />
      <br /><sub><b>Clipboard History &amp; Offline OCR</b> (<code>Alt+V</code>)</sub>
    </td>
  </tr>
</table>

## Features

- **Native single binary** — Go + Rust static core with Direct3D 11 / Direct2D Fluent UI, zero Electron and zero runtime DLLs.
- **Quick Launcher & File Search (`Alt+Space`)** — Local NTFS index for instant file search and live preview.
- **Capture, Pin & Record (`Ctrl+F1`, `F3`)** — Window snapping, annotations, smart blur, scrolling longshots, desktop pins with OCR text selection, 60fps cursor-follow MP4/GIF recording, and Image Workbench (stitch, split, PDF, batch compression).
- **Offline OCR, Tables, Formulas & Translation** — Offline OneOCR, falling back to a built-in PP-OCRv6 engine, editable table export (`XLSX`/`CSV`), formulas to **LaTeX / Word OMML / Typst / MathML**, plus built-in free translation and OpenAI-compatible streaming AI (DeepSeek prefilled by default, Ollama/LM Studio, Baidu, Youdao).
- **Clipboard OCR History (`Alt+V`) & Tray Windows (`Win+Shift+Z`)** — 20,000-item SQLite FTS5 clipboard with background screenshot OCR indexing, plus minimize-any-window-to-tray with live DWM preview.
- **Zero-Port Local MCP & Portable Mode** — Built-in stdio MCP (`snipglyph.exe --mcp-server`, no TCP port), built-in update check, bilingual UI, and portable mode (`--portable`).

## Quick Start

1. Download `snipglyph-v*-windows-amd64.exe` (or `-portable.zip`) from [GitHub Releases](https://github.com/Aliothmoon/SnipGlyph/releases/latest).
2. Run `snipglyph.exe` (if Windows SmartScreen prompts on first launch, click **More info → Run anyway**).
3. Click the tray icon or press `Alt+Space` / `Ctrl+F1` / `Alt+V` to start.

## Reference & Configuration

<details>
<summary><b>Default Hotkeys</b> (all customizable in Tray → Settings)</summary>

| Feature | Default Hotkey |
|---|---|
| Quick Launcher & File Search | `Alt+Space` |
| Interactive Capture / Custom / Copy | `Ctrl+F1` / `Alt+1` / `Ctrl+Alt+1` |
| Pin Clipboard / Restore / Switch Group | `F3` / `Ctrl+3` / `Ctrl+` `` ` `` |
| Clipboard History (OCR search) | `Alt+V` |
| Minimize Active Window to Tray | `Win+Shift+Z` |
| Screenshot OCR / Silent OCR | `Win+Alt+Shift+C` / `Win+Alt+C` |
| Screenshot / Selection / Input Translate | `Win+Alt+S` / `Win+Alt+X` / `Win+Alt+I` |

Inside Clipboard History (`Alt+V`): type to filter (including screenshot OCR), `Enter` paste, `Shift+Enter` plain text, `Ctrl+C` copy, `Ctrl+P` pin, `F2` edit, `Del` delete, `Ctrl+Tab` switch tabs.

</details>

<details>
<summary><b>Zero-Port Local MCP Server</b> (Claude / Codex / Cursor)</summary>

Runs over stdio + user-scoped local IPC without opening any TCP port:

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

Built-in tools: `capture_region`, `capture_window`, `ocr_image`, `clipboard_search`, `pin_content`, `search_files`.

</details>

<details>
<summary><b>OneOCR &amp; Portable Mode</b></summary>

- **OneOCR lookup order**: `ocr.dir` / `SNIPGLYPH_ONEOCR_DIR` → local `oneocr\` folder (`oneocr.dll`, `oneocr.onemodel`, `onnxruntime.dll`) next to `snipglyph.exe` → installed Windows 11 Snipping Tool. Keeping files in an ASCII path is recommended.
- **Built-in engine**: when none of these is found, OCR uses PaddleOCR PP-OCRv6 built into the exe (Chinese, Japanese and English, including Traditional Chinese and vertical text), with no files needed; it is somewhat slower than OneOCR and does not read Korean and some other scripts. Set `ocr.engine` to `oneocr` or `builtin` to pin one; the default is `auto`.
- **Portable mode**: pass `--portable`, set `SNIPGLYPH_PORTABLE=1`, or place an empty `portable` file next to `snipglyph.exe`. All data is stored under `data\` (API keys are Windows DPAPI-encrypted per user/machine).

</details>

<details>
<summary><b>Build from Source</b></summary>

Requires Python 3.9+, Go 1.27+, Rust stable (`x86_64-pc-windows-gnu` + `llvm-tools-preview`), and Zig 0.17+:

```sh
python build.py
go test -count=1 ./internal/...
```

</details>

---

> OneOCR belongs to Microsoft and is not bundled or redistributed by this repository. The built-in OCR engine uses [PaddleOCR](https://github.com/PaddlePaddle/PaddleOCR) PP-OCRv6 models ([Apache-2.0](https://www.apache.org/licenses/LICENSE-2.0), © PaddlePaddle Authors) run by [rten](https://github.com/robertknight/rten) (MIT / Apache-2.0). Released under the [MIT License](LICENSE).
