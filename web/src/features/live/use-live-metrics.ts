import { useEffect, useMemo, useRef, useState } from 'react'
import type { DashboardData } from '@/features/dashboard/dashboard-state'
import type { SessionRow } from '@/features/dashboard/types'

export interface LiveMetrics {
  inflight: number
  waiting: number
  streaming: number
  ttftP50: number
  ttftP95: number
  tps: number
  tokens: number
  events: number
  dropped: number
}

export interface LiveHistory {
  concurrency: number[]
  ttftP50: number[]
  ttftP95: number[]
  tps: number[]
  events: number[]
}

export const EMPTY_HISTORY: LiveHistory = { concurrency: [], ttftP50: [], ttftP95: [], tps: [], events: [] }

export function percentile(values: number[], q: number): number {
  if (values.length === 0) return 0
  const sorted = [...values].sort((a, b) => a - b)
  const idx = Math.min(sorted.length - 1, Math.max(0, Math.ceil(q * sorted.length) - 1))
  return sorted[idx]
}

export function metricsFromSessions(sessions: SessionRow[], dropped = 0): LiveMetrics {
  const active = sessions.filter((s) => !s.done)
  const ttfts = sessions.filter((s) => s.ttftMs > 0).map((s) => s.ttftMs)
  return {
    inflight: active.length,
    waiting: active.filter((s) => !s.hasFirstToken).length,
    streaming: active.filter((s) => s.hasFirstToken).length,
    ttftP50: percentile(ttfts, 0.5),
    ttftP95: percentile(ttfts, 0.95),
    tps: Math.round(active.reduce((sum, s) => sum + (s.hasFirstToken ? s.rate : 0), 0)),
    tokens: sessions.reduce((sum, s) => sum + s.tokens, 0),
    events: 0,
    dropped,
  }
}

export function totalSessionEvents(counts: Record<string, number>): number {
  return Object.values(counts).reduce((sum, n) => sum + n, 0)
}

function push(values: number[], value: number, max = 60): number[] {
  return [...values, value].slice(-max)
}

/** 1s 滚动窗口：并发、TTFT 分位、输出速率、事件速率，供 3 张 mini 图使用。 */
export function useLiveMetrics(sessions: SessionRow[], stream: Pick<DashboardData, 'sessionEventCounts' | 'sessionDropped'>) {
  const [history, setHistory] = useState<LiveHistory>(EMPTY_HISTORY)
  const [eventRate, setEventRate] = useState(0)
  const ref = useRef({ sessions, counts: stream.sessionEventCounts })
  useEffect(() => {
    ref.current = { sessions, counts: stream.sessionEventCounts }
  })
  const lastEvents = useRef(totalSessionEvents(stream.sessionEventCounts))

  useEffect(() => {
    const tick = () => {
      const m = metricsFromSessions(ref.current.sessions, 0)
      const total = totalSessionEvents(ref.current.counts)
      const events = Math.max(0, total - lastEvents.current)
      lastEvents.current = total
      setEventRate(events)
      setHistory((h) => ({
        concurrency: push(h.concurrency, m.inflight),
        ttftP50: push(h.ttftP50, m.ttftP50),
        ttftP95: push(h.ttftP95, m.ttftP95),
        tps: push(h.tps, m.tps),
        events: push(h.events, events),
      }))
    }
    const timer = setInterval(tick, 1000)
    return () => clearInterval(timer)
  }, [])

  const current = useMemo(() => metricsFromSessions(sessions, stream.sessionDropped), [sessions, stream.sessionDropped])
  return { history, current, eventRate }
}
