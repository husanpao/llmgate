#!/usr/bin/env python3
"""黄金样例离线自检（不联网）。

校验：目录完整性、契约与元数据一致性、归一化可复现、SSE 帧可解析、
无明文密钥泄漏、index 与磁盘一致。
"""
from __future__ import annotations

import json
import re
import sys
from pathlib import Path

import normalize

REQUIRED = ["request.json", "response.meta.json", "response.raw.body", "contract.json"]
SECRET_RE = re.compile(r"(lgk-[A-Za-z0-9_-]{8,}|lgs-[A-Za-z0-9_-]{8,}|sk-[A-Za-z0-9_-]{20,})")


def main(root: str = "golden") -> int:
    base = Path(root)
    index_p = base / "index.json"
    if not index_p.exists():
        print(f"[verify] 缺少 {index_p}", file=sys.stderr)
        return 2
    index = json.loads(index_p.read_text(encoding="utf-8"))
    problems: list[str] = []
    warnings: list[str] = []
    checked = 0

    disk_dirs = {str(p.relative_to(base)) for p in base.glob("*/*")
                 if p.is_dir()
                 and not str(p.relative_to(base)).startswith(("admin.write/", "batches/"))}
    listed = {c["dir"].split("golden/", 1)[-1] for c in index["cases"]}
    for missing in sorted(listed - disk_dirs):
        problems.append(f"index 记录了但磁盘缺失：{missing}")
    for extra in sorted(disk_dirs - listed):
        warnings.append(f"磁盘有目录但 index 未记录：{extra}")

    for entry in index["cases"]:
        cdir = base.parent / entry["dir"]
        checked += 1
        for f in REQUIRED:
            if not (cdir / f).exists():
                problems.append(f"{entry['dir']}: 缺少 {f}")
        if problems and not (cdir / "response.meta.json").exists():
            continue

        meta = json.loads((cdir / "response.meta.json").read_text(encoding="utf-8"))
        contract = json.loads((cdir / "contract.json").read_text(encoding="utf-8"))
        if meta["status"] != contract["status"]:
            problems.append(f"{entry['dir']}: meta.status={meta['status']} != contract.status={contract['status']}")

        raw_path = cdir / "response.raw.body"
        raw = raw_path.read_bytes()
        if meta["status"] not in (200, 400, 401, 404, 429, 500, 502, 503) and not raw:
            warnings.append(f"{entry['dir']}: 空响应体 status={meta['status']}")
        if SECRET_RE.search(raw.decode("utf-8", "replace")):
            problems.append(f"{entry['dir']}: 响应体疑似含明文密钥")

        mode = contract.get("mode")
        if mode == "metrics":
            if "metrics" not in contract:
                problems.append(f"{entry['dir']}: metrics 模式缺 contract.metrics")
            else:
                norm = normalize.normalize_metrics(raw.decode("utf-8", "replace"))
                if norm["series_count"] != contract["metrics"]["series_count"]:
                    problems.append(f"{entry['dir']}: 指标序列数不可复现 "
                                    f"{norm['series_count']} != {contract['metrics']['series_count']}")
        elif mode == "sse":
            if not (cdir / "sse.raw.txt").exists() or not (cdir / "sse.frames.jsonl").exists():
                problems.append(f"{entry['dir']}: SSE 用例缺原始帧文件")
            frames = normalize.parse_sse(raw)
            if not frames:
                problems.append(f"{entry['dir']}: SSE 帧解析为空")
            contract_sse = contract.get("sse") or {}
            if contract_sse.get("frame_count") != len(frames):
                problems.append(f"{entry['dir']}: SSE 帧数不可复现 "
                                f"{len(frames)} != {contract_sse.get('frame_count')}")
            if not contract_sse.get("event_sequence"):
                warnings.append(f"{entry['dir']}: SSE 事件序列为空（OpenAI chat 为纯 data 帧属正常）")
            if not any(f["data"] == "[DONE]" for f in frames) and "responses" not in cdir.parts:
                if "chat" in str(cdir):
                    problems.append(f"{entry['dir']}: OpenAI chat 流缺 [DONE] 终止帧")
        elif mode in ("strict", "shape"):
            nj = cdir / "normalized.body.json"
            if not nj.exists():
                problems.append(f"{entry['dir']}: 缺 normalized.body.json")
            else:
                parsed = json.loads(raw)
                expect = json.loads(nj.read_text(encoding="utf-8"))
                actual, _ = normalize.normalize_json(parsed)
                if actual != expect:
                    problems.append(f"{entry['dir']}: 归一化不可复现（normalized.body.json 与原始体不一致）")
                if mode == "strict" and "shape" not in contract:
                    problems.append(f"{entry['dir']}: strict 模式缺 contract.shape")

    print(f"[verify] 检查目录 {checked} 个，问题 {len(problems)} 项，告警 {len(warnings)} 项")
    for p in problems:
        print(f"  PROBLEM {p}")
    for w in warnings:
        print(f"  WARN    {w}")
    return 0 if not problems else 1


if __name__ == "__main__":
    sys.exit(main(sys.argv[1] if len(sys.argv) > 1 else "golden"))
