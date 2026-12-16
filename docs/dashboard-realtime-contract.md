# 仪表盘实时数据契约（dashboard-realtime）

**后端**：`dashboard-realtime` `83227ac`（`feat(dashboard): chart series and realtime session stream`）。
**前端**：`dashboard-redesign` 分支已按该 schema 接入；`internal/**` 未修改。
**对接点**：`web/src/features/dashboard/types.ts`、`dashboard-state.ts`、`use-dashboard-stream.ts`、`realtime-panel.tsx`。

---

## 1. 已接入的 dashboard 帧

`GET /api/dashboard/ws`（WebSocket）与 `GET /api/dashboard/stream`（SSE 回退）同帧：

| 字段 | 说明 | 前端用法 |
|---|---|---|
| `type` | `snapshot` / `delta` / `alert` / `heartbeat` / `session` | 纯 reducer 分发 |
| `seq` / `dropped` | 帧序号 / 排队丢弃数 | 跳号或 `dropped>0` 发送 `{"type":"resync"}` 或重连 |
| `cards` | 1 秒 qps/token/error、5 分钟分位、cost/min、active_streams | KPI 与旧后端图表回退 |
| `charts.window_s` | 趋势窗口（当前 300s，delta 携带最近 6 个点） | 图表说明 |
| `charts.series[]` | `ts/requests/tokens/errors/error_rate/cost_usd/p50_ms/p95_ms/cache_hits/cache_read_tokens/concurrency/streams` | **图表首选数据源**；snapshot 替换、delta 按 ts 合并，保留 61 点 |
| `charts.totals` | 5 分钟 `requests/tokens/input_tokens/output_tokens/errors/error_rate/p50/p95/p99/cost_usd/cache_hits/cache_hit_rate/inflight/streams` | KPI：P95/P99、错误率、Token 拆分、并发、响应缓存命中 |
| `top_routes[]` / `top_models[]` | 5 分钟 Top 5 | 横向柱图 |
| `top_keys[]` | `key/requests/tokens/errors/cost_usd` | 新增 Top Key 图 |
| `top_statuses[]` | `status/requests/errors` | 状态码分布（精确聚合） |
| `recent_requests[]` | 最近请求（用户维度过滤） | 旧后端/普通用户回退 |
| `provider_health[]` | 上游健康（admin） | 保留 |
| `session` | 见第 2 节 | 实时会话面板 |

前端在收到任意 `charts` 帧后标记 `hasChartSchema=true`；此后图表只用 `charts.series`，KPI 只用 `charts.totals`，不再依赖客户端累积。

## 2. 已接入的 session 帧

```json
{
  "type": "session",
  "ts": 1760000000123,
  "seq": 120,
  "scope": "admin",
  "session_dropped": 0,
  "session": {
    "event": "start | first_token | delta | end",
    "request_id": "req_...",
    "model": "gpt-x",
    "route": "prod",
    "key": "main-key",
    "status": 200,
    "stream": true,
    "ttft_ms": 180,
    "tokens": 24,
    "input_tokens": 100,
    "output_tokens": 24,
    "elapsed_ms": 420,
    "delta": "可见生成文本",
    "truncated": false,
    "cost_usd": 0.0012
  }
}
```

前端处理：

- `start` 建行；`first_token` 记录 TTFT；`delta` 追加 `session.text` 并写入滚动日志（单请求文本最多保留 8KB，日志最多 300 条）；`end` 标记完成并保留 30 秒。
- `tokens` 是累计估算值；滚动日志按相邻帧差值显示 `+N`。
- `truncated` 显示“已截断”标记；`session_dropped` 显示丢弃计数。
- `delta` 文本在前端再次脱敏（邮箱/Key/Bearer/手机号/卡号/长 ID），单条最多显示 280 字。
- `scope=user` 的帧只包含当前用户数据；普通用户不再访问管理员接口。
- 新 schema 下**不再建立** `/api/live/stream` 连接；只有检测不到 `charts` 的旧后端，管理员才回退旧 live SSE，并继续监听 `session_delta/request_delta/token_delta/text_delta` 旧事件。

## 3. 仍建议补充（非阻塞）

| 优先级 | 字段 | 原因 |
|---|---|---|
| P2 | `session` 快照 / `sessions[]` | 断线重连或刷新后，无法立即恢复正在进行的会话行，要等新的 `start` 事件 |
| P2 | `session.error` / `status_text` | 失败请求只有状态码，面板无法显示简短错误原因 |
| P2 | `credential` / `upstream_model` | 新 session 帧没有上游信息；旧 live 面板的“上游”列在新 schema 下为空 |
| P3 | `charts.series[].p99_ms`、`tokens_in/out` | 每秒曲线目前只有 P50/P95 与总 token；P99/拆分只在 totals |

## 4. 已知 P0（旧 live SSE，架构师处理）

`/api/live/stream` 在 `RequestStart` 与 `Update` 并发时仍会触发：

```
fatal error: concurrent map iteration and map write
encoding/json.mapEncoder.encode ← json.Marshal ← api.writeSSE ← api.LiveStream
```

原因与修复建议（2 行，`internal/live/live.go` + `internal/api/admin.go`）：

```go
h.publish("request_start", clone(entry)) // 事件与 active 注册表不共享 map

payload := make(map[string]any, len(ev.Data)+2)
for k, v := range ev.Data { payload[k] = v } // 每个订阅者一份
```

本分支已让新 schema 面板绕开该端点，因此**新仪表盘不受影响**；现有 `/live` 页仍会触发，请架构师在后续提交修复。本分支 `internal/**` 保持未修改。

## 5. 前端验证

- `dashboard-state.test.ts`：mock WS 帧序列覆盖 snapshot/delta 合并、`charts.series/totals`、序号跳变 resync、session start/first_token/delta/end、脱敏与 `session_dropped`。
- `derive.test.ts`：样本、状态码、缓存、脱敏、ID 截断。
- `npm test` 45 passed；`npm run lint` 0 warnings/0 errors；`npm run build` 通过。
- 浏览器（真实 `83227ac` 后端 + mock 上游）：
  - admin：非零 KPI、`charts.series` 曲线、状态码/Top Key、16 行进行中会话、滚动文本增量正常。
  - viewer：`scope=user` 帧只含 viewer 的 key，3 个仅 viewer 会话、18 条增量；admin 流量未混入。
