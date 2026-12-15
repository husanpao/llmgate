#!/usr/bin/env python3
"""回归比对器：把黄金样例对着任意目标（Go 重写实例 / 原 Erlang 实例）回放并逐项比对。

用法：
  LITEGATE_KEY=lgk-... LITEGATE_ADMIN_PASS=... \
  python3 collector/replay.py --base https://host --golden golden --out reports

判定口径：
  PASS      规范化结构、状态码、事件序列全部一致
  FAIL      结构/状态码/事件序列不一致（真实缺陷）
  ERROR     传输层不可达/超时（接口不可用，与 FAIL 分开统计）
  SKIP      不使用（本脚本不产生 SKIP）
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


def login(base: str, user: str, password: str, timeout: float) -> str | None:
    body = json.dumps({"username": user, "password": password}).encode()
    r = httpc.request("POST", base + "/api/auth/login",
                      {"Content-Type": "application/json"}, body, timeout)
    if r.status == 200:
        return json.loads(r.body).get("token")
    return None


def headers_for(auth: str, key: str, token: str | None, extra: dict, has_body: bool) -> dict:
    h = {"Accept": "application/json, text/event-stream"}
    if has_body:
        h["Content-Type"] = "application/json"
    h.update(extra or {})
    if auth == "gateway_bearer":
        h["Authorization"] = f"Bearer {key}"
    elif auth == "gateway_xapikey":
        h["x-api-key"] = key
    elif auth == "bad_bearer":
        h["Authorization"] = "Bearer lgk-invalid-000000000000"
    elif auth == "admin":
        h["Authorization"] = f"Bearer {token or ''}"
    return {k: v for k, v in h.items() if v != ""}


def diff_values(golden, actual, path="") -> list[str]:
    """逐路径报告差异，避免只给一句"值不一致"。"""
    diffs = []
    if type(golden) is not type(actual) and not (isinstance(golden, (int, float))
                                                 and isinstance(actual, (int, float))):
        return [f"{path or '$'}: 类型 {type(golden).__name__} -> {type(actual).__name__}"]
    if isinstance(golden, dict):
        for k in sorted(set(golden) | set(actual)):
            if k not in golden:
                diffs.append(f"{path}.{k}: 多余字段（golden 无）")
            elif k not in actual:
                diffs.append(f"{path}.{k}: 缺失字段")
            else:
                diffs += diff_values(golden[k], actual[k], f"{path}.{k}")
    elif isinstance(golden, list):
        if len(golden) != len(actual):
            diffs.append(f"{path}: 数组长度 {len(golden)} -> {len(actual)}")
        for i, (g, a) in enumerate(zip(golden, actual)):
            diffs += diff_values(g, a, f"{path}[{i}]")
    elif golden != actual:
        diffs.append(f"{path}: {golden!r} -> {actual!r}")
    return diffs


def envelope_of(body) -> dict:
    root = body if isinstance(body, dict) else {}
    return {"root_keys": sorted(root.keys()),
            "scalar_types": {k: normalize.type_name(v) for k, v in root.items()
                             if not isinstance(v, (dict, list))},
            "array_keys": sorted(k for k, v in root.items() if isinstance(v, list)),
            "object_keys": sorted(k for k, v in root.items() if isinstance(v, dict))}


def shapes_equal(golden: dict[str, str], actual: dict[str, str]) -> tuple[bool, list[str]]:
    diffs = []
    for path in sorted(set(golden) | set(actual)):
        g, a = golden.get(path), actual.get(path)
        if g != a:
            diffs.append(f"{path}: golden={g} actual={a}")
    return not diffs, diffs


def compare_sse(golden: dict, raw: bytes) -> tuple[bool, list[str]]:
    frames = normalize.parse_sse(raw)
    _, contract = normalize.normalize_sse(frames)
    diffs: list[str] = []
    g = golden.get("sse") or {}

    if g.get("has_done") != contract["has_done"]:
        diffs.append(f"has_done: golden={g.get('has_done')} actual={contract['has_done']}")
    for field in ("distinct_events", "data_type_values", "delta_keys"):
        gv, av = g.get(field) or [], contract[field]
        if list(gv) != list(av):
            diffs.append(f"{field}: golden={gv} actual={av}")
    if g.get("first_event") != contract["first_event"]:
        diffs.append(f"first_event: golden={g.get('first_event')} actual={contract['first_event']}")
    if g.get("last_event") != contract["last_event"]:
        diffs.append(f"last_event: golden={g.get('last_event')} actual={contract['last_event']}")
    gk = g.get("per_event_top_keys") or {}
    for ev, keys in gk.items():
        ak = contract["per_event_top_keys"].get(ev)
        if ak is None:
            diffs.append(f"缺少事件 '{ev or '(data)'}'")
        elif set(keys) != set(ak):
            diffs.append(f"事件 '{ev or '(data)'}' 顶层键不一致 "
                         f"golden={sorted(set(keys) ^ set(ak))}")
    return not diffs, diffs


def compare_metrics(golden: dict, raw: bytes) -> tuple[bool, list[str]]:
    norm = normalize.normalize_metrics(raw.decode("utf-8", "replace"))
    g = golden.get("metrics") or {}
    diffs = []
    gk = {k.split("|", 1)[0] for k in g.get("series_keys", [])}
    ak = {s["name"] for s in norm["series"]}
    missing = sorted(gk - ak)
    added = sorted(ak - gk)
    # 指标家族的出现与否取决于当次流量（如 litegate_out_qpm 仅在出站限流时出现），
    # 因此集合差异只作告警；格式 / 类型 / 声明顺序仍是硬校验
    for name in missing:
        diffs.append(f"[warn] 本次未出现指标: {name}")
    for name in sorted(gk & ak):
        gt = g["types"].get(name)
        at = norm["types"].get(name)
        if gt != at:
            diffs.append(f"指标 {name} 类型 {gt} -> {at}")
    for name in added:
        diffs.append(f"[warn] 新增指标: {name}")
    shared = [d for d in g.get("decl_order", []) if d.split(" ", 1)[1] in (gk & ak)]
    actual_order = [d for d in norm["decl_order"] if d.split(" ", 1)[1] in (gk & ak)]
    if shared != actual_order:
        diffs.append("HELP/TYPE 声明顺序不一致")
    hard = [d for d in diffs if not d.startswith("[warn]")]
    return not hard, diffs


def main() -> int:
    ap = argparse.ArgumentParser()
    ap.add_argument("--base", required=True)
    ap.add_argument("--golden", default="golden")
    ap.add_argument("--out", default="reports")
    ap.add_argument("--key", default=os.environ.get("LITEGATE_KEY", ""))
    ap.add_argument("--admin-user", default=os.environ.get("LITEGATE_ADMIN_USER", "admin"))
    ap.add_argument("--admin-pass", default=os.environ.get("LITEGATE_ADMIN_PASS", ""))
    ap.add_argument("--model-override", default=None, help="替换请求体里的 model（目标实例路由名不同）")
    ap.add_argument("--timeout", type=float, default=180.0)
    args = ap.parse_args()

    golden_root = Path(args.golden)
    index = json.loads((golden_root / "index.json").read_text(encoding="utf-8"))
    token = login(args.base, args.admin_user, args.admin_pass, args.timeout) \
        if args.admin_pass else None

    results = []
    for entry in index["cases"]:
        cdir = golden_root.parent / entry["dir"]
        req = json.loads((cdir / "request.json").read_text(encoding="utf-8"))
        contract = json.loads((cdir / "contract.json").read_text(encoding="utf-8"))

        body_obj = req.get("body")
        if isinstance(body_obj, dict):
            body_obj = json.dumps(body_obj, ensure_ascii=False)
        if isinstance(body_obj, str) and args.model_override:
            try:
                parsed_req = json.loads(body_obj)
                if isinstance(parsed_req, dict) and "model" in parsed_req:
                    parsed_req["model"] = args.model_override
                    body_obj = json.dumps(parsed_req, ensure_ascii=False)
            except json.JSONDecodeError:
                pass
        body = body_obj.encode() if isinstance(body_obj, str) else None

        url = args.base.rstrip("/") + req["path"] + (("?" + req["query"]) if req.get("query") else "")
        hdrs = headers_for(req["auth"], args.key, token, req.get("headers"), body is not None)

        r = httpc.request(req["method"], url, hdrs, body, args.timeout)
        if r.transport_error:
            results.append({"case": entry["case_id"], "group": entry["group"],
                            "verdict": "ERROR", "detail": r.transport_error})
            print(f"  ERROR {entry['group']}/{entry['case_id']}: {r.transport_error}")
            continue

        diffs: list[str] = []
        branch = "primary"
        alts = contract.get("status_alts") or []
        if r.status != contract["status"]:
            if r.status in alts:
                branch = "alt"
                # 已知双分支契约：另一分支必须是"错误语义"，不能是正常响应
                text = r.body.decode("utf-8", "replace")
                if '"error"' not in text and "event: error" not in text:
                    diffs.append(f"替代分支 {r.status} 未携带错误载荷")
            else:
                diffs.append(f"status: golden={contract['status']} actual={r.status}")

        mode = contract.get("mode")
        warnings: list[str] = []
        if branch == "alt":
            # 已知双分支：另一分支传输形态不同（SSE vs JSON），不做结构比对，
            # 但已在上方断言其携带错误载荷
            pass
        elif mode == "metrics":
            ok, d = compare_metrics(contract, r.body)
            diffs += d
        elif mode == "sse":
            ok, d = compare_sse(contract, r.body)
            diffs += d
        else:
            try:
                parsed = json.loads(normalize.scrub(r.body))
            except json.JSONDecodeError:
                parsed = None
                diffs.append("响应不是合法 JSON")
            if parsed is not None:
                norm, _ = normalize.normalize_json(parsed)
                if contract.get("tool_contract") is not None:
                    # 工具用例：只硬校验工具名与参数键集合（思考块数量随模型波动）
                    diffs += diff_values(contract["tool_contract"],
                                         normalize.extract_tool_contract(parsed, entry["group"]), "$tool")
                elif mode == "strict":
                    golden_norm = json.loads((cdir / "normalized.body.json").read_text(encoding="utf-8"))
                    if norm != golden_norm:
                        diffs += diff_values(golden_norm, norm, "$") or ["值不一致"]
                elif mode == "envelope":
                    diffs += diff_values(contract.get("envelope") or {}, envelope_of(parsed), "$")
                else:
                    ok2, sd = shapes_equal(contract.get("shape") or {}, normalize.shape(norm))
                    diffs += sd

        warnings = [d for d in diffs if d.startswith("[warn]")]
        diffs = [d for d in diffs if not d.startswith("[warn]")]
        verdict = "PASS" if not diffs else "FAIL"
        results.append({"case": entry["case_id"], "group": entry["group"], "verdict": verdict,
                        "status": r.status, "expected_status": contract["status"],
                        "branch": branch, "warnings": warnings,
                        "duration_ms": r.duration_ms, "diffs": diffs})
        mark = "PASS " if verdict == "PASS" else "FAIL "
        if branch == "alt":
            mark = "PASS*"  # 走了已知替代分支
        print(f"  {mark}{entry['group']}/{entry['case_id']} status={r.status}"
              + ("（替代分支）" if branch == "alt" else ""))
        for d in diffs:
            print(f"        - {d}")

    total = len(results)
    passed = sum(1 for r in results if r["verdict"] == "PASS")
    failed = sum(1 for r in results if r["verdict"] == "FAIL")
    errors = sum(1 for r in results if r["verdict"] == "ERROR")
    summary = {"target": args.base, "total": total, "pass": passed, "fail": failed,
               "error": errors, "pass_rate": round(passed / total * 100, 2) if total else 0.0,
               "generated_at_ms": int(time.time() * 1000), "results": results}
    out = Path(args.out)
    out.mkdir(parents=True, exist_ok=True)
    stamp = time.strftime("%Y%m%d-%H%M%S")
    (out / f"replay_{stamp}.json").write_text(json.dumps(summary, ensure_ascii=False, indent=2) + "\n",
                                              encoding="utf-8")
    print(f"\n[replay] total={total} PASS={passed} FAIL={failed} ERROR(接口不可用)={errors} "
          f"通过率={summary['pass_rate']}%")
    return 0 if failed == 0 and errors == 0 else (1 if failed else 2)


if __name__ == "__main__":
    sys.exit(main())
