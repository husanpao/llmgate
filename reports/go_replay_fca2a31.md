# 回放结果：M5r fca2a31（golden 配置 import replace）

- 目标实例：`http://127.0.0.1:4100`（M5r fca2a31（golden 配置 import replace））
- 合计：97　PASS 96　FAIL 1　接口不可用 0　通过率 **98.97%**

## 失败归类

| 类别 | 数量 |
|---|---|
| 状态码不一致 | 1 |

## 状态码不一致（1）

| 用例 | 状态 | 关键差异 |
|---|---|---|
| v1.messages/max_tokens_defaulted | 400 | status: golden=200 actual=400 |

## 告警（非失败）

- metrics/get: [warn] 本次未出现指标: litegate_client_closed_total; [warn] 本次未出现指标: litegate_cooling_targets; [warn] 本次未出现指标: litegate_credential_inflight; [warn] 本次未出现指标: litegate_c
