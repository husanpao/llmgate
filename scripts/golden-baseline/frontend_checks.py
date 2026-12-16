#!/usr/bin/env python3
"""用本机 headless Chromium（CDP）验证控制台登录、WS 实时连接与卡片。"""
from __future__ import annotations

import base64
import json
import os
import socket
import subprocess
import time
import urllib.request
from pathlib import Path

import httpc

PORT = 4116
BASE = f"http://127.0.0.1:{PORT}"
PW = os.environ["ADMIN_PASS"]
DEBUG_PORT = 9333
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


def send_text(s, text):
    data = text.encode()
    mask = os.urandom(4)
    n = len(data)
    head = bytes([0x81])
    if n < 126:
        head += bytes([0x80 | n])
    elif n < 65536:
        head += bytes([0x80 | 126]) + n.to_bytes(2, "big")
    else:
        head += bytes([0x80 | 127]) + n.to_bytes(8, "big")
    s.sendall(head + mask + bytes(c ^ mask[i % 4] for i, c in enumerate(data)))


class CDP:
    def __init__(self, ws_url):
        rest = ws_url.split("://", 1)[1]
        host, path = rest.split("/", 1)
        h, p = host.split(":")
        self.s = socket.create_connection((h, int(p)), timeout=20)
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
        send_text(self.s, json.dumps({"id": mid, "method": method, "params": params or {}}))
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

    def close(self):
        self.s.close()


def main() -> int:
    proc = subprocess.Popen(
        ["/opt/google/chrome/chrome", "--headless=new", "--no-sandbox", "--disable-gpu",
         f"--remote-debugging-port={DEBUG_PORT}", "--user-data-dir=/tmp/chr9e",
         "about:blank"], stdout=subprocess.DEVNULL, stderr=subprocess.DEVNULL)
    try:
        for _ in range(50):
            try:
                urllib.request.urlopen(f"http://127.0.0.1:{DEBUG_PORT}/json/version", timeout=1)
                break
            except Exception:
                time.sleep(0.2)
        req = urllib.request.Request(
            f"http://127.0.0.1:{DEBUG_PORT}/json/new?{BASE}/console/", method="PUT")
        tab = json.loads(urllib.request.urlopen(req, timeout=5).read())
        c = CDP(tab["webSocketDebuggerUrl"])
        c.call("Page.enable")
        c.call("Runtime.enable")
        c.call("Network.enable")
        block = os.environ.get("BLOCK_WS") == "1"
        generic = """
        window.__wsEvents = [];
        const O = window.WebSocket;
        window.WebSocket = class extends O {
          constructor(...a) {
            super(...a);
            window.__wsEvents.push('open');
            this.addEventListener('message', e => {
              try { window.__wsEvents.push('msg:' + JSON.parse(e.data).type); }
              catch (_) { window.__wsEvents.push('msg:?'); }
            });
            this.addEventListener('close', () => window.__wsEvents.push('close'));
          }
        };
        """
        blocked = """
        window.__wsEvents = [];
        window.WebSocket = class {
          constructor(url) {
            this.url = url;
            window.__wsEvents.push('fake-open');
            setTimeout(() => { if (this.onclose) this.onclose({}); }, 80);
          }
          close() {}
        };
        const ES = window.EventSource;
        window.EventSource = class extends ES {
          constructor(...a) {
            super(...a);
            window.__wsEvents.push('es-open:' + a[0]);
          }
        };
        """
        hook = blocked if block else generic
        c.call("Page.addScriptToEvaluateOnNewDocument", {"source": hook})
        if block:
            c.call("Network.setBlockedURLs", {"urls": ["*/api/dashboard/ws*"]})
        # 页面内登录（cookie），随后重载进入控制台
        c.call("Runtime.evaluate", {"expression": """
            fetch('/api/auth/login',{method:'POST',headers:{'Content-Type':'application/json'},
              body:JSON.stringify({username:'admin',password:%s})}).then(r=>r.status)
        """ % json.dumps(PW), "awaitPromise": True})
        c.call("Page.navigate", {"url": BASE + "/console/"})
        time.sleep(14 if block else 6)
        res = c.call("Runtime.evaluate", {"expression": """
            JSON.stringify({
              url: location.href,
              events: (window.__wsEvents||[]).slice(0,40),
              text: document.body.innerText.slice(0,600)
            })
        """, "returnByValue": True})
        data = json.loads(res["result"]["result"]["value"])
        shot = c.call("Page.captureScreenshot", {"format": "png"})
        Path("reports/console_9e802f8.png").write_bytes(
            base64.b64decode(shot["result"]["data"]))
        c.close()
        events = data["events"]
        reqs = [e.get("params", {}).get("request", {}).get("url", "")
                for e in c.events if e.get("method") == "Network.requestWillBeSent"]
        out = {"url": data["url"], "ws_events": events,
               "sse_requested": any("/api/dashboard/stream" in u for u in reqs),
               "blocked_mode": block,
               "ws_opened": "open" in events,
               "ws_snapshot": any(e == "msg:snapshot" for e in events),
               "ws_delta": any(e == "msg:delta" for e in events),
               "dashboard_text": "仪表" in data["text"] or "Dashboard" in data["text"],
               "text": data["text"]}
        Path("reports/frontend_9e802f8.json").write_text(
            json.dumps(out, ensure_ascii=False, indent=2) + "\n", encoding="utf-8")
        print(json.dumps({k: out[k] for k in
                          ("ws_opened", "ws_snapshot", "ws_delta", "dashboard_text")},
                         ensure_ascii=False))
        ok = out["dashboard_text"] and (out["sse_requested"] if block
                                        else (out["ws_opened"] and out["ws_snapshot"]))
        return 0 if ok else 1
    finally:
        proc.terminate()
        try:
            proc.wait(timeout=5)
        except subprocess.TimeoutExpired:
            proc.kill()


if __name__ == "__main__":
    raise SystemExit(main())
