"""Score ocrbench reports: character error rate (CER) against ground truth for
synthetic images, and against a reference report (OneOCR) for real ones,
plus timing and memory side by side.

    python -I tools/ocrbench/scripts/score.py --ref out/oneocr.json out/*.json

Lines are matched by position: each predicted line goes to the reference
line whose box contains its centre (or is nearest), pieces of one line are
joined in reading order, and text is compared after NFKC with whitespace
removed, so full/half-width punctuation and spacing do not count as errors.
"""

import argparse
import json
import sys
import unicodedata
from collections import defaultdict
from pathlib import Path

sys.stdout.reconfigure(encoding="utf-8")


def norm(s: str) -> str:
    return "".join(unicodedata.normalize("NFKC", s).split())


def lev(a: str, b: str) -> int:
    if len(a) < len(b):
        a, b = b, a
    prev = list(range(len(b) + 1))
    for i, ca in enumerate(a, 1):
        cur = [i]
        for j, cb in enumerate(b, 1):
            cur.append(min(prev[j] + 1, cur[j - 1] + 1, prev[j - 1] + (ca != cb)))
        prev = cur
    return prev[-1]


def bbox(q):
    xs = [p[0] for p in q]
    ys = [p[1] for p in q]
    return min(xs), min(ys), max(xs), max(ys)


def match(refs, preds):
    """refs: [(text, box, vertical, kind)]; preds: [(text, quad)].
    Returns per-ref joined prediction text and the unmatched predictions."""
    got = defaultdict(list)
    extra = []
    for text, q in preds:
        x0, y0, x1, y1 = bbox(q)
        cx, cy = (x0 + x1) / 2, (y0 + y1) / 2
        best, bd = None, None
        for i, (_, (rx0, ry0, rx1, ry1), vert, _) in enumerate(refs):
            short = (rx1 - rx0) if vert else (ry1 - ry0)
            pad = 0.6 * short
            if rx0 - pad <= cx <= rx1 + pad and ry0 - pad <= cy <= ry1 + pad:
                d = abs(cx - (rx0 + rx1) / 2) * (0.2 if not vert else 1) + abs(cy - (ry0 + ry1) / 2) * (1 if not vert else 0.2)
                if bd is None or d < bd:
                    best, bd = i, d
        if best is None:
            extra.append(text)
        else:
            got[best].append((x0, y0, text))
    joined = {}
    for i, parts in got.items():
        vert = refs[i][2]
        parts.sort(key=lambda p: (p[1], p[0]) if vert else (p[0], p[1]))
        joined[i] = "".join(p[2] for p in parts)
    return joined, extra


def score(refs, preds):
    joined, extra = match(refs, preds)
    by_kind = defaultdict(lambda: [0, 0])
    worst = []
    for i, (text, _, _, kind) in enumerate(refs):
        g = norm(text)
        p = norm(joined.get(i, ""))
        e = lev(g, p)
        by_kind[kind][0] += e
        by_kind[kind][1] += len(g)
        if e:
            worst.append((e / max(1, len(g)), text, joined.get(i, "")))
    extra_chars = sum(len(norm(t)) for t in extra)
    return by_kind, extra_chars, worst


def load(p):
    return json.loads(Path(p).read_bytes())


def main():
    ap = argparse.ArgumentParser()
    ap.add_argument("--ref", help="reference report (OneOCR) for images without ground truth")
    ap.add_argument("--gt", default=str(Path(__file__).resolve().parents[1] / "data" / "synthetic"))
    ap.add_argument("--show", type=int, default=0, help="print the N worst lines per engine")
    ap.add_argument("reports", nargs="+")
    a = ap.parse_args()

    ref = {Path(im["image"]).name: im for im in load(a.ref)["images"]} if a.ref else {}
    gtdir = Path(a.gt)
    reports = [load(p) for p in a.reports]

    print("## Accuracy (CER %, lower is better; extra = characters outside any reference line)\n")
    kinds = ["zh", "zh_tw", "en", "ja", "code", "small", "ui"]
    print("| engine | " + " | ".join(kinds) + " | synthetic all | extra | real vs ref |")
    print("|---" * (len(kinds) + 4) + "|")
    worst_all = {}
    for r in reports:
        tot = defaultdict(lambda: [0, 0])
        extra = 0
        real = [0, 0]
        worst = []
        for im in r["images"]:
            name = Path(im["image"]).name
            preds = [(l["text"], l["box"]) for l in im["lines"]]
            gt = gtdir / name.replace(".png", ".gt.json")
            if gt.is_file():
                g = load(gt)
                refs = [(l["text"], l["box"], l["vertical"], l["kind"]) for l in g["lines"]]
                bk, ex, w = score(refs, preds)
                for k, (e, n) in bk.items():
                    tot[k][0] += e
                    tot[k][1] += n
                extra += ex
                worst += [(name,) + x for x in w]
            elif name in ref and r is not None and ref[name] is not im:
                rl = ref[name]["lines"]
                refs = [(l["text"], bbox(l["box"]), False, "real") for l in rl]
                bk, _, _ = score(refs, preds)
                for e, n in bk.values():
                    real[0] += e
                    real[1] += n
        cells = []
        for k in kinds:
            e, n = tot.get(k, (0, 0))
            cells.append(f"{100 * e / n:.1f}" if n else "-")
        e_all = sum(v[0] for v in tot.values())
        n_all = sum(v[1] for v in tot.values())
        real_s = f"{100 * real[0] / real[1]:.1f}" if real[1] else "-"
        print(f"| {r['engine']} | " + " | ".join(cells) + f" | {100 * e_all / max(1, n_all):.2f} | {extra} | {real_s} |")
        worst.sort(key=lambda x: -x[1])
        worst_all[r["engine"]] = worst

    print("\n## Speed (median ms per image; first run in parentheses)\n")
    names = []
    for r in reports:
        for im in r["images"]:
            n = Path(im["image"]).name
            if n not in names:
                names.append(n)
    print("| image | " + " | ".join(r["engine"] for r in reports) + " |")
    print("|---" * (len(reports) + 1) + "|")
    for n in names:
        row = []
        for r in reports:
            im = next((i for i in r["images"] if Path(i["image"]).name == n), None)
            row.append(f"{im['median_ms']:.0f} ({im['first_ms']:.0f})" if im else "-")
        size = next(f"{i['w']}x{i['h']}" for r in reports for i in r["images"] if Path(i["image"]).name == n)
        print(f"| {n} {size} | " + " | ".join(row) + " |")
    print("| **sum of medians** | " + " | ".join(f"**{sum(i['median_ms'] for i in r['images']):.0f}**" for r in reports) + " |")
    print("| load ms | " + " | ".join(f"{r['load_ms']:.0f}" for r in reports) + " |")
    print("| peak working set MB | " + " | ".join(f"{r['mem_mb']['peak_working_set']:.0f}" for r in reports) + " |")

    if any("breakdown" in i and i["breakdown"] for r in reports for i in r["images"]):
        print("\n## Breakdown (ms, summed over images: pre / det / post / crop / rec_pre / rec / decode)\n")
        keys = ["pre", "det", "post", "crop", "rec_pre", "rec", "decode"]
        for r in reports:
            s = defaultdict(float)
            for im in r["images"]:
                for k in keys:
                    s[k] += (im.get("breakdown") or {}).get(k, 0)
            if any(s.values()):
                print(f"- {r['engine']}: " + " / ".join(f"{s[k]:.0f}" for k in keys))

    if a.show:
        for eng, w in worst_all.items():
            print(f"\n### {eng}: worst lines")
            for name, rate, g, p in w[: a.show]:
                print(f"- {name} {100 * rate:.0f}%: `{g}` → `{p}`")


if __name__ == "__main__":
    main()
