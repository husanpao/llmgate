# LiteGate 黄金基线（Go 重写回归用）

不依赖 M0 代码进度，直接对**线上已验证的 Erlang 实现（1.7.4）**采集请求/响应快照，
作为 Go 重写 1:1 对照的可执行基准。不修改 litegate 源码，不修改线上配置/数据。

## 1. 目录

```text
golden-baseline/
├── collector/              采集与回归脚本（Python 3.13，仅标准库）
│   ├── cases.py            用例矩阵（端点 × 场景），唯一需要改的文件
│   ├── httpc.py            最小 HTTP 客户端（支持 HTTPS 代理 / SSE 分块读取 / TTFT）
│   ├── normalize.py        归一化与契约抽取（id/时间/token 置位、SSE 帧解析、指标解析）
│   ├── record.py           录制：写 golden/
│   ├── verify.py           离线自检：目录完整性 / 归一化可复现 / 无密钥泄漏
│   ├── replay.py           回放比对：对任意目标（Go 实例）产出 PASS/FAIL/ERROR
│   ├── protocol_probe.py   协议取证：字段顺序 / 浮点写法 / 工具参数键序
│   ├── openapi_diff.py     OpenAPI 语义 diff（路径/方法/schema/示例/错误码）
│   ├── capture_stream_error.py  并发扰动法构造 SSE `event: error`（见 known_gap G1）
│   └── make_report.py      生成覆盖率报告
├── golden/                 采集产物（97 个用例目录 + index.json）
│   └── <group>/<case>/
│       ├── request.json            请求（body 逐字节还原，回放原样发送）
│       ├── response.meta.json      状态码 / 全部响应头 / 时延 / TTFT
│       ├── response.raw.body       原始字节（SSE 即原始帧流）
│       ├── response.body.json      解析后的 JSON（人类可读）
│       ├── sse.raw.txt / sse.frames.jsonl   SSE 原始帧 / 逐帧结构
│       ├── normalized.body.json    归一化后（id/时间/token/文本占位）
│       ├── contract.json           结构契约（status、shape、sse 事件序列、metrics 顺序）
│       └── page2.*                 分页用例的第二页
├── contracts/protocol.json 协议层规则 + known_gap（含证据文件路径）
├── reports/                coverage.md / openapi_diff.md / protocol_findings.md / replay_*.json
└── raw/                    线上 OpenAPI 快照、探测原始输出
```

## 2. 运行

```sh
cd golden-baseline

# 线上环境（推荐；upstream 为环境内自建模型，无需真实厂商 Key）
export LITEGATE_BASE=https://litegate.showserver.icu
export LITEGATE_KEY=lgk-...            # 用管理员在控制台创建的临时 Key
export LITEGATE_ADMIN_USER=admin
export LITEGATE_ADMIN_PASS=...
export LITEGATE_ROUTE=qwen4-35b-a3b            # OpenAI 协议上游路由
export LITEGATE_ROUTE_ANTHROPIC=qwen4-35b-a3b-anthropic  # Anthropic 协议上游路由

# 1) 录制（约 5 分钟；上游并发为 1，串行执行）
python3 collector/record.py --out golden

# 2) 离线自检（不联网）
python3 collector/verify.py golden

# 3) 回放比对（对 Go 实例或原实现）
python3 collector/replay.py --base http://127.0.0.1:4000 --golden golden --out reports

# 4) 报告
python3 collector/openapi_diff.py \
  --base-file ../repo-src/apps/lg_web/priv/openapi.json \
  --head-file raw/openapi_live_zh.json --out reports --label openapi_zh
python3 collector/protocol_probe.py golden reports
python3 collector/make_report.py
```

增量录制（只跑指定用例并合并 index）：

```sh
python3 collector/record.py --out golden --append --ids "native_stream_text,logs_page1"
python3 collector/record.py --out golden --only v1.chat      # 按 group 过滤
```

> 出网若需代理：`httpc.py` 自动读取 `HTTPS_PROXY` / `NO_PROXY`，并强制 IPv4
> （本机 IPv6 不通，直连会 `ENETUNREACH`）。

## 3. 判定口径

| 结果 | 含义 |
|---|---|
| PASS | 状态码、content-type、归一化结构（或 SSE 事件序列/键集、指标序列）全部一致 |
| FAIL | 结构与契约不符 —— 真实缺陷 |
| ERROR | 传输层不可达/超时 —— **接口不可用**，与 FAIL 分开统计 |
| PASS* | 命中已知双分支契约（仅 3 个"流式上游错误"用例，另一分支同样断言错误载荷） |

不使用 SKIP。用例若在当前环境无法成立（如上游不支持 embeddings），
会以"接口不可用"单独列出，不记为通过。

归一化只消除天然漂移：id、时间戳、token 计数、时延、模型自由文本（保留长度与 sha1 指纹）。
结构、字段名、字段顺序、null 位置、枚举值、错误文案一律不放松。

## 4. Go 回归怎么用

先用原实现证明"这套断言对正确实现是通过的"，再把同一套断言指向 Go 实例：

```sh
# 基线自证（Erlang 1.7.4）
python3 collector/replay.py --base https://litegate.showserver.icu --golden golden --out reports

# Go 实例（模型名不同时用 --model-override 覆盖请求体里的 model）
python3 collector/replay.py --base http://127.0.0.1:4000 --golden golden --out reports \
    --model-override qwen4-35b-a3b
```

逐字节 / 逐字段比对分三层：

| 层 | 位置 | 用途 |
|---|---|---|
| 字节 | `response.raw.body`、`sse.raw.txt` | 人工/工具对照，含字段顺序与浮点写法 |
| 字段 | `response.body.json`、`sse.frames.jsonl` | 逐帧 JSON 结构 |
| 契约 | `contract.json` | 自动化断言（状态码、shape、事件序列、tool_contract、metrics 顺序） |

1. 读 `golden/index.json` 拿用例清单；每个用例目录含 `request.json` + `contract.json`。
2. 按 `request.json` 原样发请求（`body` 是逐字节还原的字符串）。
3. 断言顺序：
   - `contract.status`（含 `status_alts`）；
   - `contract.content_type`；
   - `tool_contract`（工具用例：工具名 + 参数键集合，忽略思考块数量波动）；
   - `strict`：`normalized.body.json` 逐字段相等；
   - `shape`：`contract.shape`（路径→类型）相等；
   - `envelope`：根级键集合 + 标量类型（管理端可变数据）；
   - `sse`：`has_done`、`distinct_events`、`data_type_values`、`delta_keys`、
     `first_event`/`last_event`、`per_event_top_keys`（**帧数不比对**，随出词速度变化）；
   - `metrics`：`decl_order` + 序列键集合 + 类型（家族增删记为告警，见 G11）。
4. 字节级字段顺序参考 `reports/protocol_findings.md`（`>32` 键对象为 Erlang 哈希序，
   Go 侧只能做顺序无关比对，见 known_gap G4）。

## 5. 管理面写场景（M2）

```sh
python3 collector/m2_admin_write.py --base https://litegate.showserver.icu \
    --user admin --password "$LITEGATE_ADMIN_PASS"
```

29 个步骤写 `golden/admin.write/`，全部使用 `golden-tmp-*` 临时资源，
`finally` 中解除回退引用并删除，最后校验无残留（`cleanup.json`）。
覆盖：路由/凭证 CRUD、缺字段与非法字段、重名、别名冲突与去重、
options 深校验、自回退、双向回退、被引用删除、幂等删除、中英文错误文案。

## 6. 环境限制与缺口

- 本沙箱内**没有可运行的 Go 实例**（`/workspace` 下无 `go.mod`、无监听端口的网关进程），
  因此"对 Go 实例跑一遍"未执行；`replay.py --base` 已就绪，拿到实例地址即可复跑。
- `/v1` 请求级的**路由/回退/冷却**未做端到端采集（需临时路由 + 诱发的上游故障），
  管理面语义已在 M2 覆盖，见 known_gap G13。
- 其余缺口见 `contracts/protocol.json` 的 `known_gaps`（G1–G13）与 `reports/coverage.md`。

## 7. 数据规模

- 用例：97（非流式 24 / 流式 15 / 工具 11 / 思考 4 / 错误 20 / 协议专项 11 …），另加 29 个管理写步骤
- 端点：46 个 path（网关 11/13，管理 30/72）
- OpenAPI：85 path / 108 operation，与仓库版本**字节一致**（sha256 `bde1ea1d…`）
- 自证：对原 Erlang 实现回放 **97/97 PASS（100%）**，接口不可用 0
- 协议规则 16 条（`contracts/protocol.json`），已知缺口 13 条（G1–G13）
- 详见 `reports/coverage.md`

## 8. Go 实例回放结果（2026-12-15）

目标：`https://github.com/husanpao/llmgate` @ `e1620f9`（M3），本机 `127.0.0.1:4100`，
上游为该实例的两个凭证分别指向线上 LiteGate 测试路由（OpenAI 协议 `/v1`、Anthropic 协议根地址）。

| 指标 | 数值 |
|---|---|
| 用例 | 97 |
| PASS | **66**（68.04%） |
| FAIL | 31 |
| 接口不可用 | 0 |

失败归类：

| 类别 | 数量 | 说明 |
|---|---|---|
| 未实现（501 `Endpoint not implemented yet`） | 22 | 管理面 endpoints（alerts/backups/limits/plans/balances/catalog/health/live/middleware/unfit/redact/route capabilities）、`/v1/messages/count_tokens`、四个 `v1.unsupported` 端点 |
| 字段集不一致 | 6 | `/v1/messages` 响应多出 `usage.cache_creation_input_tokens`；`admin/overview` 缺 `catalog_sync`；`admin/store` 缺 `cleanup` |
| 其他值差异 | 3 | `admin/route_detail` 缺 `options.rules`；`admin/sessions` 的 `next_cursor` 为 null；Anthropic 上游错误文案少了 `, code 400` 段 |

已全部通过的链路：`/v1/chat/completions`（非流式/流式/工具/思考/多键工具/错误）、
`/v1/responses`（非流式/流式/工具/浮点/元数据键序）、`/v1/models`、`/health`、鉴权 401、
两套错误信封、跨协议转换与 `[DONE]` 位置、同协议透传、管理面 routes/keys/credentials/logs/settings。

详见 `reports/go_replay.md`。

## 9. M4 回放（`d1aa458`，2026-12-15）

### 9.1 启动阻断：M4 HEAD 无法启动（P0）

`d1aa458` 上 `cmd/litegate/main.go:115` 直接同步调用 `catalogSvc.Start(ctx)`，
而 `internal/catalog/sync.go:78` 的 `Start` 是无限循环（`catalog_sync_interval_ms=0` 时每 60s 轮询），
主 goroutine 永不返回 → 迁移执行完就卡住，HTTP 端口一直未监听：

```
goroutine 1 [select]:
github.com/husanpao/llmgate/internal/catalog.(*Service).Start(...) internal/catalog/sync.go:78
main.run()                                                       cmd/litegate/main.go:115
```

复现：任意数据目录启动 M4 二进制，`/health` 永远连不上，日志停在 `applied database migration`。
`plansSvc.Start` / `balanceSvc.Start` 内部自带 `go func()`，不受影响；仅 catalog 这一处漏了 `go`。

为继续取数，本次回放使用**本地临时 patch**（`main.go:115` 改为 `go catalogSvc.Start(ctx)`），
该改动**未提交**；仓库分支内容与 `d1aa458` 一致。给作者的建议修法即这一行。

### 9.2 回放结果

| 目标 | PASS | FAIL | 接口不可用 | 通过率 |
|---|---|---|---|---|
| Erlang 1.7.4（基线自证） | 97 | 0 | 0 | 100% |
| Go `e1620f9`（M3） | 66 | 31 | 0 | 68.04% |
| **Go `d1aa458`（M4）** | **74** | **23** | 0 | **76.29%** |
| 管理写场景（29 步断言） | 29 | 0 | — | 100% |

M3 → M4：**新增通过 8 例，新增失败 0 例**。

新增通过：`admin/limits`、`admin/budgets`、`admin/balances`、`admin/plans`、
`admin/catalog_models`、`admin/catalog_providers`、`admin/overview`、`admin/route_capabilities`。

剩余 23 例失败归类：

| 类别 | 数量 | 用例 |
|---|---|---|
| 未实现 501 | 14 | `admin/alerts_channels`、`alerts_history`、`alerts_rules`、`backups`、`health`、`middleware`、`redact_config`、`redact_types`、`unfit`；`v1.misc/count_tokens`；`v1.unsupported` 4 个 |
| 字段集不一致 | 6 | `/v1/messages` 4 例多出 `usage.cache_creation_input_tokens`；`admin/store` 缺 `cleanup`；`admin/live_state` 多出 `last` 且缺 `object_keys` |
| 其他值差异 | 3 | `admin/route_detail` 缺 `options.rules`；`admin/sessions` 的 `next_cursor` 为 null；`v1.messages/stream_upstream_error` 错误文案后缀 `, code 400` 不一致 |

说明：
- `v1.unsupported` 4 例在 Erlang 是**透传上游**（得到上游 404），M4 改为直接 501 —— 行为契约变化，需对齐。
  2026-12-15 决策：**保持 golden 判定 FAIL 不放宽**，Go 侧恢复上游透传；`/v1/messages/count_tokens` 按 Erlang 实现补齐。
- 首次 M4 回放出现 38/97 全部 `/v1` 401，原因是上一轮清理时撤销了上游测试 Key（`kind=auth` 上游 401 被映射为客户端 401），非代码缺陷；换新 Key 后复跑得到 74/97。

详见 `reports/go_replay_m4.md`。

## 10. M5 回放（`d214754`，2026-12-15）

### 10.1 启动修复验证

`29190e5` 把 `cmd/litegate/main.go:115` 改为 `go catalogSvc.Start(ctx)`，P0 解除：

| 检查 | 结果 |
|---|---|
| 原样构建 `origin/main`（无任何 patch） | 成功 |
| `/health` 首次 200 | 启动后 ~3s |
| `/health` 响应与 golden 比对 | PASS |

`rerun_go.sh` 预检已同步修正两点：改为检查 `git show origin/main:cmd/litegate/main.go`（不再读旧工作区），
以及把 replay 返回 1（存在 FAIL）视为正常结果而非执行错误。

### 10.2 回放结果

| 目标 | PASS | FAIL | 通过率 |
|---|---|---|---|
| Erlang 1.7.4（自证） | 97 | 0 | 100% |
| Go M3 `e1620f9` | 66 | 31 | 68.04% |
| Go M4 `d1aa458` | 74 | 23 | 76.29% |
| **Go M5 `d214754`** | **93** | **4** | **95.88%** |
| 管理写 29 步 | 29 | 0 | 100% |

M4 → M5：**新增通过 20 例，新出现失败 1 例**。

新增通过：`admin/alerts_channels`、`alerts_history`、`alerts_rules`、`backups`、`health`、`live_state`、
`middleware`、`redact_config`、`redact_types`、`store`、`unfit`，`v1.messages` 4 例（`cache_creation_input_tokens`
已移除），`v1.misc/count_tokens`，`v1.unsupported` 4 例（已恢复上游透传，返回上游 404）。

### 10.3 剩余 4 例差异

| 用例 | golden | `d214754` | 影响 |
|---|---|---|---|
| `admin/route_detail` | `options.rules` 为数组（含 `use` / `when.client`） | `options.rules` 缺失（null） | 路由规则不可见，控制台无法展示/编辑规则 |
| `admin/sessions_page1` | `next_cursor` 为字符串 | `null` | 分页游标未返回，翻页失效 |
| `v1.messages/stream_upstream_error` | `"upstream: 'temperature' must be in [0.0, 2.0] (HTTP 400)"` | 末尾多 `, code 400` | 同协议错误文案不一致 |
| `v1.responses/stream_upstream_error`（M5 新增） | `error.code`、`error.param` 为 null | `code` 为 int、`param` 为 str | 错误信封多出字段，客户端可能误读 |

`v1.responses/stream_upstream_error` 是 M5 引入的**新差异**，此前 M4 为 PASS，需回归确认是否为 `ops.go` 错误渲染路径改动所致。

详见 `reports/go_replay_d214754.md`。

## 11. M5 复查（`fca2a31` + golden 配置 import，2026-12-15）

### 11.1 复跑前置：用 golden 导出做 `mode=replace` 导入

按指示，先把线上 Erlang 的配置导出并导入 Go 实例（新数据目录 `/tmp/lg-golden`）：

```sh
# 导出（线上 Erlang）
POST /api/config/export  {"passphrase": "<P>"}
# 导入（Go）
POST /api/config/import  {"data": <导出文档>, "passphrase": "<P>", "mode": "replace"}
```

导入文档自带 `options.rules`、别名、users、settings。导入后必须修两处，否则环境不可用：

1. 导出的凭证 `base_url` 是内网地址 `http://upstream.internal:8003/v1`，本环境不可达 →
   `PUT /api/credentials/{id}` 改为公网测试路由（openai 协议 `/v1`、anthropic 协议根地址）
2. 导入后 api_keys 被替换为线上 `default`（明文不可得）→ 重新 `POST /api/keys` 生成本地网关 Key

**这一步很关键**：旧种子路由 `options` 为空，导致 `admin/route_detail` 一直 FAIL；导入后
`qwen4-35b-a3b.options.rules = [{use:"qwen4-35b-a3b-anthropic", when:{client:["anthropic"]}}]`，
`route_detail` 转为 PASS，证实架构师的判断正确 —— 那是种子数据缺失，不是代码缺陷。

### 11.2 结果

| 轮次 | PASS | FAIL | 通过率 | 说明 |
|---|---|---|---|---|
| 冷库首轮 | 91 | 6 | 93.81% | 4 例游标因库内行数不足返回 null；1 例上游模型抖动 |
| **热库复跑（两次一致）** | **96** | **1** | **98.97%** | 作为本轮结论 |
| 管理写 29 步 | 29 | 0 | 100% | 导入后的配置下同样全绿 |

差异收敛轨迹：M3 66 → M4 74 → M5 93 → **M5 复查 96（98.97%）**。

本轮解决的 4 例：`admin/route_detail`（导入修复）、`admin/sessions_page1`、`v1.responses/stream_upstream_error`、
`v1.messages/stream_upstream_error`。

### 11.3 唯一剩余差异：`v1.messages/max_tokens_defaulted`

```
golden(Erlang): 200，max_tokens 缺省时自动补默认值
fca2a31       : 400 {"error":{"message":"upstream: 'max_tokens' is required (HTTP 400)","type":"invalid_request_error"}}
```

这是**真实缺陷**，此前被种子路由掩盖：种子路由无 rules 时 anthropic 客户端走 OpenAI 凭证（`max_tokens` 可缺省），
导入 golden 配置后按规则走 `qwen4-35b-a3b-anthropic` 原生透传，上游要求必填 `max_tokens`，
Go 没有像 Erlang 那样补默认值。修法：`/v1/messages` 原生路径在缺省 `max_tokens` 时注入默认值。

### 11.4 两处非代码差异（已定性，非 SKIP）

| 现象 | 定性 | 证据 |
|---|---|---|
| 冷库首轮 4 例 `next_cursor` 为 null | 库内行数不足，分页无下一页；热库复跑 4 例全 PASS，`next_cursor` 为字符串 | `reports/replay_go_fca2a31_cold.json` vs `replay_go_fca2a31.json` |
| `v1.responses/stream_tool_call` 偶发返回文本事件而非 `function_call_arguments.*` | 上游模型不确定性（Qwen 偶尔不调工具）；手工连跑 3 次 + 热库两轮均 PASS | 手工复跑记录见本节 |

建议：这两个场景改用确定性 mock 上游固定输出，否则长期会抖动（记为缺口 G14）。

详见 `reports/go_replay_fca2a31.md`。

## 12. 安全清理与脱敏（2026-12-15）

§11 的导入验证用过一个含线上真实配置的数据目录 `/tmp/lg-golden`，本轮已按要求清除：

| 对象 | 处理 |
|---|---|
| `/tmp/lg-golden`（导入的线上凭证、admin 哈希、`default` Key 记录） | 已 `rm -rf` |
| 线上导出文档 `/tmp/exp.json`、`/tmp/golden_export.txt` | 已删除 |
| 导入前备份 `/tmp/lg-go-pre-import`、`/tmp/lg-go-backup-m3`、`/tmp/lg-fresh` | 已删除 |
| `raw/`（含线上 Key 前缀与登录响应） | 已删除，未入库 |
| 当前实例 | 用原始 `/tmp/lg-go` 重启，`/health` 200，路由/凭证/Key 均为本地自建 |

另外发现并修掉一处**隐性泄露**：`golden/admin/credentials/*` 记录了线上 Erlang 的凭证 `base_url`
（线上内网地址，形如 `http://<内网IP>:8003/v1`），该样例已随分支公开。已把该地址统一脱敏为
`http://upstream.internal:8003`，`README` 同处一并替换；`verify.py` 复核 97 目录 0 问题，
脱敏前后断言逻辑不变（该字段是环境相关字符串，不参与取值断言）。

历史提交（`a5ebc3b`、`099bf79`）中仍保留该内网地址：经确认属**非密钥信息**（RFC1918 私有网段地址，
不含任何凭据），按决策**不改写历史、不 force-push**，仅在此标注；实际的凭证、admin 密码哈希、
`default` Key 记录均未进入仓库，本地副本已随 §12 清理。

同时把两类环境噪声写入 `contracts/protocol.json` 的 `known_gaps`（G14）：冷库分页游标、上游工具调用流抖动，
后续用确定性 mock 上游稳定。

## 13. 最终复跑（`2d7a9b9`，golden 最小配置 import）—— 97/97

### 13.1 复跑方式

空数据目录 `/tmp/lg-clean` 起实例 → 线上导出 `mode=replace` 导入 → 按最小配置收敛：

| 项 | 处理 |
|---|---|
| routes / rules / aliases / settings | 保留导入值（`qwen4-35b-a3b` 带 `rules:[{use:qwen4-35b-a3b-anthropic, when:{client:[anthropic]}}]` 与别名 `seppia/Qwen4-35B-A3B`） |
| credentials | `base_url` 与 `api_key` 全部替换为本地测试值，不保留线上上游地址与密钥 |
| api_keys | 删除导入的 `default`，重建本地 `golden-baseline` |
| users | 仅保留 `admin`，导入的密码哈希用本地密码覆盖，导入后需重新登录（旧会话失效） |

### 13.2 结果

| 轮次 | PASS | FAIL | 通过率 |
|---|---|---|---|
| 冷库首轮 | 96 | 1 | 98.97% |
| **热库复跑** | **97** | **0** | **100%** |
| 管理写 29 步 | 29 | 0 | 100% |

冷库唯一失败是 `admin/sessions_page1`（`next_cursor` 为 null，库内还没有第二页），属 §11.4 已定性的 G14 数据量问题，热库复跑转 PASS。

### 13.3 重点用例收敛

| 用例 | `fca2a31` | `2d7a9b9` |
|---|---|---|
| `v1.messages/max_tokens_defaulted` | 400 `upstream: 'max_tokens' is required` | **200**，`usage.input_tokens=23`、`stop_reason=end_turn`，`max_tokens` 已自动补默认值 |

`2d7a9b9` 的 `defaultMaxTokens`（`internal/gateway/gateway.go`）生效，原生 Anthropic 路径不再依赖客户端传 `max_tokens`。

### 13.4 全链路收敛

| 目标 | PASS | 通过率 |
|---|---|---|
| Erlang 1.7.4（自证） | 97/97 | 100% |
| Go M3 `e1620f9` | 66/97 | 68.04% |
| Go M4 `d1aa458` | 74/97 | 76.29% |
| Go M5 `d214754` | 93/97 | 95.88% |
| Go M5r `fca2a31` | 96/97 | 98.97% |
| **Go `2d7a9b9`（最终）** | **97/97** | **100%** |

### 13.5 工具修正

清理 `raw/` 后 `make_report.py` 取不到 OpenAPI 规格而崩溃（除零）。规格来源改为 `contracts/openapi.json`
（内容取自已录制的 `golden/admin/openapi` 样本，85 path / 108 operation，v1.7.4），不再依赖 `raw/`。

详见 `reports/go_replay_2d7a9b9.md`。

## 14. 批次 A–D：Erlang 录制与 M6 回放（`adbbbc0`）

- 新增 `collector/batches.py`（A/B/C/D 共 56 步用例定义）与 `collector/batch_suite.py`
  （record/replay 双模，有序链路、变量捕获、`golden-tmp-*` 自动清理、口令不落盘）。
- Erlang 1.7.4 录制：56/56 与预期一致，cleanup 无残留；样例见 `golden/batches/`。
- Go M6 `adbbbc0` 回放：**51/56（91.07%）**，A 7/10、B 8/8、C 20/20、D 16/18。
- 5 个差异：`a1` 缺 Key 文案（Invalid vs Missing）、`a6` 未知模型 error.type、
  `a7` 坏 SDP（Erlang 500 空体 vs Go 400）、`d6` from-provider 不支持 zhipuai、
  `d13` budgets 响应结构（扁平 vs 嵌套 status）。
- `/v1/live` 媒体面仍为 known_gap；M7 推送后 A–H 统一复跑。
- 详见 `reports/batches_ad_m6.md`，原始结果 `reports/batches_m6/`。
