#!/usr/bin/env python3
"""协议层取证：字段顺序 / 浮点写法 / 工具 arguments 键顺序。

对应 4 个待确认项的 1–3 项，直接读 raw 响应体（保留原始字节顺序），
不使用会丢序的普通 json 解析。
"""
from __future__ import annotations

import json
import sys
from collections import OrderedDict
from pathlib import Path

import normalize


class FloatLit(str):
    """保留源代码中的浮点字面量写法（1.0 / 1e-07）。"""

    def __repr__(self) -> str:
        return f"FLOAT({str(self)})"


def parse_ordered(raw: str):
    return json.loads(raw, object_pairs_hook=OrderedDict, parse_float=FloatLit)


def walk(node, path, orders, floats):
    if isinstance(node, dict):
        orders[path] = list(node.keys())
        for k, v in node.items():
            walk(v, f"{path}.{k}" if path else k, orders, floats)
    elif isinstance(node, list):
        for v in node:
            walk(v, f"{path}[]", orders, floats)
    elif isinstance(node, FloatLit):
        floats[path] = str(node)


def analyse_case(cdir: Path) -> dict | None:
    meta_p, raw_p = cdir / "response.meta.json", cdir / "response.raw.body"
    if not meta_p.exists() or not raw_p.exists():
        return None
    meta = json.loads(meta_p.read_text(encoding="utf-8"))
    raw = raw_p.read_bytes().decode("utf-8", "replace")
    out = {"case": str(cdir), "content_type": meta.get("content_type"),
           "status": meta.get("status"), "orders": {}, "floats": {}, "tool_args": []}

    def scan(text: str, prefix: str) -> None:
        try:
            doc = parse_ordered(text)
        except Exception:
            return
        orders, floats = {}, {}
        walk(doc, "", orders, floats)
        for k, v in orders.items():
            out["orders"][f"{prefix}{k}"] = v
        for k, v in floats.items():
            out["floats"][f"{prefix}{k}"] = v
        # 工具调用参数
        if isinstance(doc, dict):
            for ch in (doc.get("choices") or []):
                msg = (ch or {}).get("message") or {}
                for tc in (msg.get("tool_calls") or []):
                    fn = tc.get("function") or {}
                    out["tool_args"].append({"via": f"{prefix}chat.message.tool_calls",
                                             "name": fn.get("name"),
                                             "arguments": fn.get("arguments")})
                for tc in ((ch or {}).get("delta") or {}).get("tool_calls") or []:
                    fn = tc.get("function") or {}
                    if fn.get("arguments"):
                        out["tool_args"].append({"via": f"{prefix}chat.delta.tool_calls",
                                                 "name": fn.get("name"),
                                                 "arguments": fn.get("arguments")})
            for item in (doc.get("output") or []):
                if item.get("type") == "function_call":
                    out["tool_args"].append({"via": f"{prefix}responses.output.function_call",
                                             "name": item.get("name"),
                                             "arguments": item.get("arguments")})
            if doc.get("type") == "message":
                for blk in (doc.get("content") or []):
                    if blk.get("type") == "tool_use":
                        out["tool_args"].append({"via": f"{prefix}anthropic.content.tool_use",
                                                 "name": blk.get("name"),
                                                 "input": blk.get("input"),
                                                 "input_key_order": list((blk.get("input") or {}).keys())})

    if (meta.get("content_type") or "").startswith("text/event-stream"):
        for i, fr in enumerate(normalize.parse_sse(raw.encode())):
            if fr["data"] and fr["data"] != "[DONE]":
                scan(fr["data"], "frame[*].")
    elif "json" in (meta.get("content_type") or ""):
        scan(raw, "")
    return out


SKIP_DIRS = ("admin/openapi",)  # OpenAPI 文档本身不是协议响应，且会把顺序表撑爆


def main(root: str = "golden", outdir: str = "reports") -> int:
    base = Path(root)
    results = []
    for cdir in sorted({p.parent for p in base.glob("*/*/response.meta.json")}):
        if any(s in str(cdir) for s in SKIP_DIRS):
            continue
        r = analyse_case(cdir)
        if r:
            results.append(r)

    # 汇总：字段顺序（取每个路径的首个出现顺序，按用例去重）
    order_index: dict[str, dict] = {}
    float_index: dict[str, dict] = {}
    for r in results:
        for path, keys in r["orders"].items():
            order_index.setdefault(path, {"keys": keys, "examples": []})
            if len(order_index[path]["examples"]) < 3:
                order_index[path]["examples"].append(r["case"])
        for path, lit in r["floats"].items():
            float_index.setdefault(path, {}).setdefault(lit, []).append(r["case"])

    lines = ["# 协议层取证：字段顺序 / 浮点 / 工具参数", "",
             f"扫描用例目录 {len(results)} 个", ""]
    lines += ["## 1. 字段顺序（原始字节顺序）", "",
              "| 路径 | 键顺序 |", "|---|---|"]
    for path, info in sorted(order_index.items()):
        lines.append(f"| `{path}` | {' → '.join(info['keys'])} |")

    lines += ["", "## 2. 浮点字面量写法", "",
              "| 路径 | 字面量 | 出现次数 |", "|---|---|---|"]
    if float_index:
        for path, lits in sorted(float_index.items()):
            for lit, cases in lits.items():
                lines.append(f"| `{path}` | `{lit}` | {len(cases)} |")
    else:
        lines.append("| （无） | — | 0 |")

    lines += ["", "## 3. 工具 arguments 键顺序", "",
              "| 用例 | 通道 | 工具 | 参数原文 | 键顺序 |", "|---|---|---|---|---|"]
    for r in results:
        for t in r["tool_args"]:
            args = t.get("arguments")
            if isinstance(args, str):
                try:
                    order = list(json.loads(args, object_pairs_hook=OrderedDict).keys())
                except Exception:
                    order = []
                shown = args
            else:
                order = t.get("input_key_order") or []
                shown = json.dumps(t.get("input"), ensure_ascii=False)
            lines.append(f"| {r['case'].split('/', 1)[1]} | {t['via']} | {t.get('name')} "
                         f"| `{shown}` | {' → '.join(order) if order else '（非对象/空）'} |")

    Path(outdir).mkdir(parents=True, exist_ok=True)
    (Path(outdir) / "protocol_findings.md").write_text("\n".join(lines) + "\n", encoding="utf-8")
    (Path(outdir) / "protocol_findings.json").write_text(
        json.dumps({"orders": order_index, "floats": float_index,
                    "cases": results}, ensure_ascii=False, indent=2) + "\n", encoding="utf-8")
    print(f"[protocol] 用例 {len(results)}，字段顺序路径 {len(order_index)}，"
          f"浮点路径 {len(float_index)}，工具调用样本 "
          f"{sum(len(r['tool_args']) for r in results)}")
    return 0


if __name__ == "__main__":
    sys.exit(main(*sys.argv[1:]))
