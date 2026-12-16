#!/usr/bin/env python3
"""确定性 mock 上游：缓存/OTLP 用例专用。

- POST /v1/chat/completions  非流式 JSON；stream=true 时 SSE
- POST /v1/embeddings        固定向量
- GET  /counters             各模型/路径调用次数
- POST /reset                清零计数

模型名含 "err" 时返回 500，用于验证“上游错误不缓存”。
"""
from __future__ import annotations

import json
import threading
from http.server import BaseHTTPRequestHandler, ThreadingHTTPServer

COUNTS: dict[str, int] = {}
LOCK = threading.Lock()


def bump(key: str) -> int:
    with LOCK:
        COUNTS[key] = COUNTS.get(key, 0) + 1
        return COUNTS[key]


class H(BaseHTTPRequestHandler):
    protocol_version = "HTTP/1.1"

    def log_message(self, *a):
        pass

    def _json(self, code: int, obj) -> None:
        raw = json.dumps(obj, ensure_ascii=False).encode()
        self.send_response(code)
        self.send_header("Content-Type", "application/json")
        self.send_header("Content-Length", str(len(raw)))
        self.end_headers()
        self.wfile.write(raw)

    def do_GET(self):
        if self.path == "/counters":
            with LOCK:
                self._json(200, dict(COUNTS))
        else:
            self._json(404, {"error": {"message": "not found", "type": "not_found_error"}})

    def do_POST(self):
        n = int(self.headers.get("Content-Length") or 0)
        body = json.loads(self.rfile.read(n) or b"{}")
        model = str(body.get("model") or "")
        if self.path == "/reset":
            with LOCK:
                COUNTS.clear()
            self._json(200, {"ok": True})
            return
        if self.path == "/v1/embeddings":
            bump("embeddings")
            self._json(200, {"object": "list", "model": model, "data": [
                {"object": "embedding", "index": 0, "embedding": [0.125, 0.25, 0.5]}],
                "usage": {"prompt_tokens": 3, "total_tokens": 3}})
            return
        if self.path != "/v1/chat/completions":
            self._json(404, {"error": {"message": "no route", "type": "not_found_error"}})
            return
        if "err" in model:
            bump("chat_err")
            self._json(500, {"error": {"message": "mock upstream failure",
                                       "type": "server_error"}})
            return
        if body.get("stream"):
            bump("chat_stream")
            self.send_response(200)
            self.send_header("Content-Type", "text/event-stream")
            self.send_header("Cache-Control", "no-cache")
            self.send_header("Connection", "close")
            self.end_headers()
            texts = ["stream-ok"]
            if "tokens3" in model:
                texts = ["abcdefghijkl"]
            elif "slow" in model:
                texts = [f"part-{i} " for i in range(20)]
            for i, text in enumerate(texts):
                chunk = {"id": "chatcmpl-mockstream0001",
                         "object": "chat.completion.chunk",
                         "created": 1700000000, "model": model,
                         "choices": [{"index": 0,
                                      "delta": ({"role": "assistant", "content": text}
                                                if i == 0 else {"content": text}),
                                      "finish_reason": None}]}
                self.wfile.write(f"data: {json.dumps(chunk)}\n\n".encode())
                self.wfile.flush()
                if "slow" in model:
                    import time
                    time.sleep(0.12)
            done = {"id": "chatcmpl-mockstream0001", "object": "chat.completion.chunk",
                    "created": 1700000000, "model": model,
                    "choices": [{"index": 0, "delta": {}, "finish_reason": "stop"}]}
            self.wfile.write(f"data: {json.dumps(done)}\n\n".encode())
            self.wfile.write(b"data: [DONE]\n\n")
            self.wfile.flush()
            self.close_connection = True
            return
        bump("chat")
        content = "1" if model == "judge-model" else "cached-body-v1"
        self._json(200, {
            "id": "chatcmpl-mockcache0001", "object": "chat.completion",
            "created": 1700000000, "model": model,
            "choices": [{"index": 0, "message": {"role": "assistant",
                                                "content": content},
                        "finish_reason": "stop"}],
            "usage": {"prompt_tokens": 3, "completion_tokens": 2, "total_tokens": 5},
        })


if __name__ == "__main__":
    ThreadingHTTPServer(("127.0.0.1", 18091), H).serve_forever()
