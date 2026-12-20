#!/usr/bin/env bash
# Builds the Rust benchmark engine and the Go harness the way build.py builds
# SnipGlyph: x86_64-pc-windows-gnu with zig, stripped archive, cgo link.
#   tools/ocrbench/build.sh [cargo features, e.g. "rten,tract,ort"]
set -euo pipefail
here=$(cd "$(dirname "${BASH_SOURCE[0]}")" && pwd)
repo=$(cd "$here/../.." && pwd)
source "$here/native/env.sh"
features=${1:-rten,tract}
(cd "$here/native" && cargo build --release --target x86_64-pc-windows-gnu --no-default-features --features "$features")
python -I "$here/scripts/strip_lib.py"
unset CARGO_TARGET_X86_64_PC_WINDOWS_GNU_LINKER
# cgo does not hash archives named in LDFLAGS, so stamp the binary with the
# archive's hash to force a relink whenever the Rust side changes.
stamp=$(sha256sum "$here/native/target/link/libocrbench_native.a" | cut -c1-16)
cd "$repo"
go build -tags ocrbench -ldflags "-X main.libStamp=$stamp-$features" -o "$here/out/ocrbench.exe" ./tools/ocrbench
echo "built $here/out/ocrbench.exe ($features, $stamp)"
