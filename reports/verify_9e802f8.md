# 9e802f8 验收：97/A–D 回归、dashboard WS/SSE、4 类字段、前端、intent

环境：`origin/main = 9e802f8`，`rerun_go.sh` 本地构建（端口 4116），上游链路指向线上 Erlang 1.7.4；临时资源全部 `golden-tmp-*` 并在 finally 清理，未修改既有配置。

## 1. golden 97 与 A–D 56

| 轮次 | PASS | FAIL | 说明 |
|---|---|---|---|
| 97 冷库（首轮） | 93 | 4 | `logs`、`logs_invalid_cursor`、`logs_page1`、`sessions_page1` 的 `next_cursor` 为 null：空库不足 2 页（G14 数据量） |
| 97 热库（播种 4 次请求 + 4 次登录后） | **97** | **0** | 分页游标正常 |
| A–D 56 | **56** | **0** | 55 PASS + `a7` PASS*；`cleanup.json` 无残留 |

## 2. Dashboard WS / SSE（10/10 PASS）

| 检查 | 结果 | 证据 |
|---|---|---|
| 无会话 WS | PASS | HTTP 401 |
| admin snapshot/delta/heartbeat | PASS | 首帧 `snapshot(scope=admin, cards)`；delta 间隔 p50 **1000ms**、p95 **1001ms**；收到 `heartbeat` |
| 普通用户作用域 | PASS | A 的 snapshot 仅含 `golden-tmp-dash-route-a`，B 仅含 `-b`；`scope=user` |
| 单用户 10 连接 | PASS | 第 11 个连接 429 |
| 100 全局连接 | PASS（单测） | `TestGlobalConnectionLimit` 通过；常量 `maxConns=100`（未做 100 条 E2E，需 10 用户） |
| 慢客户端丢弃 | PASS | 不读 + 8000 次 resync，队列满后连接关闭，读到 `dropped=1` |
| SSE 回退 | PASS | `/api/dashboard/stream` 返回 `event: snapshot` 与 `event: delta` |

## 3. 4 类字段（4/4 PASS）

| 字段 | 结果 | 证据 |
|---|---|---|
| credentials `options.max_concurrency` | PASS | 临时凭证设置 2 后原样返回 `{"max_concurrency":2}` |
| logs `affinity` / `affinity_prev` / `context` / `error.code` / `explain` | PASS | 完成请求含 affinity、affinity_prev（第二次同 route）、context.{input,messages,system,total}；上游 404 错误含 `error.code`；网络错误含 `explain.econnrefused` |
| health `targets[].concurrency` + `error_kinds.network` | PASS | `{"inflight":0,"max":2,"queued":0}`；网络错误后 `error_kinds={"network":2}` |
| live_state `answering` / `tier` / `concurrency` 对象 | PASS | `?route=golden-tmp-live-route` 返回 `answering=0`、`tier=hot`、`concurrency={inflight,max,queued}` |

## 4. 前端

- `npm ci` + `npm run build`：**PASS**（Node 22，package engines 要求 26，仅 EBADENGINE 警告；产物 `index-Q8_uOuHt.js`）。
- 浏览器（headless Chrome + CDP）登录控制台：**PASS**，`ws_opened=true`、收到 `snapshot`/`delta`、仪表文本渲染，截图 `reports/console_9e802f8.png`。
- WS 阻断（模拟握手失败 3 次）：**PASS**，自动降级到 `EventSource('/api/dashboard/stream')`，页面仍渲染仪表。

## 5. intent

`go test ./internal/routing ./internal/classifier ./internal/gateway ./internal/dashboard ./internal/server` 全部 **ok**。

确定性 E2E：临时 classifier 路由（mock 固定回答 `1`）+ 主路由 `options.rules=[{use:alt, when:{intent:"billing"}}]`，请求 “I need a refund…” 返回 `model=alt-model`，**when.intent 路由生效 PASS**。

## 6. 性能（本地，参考）

| 指标 | p50 / p95 |
|---|---|
| `/health` ×20 | 0 / 0 ms（本机回环） |
| `/api/version` ×20 | 0 / 0 ms |
| 非流式 chat ×10 | 630 / 7421 ms |
| 流式首 token ×10 | 622 / 1133 ms |
| WS delta 间隔 | 1000 / 1001 ms |

chat p95 含 1 次上游离群；网络与上游噪声大，仅参考。

## 7. 5xx / 超时

主链路无 5xx、无超时；临时故障路由按预期返回 502/404（用于字段与错误日志验证），非缺陷。

## 8. 清理

本地实例已停止、`/tmp/lg-ws` 与 mock/Chrome 进程已清理；本地与线上均无 `golden-tmp-*` 资源，线上链路 Key 已删除。
