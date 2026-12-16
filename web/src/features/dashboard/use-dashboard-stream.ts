import { useCallback, useEffect, useRef, useState } from 'react'
import { applyDashboardFrame, createDashboardData } from './dashboard-state'
import type { DashboardFrame, DashboardMode } from './types'

export type {
  DashboardCards, DashboardMode, DashboardSample, DashboardAlert,
  ChartPoint, ChartTotals, TopKey, TopStatus, SessionRow, DeltaEntry,
} from './types'

/**
 * 实时仪表盘：WebSocket → SSE → 60 秒 overview 轮询。
 * 数据帧（含 charts.series / type=session）由纯 reducer 合并，便于 mock WS 测试。
 */
export function useDashboardStream() {
  const [mode, setMode] = useState<DashboardMode>('connecting')
  const [data, setData] = useState(createDashboardData)
  const [paused, setPaused] = useState(false)
  const [sessionsPaused, setSessionsPaused] = useState(false)

  const dataRef = useRef(data)
  const retry = useRef(0)
  const ws = useRef<WebSocket | null>(null)
  const es = useRef<EventSource | null>(null)
  const timer = useRef<ReturnType<typeof setTimeout> | null>(null)
  const transport = useRef<'ws' | 'sse'>('ws')
  const suppressClose = useRef(false)
  const pausedRef = useRef(false)
  const sessionsPausedRef = useRef(false)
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

    const apply = (frame: DashboardFrame) => {
      retry.current = 0
      if (frame.type === 'session' && sessionsPausedRef.current) return
      const result = applyDashboardFrame(dataRef.current, frame)
      if (result.state !== dataRef.current) {
        dataRef.current = result.state
        setData(result.state)
      }
      if (result.resync) resyncRef.current()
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
      for (const name of ['snapshot', 'delta', 'alert', 'heartbeat', 'session']) {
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

  const pauseSessions = useCallback(() => {
    sessionsPausedRef.current = true
    setSessionsPaused(true)
  }, [])

  const resumeSessions = useCallback(() => {
    sessionsPausedRef.current = false
    setSessionsPaused(false)
  }, [])

  const clearDeltas = useCallback(() => {
    const next = { ...dataRef.current, deltas: [] }
    dataRef.current = next
    setData(next)
  }, [])

  return {
    mode, paused, sessionsPaused,
    ...data,
    pause, resume, reconnect, resync, pauseSessions, resumeSessions, clearDeltas,
  }
}
