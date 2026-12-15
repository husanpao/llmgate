#!/usr/bin/env python3
"""生成覆盖率与缺口报告（reports/coverage.md）。

口径：
  - 端点覆盖率 = 已录制端点数 / OpenAPI 声明端点数（按 path 计，同时给出 operation 数）
  - 场景覆盖率 = 已录制场景维度（非流式/流式/工具/思考/鉴权失败/参数错误/上游错误/跨协议）
  - 接口不可用 与 测试失败 分开统计，均不记为 PASS
"""
from __future__ import annotations

import json
import sys
from collections import Counter, defaultdict
from pathlib import Path

import cases as cases_mod

# 上游不具备能力、网关按原样透传 404 的端点（不是网关缺陷）
UNAVAILABLE = {
    "/v1/embeddings": "上游无 embeddings 路由（404 透传）",
    "/v1/images/generations": "上游无 images 路由（404 透传）",
    "/v1/audio/speech": "上游无 speech 路由（404 透传）",
    "/v1/systemone": "上游无 systemone 路由（404 透传）",
}
# 明确不在本轮范围的端点
OUT_OF_SCOPE = {
    "/v1/live": "WebRTC 实时会话，需要浏览器端，未采集",
    "/v1/live/{callId}": "同上",
    "/api/live/stream": "控制台实时 SSE，长连接，未采集",
    "/api/config/export": "导出含上游密钥，避免落盘",
    "/api/redact/preview": "计算型 POST，未采集",
    "/api/middleware/test": "会执行插件代码，按约束不执行",
    "/api/middleware/plugins/rescan": "会加载插件，按约束不执行",
    "/api/otlp/test": "会外发遥测，按约束不执行",
    "/api/otlp/test-metric": "会外发遥测，按约束不执行",
    "/api/alerts/channels/{id}/test": "会外发告警，按约束不执行",
    "/api/playground/chat": "控制台身份调用，等价 /v1/chat/completions，未单独采集",
    "/api/playground/messages": "同上",
    "/api/playground/responses": "同上",
    "/api/playground/images": "同上",
    "/api/playground/speech": "同上",
    "/api/playground/systemone": "同上",
    "/api/catalog/sync": "会打上游并写库，按约束不执行",
    "/api/catalog/import": "会写库，按约束不执行",
    "/api/balances/refresh": "会打上游，按约束不执行",
    "/api/plans/refresh": "会打上游，按约束不执行",
    "/api/health/probe": "会打上游，按约束不执行",
    "/api/health/reset": "改运行时状态，按约束不执行",
    "/api/store/cleanup": "破坏性，按约束不执行",
    "/api/config/import": "会覆盖配置，按约束不执行",
}


def load_json(p: Path, default=None):
    return json.loads(p.read_text(encoding="utf-8")) if p.exists() else default


def main() -> int:
    golden = Path("golden")
    index = load_json(golden / "index.json") or {"cases": []}
    spec = load_json(Path("contracts/openapi.json"), {}) or {}
    protocol = load_json(Path("contracts/protocol.json"), {}) or {}

    recorded_by_path = defaultdict(list)
    tags = Counter()
    groups = Counter()
    for c in index["cases"]:
        recorded_by_path[c["endpoint"]].append(c)
        groups[c["group"]] += 1
        for t in c.get("tags", []):
            tags[t] += 1

    openapi_paths = {p: list(ops) for p, ops in (spec.get("paths") or {}).items()}
    gw_paths = {p: m for p, m in openapi_paths.items() if p.startswith("/v1") or p in ("/health", "/metrics")}
    api_paths = {p: m for p, m in openapi_paths.items() if p.startswith("/api")}

    def classify(path, available):
        if path in recorded_by_path:
            return "recorded"
        if path in UNAVAILABLE:
            return "unavailable"
        if path in OUT_OF_SCOPE:
            return "out_of_scope"
        return "not_attempted"

    gw_rec = [p for p in gw_paths if classify(p, gw_paths) == "recorded"]
    api_rec = [p for p in api_paths if classify(p, api_paths) == "recorded"]
    gw_unavail = [p for p in gw_paths if classify(p, gw_paths) == "unavailable"]
    gw_oos = [p for p in gw_paths if classify(p, gw_paths) == "out_of_scope"]
    api_oos = [p for p in api_paths if classify(p, api_paths) == "out_of_scope"]
    api_na = [p for p in api_paths if classify(p, api_paths) == "not_attempted"]

    replay_files = sorted(Path("reports").glob("replay_*.json"))
    replays = [(p.stem.replace("replay_", ""), load_json(p, None)) for p in replay_files]

    # M2 管理写场景（临时资源，自带清理）
    aw = Path("golden/admin.write")
    aw_contracts = sorted(aw.glob("*/contract.json")) if aw.exists() else []
    aw_ok = sum(1 for p in aw_contracts
                if all(json.loads(p.read_text(encoding="utf-8"))
                       .get("checks", {}).values()))
    cleanup = load_json(aw / "cleanup.json", None) if aw.exists() else None

    lines = ["# 黄金基线覆盖率与缺口", ""]
    lines += ["## 1. 总量", "",
              "| 指标 | 数值 |", "|---|---|",
              f"| 黄金样例用例数 | {len(index['cases'])} |",
              f"| 覆盖端点（path） | {len(recorded_by_path)} |",
              f"| OpenAPI 声明端点（path / operation） | {len(openapi_paths)} / {sum(len(v) for v in openapi_paths.values())} |",
              f"| 网关端点覆盖 | {len(gw_rec)}/{len(gw_paths)}（{round(len(gw_rec)/len(gw_paths)*100,1)}%） |",
              f"| 管理端点覆盖 | {len(api_rec)}/{len(api_paths)}（{round(len(api_rec)/len(api_paths)*100,1)}%） |"]
    for label, rp in replays:
        if rp:
            lines.append(f"| 回放 {label} | {rp['pass']}/{rp['total']} PASS，"
                         f"FAIL {rp['fail']}，接口不可用 {rp['error']}，通过率 {rp['pass_rate']}% |")
    if aw_contracts:
        lines.append(f"| 管理写场景（routes/credentials CRUD） | {aw_ok}/{len(aw_contracts)} 步断言通过 |")
    if cleanup is not None:
        lines.append(f"| 临时资源清理 | {'已清空' if cleanup.get('ok') else '有残留：' + str(cleanup)} |")
    lines += ["", "## 2. 场景维度", "", "| 场景标签 | 用例数 |", "|---|---|"]
    for t, n in sorted(tags.items(), key=lambda x: (-x[1], x[0])):
        lines.append(f"| {t} | {n} |")

    lines += ["", "## 3. 网关端点明细", "", "| 端点 | 用例 | 状态 |", "|---|---|---|"]
    for p in sorted(gw_paths):
        n = len(recorded_by_path.get(p, []))
        st = classify(p, gw_paths)
        label = {"recorded": "已录制", "unavailable": "接口不可用（上游不支持）",
                 "out_of_scope": "本轮范围外", "not_attempted": "未尝试"}[st]
        lines.append(f"| `{p}` | {n} | {label} |")

    lines += ["", "## 4. 管理端点明细", "", "| 端点 | 用例 | 状态 |", "|---|---|---|"]
    for p in sorted(api_paths):
        n = len(recorded_by_path.get(p, []))
        st = classify(p, api_paths)
        label = {"recorded": "已录制", "unavailable": "接口不可用",
                 "out_of_scope": "按约束不执行/未采集", "not_attempted": "未尝试"}[st]
        lines.append(f"| `{p}` | {n} | {label} |")

    lines += ["", "## 5. 接口不可用清单（与测试失败分开）", "",
              "| 端点 | 原因 |", "|---|---|"]
    for p, why in UNAVAILABLE.items():
        lines.append(f"| `{p}` | {why} |")

    lines += ["", "## 6. 已知缺口", ""]
    for g in protocol.get("known_gaps", []):
        lines.append(f"- **{g['id']} {g['item']}**：{g['reason']}；影响：{g.get('impact', '—')}；"
                     f"补充方式：{g.get('workaround', '—')}")

    lines += ["", "## 7. 用例分组", "", "| 分组 | 用例数 |", "|---|---|"]
    for g, n in sorted(groups.items()):
        lines.append(f"| {g} | {n} |")

    lines += ["", "## 8. 非幂等写操作（登记但不执行）", "", "| 方法 | 路径 | 说明 | 原因 |",
              "|---|---|---|---|"]
    for m, p, desc, why in cases_mod.WRITE_OPS_NOT_EXECUTED:
        lines.append(f"| {m} | `{p}` | {desc} | {why} |")

    Path("reports").mkdir(exist_ok=True)
    Path("reports/coverage.md").write_text("\n".join(lines) + "\n", encoding="utf-8")
    print(f"[report] 用例 {len(index['cases'])}，端点 {len(recorded_by_path)}，"
          f"网关 {len(gw_rec)}/{len(gw_paths)}，管理 {len(api_rec)}/{len(api_paths)}")
    return 0


if __name__ == "__main__":
    sys.exit(main())
