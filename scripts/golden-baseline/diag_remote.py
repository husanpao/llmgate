#!/usr/bin/env python3
"""只读诊断远程控制台：CDP 抓取页面错误、网络失败、WS/SSE 与渲染结果。"""
from __future__ import annotations

import base64
import json
import os
import socket
import subprocess
import time
import urllib.request
from pathlib import Path

BASE = os.environ.get("BASE_URL", "http://ddns.showserver.icu:21007")
PW = os.environ["ADMIN_PASS"]
DEBUG_PORT = 9335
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

    def drain(self, seconds):
        end = time.time() + seconds
        self.s.settimeout(0.5)
        while time.time() < end:
            try:
                op, payload = recv_frame(self.s)
            except (socket.timeout, TimeoutError):
                continue
            except EOFError:
                break
            if op == 1:
                self.events.append(json.loads(payload))


def main() -> int:
    proc = subprocess.Popen(
        ["/opt/google/chrome/chrome", "--headless=new", "--no-sandbox", "--disable-gpu",
         f"--remote-debugging-port={DEBUG_PORT}", "--user-data-dir=/tmp/chr_diag2",
         "about:blank"], stdout=subprocess.DEVNULL, stderr=subprocess.DEVNULL)
    try:
        for _ in range(60):
            try:
                urllib.request.urlopen(
                    f"http://127.0.0.1:{DEBUG_PORT}/json/version", timeout=1)
                break
            except Exception:
                time.sleep(0.2)
        req = urllib.request.Request(
            f"http://127.0.0.1:{DEBUG_PORT}/json/new?{BASE}/console/", method="PUT")
        tab = json.loads(urllib.request.urlopen(req, timeout=5).read())
        c = CDP(tab["webSocketDebuggerUrl"])
        for m in ("Page.enable", "Runtime.enable", "Log.enable", "Network.enable"):
            c.call(m)
        hook = """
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
            this.addEventListener('close', e => window.__wsEvents.push('close:' + e.code));
            this.addEventListener('error', () => window.__wsEvents.push('error'));
          }
        };
        """
        c.call("Page.addScriptToEvaluateOnNewDocument", {"source": hook})
        c.call("Page.navigate", {"url": BASE + "/console/"})
        c.drain(3)
        login = c.call("Runtime.evaluate", {"expression": """
            fetch(%s + '/api/auth/login',{method:'POST',credentials:'same-origin',
              headers:{'Content-Type':'application/json'},
              body:JSON.stringify({username:'admin',password:%s})})
              .then(async r => r.status + ' ' + (await r.text()).slice(0,80))
        """ % (json.dumps(BASE), json.dumps(PW)), "awaitPromise": True, "returnByValue": True})
        c.call("Page.navigate", {"url": BASE + "/console/"})
        c.drain(9)
        state = c.call("Runtime.evaluate", {"expression": """
            JSON.stringify({
              url: location.href,
              cookie: document.cookie,
              root_len: (document.querySelector('#root')||document.body).innerHTML.length,
              text: document.body.innerText.slice(0,400),
              events: (window.__wsEvents||[]).slice(0,30),
              has_token: !!localStorage.getItem('lg_token')
            })
        """, "returnByValue": True})
        shot = c.call("Page.captureScreenshot", {"format": "png"})
        Path("reports/console_diag.png").write_bytes(base64.b64decode(shot["result"]["data"]))

        errs, netfail = [], []
        for e in c.events:
            m = e.get("method")
            p = e.get("params", {})
            if m == "Runtime.exceptionThrown":
                errs.append(str(p.get("exceptionDetails", {}).get("exception", {}))[:300])
            elif m == "Log.entryAdded":
                errs.append(str(p.get("entry", {}).get("text"))[:300])
            elif m == "Runtime.consoleAPICalled" and p.get("type") in ("error", "warning"):
                errs.append(" ".join(str(a.get("value")) for a in p.get("args", []))[:300])
            elif m == "Network.loadingFailed":
                netfail.append({"url": p.get("url"), "err": p.get("errorText")})
            elif m == "Network.responseReceived":
                st = p.get("response", {}).get("status")
                u = p.get("response", {}).get("url", "")
                if st and st >= 400:
                    netfail.append({"url": u, "status": st})
        c.close()
        val = json.loads(state["result"]["result"]["value"])
        out = {"base": BASE, "login": login["result"]["result"]["value"],
               "page": val, "errors": errs[:20], "network_failures": netfail[:20]}
        Path("reports/console_diag.json").write_text(
            json.dumps(out, ensure_ascii=False, indent=2) + "\n", encoding="utf-8")
        print(json.dumps({"login": out["login"], "url": val["url"],
                          "root_len": val["root_len"], "events": val["events"][:6],
                          "errors": errs[:3], "netfail": netfail[:5]},
                         ensure_ascii=False)[:1500])
        return 0
    finally:
        proc.terminate()
        try:
            proc.wait(timeout=5)
        except subprocess.TimeoutExpired:
            proc.kill()


if __name__ == "__main__":
    raise SystemExit(main())
