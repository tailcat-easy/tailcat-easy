#!/usr/bin/env python3
"""Generate Android adaptive-icon foreground layers from desktop/icon/mark_256.png.

Run from the repo root:  python3 android/icon/gen_adaptive.py
"""
import math
import sys
from pathlib import Path

from PIL import Image

ROOT = Path(__file__).resolve().parents[2]
SRC = ROOT / "desktop/icon/mark_256.png"
RES = ROOT / "android/app/src/main/res"
DENSITIES = {"mdpi": 1, "hdpi": 1.5, "xhdpi": 2, "xxhdpi": 3, "xxxhdpi": 4}

CANVAS_DP = 108
SAFE_DIAMETER_DP = 66  # everything visible must stay inside this circle
ALPHA_CUTOFF = 48      # ignore faint glow when fitting


def fit(mark: Image.Image):
    """Return (scale, cx, cy): largest scale keeping opaque pixels in the safe circle."""
    a = mark.getchannel("A")
    w, h = mark.size
    px = a.load()
    pts = [(x, y) for y in range(h) for x in range(w) if px[x, y] >= ALPHA_CUTOFF]
    xs = [p[0] for p in pts]
    ys = [p[1] for p in pts]
    cx = (min(xs) + max(xs) + 1) / 2
    cy = (min(ys) + max(ys) + 1) / 2
    r = max(math.hypot(x + 0.5 - cx, y + 0.5 - cy) for x, y in pts)
    return (SAFE_DIAMETER_DP / 2) / r, cx, cy  # dp per source pixel


def render(mark, scale_dp, cx, cy, density):
    size = round(CANVAS_DP * density)
    s = scale_dp * density
    w, h = mark.size
    scaled = mark.resize((max(1, round(w * s)), max(1, round(h * s))), Image.LANCZOS)
    out = Image.new("RGBA", (size, size), (0, 0, 0, 0))
    ox = round(size / 2 - cx * s)
    oy = round(size / 2 - cy * s)
    out.alpha_composite(scaled, (ox, oy))
    return out


def main():
    mark = Image.open(SRC).convert("RGBA")
    scale, cx, cy = fit(mark)
    for name, d in DENSITIES.items():
        img = render(mark, scale, cx, cy, d)
        dst = RES / f"mipmap-{name}" / "ic_launcher_foreground.png"
        img.save(dst, optimize=True)
        print(dst.relative_to(ROOT), img.size)
    return 0


if __name__ == "__main__":
    sys.exit(main())
