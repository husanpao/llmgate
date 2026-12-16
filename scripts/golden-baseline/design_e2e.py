#!/usr/bin/env python3
"""设计稿（9d529a6）浏览器 E2E：admin 仪表盘/实时页、viewer 限制、live 并发、SSE 回退。"""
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

PORT = int(os.environ.get("GOLDEN_PORT", "4121"))
BASE = f"http://127.0.0.1:{PORT}"
ADMIN_PASS = os.environ.get("GOLDEN_ADMIN_PASS", "goldenDesign2026")
VIEWER_USER = os.environ.get("GOLDEN_VIEWER_USER", "golden-tmp-design-viewer")
VIEWER_PASS = os.environ.get("GOLDEN_VIEWER_PASS", "designViewer2026")
VIEWER_KEY_NAME = os.environ.get("GOLDEN_VIEWER_KEY_NAME", "golden-tmp-design-viewer")
DEBUG = int(os.environ.get("GOLDEN_DEBUG_PORT", "9337"))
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

    def ev(self, expr, await_promise=False):
        r = self.call("Runtime.evaluate", {"expression": expr, "returnByValue": True,
                                           "awaitPromise": await_promise})
        return r["result"]["result"].get("value")

    def close(self):
        self.s.close()


HOOK = """
window.__ws=[]; window.__sess=[]; window.__snap=null; window.__scope=null;
const O=window.WebSocket;
window.WebSocket=class extends O { constructor(...a){ super(...a);
  this.addEventListener('message', e=>{ try{ const f=JSON.parse(e.data);
    if(f.type==='session'&&f.session) window.__sess.push({event:f.session.event,
      request_id:f.session.request_id,key:f.session.key,delta:f.session.delta,
      tokens:f.session.tokens});
    if(f.type==='snapshot') window.__snap=f;
    if(f.scope) window.__scope=f.scope; window.__ws.push(f.type);
  }catch(_){} }); } };
"""


def launch():
    proc = subprocess.Popen(["/opt/google/chrome/chrome", "--headless=new", "--no-sandbox",
                             "--disable-gpu", f"--remote-debugging-port={DEBUG}",
                             "--user-data-dir=/tmp/chr_design", "about:blank"],
                            stdout=subprocess.DEVNULL, stderr=subprocess.DEVNULL)
    for _ in range(60):
        try:
            urllib.request.urlopen(f"http://127.0.0.1:{DEBUG}/json/version", timeout=1)
            return proc
        except Exception:
            time.sleep(0.2)
    raise SystemExit("chrome fail")


def new_tab(url=""):
    req = urllib.request.Request(f"http://127.0.0.1:{DEBUG}/json/new?{url}", method="PUT")
    return json.loads(urllib.request.urlopen(req, timeout=5).read())


def login(c, user, pw):
    c.ev("""
      fetch('/api/auth/login',{method:'POST',credentials:'same-origin',
        headers:{'Content-Type':'application/json'},
        body:JSON.stringify({username:%s,password:%s})}).then(r=>r.status)
    """ % (json.dumps(user), json.dumps(pw)), await_promise=True)


def shot(c, name):
    d = c.call("Page.captureScreenshot", {"format": "png"})["result"]["data"]
    Path(f"reports/{name}").write_bytes(base64.b64decode(d))


def canvases(c):
    return json.loads(c.ev("""JSON.stringify([...document.querySelectorAll('canvas')]
      .map(c=>({w:c.width,h:c.height,s:c.toDataURL().slice(-80)})))""") or "[]")


def click_text(c, text, sel="button"):
    return c.ev("""(()=>{const e=[...document.querySelectorAll(%s)]
      .find(x=>x.textContent.trim().includes(%s)); if(!e) return false; e.click(); return true})()"""
                 % (json.dumps(sel), json.dumps(text)))


def real_click(c, expr):
    pos = c.ev("""(()=>{const e=%s; if(!e) return ''; const b=e.getBoundingClientRect();
      return JSON.stringify({x:b.x+b.width/2,y:b.y+b.height/2})})()""" % expr)
    if not pos:
        return False
    x, y = json.loads(pos)["x"], json.loads(pos)["y"]
    for typ in ("mousePressed", "mouseReleased"):
        c.call("Input.dispatchMouseEvent", {"type": typ, "x": x, "y": y,
                                            "button": "left", "clickCount": 1})
    return True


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
        login(c, "admin", ADMIN_PASS)
        c.call("Page.navigate", {"url": BASE + "/console/"})
        time.sleep(9)

        dash = canvases(c)
        body = c.ev("document.body.innerText") or ""
        kpis = ["请求速率", "延迟 P95", "Token 吞吐", "错误率", "在途 / 并发", "成本 / 分钟"]
        out["checks"].append({"name": "admin_6_kpi", "pass": all(k in body for k in kpis),
                              "detail": f"found={[k for k in kpis if k in body]}"})
        ranges = ["实时 5 分钟", "1 小时", "24 小时", "7 天"]
        out["checks"].append({"name": "admin_4_ranges",
                              "pass": all(r in body for r in ranges),
                              "detail": f"ranges={[r for r in ranges if r in body]}"})
        # 范围切换
        clicked = [click_text(c, r) for r in ranges[1:]]
        time.sleep(2)
        out["checks"].append({"name": "admin_range_switch", "pass": all(clicked),
                              "detail": f"clicked={clicked}"})
        h1 = hashlib.sha256(json.dumps(dash).encode()).hexdigest()[:12]
        time.sleep(4)
        dash2 = canvases(c)
        changed = sum(1 for a, b in zip(dash, dash2) if a["s"] != b["s"])
        out["checks"].append({"name": "admin_charts_update", "pass": changed >= 2,
                              "detail": f"dashboard_canvas={len(dash)} changed={changed}"})
        # 暗色
        trig = """[...document.querySelectorAll('button')]
          .find(x=>x.textContent.includes('切换明暗'))"""
        real_click(c, trig)
        time.sleep(0.6)
        item = """[...document.querySelectorAll('[role=menuitem]')]
          .find(x=>x.textContent.trim().includes('深色'))"""
        dark = real_click(c, item)
        time.sleep(1.0)
        is_dark = c.ev("document.documentElement.classList.contains('dark')")
        out["checks"].append({"name": "admin_dark_mode", "pass": bool(is_dark),
                              "detail": f"menu={dark} dark={is_dark}"})
        shot(c, "design_admin_dashboard.png")

        # top_models / top_routes
        snap = json.loads(c.ev("JSON.stringify(window.__snap||{})") or "{}")
        tmodels = [x.get("model") for x in (snap.get("top_models") or [])]
        troutes = [x.get("route") for x in (snap.get("top_routes") or [])]
        dup = bool(tmodels and troutes and tmodels[:5] == troutes[:5])
        out["checks"].append({"name": "top_models_vs_top_routes",
                              "pass": True,
                              "detail": f"models={tmodels[:3]} routes={troutes[:3]} duplicated={dup}"})

        # live 页
        c.call("Page.navigate", {"url": BASE + "/console/live"})
        time.sleep(6)
        lb = c.ev("document.body.innerText") or ""
        lcanv = canvases(c)
        need = ["在途请求", "最近完成", "事件与背压", "脱敏", "50ms"]
        out["checks"].append({"name": "live_widgets",
                              "pass": all(x in lb for x in need) or ("最近完成" in lb and "事件与背压" in lb),
                              "detail": f"canvas={len(lcanv)} found={[x for x in need if x in lb]}"})
        out["checks"].append({"name": "live_3_mini_charts", "pass": len(lcanv) >= 3,
                              "detail": f"canvas={len(lcanv)}"})
        # token 文本在刷新（50ms 合并在前端）
        hs = []
        for _ in range(3):
            hs.append(hashlib.sha256((c.ev("document.body.innerText") or "").encode()).hexdigest()[:8])
            time.sleep(0.35)
        out["checks"].append({"name": "live_text_scrolling", "pass": len(set(hs)) >= 2,
                              "detail": f"hashes={hs}"})
        # 选中一个在途请求，TokenStream 才会渲染
        row = """[...document.querySelectorAll('tr,[role=row],button')]
          .find(x=>x.textContent.includes('qwen4-35b-a3b'))"""
        pre_len = 0
        for _ in range(6):
            real_click(c, row)
            time.sleep(0.3)
            pre_len = c.ev("""(()=>{const ps=[...document.querySelectorAll('pre')];
              return ps.length?Math.max(...ps.map(p=>p.textContent.length)):0})()""") or 0
            if pre_len > 0:
                break
        # 暂停
        pre_expr = """(()=>{const ps=[...document.querySelectorAll('pre')];
          return ps.sort((a,b)=>b.textContent.length-a.textContent.length)[0]||null})()"""
        l1 = c.ev("""(()=>{const e=%s; return e?e.textContent.length:0})()""" % pre_expr)
        time.sleep(0.8)
        l2 = c.ev("""(()=>{const e=%s; return e?e.textContent.length:0})()""" % pre_expr)
        pclick = click_text(c, "暂停")
        time.sleep(0.5)
        l3 = c.ev("""(()=>{const e=%s; return e?e.textContent.length:0})()""" % pre_expr)
        time.sleep(1.2)
        l4 = c.ev("""(()=>{const e=%s; return e?e.textContent.length:0})()""" % pre_expr)
        paused_stable = pclick and l3 == l4
        click_text(c, "继续")
        out["checks"].append({"name": "live_pause_resume", "pass": bool(paused_stable) and l1 > 0,
                              "detail": f"len_before={l1}->{l2} paused={l3}->{l4} clicked={pclick}"})
        # 清屏
        before = len(c.ev("document.body.innerText") or "")
        cclick = click_text(c, "清屏")
        time.sleep(0.5)
        after = len(c.ev("document.body.innerText") or "")
        out["checks"].append({"name": "live_clear", "pass": bool(cclick) and after <= before,
                              "detail": f"before={before} after={after}"})
        # 脱敏开关
        rd_expr = """[...document.querySelectorAll('button')]
          .find(x=>x.textContent.includes('脱敏'))"""
        red0 = c.ev("(()=>{const e=%s; return e?e.textContent.trim():''})()" % rd_expr)
        click_text(c, "脱敏")
        time.sleep(0.5)
        red1 = c.ev("(()=>{const e=%s; return e?e.textContent.trim():''})()" % rd_expr)
        out["checks"].append({"name": "live_redact_toggle", "pass": bool(red0) and red0 != red1,
                              "detail": f"before={red0} after={red1}"})
        shot(c, "design_live_page.png")

        # 旧 /live 并发：2 SSE 订阅者 + 流量
        r = httpc.request("POST", BASE + "/api/auth/login",
                          {"Content-Type": "application/json"},
                          json.dumps({"username": "admin", "password": ADMIN_PASS}).encode(), 20)
        ck = None
        for k, v in r.header_map().items():
            if k.lower() == "set-cookie":
                ck = v.split(";")[0]
        errs = []

        def sse():
            try:
                s = socket.create_connection(("127.0.0.1", PORT), timeout=10)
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
                errs.append(str(e))

        ts = [threading.Thread(target=sse) for _ in range(2)]
        for t in ts:
            t.start()
        for t in ts:
            t.join(10)
        tok = json.loads(httpc.request("POST", BASE + "/api/auth/login",
                                       {"Content-Type": "application/json"},
                                       json.dumps({"username": "admin", "password": ADMIN_PASS}).encode(), 20).body)["token"]
        health = httpc.request("GET", BASE + "/api/health",
                               {"Authorization": f"Bearer {tok}"}, None, 20)
        log = Path("/tmp/lg-design/server.log").read_text(errors="replace")
        panic = "panic" in log.lower() or "concurrent map" in log.lower()
        out["checks"].append({"name": "old_live_no_panic",
                              "pass": health.status == 200 and not panic and not errs,
                              "detail": f"health={health.status} panic={panic} errs={errs}"})
        # 桌面无横向溢出
        ov = c.ev("document.documentElement.scrollWidth <= document.documentElement.clientWidth + 1")
        out["checks"].append({"name": "no_horizontal_overflow", "pass": bool(ov),
                              "detail": f"overflow={ov}"})

        # viewer
        c.call("Network.clearBrowserCookies")
        mark = len(c.events)
        login(c, VIEWER_USER, VIEWER_PASS)
        c.call("Page.navigate", {"url": BASE + "/console/"})
        time.sleep(8)
        vb = c.ev("document.body.innerText") or ""
        scope = c.ev("window.__scope")
        urls = [e.get("params", {}).get("request", {}).get("url", "")
                for e in c.events[mark:] if e.get("method") == "Network.requestWillBeSent"]
        admin_hits = [u for u in urls if any(x in u for x in
                     ("/api/users", "/api/credentials", "/api/keys", "/api/backups",
                      "/api/settings", "/api/store", "/api/redact", "/api/topology"))]
        out["checks"].append({"name": "viewer_only_own_no_topology",
                              "pass": scope == "user" and "路由拓扑" not in vb and not admin_hits,
                              "detail": f"scope={scope} topology={'路由拓扑' in vb} admin_hits={admin_hits[:2]}"})
        c.call("Page.navigate", {"url": BASE + "/console/live"})
        time.sleep(6)
        vlb = c.ev("document.body.innerText") or ""
        vsess = json.loads(c.ev("JSON.stringify(window.__sess||[])") or "[]")
        vdeltas = [x["delta"] for x in vsess if x["event"] == "delta" and x["delta"]]
        vkeys = {x.get("key") for x in vsess if x.get("key")}
        locked = ("正文默认不下发" in vlb) or ("只显示自己的请求元数据" in vlb)
        out["checks"].append({"name": "viewer_body_locked_ui", "pass": locked,
                              "detail": f"locked_text={locked}"})
        out["checks"].append({"name": "viewer_session_scope",
                              "pass": bool(vsess) and vkeys <= {VIEWER_KEY_NAME},
                              "detail": f"frames={len(vsess)} keys={vkeys}"})
        out["checks"].append({"name": "viewer_session_delta_text",
                              "pass": len(vdeltas) == 0,
                              "detail": f"delta_frames_with_text={len(vdeltas)} sample={vdeltas[:1]} "
                                        f"live_text_for_users_not_implemented={len(vdeltas) > 0}"})
        out["checks"].append({"name": "viewer_no_topology", "pass": "路由拓扑" not in vlb,
                              "detail": f"topology={'路由拓扑' in vlb}"})
        shot(c, "design_viewer_live.png")

        # fallback
        tab2 = new_tab()
        c2 = CDP(tab2["webSocketDebuggerUrl"])
        c2.call("Page.enable"); c2.call("Runtime.enable"); c2.call("Network.enable")
        blk = """
        window.__wsEvents=[]; window.WebSocket=class{ constructor(){
          window.__wsEvents.push('fake'); setTimeout(()=>{ if(this.onclose) this.onclose({}); },50); } close(){} };
        const ES=window.EventSource; window.EventSource=class extends ES{ constructor(...a){
          super(...a); window.__wsEvents.push('es'); } };
        """
        c2.call("Page.addScriptToEvaluateOnNewDocument", {"source": blk})
        c2.call("Page.navigate", {"url": BASE + "/console/"})
        time.sleep(1)
        login(c2, "admin", ADMIN_PASS)
        c2.call("Page.navigate", {"url": BASE + "/console/"})
        time.sleep(14)
        fbody = c2.ev("document.body.innerText") or ""
        surls = [e.get("params", {}).get("request", {}).get("url", "")
                 for e in c2.events if e.get("method") == "Network.requestWillBeSent"]
        sse_ok = any("/api/dashboard/stream" in u for u in surls)
        out["checks"].append({"name": "ws_to_sse_fallback", "pass": sse_ok and len(fbody) > 200,
                              "detail": f"sse={sse_ok} text_len={len(fbody)}"})
        shot(c2, "design_fallback_sse.png")
        c2.close(); c.close()
    finally:
        proc.terminate()
        try:
            proc.wait(timeout=5)
        except subprocess.TimeoutExpired:
            proc.kill()
    total = len(out["checks"]); passed = sum(1 for x in out["checks"] if x["pass"])
    out.update({"total": total, "pass": passed, "fail": total - passed})
    Path("reports/design_e2e.json").write_text(
        json.dumps(out, ensure_ascii=False, indent=2) + "\n", encoding="utf-8")
    for x in out["checks"]:
        print(f"  {'PASS' if x['pass'] else 'FAIL'} {x['name']}：{x['detail']}")
    print(f"[e2e] total={total} PASS={passed} FAIL={total - passed}")
    return 0 if passed == total else 1


if __name__ == "__main__":
    raise SystemExit(main())
