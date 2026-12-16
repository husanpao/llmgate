import { useCallback, useEffect, useRef, useState } from 'react'
import { appendSample, mergeRecent, sampleFromCards } from './derive'
import type {
  AlertFrame, DashboardAlert, DashboardCards, DashboardFrame, DashboardMode, DashboardSample,
  DataFrame, ProviderHealth, RecentRequest, TopModel, TopRoute,
} from './types'

export type {
  DashboardCards, DashboardMode, DashboardSample, DashboardAlert, ProviderHealth, RecentRequest, TopModel, TopRoute,
}

/** 实时仪表盘：WebSocket → SSE → 60 秒 overview 轮询；客户端把每秒帧折成图表样本。 */
export function useDashboardStream() {
  const [mode, setMode] = useState<DashboardMode>('connecting')
  const [cards, setCards] = useState<DashboardCards | null>(null)
  const [samples, setSamples] = useState<DashboardSample[]>([])
  const [topRoutes, setTopRoutes] = useState<TopRoute[]>([])
  const [topModels, setTopModels] = useState<TopModel[]>([])
  const [recent, setRecent] = useState<RecentRequest[]>([])
  const [health, setHealth] = useState<ProviderHealth[]>([])
  const [alerts, setAlerts] = useState<DashboardAlert[]>([])
  const [lastAt, setLastAt] = useState(0)
  const [paused, setPaused] = useState(false)

  const seq = useRef(0)
  const retry = useRef(0)
  const ws = useRef<WebSocket | null>(null)
  const es = useRef<EventSource | null>(null)
  const timer = useRef<ReturnType<typeof setTimeout> | null>(null)
  const transport = useRef<'ws' | 'sse'>('ws')
  const suppressClose = useRef(false)
  const pausedRef = useRef(false)
  const actions = useRef<{ connect: () => void; close: () => void }>({ connect: () => {}, close: () => {} })
  const resyncRef = useRef<() => void>(() => {})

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

    const pushSample = (ts: number, data: DashboardCards) => {
      setSamples((prev) => appendSample(prev, sampleFromCards(data, ts || Date.now())))
    }

    const apply = (frame: DashboardFrame) => {
      retry.current = 0
      setLastAt(frame.ts || Date.now())
      if (frame.type === 'snapshot') {
        const f = frame as DataFrame
        seq.current = f.seq
        if (f.cards) {
          setCards(f.cards)
          pushSample(f.ts, f.cards)
        }
        setTopRoutes(f.top_routes ?? [])
        setTopModels(f.top_models ?? [])
        setRecent((prev) => mergeRecent(prev, f.recent_requests ?? []))
        setHealth(f.provider_health ?? [])
        return
      }
      if (frame.type === 'delta') {
        const f = frame as DataFrame
        if (seq.current !== 0 && f.seq > seq.current + 1) {
          // 序号跳变说明队列丢过帧：先按现有画面继续，再要一份快照对账。
          seq.current = f.seq
          resyncRef.current()
        } else {
          seq.current = f.seq
        }
        if (f.cards) {
          setCards(f.cards)
          pushSample(f.ts, f.cards)
        }
        if (f.top_routes) setTopRoutes(f.top_routes)
        if (f.top_models) setTopModels(f.top_models)
        if (f.recent_requests?.length) {
          setRecent((prev) => mergeRecent(prev, f.recent_requests!))
        }
        if ((f.dropped ?? 0) > 0) resyncRef.current()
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
      if (!mounted || pausedRef.current || document.hidden) return
      setMode('connecting')
      const proto = location.protocol === 'https:' ? 'wss' : 'ws'
      const socket = new WebSocket(`${proto}://${location.host}/api/dashboard/ws`)
      ws.current = socket
      socket.onopen = () => {
        setMode('ws')
      }
      socket.onmessage = (event) => {
        try {
          apply(JSON.parse(event.data) as DashboardFrame)
        } catch {
          // 坏帧不影响下一次快照修复状态
        }
      }
      socket.onerror = () => socket.close()
      socket.onclose = () => {
        ws.current = null
        if (suppressClose.current) {
          suppressClose.current = false
          return
        }
        if (!mounted || pausedRef.current || document.hidden) return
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
      if (!mounted || pausedRef.current || document.hidden) return
      setMode('connecting')
      const source = new EventSource('/api/dashboard/stream')
      es.current = source
      source.onopen = () => {
        setMode('sse')
      }
      const onFrame = (event: MessageEvent<string>) => {
        try {
          apply(JSON.parse(event.data) as DashboardFrame)
        } catch {
          // 忽略坏帧
        }
      }
      for (const name of ['snapshot', 'delta', 'alert', 'heartbeat']) {
        source.addEventListener(name, onFrame as EventListener)
      }
      source.onerror = () => {
        source.close()
        es.current = null
        if (!mounted || pausedRef.current || document.hidden) return
        retry.current += 1
        if (retry.current >= 3) {
          setMode('poll')
          return
        }
        schedule(connectSSE)
      }
    }

    const connect = () => {
      if (pausedRef.current) return
      if (transport.current === 'sse') connectSSE()
      else connectWS()
    }

    resyncRef.current = () => {
      if (ws.current?.readyState === WebSocket.OPEN) {
        ws.current.send(JSON.stringify({ type: 'resync' }))
        return
      }
      suppressClose.current = true
      closeAll()
      retry.current = 0
      transport.current = 'ws'
      connectWS()
    }

    const onVisibility = () => {
      if (document.hidden) {
        closeAll()
        if (!pausedRef.current) setMode('paused')
        return
      }
      if (pausedRef.current) return
      retry.current = 0
      transport.current = 'ws'
      connect()
    }

    actions.current = { connect, close: closeAll }
    document.addEventListener('visibilitychange', onVisibility)
    connect()
    return () => {
      mounted = false
      document.removeEventListener('visibilitychange', onVisibility)
      closeAll()
    }
  }, [])

  const pause = useCallback(() => {
    pausedRef.current = true
    setPaused(true)
    actions.current.close()
    setMode('paused')
  }, [])

  const resume = useCallback(() => {
    if (!pausedRef.current) return
    pausedRef.current = false
    setPaused(false)
    retry.current = 0
    transport.current = 'ws'
    setMode('connecting')
    actions.current.connect()
  }, [])

  const reconnect = useCallback(() => {
    pausedRef.current = false
    setPaused(false)
    retry.current = 0
    transport.current = 'ws'
    setMode('connecting')
    actions.current.close()
    actions.current.connect()
  }, [])

  const resync = useCallback(() => {
    resyncRef.current()
  }, [])

  return {
    mode, cards, samples, topRoutes, topModels, recent, health, alerts, lastAt, paused,
    pause, resume, reconnect, resync,
  }
}
