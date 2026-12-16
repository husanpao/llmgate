// 仪表盘实时帧与实时会话事件的类型。
//
// 以 dashboard-realtime 83227ac 的 schema 为准；旧后端缺少 charts/session
// 字段时，前端回退到 cards 与客户端按秒累积的样本。

export interface DashboardCards {
  qps: number
  p50_ms: number
  p95_ms: number
  p99_ms: number
  tokens_per_s: number
  error_rate: number
  active_streams: number
  cost_usd_per_min: number
  requests_24h?: number
  cost_usd_24h?: number
  /** 旧后端兼容：输入 / 输出分开的每秒 token */
  tokens_in_per_s?: number
  tokens_out_per_s?: number
  cache_read_per_s?: number
  cache_hit_rate?: number
  inflight?: number
  status_codes?: Record<string, number>
}

/** charts.series[]：每秒一个点 */
export interface ChartPoint {
  ts: number
  requests: number
  tokens: number
  errors: number
  error_rate: number
  cost_usd: number
  p50_ms: number
  p95_ms: number
  cache_hits: number
  cache_read_tokens: number
  concurrency: number
  streams: number
  /** dashboard-realtime 后续可补：成功 / 4xx / 5xx 与首 token 分位 */
  ok?: number
  err4?: number
  err5?: number
  tokens_in?: number
  tokens_out?: number
  ttft_p95_ms?: number
  queued?: number
  max_concurrency?: number
}

/** charts.totals：5 分钟趋势窗口汇总 */
export interface ChartTotals {
  window_s: number
  requests: number
  input_tokens: number
  output_tokens: number
  tokens: number
  cache_read_tokens: number
  cache_write_tokens: number
  errors: number
  error_rate: number
  p50_ms: number
  p95_ms: number
  p99_ms: number
  cost_usd: number
  cache_hits: number
  cache_hit_rate: number
  inflight: number
  streams: number
  queued?: number
  max_concurrency?: number
  ttft_p50_ms?: number
  ttft_p95_ms?: number
}

export interface Charts {
  window_s: number
  series: ChartPoint[]
  totals: ChartTotals
}

export interface TopRoute { route: string; requests: number; errors: number; p95_ms: number; tokens?: number; cost_usd?: number }
export interface TopModel {
  model: string
  requests: number
  tokens: number
  upstream_model?: string
  errors?: number
  cost_usd?: number
  p95_ms?: number
}
export interface TopKey { key: string; requests: number; tokens: number; errors: number; cost_usd: number }
export interface TopStatus { status: number; requests: number; errors: number }
export interface RecentRequest {
  id: string
  ts: number
  route: string
  model: string
  status: number
  duration_ms: number
  stream: boolean
  cost_usd: number
}
export interface ProviderHealth {
  credential: string
  credential_name?: string
  upstream_model: string
  success_rate?: number | null
  avg_ms?: number | null
  cooldown_ms?: number
}

interface BaseFrame {
  type: string
  ts: number
  seq: number
  scope?: string
  dropped?: number
  session_dropped?: number
}
export interface DataFrame extends BaseFrame {
  type: 'snapshot' | 'delta'
  cards?: DashboardCards
  top_routes?: TopRoute[]
  top_models?: TopModel[]
  top_keys?: TopKey[]
  top_statuses?: TopStatus[]
  charts?: Charts
  recent_requests?: RecentRequest[]
  provider_health?: ProviderHealth[]
  requests_24h?: number
  cost_usd_24h?: number
}
export interface AlertFrame extends BaseFrame {
  type: 'alert'
  level: string
  code: string
  message: string
}

export type SessionEventKind = 'start' | 'first_token' | 'delta' | 'end'

/** session 帧里的 session 对象（dashboard-realtime schema） */
export interface SessionPayload {
  event: SessionEventKind
  request_id: string
  model: string
  route: string
  key: string
  status: number
  stream: boolean
  ttft_ms: number
  tokens: number
  input_tokens?: number
  output_tokens?: number
  elapsed_ms: number
  delta: string
  truncated?: boolean
  cost_usd?: number
  /** 后端后续可补：上游模型 / 凭证 / 用户 / 错误类型 */
  upstream_model?: string
  credential?: string
  user_id?: string
  user?: string
  error_kind?: string
  error?: string
}

export interface SessionFrame extends BaseFrame {
  type: 'session'
  session: SessionPayload
}

export type DashboardFrame = DataFrame | AlertFrame | SessionFrame | BaseFrame

export type DashboardMode = 'connecting' | 'ws' | 'sse' | 'poll' | 'paused'

export interface DashboardAlert { level: string; code: string; message: string; ts: number }

/** 客户端按秒累积的实时样本（旧后端图表回退） */
export interface DashboardSample {
  ts: number
  qps: number
  tokens: number
  tokensIn: number | null
  tokensOut: number | null
  p50: number
  p95: number
  p99: number
  errorRate: number
  cost: number
  streams: number
  inflight: number | null
  cacheHit: number | null
}

/** 图表统一使用的点：charts.series 或旧样本映射而来 */
export interface LivePoint {
  ts: number
  requests: number
  ok: number
  err4: number
  err5: number
  tokens: number
  tokensIn: number | null
  tokensOut: number | null
  cacheHits: number
  cacheRead: number
  errors: number
  errorRate: number
  cost: number
  p50: number
  p95: number
  p99: number | null
  ttftP95: number | null
  concurrency: number
  streams: number
  queued: number
  maxConcurrency: number | null
}

export type StatusClass = '2xx' | '3xx' | '4xx' | '5xx' | 'other'
export interface StatusSlice { name: StatusClass; count: number }

/** 实时会话行：由 session 帧的 start/first_token/delta/end 聚合成一行 */
export interface SessionRow {
  requestId: string
  model: string
  upstreamModel: string
  route: string
  key: string
  user: string
  status: number
  stream: boolean
  ttftMs: number
  tokens: number
  inputTokens: number
  outputTokens: number
  elapsedMs: number
  costUsd: number
  startedAt: number
  updatedAt: number
  text: string
  truncated: boolean
  done: boolean
  hasFirstToken: boolean
  rate: number
  rateHistory: number[]
  deltaCount: number
  error: string
}

// ---- 旧版实时会话（/api/live/stream）已不再由前端订阅 ----

/** 已脱敏、可直接渲染的一条 token / 文本增量 */
export interface DeltaEntry {
  key: string
  requestId: string
  ts: number
  text: string
  tokens: number
  redacted: boolean
  done: boolean
}
