# 回放结果：M4 d1aa458（含本地 1 行 patch）

- 目标实例：`http://127.0.0.1:4100`（M4 d1aa458（含本地 1 行 patch））
- 合计：97　PASS 74　FAIL 23　接口不可用 0　通过率 **76.29%**

## 失败归类

| 类别 | 数量 |
|---|---|
| 未实现（501） | 14 |
| 字段集不一致 | 6 |
| 其他值差异 | 3 |

## 未实现（501）（14）

| 用例 | 状态 | 关键差异 |
|---|---|---|
| admin/alerts_channels | 501 | status: golden=200 actual=501 |
| admin/alerts_history | 501 | status: golden=200 actual=501 |
| admin/alerts_rules | 501 | status: golden=200 actual=501 |
| admin/backups | 501 | status: golden=200 actual=501 |
| admin/health | 501 | status: golden=200 actual=501 |
| admin/middleware | 501 | status: golden=200 actual=501 |
| admin/redact_config | 501 | status: golden=200 actual=501 |
| admin/redact_types | 501 | status: golden=200 actual=501 |
| admin/unfit | 501 | status: golden=200 actual=501 |
| v1.misc/count_tokens | 501 | status: golden=200 actual=501 |
| v1.unsupported/embeddings_upstream_unsupported | 501 | status: golden=404 actual=501 |
| v1.unsupported/images_upstream_unsupported | 501 | status: golden=404 actual=501 |
| v1.unsupported/speech_upstream_unsupported | 501 | status: golden=404 actual=501 |
| v1.unsupported/systemone_upstream_unsupported | 501 | status: golden=404 actual=501 |

## 字段集不一致（6）

| 用例 | 状态 | 关键差异 |
|---|---|---|
| admin/live_state | 200 | $.object_keys: 数组长度 1 -> 0 |
| admin/store | 200 | $.object_keys: 数组长度 1 -> 0 |
| v1.messages/max_tokens_defaulted | 200 | $.usage.cache_creation_input_tokens: 多余字段（golden 无） |
| v1.messages/no_anthropic_version_header | 200 | $.usage.cache_creation_input_tokens: 多余字段（golden 无） |
| v1.messages/nonstream_text | 200 | $.usage.cache_creation_input_tokens: 多余字段（golden 无） |
| v1.messages/nonstream_thinking | 200 | $.usage.cache_creation_input_tokens: 多余字段（golden 无） |

## 其他值差异（3）

| 用例 | 状态 | 关键差异 |
|---|---|---|
| admin/route_detail | 200 | $.options.rules: golden=array actual=None |
| admin/sessions_page1 | 200 | $.scalar_types.next_cursor: 'str' -> 'null' |
| v1.messages/stream_upstream_error | 400 | $.error.message: "upstream: 'temperature' must be in [0.0, 2.0] (HTTP 400)" -> "upstream: 'temperature' must be in [0.0, 2.0] (HTTP 400, code 400)" |

## 告警（非失败）

- metrics/get: [warn] 本次未出现指标: litegate_client_closed_total; [warn] 本次未出现指标: litegate_cooling_targets; [warn] 本次未出现指标: litegate_credential_inflight; [warn] 本次未出现指标: litegate_c
