# A–D 复跑 + 97 回归：`e588fad`（最终）

## A–D

| 批次 | PASS | PASS*（a7 有意差异） | FAIL |
|---|---|---|---|
| A `/v1/live` | 9 | 1 | 0 |
| B Playground | 8 | 0 | 0 |
| C 认证/用户 | 20 | 0 | 0 |
| D 凭证/Key/限额/预算 | 18 | 0 | 0 |
| **合计** | **55** | **1** | **0** |

**56/56 达成**。上一轮剩余两项已修复：
- `d6_cred_from_provider`：`zhipuai` → 200，`protocol=openai`、`base_url=https://open.bigmodel.cn/api/paas/v4`，凭证对象字段齐全；
- `d13_budgets_set`：扁平结构且 `spent_usd=0.0`（float）。

## 97 例回归

| 轮次 | PASS | FAIL | 说明 |
|---|---|---|---|
| 第 1 轮（冷） | 96 | 1 | `admin/sessions_page1` `next_cursor=null`：库内尚无第二页（G14 数据量） |
| 第 2 轮（热） | 96 | 1 | `v1.responses/nonstream_tool_call` 未出工具调用（上游抖动） |
| 第 3 轮（热） | **97** | **0** | 抖动复跑转绿 |

结论：无实现回归；两例均为已定性的 G14 环境噪声（分页数据量、上游工具调用抖动），非放宽校验。

## 迁移

`PRAGMA user_version = 3`。

## 证据

- `reports/batches_e58/`（56 步逐项响应、`cleanup.json` 无残留）
- `reports/replay_go_e588fad.json`（97/97）、`reports/replay_go_e588fad_cold.json`（96/97）
