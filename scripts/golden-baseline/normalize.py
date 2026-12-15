#!/usr/bin/env python3
"""黄金样例归一化与契约抽取。

录制物分两层：
  1. 原始层（verbatim）：状态码、原始响应头、原始字节、SSE 原始帧 —— 供人工比对与排障。
  2. 归一化层：把天然易变的值替换为占位符（id / 时间戳 / token 数 / 模型自由文本），
     并抽取"结构契约"（字段路径→类型、SSE 事件序列）。Go 回归测试比对归一化层，
     避免模型输出漂移造成假失败，同时不放宽任何结构校验。
"""
from __future__ import annotations

import hashlib
import json
import re
from typing import Any

ID_RE = re.compile(
    r"^(chatcmpl-[0-9a-f]{8,}|msg_[0-9a-zA-Z]{8,}|rs_[0-9a-f]{8,}|resp_[0-9a-f]{8,}|"
    r"call_[0-9a-f]{8,}|key_[0-9A-Z]{8,}|cred_[0-9A-Z]{8,}|user_[0-9A-Z]{8,}|"
    r"sess_[0-9A-Za-z]{8,}|route_[0-9A-Za-z]{8,}|lgk-[A-Za-z0-9_-]{8,}|lgs-[A-Za-z0-9_-]{8,}|"
    r"[0-9a-f]{24,})$"
)

SECRET_PATTERNS = [
    re.compile(rb"lgk-[A-Za-z0-9_-]{8,}"),
    re.compile(rb"lgs-[A-Za-z0-9_-]{8,}"),
    re.compile(rb"sk-[A-Za-z0-9_-]{16,}"),
]


def scrub(data: bytes) -> bytes:
    """抹掉密钥字面量；录制与回放两侧使用同一函数，避免因脱敏不对称导致假失败。"""
    for pat in SECRET_PATTERNS:
        data = pat.sub(b"<SECRET>", data)
    return data

TIME_KEYS = {
    "created", "created_at", "ts", "timestamp", "expires_at", "last_ok_at", "last_error_at",
    "last_at", "started_at", "updated_at", "next_attempt_at", "probe_at", "reset_at",
    "window_start", "window_end", "from", "to", "since", "until", "at", "seen_at",
}
TOKEN_KEYS = {
    "prompt_tokens", "completion_tokens", "total_tokens", "input_tokens", "output_tokens",
    "cached_tokens", "reasoning_tokens", "cache_read_input_tokens", "cache_creation_input_tokens",
    "x_completion_tokens", "cache_read", "cache_write",
}
USAGE_KEYS = TOKEN_KEYS | {
    "requests", "errors", "chars", "images", "cost", "saved_usd", "plan_usd", "cache_hits",
    "plan_requests", "streams", "duration_ms", "p50_ms", "p95_ms", "ttft_p50_ms", "ttft_p95_ms",
    "avg_ms", "attempts", "queued", "inflight", "upstream_status", "bytes", "size", "seq",
}
TEXT_KEYS = {
    "content", "reasoning_content", "thinking", "text", "arguments", "output_text",
    "input_text", "summary_text", "signature_text",
}
# 这些文本字段保留原值：错误信息属于契约的一部分
KEEP_TEXT_KEYS = {"message", "last_error", "description", "model", "type", "object", "status",
                  "finish_reason", "stop_reason", "role", "name", "code", "kind", "provider"}


def _sha1(v: str) -> str:
    return hashlib.sha1(v.encode("utf-8")).hexdigest()[:12]


def _is_num(v: Any) -> bool:
    return isinstance(v, (int, float)) and not isinstance(v, bool)


def normalize_json(obj: Any) -> tuple[Any, dict[str, dict]]:
    """返回 (归一化对象, 文本指纹表)。文本指纹表记录路径→长度/sha1，
    用于在结构一致的前提下感知文本量级变化。"""
    texts: dict[str, dict] = {}

    def walk(node: Any, path: str) -> Any:
        if isinstance(node, dict):
            return {k: walk(v, f"{path}.{k}" if path else k) for k, v in node.items()}
        if isinstance(node, list):
            return [walk(v, f"{path}[]") for v in node]
        key = path.rsplit(".", 1)[-1].replace("[]", "") if path else ""
        if key in TIME_KEYS and _is_num(node):
            return 0
        if key in USAGE_KEYS and _is_num(node):
            return 0
        if isinstance(node, str):
            if node and (key == "id" or key.endswith("_id") or ID_RE.match(node)):
                return "<ID>"
            if key in TEXT_KEYS and node:
                texts[path] = {"len": len(node), "sha1": _sha1(node)}
                return "<TEXT>"
        return node

    return walk(obj, ""), texts


def type_name(v: Any) -> str:
    if v is None:
        return "null"
    if isinstance(v, bool):
        return "bool"
    if isinstance(v, int):
        return "int"
    if isinstance(v, float):
        return "float"
    if isinstance(v, str):
        return "str"
    if isinstance(v, list):
        return "array"
    if isinstance(v, dict):
        return "object"
    return type(v).__name__


def shape(obj: Any, prefix: str = "$") -> dict[str, str]:
    """字段路径 → 类型（含 null 联合），作为跨实现契约。"""
    out: dict[str, str] = {}

    def walk(node: Any, path: str) -> None:
        t = type_name(node)
        if isinstance(node, dict):
            out[path] = "object"
            for k in sorted(node):
                walk(node[k], f"{path}.{k}")
        elif isinstance(node, list):
            out[path] = "array"
            for v in node:
                walk(v, f"{path}[]")
        else:
            out[path] = t

    walk(obj, prefix)
    return out


def merge_shapes(items: list[dict[str, str]]) -> dict[str, str]:
    """多个实例的形状合并：类型取并集（排序后用 | 连接）。"""
    acc: dict[str, set[str]] = {}
    for s in items:
        for k, t in s.items():
            acc.setdefault(k, set()).add(t)
    return {k: "|".join(sorted(v)) for k, v in sorted(acc.items())}


def parse_sse(raw: bytes) -> list[dict]:
    """按空行切帧，保留原始文本、event 名与 data 载荷。"""
    text = raw.decode("utf-8", errors="replace").replace("\r\n", "\n")
    frames = []
    for block in text.split("\n\n"):
        if not block.strip():
            continue
        event = None
        data_lines = []
        other = {}
        for line in block.split("\n"):
            if line.startswith("event:"):
                event = line[len("event:"):].strip()
            elif line.startswith("data:"):
                data_lines.append(line[len("data:"):].lstrip())
            elif line.startswith(":"):
                other.setdefault("comment", []).append(line[1:].strip())
            elif line.strip():
                other.setdefault("raw", []).append(line)
        frames.append({"event": event, "data": "\n".join(data_lines),
                       "raw": block, "meta": other})
    return frames


def normalize_sse(frames: list[dict]) -> tuple[list[dict], dict]:
    norm_frames, texts = [], {}
    keepalive = 0
    for i, fr in enumerate(frames):
        data = fr["data"]
        # 纯注释帧（`: litegate waiting`）是保活，不是协议事件：计数但不进事件序列
        if not data.strip() and fr["meta"].get("comment"):
            keepalive += 1
            continue
        parsed = None
        if data and data != "[DONE]":
            try:
                parsed = json.loads(data)
            except json.JSONDecodeError:
                parsed = None
        if parsed is not None:
            n, t = normalize_json(parsed)
            for k, v in t.items():
                texts[f"frame[{i}].{k}"] = v
            norm_frames.append({"i": i, "event": fr["event"], "data": n})
        else:
            norm_frames.append({"i": i, "event": fr["event"], "data": data})

    seq = [f["event"] or "" for f in norm_frames]
    per_event: dict[str, set[str]] = {}
    for f in norm_frames:
        key = f["event"] or ("data-frame" if isinstance(f["data"], (dict, list)) else "literal")
        if isinstance(f["data"], dict):
            per_event.setdefault(key, set()).update(f["data"].keys())
        else:
            per_event.setdefault(key, set())
    # 帧数随上游出词速度波动，不作为契约；用稳定的"类型集合 + 增量字段集合"代替
    type_values, delta_keys = set(), set()
    for f in norm_frames:
        d = f["data"]
        if not isinstance(d, dict):
            continue
        if isinstance(d.get("object"), str):
            type_values.add(d["object"])
        if isinstance(d.get("type"), str):
            type_values.add(d["type"])
        for ch in (d.get("choices") or []):
            if isinstance(ch, dict) and isinstance(ch.get("delta"), dict):
                delta_keys.update(ch["delta"].keys())
    contract = {
        "frame_count": len(frames),
        "protocol_frame_count": len(norm_frames),
        "keepalive_count": keepalive,
        "event_sequence": seq,
        "first_event": seq[0] if seq else None,
        "last_event": seq[-1] if seq else None,
        "distinct_events": sorted({e for e in seq if e}),
        "per_event_top_keys": {k: sorted(v) for k, v in sorted(per_event.items())},
        "data_type_values": sorted(type_values),
        "delta_keys": sorted(delta_keys),
        "has_done": any(f["data"] == "[DONE]" for f in norm_frames),
    }
    return norm_frames, {**contract, "texts": texts}


def normalize_metrics(text: str) -> dict:
    """Prometheus 文本 → 结构（指标名 / 标签键 / 类型），数值置 0。

    保留 HELP/TYPE 与样本的原始出现顺序（Go 侧需按同样顺序输出）。
    """
    series, help_map, type_map = [], {}, {}
    decl_order: list[str] = []
    for line in text.splitlines():
        if not line or line.startswith("#"):
            if line.startswith("# HELP "):
                parts = line.split(" ", 3)
                if len(parts) == 4:
                    help_map[parts[2]] = parts[3]
                    decl_order.append(f"HELP {parts[2]}")
            elif line.startswith("# TYPE "):
                parts = line.split(" ", 3)
                if len(parts) == 4:
                    type_map[parts[2]] = parts[3]
                    decl_order.append(f"TYPE {parts[2]}")
            continue
        m = re.match(r"^([a-zA-Z_:][a-zA-Z0-9_:]*)(\{(.*)\})?\s+(\S+)$", line)
        if not m:
            continue
        name, _, labels_raw, value = m.groups()
        labels = {}
        if labels_raw:
            for kv in re.findall(r'([a-zA-Z_][a-zA-Z0-9_]*)="((?:[^"\\]|\\.)*)"', labels_raw):
                labels[kv[0]] = kv[1]
        series.append({"name": name, "labels": labels,
                       "value": 0 if value not in ("+Inf", "-Inf", "NaN") else value})
    ordered = [f'{s["name"]}|{json.dumps(s["labels"], sort_keys=True, ensure_ascii=False)}'
               for s in series]
    series.sort(key=lambda s: (s["name"], json.dumps(s["labels"], sort_keys=True)))
    return {"metric_count": len({s["name"] for s in series}), "series_count": len(series),
            "types": dict(sorted(type_map.items())), "help_count": len(help_map),
            "decl_order": decl_order, "series_order": ordered, "series": series}


def extract_tool_contract(body: Any, group: str) -> list[dict]:
    """抽取与"模型是否附带思考块"无关的工具契约：工具名 + 参数键集合。

    模型输出是否包含 thinking 块不稳定（同一请求可能 1 块或 2 块），
    因此工具用例只对工具调用的语义做硬校验，块数量仅记录不比对。
    """
    out: list[dict] = []
    if not isinstance(body, dict):
        return out
    if group == "v1.messages":
        for blk in body.get("content") or []:
            if isinstance(blk, dict) and blk.get("type") == "tool_use":
                out.append({"name": blk.get("name"),
                            "input_keys": sorted((blk.get("input") or {}).keys())})
    elif group == "v1.chat":
        for ch in body.get("choices") or []:
            for tc in ((ch or {}).get("message") or {}).get("tool_calls") or []:
                fn = tc.get("function") or {}
                try:
                    keys = sorted(json.loads(fn.get("arguments") or "{}").keys())
                except Exception:
                    keys = []
                out.append({"name": fn.get("name"), "argument_keys": keys})
    elif group == "v1.responses":
        for item in body.get("output") or []:
            if isinstance(item, dict) and item.get("type") in ("function_call", "custom_tool_call"):
                try:
                    keys = sorted(json.loads(item.get("arguments") or "{}").keys())
                except Exception:
                    keys = []
                out.append({"name": item.get("name"), "argument_keys": keys})
    return out


def strip_volatile_headers(headers: dict[str, str]) -> dict[str, str]:
    """保留有契约意义的响应头，剔除 CDN/时间/长度等基础设施噪声。"""
    drop = {"date", "server", "cf-ray", "cf-cache-status", "report-to", "nel", "alt-svc",
            "set-cookie", "content-length", "transfer-encoding", "connection", "keep-alive",
            "vary", "x-request-id"}
    out = {}
    for k, v in headers.items():
        if k.lower() in drop:
            continue
        out[k.lower()] = v
    return dict(sorted(out.items()))
