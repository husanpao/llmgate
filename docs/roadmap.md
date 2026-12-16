# LiteGate Go 功能规划与仪表盘实时数据方案

- **基线**：`main` `9e802f8`（`dashboard-realtime` 分支基线）
- **依据**：仓库实际代码、[docs/coverage.md](coverage.md)、参考实现 README/配置键与现有控制台代码
- **约束**：原始规划阶段只出文档；`dashboard-ws` 分支已按 P0+P1 实施（状态见下），`dashboard-realtime` 分支补齐图表数据与实时会话流，仍保持“不删端点、配置键只增不减（新增 `live_text_for_users`，共 88 键）、精简只做 profile/开关”。
- **数据说明**：线上对比测试仍在进行，所有“使用率/使用频率”结论均为占位，标注 **待线上数据校准**，不据此做删除决策。

## 实施状态（`dashboard-ws` / `dashboard-realtime`）

| 项 | 状态 |
|---|---|
| P0-1 仪表盘实时通道 | 已实现：`GET /api/dashboard/ws` + `GET /api/dashboard/stream` |
| P0-2 内存聚合 | 已实现：`internal/dashboard`，1 秒 tick，0 次/帧 SQLite 查询；24h 汇总 30 秒刷新 |
| P0-3 10 类卡片 | 已实现：QPS、P50/P95/P99、tokens/s、错误率、active streams、cost/min、top routes、top models、recent requests、provider health |
| P0-4 admin/user 隔离 | 已实现：仪表盘路径对普通用户开放，按 `user_id` 过滤；告警帧仅管理员 |
| P0-5 背压/连接预算 | 已实现：全局 100、单用户 10、队列 64、丢帧计数、慢客户端断开 |
| P0-6 精简 profile | 已实现：前端 localStorage profile，仅隐藏导航，不改既有配置键、不删端点 |
| P1-1 ~ P1-5 | 已实现：p99、top models、provider health、alert 帧、WS/SSE 并存 |
| P1-6 intent rules | 已实现并合并：`origin/intent-rules`（`2fa5c5f`）合入本分支，`internal/classifier` + `internal/gateway/classify.go` 接线，`when.intent` 规则可命中 |
| 线上字段缺口（4 类） | 已补齐：`/api/logs` 的 `affinity`/`affinity_prev`/`context`/`error.code`/`error.explain`，`/api/live/state` 的 `tier`/`answering`/`concurrency` 对象；`/api/credentials` 的 `options.max_concurrency` 与 `/api/health` 的 `concurrency`/`error_kinds.network` 由测试锁定 |
| 图表数据（`dashboard-realtime`） | 已实现：`snapshot`/`delta` 新增 `charts`（60 秒逐秒请求/tokens/错误率/成本/p50/p95/缓存命中/并发/流式并发 + 5 分钟 totals）、`top_keys`、`top_statuses`；内存聚合，1 秒 tick 0 次读库 |
| 实时会话流（`dashboard-realtime`） | 已实现：`session` 帧 `start`/`first_token`/`delta`/`end`，字段 `request_id/model/route/key/status/ttft/tokens/elapsed/delta`；管理员全量、普通用户仅自己；无提示词/凭据；100ms 合并、256 runes/帧、4096 runes/请求上限；200 帧/秒/连接限流；队列满丢帧计入 `session_dropped`；SSE 同步回退（事件名 `session`） |

已测数字（`dashboard-realtime`）：`BenchmarkTick100Connections` 约 **1.34 ms/op**（含 61 点图表序列，100 连接）；管理员 snapshot 约 **13.7 KB**（测试数据）；会话发布在 100 连接下非阻塞（`TestSessionFramesIsolationAndLatency` 断言 <50ms）。WS 端到端帧延迟见 `TestDashboardWebSocketSessionFrameLatency`（<250ms 断言）。连接上限仍为全局 100 / 单用户 10 / 队列 64；10k req/min 压测、真实浏览器 E2E 与跨代理 WebSocket 验证仍待测试任务执行。schema 与前端接入说明见 [dashboard-realtime.md](dashboard-realtime.md)。

---

## A. 现状盘点

### A.1 覆盖与质量基线

| 项 | 现状 | 出处 |
|---|---|---|
| OpenAPI 规模 | 85 path / 108 operation | [docs/coverage.md](coverage.md) |
| 验证分布 | 49 项 golden + 59 项 Go 测试，0 未验证 | [docs/coverage.md](coverage.md) |
| golden 回放 | 97/97 PASS（热库环境） | 测试任务回放结果 |
| A–D 行为套件 | 56/56（`a7` 为有意差异） | 测试任务回放结果 |
| 已知差异 | BEAM 插件 ABI、Realtime 媒体面、`a7` 坏 SDP 400 vs 500 | [docs/coverage.md](coverage.md#已知差异) |

### A.2 已实现模块（按目录）

| 模块 | 路径 | 职责 |
|---|---|---|
| 进程入口 | `cmd/litegate` | 参数、配置、存储、服务装配、信号退出、janitor |
| 网关 | `internal/gateway` | `/v1` 鉴权、路由、上游调用、SSE、Realtime、缓存、请求日志 |
| 协议转换 | `internal/protocol` | OpenAI / Anthropic / Responses 请求、响应、流互转 |
| HTTP 服务 | `internal/server` | chi 路由、控制台静态资源、Playground、启动/关闭 |
| 控制台 API | `internal/api` | 用户、Key、路由、凭证、设置、日志、用量、目录、套餐、余额、健康、告警、脱敏、中间件、备份、配置导入导出、OTLP 测试 |
| 路由与凭证 | `internal/routing`、`route`、`routeadmin`、`credential` | 路由匹配、规则决策、候选排序、冷却、凭证加密 |
| 限额与计费 | `internal/limits`、`plans`、`balance`、`admit`、`flowgateway` | 速率/并发/预算/套餐/余额、出站限流适配 |
| 会话与鉴权 | `internal/auth`、`session` | 控制台用户、会话、登录防爆破、会话粘性 |
| 可观测 | `internal/obs/metrics`、`obs/otlp`、`health` | Prometheus 指标、OTLP trace/metrics、上游健康与探测 |
| 数据与日志 | `internal/store` | SQLite、请求日志、会话摘要、用量聚合、响应缓存 |
| 配置 | `internal/config` | 88 键、4 层优先级、导入导出（`config/exchange`） |
| 安全与治理 | `internal/redact`、`middleware`、`alerts`、`backup` | 脱敏、内置中间件、告警、备份 |
| 控制台前端 | `web` | React 19 + Vite 8 + TypeScript 7，构建产物嵌入 `internal/webui` |

### A.3 原版功能与 Go 侧对应

参考实现的主要能力：多凭证路由与失败回退、额度/速率/预算控制、规则与意图路由、会话粘性、出站自适应限流、敏感信息脱敏、上游错误解释、用量计费、管理控制台。

| 原版能力 | Go 侧对应 | 状态 |
|---|---|---|
| OpenAI / Anthropic / Responses 兼容 | `internal/gateway` + `internal/protocol` | 已实现，golden 覆盖 |
| 多凭证、优先级、回退、冷却 | `internal/routing`、`routeadmin`、`health` | 已实现 |
| 规则路由、意图分类 | `internal/routing`、`internal/route`、`internal/classifier` | 规则路由与 `when.intent` 已实现（合并 `2fa5c5f`）；分类器按路由选项 `classifier`/`intent_engine` 调用 |
| 会话粘性与会话摘要 | `internal/session`、`store/logs` | 已实现 |
| 速率、并发、预算、套餐、余额 | `internal/limits`、`admit`、`flowgateway`、`plans`、`balance` | 已实现 |
| 出站自适应限流 | `internal/admit`、`flowgateway` | 已实现（`out_rate_enabled`） |
| 脱敏与中间件 | `internal/redact`、`middleware` | 已实现；`.beam` 插件 ABI 为已知差异 |
| 上游错误解释 | `internal/gateway/errors.go` | 已实现 |
| 请求日志、用量、缓存、计费 | `internal/store`、`internal/gateway` | 已实现 |
| OTLP / Prometheus | `internal/obs` | 已实现 |
| 控制台 | `web` + `internal/webui` | 已实现 |
| 备份与配置迁移 | `internal/backup`、`config/exchange` | 已实现 |

> 未在 108 op 中单列、也不在本规划中承诺的行为（例如参考实现的流式复读/推理失控保护细节），需要单独行为核对后再决定是否补测；本文件不臆测其完成度。

### A.4 控制台“实时数据”当前实际用法（已核实）

| 页面/区域 | 端点 | 刷新方式 | 数据来源/说明 |
|---|---|---|---|
| 仪表盘 | `GET /api/overview` | `refetchInterval: 60_000`（60 秒） | `usage_hour` 最近 24h 聚合 + 最近 15 天按小时行 + 计数 + 目录同步状态；每 60 秒执行两次 SQLite 用量查询 |
| 上游健康页 | `GET /api/health` | `refetchInterval: 10_000`（10 秒） | `health.Service` 内存快照 + 探测结果 |
| 模型目录页 | `GET /api/catalog/sync` | 同步运行中 1 秒，否则不轮询 | 目录同步状态 |
| 实时路由页 | `GET /api/live/stream`（SSE） | 建连先收 `state`，随后事件驱动 | 事件：`state`、`request_start`、`decision`、`attempt_start`、`attempt_end`、`request_end`；服务端 15 秒 keepalive |
| 实时路由页兜底 | `GET /api/live/state` | 断连且页面可见时每 5 秒 | SSE 断开期间的兜底轮询 |
| 实时路由页计时 | 无网络请求 | 前端 1 秒 tick | 仅刷新“已运行时长”等本地显示 |
| 其它页面 | 各自 `GET /api/*` | React Query：`staleTime=5s`、不因窗口聚焦自动刷新、4xx 不重试 | 写操作后按路径前缀失效缓存 |
| 页面隐藏 | 实时路由页 | `visibilitychange` 时关闭 SSE，恢复可见再重连 | 节省连接与流量 |

**结论**：

1. 仪表盘目前是 **60 秒 HTTP 轮询**，不是实时；没有 WebSocket。
2. 项目里已有 WebSocket 的场景只有 `/v1/live/{callId}` 的 sideband 反向代理，与控制台仪表盘无关。
3. 现有 SSE `/api/live/stream` 只服务“实时路由”页，且位于管理员路由组；仪表盘 `/api/overview` 对普通用户开放并按 `user_id` 过滤。
4. 后端已有可复用的内存数据源：`live.Hub`（活跃请求、10 秒桶、5 分钟窗口、1000 条订阅积压上限）、`metrics.Registry`（计数器/直方图/仪表）、`health.Service` 快照、日志写入队列状态。

---

## B. 功能分层

分类原则：**不删现有端点、不改 1:1 响应**；“精简”只做前端 profile 隐藏或使用已有配置开关。

### B.1 核心保留

| 功能 | 保留理由 | 兼容边界 | 使用率 |
|---|---|---|---|
| `/v1/chat/completions`、`/v1/messages`、`/v1/responses`、`/v1/models` | 网关主链路与 1:1 兼容的核心 | 不改请求/响应/错误信封 | 核心，无需校准 |
| 路由、凭证、失败回退、冷却 | 多上游可用性的基础 | 保持路由/凭证 API 与语义 | 核心 |
| API Key、鉴权、控制台会话 | 安全边界 | 保持 401/403 语义 | 核心 |
| 请求日志、用量聚合、健康检查、Prometheus | 运维与计费基础 | 保持字段与端点 | 核心 |
| 配置读写、配置导入导出 | 迁移与日常运维 | 88 键与 4 层优先级不变 | 核心 |
| 控制台基础页面（仪表盘、日志、Key、路由、凭证、设置） | 单管理员部署的最小闭环 | 不改路由与契约 | 核心 |

### B.2 保留，但按 profile/配置隐藏或降优先级

| 功能 | 现有开关/建议 | 对单管理员场景的建议 | 兼容边界 | 使用率 |
|---|---|---|---|---|
| 意图/外部分类器 | `laya_enabled`、`laya_*`、`decision_*`、`intent_engine` | 默认保留规则路由；不需要时关闭外部分类 | `when.intent` 已接线（`internal/classifier`），API 不变 | 待线上数据校准 |
| 目录自动同步 | `catalog_sync_interval_ms`（默认 0 关闭） | 保持默认关闭或按需手动同步 | 手动同步端点保留 | 待线上数据校准 |
| 套餐/余额轮询 | `plan_poll_interval_ms`、`balance_poll_interval_ms` | 无套餐/余额账户时把间隔调大或仅保留手动刷新 | 端点保留，不删 | 待线上数据校准 |
| 备份 | `backup_enabled`（默认 false）、`backup_interval_h` | 单机可先关闭，保留手动备份端点 | 端点保留 | 待线上数据校准 |
| 告警中心 | 无独立总开关 | profile 隐藏页面；规则/渠道端点保留 | 不影响网关主链路 | 待线上数据校准 |
| 中间件/脱敏 | `redact` 作用域配置、内置中间件 | 不需要时隐藏页面，不加载配置即可 | `.beam` 已知差异不变 | 待线上数据校准 |
| OTLP | `otlp_enabled`、`otlp_metrics_enabled`（默认 false） | 无 Langfuse/collector 时保持关闭 | `/api/otlp/test*` 保留 | 待线上数据校准 |
| Playground | 无独立开关，建议前端 profile 隐藏 | 单管理员可隐藏，减少误操作 | `/api/playground/*` 保留 | 待线上数据校准 |
| 实时路由页 | 无独立开关，建议前端 profile 隐藏 | 路由很少时价值有限，可隐藏 | `/api/live/*` 保留 | 待线上数据校准 |
| 多用户与会话管理 | `console_auth` | 单管理员可只建一个账号；页面可隐藏用户管理 | 用户 API 保留 | 待线上数据校准 |
| 预算 | 路由/Key 级配置 | 保留，按需配置 | API 保留 | 待线上数据校准 |

### B.3 建议不再投入

| 功能 | 理由 | 影响 | 兼容边界 |
|---|---|---|---|
| BEAM 插件 ABI / Erlang 远程节点 | Go 无法在不引入 BEAM 的前提下 1:1；继续投入收益低 | 既有 `.beam` 插件不可直接运行 | 已列为 KNOWN-GAP-1；内置中间件与 HTTP 钩子仍可用 |
| Realtime 媒体终结（WebRTC 媒体面） | 参考实现本身也只做信令反向代理，不终结媒体 | 无 | 已列为 KNOWN-GAP-2；信令与 sideband 保留 |
| 自建/本地小模型分类器（SLM） | `slm_enabled` 默认关闭，单管理员场景收益低 | 关闭后走规则/默认路由 | 配置键保留，端点不变 |

### B.4 可删除

**当前无确认可删除项。** 108 个 operation 均保留；即使某功能使用率低，也先通过 profile 隐藏，不删除端点，以免破坏 1:1 与控制台兼容。是否删除必须等线上使用率与兼容需求确认后再单独立项。

### B.5 使用率占位表（待线上数据校准）

| 功能 | 30 天调用/访问次数 | 独立管理员数 | 结论 |
|---|---|---|---|
| 套餐/余额 | 待补 | 待补 | 待定 |
| 目录同步 | 待补 | 待补 | 待定 |
| 备份 | 待补 | 待补 | 待定 |
| 告警 | 待补 | 待补 | 待定 |
| 中间件/脱敏 | 待补 | 待补 | 待定 |
| Playground | 待补 | 待补 | 待定 |
| 实时路由页 | 待补 | 待补 | 待定 |
| OTLP | 待补 | 待补 | 待定 |
| 多用户/会话 | 待补 | 待补 | 待定 |

---

## C. 急需补齐

面向“单管理员、少量路由/Key”的真实部署，按 P0/P1 排序。依据来自代码与覆盖矩阵，不凑数。

### P0

| 编号 | 缺口 | 证据 | 影响 |
|---|---|---|---|
| P0-1 | 仪表盘没有实时通道 | 当前仅 `/api/overview` 60 秒轮询（A.4） | 请求、错误、成本、延迟最多滞后 60 秒；无法做实时看板 |
| P0-2 | 缺少“按请求更新”的内存聚合层 | 现有 1 秒级数据只在 `live.Hub`（路由页）与 `metrics.Registry`（全局 Prometheus），没有按 route/model/user 的可查询快照 | 直接查 SQLite 会引入每帧查询，无法满足 1 秒节奏 |
| P0-3 | 仪表盘卡片数据不全 | 当前 `/api/overview` 只有 24h 聚合与小时行；无 QPS、tokens/s、p99、active streams、成本速率、top models、recent requests | 看板无法反映“现在” |
| P0-4 | 新实时端点缺 admin/user 隔离规范 | `/api/live/*` 为管理员路由；`/api/overview` 对用户按 `user_id` 过滤 | 实时通道必须明确角色与数据范围，避免越权 |
| P0-5 | 无背压/连接数预算 | 现有 SSE 订阅积压上限 1000，超过丢事件并计数；无连接总数上限 | 多标签页或异常客户端可能拖慢控制台 |
| P0-6 | 单管理员场景的控制台过重 | 当前导航包含套餐、余额、告警、中间件、脱敏、Playground 等完整页面 | 少量路由/Key 的用户需要更精简的默认视图（只隐藏，不删端点） |

### P1

| 编号 | 缺口 | 证据 | 影响 |
|---|---|---|---|
| P1-1 | 无 p99 与分路由延迟 | `usage_hour` 只有 `p50_ms`/`p95_ms`；指标直方图有桶但未按路由暴露给仪表盘 | 无法观察长尾延迟 |
| P1-2 | top models 无内存聚合 | `metrics` 的标签是 route/format/status，没有 model；`live.Hub` 只有 route/client/key | 无法实时看模型维度 |
| P1-3 | provider health 未进入仪表盘 | `/api/health` 10 秒轮询，数据已在 `health.Service` 内存快照 | 需要单独页面才能看到上游异常 |
| P1-4 | 告警不能实时推到看板 | 告警有渠道/规则/历史，但仪表盘无实时告警帧 | 异常发现依赖页面轮询或外部渠道 |
| P1-5 | 实时路由页与仪表盘两套实时机制 | `/api/live/stream` 是 SSE + 事件；新看板若再建一套，维护成本高 | 需要约定复用/并存边界 |
| P1-6 | 带 `intent` 条件的规则不生效 | 已闭环：合并 `origin/intent-rules`（`2fa5c5f`），`internal/classifier` 接线 | 已解决；见“实施状态” |

---

## D. 仪表盘 WebSocket 方案

### D.1 端点与鉴权

- **新增** `GET /api/dashboard/ws`（WebSocket）。
- **保留** 现有 `/api/live/stream`、`/api/live/state` 与 `/api/overview`，不改协议。
- 鉴权：
  - `console_auth=false`：等价本地管理员，单用户全量视图。
  - `console_auth=true`：使用控制台会话（`lg_session` Cookie 或 `Authorization: Bearer lgs-...`），与现有 `API.Authenticate` 一致。
  - 未登录：握手阶段返回 401；已登录但无权限：403。
  - 校验 `Origin` 与控制台同源（反向代理场景允许配置白名单）。
- 数据隔离：
  - `admin`：全量路由、全量请求、全量成本。
  - `user`：仅本人 `user_id` 的请求/成本/延迟；不能看到其他用户的 Key、route 明细或凭证。
  - 建议把 `dashboard` 加入非管理员允许路径（`authorized` 列表），并在 WS 内部再做一次角色校验；不能仅依赖前端。
- **兼容**：新增端点属于增量 API；不改变 108 op 的既有行为。

### D.2 帧 schema

统一 JSON 文本帧，字段使用 snake_case；`seq` 单调递增，客户端发现缺口主动请求快照。

```json
{
  "type": "snapshot",
  "ts": 1798761600000,
  "seq": 42,
  "scope": "admin",
  "window": {"rate": "1s", "top": "5m", "summary": "24h"},
  "cards": {
    "qps": 3.2,
    "p50_ms": 420,
    "p95_ms": 1800,
    "p99_ms": 4200,
    "tokens_per_s": 180.5,
    "error_rate": 0.012,
    "active_streams": 2,
    "cost_usd_per_min": 0.0042,
    "requests_24h": 12034,
    "cost_usd_24h": 12.34
  },
  "top_routes": [{"route": "glm", "qps": 2.1, "errors": 3, "p95_ms": 1600}],
  "top_models": [{"model": "glm-4.6", "requests": 120, "tokens": 45000}],
  "recent_requests": [{"id": "…", "ts": 1798761599000, "route": "glm", "model": "glm-4.6",
    "status": 200, "duration_ms": 820, "stream": true, "cost_usd": 0.0003}],
  "provider_health": [{"credential": "…", "name": "…", "state": "answering",
    "inflight": 1, "queued": 0, "cooldown_ms": 0}]
}
```

```json
{
  "type": "delta",
  "ts": 1798761601000,
  "seq": 43,
  "scope": "admin",
  "cards": {
    "qps": 2.8,
    "p50_ms": 400,
    "p95_ms": 1700,
    "p99_ms": 3900,
    "tokens_per_s": 160.2,
    "error_rate": 0.008,
    "active_streams": 1,
    "cost_usd_per_min": 0.0038
  },
  "top_routes_delta": [{"route": "glm", "requests": 3, "errors": 0}],
  "recent_requests": [{"id": "…", "ts": 1798761600000, "route": "glm", "status": 200, "duration_ms": 700}]
}
```

```json
{"type": "alert", "ts": 1798761602000, "seq": 44, "level": "warning",
 "code": "credential_cooling", "route": "glm", "credential": "…",
 "message": "upstream cooling, fallback active"}
```

```json
{"type": "heartbeat", "ts": 1798761615000, "seq": 45}
```

约定：

- `snapshot`：建连、重连、`seq` 缺口、每 30 秒各发一次。
- `delta`：每秒一次；`cards` 为 1 秒窗口值；`top_routes_delta` 为增量，客户端累加，服务端每 30 秒用 snapshot 校正。
- `alert`：仅 P1 接入告警后发送；不改变主链路。
- `heartbeat`：15 秒无数据帧时发送，兼作保活。
- 最大帧：snapshot < 32 KB，delta < 2 KB；`recent_requests` 最多 20 条，top 列表最多 5 条。

### D.3 聚合来源与节奏

**禁止每帧查库。** 1 秒 tick 只读内存；SQLite 仅在低频快照/校正时读取。

| 数据 | 来源 | 频率 | 说明 |
|---|---|---|---|
| QPS、错误率、tokens/s、成本速率 | `metrics.Registry` 每秒快照差分（counter） | 1s | 成本按 `Scale=1000000` 还原美元 |
| p50/p95/p99 | `litegate_request_duration_seconds` 直方图差分 | 1s | 用 1 秒桶增量累加到 5 分钟环形窗口，按桶边界估算分位；P1 可换指数直方图 |
| active streams | `litegate_active_streams` gauge | 1s | 直接取当前值 |
| top routes | 每秒请求增量 + `live.Hub` 的 10 秒桶 | 1s/5m | 管理员全量；用户按 `user_id` 过滤 |
| top models | 网关 `record` 处新增内存聚合（route, model, user_id, status, tokens, cost） | 1s/5m | 现有 metrics/live 都没有 model 维度，需要新增聚合器 |
| recent requests | 网关 `record` 写入有界环形缓冲（每 scope 50 条，只存元数据） | 1s | 不读 `request_log`，不带请求/回复正文 |
| 24h 汇总 | `usage_hour` 低频读取并缓存 | 30s | 仅 snapshot 使用，可由后台 goroutine 预取 |
| provider health | `health.Service.Snapshot()` + `live.Hub` targets | 30s/5s | 内存读取，不查库 |
| 告警 | `alerts` 现有事件/历史 | 事件驱动 | P1 接入 |

聚合器建议放在网关记录完成处（与现有 `record`、`live`、`metrics` 同一路径），以 `user_id`、`route`、`model`、`status` 为键维护 1 秒与 5 分钟两级计数器；每 1 秒由单个 goroutine 生成一个全局快照，再按连接 scope 过滤，避免每个连接重复聚合。

### D.4 背压、丢帧与连接上限

- 每个连接一个容量 64 的发送队列；写阻塞超过 5 秒或队列满时：
  - 丢弃最旧的 `delta`/`heartbeat`，保留 `snapshot`/`alert`；
  - 在下一帧带 `dropped` 计数；客户端收到后主动请求 snapshot 对账。
- 慢客户端连续 3 次丢弃或 15 秒无消费：关闭连接，日志与指标计数。
- 连接上限：
  - 全局 100 个仪表盘连接；
  - 单用户 10 个（多标签页）；
  - 超过上限返回 429 并提示“关闭多余控制台标签页”。
- 服务端指标：`litegate_dashboard_connections`（gauge）、`litegate_dashboard_frames_dropped_total`、`litegate_dashboard_slow_clients_total`。
- 现有 `/api/live/stream` 的 1000 条积压与 dropped 语义不变。

### D.5 SSE 回退

- **新增** `GET /api/dashboard/stream`（SSE），与 WS 使用同一快照生成器与帧 JSON，事件名 `snapshot`/`delta`/`alert`/`heartbeat`。
- 前端选择顺序：
  1. WebSocket 握手成功 → WS；
  2. 握手失败、代理不支持 Upgrade、或连续断开 3 次 → SSE；
  3. SSE 也失败 → 退回 `/api/overview` 60 秒轮询（现有行为）。
- 两条通道共用鉴权与 scope 过滤；SSE 响应头与现有 live 流一致（`no-cache`、`X-Accel-Buffering: no`）。
- 保留 `/api/live/stream` 不动；仪表盘 SSE 是新端点，避免破坏实时路由页。

### D.6 前端 React hook 与生命周期

```ts
// 伪代码：web/src/features/dashboard/use-dashboard-stream.ts
export function useDashboardStream() {
  // 状态：snapshot/deltas/alerts/connected/transport
  // 1) 先尝试 ws://<host>/api/dashboard/ws?lang=...
  // 2) 失败降级 EventSource('/api/dashboard/stream')
  // 3) 再失败回退 useGet('/overview', { refetchInterval: 60_000 })
}
```

要求：

- 重连：指数退避 1s → 2s → 5s → 10s → 30s，带 ±20% 抖动；成功后重置。
- `seq` 缺口或收到 `dropped > 0`：立即发送 `{"type":"resync"}`（WS）或重连（SSE），用 snapshot 替换本地累计值。
- `visibilitychange`：页面隐藏时关闭连接或暂停消费；恢复可见时重新建连并先取 snapshot。与现有实时路由页行为一致。
- React StrictMode：hook 必须在 cleanup 中关闭 WS/EventSource 与定时器，避免双连接。
- 数据合并：`cards` 以 delta 覆盖（服务端下发的是窗口值，不是累加值）；`top_routes_delta`/`recent_requests` 追加并裁剪。
- 页面级错误：连接失败展示“实时不可用，已降级为 60 秒刷新”，不阻塞仪表盘其余数据。

### D.7 卡片清单

| 卡片 | 字段 | 窗口 | 说明 |
|---|---|---|---|
| QPS | `qps` | 1s | 请求数/秒 |
| 延迟 | `p50_ms`、`p95_ms`、`p99_ms` | 1s + 5m | 直方图差分估算 |
| Tokens/s | `tokens_per_s` | 1s | input+output 增量 |
| 错误率 | `error_rate` | 1s | 状态码 ≥400 占比 |
| 活跃流 | `active_streams` | 当前 | gauge |
| 成本 | `cost_usd_per_min`、`cost_usd_24h` | 1m/24h | 24h 来自低频缓存 |
| Top 路由 | `top_routes` | 5m | 请求、错误、P95 |
| Top 模型 | `top_models` | 5m | 请求、tokens |
| 最近请求 | `recent_requests` | 最近 20 条 | 只含元数据，不含正文 |
| 上游健康 | `provider_health` | 30s/5s | 状态、inflight、queued、冷却 |

### D.8 性能预算

| 项 | 预算 | 验证方式 |
|---|---|---|
| 连接数 | 100 个并发仪表盘连接 | 压测脚本/集成测试 |
| tick 延迟 | 聚合+序列化 p99 < 50 ms（单核） | 基准测试 + pprof |
| 每帧数据库查询 | 0 次（snapshot 的 30s 低频读取除外） | 查询计数器断言 |
| 帧大小 | snapshot < 32 KB，delta < 2 KB | 序列化后断言 |
| 内存 | 100 连接增量 < 50 MB | 压测前后 heap 对比 |
| CPU | 100 连接、10k req/min 下 < 1 核的 10% | 压测采样 |
| 丢弃 | 正常网络下 0 丢帧；慢客户端按策略丢弃并计数 | 注入慢消费者 |

### D.9 测试与验收

- **单元**：聚合器差分、分位估算、scope 过滤、环形缓冲裁剪、seq/dropped 逻辑。
- **鉴权**：未登录 401；普通用户只看到自己的 route/cost/recent；管理员全量；`Origin` 校验；`console_auth=false` 本地管理员。
- **传输**：WS 握手/快照/增量/心跳；SSE 同帧；WS 失败自动降级 SSE；SSE 失败回退 60s 轮询。
- **背压**：慢消费者丢 delta 保 snapshot，`dropped` 计数正确；连接上限 429。
- **前端**：页面隐藏断开、恢复重连、断网重连、StrictMode 双挂载、seq 缺口 resync。
- **性能**：100 连接压测达到 D.8 预算；tick 内无 DB 查询。
- **回归**：golden 97/97、A–D 56/56、`go test ./...` 全绿；既有 `/api/overview`、`/api/live/*` 响应不变。

---

## E. 实施计划

| 阶段 | 任务 | 负责角色 | 依赖 | 验收标准 |
|---|---|---|---|---|
| E1 契约冻结 | 确认端点、帧 schema、scope、SSE 回退、连接预算 | 架构师 | 本文件 + 用户拍板 | 契约评审通过，安全边界明确 |
| E2 内存聚合 | 网关记录钩子维护 route/model/user/status 1s+5m 计数；环形 recent；直方图差分 | Go 后端 | E1 | 单测覆盖；tick 0 DB 查询 |
| E3 传输层 | `/api/dashboard/ws`、`/api/dashboard/stream`；会话鉴权、scope、连接上限、背压、心跳 | Go 后端 | E1/E2 | 鉴权/背压/降级测试通过 |
| E4 前端 | `useDashboardStream`、卡片改造、重连/隐藏暂停/resync、profile 隐藏 | 前端（负责人待定）+ 架构师评审 | E1/E3 | 断网/隐藏/降级场景验收 |
| E5 观测与限流 | 连接数/丢帧/慢客户端指标；日志与告警接入（P1） | Go 后端 | E3 | 指标可见，慢客户端可定位 |
| E6 压测与验收 | 100 连接、10k req/min、golden/A–D 回归 | 测试 | E2–E5 | D.8/D.9 全部达标 |
| E7 文档与灰度 | README、配置说明、profile 默认值、回滚开关 | 架构师 + Go 后端 | E6 | 可一键关闭实时通道，退回 60s 轮询 |

### 风险

| 风险 | 影响 | 缓解 |
|---|---|---|
| 每帧查库导致 SQLite 争用 | 控制台卡顿、影响网关 | 强制内存聚合；测试断言 tick 0 查询 |
| metrics 标签没有 user/model | 普通用户 scope 与 top models 无法实现 | 新增网关内存聚合器，不改 Prometheus 标签契约 |
| 直方图分位精度不足 | p99 偏差 | 先按桶估算并在 UI 标注；P1 评估指数直方图 |
| WebSocket 被反向代理阻断 | 看板不可用 | SSE 回退 + 60s 轮询兜底 |
| 慢客户端拖垮服务 | 内存/CPU 上升 | 有界队列、丢 delta、慢客户端断开 |
| 普通用户越权看到全量 | 安全风险 | 服务端二次校验 scope，不依赖前端 |
| 新端点破坏 1:1 | 兼容回归 | 只增不改；golden/A–D 全量回归 |
| 前端负责人未定 | E4 延期 | 用户拍板；可先交付 WS+SSE 契约与 Go 侧 |

---

## F. 需用户拍板

1. **端点命名**：采用 `/api/dashboard/ws` + `/api/dashboard/stream`，还是复用 `/api/live/*` 扩展？建议前者，保持实时路由页不变。
2. **普通用户实时范围**：仪表盘对普通用户是否开放实时？若开放，是否接受“按 user_id 过滤、分位数为本人近似值”？
3. **profile 形态**：前端 localStorage profile（不改既有配置键、不改 API），还是新增服务端 `profile` 配置键？建议先做前端 profile，避免扩大配置契约。
4. **传输默认**：WS 优先、SSE 回退是否可接受；是否需要保留 60s 轮询作为最终兜底。
5. **连接预算**：100 全局 / 10 单用户是否符合实际部署。
6. **top 列表规模**：top 路由/模型各 5 条、recent 20 条是否够用。
7. **p99 精度**：接受桶估算（快、零依赖），还是投入指数直方图。
8. **告警帧**：P1 是否纳入首版；若纳入，是否只推管理员。
9. **recent requests 字段**：仅元数据（id/route/model/status/duration/cost），不带请求/回复正文，是否满足排障。
10. **使用率门禁**：是否等线上对比数据回来后再决定任何“隐藏/降级”默认值；本文件不据此删除功能。

---

## 附：兼容承诺

- 不删除、不改写现有 108 个 operation 的请求/响应。
- `/api/overview`、`/api/live/stream`、`/api/live/state` 保持现有行为；新实时通道为增量端点。
- 功能精简只做前端 profile 隐藏或使用现有配置开关；不改变默认值，除非用户拍板。
- 任何实时通道都必须可关闭，关闭后控制台回到当前 60 秒轮询，不影响网关主链路。
