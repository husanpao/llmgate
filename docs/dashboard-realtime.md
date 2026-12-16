# 仪表盘实时通道：图表数据与会话事件 schema

> 分支：`dashboard-realtime`（基于 `main` `9e802f8`）
> 实现：`internal/dashboard`（`dashboard.go` / `charts.go` / `session.go`）、`internal/api/dashboard.go`、`internal/gateway/gateway.go`、`internal/gateway/stream.go`
> 适用范围：控制台仪表盘（`/api/dashboard/ws`、`/api/dashboard/stream`），不属于 1.7.4 的 108 op 兼容面，未改动任何既有 `/api` 路径或字段。

## 1. 传输与帧包络

| 端点 | 协议 | 说明 |
|---|---|---|
| `GET /api/dashboard/ws` | WebSocket，每条消息一个 JSON 帧 | 主通道；客户端可发送 `{"type":"resync"}` 请求快照 |
| `GET /api/dashboard/stream` | SSE，`event:` 等于帧的 `type`，`data:` 为同一 JSON | 回退通道，帧内容与 WS 完全一致 |

鉴权沿用控制台会话（cookie `lg_session` 或 `Authorization: Bearer lgs-...`）。`console_auth=false` 时等同于本地管理员。

帧类型：

| `type` | 触发 | 说明 |
|---|---|---|
| `snapshot` | 订阅时、每 30 个 tick、收到 `resync` | 全量：卡片、图表全窗口、Top 榜、最近请求、健康度、24h 汇总、在途会话 |
| `delta` | 每 1 秒 | 增量：卡片、图表最近 5 个点、Top 榜、最近请求 |
| `heartbeat` | 每 15 个 tick | 连接保活 |
| `alert` | 告警 | 仅管理员 |
| `session` | 请求生命周期 | 新增：实时会话事件（见 §4） |

公共字段：`type`、`ts`（毫秒）、`seq`、`scope`（`admin`/`user`）、`dropped`（自上一成功帧以来被丢弃的聚合帧数）、`session_dropped`（本连接累计丢弃的会话帧数）。

## 2. 图表数据（snapshot / delta 新增字段）

`cards`、`top_routes`、`top_models`、`recent_requests`、`provider_health`、`requests_24h`、`cost_usd_24h` 保持原样；新增字段全部带 `omitempty`，旧前端可忽略。聚合全部在内存完成，1 秒 tick 不读 SQLite；24h 汇总与健康度仍为 30 秒低频刷新。

### 2.1 新增顶层字段

| 字段 | 类型 | 说明 |
|---|---|---|
| `top_keys` | array | Top 5 API Key（按请求数），`{key,requests,tokens,errors,cost_usd}`；普通用户仅自己的 Key |
| `top_statuses` | array | Top 5 状态码，`{status,requests,errors}`；普通用户仅自己的请求 |
| `charts` | object | 图表窗口，见 §2.2 |
| `sessions` | array | 仅 `snapshot`：当前在途请求，供重连/刷新补齐，见 §3.4 |

`top_models` 使用实际命中的上游模型（`upstream_model`，缺失时回退客户端模型），不再与 `top_routes` 重复；`recent_requests[].model` 仍是客户端请求的模型名。

### 2.2 `charts`

| 字段 | 类型 | 说明 |
|---|---|---|
| `window_s` | int | 序列窗口，固定 60（1 秒 1 点） |
| `series` | array | 每秒 1 点；`snapshot` 含 61 点（含当前秒），`delta` 仅含当前秒及前 5 秒共 6 点 |
| `totals` | object | 5 分钟趋势窗口汇总 |

`series[]`（`ChartPoint`）：

| 字段 | 类型 | 说明 |
|---|---|---|
| `ts` | int | 该秒起点（毫秒），客户端按 `ts` 合并/去重 |
| `requests` | int | 请求量 |
| `input_tokens` / `output_tokens` | int | 输入/输出 tokens |
| `tokens` | int | `input+output` tokens |
| `errors` | int | `status>=400` 的请求数 |
| `requests_4xx` / `requests_5xx` | int | 4xx / 5xx 请求数 |
| `error_rate` | float | `errors/requests`（无请求为 0） |
| `cost_usd` | float | 成本 |
| `p50_ms` / `p95_ms` | int | 该秒延迟分位（直方图上界） |
| `ttft_p95_ms` | int | 该秒首 token 延迟 p95 |
| `cache_hits` | int | 响应缓存命中请求数 |
| `cache_read_tokens` | int | 上游 prompt cache 读取 tokens |
| `concurrency` | int | 该秒并发（在途请求数） |
| `streams` | int | 该秒在途流式请求数 |

`totals`（`ChartTotals`）：

| 字段 | 类型 | 说明 |
|---|---|---|
| `window_s` | int | 300 |
| `requests` / `errors` / `error_rate` | int/float | 5 分钟请求、错误与错误率 |
| `requests_4xx` / `requests_5xx` | int | 5 分钟 4xx / 5xx 请求数 |
| `input_tokens` / `output_tokens` / `tokens` | int | 5 分钟 tokens |
| `cache_read_tokens` / `cache_write_tokens` | int | 5 分钟缓存 tokens |
| `p50_ms` / `p95_ms` / `p99_ms` | int | 5 分钟延迟分位 |
| `ttft_p95_ms` | int | 5 分钟首 token 延迟 p95 |
| `cost_usd` | float | 5 分钟成本 |
| `cache_hits` / `cache_hit_rate` | int/float | 响应缓存命中数/命中率 |
| `inflight` / `streams` | int | 当前在途/流式请求数 |

### 2.3 示例（管理员 snapshot，节选）

```json
{
  "type": "snapshot",
  "ts": 1700000000000,
  "seq": 31,
  "scope": "admin",
  "cards": {
    "qps": 12,
    "tokens_per_s": 3400,
    "error_rate": 0.008,
    "cost_usd_per_min": 0.42,
    "p50_ms": 500,
    "p95_ms": 2000,
    "p99_ms": 5000,
    "active_streams": 3,
    "requests_24h": 128340,
    "cost_usd_24h": 187.32
  },
  "top_keys": [
    {"key": "prod-key", "requests": 120, "tokens": 34500, "errors": 2, "cost_usd": 0.42}
  ],
  "top_statuses": [
    {"status": 200, "requests": 118, "errors": 0},
    {"status": 429, "requests": 4, "errors": 4}
  ],
  "charts": {
    "window_s": 60,
    "series": [
      {"ts": 1699999999000, "requests": 11, "tokens": 3100, "errors": 0, "error_rate": 0,
       "cost_usd": 0.39, "p50_ms": 500, "p95_ms": 2000, "cache_hits": 1,
       "cache_read_tokens": 512, "concurrency": 4, "streams": 2},
      {"ts": 1700000000000, "requests": 12, "tokens": 3400, "errors": 1, "error_rate": 0.083,
       "cost_usd": 0.42, "p50_ms": 500, "p95_ms": 2000, "cache_hits": 0,
       "cache_read_tokens": 0, "concurrency": 3, "streams": 2}
    ],
    "totals": {
      "window_s": 300, "requests": 3600, "errors": 29, "error_rate": 0.008,
      "input_tokens": 810000, "output_tokens": 210000, "tokens": 1020000,
      "cache_read_tokens": 120000, "cache_write_tokens": 3000,
      "p50_ms": 500, "p95_ms": 2000, "p99_ms": 5000, "cost_usd": 126.5,
      "cache_hits": 84, "cache_hit_rate": 0.023, "inflight": 4, "streams": 2
    }
  },
  "top_routes": [{"route": "chat", "requests": 3200, "errors": 21, "p95_ms": 2000}],
  "top_models": [{"model": "gpt-4o", "requests": 2100, "tokens": 640000}],
  "recent_requests": [],
  "provider_health": [],
  "requests_24h": 128340,
  "cost_usd_24h": 187.32
}
```

`delta` 帧的 `charts.series` 只含当前秒及前 5 秒共 6 个点（例如 `ts` 为 1699999995000…1700000000000），`charts.totals` 与 `cards` 仍是完整窗口值；客户端按 `ts` 覆盖即可平滑滚动。

## 3. 会话事件（`session` 帧）

每帧只描述一个请求的一个事件，`session` 对象字段固定：

| 字段 | 类型 | 说明 |
|---|---|---|
| `event` | string | `start` / `first_token` / `delta` / `end` |
| `request_id` | string | 网关请求 id（与 `x-request-id` 一致） |
| `model` | string | 客户端请求的模型（请求模型名） |
| `route` | string | 解析后的路由名 |
| `key` | string | API Key 名称（无名称时回退 Key ID），不含密钥 |
| `upstream_model` | string | 实际命中的上游模型名（attempt 后可见） |
| `credential` | string | 实际应答的凭据名称，仅管理员帧 |
| `user` | string | 请求所属用户 id，仅管理员帧 |
| `status` | int | `start`/`first_token`/`delta` 为当前状态（通常 200），`end` 为最终状态；`start` 固定 0 表示未完成 |
| `stream` | bool | 是否流式请求 |
| `ttft_ms` | int | 首 token 耗时；`start`/`delta` 为 0，`first_token`/`end` 有值 |
| `tokens` | int | `delta` 为已产生输出 tokens 的估算值（`ceil(字符数/4)`，累计），`end` 为实际 `output_tokens`；上游未返回 usage 时回退为同一流式估算，不会覆盖为 0 |
| `input_tokens` / `output_tokens` | int | 仅 `end` 且上游返回 usage 时出现，实际 usage |
| `elapsed_ms` | int | 从请求开始到该事件的毫秒数 |
| `delta` | string | 仅 `delta`，本次新增的可见生成文本（已按 256 runes 截断） |
| `truncated` | bool | `delta` 文本是否被截断 |
| `cost_usd` | float | 仅 `end`，请求费用 |
| `error` | object | 仅失败请求的 `end`，`{kind,message}` |

### 3.1 示例

请求开始：

```json
{"type":"session","ts":1700000000100,"seq":42,"scope":"admin",
 "session":{"event":"start","request_id":"lg-8f1c2a","model":"gpt-4o","route":"chat",
 "key":"prod-key","status":0,"stream":true,"ttft_ms":0,"tokens":0,"elapsed_ms":0,"delta":""}}
```

首 token：

```json
{"type":"session","ts":1700000000760,"seq":42,"scope":"admin",
 "session":{"event":"first_token","request_id":"lg-8f1c2a","model":"gpt-4o","route":"chat",
 "key":"prod-key","status":200,"stream":true,"ttft_ms":660,"tokens":0,"elapsed_ms":660,"delta":""}}
```

增量文本（最多每 100ms 一帧）：

```json
{"type":"session","ts":1700000000885,"seq":42,"scope":"admin",
 "session":{"event":"delta","request_id":"lg-8f1c2a","model":"gpt-4o","route":"chat",
 "key":"prod-key","status":200,"stream":true,"ttft_ms":0,"tokens":9,
 "elapsed_ms":785,"delta":"你好，我可以帮你"}}
```

请求结束：

```json
{"type":"session","ts":1700000002400,"seq":42,"scope":"admin",
 "session":{"event":"end","request_id":"lg-8f1c2a","model":"gpt-4o","route":"chat",
 "key":"prod-key","status":200,"stream":true,"ttft_ms":660,"tokens":182,
 "input_tokens":310,"output_tokens":182,"elapsed_ms":2300,"delta":"","cost_usd":0.0042}}
```

SSE 回退时事件名同为 `session`：

```
event: session
data: {"type":"session","ts":1700000000885,"seq":42,"scope":"user","session":{...}}
```

### 3.2 权限与脱敏

- 管理员连接收到所有会话事件；普通用户连接只收到 `user_id` 等于自己的事件。
- 无用户归属的 Key（例如本地管理员 Key）产生的事件只发给管理员。
- 配置 `live_text_for_users=false`（新增配置键，默认 `true`）时，普通用户会话帧的 `delta` 在服务端置空并清除 `truncated`，不只是前端隐藏；管理员不受影响。`tokens`/`ttft`/`status` 等进度字段仍下发。
- `credential` 与 `user` 字段只出现在管理员帧；普通用户帧中省略。
- 事件不包含请求提示词、上游凭据或密钥；`key` 只是 Key 名称/ID。
- `delta` 只包含客户端可见的生成文本：忽略 thinking/reasoning 与 tool 参数 JSON 增量。
- usage 缺失（上游未发 usage chunk）时，`end.tokens` 保留流式累计估算，为 0 的情况只可能发生在确实没有输出文本的请求；此时 `input_tokens`/`output_tokens` 不出现。

### 3.4 重连会话快照

`snapshot.sessions[]` 列出当前在途请求，字段 `{request_id, model, route, key, upstream_model, user, stream, started_at, elapsed_ms}`，按 `started_at` 升序。管理员看到全部，普通用户只看到自己的（`user` 字段在用户帧中仍为自身）。前端重连后可先渲染这些行，再接收后续 `session` 事件的 `delta`/`end` 补齐。

### 3.3 背压、丢帧与限流

- 会话事件与聚合帧共用同一连接队列（容量 64）；入队为非阻塞，队列满时丢弃会话帧并计入 `session_dropped`，慢连接不会因此被断开（聚合帧连续 5 次入队失败才会断开）。
- 每连接每秒最多投递 200 个会话事件（`maxSessionPerSec`），超出直接丢弃并计入 `session_dropped`；下一帧的 `session_dropped` 是该连接的累计值。
- 网关侧按请求合并 token 增量：最多每 100ms 一帧；单帧 `delta` 最多 256 runes，单请求累计最多 4096 runes，超出后仅发送计数类事件（`end` 仍带实际 usage）。
- 没有仪表盘连接时（`Hub.WantsSession()==false`），网关跳过文本抽取，不产生额外 CPU 开销。
- `seq` 只随 1 秒聚合帧递增；`session` 帧复用当前 `seq`，不参与前端的 gap 检测，也不要用它排序；请以 `request_id` + `event` 还原请求生命周期。

## 4. 前端接入要点

1. WS 消息按 `type` 分发；新增 `session` 分支，其余逻辑不变。SSE 需额外监听 `session` 事件名。
2. `charts.series` 按 `ts` 合并：收到 `delta` 时用同 `ts` 的点覆盖本地点，并保留最近 60 个点；`snapshot` 直接替换。
3. 收到 `charts.totals`/`cards` 直接替换对应状态；`top_keys`/`top_statuses` 与 `top_routes` 用法一致。
4. 会话事件按 `request_id` 聚合：`start` 建行，`first_token` 展示 TTFT，`delta` 追加文本，`end` 落最终状态并保留 10–30 秒。`session_dropped` 增加说明有丢帧，可提示或在下次快照时校准。
5. 旧版前端忽略新字段即可；`snapshot` 帧约 14 KB（测试数据），`delta` 约 1–2 KB。

## 5. 验证与复跑

```bash
gofmt -l internal/dashboard internal/gateway internal/server
go vet ./internal/dashboard ./internal/gateway ./internal/server
go test ./internal/dashboard ./internal/gateway ./internal/server -count=1
go test ./internal/dashboard -run XXX -bench BenchmarkTick100Connections -benchtime 50x
```

覆盖点：

| 行为 | 测试 |
|---|---|
| 图表序列/Top Key/Top 状态码/向后兼容快照 | `internal/dashboard#TestChartsSeriesAndTopDimensions`（含 4xx/5xx、tokens 拆分、ttft p95、上游模型） |
| 会话帧管理员/普通用户隔离、发布延迟、schema 字段 | `internal/dashboard#TestSessionFramesIsolationAndLatency` |
| delta 截断 | `internal/dashboard#TestSessionDeltaIsClipped` |
| 普通用户文本过滤（`live_text_for_users=false`） | `internal/dashboard#TestSessionUserTextFiltered` |
| 重连会话快照与用户隔离 | `internal/dashboard#TestActiveSessionsInSnapshot` |
| 每秒 200 帧限流 | `internal/dashboard#TestSessionRateLimit` |
| 队列背压丢帧、慢连接不被逐出、`session_dropped` 透出 | `internal/dashboard#TestSessionBackpressureKeepsSubscriber` |
| 真实网关请求产生 start/first_token/delta/end | `internal/gateway#TestDashboardSessionStreamLifecycle` |
| usage 缺失时 end 保留流式 tokens 估算 | `internal/gateway#TestDashboardSessionEndKeepsEstimatedTokens` |
| WS 帧延迟与 charts 上线 | `internal/server#TestDashboardWebSocketSessionFrameLatency` |
| SSE 下 admin/user 事件隔离 | `internal/server#TestDashboardSessionScopeOverSSE` |
| 100 连接 tick 成本 | `BenchmarkTick100Connections`：约 1.34 ms/op（含 60 秒图表序列） |
