# 黄金基线覆盖率与缺口

## 1. 总量

| 指标 | 数值 |
|---|---|
| 黄金样例用例数 | 97 |
| 覆盖端点（path） | 46 |
| OpenAPI 声明端点（path / operation） | 85 / 108 |
| 网关端点覆盖 | 11/13（84.6%） |
| 管理端点覆盖 | 30/72（41.7%） |
| 回放 20261216-000136 | 96/97 PASS，FAIL 1，接口不可用 0，通过率 98.97% |
| 回放 20261216-000350 | 97/97 PASS，FAIL 0，接口不可用 0，通过率 100.0% |
| 回放 erlang_1.7.4 | 97/97 PASS，FAIL 0，接口不可用 0，通过率 100.0% |
| 回放 go_2d7a9b9 | 97/97 PASS，FAIL 0，接口不可用 0，通过率 100.0% |
| 回放 go_2d7a9b9_cold | 96/97 PASS，FAIL 1，接口不可用 0，通过率 98.97% |
| 回放 go_d214754 | 93/97 PASS，FAIL 4，接口不可用 0，通过率 95.88% |
| 回放 go_e1620f9 | 66/97 PASS，FAIL 31，接口不可用 0，通过率 68.04% |
| 回放 go_fca2a31 | 96/97 PASS，FAIL 1，接口不可用 0，通过率 98.97% |
| 回放 go_fca2a31_cold | 91/97 PASS，FAIL 6，接口不可用 0，通过率 93.81% |
| 回放 go_m4_d1aa458 | 74/97 PASS，FAIL 23，接口不可用 0，通过率 76.29% |
| 管理写场景（routes/credentials CRUD） | 29/29 步断言通过 |
| 临时资源清理 | 已清空 |

## 2. 场景维度

| 场景标签 | 用例数 |
|---|---|
| admin | 39 |
| nonstream | 24 |
| error | 20 |
| stream | 15 |
| protocol | 11 |
| tool | 11 |
| text | 8 |
| auth | 7 |
| upstream | 6 |
| config | 4 |
| native_anthropic | 4 |
| param | 4 |
| thinking | 4 |
| unavailable | 4 |
| alerts | 3 |
| logs | 3 |
| pagination | 3 |
| routing | 3 |
| catalog | 2 |
| compat | 2 |
| cross_protocol | 2 |
| health | 2 |
| redact | 2 |
| sessions | 2 |
| backups | 1 |
| balances | 1 |
| budgets | 1 |
| contract | 1 |
| count_tokens | 1 |
| credentials | 1 |
| dashboard | 1 |
| default | 1 |
| keys | 1 |
| limits | 1 |
| live | 1 |
| metrics | 1 |
| middleware | 1 |
| models | 1 |
| multi_turn | 1 |
| plans | 1 |
| settings | 1 |
| store | 1 |
| unfit | 1 |
| usage | 1 |
| users | 1 |

## 3. 网关端点明细

| 端点 | 用例 | 状态 |
|---|---|---|
| `/health` | 1 | 已录制 |
| `/metrics` | 1 | 已录制 |
| `/v1/audio/speech` | 1 | 已录制 |
| `/v1/chat/completions` | 19 | 已录制 |
| `/v1/embeddings` | 1 | 已录制 |
| `/v1/images/generations` | 1 | 已录制 |
| `/v1/live` | 0 | 本轮范围外 |
| `/v1/live/{callId}` | 0 | 本轮范围外 |
| `/v1/messages` | 17 | 已录制 |
| `/v1/messages/count_tokens` | 1 | 已录制 |
| `/v1/models` | 2 | 已录制 |
| `/v1/responses` | 13 | 已录制 |
| `/v1/systemone` | 1 | 已录制 |

## 4. 管理端点明细

| 端点 | 用例 | 状态 |
|---|---|---|
| `/api/alerts/channels` | 1 | 已录制 |
| `/api/alerts/channels/{id}` | 0 | 未尝试 |
| `/api/alerts/channels/{id}/test` | 0 | 按约束不执行/未采集 |
| `/api/alerts/history` | 1 | 已录制 |
| `/api/alerts/rules` | 1 | 已录制 |
| `/api/alerts/rules/{id}` | 0 | 未尝试 |
| `/api/auth/login` | 0 | 未尝试 |
| `/api/auth/logout` | 0 | 未尝试 |
| `/api/auth/me` | 2 | 已录制 |
| `/api/auth/password` | 0 | 未尝试 |
| `/api/backups` | 1 | 已录制 |
| `/api/backups/{name}` | 0 | 未尝试 |
| `/api/balances` | 1 | 已录制 |
| `/api/balances/refresh` | 0 | 按约束不执行/未采集 |
| `/api/budgets` | 1 | 已录制 |
| `/api/catalog/import` | 0 | 按约束不执行/未采集 |
| `/api/catalog/models` | 1 | 已录制 |
| `/api/catalog/models/{provider}/{model}` | 0 | 未尝试 |
| `/api/catalog/providers` | 1 | 已录制 |
| `/api/catalog/sync` | 0 | 按约束不执行/未采集 |
| `/api/config/export` | 2 | 已录制 |
| `/api/config/import` | 2 | 已录制 |
| `/api/credentials` | 1 | 已录制 |
| `/api/credentials/from-provider` | 0 | 未尝试 |
| `/api/credentials/{id}` | 0 | 未尝试 |
| `/api/health` | 1 | 已录制 |
| `/api/health/probe` | 0 | 按约束不执行/未采集 |
| `/api/health/reset` | 0 | 按约束不执行/未采集 |
| `/api/keys` | 1 | 已录制 |
| `/api/keys/{id}` | 0 | 未尝试 |
| `/api/limits` | 1 | 已录制 |
| `/api/live/state` | 1 | 已录制 |
| `/api/live/stream` | 0 | 按约束不执行/未采集 |
| `/api/logs` | 0 | 未尝试 |
| `/api/logs/{id}` | 0 | 未尝试 |
| `/api/middleware` | 1 | 已录制 |
| `/api/middleware/plugins/rescan` | 0 | 按约束不执行/未采集 |
| `/api/middleware/test` | 0 | 按约束不执行/未采集 |
| `/api/middleware/{id}` | 0 | 未尝试 |
| `/api/openapi.json` | 1 | 已录制 |
| `/api/otlp/test` | 0 | 按约束不执行/未采集 |
| `/api/otlp/test-metric` | 0 | 按约束不执行/未采集 |
| `/api/overview` | 1 | 已录制 |
| `/api/plans` | 1 | 已录制 |
| `/api/plans/refresh` | 0 | 按约束不执行/未采集 |
| `/api/playground/chat` | 0 | 按约束不执行/未采集 |
| `/api/playground/images` | 0 | 按约束不执行/未采集 |
| `/api/playground/messages` | 0 | 按约束不执行/未采集 |
| `/api/playground/responses` | 0 | 按约束不执行/未采集 |
| `/api/playground/speech` | 0 | 按约束不执行/未采集 |
| `/api/playground/systemone` | 0 | 按约束不执行/未采集 |
| `/api/redact/config` | 1 | 已录制 |
| `/api/redact/preview` | 0 | 按约束不执行/未采集 |
| `/api/redact/requests` | 0 | 未尝试 |
| `/api/redact/summary` | 0 | 未尝试 |
| `/api/redact/types` | 1 | 已录制 |
| `/api/redact/values` | 0 | 未尝试 |
| `/api/routes` | 1 | 已录制 |
| `/api/routes/{name}` | 0 | 未尝试 |
| `/api/routes/{name}/capabilities` | 0 | 未尝试 |
| `/api/sessions` | 1 | 已录制 |
| `/api/sessions/{id}` | 0 | 未尝试 |
| `/api/settings` | 1 | 已录制 |
| `/api/settings/{key}` | 0 | 未尝试 |
| `/api/store` | 1 | 已录制 |
| `/api/store/cleanup` | 0 | 按约束不执行/未采集 |
| `/api/unfit` | 1 | 已录制 |
| `/api/unfit/forget` | 0 | 未尝试 |
| `/api/usage` | 1 | 已录制 |
| `/api/users` | 1 | 已录制 |
| `/api/users/{id}` | 0 | 未尝试 |
| `/api/version` | 1 | 已录制 |

## 5. 接口不可用清单（与测试失败分开）

| 端点 | 原因 |
|---|---|
| `/v1/embeddings` | 上游无 embeddings 路由（404 透传） |
| `/v1/images/generations` | 上游无 images 路由（404 透传） |
| `/v1/audio/speech` | 上游无 speech 路由（404 透传） |
| `/v1/systemone` | 上游无 systemone 路由（404 透传） |

## 6. 已知缺口

- **G1 Anthropic 上游 `event: error` 流样本**：需网关先开流（上游首字节超过其等待阈值）后由上游报错。线上上游均快速失败（<5s）；并发扰动法共尝试 9 次（1/3/6 个占位请求）均返回 400 JSON。仅在录制早期负载较高时自然出现过一次 200 + SSE（`: litegate waiting` ×2 + `event: error`，无 message_stop），该样本未在后续清理中留存。；影响：Go 实现无法用黄金样例校验 error 帧之后的收尾行为（是否补 message_stop）；补充方式：自建 mock 上游，注入延迟 + 400/500 响应，可稳定覆盖；collector/capture_stream_error.py 已实现并发扰动法，接 mock 后可稳定复现
- **G2 |x| ≥ 1e16 的浮点定长记法、更多指数样本**：可观测面只有 /v1/responses 的参数回显与 /api/settings；温度区间被上游限制在 [0,2]，无法构造大数量级浮点；影响：大数浮点编码差异可能漏检；补充方式：需要可控上游或单元级（Erlang json:encode 对照）测试
- **G3 上游未知字段透传的观测**：网关不回显上游原始帧，客户端看不到未知字段是否保留；影响：P2 中'未知字段保留'只能基于文档与代码，不能基于线上字节；补充方式：mock 上游回送带未知字段的响应
- **G4 >32 键对象的 Erlang 哈希序**：Erlang HAMT 迭代序依赖运行时哈希实现，Go 无法逐字节复刻；影响：含大 map 的响应不能做字节级比对，只能做顺序无关的语义比对；补充方式：Go 回归对 >32 键对象采用 JSON 语义相等（忽略键序）
- **G5 管理 API 的深度字段契约**：logs / sessions / usage / overview 等响应随线上数据变化，单次录制无法固定；影响：这些端点只保证 envelope（状态码、content-type、根级键集合与标量类型）；补充方式：需要固定数据集的独立实例做深度比对
- **G6 上游不支持的网关端点**：/v1/embeddings、/v1/systemone、/v1/images/generations、/v1/audio/speech 当前上游返回 404（透传），非网关缺陷；影响：这些端点只记录到'错误透传'样本，无法验证成功路径；补充方式：接入支持对应能力的上游后再补
- **G7 /v1/live（WebRTC）与 /api/live/stream（实时 SSE）**：需要 WebRTC 客户端与长期连接，本轮未采集；影响：实时链路无黄金样例；补充方式：—
- **G8 管理写操作**：按约束不对线上配置/数据做非幂等写操作；影响：写路径（创建路由/凭证、改设置、导入配置）无线上黄金样例；补充方式：以 OpenAPI 请求体示例 + 独立实例执行
- **G9 /health 的 degraded / unavailable 分支**：degraded 需存储写盘失败、unavailable 需 mnesia 停摆，均无法在不破坏线上环境的前提下构造；影响：只覆盖了 200 {"status":"ok"}，503 与 degraded 分支未覆盖；补充方式：独立实例上注入磁盘只读或停止 mnesia
- **G10 /api/config/export 的成功分支**：导出需 passphrase，且导出内容含上游明文密钥，落盘有泄漏风险；影响：只覆盖了缺/短 passphrase 的 400 分支；补充方式：在隔离实例上导出并用占位密钥环境
- **G11 /metrics 指标家族集合浮动**：部分指标只在特定运行态出现（如 litegate_out_qpm 仅出站限流时出现），家族集合随流量变化；影响：回归仅对 HELP/TYPE 声明顺序、类型、共有家族的序列做硬校验；家族增删记为告警；补充方式：固定流量回放或用 mock 上游构造确定的限流场景
- **G12 管理数据的并发写入漂移**：线上环境有其他客户端/同事同时创建 Key 与会话（录制期间观察到 key 数量与 sessions 变化）；影响：logs/sessions/usage/overview/keys 等只能做 envelope 级契约；补充方式：使用独立实例或带时间窗过滤的查询
- **G13 /v1 请求级的 路由 / 回退 / 冷却**：需要一条指向不可达上游的临时凭证与路由，并等待冷却窗口；本轮为避免在共享线上环境制造持续故障未执行；影响：「目标失败 → 回退到下一目标 → 目标进入冷却 → 冷启动恢复」这条链路只有管理面语义覆盖（M2），没有请求级黄金样例；补充方式：沿用 m2_admin_write.py 的临时资源模式：建 golden-tmp-cred 指向 127.0.0.1:9，建 A（坏目标）与 B（好目标）并把 B 设为 A 的 fallback，请求 /v1/chat/completions 断言 502→回退成功，再查 /api/health 的 cooldown 字段
- **G14 冷库分页游标与上游工具调用流的不确定性**：admin/logs|sessions 的 next_cursor 依赖库内行数（冷库为 null、热库为字符串）；v1.responses/stream_tool_call 依赖上游模型是否真的发起工具调用，Qwen 偶发返回文本事件；影响：这两类用例在冷库首轮或上游抖动时会 FAIL，属环境噪声而非实现差异，容易被误判为回归；补充方式：改用确定性 mock 上游：固定返回 function_call 增量帧；分页用例在跑测前先灌入足量日志/会话行，或断言 next_cursor 的类型集合 {str,null} 并在报告中标注数据量

## 7. 用例分组

| 分组 | 用例数 |
|---|---|
| admin | 39 |
| health | 1 |
| metrics | 1 |
| v1.chat | 19 |
| v1.messages | 17 |
| v1.misc | 1 |
| v1.models | 2 |
| v1.responses | 13 |
| v1.unsupported | 4 |

## 8. 非幂等写操作（登记但不执行）

| 方法 | 路径 | 说明 | 原因 |
|---|---|---|---|
| POST | `/api/routes` | 新建/覆盖路由 | 会改动路由表 |
| PUT | `/api/routes/{name}` | 更新路由 | 会改动现有路由 |
| DELETE | `/api/routes/{name}` | 删除路由 | 破坏性 |
| POST | `/api/keys` | 创建 Key | 已执行一次（临时测试 Key，用后撤销） |
| PUT | `/api/keys/{id}` | 更新 Key | 会改动现有 Key |
| DELETE | `/api/keys/{id}` | 删除 Key | 破坏性 |
| POST | `/api/credentials` | 新增上游凭证 | 会写入凭证 |
| PUT | `/api/credentials/{id}` | 更新凭证 | 会改动上游凭证 |
| DELETE | `/api/credentials/{id}` | 删除凭证 | 破坏性 |
| POST | `/api/catalog/sync` | 同步模型目录 | 会触发上游枚举与写库 |
| POST | `/api/catalog/import` | 导入模型目录 | 会写库 |
| POST | `/api/health/probe` | 主动探测上游 | 会打真实上游 |
| POST | `/api/health/reset` | 重置冷却状态 | 会改动运行时状态 |
| POST | `/api/balances/refresh` | 刷新余额 | 会打真实上游 |
| POST | `/api/plans/refresh` | 刷新套餐 | 会打真实上游 |
| POST | `/api/store/cleanup` | 清理存储 | 破坏性 |
| POST | `/api/backups` | 创建备份 | 写磁盘 |
| DELETE | `/api/backups/{name}` | 删除备份 | 破坏性 |
| POST | `/api/config/import` | 导入配置 | 会覆盖现有配置 |
| PUT | `/api/settings/{key}` | 改运行参数 | 会改动线上行为 |
| POST | `/api/alerts/channels/{id}/test` | 发送测试告警 | 会外发消息 |
| POST | `/api/middleware/test` | 执行中间件插件 | 会执行插件代码 |
| POST | `/api/middleware/plugins/rescan` | 重扫插件 | 会加载插件 |
| POST | `/api/otlp/test` | OTLP 测试 | 会外发遥测 |
| POST | `/api/otlp/test-metric` | OTLP 指标测试 | 会外发遥测 |
| PUT | `/api/auth/password` | 改管理员密码 | 会锁死后续登录 |
| POST | `/api/users` | 新建用户 | 写库 |
| DELETE | `/api/users/{id}` | 删除用户 | 破坏性 |
| POST | `/api/redact/values` | 新增脱敏词条 | 写库 |
| DELETE | `/api/unfit/forget` | 清除不适合路由记录 | 写库 |
