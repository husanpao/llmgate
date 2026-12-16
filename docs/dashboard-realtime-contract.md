# 仪表盘实时数据契约（dashboard-realtime 待补字段）

**状态**：前端已完成图表优先仪表盘与实时会话面板骨架，按 `main@9e802f8` 的现有字段渲染。
**范围**：只涉及 `web/src/features/dashboard/**`；`internal/**` 未改动，API 路径、鉴权、错误信封保持原契约。
**对接点**：`web/src/features/dashboard/types.ts`、`use-dashboard-stream.ts`、`use-live-sessions.ts`。

判断依据：`internal/dashboard/dashboard.go`（WS/SSE 帧）与 `internal/live/live.go`、`internal/api/admin.go`（实时会话 SSE）。

---

## 1. 当前可用的 dashboard 帧

`GET /api/dashboard/ws`（WebSocket）与 `GET /api/dashboard/stream`（SSE 回退）发送同一套 JSON：

| 字段 | 窗口 | 说明 |
|---|---|---|
| `cards.qps` | 最近 1 秒 | 请求数 |
| `cards.tokens_per_s` | 最近 1 秒 | 输入 + 输出（未拆分） |
| `cards.error_rate` | 最近 1 秒 | 状态码 ≥ 400 的比例 |
| `cards.p50_ms` / `p95_ms` / `p99_ms` | 最近 5 分钟 | 延迟直方图估算分位 |
| `cards.cost_usd_per_min` | 最近 1 分钟 | 成本 |
| `cards.active_streams` | 当前 | 正在流式输出的请求数（不含非流式 in-flight） |
| `cards.requests_24h` / `cost_usd_24h` | 24 小时 | 仅 admin |
| `top_routes[]` | 最近 5 分钟 | `route / requests / errors / p95_ms`，最多 5 条 |
| `top_models[]` | 最近 5 分钟 | `model / requests / tokens`，最多 5 条 |
| `recent_requests[]` | delta：最近 1 秒；snapshot：最近 30 秒 | `id / ts / route / model / status / duration_ms / stream / cost_usd`，普通用户已按 user_id 过滤 |
| `provider_health[]` | 30 秒 | 仅 admin |
| `type` | — | `snapshot` / `delta` / `alert` / `heartbeat` |
| `seq` / `dropped` | — | 帧序号与丢弃计数；前端发现跳号或 `dropped>0` 会发 `{"type":"resync"}` 或重连 |

**前端已实现的图表**：请求量、Token/s、P50/P95/P99、错误率、成本、活跃流/并发、状态码分布（优先聚合，缺失时用最近请求近似）、Top 路由、Top 模型、24 小时请求/延迟、14 天 Token、24 小时缓存命中率。样本由浏览器按秒累积（最多 180 个，约 3 分钟）。

## 2. 当前可用的实时会话字段

`GET /api/live/stream`（SSE，admin only；`internal/api/api.go` 的授权表未放行普通用户）：

| 事件 | 字段 |
|---|---|
| `state` | `routes / active / selected / targets / last / window_ms` |
| `request_start` | `request_id / route / model / client / key_id / key_name / user_id / started_at / state` |
| `decision` | `request_id / route / ...` |
| `attempt_start` | `request_id / route / credential / credential_name / upstream_model` |
| `attempt_end` | `request_id / ok / ...` |
| `request_end` | `request_id / route / client / key_name` |

前端已实现：管理员 in-flight 列表（开始时长、请求、路由/模型、上游、等待/请求中、流式标记）、暂停/继续、清屏、重连、SSE 断线重连、连续失败后 5 秒轮询 `/api/live/state`、`dropped` 全量对账；普通用户不调用 admin 端点，只展示 dashboard `recent_requests` 中自己的请求。

## 3. 缺失字段（按优先级）

### P0：per-session token / 文本增量（实时会话面板的核心）

当前没有任何逐请求的 token 或文本增量事件；前端滚动区只能显示“等待增量事件”。

建议在 `/api/live/stream`（或新的用户级端点）上增加以下事件，并保留现有事件不变：

```json
{
  "type": "session_delta",
  "request_id": "24 位请求 id",
  "session_id": "会话标识（可空）",
  "user_id": "user_...",
  "key_id": "key_...",
  "seq": 17,
  "ts": 1760000000123,
  "text_delta": "本次新增的文本片段",
  "token_delta": { "input": 0, "output": 12, "reasoning": 0, "cache_read": 0, "total": 12 },
  "done": false,
  "redacted": true,
  "dropped": 0
}
```

要求：

1. **顺序**：同一 `request_id` 的 `seq` 从 1 递增；前端按 `seq` 去重/排序，跳号时提示或全量对账。
2. **背压**：单连接每秒可推送量要有上限；丢弃时在后续事件带 `dropped`（现有 live hub 已有该机制）。
3. **大小**：单条 `text_delta` 建议 ≤ 4KB，整帧 ≤ 32KB；前端最多保留 300 条、每条显示 280 字。
4. **脱敏**：服务端在推送前完成脱敏，并带 `redacted` 标记；前端已做邮箱/Key/Bearer/手机号/卡号/长 ID 的兜底替换。
5. **结束**：`request_end` 后再补一条 `done: true` 的增量或明确的 `session_end`，避免滚动区悬空。
6. **用户隔离**：普通用户订阅时服务端必须按 `user_id` 过滤；前端只会在 admin 下建立 `/api/live/stream`，但服务端不能依赖前端。

### P1：dashboard 聚合字段（让图表从“客户端累积/近似”变为服务端权威值）

| 字段 | 类型 | 窗口 | 用途 |
|---|---|---|---|
| `cards.tokens_in_per_s` / `tokens_out_per_s` | number | 1 秒 | Token 拆分 |
| `cards.cache_read_per_s` / `cache_hit_rate` | number / 0..1 | 1 秒 | 实时缓存命中 KPI 与趋势 |
| `cards.inflight` | number | 当前 | 全部 in-flight（区别于 `active_streams`） |
| `cards.status_codes` | `{"200":120,"429":2}` | 5 分钟 | 状态码分布（当前前端用最近请求近似） |
| `cards.p50_ms_1s` / `p95_ms_1s` | number | 1 秒 | 每秒延迟分位（当前 5 分钟滚动值直接画线） |
| `history[]` | 样本数组 | 60 秒 | 可选：服务端直接给曲线，浏览器不必累积 |

`history[]` 建议形状：

```json
{ "ts": 1760000000000, "requests": 12, "tokens_in": 3000, "tokens_out": 900,
  "p50_ms": 120, "p95_ms": 800, "errors": 1, "cost_usd": 0.004,
  "active_streams": 3, "inflight": 8, "cache_hit_rate": 0.62 }
```

### P2：普通用户的用户级实时视图

当前 `/api/live/state` 与 `/api/live/stream` 是全局 admin 视图，普通用户被授权中间件挡住。若要让普通用户看到自己的 in-flight / 增量，建议二选一：

- `GET /api/live/stream?scope=self`：服务端按登录用户过滤 `active` 与事件；或
- 新的 `GET /api/sessions/live`：只返回当前用户的进行中请求和增量。

响应字段沿用第 2、3 节，并务必带 `user_id` 供服务端过滤审计。

## 4. P0 后端并发崩溃（实时会话面板接 SSE 后暴露）

浏览器自测按真实流量复现：admin 打开仪表盘（建立 `/api/live/stream`）后并发请求，网关进程被 runtime fatal 终止：

```
fatal error: concurrent map iteration and map write
encoding/json.mapEncoder.encode ← json.Marshal ← api.writeSSE ← api.LiveStream
```

原因有两处，都在 `internal/live/live.go` 与 `internal/api/admin.go`：

1. `RequestStart` 把 `entry` 同时放进 `h.active` 并作为 `request_start` 事件的 `Data` 发布；后续 `Decision` / `AttemptStart` 通过 `h.update` 原地修改该 map，SSE 侧正在 `json.Marshal` 时就发生并发读写。
2. `LiveStream` 直接写 `payload := ev.Data` 的 `dropped` / `ts`，多个订阅者会并发修改同一张 map。

建议的最小修复（2 行，语义不变）：

```go
// internal/live/live.go: RequestStart
h.publish("request_start", clone(entry)) // 事件与 active 注册表不共享 map

// internal/api/admin.go: LiveStream
payload := make(map[string]any, len(ev.Data)+2)
for k, v := range ev.Data { payload[k] = v } // 每个订阅者一份
```

**本次交付状态**：为完成浏览器自测，本地临时应用了上述两行补丁并重建测试二进制；**已回滚，`internal/**` 在分支上保持未修改**。请 `dashboard-realtime` 分支一并落这个修复，否则管理员打开实时面板 + 有流量时网关会崩溃（现有 `/live` 页同样受影响）。

## 5. 前端接入状态

- `types.ts` 已为 `cache_hit_rate`、`tokens_in_per_s`、`tokens_out_per_s`、`inflight`、`status_codes` 预留可选字段；后端一旦发送，KPI、Token 拆分、并发、状态码图会自动切换为权威值，无需改页面。
- `use-live-sessions.ts` 已监听 `session_delta`、`request_delta`、`token_delta`、`text_delta` 四种事件名，并解析 `text_delta / delta / text` 与 `token_delta.total / tokens`；新事件到达即进入滚动区。
- 未收到增量事件时，面板显示“等待增量事件”，不会报错或空转。
- 前端不做任何新 API 调用；普通用户只使用 dashboard 帧里已经按用户过滤的 `recent_requests`。

## 6. 验收建议

1. 打开 `/console/` 登录 admin：KPI、7 张图表、状态码/ Top 图、实时会话面板均可见；无流量时显示占位而不是空白。
2. 制造请求后：曲线每秒增长；`active_streams` 与 in-flight 列表变化；停止请求后曲线保留 3 分钟并逐步滚出。
3. 断网/关闭后端：顶栏从 WebSocket 实时 → SSE 实时 → 60 秒轮询；实时会话面板从 SSE → 5 秒轮询，恢复后自动重连。
4. 普通用户登录：只看到自己的 `recent_requests`，不请求 `/api/live/*`，无法看到其他用户的路由/凭证。
5. 用 `session_delta` 样例回放：增量按序滚动、超长截断、敏感字段被替换、暂停后不再追加、清屏后清空。
