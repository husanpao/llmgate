# dashboard-realtime `83227ac` 验收报告

## 1. 交付与分支

| 项 | 结果 |
|---|---|
| bundle 校验 | `git bundle verify` 通过；包含 `refs/heads/dashboard-realtime` = `83227ac` |
| 本地分支 | `dashboard-realtime` @ `83227ac`（`feat(dashboard): chart series and realtime session stream`） |
| 远端 | 已推送 `origin/dashboard-realtime` = `83227ac97212791c25b6ab34fed14217be0cc27b`，**未合入 main** |
| `go test ./...` | **全部通过**（routing/classifier/gateway/dashboard/server/store 等；本机 HOME 不可写，使用 `GOCACHE=/tmp/gocache GOMODCACHE=/tmp/gomod`） |

## 2. 本地实测环境

- 二进制：分支 `83227ac` 本地构建，`127.0.0.1:4117`，空库初始化 admin；
- 上游：确定性 mock（`127.0.0.1:18091`），流式模型 `stream-slow` 每 120ms 发一个 chunk，共 8 段；
- 种子：2 条路由（`qwen4-35b-a3b`、`qwen4-35b-a3b-anthropic`）、admin Key、普通用户 `golden-tmp-rt-user` 及其 Key；
- 未触碰线上配置/数据，未部署；临时 Key/用户已删除，实例与 mock 已停止。

## 3. 结果：10/10 PASS

| 检查 | 结果 | 关键数据 |
|---|---|---|
| WS 连接 | PASS | 101 |
| `charts` snapshot | PASS | `window_s=60`、**61 个点**、`totals.window_s=300`，字段含 requests/tokens/errors/p50/p95/cache_hits/concurrency/streams |
| session 生命周期 | PASS | `start → first_token → delta×8 → end`，同一 `request_id` |
| delta 文本 / end 状态 | PASS | `delta="part-0 "`，`end.status=200` |
| `charts` delta 帧 | PASS | 每帧 6 个点（当前秒+前 5 秒），requests>0 |
| 普通用户连接 | PASS | 101，`scope=user` |
| admin/user 隔离 | PASS | 用户只收到自己 Key 的 1 个 request_id；admin 同时收到该请求；session.key 仅为 `golden-tmp-rt-user` |
| SSE 同帧 | PASS | `/api/dashboard/stream` 收到同一 `request_id` 的 `start/first_token/delta/end`，帧结构一致 |
| 200 帧/秒限流 | PASS | 单秒最多 **200** 帧，240 个事件中丢弃 **40**（`session_dropped=40`） |
| 背压/丢帧 | PASS | 300 个请求、不读连接：`session_dropped=400`，连接保持打开（未断开），读回 210 帧 |

## 4. 帧示例

`session.start`：

```json
{"event":"start","request_id":"fff99d4215e465b500000528",
 "model":"qwen4-35b-a3b","route":"qwen4-35b-a3b","key":"golden-tmp-rt-admin",
 "status":0,"stream":true,"ttft_ms":0,"tokens":0,"elapsed_ms":0,"delta":""}
```

`session.first_token`（mock 首块极快，ttft=1ms）：

```json
{"event":"first_token","request_id":"fff99d4215e465b500000528",
 "status":200,"stream":true,"ttft_ms":1,"tokens":0,"elapsed_ms":1,"delta":""}
```

`session.delta`：

```json
{"event":"delta","request_id":"fff99d4215e465b500000528",
 "status":200,"stream":true,"ttft_ms":0,"tokens":1,"elapsed_ms":2,"delta":"part-0 "}
```

`session.end`：

```json
{"event":"end","request_id":"fff99d4215e465b500000528",
 "status":200,"stream":true,"ttft_ms":1,"tokens":0,"elapsed_ms":964,"delta":""}
```

`charts.series` 点：

```json
{"ts":1797417692000,"requests":300,"tokens":0,"errors":0,"error_rate":0,
 "cost_usd":0,"p50_ms":250,"p95_ms":250,"cache_hits":0,"cache_read_tokens":0,
 "concurrency":0,"streams":0}
```

## 5. 延迟与性能

| 指标 | 值 | 说明 |
|---|---|---|
| WS 帧投递延迟 p50 | **0.8 ms** | 帧 `ts` 到客户端收到 |
| TTFT（session） | **1 ms** | mock 首块无延迟 |
| end elapsed | **964 ms** | 8 段 ×120ms |
| session 帧间隔 p50 | **120 ms** | 与 mock 出块间隔一致，符合 ≥100ms 合并 |
| 限流 | 200 帧/秒/连接 | 超额计入 `session_dropped` |
| 背压 | 400 帧丢弃、连接不断 | 队列满丢弃会话帧，慢连接不被逐出 |

## 6. 观察（非失败，需架构师确认）

- mock 的 SSE 未返回 `usage`，因此 `end` 帧 `tokens=0`、无 `output_tokens`；真实上游若流式不返回 usage（OpenAI 需 `stream_options.include_usage`、Anthropic 在 `message_start/message_delta`），`end` 的 tokens 也会是 0。若前端需要展示 token 数，建议网关在缺失 usage 时用估算值兜底。
- `delta` 文本按 256 runes 截断、单请求累计 4096 runes 上限已按文档实现；本次短文本未触发截断。

## 7. 复跑

```bash
cd /workspace/go-main && git fetch <bundle> dashboard-realtime:dashboard-realtime
git worktree add /tmp/go-ws dashboard-realtime
cd /tmp/go-ws && GOCACHE=/tmp/gocache GOMODCACHE=/tmp/gomod go test ./...
# 本地实例 + mock 后：
python3 collector/dashboard_rt_checks.py
```

原始结果：`reports/dashboard_rt_83227ac.json`；脚本：`scripts/golden-baseline/dashboard_rt_checks.py`。
