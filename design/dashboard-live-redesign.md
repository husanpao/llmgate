# 仪表盘与实时流重设计方案

- 审查对象：`husanpao/llmgate`，main `9e802f8`（LiteGate 1.7.4，Go 重写版控制台）
- 审查范围：`web/src` 仪表盘/实时页、`internal/dashboard`、`internal/live`、`internal/api/dashboard.go`、`internal/api/admin.go`、`internal/gateway` 的观测埋点
- 产出性质：设计文档 + 可交互原型 + 线框/截图 + 后端字段清单。**未改动产品代码**
- 技术栈约束：React 19 + TypeScript + Vite + Tailwind + Radix + TanStack + ECharts，现有 API/WS 契约保持兼容

---

## 0. 结论摘要

现状不是“图表不够漂亮”，而是**数据面只够做数字，实时面只够做拓扑**：

1. **仪表盘**：主视图是 6 个数字卡 + 2 张图（24h 请求柱、14d token 柱）+ 3 个 Top 列表 + 最近请求。WS 每秒只下发「当前 1 秒的数字」，没有时间序列点；客户端无法把请求量、延迟、错误率、成本、缓存画成趋势。数字卡里的 P50/P95/P99 还来自 250ms–5s 的直方图桶，直接返回桶上界，所以会出现 `P50 5.00s / P95 5.00s / P99 10.00s` 这种失真（截图 1）。
2. **实时页**：只有路由拓扑和每 1 秒重拉的计数，没有 in-flight 请求表，没有 token/文本增量。`request_end` 其实已经带了 `ttft_ms`、`usage`、`cost_usd`，但前端只取了 `narrative`；`internal/live` 也没有 delta 事件，所以用户质疑“那我要 WS 干嘛”是成立的。
3. **稳定性 P0**：`internal/live` 把同一个 `map[string]any` 同时存进 `active` 并推给 SSE 订阅者，后续 `update()` 原地改 map，SSE 协程同时在 `json.Marshal` 同一个 map，会触发 `fatal error: concurrent map iteration and map write`。本地在“持续流量 + 打开实时页”时稳定复现两次，整个网关进程退出（截图 2 的“未连接，正在重试”就是进程已经挂了）。

**设计主张**：

- 仪表盘采用 **1 秒脉搏（KPI）+ 5 秒图表（趋势）+ 小时级趋势（24h/7d）** 三层时间语义；
- 实时页采用 **in-flight 表 + 单请求 token 流 + 吞吐 mini 图 + 事件/背压面板**；
- 所有改动**只做增量字段/增量事件**，现有 `/api/dashboard/ws`、`/api/live/stream` 的事件名与字段保持不变；新字段旧客户端可忽略；
- 先把 P0 竞态修掉，再谈图表与实时。

---

## 1. 审查与复现方法

### 1.1 本地构建

```bash
cd web && npm ci && npm run build     # 产物写入 internal/webui/static（git 忽略）
go build -trimpath -o /tmp/litegate ./cmd/litegate
```

- 备注：`web/package.json` 的 `engines` 要求 Node `>=26`；本机 Node 22.23 也能构建成功，但会出现 `EBADENGINE` 警告，CI 应固定 Node 26。
- 本地网关：`127.0.0.1:4000`，`LITEGATE_CONSOLE_AUTH=false`、数据目录 `/tmp/lgdata`
- 模拟上游：`127.0.0.1:4100`，OpenAI 兼容，SSE 首 token 150–1200ms，chunk 30–90ms，5% 503 / 2% 429，带 `usage.prompt_tokens_details.cached_tokens`
- 数据：3 个凭证（OpenAI / DeepSeek / Anthropic）、4 条路由（chat-fast、chat-smart、claude-code、qwen-max）、3 个 Key、5 个模型价格；3 并发客户端持续打流式/非流式流量
- 截图通过本机 Chrome headless + CDP 完成，暗色用 `prefers-color-scheme: dark` 模拟

### 1.2 实测 WS/SSE 帧

`curl -N /api/dashboard/stream` 抓 5 秒：

| 帧 | 频率 | 大小 | 内容 |
|---|---|---|---|
| `delta` | 1s | ≈1.1 KB | `cards`（qps/tokens/error/latency/active/cost）+ `top_routes`(5) + `top_models`(5) + `recent_requests`(≤20，仅最近 30s) |
| `snapshot` | 30s | ≈5.4 KB | 全量卡片、5 分钟趋势 `trend`（≈300 点）、Top、Provider 健康 |
| `heartbeat` | 15s | ≈65 B | 无业务数据 |

关键点：**`delta` 里没有任何可直接画图的时间序列数组**；`trend` 只在 30 秒一次的 snapshot 里，且只有 5 分钟、只给请求量与 token。其余指标在客户端没有历史。

### 1.3 现状截图

![现状：仪表盘（浅色）](screens/current-dashboard-light.png)

> 截图 1：6 个数字卡占据首屏，唯一的“实时图”是 24h 请求柱（当前只有 1 根柱）；延迟卡显示 P50/P95/P99 都停在直方图桶边界（5s/10s）；Top 路由与 Top 模型内容完全重复（chat-fast、qwen-max、chat-smart、claude-code）。

![现状：仪表盘（暗色）](screens/current-dashboard-dark.png)

> 截图 1b：暗色 token 是完整的，但错误率卡显示 0.00%，下方 Top 路由却有 7 个错误——因为错误率卡只取最近 1 秒窗口，和 5 分钟列表不同口径。

![现状：实时页（管理员）](screens/current-live-light.png)

> 截图 2：实时页只有路由拓扑＋1 秒计数＋候选目标，“回答中…”是唯一的进行中信息；没有请求 ID、Key、TTFT、token、耗时，也没有任何文本/增量。

![现状：仪表盘移动端](screens/current-dashboard-mobile.png)

> 截图 2b：430px 下首屏被 3 个文字列表占满，图表全部在折叠线以下；这正是“文字卡片而不是图表”的直观来源。

---

## 2. 问题清单（按严重度）

### P0：实时 Hub 并发写 map 导致进程崩溃

**证据**：`internal/live/live.go:80-82` 把 `entry` 存入 `h.active[id]` 后又把同一个 map 传给 `publish`；`internal/live/live.go:351-358` 的 `update()` 会原地 `patch` 这个 map；`internal/live/live.go:361-376` 把同一个 `Event.Data` 发给所有订阅者；`internal/api/admin.go:427-433` 的 SSE handler 又在 `ev.Data` 上写 `dropped`/`ts` 后 `json.Marshal`。结果是“发布者/其他订阅者/当前订阅者”三方并发读写同一个 map。

本地复现（持续流量 + 打开 `/console/live`）：

```text
fatal error: concurrent map iteration and map write
goroutine ... internal/api.(*API).LiveStream -> writeSSE -> encoding/json.Marshal
goroutine ... internal/live.(*Hub).update
```

**修复方向**（P0，先于一切 UI 改动）：

1. `RequestStart` 存 active 的 map 与 publish 的 map 必须是两份；
2. `publish` 给每个订阅者投递 `clone(ev.Data)`，不要让订阅者共享可变 map；
3. SSE/WS handler 在加 `dropped`/`ts` 前再复制一层，禁止改 `Event.Data`；
4. 回归测试：`go test -race ./internal/live`，并发 `RequestStart/AttemptStart/Delta/End` + 两个订阅者，断言无 race。

> 该问题会让“实时页一打开就挂网关”，比图表问题更优先。

### P1：仪表盘数据面不足

| # | 问题 | 位置 | 影响 |
|---|---|---|---|
| 1 | delta 只给 1 秒卡片，无时序点 | `internal/api/dashboard.go:56-104`、`use-dashboard-stream.ts:93-130` | 图表只能画 24h 柱 / 14d token，无法画延迟、错误率、成本、缓存趋势 |
| 2 | 5 分钟 `trend` 只给请求量/token，且 30s 才随 snapshot 来 | `dashboard.go:387-435` | 切 5m/1h 没有平滑曲线；首屏要等 snapshot |
| 3 | P50/P95/P99 返回直方图桶上界 | `dashboard.go:644-664` | 卡片出现 5.00s/10.00s 的台阶，用户不信任 |
| 4 | 错误率卡取 1 秒窗口，Top 列表取 5 分钟 | `dashboard.go:528-537` vs `592-642` | 同屏 0.00% 与 7 个错误并存 |
| 5 | `Request.Model = st.model`（客户端请求名，通常等于路由名） | `gateway.go:844-851` | Top 模型 = Top 路由，模型维度失效 |
| 6 | 未把 `usage.CacheRead/CacheWrite` 传给 dashboard | `gateway.go:844-851`、`dashboard.go:271` | 无法做缓存命中率、缓存成本 |
| 7 | 无首 token、无在途并发、无排队、无状态码分布、无 Key 维度 | `dashboard.Request`、`Frame.Cards` | 10 个核心图表里有 5 个没数据 |
| 8 | `recent_requests` 缺 key、ttft、tokens、upstream model、错误类型 | `dashboard.go:569-590` | “最近请求”无法定位问题 |

### P1：实时流没有“流”

| # | 问题 | 位置 | 影响 |
|---|---|---|---|
| 9 | 事件只到 `request_start/decision/attempt_start/attempt_end/request_end` | `internal/live/live.go:43-196` | 没有 first-token、没有 delta、没有文本；WS 与轮询没区别 |
| 10 | `request_end` 已有 `ttft_ms`、`usage`、`cost_usd`，前端只读 `narrative` | `gateway.go:996-1009`、`features/live/index.tsx:101-111` | 结束信息被浪费，TTFT/tokens 不上屏 |
| 11 | `LiveActive` 无 TTFT/tokens/status/upstream_model | `internal/live/live.go:70-83` | 表格只能显示模型/路由/Key/耗时 |
| 12 | 前端 `refreshSoon()` 1s 防抖 + 每事件重拉 `/api/live/state` | `features/live/index.tsx:62-70` | 高并发时每个 delta 都触发刷新，反而更像轮询 |
| 13 | `dropped` 只触发全量 `refresh()`，不显示丢了多少 | `features/live/index.tsx:78-80` | 背压不可观测 |

### P2：信息架构与交互

- 实时页与“路由视图”是同一个页面，没有“会话列表”这一层；管理员无法回答“现在哪 20 个请求在跑、哪个最慢、哪个 Key 在刷”。
- 仪表盘没有时间范围切换（只有固定的两套数据），没有下钻、没有图例联动、没有十字线。
- 加载态只有整页 skeleton；空态没有引导；错误态没有“实时断开/降级轮询”的区分。
- 图表只注册了 `Bar/Line/Pie/Sankey`（`components/charts/echart.tsx:2-12`），无法画需要的新图型（虽然本方案主要仍用 Bar/Line/Pie，但需要 markLine/markArea/双轴/堆叠面积）。
- 移动端 3 个列表卡片挤占首屏，图表不可见。
- 文案硬编码中文与 i18n 混用（如 `features/dashboard/index.tsx` 多个中文标题直接写在 JSX），新增文案需走 `i18n/*/workbench.ts`，否则 `i18n` 测试会挂。

### 已确认“没问题”的部分

- `/api/live/*` 在中间件层只允许 admin（`internal/api/api.go` 的 `authorized()` 不包含 `live`），普通用户看不到别人的请求；本次新增“普通用户实时视图”时必须显式按 user 过滤，而不是依赖 UI 隐藏。
- `/api/dashboard/*` 对普通用户是按 `user_id` 过滤的（`scopeFor`），现有隔离成立。
- dashboard WS 有 `seq` 缺口检测与 `{"type":"resync"}` 重同步，SSE 有同语义帧；新字段应沿用，不另起协议。

---

## 3. 设计目标与非目标

### 目标

1. **图表优先**：首屏 70% 面积给趋势/分布图，数字只做脉搏条；每张图有明确的问题（“现在是否变慢/变贵/变差”）。
2. **真实时**：从“每秒刷新数字”升级为“请求生命周期 + token 增量”，并且在不增加数据库读的前提下派生吞吐指标。
3. **可实施**：组件、字段、事件、空/加载/错误、响应式、暗色、权限、背压全部落到文件与字段级。
4. **契约兼容**：旧客户端不改也能跑；新字段全部 optional，旧事件名/结构不变。

### 非目标

- 不在本任务修改后端代码；只给字段/事件与改动点。
- 不引入新的图表库、状态管理库或 UI 框架。
- 不把正文写入日志/数据库；不做会话回放存储。
- 不重构认证与权限模型；沿用 `admin/user` 两角色 + `scopeFor`。

---

## 4. 信息架构

### 4.1 仪表盘三层时间语义

| 层 | 刷新 | 数据来源 | 用途 | 组件 |
|---|---|---|---|---|
| 脉搏层 | 1s | `/api/dashboard/ws` 的 `delta.cards` | QPS、P95、错误率、在途、成本/分、Token/s | `PulseStrip`（6 格，含 60s sparkline） |
| 图表层 | 1s 追加 / 5s 聚合 | 客户端把 1s `delta.point` 写入环形缓冲 | 请求量、延迟、Token、成本、缓存、并发、错误率趋势 | 9 张 `ChartCard` + 3 个排行 |
| 趋势层 | 60s 缓存 | `/api/usage?group_by=hour`（已有 15 天小时数据） | 24h/7d 成本、token、请求；跨天对比 | 随范围切换复用同一批图 |

> 不在首屏放“最近请求”列表；它属于实时页/日志页。首屏只保留图表 + Top 排行 + 上游健康。

### 4.2 实时页三层

| 层 | 内容 | 刷新 |
|---|---|---|
| 会话层 | in-flight 表：状态、模型/上游、路由、Key、TTFT、输出 token、速率、已用时 | 250ms（仅耗时/token 文本节点），行集合由事件驱动 |
| 正文层 | 选中请求的增量文本、TTFT/token/速率、跟随/暂停/清屏/脱敏 | delta 事件 50ms 合并渲染 |
| 观测层 | 并发/排队、首 token 分位、输出 token/s、事件速率、队列/丢弃/重连/心跳 | 1s 滚动 |

### 4.3 导航

- `仪表盘`：保持 `/`
- `实时会话`：保持 `/live`，内部两个 Tab：
  - `会话`（默认，新）
  - `路由拓扑`（复用现有 `features/live` 的拓扑部分，不删除）
- 旧书签、旧权限（admin only）保持不变。

---

## 5. 仪表盘布局与图表规格

### 5.1 栅格

| 断点 | 栅格 | KPI | 图表 |
|---|---|---|---|
| ≥1440 | 12 列，gap 14，内容最大 1560 | 6 列一行，88px | 8/4、6/6、4/4/4、4/4/4、12 |
| 1024–1440 | 12 列 | 3×2，两行 | 6/6 为主，Top 排行 4/4/4 |
| 768–1024 | 6 列 | 3×2 | 全部 6 列，两列并排 |
| <768 | 2 列 | 2×3 | 全部 1 列；图表高 180；Top Key 改卡片 |

图表卡统一：`border-radius 12`、`1px border`、标题 12.5/650、副标题 10.5 muted、图表区高 212–248、卡间距 14。
图表高度不随内容跳动：加载/空态占位与图表同高。

### 5.2 KPI 脉搏条（6 格）

| 指标 | 字段 | 口径 | 副信息 | 交互 |
|---|---|---|---|---|
| 请求速率 | `cards.qps` | 最近 1s 完成请求数 / 1s（5s 平滑） | 5 分钟峰值 | 点击→请求量图 |
| 延迟 P95 | `cards.p95_ms` | 5 分钟窗口 P95；桶化时显示 `≈` | P50、P99 | 点击→延迟图 |
| Token 吞吐 | `cards.tokens_per_s` | (input+cache_read+output)/1s | 输入/输出拆分 | 点击→Token 图 |
| 错误率 | `cards.error_rate_5m` | 5 分钟 4xx+5xx / 请求 | 4xx/5xx 绝对值 | 点击→错误柱 |
| 在途/并发 | `cards.inflight`、`cards.max_concurrency`、`cards.queued` | 网关 active 计数 | 上限、排队 | 点击→并发图 |
| 成本/分钟 | `cards.cost_per_min_usd` | 最近 5 分钟成本外推 | 今日累计 | 点击→成本图 |

每格右下角 60×22 的 sparkline（最近 60 个 1s 点），不要用 ECharts 实例（6 个 canvas 抢帧），用内联 SVG path。
数值变化用 300ms 数字滚动；错误率 >2% 变红、>0.5% 变黄；在途 >80% 变黄、>95% 变红。

### 5.3 图表规格表

> 图型全部用现有 ECharts（`Bar/Line/Pie` + `markLine/areaStyle`），不需要新依赖。时间范围：5m/1h/24h/7d。

| # | 卡片 | 回答的问题 | ECharts | 字段（建议） | 粒度 | 状态 |
|---|---|---|---|---|---|---|
| ① | 请求量与错误率 | 流量是否异常？错误是否随流量上升？ | 堆叠柱（成功/4xx/5xx）+ 右轴折线（错误率） | `point.requests/ok/err4/err5`、`point.error_rate` | 5m→5s；1h→10s；24h→5m；7d→1h | 空：隐藏柱+“无流量”；加载：骨架；错误：保留旧图+“数据可能过期”角标 |
| ② | 状态码分布 | 错在哪类状态码？ | 环形饼（代码 200/429/499/500/503，>5 类归 Other） | `status_codes: {"200":n,...}` | 当前窗口 | 空：灰色空环+总数 0；错误：整卡错误态+重试 |
| ③ | 延迟分位 | 长尾是否恶化？首 token 是否慢？ | 折线 P50/P95/P99 + P95 面积 + 首 token P95 虚线 | `p50_ms/p95_ms/p99_ms/ttft_p95_ms` | 同上 | 桶化时数值前加 `≈`，副标题显示桶宽 |
| ④ | Token 吞吐构成 | 输入/输出/缓存各占多少？ | 堆叠面积（未命中输入/缓存读取/输出） | `tokens_in_uncached/cache_read/tokens_out` | 同上 | 空：坐标保留，图例灰 |
| ⑤ | 成本 | 成本是否异常上升？ | 柱（桶成本）+ 折线（7 点移动平均） | `cost_usd` | 同上 | 无价格时：“未配置模型价格”，不做 0 线 |
| ⑥ | 缓存命中率 | 缓存策略是否生效？ | 折线 + 面积 + 40% markLine | `cache_hit_rate` | 同上 | 无缓存字段时：整卡“未上报缓存用量” |
| ⑦ | 并发与背压 | 是否接近上限/开始排队？ | 面积（在途）+ markLine（上限）+ 柱（排队） | `inflight/queued/max_concurrency` | 同上 | 空：0 线；达到上限：红色角标 |
| ⑧ | Top 模型 | 哪些上游模型最热/最贵？ | 横向条形（请求数），tooltip 带 token/成本/P95 | `top_models[].upstream_model/requests/tokens/cost/p95` | 5m/1h 窗口 | 空：“暂无模型调用”；必须用上游模型名 |
| ⑨ | Top 路由 | 哪条路由失败最多？ | 横向堆叠条形（成功/失败），右侧标签请求数 | `top_routes[].route/requests/errors/p95` | 同上 | 空：“暂无路由流量” |
| ⑩ | Top API Key | 哪个 Key 在刷/在错？ | HTML 表 + 内联 meter + 7 点 sparkline | `top_keys[].key_id/key_name/requests/tokens/cost/error_rate` | 同上 | 普通用户只列自己的 Key；空：“暂无 Key 调用” |
| ⑪ | 上游健康 | 哪个凭证/模型在冷却？ | HTML 卡片网格（成功率 meter、P95、冷却倒计时） | 现有 `providers` + `cooldown_until` | 30s snapshot | 空：不显示该凭证；全挂：红色汇总 |

**图型细节**

- ①：左轴请求数（整数），右轴错误率（%，0–max(5, 当前×1.5)）；柱 `barMaxWidth: 6`（5m）/12（更长）；错误率线不填充，避免与柱争视觉。
- ③：P95 面积 `opacity .08`；首 token 用虚线（与总延迟区分）；tooltip 同时给出样本数 `n`。
- ④：三色必须同色系不同明度（品牌色、品牌色 40%、青色），不要红绿蓝三原色。
- ⑥：命中率 <40% 时面积变 warning 色；>60% 保持品牌色。
- ⑦：并发轴上限固定为 `max_concurrency * 1.1`，让上限线始终可见；排队用 warning 柱叠加。
- ⑧/⑨：横向条形，模型名用等宽字体，标签靠右；点击条形 → `/usage?group_by=model` 或 `/logs?route=...`。
- ⑪：不要用饼图表示健康；成功率用水平 meter + 冷却 chip。

### 5.4 时间范围与数据来源

| 范围 | 点数 | 粒度 | 来源 | 说明 |
|---|---|---|---|---|
| 实时 5 分钟 | 60 | 5s | WS `delta.point` 环形缓冲（1s 点 → 5s 聚合） | 1s 追加，图表 1s 更新；KPI 也来自同一帧 |
| 1 小时 | 240 | 15s | 客户端缓冲 + sessionStorage 持久化 | 页面刷新不丢最近 1 小时；超过 3600 点丢弃最旧 |
| 24 小时 | 288 | 5m | 首次 `/api/usage?group_by=hour`（15 天数据），之后每 60s 刷新 | 与现有用量页同源，避免新表 |
| 7 天 | 168 | 1h | 同上 | x 轴按天/小时自适应 |

- **不要**为了 1h 曲线新增后端聚合表；1h 由客户端 1s 点降采样即可，内存约 `3600 × 120B ≈ 430KB`。
- 24h/7d 切回 5m 时不重新拉接口，直接用内存环形缓冲。
- 所有图共用一个 `range`，写入 URL `?range=5m|1h|24h|7d`，可分享。
- 图表点数超过 `宽度/4px` 时用 LTTB 降采样，避免 1h 240 点在移动端糊成一片。

### 5.5 分位精度

现状 `quantile()` 返回 `latBounds[i]`（桶上界），必须改，否则所有延迟图都是台阶。两个可选方案：

1. **推荐**：引入 HDR Histogram（`hdrhistogram-go`），每个 5 分钟窗口一个实例，支持 `ValueAtQuantile`；内存与 CPU 可控，精度 3 位有效数字。
2. **低成本**：保留桶，但把 `latBounds` 改为相对步长（50ms 起、每档 ×1.25，直到 120s），返回桶中点，并在字段中带 `bucket_width_ms`；UI 显示 `≈`。至少消除 5.00s/10.00s 的台阶。

无论哪种，`cards.p95_ms` 与 `point.p95_ms` 必须是同一口径；图表 tooltip 显示 `n`，避免小样本误判。

### 5.6 空/加载/错误状态（统一规范）

| 状态 | 触发 | 视觉 | 文案 | 行为 |
|---|---|---|---|---|
| 首次加载 | 无 snapshot | 卡片骨架 1 次，KPI 数字为骨架条 | “正在建立实时连接…” | 不闪图、不显示 0 |
| 空 | 窗口内 0 请求 | 图表坐标保留，中央 ∅ 图标 | “这个窗口没有流量” + “查看接入指南” | 保持范围切换可用 |
| 实时断开 | WS 关闭且 SSE 失败 | 顶部 amber/red banner，图表保留最后快照 | “实时连接失败，图表停在最后一次快照” | 主按钮“重试”；重连指数退避 |
| 降级 | WS 失败、SSE 可用 | banner “已降级为 SSE” | 显示“1s 推送” | 不阻塞页面 |
| 部分失败 | 单图数据缺失（如无价格/无缓存） | 该卡专属空态，不影响其他卡 | “未配置模型价格”“未上报缓存用量” | 链到设置 |
| 过期 | 超过 3s 无帧 | KPI 右上角 amber 点 + “延迟 3s” | 超过 15s 红色 | 自动 resync |

**禁止**：加载失败时把图清空、把 KPI 写成 0；用户会误判为“没有流量”。

---

## 6. 实时流式会话设计

### 6.1 页面结构

![原型：实时会话（浅色）](screens/proto-live-light.png)

> 截图 3：左侧 8 列 in-flight 表（9 条），右侧 4 列 token 流面板；下方是 3 张吞吐 mini 图和事件/背压面板；再下是“最近完成”。

桌面布局：

```
┌ 工具栏：连接状态 · 范围/路由/Key 过滤 · 暂停 · 清屏 ─────────────┐
├ KPI 6 格（在途/流式/首token P95/输出 tok/s/事件/丢弃）───────────┤
├───────────────────────────────┬──────────────────────────────────┤
│ in-flight 表（8 列，320–470px）│ token 流面板（sticky，470px）      │
├───────────────────────────────┤                                  │
│ 吞吐 mini 图 ×3（132px）       │                                  │
├───────────────────────────────┼──────────────────────────────────┤
│ 事件与背压（4 格 + 事件条）     │                                  │
├───────────────────────────────┴──────────────────────────────────┤
│ 最近完成（状态/请求/模型/路由/Key/TTFT/token/耗时/费用）           │
└──────────────────────────────────────────────────────────────────┘
```

### 6.2 In-flight 表

| 列 | 字段 | 规则 |
|---|---|---|
| 状态 | `state` | `等待上游`（灰点）→`连接上游`（黄点脉冲）→`流式输出`（绿点脉冲）→`已完成`/`失败`（绿/红点） |
| 模型 / 上游 | `model`、`upstream_model` | 主行请求模型，次行上游模型（等宽 10px）；同一路由可映射多个上游 |
| 路由 | `route` | 等宽 chip；可按路由过滤 |
| API Key | `key_name` + `user`（admin） | 普通用户只看到自己的 key，不显示 user 列 |
| TTFT | `first_token_at - started_at` | 未收到首 token 显示 `—`；收到后固定，不再跳 |
| 输出 | `tokens` | delta 期间为估算 `chars/3.5`，`request_end` 后用 `usage.output` 覆盖，标 `~` |
| 速率 | 最近 1s token 增量 | 行内 52×16 sparkline + `n/s`；结束行置 0 |
| 已用时 | `now - started_at` | 250ms 更新；结束后固定 |

**行为**

- 默认按 `started_at` 倒序；可点表头切 TTFT/耗时排序。
- `仅流式` 过滤掉 waiting/attempting；`跟随最新` 自动选中最新进入 streaming 的请求，用户手动点行后关闭跟随。
- 行点击：选中并在右侧展示文本；再次点击取消。
- 结束行在表中保留 3–5 秒（灰色“已完成”），再进入“最近完成”，避免用户看不到结果。
- 行悬停出现快捷操作：复制请求 ID、打开日志（结束后）、仅看该 Key。
- 最多渲染 200 行；>200 显示“仅显示最近 200 条，完整列表去日志”。虚拟滚动用 `@tanstack/react-virtual`（已有 TanStack 生态，未引入新库则可先用 CSS `content-visibility`）。

### 6.3 Token/文本流面板

![原型：实时会话（暗色）](screens/proto-live-dark.png)

> 截图 3b：暗色下文本对比度、选中行左侧 3px 品牌色、代码块与脱敏占位都可见。

**渲染规则**

- 只接收 `delta.text` 片段，追加到 `textContent`；**禁止 `innerHTML`**，避免上游文本 XSS。
- 浏览器侧 50ms 合并一次（20fps），用 `requestAnimationFrame` 或 50ms timer；不要每个 token 触发 React state。
- 每个请求最多保留 **64KB** 文本；超过后丢弃最旧片段并插入“（前文已截断）”；DOM 节点只保留一个文本节点 + 一个 caret，避免 span 爆炸。
- 自动滚动仅当“跟随”开启且用户位于底部 24px 内；用户上滚自动暂停跟随，显示“回到底部 ↓”。
- 顶部固定显示 `request_id`、模型/上游、路由、Key、状态、TTFT、token、耗时、速率。
- 底部按钮：跟随滚动、脱敏开/关、复制（按当前脱敏状态）、清屏。
- 空态：未选中 → “点击左侧任意请求查看实时输出”；普通用户 → 锁图标 + “普通用户不返回上游正文”；已结束 → 显示最终文本 + “已完成” chip。
- 长文本用等宽 12px/1.65；保留换行；不渲染 Markdown（避免 HTML 注入与布局跳动），如需代码高亮应使用纯文本 + `white-space: pre-wrap`。

**脱敏**

- 服务端在 publish 前调用现有 `internal/redact` 引擎（邮箱/手机/密钥/自定义规则），并打 `redacted:true`；
- 前端“脱敏开/关”只对已脱敏文本做展示切换，不请求原文；关闭开关只在管理员且有 `live_text_raw` 权限时可用；
- 正文永不入 `logs` 表、永不写磁盘、不进 `narrative`。

### 6.4 权限与可见范围

| 字段 | 管理员 | 普通用户（自己的请求） |
|---|---|---|
| 行集合 | 全部用户/全部路由 | 仅 `user_id = 自己` |
| request_id | 完整 | 完整（自己的） |
| model / upstream_model | 完整 | 完整 |
| route | 完整 | 完整 |
| key_name | 完整 | 自己的 key_name |
| user | 显示 | 不显示 |
| credential | 显示凭证名 | 隐藏，仅显示 upstream_model |
| status / TTFT / tokens / cost | 完整 | 自己的完整 |
| 正文 | 默认可见（脱敏） | **默认不下发**；`live_text_for_users=true` 时下发脱敏正文 |
| 正文原始值 | 需 `live_text_raw` 权限 | 永不 |
| 导出/复制 | 允许（脱敏文本） | 允许自己的脱敏文本 |

> 现状 `/api/live/*` 已经是 admin-only；新增普通用户视图时，**必须在 hub 订阅层按 user 过滤**，不能只靠前端隐藏。否则一旦把接口开放给用户，就会泄露他人 Key/客户端信息。

### 6.5 暂停 / 清屏 / 背压 / 断线

| 能力 | 语义 | UI |
|---|---|---|
| 暂停 | 客户端停止渲染，连接与接收继续；缓冲计数 | 顶部按钮变“恢复”，banner“已暂停 · 缓冲 N 事件”；恢复时用 snapshot + 最新文本覆盖，不重放全部 delta |
| 清屏 | 清空“最近完成”和当前文本缓冲，不清服务端状态 | 按钮 + toast“已清空本页缓冲” |
| 背压 | 服务端队列 1000；delta 可合并/丢弃，start/end 永不丢 | KPI “丢弃/积压”、事件面板、banner“delta 已丢弃 35%，点击强制重同步” |
| 重同步 | 客户端发 `{"type":"resync"}`，服务端回 `state` + 后续事件 | 按钮 + 自动（seq 缺口、重连成功） |
| 断线 | 指数退避 1s→2s→4s→…→30s + 抖动；恢复后 resync | 顶部红/黄 banner + 重连次数；表格保留最后快照 |
| 页面隐藏 | `visibilitychange` 后 30s 关闭连接；回来重连 + resync | 节省服务端订阅与流量 |

### 6.6 WS 事件 schema（v2，兼容现有 SSE）

**传输**

- 保留：`GET /api/live/stream`（SSE，`event: <type>`，现有事件名不变）
- 新增：`GET /api/live/ws`（WebSocket，JSON 文本帧；同一套事件；支持客户端 `resync`）
- 连接参数：`route`（可选）、`lang`（可选）、`text=1|0`（默认按角色）、`scope=admin|own`（服务端按角色强制）
- 订阅上限：全局 ≤20 个实时连接、每用户 ≤4；超过 429。

**统一信封**

```json
{ "v": 2, "type": "delta", "seq": 128844, "ts": 1765881723123, "request_id": "req_3fc4c6" }
```

- `seq`：每连接单调递增；客户端发现缺口 → `resync`，不尝试猜测丢失内容。
- `ts`：服务端毫秒时间戳。
- 新字段全部 optional；旧客户端按现有 `apply()` 忽略未知 type/字段。

**事件清单**

| type | 频率 | 关键字段 | 大小预算 | 说明 |
|---|---|---|---|---|
| `state` | 连接/重同步 | `active[]`、`routes[]`、`server_time`、`queue_depth`、`subscription{scope,route,text}` | ≤32KB | 兼容现有 `state`，`active` 增加字段 |
| `request_start` | 每请求 | `request_id/model/upstream_model/route/key_id/key_name/client/user_id/stream/started_at` | ≤600B | 现有字段 + 新增；不带头像/正文 |
| `decision` | 每次路由 | `request_id/rule/routed_to/attempt` | ≤300B | 保持 |
| `attempt_start` | 每次尝试 | `request_id/attempt/credential/upstream_model` | ≤300B | 保持 |
| `attempt_end` | 每次尝试 | `request_id/attempt/ok/kind/message/status/duration_ms` | ≤400B | 保持 |
| `first_token` | 每请求一次 | `request_id/ttft_ms/upstream_model/credential/input_tokens_est` | ≤300B | **新增**；用于 in-flight 表 TTFT |
| `delta` | 每 50–100ms/流 | `request_id/delta_seq/text/tokens/chars/ts` | ≤600B | **新增**；text ≤512B，服务端按 50ms 合并 |
| `request_end` | 每请求 | `status/duration_ms/ttft_ms/usage{input,output,cache_read,cache_write}/cost_usd/finish_reason/error{kind,message}/attempts/narrative` | ≤4KB | 现有 + 新增 usage/cost；narrative 仅管理员 |
| `heartbeat` | 15s | `ts/active/queue_depth/dropped_total` | ≤120B | 新增；用于判定连接存活 |
| `dropped` | 背压时 | `count/from_seq/to_seq` | ≤100B | **新增**；明确丢了多少 delta |

**示例**

```json
{"v":2,"type":"request_start","seq":128801,"ts":1765881720120,"request_id":"req_3fc4c6","model":"claude-3-7-sonnet","upstream_model":"claude-3-7-sonnet-20250219","route":"claude-code","key_id":"key_01H...","key_name":"batch-job","client":"10.0.3.21","user_id":"usr_...","stream":true,"started_at":1765881720120}
```

```json
{"v":2,"type":"first_token","seq":128803,"ts":1765881720517,"request_id":"req_3fc4c6","ttft_ms":397,"upstream_model":"claude-3-7-sonnet-20250219","credential":"Anthropic 直连","input_tokens_est":842}
```

```json
{"v":2,"type":"delta","seq":128804,"ts":1765881720588,"request_id":"req_3fc4c6","delta_seq":12,"text":"网关在收到上游第一个 token 时才发送 200，","tokens":18,"chars":32}
```

```json
{"v":2,"type":"request_end","seq":128899,"ts":1765881728640,"request_id":"req_3fc4c6","status":200,"duration_ms":8391,"ttft_ms":397,"usage":{"input":842,"output":382,"cache_read":311,"cache_write":0},"cost_usd":0.0012,"finish_reason":"stop","attempts":1}
```

```json
{"v":2,"type":"heartbeat","seq":128900,"ts":1765881729000,"active":9,"queue_depth":0,"dropped_total":0}
```

**顺序、合并、丢弃**

- 每请求 `delta_seq` 从 1 递增；客户端按 `request_id + delta_seq` 去重。
- 服务端每 50ms 合并同一请求的文本（最多 512B / 事件）；如果客户端慢，合并窗口拉长到 200ms，而不是无界排队。
- 队列 >80%：只丢弃 `delta`，`start/first_token/end` 永久保留；累计丢弃数通过 `dropped` 与 `heartbeat.dropped_total` 告知。
- 客户端连续丢帧 → 只显示“已丢弃 N 个增量，文本可能不完整”，并提供 resync；resync 后文本以服务端 `state` 中的 `text_tail`（≤4KB）覆盖。
- `request_end` 之后不再接受该请求的 `delta`；乱序到达的 delta 丢弃。

**与 dashboard WS 的关系**

- `/api/dashboard/ws` 继续只做 1s 聚合，不混入 delta，避免大帧阻塞图表；
- `/api/live/ws` 单独连接、单独限流、单独权限；
- 两个连接都支持 `{"type":"resync"}`，语义一致。

---

## 7. 组件拆分

### 7.1 前端文件树（新增/改造）

```text
web/src/features/dashboard/
  index.tsx                     # 页面编排：range、权限、错误边界
  use-traffic-series.ts         # 1s 点环形缓冲 + 5s/15s 聚合 + sessionStorage
  chart-options.ts              # 所有 ECharts option 纯函数（可单测）
  components/
    pulse-strip.tsx             # 6 格 KPI + SVG sparkline
    chart-card.tsx              # 标题/副标题/工具/状态（复用）
    chart-states.tsx            # loading/empty/error/partial 统一占位
    request-volume-chart.tsx
    status-donut.tsx
    latency-chart.tsx
    token-chart.tsx
    cost-chart.tsx
    cache-hit-chart.tsx
    concurrency-chart.tsx
    top-models-chart.tsx
    top-routes-chart.tsx
    top-keys-table.tsx
    provider-health-grid.tsx
web/src/features/live/
  index.tsx                     # Tabs: 会话 / 路由拓扑；保留 admin guard
  use-live-stream.ts            # WS + SSE fallback、pause、resync、visibility
  components/
    live-toolbar.tsx
    live-kpi-strip.tsx
    inflight-table.tsx
    token-stream-panel.tsx
    throughput-mini.tsx         # 3 个 mini 图
    events-panel.tsx            # queue/dropped/reconnect/event mix
    completed-table.tsx
    route-topology.tsx          # 复用现有拓扑视图
web/src/components/charts/
  echart.tsx                    # 补 markLine/双轴所需注册（仍用现有模块）
```

### 7.2 关键 props / hooks

| 组件 | props | 说明 |
|---|---|---|
| `PulseStrip` | `cards: Cards`、`mode: 'live'|'loading'|'stale'` | 不自己发请求；只渲染 |
| `ChartCard` | `title/subtitle/actions/state/height/children` | 所有图共用边框、标题、状态；状态切换不卸载图表实例 |
| `RequestVolumeChart` | `points: Point[]`、`range`、`onSelectRange` | 内部 `setOption(..., {notMerge:false})`，避免重建 |
| `InflightTable` | `rows: LiveRow[]`、`selectedId`、`onSelect`、`onlyStream`、`followNew` | 行只用 `React.memo`；耗时/token 单独组件更新 |
| `TokenStreamPanel` | `session`、`text`、`paused`、`follow`、`masked`、`onFollow/onPause/onClear/onCopy` | 文本用 ref 追加，不把 64KB 放 state |
| `useLiveStream` | `{route, text, enabled}` → `{state, rows, selected, paused, dropped, ...}` | WS 优先、SSE fallback；50ms 批量 flush；visibility 管理 |
| `useTrafficSeries` | `{range}` → `{points, pushDelta, reset}` | 外部 store + `useSyncExternalStore`，1s 一次通知 |

### 7.3 复用与删除

- 复用：`EChart`、`Stat/StatRow`（KPI 改造后可保留给非图表场景）、`PageHeader`、`Segmented`、`AdminOnly`、`EmptyState`（若已有则复用）、`lib/chart.ts` 的 `baseOption/axes`。
- 改造：`features/dashboard/index.tsx` 删除“最近请求”和重复的 Top 列表布局；把 24h/14d 两张图并入统一范围切换。
- 保留：`features/live` 的拓扑视图作为 Tab，不重写；新会话 Tab 用同一 WS 事件驱动。
- 不引入：Redux/Zustand、Markdown 渲染器、虚拟列表库（先用 CSS/最多 200 行；确实需要再评估 `@tanstack/react-virtual`）。

### 7.4 ECharts 注册

现有只注册 `BarChart/LineChart/PieChart/SankeyChart`。本方案全部用 Bar/Line/Pie + `markLine/areaStyle`，无需新增图型；但需确认：
- `MarkLineComponent`、`MarkAreaComponent`、`GridComponent`、`LegendComponent`、`TooltipComponent` 已注册；
- 双轴 `yAxis: [{...},{...}]` 与 `yAxisIndex` 可用；
- 暗色切换时重新 `setOption`（现有 `EChart` 已监听 `class` 变化，沿用）。

---

## 8. 响应式与暗色模式

### 8.1 响应式

- **≥1440**：12 列，侧栏 200px；KPI 6 列；图表 8/4 → 6/6 → 4/4/4。
- **1024–1440**：侧栏 64px（图标），KPI 3×2，图表 6/6；Top 排行 4/4/4 保持。
- **768–1024**：单列 6 栅格；图表全部 6 列；in-flight 表隐藏“路由/Key/速率”列，模型列合并上游。
- **<768**：侧栏隐藏；KPI 2×3；图表全宽高 180；in-flight 表只保留“状态/模型/TTFT/token/耗时”，点击行打开底部 Sheet 查看正文；工具栏“路由/Key”收进筛选 Sheet。
- 图表容器用 `ResizeObserver` + 读取容器宽度决定是否显示图例/标签；不要依赖窗口 resize。
- 表格横向滚动仅作为兜底，优先隐藏列；首列状态在移动端 sticky。
- 触控：行高 ≥44px；暂停/清屏/跟随按钮 ≥36px；避免 hover-only 操作。

### 8.2 暗色模式

- 沿用 `styles/theme.css` 的 CSS 变量；不新增色板。
- 图表颜色从 CSS 变量读取（`getComputedStyle`），暗色下自动切换：品牌色 `#a5b4fc`、青 `#7dd3fc`、绿 `#6ee7b7`、黄 `#fcd34d`、粉 `#f9a8d4`。
- 语义色固定：成功 `--success`、警告 `--warning`、危险 `--destructive`；错误率线不要用红色（与 5xx 柱冲突），用青色。
- 暗色下网格线 `rgba(237,237,241,.08)`，坐标轴文字 `--muted-foreground`；donut 扇区描边用 `--card`（2px）。
- tooltip 背景 `--card`、边框 `--border`、阴影收敛；不要纯黑底。
- 文本对比度：正文 ≥4.5:1；muted 文字 ≥3:1（仅辅助信息）；error chip 文字用加深的 `--destructive`，避免粉底白字。
- 骨架屏 shimmer 在暗色下降亮度；`prefers-reduced-motion: reduce` 时关闭脉冲、caret 闪烁和图表动画。
- 主题切换时：图表 `setOption` 重建颜色、sparkline 重绘、选中行背景保持；不要整页刷新。

---

## 9. 交互细节

| 交互 | 规则 |
|---|---|
| 范围切换 | URL `?range=`；切换时图表 `notMerge:true` 重建坐标，KPI 不闪；5m→1h 不重新请求接口 |
| 十字线联动 | ③④⑤⑥⑦ 用 `echarts.connect(group)`；tooltip 显示同一时间点所有指标 |
| 图例点击 | 隔离该系列（ECharts 默认）；再点恢复；不要重排图例顺序 |
| 点击下钻 | ① 柱 → `/logs?from=&to=&status=5xx`；② 扇区 → 同状态码；③ 点 → 慢请求；⑧ → `/usage?group_by=model`；⑨ → `/logs?route=`；⑩ → `/keys/{id}` |
| 刷新 | 发 `{"type":"resync"}`，不整页刷新；按钮 600ms 内禁用防抖 |
| 陈旧指示 | 3s 无帧 amber“延迟 3s”，15s 红色“已断开”；恢复后 2s 内淡出 |
| 键盘 | `/` 聚焦筛选，`P` 暂停，`C` 清屏，`↑/↓` 选行，`Enter` 打开正文，`Esc` 关闭 Sheet |
| 复制 | 复制请求 ID/正文，toast 2s；按当前脱敏状态复制 |
| 跟随 | 用户上滚自动关闭；回到底部按钮恢复；新请求默认选中“跟随最新” |
| 暂停 | 横幅显示缓冲数；恢复时用最新 snapshot + 文本覆盖，不逐条回放 |
| 错误恢复 | banner 主按钮“重试”；自动重连时显示倒计时，不阻塞其他图表 |
| 动效 | 200–300ms；数字滚动 300ms；尊重 reduced motion |
| 空态引导 | 新部署显示“发送第一个请求”的 curl 片段 + 复制按钮，而不是空白 |

---

## 10. 需要后端补的字段/事件

> 原则：**只加字段、不删不改**；旧客户端忽略未知字段；现有 SSE 事件名保持不变。

### 10.1 P0：稳定性

| 位置 | 改动 |
|---|---|
| `internal/live/live.go:80-82` | `h.active[id] = clone(entry)`；`h.publish("request_start", clone(entry))`，两份 map |
| `internal/live/live.go:361-376` | 每个订阅者投递 `Event{Type, TS, Data: clone(data)}` |
| `internal/api/admin.go:427-433` | 复制 `ev.Data` 后再写 `dropped`/`ts`，禁止改共享 map |
| 测试 | `go test -race ./internal/live`；并行 start/update/delta/end + 2 订阅者 |

### 10.2 P1：仪表盘数据（不改接口路径）

| 字段 | 类型 | 来源 | 用途 |
|---|---|---|---|
| `Request.CacheRead` / `CacheWrite` | `int` | `gateway.Usage.CacheRead/CacheWrite`（`gateway.go:46`） | 缓存命中率、缓存成本 |
| `Request.TTFTMs` | `int` | `st.ttftMs`（`gateway.go:1006` 已有） | 首 token 分位 |
| `Request.KeyID` / `KeyName` | `string` | `st.key` | Top Key、最近请求 |
| `Request.UpstreamModel` | `string` | `st.upstreamModel` | Top 模型（修正 `Model` 语义） |
| `Request.Status` | `int` | `st.status` | 状态码分布 |
| `Cards.TTFT_P50/P95` | `int64` | 直方图/样本 | KPI/图 |
| `Cards.CacheHitRate5m` | `float64` | cache_read / (input+cache_read+cache_write) | 缓存卡 |
| `Cards.Inflight` / `Queued` / `MaxConcurrency` | `int` | active 计数 / admit 队列 | 并发卡 |
| `Cards.ErrorRate5m` / `Requests5m` / `Cost15m` | `number` | 5m 聚合 | 消除 1s 抖动 |
| `Frame.Point` | `object` | 见下 | 客户端时序 |
| `Frame.StatusCodes` | `map[string]int64` | 1s 状态码计数 | 状态码 donut |
| `Frame.TopKeys` | `[]TopKey` | 5m 窗口 | Top Key |
| `Snapshot` | 同 `Point/StatusCodes/TopKeys` | 30s | 刷新/重连 |
| `recent_requests` | 追加 `key_name/ttft_ms/tokens/upstream_model/error_kind` | 现有 | 最近请求可定位 |

`Frame.Point` 建议结构（每 1s 一个，完成秒）：

```go
type Point struct {
    TS            int64   `json:"ts"`
    Requests      int64   `json:"requests"`
    OK            int64   `json:"ok"`
    Err4          int64   `json:"err4"`
    Err5          int64   `json:"err5"`
    TokensIn      int64   `json:"tokens_in"`       // 未命中输入
    CacheRead     int64   `json:"cache_read"`
    CacheWrite    int64   `json:"cache_write"`
    TokensOut     int64   `json:"tokens_out"`
    CostUSD       float64 `json:"cost_usd"`
    P50           int64   `json:"p50_ms"`
    P95           int64   `json:"p95_ms"`
    P99           int64   `json:"p99_ms"`
    TTFT_P95      int64   `json:"ttft_p95_ms"`
    Inflight      int     `json:"inflight"`
    Queued        int     `json:"queued"`
}
```

- `delta.point` 只发**已完成的那一秒**，避免当前秒不完整造成锯齿；图表 5s 聚合。
- `trend` 保留现有 5m 数组，供首屏 snapshot 立即画图，不必改结构。

### 10.3 P1：实时事件

| 事件/字段 | 位置 | 说明 |
|---|---|---|
| `LiveActive.Model` / `UpstreamModel` | `live.go:70-83` | 现有 `model` 已有但前端类型未声明；补 upstream |
| `LiveActive.TTFTMs` / `Tokens` / `Status` / `CostUSD` | 同上 | 行内实时 |
| `LiveActive.UserID` / `KeyID` | 同上 | 权限过滤与展示 |
| `first_token` | `live.go` 新方法 + `gateway` 埋点 | 首 token 时 publish，带 `ttft_ms` |
| `delta` | `live.go` 新方法 + `gateway` 流式解析 | 文本/ token 增量；服务端按 50ms 合并 |
| `request_end` 增补 | `gateway.go:996-1009` | 已有 `ttft_ms/usage/cost`，补 `status/error.kind/finish_reason` |
| `heartbeat` | `live.go` 定时器 | `active/queue_depth/dropped_total` |
| `dropped` | `live.go` | 明确丢弃数量，替代“下一条事件带 dropped”的隐式协议 |
| `state` 增补 | `internal/api/admin.go:397-415` | `active[]` 新字段、`subscription`、`server_time`、`queue_depth` |
| `/api/live/ws` | `internal/api` 新增 handler | 与 SSE 同事件；限流、鉴权、按 user 过滤 |
| 权限过滤 | `live.go` 订阅者结构 | `subscriber{userID, role, route, text}`；publish 时逐订阅者过滤 |
| 文本上限 | `live.go` + gateway | 每请求 64KB、每事件 512B、全局最多 200 条 active 文本 |

**Go 埋点位置**

- `internal/gateway/stream.go` 的 relay 循环里已解析每个 SSE chunk；在提取到文本片段处调用 `h.live.Delta(st.id, text, tokens)`，并限制“每 50ms 一次”；
- 首 token 在设置 `st.ttftMs` 处调用 `h.live.FirstToken(st.id, st.ttftMs)`；
- `gateway.finishLive()`（`gateway.go:979`）已有 `usage`/`ttft`/`cost`，补 `status` 与 `error.kind` 后 publish；
- 文本发送前调用 `redact.Engine`（现有）并截断；不要复用 `narrative` 的字符串。

### 10.4 契约兼容性检查表

| 现有字段/事件 | 处理 |
|---|---|
| `/api/dashboard/ws` 帧 `snapshot/delta/heartbeat/alert` | 不变；只加 optional 字段 |
| `cards.qps/tokens/error_rate/latency_ms/active_streams/cost_usd_per_min` | 不变；新增 5m 口径字段，旧字段继续维护 |
| `trend` / `top_routes` / `top_models` / `recent_requests` / `providers` | 不变；新增字段 |
| `seq` + `{"type":"resync"}` | 不变；live 复用 |
| `/api/live/stream` SSE 事件名 | 不变；新增 `first_token/delta/heartbeat/dropped`，旧客户端忽略 |
| `/api/live/state` 结构 | 不变；`active[]` 加字段 |
| `AdminOnly` / `authorized()` | 不变；新增普通用户实时视图时显式按 user 过滤 |
| 用量 `/api/usage?group_by=hour` | 不变；24h/7d 直接复用 |

---

## 11. 性能与容量预算

| 项 | 预算 | 说明 |
|---|---|---|
| dashboard delta | ≤2KB/帧/连接，1 帧/s | 现 ≈1.1KB；加 point/status/top keys 后 ≈1.7KB；100 连接 ≈170KB/s |
| dashboard snapshot | ≤32KB，30s/连接 | 现有测试已限制 32KB（`dashboard_test.go`） |
| live delta | ≤600B/事件；每请求 10–20 事件/s | 50ms 合并；text ≤512B |
| live 连接 | 全局 ≤20、每用户 ≤4 | 超出 429；管理员默认只订阅当前路由/前 50 条活跃 |
| 客户端文本 | 64KB/请求，200 条 active | 超出丢最旧并提示截断 |
| 客户端时序 | 3600 点 ≈430KB | 1h；5m/1h 不查库 |
| ECharts 实例 | ≤12/页 | 6 KPI sparkline 用 SVG，不占实例 |
| 渲染 | 图表 1s、行 250ms、文本 50ms | 所有更新走 rAF/批量，不逐 token setState |
| 无帧判定 | 3s 黄、15s 红 | 心跳 15s；delta 1s |
| 慢客户端 | 队列 >80% 丢 delta；>1000 断开 | start/end 不丢 |

**压测场景**

- 50 条并发流 × 10 分钟，2 个管理员实时页：网关 CPU、内存、GC、丢弃率；
- 100 个 dashboard WS 连接 × 1s 帧：单核 CPU 与分配；
- `go test -race` + `-bench` 比较加字段前后的 `tick()` 分配。

---

## 12. 验收标准

### 功能

- [ ] 打开 `/` 2s 内看到 6 格 KPI 与至少 5 张图有数据；切换 5m/1h/24h/7d 不白屏、不重新登录。
- [ ] 请求量图能区分 2xx/4xx/5xx；错误率与 Top 路由的失败数口径一致（5m）。
- [ ] 延迟图同时显示 P50/P95/P99 与首 token P95；桶化时显示 `≈` 与桶宽。
- [ ] 状态码 donut、Top 模型（上游名）、Top 路由、Top Key、上游健康均有数据/空态。
- [ ] 空、加载、错误、降级、过期五种状态可复现；错误态不清空旧图、不写 0。
- [ ] 实时页 in-flight 行含状态/模型/上游/路由/Key/TTFT/token/速率/耗时；TTFT 首 token 后不再变。
- [ ] 选中请求后文本在 100ms 内开始滚动；50ms 合并；自动滚动可暂停；清屏/暂停/恢复可用。
- [ ] 普通用户只看到自己的请求，正文锁定；管理员可见全部（脱敏）。
- [ ] 背压时显示丢弃数，start/end 不丢；强制重同步后文本与状态一致。
- [ ] 断线指数退避重连，恢复后 snapshot 对齐，seq 缺口自动 resync。
- [ ] 暗色、430px、1024px 三种视口无横向滚动、无文字截断、图表可读。
- [ ] 打开实时页 + 持续流量 10 分钟，网关不崩溃（P0 回归）。

### 工程

- [ ] `go test -race ./internal/live ./internal/dashboard` 通过。
- [ ] dashboard 帧 ≤32KB；live delta ≤600B；新增字段全部 optional。
- [ ] `npm run build`、lint、i18n key 检查通过。
- [ ] 现有 API/WS 契约回归：旧 SSE 客户端、旧 dashboard 客户端仍可工作。
- [ ] 组件单测：`useTrafficSeries` 聚合、`chart-options` 纯函数、`useLiveStream` 的 pause/dropped/resync。

---

## 13. 实施顺序（按依赖，不排期）

1. **P0 竞态修复**：live hub clone + 订阅者副本 + handler 复制；补 `-race` 测试。先合入，否则实时页不可用。
2. **仪表盘数据面**：`Request` 补 cache/ttft/key/upstream/status；`Point/StatusCodes/TopKeys`；`cards` 5m 口径；修正 Top 模型；扩大分位精度。保持旧字段。
3. **仪表盘前端**：`useTrafficSeries` → `PulseStrip` → 9 张图 + 3 个排行 → 状态/响应式/暗色；删旧重复列表。
4. **实时页骨架**：`LiveActive` 补字段、`first_token`、`request_end` 增补；in-flight 表 + KPI 先上线（不含正文）。
5. **正文增量**：gateway delta 埋点、`/api/live/ws`、50ms 合并、64KB 上限、脱敏、权限过滤；token 面板与背压 UI。
6. **体验收尾**：暂停/清屏/重连/空态/键盘/下钻；性能压测；旧实时拓扑保留为 Tab。

---

## 14. 原型、线框与截图索引

### 可交互原型（本地静态，ECharts 真实渲染）

- [仪表盘原型](prototype/dashboard.html)：范围切换、主题切换、演示状态（正常/加载/空/错误/降级）、图表下钻提示
- [实时会话原型](prototype/live.html)：模拟 start/delta/end/heartbeat，in-flight 表、token 流、暂停/清屏/脱敏/用户视图/背压/断线

> 原型用 mock 数据与定时器模拟 WS；仅用于评审布局/交互/状态，不代表最终数据精度。

### 线框

- [仪表盘线框](wireframe-dashboard.svg)
- [实时会话线框](wireframe-live.svg)

### 截图

| 文件 | 说明 |
|---|---|
| `screens/current-dashboard-light.png` | 现状仪表盘（浅色） |
| `screens/current-dashboard-dark.png` | 现状仪表盘（暗色，P50/P95/P99 桶化） |
| `screens/current-live-light.png` | 现状实时页（只有拓扑与 1s 计数） |
| `screens/current-dashboard-mobile.png` | 现状移动端（列表占满首屏） |
| `screens/proto-dashboard-light.png` | 方案仪表盘（浅色） |
| `screens/proto-dashboard-dark.png` | 方案仪表盘（暗色） |
| `screens/proto-dashboard-empty.png` | 空状态 |
| `screens/proto-dashboard-loading.png` | 加载骨架 |
| `screens/proto-dashboard-mobile.png` | 方案移动端 |
| `screens/proto-live-light.png` | 方案实时页（浅色，9 条在途 + token 流） |
| `screens/proto-live-dark.png` | 方案实时页（暗色） |
| `screens/proto-live-user.png` | 普通用户视图（范围 + 正文锁） |
| `screens/proto-live-paused.png` | 暂停（缓冲事件） |
| `screens/proto-live-backpressure.png` | 背压（丢弃计数 + 重同步） |
| `screens/proto-live-mobile.png` | 方案移动端 |

---

## 15. 附录

### 15.1 现状 delta 帧（实测节选）

```json
{
  "type": "delta", "ts": 1765881723000, "seq": 812,
  "cards": {
    "qps": 0.1, "tokens_per_s": 0,
    "error_rate": 0, "latency_ms": {"p50": 2000, "p95": 5000, "p99": 10000},
    "active_streams": 0, "cost_usd_per_min": 0.0004
  },
  "top_routes": [{"route": "chat-fast", "requests": 151, "errors": 2, "p95_ms": 5000, "tokens": 331455, "cost_usd": 0.2}],
  "top_models": [{"model": "chat-fast", "requests": 151, "errors": 2, "p95_ms": 5000, "tokens": 331455, "cost_usd": 0.2}],
  "recent_requests": [{"route": "chat-fast", "model": "chat-fast", "status": 200, "duration_ms": 2300, "stream": true}]
}
```

可见：`latency_ms` 是桶上界；`top_models[].model` 与路由同名；没有 `point`、没有状态码分布、没有 key。

### 15.2 现状前端取数路径

- `use-dashboard-stream.ts:93-130`：`delta` 只 `setFrame`，不累积历史；`snapshot` 替换；`seq` 缺口触发 `resync`；`dropped` 未展示。
- `use-dashboard-stream.ts:216-225`：页面隐藏时暂停，但 1s 帧继续到达，恢复后直接覆盖。
- `features/live/index.tsx:62-70`：每个 live 事件 `refreshSoon()`，1s 防抖后全量 `/api/live/state`；`request_end` 只读 `narrative`。
- `features/live/index.tsx:101-111`：`end` 事件触发刷新，但不展示 TTFT/usage。

### 15.3 新增 i18n 文案（示例）

中文 / 英文 key：`请求速率`/`Requests/s`、`错误预算`/`Error budget`、`首 token P95`/`TTFT P95`、`并发与背压`/`Concurrency & backpressure`、`缓存命中率`/`Cache hit rate`、`背压丢帧`/`Backpressure drops`、`普通用户不返回上游正文`/`Upstream text is not exposed to users`、`仅流式`/`Streaming only`、`跟随最新`/`Follow latest`、`强制重同步`/`Force resync`、`已暂停 · 缓冲`/`Paused · buffered`。

> 新增文案必须同时加到 `web/src/i18n/zh/workbench.ts` 与 `en/workbench.ts`，并跑 i18n key 一致性测试。

### 15.4 P0 复现栈摘要

持续流量下打开 `/console/live`，1–2 秒内网关退出；两次复现。栈摘要（省略 goroutine 编号与地址）：

```text
fatal error: concurrent map iteration and map write

api.(*API).LiveStream
  internal/api/admin.go:427-433     // payload := ev.Data; payload["dropped"]=...; writeSSE(json.Marshal)
live.(*Hub).update
  internal/live/live.go:351-358     // 原地 patch h.active[id]
live.(*Hub).RequestStart
  internal/live/live.go:80-82       // entry 同时进 active 和 publish
```

修复后建议保留这条回归用例：两个 SSE 订阅者 + 50 条并发流 + `go test -race`，持续 30s。

### 15.5 组件 → 字段 → 事件 实施清单

| UI 单元 | 需要的字段/事件 | 现状 | 优先级 |
|---|---|---|---|
| `PulseStrip` | `cards.qps/p95_ms/error_rate_5m/tokens_per_s/inflight/queued/cost_per_min_usd` | 部分有；5m 口径/并发/首 token 缺 | P1 |
| 请求量+错误率 | `delta.point.requests/ok/err4/err5` | 只有 1s cards | P1 |
| 状态码 donut | `delta.status_codes` | 无 | P1 |
| 延迟分位 | `point.p50/p95/p99/ttft_p95` + 精度 | 有但桶化 | P1 |
| Token 吞吐 | `point.tokens_in/cache_read/cache_write/tokens_out` | 仅 tokens 总数 | P1 |
| 成本 | `point.cost_usd` + 模型价格 | 有 cards 成本，无时序 | P1 |
| 缓存命中 | `point.cache_read/cache_write`、`cards.cache_hit_rate_5m` | 无 | P1 |
| 并发/背压 | `cards.inflight/queued/max_concurrency` | 只有 active_streams | P1 |
| Top 模型 | `top_models[].upstream_model/requests/tokens/cost/p95` | 有，但模型=路由名 | P1 |
| Top 路由 | `top_routes[]`（现有） | 有 | 复用 |
| Top Key | `top_keys[].key_id/key_name/requests/tokens/cost/error_rate` | 无 | P1 |
| 上游健康 | `providers[]` + `cooldown_until` | 有 | 复用 |
| in-flight 表 | `state.active[]` + `first_token` + `request_end` | 缺 ttft/tokens/status | P1/P2 |
| token 流面板 | `delta.text/tokens` + `redacted` | 无 | P2 |
| 吞吐 mini 图 | 客户端从 `first_token/delta/end` 派生 | 无 | P2 |
| 事件/背压面板 | `heartbeat.queue_depth/dropped_total`、`dropped` | 无 | P2 |
| 最近完成 | `request_end.usage/cost/ttft/error` | 有但前端未用 | P2 |

### 15.6 关键参考

- `internal/dashboard/dashboard.go:223`（1s ticker）、`:387-435`（tick 组帧）、`:528-537`（cards）、`:592-642`（Top）、`:644-664`（quantile 桶上界）
- `internal/live/live.go:70-83`（RequestStart 共享 map）、`:351-376`（update/publish）
- `internal/api/admin.go:397-433`（LiveStream 改共享 map）
- `internal/api/dashboard.go:14-104`（WS/SSE 帧）
- `internal/gateway/gateway.go:844-851`（Model 取 st.model）、`:979-1009`（finishLive 已有 ttft/usage/cost）
- `web/src/features/dashboard/use-dashboard-stream.ts`、`web/src/features/live/index.tsx`、`web/src/components/charts/echart.tsx`
- `web/src/styles/theme.css`（颜色 token）、`web/src/i18n/*/workbench.ts`（文案）

---

## 16. 一句话给实现同学

**先把 live hub 的 map 竞态修掉；然后把 dashboard 的 1 秒帧扩成 `point + status_codes + top_keys`，前端用 1s 环形缓冲画 5s 图；最后给 live 加 `first_token/delta/end/heartbeat` 和 `/api/live/ws`，正文只对管理员/本人、只走内存、50ms 合并、64KB 上限。** 这样用户打开页面看到的是趋势和正在输出的 token，而不是一堆 5.00s 的数字卡。
