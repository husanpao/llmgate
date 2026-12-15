#!/usr/bin/env python3
"""OTLP 导出行为验收（Go M7）：本脚本内置 OTLP/HTTP JSON 接收器。

断言：
  f1 默认关闭：不向 collector 发任何请求
  f2 每请求 trace：3 次请求产生 3 个 litegate.request span
  f3 attempt span：成功请求含 litegate.attempt，带 gen_ai 属性
  f4 Langfuse 属性：langfuse.trace.name / gen_ai.request.model
  f5 周期 metrics：/v1/metrics 收到数据
  f6 collector 500：客户端请求仍 200
  f7 关闭后停止导出

说明：线上 Erlang 无法访问本机 collector，OTLP 为 Go 侧特性验收，
      非 1:1 oracle 比对；接收器实现 OTLP/HTTP JSON 线路契约。
"""
from __future__ import annotations

import argparse
import json
import sys
import threading
import time
from http.server import BaseHTTPRequestHandler, ThreadingHTTPServer
from pathlib import Path

import httpc

STATE = {"traces": [], "metrics": [], "fail": False, "lock": threading.Lock()}


class Collector(BaseHTTPRequestHandler):
    protocol_version = "HTTP/1.1"

    def log_message(self, *a):
        pass

    def do_POST(self):
        n = int(self.headers.get("Content-Length") or 0)
        raw = self.rfile.read(n)
        with STATE["lock"]:
            if STATE["fail"]:
                self.send_response(500)
                self.send_header("Content-Length", "0")
                self.end_headers()
                return
            try:
                payload = json.loads(raw or b"{}")
            except json.JSONDecodeError:
                payload = {}
            if self.path == "/v1/traces":
                STATE["traces"].append(payload)
            elif self.path == "/v1/metrics":
                STATE["metrics"].append(payload)
        self.send_response(200)
        self.send_header("Content-Type", "application/json")
        self.send_header("Content-Length", "2")
        self.end_headers()
        self.wfile.write(b"{}")


class C:
    def __init__(self, base, user, password, timeout=60):
        self.base = base.rstrip("/")
        self.timeout = timeout
        self.token = None
        self.user = user
        self.password = password
        self.login()

    def login(self):
        r = self.raw("POST", "/api/auth/login", {"Content-Type": "application/json"},
                     json.dumps({"username": self.user, "password": self.password}).encode())
        if r.status != 200:
            raise SystemExit(f"登录失败 {r.status}")
        self.token = json.loads(r.body)["token"]

    def raw(self, m, p, h=None, body=None):
        return httpc.request(m, self.base + p, {"Accept": "application/json", **(h or {})},
                             body, self.timeout)

    def admin(self, m, p, body=None):
        h = {"Authorization": f"Bearer {self.token}"}
        data = None
        if body is not None:
            h["Content-Type"] = "application/json"
            data = json.dumps(body, ensure_ascii=False).encode()
        return self.raw(m, p, h, data)

    def setting(self, key, value):
        return self.admin("PUT", f"/api/settings/{key}", {"value": value})

    def gw(self, key, body):
        return self.raw("POST", "/v1/chat/completions",
                        {"Authorization": f"Bearer {key}", "Content-Type": "application/json"},
                        json.dumps(body).encode())


def spans_of(payload) -> list[dict]:
    out = []
    for rs in payload.get("resourceSpans") or []:
        for ss in rs.get("scopeSpans") or []:
            out.extend(ss.get("spans") or [])
    return out


def attrs_of(span) -> dict:
    d = {}
    for a in span.get("attributes") or []:
        v = a.get("value") or {}
        d[a.get("key")] = v.get("stringValue", v.get("intValue", v.get("boolValue")))
    return d


def check(name, ok, detail=""):
    print(f"  {'PASS' if ok else 'FAIL'} {name}" + (f"：{detail}" if detail else ""))
    return {"name": name, "pass": bool(ok), "detail": detail}


def main() -> int:
    ap = argparse.ArgumentParser()
    ap.add_argument("--base", required=True)
    ap.add_argument("--user", default="admin")
    ap.add_argument("--password", required=True)
    ap.add_argument("--collector-port", type=int, default=18092)
    ap.add_argument("--upstream-base", default="http://127.0.0.1:18091/v1")
    ap.add_argument("--out", default="reports/otlp_checks.json")
    args = ap.parse_args()

    srv = ThreadingHTTPServer(("127.0.0.1", args.collector_port), Collector)
    threading.Thread(target=srv.serve_forever, daemon=True).start()
    endpoint = f"http://127.0.0.1:{args.collector_port}"

    c = C(args.base, args.user, args.password)
    results = []
    created = {"routes": [], "credentials": [], "keys": []}
    try:
        # 基础资源：mock 上游 + 网关 Key
        cr = c.admin("POST", "/api/credentials", {
            "name": "golden-tmp-otlp-cred", "provider": "seppia", "protocol": "openai",
            "base_url": args.upstream_base, "api_key": "sk-golden-tmp-otlp"})
        cred = json.loads(cr.body)["id"]
        created["credentials"].append(cred)
        rt = c.admin("POST", "/api/routes", {
            "name": "golden-tmp-otlp", "targets": [
                {"credential": cred, "upstream_model": "otlp-model"}]})
        created["routes"].append("golden-tmp-otlp")
        k = c.admin("POST", "/api/keys", {"name": "golden-tmp-otlp-key",
                                          "allowed_routes": "all"})
        key = json.loads(k.body)["key"]
        created["keys"].append(json.loads(k.body)["id"])
        body = {"model": "golden-tmp-otlp",
                "messages": [{"role": "user", "content": "otlp probe"}], "max_tokens": 8}

        # f1 默认关闭
        for kk, vv in (("otlp_enabled", False), ("otlp_metrics_enabled", False),
                       ("otlp_endpoint", endpoint)):
            c.setting(kk, vv)
        time.sleep(0.3)
        with STATE["lock"]:
            STATE["traces"].clear(); STATE["metrics"].clear()
        c.gw(key, body); c.gw(key, body)
        time.sleep(1.5)
        with STATE["lock"]:
            n_off = len(STATE["traces"])
        results.append(check("f1_default_off_no_export", n_off == 0, f"traces={n_off}"))

        # f2/f3/f4 开启后每请求 trace + 属性
        c.setting("otlp_enabled", True)
        time.sleep(0.3)
        with STATE["lock"]:
            STATE["traces"].clear(); STATE["metrics"].clear()
        for _ in range(3):
            r = c.gw(key, body)
            if r.status != 200:
                break
        time.sleep(2.0)
        with STATE["lock"]:
            payloads = list(STATE["traces"])
        spans = [s for p in payloads for s in spans_of(p)]
        parents = [s for s in spans if s.get("name") == "litegate.request"]
        results.append(check("f2_trace_per_request", len(parents) == 3,
                             f"payloads={len(payloads)} request_spans={len(parents)}"))
        attempts = [s for s in spans if s.get("name") == "litegate.attempt"]
        results.append(check("f3_attempt_span", len(attempts) >= 3,
                             f"attempt_spans={len(attempts)}"))
        pattrs = attrs_of(parents[0]) if parents else {}
        aattrs = attrs_of(attempts[0]) if attempts else {}
        ok_attrs = bool(pattrs.get("langfuse.trace.name")) and \
            bool(aattrs.get("gen_ai.request.model")) and \
            bool(aattrs.get("gen_ai.system"))
        results.append(check("f4_genai_langfuse_attrs", ok_attrs,
                             "parent.langfuse.trace.name + attempt.gen_ai.*"
                             if ok_attrs else
                             f"parent={sorted(pattrs)[:5]} attempt={sorted(aattrs)[:5]}"))

        # f5 周期 metrics
        c.setting("otlp_metrics_enabled", True)
        c.setting("otlp_metrics_interval_ms", 500)
        time.sleep(1.8)
        with STATE["lock"]:
            n_metrics = len(STATE["metrics"])
        results.append(check("f5_periodic_metrics", n_metrics >= 1,
                             f"metrics_payloads={n_metrics}"))

        # f6 collector 500 不影响客户端
        with STATE["lock"]:
            STATE["fail"] = True
        r = c.gw(key, body)
        results.append(check("f6_collector_500_client_ok", r.status == 200,
                             f"status={r.status}"))
        time.sleep(1.2)
        with STATE["lock"]:
            STATE["fail"] = False

        # f7 关闭后停止导出
        c.setting("otlp_enabled", False)
        c.setting("otlp_metrics_enabled", False)
        time.sleep(0.4)
        with STATE["lock"]:
            STATE["traces"].clear(); STATE["metrics"].clear()
        c.gw(key, body)
        time.sleep(1.5)
        with STATE["lock"]:
            n_after = len(STATE["traces"]) + len(STATE["metrics"])
        results.append(check("f7_disable_stops_export", n_after == 0, f"payloads={n_after}"))
    finally:
        for kk in ("otlp_enabled", "otlp_metrics_enabled"):
            try:
                c.setting(kk, False)
            except Exception:
                pass
        try:
            c.setting("otlp_endpoint", "")
        except Exception:
            pass
        for r in created["routes"]:
            c.admin("DELETE", f"/api/routes/{r}")
        for cid in created["credentials"]:
            c.admin("DELETE", f"/api/credentials/{cid}")
        for kid in created["keys"]:
            c.admin("DELETE", f"/api/keys/{kid}")
        srv.shutdown()

    total = len(results)
    passed = sum(1 for r in results if r["pass"])
    out = {"target": args.base, "total": total, "pass": passed, "fail": total - passed,
           "results": results}
    Path(args.out).parent.mkdir(parents=True, exist_ok=True)
    Path(args.out).write_text(json.dumps(out, ensure_ascii=False, indent=2) + "\n",
                              encoding="utf-8")
    print(f"[otlp] total={total} PASS={passed} FAIL={total - passed}")
    return 0 if passed == total else 1


if __name__ == "__main__":
    sys.exit(main())
