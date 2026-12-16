// 仪表盘实时帧与实时会话事件的类型。
//
// 必填字段与 internal/dashboard 当前输出一致；标注「预留」的字段来自
// dashboard-realtime 分支，后端未发送时前端自动退回现有字段或显示等待状态。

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
  /** 预留：输入 / 输出分开的每秒 token；缺失时用 tokens_per_s 合并显示 */
  tokens_in_per_s?: number
  tokens_out_per_s?: number
  /** 预留：最近 1 秒缓存读 token 与命中率（0..1） */
  cache_read_per_s?: number
  cache_hit_rate?: number
  /** 预留：全部 in-flight 请求数；active_streams 只统计流式请求 */
  inflight?: number
  /** 预留：状态码聚合，如 { "200": 120, "429": 2 } */
  status_codes?: Record<string, number>
}

export interface TopRoute { route: string; requests: number; errors: number; p95_ms: number }
export interface TopModel { model: string; requests: number; tokens: number }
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

interface BaseFrame { type: string; ts: number; seq: number; scope?: string; dropped?: number }
export interface DataFrame extends BaseFrame {
  type: 'snapshot' | 'delta'
  cards?: DashboardCards
  top_routes?: TopRoute[]
  top_models?: TopModel[]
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
export type DashboardFrame = DataFrame | AlertFrame | BaseFrame

export type DashboardMode = 'connecting' | 'ws' | 'sse' | 'poll' | 'paused'

export interface DashboardAlert { level: string; code: string; message: string; ts: number }

/** 客户端按秒累积的实时样本（图表与迷你趋势线共用） */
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

export type StatusClass = '2xx' | '3xx' | '4xx' | '5xx' | 'other'
export interface StatusSlice { name: StatusClass; count: number }

// ---- 实时会话（/api/live/stream） ----

export interface LiveActiveRequest {
  request_id: string
  route?: string
  model?: string
  client?: string | null
  key_id?: string
  key_name?: string | null
  user_id?: string
  started_at: number
  stream?: boolean
  state: 'waiting' | 'attempting'
  credential?: string
  credential_name?: string
  upstream_model?: string
}

export type RealtimeTransport = 'connecting' | 'sse' | 'poll' | 'paused' | 'off'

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
