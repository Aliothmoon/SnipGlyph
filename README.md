<div align="center">

<img src="winres/icon.png" width="128" alt="SnipGlyph" />

# SnipGlyph

**A fast, single-executable Windows 10/11 GPU tray suite for capture, annotation, pinning, scrolling screenshots, screen recording, image stitching, offline OCR, AI translation, clipboard history, and minimize-to-tray.**

[![CI](https://img.shields.io/github/actions/workflow/status/Aliothmoon/SnipGlyph/ci.yml?branch=main&style=flat-square&label=CI)](https://github.com/Aliothmoon/SnipGlyph/actions/workflows/ci.yml)
[![Release](https://img.shields.io/github/v/release/Aliothmoon/SnipGlyph?style=flat-square&color=2563eb)](https://github.com/Aliothmoon/SnipGlyph/releases/latest)
[![Platform](https://img.shields.io/badge/platform-Windows%20x64-0078d4?style=flat-square)](https://github.com/Aliothmoon/SnipGlyph/releases/latest)
[![Go](https://img.shields.io/badge/Go-1.27%2B-00add8?style=flat-square)](go.mod)
[![License](https://img.shields.io/badge/license-MIT-16a34a?style=flat-square)](LICENSE)

**English** · [简体中文](README.zh-CN.md)

</div>

---

## Highlights

- **Single binary, GPU Fluent UI, zero external runtime DLLs** — Go 1.27+ statically linked with a Rust native core (`libsnipglyph_native.a`), custom **Direct3D 11 / DirectComposition / Direct2D / DirectWrite** Mica & Acrylic UI, and **AVX2 / SSSE3 SIMD** pixel pipelines.
- **All-in-one visual capture suite** — Interactive capture with smart window snapping, rich vector/raster annotations, floating pin windows (image, animated GIF, text, HTML, live DWM PiP), vertical & horizontal scrolling screenshots, MP4/GIF/WebP screen recorder, and an image workbench for stitching, slicing, PDF and pixel coordinates.
- **Offline OneOCR + AI recognition & streaming translation** — Isolated OneOCR child worker (auto-unloads after idle), table / formula (LaTeX, Typst, MathML, OMML) / BBox inspection, plus **OpenAI-compatible LLM (DeepSeek prefilled by default, SSE streaming & local Ollama/LM Studio)**, **Baidu**, and **Youdao** translation with per-engine proxy routing.
- **Searchable clipboard history with screenshot OCR indexing** — Vertically partitioned SQLite + FTS5 store (20,000 configurable cap), first-screen lazy paging, background OneOCR indexing so you can search screenshots by text inside them, type/link/source-app/cross-tab filters, animated GIF playback, and Markdown/JSON export.
- **Minimize any window to tray (Traymond-style)** — Hide any window to the system tray with `Win+Shift+Z`, restore on single click, and preview live background content via DWM inside the workspace.
- **Bilingual & portable** — Follows Windows UI language (`English` / `简体中文`) with live switching in Settings, plus zero-AppData portable mode and hardened single-user named-pipe IPC scripting.

## Features & Default Hotkeys

| Feature | Description | Default Hotkey |
|---|---|---|
| **Interactive Capture** | Capture region or window with smart snapping, effects, annotations, longshot, and quick recording | `Ctrl+F1` |
| **Custom Capture** | Capture with saved preset geometry and actions | `Alt+1` |
| **Capture & Copy** | Capture directly to clipboard | `Ctrl+Alt+1` |
| **Pin Clipboard** | Pin clipboard image, animated GIF, text, or HTML onto the desktop | `F3` |
| **Restore Closed Pin** | Reopen the most recently closed pin window | `Ctrl+3` |
| **Switch Pin Group** | Cycle between pin window groups | `Ctrl+` `` ` `` |
| **Clipboard History** | Searchable tabbed panel with OCR image search, filters, GIF playback, and export | `Alt+V` |
| **Minimize Window to Tray** | Minimize active window to the system tray with live DWM preview | `Win+Shift+Z` |
| **Screenshot OCR** | Capture a region/window, edit recognized text, copy, or translate | `Win+Alt+Shift+C` |
| **Silent OCR** | Recognize text and copy directly to clipboard with a lightweight toast | `Win+Alt+C` |
| **Screenshot Translate** | Capture a region and translate immediately | `Win+Alt+S` |
| **Selection Translate** | Translate selected text in the active app (UI Automation first, `Ctrl+C` fallback) | `Win+Alt+X` |
| **Input Translate** | Open a quick streaming translation popup prefilled with clipboard text | `Win+Alt+I` |

All hotkeys, rebindable built-in capture/pin shortcuts & mouse gestures, UI language, appearance (Light/Dark, Mica/Acrylic, Accent), AI/translation engines, proxy settings (System / Direct / Custom HTTP or SOCKS5), save templates, recorder FPS/audio/quality, process ignore lists, and Windows startup can be configured in **Tray → Settings** and take effect immediately without restarting.

## Quick Start

1. Download the latest release from [GitHub Releases](https://github.com/Aliothmoon/SnipGlyph/releases/latest):
   - **Standard**: `snipglyph-v*-windows-amd64.exe` (stores settings in `%APPDATA%\SnipGlyph` and data in `%LOCALAPPDATA%\SnipGlyph`)
   - **Portable**: `snipglyph-v*-windows-amd64-portable.zip` (extract and run; keeps everything inside `data\`)
2. Run `snipglyph.exe`. Since the binary is unsigned, Windows SmartScreen may show a prompt on first launch — click **More info → Run anyway**.
3. Click the tray icon to open the unified workspace (**Clipboard**, **File Search**, **Translate**, **History**, **Workbench** — stitch / split / PDF / coordinates, **Image Compression**, **Formula**, **Tray Windows**, **Settings**).

## OneOCR Setup

SnipGlyph uses Microsoft's offline **OneOCR** engine (x64) and locates it in the following order:

1. **Custom directory** *(optional)* — Set `ocr.dir` in `config.json` (relative paths resolve against the executable's folder) or set the `SNIPGLYPH_ONEOCR_DIR` environment variable.
2. **Local files next to `snipglyph.exe`** *(no Microsoft Store or Snipping Tool required)* — Place x64 `oneocr.dll`, `oneocr.onemodel`, and `onnxruntime.dll` in either a `oneocr\` subfolder (recommended) or directly beside the executable:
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

## Portable Mode

Enable portable mode on any `snipglyph.exe` using any of the following (in priority order):

1. Launch with `snipglyph.exe --portable`
2. Set environment variable `SNIPGLYPH_PORTABLE=1`
3. Place an empty file named `portable` (or `portable.txt`) next to `snipglyph.exe`

All writable files are kept under `<exeDir>\data\`, cleanly separated from a local `<exeDir>\oneocr\` folder:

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

## Disclaimer

This repository and its releases do **not** include or redistribute any Microsoft files. OneOCR belongs to Microsoft and is loaded at runtime from local files you provide or from your installed Windows Snipping Tool. This project is not affiliated with or endorsed by Microsoft.

## License

SnipGlyph is released under the [MIT License](LICENSE).
