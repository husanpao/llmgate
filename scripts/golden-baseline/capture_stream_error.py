#!/usr/bin/env python3
"""构造 Anthropic 流式 `event: error` 样本（并发扰动法）。

原理：上游并发上限为 1。先发一个长请求占住上游槽位，再发"必然被上游拒绝"的
流式请求。后者在网关的预开流等待阈值内拿不到上游结果，网关就会先返回
200 + text/event-stream 并持续发 `: litegate waiting` 保活；等轮到它执行时上游
立即 400，网关把错误转成 SSE `event: error`。整个过程中不修改任何配置。

用法：
  LITEGATE_KEY=... python3 collector/capture_stream_error.py --base https://... \
      --route qwen4-35b-a3b-anthropic --out golden/v1.messages/_variant_error_after_stream_open
"""
from __future__ import annotations

import argparse
import json
import sys
import threading
import time
from pathlib import Path

import httpc
import normalize


def hold_upstream(base: str, key: str, route: str, seconds: float, timeout: float) -> None:
    body = json.dumps({
        "model": route, "max_tokens": 4096,
        "messages": [{"role": "user", "content": "Write a long detailed essay about the sea."}],
    }).encode()
    httpc.request("POST", base + "/v1/messages",
                  {"x-api-key": key, "anthropic-version": "2023-06-01",
                   "Content-Type": "application/json"}, body, timeout)


def main() -> int:
    ap = argparse.ArgumentParser()
    ap.add_argument("--base", required=True)
    ap.add_argument("--key", required=True)
    ap.add_argument("--route", default="qwen4-35b-a3b-anthropic")
    ap.add_argument("--out", required=True)
    ap.add_argument("--delay", type=float, default=1.0)
    ap.add_argument("--timeout", type=float, default=180.0)
    args = ap.parse_args()

    th = threading.Thread(target=hold_upstream,
                          args=(args.base, args.key, args.route, 60, args.timeout), daemon=True)
    th.start()
    time.sleep(args.delay)

    body = json.dumps({
        "model": args.route, "max_tokens": 32, "stream": True, "temperature": 5,
        "messages": [{"role": "user", "content": "hi"}],
    }).encode()
    r = httpc.request("POST", args.base + "/v1/messages",
                      {"x-api-key": args.key, "anthropic-version": "2023-06-01",
                       "Content-Type": "application/json"}, body, args.timeout)

    out = Path(args.out)
    out.mkdir(parents=True, exist_ok=True)
    (out / "response.raw.body").write_bytes(r.body)
    (out / "response.meta.json").write_text(json.dumps({
        "status": r.status, "content_type": r.header("content-type"),
        "duration_ms": r.duration_ms, "ttft_ms": r.ttft_ms,
        "transport_error": r.transport_error,
        "recipe": "抢先占满上游并发槽位后发起必失败流式请求",
    }, ensure_ascii=False, indent=2) + "\n", encoding="utf-8")

    frames = normalize.parse_sse(r.body)
    if frames:
        (out / "sse.raw.txt").write_bytes(r.body)
        with (out / "sse.frames.jsonl").open("w", encoding="utf-8") as fh:
            for fr in frames:
                fh.write(json.dumps(fr, ensure_ascii=False) + "\n")
        _, contract = normalize.normalize_sse(frames)
        (out / "contract.json").write_text(json.dumps(
            {"status": r.status, "content_type": r.header("content-type"),
             "sse": {k: v for k, v in contract.items() if k != "texts"}},
            ensure_ascii=False, indent=2) + "\n", encoding="utf-8")

    has_err = b"event: error" in r.body
    print(f"[capture] status={r.status} ct={r.header('content-type')} "
          f"framing={len(frames)} event_error={has_err} ttft={r.ttft_ms}ms")
    return 0 if has_err else 1


if __name__ == "__main__":
    sys.exit(main())
