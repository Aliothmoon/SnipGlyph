# Source to build the benchmark like build.py builds libsnipglyph_native.a:
# x86_64-pc-windows-gnu with zig as the C/C++ compiler and archiver.
Z=/f/Environment/zig
export CC_x86_64_pc_windows_gnu=$Z/zcc.exe
export CXX_x86_64_pc_windows_gnu=$Z/zcxx.exe
export AR_x86_64_pc_windows_gnu=$Z/ar.exe
export RANLIB_x86_64_pc_windows_gnu=$Z/ranlib.exe
export CC=$Z/zcc.exe CXX=$Z/zcxx.exe
export ZIG_GLOBAL_CACHE_DIR=$Z/cache ZIG_LOCAL_CACHE_DIR=$Z/local-cache
export GOOS=windows GOARCH=amd64 CGO_ENABLED=1 CGO_CFLAGS="-O2 -g0" CGO_CXXFLAGS="-O2 -g0"
export PATH=$Z:$PATH
# rten lists cdylib among its crate types, so Cargo links rten.dll even for a
# staticlib. zig cc rejects rustc's .def argument and the msvc-hosted gnu target
# has no libgcc, so a stand-in linker writes an empty, never-used DLL.
export CARGO_TARGET_X86_64_PC_WINDOWS_GNU_LINKER=$(cd "$(dirname "${BASH_SOURCE[0]}")" && pwd)/tools-shim/nolink.exe
export NCNN_LIB_DIR=$(cd "$(dirname "${BASH_SOURCE[0]}")/.." && pwd)/third_party/ncnn-build/src
