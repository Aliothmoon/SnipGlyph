"""Render synthetic screenshots with known text for the OCR benchmark.

Each image gets a <name>.gt.json beside it listing every line's text, its
ink box [x0, y0, x1, y1], whether it runs vertically and what kind of text it
is (zh, zh_tw, en, ja, code, small, ui), so scoring needs no reference engine.

    python -I tools/ocrbench/scripts/gen_images.py [--out tools/ocrbench/data]
"""

import argparse
import json
from pathlib import Path

from PIL import Image, ImageDraw, ImageFont

FONTS = Path(r"C:\Windows\Fonts")
YAHEI = FONTS / "msyh.ttc"
JHENGHEI = FONTS / "msjh.ttc"
YUGOTHIC = FONTS / "YuGothM.ttc"
SEGOE = FONTS / "segoeui.ttf"
CONSOLAS = FONTS / "consola.ttf"

ZH = [
    "截图完成后可以直接在贴图上框选文字并复制到剪贴板。",
    "剪贴板历史会为每张截图建立离线文字索引，支持全文搜索。",
    "设置页可以修改快捷键、主题颜色以及默认保存目录。",
    "长截图会自动拼接滚动区域，适合保存聊天记录和网页。",
    "录屏支持 60 帧输出 MP4 与 GIF，并可显示鼠标点击位置。",
    "识别结果中的表格可以直接编辑单元格，再导出为 XLSX。",
    "翻译窗口支持流式输出，长文本不需要等待全部完成。",
    "便携模式下所有数据都保存在程序目录下的 data 文件夹。",
    "如果识别失败，请检查图片是否过小或者文字是否模糊。",
    "公式可以转换为 LaTeX、Word 公式以及 Typst 代码。",
    "本地文件搜索基于 NTFS 索引，通常在毫秒内返回结果。",
    "托盘菜单提供检查更新、打开日志目录和退出程序等选项。",
    "第 3 季度营收同比增长 12.5%，净利润约 4,380 万元。",
    "请在 2026 年 12 月 31 日前完成账号的实名认证流程。",
    "订单编号：SG-20261220-0042，预计三个工作日内发货。",
    "当前网络较慢，图片上传可能需要几秒钟，请耐心等待。",
]
ZH_TW = [
    "螢幕截圖完成後，可以直接在釘選視窗中選取文字。",
    "剪貼簿歷史會為每張圖片建立離線文字索引。",
    "設定頁面可以調整快速鍵、佈景主題與儲存位置。",
    "長截圖會自動拼接捲動區域，適合保存對話紀錄。",
    "請確認網路連線正常後，再重新整理這個頁面。",
    "這份報告整理了過去一年使用者回饋的主要問題。",
    "繁體中文與簡體中文混排時，辨識結果應保持原樣。",
    "下載完成後，請點擊「重新啟動」以套用更新。",
    "資料庫備份會在每天凌晨三點自動執行一次。",
    "若要取消訂閱，請前往帳戶設定中的通知選項。",
]
EN = [
    "Press Ctrl+F1 to capture a region, or Alt+1 for a custom area.",
    "The clipboard history keeps up to 20,000 entries in SQLite.",
    "Recognized text can be copied, translated, or searched later.",
    "Settings > General > Start with Windows (requires sign-in).",
    "Error 0x80070005: Access is denied. Please run as administrator.",
    "Version 0.3.0 adds long screenshots and a new image viewer.",
    "Download size: 48.6 MB, estimated time remaining: 12 seconds.",
    "The quick brown fox jumps over the lazy dog at 3:45 PM.",
    "Use the --portable flag to keep all data next to the program.",
    "Total: $1,249.99 (tax included), paid with card ending 4821.",
    "Meeting moved to Thursday, December 24 at 10:30 AM (UTC+8).",
    "Open the Developer Tools with F12 and check the Console tab.",
]
JA = [
    "スクリーンショットを撮ったあと、文字を選択してコピーできます。",
    "クリップボードの履歴は検索可能な形式で保存されます。",
    "設定画面からショートカットキーとテーマを変更してください。",
    "ダウンロードが完了しました。再起動して更新を適用します。",
    "東京都渋谷区の天気は晴れ、最高気温は十二度の予報です。",
    "ご注文ありがとうございます。発送まで二、三日かかります。",
    "このファイルは別のプログラムで使用中のため開けません。",
    "日本語と English が混在した文章も正しく認識されるべきです。",
]
CODE = [
    "func (e *Engine) load(dir string) error {",
    "    if _, err := os.Stat(dir); err != nil {",
    "        return fmt.Errorf(\"stat %s: %w\", dir, err)",
    "    }",
    "    for i := 0; i < len(names); i++ {",
    "        total += sizes[i] * 2 // bytes",
    "    }",
    "    return nil",
    "}",
    "const maxSide = 10000; let ratio = w / h;",
    "SELECT id, name FROM users WHERE age >= 18;",
    "git commit -m \"fix: keep tooltip from outliving\"",
]
UI = [
    "剪贴板", "历史记录", "快捷翻译", "截图", "贴图", "录屏",
    "文件搜索", "设置", "关于", "检查更新",
]
SMALL = [
    "最后修改于 2026-12-20 21:08 · 共 1,024 字",
    "Last synced 3 minutes ago · 128 items",
    "提示：按住 Shift 拖动可以锁定水平或垂直方向。",
    "Tip: hold Alt while dragging to snap to windows.",
    "版本 0.3.0 (build 4821) · MIT License",
    "本地缓存占用 236 MB，可在设置中清理。",
]
VERTICAL = ["竖排文字识别测试", "春眠不觉晓处处闻啼鸟"]


class Canvas:
    def __init__(self, w, h, bg):
        self.img = Image.new("RGB", (w, h), bg)
        self.draw = ImageDraw.Draw(self.img)
        self.lines = []
        self._fonts = {}

    def font(self, path, px):
        key = (path, px)
        if key not in self._fonts:
            self._fonts[key] = ImageFont.truetype(str(path), px)
        return self._fonts[key]

    def rect(self, box, fill):
        self.draw.rectangle(box, fill=fill)

    def text(self, x, y, s, path, px, fill, kind):
        f = self.font(path, px)
        self.draw.text((x, y), s, font=f, fill=fill)
        x0, y0, x1, y1 = self.draw.textbbox((x, y), s, font=f)
        self.lines.append({"text": s, "box": [x0, y0, x1, y1], "vertical": False, "kind": kind})
        return y1

    def vtext(self, x, y, s, path, px, fill, kind):
        f = self.font(path, px)
        boxes = []
        for i, ch in enumerate(s):
            cy = y + i * int(px * 1.15)
            self.draw.text((x, cy), ch, font=f, fill=fill)
            boxes.append(self.draw.textbbox((x, cy), ch, font=f))
        box = [min(b[0] for b in boxes), min(b[1] for b in boxes),
               max(b[2] for b in boxes), max(b[3] for b in boxes)]
        self.lines.append({"text": s, "box": box, "vertical": True, "kind": kind})

    def save(self, out: Path, name: str):
        self.img.save(out / f"{name}.png", optimize=True)
        gt = {"image": f"{name}.png", "width": self.img.width, "height": self.img.height,
              "lines": self.lines}
        (out / f"{name}.gt.json").write_bytes(json.dumps(gt, ensure_ascii=False, indent=1).encode("utf-8"))


def ui_1080p(out, dark):
    fg = (232, 232, 232) if dark else (28, 28, 28)
    sub = (160, 160, 160) if dark else (96, 96, 96)
    c = Canvas(1920, 1080, (32, 32, 32) if dark else (250, 250, 250))
    c.rect((0, 0, 240, 1080), (43, 43, 43) if dark else (238, 238, 238))
    y = 24
    for s in UI:
        c.text(36, y, s, YAHEI, 15, fg, "ui")
        y += 44
    c.text(288, 28, "SnipGlyph 使用说明 · 快速入门", YAHEI, 26, fg, "zh")
    y = 92
    for s in ZH[:8]:
        y = c.text(288, y, s, YAHEI, 16, fg, "zh") + 14
    y += 18
    for s in EN[:6]:
        y = c.text(288, y, s, SEGOE, 15, fg, "en") + 14
    y += 18
    for s in JA[:5]:
        y = c.text(288, y, s, YUGOTHIC, 16, fg, "ja") + 14
    y += 18
    for s in SMALL:
        y = c.text(288, y, s, YAHEI, 12, sub, "small") + 10
    # code panel on the right
    c.rect((1180, 92, 1880, 560), (24, 24, 24) if dark else (40, 44, 52))
    y = 112
    for s in CODE[:10]:
        y = c.text(1204, y, s, CONSOLAS, 14, (212, 212, 212), "code") + 12
    # vertical columns
    c.vtext(1300, 610, VERTICAL[0], YAHEI, 20, fg, "zh")
    c.vtext(1360, 610, VERTICAL[1][:8], YAHEI, 20, fg, "zh")
    y = 610
    for s in ZH[8:13]:
        y = c.text(1440, y, s[:18], YAHEI, 15, fg, "zh") + 16
    c.save(out, f"syn_ui_1080p_{'dark' if dark else 'light'}")


def crop_900x360(out):
    c = Canvas(900, 360, (255, 255, 255))
    y = 30
    for s in [ZH[0], EN[0], ZH[12], JA[3], EN[9]]:
        y = c.text(32, y, s if len(s) < 40 else s[:40], YAHEI if s in ZH or s in JA else SEGOE,
                   20, (20, 20, 20), "zh" if s in ZH else "ja" if s in JA else "en") + 38
    c.save(out, "syn_crop_900x360")


def dense_4k(out):
    c = Canvas(3840, 2160, (252, 252, 252))
    pool = [(s, YAHEI, "zh") for s in ZH] + [(s, SEGOE, "en") for s in EN] + \
           [(s, YUGOTHIC, "ja") for s in JA] + [(s, CONSOLAS, "code") for s in CODE if s.strip() not in ("}",)]
    i = 0
    for col in range(3):
        y = 60
        while y < 2080:
            s, font, kind = pool[i % len(pool)]
            i += 1
            y = c.text(80 + col * 1260, y, s[:30] if kind != "en" else s[:52], font, 28, (24, 24, 24), kind) + 18
    c.save(out, "syn_dense_4k")


def small_text(out):
    c = Canvas(1280, 720, (255, 255, 255))
    y = 20
    rows = [(s, YAHEI, "zh") for s in ZH] + [(s, SEGOE, "en") for s in EN]
    for k, (s, font, kind) in enumerate(rows):
        px = 11 if k % 2 else 12
        y = c.text(24, y, s, font, px, (40, 40, 40), "small") + 9
    y = 20
    for s in SMALL + ZH[:6]:
        y = c.text(660, y, s, YAHEI, 11, (90, 90, 90), "small") + 9
    c.save(out, "syn_small_1280x720")


def traditional(out):
    c = Canvas(1280, 520, (248, 248, 248))
    y = 24
    for s in ZH_TW:
        y = c.text(40, y, s, JHENGHEI, 18, (20, 20, 20), "zh_tw") + 22
    c.save(out, "syn_traditional")


def main():
    ap = argparse.ArgumentParser()
    ap.add_argument("--out", default=str(Path(__file__).resolve().parents[1] / "data" / "synthetic"))
    out = Path(ap.parse_args().out)
    out.mkdir(parents=True, exist_ok=True)
    ui_1080p(out, False)
    ui_1080p(out, True)
    crop_900x360(out)
    dense_4k(out)
    small_text(out)
    traditional(out)
    for p in sorted(out.glob("*.gt.json")):
        n = len(json.loads(p.read_bytes())["lines"])
        print(f"{p.name}: {n} lines")


if __name__ == "__main__":
    main()
