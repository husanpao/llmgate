#!/usr/bin/env python3
"""生成 85 path / 108 operation 的覆盖矩阵。

输入：
  contracts/openapi.json   —— 端点清单（来自 golden/admin/openapi 录制）
  golden/index.json        —— 现有 golden 用例索引
输出：
  --md   覆盖矩阵 Markdown
  --json 机器可读矩阵（给架构师排缺口用）

判定口径：
  已测-golden   曲线用例（replay.py 回放）已覆盖该 operation
  已测-管理写   m2_admin_write.py 29 步写链路覆盖的 operation（无独立 golden 样例）
  待补          可自动化、当前无用例
  known_gap     不可自动化或结果不确定，写明原因与替代验证手段
"""
from __future__ import annotations

import argparse
import json
import re
from collections import Counter, defaultdict
from pathlib import Path

# 管理写 29 步实际打到的 operation（见 collector/m2_admin_write.py）
WRITE_OPS = {
    ("POST", "/api/routes"),
    ("POST", "/api/credentials"),
    ("PUT", "/api/routes/{name}"),
    ("DELETE", "/api/routes/{name}"),
    ("DELETE", "/api/credentials/{id}"),
}

# known_gap：不可自动化或不确定性来源
KNOWN_GAPS = {
    ("POST", "/v1/live"): {
        "gap": "WebRTC 媒体面",
        "why": "SDP offer/answer + ICE + DTLS + SRTP 媒体流，需真实 WebRTC 栈与麦克风/Opus 编码，回放不可确定",
        "instead": "断言握手与错误面：无鉴权 401、缺 model/sdp 400、未知模型 404、非法 SDP 400",
    },
    ("GET", "/v1/live/{callId}"): {
        "gap": "Sideband-WS 音频面",
        "why": "WebSocket 双向音频帧（PCM16/Opus）时序与内容不确定，无确定性上游可复现",
        "instead": "断言 Upgrade 握手：无鉴权 401、未知 callId 404、非 WS 请求 400/426",
    },
    ("POST", "/api/catalog/sync"): {
        "gap": "依赖 models.dev 外网",
        "why": "同步结果取决于远端 models.dev 当时内容与网络，回放不稳定",
        "instead": "只断言触发语义（202/409/依赖未就绪）与 GET /api/catalog/sync 状态结构；内容侧用 /api/catalog/import 离线固定",
    },
}

# 待补用例的断言要点（分组批次 + 一句话计划）
PLAN = {
    ("POST", "/api/playground/chat"): ("B", "OpenAI 格式代理，复用 chat 路由，断言 200/usage 与下游字段"),
    ("POST", "/api/playground/messages"): ("B", "Anthropic 格式，断言 200 与 stop_reason"),
    ("POST", "/api/playground/responses"): ("B", "Responses 格式，断言 200 与 output"),
    ("POST", "/api/playground/images"): ("B", "图片生成，断言 200 或上游不支持 404（契约同 /v1/images/generations）"),
    ("POST", "/api/playground/speech"): ("B", "语音合成，断言 audio 字节流 content-type"),
    ("POST", "/api/playground/systemone"): ("B", "结构化决策，断言 200 与 decision 字段"),
    ("POST", "/api/auth/login"): ("C", "错误口令 401、成功 200 + cookie；当前仅被脚本隐式使用，无断言用例"),
    ("POST", "/api/auth/logout"): ("C", "登出后旧 cookie 访问 /api/auth/me 得 401"),
    ("PUT", "/api/auth/password"): ("C", "改密后旧会话失效、新口令可登录、再改回"),
    ("POST", "/api/users"): ("C", "创建用户 + 重名 409 + 弱口令 400"),
    ("PUT", "/api/users/{id}"): ("C", "改角色/改密；不存在 404"),
    ("DELETE", "/api/users/{id}"): ("C", "删除后列表消失；删自己/最后一个 admin 的拒绝路径"),
    ("POST", "/api/keys"): ("D", "创建返回完整 Key 仅一次 + 重名 409"),
    ("PUT", "/api/keys/{id}"): ("D", "改名/限额/停用；不存在 404"),
    ("DELETE", "/api/keys/{id}"): ("D", "删除后 401；重复删除 404"),
    ("PUT", "/api/limits"): ("D", "三项全空即删除；非法值 400"),
    ("PUT", "/api/budgets"): ("D", "按 key/user/tag 三种 scope；max_usd 非法 400"),
    ("POST", "/api/credentials/from-provider"): ("D", "按目录供应商创建；缺 provider 400；未知 provider 404"),
    ("GET", "/api/credentials/{id}"): ("D", "详情 Key 只回末 4 位；不存在 404"),
    ("PUT", "/api/credentials/{id}"): ("D", "只改 api_key 保持其余字段（golden 已确认真实字段名是 api_key）；不存在 404"),
    ("POST", "/api/alerts/channels"): ("E", "webhook/feishu/dingtalk 三种 type + 非法 type 400"),
    ("PUT", "/api/alerts/channels/{id}"): ("E", "改地址/开关；不存在 404"),
    ("DELETE", "/api/alerts/channels/{id}"): ("E", "删除同时从规则移除"),
    ("POST", "/api/alerts/channels/{id}/test"): ("E", "本地 mock webhook 收包断言；不可达上游映射"),
    ("POST", "/api/alerts/rules"): ("E", "创建规则 + 非法阈值 400"),
    ("PUT", "/api/alerts/rules/{id}"): ("E", "改阈值/渠道；不存在 404"),
    ("DELETE", "/api/alerts/rules/{id}"): ("E", "删除后列表消失"),
    ("PUT", "/api/redact/config"): ("E", "整份替换 + 缺项取缺省 + 非法项 400"),
    ("GET", "/api/redact/summary"): ("E", "时间段参数校验 + 结构断言"),
    ("GET", "/api/redact/requests"): ("E", "游标分页（G14 同类）+ 计数结构"),
    ("GET", "/api/redact/values"): ("E", "按值记录结构 + 不含原值"),
    ("POST", "/api/redact/preview"): ("E", "内置类型命中样例 + 自定义类型 + 空文本"),
    ("GET", "/api/catalog/models/{provider}/{model}"): ("F", "详情含用户覆盖；未知 404"),
    ("PUT", "/api/catalog/models/{provider}/{model}"): ("F", "新增/覆盖 L1 属性；非法字段 400"),
    ("DELETE", "/api/catalog/models/{provider}/{model}"): ("F", "删除覆盖后回落目录值；无覆盖 404"),
    ("POST", "/api/catalog/import"): ("F", "离线导入固定 api.json（替代 sync 内容验证）；坏格式 400"),
    ("GET", "/api/catalog/sync"): ("F", "只读最近一次同步状态结构（触发侧见 known_gap）"),
    ("PUT", "/api/settings/{key}"): ("F", "设置生效值 + value:null 恢复下层 + 未知 key 404"),
    ("POST", "/api/backups"): ("F", "先设 backup_passphrase，再触发；未设口令 400"),
    ("DELETE", "/api/backups/{name}"): ("F", "删除指定备份；不存在 404"),
    ("POST", "/api/store/cleanup"): ("F", "触发清理并断言返回统计结构"),
    ("POST", "/api/middleware"): ("F", "创建中间件 + 非法实现 400"),
    ("PUT", "/api/middleware/{id}"): ("F", "改配置、实现不可改 400；不存在 404"),
    ("DELETE", "/api/middleware/{id}"): ("F", "删除后列表消失"),
    ("POST", "/api/middleware/test"): ("F", "试运行 on_request 返回结构；非法实现 400"),
    ("POST", "/api/middleware/plugins/rescan"): ("F", "调用并断言扫描结果结构（Go 侧实现语义待架构师确认）"),
    ("POST", "/api/otlp/test"): ("F", "本地 mock collector 收 span；未配 endpoint 400"),
    ("POST", "/api/otlp/test-metric"): ("F", "本地 mock collector 收 metric；未配 endpoint 400"),
    ("POST", "/api/health/reset"): ("G", "全量/指定凭证解除冷却；未知凭证 404"),
    ("POST", "/api/health/probe"): ("G", "立即探活 + 指定凭证；上游不可达映射"),
    ("POST", "/api/plans/refresh"): ("G", "无套餐凭证时 200 空结果；指定凭证刷新"),
    ("POST", "/api/balances/refresh"): ("G", "无 balance 凭证时 200 空结果；指定凭证"),
    ("POST", "/api/unfit/forget"): ("G", "按 credential/upstream_model/feature 清除；未知 404"),
    ("GET", "/api/live/stream"): ("G", "SSE：content-type、首帧、心跳、关闭；仅 HTTP 层，非 WS"),
    ("GET", "/api/logs/{id}"): ("G", "详情含对话内容；未知 id 404"),
    ("GET", "/api/sessions/{id}"): ("G", "会话详情：汇总 + 按时间请求列表；未知 id 404"),
}

TAGS_ZH = {
    "网关": "网关",
    "Playground": "Playground",
    "运维": "运维",
    "认证": "认证",
    "概览": "概览",
    "模型目录": "模型目录",
    "上游凭证": "上游凭证",
    "路由表": "路由表",
    "API Key": "API Key",
    "限额与预算": "限额与预算",
    "日志与用量": "日志与用量",
    "上游健康": "上游健康",
    "订阅套餐": "订阅套餐",
    "告警": "告警",
    "脱敏": "脱敏",
    "运行参数与存储": "运行参数与存储",
    "配置备份": "配置备份",
    "用户": "用户",
}


def norm_path(path: str, templates: list[tuple[re.Pattern, str]]) -> str:
    path = path.split("?")[0]
    for rx, tpl in templates:
        if rx.match(path):
            return tpl
    return path


def main() -> int:
    ap = argparse.ArgumentParser()
    ap.add_argument("--md", default="reports/coverage_matrix.md")
    ap.add_argument("--json", default="reports/coverage_matrix.json")
    args = ap.parse_args()

    spec = json.loads(Path("contracts/openapi.json").read_text(encoding="utf-8"))
    index = json.loads(Path("golden/index.json").read_text(encoding="utf-8"))

    templates = [(re.compile("^" + re.sub(r"\{[^}]+\}", "[^/]+", p) + "$"), p) for p in spec["paths"]]

    golden: dict[tuple[str, str], list[str]] = defaultdict(list)
    happy: set[tuple[str, str]] = set()
    for c in index["cases"]:
        key = (c["method"].upper(), norm_path(c["endpoint"], templates))
        golden[key].append(c["case_id"])
        if int(c.get("expected_status") or c.get("status") or 0) < 300:
            happy.add(key)

    # 批次用例（A-D 有序链路，逐用例 contract.json）
    batch_hits: dict[tuple[str, str], list[str]] = defaultdict(list)
    for cpath in sorted(Path("golden/batches").glob("*/*/contract.json")):
        try:
            c = json.loads(cpath.read_text(encoding="utf-8"))
        except Exception:
            continue
        tpl = re.sub(r"\{[^}]+\}", "[^/]+", c.get("path_tpl") or "")
        for p in spec["paths"]:
            if re.fullmatch(re.sub(r"\{[^}]+\}", "[^/]+", p), tpl):
                batch_hits[(c.get("method", "").upper(), p)].append(c.get("step", ""))
                break

    ops: list[dict] = []
    for path, item in spec["paths"].items():
        for method, op in item.items():
            if method not in ("get", "post", "put", "patch", "delete"):
                continue
            key = (method.upper(), path)
            if key in golden:
                status = "已测-golden"
                note = "、".join(golden[key][:3])
                if key not in happy:
                    status = "已测-golden(仅错误路径)"
            elif key in batch_hits:
                status = "已测-batch"
                note = "、".join(batch_hits[key][:3])
                if key in KNOWN_GAPS:
                    status = "已测-batch(部分 known_gap)"
                    note += f"；媒体面 known_gap：{KNOWN_GAPS[key]['gap']}"
            elif key in WRITE_OPS and golden.get(key) is None:
                status = "已测-管理写"
                note = "m2_admin_write 29 步"
            elif key in KNOWN_GAPS:
                status = "known_gap"
                note = KNOWN_GAPS[key]["gap"]
            else:
                status = "待补"
                batch, plan = PLAN.get(key, ("?", "待定"))
                note = f"{batch} | {plan}"
            ops.append(
                {
                    "method": method.upper(),
                    "path": path,
                    "tag": (op.get("tags") or [""])[0],
                    "summary": op.get("summary", ""),
                    "status": status,
                    "note": note,
                    "case_ids": golden.get(key, []),
                }
            )

    # 路径级：任一 operation 已测即算路径已测
    by_path: dict[str, list[dict]] = defaultdict(list)
    for o in ops:
        by_path[o["path"]].append(o)
    path_status = {}
    for p, items in by_path.items():
        st = {i["status"] for i in items}
        if any(s.startswith("已测-golden") and "仅错误" not in s for s in st) or \
                any(s.startswith("已测-batch") for s in st):
            path_status[p] = "已测"
        elif any(s.startswith("已测-golden") for s in st):
            path_status[p] = "已测(仅错误)"
        elif "已测-管理写" in st and st <= {"已测-管理写"}:
            path_status[p] = "已测-管理写"
        elif st <= {"known_gap"}:
            path_status[p] = "known_gap"
        elif "known_gap" in st and st <= {"known_gap", "已测-golden", "已测-管理写"}:
            path_status[p] = "已测(部分 known_gap)"
        else:
            path_status[p] = "待补"

    total_tested = sum(v for k, v in Counter(o["status"] for o in ops).items() if k.startswith("已测"))
    cnt = Counter(o["status"] for o in ops)
    pcnt = Counter(path_status.values())
    path_tested = sum(v for k, v in pcnt.items() if k.startswith("已测"))
    golden_total = cnt['已测-golden'] + cnt['已测-golden(仅错误路径)']
    batch_total = cnt['已测-batch'] + cnt['已测-batch(部分 known_gap)']
    lines = [
        "# 覆盖矩阵：85 path / 108 operation",
        "",
        f"数据源：`contracts/openapi.json`（Erlang 1.7.4 录制，{len(by_path)} path / {len(ops)} operation）"
        f" + `golden/index.json`（{len(index['cases'])} 例） + `golden/batches`（A-D 有序链路）"
        f" + `collector/m2_admin_write.py`（29 步写链路）。",
        "",
        "口径：“已测”= 至少一条用例打到该 operation；“仅错误路径”= 只有 4xx 断言、没有 2xx 成功断言。",
        "",
        "## 汇总",
        "",
        "| 口径 | 已测 | 待补 | known_gap | 合计 |",
        "|---|---|---|---|---|",
        f"| operation | {total_tested}（golden {golden_total} + batch {batch_total} + 管理写 {cnt['已测-管理写']}） | {cnt['待补']} | {cnt['known_gap']} | {len(ops)} |",
        f"| path | {path_tested} | {pcnt['待补']} | {pcnt['known_gap']} | {len(by_path)} |",
        "",
        "## 分组",
        "",
        "| 分组 | operation | 已测 | 待补 | known_gap |",
        "|---|---|---|---|---|",
    ]
    tag_cnt: dict[str, Counter] = defaultdict(Counter)
    for o in ops:
        tag_cnt[TAGS_ZH.get(o["tag"], o["tag"])][o["status"]] += 1
    for tag in dict.fromkeys(TAGS_ZH.get(o["tag"], o["tag"]) for o in ops):
        c = tag_cnt[tag]
        lines.append(
            f"| {tag} | {sum(c.values())} | "
            f"{sum(v for k, v in c.items() if k.startswith('已测'))} | {c['待补']} | {c['known_gap']} |"
        )
    lines += [
        "",
        "## 矩阵",
        "",
        "| # | 方法 | 路径 | 分组 | 状态 | 依据 / 补充计划 |",
        "|---|---|---|---|---|---|",
    ]
    for i, o in enumerate(ops, 1):
        tag = TAGS_ZH.get(o["tag"], o["tag"])
        lines.append(f"| {i} | {o['method']} | `{o['path']}` | {tag} | {o['status']} | {o['note']} |")

    lines += ["", "## 仅错误路径（需补成功路径）", "", "| 方法 | 路径 | 已录用例 | 缺什么 |", "|---|---|---|---|"]
    for o in ops:
        if o["status"] == "已测-golden(仅错误路径)":
            lines.append(
                f"| {o['method']} | `{o['path']}` | {'、'.join(o['case_ids'])} | 2xx 成功响应（含字段/字节流断言） |"
            )

    lines += ["", "## known_gap 明细", "", "| 方法 | 路径 | 缺口 | 原因 | 替代验证 |", "|---|---|---|---|---|"]
    for o in ops:
        key = (o["method"], o["path"])
        if key not in KNOWN_GAPS:
            continue
        g = KNOWN_GAPS[key]
        lines.append(f"| {o['method']} | `{o['path']}` | {g['gap']} | {g['why']} | {g['instead']} |")

    lines += ["", "## 待补批次", "", "| 批次 | 主题 | 用例数 |", "|---|---|---|"]
    batch_names = {
        "B": "Playground 6 条",
        "C": "认证 / 用户 CRUD",
        "D": "凭证 / Key / 限额 / 预算 CRUD",
        "E": "告警 / 脱敏",
        "F": "目录 / settings / 备份 / store / middleware / otlp",
        "G": "健康 / 套餐 / 余额 / unfit / live-stream / 日志详情",
        "?": "未归类",
    }
    bcnt = Counter()
    for o in ops:
        if o["status"] == "待补":
            bcnt[o["note"].split(" | ")[0]] += 1
    for b in "BCDEFG?":
        if bcnt[b]:
            lines.append(f"| {b} | {batch_names[b]} | {bcnt[b]} |")
    lines.append("| H | 已测但仅错误路径，补 2xx 成功响应 | 6 |")

    Path(args.md if args.md.startswith("/") else args.md).parent.mkdir(parents=True, exist_ok=True)
    Path(args.md).write_text("\n".join(lines) + "\n", encoding="utf-8")
    Path(args.json).write_text(
        json.dumps(
            {
                "total_paths": len(by_path),
                "total_ops": len(ops),
                "ops": ops,
                "path_status": path_status,
                "summary": {"ops": dict(cnt), "paths": dict(pcnt)},
            },
            ensure_ascii=False,
            indent=2,
        ),
        encoding="utf-8",
    )
    print(f"ops={len(ops)} paths={len(by_path)} {dict(cnt)} {dict(pcnt)}")
    return 0


if __name__ == "__main__":
    raise SystemExit(main())
