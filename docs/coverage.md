# 06 · M6 覆盖矩阵（openapi 108 操作逐条核对）

**范围**：`internal/api/openapi/openapi.json` 的全部 path/method 组合（85 path / 108 op）。每个操作给出实现位置、验证方式与状态；状态口径见文末。

**统计**：108 op = golden 回放已验证 **49** + Go 测试已验证 **59** + 未验证 **0**；其中 2 项带既定已知差异（BEAM 插件、Realtime 媒体面）。M6 审计发现的响应缓存与 OTLP 采集管线两项缺口已在 M7 补齐，见 §M7 补齐。

> 2026-12-16：控制台新增增量端点 `GET /api/dashboard/ws`（WebSocket）与 `GET /api/dashboard/stream`（SSE 回退），用于仪表盘 1 秒实时数据。`dashboard-realtime` 分支在 `snapshot`/`delta` 增加 `charts`/`top_keys`/`top_statuses`，并新增 `session` 实时会话事件（`top_models` 改用上游模型；新增 `live_text_for_users` 配置键，配置数 88）。schema 见 [dashboard-realtime.md](dashboard-realtime.md)。它们不属于 1.7.4 的 108 op 兼容面，不改变上表统计。

| 状态 | 含义 |
|---|---|
| GOLD | golden 回放（97 例）逐项比对通过，且多数另有单测 |
| TEST | 仅由 Go 单测/集成测试验证（`internal/server/coverage_test.go`、`server_test.go`、`m1_test.go`、`internal/gateway/*_test.go`） |
| GAP-n | 行为已验证，但存在已知差异（见 §已知差异） |

## 网关与实时

| 操作 | 实现 | 验证 | 状态 |
|---|---|---|---|
| `POST /v1/audio/speech` | gateway.Ops (speech) | golden v1.misc/speech | GOLD |
| `POST /v1/chat/completions` | gateway.ChatCompletions | golden v1.chat (19) | GOLD |
| `POST /v1/embeddings` | gateway.Ops (embeddings) | golden v1.misc/embeddings | GOLD |
| `POST /v1/images/generations` | gateway.Ops (images, MiniMax) | golden + gateway/m5_test.go | GOLD |
| `POST /v1/live` | gateway.LiveCreate | coverage_test.go#TestLiveRealtime | TEST / KNOWN-GAP-2 |
| `GET /v1/live/{callId}` | gateway.LiveSideband（WS 反向代理） | 同左 | TEST / KNOWN-GAP-2 |
| `POST /v1/messages` | gateway.Messages | golden v1.messages (17) | GOLD |
| `POST /v1/messages/count_tokens` | gateway.Ops (count_tokens) | golden v1.misc/count_tokens | GOLD |
| `GET /v1/models` | gateway.Models | golden v1.models | GOLD |
| `POST /v1/responses` | gateway.Responses | golden v1.responses (13) | GOLD |
| `POST /v1/systemone` | gateway.Ops (systemone) | golden v1.misc/systemone | GOLD |

## Playground

| 操作 | 实现 | 验证 | 状态 |
|---|---|---|---|
| `POST /api/playground/chat` | server playground wrapper + gateway.ChatCompletions | coverage_test.go#TestPlaygroundEndpoints | TEST |
| `POST /api/playground/images` | server playground wrapper + gateway.Ops | 同左 | TEST |
| `POST /api/playground/messages` | server playground wrapper + gateway.Messages | 同左 | TEST |
| `POST /api/playground/responses` | server playground wrapper + gateway.Responses | 同左 | TEST |
| `POST /api/playground/speech` | server playground wrapper + gateway.Ops | 同左 | TEST |
| `POST /api/playground/systemone` | server playground wrapper + gateway.Ops | 同左 | TEST |

## 告警中心

| 操作 | 实现 | 验证 | 状态 |
|---|---|---|---|
| `GET /api/alerts/channels` | alerts.Service + api.AlertChannels | internal/server/coverage_test.go#TestAlertCentreEndpoints | GOLD |
| `POST /api/alerts/channels` | alerts.Service + api.AlertChannels | internal/server/coverage_test.go#TestAlertCentreEndpoints | TEST |
| `PUT /api/alerts/channels/{id}` | api.AlertChannelUpdate/Delete | 同左 | TEST |
| `DELETE /api/alerts/channels/{id}` | api.AlertChannelUpdate/Delete | 同左 | TEST |
| `POST /api/alerts/channels/{id}/test` | alerts.Service.TestChannel | 同左 | TEST |
| `GET /api/alerts/history` | alerts.Service.History | 同左 | GOLD |
| `GET /api/alerts/rules` | api.AlertRules/AlertRuleCreate | 同左 | GOLD |
| `POST /api/alerts/rules` | api.AlertRules/AlertRuleCreate | 同左 | TEST |
| `PUT /api/alerts/rules/{id}` | api.AlertRuleUpdate/Delete | 同左 | TEST |
| `DELETE /api/alerts/rules/{id}` | api.AlertRuleUpdate/Delete | 同左 | TEST |

## 脱敏中心

| 操作 | 实现 | 验证 | 状态 |
|---|---|---|---|
| `GET /api/redact/config` | redact.Service + api.RedactConfig/Save | coverage_test.go#TestRedactEndpoints + golden | GOLD |
| `PUT /api/redact/config` | redact.Service + api.RedactConfig/Save | coverage_test.go#TestRedactEndpoints + golden | TEST |
| `POST /api/redact/preview` | api.RedactPreview | coverage_test.go#TestRedactEndpoints | TEST |
| `GET /api/redact/requests` | api.RedactRequests | 同左 | TEST |
| `GET /api/redact/summary` | api.RedactSummary | 同左 | TEST |
| `GET /api/redact/types` | api.RedactTypes | 同左 + golden | GOLD |
| `GET /api/redact/values` | api.RedactValues | 同左 | TEST |

## 鉴权 / 用户 / Key

| 操作 | 实现 | 验证 | 状态 |
|---|---|---|---|
| `POST /api/auth/login` | api.Login | server_test.go#TestConsoleLoginAndSession | TEST |
| `POST /api/auth/logout` | api.Logout | 同左 | TEST |
| `GET /api/auth/me` | api.Me | 同左 | GOLD |
| `PUT /api/auth/password` | api.ChangePassword | server_test.go#TestChangePasswordInvalidatesSession | TEST |
| `GET /api/keys` | auth/api keys | server_test.go#TestKeysLifecycle | GOLD |
| `POST /api/keys` | auth/api keys | server_test.go#TestKeysLifecycle | TEST |
| `PUT /api/keys/{id}` | api.Update/DeleteKey | 同左 | TEST |
| `DELETE /api/keys/{id}` | api.Update/DeleteKey | 同左 | TEST |
| `GET /api/users` | auth.Service + api users | server_test.go#TestUsersAndPermissions | GOLD |
| `POST /api/users` | auth.Service + api users | server_test.go#TestUsersAndPermissions | TEST |
| `PUT /api/users/{id}` | api.Update/DeleteUser | 同左 | TEST |
| `DELETE /api/users/{id}` | api.Update/DeleteUser | 同左 | TEST |

## 路由 / 凭证 / 目录

| 操作 | 实现 | 验证 | 状态 |
|---|---|---|---|
| `POST /api/catalog/import` | catalog.Service.Import | coverage_test.go#TestMiddlewareCrudAndCredentialFromProvider | TEST |
| `GET /api/catalog/models` | catalog.Service.Models | golden admin.catalog_models | GOLD |
| `GET /api/catalog/models/{provider}/{model}` | api.CatalogModel/PutCatalogModel/DeleteCatalogModel | coverage_test.go#TestRemainingAdminEndpoints | TEST |
| `PUT /api/catalog/models/{provider}/{model}` | api.CatalogModel/PutCatalogModel/DeleteCatalogModel | coverage_test.go#TestRemainingAdminEndpoints | TEST |
| `DELETE /api/catalog/models/{provider}/{model}` | api.CatalogModel/PutCatalogModel/DeleteCatalogModel | coverage_test.go#TestRemainingAdminEndpoints | TEST |
| `GET /api/catalog/providers` | catalog.Service.Providers | golden admin.catalog_providers | GOLD |
| `GET /api/catalog/sync` | catalog.Service + api.CatalogSync | coverage_test.go#TestRemainingAdminEndpoints | TEST |
| `POST /api/catalog/sync` | catalog.Service + api.CatalogSync | coverage_test.go#TestRemainingAdminEndpoints | TEST |
| `GET /api/credentials` | credential.Service + api.List/Create | server_test.go#TestRoutesAndCredentialsCRUD | GOLD |
| `POST /api/credentials` | credential.Service + api.List/Create | server_test.go#TestRoutesAndCredentialsCRUD | GOLD |
| `POST /api/credentials/from-provider` | credential.Service.FromProvider | coverage_test.go#TestMiddlewareCrudAndCredentialFromProvider | TEST |
| `GET /api/credentials/{id}` | api.Get/Update/DeleteCredential | server_test.go#TestRoutesAndCredentialsCRUD | TEST |
| `PUT /api/credentials/{id}` | api.Get/Update/DeleteCredential | server_test.go#TestRoutesAndCredentialsCRUD | TEST |
| `DELETE /api/credentials/{id}` | api.Get/Update/DeleteCredential | server_test.go#TestRoutesAndCredentialsCRUD | GOLD |
| `GET /api/routes` | routeadmin + routing.Table | golden admin.routes + server_test.go | GOLD |
| `POST /api/routes` | routeadmin + routing.Table | golden admin.routes + server_test.go | GOLD |
| `GET /api/routes/{name}` | api.GetRoute/UpdateRoute/DeleteRoute | golden + server_test.go | GOLD |
| `PUT /api/routes/{name}` | api.GetRoute/UpdateRoute/DeleteRoute | golden + server_test.go | GOLD |
| `DELETE /api/routes/{name}` | api.GetRoute/UpdateRoute/DeleteRoute | golden + server_test.go | GOLD |
| `GET /api/routes/{name}/capabilities` | caps.Service + api.RouteCapabilities | golden admin.route_capabilities | GOLD |

## 限额 / 预算 / 套餐 / 余额

| 操作 | 实现 | 验证 | 状态 |
|---|---|---|---|
| `GET /api/balances` | balance.Service + api.Balances | golden admin.balances | GOLD |
| `POST /api/balances/refresh` | api.BalancesRefresh | coverage_test.go#TestRemainingAdminEndpoints | TEST |
| `GET /api/budgets` | limits.Service + api.Budgets/SetBudget | server_test.go#TestLimitsBudgetsCatalogAndLive | GOLD |
| `PUT /api/budgets` | limits.Service + api.Budgets/SetBudget | server_test.go#TestLimitsBudgetsCatalogAndLive | TEST |
| `GET /api/limits` | limits.Service + api.Limits/SetLimit | server_test.go#TestLimitsBudgetsCatalogAndLive | GOLD |
| `PUT /api/limits` | limits.Service + api.Limits/SetLimit | server_test.go#TestLimitsBudgetsCatalogAndLive | TEST |
| `GET /api/plans` | plans.Service + api.Plans | golden admin.plans | GOLD |
| `POST /api/plans/refresh` | api.PlansRefresh | coverage_test.go#TestRemainingAdminEndpoints | TEST |

## 日志 / 会话 / 用量

| 操作 | 实现 | 验证 | 状态 |
|---|---|---|---|
| `GET /api/logs` | logs.Writer.Logs + api.ListLogs | golden admin.logs* | GOLD |
| `GET /api/logs/{id}` | api.GetLog | coverage_test.go#TestRemainingAdminEndpoints | TEST |
| `GET /api/overview` | api.Overview | golden admin.overview | GOLD |
| `GET /api/sessions` | logs.Writer.Sessions + api.ListSessions | golden admin.sessions* | GOLD |
| `GET /api/sessions/{id}` | api.GetSession | coverage_test.go#TestRemainingAdminEndpoints | TEST |
| `GET /api/usage` | logs.Writer.Usage + api.Usage | golden admin.usage | GOLD |

## 运维 / 可观测 / 配置

| 操作 | 实现 | 验证 | 状态 |
|---|---|---|---|
| `GET /api/backups` | backup.Service + api.Backups/BackupRun | coverage_test.go#TestRemainingAdminEndpoints | GOLD |
| `POST /api/backups` | backup.Service + api.Backups/BackupRun | coverage_test.go#TestRemainingAdminEndpoints | TEST |
| `DELETE /api/backups/{name}` | api.BackupDelete | 同左 | TEST |
| `POST /api/config/export` | exchange.Export + api.ConfigExport | server m1_test.go#TestConfigExportImport + golden | GOLD |
| `POST /api/config/import` | exchange.Import + api.ConfigImport | 同左 + golden | GOLD |
| `GET /api/health` | health.Service + api.AdminHealth | golden admin.health | GOLD |
| `POST /api/health/probe` | api.HealthProbe | coverage_test.go#TestRemainingAdminEndpoints | TEST |
| `POST /api/health/reset` | api.HealthReset | 同左 | TEST |
| `GET /api/live/state` | live.Hub + api.LiveState | golden admin.live_state | GOLD |
| `GET /api/live/stream` | api.LiveStream | coverage_test.go#TestLiveStreamSSE | TEST |
| `GET /api/middleware` | middleware.Service + api.MiddlewareList/Create | coverage_test.go + golden admin.middleware | GOLD |
| `POST /api/middleware` | middleware.Service + api.MiddlewareList/Create | coverage_test.go + golden admin.middleware | TEST |
| `POST /api/middleware/plugins/rescan` | api.MiddlewareRescan（.beam 不加载） | coverage_test.go#TestRemainingAdminEndpoints | TEST / KNOWN-GAP-1 |
| `POST /api/middleware/test` | middleware.Service.Test | coverage_test.go#TestRemainingAdminEndpoints | TEST |
| `PUT /api/middleware/{id}` | api.MiddlewareUpdate/Delete | coverage_test.go#TestMiddlewareCrudAndCredentialFromProvider | TEST |
| `DELETE /api/middleware/{id}` | api.MiddlewareUpdate/Delete | coverage_test.go#TestMiddlewareCrudAndCredentialFromProvider | TEST |
| `GET /api/openapi.json` | embedded spec | golden admin.openapi | GOLD |
| `POST /api/otlp/test` | api.OTLPTest | coverage_test.go#TestRemainingAdminEndpoints + otlp_test.go | TEST |
| `POST /api/otlp/test-metric` | api.OTLPTestMetric | 同左 | TEST |
| `GET /api/settings` | config.Resolver + api.Settings | golden admin.settings | GOLD |
| `PUT /api/settings/{key}` | api.UpdateSetting | coverage_test.go#TestRemainingAdminEndpoints | TEST |
| `GET /api/store` | logs/api.StoreStatus | golden admin.store | GOLD |
| `POST /api/store/cleanup` | api.StoreCleanup | coverage_test.go#TestRemainingAdminEndpoints | TEST |
| `GET /api/unfit` | api.Unfit | golden admin.unfit | GOLD |
| `POST /api/unfit/forget` | api.UnfitForget | coverage_test.go#TestRemainingAdminEndpoints | TEST |
| `GET /api/version` | api.Version | golden admin.version | GOLD |

## 其它

| 操作 | 实现 | 验证 | 状态 |
|---|---|---|---|
| `GET /health` | api.Health | golden health | GOLD |
| `GET /metrics` | metrics.Registry + api.Metrics | golden metrics | GOLD |

## 已知差异（不阻塞 1:1 交付，均为书面接受）

| 编号 | 范围 | 现状 | 影响与处置 |
|---|---|---|---|
| KNOWN-GAP-1 | 中间件 `.beam` 插件 ABI / Erlang 远程节点 | Go 只加载内置实现（`model_map`/`param_override`/`system_prompt`/`word_guard`）；`plugins/rescan` 只重扫内置实现与配置，不加载 Erlang 模块 | 既有 `.beam` 插件需改写为内置实现或 HTTP 钩子；控制台对应条目标注 `missing_impl`。依据 `03-compat-matrix.md` GAP-01/GAP-02 |
| KNOWN-GAP-2 | `/v1/live` Realtime 媒体面 | 信令面 1:1：POST 透传 SDP、改写 `session.model`、改写 `Location` 为 `/v1/live/{id}`；sideband WebSocket 双向转发；鉴权/404/400 与参考一致。网关不解析/不终结 WebRTC 媒体，媒体由客户端与上游直连 | 与参考实现相同（Erlang 也只是 `gun` 反向代理，不做媒体终结），因此媒体面不构成行为差异；本项标注是为避免把"媒体质量"计入网关验证 |
| KNOWN-GAP-3 | `/v1/live` 坏 SDP（A–D `a7`） | 参考实现对无法解析的 Realtime 请求体（坏 SDP/无效 session）返回 **500 空体**（解析崩溃行为）；Go 返回 **400** `invalid_request_error`（如 `Invalid session JSON` / `Missing field: model`） | **有意差异**：原实现是崩溃而非契约，按"不合理处优化"保留 400，不回退 500；客户端可据此修正请求 |

## M7 补齐（M6 已知差异闭环）

M6 审计列的 KNOWN-GAP-3（响应缓存）与 KNOWN-GAP-4（OTLP 采集管线）已在 M7 实现并从已知差异移除。

| 特性 | 实现 | 行为（与 `lg_router.erl` / `lg_otlp.erl` 对齐） | Go 自测 | Erlang 对照 |
|---|---|---|---|---|
| 响应缓存 `cache_ttl_s` | `internal/store/cache` + `internal/gateway/cache.go` + `store/sqlite/migrations/003_response_cache.sql` | 仅 chat/embeddings、非流式、路由 `cache_ttl_s>0`、请求头不含 `cache-control: no-cache/no-store` 时查缓存；键=`sha256({route,kind,client,canon})`，canon 去掉 `stream/stream_options/user/metadata/store`；命中不访问上游，`x-litegate-cache: hit`、usage 清零、`cost=0`、`saved_usd`=原费用、恢复 credential/upstream_model；仅正常 `finish_reason`（含 null）回源成功才写缓存；TTL 过期按未命中；流式与 count_tokens 不缓存；指标 `litegate_cache_requests_total{route,result}` | `gateway/cache_test.go#TestResponseCacheHit`、`#TestResponseCacheNoCacheHeader`、`#TestResponseCacheStreamBypasses`、`#TestResponseCacheTTLExpiry`、`#TestResponseCacheErrorNotStored`、`#TestResponseCacheDifferentBodyMiss`、`#TestResponseCacheEmbeddings`、`#TestCacheTTLSecondsAndNoCache`、`#TestCacheKeyCanonicalization` | `apps/lg_web/test/lg_web_llm_tests.erl#response_cache`（Erlang 源码测试；golden 97 例未覆盖） |
| OTLP 按请求 trace | `internal/obs/otlp`（`otlp.go`/`spans.go`）+ `gateway.exportOTLP` | `otlp_enabled && otlp_endpoint!=""` 时每个请求导出：父 span `litegate.request` + 每次尝试 `litegate.attempt`（失败/回退也导出）；`gen_ai.*` + `langfuse.*`（session/user/tags/cost_details，费用只挂成功尝试）；支持 W3C `traceparent`；攒批 ≤100 或 1s，失败重试一次后丢弃；`otlp_bodies` 控制请求/回复内容（截断 256KB）；队列字节上限 `otlp_queue_max_bytes`（超 50% 剥 body、超限丢新 span 并计 `litegate_otlp_dropped_total`）；`otlp_headers` 为 `k=v` 逗号分隔、值百分号解码 | `internal/obs/otlp/otlp_test.go#TestExporterSpans`、`#TestExporterBodiesDisabled`、`#TestExporterDisabled`、`#TestExporterRetriesOnce`、`#TestExporterStripsBodies`、`#TestParseHeaders`、`#TestParseTraceparent`；`gateway/otlp_test.go#TestOTLPPerRequestExport`、`#TestOTLPFailureDoesNotAffectRequest` | `apps/lg_router/test/lg_otlp_tests.erl`（源码测试；golden 未覆盖） |
| OTLP 指标推送 | `internal/obs/otlp/metrics.go` + `metrics.Registry.Snapshot` | `otlp_metrics_enabled` 且 `otlp_endpoint!=""` 时按 `otlp_metrics_interval_ms` 推 `/v1/metrics`：counter→sum(temporality 2, monotonic)、histogram→累计 bucketCounts、gauge；数值按 `Def.Scale` 转换为导出单位；推送失败只记日志（下个周期重发累计值） | `#TestMetricPoints`、`#TestMetricDataPointShapes` | `apps/lg_router/test/lg_otlp_metrics_tests.erl`（源码测试；golden 未覆盖） |

> 失败隔离：OTLP 构建/导出失败只记日志与 `litegate_otlp_dropped_total`，不改客户端响应、不阻塞请求；`gateway/otlp_test.go#TestOTLPFailureDoesNotAffectRequest` 用 500 收集器验证。

## M8 线上字段缺口补齐（4 类）

线上 Go `49bffaf` 对比发现的字段缺口已在 `dashboard-ws` 分支补齐；`origin/intent-rules`（`2fa5c5f`）已合入，`when.intent` 规则由 `internal/classifier` 接线后生效。

| 端点 | 字段 | 实现 | 验证 |
|---|---|---|---|
| `GET /api/credentials` | `options.max_concurrency` | `credential.Service.ToMap` 原样输出；`route.CredentialSpec` 的 `NonNegInt` 校验 | `internal/server/compat_fields_test.go#TestCredentialHealthAndLiveCompatibilityFields` |
| `GET /api/health` | `targets[].concurrency.inflight/max/queued`、`error_kinds.network` | `health.Service.Snapshot`（`max_concurrency>0` 时输出对象；`error_kinds` 只含计数 >0 的 kind） | `internal/health/health_test.go#TestSnapshotCountsAndCooldown`、`#TestSnapshotErrorKindsAndNullConcurrency`；`compat_fields_test.go` |
| `GET /api/live/state` | `targets[].tier`、`answering`、`concurrency`（对象而非标量） | `routing.Table.Candidates`（tier/answering/concurrency）+ `live.Hub.Answering` + `server` 注入 limiter 计数 | `internal/routing/affinity_test.go#TestCandidatesCarryTierAnsweringAndConcurrency`、`internal/live/live_test.go#TestStateTargetsKeepConcurrencyObject`、`compat_fields_test.go` |
| `GET /api/logs` | `affinity`、`affinity_prev.credential/upstream_model/cache_read` | `internal/routing/affinity.go`（`lg_affinity:choose/5`）+ `gateway.proxy`/`rememberAffinity` | `routing/affinity_test.go`、`gateway/compat_logs_test.go#TestLogAffinityAndContext` |
| `GET /api/logs` | `context.system/tools/history/input/images/total/messages`、`context.tool_list[].name/tokens` | `internal/gateway/context.go`（`lg_context:breakdown/2`） | `gateway/compat_logs_test.go#TestLogAffinityAndContext` |
| `GET /api/logs` | `error.code`、`error.upstream_status`、`error.request_id`、`error.explain[].key/args.host` | `gateway/errors.go`（`toAPIError` 保留上游字段）、`gateway/http.go`（`networkCause`）、`gateway.logDoc` | `gateway/compat_logs_test.go#TestLogErrorCodeAndExplainHost` |

仪表盘实时增量端点（不属于 108 op）：

| 操作 | 实现 | 验证 |
|---|---|---|
| `GET /api/dashboard/ws` | `internal/api/dashboard.go` + `internal/dashboard`（`charts.go`/`session.go`） | `internal/server/dashboard_test.go#TestDashboardWebSocketSnapshot`、`#TestDashboardWebSocketSessionFrameLatency` |
| `GET /api/dashboard/stream` | 同上（SSE 回退，含 `session` 事件） | `internal/server/dashboard_test.go#TestDashboardSSEScopes`、`#TestDashboardSessionScopeOverSSE` |

图表聚合与会话事件的单元/集成验证：`internal/dashboard#TestChartsSeriesAndTopDimensions`、`#TestSessionFramesIsolationAndLatency`、`#TestSessionDeltaIsClipped`、`#TestSessionRateLimit`、`#TestSessionBackpressureKeepsSubscriber`；真实请求生命周期 `internal/gateway#TestDashboardSessionStreamLifecycle`。

## 验证方式与复跑

M6 重点行为（Playground / live / OTLP）的验证来源分开标注如下，便于区分「Go 自测」和「Erlang golden」。

| 行为 | Go 自测 | Erlang golden | 说明 |
|---|---|---|---|
| Playground 6 条（chat/messages/responses/images/speech/systemone） | `internal/server/coverage_test.go#TestPlaygroundEndpoints`、`#TestPlaygroundRequiresAdmin` | —（golden 未覆盖） | 复用网关 handler，`x-litegate-playground` 上下文与管理员鉴权在 Go 侧断言 |
| `/v1/live` 信令（POST） | `coverage_test.go#TestLiveRealtime` | —（golden 未覆盖；Erlang `lg_web_llm_tests.erl#live_events` 为源码测试） | SDP 透传、`session.model` 改写、`Location` 改写、鉴权/400/404 |
| `/v1/live/{callId}` sideband WS | `coverage_test.go#TestLiveRealtime` | 同左 | 双向帧转发与关闭；媒体面见 KNOWN-GAP-2 |
| `/v1/live` SSE 事件流 | `coverage_test.go#TestLiveStreamSSE`、`live_stream_test.go#TestLiveStreamConcurrentSubscribers`、`internal/live#TestPublishedEventsDoNotShareActiveState` | —（golden 未覆盖） | 实时视图事件推送；多订阅者 + 真实流量下每个订阅者独立渲染 payload，`request_start` 事件不再与 active 注册表共享 map |
| OTLP 测试端点 | `coverage_test.go#TestRemainingAdminEndpoints` | —（golden 未覆盖） | 未配置 endpoint 返回 400；配置后用 mock 收集器验证 200 |
| OTLP 按请求 trace/metrics | `internal/obs/otlp/otlp_test.go`、`gateway/otlp_test.go` | —（golden 未覆盖；Erlang `lg_otlp_tests.erl`、`lg_otlp_metrics_tests.erl` 为源码测试） | 见 §M7 补齐 |
| 响应缓存 | `gateway/cache_test.go` | —（golden 未覆盖；Erlang `lg_web_llm_tests.erl#response_cache` 为源码测试） | 见 §M7 补齐 |

```bash
# 全量单测（含本文档对应的 8 组新增集成测试）
go test ./... -count=1

# golden 回放（完整 97 例基线目录由测试环境提供；仓库内提供录制/回放脚本）
python3 scripts/shadow_diff.py --base http://127.0.0.1:28080 \
  --golden <baseline-dir>
```

新增集成测试（`internal/server/coverage_test.go`）：
`TestPlaygroundEndpoints`、`TestPlaygroundRequiresAdmin`、`TestLiveRealtime`、`TestAlertCentreEndpoints`、
`TestRedactEndpoints`、`TestRemainingAdminEndpoints`、`TestLiveStreamSSE`、`TestMiddlewareCrudAndCredentialFromProvider`。
