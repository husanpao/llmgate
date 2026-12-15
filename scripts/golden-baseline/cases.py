#!/usr/bin/env python3
"""用例矩阵：端点 × 场景。全部可离线复跑（不依赖真实厂商 API Key），
上游为环境内已配置的自建模型服务。

约定：
  auth = gateway_bearer | gateway_xapikey | none | bad_bearer | admin | admin_none
  mode = strict（归一化后逐字段相等）| sse（事件序列 + 每事件键集 + 帧结构）| metrics
  expected_status / expected_error_type 为硬断言，不匹配即 FAIL（不降级为 SKIP）
"""
from __future__ import annotations

import os
from dataclasses import dataclass, field
from typing import Any


@dataclass
class Case:
    id: str
    group: str
    method: str
    path: str
    auth: str = "gateway_bearer"
    body: Any = None
    raw_body: bytes | None = None
    headers: dict[str, str] = field(default_factory=dict)
    query: str = ""
    stream: bool = False
    expected_status: int = 200
    # 已知双分支契约：状态取决于"网关是否已先开流"，仅用于流式上游错误场景
    status_alts: tuple[int, ...] = ()
    expected_error_type: str | None = None
    follow_cursor: bool = False
    mode: str = "strict"
    tags: tuple[str, ...] = ()
    notes: str = ""


ROUTE = os.environ.get("LITEGATE_ROUTE", "qwen4-35b-a3b")
# 线上另行配置的 Anthropic 协议路由（OpenAI 上游 /v1 与 Anthropic 上游 /v1 并存）
ROUTE_ANTHROPIC = os.environ.get("LITEGATE_ROUTE_ANTHROPIC", "qwen4-35b-a3b-anthropic")
TOOLS = [{
    "type": "function",
    "function": {
        "name": "get_weather",
        "description": "Get current weather for a city",
        "parameters": {"type": "object", "properties": {"city": {"type": "string"}},
                       "required": ["city"]},
    },
}]
A_TOOLS = [{
    "name": "get_weather",
    "description": "Get current weather for a city",
    "input_schema": {"type": "object", "properties": {"city": {"type": "string"}},
                     "required": ["city"]},
}]
R_TOOLS = [{
    "type": "function",
    "name": "get_weather",
    "description": "Get current weather for a city",
    "parameters": {"type": "object", "properties": {"city": {"type": "string"}},
                   "required": ["city"]},
}]

# 多键工具：用于观察 arguments 的键顺序（上游原始 vs 网关重编码）
MULTI_PARAMS = {
    "type": "object",
    "properties": {"city": {"type": "string"}, "unit": {"type": "string"},
                   "days": {"type": "integer"}},
    "required": ["city", "unit", "days"],
}
TOOLS_MULTI = [{"type": "function", "function": {
    "name": "get_forecast", "description": "Get a multi-day forecast for a city",
    "parameters": MULTI_PARAMS}}]
A_TOOLS_MULTI = [{"name": "get_forecast", "description": "Get a multi-day forecast for a city",
                  "input_schema": MULTI_PARAMS}]
R_TOOLS_MULTI = [{"type": "function", "name": "get_forecast",
                  "description": "Get a multi-day forecast for a city",
                  "parameters": MULTI_PARAMS}]
MULTI_PROMPT = ("Call get_forecast for Paris with unit celsius and days 3. "
                "Use the tool, do not answer in text.")

# 键序探针：小 map（≤32 键）与超大 map（>32 键）在 Erlang 中走不同编码路径
SMALL_META = {"zeta": 1, "alpha": 2, "mike": 3, "bravo": 4, "yankee": 5}
LARGE_META = {f"k{i:02d}": i for i in range(40)}

TEXT_PROMPT = "Reply with exactly: PONG"
THINK_PROMPT = "Reply with exactly: PONG"
TOOL_PROMPT = "What is the weather in Paris? Use the get_weather tool."
NO_THINK = {"enable_thinking": False}


def chat(body: dict, **kw) -> Case:
    return Case(group="v1.chat", method="POST", path="/v1/chat/completions", body=body, **kw)


def messages(body: dict, **kw) -> Case:
    kw.setdefault("headers", {})
    kw["headers"] = {"anthropic-version": "2023-06-01", **kw["headers"]}
    return Case(group="v1.messages", method="POST", path="/v1/messages", body=body, **kw)


def responses(body: dict, **kw) -> Case:
    return Case(group="v1.responses", method="POST", path="/v1/responses", body=body, **kw)


def admin(cid: str, path: str, **kw) -> Case:
    kw.setdefault("auth", "admin")
    kw.setdefault("method", "GET")
    return Case(id=cid, group="admin", path=path, **kw)


CASES: list[Case] = [
    # ---------------- /v1/chat/completions ----------------
    chat({"model": ROUTE, "messages": [{"role": "user", "content": TEXT_PROMPT}],
          "max_tokens": 32, "temperature": 0, "chat_template_kwargs": NO_THINK},
         id="nonstream_text", tags=("nonstream", "text")),
    chat({"model": ROUTE, "messages": [{"role": "user", "content": TEXT_PROMPT}],
          "max_tokens": 32, "temperature": 0, "stream": True,
          "stream_options": {"include_usage": True}, "chat_template_kwargs": NO_THINK},
         id="stream_text", stream=True, mode="sse", tags=("stream", "text")),
    chat({"model": ROUTE, "messages": [{"role": "user", "content": THINK_PROMPT}],
          "max_tokens": 256, "temperature": 0},
         id="nonstream_thinking_text", tags=("nonstream", "text", "thinking")),
    chat({"model": ROUTE, "messages": [{"role": "user", "content": THINK_PROMPT}],
          "max_tokens": 256, "temperature": 0, "stream": True,
          "stream_options": {"include_usage": True}},
         id="stream_thinking_text", stream=True, mode="sse", tags=("stream", "text", "thinking")),
    chat({"model": ROUTE, "messages": [{"role": "user", "content": TOOL_PROMPT}],
          "max_tokens": 256, "temperature": 0, "tools": TOOLS, "tool_choice": "auto",
          "chat_template_kwargs": NO_THINK},
         id="nonstream_tool_call", tags=("nonstream", "tool")),
    chat({"model": ROUTE, "messages": [{"role": "user", "content": TOOL_PROMPT}],
          "max_tokens": 256, "temperature": 0, "tools": TOOLS, "tool_choice": "auto",
          "stream": True, "chat_template_kwargs": NO_THINK},
         id="stream_tool_call", stream=True, mode="sse", tags=("stream", "tool")),
    chat({"model": ROUTE, "messages": [{"role": "user", "content": TOOL_PROMPT},
                                       {"role": "tool", "tool_call_id": "call_fixed_0001",
                                        "content": "{\"temperature\": 21, \"sky\": \"clear\"}"}],
          "max_tokens": 128, "temperature": 0, "tools": TOOLS, "chat_template_kwargs": NO_THINK},
         id="nonstream_tool_result_followup", tags=("nonstream", "tool", "multi_turn"),
         notes="工具结果回传轮次（tool 角色消息）"),

    chat({"model": ROUTE, "messages": [{"role": "user", "content": MULTI_PROMPT}],
          "max_tokens": 256, "temperature": 0, "tools": TOOLS_MULTI,
          "chat_template_kwargs": NO_THINK},
         id="nonstream_tool_multi_key", tags=("nonstream", "tool", "protocol"),
         notes="多键工具：观察 arguments JSON 键顺序"),
    chat({"model": ROUTE, "messages": [{"role": "user", "content": MULTI_PROMPT}],
          "max_tokens": 256, "temperature": 0, "tools": TOOLS_MULTI, "stream": True,
          "chat_template_kwargs": NO_THINK},
         id="stream_tool_multi_key", stream=True, mode="sse", tags=("stream", "tool", "protocol"),
         notes="多键工具流式：arguments 增量拼接后的键顺序"),
    chat({"model": ROUTE, "messages": [{"role": "user", "content": "hi"}],
          "max_tokens": 16, "temperature": 5, "stream": True},
         id="stream_upstream_error", stream=True, mode="sse",
         expected_status=400, status_alts=(200,), tags=("stream", "error", "upstream"),
         notes="流式请求遇上游参数错误：400 JSON 或（网关已先开流时）200 SSE + event: error"),

    # 错误场景
    chat({"model": ROUTE, "messages": [{"role": "user", "content": "hi"}], "max_tokens": 64,
          "chat_template_kwargs": NO_THINK},
         id="auth_via_x_api_key", auth="gateway_xapikey", tags=("nonstream", "compat"),
         notes="OpenAI 端点亦接受 x-api-key（双协议共用鉴权）"),
    chat({"messages": [{"role": "user", "content": "hi"}]},
         id="error_missing_model", expected_status=400,
         expected_error_type="invalid_request_error", tags=("error", "param")),
    chat({}, id="error_malformed_json", raw_body=b'{"model":',
         headers={"Content-Type": "application/json"}, expected_status=400,
         expected_error_type="invalid_request_error", tags=("error", "param")),
    chat({"model": "route-does-not-exist",
          "messages": [{"role": "user", "content": "hi"}]},
         id="error_unknown_model", expected_status=404,
         expected_error_type="not_found_error", tags=("error", "param")),
    chat({"model": ROUTE, "messages": [{"role": "user", "content": "hi"}], "max_tokens": 16},
         id="error_auth_missing", auth="none", expected_status=401,
         expected_error_type="authentication_error", tags=("error", "auth")),
    chat({"model": ROUTE, "messages": [{"role": "user", "content": "hi"}], "max_tokens": 16},
         id="error_auth_invalid", auth="bad_bearer", expected_status=401,
         expected_error_type="authentication_error", tags=("error", "auth")),
    chat({"model": ROUTE, "messages": [{"role": "user", "content": "hi"}],
          "max_tokens": 16, "temperature": 5},
         id="error_upstream_invalid_param", expected_status=400,
         expected_error_type="invalid_request_error", tags=("error", "upstream"),
         notes="上游 400 经网关透出，验证 upstream 错误包装"),

    # ---- OpenAI 客户端 → Anthropic 上游（跨协议合成帧）----
    chat({"model": ROUTE_ANTHROPIC, "messages": [{"role": "user", "content": TEXT_PROMPT}],
          "max_tokens": 64, "temperature": 0.7},
         id="via_anthropic_upstream_nonstream", tags=("nonstream", "cross_protocol"),
         notes="OpenAI 请求打 Anthropic 协议上游：验证 a2o 响应合成字段顺序"),
    chat({"model": ROUTE_ANTHROPIC, "messages": [{"role": "user", "content": TEXT_PROMPT}],
          "max_tokens": 64, "temperature": 0.7, "stream": True,
          "stream_options": {"include_usage": True}},
         id="via_anthropic_upstream_stream", stream=True, mode="sse",
         tags=("stream", "cross_protocol"),
         notes="Anthropic 上游 → OpenAI 客户端合成 SSE：帧字段顺序与 [DONE]"),

    # ---------------- /v1/messages（Anthropic） ----------------
    messages({"model": ROUTE, "max_tokens": 256, "tools": A_TOOLS_MULTI,
              "messages": [{"role": "user", "content": MULTI_PROMPT}]},
             id="nonstream_tool_multi_key", tags=("nonstream", "tool", "protocol"),
             auth="gateway_xapikey", notes="Anthropic 工具输入 JSON 键顺序"),
    messages({"model": ROUTE, "max_tokens": 64, "stream": True, "temperature": 5,
              "messages": [{"role": "user", "content": "hi"}]},
             id="stream_upstream_error", stream=True, mode="sse",
             expected_status=400, status_alts=(200,), tags=("stream", "error", "upstream"),
             auth="gateway_xapikey",
             notes="待确认项 4：上游在开流前失败 → 直接 400 JSON，不发任何 "
                   "message_start/message_delta/message_stop。若网关已先开流（上游首字节"
                   "超过等待阈值，实测 >15s 时发生一次），则返回 200 SSE，仅含 ': litegate "
                   "waiting' 保活与 event: error，同样不补生命周期事件；该分支证据见 "
                   "golden/v1.messages/_variant_error_after_stream_open/"),
    messages({"model": ROUTE, "max_tokens": 64,
              "messages": [{"role": "user", "content": TEXT_PROMPT}]},
             id="nonstream_text", tags=("nonstream", "text"), auth="gateway_xapikey"),
    messages({"model": ROUTE, "max_tokens": 64, "stream": True,
              "messages": [{"role": "user", "content": TEXT_PROMPT}]},
             id="stream_text", stream=True, mode="sse", tags=("stream", "text"),
             auth="gateway_xapikey"),
    messages({"model": ROUTE, "max_tokens": 256, "tools": A_TOOLS,
              "messages": [{"role": "user", "content": TOOL_PROMPT}]},
             id="nonstream_tool_use", tags=("nonstream", "tool"), auth="gateway_xapikey"),
    messages({"model": ROUTE, "max_tokens": 256, "tools": A_TOOLS, "stream": True,
              "messages": [{"role": "user", "content": TOOL_PROMPT}]},
             id="stream_tool_use", stream=True, mode="sse", tags=("stream", "tool"),
             auth="gateway_xapikey"),
    messages({"model": ROUTE, "max_tokens": 128,
              "messages": [{"role": "user", "content": THINK_PROMPT}],
              "thinking": {"type": "enabled", "budget_tokens": 64}},
             id="nonstream_thinking", tags=("nonstream", "thinking"), auth="gateway_xapikey"),
    messages({"model": ROUTE, "messages": [{"role": "user", "content": "hi"}]},
             id="max_tokens_defaulted", expected_status=200,
             tags=("nonstream", "default"), auth="gateway_xapikey",
             notes="Anthropic 请求缺 max_tokens 时网关补 default_max_tokens，不报错"
                   "（apps/lg_provider/src/lg_conv_req.erl:41-44）"),
    messages({"model": ROUTE, "max_tokens": 64,
              "messages": [{"role": "user", "content": TEXT_PROMPT}]},
             id="no_anthropic_version_header", expected_status=200,
             headers={"anthropic-version": ""}, auth="gateway_xapikey",
             tags=("nonstream", "compat"),
             notes="anthropic-version 头缺失时仍可调用（网关不强制）"),

    # ---- Anthropic 原生上游（qwen4-35b-a3b-anthropic）----
    messages({"model": ROUTE_ANTHROPIC, "max_tokens": 64,
              "messages": [{"role": "user", "content": TEXT_PROMPT}]},
             id="native_nonstream_text", tags=("nonstream", "native_anthropic"),
             auth="gateway_xapikey",
             notes="Anthropic→Anthropic 同协议透传：id 前缀、thinking.signature、键顺序"),
    messages({"model": ROUTE_ANTHROPIC, "max_tokens": 64, "stream": True,
              "messages": [{"role": "user", "content": TEXT_PROMPT}]},
             id="native_stream_text", stream=True, mode="sse",
             tags=("stream", "native_anthropic"), auth="gateway_xapikey",
             notes="原生 Anthropic SSE：content_block_start 是否带 signature、无 [DONE]"),
    messages({"model": ROUTE_ANTHROPIC, "max_tokens": 32, "temperature": 0.7,
              "messages": [{"role": "user", "content": TEXT_PROMPT}]},
             id="native_nonstream_float_07", tags=("nonstream", "protocol"),
             auth="gateway_xapikey", notes="待确认项 2：temperature=0.7 的写法"),
    messages({"model": ROUTE_ANTHROPIC, "max_tokens": 32, "temperature": 0.7,
              "stream": True, "messages": [{"role": "user", "content": TEXT_PROMPT}]},
             id="native_stream_float_07", stream=True, mode="sse", tags=("stream", "protocol"),
             auth="gateway_xapikey", notes="待确认项 2：流式下 0.7 是否影响帧内容"),
    messages({"model": ROUTE_ANTHROPIC, "max_tokens": 32, "temperature": 1e-07,
              "messages": [{"role": "user", "content": TEXT_PROMPT}]},
             id="native_nonstream_float_exponent", tags=("nonstream", "protocol"),
             auth="gateway_xapikey", notes="待确认项 2：极端值 1e-7 是否被接受"),
    messages({"model": ROUTE_ANTHROPIC, "max_tokens": 32, "temperature": 5,
              "messages": [{"role": "user", "content": "hi"}]},
             id="native_error_upstream_param", expected_status=400,
             expected_error_type="invalid_request_error",
             tags=("error", "upstream", "native_anthropic"), auth="gateway_xapikey",
             notes="Anthropic 原生上游 400 透出：对比 OpenAI 上游多了 code 段"),
    messages({"model": ROUTE_ANTHROPIC, "max_tokens": 32, "temperature": 5, "stream": True,
              "messages": [{"role": "user", "content": "hi"}]},
             id="native_stream_upstream_error", stream=True, mode="sse",
             expected_status=400, expected_error_type="invalid_request_error",
             status_alts=(200,),
             tags=("stream", "error", "upstream", "native_anthropic"), auth="gateway_xapikey",
             notes="待确认项 4：error 后是否补 message_stop 等 finish 帧"),
    messages({"model": ROUTE, "max_tokens": 16,
              "messages": [{"role": "user", "content": "hi"}]},
             id="error_auth_missing", auth="none", expected_status=401,
             expected_error_type="authentication_error", tags=("error", "auth")),

    # ---------------- /v1/responses ----------------
    responses({"model": ROUTE, "input": TEXT_PROMPT, "max_output_tokens": 32,
               "reasoning": {"effort": "none"}},
              id="nonstream_text", tags=("nonstream", "text")),
    responses({"model": ROUTE, "input": TEXT_PROMPT, "max_output_tokens": 32, "stream": True,
               "reasoning": {"effort": "none"}},
              id="stream_text", stream=True, mode="sse", tags=("stream", "text")),
    responses({"model": ROUTE, "input": TOOL_PROMPT, "max_output_tokens": 256,
               "tools": R_TOOLS, "tool_choice": "auto", "reasoning": {"effort": "none"}},
              id="nonstream_tool_call", tags=("nonstream", "tool")),
    responses({"model": ROUTE, "input": TOOL_PROMPT, "max_output_tokens": 256,
               "tools": R_TOOLS, "tool_choice": "auto", "stream": True,
               "reasoning": {"effort": "none"}},
              id="stream_tool_call", stream=True, mode="sse", tags=("stream", "tool")),
    responses({"model": ROUTE, "input": THINK_PROMPT, "max_output_tokens": 256},
              id="nonstream_thinking", tags=("nonstream", "thinking")),
    responses({"model": ROUTE, "input": MULTI_PROMPT, "max_output_tokens": 256,
               "tools": R_TOOLS_MULTI, "tool_choice": "auto",
               "reasoning": {"effort": "none"}},
              id="nonstream_tool_multi_key", tags=("nonstream", "tool", "protocol")),
    responses({"model": ROUTE, "input": TEXT_PROMPT, "max_output_tokens": 32,
               "temperature": 1.0, "top_p": 1.0, "reasoning": {"effort": "none"}},
              id="nonstream_float_echo", tags=("nonstream", "protocol"),
              notes="待确认项 2：浮点参数回显写法（1.0 是否被写成 1）"),
    responses({"model": ROUTE, "input": TEXT_PROMPT, "max_output_tokens": 32,
               "temperature": 1e-07, "top_p": 0.5, "reasoning": {"effort": "none"}},
              id="nonstream_float_exponent", tags=("nonstream", "protocol"),
              notes="待确认项 2：分数/指数写法回显（1e-07 → 1.0e-7?）"),
    responses({"model": ROUTE, "input": TEXT_PROMPT, "max_output_tokens": 16,
               "metadata": SMALL_META, "reasoning": {"effort": "none"}},
              id="nonstream_metadata_small", tags=("nonstream", "protocol"),
              notes="待确认项 1：≤32 键 map 的键序（预期字典序）"),
    responses({"model": ROUTE, "input": TEXT_PROMPT, "max_output_tokens": 16,
               "metadata": LARGE_META, "reasoning": {"effort": "none"}},
              id="nonstream_metadata_large", tags=("nonstream", "protocol"),
              notes="待确认项 1：>32 键 map 退化为 Erlang 哈希序（Go 无法逐字节复刻）"),
    responses({"model": ROUTE, "input": "hi", "max_output_tokens": 16, "stream": True,
               "temperature": 5},
              id="stream_upstream_error", stream=True, mode="sse",
              expected_status=400, status_alts=(200,), tags=("stream", "error", "upstream"),
              notes="Responses 流式上游错误：400 JSON 或 200 SSE + event: error"),
    responses({"input": TEXT_PROMPT}, id="error_missing_model", expected_status=400,
              expected_error_type="invalid_request_error", tags=("error", "param")),
    responses({"model": ROUTE, "input": "hi"}, id="error_auth_missing", auth="none",
              expected_status=401, expected_error_type="authentication_error",
              tags=("error", "auth")),

    # ---------------- 其它网关接口 ----------------
    Case(id="list", group="v1.models", method="GET", path="/v1/models",
         tags=("models",)),
    Case(id="list_auth_missing", group="v1.models", method="GET", path="/v1/models",
         auth="none", expected_status=401, expected_error_type="authentication_error",
         tags=("error", "auth")),
    Case(id="count_tokens", group="v1.misc", method="POST", path="/v1/messages/count_tokens",
         auth="gateway_xapikey", headers={"anthropic-version": "2023-06-01"},
         body={"model": ROUTE, "messages": [{"role": "user", "content": "hello world"}]},
         tags=("count_tokens",)),
    # 上游不具备能力：网关透传 404，用于固定"接口不可用"的行为（不是网关缺陷）
    Case(id="embeddings_upstream_unsupported", group="v1.unsupported", method="POST",
         path="/v1/embeddings", body={"model": ROUTE, "input": "hi"},
         expected_status=404, expected_error_type="not_found_error",
         tags=("unavailable",)),
    Case(id="images_upstream_unsupported", group="v1.unsupported", method="POST",
         path="/v1/images/generations", body={"model": ROUTE, "prompt": "a cat"},
         expected_status=404, expected_error_type="not_found_error",
         tags=("unavailable",)),
    Case(id="speech_upstream_unsupported", group="v1.unsupported", method="POST",
         path="/v1/audio/speech",
         body={"model": ROUTE, "input": "hi", "voice": "alloy"},
         expected_status=404, expected_error_type="not_found_error",
         tags=("unavailable",)),
    Case(id="systemone_upstream_unsupported", group="v1.unsupported", method="POST",
         path="/v1/systemone",
         body={"model": ROUTE, "messages": [{"role": "user", "content": "hi"}]},
         expected_status=404, expected_error_type="not_found_error",
         tags=("unavailable",)),
    Case(id="get", group="health", method="GET", path="/health", auth="none", tags=("health",)),
    Case(id="get", group="metrics", method="GET", path="/metrics", auth="none",
         mode="metrics", tags=("metrics",)),

    # ---------------- 管理 API（只读） ----------------
    admin("auth_me", "/api/auth/me", tags=("admin", "auth")),
    admin("auth_me_unauth", "/api/auth/me", auth="admin_none", expected_status=401,
          tags=("admin", "error", "auth")),
    admin("version", "/api/version", tags=("admin",)),
    admin("overview", "/api/overview", mode="envelope", tags=("admin", "dashboard")),
    admin("routes", "/api/routes", mode="envelope", tags=("admin", "routing")),
    admin("route_detail", f"/api/routes/{ROUTE}", mode="shape", tags=("admin", "routing")),
    admin("route_capabilities", f"/api/routes/{ROUTE}/capabilities", mode="shape",
          tags=("admin", "routing")),
    admin("keys", "/api/keys", mode="envelope", tags=("admin", "keys")),
    admin("credentials", "/api/credentials", mode="envelope", tags=("admin", "credentials")),
    admin("catalog_models", "/api/catalog/models", mode="envelope", tags=("admin", "catalog")),
    admin("catalog_providers", "/api/catalog/providers", mode="envelope", tags=("admin", "catalog")),
    admin("settings", "/api/settings", mode="shape", tags=("admin", "settings")),
    admin("health", "/api/health", mode="envelope", tags=("admin", "health")),
    admin("logs", "/api/logs?limit=2", mode="envelope", tags=("admin", "logs")),
    admin("usage", "/api/usage", mode="envelope", tags=("admin", "usage")),
    admin("limits", "/api/limits", mode="envelope", tags=("admin", "limits")),
    admin("budgets", "/api/budgets", mode="envelope", tags=("admin", "budgets")),
    admin("plans", "/api/plans", mode="envelope", tags=("admin", "plans")),
    admin("balances", "/api/balances", mode="envelope", tags=("admin", "balances")),
    admin("store", "/api/store", mode="envelope", tags=("admin", "store")),
    admin("middleware", "/api/middleware", mode="envelope", tags=("admin", "middleware")),
    admin("unfit", "/api/unfit", mode="envelope", tags=("admin", "unfit")),
    admin("sessions", "/api/sessions", mode="envelope", tags=("admin", "sessions")),
    admin("users", "/api/users", mode="envelope", tags=("admin", "users")),
    admin("alerts_rules", "/api/alerts/rules", mode="envelope", tags=("admin", "alerts")),
    admin("alerts_channels", "/api/alerts/channels", mode="envelope", tags=("admin", "alerts")),
    admin("alerts_history", "/api/alerts/history", mode="envelope", tags=("admin", "alerts")),
    admin("backups", "/api/backups", mode="envelope", tags=("admin", "backups")),
    admin("redact_config", "/api/redact/config", mode="shape", tags=("admin", "redact")),
    admin("redact_types", "/api/redact/types", mode="shape", tags=("admin", "redact")),
    admin("live_state", "/api/live/state", mode="envelope", tags=("admin", "live")),
    admin("openapi", "/api/openapi.json", mode="shape", tags=("admin", "contract")),
    # ---- 游标分页 ----
    admin("logs_page1", "/api/logs?limit=2", mode="envelope", follow_cursor=True,
          tags=("admin", "logs", "pagination"),
          notes="第 1 页 + 用返回的 next_cursor 取第 2 页"),
    admin("logs_invalid_cursor", "/api/logs?limit=2&cursor=not-a-real-cursor",
          mode="envelope", tags=("admin", "logs", "pagination")),
    admin("sessions_page1", "/api/sessions?limit=2", mode="envelope", follow_cursor=True,
          tags=("admin", "sessions", "pagination")),
    # ---- 配置导出/导入的错误语义（只读或必定失败，不改动配置）----
    admin("config_export_no_passphrase", "/api/config/export", method="POST", body={},
          expected_status=400, mode="strict", tags=("admin", "config", "error"),
          notes="导出必须带 passphrase；缺省被拒，不产生导出文件"),
    admin("config_export_short_passphrase", "/api/config/export", method="POST",
          body={"passphrase": "short"}, expected_status=400, mode="strict",
          tags=("admin", "config", "error")),
    admin("config_import_invalid_format", "/api/config/import", method="POST",
          body={"data": "not-a-valid-blob"}, expected_status=400, mode="strict",
          tags=("admin", "config", "error"),
          notes="格式校验先于事务，失败不写入任何配置"),
    admin("config_import_bad_mode", "/api/config/import", method="POST",
          body={"data": "x", "mode": "bogus"}, expected_status=400, mode="strict",
          tags=("admin", "config", "error")),
]

# 非幂等写操作：仅登记，不执行（避免污染现有配置/数据）
WRITE_OPS_NOT_EXECUTED = [
    ("POST", "/api/routes", "新建/覆盖路由", "会改动路由表"),
    ("PUT", "/api/routes/{name}", "更新路由", "会改动现有路由"),
    ("DELETE", "/api/routes/{name}", "删除路由", "破坏性"),
    ("POST", "/api/keys", "创建 Key", "已执行一次（临时测试 Key，用后撤销）"),
    ("PUT", "/api/keys/{id}", "更新 Key", "会改动现有 Key"),
    ("DELETE", "/api/keys/{id}", "删除 Key", "破坏性"),
    ("POST", "/api/credentials", "新增上游凭证", "会写入凭证"),
    ("PUT", "/api/credentials/{id}", "更新凭证", "会改动上游凭证"),
    ("DELETE", "/api/credentials/{id}", "删除凭证", "破坏性"),
    ("POST", "/api/catalog/sync", "同步模型目录", "会触发上游枚举与写库"),
    ("POST", "/api/catalog/import", "导入模型目录", "会写库"),
    ("POST", "/api/health/probe", "主动探测上游", "会打真实上游"),
    ("POST", "/api/health/reset", "重置冷却状态", "会改动运行时状态"),
    ("POST", "/api/balances/refresh", "刷新余额", "会打真实上游"),
    ("POST", "/api/plans/refresh", "刷新套餐", "会打真实上游"),
    ("POST", "/api/store/cleanup", "清理存储", "破坏性"),
    ("POST", "/api/backups", "创建备份", "写磁盘"),
    ("DELETE", "/api/backups/{name}", "删除备份", "破坏性"),
    ("POST", "/api/config/import", "导入配置", "会覆盖现有配置"),
    ("PUT", "/api/settings/{key}", "改运行参数", "会改动线上行为"),
    ("POST", "/api/alerts/channels/{id}/test", "发送测试告警", "会外发消息"),
    ("POST", "/api/middleware/test", "执行中间件插件", "会执行插件代码"),
    ("POST", "/api/middleware/plugins/rescan", "重扫插件", "会加载插件"),
    ("POST", "/api/otlp/test", "OTLP 测试", "会外发遥测"),
    ("POST", "/api/otlp/test-metric", "OTLP 指标测试", "会外发遥测"),
    ("PUT", "/api/auth/password", "改管理员密码", "会锁死后续登录"),
    ("POST", "/api/users", "新建用户", "写库"),
    ("DELETE", "/api/users/{id}", "删除用户", "破坏性"),
    ("POST", "/api/redact/values", "新增脱敏词条", "写库"),
    ("DELETE", "/api/unfit/forget", "清除不适合路由记录", "写库"),
]
