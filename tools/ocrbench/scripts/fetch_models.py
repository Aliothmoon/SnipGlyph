"""Download the PP-OCRv6 ONNX models the OCR benchmark runs.

Each model is pinned to a Hugging Face commit, and every file to its SHA-256,
so a rerun measures the same weights. Files land in <out>/<model>/.

    python -I tools/ocrbench/scripts/fetch_models.py [--out tools/ocrbench/models]
"""

import argparse
import hashlib
import json
import sys
import urllib.request
from pathlib import Path

# repo -> (commit, {file: sha256})
MODELS = {
    "PP-OCRv6_tiny_det_onnx": (
        "2ba1506c0380b8f0b03dd142459aac66d4421f6c",
        {
            "inference.onnx": "193bab7a04fca699a6c82e6abb5b81bdb28177f0abd4062552b04908dafb19f8",
            "inference.yml": "3ac018be6f97499a08faa3bbdeb33640968d9307f6736d152902747a9f259593",
        },
    ),
    "PP-OCRv6_small_det_onnx": (
        "28fe5895c24fd108c19eb3e8479f4ab385fbfc62",
        {
            "inference.onnx": "d73e0058b7a8086bbd57f3d10b8bcd4ff95363f67e06e2762b5e814fe9c9410e",
            "inference.yml": "193f435274bf9f0b5f71a929bbfbcf148282df7e633b34e7c373e8f44741b516",
        },
    ),
    "PP-OCRv6_tiny_rec_onnx": (
        "2612ab37152ae0a677521bae4e1e3d4fb4cf7c30",
        {
            "inference.onnx": "9ef676d6ed3c88256a2d92c640c44f25b0c40947e111b14b8be8f594091563e6",
            "inference.yml": "66170210bad538e83fff3c4a3867e547d6bf20b50d64b20347c4b913f3034ea1",
        },
    ),
    "PP-OCRv6_small_rec_onnx": (
        "b8f84f0b80c529de40b4fbb3544b84fa7233a513",
        {
            "inference.onnx": "5435fd747c9e0efe15a96d0b378d5bd157e9492ed8fd80edf08f30d02fa24634",
            "inference.yml": "ab078671bb49f06228eadccd34f1bb501e157f7a047095ffb943ba81512c77d1",
        },
    ),
}


def sha256(path: Path) -> str:
    h = hashlib.sha256()
    with path.open("rb") as f:
        for chunk in iter(lambda: f.read(1 << 20), b""):
            h.update(chunk)
    return h.hexdigest()


def fetch(url: str, dst: Path) -> None:
    tmp = dst.with_suffix(dst.suffix + ".part")
    with urllib.request.urlopen(url, timeout=60) as r, tmp.open("wb") as f:
        while chunk := r.read(1 << 20):
            f.write(chunk)
    tmp.replace(dst)


def main() -> int:
    ap = argparse.ArgumentParser()
    ap.add_argument("--out", default=str(Path(__file__).resolve().parents[1] / "models"))
    args = ap.parse_args()
    out = Path(args.out)
    bad = 0
    for repo, (rev, files) in MODELS.items():
        d = out / repo
        d.mkdir(parents=True, exist_ok=True)
        for name, want in files.items():
            dst = d / name
            if not dst.is_file() or (want and sha256(dst) != want):
                url = f"https://huggingface.co/PaddlePaddle/{repo}/resolve/{rev}/{name}"
                print(f"fetch {repo}/{name}")
                fetch(url, dst)
            got = sha256(dst)
            if want and got != want:
                print(f"SHA-256 mismatch for {dst}: {got}", file=sys.stderr)
                bad += 1
            elif not want:
                print(f"  {repo}/{name} sha256 {got} (unpinned)")
        if not bad:
            write_dict(d)
    return 1 if bad else 0


def write_dict(model_dir: Path) -> None:
    """Writes dict.json, the recogniser's character list, from inference.yml so
    the benchmark needs no YAML parser. Detection models have none."""
    import yaml

    cfg = yaml.safe_load((model_dir / "inference.yml").read_bytes())
    chars = (cfg.get("PostProcess") or {}).get("character_dict")
    if chars is None:
        return
    chars = [str(c) for c in chars]
    (model_dir / "dict.json").write_bytes(json.dumps(chars, ensure_ascii=False).encode("utf-8"))
    print(f"  {model_dir.name}/dict.json: {len(chars)} characters")


if __name__ == "__main__":
    sys.exit(main())
