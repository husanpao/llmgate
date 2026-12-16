#!/usr/bin/env python3
"""管理面只读对比：状态码 + 字段集合 + 关键值（忽略时间戳/ID/随机值）。"""
from __future__ import annotations

import json
import sys
from pathlib import Path

import httpc
import normalize

ENDPOINTS = ["/api/settings", "/api/routes", "/api/credentials", "/api/keys",
             "/api/logs", "/api/sessions", "/api/usage", "/api/overview",
             "/api/catalog/models", "/api/health", "/api/store", "/api/live/state",
             "/api/middleware", "/api/redact/config", "/api/plans", "/api/balances",
             "/api/backups", "/api/unfit"]

SKIP_TOKENS = ("created_at", "updated_at", "id", "uid", "uuid", "time", "ts", "at",
               "expires", "uptime", "version", "commit", "build", "host", "url",
               "key", "hash", "masked", "hint", "prefix", "suffix", "nonce",
               "cursor", "total_tokens", "prompt_tokens", "completion_tokens",
               "input_tokens", "output_tokens", "cost", "usd", "spent", "request")


def login(base, user, password):
    r = httpc.request("POST", base + "/api/auth/login",
                      {"Content-Type": "application/json"},
                      json.dumps({"username": user, "password": password}).encode(), 30)
    if r.status != 200:
        raise SystemExit(f"{base} 登录失败 {r.status}")
    return json.loads(r.body)["token"]


def get(base, token, path):
    return httpc.request("GET", base + path, {"Authorization": f"Bearer {token}"}, None, 60)


def leaves(obj, prefix="$"):
    out = {}
    if isinstance(obj, dict):
        for k, v in obj.items():
            out.update(leaves(v, f"{prefix}.{k}"))
    elif isinstance(obj, list):
        for i, v in enumerate(obj):
            out.update(leaves(v, f"{prefix}[{i}]"))
    else:
        out[prefix] = obj
    return out


def skip(path: str) -> bool:
    low = path.lower()
    return any(t in low for t in SKIP_TOKENS)


def walk(node, prefix="$"):
    if isinstance(node, dict):
        d = {}
        for k, v in node.items():
            d.update(walk(v, f"{prefix}.{k}"))
        return d
    if isinstance(node, list):
        d = {}
        for v in node:
            d.update(walk(v, f"{prefix}[]"))
        return d
    return {prefix: type(node).__name__}


def main() -> int:
    go = sys.argv[1] if len(sys.argv) > 1 else "http://ddns.showserver.icu:21007"
    er = sys.argv[2] if len(sys.argv) > 2 else "https://litegate.showserver.icu"
    go_tok = login(go, "admin", __import__("os").environ["GO_PASS"])
    er_tok = login(er, "admin", __import__("os").environ["ER_PASS"])

    rows, diffs = [], []
    for p in ENDPOINTS:
        a = get(go, go_tok, p)
        b = get(er, er_tok, p)
        row = {"endpoint": p, "go_status": a.status, "er_status": b.status,
               "status_same": a.status == b.status}
        if a.status != b.status:
            diffs.append({"endpoint": p, "kind": "status",
                          "go": a.status, "erlang": b.status})
        for side, r in (("go", a), ("erlang", b)):
            ct = r.header("content-type") or ""
            row[f"{side}_json"] = "json" in ct
        if "json" in (a.header("content-type") or "") and \
                "json" in (b.header("content-type") or ""):
            ja = normalize.normalize_json(json.loads(a.body))[0]
            jb = normalize.normalize_json(json.loads(b.body))[0]
            sa, sb = walk(ja), walk(jb)
            missing = sorted(set(sb) - set(sa))
            extra = sorted(set(sa) - set(sb))
            row["missing_in_go"] = missing[:15]
            row["extra_in_go"] = extra[:15]
            if missing:
                diffs.append({"endpoint": p, "kind": "missing_in_go", "paths": missing[:15]})
            if extra:
                diffs.append({"endpoint": p, "kind": "extra_in_go", "paths": extra[:15]})
            la, lb = leaves(ja), leaves(jb)
            vdiff = []
            for path in sorted(set(la) & set(lb)):
                if skip(path) or "[" in path:
                    continue
                if type(la[path]) is type(lb[path]) and la[path] != lb[path]:
                    vdiff.append({"path": path, "go": la[path], "erlang": lb[path]})
            row["value_diffs"] = vdiff[:20]
            if vdiff:
                diffs.append({"endpoint": p, "kind": "value", "items": vdiff[:20]})
        rows.append(row)
        print(f"{p}: go={a.status} er={b.status} "
              f"missing={len(row.get('missing_in_go') or [])} "
              f"extra={len(row.get('extra_in_go') or [])} "
              f"value={len(row.get('value_diffs') or [])}")

    out = {"go": go, "erlang": er, "endpoints": rows, "diffs": diffs}
    Path("reports/admin_compare.json").write_text(
        json.dumps(out, ensure_ascii=False, indent=2) + "\n", encoding="utf-8")
    print(f"[admin] endpoints={len(rows)} diffs={len(diffs)}")
    return 0 if not diffs else 1


if __name__ == "__main__":
    sys.exit(main())
