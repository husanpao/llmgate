# dashboard-realtime `fc094fc` token 修复验收

## 1. 分支

| 项 | 结果 |
|---|---|
| bundle | `git bundle verify` 通过，`refs/heads/dashboard-realtime` = `fc094fc` |
| 合并关系 | `d166254..fc094fc` 快进 |
| 远端 | 已推 `origin/dashboard-realtime` = `fc094fc9f1a7d16502b8989deee24a57d18a4f89`，**未合 main** |

## 2. 测试

| 项 | 结果 |
|---|---|
| `go test ./...` | **全部通过** |
| `TestDashboardSessionEndKeepsEstimatedTokens` | PASS |
| `TestLiveStreamConcurrentSubscribers`（3 订阅者 + 6 worker） | PASS ×3 |
| `TestPublishedEventsDoNotShareActiveState` | PASS ×3 |
| `-race` | 本机无 cgo/gcc，未执行（同上轮说明） |

## 3. 无 usage 流：token 断言（PASS）

mock 流式返回 12 字符（`abcdefghijkl`），不返回 `usage`：

| 断言 | 实际 |
|---|---|
| 最后一个 `delta.tokens` | **3** |
| `end.tokens` | **3**（不再为 0） |
| `end.output_tokens` | **不出现** |
| `end.input_tokens` | **不出现** |
| `end.status` | 200 |
| 事件序列 | `start → first_token → delta → end` |

原始结果：`reports/session_tokens_fc094fc.json`。

## 4. P0 并发与 WS chart/session 复跑：10/10 PASS

| 检查 | 数据 |
|---|---|
| charts snapshot / delta | 61 点 / 6 点 |
| session 生命周期 | start/first_token/delta/end |
| admin/user 隔离 | 用户只见自己；admin 全量 |
| SSE 同帧 | 同 request_id 的 4 类事件 |
| 200 帧/秒限流 | 单秒 200，240 事件丢 40 |
| 背压 | 300 请求不读：`session_dropped=400`，连接保持 |

延迟：WS 投递 p50 0.8ms；TTFT 1ms；end elapsed 约 1ms（单块流）。

## 5. 清理

实例、mock、临时 Key/用户、`/tmp/lg-dash`、worktree 已清理；未改线上配置、未部署。
