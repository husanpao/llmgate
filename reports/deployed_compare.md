# 部署实例对比测试：Go `ddns.showserver.icu:21007` vs Erlang `litegate.showserver.icu`

> 仅做只读对比与 `golden-tmp-*` 临时资源；两个实例的现有路由/凭证/Key/设置均未修改，临时资源已清理（两实例均回到 2 路由 / 2 凭证 / 1 Key / 1 用户）。

## 1. 探活与登录

| 项目 | Go 部署 | Erlang 原版 |
|---|---|---|
| `GET /health` | 200 | 200 |
| `GET /api/version` | 200 | 200 |
| `GET /console/` | 200（664B） | 200（1031B，含 Cloudflare beacon） |
| `POST /api/auth/login` | 200 | 200 |
| `GET /api/auth/me` | 200 | 200 |
| 路由 | `qwen4-35b-a3b`、`qwen4-35b-a3b-anthropic` | 同 |

## 2. golden 97 例回放

| 实例 | PASS | FAIL | 通过率 |
|---|---|---|---|
| Go 部署 | 93 | 4 | 95.88% |
| Erlang 原版（基线自证） | 93 | 4 | 95.88% |

Go 4 例差异（均为环境/配置，不是接口契约）：

| 用例 | 差异 | 判定 |
|---|---|---|
| `admin/live_state` | `targets[].selected=null`、无 `last`，当前无 live 会话 | 环境状态 |
| `admin/sessions_page1` | `next_cursor=null`，库内无第二页 | 数据量（G14） |
| `admin/version` | `commit: dev -> 49bffaf` | 构建元数据 |
| `v1.models/list` | 模型条目 3 → 4（部署实例多 1 条别名/默认模型暴露） | 配置差异 |

Erlang 4 例差异（同一时段基线波动）：

| 用例 | 差异 | 判定 |
|---|---|---|
| `admin/sessions` | `next_cursor` null→str（会话数变化） | 数据量（G14） |
| `v1.messages/max_tokens_defaulted` | 200→400（上游要求 max_tokens） | 上游/配置波动 |
| `v1.messages/nonstream_text` | content 2→1 块、`stop_reason` end_turn→max_tokens | 上游截断 |
| `v1.responses/nonstream_thinking` | 200→502（Cloudflare） | 网络/上游瞬时 |

## 3. A–D 56 例（Go 部署）

**56/56 PASS**（55 PASS + `a7` PASS*），B/C/D 全绿，`cleanup` 无残留。原始结果 `reports/batches_deployed/`。

## 4. 管理面只读对比（18 端点，全部 200）

状态码全部一致。字段/值差异 8 处：

| 端点 | 差异 | 性质 |
|---|---|---|
| `/api/credentials` | 缺 `options.max_concurrency` | **字段缺口** |
| `/api/logs` | 每条缺 `affinity`、`affinity_prev.{credential,upstream_model,cache_read}`、`context.{input,messages,system,history,images,tools,total,tool_list[].name/tokens}`、`error.code`、`error.explain[].args.host` | **字段缺口** |
| `/api/health` | `targets[]` 缺 `concurrency.{inflight,max,queued}`、`error_kinds.network` | **字段缺口** |
| `/api/live/state` | `targets[]` 缺 `answering`、`tier`；`concurrency` 由对象变为标量 | **结构差异** |
| `/api/overview` | `usage_24h.input` 2884 vs 7689867、`output` 1032 vs 90106 | 数据量（新部署） |
| `/api/catalog/models` | `total` 10168 vs 10124 | 目录快照版本 |
| `/api/middleware` | `plugin_dir` `/home/ndk/apps/llmgate/data/plugins` vs `/data/plugins` | 部署路径 |
| `/api/settings`、`/api/routes`、`/api/keys`、`/api/usage`、`/api/store`、`/api/redact/config`、`/api/plans`、`/api/balances`、`/api/backups`、`/api/unfit` | 无差异 | — |

## 5. 前端

主文档引用的 5 个静态资源 **SHA-256 完全一致**，同一构建：

| 资源 | SHA（前 16） |
|---|---|
| `index-BrzvtYU8.js` | `5ff714a7a5be3762` |
| `rolldown-runtime-BLXQ4ufn.js` | `a48dc314a578fa82` |
| `utils-K68fU3e7.js` | `f2a3ec7d00ebfcca` |
| `index-BDi4WWQt.css` | `23f38fe9e46115f8` |
| `favicon.svg` | `a54b6c265e39f531` |

HTML 差异仅：Erlang 版多 Cloudflare beacon 脚本，Go 版无；`/console/` 登录表单渲染正常（浏览器无 console error，输入框与登录按钮存在，空表单时按钮 disabled 属正常）。

## 6. 性能（参考值，经公网代理，含上游耗时）

| 指标 | Go p50 / p95 | Erlang p50 / p95 |
|---|---|---|
| `/health` ×20 | 61 / 63 ms | 1362 / 2220 ms |
| `/api/version` ×20 | 59 / 66 ms | 1375 / 1738 ms |
| 非流式 chat ×10 | 148 / 12286 ms | 1307 / 2434 ms |
| 流式首 token ×10 | 208 / 524 ms | 1218 / 2722 ms |

说明：Go 的 chat p50 受上游就近部署影响；p95 出现一次 12.3s 离群（上游冷/排队）。流式首 token 用 curl `time_starttransfer` 近似。网络与上游噪声大，仅作参考，不据此判定。

## 7. 5xx / 超时

- Go 部署：97 与 A–D 期间无 5xx、无超时。
- Erlang 原版：`v1.responses/nonstream_thinking` 出现 1 次 502（Cloudflare），复跑未复现。
- 性能测试中 Go 有 1 次 12.3s 慢请求，非错误。

## 8. 结论

- A–D **56/56**，核心 `/v1` 与 Playground 行为对齐；
- 97 例两侧同为 93/97，差异均为环境/配置/上游噪声，无 Go 实现回归；
- 前端为同一构建；
- 需架构师补的字段缺口：`/api/credentials` 的 `options.max_concurrency`、`/api/logs` 的 affinity/context/error 明细、`/api/health` 与 `/api/live/state` 的并发字段（live_state `concurrency` 应为对象）。
