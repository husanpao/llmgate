# M7 `e3fce39` 验收：响应缓存 / OTLP / 97 回归

## 1. 结论

| 项目 | 结果 |
|---|---|
| 响应缓存行为（含重启持久化） | **13/13 PASS** |
| OTLP 导出行为 | **7/7 PASS**（本机 OTLP/HTTP JSON 接收器） |
| golden 97 例（冷库 / 热库） | **97/97 / 97/97** |
| 迁移版本 | `PRAGMA user_version = 3`，`response_cache` 表存在 |
| A–D 批次（M7 复跑） | 51/56（与 M6 相同，5 个已上报差异未修） |

**最终结论：PASS**（缓存与 OTLP 达标、97 回归全绿、迁移到 3；遗留 A–D 的 5 项差异仍待架构师处理）。

## 2. 缓存（`collector/cache_checks.py`）

方法：本地确定性 mock 上游（`collector/mock_upstream.py`）+ 临时路由 `golden-tmp-cache*`，
以行为断言校验（命中/回源/头/字节一致/TTL/错误/embeddings），完成后清理。

| 检查 | 结果 | 证据 |
|---|---|---|
| 首次未命中 | PASS | 无 `x-litegate-cache` |
| 二次命中 | PASS | `x-litegate-cache: hit`，响应体与首次逐字节相同（297B） |
| `Cache-Control: no-cache` | PASS | 绕过缓存，不回填破坏 |
| `Cache-Control: no-store` | PASS | 同上 |
| 流式请求不缓存 | PASS | 两次 stream 均无 hit；随后同 body 非流式仍 miss |
| TTL 过期 | PASS | ttl=1s，2.2s 后再请求 miss |
| 上游 5xx 不缓存 | PASS | 两次均 502，无 hit |
| embeddings 缓存 | PASS | 二次命中且字节一致 |
| 缓存指标 | PASS | `litegate_cache_requests_total{result="hit"}` |
| 重启后仍命中 | PASS | 停实例→同数据目录重启→同 body 命中 |

原始结果：`reports/cache_go_m7.json`、`reports/cache_restart_m7.json`。

## 3. OTLP（`collector/otlp_checks.py`）

本机实现 OTLP/HTTP JSON 接收器（`/v1/traces`、`/v1/metrics`），验证线路契约与开关语义：

| 检查 | 结果 | 证据 |
|---|---|---|
| 默认关闭不外发 | PASS | 2 次请求，collector 收到 0 |
| 每请求 trace | PASS | 3 次请求 → 3 个 `litegate.request` span |
| attempt span | PASS | 3 个 `litegate.attempt` |
| Langfuse/GenAI 属性 | PASS | parent 有 `langfuse.trace.name`，attempt 有 `gen_ai.request.model`/`gen_ai.system` |
| 周期 metrics | PASS | interval=500ms 收到 `/v1/metrics` |
| collector 500 不影响请求 | PASS | collector 返回 500，客户端仍 200 |
| 关闭后停止导出 | PASS | 关闭后 0 上报 |

**限制（非 SKIP）**：环境内无 otelcol/Langfuse 实例与凭据，线上 Erlang 也无法回连本机 collector，
因此未做 Langfuse UI 端到端校验；已按 OTLP/HTTP JSON 契约校验 payload 结构与属性。

## 4. golden 97 回归

| 轮次 | PASS | FAIL | 接口不可用 |
|---|---|---|---|
| 冷库 | 97 | 0 | 0 |
| 热库 | 97 | 0 | 0 |

结果：`reports/replay_go_m7_cold.json`、`reports/replay_go_m7.json`。

## 5. A–D 复跑（M7）

A 7/10、B 8/8、C 20/20、D 16/18，合计 **51/56**，与 M6 完全一致；5 个差异未变：
`a1` 缺 Key 文案、`a6` error.type、`a7` 坏 SDP（Erlang 500 空体 vs Go 400）、
`d6` from-provider 不支持 zhipuai、`d13` budgets 响应结构。详见 `reports/batches_ad_m6.md`。

## 6. 复现

```sh
python3 collector/mock_upstream.py &                    # 18091
python3 collector/cache_checks.py --base http://127.0.0.1:4113 \
  --password ... --embeddings --keep --out reports/cache_go_m7.json
# 重启 Go 后
python3 collector/cache_checks.py --base http://127.0.0.1:4113 --password ... \
  --hit-only --out reports/cache_restart_m7.json
python3 collector/otlp_checks.py --base http://127.0.0.1:4113 --password ... \
  --out reports/otlp_go_m7.json
python3 collector/replay.py --base http://127.0.0.1:4113 --golden golden --key ... \
  --admin-pass ...
```
