# 流控 / 准入管线：与 litegate（Erlang）的行为对齐记录

对照源码：`apps/lg_router/src/{lg_limiter,lg_conc,lg_out_rate,lg_budget,lg_plan,lg_router,lg_router_attempt}.erl`
与测试：`apps/lg_router/test/{lg_limiter,lg_conc,lg_out_rate,lg_budget}_tests.erl`。
Go 实现：本文所在目录（包 `admit`）。所有数字均由 `go test ./admit -v` 断言并输出。

## 1. 管线与拒绝语义

| 行为 | Erlang 依据 | Go 落地 | 验证 |
| --- | --- | --- | --- |
| 固定顺序 预算→限额→并发→出站速率 | 任务要求（Erlang 为：admit 内预算+限额，逐候选 out_rate→conc） | `Limiter.Admit` 四阶段顺序固定 | `TestPipelineOrder` |
| 预算先于限额，且预算拒绝不消耗 RPM | `lg_router:admit/4` | 阶段 1 直接返回，未进入计数 | `TestPipelineOrder`（RPM 桶 = 0） |
| 限额拒绝不占并发槽 / 不占出站计数 | `lg_limiter:acquire/2` 先查后占 | 检查全通过才占槽与计数 | `TestAllOrNothing` |
| 后阶段拒绝：RPM 不回退、TPM 按实际 0 回补 | `lg_router:done/1` → `lg_limiter:release(T, 0)` | `releaseTicket(&t, -est)` | `TestRejectionRollback`（RPM=2，TPM=100） |
| 429 + Retry-After（秒，向上取整，最小 1） | `lg_web_llm_error:retry_after/1` | `Rejection.RetryAfterSeconds/Header` | `TestRejectionHeaderAndType` |
| 预算 / 套餐 error.type：OpenAI `insufficient_quota`，Anthropic `rate_limit_error` | `lg_web_llm_error:response/3` | `Rejection.TypeFor(protocol)` | `TestRejectionHeaderAndType` |
| 客户端断开 → 499，无 Retry-After | T20 `client_exit` → `closed_error/0` | `clientClosedRejection` | `TestRejectionHeaderAndType` |

## 2. RPM / TPM 分钟桶

滑动窗口：`上一分钟 × (1 − 本分钟已过比例) + 本分钟`（`lg_limiter:rate/3`）。

| 场景 | 期望（与 Erlang 相同） | 验证 |
| --- | --- | --- |
| 3 次后第 4 次被拒 | Retry-After = 60000 − now%60000；测试基准 00:15:30 → 30000ms | `TestRPMWindow` |
| 分钟刚滚动（已过 0%） | 仍按上一分钟 100% 计：3 → 拒绝 | `TestRPMWindow` |
| 再过 30s（已过 50%） | 窗口 1.5 → 放行 1 个；随后 2.5 + 1 > 3 拒绝 | `TestRPMWindow` |
| TPM 预扣 | 600 + 600 > 1000 → 拒绝 | `TestTPMPrefetchAndOversize` |
| 按实际回补 | est 600 / actual 100 → 窗口 100（< 200）后可再放行 | `TestTPMPrefetchAndOversize` |
| 单请求超 TPM 且窗口为空 | 放行（`Cur < 1` 分支）；之后 est=1 即拒绝 | `TestTPMPrefetchAndOversize` |
| 跨窗口回补到发起分钟 | 00:15 预扣 500，+61s 后 release(900) → 00:15 桶 = 900；+61s 处窗口 = 900 × 29/60 = 435 | `TestTPMReconcileToOriginalMinute` |
| 并发不超限 | 100 并发 / RPM=50 → 精确 50 放行 | `TestRPMConcurrentExact` |
| 60s 清扫 | 删除 minute < 当前−2 的桶 | `TestSweep` |

差额说明：Erlang 的检查与计数不在同一原子步（源码注释允许“少量超出”），Go 版按作用域条带锁串行化「检查+计数」，
因此在并发下**严格不超限**。这是唯一一处有意的收紧，若需完全复刻可去掉 `limiter.go:lockRates`。

## 3. 并发

| 场景 | 期望 | 验证 |
| --- | --- | --- |
| `max_parallel` 精确、拒绝 Retry-After=1000ms | 100 并发 / 上限 5 → 精确 5 放行，释放后归零 | `TestParallelConcurrentExact`、`TestParallelSlots` |
| 全部作用域原子占用 | B 满时 A 的槽位回滚、A 的 RPM 不计数 | `TestAllOrNothing` |
| Release 幂等 | 重复释放不多减 | `TestParallelSlots` |
| 凭证并发 FIFO | 排队顺序 0,1,2 | `TestConcurrencyQueueFIFO` |
| 队列满 | `queue_limit` 达到即返回 full（不等待） | `TestConcurrencyQueueFull` |
| 排队超时 | `queue_wait_ms` 到点返回 timeout（测试 50ms） | `TestConcurrencyTimeout` |
| 客户端断开 / idle 报错 | 出队并返回 client_closed | `TestConcurrencyClientClosed`、`TestConcurrencyIdleCloses` |
| 队列非空不插队 | `acquire` 返回 busy | `TestConcurrencyAcquireNoJumpQueue` |
| 端到端并发上限 | 10 个并发、上限 2 → 全部成功且在途峰值 ≤ 2 | `TestLimiterConcurrencyCap` |
| `queue_limit=0` 的 Erlang 怪癖 | 首个排队者仍入队（`len==0` 分支先于 limit 判定） | 代码注释，未单测（配置默认 32） |

## 4. 出站速率（含 AIMD）

| 场景 | Erlang 数字 | Go 断言 | 验证 |
| --- | --- | --- | --- |
| 静态 `max_rpm=2` | 第 3 个 429，Retry-After 到下一分钟（30000ms） | 同 | `TestOutRateStaticMaxRPM` |
| 放行即预占、record 不重复计数 | 预占后 QPM=1 | 同 | `TestOutRateStaticMaxRPM` |
| 并发预占不超上限 | Cap=7、50 并发 → 恰好 7 | 同 | `TestOutRateConcurrentReserve` |
| 首犯建 Cap | 观测 20 → Cap = max(6, round(20×0.7)) = 14 | cap=14 / streak=1 / observed=20 | `TestOutRateAIMD/首犯建立_Cap` |
| 再犯减半 | 14 → max(6, 14>>1) = 7 | 同 | `TestOutRateAIMD/再犯减半` |
| 同波 429 去重 | 40 观测、10 次 429 → 只下调一次，Cap=28 | 同 | `TestOutRateAIMD/同波_429_只下调一次` |
| Cap 下限 | 观测 4 → max(6, 3) = 6 | 同 | `TestOutRateAIMD/Cap_下限` |
| Retry-After 硬暂停 | paused_until = now + RA；立即 throttle | 5000ms | `TestOutRateAIMD/Retry-After_硬暂停` |
| 先 RA 后普通 429 | 仍能收紧：14 → 7 | 同 | `TestOutRateAIMD/先_Retry-After_后普通_429` |
| 成功回升 | Cap +10%（14 → 15） | 同 | `TestOutRateAIMD/成功回升` |
| 持续无 429 解除 | 反复回升后 Cap → 无（allow 恢复） | 循环 ≤30 次内解除 | `TestOutRateAIMD/持续成功后解除` |
| `reset_credential` | 该凭证窗口与状态清零，其他凭证不变（QPM=20 / Cap=14） | 同 | `TestOutRateReset` |
| queue 模式 | 等待 min(RetryAfter, queue_wait)，500ms 轮询，超时 429 | 同 | `TestOutRateQueueWaitQuirk`、`TestOutRateQueueTimeout` |

**已量化的怪癖**：`window_retry_ms` 只等到下一分钟边界；边界处滑动窗口仍把上一分钟按 100% 计入，
因此“整分钟窗口已满”的情况下 queue 模式必然超时并返回 429。Erlang 行为相同（`TestOutRateQueueWaitQuirk` 断言 30000ms 后超时）。
queue 模式真正有效的是“硬暂停（Retry-After）到期”：`TestOutRateQueueWaitsForPause`。

## 5. 预算 / 套餐 / 重置窗口

周期按 UTC：日 00:00、周周一、月 1 日（`lg_budget:period_start/2`）。

| 场景 | 期望 | 验证 |
| --- | --- | --- |
| 2026-09-24 15:30 的日/周/月起点 | 09-24 00:00 / 09-21（周一） / 09-01 | `TestBudgetPeriods` |
| 月终点跨年 | 2026-12-31 23:00 → 2027-01-01 | `TestBudgetPeriods` |
| 预算比较 | 0.6 + 0.5 = 1.1 ≥ 1 USD → 429，Reset=UTC 日终（基准时刻剩余 85470000ms） | `TestBudgetCheckAndAdd` |
| 用户 / Key 级联 | 同用户其他 Key 受用户月预算约束（Reset=UTC 月终） | `TestBudgetCheckAndAdd` |
| tag 预算 | 0.6 ≥ 0.5 → `tag:team-a` | `TestBudgetTags` |
| 删除预算 | 立即放行 | `TestBudgetCheckAndAdd` |
| 三周期同记 | 一笔花费同时进入日 / 周 / 月桶 | `TestBudgetCheckAndAdd` |
| 跨月同周 | 周一在 12-29 → 计入本周、不计入本月 | `TestAddSpendAtRebuild` |
| 套餐用尽 | 429 `insufficient_quota`，Retry=ResetsAt−now（测试 120000ms） | `TestQuotaExhausted` |
| 套餐无重置时刻 | 回退 60000ms（`lg_router_plan:exhausted_until/3`） | `TestQuotaExhausted` |
| 重置时刻已过 | Retry-After 收敛为 1s | `TestQuotaExhausted` |
| reserve 状态 | 不拒绝（Erlang 只降优先级） | `TestQuotaExhausted` |
| 40 天花费清扫 | 删除周期起点早于 now−40d 的计数 | `TestSweep`（路径覆盖） |

## 6. 测试与基准（本机 CI 沙箱，AMD EPYC 9Y24）

```
go vet ./...                      # 干净
go test ./admit -count=1          # ok，coverage 90.1%
go test ./admit -count=10 -cpu=1,2,4   # ok（12.6s）
go test ./admit -run '^$' -bench . -benchmem
BenchmarkAdmitUnlimited-5       ~139–184 ns/op   288 B/op   1 allocs/op
BenchmarkAdmitFullPipeline-5    ~1022–1030 ns/op 352 B/op   2 allocs/op
BenchmarkAdmitWithBudgets-5     ~237–260 ns/op   288 B/op   1 allocs/op
BenchmarkOutRateReserve-5       ~220–240 ns/op     0 B/op   0 allocs/op
```

`-race` 无法在本沙箱执行（未安装 C 编译器，且 apt 源不可达）；已用 `-count=10 -cpu=1,2,4` 压测。
本地/CI 请补跑：`CGO_ENABLED=1 go test -race ./admit -count=3`。

## 7. 主动差异（已在代码注释标注）

1. **RPM/TPM 严格不超限**：Erlang 检查与计数非原子；Go 用 64 条带锁（按作用域升序加锁）串行化。
2. **无进程监视**：Erlang 用 monitor 在请求进程崩溃时自动归还 `max_parallel` 槽位与 `lg_conc` 名额；
   Go 无法感知 goroutine 被放弃，必须由调用方 `defer g.Release(actual)`。未做 ctx 自动归还（会引入每请求 goroutine）。
3. **出站预占原子化**：`lg_out_rate` 注释承诺不超上限，但 ETS 读写存在竞态窗口；Go 用目标条带锁严格保证。
4. **两套入口顺序**：`Admit` 保持任务要求的固定顺序（并发→出站），供单管线调用；
   `AdmitBudgetLimits` + `AdmitCandidate` 复刻 Erlang 逐候选顺序（出站速率→并发），主仓网关走后者。
5. **出站计数时机**：`AdmitCandidate` 在准入时对无上限目标补记 `record`（Erlang 在真正发送前记录），
   因此 prepare 失败等“未发送”的候选也会计入 QPM；有上限时由 `allow` 预占，行为一致。

## 8. 已决策与剩余事项

已确认（2026-12，用户授权技术决策）：

1. 多候选逐候选 `Admit`，顺序 `out_rate → conc`（`AdmitCandidate`，主仓网关已接入）。
2. out-rate 整分钟窗口满保持 429 超时（不等待两分钟）。
3. 存储 miss / 读取失败 fail-open（同 Erlang `not_found`），错误记 WARN + `litegate_admit_store_errors_total{op}`。
4. Target / credential / upstream model 由调用方传入；为空时只做预算 + 限额（`Admitter.Admit` 即此路径）。
5. 主动差异（严格不超限、无进程监视、预占原子化）保留并在此文档注明。

剩余（集成层事项，不阻塞本包）：

- 预算花费依赖 USD 成本；M3 目前无计价，`AddSpend` 接口已就绪，等计价接入后调用。
- 套餐额度轮询器（`lg_plan` 的 minimax / glm 查询）不在本包，`QuotaProvider` 由集成层提供缓存状态。
- 预算重建：读取小时用量后调用 `AddSpendAt`（含跨月周）。
- `state` / `questions` 的 token 估算与 Erlang `json` 库存在 1–2 token 差异。
- `queue_limit=0` 的 Erlang 怪癖（首个排队者仍入队）已复刻，未修正。

## 9. 与主仓（`internal/gateway`）的接入

主仓 M3 `e1620f9` 的接入点：`gateway.Admitter`（请求级）与 `gateway.LimitError`。
本包按实际签名落地为 `internal/flowgateway`：

| 接入点 | 实现 | 阶段 |
| --- | --- | --- |
| `gateway.Admitter.Admit` | `flowgateway.Adapter.Admit` → `AdmitBudgetLimits` | 预算（含套餐）→ RPM/TPM/max_parallel |
| `gateway.CandidateAdmitter.AdmitCandidate`（新增可选接口） | `flowgateway.Adapter.AdmitCandidate` → `AdmitCandidate` | 出站速率 → 凭证并发（Erlang 逐候选顺序） |
| `gateway.LimitError` | `Status/Type/Message/RetryAfter` 映射自 `Rejection` | 429 / 499；`TypeFor(protocol)` |
| `release(usage)` | 请求级：`Grant.Release(Total)`；候选级：`CandidateGrant.Release` | TPM 按实际回补、槽位/名额归还 |

调用点（`internal/gateway`）：`proxy` → `Admit`；`syncProxy` / `streamProxy` 每个候选前
`AdmitCandidate`，失败且仍有候选则跳过（本地 throttle），最后一个候选失败则按 429 返回；
流式名额持有到 `pump` 结束（对应 `done/1`）。
`AdmitRequest` 增加 `Protocol` 字段（`st.format.String()`）用于错误类型映射。
存储读取错误走 `Options.OnStoreError` → WARN 日志 + `litegate_admit_store_errors_total{op}`，并 fail-open；
拒绝计数写入 `litegate_rate_limited_total{reason}`。

已知差异：`estimateTokens` 与 M3 的 `estimateTokens` 各自独立实现（M3 用于请求日志，口径一致但未合并）；
预算花费 `AddSpend` 需要 USD 成本，M3 目前无计价，因此上层暂未记录花费（接口已就绪）。
