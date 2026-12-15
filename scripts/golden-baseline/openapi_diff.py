#!/usr/bin/env python3
"""LiteGate OpenAPI 语义 diff。

对比两份 OpenAPI 文档，逐条输出差异：
  - info（title / version / description）
  - paths 与 method 增删
  - 每个 operation 的 summary / parameters / requestBody / responses / security / tags
  - requestBody 与 responses 中的示例（examples / example）逐路径比对
  - 错误码（4xx/5xx response 及 error.code 示例）

用法：
  python3 collector/openapi_diff.py --base repo --head live --out reports
  python3 collector/openapi_diff.py --base-file a.json --head-file b.json

退出码：0 无差异；1 有差异（便于 CI 卡口）。
"""
from __future__ import annotations

import argparse
import hashlib
import json
import os
import sys
from typing import Any

HTTP_METHODS = ("get", "post", "put", "patch", "delete", "head", "options")


def load(path: str) -> dict:
    with open(path, "rb") as fh:
        raw = fh.read()
    doc = json.loads(raw)
    doc["__sha256__"] = hashlib.sha256(raw).hexdigest()
    doc["__bytes__"] = len(raw)
    return doc


def flatten(node: Any, prefix: str = "") -> dict[str, Any]:
    """把嵌套结构摊平成 {dotted_path: scalar}，数组按索引展开。"""
    out: dict[str, Any] = {}
    if isinstance(node, dict):
        for k in sorted(node):
            out.update(flatten(node[k], f"{prefix}.{k}" if prefix else str(k)))
    elif isinstance(node, list):
        for i, v in enumerate(node):
            out.update(flatten(v, f"{prefix}[{i}]"))
    else:
        out[prefix] = node
    return out


def diff_scalar_maps(a: dict, b: dict, label: str) -> list[dict]:
    diffs = []
    for path in sorted(set(a) | set(b)):
        if path not in a:
            diffs.append({"scope": label, "kind": "added", "path": path, "head": b[path]})
        elif path not in b:
            diffs.append({"scope": label, "kind": "removed", "path": path, "base": a[path]})
        elif a[path] != b[path]:
            diffs.append({"scope": label, "kind": "changed", "path": path,
                          "base": a[path], "head": b[path]})
    return diffs


def ops(doc: dict) -> dict[tuple[str, str], dict]:
    out = {}
    for path, item in (doc.get("paths") or {}).items():
        for m in HTTP_METHODS:
            if m in item:
                out[(path, m)] = item[m]
    return out


def error_codes(doc: dict) -> dict[str, list[str]]:
    out = {}
    for (path, m), op in ops(doc).items():
        codes = sorted(c for c in (op.get("responses") or {})
                       if isinstance(c, str) and c[:1] in "45")
        if codes:
            out[f"{m.upper()} {path}"] = codes
    return out


def diff_docs(base: dict, head: dict) -> dict:
    result: dict[str, Any] = {
        "base": {"title": base.get("info", {}).get("title"),
                 "version": base.get("info", {}).get("version"),
                 "sha256": base.get("__sha256__"), "bytes": base.get("__bytes__"),
                 "path_count": len(base.get("paths") or {}),
                 "operation_count": len(ops(base))},
        "head": {"title": head.get("info", {}).get("title"),
                 "version": head.get("info", {}).get("version"),
                 "sha256": head.get("__sha256__"), "bytes": head.get("__bytes__"),
                 "path_count": len(head.get("paths") or {}),
                 "operation_count": len(ops(head))},
        "byte_identical": base.get("__sha256__") == head.get("__sha256__"),
        "diffs": [],
    }
    d: list[dict] = result["diffs"]

    # info
    d += diff_scalar_maps(flatten(base.get("info") or {}, "info"),
                          flatten(head.get("info") or {}, "info"), "info")

    # paths / methods
    b_ops, h_ops = ops(base), ops(head)
    for path, m in sorted(set(b_ops) - set(h_ops)):
        d.append({"scope": "operation", "kind": "removed", "path": f"{m.upper()} {path}"})
    for path, m in sorted(set(h_ops) - set(b_ops)):
        d.append({"scope": "operation", "kind": "added", "path": f"{m.upper()} {path}"})

    # operations
    for (path, m) in sorted(set(b_ops) & set(h_ops)):
        tag = f"{m.upper()} {path}"
        bo, ho = b_ops[(path, m)], h_ops[(path, m)]
        for key in ("summary", "description", "tags", "security", "operationId", "deprecated"):
            if bo.get(key) != ho.get(key):
                d.append({"scope": "operation", "kind": "changed", "path": f"{tag} · {key}",
                          "base": bo.get(key), "head": ho.get(key)})
        # parameters（按 name+in 归一，避免顺序噪声）
        def norm_params(op):
            return {(p.get("name"), p.get("in")): p for p in (op.get("parameters") or [])}
        bpara, hpara = norm_params(bo), norm_params(ho)
        for k in sorted(set(bpara) - set(hpara), key=str):
            d.append({"scope": "parameters", "kind": "removed", "path": f"{tag} · {k[1]}:{k[0]}"})
        for k in sorted(set(hpara) - set(bpara), key=str):
            d.append({"scope": "parameters", "kind": "added", "path": f"{tag} · {k[1]}:{k[0]}"})
        for k in sorted(set(bpara) & set(hpara), key=str):
            d += diff_scalar_maps(flatten(bpara[k], f"{tag} · param {k[1]}:{k[0]}"),
                                  flatten(hpara[k], f"{tag} · param {k[1]}:{k[0]}"), "parameters")
        # requestBody / responses（含示例与 schema）
        for section in ("requestBody", "responses"):
            d += diff_scalar_maps(flatten(bo.get(section) or {}, f"{tag} · {section}"),
                                  flatten(ho.get(section) or {}, f"{tag} · {section}"),
                                  section)

    # 组件与错误码
    d += diff_scalar_maps(flatten(base.get("components") or {}, "components"),
                          flatten(head.get("components") or {}, "components"), "components")
    d += diff_scalar_maps(flatten(base.get("servers") or {}, "servers"),
                          flatten(head.get("servers") or {}, "servers"), "servers")

    b_err, h_err = error_codes(base), error_codes(head)
    result["error_codes"] = {"base": b_err, "head": h_err,
                             "only_in_base": sorted(set(b_err) - set(h_err)),
                             "only_in_head": sorted(set(h_err) - set(b_err)),
                             "changed": sorted(k for k in set(b_err) & set(h_err)
                                               if b_err[k] != h_err[k])}
    return result


def to_markdown(res: dict) -> str:
    b, h = res["base"], res["head"]
    lines = ["# OpenAPI diff：仓库基线 vs 线上环境", "",
             "| 项 | 仓库基线 | 线上 |", "|---|---|---|",
             f"| title | {b['title']} | {h['title']} |",
             f"| version | {b['version']} | {h['version']} |",
             f"| sha256 | `{b['sha256'][:16]}…` | `{h['sha256'][:16]}…` |",
             f"| bytes | {b['bytes']} | {h['bytes']} |",
             f"| paths | {b['path_count']} | {h['path_count']} |",
             f"| operations | {b['operation_count']} | {h['operation_count']} |", "",
             f"字节级一致：**{'是' if res['byte_identical'] else '否'}**", "",
             f"语义差异条目：**{len(res['diffs'])}**", ""]
    if res["diffs"]:
        lines += ["| scope | kind | path | base | head |", "|---|---|---|---|---|"]
        for x in res["diffs"][:200]:
            def fmt(v):
                if v is None:
                    return ""
                s = json.dumps(v, ensure_ascii=False) if isinstance(v, (dict, list)) else str(v)
                return s.replace("|", "\\|")[:80]
            lines.append(f"| {x['scope']} | {x['kind']} | `{x['path']}` | {fmt(x.get('base'))} | {fmt(x.get('head'))} |")
    ec = res["error_codes"]
    lines += ["", "## 错误码覆盖", "",
              f"- 基线声明 4xx/5xx 的 operation 数：{len(ec['base'])}",
              f"- 线上声明 4xx/5xx 的 operation 数：{len(ec['head'])}",
              f"- 仅基线有：{ec['only_in_base'] or '无'}",
              f"- 仅线上有：{ec['only_in_head'] or '无'}",
              f"- 错误码集合不同：{ec['changed'] or '无'}"]
    return "\n".join(lines) + "\n"


def main() -> int:
    ap = argparse.ArgumentParser()
    ap.add_argument("--base-file", required=True)
    ap.add_argument("--head-file", required=True)
    ap.add_argument("--out", default="reports")
    ap.add_argument("--label", default="openapi")
    args = ap.parse_args()

    base, head = load(args.base_file), load(args.head_file)
    res = diff_docs(base, head)
    os.makedirs(args.out, exist_ok=True)
    with open(os.path.join(args.out, f"{args.label}_diff.json"), "w", encoding="utf-8") as fh:
        json.dump(res, fh, ensure_ascii=False, indent=2)
    with open(os.path.join(args.out, f"{args.label}_diff.md"), "w", encoding="utf-8") as fh:
        fh.write(to_markdown(res))
    print(f"[openapi-diff] 差异条目={len(res['diffs'])} 字节一致={res['byte_identical']} "
          f"version={res['base']['version']}->{res['head']['version']}")
    return 0 if not res["diffs"] else 1


if __name__ == "__main__":
    sys.exit(main())
