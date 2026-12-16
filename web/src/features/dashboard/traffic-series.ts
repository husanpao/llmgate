import { byLocalDay, type UsageRow } from '@/lib/api'
import { tk } from '@/i18n'
import type { LivePoint } from './types'

export type TrafficRange = '5m' | '1h' | '24h' | '7d'

export const TRAFFIC_RANGES: { value: TrafficRange; label: string }[] = [
  { value: '5m', label: tk('实时 5 分钟') },
  { value: '1h', label: tk('1 小时') },
  { value: '24h', label: tk('24 小时') },
  { value: '7d', label: tk('7 天') },
]

export function rangeGranularity(range: TrafficRange): string {
  if (range === '5m') return '1s'
  if (range === '1h') return '15s'
  if (range === '24h') return '5m'
  return '1h'
}

/** 把小时用量行映射成图表点；无法区分的 4xx/5xx 归入 5xx。 */
export function pointFromUsage(row: UsageRow): LivePoint {
  const requests = row.requests
  const errors = Math.min(requests, row.errors)
  return {
    ts: row.hour ?? row.day ?? Date.now(),
    requests,
    ok: Math.max(0, requests - errors),
    err4: 0,
    err5: errors,
    tokens: row.input + row.cache_read + row.cache_write + row.output,
    tokensIn: row.input + row.cache_write,
    tokensOut: row.output,
    cacheHits: row.cache_hits ?? 0,
    cacheRead: row.cache_read,
    errors,
    errorRate: requests > 0 ? errors / requests : 0,
    cost: row.cost,
    p50: row.p50_ms ?? 0,
    p95: row.p95_ms ?? 0,
    p99: null,
    ttftP95: row.ttft_p95_ms ?? null,
    concurrency: row.streams ?? 0,
    streams: row.streams ?? 0,
    queued: 0,
    maxConcurrency: null,
  }
}

/** 最近 N 小时（按小时行）。 */
export function hourlyTraffic(rows: UsageRow[], hours = 24): LivePoint[] {
  const byHour = new Map(rows.map((r) => [r.hour ?? 0, r]))
  const end = Math.floor(Date.now() / 3600e3) * 3600e3
  const out: LivePoint[] = []
  for (let i = hours - 1; i >= 0; i--) {
    const h = end - i * 3600e3
    const row = byHour.get(h)
    if (row) out.push(pointFromUsage(row))
  }
  return out
}

/** 最近 N 天（本地时区，按小时行聚合）。 */
export function dailyTraffic(rows: UsageRow[], days = 7): LivePoint[] {
  const byDay = byLocalDay(rows)
  const today = new Date()
  today.setHours(0, 0, 0, 0)
  const out: LivePoint[] = []
  for (let i = days - 1; i >= 0; i--) {
    const d = new Date(today)
    d.setDate(d.getDate() - i)
    const row = byDay.get(d.getTime())
    if (row) out.push({ ...pointFromUsage(row), ts: d.getTime() })
  }
  return out
}

/** 按固定桶宽做平均降采样，保留首尾时间戳。 */
export function downsample(points: LivePoint[], max = 240): LivePoint[] {
  if (points.length <= max) return points
  const bucket = points.length / max
  const out: LivePoint[] = []
  for (let i = 0; i < max; i++) {
    const from = Math.floor(i * bucket)
    const to = Math.max(from + 1, Math.floor((i + 1) * bucket))
    const win = points.slice(from, to)
    const avg = (get: (p: LivePoint) => number) => win.reduce((s, p) => s + get(p), 0) / win.length
    const first = win[0]
    const last = win[win.length - 1]
    out.push({
      ...first,
      ts: last.ts,
      requests: avg((p) => p.requests),
      ok: avg((p) => p.ok),
      err4: avg((p) => p.err4),
      err5: avg((p) => p.err5),
      tokens: avg((p) => p.tokens),
      tokensIn: win.some((p) => p.tokensIn === null) ? null : avg((p) => p.tokensIn ?? 0),
      tokensOut: win.some((p) => p.tokensOut === null) ? null : avg((p) => p.tokensOut ?? 0),
      cacheHits: avg((p) => p.cacheHits),
      cacheRead: avg((p) => p.cacheRead),
      errors: avg((p) => p.errors),
      errorRate: avg((p) => p.errorRate),
      cost: avg((p) => p.cost),
      p50: avg((p) => p.p50),
      p95: avg((p) => p.p95),
      p99: win.some((p) => p.p99 === null) ? null : avg((p) => p.p99 ?? 0),
      ttftP95: win.some((p) => p.ttftP95 === null) ? null : avg((p) => p.ttftP95 ?? 0),
      concurrency: avg((p) => p.concurrency),
      streams: avg((p) => p.streams),
      queued: avg((p) => p.queued),
      maxConcurrency: win.some((p) => p.maxConcurrency === null) ? null : Math.max(...win.map((p) => p.maxConcurrency ?? 0)),
    })
  }
  return out
}

/** 范围 → 图表点；24h/7d 走已有小时用量，5m/1h 走 WS 环形缓冲。 */
export function trafficPoints(range: TrafficRange, streamPoints: LivePoint[], hourly: UsageRow[]): LivePoint[] {
  if (range === '24h') return hourlyTraffic(hourly, 24)
  if (range === '7d') return dailyTraffic(hourly, 7)
  if (range === '1h') {
    const cutoff = Date.now() - 3600e3
    const recent = streamPoints.filter((p) => p.ts >= cutoff)
    return downsample(recent.length > 0 ? recent : streamPoints, 240)
  }
  return downsample(streamPoints.slice(-60), 60)
}