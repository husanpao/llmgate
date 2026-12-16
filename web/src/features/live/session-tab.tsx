import { useEffect, useMemo, useState, type ReactNode } from 'react'
import { Pause, Play, Radio, Trash2 } from 'lucide-react'
import { Badge } from '@/components/ui/badge'
import { Button } from '@/components/ui/button'
import { PageHeader } from '@/components/page'
import { cn } from '@/lib/utils'
import { fmtInt, fmtMs } from '@/lib/format'
import { t } from '@/i18n'
import { useDashboardStream } from '@/features/dashboard/use-dashboard-stream'
import type { SessionRow } from '@/features/dashboard/types'
import { InflightTable } from './inflight-table'
import { TokenStream } from './token-stream'
import { ThroughputMini } from './throughput-mini'
import { EventsPanel } from './events-panel'
import { CompletedTable } from './completed-table'
import { metricsFromSessions, useLiveMetrics } from './use-live-metrics'

/** 实时会话页：in-flight 表 + token 文本流 + 吞吐/背压观测 + 最近完成。 */
export function SessionTab({ isAdmin, tabs }: { isAdmin: boolean; tabs?: ReactNode }) {
  const stream = useDashboardStream()
  const [now, setNow] = useState(() => Date.now())
  const [selectedId, setSelectedId] = useState<string | null>(null)
  const [manual, setManual] = useState(false)
  const [followNew, setFollowNew] = useState(true)
  const [onlyStream, setOnlyStream] = useState(false)
  const [routeFilter, setRouteFilter] = useState('')
  const [keyFilter, setKeyFilter] = useState('')
  const [paused, setPaused] = useState(false)
  const [frozen, setFrozen] = useState<SessionRow[]>([])
  const [masked, setMasked] = useState(true)
  const [clearSignal, setClearSignal] = useState(0)
  const [clearedAt, setClearedAt] = useState(0)
  const [pausedDeltas, setPausedDeltas] = useState(0)

  const all = useMemo(() => Object.values(stream.sessions), [stream.sessions])
  const metrics = useLiveMetrics(all, stream)

  useEffect(() => {
    const timer = setInterval(() => setNow(Date.now()), 250)
    return () => clearInterval(timer)
  }, [])

  const shown = paused ? frozen : all
  const filtered = useMemo(() => shown.filter((s) =>
    (!routeFilter || s.route === routeFilter) && (!keyFilter || s.key === keyFilter)), [shown, routeFilter, keyFilter])
  const routes = useMemo(() => [...new Set(all.map((s) => s.route).filter(Boolean))].sort(), [all])
  const keys = useMemo(() => [...new Set(all.map((s) => s.key).filter(Boolean))].sort(), [all])
  const latestStreaming = useMemo(
    () => all.filter((s) => !s.done && s.hasFirstToken).sort((a, b) => b.startedAt - a.startedAt)[0] ?? null,
    [all],
  )
  const currentSelected = shown.find((s) => s.requestId === selectedId) ?? null
  const autoId = followNew && !manual && !paused && (!currentSelected || currentSelected.done) ? latestStreaming?.requestId : null
  const selected = shown.find((s) => s.requestId === (autoId ?? selectedId)) ?? null
  const current = paused ? metricsFromSessions(frozen, stream.sessionDropped) : metrics.current
  const selectedActive = selected && !selected.done

  const togglePause = () => {
    if (paused) {
      setPaused(false)
      setFrozen([])
      setPausedDeltas(0)
      const latest = all.filter((s) => !s.done).sort((a, b) => b.startedAt - a.startedAt)[0]
      if (latest) setSelectedId(latest.requestId)
    } else {
      setFrozen(all)
      setPausedDeltas(stream.deltas.length)
      setPaused(true)
    }
  }

  const clear = () => {
    stream.clearDeltas()
    setClearSignal((n) => n + 1)
    setClearedAt(Date.now())
    setPausedDeltas(0)
    setFrozen([])
  }

  const displayRows = stream.sessionDropped
  const heartbeatAge = stream.lastAt ? Math.max(0, now - stream.lastAt) : null
  const buffered = paused ? Math.max(0, stream.deltas.length - pausedDeltas) : 0
  const modeLabel = stream.mode === 'ws' ? t('WebSocket 实时') : stream.mode === 'sse' ? t('SSE 实时') : stream.mode === 'poll' ? t('60 秒轮询') : stream.mode === 'paused' ? t('已暂停') : t('连接中')

  return (
    <>
      <PageHeader
        title={t('实时会话')}
        subtitle={
          <span className='flex flex-wrap items-center gap-x-2 gap-y-1'>
            <span className={cn('size-2 rounded-full', stream.mode === 'ws' || stream.mode === 'sse' ? 'bg-success' : stream.mode === 'poll' ? 'bg-warning' : 'bg-muted-foreground/50')} />
            <span>{modeLabel}</span>
            <span className='text-muted-foreground'>·</span>
            <span className='text-muted-foreground'>{heartbeatAge == null ? t('等待事件') : t('最后事件 {s}s 前', { s: (heartbeatAge / 1000).toFixed(1) })}</span>
            <Badge variant='info'>{isAdmin ? t('管理员 · 全部用户') : t('普通用户 · 仅自己的请求')}</Badge>
            <Badge variant={displayRows > 0 ? 'danger' : 'success'}>{displayRows > 0 ? t('背压丢帧') : t('无背压')}</Badge>
          </span>
        }
        actions={
          <div className='flex flex-wrap items-center gap-1.5'>
            {tabs}
            <select value={routeFilter} onChange={(e) => setRouteFilter(e.target.value)}
              className='h-8 max-w-36 rounded-md border bg-card px-2 text-[11px]'>
              <option value=''>{t('全部路由')}</option>
              {routes.map((r) => <option key={r} value={r}>{r}</option>)}
            </select>
            <select value={keyFilter} onChange={(e) => setKeyFilter(e.target.value)}
              className='h-8 max-w-36 rounded-md border bg-card px-2 text-[11px]'>
              <option value=''>{t('全部 Key')}</option>
              {keys.map((k) => <option key={k} value={k}>{k}</option>)}
            </select>
            <Button variant='ghost' size='sm' onClick={togglePause}>{paused ? <Play /> : <Pause />} {paused ? t('恢复') : t('暂停')}</Button>
            <Button variant='ghost' size='sm' onClick={clear}><Trash2 /> {t('清屏')}</Button>
          </div>
        }
      />

      {(paused || stream.sessionDropped > 0 || stream.mode === 'poll' || (heartbeatAge != null && heartbeatAge > 15_000)) && (
        <div className={cn('mb-3 flex flex-wrap items-center gap-2 rounded-lg border px-3 py-2 text-xs',
          stream.sessionDropped > 0 || (heartbeatAge != null && heartbeatAge > 15_000)
            ? 'border-destructive/30 bg-destructive/5 text-destructive'
            : 'border-warning/30 bg-warning/5 text-warning')}>
          <Radio className='size-3.5' />
          {paused
            ? t('已暂停渲染：连接仍保持，事件在客户端缓冲（已缓冲 {n} 个）。恢复时以最新文本覆盖，不重放。', { n: buffered })
            : stream.sessionDropped > 0
              ? t('delta 已丢弃 {n} 个，文本可能不完整；点击“强制重同步”对齐状态。', { n: fmtInt(stream.sessionDropped) })
              : stream.mode === 'poll'
                ? t('WebSocket 已断开，已降级为 60 秒轮询；事件可能滞后。')
                : t('超过 15 秒没有收到帧，正在重连…')}
          {(stream.mode === 'poll' || (heartbeatAge != null && heartbeatAge > 15_000)) && (
            <Button variant='ghost' size='sm' className='h-6 px-1.5' onClick={stream.reconnect}>{t('立即重连')}</Button>
          )}
        </div>
      )}

      <div className='grid grid-cols-2 gap-2 md:grid-cols-3 xl:grid-cols-6'>
        <LiveKpi label={t('在途请求')} value={fmtInt(current.inflight)} sub={t('{wait} 等待 · {stream} 流式', { wait: current.waiting, stream: current.streaming })} />
        <LiveKpi label={t('流式输出中')} value={fmtInt(current.streaming)} sub={t('已收到首个 token')} />
        <LiveKpi label={t('首 token P95')} value={current.ttftP95 ? fmtMs(current.ttftP95) : '—'} sub={`P50 ${current.ttftP50 ? fmtMs(current.ttftP50) : '—'}`} />
        <LiveKpi label={t('输出速率')} value={fmtInt(current.tps)} sub={t('token / 秒（全部在途）')} />
        <LiveKpi label={t('事件速率')} value={fmtInt(metrics.eventRate)} sub='start / delta / first_token / end' />
        <LiveKpi label={t('丢弃 / 积压')} value={fmtInt(stream.sessionDropped)}
          sub={paused ? t('缓冲 {n} 个增量', { n: buffered }) : t('队列未上报')}
          tone={stream.sessionDropped > 0 ? 'danger' : undefined} />
      </div>

      <div className='mt-3 grid min-w-0 gap-3 lg:grid-cols-12'>
        <div className='lg:col-span-8'>
          <InflightTable rows={filtered} selectedId={selectedId} onSelect={(id) => { setSelectedId(id); setManual(true) }}
            now={now} isAdmin={isAdmin} onlyStream={onlyStream} onOnlyStream={setOnlyStream}
            followNew={followNew} onFollowNew={(v) => { setFollowNew(v); if (v) setManual(false) }} />
        </div>
        <div className='lg:col-span-4'>
          <TokenStream key={selected?.requestId ?? 'none'} session={selected} paused={paused} masked={masked} onMasked={setMasked}
            clearSignal={clearSignal} canRead={isAdmin} />
        </div>

        <div className='lg:col-span-8'>
          <div className='rounded-xl border bg-card p-3'>
            <div className='mb-2 flex items-center justify-between'>
              <div>
                <div className='text-sm font-semibold'>{t('实时吞吐')}</div>
                <div className='text-[10.5px] text-muted-foreground'>{t('1s 滚动窗口 · 只从增量事件派生，不额外查询数据库')}</div>
              </div>
              <Badge variant='muted'>{t('P95 {v}', { v: current.ttftP95 ? fmtMs(current.ttftP95) : '—' })}</Badge>
            </div>
            <ThroughputMini history={metrics.history} current={current} />
          </div>
        </div>
        <div className='lg:col-span-4'>
          <EventsPanel counts={stream.sessionEventCounts} dropped={stream.sessionDropped} reconnects={stream.reconnects}
            eventRate={metrics.eventRate} heartbeatAge={heartbeatAge} onResync={stream.resync} />
        </div>

        <div className='lg:col-span-12'>
          <CompletedTable rows={filtered.filter((r) => r.updatedAt > clearedAt)} isAdmin={isAdmin} />
        </div>
      </div>

      <div className='mt-3 text-[10.5px] text-muted-foreground'>
        {isAdmin
          ? t('管理员可见全部请求元数据；正文在内存中仅保留每请求 64KB，并由服务端与浏览器双重脱敏。')
          : t('普通用户只收到自己的请求；正文默认不下发，需管理员开启 live_text_for_users 并逐请求脱敏。')}
        {!selectedActive && selected?.done && ` ${t('该请求已完成，最终文本保留在右侧。')}`}
      </div>
    </>
  )
}

function LiveKpi({ label, value, sub, tone }: { label: string; value: string; sub: string; tone?: 'danger' }) {
  return (
    <div className='min-w-0 rounded-xl border bg-card px-3 py-2.5'>
      <div className='truncate text-[11px] text-subtle-foreground'>{label}</div>
      <div className={cn('num mt-0.5 truncate text-[22px] leading-tight font-semibold', tone === 'danger' && 'text-destructive')}>{value}</div>
      <div className='mt-0.5 truncate text-[10px] text-muted-foreground'>{sub}</div>
    </div>
  )
}
