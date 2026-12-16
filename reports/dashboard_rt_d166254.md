# dashboard-realtime `d166254` P0 修复验收

## 1. 分支

| 项 | 结果 |
|---|---|
| bundle | `git bundle verify` 通过，`refs/heads/dashboard-realtime` = `d166254` |
| 合并关系 | `83227ac..d166254` 快进，无冲突 |
| 远端 | 已推送 `origin/dashboard-realtime` = `d16625431ffe26d22a4a53ce00ebe658ff6bf19a`，**未合 main** |

## 2. 测试

| 项 | 结果 |
|---|---|
| `go test ./...` | **全部通过** |
| `TestPublishedEventsDoNotShareActiveState` | PASS（request_start 的 `route=r1`、`state=waiting` 在 Decision/AttemptStart 后不变） |
| `TestLiveStreamConcurrentSubscribers` | PASS，**3 admin SSE 订阅者 + 6 worker × 4 请求** |
| 并发用例重复 | 两个用例各 `-count=10`，10/10 通过 |
| `-race` | 未执行：本机无 cgo/gcc（`-race requires cgo`），以重复运行 + 确定性别名测试替代 |

## 3. WS chart/session 复验（d166254 本地实例 + mock）

**10/10 PASS**，与 83227ac 结果一致：

| 检查 | 数据 |
|---|---|
| charts snapshot | 61 点，`totals.window_s=300` |
| charts delta | 6 点/帧 |
| session 生命周期 | `start → first_token → delta×8 → end`，同 request_id |
| delta/end | `delta="part-0 "`、`end.status=200` |
| admin/user 隔离 | 用户只见自己 Key；admin 全量 |
| SSE 同帧 | 同 request_id 的 `start/first_token/delta/end` |
| 限流 | 单秒 200 帧，240 事件丢弃 40 |
| 背压 | 300 请求不读：`session_dropped=400`，连接保持 |

延迟：WS 帧投递 p50 0.8ms；TTFT 1ms；end elapsed 964ms；session 帧间隔 p50 120ms。

## 4. 遗留记录：`end.tokens=0` 仍存在

`end` 帧仍为 `tokens=0` 且无 `output_tokens`。原因是 mock 的 SSE 未返回 `usage`；真实上游流式若同样不返回 usage（OpenAI 需 `stream_options.include_usage`、Anthropic 在 `message_start/message_delta`），也会是 0。**不是本次 P0 回归**，但若前端展示 token 数，建议网关在缺失 usage 时估算兜底。

## 5. 清理

本地实例、mock、临时 Key/用户、`/tmp/lg-dash`、worktree 均已清理；未改线上配置、未部署。

原始数据：`reports/dashboard_rt_d166254.json`。
