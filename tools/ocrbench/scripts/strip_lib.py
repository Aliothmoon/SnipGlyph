"""Copy the benchmark's Rust archive to native/target/link/ and strip it the
way build.py strips libsnipglyph_native.a (debug info, bitcode and .drectve),
which cgo needs before it will link the archive.

    python -I tools/ocrbench/scripts/strip_lib.py
"""

import shutil
import sys
from pathlib import Path

REPO = Path(__file__).resolve().parents[3]
sys.path.insert(0, str(REPO))
import build  # noqa: E402

NATIVE = REPO / "tools" / "ocrbench" / "native" / "target"
src = NATIVE / "x86_64-pc-windows-gnu" / "release" / "libocrbench_native.a"
dst = NATIVE / "link" / "libocrbench_native.a"
dst.parent.mkdir(parents=True, exist_ok=True)
tmp = dst.with_name(dst.name + ".tmp")
shutil.copyfile(src, tmp)
zig = Path(r"F:\Environment\zig")
objcopy = build.find_llvm_objcopy()
if objcopy is None:
    sys.exit("llvm-objcopy not found: rustup component add llvm-tools-preview")
build.strip_rust_objects(tmp, {"AR": str(zig / "ar.exe"), "RANLIB": str(zig / "ranlib.exe")}, objcopy)
tmp.replace(dst)
print(f"{dst} ({dst.stat().st_size / (1 << 20):.1f} MB)")
