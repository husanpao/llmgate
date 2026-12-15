# 批次 A–D：Erlang 1.7.4 录制 → Go M6 `adbbbc0` 回放

## 1. 录制（Oracle = 线上 Erlang 1.7.4）

- 用例：56 步（A 10 / B 8 / C 20 / D 18），全部按有序链路执行；
- 临时资源统一 `golden-tmp-*`：路由、凭证、Key、用户，`finally` 清理；
- 录制自检：**56/56 状态与预期一致**，`cleanup.json` 无残留（`ok=true`）；
- 凭证明文不落盘：`request.json` 中管理员口令为 `<ADMIN_PASS>`，响应体落盘前 `scrub`。

## 2. 回放（Go M6 `adbbbc0`）

| 批次 | 覆盖 | PASS | FAIL | 通过率 |
|---|---|---|---|---|
| A `/v1/live` 握手/鉴权/错误 | 10 | 7 | 3 | 70% |
| B Playground 6 + 鉴权/校验 | 8 | 8 | 0 | 100% |
| C 认证 / 用户 CRUD | 20 | 20 | 0 | 100% |
| D 凭证 / Key / 限额 / 预算 | 18 | 16 | 2 | 88.89% |
| **合计** | **56** | **51** | **5** | **91.07%** |

接口不可用 0 例，全部为真实差异。

## 3. 失败明细

| 用例 | Golden（Erlang） | Go `adbbbc0` | 判定 |
|---|---|---|---|
| `a1_live_unauth` | 401 `error.message="Invalid API key"` | 401 `"Missing API key"` | 文案不一致 |
| `a6_live_unknown_model` | 404 `error.type=invalid_request_error` | 404 `error.type=not_found_error` | 错误类型不一致 |
| `a7_live_bad_sdp` | **500 空响应**（Erlang 异常路径） | 400 JSON `invalid_request_error` | 行为不一致；需架构师确认是否复刻 500 |
| `d6_cred_from_provider` | 200，由 `zhipuai` 一键创建凭证 | 400 `{"code":"invalid_request","message":"Provider protocol not supported: zhipuai"}` | Go 未实现该供应商映射 |
| `d13_budgets_set` | 200 扁平 `{scope,max_usd,period,spent_usd,resets_at}` | 200 嵌套 `{scope,status:{...},updated_at}` | 响应结构不一致 |

A 其余 7 例（JSON content-type 400、缺 session、坏 session JSON、缺 model、未知 call 401/404、WS Upgrade 404）与 B/C 全部 PASS；D 除上述 2 例外全 PASS，含重复删除返回 200 的幂等语义。

## 4. 复现

```sh
# 录制（Erlang oracle）
LITEGATE_BASE=https://litegate.showserver.icu LITEGATE_ADMIN_PASS=... \
  python3 collector/batch_suite.py record --batch A,B,C,D --out golden/batches

# 回放（Go 实例）
python3 collector/batch_suite.py replay --base http://127.0.0.1:4112 \
  --password ... --batch A,B,C,D --golden golden/batches --out reports/batches_m6
```

原始结果：`reports/batches_m6/batch_replay_*.json`、逐步骤响应体与 `cleanup.json`。

## 5. 说明

- `/v1/live` 媒体面（WebRTC/DTLS/SRTP 与 sideband 音频帧）仍为 known_gap，A 批只覆盖握手/鉴权/错误；
- 架构师 M6 自测的 59 项不计入本表，本表全部以 Erlang 录制为 oracle；
- M7 将补响应缓存与 OTLP 按请求导出，推送后统一复跑 A–H。

## 6. 差异处置（2026-12-16）

| 用例 | 处置 |
|---|---|
| `a1_live_unauth` | 分派架构师：缺 Key 时文案与 Erlang 对齐为 `Invalid API key` |
| `a6_live_unknown_model` | 分派架构师：`error.type` 对齐 `invalid_request_error` |
| `d6_cred_from_provider` | 分派架构师：支持 `zhipuai` 等目录供应商一键创建 |
| `d13_budgets_set` | 分派架构师：PUT /api/budgets 200 响应改为扁平结构 |
| `a7_live_bad_sdp` | **有意差异**：Erlang 500 空体为原实现崩溃，按“不合理处优化”保留 Go 400；回放记 `PASS*` |

`a7` 的契约已写入 `accepted_divergence`（status=400），回放不再计 FAIL，但仍在报告中单列。
