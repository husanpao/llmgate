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

## 3. 设计稿落地与后端缺口

仪表盘按设计稿实现 6 格 KPI + 11 个图表单元（请求量/错误率、状态码、延迟、Token 构成、成本、缓存、并发背压、Top 模型、Top 路由、Top API Key、上游健康），保留原有 24h/14d/缓存历史图，支持 5m/1h/24h/7d、亮/暗主题与空/加载/错误状态。实时页拆为“会话 / 路由拓扑”两个 Tab；会话页消费 `type=session`，旧 `/api/live/stream` 不再被前端订阅，拓扑改为 2 秒轮询 `/api/live/state`。

当前字段不足，均不阻塞主实现，前端已用派生值或空状态兜底：

| 优先级 | 缺口 | 当前处理 |
|---|---|---|
| P0 | 普通用户 session 帧仍携带 `delta` 正文（服务端未按 `live_text_for_users` 过滤） | 前端对普通用户锁定正文；建议后端默认不下发，开启后再逐请求脱敏 |
| P1 | `session` 无 `upstream_model` / `credential` / `user` / `error` | 上游列显示 `—`；管理员用户列留空 |
| P1 | 无 session 快照 / 重连补发 | 重连后只能等新 `start`，已在进行中的行会丢失 |
| P1 | `charts.series` 无 4xx/5xx 拆分、`tokens_in/out`、`ttft_p95_ms` | 请求图把 errors 归入 5xx；Token 构成按 totals 比例估算；TTFT 曲线留空 |
| P1 | `charts.totals` 无 `queued` / `max_concurrency` | KPI 与并发图显示 `—`，排队线为 0 |
| P2 | 无服务端队列深度、客户端缓冲计数 | 事件面板显示“未上报”；客户端按 50ms 合并并显示本地缓冲 |
| P2 | `top_models` 无 `upstream_model`/`cost_usd`/`p95_ms` | Top 模型按 model 展示，tooltip 仅请求数 |
| P2 | `session` 无 `event/s` 历史 | 前端从事件计数按 1s 差分派生 |
| P3 | 24h/7d 依赖 `/api/usage` 小时行，1h 依赖客户端环形缓冲 | 刷新后 1h 窗口从 60 个快照点重新累积 |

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

本分支前端已完全不再订阅该端点（会话页用 dashboard WS/SSE，拓扑用 `/api/live/state` 轮询），因此**新仪表盘与实时页不受影响**；现有其他调用方仍会触发，请架构师在后续提交修复。本分支 `internal/**` 保持未修改。

## 5. 前端验证

- `dashboard-state.test.ts`：mock WS 帧序列覆盖 snapshot/delta 合并、`charts.series/totals`、序号跳变 resync、session start/first_token/delta/end、脱敏与 `session_dropped`。
- `derive.test.ts`：样本、状态码、缓存、脱敏、ID 截断。
- 设计稿新增：`traffic-series.test.ts`（范围映射/降采样）、`use-live-metrics.test.ts`（分位/在途/token 速率）、`token-buffer.test.ts`（64KB 上限/清屏游标/二次脱敏）。
- `npm test` 55 passed；`npm run lint` 0 warnings/0 errors；`npm run build` 通过。
- 浏览器（真实 `f8b1f8a` 后端 + mock 上游）：
  - admin 仪表盘：6 KPI、10 个主图 + 上游健康、4 个范围切换、亮/暗主题均正常。
  - admin 实时页：in-flight 行、token 文本流、3 张 mini 图、事件/背压、最近完成均正常。
  - viewer 实时页：仅 viewer-key、无路由拓扑 Tab、正文锁定提示正常。
