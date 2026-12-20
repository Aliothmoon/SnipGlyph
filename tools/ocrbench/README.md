# ocrbench

Compares OCR engines on the same screenshots, to choose a built-in fallback
for machines without OneOCR: OneOCR (in-process through `internal/ocr`) against
PaddleOCR PP-OCRv6 models run by rten, tract, ONNX Runtime and ncnn.

The PP-OCR engines live in a Rust static library (`native/`) built exactly like
`libsnipglyph_native.a`: `x86_64-pc-windows-gnu`, zig as C/C++ compiler,
archive stripped with build.py's `strip_rust_objects`, linked into a Go program
by cgo. A backend that builds and runs here builds and runs in SnipGlyph.

Pre- and post-processing are shared by all backends and follow PaddleX 3.x:
DetResizeForTest (limit 64 min side, `-det-max-side` cap), ImageNet
normalisation of BGR, DBPostProcess (thresh 0.2, box_thresh 0.4, unclip 1.4),
get_rotate_crop_image (quarter turn when 1.5x taller than wide),
OCRReisizeNormImg (height 48, width at least 320) and greedy CTC decoding.
Word boxes come from the CTC time steps.

## Run

```bash
python -I tools/ocrbench/scripts/fetch_models.py      # PP-OCRv6 tiny/small det+rec, pinned
python -I tools/ocrbench/scripts/gen_images.py        # synthetic screenshots + ground truth
tools/ocrbench/build.sh rten,tract                    # add ort / ncnn as needed (below)
./tools/ocrbench/out/ocrbench.exe -engine rten -threads 12 -det-max-side 2048 -out tools/ocrbench/out/rten.json
./tools/ocrbench/out/ocrbench.exe -engine oneocr -out tools/ocrbench/out/oneocr.json
cd tools/ocrbench/out && python -I ../scripts/score.py --ref oneocr.json oneocr.json rten.json
```

With no image arguments it runs `data/synthetic`, `docs/images` (real
screenshots at 150%) and `internal/ocr/testdata`. Run one engine per process.

- `-engine ort` needs `-ort-dll` pointing at an official `onnxruntime.dll`
  (reference only: ONNX Runtime does not build with MinGW/zig).
- `-engine ncnn -ext ncnn` needs `scripts/build_ncnn.sh` first (ncnn and pnnx
  from their 20261020 releases unpacked under `third_party/ncnn-dl` and
  `third_party/pnnx-dl`), then `build.sh rten,tract,ncnn`.
- `-rec-par=false -rec-batch N` switches from concurrent single-line
  recognition to PaddleX-style batches.
- `OCRBENCH_DUMP_DET=map.pgm` writes the detector's probability map;
  `OCRBENCH_DEBUG=1` traces box filtering.

## Scoring

`score.py` matches predicted lines to reference lines by position and reports
character error rate after NFKC with whitespace removed: against ground truth
for synthetic images (per kind of text), against the `--ref` report for real
ones. `diff_real.py` lists the disagreements on real images.

## Build notes worth carrying into SnipGlyph

- rten declares `crate-type = ["lib", "cdylib"]`, so Cargo links a throwaway
  rten.dll even for a staticlib. zig cc rejects rustc's `.def` argument and the
  msvc-hosted gnu target has no libgcc, so `native/env.sh` points the gnu linker
  at `native/tools-shim/nolink.exe`, which writes empty outputs.
- cgo refuses archives with large `.drectve` sections; strip them first.
- cgo does not hash archives named in `#cgo LDFLAGS`, so Go can reuse a stale
  link after only the archive changed; `build.sh` stamps the binary.
- ncnn's built-in OpenMP emulation calls `pthread_once` on Windows;
  `scripts/patch_ncnn.py` swaps in `std::call_once`. Linking ncnn needs `-lc++`.
- rten-imageproc's `find_contours` misses some long thin components, so the
  DB post-processing labels connected components itself.
- tract cannot keep these models' input shapes symbolic and builds a plan per
  input shape (recogniser widths bucketed to 128).
