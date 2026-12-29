#!/usr/bin/env python3
"""Render README hero banners from docs/hero/hero.html.

Usage:  python3 docs/hero/render.py
Output: docs/hero-en.png, docs/hero-zh-tw.png, docs/hero-zh-cn.png (2480x1360)

Requires: pip install playwright && playwright install chromium
(or a system Chrome, used automatically when available), plus the
Inter and Noto Sans CJK fonts for consistent output.
"""
from pathlib import Path

from playwright.sync_api import sync_playwright

HERE = Path(__file__).resolve().parent
DOCS = HERE.parent
LOCALES = {"en": "hero-en.png", "zh-TW": "hero-zh-tw.png", "zh-CN": "hero-zh-cn.png"}


def main() -> None:
    with sync_playwright() as p:
        try:
            browser = p.chromium.launch(channel="chrome")
        except Exception:
            browser = p.chromium.launch()
        page = browser.new_page(viewport={"width": 1240, "height": 680}, device_scale_factor=2)
        for lang, name in LOCALES.items():
            page.goto(f"{(HERE / 'hero.html').as_uri()}?lang={lang}")
            page.evaluate("document.fonts.ready.then(() => window.drawLinks && drawLinks())")
            page.wait_for_function("Array.from(document.images).every(i => i.complete)")
            out = DOCS / name
            page.locator(".canvas").screenshot(path=str(out), omit_background=True)
            print("wrote", out.relative_to(DOCS.parent))
        browser.close()


if __name__ == "__main__":
    main()
