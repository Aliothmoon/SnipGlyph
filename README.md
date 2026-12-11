<div align="center">

<img src="winres/icon.png" width="112" alt="SnipGlyph" />

# SnipGlyph

**Single-executable native Windows 10/11 desktop utility suite — capture, pin, search files, recognize tables & formulas, translate, record screen, and manage clipboard OCR history without Electron.**

[![CI](https://img.shields.io/github/actions/workflow/status/Aliothmoon/SnipGlyph/ci.yml?branch=main&style=flat-square&label=CI)](https://github.com/Aliothmoon/SnipGlyph/actions/workflows/ci.yml)
[![Release](https://img.shields.io/github/v/release/Aliothmoon/SnipGlyph?style=flat-square&color=2563eb)](https://github.com/Aliothmoon/SnipGlyph/releases/latest)
[![Platform](https://img.shields.io/badge/platform-Windows%20x64-0078d4?style=flat-square)](https://github.com/Aliothmoon/SnipGlyph/releases/latest)
[![Go](https://img.shields.io/badge/Go-1.27%2B-00add8?style=flat-square)](go.mod)
[![License](https://img.shields.io/badge/license-MIT-16a34a?style=flat-square)](LICENSE)

**English** · [简体中文](README.zh-CN.md)

<br />

<img src="docs/images/workspace.png" width="880" alt="SnipGlyph Unified Workspace" />

</div>

---

## Screenshots

<table>
  <tr>
    <td width="50%" align="center">
      <img src="docs/images/launcher.png" alt="Quick Launcher" />
      <br />
      <sub><b>Quick Launcher (<code>Alt+Space</code>)</b> — launch apps, files, clipboard, and windows</sub>
    </td>
    <td width="50%" align="center">
      <img src="docs/images/filesearch.png" alt="High-Speed File Search" />
      <br />
      <sub><b>High-Speed File Search</b> — instant local index with live content preview</sub>
    </td>
  </tr>
  <tr>
    <td width="50%" align="center">
      <img src="docs/images/table-editor.png" alt="Editable Table Recognition" />
      <br />
      <sub><b>Editable Table Recognition</b> — edit cells inline, open in Excel, or export XLSX / CSV</sub>
    </td>
    <td width="50%" align="center">
      <img src="docs/images/formula-editor.png" alt="Formula Recognition" />
      <br />
      <sub><b>Formula Recognition</b> — LaTeX, Word OMML, Typst, MathML, DOCX, and SVG</sub>
    </td>
  </tr>
  <tr>
    <td width="50%" align="center">
      <img src="docs/images/translate-popup.png" alt="Screenshot Translation" />
      <br />
      <sub><b>Screenshot &amp; Selection Translation</b> — built-in free engine and streaming AI translation</sub>
    </td>
    <td width="50%" align="center">
      <img src="docs/images/clipboard-ocr.png" alt="Clipboard History OCR Search" />
      <br />
      <sub><b>Clipboard History &amp; Offline OCR (<code>Alt+V</code>)</b> — search text inside past screenshots</sub>
    </td>
  </tr>
</table>

---

## What It Replaces

Instead of keeping separate tray apps running for screenshots, pinning, file search, clipboard history, translation, screen recording, and tray minimizing, SnipGlyph packs them into one standalone native binary:

- **Native GPU UI, zero Electron, zero runtime DLLs** — Go 1.27+ statically linked with a Rust native core (`libsnipglyph_native.a`), custom **Direct3D 11 / DirectComposition / Direct2D / DirectWrite** Mica & Acrylic UI, and **AVX2 / SSSE3 SIMD** pixel pipelines.
- **Instant Launcher & High-Speed File Search (`Alt+Space`)** — Native NTFS MFT/USN index with sub-second filename matching, category filters, and built-in text/table/image preview.
- **Capture, Pinning, Longshot & 60fps Recording (`Ctrl+F1`, `F3`)** — Smart window snapping, vector/raster annotations with smart sensitive-info blur, floating desktop pins (image, GIF, text, HTML, live DWM PiP, selectable OCR text), vertical & horizontal scrolling screenshots (sticky-header deduplication), 60fps cursor-follow MP4/GIF/WebP recording with dual-track WASAPI audio, plus an Image Workbench (stitch, split, PDF, batch compression, pixel coordinates).
- **Offline OneOCR, Editable Tables, Formulas & Streaming Translation** — Isolated OneOCR child worker (auto-unloads when idle); editable spreadsheet extraction (`XLSX` / `CSV` / open in Excel); math formulas directly to **LaTeX, Word OMML, Typst, MathML, DOCX, SVG**; built-in free translation plus **OpenAI-compatible AI (DeepSeek prefilled by default, SSE streaming, local Ollama/LM Studio)**, **Baidu**, and **Youdao** with per-engine proxy routing.
- **Clipboard History with Background OCR (`Alt+V`) & Tray Windows (`Win+Shift+Z`)** — Partitioned SQLite + FTS5 history (default 20,000-item cap) with background screenshot OCR indexing, source-app/type/tab filters, and Traymond-style minimize-to-tray with live DWM preview.
- **Zero-Port Local MCP Server & Built-in Updates** — Connect Claude or Codex directly via `snipglyph.exe --mcp-server` (stdio JSON-RPC 2.0 over user-scoped local IPC — no TCP port opened), built-in GitHub Releases update check, bilingual UI (`English` / `简体中文`), and zero-AppData portable mode.

---

## Features & Default Hotkeys

| Feature | Description | Default Hotkey |
|---|---|---|
| **Quick Launcher & File Search** | Search files, apps, clipboard items, and open windows with live preview | `Alt+Space` |
| **Interactive Capture** | Capture region or window with snapping, annotations, smart blur, table/formula recognition, longshot, and recording | `Ctrl+F1` |
| **Custom Capture** | Capture using saved preset geometry and actions | `Alt+1` |
| **Capture & Copy** | Capture directly to clipboard | `Ctrl+Alt+1` |
| **Pin Clipboard** | Pin clipboard image, animated GIF, text, or HTML onto the desktop | `F3` |
| **Restore Closed Pin** | Reopen the most recently closed pin window | `Ctrl+3` |
| **Switch Pin Group** | Cycle between pin window groups | `Ctrl+` `` ` `` |
| **Clipboard History** | Searchable tabbed panel with screenshot OCR search, filters, GIF playback, and export | `Alt+V` |
| **Minimize Window to Tray** | Minimize active window to the system tray with live DWM preview | `Win+Shift+Z` |
| **Screenshot OCR** | Capture a region/window, edit recognized text, copy, or translate | `Win+Alt+Shift+C` |
| **Silent OCR** | Recognize text and copy directly to clipboard with a lightweight toast | `Win+Alt+C` |
| **Screenshot Translate** | Capture a region and translate immediately | `Win+Alt+S` |
| **Selection Translate** | Translate selected text in the active app (UI Automation first, `Ctrl+C` fallback) | `Win+Alt+X` |
| **Input Translate** | Open a quick streaming translation popup prefilled with clipboard text | `Win+Alt+I` |

All hotkeys, capture/pin shortcuts & mouse gestures, UI language, theme (Light/Dark, Mica/Acrylic, Accent), AI/translation engines, proxy routing (System / Direct / HTTP / SOCKS5), save templates, recorder settings, process ignore lists, and startup options can be changed in **Tray → Settings** and apply immediately without restart.

---

## Quick Start

1. Download the latest release from [GitHub Releases](https://github.com/Aliothmoon/SnipGlyph/releases/latest):
   - **Standard**: `snipglyph-v*-windows-amd64.exe` (settings in `%APPDATA%\SnipGlyph`, data in `%LOCALAPPDATA%\SnipGlyph`)
   - **Portable**: `snipglyph-v*-windows-amd64-portable.zip` (extract and run; keeps everything inside `data\`)
2. Run `snipglyph.exe`. Because the executable is unsigned, Windows SmartScreen may prompt on first run — click **More info → Run anyway**.
3. Click the tray icon to open the unified workspace (**Clipboard**, **File Search**, **Translate**, **History**, **Workbench**, **Image Compression**, **Formula**, **Tray Windows**, **Settings**).

---

## Zero-Port Local MCP Server

SnipGlyph ships a built-in stdio MCP server (`snipglyph.exe --mcp-server`) that forwards tool calls to the running desktop instance over current-user-only local IPC without binding any TCP port.

<details>
<summary>View MCP client configuration &amp; built-in tools</summary>

Add SnipGlyph to your MCP client (Claude Desktop, Codex, Cursor, etc.):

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

**Built-in tools:**

| Tool | Description |
|---|---|
| `capture_region` | Capture a screen region (or full virtual screen) to PNG and optional base64 |
| `capture_window` | Capture the monitor under the active cursor |
| `ocr_image` | Run offline OneOCR on a local image file or screen region |
| `clipboard_search` | Query SQLite FTS5 clipboard history (text, screenshot OCR text, notes) |
| `pin_content` | Pin text/Markdown, a LaTeX formula, or an image file on the desktop |
| `search_files` | Query the instant local file index (NTFS MFT/USN or fallback folders) |

</details>

---

## OneOCR Setup

SnipGlyph uses Microsoft's offline **OneOCR** engine (x64) and locates it in the following order:

1. **Custom directory** *(optional)* — Set `ocr.dir` in `config.json` (relative paths resolve against the executable's folder) or set the `SNIPGLYPH_ONEOCR_DIR` environment variable.
2. **Local files next to `snipglyph.exe`** *(no Microsoft Store or Snipping Tool required)* — Place x64 `oneocr.dll`, `oneocr.onemodel`, and `onnxruntime.dll` in a `oneocr\` subfolder (recommended) or beside the executable:
   ```text
   SnipGlyph/
   ├── snipglyph.exe
   └── oneocr/
       ├── oneocr.dll
       ├── oneocr.onemodel
       └── onnxruntime.dll
   ```
3. **Windows 11 Snipping Tool** *(automatic fallback)* — Automatically detected from the installed Microsoft Store package.

> [!NOTE]
> OneOCR's model loader reads the model path using the Windows ANSI code page. SnipGlyph automatically falls back to Windows 8.3 short paths when needed, but keeping the files in an ASCII path avoids encoding issues on volumes with short names disabled.

---

## Portable Mode

Enable portable mode on any `snipglyph.exe` via (in priority order):

1. Launch with `snipglyph.exe --portable`
2. Set environment variable `SNIPGLYPH_PORTABLE=1`
3. Place an empty file named `portable` (or `portable.txt`) next to `snipglyph.exe`

All writable files stay under `<exeDir>\data\`, separated from an optional local `<exeDir>\oneocr\` folder:

```text
SnipGlyph/
├── snipglyph.exe
├── portable
├── oneocr/                 # Optional local OneOCR files
└── data/
    ├── config.json         # Settings (API keys encrypted with Windows DPAPI)
    ├── clipboard.db        # Clipboard history + image OCR index (SQLite FTS5)
    ├── history.db          # OCR & translation history (SQLite FTS5)
    ├── pins.db             # Persisted pin windows & annotations (SQLite)
    ├── logs/snipglyph.log  # Size-capped rotating log
    └── cache/oneocr/       # Staging cache (used only when loading from MSIX)
```

> [!TIP]
> Stored API keys in `config.json` are protected with Windows DPAPI (bound to the current Windows user and machine). When moving a portable folder to another PC or account, all other settings stay intact — simply re-enter your API key in Settings.

---

## Clipboard History Shortcuts

<details>
<summary>View keyboard shortcuts inside the Clipboard History panel (<code>Alt+V</code>)</summary>

| Key | Action |
|---|---|
| Type directly | Filter current tab or all tabs (space-separated terms, matches screenshot OCR text too) |
| `↑` `↓` / `PgUp` `PgDn` / `Ctrl+Home` `End` | Navigate items (lazy-loads beyond the first 100 items on scroll) |
| `Enter` / Double-click | Paste into the previously active window |
| `Shift+Enter` | Paste as plain text (strips HTML / RTF) |
| `Ctrl+C` | Copy to clipboard without pasting |
| `Ctrl+P` | Pin / unpin item |
| `F2` | Edit text item (`Ctrl+S` to save, `Esc` to cancel) |
| `Del` (`Shift+Del` while searching) | Delete item |
| `Ctrl+Tab` / `Ctrl+Shift+Tab` | Switch tabs |
| Right-click | Extract & copy OCR text from images, pin, send to Image Workbench, move/copy across tabs, or manage tabs |

</details>

---

## Build from Source

Requires Python 3.9+, Go 1.27+, Rust stable (`x86_64-pc-windows-gnu` target + `llvm-tools-preview`), and Zig 0.17+ (supports native Windows builds and cross-compilation targeting Windows x64):

```sh
# Build single-file PGO Windows GUI binary (bin/snipglyph.exe)
python build.py

# Force rebuild Rust static archive & package release bundles + SHA256SUMS
python build.py --rebuild-native --version v0.4.0 --package-release v0.4.0

# Run unit & property tests
go test -count=1 ./internal/...
```

If you modify `winres/winres.json` or `winres/icon.png`, regenerate the embedded Windows resources first:

```sh
go generate ./cmd/snipglyph
```

---

## Disclaimer

This repository and its releases do **not** include or redistribute any Microsoft files. OneOCR belongs to Microsoft and is loaded at runtime from local files you provide or from your installed Windows Snipping Tool. This project is not affiliated with or endorsed by Microsoft.

## License

SnipGlyph is released under the [MIT License](LICENSE).
