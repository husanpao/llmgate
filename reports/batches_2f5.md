# A–D 复跑：`2f5acec`

- 目标实例：Go `2f5acec`（修复 live 鉴权文案 / 供应商凭证 / budgets 响应）
- 回放：`batch_suite.py replay --batch A,B,C,D`

| 批次 | PASS | PASS*（有意差异） | FAIL | 合计 |
|---|---|---|---|---|
| A `/v1/live` | 9 | 1（a7） | 0 | 10 |
| B Playground | 8 | 0 | 0 | 8 |
| C 认证/用户 | 20 | 0 | 0 | 20 |
| D 凭证/Key/限额/预算 | 16 | 0 | 2 | 18 |
| **合计** | **53** | **1** | **2** | **56** |

**结论：54/56（含 a7 有意差异），未达 56/56。** 剩余 2 项：

| 用例 | 期望 | 实际 |
|---|---|---|
| `d6_cred_from_provider` | 200 + 凭证对象（`provider=zhipuai`、`base_url=https://open.bigmodel.cn/api/paas/v4`、`protocol=openai` 等） | 400 `{"error":{"code":"invalid_request","message":"Provider protocol not supported: zhipuai"}}` |
| `d13_budgets_set` | `{"max_usd":5,"period":"month","resets_at":1798761600000,"spent_usd":0.0}`（`spent_usd` 为 float） | `{"max_usd":5,"period":"month","resets_at":1798761600000,"spent_usd":0}`（结构已扁平，`spent_usd` 为 int） |

已通过的重点项：
- `a1` 缺 Key 文案 = `Invalid API key`；
- `a6` 未知模型 `error.type = invalid_request_error`；
- `a7` Erlang 500 空体 → Go 400 JSON，按有意差异记 `PASS*`；
- `d13` 结构已改为扁平（只剩数值类型差异）。

原始结果：`reports/batches_2f5/batch_replay_*.json` 与逐步骤响应体；`cleanup.json` 无残留。
