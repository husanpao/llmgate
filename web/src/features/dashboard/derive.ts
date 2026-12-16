// 仪表盘的纯计算：把每秒帧折成图表样本、状态码分布、缓存命中率与脱敏片段。
// 不依赖 React / DOM，便于单元测试。

import type { UsageRow } from '@/lib/api'
import type {
  ChartPoint, ChartTotals, DashboardCards, DashboardSample, LivePoint, RecentRequest, StatusClass, StatusSlice, TopStatus,
} from './types'

export const MAX_SAMPLES = 180
export const MAX_RECENT = 200
export const MAX_CHART_POINTS = 3600

/** charts.series[] → 图表统一坐标点 */
export function pointFromChart(p: ChartPoint): LivePoint {
  const err5 = p.err5 ?? p.errors
  const err4 = p.err4 ?? 0
  return {
    ts: p.ts,
    requests: p.requests,
    ok: p.ok ?? Math.max(0, p.requests - err4 - err5),
    err4,
    err5,
    tokens: p.tokens,
    tokensIn: p.tokens_in ?? null,
    tokensOut: p.tokens_out ?? null,
    cacheHits: p.cache_hits,
    cacheRead: p.cache_read_tokens,
    errors: p.errors,
    errorRate: p.error_rate,
    cost: p.cost_usd,
    p50: p.p50_ms,
    p95: p.p95_ms,
    p99: null,
    ttftP95: p.ttft_p95_ms ?? null,
    concurrency: p.concurrency,
    streams: p.streams,
    queued: p.queued ?? 0,
    maxConcurrency: p.max_concurrency ?? null,
  }
}

/** 旧后端按秒累积的样本 → 图表统一坐标点 */
export function pointFromSample(s: DashboardSample): LivePoint {
  const errors = Math.round(s.errorRate * s.qps)
  return {
    ts: s.ts,
    requests: s.qps,
    ok: Math.max(0, s.qps - errors),
    err4: 0,
    err5: errors,
    tokens: s.tokens,
    tokensIn: s.tokensIn,
    tokensOut: s.tokensOut,
    cacheHits: 0,
    cacheRead: 0,
    errors,
    errorRate: s.errorRate,
    cost: s.cost,
    p50: s.p50,
    p95: s.p95,
    p99: s.p99,
    ttftP95: null,
    concurrency: s.inflight ?? s.streams,
    streams: s.streams,
    queued: 0,
    maxConcurrency: null,
  }
}

/** 图表点优先用 charts.series，缺失时回退旧样本。 */
export function livePoints(series: ChartPoint[], samples: DashboardSample[]): LivePoint[] {
  return series.length > 0 ? series.map(pointFromChart) : samples.map(pointFromSample)
}

/** 按 ts 合并 charts.series；snapshot 直接替换，delta 覆盖同秒并保留最近 61 点。 */
export function mergeChartSeries(prev: ChartPoint[], incoming: ChartPoint[], replace: boolean): ChartPoint[] {
  if (incoming.length === 0) return prev
  const map = new Map<number, ChartPoint>()
  if (!replace) for (const p of prev) map.set(p.ts, p)
  for (const p of incoming) map.set(p.ts, p)
  const out = [...map.values()].sort((a, b) => a.ts - b.ts)
  return out.length > MAX_CHART_POINTS ? out.slice(out.length - MAX_CHART_POINTS) : out
}

/** charts.totals 的响应缓存命中率；缺失时回退旧 cards 字段。 */
export function totalsCacheRate(totals: ChartTotals | null, cards: DashboardCards | null): number | null {
  if (totals) return totals.cache_hit_rate
  if (cards?.cache_hit_rate != null) return cards.cache_hit_rate
  return null
}

export function sampleFromCards(cards: DashboardCards, ts: number): DashboardSample {
  return {
    ts,
    qps: cards.qps,
    tokens: cards.tokens_per_s,
    tokensIn: cards.tokens_in_per_s ?? null,
    tokensOut: cards.tokens_out_per_s ?? null,
    p50: cards.p50_ms,
    p95: cards.p95_ms,
    p99: cards.p99_ms,
    errorRate: cards.error_rate,
    cost: cards.cost_usd_per_min,
    streams: cards.active_streams,
    inflight: cards.inflight ?? null,
    cacheHit: cards.cache_hit_rate ?? null,
  }
}

/** 追加一个样本；同一毫秒（订阅时的快照与首个 delta）只保留后者。 */
export function appendSample(samples: DashboardSample[], sample: DashboardSample, max = MAX_SAMPLES): DashboardSample[] {
  const next = samples.length > 0 && samples[samples.length - 1].ts === sample.ts
    ? [...samples.slice(0, -1), sample]
    : [...samples, sample]
  return next.length > max ? next.slice(next.length - max) : next
}

/** 合并最近请求（新帧在前），按 id 去重并限制长度。 */
export function mergeRecent(prev: RecentRequest[], incoming: RecentRequest[], max = MAX_RECENT): RecentRequest[] {
  if (incoming.length === 0) return prev
  const seen = new Set(prev.map((r) => r.id))
  const fresh = incoming.filter((r) => !seen.has(r.id))
  if (fresh.length === 0) return prev
  return [...fresh, ...prev].slice(0, max)
}

/** top_statuses[]（5 分钟聚合）→ 状态码分布。 */
export function statusSlicesFromTop(rows: TopStatus[]): { slices: StatusSlice[]; exact: boolean; total: number } {
  const aggregate: Record<string, number> = {}
  for (const row of rows) {
    if (!Number.isFinite(row.status) || !Number.isFinite(row.requests) || row.requests <= 0) continue
    aggregate[String(row.status)] = row.requests
  }
  return statusSlices([], aggregate)
}

export function statusClass(code: number): StatusClass {
  if (code >= 200 && code < 300) return '2xx'
  if (code >= 300 && code < 400) return '3xx'
  if (code >= 400 && code < 500) return '4xx'
  if (code >= 500 && code < 600) return '5xx'
  return 'other'
}

/**
 * 状态码分布：优先用后端聚合（cards.status_codes）；没有时从最近请求近似统计。
 * exact=false 表示样本来自「最近 N 条请求」，不是完整窗口。
 */
export function statusSlices(recent: RecentRequest[], aggregate?: Record<string, number>): { slices: StatusSlice[]; exact: boolean; total: number } {
  const counts = new Map<StatusClass, number>()
  let total = 0
  if (aggregate && Object.keys(aggregate).length > 0) {
    for (const [raw, value] of Object.entries(aggregate)) {
      const code = Number(raw)
      const n = Number(value)
      if (!Number.isFinite(code) || !Number.isFinite(n) || n <= 0) continue
      const cls = statusClass(code)
      counts.set(cls, (counts.get(cls) ?? 0) + n)
      total += n
    }
  } else {
    for (const row of recent) {
      if (!Number.isFinite(row.status)) continue
      const cls = statusClass(row.status)
      counts.set(cls, (counts.get(cls) ?? 0) + 1)
      total++
    }
  }
  const order: StatusClass[] = ['2xx', '3xx', '4xx', '5xx', 'other']
  const slices = order.filter((c) => counts.has(c)).map((name) => ({ name, count: counts.get(name) ?? 0 }))
  return { slices, exact: Boolean(aggregate && Object.keys(aggregate).length > 0), total }
}

/** 输入口径与用量页一致：未命中输入 + 缓存读 + 缓存写。 */
export function cacheHitRate(row?: Partial<UsageRow> | null): number | null {
  if (!row) return null
  const input = (row.input ?? 0) + (row.cache_read ?? 0) + (row.cache_write ?? 0)
  if (input <= 0) return null
  return (row.cache_read ?? 0) / input
}

/** 最近 24 小时按小时的缓存命中曲线；hourly 行覆盖 15 天，这里只取最后 24 个整点。 */
export interface CachePoint {
  ts: number
  cacheRead: number
  uncached: number
  output: number
  rate: number | null
}

export function cacheHourly(rows: UsageRow[], now = Date.now()): CachePoint[] {
  const byHour = new Map(rows.map((r) => [r.hour ?? 0, r]))
  const hourStart = Math.floor(now / 3600e3) * 3600e3
  return Array.from({ length: 24 }, (_, i) => {
    const ts = hourStart - (23 - i) * 3600e3
    const row = byHour.get(ts)
    const cacheRead = row?.cache_read ?? 0
    const uncached = (row?.input ?? 0) + (row?.cache_write ?? 0)
    const denom = cacheRead + uncached
    return { ts, cacheRead, uncached, output: row?.output ?? 0, rate: denom > 0 ? cacheRead / denom : null }
  })
}

const EMAIL = /\b[A-Za-z0-9._%+-]+@[A-Za-z0-9.-]+\.[A-Za-z]{2,}\b/g
const BEARER = /\bBearer\s+[A-Za-z0-9._~+/-]{8,}=*/gi
const KEY = /\b(?:sk|lgk|lgs)-[A-Za-z0-9_-]{6,}\b/g
const PHONE = /\b1[3-9]\d{9}\b/g
const CARD = /\b\d{4}[ -]?\d{4}[ -]?\d{4}[ -]?\d{4}\b/g
const LONG_ID = /\b[a-f0-9]{24,}\b/gi

/**
 * 前端兜底脱敏：后端应在推送前完成脱敏，这里对 delta 文本再做一次替换，
 * 防止邮箱、Key、Bearer、手机号、卡号与长 ID 原样进入滚动区。
 */
export function redactSnippet(text: string, max = 280): { text: string; redacted: boolean } {
  if (!text) return { text: '', redacted: false }
  let out = text
    .replace(BEARER, 'Bearer [token]')
    .replace(KEY, '[key]')
    .replace(EMAIL, '[email]')
    .replace(PHONE, '[phone]')
    .replace(CARD, '[card]')
    .replace(LONG_ID, '[id]')
  const redacted = out !== text
  if (out.length > max) out = `${out.slice(0, max)}…`
  return { text: out, redacted }
}

/** 请求 ID / 会话 ID 只显示末 6 位，避免把完整标识铺在实时面板里。 */
export function shortId(id: string): string {
  return id.length <= 8 ? id : `…${id.slice(-6)}`
}
