#!/usr/bin/env python3
"""M2 管理面黄金样例：routes / credentials 的 CRUD、别名冲突、回退环、引用删除、options 校验。

原则：
  - 只创建名前缀 `golden-tmp-` 的临时资源，结束时（含异常路径）全部删除；
  - 不触碰用户既有路由/凭证；
  - 每个步骤都落盘 request/response（状态码、响应头、原始体、归一化体），
    并给出硬断言（status + error.code），不符合即 FAIL。

用法：
  LITEGATE_BASE=... LITEGATE_ADMIN_PASS=... python3 collector/m2_admin_write.py
"""
from __future__ import annotations

import argparse
import json
import os
import sys
import time
from pathlib import Path

import httpc
import normalize

CRED = "golden-tmp-cred"
R1 = "golden-tmp-route-a"
R2 = "golden-tmp-route-b"
R3 = "golden-tmp-route-c"
R4 = "golden-tmp-route-d"


class Admin:
    def __init__(self, base: str, user: str, password: str, timeout: float):
        self.base = base.rstrip("/")
        self.timeout = timeout
        body = json.dumps({"username": user, "password": password}).encode()
        r = httpc.request("POST", self.base + "/api/auth/login",
                          {"Content-Type": "application/json"}, body, timeout)
        if r.status != 200:
            raise SystemExit(f"登录失败 status={r.status} {r.body[:200]}")
        self.token = json.loads(r.body)["token"]

    def call(self, method: str, path: str, body=None, lang: str | None = None):
        h = {"Accept": "application/json"}
        if body is not None:
            h["Content-Type"] = "application/json"
        if lang:
            h["Accept-Language"] = lang
        h["Authorization"] = f"Bearer {self.token}"
        data = json.dumps(body, ensure_ascii=False).encode() if body is not None else None
        return httpc.request(method, self.base + path, h, data, self.timeout)


def steps(cred_id: str | None):
    """返回 (步骤名, 方法, 路径, body, 期望status, 期望error_code, 语言, 期望文案片段)。"""
    c = cred_id or "cred_placeholder"
    targets = [{"credential": c, "upstream_model": "qwen4-35b-a3b"}]
    return [
        ("01_route_create_missing_name", "POST", "/api/routes", {"targets": targets},
         400, "invalid_request", None, "Missing field: name"),
        ("02_route_create_bad_name", "POST", "/api/routes",
         {"name": "bad name with space", "targets": targets}, 400, "invalid_request", None, None),
        ("03_cred_create", "POST", "/api/credentials",
         {"name": CRED, "provider": "seppia", "protocol": "openai",
          "base_url": "http://127.0.0.1:9/v1", "api_key": "sk-golden-tmp-not-used"},
         200, None, None, None),
        ("04_route_create", "POST", "/api/routes",
         {"name": R1, "targets": targets, "aliases": ["golden-tmp-alias-a"]},
         200, None, None, None),
        ("05_route_create_duplicate", "POST", "/api/routes",
         {"name": R1, "targets": targets}, 400, "invalid_request", None, None),
        ("06_route_alias_conflict", "POST", "/api/routes",
         {"name": R2, "targets": targets, "aliases": ["golden-tmp-alias-a"]},
         400, "invalid_request", None, "Alias already used by a route"),
        ("07_route_alias_dup_dedup", "POST", "/api/routes",
         {"name": R4, "targets": targets, "aliases": ["golden-tmp-alias-x", "golden-tmp-alias-x"]},
         200, None, None, None),
        ("08_route_options_invalid", "PUT", f"/api/routes/{R4}",
         {"options": {"no_such_option": 1}}, 400, "invalid_request", None, "Invalid field: options"),
        ("09_route_fallback_self", "PUT", f"/api/routes/{R4}",
         {"fallbacks": [R4]}, 400, "invalid_request", None, "Invalid field: fallbacks"),
        ("10_route_create_b", "POST", "/api/routes",
         {"name": R2, "targets": targets}, 200, None, None, None),
        ("11_route_fallback_b_to_a", "PUT", f"/api/routes/{R2}",
         {"fallbacks": [R1]}, 200, None, None, None),
        ("12_route_fallback_two_way", "PUT", f"/api/routes/{R1}",
         {"fallbacks": [R2]}, 200, None, None, None),
        ("12b_route_get_a", "GET", f"/api/routes/{R1}", None, 200, None, None, None),
        ("13a_error_zh_header", "POST", "/api/routes", {"targets": targets},
         400, "invalid_request", "zh-CN", None),
        ("13b_error_zh_query", "POST", "/api/routes?lang=zh", {"targets": targets},
         400, "invalid_request", None, None),
        ("14_route_get_missing", "GET", "/api/routes/golden-tmp-not-exist", None,
         404, "not_found", None, None),
        ("15_cred_delete_referenced", "DELETE", f"/api/credentials/{c}", None,
         400, "invalid_request", None, "In use by"),
        ("16_route_delete_d", "DELETE", f"/api/routes/{R4}", None, 200, None, None, None),
        ("17_route_create_c", "POST", "/api/routes",
         {"name": R3, "targets": targets}, 200, None, None, None),
        ("18_route_delete_c", "DELETE", f"/api/routes/{R3}", None, 200, None, None, None),
        ("19_route_delete_a_referenced", "DELETE", f"/api/routes/{R1}", None,
         400, "invalid_request", None, "In use by"),
        ("20_route_clear_fallbacks_a", "PUT", f"/api/routes/{R1}",
         {"fallbacks": []}, 200, None, None, None),
        ("21_route_clear_fallbacks_b", "PUT", f"/api/routes/{R2}",
         {"fallbacks": []}, 200, None, None, None),
        ("22_route_delete_a", "DELETE", f"/api/routes/{R1}", None, 200, None, None, None),
        ("23_route_delete_a_again", "DELETE", f"/api/routes/{R1}", None,
         200, None, None, None),
        ("24_route_delete_b", "DELETE", f"/api/routes/{R2}", None, 200, None, None, None),
        ("25_cred_delete", "DELETE", f"/api/credentials/{c}", None, 200, None, None, None),
        ("26_cred_delete_again", "DELETE", f"/api/credentials/{c}", None,
         200, None, None, None),
        ("27_routes_list_clean", "GET", "/api/routes", None, 200, None, None, None),
    ]


def write_step(out: Path, name: str, method: str, path: str, body, r, expect, exp_code, lang,
               exp_msg=None):
    d = out / name
    d.mkdir(parents=True, exist_ok=True)
    (d / "request.json").write_text(json.dumps(
        {"method": method, "path": path, "lang": lang, "body": body},
        ensure_ascii=False, indent=2) + "\n", encoding="utf-8")
    raw = normalize.scrub(r.body)
    (d / "response.raw.body").write_bytes(raw)
    ct = r.header("content-type")
    (d / "response.meta.json").write_text(json.dumps({
        "status": r.status, "content_type": ct, "duration_ms": r.duration_ms,
        "bytes": len(r.body), "transport_error": r.transport_error,
        "headers": {k.lower(): normalize.scrub(v.encode()).decode("utf-8", "replace")
                    for k, v in r.header_map().items()},
    }, ensure_ascii=False, indent=2) + "\n", encoding="utf-8")

    parsed, code = None, None
    msg = None
    try:
        parsed = json.loads(raw)
        code = ((parsed or {}).get("error") or {}).get("code") if isinstance(parsed, dict) else None
        msg = ((parsed or {}).get("error") or {}).get("message") if isinstance(parsed, dict) else None
        (d / "response.body.json").write_text(
            json.dumps(parsed, ensure_ascii=False, indent=2) + "\n", encoding="utf-8")
        (d / "normalized.body.json").write_text(json.dumps(
            normalize.normalize_json(parsed)[0], ensure_ascii=False, indent=2) + "\n",
            encoding="utf-8")
    except json.JSONDecodeError:
        pass

    checks = {"status_match": True, "code_match": True, "message_match": True}
    if expect is not None:
        checks["status_match"] = r.status == expect
    if exp_code is not None:
        checks["code_match"] = code == exp_code
    if exp_msg is not None:
        checks["message_match"] = exp_msg in (msg or "")
    (d / "contract.json").write_text(json.dumps({
        "step": name, "method": method, "path": path, "lang": lang,
        "expected_status": expect, "expected_error_code": exp_code,
        "expected_message_contains": exp_msg,
        "status": r.status, "error_code": code, "message": msg,
        "shape": normalize.shape(normalize.normalize_json(parsed)[0]) if parsed is not None else None,
        "checks": checks,
    }, ensure_ascii=False, indent=2) + "\n", encoding="utf-8")
    return checks, code


def cleanup(a: Admin, cred_id: str | None, out: Path) -> None:
    # 先解除回退引用，否则被引用的路由无法删除（"In use by"）
    for r in (R1, R2, R3, R4):
        a.call("PUT", f"/api/routes/{r}", {"fallbacks": []})
    for r in (R2, R1, R4, R3):
        a.call("DELETE", f"/api/routes/{r}")
    if cred_id:
        a.call("DELETE", f"/api/credentials/{cred_id}")
    # 确认清理干净
    left = a.call("GET", "/api/routes")
    names = [x.get("name") for x in json.loads(left.body)] if left.status == 200 else []
    leftover = [n for n in names if n and n.startswith("golden-tmp-")]
    creds = a.call("GET", "/api/credentials")
    cnames = [x.get("name") for x in json.loads(creds.body)] if creds.status == 200 else []
    leftover += [n for n in cnames if n and n.startswith("golden-tmp-")]
    (out / "cleanup.json").write_text(json.dumps({
        "leftover_tmp_routes": leftover,
        "ok": not leftover,
    }, ensure_ascii=False, indent=2) + "\n", encoding="utf-8")


def main() -> int:
    ap = argparse.ArgumentParser()
    ap.add_argument("--base", default=os.environ.get("LITEGATE_BASE", ""))
    ap.add_argument("--user", default=os.environ.get("LITEGATE_ADMIN_USER", "admin"))
    ap.add_argument("--password", default=os.environ.get("LITEGATE_ADMIN_PASS", ""))
    ap.add_argument("--out", default="golden/admin.write")
    ap.add_argument("--timeout", type=float, default=60.0)
    args = ap.parse_args()
    if not args.base or not args.password:
        print("缺少 LITEGATE_BASE / LITEGATE_ADMIN_PASS", file=sys.stderr)
        return 2

    a = Admin(args.base, args.user, args.password, args.timeout)
    out = Path(args.out)
    out.mkdir(parents=True, exist_ok=True)

    # 预清理：避免历史残留（先解引用再删）
    for r in (R1, R2, R3, R4):
        a.call("PUT", f"/api/routes/{r}", {"fallbacks": []})
        a.call("DELETE", f"/api/routes/{r}")

    cred_id = None
    results = []
    try:
        # 03 步创建凭证后才能拿到 id，这里单独执行
        pre = a.call("POST", "/api/credentials",
                     {"name": CRED, "provider": "seppia", "protocol": "openai",
                      "base_url": "http://127.0.0.1:9/v1", "api_key": "sk-golden-tmp-not-used"})
        if pre.status == 200:
            cred_id = json.loads(pre.body).get("id")
        else:
            # 可能已存在：按名字找出来
            lst = a.call("GET", "/api/credentials")
            for c in json.loads(lst.body):
                if c.get("name") == CRED:
                    cred_id = c.get("id")

        for name, method, path, body, expect, exp_code, lang, exp_msg in steps(cred_id):
            if name == "03_cred_create":
                checks, code = write_step(out, name, method, path, body, pre, expect,
                                          exp_code, lang, exp_msg)
                results.append((name, pre.status, code, checks))
                print(f"  {name}: status={pre.status} code={code}")
                continue
            r = a.call(method, path, body, lang)
            checks, code = write_step(out, name, method, path, body, r, expect,
                                      exp_code, lang, exp_msg)
            results.append((name, r.status, code, checks))
            flag = "OK  " if all(checks.values()) else "FAIL"
            print(f"  {flag} {name}: status={r.status} code={code}")
    finally:
        cleanup(a, cred_id, out)

    bad = [x for x in results if not all(x[3].values())]
    print(f"[m2] 步骤 {len(results)}，断言不符 {len(bad)}")
    return 0 if not bad else 1


if __name__ == "__main__":
    sys.exit(main())
