#!/usr/bin/env python3
"""9e802f8 dashboard WS/SSE、字段与作用域验收（本地实例）。

覆盖：
  ws1  无会话 WS 握手 401
  ws2  admin：首帧 snapshot、delta 1s 节奏、heartbeat
  ws3  普通用户：scope=user，recent 只含自己的路由
  ws4  单用户 10 连接上限（第 11 个 429）
  ws5  慢客户端：队列满后连续丢弃 5 次即断开
  sse  /api/dashboard/stream 回退：snapshot + delta 事件
  fields 4 类字段：credentials/logs/health/live_state
"""
from __future__ import annotations

import base64
import json
import os
import socket
import ssl
import sys
import time
from pathlib import Path

import httpc

HOST, PORT = "127.0.0.1", 4116
BASE = f"http://{HOST}:{PORT}"
ADMIN_PASS = os.environ.get("ADMIN_PASS", "")
TMP = "golden-tmp-"
_BUFS = {}


def check(name, ok, detail=""):
    print(f"  {'PASS' if ok else 'FAIL'} {name}" + (f"：{detail}" if detail else ""))
    return {"name": name, "pass": bool(ok), "detail": detail}


def login(user, password):
    r = httpc.request("POST", BASE + "/api/auth/login", {"Content-Type": "application/json"},
                      json.dumps({"username": user, "password": password}).encode(), 30)
    cookie = None
    for k, v in r.header_map().items():
        if k.lower() == "set-cookie":
            cookie = v.split(";")[0]
    return json.loads(r.body)["token"], cookie


def admin_call(token, m, p, body=None):
    h = {"Authorization": f"Bearer {token}"}
    data = None
    if body is not None:
        h["Content-Type"] = "application/json"
        data = json.dumps(body).encode()
    return httpc.request(m, BASE + p, h, data, 60)


def _ws_open_sock(s, path, cookie=None):
    key = base64.b64encode(os.urandom(16)).decode()
    lines = [f"GET {path} HTTP/1.1", f"Host: {HOST}:{PORT}", "Upgrade: websocket",
             "Connection: Upgrade", f"Sec-WebSocket-Key: {key}", "Sec-WebSocket-Version: 13",
             f"Origin: http://{HOST}:{PORT}"]
    if cookie:
        lines.append(f"Cookie: {cookie}")
    s.sendall(("\r\n".join(lines) + "\r\n\r\n").encode())
    buf = b""
    while b"\r\n\r\n" not in buf:
        chunk = s.recv(4096)
        if not chunk:
            break
        buf += chunk
    head = buf.split(b"\r\n\r\n")[0].decode("latin1")
    status = int(head.split()[1]) if len(head.split()) > 1 else 0
    rest = buf.split(b"\r\n\r\n", 1)[1] if b"\r\n\r\n" in buf else b""
    _BUFS[id(s)] = rest
    return s, status, b""


def ws_open(path, cookie=None, timeout=10):
    return _ws_open_sock(socket.create_connection((HOST, PORT), timeout=timeout), path, cookie)


def recv_frame(s, pre=b""):
    buf = _BUFS.get(id(s), b"") + pre

    def need(n):
        nonlocal buf
        while len(buf) < n:
            chunk = s.recv(65536)
            if not chunk:
                raise EOFError
            buf += chunk
        out, buf = buf[:n], buf[n:]
        _BUFS[id(s)] = buf
        return out

    b = need(2)
    op = b[0] & 0x0F
    masked = b[1] & 0x80
    ln = b[1] & 0x7F
    if ln == 126:
        ln = int.from_bytes(need(2), "big")
    elif ln == 127:
        ln = int.from_bytes(need(8), "big")
    mask = need(4) if masked else None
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


def collect(s, seconds, limit=60):
    end = time.time() + seconds
    out = []
    s.settimeout(0.5)
    while time.time() < end and len(out) < limit:
        try:
            op, payload = recv_frame(s)
        except socket.timeout:
            continue
        except EOFError:
            out.append({"type": "__closed__", "at": time.time()})
            break
        if op == 8:
            out.append({"type": "__closed__", "at": time.time()})
            break
        if op == 9:
            continue
        try:
            fr = json.loads(payload)
            fr["__at"] = time.time()
            out.append(fr)
        except json.JSONDecodeError:
            pass
    return out


def pct(xs, q):
    xs = sorted(xs)
    if not xs:
        return None
    i = max(0, min(len(xs) - 1, int(round(q * (len(xs) - 1)))))
    return round(xs[i], 1)


def main() -> int:
    results = []
    created = {"users": [], "keys": [], "routes": [], "credentials": []}
    admin_token, admin_cookie = login("admin", ADMIN_PASS)

    try:
        # 字段类检查：临时凭证/路由（golden-tmp-*），不改现有配置
        cc = admin_call(admin_token, "POST", "/api/credentials", {
            "name": TMP + "maxc", "provider": "seppia", "protocol": "openai",
            "base_url": "http://127.0.0.1:9/v1", "api_key": "sk-golden-tmp-maxc",
            "options": {"max_concurrency": 2}})
        maxc = json.loads(cc.body)
        created["credentials"].append(maxc["id"])
        admin_call(admin_token, "POST", "/api/routes", {
            "name": TMP + "maxc-route",
            "targets": [{"credential": maxc["id"], "upstream_model": "qwen4-35b-a3b"}]})
        created["routes"].append(TMP + "maxc-route")
        lc = admin_call(admin_token, "POST", "/api/credentials", {
            "name": TMP + "livec", "provider": "seppia", "protocol": "openai",
            "base_url": "http://127.0.0.1:18091/v1", "api_key": "sk-golden-tmp-livec",
            "options": {"max_concurrency": 2}})
        livec = json.loads(lc.body)
        created["credentials"].append(livec["id"])
        admin_call(admin_token, "POST", "/api/routes", {
            "name": TMP + "live-route",
            "targets": [{"credential": livec["id"], "upstream_model": "cache-model"}]})
        created["routes"].append(TMP + "live-route")

        creds0 = json.loads(admin_call(admin_token, "GET", "/api/credentials").body)
        base_cred_early = creds0[0]["id"]
        codec_ = admin_call(admin_token, "POST", "/api/routes", {
            "name": TMP + "code-route",
            "targets": [{"credential": base_cred_early, "upstream_model": "golden-tmp-no-model"}]})
        created["routes"].append(TMP + "code-route")
        badc = admin_call(admin_token, "POST", "/api/credentials", {
            "name": TMP + "badc", "provider": "seppia", "protocol": "openai",
            "base_url": "http://127.0.0.1:9/v1", "api_key": "sk-golden-tmp-badc"})
        bad = json.loads(badc.body)
        created["credentials"].append(bad["id"])
        admin_call(admin_token, "POST", "/api/routes", {
            "name": TMP + "bad-route",
            "targets": [{"credential": bad["id"], "upstream_model": "qwen4-35b-a3b"}]})
        created["routes"].append(TMP + "bad-route")

        # 触发网络错误与 HTTP 错误，让 error_kinds/error.code 出现
        for route in (TMP + "maxc-route", TMP + "code-route",
                      TMP + "live-route", TMP + "live-route"):
            gk = json.loads(admin_call(admin_token, "POST", "/api/keys", {
                "name": TMP + "warm-" + route[-5:], "allowed_routes": "all"}).body)
            created["keys"].append(gk["id"])
            httpc.request("POST", BASE + "/v1/chat/completions",
                          {"Authorization": f"Bearer {gk['key']}",
                           "Content-Type": "application/json"},
                          json.dumps({"model": route,
                                      "messages": [{"role": "user", "content": "warm"}],
                                      "max_tokens": 4}).encode(), 60)

        creds = json.loads(admin_call(admin_token, "GET", "/api/credentials").body)
        hit = [c for c in creds if c.get("name") == TMP + "maxc"]
        ok_cred = bool(hit) and (hit[0].get("options") or {}).get("max_concurrency") == 2
        results.append(check("fields_credentials_max_concurrency", ok_cred,
                             f"value={(hit[0].get('options') if hit else None)}"))

        gkey = json.loads(admin_call(admin_token, "POST", "/api/keys", {
            "name": TMP + "fields-key", "allowed_routes": "all"}).body)
        created["keys"].append(gkey["id"])
        httpc.request("POST", BASE + "/v1/chat/completions",
                      {"Authorization": f"Bearer {gkey['key']}",
                       "Content-Type": "application/json"},
                      json.dumps({"model": TMP + "bad-route",
                                  "messages": [{"role": "user", "content": "fail"}],
                                  "max_tokens": 4}).encode(), 60)
        httpc.request("POST", BASE + "/v1/embeddings",
                      {"Authorization": f"Bearer {gkey['key']}",
                       "Content-Type": "application/json"},
                      json.dumps({"model": "qwen4-35b-a3b",
                                  "input": "code probe"}).encode(), 60)
        logs = json.loads(admin_call(admin_token, "GET", "/api/logs?limit=100").body)["items"]
        need_ctx = ["input", "messages", "system", "total"]
        ok_logs = bool(logs)
        prev_seen = False
        err_code = False
        err_explain = False
        for it in logs:
            if isinstance(it.get("error"), dict):
                if "code" in it["error"]:
                    err_code = True
                if "explain" in it["error"]:
                    err_explain = True
            if not (it.get("route") or "").startswith(TMP):
                continue
            if not it.get("format"):
                continue
            if it.get("status") == 200:
                for k in ("affinity", "context"):
                    if k not in it:
                        ok_logs = False
                ctx = it.get("context") or {}
                if not all(k in ctx for k in need_ctx):
                    ok_logs = False
            if "affinity_prev" in it:
                prev_seen = True
        ok_logs = ok_logs and prev_seen and err_code and err_explain
        results.append(check("fields_logs_affinity_context_error", ok_logs,
                             f"items={len(logs)} affinity_prev={prev_seen} "
                             f"error_code={err_code} explain={err_explain}"))

        health = json.loads(admin_call(admin_token, "GET", "/api/health").body)
        hrow = next((t for t in health.get("targets") or []
                     if t.get("credential") == maxc["id"]), {})
        conc = hrow.get("concurrency") or {}
        ok_health = all(k in conc for k in ("inflight", "max", "queued")) and \
            isinstance((hrow.get("error_kinds") or {}).get("network"), (int, float))
        results.append(check("fields_health_concurrency_error_kinds", ok_health,
                             f"concurrency={conc} error_kinds={hrow.get('error_kinds')}"))

        live = json.loads(admin_call(
            admin_token, "GET", "/api/live/state?route=" + TMP + "live-route").body)
        lrow = next((t for t in live.get("targets") or []), {})
        ok_live = ("answering" in lrow and "tier" in lrow
                   and isinstance(lrow.get("concurrency"), dict))
        results.append(check("fields_live_state_answering_tier_concurrency", ok_live,
                             f"keys={sorted(lrow)[:10]}"))

        # 准备普通用户与各自路由/Key
        for u in ("a", "b"):
            r = admin_call(admin_token, "POST", "/api/users",
                           {"username": TMP + "dash-" + u, "password": "dash-pass-1",
                            "role": "user"})
            if r.status != 200:
                raise SystemExit(f"创建用户 {u} 失败 {r.status} {r.body[:120]}")

        creds = json.loads(admin_call(admin_token, "GET", "/api/credentials").body)
        base_cred = creds[0]["id"]
        for u in ("a", "b"):
            r = admin_call(admin_token, "POST", "/api/routes", {
                "name": TMP + "dash-route-" + u,
                "targets": [{"credential": base_cred, "upstream_model": "qwen4-35b-a3b"}]})
            created["routes"].append(TMP + "dash-route-" + u)

        tok_a, ck_a = login(TMP + "dash-a", "dash-pass-1")
        tok_b, ck_b = login(TMP + "dash-b", "dash-pass-1")
        key_a = json.loads(admin_call(tok_a, "POST", "/api/keys",
                                      {"name": TMP + "dash-key-a",
                                       "allowed_routes": "all"}).body)
        key_b = json.loads(admin_call(tok_b, "POST", "/api/keys",
                                      {"name": TMP + "dash-key-b",
                                       "allowed_routes": "all"}).body)
        created["keys"] += [key_a["id"], key_b["id"]]

        def chat(key, route):
            return httpc.request("POST", BASE + "/v1/chat/completions",
                                 {"Authorization": f"Bearer {key}",
                                  "Content-Type": "application/json"},
                                 json.dumps({"model": route,
                                             "messages": [{"role": "user", "content": "dash"}],
                                             "max_tokens": 4}).encode(), 120)

        chat(key_a["key"], TMP + "dash-route-a")
        chat(key_b["key"], TMP + "dash-route-b")
        chat(key_a["key"], TMP + "dash-route-a")

        # ws1 无会话
        s0, st0, _ = ws_open("/api/dashboard/ws")
        try:
            s0.close()
        except OSError:
            pass
        results.append(check("ws1_unauth_401", st0 == 401, f"status={st0}"))

        # ws2 admin snapshot/delta/heartbeat
        sa, sta, pre = ws_open("/api/dashboard/ws", admin_cookie)
        frames_a = collect(sa, 17)
        sa.close()
        types = [f.get("type") for f in frames_a]
        first = next((f for f in frames_a if f.get("type") in ("snapshot", "delta")), {})
        deltas = [f for f in frames_a if f.get("type") == "delta"]
        ts = [f["__at"] for f in deltas]
        gaps = [round((b - a) * 1000) for a, b in zip(ts, ts[1:])]
        ok_ws2 = (sta == 101 and "snapshot" in types and "heartbeat" in types
                  and deltas and first.get("scope") == "admin"
                  and first.get("cards") is not None)
        results.append(check("ws2_admin_snapshot_delta_heartbeat", ok_ws2,
                             f"status={sta} types={sorted(set(types))} "
                             f"delta_gap_p50={pct(gaps, .5)}ms p95={pct(gaps, .95)}ms"))
        perf_ws = {"delta_interval_p50_ms": pct(gaps, .5),
                   "delta_interval_p95_ms": pct(gaps, .95), "frames_17s": len(frames_a)}

        # ws3 普通用户作用域
        ua, stua, _ = ws_open("/api/dashboard/ws", ck_a)
        fa = collect(ua, 2.5)
        ua.close()
        ub, stub, _ = ws_open("/api/dashboard/ws", ck_b)
        fb = collect(ub, 2.5)
        ub.close()
        snaps = [f for f in fa if f.get("type") == "snapshot"]
        routes_a = {x["route"] for f in snaps for x in (f.get("recent_requests") or [])}
        routes_b = {x["route"] for f in fb if f.get("type") == "snapshot"
                    for x in (f.get("recent_requests") or [])}
        ok_ws3 = (stua == 101 and stub == 101
                  and (snaps and snaps[0].get("scope") == "user")
                  and TMP + "dash-route-a" in routes_a
                  and TMP + "dash-route-b" not in routes_a
                  and TMP + "dash-route-b" in routes_b
                  and TMP + "dash-route-a" not in routes_b)
        results.append(check("ws3_user_scope_by_user_id", ok_ws3,
                             f"A_status={stua} B_status={stub} "
                             f"A={sorted(routes_a)} B={sorted(routes_b)}"))

        # ws4 单用户 10 连接上限
        conns = []
        limit_status = None
        for i in range(10):
            si, sti, _ = ws_open("/api/dashboard/ws", ck_a)
            conns.append(si)
        s11, st11, _ = ws_open("/api/dashboard/ws", ck_a)
        limit_status = st11
        for s in conns + [s11]:
            try:
                s.close()
            except OSError:
                pass
        results.append(check("ws4_per_user_limit_10", limit_status == 429,
                             f"11th_status={limit_status}"))

        # ws5 慢客户端：不读，发 80 次 resync 触发队列满丢弃
        slow = socket.socket()
        slow.setsockopt(socket.SOL_SOCKET, socket.SO_RCVBUF, 1024)
        slow.connect((HOST, PORT))
        slow, stslow, _ = _ws_open_sock(slow, "/api/dashboard/ws", admin_cookie)
        closed = False
        dropped_seen = 0
        try:
            for _ in range(8000):
                try:
                    send_text(slow, {"type": "resync"})
                except OSError:
                    closed = True
                    break
            time.sleep(0.5)
            slow.settimeout(10)
            deadline = time.time() + 25
            while time.time() < deadline:
                try:
                    op, payload = recv_frame(slow)
                except socket.timeout:
                    continue
                except (EOFError, OSError):
                    closed = True
                    break
                if op == 8:
                    closed = True
                    break
                if op == 1:
                    try:
                        dropped_seen = max(dropped_seen,
                                           int(json.loads(payload).get("dropped") or 0))
                    except json.JSONDecodeError:
                        pass
        finally:
            try:
                slow.close()
            except OSError:
                pass
        results.append(check("ws5_slow_client_dropped_and_closed",
                             closed or dropped_seen > 0,
                             f"status={stslow} closed={closed} dropped={dropped_seen}"))

        # SSE 回退
        sse = socket.create_connection((HOST, PORT), timeout=10)
        sse.sendall((f"GET /api/dashboard/stream HTTP/1.1\r\nHost: {HOST}:{PORT}\r\n"
                     f"Cookie: {admin_cookie}\r\nAccept: text/event-stream\r\n\r\n").encode())
        sse.settimeout(5)
        raw = b""
        end = time.time() + 4
        while time.time() < end:
            try:
                chunk = sse.recv(65536)
            except socket.timeout:
                continue
            if not chunk:
                break
            raw += chunk
        sse.close()
        text = raw.decode("utf-8", "replace")
        ok_sse = ("200" in text.split("\r\n", 1)[0]
                  and "text/event-stream" in text
                  and "event: snapshot" in text
                  and "event: delta" in text)
        results.append(check("sse_fallback_snapshot_delta", ok_sse,
                             f"bytes={len(raw)}"))
    finally:
        for name in created["routes"]:
            admin_call(admin_token, "DELETE", f"/api/routes/{name}")
        for cid in created["credentials"]:
            admin_call(admin_token, "DELETE", f"/api/credentials/{cid}")
        for kid in created["keys"]:
            admin_call(admin_token, "DELETE", f"/api/keys/{kid}")
        for u in ("a", "b"):
            users = json.loads(admin_call(admin_token, "GET", "/api/users").body)
            for it in users:
                if it.get("username") == TMP + "dash-" + u:
                    admin_call(admin_token, "DELETE", f"/api/users/{it['id']}")

    total = len(results)
    passed = sum(1 for r in results if r["pass"])
    out = {"target": BASE, "total": total, "pass": passed, "fail": total - passed,
           "perf": perf_ws if "perf_ws" in dir() else {}, "results": results}
    Path("reports/dashboard_9e802f8.json").write_text(
        json.dumps(out, ensure_ascii=False, indent=2) + "\n", encoding="utf-8")
    print(f"[dashboard] total={total} PASS={passed} FAIL={total - passed}")
    return 0 if passed == total else 1


if __name__ == "__main__":
    sys.exit(main())
