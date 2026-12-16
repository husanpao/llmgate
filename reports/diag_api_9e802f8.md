# 线上 `:21007` `/v1` 调用失败只读诊断

时间：2026-12-16；只读，除临时 Key `golden-tmp-api-diag`（已删除）外未改任何配置/路由/凭证，未重启。

## 1. 结论

**部署与配置正常，网关本身可用。失败集中在用户 Key `test` 的超大上下文流式请求：`context.history ≈ 36.4万–37万 tokens`、42 个工具、system 2k，上游 `10.126.126.105:8003` 返回 400 或连接超时/EOF；并非新 data dir 导致配置为空，也不是 `/v1` 路由缺失。**

临时 Key 的小请求 5/5 全部 200（含非流式、流式、`/v1/models`、`/v1/messages`、长文本流式），说明 Key/鉴权/路由/凭证链路正常。

## 2. 最近 15 分钟日志（`/api/logs`，38 条）

| 状态 | 数量 | 特征 |
|---|---|---|
| 200 | 26 | 含临时 Key 小请求、大上下文偶发成功 1 次（hist 369739，12.4s） |
| **400** | **9** | 全部 `stream=true`、Key=`test`、route/model=`qwen4-35b-a3b`，`error.kind=invalid_request_error`、`message="upstream: Upstream returned HTTP 400"`、`upstream_status=400`，耗时 5.4–13.4s |
| **499** | **3** | `client_closed`；attempt 记录上游 `dial tcp 10.126.126.105:8003: i/o timeout` / `EOF` |

失败请求上下文（日志 `context`）：

| ts | history | messages | system | tools | duration |
|---|---|---|---|---|---|
| 1797404761274 | 369273 | 748 | 2055 | 42 | 5788ms |
| 1797404720625 | 367711 | 744 | 2055 | 42 | 12686ms |
| 1797404693682 | 366605 | 742 | 2055 | 42 | 13390ms |
| 1797404664678 | 364806 | 737 | 2055 | 42 | 5841ms |

`attempt_list` 均只有 1 次尝试（`attempts=1`），无重试；`affinity=hit`，`cache_read` 达 462k。日志无独立 `target` 字段，目标信息在 `attempt_list[].credential/upstream_model`。

## 3. 配置核查（未改动）

| 项 | 结果 |
|---|---|
| routes | `qwen4-35b-a3b`（enabled，target `cred_06H7SH017HG0QSXVFQT8ZTED1M` → `qwen4-35b-a3b`，rules: anthropic 走别名）；`qwen4-35b-a3b-anthropic`（enabled → `cred_06H7SH01C7618P1RNW561Z3Q60`） |
| credentials | 两个均 enabled，`base_url=http://10.126.126.105:8003/v1`，hint `...e204` |
| keys | `default`、`test` 均 enabled，`allowed_routes=all` |
| health | seppia：ok 15 / errors 6（`client`），无 cooldown；seppia-anthropic：0 调用 |

不存在“配置为空/部署到新目录”的迹象；DB 中已有 100+ 请求历史。

## 4. 临时 Key 实测（`golden-tmp-api-diag`，测后已删）

| 请求 | 状态 | 延迟 | 备注 |
|---|---|---|---|
| `GET /v1/models` | 200 | 63ms | 模型列表正常 |
| `POST /v1/chat/completions` 非流式 | 200 | 275ms | `qwen4-35b-a3b` |
| `POST /v1/chat/completions` 流式 | 200 | 159ms | 首帧正常 |
| `POST /v1/messages` | 200 | 149ms | `qwen4-35b-a3b-anthropic` |
| `POST /v1/messages` 流式 | 200 | 202ms | `message_start` 正常 |
| 长文本流式（256 tokens） | 200 | 6847ms | 完整流 |

删除 Key：200。

## 5. 根因

1. 客户端（`client=other`，Key `test`）持续发送约 **36–37 万 token 历史 + 42 个工具定义** 的流式请求；
2. 上游 `10.126.126.105:8003` 对这类请求返回 **HTTP 400**，网关按契约映射为 400 `invalid_request_error`，但未透出上游错误体，客户端只看到 `upstream: Upstream returned HTTP 400`；
3. 同时存在上游连接不稳定：`dial i/o timeout`、`EOF`，客户端提前断开时记为 499；
4. 同一超大上下文也曾成功（369739 tokens，12.4s），说明不是固定阈值，而是上游对超大请求的处理不稳定/过载。

## 6. 修复建议

**客户端（优先）**
- 截断/摘要历史（建议单请求总上下文 ≤ 模型窗口的 70%），或开启会话压缩；
- 减少常驻工具（42 个工具的 schema 已占约 14k tokens），按需加载；
- 流式请求设置合理超时，避免上游慢时主动断开产生 499。

**网关（可选改进，需排期）**
- 4xx/5xx 时把上游响应体（截断）写入 `error.upstream_body`，便于定位；
- 请求进入上游前做上下文长度预检，超限直接返回明确的 400（含 token 数），避免 5–13s 后才失败；
- 上游 EOF/timeout 归类为 502/504（目前客户端断开时记 499），便于监控区分。

**上游**
- 检查 `10.126.126.105:8003` 的稳定性与最大请求体限制（EOF/timeout 与 400 并存）。

## 7. 需要用户补充（可选）

如需进一步定位上游 400 的具体原因，请提供：
1. 失败请求的完整 body（或 `messages` 条数、是否带 `tools`/图片、`max_tokens`、`temperature`）；
2. 客户端收到的完整响应体与请求 ID；
3. 是否只在长会话（历史 >30 万 tokens）时出现。

## 8. 清理

临时 Key 已删除；未改路由/凭证/配置；未重启。
