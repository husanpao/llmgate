#!/usr/bin/env python3
"""dashboard-integrated 浏览器 E2E：admin 图表/KPI/session、live 页并发、viewer 隔离、SSE 回退。"""
from __future__ import annotations

import base64
import hashlib
import json
import os
import socket
import subprocess
import threading
import time
import urllib.request
from pathlib import Path

import httpc

PORT = 4118
BASE = f"http://127.0.0.1:{PORT}"
ADMIN_PASS = "goldenPreview2026"
VIEWER_USER = "golden-tmp-viewer"
VIEWER_PASS = "viewerPass2026"
DEBUG = 9336
_BUFS = {}


def recv_frame(s):
    buf = _BUFS.get(id(s), b"")

    def need(n):
        nonlocal buf
        while len(buf) < n:
            c = s.recv(1 << 20)
            if not c:
                raise EOFError
            buf += c
        out, buf = buf[:n], buf[n:]
        _BUFS[id(s)] = buf
        return out

    b = need(2)
    op = b[0] & 0x0F
    ln = b[1] & 0x7F
    if ln == 126:
        ln = int.from_bytes(need(2), "big")
    elif ln == 127:
        ln = int.from_bytes(need(8), "big")
    mask = need(4) if b[1] & 0x80 else None
    payload = need(ln) if ln else b""
    if mask:
        payload = bytes(c ^ mask[i % 4] for i, c in enumerate(payload))
    return op, payload


def send_text(s, obj):
    data = json.dumps(obj).encode()
    m = os.urandom(4)
    head = bytes([0x81])
    if len(data) < 126:
        head += bytes([0x80 | len(data)])
    elif len(data) < 65536:
        head += bytes([0x80 | 126]) + len(data).to_bytes(2, "big")
    else:
        head += bytes([0x80 | 127]) + len(data).to_bytes(8, "big")
    s.sendall(head + m + bytes(c ^ m[i % 4] for i, c in enumerate(data)))


class CDP:
    def __init__(self, ws_url):
        host, path = ws_url.split("://", 1)[1].split("/", 1)
        h, p = host.split(":")
        self.s = socket.create_connection((h, int(p)), timeout=30)
        key = base64.b64encode(os.urandom(16)).decode()
        self.s.sendall((f"GET /{path} HTTP/1.1\r\nHost: {host}\r\nUpgrade: websocket\r\n"
                        f"Connection: Upgrade\r\nSec-WebSocket-Key: {key}\r\n"
                        "Sec-WebSocket-Version: 13\r\n\r\n").encode())
        buf = b""
        while b"\r\n\r\n" not in buf:
            buf += self.s.recv(4096)
        _BUFS[id(self.s)] = buf.split(b"\r\n\r\n", 1)[1]
        self.id = 0
        self.events = []

    def call(self, method, params=None, timeout=30):
        self.id += 1
        mid = self.id
        send_text(self.s, {"id": mid, "method": method, "params": params or {}})
        end = time.time() + timeout
        while time.time() < end:
            op, payload = recv_frame(self.s)
            if op != 1:
                continue
            msg = json.loads(payload)
            if msg.get("id") == mid:
                return msg
            self.events.append(msg)
        raise TimeoutError(method)

    def eval(self, expr, await_promise=False):
        r = self.call("Runtime.evaluate", {"expression": expr, "returnByValue": True,
                                           "awaitPromise": await_promise})
        return r["result"]["result"].get("value")

    def close(self):
        self.s.close()


HOOK = """
window.__ws = []; window.__sess = []; window.__cards = null; window.__scope = null;
const O = window.WebSocket;
window.WebSocket = class extends O {
  constructor(...a) {
    super(...a);
    this.addEventListener('message', e => {
      try {
        const f = JSON.parse(e.data);
        if (f.type === 'session' && f.session) {
          window.__sess.push({event:f.session.event, tokens:f.session.tokens,
                              delta:f.session.delta, request_id:f.session.request_id});
        }
        if (f.scope) window.__scope = f.scope;
        if (f.cards) window.__cards = f.cards;
        window.__ws.push(f.type);
      } catch (_) {}
    });
  }
};
"""


def launch():
    proc = subprocess.Popen(["/opt/google/chrome/chrome", "--headless=new", "--no-sandbox",
                             "--disable-gpu", f"--remote-debugging-port={DEBUG}",
                             "--user-data-dir=/tmp/chr_int", "about:blank"],
                            stdout=subprocess.DEVNULL, stderr=subprocess.DEVNULL)
    for _ in range(60):
        try:
            urllib.request.urlopen(f"http://127.0.0.1:{DEBUG}/json/version", timeout=1)
            return proc
        except Exception:
            time.sleep(0.2)
    raise SystemExit("chrome 未启动")


def new_tab(url=""):
    req = urllib.request.Request(f"http://127.0.0.1:{DEBUG}/json/new?{url}", method="PUT")
    return json.loads(urllib.request.urlopen(req, timeout=5).read())


def login_page(c, user, pw):
    c.eval("""
      fetch('/api/auth/login',{method:'POST',credentials:'same-origin',
        headers:{'Content-Type':'application/json'},
        body:JSON.stringify({username:%s,password:%s})}).then(r=>r.status)
    """ % (json.dumps(user), json.dumps(pw)), await_promise=True)


def shot(c, name):
    data = c.call("Page.captureScreenshot", {"format": "png"})["result"]["data"]
    Path(f"reports/{name}").write_bytes(base64.b64decode(data))


def canvas_hashes(c):
    expr = """JSON.stringify([...document.querySelectorAll('canvas')]
      .map(c => ({w:c.width,h:c.height,s:c.toDataURL().slice(-80)})))"""
    return json.loads(c.eval(expr) or "[]")


def main() -> int:
    proc = launch()
    out = {"base": BASE, "checks": []}
    try:
        tab = new_tab()
        c = CDP(tab["webSocketDebuggerUrl"])
        c.call("Page.enable"); c.call("Runtime.enable"); c.call("Network.enable")
        c.call("Page.addScriptToEvaluateOnNewDocument", {"source": HOOK})
        c.call("Page.navigate", {"url": BASE + "/console/"})
        time.sleep(1)
        login_page(c, "admin", ADMIN_PASS)
        c.call("Page.navigate", {"url": BASE + "/console/"})
        time.sleep(8)

        canvases = canvas_hashes(c)
        ncanvas = len(canvases)
        out["checks"].append({"name": "admin_echarts_ge_8", "pass": ncanvas >= 8,
                              "detail": f"canvas={ncanvas}"})
        first_hash = hashlib.sha256(json.dumps(canvases).encode()).hexdigest()[:12]
        time.sleep(4)
        canvases2 = canvas_hashes(c)
        changed = sum(1 for a, b in zip(canvases, canvases2) if a["s"] != b["s"])
        out["checks"].append({"name": "charts_update_via_ws_delta", "pass": changed >= 2,
                              "detail": f"changed={changed}/{ncanvas}"})

        cards = c.eval("JSON.stringify(window.__cards||{})")
        cards = json.loads(cards or "{}")
        kpi_ok = any(isinstance(v, (int, float)) and v > 0 for v in cards.values())
        body = c.eval("document.body.innerText") or ""
        nums = [int(x) for x in __import__("re").findall(r"\b(\d{2,})\b", body)][:20]
        out["checks"].append({"name": "admin_kpi_nonzero", "pass": kpi_ok and bool(nums),
                              "detail": f"cards={ {k: cards[k] for k in list(cards)[:5]} } dom_nums={nums[:5]}"})

        sess = json.loads(c.eval("JSON.stringify(window.__sess||[])") or "[]")
        kinds = [x["event"] for x in sess]
        order_ok = ("start" in kinds and "first_token" in kinds
                    and "delta" in kinds and "end" in kinds)
        by_rid = {}
        for x in sess:
            if x["event"] == "delta" and x["tokens"]:
                by_rid.setdefault(x["request_id"], []).append(x["tokens"])
        rising = [v for v in by_rid.values() if len(v) > 1 and v == sorted(v) and len(set(v)) > 1]
        out["checks"].append({"name": "realtime_panel_lifecycle", "pass": order_ok,
                              "detail": f"events={len(sess)} kinds={sorted(set(kinds))}"})
        out["checks"].append({"name": "realtime_tokens_increase",
                              "pass": bool(rising),
                              "detail": f"rising_requests={len(rising)} sample={rising[0] if rising else []}"})
        panel_ok = ("part-" in body) or ("qwen4-35b-a3b" in body)
        out["checks"].append({"name": "realtime_panel_rendered", "pass": panel_ok,
                              "detail": f"text_len={len(body)}"})
        shot(c, "e2e_admin_dashboard.png")

        # 旧 /live 页 + 3 订阅者（1 浏览器 + 2 SSE）与持续流量
        c.call("Page.navigate", {"url": BASE + "/console/live"})
        time.sleep(4)
        live_body = c.eval("document.body.innerText") or ""
        tok_admin = json.loads(Path("/tmp/lg-int/setup.json").read_text())
        cookie = c.eval("document.cookie") or ""
        # 从浏览器上下文拿不到 HttpOnly cookie，使用独立会话
        tok = json.loads(httpc.request("POST", BASE + "/api/auth/login",
                                       {"Content-Type": "application/json"},
                                       json.dumps({"username": "admin", "password": ADMIN_PASS}).encode(), 20).body)["token"]
        sse_errors = []

        def sse_sub():
            try:
                s = socket.create_connection(("127.0.0.1", PORT), timeout=10)
                ck = None
                r = httpc.request("POST", BASE + "/api/auth/login",
                                  {"Content-Type": "application/json"},
                                  json.dumps({"username": "admin", "password": ADMIN_PASS}).encode(), 20)
                for k, v in r.header_map().items():
                    if k.lower() == "set-cookie":
                        ck = v.split(";")[0]
                s.sendall((f"GET /api/live/stream HTTP/1.1\r\nHost: 127.0.0.1:{PORT}\r\n"
                           f"Cookie: {ck}\r\nAccept: text/event-stream\r\n\r\n").encode())
                s.settimeout(1)
                end = time.time() + 4
                while time.time() < end:
                    try:
                        if not s.recv(4096):
                            break
                    except socket.timeout:
                        continue
                s.close()
            except Exception as e:
                sse_errors.append(str(e))

        ths = [threading.Thread(target=sse_sub) for _ in range(2)]
        for t in ths:
            t.start()
        for t in ths:
            t.join(10)
        health = httpc.request("GET", BASE + "/api/health",
                               {"Authorization": f"Bearer {tok}"}, None, 20)
        log = Path("/tmp/lg-int/server.log").read_text(errors="replace")
        panic = "panic" in log.lower() or "concurrent map" in log.lower()
        out["checks"].append({"name": "old_live_page_no_panic",
                              "pass": health.status == 200 and not panic and not sse_errors,
                              "detail": f"health={health.status} panic={panic} sse_err={sse_errors}"})
        shot(c, "e2e_live_page.png")

        # viewer
        c.call("Network.clearBrowserCookies")
        mark = len(c.events)
        login_page(c, VIEWER_USER, VIEWER_PASS)
        c.call("Page.navigate", {"url": BASE + "/console/"})
        time.sleep(8)
        urls = [e.get("params", {}).get("request", {}).get("url", "")
                for e in c.events[mark:] if e.get("method") == "Network.requestWillBeSent"]
        admin_hits = [u for u in urls if any(x in u for x in
                     ("/api/users", "/api/credentials", "/api/keys", "/api/backups",
                      "/api/settings", "/api/store", "/api/redact"))]
        scope = c.eval("window.__scope")
        vbody = c.eval("document.body.innerText") or ""
        out["checks"].append({"name": "viewer_no_admin_api",
                              "pass": not admin_hits and scope == "user",
                              "detail": f"scope={scope} admin_hits={admin_hits[:3]} urls={len(urls)}"})
        out["checks"].append({"name": "viewer_dashboard_renders", "pass": len(vbody) > 200,
                              "detail": f"text_len={len(vbody)}"})
        shot(c, "e2e_viewer_dashboard.png")

        # WS 阻断 → SSE 回退（新标签，独立 hook）
        tab2 = new_tab()
        c2 = CDP(tab2["webSocketDebuggerUrl"])
        c2.call("Page.enable"); c2.call("Runtime.enable"); c2.call("Network.enable")
        blocked = """
        window.__wsEvents=[]; window.__sse=[];
        window.WebSocket = class { constructor(){ window.__wsEvents.push('fake');
          setTimeout(()=>{ if (this.onclose) this.onclose({}); },50); } close(){} };
        const ES = window.EventSource;
        window.EventSource = class extends ES { constructor(...a){ super(...a);
          window.__sse.push(a[0]); } };
        """
        c2.call("Page.addScriptToEvaluateOnNewDocument", {"source": blocked})
        c2.call("Page.navigate", {"url": BASE + "/console/"})
        time.sleep(1)
        login_page(c2, "admin", ADMIN_PASS)
        c2.call("Page.navigate", {"url": BASE + "/console/"})
        time.sleep(14)
        fb_body = c2.eval("document.body.innerText") or ""
        sse_urls = [e.get("params", {}).get("request", {}).get("url", "")
                    for e in c2.events if e.get("method") == "Network.requestWillBeSent"]
        sse_req = any("/api/dashboard/stream" in u for u in sse_urls)
        out["checks"].append({"name": "ws_block_sse_fallback",
                              "pass": sse_req and len(fb_body) > 200,
                              "detail": f"sse_req={sse_req} text_len={len(fb_body)}"})
        shot(c2, "e2e_fallback_sse.png")
        c2.close(); c.close()
    finally:
        proc.terminate()
        try:
            proc.wait(timeout=5)
        except subprocess.TimeoutExpired:
            proc.kill()
    total = len(out["checks"]); passed = sum(1 for x in out["checks"] if x["pass"])
    out["total"] = total; out["pass"] = passed; out["fail"] = total - passed
    Path("reports/integrated_e2e.json").write_text(
        json.dumps(out, ensure_ascii=False, indent=2) + "\n", encoding="utf-8")
    for x in out["checks"]:
        print(f"  {'PASS' if x['pass'] else 'FAIL'} {x['name']}：{x['detail']}")
    print(f"[e2e] total={total} PASS={passed} FAIL={total - passed}")
    return 0 if passed == total else 1


if __name__ == "__main__":
    raise SystemExit(main())
