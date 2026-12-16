import { useEffect, useRef, useState } from 'react'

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
interface DataFrame extends BaseFrame {
  type: 'snapshot' | 'delta'
  cards?: DashboardCards
  top_routes?: TopRoute[]
  top_models?: TopModel[]
  recent_requests?: RecentRequest[]
  provider_health?: ProviderHealth[]
  requests_24h?: number
  cost_usd_24h?: number
}
interface AlertFrame extends BaseFrame {
  type: 'alert'
  level: string
  code: string
  message: string
}
type Frame = DataFrame | AlertFrame | BaseFrame

export type DashboardMode = 'connecting' | 'ws' | 'sse' | 'poll' | 'paused'

export interface DashboardAlert { level: string; code: string; message: string; ts: number }

/** Live dashboard stream: WebSocket, SSE fallback, then the 60s overview poll. */
export function useDashboardStream() {
  const [mode, setMode] = useState<DashboardMode>('connecting')
  const [cards, setCards] = useState<DashboardCards | null>(null)
  const [topRoutes, setTopRoutes] = useState<TopRoute[]>([])
  const [topModels, setTopModels] = useState<TopModel[]>([])
  const [recent, setRecent] = useState<RecentRequest[]>([])
  const [health, setHealth] = useState<ProviderHealth[]>([])
  const [alerts, setAlerts] = useState<DashboardAlert[]>([])

  const seq = useRef(0)
  const retry = useRef(0)
  const ws = useRef<WebSocket | null>(null)
  const es = useRef<EventSource | null>(null)
  const timer = useRef<ReturnType<typeof setTimeout> | null>(null)
  const transport = useRef<'ws' | 'sse'>('ws')
  const resyncRef = useRef<() => void>(() => {})
  const suppressClose = useRef(false)

  useEffect(() => {
    let mounted = true

    const closeAll = () => {
      if (timer.current) {
        clearTimeout(timer.current)
        timer.current = null
      }
      ws.current?.close()
      ws.current = null
      es.current?.close()
      es.current = null
    }

    const apply = (frame: Frame) => {
      retry.current = 0
      if (frame.type === 'snapshot') {
        const f = frame as DataFrame
        seq.current = f.seq
        setCards(f.cards ?? null)
        setTopRoutes(f.top_routes ?? [])
        setTopModels(f.top_models ?? [])
        setRecent(f.recent_requests ?? [])
        setHealth(f.provider_health ?? [])
        return
      }
      if (frame.type === 'delta') {
        const f = frame as DataFrame
        if (f.seq > seq.current + 1) {
          // A gap means something was dropped; ask for a fresh snapshot.
          seq.current = f.seq
          resyncRef.current()
          return
        }
        seq.current = f.seq
        if (f.cards) setCards(f.cards)
        if (f.top_routes) setTopRoutes(f.top_routes)
        if (f.top_models) setTopModels(f.top_models)
        if (f.recent_requests?.length) {
          setRecent((prev) => {
            const seen = new Set(prev.map((r) => r.id))
            const next = f.recent_requests!.filter((r) => !seen.has(r.id))
            return [...next, ...prev].slice(0, 20)
          })
        }
        return
      }
      if (frame.type === 'alert') {
        const a = frame as AlertFrame
        setAlerts((prev) => [{ level: a.level, code: a.code, message: a.message, ts: a.ts }, ...prev].slice(0, 5))
      }
    }

    const schedule = (fn: () => void) => {
      const base = Math.min(30_000, 1000 * 2 ** Math.min(retry.current, 5))
      const jitter = base * 0.2 * (Math.random() * 2 - 1)
      timer.current = setTimeout(fn, base + jitter)
    }

    const connectWS = () => {
      if (!mounted || document.hidden) return
      setMode('connecting')
      const proto = location.protocol === 'https:' ? 'wss' : 'ws'
      const socket = new WebSocket(`${proto}://${location.host}/api/dashboard/ws`)
      ws.current = socket
      socket.onopen = () => {
        setMode('ws')
      }
      socket.onmessage = (event) => {
        try {
          apply(JSON.parse(event.data) as Frame)
        } catch {
          // Ignore malformed frames; the next snapshot repairs state.
        }
      }
      socket.onerror = () => socket.close()
      socket.onclose = () => {
        ws.current = null
        if (suppressClose.current) {
          suppressClose.current = false
          return
        }
        if (!mounted || document.hidden) return
        retry.current += 1
        if (retry.current >= 3) {
          transport.current = 'sse'
          connectSSE()
          return
        }
        schedule(connectWS)
      }
    }

    const connectSSE = () => {
      if (!mounted || document.hidden) return
      setMode('connecting')
      const source = new EventSource('/api/dashboard/stream')
      es.current = source
      source.onopen = () => {
        setMode('sse')
      }
      const onFrame = (event: MessageEvent<string>) => {
        try {
          apply(JSON.parse(event.data) as Frame)
        } catch {
          // Ignore malformed frames.
        }
      }
      for (const name of ['snapshot', 'delta', 'alert', 'heartbeat']) {
        source.addEventListener(name, onFrame as EventListener)
      }
      source.onerror = () => {
        source.close()
        es.current = null
        if (!mounted || document.hidden) return
        retry.current += 1
        if (retry.current >= 3) {
          setMode('poll')
          return
        }
        schedule(connectSSE)
      }
    }

    const connect = () => {
      if (transport.current === 'sse') connectSSE()
      else connectWS()
    }

    resyncRef.current = () => {
      suppressClose.current = true
      closeAll()
      retry.current = 0
      transport.current = 'ws'
      connectWS()
    }

    const onVisibility = () => {
      if (document.hidden) {
        closeAll()
        setMode('paused')
        return
      }
      retry.current = 0
      transport.current = 'ws'
      connect()
    }

    document.addEventListener('visibilitychange', onVisibility)
    connect()
    return () => {
      mounted = false
      document.removeEventListener('visibilitychange', onVisibility)
      closeAll()
    }
  }, [])

  return { mode, cards, topRoutes, topModels, recent, health, alerts }
}
