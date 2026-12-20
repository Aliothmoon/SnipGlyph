#!/usr/bin/env bash
# Builds ncnn (CPU only, static, built-in OpenMP emulation) with zig for
# x86_64-windows-gnu, and converts the PP-OCRv6 ONNX models with pnnx.
#   tools/ocrbench/scripts/build_ncnn.sh
# Expects third_party/ncnn-dl (ncnn-20261020-full-source.zip unpacked) and
# third_party/pnnx-dl (pnnx-20261020-windows.zip unpacked).
set -euo pipefail
here=$(cd "$(dirname "${BASH_SOURCE[0]}")/.." && pwd)
src=$here/third_party/ncnn-dl
build=$here/third_party/ncnn-build
Z=/f/Environment/zig
export ZIG_GLOBAL_CACHE_DIR=$Z/cache ZIG_LOCAL_CACHE_DIR=$Z/local-cache

python -I "$here/scripts/patch_ncnn.py" "$src"
if [ ! -f "$build/src/libncnn.a" ]; then
  cmake -S "$src" -B "$build" -G Ninja \
    -DCMAKE_BUILD_TYPE=Release \
    -DCMAKE_C_COMPILER="$Z/zcc.exe" -DCMAKE_CXX_COMPILER="$Z/zcxx.exe" \
    -DCMAKE_AR="$Z/ar.exe" -DCMAKE_RANLIB="$Z/ranlib.exe" \
    -DNCNN_SHARED_LIB=OFF -DNCNN_VULKAN=OFF \
    -DNCNN_OPENMP=ON -DNCNN_SIMPLEOMP=ON \
    -DNCNN_BUILD_TOOLS=OFF -DNCNN_BUILD_EXAMPLES=OFF -DNCNN_BUILD_BENCHMARK=OFF -DNCNN_BUILD_TESTS=OFF \
    -DNCNN_PYTHON=OFF
  cmake --build "$build" --parallel
fi
ls -la "$build/src/libncnn.a"

pnnx=$here/third_party/pnnx-dl/pnnx-20261020-windows/pnnx.exe
for m in PP-OCRv6_tiny_det_onnx PP-OCRv6_small_det_onnx; do
  out=$here/models/$m
  [ -f "$out/inference.ncnn.param" ] && continue
  work=$(mktemp -d)
  cp "$out/inference.onnx" "$work/inference.onnx"
  (cd "$work" && "$pnnx" inference.onnx "inputshape=[1,3,640,640]f32" "inputshape2=[1,3,960,1280]f32")
  cp "$work/inference.ncnn.param" "$work/inference.ncnn.bin" "$out/"
  rm -rf "$work"
done
for m in PP-OCRv6_tiny_rec_onnx PP-OCRv6_small_rec_onnx; do
  out=$here/models/$m
  [ -f "$out/inference.ncnn.param" ] && continue
  work=$(mktemp -d)
  cp "$out/inference.onnx" "$work/inference.onnx"
  (cd "$work" && "$pnnx" inference.onnx "inputshape=[1,3,48,320]f32" "inputshape2=[1,3,48,960]f32")
  cp "$work/inference.ncnn.param" "$work/inference.ncnn.bin" "$out/"
  rm -rf "$work"
done
ls -la "$here"/models/*/inference.ncnn.*
