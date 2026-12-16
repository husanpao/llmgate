import { describe, expect, it } from 'vitest'
import { metricsFromSessions, percentile, totalSessionEvents } from './use-live-metrics'
import type { SessionRow } from '@/features/dashboard/types'

const session = (over: Partial<SessionRow>): SessionRow => ({
  requestId: 'req_1', model: 'gpt-x', upstreamModel: '', route: 'r', key: 'k', user: '',
  status: 0, stream: true, ttftMs: 0, tokens: 0, inputTokens: 0, outputTokens: 0, elapsedMs: 0,
  costUsd: 0, startedAt: 1, updatedAt: 2, text: '', truncated: false, done: false,
  hasFirstToken: false, rate: 0, rateHistory: [], deltaCount: 0, error: '', ...over,
})

describe('live metrics', () => {
  it('computes percentiles with nearest-rank', () => {
    expect(percentile([], 0.95)).toBe(0)
    expect(percentile([100, 200, 300, 400], 0.5)).toBe(200)
    expect(percentile([100, 200, 300, 400], 0.95)).toBe(400)
  })

  it('aggregates inflight, streaming, TTFT and rate', () => {
    const m = metricsFromSessions([
      session({ requestId: 'a', hasFirstToken: true, ttftMs: 100, rate: 20 }),
      session({ requestId: 'b', ttftMs: 300, rate: 0 }),
      session({ requestId: 'c', done: true, ttftMs: 200, tokens: 50, rate: 0 }),
    ], 3)
    expect(m.inflight).toBe(2)
    expect(m.streaming).toBe(1)
    expect(m.waiting).toBe(1)
    expect(m.ttftP50).toBe(200)
    expect(m.ttftP95).toBe(300)
    expect(m.tps).toBe(20)
    expect(m.dropped).toBe(3)
  })

  it('sums session event counters', () => {
    expect(totalSessionEvents({ start: 2, delta: 10, end: 2 })).toBe(14)
  })
})
