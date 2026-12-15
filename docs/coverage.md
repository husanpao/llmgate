# 06 · M6 覆盖矩阵（openapi 108 操作逐条核对）

**范围**：`internal/api/openapi/openapi.json` 的全部 path/method 组合（85 path / 108 op）。每个操作给出实现位置、验证方式与状态；状态口径见文末。

**统计**：108 op = golden 回放已验证 **49** + Go 测试已验证 **59** + 未验证 **0**；其中 3 项带既定已知差异；审计另发现 1 项未移植特性（响应缓存），一并记录在 §已知差异。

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
| `POST /api/otlp/test` | api.OTLPTest | coverage_test.go#TestRemainingAdminEndpoints | TEST / KNOWN-GAP-4 |
| `POST /api/otlp/test-metric` | api.OTLPTestMetric | 同左 | TEST / KNOWN-GAP-4 |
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
| KNOWN-GAP-3 | 响应缓存（route `cache_ttl_s`） | **未实现**：同一请求不命中本地缓存（无 `x-litegate-cache: hit`、日志无 `cache_hit`/`saved_usd`），每次都打到上游 | 对外契约可观察差异：控制台 Playground 不再显示缓存命中，用量页 `cache_hits` 恒为 0（上游 prompt cache 统计不受影响）。审计新发现，列为 M7 首项 |
| KNOWN-GAP-4 | OTLP 运行链路导出 | `POST /api/otlp/test`、`/api/otlp/test-metric` 已实现（按配置向 `{otlp_endpoint}/v1/traces|metrics` 发测试数据，400/502 语义一致）；但**按请求自动导出 span/metric 的采集管线尚未移植**（`lg_otlp`/`lg_otlp_metrics`） | 控制台"测试链路"按钮可用；Langfuse 上看不到按请求的 trace。列为后续里程碑项，不计入本矩阵已验证范围 |

## 验证方式与复跑

```bash
# 全量单测（含本文档对应的 8 组新增集成测试）
go test ./... -count=1

# golden 97 例（对着本地实例）
LITEGATE_KEY=... LITEGATE_ADMIN_PASS=... \
  python3 scripts/golden-baseline/replay.py --base http://127.0.0.1:28080 \
  --golden golden --out reports
```

新增集成测试（`internal/server/coverage_test.go`）：
`TestPlaygroundEndpoints`、`TestPlaygroundRequiresAdmin`、`TestLiveRealtime`、`TestAlertCentreEndpoints`、
`TestRedactEndpoints`、`TestRemainingAdminEndpoints`、`TestLiveStreamSSE`、`TestMiddlewareCrudAndCredentialFromProvider`。
