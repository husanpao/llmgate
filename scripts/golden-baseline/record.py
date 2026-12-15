#!/usr/bin/env python3
"""LiteGate 黄金基线采集器。

对每个用例记录：状态码 / 响应头 / 原始响应体 / SSE 原始帧 / 归一化结构 / 契约。
不改动 litegate 源码，不写入网关配置（除按需创建的临时测试 Key，由 revoke_key.py 撤销）。

用法：
  export LITEGATE_BASE=https://litegate.showserver.icu
  export LITEGATE_KEY=lgk-...
  export LITEGATE_ADMIN_USER=admin
  export LITEGATE_ADMIN_PASS=...
  python3 collector/record.py --out golden
"""
from __future__ import annotations

import argparse
import json
import os
import re
import sys
import time
from pathlib import Path
from urllib.parse import quote

import httpc
import normalize
import cases as cases_mod
from cases import CASES, Case

SECRET_PATTERNS = normalize.SECRET_PATTERNS


def scrub(data: bytes) -> bytes:
    return normalize.scrub(data)


class Ctx:
    def __init__(self, base: str, key: str, admin_user: str, admin_pass: str, route: str,
                 timeout: float):
        self.base = base.rstrip("/")
        self.key = key
        self.admin_user = admin_user
        self.admin_pass = admin_pass
        self.route = route
        self.timeout = timeout
        self.admin_token: str | None = None
        self.login_meta: dict | None = None

    def login(self) -> dict:
        body = json.dumps({"username": self.admin_user,
                           "password": self.admin_pass}).encode()
        resp = httpc.request("POST", self.base + "/api/auth/login",
                             {"Content-Type": "application/json"}, body, self.timeout)
        meta = {"status": resp.status, "duration_ms": resp.duration_ms,
                "transport_error": resp.transport_error}
        if resp.status == 200:
            data = json.loads(resp.body)
            self.admin_token = data.get("token")
            meta["role"] = (data.get("user") or {}).get("role")
        else:
            meta["error"] = scrub(resp.body[:400]).decode("utf-8", "replace")
        self.login_meta = meta
        return meta

    def headers_for(self, case: Case) -> dict[str, str]:
        h = {"Accept": "application/json, text/event-stream"}
        if case.body is not None or case.raw_body is not None:
            h["Content-Type"] = "application/json"
        h.update(case.headers)
        if case.auth == "gateway_bearer":
            h["Authorization"] = f"Bearer {self.key}"
        elif case.auth == "gateway_xapikey":
            h["x-api-key"] = self.key
        elif case.auth == "bad_bearer":
            h["Authorization"] = "Bearer lgk-invalid-000000000000"
        elif case.auth == "admin":
            h["Authorization"] = f"Bearer {self.admin_token or ''}"
        elif case.auth == "admin_none":
            pass
        return {k: v for k, v in h.items() if v != ""}


def request_headers_public(h: dict[str, str]) -> dict[str, str]:
    out = {}
    for k, v in h.items():
        if k.lower() in ("authorization", "x-api-key"):
            out[k] = "<GATEWAY_KEY>" if v.startswith("Bearer lgk-") or v.startswith("lgk-") \
                else ("<BAD_KEY>" if "invalid" in v else "<ADMIN_TOKEN>")
        else:
            out[k] = v
    return out


def dump(path: Path, obj) -> None:
    path.write_text(json.dumps(obj, ensure_ascii=False, indent=2) + "\n", encoding="utf-8")


def record_case(ctx: Ctx, case: Case, out_root: Path) -> dict:
    url = ctx.base + case.path + (("?" + case.query) if case.query else "")
    headers = ctx.headers_for(case)
    if case.raw_body is not None:
        body = case.raw_body
    elif case.body is not None:
        body = json.dumps(case.body, ensure_ascii=False).encode()
    else:
        body = None

    resp = None
    attempts = 0
    for attempts in range(1, 4):
        resp = httpc.request(case.method, url, headers, body, ctx.timeout)
        if resp.transport_error is None:
            break
        time.sleep(2 * attempts)

    assert resp is not None
    cdir = out_root / case.group / case.id
    cdir.mkdir(parents=True, exist_ok=True)

    # ---- 请求 ----
    body_literal = body.decode("utf-8", "replace") if body is not None else None
    try:
        body_json = json.loads(body) if body is not None else None
    except Exception:
        body_json = None
    dump(cdir / "request.json", {
        "method": case.method, "path": case.path, "query": case.query,
        "auth": case.auth, "headers": request_headers_public(headers),
        "body": body_literal,          # 逐字节还原，回放时原样发送
        "body_json": body_json,        # 便于阅读；仅当合法 JSON 时非空
        "stream": case.stream,
    })

    hmap = resp.header_map()
    stable = normalize.strip_volatile_headers(hmap)
    if "x-request-id" in hmap:
        stable["x-request-id"] = "<ID>"

    meta = {
        "case_id": case.id, "group": case.group, "endpoint": case.path,
        "method": case.method, "auth": case.auth,
        "status": resp.status, "reason": resp.reason, "http_version": resp.http_version,
        "content_type": hmap.get("content-type"),
        "duration_ms": resp.duration_ms, "ttft_ms": resp.ttft_ms,
        "bytes": len(resp.body), "chunks": resp.chunks,
        "attempts": attempts, "transport_error": resp.transport_error,
        "headers": {k: scrub(v.encode()).decode("utf-8", "replace") for k, v in hmap.items()},
        "stable_headers": stable,
        "expected_status": case.expected_status,
        "status_alts": list(case.status_alts),
        "expected_error_type": case.expected_error_type,
        "notes": case.notes, "tags": list(case.tags), "mode": case.mode,
    }

    body_saved = scrub(resp.body)
    (cdir / "response.raw.body").write_bytes(body_saved)

    contract: dict = {"case": case.id, "group": case.group, "method": case.method,
                      "path": case.path, "status": case.expected_status,
                      "status_alts": list(case.status_alts),
                      "content_type": stable.get("content-type"),
                      "stable_headers": stable, "mode": case.mode}

    is_sse = (hmap.get("content-type") or "").startswith("text/event-stream")
    # 流式请求也可能在开流前就失败：此时返回普通 JSON 错误体，按结构化比对而非 SSE
    if is_sse:
        effective_mode = "sse"
    elif case.mode == "metrics":
        effective_mode = "metrics"
    elif case.mode in ("shape", "envelope"):
        effective_mode = case.mode
    else:
        effective_mode = "strict"
    contract["mode"] = effective_mode
    meta["mode"] = effective_mode
    meta["stream_requested"] = case.stream
    if case.mode == "metrics":
        norm = normalize.normalize_metrics(body_saved.decode("utf-8", "replace"))
        dump(cdir / "normalized.metrics.json", norm)
        contract["metrics"] = {
            "metric_count": norm["metric_count"],
            "series_count": norm["series_count"],
            "types": norm["types"],
            "decl_order": norm["decl_order"],
            "series_order": norm["series_order"],
            "series_keys": [f'{s["name"]}|{json.dumps(s["labels"], sort_keys=True, ensure_ascii=False)}'
                            for s in norm["series"]],
        }
    elif is_sse:
        frames = normalize.parse_sse(body_saved)
        (cdir / "sse.raw.txt").write_bytes(body_saved)
        with (cdir / "sse.frames.jsonl").open("w", encoding="utf-8") as fh:
            for fr in frames:
                fh.write(json.dumps(fr, ensure_ascii=False) + "\n")
        norm_frames, sse_contract = normalize.normalize_sse(frames)
        dump(cdir / "normalized.sse.json", {"frames": norm_frames})
        contract["sse"] = {k: v for k, v in sse_contract.items() if k != "texts"}
        contract["texts"] = sse_contract.get("texts", {})
    else:
        ctype = hmap.get("content-type") or ""
        if "json" in ctype:
            try:
                parsed = json.loads(body_saved)
                (cdir / "response.body.json").write_text(
                    json.dumps(parsed, ensure_ascii=False, indent=2) + "\n", encoding="utf-8")
                norm, texts = normalize.normalize_json(parsed)
                dump(cdir / "normalized.body.json", norm)
                contract["shape"] = normalize.shape(norm)
                contract["texts"] = texts
                if "tool" in case.tags:
                    contract["tool_contract"] = normalize.extract_tool_contract(parsed, case.group)
                if case.mode == "envelope":
                    root = parsed if isinstance(parsed, dict) else {}
                    contract["envelope"] = {
                        "root_keys": sorted(root.keys()),
                        "scalar_types": {k: normalize.type_name(v) for k, v in root.items()
                                         if not isinstance(v, (dict, list))},
                        "array_keys": sorted(k for k, v in root.items() if isinstance(v, list)),
                        "object_keys": sorted(k for k, v in root.items() if isinstance(v, dict)),
                    }
            except json.JSONDecodeError:
                meta["json_parse_error"] = True
        else:
            (cdir / "response.body.txt").write_text(
                body_saved.decode("utf-8", "replace"), encoding="utf-8")

    # ---- 游标分页：用第一页返回的 next_cursor 取第二页 ----
    if case.follow_cursor:
        try:
            first = json.loads(body_saved)
            cursor = first.get("next_cursor")
        except Exception:
            cursor = None
        contract["page1_next_cursor_present"] = cursor is not None
        if cursor:
            url2 = (ctx.base + case.path + "&cursor=" +
                    quote(str(cursor), safe=""))
            r2 = httpc.request(case.method, url2, headers, None, ctx.timeout)
            b2 = scrub(r2.body)
            (cdir / "page2.raw.body").write_bytes(b2)
            meta2 = {"request_url": case.path + "&cursor=<CURSOR>",
                     "status": r2.status, "content_type": r2.header("content-type"),
                     "duration_ms": r2.duration_ms, "bytes": len(r2.body),
                     "transport_error": r2.transport_error}
            dump(cdir / "page2.meta.json", meta2)
            try:
                p2 = json.loads(b2)
                dump(cdir / "page2.normalized.json", normalize.normalize_json(p2)[0])
                contract["page2"] = {
                    "status": r2.status,
                    "root_keys": sorted(p2.keys()) if isinstance(p2, dict) else [],
                    "item_count": len(p2.get("items", [])) if isinstance(p2, dict) else 0,
                    "next_cursor_present": bool(p2.get("next_cursor")) if isinstance(p2, dict) else False,
                }
            except json.JSONDecodeError:
                meta2["json_parse_error"] = True

    # ---- 断言（记录时自检，不代表 Go 实现通过）----
    checks = {
        "status_match": resp.status == case.expected_status or resp.status in case.status_alts,
        "no_transport_error": resp.transport_error is None,
    }
    if case.status_alts:
        checks["used_alt_branch"] = resp.status != case.expected_status
    if case.expected_error_type:
        try:
            checks["error_type_match"] = (
                json.loads(body_saved)["error"]["type"] == case.expected_error_type)
        except Exception:
            checks["error_type_match"] = False
    contract["recorded_checks"] = checks
    dump(cdir / "response.meta.json", meta)
    dump(cdir / "contract.json", contract)

    return {
        "case_id": case.id, "group": case.group, "endpoint": case.path,
        "method": case.method, "tags": list(case.tags), "mode": case.mode,
        "status": resp.status, "expected_status": case.expected_status,
        "transport_error": resp.transport_error,
        "recorded_checks": checks,
        "duration_ms": resp.duration_ms, "ttft_ms": resp.ttft_ms, "bytes": len(resp.body),
        "dir": str(cdir.relative_to(out_root.parent)),
    }


def main() -> int:
    ap = argparse.ArgumentParser()
    ap.add_argument("--out", default="golden")
    ap.add_argument("--only", default=None, help="只跑匹配的 group 或 case_id（子串）")
    ap.add_argument("--ids", default=None, help="只跑指定 case_id（逗号分隔，需配合 --append）")
    ap.add_argument("--append", action="store_true", help="合并进已有 index.json 而不是覆盖")
    ap.add_argument("--tag", default=None, help="只跑含该 tag 的用例")
    ap.add_argument("--timeout", type=float, default=180.0)
    args = ap.parse_args()

    base = os.environ.get("LITEGATE_BASE", "").rstrip("/")
    key = os.environ.get("LITEGATE_KEY", "")
    admin_user = os.environ.get("LITEGATE_ADMIN_USER", "admin")
    admin_pass = os.environ.get("LITEGATE_ADMIN_PASS", "")
    route = os.environ.get("LITEGATE_ROUTE", "qwen4-35b-a3b")
    if not base or not key or not admin_pass:
        print("缺少环境变量 LITEGATE_BASE / LITEGATE_KEY / LITEGATE_ADMIN_PASS", file=sys.stderr)
        return 2

    ctx = Ctx(base, key, admin_user, admin_pass, route, args.timeout)
    login = ctx.login()
    if login["status"] != 200:
        print(f"管理员登录失败：{login}", file=sys.stderr)
        return 3

    out_root = Path(args.out)
    out_root.mkdir(parents=True, exist_ok=True)

    wanted = {x.strip() for x in args.ids.split(",")} if args.ids else None
    selected = [c for c in CASES
                if (not wanted or c.id in wanted)
                and (not args.only or args.only in c.group or args.only in c.id)
                and (not args.tag or args.tag in c.tags)]
    print(f"[record] 目标={base} 路由={route} 用例={len(selected)}/{len(CASES)}")

    results = []
    for i, case in enumerate(selected, 1):
        r = record_case(ctx, case, out_root)
        results.append(r)
        flag = "OK " if r["recorded_checks"]["status_match"] and r["recorded_checks"]["no_transport_error"] else "!! "
        print(f"  [{i:02d}/{len(selected)}] {flag}{case.group}/{case.id} "
              f"status={r['status']} exp={r['expected_status']} "
              f"{r['duration_ms']}ms ttft={r['ttft_ms']}")

    index_path = out_root / "index.json"
    merged = {}
    if args.append and index_path.exists():
        prev = json.loads(index_path.read_text(encoding="utf-8"))
        merged = {c["dir"]: c for c in prev.get("cases", [])}
        for r in results:
            merged[r["dir"]] = r
        all_cases = sorted(merged.values(), key=lambda c: (c["group"], c["case_id"]))
    else:
        all_cases = results

    dump(index_path, {
        "generated_at_ms": int(time.time() * 1000),
        "base_url": base,
        "route": route,
        "case_count": len(all_cases),
        "cases": all_cases,
    })
    bad = [r for r in results if not (r["recorded_checks"]["status_match"]
                                      and r["recorded_checks"]["no_transport_error"])]
    print(f"[record] 完成 {len(results)} 例，断言异常 {len(bad)} 例")
    return 0 if not bad else 1


if __name__ == "__main__":
    sys.exit(main())
