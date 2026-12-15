#!/usr/bin/env python3
"""响应缓存行为验收（Erlang 1.7.4 / Go 通用）。

断言的是行为契约（命中、回源、no-cache/no-store、流式不缓存、TTL、
上游错误不缓存、embeddings、metrics），不是响应文本逐字段比对。

用法：
  python3 collector/cache_checks.py --base https://... --password ... \
      --upstream-base http://127.0.0.1:18091/v1 --upstream-model cache-model \
      --embeddings --out reports/cache_go.json

  # 对 Erlang 复用已有凭证：
  ... --base https://litegate.showserver.icu --password ... \
      --existing-credential <cred_id> --upstream-model qwen4-35b-a3b
"""
from __future__ import annotations

import argparse
import json
import sys
import time
from pathlib import Path

import httpc

TMP = "golden-tmp-"
KEY_NAME = TMP + "cache-key"
CRED_NAME = TMP + "cache-cred"
BAD_CRED = TMP + "cache-bad"
R_CACHE = TMP + "cache"
R_TTL = TMP + "cache-ttl"
R_ERR = TMP + "cache-err"
R_EMB = TMP + "cache-emb"


class C:
    def __init__(self, base, user, password, timeout=60):
        self.base = base.rstrip("/")
        self.timeout = timeout
        r = self.raw("POST", "/api/auth/login", {"Content-Type": "application/json"},
                     json.dumps({"username": user, "password": password}).encode())
        if r.status != 200:
            raise SystemExit(f"登录失败 {r.status} {r.body[:200]}")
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

    def gw(self, m, p, key, body=None, headers=None):
        h = {"Authorization": f"Bearer {key}", **(headers or {})}
        data = None
        if body is not None:
            h["Content-Type"] = "application/json"
            data = json.dumps(body, ensure_ascii=False).encode()
        return self.raw(m, p, h, data)


def check(name, ok, detail=""):
    print(f"  {'PASS' if ok else 'FAIL'} {name}" + (f"：{detail}" if detail else ""))
    return {"name": name, "pass": bool(ok), "detail": detail}


def hit(r) -> str | None:
    return r.header("x-litegate-cache")


def chat_body(model, nonce):
    return {"model": model, "messages": [{"role": "user", "content": f"cache probe {nonce}"}],
            "max_tokens": 16}


def main() -> int:
    ap = argparse.ArgumentParser()
    ap.add_argument("--base", required=True)
    ap.add_argument("--user", default="admin")
    ap.add_argument("--password", required=True)
    ap.add_argument("--upstream-base", default="http://127.0.0.1:18091/v1")
    ap.add_argument("--upstream-model", default="cache-model")
    ap.add_argument("--existing-credential", default=None)
    ap.add_argument("--embeddings", action="store_true")
    ap.add_argument("--out", default="reports/cache_checks.json")
    ap.add_argument("--keep", action="store_true", help="保留临时资源供重启后验证")
    ap.add_argument("--hit-only", action="store_true", help="重启后只验证仍可命中并清理")
    ap.add_argument("--timeout", type=float, default=120)
    args = ap.parse_args()

    c = C(args.base, args.user, args.password, args.timeout)
    results = []
    created = {"routes": [], "credentials": [], "keys": []}
    state_path = Path("/tmp/golden_cache_state.json")

    if args.hit_only:
        st = json.loads(state_path.read_text(encoding="utf-8"))
        r = c.gw("POST", "/v1/chat/completions", st["key"], st["body"])
        ok = r.status == 200 and hit(r) == "hit"
        results.append(check("e8_restart_still_hit", ok,
                             f"status={r.status} header={hit(r)}"))
        for name in [st["route"], st["ttl_route"], st["err_route"], st.get("emb_route")]:
            if name:
                c.admin("DELETE", f"/api/routes/{name}")
        for cid in st["credentials"]:
            c.admin("DELETE", f"/api/credentials/{cid}")
        for kid in st["keys"]:
            c.admin("DELETE", f"/api/keys/{kid}")
        state_path.unlink(missing_ok=True)
        total = len(results); passed = sum(1 for x in results if x["pass"])
        Path(args.out).parent.mkdir(parents=True, exist_ok=True)
        Path(args.out).write_text(json.dumps({"target": args.base, "total": total,
                                              "pass": passed, "fail": total - passed,
                                              "results": results},
                                             ensure_ascii=False, indent=2) + "\n",
                                  encoding="utf-8")
        print(f"[cache] total={total} PASS={passed} FAIL={total - passed}")
        return 0 if passed == total else 1

    def mkcred(name, base):
        r = c.admin("POST", "/api/credentials", {
            "name": name, "provider": "seppia", "protocol": "openai",
            "base_url": base, "api_key": "sk-golden-tmp-cache"})
        if r.status != 200:
            raise SystemExit(f"创建凭证失败 {name}: {r.status} {r.body[:200]}")
        cid = json.loads(r.body)["id"]
        created["credentials"].append(cid)
        return cid

    def mkroute(name, cred, model, ttl):
        r = c.admin("POST", "/api/routes", {
            "name": name, "targets": [{"credential": cred, "upstream_model": model}],
            "options": {"cache_ttl_s": ttl}})
        if r.status != 200:
            raise SystemExit(f"创建路由失败 {name}: {r.status} {r.body[:200]}")
        created["routes"].append(name)

    # 预清理历史残留（同名路由/凭证/Key）
    for r in (R_CACHE, R_TTL, R_ERR, R_EMB):
        c.admin("DELETE", f"/api/routes/{r}")
    for path in ("/api/credentials", "/api/keys"):
        lst = c.admin("GET", path)
        if lst.status == 200:
            items = json.loads(lst.body)
            items = items if isinstance(items, list) else items.get("items", [])
            for it in items:
                if (it.get("name") or "").startswith(TMP):
                    c.admin("DELETE", f"{path}/{it.get('id')}")

    try:
        k = c.admin("POST", "/api/keys", {"name": KEY_NAME, "allowed_routes": "all"})
        if k.status != 200:
            raise SystemExit(f"创建 Key 失败 {k.status} {k.body[:200]}")
        key = json.loads(k.body)["key"]
        created["keys"].append(json.loads(k.body)["id"])

        if args.existing_credential:
            cred_main = args.existing_credential
        else:
            cred_main = mkcred(CRED_NAME, args.upstream_base)
        cred_bad = mkcred(BAD_CRED, "http://127.0.0.1:9/v1")
        mkroute(R_CACHE, cred_main, args.upstream_model, 60)
        mkroute(R_TTL, cred_main, args.upstream_model, 1)
        mkroute(R_ERR, cred_bad, "err-model", 60)
        if args.embeddings:
            mkroute(R_EMB, cred_main, args.upstream_model, 60)

        nonce = str(int(time.time() * 1000))
        body = chat_body(R_CACHE, nonce)
        r1 = c.gw("POST", "/v1/chat/completions", key, body)
        results.append(check("e1a_miss", r1.status == 200 and hit(r1) is None,
                             f"status={r1.status} header={hit(r1)}"))
        r2 = c.gw("POST", "/v1/chat/completions", key, body)
        results.append(check("e1b_hit", r2.status == 200 and hit(r2) == "hit",
                             f"status={r2.status} header={hit(r2)}"))
        results.append(check("e1c_hit_body_identical", r2.body == r1.body,
                             f"{len(r1.body)}B vs {len(r2.body)}B"))

        r3 = c.gw("POST", "/v1/chat/completions", key, body,
                  {"Cache-Control": "no-cache"})
        results.append(check("e2a_no_cache_bypass", r3.status == 200 and hit(r3) is None,
                             f"status={r3.status} header={hit(r3)}"))
        r4 = c.gw("POST", "/v1/chat/completions", key, body,
                  {"Cache-Control": "no-store"})
        results.append(check("e2b_no_store_bypass", r4.status == 200 and hit(r4) is None,
                             f"status={r4.status} header={hit(r4)}"))
        r5 = c.gw("POST", "/v1/chat/completions", key, body)
        results.append(check("e2c_cache_kept", hit(r5) == "hit",
                             f"header={hit(r5)}"))

        stream_probe = {"model": R_CACHE,
                        "messages": [{"role": "user", "content": f"stream-only {nonce}"}],
                        "max_tokens": 16}
        sbody = {**stream_probe, "stream": True}
        s1 = c.gw("POST", "/v1/chat/completions", key, sbody)
        s2 = c.gw("POST", "/v1/chat/completions", key, sbody)
        results.append(check("e3a_stream_not_cached",
                             s1.status == 200 and s2.status == 200
                             and hit(s1) is None and hit(s2) is None,
                             f"{s1.status}/{s2.status} headers={hit(s1)}/{hit(s2)}"))
        r6 = c.gw("POST", "/v1/chat/completions", key, stream_probe)
        results.append(check("e3b_stream_did_not_fill_cache", hit(r6) is None,
                             f"header={hit(r6)}"))

        tbody = chat_body(R_TTL, nonce)
        t1 = c.gw("POST", "/v1/chat/completions", key, tbody)
        time.sleep(2.2)
        t2 = c.gw("POST", "/v1/chat/completions", key, tbody)
        results.append(check("e4_ttl_expiry",
                             t1.status == 200 and t2.status == 200
                             and hit(t1) is None and hit(t2) is None,
                             f"{t1.status}/{t2.status} headers={hit(t1)}/{hit(t2)}"))

        e1 = c.gw("POST", "/v1/chat/completions", key, chat_body(R_ERR, nonce))
        e2 = c.gw("POST", "/v1/chat/completions", key, chat_body(R_ERR, nonce))
        results.append(check("e5_upstream_error_not_cached",
                             e1.status >= 400 and e2.status >= 400
                             and hit(e1) is None and hit(e2) is None,
                             f"{e1.status}/{e2.status} headers={hit(e1)}/{hit(e2)}"))

        if args.embeddings:
            ebody = {"model": R_EMB, "input": "cache probe"}
            m1 = c.gw("POST", "/v1/embeddings", key, ebody)
            m2 = c.gw("POST", "/v1/embeddings", key, ebody)
            results.append(check("e6_embeddings_cache",
                                 m1.status == 200 and m2.status == 200
                                 and hit(m2) == "hit" and m2.body == m1.body,
                                 f"{m1.status}/{m2.status} header={hit(m2)}"))

        met = c.raw("GET", "/metrics")
        text = met.body.decode("utf-8", "replace")
        results.append(check("e7_cache_metrics",
                             "litegate_cache_requests_total" in text
                             and 'result="hit"' in text,
                             "litegate_cache_requests_total 存在" if
                             "litegate_cache_requests_total" in text else "指标缺失"))
    finally:
        if args.keep:
            state_path.write_text(json.dumps({
                "key": key, "body": body, "route": R_CACHE, "ttl_route": R_TTL,
                "err_route": R_ERR, "emb_route": R_EMB if args.embeddings else None,
                "credentials": created["credentials"], "keys": created["keys"]},
                ensure_ascii=False), encoding="utf-8")
            print(f"[cache] 保留临时资源用于重启验证：{state_path}")
        for r in ([] if args.keep else created["routes"]):
            c.admin("DELETE", f"/api/routes/{r}")
        for cid in ([] if args.keep else created["credentials"]):
            c.admin("DELETE", f"/api/credentials/{cid}")
        for kid in ([] if args.keep else created["keys"]):
            c.admin("DELETE", f"/api/keys/{kid}")

    total = len(results)
    passed = sum(1 for r in results if r["pass"])
    out = {"target": args.base, "total": total, "pass": passed, "fail": total - passed,
           "results": results}
    Path(args.out).parent.mkdir(parents=True, exist_ok=True)
    Path(args.out).write_text(json.dumps(out, ensure_ascii=False, indent=2) + "\n",
                              encoding="utf-8")
    print(f"[cache] total={total} PASS={passed} FAIL={total - passed}")
    return 0 if passed == total else 1


if __name__ == "__main__":
    sys.exit(main())
