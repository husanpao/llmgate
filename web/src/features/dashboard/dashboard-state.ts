// 仪表盘帧的纯 reducer：WS/SSE 收到的 JSON 帧序列 → 页面状态。
// 不依赖 React / DOM，测试里可以直接喂 mock WS 帧。

import { appendSample, mergeChartSeries, mergeRecent, redactSnippet, sampleFromCards } from './derive'
import type {
  AlertFrame, ChartPoint, ChartTotals, DashboardAlert, DashboardCards, DashboardFrame, DashboardSample,
  DataFrame, DeltaEntry, ProviderHealth, RecentRequest, SessionFrame, SessionRow, TopKey, TopModel, TopRoute, TopStatus,
} from './types'

export interface DashboardData {
  seq: number
  cards: DashboardCards | null
  chartSeries: ChartPoint[]
  chartTotals: ChartTotals | null
  hasChartSchema: boolean
  samples: DashboardSample[]
  topRoutes: TopRoute[]
  topModels: TopModel[]
  topKeys: TopKey[]
  topStatuses: TopStatus[]
  recent: RecentRequest[]
  health: ProviderHealth[]
  alerts: DashboardAlert[]
  sessions: Record<string, SessionRow>
  deltas: DeltaEntry[]
  sessionDropped: number
  frameCounts: Record<string, number>
  sessionEventCounts: Record<string, number>
  requests24: number
  cost24: number
  lastAt: number
  lastSessionAt: number
}

export function createDashboardData(): DashboardData {
  return {
    seq: 0,
    cards: null,
    chartSeries: [],
    chartTotals: null,
    hasChartSchema: false,
    samples: [],
    topRoutes: [],
    topModels: [],
    topKeys: [],
    topStatuses: [],
    recent: [],
    health: [],
    alerts: [],
    sessions: {},
    deltas: [],
    sessionDropped: 0,
    frameCounts: {},
    sessionEventCounts: {},
    requests24: 0,
    cost24: 0,
    lastAt: 0,
    lastSessionAt: 0,
  }
}

export interface ReduceResult {
  state: DashboardData
  /** 帧序号跳变或 dropped>0：调用方应发送 resync 或重连。 */
  resync: boolean
}

const MAX_SESSION_TEXT = 64 * 1024
const MAX_DELTA_LOG = 300
const DONE_KEEP_MS = 60_000
const ACTIVE_KEEP_MS = 5 * 60_000

export function applyDashboardFrame(prev: DashboardData, frame: DashboardFrame): ReduceResult {
  const counts = { ...prev.frameCounts, [frame.type]: (prev.frameCounts[frame.type] ?? 0) + 1 }
  if (frame.type === 'session') {
    return { state: applySessionFrame({ ...prev, frameCounts: counts }, frame as SessionFrame), resync: false }
  }
  if (frame.type === 'alert') {
    const a = frame as AlertFrame
    return {
      state: {
        ...prev,
        frameCounts: counts,
        lastAt: frame.ts || Date.now(),
        alerts: [{ level: a.level, code: a.code, message: a.message, ts: a.ts }, ...prev.alerts].slice(0, 5),
      },
      resync: false,
    }
  }
  if (frame.type !== 'snapshot' && frame.type !== 'delta') {
    return { state: { ...prev, frameCounts: counts, lastAt: frame.ts || Date.now() }, resync: false }
  }

  const f = frame as DataFrame
  const now = frame.ts || Date.now()
  const gap = prev.seq !== 0 && f.seq > prev.seq + 1
  const resync = gap || (f.dropped ?? 0) > 0

  let next: DashboardData = {
    ...prev,
    frameCounts: counts,
    seq: f.seq,
    lastAt: now,
    sessionDropped: Math.max(prev.sessionDropped, f.session_dropped ?? 0),
    alerts: prev.alerts,
  }

  if (f.cards) {
    next.cards = f.cards
    if (!f.charts) next.samples = appendSample(prev.samples, sampleFromCards(f.cards, now))
  }
  if (f.charts) {
    next.hasChartSchema = true
    next.chartSeries = mergeChartSeries(prev.chartSeries, f.charts.series, f.type === 'snapshot')
    next.chartTotals = f.charts.totals
  }
  if (f.top_routes) next.topRoutes = f.top_routes
  if (f.top_models) next.topModels = f.top_models
  if (f.top_keys) next.topKeys = f.top_keys
  if (f.top_statuses) next.topStatuses = f.top_statuses
  if (f.recent_requests?.length) next.recent = mergeRecent(prev.recent, f.recent_requests)
  if (f.type === 'snapshot') {
    if (f.provider_health) next.health = f.provider_health
    if (f.requests_24h != null) next.requests24 = f.requests_24h
    if (f.cost_usd_24h != null) next.cost24 = f.cost_usd_24h
  }
  next.sessions = pruneSessions(prev.sessions, now)
  return { state: next, resync }
}

function applySessionFrame(prev: DashboardData, frame: SessionFrame): DashboardData {
  const s = frame.session
  if (!s?.request_id) return prev
  const now = frame.ts || Date.now()
  const row = prev.sessions[s.request_id]
  const base: SessionRow = row ?? {
    requestId: s.request_id,
    model: s.model,
    upstreamModel: s.upstream_model ?? '',
    route: s.route,
    key: s.key,
    user: s.user ?? '',
    status: 0,
    stream: s.stream,
    ttftMs: 0,
    tokens: 0,
    inputTokens: 0,
    outputTokens: 0,
    elapsedMs: 0,
    costUsd: 0,
    startedAt: now,
    updatedAt: now,
    text: '',
    truncated: false,
    done: false,
    hasFirstToken: false,
    rate: 0,
    rateHistory: [],
    deltaCount: 0,
    error: '',
  }

  let next: SessionRow = {
    ...base,
    model: s.model || base.model,
    upstreamModel: s.upstream_model ?? base.upstreamModel,
    route: s.route || base.route,
    key: s.key || base.key,
    user: s.user ?? base.user,
    status: s.status || base.status,
    stream: s.stream,
    ttftMs: s.ttft_ms || base.ttftMs,
    tokens: s.tokens || base.tokens,
    inputTokens: s.input_tokens ?? base.inputTokens,
    outputTokens: s.output_tokens ?? base.outputTokens,
    elapsedMs: s.elapsed_ms || base.elapsedMs,
    costUsd: s.cost_usd ?? base.costUsd,
    error: s.error ?? s.error_kind ?? base.error,
    updatedAt: now,
    truncated: base.truncated || s.truncated === true,
  }
  let deltas = prev.deltas
  const sessionDropped = Math.max(prev.sessionDropped, frame.session_dropped ?? 0)
  const eventCounts = {
    ...prev.sessionEventCounts,
    [s.event]: (prev.sessionEventCounts[s.event] ?? 0) + 1,
  }

  if (s.event === 'start') {
    next = {
      ...next,
      startedAt: now,
      status: 0,
      tokens: 0,
      inputTokens: 0,
      outputTokens: 0,
      elapsedMs: 0,
      costUsd: 0,
      ttftMs: 0,
      text: '',
      done: false,
      hasFirstToken: false,
      truncated: false,
      rate: 0,
      rateHistory: [],
      deltaCount: 0,
      error: '',
    }
  } else if (s.event === 'first_token') {
    next.hasFirstToken = true
  } else if (s.event === 'delta') {
    next.hasFirstToken = true
    if (s.delta) {
      const clean = redactSnippet(s.delta, MAX_SESSION_TEXT)
      const merged = `${base.text}${clean.text}`
      next.text = merged.length > MAX_SESSION_TEXT ? merged.slice(merged.length - MAX_SESSION_TEXT) : merged
      next.truncated = next.truncated || clean.redacted || merged.length > MAX_SESSION_TEXT
      const tokenDelta = s.tokens > base.tokens ? s.tokens - base.tokens : Math.max(1, Math.round(s.delta.length / 4))
      const dt = Math.max(0.05, (now - base.updatedAt) / 1000)
      const instant = tokenDelta / dt
      next.rate = base.rate > 0 ? base.rate * 0.55 + instant * 0.45 : instant
      next.rateHistory = [...base.rateHistory, Math.round(next.rate)].slice(-12)
      next.deltaCount = base.deltaCount + 1
      const entry: DeltaEntry = {
        key: `${s.request_id}-${now}-${prev.deltas.length}`,
        requestId: s.request_id,
        ts: now,
        text: clean.text,
        tokens: tokenDelta,
        redacted: clean.redacted,
        done: false,
      }
      deltas = [...prev.deltas, entry].slice(-MAX_DELTA_LOG)
    }
  } else if (s.event === 'end') {
    next.done = true
    next.rate = 0
    next.tokens = s.tokens || base.tokens
    next.inputTokens = s.input_tokens ?? base.inputTokens
    next.outputTokens = s.output_tokens ?? base.outputTokens
    next.elapsedMs = s.elapsed_ms || base.elapsedMs
    next.costUsd = s.cost_usd ?? base.costUsd
    next.status = s.status
    next.error = s.error ?? s.error_kind ?? base.error
  }

  return {
    ...prev,
    lastAt: now,
    lastSessionAt: now,
    sessions: { ...prev.sessions, [s.request_id]: next },
    deltas,
    sessionDropped,
    sessionEventCounts: eventCounts,
  }
}

function pruneSessions(sessions: Record<string, SessionRow>, now: number): Record<string, SessionRow> {
  let changed = false
  const out: Record<string, SessionRow> = {}
  for (const [id, row] of Object.entries(sessions)) {
    const keep = row.done ? now - row.updatedAt <= DONE_KEEP_MS : now - row.updatedAt <= ACTIVE_KEEP_MS
    if (keep) out[id] = row
    else changed = true
  }
  return changed ? out : sessions
}
