#!/usr/bin/env python3
"""Cross-platform build, PE verification, and release packaging tool for SnipGlyph.

Supports native Windows builds as well as cross-compilation targeting Windows x64
(GOOS=windows GOARCH=amd64) from Linux or macOS hosts using Zig + Rust + Go CGO.
Uses only the Python 3 standard library (zero third-party pip packages required).
"""

from __future__ import annotations

import argparse
from concurrent.futures import ThreadPoolExecutor
import gzip
import hashlib
import json
import lzma
import math
import os
import re
import shutil
import stat
import struct
import subprocess
import sys
import tempfile
import time
import urllib.request
import zipfile
import zlib
from pathlib import Path

REPO_ROOT = Path(__file__).resolve().parent
NATIVE_ROOT_REL = Path("native/snipglyph_native")
# Built-in OCR (PP-OCRv6 on rten), a path dependency of the native engine whose
# models build.py downloads into OCR_ROOT_REL/models, packs (see convert_onnx), and
# stages into EMBEDDED_OCR_DIR_REL for Go //go:embed.
OCR_ROOT_REL = Path("native/snipglyph_ocr")
EMBEDDED_OCR_DIR_REL = Path("internal/ocr/embedded")
NATIVE_STAMP_GO_REL = Path("internal/native/libstamp_gen.go")
# Bump with any change to the staged model format; CI's model cache key carries it too.
OCR_MODEL_FORMAT_VERSION = "packed-v4"
# Convolutions with fewer weights stay FP16: they hardly matter for size, but do for accuracy.
OCR_CONV_INT16_MIN = 40_000
NATIVE_TARGET = "x86_64-pc-windows-gnu"
# The stripped copy of the Rust engine that cgo links (see internal/native/native_cgo_windows.go),
# and beside it the Cargo profile it was built with. Release builds use the `release` profile
# (fat LTO, one codegen unit: smallest code, but LLVM works on it with a single core); local
# builds use `release-dev` (thin LTO, 16 codegen units), which keeps every core busy and
# rebuilds in a fraction of the time. Each profile keeps its own Cargo cache.
STATIC_LIB_REL = NATIVE_ROOT_REL / "target" / "link" / "libsnipglyph_native.a"
NATIVE_PROFILE_MARK_REL = STATIC_LIB_REL.with_suffix(".profile")
NATIVE_RELEASE_PROFILE = "release"
NATIVE_DEV_PROFILE = "release-dev"
IDX_TARGET = "x86_64-pc-windows-msvc" if os.name == "nt" else "x86_64-pc-windows-gnu"
IDX_BIN_REL = Path(f"native/snipglyph_idx/target/{IDX_TARGET}/release/snipglyph-idx.exe")
EMBEDDED_IDX_REL = Path("internal/filesearch/embedded/snipglyph-idx.exe.lzma")
# The folder cargo unpacks the crates from crates.io into.
CARGO_REGISTRY_DIR = "index.crates.io-1949cf8c6b5b557f"
# Locked (still running) binaries are moved here so bin/ only ever holds the newest
# build. Same volume as bin/ (Windows can rename a running image but not delete it);
# entries are purged on the next build once their process has exited.
STALE_BIN_DIR = REPO_ROOT / "native" / "snipglyph_idx" / "target" / "stale-bin"
# Side-by-side copies left by older staging logic or by `go build` (it renames a busy target to "<exe>~").
LEGACY_BIN_LEFTOVERS = ("*.new.exe", "*.old.*.exe", "*.exe.old.*", "*.exe~")
# Packages without hot loops, compiled without inlining: about 1 MB less code and line tables.
GO_COLD_PACKAGES = (
    "crypto/dsa",
    "crypto/ecdh",
    "crypto/ecdsa",
    "crypto/ed25519",
    "crypto/elliptic",
    "crypto/hpke",
    "crypto/internal/fips140/ecdh",
    "crypto/internal/fips140/ecdsa",
    "crypto/internal/fips140/ed25519",
    "crypto/internal/fips140/edwards25519",
    "crypto/internal/fips140/mldsa",
    "crypto/internal/fips140/nistec",
    "crypto/internal/fips140/rsa",
    "crypto/rsa",
    "crypto/tls",
    "crypto/x509/...",
    "archive/...",
    "context",
    "database/sql/...",
    "encoding/asn1",
    "encoding/pem",
    "encoding/xml",
    "fmt",
    "log/...",
    "math/big",
    "mime/...",
    "net/...",
    "os/exec",
    "regexp/syntax",
    "vendor/...",
    "github.com/...",
    "golang.org/x/...",
    "SnipGlyph/internal/ai",
    "SnipGlyph/internal/app",
    "SnipGlyph/internal/cloud",
    "SnipGlyph/internal/fluent/icons",
    "SnipGlyph/internal/history",
    "SnipGlyph/internal/save",
    "SnipGlyph/internal/script",
    "SnipGlyph/internal/tools",
    "SnipGlyph/internal/translate",
    "SnipGlyph/internal/ui",
)
FORBIDDEN_DLL_RE = re.compile(
    r"^(snipglyph|libgcc|libstdc\+\+|libwinpthread|libunwind|cargo|rust)",
    re.IGNORECASE,
)
SEMVER_RE = re.compile(r"^v?(?P<maj>\d+)\.(?P<min>\d+)\.(?P<pat>\d+)(?P<pre>-[0-9A-Za-z.-]+)?$")

# Go probes `$CC -### -x c -c -` to compute the CGO compiler cache key.
# `zig cc -###` exits with status 1 and prints a random temporary object filename,
# which poisons Go's CGO action ID and forces every `go build`/`go test`/`go vet`
# invocation to recompile runtime/cgo and all downstream packages from scratch.
# Intercepting `-###` -> `--version` makes `zig cc` exit 0 with a deterministic
# version string, restoring 100% Go CGO build-cache hits (~34s -> ~1.3s).
WIN32_SHIM_C_TEMPLATE = r"""#define WIN32_LEAN_AND_MEAN
#include <windows.h>
#include <stdlib.h>
#include <string.h>
#include <wchar.h>

static const wchar_t* skip_argv0(const wchar_t* cmd) {
    const wchar_t* p = cmd;
    while (*p == L' ' || *p == L'\t') p++;
    if (*p == L'"') {
        p++;
        while (*p && *p != L'"') p++;
        if (*p == L'"') p++;
    } else {
        while (*p && *p != L' ' && *p != L'\t') p++;
    }
    return p;
}

#if __IS_CC__
static int is_delim_w(wchar_t c) {
    return c == 0 || c == L' ' || c == L'\t' || c == L'"';
}

/* Rust's cc crate passes LLVM 4-part triples like --target=x86_64-pc-windows-gnu
 * which zig cc rejects (UnknownOperatingSystem). Rewrite -pc-windows- -> -windows-
 * strictly inside target flag values without touching output/source file paths. */
static void append_sanitized_tail(wchar_t* dst, const wchar_t* src) {
    const wchar_t* p = src;
    wchar_t* out = dst;
    int at_boundary = 1;
    while (*p) {
        int matched = 0;
        if (at_boundary) {
            size_t flag_len = 0;
            int has_eq = 0;
            if (wcsncmp(p, L"--target=", 9) == 0) {
                flag_len = 9;
                has_eq = 1;
            } else if (wcsncmp(p, L"-target=", 8) == 0) {
                flag_len = 8;
                has_eq = 1;
            } else if (wcsncmp(p, L"--target", 8) == 0 && (p[8] == L' ' || p[8] == L'\t')) {
                flag_len = 8;
            } else if (wcsncmp(p, L"-target", 7) == 0 && (p[7] == L' ' || p[7] == L'\t')) {
                flag_len = 7;
            }
            if (flag_len > 0) {
                matched = 1;
                for (size_t k = 0; k < flag_len; k++) *out++ = *p++;
                if (!has_eq) {
                    while (*p == L' ' || *p == L'\t') *out++ = *p++;
                    if (*p == L'"') *out++ = *p++;
                }
                while (*p && !is_delim_w(*p)) {
                    if (wcsncmp(p, L"-pc-windows-", 12) == 0) {
                        memcpy(out, L"-windows-", 9 * sizeof(wchar_t));
                        out += 9;
                        p += 12;
                    } else {
                        *out++ = *p++;
                    }
                }
                at_boundary = is_delim_w(*p);
            }
        }
        if (!matched) {
            at_boundary = is_delim_w(*p);
            *out++ = *p++;
        }
    }
    *out = 0;
}
#endif

int main(int argc, char** argv) {
    wchar_t zigPath[32768];
    DWORD n = GetEnvironmentVariableW(L"ZIG_EXE", zigPath, 32768);
    if (n == 0 || n >= 32768) {
        wcscpy(zigPath, L"__ZIG_EXE__");
        if (GetFileAttributesW(zigPath) == INVALID_FILE_ATTRIBUTES) {
            SearchPathW(NULL, L"zig.exe", NULL, 32768, zigPath, NULL);
        }
    }
    const wchar_t* tail = skip_argv0(GetCommandLineW());
#if __IS_CC__
    for (int i = 1; i < argc; i++) {
        if (strcmp(argv[i], "-###") == 0) {
            tail = L" --version";
            break;
        }
    }
#endif
    const wchar_t* prefix = L"__SUB_ARGS__";
    size_t len = wcslen(zigPath) + wcslen(prefix) + wcslen(tail) + 16;
    wchar_t* full = (wchar_t*)HeapAlloc(GetProcessHeap(), HEAP_ZERO_MEMORY, len * sizeof(wchar_t));
    if (!full) return 1;
    wcscpy(full, L"\"");
    wcscat(full, zigPath);
    wcscat(full, L"\" ");
    wcscat(full, prefix);
#if __IS_CC__
    append_sanitized_tail(full + wcslen(full), tail);
#else
    wcscat(full, tail);
#endif

    STARTUPINFOW si;
    PROCESS_INFORMATION pi;
    ZeroMemory(&si, sizeof(si));
    ZeroMemory(&pi, sizeof(pi));
    si.cb = sizeof(si);

    if (!CreateProcessW(zigPath, full, NULL, NULL, TRUE, 0, NULL, NULL, &si, &pi)) {
        DWORD err = GetLastError();
        HeapFree(GetProcessHeap(), 0, full);
        return (int)(err ? err : 1);
    }
    WaitForSingleObject(pi.hProcess, INFINITE);
    DWORD code = 1;
    GetExitCodeProcess(pi.hProcess, &code);
    CloseHandle(pi.hThread);
    CloseHandle(pi.hProcess);
    HeapFree(GetProcessHeap(), 0, full);
    return (int)code;
}
"""

POSIX_CC_SHIM_TEMPLATE = """#!/usr/bin/env sh
for arg in "$@"; do
  if [ "$arg" = "-###" ]; then
    exec "${ZIG_EXE:-__ZIG_EXE__}" __SUB_ARGS__ --version
  fi
done
count=$#
prev_target=0
while [ "$count" -gt 0 ]; do
  arg=$1
  shift
  count=$((count - 1))
  if [ "$prev_target" = "1" ]; then
    prev_target=0
    case "$arg" in
      *-pc-windows-*) arg="${arg%%-pc-windows-*}-windows-${arg#*-pc-windows-}" ;;
    esac
  else
    case "$arg" in
      --target=*-pc-windows-*|-target=*-pc-windows-*)
        arg="${arg%%-pc-windows-*}-windows-${arg#*-pc-windows-}" ;;
      --target|-target)
        prev_target=1 ;;
    esac
  fi
  set -- "$@" "$arg"
done
exec "${ZIG_EXE:-__ZIG_EXE__}" __SUB_ARGS__ "$@"
"""

POSIX_TOOL_SHIM_TEMPLATE = """#!/usr/bin/env sh
exec "${ZIG_EXE:-__ZIG_EXE__}" __SUB_ARGS__ "$@"
"""


def log(msg: str) -> None:
    print(f"==> {msg}", flush=True)


def evict_output_binary(path: Path) -> None:
    """Free the output slot so the new build replaces it in place.

    A binary that is still running (e.g. the SnipGlyphIndex service or the tray app)
    cannot be overwritten or deleted on Windows, but it can be renamed; move it out
    of bin/ into STALE_BIN_DIR instead of staging side-by-side copies."""
    if not path.exists():
        return
    try:
        path.unlink()
        return
    except PermissionError:
        pass
    STALE_BIN_DIR.mkdir(parents=True, exist_ok=True)
    parked = STALE_BIN_DIR / f"{path.stem}.{time.time_ns()}{path.suffix}"
    path.rename(parked)
    log(f"{path.name} is in use; moved the running copy out of bin/ to {parked}")


def purge_stale_binaries(bin_dir: Path) -> None:
    """Delete parked binaries whose processes have exited and legacy side-by-side copies in bin/."""
    if STALE_BIN_DIR.is_dir():
        for f in STALE_BIN_DIR.iterdir():
            try:
                f.unlink()
            except OSError:
                pass  # still running; retried on the next build
    if not bin_dir.is_dir():
        return
    for pattern in LEGACY_BIN_LEFTOVERS:
        for f in bin_dir.glob(pattern):
            if f.is_file():
                evict_output_binary(f)


def run_cmd(cmd: list[str], cwd: Path | None = None, env: dict[str, str] | None = None) -> None:
    proc = subprocess.run(cmd, cwd=str(cwd) if cwd else None, env=env)
    if proc.returncode != 0:
        raise RuntimeError(f"Command failed (exit {proc.returncode}): {' '.join(cmd)}")


def resolve_temp_base() -> Path:
    if os.name == "nt" and Path(r"F:\DevCache").is_dir():
        return Path(r"F:\DevCache")
    runner_tmp = os.environ.get("RUNNER_TEMP")
    if runner_tmp and Path(runner_tmp).is_dir():
        return Path(runner_tmp)
    return Path(tempfile.gettempdir())


def locate_zig_exe(zig_dir_arg: str) -> Path:
    zig_name = "zig.exe" if os.name == "nt" else "zig"
    candidates: list[Path] = []
    if zig_dir_arg:
        candidates.append(Path(zig_dir_arg) / zig_name)
    env_dir = os.environ.get("SNIPGLYPH_ZIG_DIR")
    if env_dir:
        candidates.append(Path(env_dir) / zig_name)
    if os.name == "nt":
        candidates.append(Path(r"F:\Environment\zig\zig.exe"))

    for c in candidates:
        if c.is_file():
            return c.resolve()

    which_zig = shutil.which("zig")
    if which_zig:
        return Path(which_zig).resolve()
    raise FileNotFoundError(
        "zig executable not found. Install Zig 0.17+ or pass --zig-dir / set SNIPGLYPH_ZIG_DIR."
    )


def ensure_zig_shims(
    zig_dir_arg: str = "",
    shim_dir_arg: str = "",
    cache_dir_arg: str = "",
    local_cache_dir_arg: str = "",
    export_github_env: bool = False,
) -> dict[str, str]:
    zig_exe = locate_zig_exe(zig_dir_arg)
    zig_dir = zig_exe.parent

    shim_dir = Path(
        shim_dir_arg
        or os.environ.get("SNIPGLYPH_ZIG_SHIM_DIR")
        or str(zig_dir)
    ).resolve()
    cache_dir = Path(
        cache_dir_arg
        or os.environ.get("ZIG_GLOBAL_CACHE_DIR")
        or str(shim_dir / "cache")
    ).resolve()
    local_cache_dir = Path(
        local_cache_dir_arg
        or os.environ.get("ZIG_LOCAL_CACHE_DIR")
        or str(shim_dir / "local-cache")
    ).resolve()

    for d in (shim_dir, cache_dir, local_cache_dir):
        d.mkdir(parents=True, exist_ok=True)

    ext = ".exe" if os.name == "nt" else ""
    specs: list[tuple[str, str, bool]] = [
        (f"zcc{ext}", "cc -target x86_64-windows-gnu -Wno-unused-command-line-argument", True),
        (f"zcxx{ext}", "c++ -target x86_64-windows-gnu -Wno-unused-command-line-argument", True),
        (f"ar{ext}", "ar", False),
        (f"ranlib{ext}", "ranlib", False),
        (f"dlltool{ext}", "dlltool", False),
    ]

    # Content-addressed stamp ensures updated shim templates automatically overwrite stale
    # binaries both on local developer machines (F:\Environment\zig\zcc.exe) and on CI cache hits.
    # Keep stamp_payload identical between `--setup-only --export-github-env` and subsequent
    # `build.py` invocations (zig_exe is pinned to a fixed path both locally and on CI).
    stamp_payload = json.dumps(
        {
            "win32": WIN32_SHIM_C_TEMPLATE,
            "posix_cc": POSIX_CC_SHIM_TEMPLATE,
            "posix_tool": POSIX_TOOL_SHIM_TEMPLATE,
            "zig_exe": str(zig_exe),
            "specs": specs,
        },
        sort_keys=True,
    ).encode("utf-8")
    expected_stamp = hashlib.sha256(stamp_payload).hexdigest()
    stamp_file = shim_dir / "zig_shims.stamp"
    stamp_matches = (
        stamp_file.is_file()
        and stamp_file.read_text(encoding="utf-8").strip() == expected_stamp
    )

    if not stamp_matches:
        to_build = specs
    else:
        to_build = [(name, sub, is_cc) for name, sub, is_cc in specs if not (shim_dir / name).is_file()]

    base_env = os.environ.copy()
    base_env["ZIG_EXE"] = str(zig_exe)
    base_env["ZIG_GLOBAL_CACHE_DIR"] = str(cache_dir)
    base_env["ZIG_LOCAL_CACHE_DIR"] = str(local_cache_dir)

    if to_build:
        log(f"Generating Zig CGO compiler shims in {shim_dir}...")
        if os.name == "nt":
            escaped_zig = str(zig_exe).replace("\\", "\\\\")
            with tempfile.TemporaryDirectory(dir=str(resolve_temp_base()), prefix="sg_zigshims_") as tmp:
                tmp_path = Path(tmp)

                def _compile_one_shim(item: tuple[str, str, bool]) -> None:
                    name, sub, is_cc = item
                    c_file = tmp_path / f"{name}.c"
                    staged_bin = tmp_path / name
                    out_bin = shim_dir / name
                    src = (
                        WIN32_SHIM_C_TEMPLATE
                        .replace("__ZIG_EXE__", escaped_zig)
                        .replace("__SUB_ARGS__", sub)
                        .replace("__IS_CC__", "1" if is_cc else "0")
                    )
                    c_file.write_text(src, encoding="utf-8")
                    # Use default ANSI main() CRT (no -O2 / -municode) so the precompiled MinGW-w64
                    # CRT in ZIG_GLOBAL_CACHE_DIR is shared 100% with Go's `go env` compiler probe.
                    run_cmd(
                        [
                            str(zig_exe),
                            "cc",
                            "-target",
                            "x86_64-windows-gnu",
                            "-s",
                            "-o",
                            str(staged_bin),
                            str(c_file),
                        ],
                        env=base_env,
                    )
                    os.replace(staged_bin, out_bin)

                # Compile the first shim sequentially to populate the MinGW-w64 CRT cache once,
                # then compile the remaining shims in parallel reusing the warm CRT.
                _compile_one_shim(to_build[0])
                if len(to_build) > 1:
                    with ThreadPoolExecutor(max_workers=len(to_build) - 1) as pool:
                        list(pool.map(_compile_one_shim, to_build[1:]))
        else:
            for name, sub, is_cc in to_build:
                out_script = shim_dir / name
                tpl = POSIX_CC_SHIM_TEMPLATE if is_cc else POSIX_TOOL_SHIM_TEMPLATE
                script_body = (
                    tpl
                    .replace("__ZIG_EXE__", str(zig_exe))
                    .replace("__SUB_ARGS__", sub)
                )
                out_script.write_text(script_body, encoding="utf-8", newline="\n")
                out_script.chmod(out_script.stat().st_mode | stat.S_IXUSR | stat.S_IXGRP | stat.S_IXOTH)
        stamp_file.write_text(expected_stamp + "\n", encoding="utf-8", newline="\n")

    zcc = str(shim_dir / f"zcc{ext}")
    zcxx = str(shim_dir / f"zcxx{ext}")
    zar = str(shim_dir / f"ar{ext}")
    zranlib = str(shim_dir / f"ranlib{ext}")

    path_parts = [str(shim_dir)]
    if zig_dir != shim_dir:
        path_parts.append(str(zig_dir))
    existing_path = os.environ.get("PATH", "")
    if existing_path:
        path_parts.append(existing_path)

    # `-O2 -g0` strips ~1.75 MB of residual CGO DWARF `.debug_*` sections while keeping
    # identical CGO flags across `go vet`, `go test`, and `go build` for 100% cache reuse.
    cgo_cflags = os.environ.get("CGO_CFLAGS") or "-O2 -g0"
    cgo_cxxflags = os.environ.get("CGO_CXXFLAGS") or "-O2 -g0"

    exported = {
        "GOOS": "windows",
        "GOARCH": "amd64",
        "CGO_ENABLED": "1",
        "CGO_CFLAGS": cgo_cflags,
        "CGO_CXXFLAGS": cgo_cxxflags,
        "ZIG_EXE": str(zig_exe),
        "SNIPGLYPH_ZIG_DIR": str(zig_dir),
        "SNIPGLYPH_ZIG_SHIM_DIR": str(shim_dir),
        "ZIG_GLOBAL_CACHE_DIR": str(cache_dir),
        "ZIG_LOCAL_CACHE_DIR": str(local_cache_dir),
        "CC": zcc,
        "CXX": zcxx,
        "CC_x86_64_pc_windows_gnu": zcc,
        "CXX_x86_64_pc_windows_gnu": zcxx,
        "AR_x86_64_pc_windows_gnu": zar,
        "RANLIB_x86_64_pc_windows_gnu": zranlib,
    }

    # Move Go temporary link/test binaries off C:\ onto F:\DevCache\gotmp when present locally
    # so all build artifacts live under unified Defender-excludable cache roots.
    if (
        os.name == "nt"
        and not export_github_env
        and not os.environ.get("GOTMPDIR")
        and Path(r"F:\DevCache").is_dir()
    ):
        gotmp = Path(r"F:\DevCache\gotmp")
        gotmp.mkdir(parents=True, exist_ok=True)
        exported["GOTMPDIR"] = str(gotmp)

    os.environ.update(exported)
    os.environ["PATH"] = os.pathsep.join(path_parts)

    if export_github_env:
        gh_path = os.environ.get("GITHUB_PATH")
        if gh_path:
            with open(gh_path, "a", encoding="utf-8") as f:
                f.write(f"{shim_dir}\n")
                if zig_dir != shim_dir:
                    f.write(f"{zig_dir}\n")
        gh_env = os.environ.get("GITHUB_ENV")
        if gh_env:
            with open(gh_env, "a", encoding="utf-8") as f:
                for k, v in exported.items():
                    f.write(f"{k}={v}\n")

    return {
        **exported,
        "SHIM_DIR": str(shim_dir),
        "AR": zar,
        "RANLIB": zranlib,
    }


def native_profile(release: bool) -> str:
    """The Cargo profile the Rust engine is built with: fat LTO for releases
    (--release-native / --package-release), parallel thin-LTO for local builds and PR CI."""
    if release:
        return NATIVE_RELEASE_PROFILE
    return NATIVE_DEV_PROFILE


def is_native_archive_stale(static_lib: Path, profile: str) -> bool:
    if not static_lib.is_file():
        return True
    # On GitHub Actions, actions/cache restores libsnipglyph_native.a strictly keyed on
    # hashFiles('native/snipglyph_native/**'), so skip local filesystem mtime comparison.
    if os.environ.get("GITHUB_ACTIONS") == "true":
        return False
    mark = REPO_ROOT / NATIVE_PROFILE_MARK_REL
    if not mark.is_file() or mark.read_text(encoding="utf-8").strip() != profile:
        return True
    lib_mtime = static_lib.stat().st_mtime
    native_root = REPO_ROOT / "native" / "snipglyph_native"
    ocr_root = REPO_ROOT / OCR_ROOT_REL
    dropins_root = REPO_ROOT / "native" / "dropins"
    resample_root = REPO_ROOT / "native" / "snipglyph_resample"
    watch_files = [
        native_root / "Cargo.toml",
        native_root / "Cargo.lock",
        native_root / ".cargo" / "config.toml",
        *list((native_root / "src").rglob("*.rs")),
        ocr_root / "Cargo.toml",
        *list((ocr_root / "src").rglob("*.rs")),
        *list(dropins_root.rglob("*")),
        resample_root / "Cargo.toml",
        *list((resample_root / "src").rglob("*.rs")),
    ]
    return any(p.is_file() and p.stat().st_mtime > lib_mtime for p in watch_files)


def write_native_archive_stamp(static_lib: Path) -> None:
    """Writes a tiny generated Go constant carrying the SHA-256 prefix of libsnipglyph_native.a.
    Go's CGO build cache hashes #cgo LDFLAGS paths rather than .a contents, so without this
    stamp editing only Rust code lets `go build` / `go test` silently reuse a stale link."""
    if not static_lib.is_file():
        return
    digest = sha256_file(static_lib)[:16]
    dst = REPO_ROOT / NATIVE_STAMP_GO_REL
    content = (
        "// Code generated by build.py; DO NOT EDIT.\n"
        "// Invalidates Go's CGO link cache whenever libsnipglyph_native.a changes.\n"
        "package native\n\n"
        f'const nativeArchiveSHA256 = "{digest}"\n'
    )
    if not dst.is_file() or dst.read_text(encoding="utf-8") != content:
        dst.write_text(content, encoding="utf-8", newline="\n")


def find_llvm_objcopy() -> Path | None:
    exe_name = "llvm-objcopy.exe" if os.name == "nt" else "llvm-objcopy"
    try:
        sysroot_out = subprocess.check_output(["rustc", "--print", "sysroot"], text=True).strip()
        if sysroot_out:
            rustlib = Path(sysroot_out) / "lib" / "rustlib"
            if rustlib.is_dir():
                for candidate in rustlib.rglob(exe_name):
                    if candidate.is_file():
                        return candidate
    except (OSError, subprocess.SubprocessError):
        pass

    which_obj = shutil.which("llvm-objcopy")
    return Path(which_obj) if which_obj else None


def ensure_ocr_models() -> Path:
    """Downloads the built-in OCR models listed in native/snipglyph_ocr/models.json into
    native/snipglyph_ocr/models/<name>/, checking each file's SHA-256, and returns that folder.
    Files already present with the right hash are kept."""
    root = REPO_ROOT / OCR_ROOT_REL
    manifest = json.loads((root / "models.json").read_text(encoding="utf-8"))
    out = root / "models"
    for name, model in manifest["models"].items():
        folder = out / name
        folder.mkdir(parents=True, exist_ok=True)
        for file_name, want in model["files"].items():
            dst = folder / file_name
            if dst.is_file() and sha256_file(dst) == want:
                continue
            url = f"https://huggingface.co/{model['repo']}/resolve/{model['rev']}/{file_name}"
            log(f"Downloading OCR model {model['repo']}/{file_name}...")
            part = dst.with_name(dst.name + ".part")
            with urllib.request.urlopen(url, timeout=120) as resp, open(part, "wb") as f:
                shutil.copyfileobj(resp, f, 1024 * 1024)
            got = sha256_file(part)
            if got != want:
                part.unlink(missing_ok=True)
                raise RuntimeError(f"OCR model {url} has SHA-256 {got}, models.json expects {want}")
            os.replace(part, dst)
    return out


def _pb_read_varint(buf: bytes, i: int) -> tuple[int, int]:
    val = 0
    shift = 0
    while True:
        b = buf[i]
        i += 1
        val |= (b & 0x7F) << shift
        if not (b & 0x80):
            return val, i
        shift += 7


def _pb_encode_varint(val: int) -> bytes:
    out = bytearray()
    while True:
        b = val & 0x7F
        val >>= 7
        if val:
            out.append(b | 0x80)
        else:
            out.append(b)
            return bytes(out)


def _pb_iter_fields(buf: bytes):
    i = 0
    n = len(buf)
    while i < n:
        start = i
        tag, i = _pb_read_varint(buf, i)
        fnum = tag >> 3
        wt = tag & 7
        if wt == 0:
            v, i = _pb_read_varint(buf, i)
            yield fnum, wt, buf[start:i], v
        elif wt == 1:
            end = i + 8
            yield fnum, wt, buf[start:end], buf[i:end]
            i = end
        elif wt == 2:
            ln, i = _pb_read_varint(buf, i)
            end = i + ln
            yield fnum, wt, buf[start:end], buf[i:end]
            i = end
        elif wt == 5:
            end = i + 4
            yield fnum, wt, buf[start:end], buf[i:end]
            i = end
        else:
            raise ValueError(f"unsupported protobuf wire type {wt}")


def _pb_wrap_bytes(fnum: int, payload: bytes) -> bytes:
    return _pb_encode_varint((fnum << 3) | 2) + _pb_encode_varint(len(payload)) + payload


def _pb_wrap_varint(fnum: int, val: int) -> bytes:
    return _pb_encode_varint((fnum << 3) | 0) + _pb_encode_varint(val)


def _pack_tensor(fields: list, data_type: int, axis: int, data: bytes, scales: list[float]) -> bytes:
    """Rebuilds a TensorProto in the packed form snipglyph_ocr's sgq module unpacks."""
    out = bytearray()
    for fnum, _, raw_f, _ in fields:
        if fnum not in (2, 4, 9, 12):
            out.extend(raw_f)
    out.extend(_pb_wrap_varint(2, data_type))
    if scales:
        out.extend(_pb_wrap_bytes(4, struct.pack(f"<{len(scales)}f", *scales)))
    out.extend(_pb_wrap_bytes(9, data))
    out.extend(_pb_wrap_bytes(12, f"sgq:{axis}".encode("ascii")))
    return bytes(out)


def _split_planes(data: bytes) -> bytes:
    """Puts the low bytes of 16-bit values before their high bytes, which deflate far better apart."""
    return data[0::2] + data[1::2]


def _pack_matrix(fields: list, dims: list[int], vals: tuple) -> bytes:
    """Packs a [K, N] weight as int8, column by column, each scaled by its maximum / 127."""
    scales = []
    q = bytearray()
    for c in range(dims[1]):
        column = vals[c :: dims[1]]
        scale = max(map(abs, column)) / 127 or 1.0
        scales.append(scale)
        q.extend(round(v / scale) & 0xFF for v in column)
    return _pack_tensor(fields, 3, 1, bytes(q), scales)  # TensorProto.INT8


def _pack_convolution(fields: list, dims: list[int], vals: tuple) -> bytes:
    """Packs a weight as int16, each output channel scaled by its root mean square / 128."""
    inner = len(vals) // dims[0]
    scales = []
    q = []
    for start in range(0, len(vals), inner):
        channel = vals[start : start + inner]
        rms = math.sqrt(sum(v * v for v in channel) / inner)
        scale = struct.unpack("<f", struct.pack("<f", rms / 128))[0] or 1.0
        scales.append(scale)
        q.extend(round(v / scale) for v in channel)
    data = _split_planes(struct.pack(f"<{len(q)}h", *q))
    return _pack_tensor(fields, 5, 0, data, scales)  # TensorProto.INT16


def _convert_onnx_tensor(raw: bytes, fixed_point: bool) -> bytes:
    fields = list(_pb_iter_fields(raw))
    dims: list[int] = []
    dtype = None
    float_bytes = bytearray()
    raw_data = None
    for fnum, wt, _, payload in fields:
        if fnum == 1:
            if wt == 0:
                dims.append(payload)
            elif wt == 2:
                j = 0
                while j < len(payload):
                    d, j = _pb_read_varint(payload, j)
                    dims.append(d)
        elif fnum == 2 and wt == 0:
            dtype = payload
        elif fnum == 4:
            float_bytes.extend(payload)
        elif fnum == 9 and wt == 2:
            raw_data = payload

    # 1D biases, BN stats, and LayerNorm epsilons stay FP32.
    if dtype != 1 or len(dims) < 2:
        return raw
    src = raw_data if raw_data is not None else bytes(float_bytes)
    n_elems = len(src) // 4
    if n_elems < 64 or len(src) % 4 != 0:
        return raw
    vals = struct.unpack(f"<{n_elems}f", src)
    max_abs = max((abs(v) for v in vals), default=0.0)
    if not math.isfinite(max_abs) or max_abs > 65504.0:
        return raw
    if fixed_point and len(dims) == 2:
        return _pack_matrix(fields, dims, vals)
    if fixed_point and n_elems >= OCR_CONV_INT16_MIN:
        return _pack_convolution(fields, dims, vals)
    fp16_bytes = struct.pack(f"<{n_elems}e", *vals)
    return _pack_tensor(fields, 10, 0, _split_planes(fp16_bytes), [])  # TensorProto.FLOAT16


def write_gzip(dst: Path, data: bytes) -> None:
    tmp = dst.with_suffix(dst.suffix + ".tmp")
    tmp.write_bytes(gzip.compress(data, compresslevel=9, mtime=0))
    os.replace(tmp, dst)


def convert_onnx(src_path: Path, fixed_point: bool = False) -> bytes:
    """Packs the FP32 weights of an ONNX model as FP16 or, with `fixed_point`, its matrices as
    int8 and its large convolutions as int16, using only stdlib. Over 55 screenshots the packed
    recogniser reads as accurately as FP16; int8 convolutions or an int16 detector change
    0.5-2% of the characters of real ones."""
    raw = src_path.read_bytes()
    model_out = bytearray()
    for fnum, wt, raw_f, payload in _pb_iter_fields(raw):
        if fnum == 7 and wt == 2:
            graph_out = bytearray()
            for gfnum, gwt, graw_f, gpayload in _pb_iter_fields(payload):
                if gfnum == 5 and gwt == 2:
                    graph_out.extend(_pb_wrap_bytes(5, _convert_onnx_tensor(gpayload, fixed_point)))
                else:
                    graph_out.extend(graw_f)
            model_out.extend(_pb_wrap_bytes(7, bytes(graph_out)))
        else:
            model_out.extend(raw_f)
    return bytes(model_out)


def _parse_yaml_scalar(s: str) -> str:
    # Strip ASCII spaces/tabs/newlines only so full-width ideographic space (\u3000) survives.
    s = s.strip(" \t\r\n")
    if len(s) >= 2 and s[0] == "'" and s[-1] == "'":
        return s[1:-1].replace("''", "'")
    if len(s) >= 2 and s[0] == '"' and s[-1] == '"':
        return json.loads(s)
    return s


def pack_ocr_dict(chars: list[str]) -> bytes:
    """Zigzag varints of the difference between neighbouring code points (sgq.rs unpacks them)."""
    out, prev = bytearray(), 0
    for ch in chars:
        delta = ord(ch) - prev
        prev += delta
        v = delta * 2 if delta >= 0 else -delta * 2 - 1
        while v > 127:
            out.append(v & 127 | 128)
            v >>= 7
        out.append(v)
    return bytes(out)


def extract_ocr_dict(rec_yml: Path) -> list[str]:
    """Extracts PostProcess.character_dict from PaddleX inference.yml using only stdlib."""
    lines = rec_yml.read_text(encoding="utf-8").splitlines()
    in_dict = False
    dict_indent = -1
    entries: list[str] = []
    for line in lines:
        stripped = line.lstrip(" ")
        indent = len(line) - len(stripped)
        if not in_dict:
            if stripped == "character_dict:":
                in_dict = True
                dict_indent = indent
            continue
        if not stripped or stripped.startswith("#"):
            continue
        if stripped.startswith("- ") and indent >= dict_indent:
            val = _parse_yaml_scalar(stripped[2:])
            if len(val) != 1:
                raise RuntimeError(f"OCR dictionary entry {val!r} is not one character")
            entries.append(val)
        elif indent <= dict_indent:
            break
    if not entries:
        raise RuntimeError(f"no PostProcess.character_dict entries found in {rec_yml}")
    return entries


def stage_embedded_ocr_models() -> Path:
    """Downloads pinned FP32 PP-OCRv6 models if needed, packs their weights, extracts the
    character dictionary, and stages them gzipped into internal/ocr/embedded/ for Go //go:embed."""
    manifest_path = REPO_ROOT / OCR_ROOT_REL / "models.json"
    out_dir = REPO_ROOT / EMBEDDED_OCR_DIR_REL
    det_dst = out_dir / "det.onnx.gz"
    rec_dst = out_dir / "rec.onnx.gz"
    dict_dst = out_dir / "dict.gz"
    stamp_file = out_dir / ".stamp"
    expected_stamp = hashlib.sha256(
        manifest_path.read_bytes() + OCR_MODEL_FORMAT_VERSION.encode("utf-8")
    ).hexdigest()

    if (
        stamp_file.is_file()
        and stamp_file.read_text(encoding="utf-8").strip() == expected_stamp
        and det_dst.is_file()
        and rec_dst.is_file()
        and dict_dst.is_file()
    ):
        return out_dir

    models_dir = ensure_ocr_models()
    out_dir.mkdir(parents=True, exist_ok=True)
    log("Packing pinned PP-OCRv6 ONNX models & staging internal/ocr/embedded/...")
    write_gzip(det_dst, convert_onnx(models_dir / "det" / "inference.onnx"))
    write_gzip(rec_dst, convert_onnx(models_dir / "rec" / "inference.onnx", fixed_point=True))
    dict_chars = extract_ocr_dict(models_dir / "rec" / "inference.yml")
    write_gzip(dict_dst, pack_ocr_dict(dict_chars))
    stamp_file.write_text(expected_stamp + "\n", encoding="utf-8", newline="\n")
    det_mb = det_dst.stat().st_size / (1024 * 1024)
    rec_mb = rec_dst.stat().st_size / (1024 * 1024)
    log(f"Embedded OCR models ready: det={det_mb:.2f} MiB, rec={rec_mb:.2f} MiB, dict={len(dict_chars)} chars")
    return out_dir


NOLINK_C_SOURCE = r"""/* Stand-in linker for the x86_64-pc-windows-gnu target. rten lists cdylib among its
 * crate types, so Cargo links an unused rten.dll even when building a staticlib; zig cc
 * rejects rustc's .def argument and msvc-hosted Rust has no libgcc.
 * Supports @response_file expansion and ONLY stubs outputs whose filename contains "rten"
 * and ".dll", delegating any other link invocation to sibling zcc.exe. */
#include <ctype.h>
#include <process.h>
#include <stdio.h>
#include <stdlib.h>
#include <string.h>

static int contains_ci(const char *hay, const char *needle) {
    size_t nlen = strlen(needle);
    if (!hay || !nlen) return 0;
    for (const char *p = hay; *p; p++) {
        size_t k = 0;
        while (k < nlen && p[k] && tolower((unsigned char)p[k]) == tolower((unsigned char)needle[k])) k++;
        if (k == nlen) return 1;
    }
    return 0;
}

static void touch(const char *p) {
    if (!p || !*p) return;
    FILE *f = fopen(p, "wb");
    if (f) fclose(f);
}

typedef struct {
    char *out_path;
    char *implib_path;
} LinkInfo;

static void inspect_arg(const char *arg, int *expect_o, LinkInfo *info) {
    if (*expect_o) {
        free(info->out_path);
        info->out_path = _strdup(arg);
        *expect_o = 0;
        return;
    }
    if (strcmp(arg, "-o") == 0) {
        *expect_o = 1;
    } else if (strncmp(arg, "-o", 2) == 0 && arg[2] != '\0') {
        free(info->out_path);
        info->out_path = _strdup(arg + 2);
    } else if (strncmp(arg, "-Wl,--out-implib=", 17) == 0) {
        free(info->implib_path);
        info->implib_path = _strdup(arg + 17);
    } else if (strncmp(arg, "-Wl,--out-implib,", 17) == 0) {
        free(info->implib_path);
        info->implib_path = _strdup(arg + 17);
    }
}

static void parse_rsp(const char *path, int *expect_o, LinkInfo *info) {
    FILE *f = fopen(path, "rb");
    if (!f) return;
    fseek(f, 0, SEEK_END);
    long sz = ftell(f);
    fseek(f, 0, SEEK_SET);
    if (sz <= 0 || sz > (16L << 20)) { fclose(f); return; }
    char *buf = (char *)malloc((size_t)sz + 1);
    if (!buf) { fclose(f); return; }
    size_t n = fread(buf, 1, (size_t)sz, f);
    buf[n] = '\0';
    fclose(f);

    char *tok = (char *)malloc(n + 1);
    if (!tok) { free(buf); return; }
    size_t i = 0;
    while (i < n) {
        while (i < n && (buf[i] == ' ' || buf[i] == '\t' || buf[i] == '\r' || buf[i] == '\n')) i++;
        if (i >= n) break;
        size_t t = 0;
        int in_q = 0;
        while (i < n) {
            char c = buf[i++];
            if (c == '"') { in_q = !in_q; continue; }
            if (!in_q && (c == ' ' || c == '\t' || c == '\r' || c == '\n')) break;
            if (c == '\\' && i < n && (buf[i] == '"' || buf[i] == '\\')) c = buf[i++];
            tok[t++] = c;
        }
        tok[t] = '\0';
        if (t > 0) inspect_arg(tok, expect_o, info);
    }
    free(tok);
    free(buf);
}

int main(int argc, char **argv) {
    LinkInfo info = {0, 0};
    int expect_o = 0;
    for (int i = 1; i < argc; i++) {
        if (argv[i][0] == '@' && argv[i][1] != '\0') {
            parse_rsp(argv[i] + 1, &expect_o, &info);
        } else {
            inspect_arg(argv[i], &expect_o, &info);
        }
    }
    if (info.out_path && contains_ci(info.out_path, "rten") && contains_ci(info.out_path, ".dll")) {
        touch(info.out_path);
        touch(info.implib_path);
        free(info.out_path);
        free(info.implib_path);
        return 0;
    }
    free(info.out_path);
    free(info.implib_path);

    /* Non-rten target: delegate to sibling zcc.exe so nothing is silently stubbed. */
    const char *cc = getenv("CC_x86_64_pc_windows_gnu");
    if (!cc || !*cc) cc = getenv("CC");
    if (!cc || !*cc) cc = "zcc.exe";
    argv[0] = (char *)cc;
    return (int)_spawnvp(_P_WAIT, cc, (const char *const *)argv);
}
"""

NOLINK_SH_SOURCE = """#!/usr/bin/env sh
# Stand-in linker for rten's unused cdylib; expands @rsp and delegates non-rten targets to zcc.
out_path=""
implib_path=""
expect_o=0
inspect_arg() {
  if [ "$expect_o" = "1" ]; then
    out_path="$1"
    expect_o=0
    return
  fi
  case "$1" in
    -o) expect_o=1 ;;
    -o?*) out_path="${1#-o}" ;;
    -Wl,--out-implib=*) implib_path="${1#-Wl,--out-implib=}" ;;
    -Wl,--out-implib,*) implib_path="${1#-Wl,--out-implib,}" ;;
  esac
}
for a in "$@"; do
  case "$a" in
    @?*)
      rsp="${a#@}"
      if [ -f "$rsp" ]; then
        while IFS= read -r line || [ -n "$line" ]; do
          line="${line#\\"}"
          line="${line%\\"}"
          [ -n "$line" ] && inspect_arg "$line"
        done < "$rsp"
      fi
      ;;
    *) inspect_arg "$a" ;;
  esac
done
case "$out_path" in
  *rten*.dll|*RTEN*.dll|*rten*.DLL)
    [ -n "$out_path" ] && : > "$out_path"
    [ -n "$implib_path" ] && : > "$implib_path"
    exit 0
    ;;
esac
exec "${CC_x86_64_pc_windows_gnu:-${CC:-zcc}}" "$@"
"""


def ensure_nolink_linker(toolchain: dict[str, str]) -> Path:
    """Builds (once per source change) the stand-in linker Cargo uses for the gnu target."""
    shim_dir = Path(toolchain["SHIM_DIR"])
    src = NOLINK_C_SOURCE if os.name == "nt" else NOLINK_SH_SOURCE
    out = shim_dir / ("nolink.exe" if os.name == "nt" else "nolink")
    stamp = shim_dir / "nolink.stamp"
    digest = hashlib.sha256(src.encode("utf-8")).hexdigest()
    if out.is_file() and stamp.is_file() and stamp.read_text(encoding="utf-8").strip() == digest:
        return out
    if os.name == "nt":
        with tempfile.TemporaryDirectory(dir=str(resolve_temp_base()), prefix="sg_nolink_") as tmp:
            c_file = Path(tmp) / "nolink.c"
            c_file.write_text(src, encoding="utf-8")
            staged = Path(tmp) / "nolink.exe"
            run_cmd([toolchain["ZIG_EXE"], "cc", "-target", "x86_64-windows-gnu", "-s", "-o", str(staged), str(c_file)])
            os.replace(staged, out)
    else:
        out.write_text(src, encoding="utf-8", newline="\n")
        out.chmod(out.stat().st_mode | stat.S_IXUSR | stat.S_IXGRP | stat.S_IXOTH)
    stamp.write_text(digest + "\n", encoding="utf-8", newline="\n")
    return out


def cargo_env(*rust_flags: str) -> dict[str, str]:
    """The environment for cargo, with flags that cut the builder's folders from the source paths in panic messages."""
    env = os.environ.copy()
    registry = Path(env.get("CARGO_HOME") or Path.home() / ".cargo") / "registry" / "src"
    # rustc applies the last prefix that matches.
    prefixes = [REPO_ROOT / "native", registry, registry / CARGO_REGISTRY_DIR]
    encoded = env.get("CARGO_ENCODED_RUSTFLAGS")
    flags = encoded.split("\x1f") if encoded else env.get("RUSTFLAGS", "").split()
    flags += [*rust_flags, *(f"--remap-path-prefix={prefix}=" for prefix in prefixes)]
    env["CARGO_ENCODED_RUSTFLAGS"] = "\x1f".join(flags)
    return env


def build_native_archive(toolchain: dict[str, str], profile: str) -> Path:
    static_lib = REPO_ROOT / STATIC_LIB_REL
    kind = "Fat-LTO" if profile == NATIVE_RELEASE_PROFILE else "Thin-LTO 16-CGU, all cores"
    log(f"Building Rust static archive libsnipglyph_native.a ({NATIVE_TARGET}, {kind}, profile {profile})...")
    native_root = REPO_ROOT / NATIVE_ROOT_REL
    env = cargo_env()
    env["CARGO_TARGET_X86_64_PC_WINDOWS_GNU_LINKER"] = str(ensure_nolink_linker(toolchain))
    run_cmd(["cargo", "build", "--profile", profile, "--target", NATIVE_TARGET], cwd=native_root, env=env)
    cargo_lib = native_root / "target" / NATIVE_TARGET / profile / "libsnipglyph_native.a"
    if not cargo_lib.is_file():
        raise FileNotFoundError(f"Expected Rust static library not produced: {cargo_lib}")

    # Strip a copy and link that, leaving Cargo's own output as Cargo wrote it: Cargo keeps
    # each profile's archive up to date by itself, and switching profiles costs nothing.
    static_lib.parent.mkdir(parents=True, exist_ok=True)
    mark = REPO_ROOT / NATIVE_PROFILE_MARK_REL
    mark.unlink(missing_ok=True)
    staging = static_lib.with_name(static_lib.name + ".tmp")
    shutil.copyfile(cargo_lib, staging)

    objcopy = find_llvm_objcopy()
    if objcopy:
        strip_rust_objects(staging, toolchain, objcopy)
    else:
        print(
            "WARNING: llvm-objcopy not found (install via `rustup component add llvm-tools-preview`); "
            "skipping .llvmbc/.llvmcmd strip.",
            file=sys.stderr,
        )

    os.replace(staging, static_lib)
    mark.write_text(profile, encoding="utf-8")
    write_native_archive_stamp(static_lib)
    size_mb = static_lib.stat().st_size / (1024 * 1024)
    log(f"Native static archive ready: {static_lib} ({size_mb:.2f} MB, profile {profile})")
    return static_lib


def write_response_file(path: Path, items: list[str]) -> str:
    """Writes items one per line, quoted with forward slashes, for an LLVM tool's @file."""
    path.write_text("\n".join('"' + s.replace("\\", "/") + '"' for s in items), encoding="utf-8")
    return "@" + str(path)


def strip_rust_objects(archive: Path, toolchain: dict[str, str], objcopy: Path) -> None:
    """Strips debug info, embedded bitcode (.llvmbc/.llvmcmd) and linker directives (.drectve)
    from the archive's Rust objects in place. The archive's other members (C objects, import
    entries) are left alone; objcopy can't read some of them.

    A thin-LTO archive holds thousands of Rust objects, so this works in bulk: one extraction,
    the objects split over every core for llvm-strip (which takes many files per run), and one
    replacement, rather than a process per object and a rewrite of the archive per batch."""
    ar_bin = toolchain["AR"]
    members_raw = subprocess.check_output([ar_bin, "t", str(archive)], text=True)
    rcgu_objs = [line.strip() for line in members_raw.splitlines() if line.strip().endswith(".rcgu.o")]
    if not rcgu_objs:
        return
    flags = ["--strip-debug", "--remove-section=.llvmbc", "--remove-section=.llvmcmd", "--remove-section=.drectve"]
    workers = max(1, os.cpu_count() or 8)
    with tempfile.TemporaryDirectory(dir=str(resolve_temp_base()), prefix="sg_ar_strip_") as strip_tmp:
        tmp_dir = Path(strip_tmp)
        obj_dir = tmp_dir / "obj"
        obj_dir.mkdir()
        run_cmd([ar_bin, "x", str(archive), write_response_file(tmp_dir / "extract.rsp", rcgu_objs)], cwd=obj_dir)
        obj_paths = [str(obj_dir / name) for name in rcgu_objs]

        llvm_strip = objcopy.with_name("llvm-strip" + objcopy.suffix)
        if llvm_strip.is_file():
            chunks = [obj_paths[i::workers] for i in range(workers) if obj_paths[i::workers]]

            def strip_chunk(i: int) -> None:
                run_cmd([str(llvm_strip), *flags, write_response_file(tmp_dir / f"strip{i}.rsp", chunks[i])])

            jobs = range(len(chunks))
        else:

            def strip_chunk(i: int) -> None:
                run_cmd([str(objcopy), *flags, obj_paths[i]])

            jobs = range(len(obj_paths))
        with ThreadPoolExecutor(max_workers=workers) as pool:
            for _ in pool.map(strip_chunk, jobs):
                pass

        # `ar rs` replaces objects and writes the symbol index in a single pass,
        # avoiding a full second read+rewrite of the 100+ MB archive by ranlib.
        run_cmd([ar_bin, "rs", str(archive), write_response_file(tmp_dir / "replace.rsp", obj_paths)])


def is_idx_binary_stale(out_idx: Path) -> bool:
    if not out_idx.is_file():
        return True
    if os.environ.get("CI"):
        return False
    out_mtime = out_idx.stat().st_mtime
    idx_root = REPO_ROOT / "native" / "snipglyph_idx"
    if not idx_root.is_dir():
        return False
    watched = [
        idx_root / "Cargo.toml",
        idx_root / "Cargo.lock",
        *list((idx_root / "src").rglob("*.rs")),
    ]
    return any(p.is_file() and p.stat().st_mtime > out_mtime for p in watched)


def build_idx_binary(out_idx: Path, toolchain: dict[str, str]) -> Path:
    idx_root = REPO_ROOT / "native" / "snipglyph_idx"
    if not idx_root.is_dir():
        raise FileNotFoundError(f"Index service crate missing: {idx_root}")
    log(f"Building Rust index service bin/snipglyph-idx.exe ({IDX_TARGET})...")
    if IDX_TARGET == "x86_64-pc-windows-msvc":
        env = cargo_env("-Ctarget-feature=+crt-static")
    else:
        env = cargo_env()
        env["CARGO_TARGET_X86_64_PC_WINDOWS_GNU_LINKER"] = toolchain["CC"]
    run_cmd(["cargo", "build", "--release", "--target", IDX_TARGET], cwd=idx_root, env=env)
    built = REPO_ROOT / IDX_BIN_REL
    if not built.is_file():
        raise FileNotFoundError(f"Expected index binary not produced: {built}")
    out_idx.parent.mkdir(parents=True, exist_ok=True)
    # The running SnipGlyphIndex service locks bin/snipglyph-idx.exe; park it outside
    # bin/ and replace in place (the service picks up the new binary on its next start).
    evict_output_binary(out_idx)
    shutil.copy2(built, out_idx)
    imported = verify_pe_binary(out_idx)
    size_mb = out_idx.stat().st_size / (1024 * 1024)
    log(f"Index service ready: {out_idx} ({size_mb:.2f} MB, {len(imported)} system DLLs)")
    return out_idx


def _absolute_offsets(exe: bytes) -> bytes:
    """Stores the offsets of x64 calls, jumps and RIP-relative operands as big-endian absolute
    targets, so that every use of an address compresses as the same bytes."""
    out, size, i = bytearray(exe), len(exe), 0
    while i + 8 < size:
        op = exe[i]
        if op in (0xE8, 0xE9):
            end = i + 5
        elif op in (0x89, 0x8B, 0x8D, 0xFF) and exe[i + 1] & 0xC7 == 5:
            end = i + 6
        else:
            i += 1
            continue
        field = exe[end - 4 : end]
        v = int.from_bytes(field, "little", signed=True)
        if -end <= v < size:
            field = (v + end if v < size - end else v - size).to_bytes(4, "big", signed=True)
        else:
            # Keeps the mapping reversible: a field that looks converted moves to a free value.
            while -end <= (v := int.from_bytes(field, "big", signed=True)) < size:
                field = (v - end if v >= 0 else v + size).to_bytes(4, "little", signed=True)
        out[end - 4 : end] = field
        i = end
    return bytes(out)


def pack_exe(exe: bytes) -> bytes:
    """Size, CRC-32 and raw LZMA stream that internal/filesearch/unpack_exe.go unpacks."""
    lzma1 = {
        "id": lzma.FILTER_LZMA1,
        "preset": 9 | lzma.PRESET_EXTREME,
        "lc": 4,
        "lp": 0,
        "pb": 2,
        "nice_len": 273,
        "depth": 1000,
    }
    stream = lzma.compress(_absolute_offsets(exe), format=lzma.FORMAT_RAW, filters=[lzma1])
    return struct.pack("<II", len(exe), zlib.crc32(exe)) + stream


def stage_embedded_idx(idx_exe: Path) -> Path:
    if not idx_exe.is_file():
        raise FileNotFoundError(f"Index service binary missing for embed: {idx_exe}")
    raw = idx_exe.read_bytes()
    packed = pack_exe(raw)
    dst = REPO_ROOT / EMBEDDED_IDX_REL
    dst.parent.mkdir(parents=True, exist_ok=True)
    if not dst.is_file() or dst.read_bytes() != packed:
        dst.write_bytes(packed)
    log(
        f"Embedded index service staged: {dst.relative_to(REPO_ROOT)} "
        f"({len(packed) / 1024:.1f} KB, {len(packed) / len(raw) * 100:.1f}% of {len(raw) / 1024:.1f} KB)"
    )
    return dst


def parse_semver_tag(raw_tag: str) -> dict[str, str]:
    cleaned = raw_tag.strip()
    m = SEMVER_RE.match(cleaned)
    if not m:
        raise ValueError(f"Tag '{raw_tag}' must follow SemVer (e.g. v0.3.0 or v0.3.0-rc.1)")
    maj, minor, pat = m.group("maj"), m.group("min"), m.group("pat")
    pre = m.group("pre") or ""
    tag = cleaned if cleaned.startswith("v") else f"v{cleaned}"
    semver = f"{maj}.{minor}.{pat}{pre}"
    pe_fixed = f"{maj}.{minor}.{pat}.0"
    is_pre = "true" if pre else "false"
    return {
        "tag": tag,
        "semver": semver,
        "pe_fixed": pe_fixed,
        "prerelease": is_pre,
    }


def stamp_winres(raw_tag: str) -> None:
    meta = parse_semver_tag(raw_tag)
    winres_path = REPO_ROOT / "winres" / "winres.json"
    data = json.loads(winres_path.read_text(encoding="utf-8"))
    ver_node = data["RT_VERSION"]["#1"]["0000"]
    ver_node["fixed"]["file_version"] = meta["pe_fixed"]
    ver_node["fixed"]["product_version"] = meta["pe_fixed"]
    ver_node["info"]["0409"]["FileVersion"] = meta["semver"]
    ver_node["info"]["0409"]["ProductVersion"] = meta["semver"]
    winres_path.write_text(json.dumps(data, indent=2, ensure_ascii=False) + "\n", encoding="utf-8")

    log(f"Stamping Windows PE version resource ({meta['semver']} / {meta['pe_fixed']})...")
    run_cmd(
        [
            "go",
            "run",
            "github.com/tc-hib/go-winres@v0.3.3",
            "make",
            "--in",
            "winres/winres.json",
            "--out",
            "cmd/snipglyph/rsrc",
            "--arch",
            "amd64",
        ],
        cwd=REPO_ROOT,
    )


def verify_pe_binary(exe_path: Path) -> list[str]:
    data = exe_path.read_bytes()
    if len(data) < 0x100 or data[:2] != b"MZ":
        raise RuntimeError(f"{exe_path} is not a valid DOS/PE executable")

    (pe_off,) = struct.unpack_from("<I", data, 0x3C)
    if data[pe_off : pe_off + 4] != b"PE\x00\x00":
        raise RuntimeError(f"{exe_path} has an invalid PE signature")

    (_, num_sections, _, _, _, opt_size, _) = struct.unpack_from("<HHIIIHH", data, pe_off + 4)
    opt_off = pe_off + 24
    (magic,) = struct.unpack_from("<H", data, opt_off)
    if magic != 0x20B:
        raise RuntimeError(f"Expected PE32+ (0x20B) x64 binary, got {magic:#x}")

    (subsys,) = struct.unpack_from("<H", data, opt_off + 68)
    if subsys != 2:
        raise RuntimeError(f"Expected PE Subsystem 2 (IMAGE_SUBSYSTEM_WINDOWS_GUI), got {subsys}")

    # Parse PE32+ sections (verifying zero residual `.debug_*` DWARF sections) and DataDirectory[1] (Import Directory).
    sec_table_off = opt_off + opt_size
    sections: list[tuple[int, int, int, int]] = []
    debug_sections: list[str] = []
    for idx in range(num_sections):
        so = sec_table_off + idx * 40
        sec_name = data[so : so + 8].rstrip(b"\x00").decode("ascii", errors="replace")
        if sec_name.startswith(".debug"):
            debug_sections.append(sec_name)
        vsize, va, raw_sz, raw_ptr = struct.unpack_from("<IIII", data, so + 8)
        sections.append((va, max(vsize, raw_sz), raw_ptr, raw_sz))

    if debug_sections:
        raise RuntimeError(
            f"Unstripped DWARF debug sections found in {exe_path.name}: {', '.join(debug_sections)}"
        )

    def rva_to_offset(rva: int) -> int:
        for va, span, raw_ptr, _ in sections:
            if va <= rva < va + span:
                return raw_ptr + (rva - va)
        return -1

    import_rva, import_size = struct.unpack_from("<II", data, opt_off + 112 + 8)
    imported_dlls: list[str] = []
    if import_rva > 0 and import_size > 0:
        imp_off = rva_to_offset(import_rva)
        while 0 <= imp_off <= len(data) - 20:
            _, _, _, name_rva, first_thunk = struct.unpack_from("<IIIII", data, imp_off)
            if name_rva == 0 and first_thunk == 0:
                break
            if name_rva > 0:
                name_off = rva_to_offset(name_rva)
                if 0 <= name_off < len(data):
                    end = data.find(b"\x00", name_off)
                    if end == -1:
                        end = len(data)
                    imported_dlls.append(data[name_off:end].decode("ascii", errors="replace"))
            imp_off += 20

    forbidden = [dll for dll in imported_dlls if FORBIDDEN_DLL_RE.search(dll)]
    if forbidden:
        raise RuntimeError(
            f"Unexpected external runtime DLL imports detected in {exe_path.name}: {', '.join(forbidden)}"
        )
    return imported_dlls


def stop_running_instance() -> None:
    if os.name != "nt":
        return
    subprocess.run(
        ["taskkill", "/F", "/IM", "snipglyph.exe"],
        stdout=subprocess.DEVNULL,
        stderr=subprocess.DEVNULL,
    )
    time.sleep(0.3)


def start_detached_instance(exe_path: Path) -> None:
    if os.name != "nt":
        return
    creation_flags = (
        getattr(subprocess, "DETACHED_PROCESS", 0x00000008)
        | getattr(subprocess, "CREATE_NEW_PROCESS_GROUP", 0x00000200)
        | getattr(subprocess, "CREATE_BREAKAWAY_FROM_JOB", 0x01000000)
    )
    try:
        subprocess.Popen(
            [str(exe_path)],
            cwd=str(REPO_ROOT),
            stdin=subprocess.DEVNULL,
            stdout=subprocess.DEVNULL,
            stderr=subprocess.DEVNULL,
            close_fds=True,
            creationflags=creation_flags,
        )
    except PermissionError:
        fallback_flags = (
            getattr(subprocess, "DETACHED_PROCESS", 0x00000008)
            | getattr(subprocess, "CREATE_NEW_PROCESS_GROUP", 0x00000200)
        )
        subprocess.Popen(
            [str(exe_path)],
            cwd=str(REPO_ROOT),
            stdin=subprocess.DEVNULL,
            stdout=subprocess.DEVNULL,
            stderr=subprocess.DEVNULL,
            close_fds=True,
            creationflags=fallback_flags,
        )
    log("Hot-reloaded snipglyph.exe on desktop.")


def sha256_file(path: Path) -> str:
    h = hashlib.sha256()
    with open(path, "rb") as f:
        while chunk := f.read(1024 * 1024):
            h.update(chunk)
    return h.hexdigest()


def package_release(exe_path: Path, raw_tag: str, dist_dir: Path) -> Path:
    meta = parse_semver_tag(raw_tag)
    tag = meta["tag"]
    if dist_dir.exists():
        shutil.rmtree(dist_dir)
    dist_dir.mkdir(parents=True, exist_ok=True)

    standalone_name = f"SnipGlyph-{tag}-windows-amd64.exe"
    std_zip_name = f"SnipGlyph-{tag}-windows-amd64.zip"
    port_zip_name = f"SnipGlyph-{tag}-windows-amd64-portable.zip"

    # 1. Standalone single-file executable
    shutil.copy2(exe_path, dist_dir / standalone_name)

    # 2. Standard ZIP archive (snipglyph-idx.exe is embedded inside SnipGlyph.exe)
    with zipfile.ZipFile(dist_dir / std_zip_name, "w", compression=zipfile.ZIP_DEFLATED, compresslevel=9) as zf:
        zf.write(exe_path, arcname="SnipGlyph.exe")
        for doc in ("README.md", "README.en.md", "LICENSE"):
            doc_path = REPO_ROOT / doc
            if doc_path.is_file():
                zf.write(doc_path, arcname=doc)

    # 3. Portable ZIP archive (with `portable.txt` marker activating .\data\ storage)
    portable_marker = (
        f"SnipGlyph Portable Mode ({tag})\r\n"
        "Configuration, SQLite databases, and logs are stored in .\\data\\\r\n"
    )
    with zipfile.ZipFile(dist_dir / port_zip_name, "w", compression=zipfile.ZIP_DEFLATED, compresslevel=9) as zf:
        zf.write(exe_path, arcname="SnipGlyph.exe")
        zf.writestr("portable.txt", portable_marker)
        for doc in ("README.md", "README.en.md", "LICENSE"):
            doc_path = REPO_ROOT / doc
            if doc_path.is_file():
                zf.write(doc_path, arcname=doc)

    # 4. SHA256SUMS.txt & one-click download release notes markdown
    repo = os.environ.get("GITHUB_REPOSITORY") or "Aliothmoon/SnipGlyph"
    dl_base = f"https://github.com/{repo}/releases/download/{tag}"

    assets = [
        (
            standalone_name,
            "单文件直装版 (.exe)",
            "双击即用，配置与数据库存放于 `%APPDATA%\\SnipGlyph` 与 `%LOCALAPPDATA%\\SnipGlyph`",
        ),
        (
            std_zip_name,
            "标准压缩包 (.zip)",
            "压缩体积更小（含 `SnipGlyph.exe` 与中英说明文档），解压后与单文件版一致",
        ),
        (
            port_zip_name,
            "绿色便携版 (-portable.zip)",
            "内置 `portable.txt`，所有配置、贴图/剪贴板数据库与日志均保存在程序同级 `.\\data\\`，不写系统 `AppData`",
        ),
    ]
    sum_lines: list[str] = []
    md_rows: list[str] = []
    sizes_mb: dict[str, float] = {}
    for name, label, desc in assets:
        fp = dist_dir / name
        digest = sha256_file(fp)
        size_mb = fp.stat().st_size / (1024 * 1024)
        sizes_mb[name] = size_mb
        sum_lines.append(f"{digest}  {name}")
        md_rows.append(f"| [{label}]({dl_base}/{name}) | {size_mb:.2f} MB | {desc} | `{digest}` |")

    (dist_dir / "SHA256SUMS.txt").write_text("\n".join(sum_lines) + "\n", encoding="utf-8", newline="\n")

    notes_md = "\n".join(
        [
            "<!-- downloads:start -->",
            "",
            f"**[下载 SnipGlyph {tag}（单文件直装版 .exe）]({dl_base}/{standalone_name})**：Windows 10/11 x64 双击即用，零外部运行库并已内嵌全盘索引服务，不确定选哪个就下这个",
            "",
            "<details>",
            f"<summary>其他安装包与 SHA-256 校验：标准 ZIP（{sizes_mb[std_zip_name]:.2f} MB）· 绿色便携版（portable.zip）</summary>",
            "",
            "| 安装包 | 大小 | 说明 | SHA-256 |",
            "| :--- | :---: | :--- | :--- |",
            *md_rows,
            "",
            f"校验文件：[SHA256SUMS.txt]({dl_base}/SHA256SUMS.txt)",
            "",
            "</details>",
            "",
            "[已有 Mirror酱 CDK？前往 Mirror酱 高速下载](https://mirrorchyan.com/zh/projects?rid=SnipGlyph&os=win&arch=x64&source=snipglyph-gh-release)",
            "",
            "<!-- downloads:end -->",
            "",
        ]
    )
    notes_file = dist_dir / "release-notes.md"
    notes_file.write_text(notes_md, encoding="utf-8", newline="\n")
    log(f"Packaged release artifacts into {dist_dir}")
    return notes_file


def main() -> int:
    parser = argparse.ArgumentParser(description="SnipGlyph cross-platform build & release tool")
    parser.add_argument("--version", default="", help="Version string injected into main.version (default: dev)")
    parser.add_argument("--zig-dir", default="", help="Directory containing zig executable")
    parser.add_argument("--shim-dir", default="", help="Directory to store/read Zig CGO compiler shims")
    parser.add_argument("--cache-dir", default="", help="ZIG_GLOBAL_CACHE_DIR path")
    parser.add_argument("--local-cache-dir", default="", help="ZIG_LOCAL_CACHE_DIR path")
    parser.add_argument("--export-github-env", action="store_true", help="Export CGO/Zig vars to GITHUB_ENV & GITHUB_PATH")
    parser.add_argument("--setup-only", action="store_true", help="Only setup Zig CGO shims/environment and exit")
    parser.add_argument("--parse-tag", default="", help="Validate SemVer tag and emit metadata to GITHUB_OUTPUT / stdout")
    parser.add_argument("--stamp-winres", default="", help="Stamp tag version into winres.json and regenerate .syso")
    parser.add_argument("--rebuild-native", action="store_true", help="Force rebuild of Rust libsnipglyph_native.a")
    parser.add_argument(
        "--fast-native",
        action="store_true",
        help="Build the Rust engine with the parallel Thin-LTO profile (already the default for local builds)",
    )
    parser.add_argument(
        "--release-native",
        action="store_true",
        help="Build the Rust engine with the Fat-LTO release profile (default for --package-release)",
    )
    parser.add_argument("--native-only", action="store_true", help="Stop after ensuring libsnipglyph_native.a is built")
    parser.add_argument("--stage-ocr-models", action="store_true", help="Download and pack the OCR models into internal/ocr/embedded/ and exit")
    parser.add_argument("--idx-only", action="store_true", help="Build only bin/snipglyph-idx.exe and exit")
    parser.add_argument("--no-pgo", action="store_true", help="Disable Profile-Guided Optimization (-pgo=off)")
    parser.add_argument("--out", default="", help="Output executable path (default: bin/snipglyph.exe)")
    parser.add_argument("--hot-reload", action="store_true", help="Restart running snipglyph.exe after build (Windows)")
    parser.add_argument("--package-release", default="", help="Package release archives & SHA256SUMS for given tag")
    parser.add_argument("--dist-dir", default="dist", help="Output directory for --package-release (default: dist)")
    args = parser.parse_args()

    if args.parse_tag:
        meta = parse_semver_tag(args.parse_tag)
        gh_out = os.environ.get("GITHUB_OUTPUT")
        if gh_out:
            with open(gh_out, "a", encoding="utf-8") as f:
                for k, v in meta.items():
                    f.write(f"{k}={v}\n")
        log(f"Parsed release tag: {json.dumps(meta)}")
        return 0

    if args.stage_ocr_models:
        stage_embedded_ocr_models()
        return 0

    toolchain = ensure_zig_shims(
        zig_dir_arg=args.zig_dir,
        shim_dir_arg=args.shim_dir,
        cache_dir_arg=args.cache_dir,
        local_cache_dir_arg=args.local_cache_dir,
        export_github_env=args.export_github_env,
    )
    ensure_nolink_linker(toolchain)
    if args.setup_only:
        log(f"Zig CGO toolchain configured: CC={toolchain['CC']}")
        return 0

    if args.stamp_winres:
        stamp_winres(args.stamp_winres)

    purge_stale_binaries(REPO_ROOT / "bin")

    static_lib = REPO_ROOT / STATIC_LIB_REL
    profile = native_profile(release=(args.release_native or bool(args.package_release)) and not args.fast_native)
    if args.rebuild_native or is_native_archive_stale(static_lib, profile):
        build_native_archive(toolchain, profile)
    write_native_archive_stamp(static_lib)

    out_idx = REPO_ROOT / "bin" / "snipglyph-idx.exe"
    if args.idx_only:
        build_idx_binary(out_idx, toolchain)
        return 0

    if args.native_only:
        stage_embedded_ocr_models()
        return 0

    stage_embedded_ocr_models()

    if args.rebuild_native or is_idx_binary_stale(out_idx):
        build_idx_binary(out_idx, toolchain)
    stage_embedded_idx(out_idx)

    version = args.version or os.environ.get("SNIPGLYPH_VERSION") or "dev"
    out_exe = Path(args.out) if args.out else (REPO_ROOT / "bin" / "snipglyph.exe")
    if not out_exe.is_absolute():
        out_exe = (REPO_ROOT / out_exe).resolve()
    out_exe.parent.mkdir(parents=True, exist_ok=True)

    if args.hot_reload:
        stop_running_instance()

    stale_dll = out_exe.parent / "snipglyph_native.dll"
    if stale_dll.exists():
        stale_dll.unlink()

    pgo_flag = "-pgo=off" if args.no_pgo else "-pgo=auto"
    ldflags = (
        f"-H=windowsgui -s -w -funcalign=16 -X main.version={version} "
        "-extldflags=-Wl,--subsystem,windows,--gc-sections,-S"
    )

    log(f"Linking single-executable {out_exe} (version={version}, {pgo_flag}, WINDOWS_GUI)...")
    # Link outside bin/ first so a failed build never removes the working binary, then
    # swap it in place (a running copy is parked outside bin/ rather than left as "<exe>~").
    build_out = STALE_BIN_DIR.parent / "build-out" / out_exe.name
    build_out.parent.mkdir(parents=True, exist_ok=True)
    run_cmd(
        [
            "go",
            "build",
            pgo_flag,
            "-tags=embedidx",
            "-trimpath",
            *(f"-gcflags={pkg}=-l" for pkg in GO_COLD_PACKAGES),
            f"-ldflags={ldflags}",
            "-o",
            str(build_out),
            "./cmd/snipglyph",
        ],
        cwd=REPO_ROOT,
    )
    evict_output_binary(out_exe)
    shutil.move(str(build_out), str(out_exe))

    imported_dlls = verify_pe_binary(out_exe)
    size_mb = out_exe.stat().st_size / (1024 * 1024)
    log(
        f"Built {out_exe} ({size_mb:.2f} MB, version={version}, "
        f"WINDOWS_GUI & DWARF-free verified, {len(imported_dlls)} system DLLs, zero external runtime DLLs)"
    )

    if args.package_release:
        dist_dir = Path(args.dist_dir)
        if not dist_dir.is_absolute():
            dist_dir = (REPO_ROOT / dist_dir).resolve()
        notes_file = package_release(out_exe, args.package_release, dist_dir)
        gh_out = os.environ.get("GITHUB_OUTPUT")
        if gh_out:
            with open(gh_out, "a", encoding="utf-8") as f:
                f.write(f"notes_path={notes_file}\n")

    if args.hot_reload:
        start_detached_instance(out_exe)

    return 0


if __name__ == "__main__":
    try:
        raise SystemExit(main())
    except Exception as exc:
        print(f"ERROR: {exc}", file=sys.stderr)
        raise SystemExit(1)
