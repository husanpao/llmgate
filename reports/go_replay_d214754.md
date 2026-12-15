# 回放结果：M5 d214754

- 目标实例：`http://127.0.0.1:4100`（M5 d214754）
- 合计：97　PASS 93　FAIL 4　接口不可用 0　通过率 **95.88%**

## 失败归类

| 类别 | 数量 |
|---|---|
| 其他值差异 | 4 |

## 其他值差异（4）

| 用例 | 状态 | 关键差异 |
|---|---|---|
| admin/route_detail | 200 | $.options.rules: golden=array actual=None |
| admin/sessions_page1 | 200 | $.scalar_types.next_cursor: 'str' -> 'null' |
| v1.messages/stream_upstream_error | 400 | $.error.message: "upstream: 'temperature' must be in [0.0, 2.0] (HTTP 400)" -> "upstream: 'temperature' must be in [0.0, 2.0] (HTTP 400, code 400)" |
| v1.responses/stream_upstream_error | 400 | $.error.code: 类型 NoneType -> int |

## 告警（非失败）

- metrics/get: [warn] 本次未出现指标: litegate_client_closed_total; [warn] 本次未出现指标: litegate_cooling_targets; [warn] 本次未出现指标: litegate_credential_inflight; [warn] 本次未出现指标: litegate_c
