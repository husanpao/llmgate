# 覆盖矩阵：85 path / 108 operation

数据源：`contracts/openapi.json`（Erlang 1.7.4 录制，85 path / 108 operation） + `golden/index.json`（97 例） + `golden/batches`（A-D 有序链路） + `collector/m2_admin_write.py`（29 步写链路）。

口径：“已测”= 至少一条用例打到该 operation；“仅错误路径”= 只有 4xx 断言、没有 2xx 成功断言。

## 汇总

| 口径 | 已测 | 待补 | known_gap | 合计 |
|---|---|---|---|---|
| operation | 67（golden 44 + batch 19 + 管理写 4） | 40 | 1 | 108 |
| path | 58 | 27 | 0 | 85 |

## 分组

| 分组 | operation | 已测 | 待补 | known_gap |
|---|---|---|---|---|
| 网关 | 11 | 11 | 0 | 0 |
| Playground | 6 | 6 | 0 | 0 |
| 运维 | 4 | 4 | 0 | 0 |
| 认证 | 4 | 4 | 0 | 0 |
| 概览 | 1 | 1 | 0 | 0 |
| 模型目录 | 8 | 2 | 5 | 1 |
| 上游凭证 | 8 | 5 | 3 | 0 |
| 路由表 | 6 | 6 | 0 | 0 |
| API Key | 4 | 3 | 1 | 0 |
| 限额与预算 | 4 | 4 | 0 | 0 |
| 日志与用量 | 5 | 3 | 2 | 0 |
| 上游健康 | 7 | 3 | 4 | 0 |
| 订阅套餐 | 2 | 1 | 1 | 0 |
| 告警 | 10 | 3 | 7 | 0 |
| 脱敏 | 7 | 2 | 5 | 0 |
| 运行参数与存储 | 15 | 4 | 11 | 0 |
| 配置备份 | 2 | 2 | 0 | 0 |
| 用户 | 4 | 3 | 1 | 0 |

## 矩阵

| # | 方法 | 路径 | 分组 | 状态 | 依据 / 补充计划 |
|---|---|---|---|---|---|
| 1 | POST | `/v1/chat/completions` | 网关 | 已测-golden | auth_via_x_api_key、error_auth_invalid、error_auth_missing |
| 2 | POST | `/v1/messages` | 网关 | 已测-golden | error_auth_missing、max_tokens_defaulted、native_error_upstream_param |
| 3 | POST | `/v1/messages/count_tokens` | 网关 | 已测-golden | count_tokens |
| 4 | POST | `/v1/responses` | 网关 | 已测-golden | error_auth_missing、error_missing_model、nonstream_float_echo |
| 5 | POST | `/v1/embeddings` | 网关 | 已测-golden(仅错误路径) | embeddings_upstream_unsupported |
| 6 | GET | `/v1/models` | 网关 | 已测-golden | list、list_auth_missing |
| 7 | POST | `/v1/live` | 网关 | 已测-batch(部分 known_gap) | a1_live_unauth、a2_live_json_content_type、a3_live_missing_session；媒体面 known_gap：WebRTC 媒体面 |
| 8 | GET | `/v1/live/{callId}` | 网关 | 已测-batch(部分 known_gap) | a10_live_call_ws_upgrade、a8_live_call_unauth、a9_live_call_unknown；媒体面 known_gap：Sideband-WS 音频面 |
| 9 | POST | `/api/playground/chat` | Playground | 已测-batch | b1_playground_chat、b7_playground_unauth、b8_playground_missing_model |
| 10 | POST | `/api/playground/messages` | Playground | 已测-batch | b2_playground_messages |
| 11 | POST | `/api/playground/responses` | Playground | 已测-batch | b3_playground_responses |
| 12 | GET | `/health` | 运维 | 已测-golden | get |
| 13 | GET | `/metrics` | 运维 | 已测-golden | get |
| 14 | GET | `/api/openapi.json` | 运维 | 已测-golden | openapi |
| 15 | GET | `/api/version` | 运维 | 已测-golden | version |
| 16 | POST | `/api/auth/login` | 认证 | 已测-batch | c10_login_temp、c14_login_new_pass、c1_login_bad |
| 17 | POST | `/api/auth/logout` | 认证 | 已测-batch | c15_logout |
| 18 | GET | `/api/auth/me` | 认证 | 已测-golden | auth_me、auth_me_unauth |
| 19 | PUT | `/api/auth/password` | 认证 | 已测-batch | c12_change_password |
| 20 | GET | `/api/overview` | 概览 | 已测-golden | overview |
| 21 | GET | `/api/catalog/providers` | 模型目录 | 已测-golden | catalog_providers |
| 22 | GET | `/api/catalog/models` | 模型目录 | 已测-golden | catalog_models |
| 23 | GET | `/api/catalog/models/{provider}/{model}` | 模型目录 | 待补 | F | 详情含用户覆盖；未知 404 |
| 24 | PUT | `/api/catalog/models/{provider}/{model}` | 模型目录 | 待补 | F | 新增/覆盖 L1 属性；非法字段 400 |
| 25 | DELETE | `/api/catalog/models/{provider}/{model}` | 模型目录 | 待补 | F | 删除覆盖后回落目录值；无覆盖 404 |
| 26 | GET | `/api/catalog/sync` | 模型目录 | 待补 | F | 只读最近一次同步状态结构（触发侧见 known_gap） |
| 27 | POST | `/api/catalog/sync` | 模型目录 | known_gap | 依赖 models.dev 外网 |
| 28 | POST | `/api/catalog/import` | 模型目录 | 待补 | F | 离线导入固定 api.json（替代 sync 内容验证）；坏格式 400 |
| 29 | GET | `/api/credentials` | 上游凭证 | 已测-golden | credentials |
| 30 | POST | `/api/credentials` | 上游凭证 | 已测-batch | d1_cred_create、d7_cred_dup |
| 31 | POST | `/api/credentials/from-provider` | 上游凭证 | 已测-batch | d6_cred_from_provider |
| 32 | GET | `/api/credentials/{id}` | 上游凭证 | 待补 | D | 详情 Key 只回末 4 位；不存在 404 |
| 33 | PUT | `/api/credentials/{id}` | 上游凭证 | 待补 | D | 只改 api_key 保持其余字段（golden 已确认真实字段名是 api_key）；不存在 404 |
| 34 | DELETE | `/api/credentials/{id}` | 上游凭证 | 已测-管理写 | m2_admin_write 29 步 |
| 35 | GET | `/api/routes` | 路由表 | 已测-golden | routes |
| 36 | POST | `/api/routes` | 路由表 | 已测-管理写 | m2_admin_write 29 步 |
| 37 | GET | `/api/routes/{name}` | 路由表 | 已测-golden | route_detail |
| 38 | PUT | `/api/routes/{name}` | 路由表 | 已测-管理写 | m2_admin_write 29 步 |
| 39 | DELETE | `/api/routes/{name}` | 路由表 | 已测-管理写 | m2_admin_write 29 步 |
| 40 | GET | `/api/routes/{name}/capabilities` | 路由表 | 已测-golden | route_capabilities |
| 41 | GET | `/api/keys` | API Key | 已测-golden | keys |
| 42 | POST | `/api/keys` | API Key | 已测-batch | d11_key_dup、d8_key_create |
| 43 | PUT | `/api/keys/{id}` | API Key | 已测-batch | d10_key_put_missing |
| 44 | DELETE | `/api/keys/{id}` | API Key | 待补 | D | 删除后 401；重复删除 404 |
| 45 | GET | `/api/limits` | 限额与预算 | 已测-golden | limits |
| 46 | PUT | `/api/limits` | 限额与预算 | 已测-batch | d12_limits_set、d14_limits_invalid |
| 47 | GET | `/api/budgets` | 限额与预算 | 已测-golden | budgets |
| 48 | PUT | `/api/budgets` | 限额与预算 | 已测-batch | d13_budgets_set、d15_budgets_invalid |
| 49 | GET | `/api/logs` | 日志与用量 | 已测-golden | logs、logs_invalid_cursor、logs_page1 |
| 50 | GET | `/api/logs/{id}` | 日志与用量 | 待补 | G | 详情含对话内容；未知 id 404 |
| 51 | GET | `/api/sessions` | 日志与用量 | 已测-golden | sessions、sessions_page1 |
| 52 | GET | `/api/sessions/{id}` | 日志与用量 | 待补 | G | 会话详情：汇总 + 按时间请求列表；未知 id 404 |
| 53 | GET | `/api/usage` | 日志与用量 | 已测-golden | usage |
| 54 | GET | `/api/health` | 上游健康 | 已测-golden | health |
| 55 | POST | `/api/health/reset` | 上游健康 | 待补 | G | 全量/指定凭证解除冷却；未知凭证 404 |
| 56 | POST | `/api/health/probe` | 上游健康 | 待补 | G | 立即探活 + 指定凭证；上游不可达映射 |
| 57 | GET | `/api/plans` | 订阅套餐 | 已测-golden | plans |
| 58 | POST | `/api/plans/refresh` | 订阅套餐 | 待补 | G | 无套餐凭证时 200 空结果；指定凭证刷新 |
| 59 | GET | `/api/alerts/channels` | 告警 | 已测-golden | alerts_channels |
| 60 | POST | `/api/alerts/channels` | 告警 | 待补 | E | webhook/feishu/dingtalk 三种 type + 非法 type 400 |
| 61 | PUT | `/api/alerts/channels/{id}` | 告警 | 待补 | E | 改地址/开关；不存在 404 |
| 62 | DELETE | `/api/alerts/channels/{id}` | 告警 | 待补 | E | 删除同时从规则移除 |
| 63 | POST | `/api/alerts/channels/{id}/test` | 告警 | 待补 | E | 本地 mock webhook 收包断言；不可达上游映射 |
| 64 | GET | `/api/alerts/rules` | 告警 | 已测-golden | alerts_rules |
| 65 | POST | `/api/alerts/rules` | 告警 | 待补 | E | 创建规则 + 非法阈值 400 |
| 66 | PUT | `/api/alerts/rules/{id}` | 告警 | 待补 | E | 改阈值/渠道；不存在 404 |
| 67 | DELETE | `/api/alerts/rules/{id}` | 告警 | 待补 | E | 删除后列表消失 |
| 68 | GET | `/api/alerts/history` | 告警 | 已测-golden | alerts_history |
| 69 | GET | `/api/redact/config` | 脱敏 | 已测-golden | redact_config |
| 70 | PUT | `/api/redact/config` | 脱敏 | 待补 | E | 整份替换 + 缺项取缺省 + 非法项 400 |
| 71 | GET | `/api/redact/summary` | 脱敏 | 待补 | E | 时间段参数校验 + 结构断言 |
| 72 | GET | `/api/redact/requests` | 脱敏 | 待补 | E | 游标分页（G14 同类）+ 计数结构 |
| 73 | GET | `/api/redact/values` | 脱敏 | 待补 | E | 按值记录结构 + 不含原值 |
| 74 | GET | `/api/redact/types` | 脱敏 | 已测-golden | redact_types |
| 75 | POST | `/api/redact/preview` | 脱敏 | 待补 | E | 内置类型命中样例 + 自定义类型 + 空文本 |
| 76 | GET | `/api/settings` | 运行参数与存储 | 已测-golden | settings |
| 77 | PUT | `/api/settings/{key}` | 运行参数与存储 | 待补 | F | 设置生效值 + value:null 恢复下层 + 未知 key 404 |
| 78 | GET | `/api/store` | 运行参数与存储 | 已测-golden | store |
| 79 | GET | `/api/backups` | 运行参数与存储 | 已测-golden | backups |
| 80 | POST | `/api/backups` | 运行参数与存储 | 待补 | F | 先设 backup_passphrase，再触发；未设口令 400 |
| 81 | DELETE | `/api/backups/{name}` | 运行参数与存储 | 待补 | F | 删除指定备份；不存在 404 |
| 82 | POST | `/api/store/cleanup` | 运行参数与存储 | 待补 | F | 触发清理并断言返回统计结构 |
| 83 | POST | `/api/config/export` | 配置备份 | 已测-golden(仅错误路径) | config_export_no_passphrase、config_export_short_passphrase |
| 84 | POST | `/api/config/import` | 配置备份 | 已测-golden(仅错误路径) | config_import_bad_mode、config_import_invalid_format |
| 85 | GET | `/api/users` | 用户 | 已测-golden | users |
| 86 | POST | `/api/users` | 用户 | 已测-batch | c4_user_create、c5_user_dup |
| 87 | PUT | `/api/users/{id}` | 用户 | 已测-batch | c17_user_put_missing |
| 88 | DELETE | `/api/users/{id}` | 用户 | 待补 | C | 删除后列表消失；删自己/最后一个 admin 的拒绝路径 |
| 89 | POST | `/v1/images/generations` | 网关 | 已测-golden(仅错误路径) | images_upstream_unsupported |
| 90 | POST | `/v1/audio/speech` | 网关 | 已测-golden(仅错误路径) | speech_upstream_unsupported |
| 91 | POST | `/v1/systemone` | 网关 | 已测-golden(仅错误路径) | systemone_upstream_unsupported |
| 92 | POST | `/api/playground/images` | Playground | 已测-batch | b4_playground_images |
| 93 | POST | `/api/playground/speech` | Playground | 已测-batch | b5_playground_speech |
| 94 | POST | `/api/playground/systemone` | Playground | 已测-batch | b6_playground_systemone |
| 95 | POST | `/api/otlp/test` | 运行参数与存储 | 待补 | F | 本地 mock collector 收 span；未配 endpoint 400 |
| 96 | POST | `/api/otlp/test-metric` | 运行参数与存储 | 待补 | F | 本地 mock collector 收 metric；未配 endpoint 400 |
| 97 | GET | `/api/balances` | 上游凭证 | 已测-golden | balances |
| 98 | POST | `/api/balances/refresh` | 上游凭证 | 待补 | G | 无 balance 凭证时 200 空结果；指定凭证 |
| 99 | GET | `/api/live/state` | 上游健康 | 已测-golden | live_state |
| 100 | GET | `/api/live/stream` | 上游健康 | 待补 | G | SSE：content-type、首帧、心跳、关闭；仅 HTTP 层，非 WS |
| 101 | GET | `/api/middleware` | 运行参数与存储 | 已测-golden | middleware |
| 102 | POST | `/api/middleware` | 运行参数与存储 | 待补 | F | 创建中间件 + 非法实现 400 |
| 103 | POST | `/api/middleware/plugins/rescan` | 运行参数与存储 | 待补 | F | 调用并断言扫描结果结构（Go 侧实现语义待架构师确认） |
| 104 | POST | `/api/middleware/test` | 运行参数与存储 | 待补 | F | 试运行 on_request 返回结构；非法实现 400 |
| 105 | PUT | `/api/middleware/{id}` | 运行参数与存储 | 待补 | F | 改配置、实现不可改 400；不存在 404 |
| 106 | DELETE | `/api/middleware/{id}` | 运行参数与存储 | 待补 | F | 删除后列表消失 |
| 107 | GET | `/api/unfit` | 上游健康 | 已测-golden | unfit |
| 108 | POST | `/api/unfit/forget` | 上游健康 | 待补 | G | 按 credential/upstream_model/feature 清除；未知 404 |

## 仅错误路径（需补成功路径）

| 方法 | 路径 | 已录用例 | 缺什么 |
|---|---|---|---|
| POST | `/v1/embeddings` | embeddings_upstream_unsupported | 2xx 成功响应（含字段/字节流断言） |
| POST | `/api/config/export` | config_export_no_passphrase、config_export_short_passphrase | 2xx 成功响应（含字段/字节流断言） |
| POST | `/api/config/import` | config_import_bad_mode、config_import_invalid_format | 2xx 成功响应（含字段/字节流断言） |
| POST | `/v1/images/generations` | images_upstream_unsupported | 2xx 成功响应（含字段/字节流断言） |
| POST | `/v1/audio/speech` | speech_upstream_unsupported | 2xx 成功响应（含字段/字节流断言） |
| POST | `/v1/systemone` | systemone_upstream_unsupported | 2xx 成功响应（含字段/字节流断言） |

## known_gap 明细

| 方法 | 路径 | 缺口 | 原因 | 替代验证 |
|---|---|---|---|---|
| POST | `/v1/live` | WebRTC 媒体面 | SDP offer/answer + ICE + DTLS + SRTP 媒体流，需真实 WebRTC 栈与麦克风/Opus 编码，回放不可确定 | 断言握手与错误面：无鉴权 401、缺 model/sdp 400、未知模型 404、非法 SDP 400 |
| GET | `/v1/live/{callId}` | Sideband-WS 音频面 | WebSocket 双向音频帧（PCM16/Opus）时序与内容不确定，无确定性上游可复现 | 断言 Upgrade 握手：无鉴权 401、未知 callId 404、非 WS 请求 400/426 |
| POST | `/api/catalog/sync` | 依赖 models.dev 外网 | 同步结果取决于远端 models.dev 当时内容与网络，回放不稳定 | 只断言触发语义（202/409/依赖未就绪）与 GET /api/catalog/sync 状态结构；内容侧用 /api/catalog/import 离线固定 |

## 待补批次

| 批次 | 主题 | 用例数 |
|---|---|---|
| C | 认证 / 用户 CRUD | 1 |
| D | 凭证 / Key / 限额 / 预算 CRUD | 3 |
| E | 告警 / 脱敏 | 12 |
| F | 目录 / settings / 备份 / store / middleware / otlp | 16 |
| G | 健康 / 套餐 / 余额 / unfit / live-stream / 日志详情 | 8 |
| H | 已测但仅错误路径，补 2xx 成功响应 | 6 |
