#!/usr/bin/env python3
"""A/B/C/D 批次录制与回放（有序写链路 + 结构化比对）。

用法：
  # 录制（Erlang oracle）
  LITEGATE_BASE=https://... LITEGATE_ADMIN_PASS=... \
    python3 collector/batch_suite.py record --batch A,B,C,D --out golden/batches

  # 回放（Go 实例）
  python3 collector/batch_suite.py replay --base http://127.0.0.1:4112 \
    --password <go-admin-pass> --batch A,B,C,D --golden golden/batches --out reports/batches

原则：
  - 只创建 `golden-tmp-*` 资源，finally 清理并核对无残留；
  - 录制侧与回放侧各自创建自己的网关 Key，互不复用；
  - 口令、明文 Key 不落盘：request.json 中替换为占位符，response 落盘前 scrub；
  - 不产生 SKIP：前置失败会连带后续步骤 FAIL（缺 id 等），并如实计数。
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
from batches import BATCHES

TMP = "golden-tmp-"
BOUNDARY = "----goldenboundary"


def dump(path: Path, obj) -> None:
    path.write_text(json.dumps(obj, ensure_ascii=False, indent=2) + "\n", encoding="utf-8")


def fill(value, variables: dict[str, str]):
    if isinstance(value, str):
        out = value
        for k, v in variables.items():
            out = out.replace("{" + k + "}", str(v))
        return out
    if isinstance(value, list):
        return [fill(v, variables) for v in value]
    if isinstance(value, dict):
        return {k: fill(v, variables) for k, v in value.items()}
    return value


def pick(obj, expr: str):
    if expr.startswith("find:"):
        field, want = expr[5:].split("=", 1)
        if isinstance(obj, list):
            for item in obj:
                if isinstance(item, dict) and str(item.get(field)) == want:
                    return item.get("id")
        return None
    cur = obj
    for part in expr.split("."):
        if isinstance(cur, dict):
            cur = cur.get(part)
        elif isinstance(cur, list) and part.isdigit():
            cur = cur[int(part)]
        else:
            return None
    return cur


def shape_of(obj) -> dict[str, str]:
    return normalize.shape(normalize.normalize_json(obj)[0]) if obj is not None else {}


def envelope_of(obj) -> dict:
    root = obj if isinstance(obj, dict) else {}
    return {"root_keys": sorted(root.keys()),
            "scalar_types": {k: normalize.type_name(v) for k, v in root.items()
                             if not isinstance(v, (dict, list))},
            "array_keys": sorted(k for k, v in root.items() if isinstance(v, list)),
            "object_keys": sorted(k for k, v in root.items() if isinstance(v, dict))}


def error_of(obj):
    if isinstance(obj, dict) and isinstance(obj.get("error"), dict):
        e = obj["error"]
        return {"code": e.get("code"), "type": e.get("type"), "message": e.get("message")}
    return None


def diff_values(golden, actual, path="") -> list[str]:
    diffs = []
    if type(golden) is not type(actual) and not (
            isinstance(golden, (int, float)) and isinstance(actual, (int, float))):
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


class Client:
    def __init__(self, base: str, user: str, password: str, timeout: float):
        self.base = base.rstrip("/")
        self.timeout = timeout
        self.token = None
        self.user = user
        self.password = password

    def raw(self, method: str, path: str, headers: dict | None, body: bytes | None):
        h = {"Accept": "application/json", **(headers or {})}
        return httpc.request(method, self.base + path, h, body, self.timeout)

    def login(self, user: str, password: str):
        r = self.raw("POST", "/api/auth/login", {"Content-Type": "application/json"},
                     json.dumps({"username": user, "password": password}).encode())
        if r.status == 200:
            self.token = json.loads(r.body).get("token")
        return r

    def admin(self, method: str, path: str, body=None, headers: dict | None = None):
        h = dict(headers or {})
        if body is not None:
            h["Content-Type"] = "application/json"
        if self.token:
            h["Authorization"] = f"Bearer {self.token}"
        data = json.dumps(body, ensure_ascii=False).encode() if body is not None else None
        return self.raw(method, path, h, data)


def subst_admin(value, admin_pass: str):
    """把 <ADMIN_PASS> 占位替换为真实口令；只用于实际请求体，不用于落盘描述。"""
    if isinstance(value, str):
        return value.replace("<ADMIN_PASS>", admin_pass)
    if isinstance(value, list):
        return [subst_admin(v, admin_pass) for v in value]
    if isinstance(value, dict):
        return {k: subst_admin(v, admin_pass) for k, v in value.items()}
    return value


def build_body(step, variables: dict[str, str]) -> tuple[bytes | None, dict[str, str], dict | None]:
    """返回 (body_bytes, headers, 落盘用 body描述)。落盘描述绝不包含真实口令。"""
    if step.get("multipart") is not None:
        fields = fill(step["multipart"], variables)
        fields = subst_admin(fields, variables.get("<ADMIN_PASS>", ""))
        chunks = []
        for name, value in fields.items():
            chunks.append(f"--{BOUNDARY}\r\nContent-Disposition: form-data; "
                          f"name=\"{name}\"\r\n\r\n{value}\r\n")
        chunks.append(f"--{BOUNDARY}--\r\n")
        body = "".join(chunks).encode()
        desc_fields = {k: ("<ADMIN_PASS>" if "<ADMIN_PASS>" in str(v) else v)
                       for k, v in fill(step["multipart"], variables).items()}
        return body, {"Content-Type": f"multipart/form-data; boundary={BOUNDARY}"}, \
            {"multipart": desc_fields}
    if step.get("body") is not None:
        desc_obj = fill(step["body"], variables)
        body_obj = subst_admin(desc_obj, variables.get("<ADMIN_PASS>", ""))
        return json.dumps(body_obj, ensure_ascii=False).encode(), \
            {"Content-Type": "application/json"}, {"body": desc_obj}
    return None, {}, {"body": None}


def headers_for(step, variables: dict[str, str], client: Client) -> dict[str, str]:
    h = dict(fill(step.get("headers") or {}, variables))
    auth = step.get("auth", "admin")
    if auth == "admin":
        h["Authorization"] = f"Bearer {client.token or ''}"
    elif auth == "gateway":
        h["Authorization"] = f"Bearer {variables.get('gw_key', '')}"
    elif auth == "var":
        h["Authorization"] = f"Bearer {variables.get(step.get('auth_var') or '', '')}"
    return h


def extract_capture(step, parsed, variables: dict[str, str]) -> None:
    for name, expr in (step.get("capture") or {}).items():
        val = pick(parsed, fill(expr, variables))
        if val:
            variables[name] = str(val)


def record_step(client: Client, step, variables: dict[str, str], out: Path) -> dict:
    body, bheaders, body_desc = build_body(step, variables)
    headers = headers_for(step, variables, client)
    headers.update(bheaders)
    path = fill(step["path"], variables)
    r = client.raw(step["method"], path, headers, body)
    raw = normalize.scrub(r.body)
    cdir = out / step["sid"]
    cdir.mkdir(parents=True, exist_ok=True)

    req_desc = {"step": step["sid"], "method": step["method"],
                "path_tpl": step["path"], "path": path, "auth": step.get("auth", "admin")}
    req_desc.update(body_desc)
    dump(cdir / "request.json", req_desc)

    ct = r.header("content-type") or ""
    (cdir / "response.raw.body").write_bytes(raw)
    dump(cdir / "response.meta.json", {
        "status": r.status, "content_type": ct, "duration_ms": r.duration_ms,
        "bytes": len(r.body), "transport_error": r.transport_error,
        "headers": {k.lower(): normalize.scrub(v.encode()).decode("utf-8", "replace")
                    for k, v in r.header_map().items()},
    })

    parsed = None
    if "json" in ct:
        try:
            parsed = json.loads(raw)
            dump(cdir / "response.body.json", parsed)
            norm, _ = normalize.normalize_json(parsed)
            dump(cdir / "normalized.body.json", norm)
        except json.JSONDecodeError:
            parsed = None
        mode = step.get("mode") or "strict"
        if mode == "auto":
            mode = "strict"
    else:
        mode = step.get("mode") or "binary"
        if mode == "auto":
            mode = "binary"

    # capture 必须从未脱敏的原始体里取（落盘体里的 token 已被 scrub 成 <SECRET>）
    raw_parsed = None
    if "json" in ct:
        try:
            raw_parsed = json.loads(r.body)
        except json.JSONDecodeError:
            raw_parsed = None

    contract = {
        "batch": out.name, "step": step["sid"], "method": step["method"],
        "path_tpl": step["path"], "auth": step.get("auth", "admin"),
        "status": r.status, "content_type": ct, "mode": mode,
        "transport_error": r.transport_error,
        "error": error_of(parsed),
        "shape": shape_of(parsed) if parsed is not None else {},
        "envelope": envelope_of(parsed) if isinstance(parsed, dict) else {},
        "body_empty": len(r.body) == 0,
        "accepted_divergence": step.get("accepted_divergence"),
        "note": step.get("note", ""),
    }
    dump(cdir / "contract.json", contract)
    if raw_parsed is not None:
        extract_capture(step, raw_parsed, variables)
    elif step.get("capture"):
        raise SystemExit(f"{step['sid']}: 响应不可解析，无法 capture")

    checks = {"status_match": True}
    if step.get("expect") is not None:
        checks["status_match"] = r.status == step["expect"]
    contract["recorded_checks"] = checks
    dump(cdir / "contract.json", contract)
    return {"step": step["sid"], "status": r.status, "expect": step.get("expect"),
            "mode": mode, "checks": checks}


def compare(contract: dict, cdir: Path, r, step) -> tuple[str, list[str]]:
    diffs: list[str] = []
    ct = r.header("content-type") or ""
    accepted = contract.get("accepted_divergence")
    if accepted:
        ok = r.status == int(accepted.get("status"))
        if not ok:
            return "FAIL", [f"有意差异约定 status={accepted.get('status')}，实际 {r.status}"]
        return "PASS*", [f"有意差异：{accepted.get('reason')}"]
    if r.status != contract["status"]:
        diffs.append(f"status: golden={contract['status']} actual={r.status}")
    if r.transport_error:
        return "ERROR", [f"传输错误: {r.transport_error}"]

    mode = contract["mode"]
    raw = normalize.scrub(r.body)
    parsed = None
    if "json" in ct:
        try:
            parsed = json.loads(raw)
        except json.JSONDecodeError:
            diffs.append("响应不是合法 JSON")
    if contract.get("error") is not None:
        actual_err = error_of(parsed)
        if actual_err != contract["error"]:
            diffs += diff_values(contract["error"], actual_err, "$.error")
    gjson = "json" in (contract.get("content_type") or "")
    ajson = "json" in ct
    if gjson != ajson:
        diffs.append(f"content-type 家族不一致：golden={contract.get('content_type')} actual={ct}")
    if mode == "binary":
        if len(raw) == 0 != contract.get("body_empty"):
            diffs.append(f"响应体是否为空不一致：golden={contract.get('body_empty')} "
                         f"actual={len(raw) == 0}")
        gct = (contract.get("content_type") or "").split(";")[0]
        act = ct.split(";")[0]
        if gct and act and gct != act:
            diffs.append(f"content-type: {gct} -> {act}")
    elif parsed is not None:
        norm, _ = normalize.normalize_json(parsed)
        if mode == "strict":
            golden_norm = json.loads((cdir / "normalized.body.json").read_text(encoding="utf-8"))
            if norm != golden_norm:
                diffs += diff_values(golden_norm, norm, "$") or ["值不一致"]
        elif mode == "shape":
            gshape = contract.get("shape") or {}
            ashape = shape_of(parsed)
            if gshape != ashape:
                diffs += diff_values(gshape, ashape, "$shape")
        elif mode == "envelope":
            genv = contract.get("envelope") or {}
            aenv = envelope_of(parsed)
            if genv != aenv:
                diffs += diff_values(genv, aenv, "$")
    return ("PASS" if not diffs else "FAIL"), diffs


def replay_step(client: Client, step, variables: dict[str, str], golden: Path,
                out: Path) -> dict:
    body, bheaders, _ = build_body(step, variables)
    headers = headers_for(step, variables, client)
    headers.update(bheaders)
    path = fill(step["path"], variables)
    r = client.raw(step["method"], path, headers, body)

    cdir = golden / step["sid"]
    contract = json.loads((cdir / "contract.json").read_text(encoding="utf-8"))
    verdict, diffs = compare(contract, cdir, r, step)

    d = out / step["sid"]
    d.mkdir(parents=True, exist_ok=True)
    dump(d / "request.json", {"step": step["sid"], "method": step["method"],
                              "path": path, "auth": step.get("auth", "admin")})
    (d / "response.raw.body").write_bytes(normalize.scrub(r.body))
    dump(d / "response.meta.json", {"status": r.status, "content_type": r.header("content-type"),
                                    "duration_ms": r.duration_ms, "bytes": len(r.body)})
    parsed = None
    raw_ct = r.header("content-type") or ""
    if "json" in raw_ct:
        try:
            parsed = json.loads(normalize.scrub(r.body))
        except json.JSONDecodeError:
            parsed = None
    if step.get("capture"):
        try:
            raw_parsed = json.loads(r.body)
            extract_capture(step, raw_parsed, variables)
        except json.JSONDecodeError:
            pass
    return {"step": step["sid"], "status": r.status, "golden_status": contract["status"],
            "verdict": verdict, "diffs": diffs}


def cleanup(client: Client, variables: dict[str, str], out: Path) -> dict:
    deleted = {"routes": [], "credentials": [], "keys": [], "users": []}
    for kind, path in (("credentials", "/api/credentials"), ("keys", "/api/keys"),
                       ("users", "/api/users"), ("routes", "/api/routes")):
        r = client.admin("GET", path)
        if r.status != 200:
            continue
        items = json.loads(r.body)
        items = items if isinstance(items, list) else items.get("items", [])
        for item in items:
            name = item.get("name") or item.get("username") or ""
            if not name.startswith(TMP):
                continue
            ident = item.get("id") or item.get("name")
            if kind == "routes":
                client.admin("PUT", f"/api/routes/{ident}", {"fallbacks": []})
                client.admin("DELETE", f"/api/routes/{ident}")
            else:
                client.admin("DELETE", f"/api/{kind}/{ident}")
            deleted[kind].append(name)

    leftovers = {}
    for kind, path in (("credentials", "/api/credentials"), ("keys", "/api/keys"),
                       ("users", "/api/users"), ("routes", "/api/routes")):
        r = client.admin("GET", path)
        names = []
        if r.status == 200:
            items = json.loads(r.body)
            items = items if isinstance(items, list) else items.get("items", [])
            names = [i.get("name") or i.get("username") for i in items
                     if (i.get("name") or i.get("username") or "").startswith(TMP)]
        if names:
            leftovers[kind] = names
    res = {"deleted": deleted, "leftovers": leftovers, "ok": not leftovers}
    dump(out / "cleanup.json", res)
    return res


def main() -> int:
    ap = argparse.ArgumentParser()
    ap.add_argument("mode", choices=["record", "replay"])
    ap.add_argument("--base", default=os.environ.get("LITEGATE_BASE", ""))
    ap.add_argument("--user", default=os.environ.get("LITEGATE_ADMIN_USER", "admin"))
    ap.add_argument("--password", default=os.environ.get("LITEGATE_ADMIN_PASS", ""))
    ap.add_argument("--batch", default="A,B,C,D")
    ap.add_argument("--out", default=None)
    ap.add_argument("--golden", default="golden/batches")
    ap.add_argument("--timeout", type=float, default=120.0)
    args = ap.parse_args()
    if not args.base or not args.password:
        print("缺少 --base / --password（或 LITEGATE_BASE / LITEGATE_ADMIN_PASS）", file=sys.stderr)
        return 2

    batch_ids = [b.strip().upper() for b in args.batch.split(",") if b.strip()]
    for b in batch_ids:
        if b not in BATCHES:
            print(f"未知批次 {b}", file=sys.stderr)
            return 2

    client = Client(args.base, args.user, args.password, args.timeout)
    login = client.login(args.user, args.password)
    if login.status != 200:
        print(f"管理员登录失败 status={login.status} {login.body[:200]}", file=sys.stderr)
        return 3

    variables: dict[str, str] = {"gw_key": ""}
    admin_pass = args.password

    # 每个批次独立目录；录制写入 golden，回放写入 out/批次
    results = []
    try:
        kw = client.admin("POST", "/api/keys", {"name": TMP + "gw", "allowed_routes": "all"})
        if kw.status != 200:
            print(f"创建临时网关 Key 失败 status={kw.status} {kw.body[:200]}", file=sys.stderr)
            return 4
        variables["gw_key"] = json.loads(kw.body)["key"]

        for b in batch_ids:
            batch = BATCHES[b]
            out = (Path(args.out) if args.out else
                   (Path(args.golden) if args.mode == "record" else Path("reports/batches"))) / b.lower()
            out.mkdir(parents=True, exist_ok=True)
            print(f"[{args.mode}] 批次 {b}：{batch['title']}")
            for step in batch["steps"]:
                if args.mode == "record":
                    local_vars = dict(variables)
                    local_vars["<ADMIN_PASS>"] = admin_pass
                    res = record_step(client, step, local_vars, out)
                    variables = {k: v for k, v in local_vars.items() if k != "<ADMIN_PASS>"}
                    flag = "OK  " if all(res["checks"].values()) else "!!  "
                    print(f"  {flag}{step['sid']}: status={res['status']} "
                          f"expect={res['expect']} mode={res['mode']}")
                    results.append(res)
                else:
                    local_vars = dict(variables)
                    local_vars["<ADMIN_PASS>"] = admin_pass
                    res = replay_step(client, step, local_vars, Path(args.golden) / b.lower(), out)
                    variables = {k: v for k, v in local_vars.items() if k != "<ADMIN_PASS>"}
                    print(f"  {res['verdict']} {step['sid']}: status={res['status']} "
                          f"golden={res['golden_status']}")
                    for d in res["diffs"]:
                        print(f"        - {d}")
                    results.append(res)
    finally:
        clean = cleanup(client, variables, Path(args.out or (
            Path(args.golden) if args.mode == "record" else Path("reports/batches"))))
        print(f"[cleanup] ok={clean['ok']} leftovers={clean['leftovers']}")

    if args.mode == "record":
        bad = [r for r in results if not all(r["checks"].values())]
        print(f"[record] 步骤 {len(results)}，状态与预期不符 {len(bad)}")
        dump(Path(args.out or args.golden) / "index.json", {
            "generated_at_ms": int(time.time() * 1000),
            "base_url": args.base,
            "batches": batch_ids,
            "steps": results,
        })
        return 0 if not bad else 1

    total = len(results)
    passed = sum(1 for r in results if r["verdict"] in ("PASS", "PASS*"))
    intentional = sum(1 for r in results if r["verdict"] == "PASS*")
    failed = sum(1 for r in results if r["verdict"] == "FAIL")
    errors = sum(1 for r in results if r["verdict"] == "ERROR")
    summary = {"target": args.base, "total": total, "pass": passed, "fail": failed,
               "error": errors, "pass_rate": round(passed / total * 100, 2) if total else 0.0,
               "generated_at_ms": int(time.time() * 1000), "results": results}
    out_root = Path(args.out or "reports/batches")
    dump(out_root / f"batch_replay_{time.strftime('%Y%m%d-%H%M%S')}.json", summary)
    print(f"[replay] total={total} PASS={passed}（其中有意差异 {intentional}） "
          f"FAIL={failed} ERROR={errors}")
    return 0 if failed == 0 and errors == 0 else 1


if __name__ == "__main__":
    sys.exit(main())
