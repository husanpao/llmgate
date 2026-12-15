#!/usr/bin/env python3
"""把一次 replay 结果整理成可读报告（按根因归类）。

用法：
  python3 collector/summarize_replay.py reports/replay_xxx.json \
      --target go-e1620f9 --out reports/go_replay.md
"""
from __future__ import annotations

import argparse
import json
import re
from collections import Counter, defaultdict
from pathlib import Path

NOT_IMPL = re.compile(r"not implemented", re.I)


def classify(r: dict) -> tuple[str, str]:
    text = " ".join(r.get("diffs") or [])
    if r.get("status") == 501 or NOT_IMPL.search(text):
        return "未实现（501）", "管理面/端点尚未实现"
    if any("status:" in d for d in r.get("diffs") or []):
        return "状态码不一致", "行为分支不同"
    if any("缺失字段" in d or "多余字段" in d for d in r.get("diffs") or []):
        return "字段集不一致", "字段多出/缺失"
    if any("数组长度" in d for d in r.get("diffs") or []):
        return "条目数不一致", "环境数据或列表内容不同"
    return "其他值差异", "取值不同"


def main() -> int:
    ap = argparse.ArgumentParser()
    ap.add_argument("result")
    ap.add_argument("--target", default="go")
    ap.add_argument("--out", default="reports/go_replay.md")
    args = ap.parse_args()

    data = json.loads(Path(args.result).read_text(encoding="utf-8"))
    rows = data["results"]
    buckets: dict[str, list[dict]] = defaultdict(list)
    for r in rows:
        if r["verdict"] == "PASS":
            continue
        cat, why = classify(r)
        buckets[cat].append(r)

    counts = Counter({k: len(v) for k, v in buckets.items()})
    lines = [f"# 回放结果：{args.target}", "",
             f"- 目标实例：`{data['target']}`（{args.target}）",
             f"- 合计：{data['total']}　PASS {data['pass']}　FAIL {data['fail']}　"
             f"接口不可用 {data['error']}　通过率 **{data['pass_rate']}%**", "",
             "## 失败归类", "", "| 类别 | 数量 |", "|---|---|"]
    for k, n in counts.most_common():
        lines.append(f"| {k} | {n} |")

    for cat, items in buckets.items():
        lines += ["", f"## {cat}（{len(items)}）", "", "| 用例 | 状态 | 关键差异 |", "|---|---|---|"]
        for r in items:
            d = (r.get("diffs") or [""])[0].replace("|", "\\|")[:150]
            lines.append(f"| {r['group']}/{r['case']} | {r.get('status')} | {d} |")

    warns = [r for r in rows if r.get("warnings")]
    if warns:
        lines += ["", "## 告警（非失败）", ""]
        for r in warns:
            lines.append(f"- {r['group']}/{r['case']}: {'; '.join(r['warnings'])[:160]}")

    Path(args.out).write_text("\n".join(lines) + "\n", encoding="utf-8")
    print(f"[summarize] {args.target}: PASS {data['pass']}/{data['total']} "
          f"({data['pass_rate']}%)，失败类别 {dict(counts)}")
    return 0


if __name__ == "__main__":
    raise SystemExit(main())
