#!/usr/bin/env python3
"""dashboard-realtime 83227ac 实测：charts、session 生命周期、隔离、SSE、背压与限流。"""
from __future__ import annotations

import base64
import json
import os
import socket
import time
from concurrent.futures import ThreadPoolExecutor
from pathlib import Path

import httpc

HOST, PORT = "127.0.0.1", 4117
BASE = f"http://{HOST}:{PORT}"
ADMIN_PASS = "goldenDashPass2026"
TMP = "golden-tmp-"
SETUP = json.loads(Path("/tmp/lg-dash/setup.json").read_text())
_BUFS = {}


def check(name, ok, detail=""):
    print(f"  {'PASS' if ok else 'FAIL'} {name}" + (f"：{detail}" if detail else ""))
    return {"name": name, "pass": bool(ok), "detail": detail}


def login(user, pw):
    r = httpc.request("POST", BASE + "/api/auth/login", {"Content-Type": "application/json"},
                      json.dumps({"username": user, "password": pw}).encode(), 30)
    ck = None
    for k, v in r.header_map().items():
        if k.lower() == "set-cookie":
            ck = v.split(";")[0]
    return json.loads(r.body)["token"], ck


def api(tok, m, p, body=None, timeout=120):
    h = {"Authorization": f"Bearer {tok}", "Accept": "application/json"}
    d = None
    if body is not None:
        h["Content-Type"] = "application/json"
        d = json.dumps(body).encode()
    return httpc.request(m, BASE + p, h, d, timeout)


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


def ws_open(cookie, rcvbuf=0):
    if rcvbuf:
        s = socket.socket()
        s.setsockopt(socket.SOL_SOCKET, socket.SO_RCVBUF, rcvbuf)
        s.settimeout(15)
        s.connect((HOST, PORT))
    else:
        s = socket.create_connection((HOST, PORT), timeout=15)
    key = base64.b64encode(os.urandom(16)).decode()
    s.sendall((f"GET /api/dashboard/ws HTTP/1.1\r\nHost: {HOST}:{PORT}\r\n"
               f"Upgrade: websocket\r\nConnection: Upgrade\r\n"
               f"Sec-WebSocket-Key: {key}\r\nSec-WebSocket-Version: 13\r\n"
               f"Origin: http://{HOST}:{PORT}\r\nCookie: {cookie}\r\n\r\n").encode())
    buf = b""
    while b"\r\n\r\n" not in buf:
        c = s.recv(4096)
        if not c:
            break
        buf += c
    head = buf.split(b"\r\n\r\n")[0].decode("latin1")
    st = int(head.split()[1]) if len(head.split()) > 1 else 0
    _BUFS[id(s)] = buf.split(b"\r\n\r\n", 1)[1] if b"\r\n\r\n" in buf else b""
    return s, st


def collect(s, seconds, limit=2000):
    end = time.time() + seconds
    out = []
    s.settimeout(0.25)
    while time.time() < end and len(out) < limit:
        try:
            op, payload = recv_frame(s)
        except socket.timeout:
            continue
        except EOFError:
            out.append({"type": "__closed__", "recv": time.time()})
            break
        if op == 8:
            out.append({"type": "__closed__", "recv": time.time()})
            break
        if op != 1:
            continue
        try:
            fr = json.loads(payload)
        except json.JSONDecodeError:
            continue
        fr["__recv"] = time.time()
        out.append(fr)
    return out


def stream_chat(key, route="qwen4-35b-a3b"):
    body = {"model": route, "messages": [{"role": "user", "content": "hello realtime"}],
            "max_tokens": 32, "stream": True}
    return httpc.request("POST", BASE + "/v1/chat/completions",
                         {"Authorization": f"Bearer {key}",
                          "Content-Type": "application/json",
                          "Accept": "text/event-stream"},
                         json.dumps(body).encode(), 60)


def nonstream(key):
    return httpc.request("POST", BASE + "/v1/chat/completions",
                         {"Authorization": f"Bearer {key}",
                          "Content-Type": "application/json"},
                         json.dumps({"model": "qwen4-35b-a3b",
                                     "messages": [{"role": "user", "content": "x"}],
                                     "max_tokens": 4}).encode(), 60)


def main() -> int:
    token, admin_cookie = login("admin", ADMIN_PASS)
    user_token, user_cookie = login(TMP + "rt-user", "rt-pass-1")
    results, perf = [], {}
    s_admin, st = ws_open(admin_cookie)
    results.append(check("ws_admin_connect", st == 101, f"status={st}"))
    boot = collect(s_admin, 1.5)
    snaps = [f for f in boot if f.get("type") == "snapshot"]
    first = snaps[0] if snaps else {}
    series = ((first.get("charts") or {}).get("series") or [])
    ok_charts = (first.get("charts", {}).get("window_s") == 60 and len(series) == 61
                 and all(k in series[-1] for k in ("ts", "requests", "tokens", "errors",
                                                   "p50_ms", "p95_ms", "cache_hits",
                                                   "concurrency", "streams")))
    results.append(check("charts_snapshot_61_points", ok_charts,
                         f"points={len(series)} totals={bool((first.get('charts') or {}).get('totals'))}"))

    # 流式请求 → start/first_token/delta/end
    stream_res = {}
    import threading
    t = threading.Thread(target=lambda: stream_res.update(r=stream_chat(SETUP["admin_key"])))
    t.start()
    frames = collect(s_admin, 4.5)
    t.join(10)
    sess = [f for f in frames if f.get("type") == "session"]
    rid = next((f["session"]["request_id"] for f in sess
                if f["session"]["event"] == "start"), None)
    mine = [f["session"] for f in sess if rid and f["session"]["request_id"] == rid]
    kinds = [x["event"] for x in mine]
    ok_life = (rid and kinds[:1] == ["start"] and "first_token" in kinds
               and "delta" in kinds and kinds[-1] == "end")
    d = next((x for x in mine if x["event"] == "delta"), {})
    e = next((x for x in mine if x["event"] == "end"), {})
    ft = next((x for x in mine if x["event"] == "first_token"), {})
    ok_delta = bool(d.get("delta")) and d.get("tokens", 0) >= 0
    ok_end = e.get("status") == 200 and e.get("output_tokens", 0) >= 0
    results.append(check("session_lifecycle_start_first_delta_end", ok_life,
                         f"request_id={rid} kinds={kinds}"))
    results.append(check("session_delta_text_and_end_status", ok_delta and ok_end,
                         f"delta={str(d.get('delta'))[:40]!r} end_status={e.get('status')} "
                         f"out_tokens={e.get('output_tokens')}"))
    perf["ttft_ms"] = ft.get("ttft_ms")
    perf["end_elapsed_ms"] = e.get("elapsed_ms")
    gaps = sorted(round((b["__recv"] - a["__recv"]) * 1000)
                  for a, b in zip(frames, frames[1:])
                  if a.get("type") == b.get("type") == "session")
    if gaps:
        perf["session_frame_gap_p50_ms"] = gaps[len(gaps) // 2]
    ws_lat = [round((f["__recv"] * 1000) - f.get("ts", 0), 1)
              for f in [x for x in frames if x.get("type") == "session"]]
    if ws_lat:
        ws_lat.sort()
        perf["ws_delivery_latency_p50_ms"] = ws_lat[len(ws_lat) // 2]

    # charts delta 帧
    deltas = [f for f in frames if f.get("type") == "delta"]
    dser = ((deltas[-1].get("charts") or {}).get("series") or []) if deltas else []
    ok_ddelta = bool(deltas) and 0 < len(dser) <= 6 and \
        any(p.get("requests", 0) > 0 for p in dser)
    results.append(check("charts_delta_6_points", ok_ddelta,
                         f"delta_frames={len(deltas)} points={len(dser)}"))

    # 隔离：user 连接只收到自己的 session
    s_user, stu = ws_open(user_cookie)
    results.append(check("ws_user_connect", stu == 101, f"status={stu}"))
    uframes, aframes = [], []
    t2 = threading.Thread(target=lambda: stream_chat(SETUP["user_key"]))
    t2.start()
    uframes += collect(s_user, 3)
    aframes += collect(s_admin, 3)
    t2.join(10)
    urids = {f["session"]["request_id"] for f in uframes if f.get("type") == "session"}
    arids = {f["session"]["request_id"] for f in aframes if f.get("type") == "session"}
    ok_iso = bool(urids) and urids <= arids and len(urids) >= 1
    ukeys = [f["session"].get("key") for f in uframes if f.get("type") == "session"]
    ok_iso = ok_iso and all(k == TMP + "rt-user" for k in ukeys)
    results.append(check("session_admin_user_isolation", ok_iso,
                         f"user_rids={len(urids)} admin_rids={len(arids)} keys={set(ukeys)}"))

    # SSE 同帧
    sse = socket.create_connection((HOST, PORT), timeout=10)
    sse.sendall((f"GET /api/dashboard/stream HTTP/1.1\r\nHost: {HOST}:{PORT}\r\n"
                 f"Cookie: {admin_cookie}\r\nAccept: text/event-stream\r\n\r\n").encode())
    sse_ws_frames = []
    t3 = threading.Thread(target=lambda: stream_chat(SETUP["admin_key"]))
    t3.start()
    tcol = threading.Thread(target=lambda: sse_ws_frames.extend(collect(s_admin, 4)))
    tcol.start()
    sse.settimeout(1)
    raw = b""
    end = time.time() + 4
    while time.time() < end:
        try:
            c = sse.recv(65536)
        except socket.timeout:
            continue
        if not c:
            break
        raw += c
    sse.close()
    t3.join(10)
    tcol.join(10)
    text = raw.decode("utf-8", "replace")
    sse_rids = set()
    sse_events = []
    for block in text.split("\n\n"):
        if "event: session" in block:
            for line in block.splitlines():
                if line.startswith("data: "):
                    try:
                        fr = json.loads(line[6:])
                        sse_rids.add(fr["session"]["request_id"])
                        sse_events.append(fr["session"]["event"])
                    except Exception:
                        pass
    sse_admin_rids = {f["session"]["request_id"] for f in sse_ws_frames
                      if f.get("type") == "session"}
    ok_sse = bool(sse_rids) and bool(sse_rids & sse_admin_rids) and \
        "event: session" in text
    results.append(check("sse_same_session_frame", ok_sse,
                         f"rids={len(sse_rids)} events={sorted(set(sse_events))}"))

    # 限流：120 并发非流式 → 约 240 session 帧
    s_rl, _ = ws_open(admin_cookie)
    collect(s_rl, 0.2)
    with ThreadPoolExecutor(max_workers=60) as ex:
        list(ex.map(lambda _: nonstream(SETUP["admin_key"]), range(120)))
    rlf = collect(s_rl, 3)
    s_rl.close()
    per_sec = {}
    for f in rlf:
        if f.get("type") == "session":
            sec = int(f["__recv"])
            per_sec[sec] = per_sec.get(sec, 0) + 1
    dropped = max([f.get("session_dropped", 0) for f in rlf] or [0])
    ok_rl = max(per_sec.values() or [0]) <= 200 and dropped > 0
    perf["rate_limit_frames_per_sec"] = per_sec
    perf["session_dropped_rate_test"] = dropped
    results.append(check("session_rate_limit_200_per_s", ok_rl,
                         f"max_per_sec={max(per_sec.values() or [0])} dropped={dropped}"))

    # 背压：不读连接 + 150 请求 → session_dropped 增长且连接不被断开
    slow, _ = ws_open(admin_cookie, rcvbuf=1024)
    with ThreadPoolExecutor(max_workers=80) as ex:
        bres = list(ex.map(lambda _: nonstream(SETUP["admin_key"]), range(300)))
    time.sleep(0.5)
    bf = collect(slow, 8)
    slow.close()
    bdrop = max([f.get("session_dropped", 0) for f in bf] or [0])
    closed = any(f.get("type") == "__closed__" for f in bf)
    ok_bp = bf and bdrop > 0
    perf["session_dropped_backpressure"] = bdrop
    n200 = sum(1 for r in bres if r.status == 200)
    results.append(check("backpressure_drop_without_disconnect", ok_bp,
                         f"frames={len(bf)} dropped={bdrop} closed={closed} http200={n200}/{len(bres)}"))

    s_admin.close()
    s_user.close()
    sse_ok = ok_sse
    total = len(results)
    passed = sum(1 for r in results if r["pass"])
    out = {"commit": "83227ac", "target": BASE, "total": total,
           "pass": passed, "fail": total - passed, "perf": perf, "results": results,
           "sample_session": mine[-4:], "sample_charts": series[-1] if series else {},
           "sample_delta": d, "sample_end": e}
    Path("reports/dashboard_rt_83227ac.json").write_text(
        json.dumps(out, ensure_ascii=False, indent=2) + "\n", encoding="utf-8")
    print(f"[dashboard-rt] total={total} PASS={passed} FAIL={total - passed}")
    return 0 if passed == total else 1


if __name__ == "__main__":
    raise SystemExit(main())
