import { describe, expect, it } from 'vitest'
import type { UsageRow } from '@/lib/api'
import { downsample, hourlyTraffic, pointFromUsage, trafficPoints } from './traffic-series'
import type { LivePoint } from './types'

const row = (hour: number, requests = 10, errors = 1): UsageRow => ({
  hour, requests, errors, input: 60, output: 20, cache_read: 20, cache_write: 0, cost: 0.05,
  duration_ms: 1000, streams: 2, cache_hits: 1, p50_ms: 100, p95_ms: 300, ttft_p95_ms: 200,
})

const point = (ts: number, requests: number): LivePoint => ({
  ts, requests, ok: requests, err4: 0, err5: 0, tokens: requests * 10, tokensIn: null, tokensOut: null,
  cacheHits: 0, cacheRead: 0, errors: 0, errorRate: 0, cost: 0, p50: 100, p95: 200, p99: null,
  ttftP95: null, concurrency: 1, streams: 1, queued: 0, maxConcurrency: null,
})

describe('traffic series', () => {
  it('maps usage rows into chart points', () => {
    const p = pointFromUsage(row(1000, 10, 2))
    expect(p).toMatchObject({ ts: 1000, requests: 10, errors: 2, ok: 8, err5: 2, tokensIn: 60, tokensOut: 20, cacheRead: 20 })
    expect(p.errorRate).toBeCloseTo(0.2)
  })

  it('keeps the last 24 hourly rows', () => {
    const hour = Math.floor(Date.now() / 3600e3) * 3600e3
    const points = hourlyTraffic([row(hour - 3600e3), row(hour)], 24)
    expect(points.length).toBeGreaterThanOrEqual(1)
    expect(points.every((p) => p.requests === 10)).toBe(true)
  })

  it('downsamples while preserving the time span', () => {
    const points = Array.from({ length: 1000 }, (_, i) => point(i * 1000, i))
    const out = downsample(points, 100)
    expect(out).toHaveLength(100)
    expect(out[0].ts).toBe(9_000)
    expect(out[out.length - 1].ts).toBe(999_000)
    expect(out[0].requests).toBeGreaterThan(0)
  })

  it('uses the last 60 points for 5m and filters 1h by timestamp', () => {
    const now = Date.now()
    const points = Array.from({ length: 100 }, (_, i) => point(now - (99 - i) * 1000, 1))
    expect(trafficPoints('5m', points, [])).toHaveLength(60)
    expect(trafficPoints('1h', points, [])).toHaveLength(100)
  })
})
