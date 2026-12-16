import { describe, expect, it } from 'vitest'
import type { ChartTotals, DashboardCards, RecentRequest } from './types'
import {
  appendSample, cacheHitRate, cacheHourly, livePoints, mergeRecent, redactSnippet, sampleFromCards, shortId,
  statusSlices, statusSlicesFromTop, totalsCacheRate,
} from './derive'

const cards: DashboardCards = {
  qps: 12, p50_ms: 120, p95_ms: 800, p99_ms: 2400, tokens_per_s: 4200,
  error_rate: 0.02, active_streams: 3, cost_usd_per_min: 0.35,
}

const row = (id: string, status: number, ts = 1): RecentRequest => ({
  id, ts, route: 'r', model: 'm', status, duration_ms: 10, stream: false, cost_usd: 0,
})

describe('dashboard samples', () => {
  it('maps cards and optional realtime fields', () => {
    const s = sampleFromCards({ ...cards, inflight: 7, cache_hit_rate: 0.6, tokens_in_per_s: 3000, tokens_out_per_s: 1200 }, 1000)
    expect(s).toMatchObject({ ts: 1000, qps: 12, tokens: 4200, tokensIn: 3000, tokensOut: 1200, inflight: 7, cacheHit: 0.6 })
    const bare = sampleFromCards(cards, 2000)
    expect(bare.tokensIn).toBeNull()
    expect(bare.inflight).toBeNull()
    expect(bare.cacheHit).toBeNull()
  })

  it('replaces a same-millisecond sample and caps the buffer', () => {
    const first = sampleFromCards(cards, 1000)
    const second = sampleFromCards({ ...cards, qps: 99 }, 1000)
    expect(appendSample([first], second)).toEqual([second])
    const many = Array.from({ length: 5 }, (_, i) => sampleFromCards(cards, i))
    expect(appendSample(many, sampleFromCards(cards, 99), 3).map((s) => s.ts)).toEqual([3, 4, 99])
  })

  it('merges recent requests without duplicates and keeps newest first', () => {
    const prev = [row('a', 200), row('b', 500)]
    const next = mergeRecent(prev, [row('b', 500), row('c', 404), row('a', 200)])
    expect(next.map((r) => r.id)).toEqual(['c', 'a', 'b'])
    expect(mergeRecent(prev, [])).toBe(prev)
    expect(mergeRecent([], Array.from({ length: 5 }, (_, i) => row(String(i), 200)), 3)).toHaveLength(3)
  })
})

describe('status slices', () => {
  it('groups recent requests by class and marks them approximate', () => {
    const result = statusSlices([row('a', 200), row('b', 204), row('c', 429), row('d', 503)])
    expect(result.exact).toBe(false)
    expect(result.total).toBe(4)
    expect(result.slices).toEqual([{ name: '2xx', count: 2 }, { name: '4xx', count: 1 }, { name: '5xx', count: 1 }])
  })

  it('prefers an aggregate from the backend', () => {
    const result = statusSlices([row('a', 200)], { 200: 90, 429: 8, 500: 2 })
    expect(result.exact).toBe(true)
    expect(result.total).toBe(100)
    expect(result.slices).toEqual([{ name: '2xx', count: 90 }, { name: '4xx', count: 8 }, { name: '5xx', count: 2 }])
  })

  it('ignores invalid aggregate entries', () => {
    expect(statusSlices([], { bad: 2 }).slices).toEqual([])
  })

  it('uses top_statuses as an exact 5-minute aggregate', () => {
    const result = statusSlicesFromTop([{ status: 200, requests: 40, errors: 0 }, { status: 502, requests: 2, errors: 2 }])
    expect(result.exact).toBe(true)
    expect(result.total).toBe(42)
    expect(result.slices).toEqual([{ name: '2xx', count: 40 }, { name: '5xx', count: 2 }])
  })
})

describe('chart series', () => {
  it('prefers charts.series over client samples', () => {
    const series = [{
      ts: 1000, requests: 3, tokens: 300, errors: 1, error_rate: 0.33, cost_usd: 0.01,
      p50_ms: 100, p95_ms: 500, cache_hits: 1, cache_read_tokens: 50, concurrency: 4, streams: 2,
    }]
    const points = livePoints(series, [sampleFromCards(cards, 2000)])
    expect(points).toHaveLength(1)
    expect(points[0]).toMatchObject({ ts: 1000, requests: 3, p99: null, concurrency: 4, streams: 2 })
  })

  it('falls back to samples when charts are absent', () => {
    const points = livePoints([], [sampleFromCards(cards, 2000)])
    expect(points[0]).toMatchObject({ requests: 12, tokens: 4200, p99: 2400, concurrency: 3 })
  })

  it('prefers totals cache hit rate over cards', () => {
    expect(totalsCacheRate(null, { ...cards, cache_hit_rate: 0.2 })).toBe(0.2)
    expect(totalsCacheRate({ cache_hit_rate: 0.4 } as ChartTotals, { ...cards, cache_hit_rate: 0.2 })).toBe(0.4)
    expect(totalsCacheRate(null, cards)).toBeNull()
  })
})

describe('cache', () => {
  it('uses input + cache read + cache write as the denominator', () => {
    expect(cacheHitRate({ input: 100, cache_read: 100, cache_write: 0 })).toBeCloseTo(0.5)
    expect(cacheHitRate({ input: 0, cache_read: 0, cache_write: 0 })).toBeNull()
    expect(cacheHitRate(null)).toBeNull()
  })

  it('builds 24 hourly points ending at the current hour', () => {
    const now = Date.UTC(2025, 0, 2, 12, 30)
    const hour = Math.floor(now / 3600e3) * 3600e3
    const points = cacheHourly([{ hour, requests: 1, errors: 0, input: 30, output: 10, cache_read: 70, cache_write: 0, cost: 0, duration_ms: 1 }], now)
    expect(points).toHaveLength(24)
    expect(points[23].ts).toBe(hour)
    expect(points[23].cacheRead).toBe(70)
    expect(points[23].uncached).toBe(30)
    expect(points[23].rate).toBeCloseTo(0.7)
    expect(points[22].rate).toBeNull()
  })
})

describe('redaction', () => {
  it('masks emails, keys, bearers, phones, cards and long ids', () => {
    const input = 'mail a.b@example.com key sk-abcdef123456 bearer Bearer abcdefgh123456 phone 13800138000 card 4111 1111 1111 1111 id 0123456789abcdef0123456789abcdef'
    const out = redactSnippet(input)
    expect(out.redacted).toBe(true)
    expect(out.text).not.toContain('a.b@example.com')
    expect(out.text).not.toContain('sk-abcdef123456')
    expect(out.text).not.toContain('13800138000')
    expect(out.text).not.toContain('4111')
    expect(out.text).toContain('[email]')
    expect(out.text).toContain('[key]')
    expect(out.text).toContain('[phone]')
  })

  it('truncates long text and leaves clean text untouched', () => {
    expect(redactSnippet('hello')).toEqual({ text: 'hello', redacted: false })
    const out = redactSnippet('x'.repeat(400), 10)
    expect(out.text).toBe(`${'x'.repeat(10)}…`)
    expect(out.redacted).toBe(false)
  })
})

describe('shortId', () => {
  it('keeps short ids and shortens long ones', () => {
    expect(shortId('abc')).toBe('abc')
    expect(shortId('0123456789abcdef')).toBe('…abcdef')
  })
})
