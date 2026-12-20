"""List lines where an engine disagrees with the reference (OneOCR) on images
without ground truth, to tell recognition errors from line-splitting ones.

    python -I tools/ocrbench/scripts/diff_real.py ref.json other.json [image-substring]
"""

import json
import sys
from pathlib import Path

sys.path.insert(0, str(Path(__file__).resolve().parent))
from score import bbox, lev, match, norm  # noqa: E402

sys.stdout.reconfigure(encoding="utf-8")
ref = {Path(i["image"]).name: i for i in json.loads(Path(sys.argv[1]).read_bytes())["images"]}
oth = {Path(i["image"]).name: i for i in json.loads(Path(sys.argv[2]).read_bytes())["images"]}
only = sys.argv[3] if len(sys.argv) > 3 else ""
for name, im in oth.items():
    if name not in ref or only not in name or (Path(__file__).parents[1] / "data" / "synthetic" / name).exists():
        continue
    refs = [(l["text"], bbox(l["box"]), False, "real") for l in ref[name]["lines"]]
    joined, extra = match(refs, [(l["text"], l["box"]) for l in im["lines"]])
    print(f"== {name}")
    for i, (t, _, _, _) in enumerate(refs):
        p = joined.get(i, "")
        e = lev(norm(t), norm(p))
        if e:
            print(f"  {e:3d}  ref `{t}`\n       got `{p}`")
    for t in extra:
        print(f"  extra `{t}`")
