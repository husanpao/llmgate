#!/usr/bin/env python3
"""收口验收：viewer 正文过滤、top_models/routes 区分、新字段、重连快照。"""
from __future__ import annotations

import base64
import json
import os
import socket
import threading
import time
import urllib.request
from pathlib import Path

import httpc

PORT = 4122
HOST = "127.0.0.1"
BASE = f"http://{HOST}:{PORT}"
ADMIN_PASS = "goldenFinal2026"
_SETUP = json.loads(Path("/tmp/lg-final/setup.json").read_text())
ADMIN_KEY = _SETUP["admin_key"]
VIEWER_KEY = _SETUP["viewer_key"]
VIEWER = _SETUP["viewer_user"]
_BUFS = {}
results = []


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
    if b[1] & 0x80:
        need(4)
    return op, (need(ln) if ln else b"")


def ws_open(cookie):
    s = socket.create_connection((HOST, PORT), timeout=20)
    key = base64.b64encode(os.urandom(16)).decode()
    s.sendall((f"GET /api/dashboard/ws HTTP/1.1\r\nHost: {HOST}:{PORT}\r\n"
               f"Upgrade: websocket\r\nConnection: Upgrade\r\n"
               f"Sec-WebSocket-Key: {key}\r\nSec-WebSocket-Version: 13\r\n"
               f"Origin: http://{HOST}:{PORT}\r\nCookie: {cookie}\r\n\r\n").encode())
    buf = b""
    while b"\r\n\r\n" not in buf:
        buf += s.recv(4096)
    _BUFS[id(s)] = buf.split(b"\r\n\r\n", 1)[1]
    return s


def collect(s, seconds):
    frames = []
    end = time.time() + seconds
    s.settimeout(0.5)
    while time.time() < end:
        try:
            op, payload = recv_frame(s)
        except (socket.timeout, TimeoutError):
            continue
        except EOFError:
            break
        if op == 1:
            try:
                frames.append(json.loads(payload))
            except Exception:
                pass
    return frames


def login(user, pw):
    r = httpc.request("POST", BASE + "/api/auth/login",
                      {"Content-Type": "application/json"},
                      json.dumps({"username": user, "password": pw}).encode(), 20)
    assert r.status == 200, (r.status, r.body[:200])
    ck = [v.split(";")[0] for k, v in r.header_map().items() if k.lower() == "set-cookie"][0]
    return json.loads(r.body)["token"], ck


def admin(tok, method, path, body=None):
    r = httpc.request(method, BASE + path,
                      {"Authorization": f"Bearer {tok}", "Content-Type": "application/json"},
                      json.dumps(body).encode() if body is not None else None, 30)
    return r


def chat(key, model, nonce, stream=True):
    body = json.dumps({"model": model, "messages": [{"role": "user", "content": f"final {nonce}"}],
                       "max_tokens": 32, "stream": stream}).encode()
    return httpc.request("POST", BASE + "/v1/chat/completions",
                         {"Authorization": f"Bearer {key}", "Content-Type": "application/json",
                          "Accept": "text/event-stream" if stream else "application/json"},
                         body, 60)


def check(name, ok, detail=""):
    results.append({"name": name, "pass": bool(ok), "detail": detail})
    print(f"  {'PASS' if ok else 'FAIL'} {name}" + (f"：{detail}" if detail else ""))


def main() -> int:
    atok, acookie = login("admin", ADMIN_PASS)
    _, vcookie = login(VIEWER, "finalViewer2026")
    # 清理历史临时路由
    admin(atok, "DELETE", "/api/routes/golden-tmp-bad-final")

    r = admin(atok, "PUT", "/api/settings/live_text_for_users", {"value": False})
    check("set_live_text_false", r.status == 200, f"status={r.status}")

    # --- false：viewer 无正文/无 credential/user，admin 有正文与 tokens
    va = ws_open(acookie)
    vv = ws_open(vcookie)
    t = threading.Thread(target=lambda: chat(VIEWER_KEY, "design-alt-route", "f1"))
    t.start()
    af = collect(va, 4)
    vf = collect(vv, 1)
    t.join(30)
    va.close(); vv.close()
    af = [x for x in af if x.get("type") == "session"]
    vf = [x for x in vf if x.get("type") == "session"]
    vdelta = [x["session"].get("delta") for x in vf if x["session"].get("event") == "delta"]
    adelta = [x["session"].get("delta") for x in af if x["session"].get("event") == "delta"]
    atok_ = [x["session"].get("tokens") for x in af if x["session"].get("event") == "delta"]
    vkeys = set()
    for x in vf:
        vkeys |= set(x["session"].keys())
    check("viewer_no_text_false", bool(vf) and all(not d for d in vdelta),
          f"frames={len(vf)} delta_texts={sum(1 for d in vdelta if d)}")
    check("viewer_no_credential_user", "credential" not in vkeys and "user" not in vkeys,
          f"keys={sorted(vkeys)}")
    check("admin_has_text_and_tokens_false", any(d for d in adelta) and any(t and t > 0 for t in atok_),
          f"delta={adelta[:1]} tokens={atok_[:4]}")

    # --- 默认 true：viewer 仍有正文
    admin(atok, "PUT", "/api/settings/live_text_for_users", {"value": True})
    vv = ws_open(vcookie)
    t = threading.Thread(target=lambda: chat(VIEWER_KEY, "design-alt-route", "f2"))
    t.start()
    vf2 = collect(vv, 4)
    t.join(30)
    vv.close()
    v2 = [x["session"].get("delta") for x in vf2
          if x.get("type") == "session" and x["session"].get("event") == "delta"]
    check("viewer_text_default_true", any(d for d in v2), f"delta_texts={sum(1 for d in v2 if d)}")
    admin(atok, "PUT", "/api/settings/live_text_for_users", {"value": False})

    # --- top_models / top_routes
    for i in range(2):
        chat(VIEWER_KEY, "design-alt-route", f"top{i}", stream=False)
    va = ws_open(acookie)
    fr = collect(va, 2)
    snap = {}
    for f in fr:
        if f.get("type") == "snapshot":
            snap = f
            break
    va.close()
    tm = [x.get("model") for x in snap.get("top_models") or []]
    tr = [x.get("route") for x in snap.get("top_routes") or []]
    check("top_models_upstream_name", "design-upstream-model" in tm, f"top_models={tm}")
    check("top_routes_route_name", "design-alt-route" in tr, f"top_routes={tr}")
    check("top_models_not_duplicate", bool(tm) and bool(tr) and tm[:3] != tr[:3],
          f"models={tm[:3]} routes={tr[:3]}")

    # --- 新字段：admin session 的 upstream_model/credential/user（慢流并发采集）
    va = ws_open(acookie)
    t = threading.Thread(target=lambda: chat(VIEWER_KEY, "qwen4-35b-a3b", "fields"))
    t.start()
    ffr = collect(va, 3)
    t.join(30)
    va.close()
    sess_all = [x["session"] for x in ffr if x.get("type") == "session"]
    startf = next((x for x in sess_all if x.get("event") == "start"), {})
    full = next((x for x in sess_all if x.get("upstream_model")), {})
    check("session_upstream_model", full.get("upstream_model") == "stream-slow",
          f"start={startf.get('upstream_model')} first_token+={full.get('upstream_model')}")
    check("session_credential_user",
          full.get("credential") == "golden-tmp-final-cred" and bool(full.get("user")),
          f"credential={full.get('credential')} user={full.get('user')} "
          f"start_fields={[k for k in ('upstream_model','credential','user') if k in startf]}")
    # error：坏上游触发
    cred = json.loads(admin(atok, "POST", "/api/credentials", {
        "name": "golden-tmp-final-bad", "provider": "seppia", "protocol": "openai",
        "base_url": "http://127.0.0.1:9/v1", "api_key": "sk-bad"}).body)
    admin(atok, "POST", "/api/routes", {"name": "golden-tmp-bad-final",
                                        "targets": [{"credential": cred["id"],
                                                     "upstream_model": "x"}]})
    va = ws_open(acookie)
    t = threading.Thread(target=lambda: chat(ADMIN_KEY, "golden-tmp-bad-final", "err", stream=False))
    t.start()
    fe = collect(va, 4)
    t.join(30)
    va.close()
    errs = [x["session"].get("error") for x in fe
            if x.get("type") == "session" and x["session"].get("error")]
    check("session_error_field", bool(errs), f"error={errs[:1]}")
    admin(atok, "DELETE", "/api/routes/golden-tmp-bad-final")
    admin(atok, "DELETE", f"/api/credentials/{cred['id']}")

    # --- charts 新字段（series 点 + totals）
    charts = snap.get("charts") or {}
    point = (charts.get("series") or [{}])[-1]
    totals = charts.get("totals") or {}
    need = ["requests_4xx", "requests_5xx", "input_tokens", "output_tokens", "ttft_p95_ms"]
    miss = [k for k in need if k not in point or k not in totals]
    check("charts_fields", not miss, f"missing={miss}")

    # --- 重连 snapshot.sessions[]（慢流在途时重连）
    t = threading.Thread(target=lambda: chat(VIEWER_KEY, "qwen4-35b-a3b", "reconnect"))
    t.start()
    time.sleep(0.4)
    va = ws_open(acookie)
    fr2 = collect(va, 2)
    t.join(30)
    va.close()
    s2 = next((f for f in fr2 if f.get("type") == "snapshot"), {})
    sess = s2.get("sessions") or []
    check("reconnect_snapshot_sessions", bool(sess), f"count={len(sess)}")

    total = len(results)
    passed = sum(1 for x in results if x["pass"])
    Path("reports/final_checks.json").write_text(json.dumps({
        "target": BASE, "total": total, "pass": passed, "fail": total - passed,
        "results": results}, ensure_ascii=False, indent=2) + "\n", encoding="utf-8")
    print(f"[final] total={total} PASS={passed} FAIL={total - passed}")
    return 0 if passed == total else 1


if __name__ == "__main__":
    raise SystemExit(main())
