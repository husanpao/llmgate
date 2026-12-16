import { useCallback, useEffect, useRef, useState } from 'react'
import { api, type LiveActive, type LiveState } from '@/lib/api'
import { redactSnippet } from './derive'
import type { DeltaEntry, LiveActiveRequest, RealtimeTransport } from './types'

const MAX_DELTAS = 300
const POLL_MS = 5000

export interface LiveSessionsState {
  active: LiveActiveRequest[]
  deltas: DeltaEntry[]
  transport: RealtimeTransport
  paused: boolean
  dropped: number
  lastAt: number
  pause: () => void
  resume: () => void
  reconnect: () => void
  clear: () => void
}

/**
 * 管理员实时会话：/api/live/stream（SSE，含 in-flight 状态事件）。
 *
 * 后端当前没有 per-session token / 文本增量事件；这里已经监听
 * session_delta / request_delta / token_delta / text_delta 四种事件名，
 * schema 就绪后无需改前端（字段约定见 docs/dashboard-realtime-contract.md）。
 * 断线时指数退避重连，连续失败后降级为 5 秒轮询 /api/live/state。
 */
export function useLiveSessions(enabled: boolean): LiveSessionsState {
  const [active, setActive] = useState<Record<string, LiveActiveRequest>>({})
  const [deltas, setDeltas] = useState<DeltaEntry[]>([])
  const [transport, setTransport] = useState<RealtimeTransport>(enabled ? 'connecting' : 'off')
  const [paused, setPaused] = useState(false)
  const [dropped, setDropped] = useState(0)
  const [lastAt, setLastAt] = useState(0)

  const pausedRef = useRef(false)
  const esRef = useRef<EventSource | null>(null)
  const retryRef = useRef(0)
  const timerRef = useRef<ReturnType<typeof setTimeout> | null>(null)
  const pollRef = useRef<ReturnType<typeof setInterval> | null>(null)
  const actions = useRef<{ open: () => void; close: () => void }>({ open: () => {}, close: () => {} })

  useEffect(() => {
    if (!enabled) return
    let mounted = true

    const stopPoll = () => {
      if (pollRef.current) {
        clearInterval(pollRef.current)
        pollRef.current = null
      }
    }

    const close = () => {
      if (timerRef.current) {
        clearTimeout(timerRef.current)
        timerRef.current = null
      }
      esRef.current?.close()
      esRef.current = null
    }

    const applyState = (rows: LiveActive[]) => {
      const next: Record<string, LiveActiveRequest> = {}
      for (const row of rows) {
        next[row.request_id] = { ...row, state: row.state ?? 'waiting' }
      }
      setActive(next)
    }

    const refresh = async () => {
      try {
        const state = await api.get<LiveState>('/live/state')
        if (!mounted || pausedRef.current) return
        applyState(state.active)
        setLastAt(Date.now())
      } catch {
        // 轮询失败保留上一帧；下一轮继续
      }
    }

    const startPoll = () => {
      setTransport('poll')
      stopPoll()
      void refresh()
      pollRef.current = setInterval(() => { void refresh() }, POLL_MS)
    }

    const applyEvent = (kind: string, data: Record<string, unknown>) => {
      if (pausedRef.current) return
      setLastAt(Date.now())
      if (typeof data.dropped === 'number' && data.dropped > 0) {
        setDropped((prev) => Math.max(prev, data.dropped as number))
        // 积压丢事件时只能全量对账
        void refresh()
      }
      if (kind === 'state') {
        const state = data as unknown as LiveState
        if (Array.isArray(state.active)) applyState(state.active)
        return
      }
      const id = typeof data.request_id === 'string' ? data.request_id : ''
      if (kind === 'request_start' && id) {
        setActive((prev) => ({ ...prev, [id]: { ...(data as unknown as LiveActiveRequest), state: 'waiting' } }))
        return
      }
      if (kind === 'decision' && id) {
        setActive((prev) => prev[id] ? { ...prev, [id]: { ...prev[id], route: String(data.route ?? prev[id].route ?? '') } } : prev)
        return
      }
      if (kind === 'attempt_start' && id) {
        setActive((prev) => prev[id] ? {
          ...prev,
          [id]: {
            ...prev[id], state: 'attempting',
            credential: typeof data.credential === 'string' ? data.credential : prev[id].credential,
            credential_name: typeof data.credential_name === 'string' ? data.credential_name : prev[id].credential_name,
            upstream_model: typeof data.upstream_model === 'string' ? data.upstream_model : prev[id].upstream_model,
          },
        } : prev)
        return
      }
      if (kind === 'attempt_end' && id) {
        if (data.ok === false) {
          setActive((prev) => prev[id] ? { ...prev, [id]: { ...prev[id], state: 'waiting' } } : prev)
        }
        return
      }
      if (kind === 'request_end' && id) {
        setActive((prev) => {
          if (!prev[id]) return prev
          const next = { ...prev }
          delete next[id]
          return next
        })
        return
      }
      // 预留：per-session token / 文本增量（后端 dashboard-realtime 分支补）
      if (kind === 'session_delta' || kind === 'request_delta' || kind === 'token_delta' || kind === 'text_delta') {
        const text = typeof data.text_delta === 'string' ? data.text_delta
          : typeof data.delta === 'string' ? data.delta
            : typeof data.text === 'string' ? data.text : ''
        const tokenDelta = data.token_delta
        const tokens = typeof tokenDelta === 'number' ? tokenDelta
          : tokenDelta && typeof tokenDelta === 'object' && 'total' in tokenDelta
            ? Number((tokenDelta as { total?: unknown }).total)
            : Number(data.tokens ?? 0)
        const clean = redactSnippet(text)
        const seq = Number(data.seq ?? 0)
        const ts = Number(data.ts ?? Date.now())
        const entry: DeltaEntry = {
          key: `${id || 'session'}-${seq || ts}-${Date.now()}`,
          requestId: id || (typeof data.session_id === 'string' ? data.session_id : ''),
          ts,
          text: clean.text,
          tokens: Number.isFinite(tokens) ? tokens : 0,
          redacted: clean.redacted || data.redacted === true,
          done: data.done === true,
        }
        setDeltas((prev) => [...prev, entry].slice(-MAX_DELTAS))
      }
    }

    const schedule = (fn: () => void) => {
      const base = Math.min(30_000, 1000 * 2 ** Math.min(retryRef.current, 5))
      const jitter = base * 0.2 * (Math.random() * 2 - 1)
      timerRef.current = setTimeout(fn, base + jitter)
    }

    const open = () => {
      if (!mounted || pausedRef.current || document.hidden || esRef.current) return
      setTransport('connecting')
      const source = new EventSource('/api/live/stream')
      esRef.current = source
      source.onopen = () => {
        retryRef.current = 0
        stopPoll()
        setTransport('sse')
      }
      for (const kind of ['state', 'request_start', 'decision', 'attempt_start', 'attempt_end', 'request_end',
        'session_delta', 'request_delta', 'token_delta', 'text_delta']) {
        source.addEventListener(kind, (event) => {
          try {
            applyEvent(kind, JSON.parse((event as MessageEvent<string>).data) as Record<string, unknown>)
          } catch {
            // 忽略坏帧
          }
        })
      }
      source.onerror = () => {
        source.close()
        esRef.current = null
        if (!mounted || pausedRef.current || document.hidden) return
        retryRef.current += 1
        if (retryRef.current >= 3) {
          startPoll()
          return
        }
        schedule(open)
      }
    }

    const onVisibility = () => {
      if (document.hidden) {
        close()
        stopPoll()
        if (!pausedRef.current) setTransport('paused')
        return
      }
      if (pausedRef.current) return
      retryRef.current = 0
      stopPoll()
      open()
    }

    actions.current = {
      open,
      close: () => {
        close()
        stopPoll()
      },
    }
    document.addEventListener('visibilitychange', onVisibility)
    open()
    return () => {
      mounted = false
      document.removeEventListener('visibilitychange', onVisibility)
      close()
      stopPoll()
    }
  }, [enabled])

  const pause = useCallback(() => {
    pausedRef.current = true
    setPaused(true)
    actions.current.close()
    setTransport('paused')
  }, [])

  const resume = useCallback(() => {
    if (!pausedRef.current) return
    pausedRef.current = false
    setPaused(false)
    retryRef.current = 0
    setTransport('connecting')
    actions.current.open()
  }, [])

  const reconnect = useCallback(() => {
    if (!enabled) return
    pausedRef.current = false
    setPaused(false)
    retryRef.current = 0
    setTransport('connecting')
    actions.current.close()
    actions.current.open()
  }, [enabled])

  const clear = useCallback(() => setDeltas([]), [])

  return {
    active: Object.values(active).sort((a, b) => a.started_at - b.started_at),
    deltas,
    transport,
    paused,
    dropped,
    lastAt,
    pause,
    resume,
    reconnect,
    clear,
  }
}
