import { describe, expect, it } from 'vitest'
import { applyDashboardFrame, createDashboardData } from './dashboard-state'
import type { ChartPoint, ChartTotals } from './types'

const point = (ts: number, requests: number): ChartPoint => ({
  ts, requests, tokens: requests * 100, errors: 0, error_rate: 0, cost_usd: 0.001,
  p50_ms: 100, p95_ms: 500, cache_hits: 0, cache_read_tokens: 0, concurrency: 1, streams: 1,
})

const totals = (requests: number): ChartTotals => ({
  window_s: 300, requests, input_tokens: requests * 80, output_tokens: requests * 20,
  tokens: requests * 100, cache_read_tokens: 0, cache_write_tokens: 0, errors: 0, error_rate: 0,
  p50_ms: 100, p95_ms: 500, p99_ms: 900, cost_usd: 0.1, cache_hits: 0, cache_hit_rate: 0,
  inflight: 2, streams: 1,
})

describe('mock WS frames', () => {
  it('replaces series on snapshot and merges deltas by ts', () => {
    let state = createDashboardData()
    const snapshot = {
      type: 'snapshot', ts: 1000, seq: 1, scope: 'admin',
      cards: { qps: 2, p50_ms: 100, p95_ms: 500, p99_ms: 900, tokens_per_s: 200, error_rate: 0, active_streams: 1, cost_usd_per_min: 0.01 },
      charts: { window_s: 300, series: [point(990, 2), point(1000, 2)], totals: totals(10) },
      top_keys: [{ key: 'k1', requests: 10, tokens: 1000, errors: 0, cost_usd: 0.1 }],
      top_statuses: [{ status: 200, requests: 10, errors: 0 }],
    }
    let result = applyDashboardFrame(state, JSON.parse(JSON.stringify(snapshot)))
    state = result.state
    expect(state.hasChartSchema).toBe(true)
    expect(state.chartSeries.map((p) => p.ts)).toEqual([990, 1000])
    expect(state.topKeys[0].key).toBe('k1')
    expect(state.topStatuses[0].status).toBe(200)

    result = applyDashboardFrame(state, JSON.parse(JSON.stringify({
      type: 'delta', ts: 1001, seq: 2, cards: { ...snapshot.cards, qps: 3 },
      charts: { window_s: 300, series: [point(1000, 5), point(1001, 3)], totals: totals(15) },
    })))
    state = result.state
    expect(result.resync).toBe(false)
    expect(state.chartSeries.map((p) => p.requests)).toEqual([2, 5, 3])
    expect(state.chartTotals?.requests).toBe(15)
    expect(state.samples).toHaveLength(0)
  })

  it('falls back to cards when charts is absent and flags sequence gaps', () => {
    let state = createDashboardData()
    const cards = { qps: 1, p50_ms: 10, p95_ms: 20, p99_ms: 30, tokens_per_s: 40, error_rate: 0, active_streams: 0, cost_usd_per_min: 0 }
    state = applyDashboardFrame(state, { type: 'snapshot', ts: 1000, seq: 10, cards, recent_requests: [] }).state
    expect(state.samples).toHaveLength(1)
    expect(state.hasChartSchema).toBe(false)
    const result = applyDashboardFrame(state, { type: 'delta', ts: 1001, seq: 13, cards })
    expect(result.resync).toBe(true)
    expect(result.state.samples).toHaveLength(2)
  })

  it('builds a session row from start, first_token, delta and end', () => {
    let state = createDashboardData()
    const base = { type: 'session', seq: 5, scope: 'admin' }
    state = applyDashboardFrame(state, JSON.parse(JSON.stringify({
      ...base, ts: 1000, session_dropped: 0,
      session: { event: 'start', request_id: 'req_abcdef123456', model: 'gpt-x', route: 'prod', key: 'main', status: 0, stream: true, elapsed_ms: 0, delta: '' },
    }))).state
    expect(state.sessions.req_abcdef123456.route).toBe('prod')
    expect(state.sessions.req_abcdef123456.done).toBe(false)

    state = applyDashboardFrame(state, JSON.parse(JSON.stringify({
      ...base, ts: 1200, session_dropped: 0,
      session: { event: 'first_token', request_id: 'req_abcdef123456', model: 'gpt-x', route: 'prod', key: 'main', status: 200, stream: true, ttft_ms: 200, tokens: 1, elapsed_ms: 200, delta: '' },
    }))).state
    expect(state.sessions.req_abcdef123456.ttftMs).toBe(200)
    expect(state.sessions.req_abcdef123456.hasFirstToken).toBe(true)

    state = applyDashboardFrame(state, JSON.parse(JSON.stringify({
      ...base, ts: 1400, session_dropped: 2,
      session: { event: 'delta', request_id: 'req_abcdef123456', model: 'gpt-x', route: 'prod', key: 'main', status: 200, stream: true, ttft_ms: 200, tokens: 9, elapsed_ms: 400, delta: 'hello user@example.com' },
    }))).state
    expect(state.deltas).toHaveLength(1)
    expect(state.deltas[0].tokens).toBe(8)
    expect(state.deltas[0].text).not.toContain('user@example.com')
    expect(state.sessions.req_abcdef123456.text).toContain('[email]')
    expect(state.sessionDropped).toBe(2)

    state = applyDashboardFrame(state, JSON.parse(JSON.stringify({
      ...base, ts: 1600, session_dropped: 2,
      session: { event: 'end', request_id: 'req_abcdef123456', model: 'gpt-x', route: 'prod', key: 'main', status: 200, stream: true, ttft_ms: 200, tokens: 20, input_tokens: 30, output_tokens: 20, elapsed_ms: 600, delta: '', cost_usd: 0.004 },
    }))).state
    const row = state.sessions.req_abcdef123456
    expect(row.done).toBe(true)
    expect(row.status).toBe(200)
    expect(row.outputTokens).toBe(20)
    expect(row.costUsd).toBeCloseTo(0.004)
  })
})
