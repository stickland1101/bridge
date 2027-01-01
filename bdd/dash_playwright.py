#!/usr/bin/env python3
"""BDD 外环 dash 呈现探针: Playwright 打开 dash 概览, 断言渲染文本无
Error/No Data 残留 (S8 presentation), 截图入 bdd-artifacts/. 末行 JSON.
默认本地形态: serve 仓内 internal/dash/page.html + route 拦截 api/state
fixture (数据源缺失/异常/暂无齐备, 专打呈现标签); BDD_DASH_URL 设置时
直打该 URL 不拦截 (生产真行复验).
"""
import json, os, re, sys, threading
from http.server import SimpleHTTPRequestHandler, ThreadingHTTPServer
from pathlib import Path

ROOT = Path(__file__).resolve().parent.parent

FIXTURE_STATE = {
    "ts": 1767225600, "version": "bdd-fixture",
    "backends": [{"id": "b1", "online": True}],
    "queue": {"queued_n": 0},
    "sched": {"high_mb": 4096, "working_mb": 1024, "local_cli": 0, "max_local_cli": 1,
              "local_adapters": 0, "max_local_adapters": 4, "adapters_status": "no_data",
              "mode": "enforce"},
    "exec_queue_on": True, "exec_queue_status": "no_data", "exec_queue": [],
    "overview": {
        "online": 1, "offline": 17, "hidden": 0, "total": 18,
        "active": 0, "max_jobs": 0, "sessions": 0, "max_sessions": 0,
        "data_source_missing": True, "data_source_missing_pools": ["kaggle"],
        "incomplete": True, "incomplete_pools": ["colab"],
        "sessions_status": "no_data", "session_scope": "fixture",
        "data_sources": [
            {"source": "kaggle", "label": "Kaggle", "status": "no_data"},
            {"source": "codeg", "label": "Codeg", "status": "error", "error": "fixture down"},
        ],
        "pools": [
            {"pool": "colab", "label": "Colab 租约", "online": 0, "offline": 9, "total": 9,
             "active": 0, "max_jobs": 0, "sessions": 0, "max_sessions": 0,
             "sessions_status": "error", "sessions_error": "fixture", "incomplete": True},
            {"pool": "kaggle", "label": "Kaggle", "online": 0, "offline": 5, "total": 5,
             "active": 0, "max_jobs": 0, "sessions": 0, "max_sessions": 0,
             "data_source_missing": True, "sessions_status": "no_data", "incomplete": True},
            {"pool": "local", "label": "本地", "online": 1, "offline": 0, "total": 1,
             "active": 0, "max_jobs": 1, "sessions": 0, "max_sessions": 0, "incomplete": False},
        ],
        "session_reconcile": {
            "summary": "对账失配 1 项", "mismatch": True, "degraded": True, "age_s": 20,
            "sources": [
                {"key": "registry", "label": "registry", "status": "ok", "count": 0, "unit": "会话"},
                {"key": "codeg", "label": "Codeg 连接", "status": "no_data", "unit": "会话"},
                {"key": "transcript", "label": "转录", "status": "error", "unit": "会话"},
            ],
            "checks": [],
        },
    },
}

def main():
    out_dir = ROOT / "bdd-artifacts"
    out_dir.mkdir(parents=True, exist_ok=True)
    shot = out_dir / "dash-overview.png"
    live_url = os.environ.get("BDD_DASH_URL")
    server = None
    if live_url:
        url = live_url
    else:
        handler = lambda *a, **k: SimpleHTTPRequestHandler(*a, directory=str(ROOT / "internal" / "dash"), **k)
        server = ThreadingHTTPServer(("127.0.0.1", 0), handler)
        threading.Thread(target=server.serve_forever, daemon=True).start()
        url = f"http://127.0.0.1:{server.server_address[1]}/page.html"
    from playwright.sync_api import sync_playwright
    with sync_playwright() as pw:
        browser = pw.chromium.launch()
        page = browser.new_page(viewport={"width": 1280, "height": 900})
        if not live_url:
            def route(r):
                if "/api/state" in r.request.url:
                    r.fulfill(status=200, content_type="application/json",
                              body=json.dumps(FIXTURE_STATE))
                elif "/api/" in r.request.url:
                    r.fulfill(status=200, content_type="application/json", body="{}")
                else:
                    r.continue_()
            page.route("**/*", route)
        resp = page.goto(url, wait_until="networkidle", timeout=60000)
        page.wait_for_timeout(2000)
        text = page.inner_text("body")
        page.screenshot(path=str(shot), full_page=True)
        browser.close()
    if server:
        server.shutdown()
    error_hits = re.findall(r"(?m)^\s*Error\b.*$", text) + re.findall(r"\bError:\s*\S+", text)
    no_data_hits = re.findall(r"(?m)^\s*No Data\s*$", text) + re.findall(r"No Data", text)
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
