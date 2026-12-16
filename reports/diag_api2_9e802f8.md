# 线上 `:21007` 最近 30 分钟 4xx/5xx 复核 + 请求形状复现

只读；仅临时 Key `golden-tmp-shape`（已删除），未改配置/路由/凭证，未重启。

## 1. 30 分钟总览（66 条）

| 状态 | 数量 |
|---|---|
| 200 | 38 |
| **400** | **15** |
| **499** | **13** |
| 401/403/404/429/502/504 | 0 |

全部失败均为 `stream=true`、`client=other`，模型为 `qwen4-35b-a3b` / 别名 `seppia/Qwen4-35B-A3B`，Key 为 `test`、`localdeepseek`。

## 2. 关键样本：小 history 也会挂，但 tools+system 很大

| ts | 状态 | 模型 | Key | history | tools（数量/ tokens） | system | total | 错误 |
|---|---|---|---|---|---|---|---|---|
| 1797406077364 | **400** | seppia/Qwen4-35B-A3B | localdeepseek | **2373** | **100 / 52404** | 7329 | **99579** | upstream HTTP 400 |
| 1797406043367 | **200** | seppia/Qwen4-35B-A3B | localdeepseek | 2022 | 100 / 52404 | 7329 | **99281** | — |

**同样约 9.9 万 tokens 的请求，2 分钟前成功、后一次 400**，说明不是固定上下文阈值，而是上游对超大请求处理不稳定。

其他 400 样本：

| history | tools/tokens | total | 模型/Key |
|---|---|---|---|
| 176120–179666 | 100 / 52404 | 276560–277513 | seppia 别名 / localdeepseek |
| 364806–374804 | 42 / 10914 | 378492–388128 | qwen4-35b-a3b / test |
| 374131 | 0 | 377687 | qwen4-35b-a3b / test |

共同点：**总共约 10 万–39 万 tokens**（history + tools + system），全部流式。

## 3. 499（13 条）

`error.kind=client_closed`，`attempt_list` 中上游为：

- `dial tcp 10.126.126.105:8003: i/o timeout`
- `EOF`
- `readfrom ...: write tcp ...: use of closed network connection`

即客户端在等待上游时主动断开，网关记为 499；不是网关主动拒绝。

## 4. 临时 Key 复现常见客户端形状（7/7 200）

| 形状 | 状态 | 延迟 | 上下文总量 |
|---|---|---|---|
| `/v1/responses` 非流式 | 200 | 318ms | 6 |
| `/v1/responses` 流式 | 200 | 185ms | 6 |
| chat + 42 tools 非流式 | 200 | 362ms | 3359 |
| chat + 42 tools 流式 | 200 | 201ms | 3359 |
| `/v1/messages` + 42 tools（anthropic 路由） | 200 | 361ms | 3062 |
| chat + **100 个重型 tools** 流式 | 200 | 1759ms | **32199** |
| chat 流式 + max_tokens=64 + temperature=0.7 | 200 | 202ms | 6 |

`/v1/responses`、tools、stream、max_tokens、temperature 均正常；100 工具 3.2 万 tokens 也成功。失败出现在总量接近 10 万 token 且上游不稳定时。

## 5. 根因

1. “上下文很少”只指 `history` 小；实际 **tools 占 5.2 万 tokens、system 7.3k，总量约 9.96 万 tokens**；
2. 上游 `10.126.126.105:8003` 对约 10 万–39 万 token 的流式请求会间歇性返回 400，并伴随 EOF/连接超时；
3. 网关按契约把上游 400 映射为 `invalid_request_error`，但不透出上游错误体；
4. 同规模请求存在成功样本，排除“固定窗口/路由配置错误”。

## 6. 建议

- 客户端：把 tools 按需加载（100 个工具 5.2 万 tokens 已占大半预算），并限制 history+system+tools 总量（建议 ≤ 模型窗口 70%）。
- 网关：4xx/5xx 记录截断后的 `error.upstream_body`；请求前做 token 预算预检，超限快速返回明确 400；上游 EOF/timeout 归 502/504 而不是等客户端断开记 499。
- 上游：排查 `10.126.126.105:8003` 对 ~100k tokens 请求的处理与连接稳定性。

## 7. 需要用户补充

如用户遇到的失败不在上述样本中（更早或未入日志），请提供**请求 ID（`chatcmpl-*`/响应头）或完整响应体**，以及模型名与是否带 tools，我可按 ID 继续定位。

## 8. 清理

临时 Key 已删除；当前 Key 仅 `default`、`test`、`localdeepseek`；未改任何配置。
