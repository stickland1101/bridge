#!/usr/bin/env python3
"""BDD 外环 dash 呈现探针: Playwright 打开 dash 概览, 断言渲染文本无
Error/No Data 残留, 截图入 bdd-artifacts/. 末行输出 JSON 供 godog step 判定.
env: BDD_DASH_URL (默认 https://dash.stickland.top/)
"""
import json, os, re, sys
from pathlib import Path

def main():
    url = os.environ.get("BDD_DASH_URL", "https://dash.stickland.top/")
    out_dir = Path(__file__).resolve().parent.parent / "bdd-artifacts"
    out_dir.mkdir(parents=True, exist_ok=True)
    shot = out_dir / "dash-overview.png"
    from playwright.sync_api import sync_playwright
    with sync_playwright() as pw:
        browser = pw.chromium.launch()
        page = browser.new_page(viewport={"width": 1280, "height": 900})
        resp = page.goto(url, wait_until="networkidle", timeout=60000)
        page.wait_for_timeout(2000)
        text = page.inner_text("body")
        page.screenshot(path=str(shot), full_page=True)
        browser.close()
    # 残留判定: 独立行/词边界的 Error 与 No Data (S8 presentation)
    error_hits = re.findall(r"(?m)^\s*Error\b.*$", text) + re.findall(r"\bError:\s*\S+", text)
    no_data_hits = re.findall(r"(?m)^\s*No Data\s*$", text)
    print(json.dumps({
        "url": url,
        "status": resp.status if resp else 0,
        "error_hits": error_hits[:5],
        "no_data_hits": no_data_hits[:5],
        "screenshot": str(shot),
        "text_excerpt": text[:500].replace("\n", " | "),
    }, ensure_ascii=False))
    return 0

if __name__ == "__main__":
    sys.exit(main())
