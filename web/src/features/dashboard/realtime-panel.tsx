import { useEffect, useMemo, useRef, useState } from 'react'
import { Eraser, Pause, Play, Radio, RefreshCw } from 'lucide-react'
import { fmtInt, fmtMs } from '@/lib/format'
import { locale, t, tk } from '@/i18n'
import { cn } from '@/lib/utils'
import { Badge } from '@/components/ui/badge'
import { Button } from '@/components/ui/button'
import { Card } from '@/components/ui/card'
import { Table, TableBody, TableCell, TableHead, TableHeader, TableRow } from '@/components/ui/table'
import { Empty } from '@/components/query-state'
import { shortId } from './derive'
import { useLiveSessions } from './use-live-sessions'
import type { useDashboardStream } from './use-dashboard-stream'
import type { DashboardMode, LiveActiveRequest, RealtimeTransport, SessionRow } from './types'

const DASH_MODE_LABEL: Record<DashboardMode, string> = {
  connecting: tk('连接中'),
  ws: tk('WebSocket 实时'),
  sse: tk('SSE 实时'),
  poll: tk('60 秒轮询'),
  paused: tk('已暂停'),
}

const TRANSPORT_LABEL: Record<RealtimeTransport, string> = {
  connecting: tk('连接中'),
  sse: tk('SSE 实时'),
  poll: tk('5 秒轮询'),
  paused: tk('已暂停'),
  off: tk('未启用'),
}

const clock = (ts: number) => new Date(ts).toLocaleTimeString(locale(), { hour12: false, hour: '2-digit', minute: '2-digit', second: '2-digit' })

/** 实时会话面板：优先消费 dashboard 的 type=session；旧后端回退 /api/live/stream。 */
export function RealtimePanel({ isAdmin, stream }: {
  isAdmin: boolean
  stream: ReturnType<typeof useDashboardStream>
}) {
  // 新 schema 自带 charts 字段；旧后端没有 charts，管理员才需要旧版 live SSE 回退。
  const fallbackEnabled = isAdmin && !stream.hasChartSchema
  const fallback = useLiveSessions(fallbackEnabled)
  const [now, setNow] = useState(() => Date.now())
  const logRef = useRef<HTMLDivElement>(null)
  const paused = stream.sessionsPaused

  useEffect(() => {
    const timer = setInterval(() => setNow(Date.now()), 1000)
    return () => clearInterval(timer)
  }, [])

  const rows = useMemo(() => {
    const primary = Object.values(stream.sessions)
    const source = primary.length > 0 || stream.hasChartSchema
      ? primary
      : fallback.active.map(toSessionRow)
    return source.sort((a, b) => {
      if (a.done !== b.done) return a.done ? 1 : -1
      return b.startedAt - a.startedAt
    })
  }, [stream.sessions, stream.hasChartSchema, fallback.active])

  const deltas = stream.deltas.length > 0 ? stream.deltas : fallback.deltas
  const dropped = Math.max(stream.sessionDropped, fallback.dropped)
  const activeCount = rows.filter((r) => !r.done).length
  const streamingCount = rows.filter((r) => !r.done && r.stream).length

  useEffect(() => {
    if (paused || deltas.length === 0) return
    logRef.current?.scrollTo({ top: logRef.current.scrollHeight })
  }, [deltas.length, paused])

  const togglePause = () => {
    if (paused) {
      stream.resumeSessions()
      if (fallbackEnabled) fallback.resume()
    } else {
      stream.pauseSessions()
      if (fallbackEnabled) fallback.pause()
    }
  }

  const clear = () => {
    stream.clearDeltas()
    fallback.clear()
  }

  const reconnect = () => {
    stream.reconnect()
    if (fallbackEnabled) fallback.reconnect()
  }

  const transportLabel = paused
    ? t('已暂停')
    : fallbackEnabled
      ? t(TRANSPORT_LABEL[fallback.transport])
      : t(DASH_MODE_LABEL[stream.mode])

  return (
    <Card className='mt-4 min-w-0 gap-0 overflow-hidden py-0'>
      <div className='flex flex-wrap items-center gap-x-3 gap-y-2 border-b px-5 py-3'>
        <div className='flex items-center gap-2'>
          <Radio className={cn('size-4', !paused && activeCount > 0 ? 'text-success' : 'text-muted-foreground')} />
          <span className='font-semibold'>{t('实时会话')}</span>
          <Badge variant={paused ? 'warning' : activeCount > 0 ? 'success' : 'muted'}>{transportLabel}</Badge>
          {!isAdmin && <Badge variant='muted'>{t('仅显示你的请求')}</Badge>}
        </div>
        <span className='flex flex-wrap items-center gap-x-3 gap-y-1 text-xs text-muted-foreground'>
          <span>{t('{n} 个进行中', { n: activeCount })}</span>
          <span>{t('{n} 个流式', { n: streamingCount })}</span>
          <span>{t('{n} 条增量', { n: deltas.length })}</span>
          {dropped > 0 && <span className='text-warning'>{t('丢弃 {n}', { n: dropped })}</span>}
        </span>
        <div className='ms-auto flex items-center gap-1'>
          <Button variant='ghost' size='sm' onClick={togglePause}>
            {paused ? <Play /> : <Pause />} {paused ? t('继续') : t('暂停')}
          </Button>
          <Button variant='ghost' size='sm' onClick={clear}><Eraser /> {t('清屏')}</Button>
          <Button variant='ghost' size='sm' onClick={reconnect}><RefreshCw /> {t('重连')}</Button>
        </div>
      </div>

      <div className='grid min-w-0 xl:grid-cols-[minmax(0,3fr)_minmax(0,2fr)] xl:divide-x'>
        <div className='min-w-0 p-4'>
          <div className='mb-2 flex items-center justify-between gap-2'>
            <h3 className='text-sm font-semibold'>{isAdmin ? t('实时会话明细') : t('我的实时会话')}</h3>
            <span className='text-xs text-muted-foreground'>{t('按开始时间')}</span>
          </div>
          {rows.length === 0 ? (
            <Empty>{isAdmin ? t('暂无进行中的请求') : t('还没有你的请求')}</Empty>
          ) : (
            <Table>
              <TableHeader>
                <TableRow className='[&>th]:h-9 [&>th]:text-xs [&>th]:whitespace-nowrap [&>th]:text-muted-foreground'>
                  <TableHead className='ps-2'>{t('请求')}</TableHead>
                  <TableHead>{t('路由 / 模型')}</TableHead>
                  <TableHead>Key</TableHead>
                  <TableHead>{t('状态')}</TableHead>
                  <TableHead className='text-end'>TTFT</TableHead>
                  <TableHead className='pe-2 text-end'>Token</TableHead>
                </TableRow>
              </TableHeader>
              <TableBody>
                {rows.map((row) => (
                  <TableRow key={row.requestId}>
                    <TableCell className='ps-2 whitespace-nowrap'>
                      <div className='font-mono text-xs' title={row.requestId}>{shortId(row.requestId)}</div>
                      <div className='text-[11px] text-muted-foreground'>{clock(row.startedAt)}</div>
                    </TableCell>
                    <TableCell className='max-w-52'>
                      <div className='truncate font-mono text-[13px]'>{row.route || '—'}</div>
                      <div className='truncate text-xs text-muted-foreground'>{row.model}</div>
                    </TableCell>
                    <TableCell className='max-w-36 truncate text-xs' title={row.key}>{row.key || '—'}</TableCell>
                    <TableCell className='whitespace-nowrap'>
                      <SessionState row={row} now={now} />
                      {row.truncated && <Badge variant='muted' className='ms-1'>{t('已截断')}</Badge>}
                    </TableCell>
                    <TableCell className='text-end whitespace-nowrap text-xs text-muted-foreground'>
                      {row.ttftMs > 0 ? fmtMs(row.ttftMs) : '—'}
                    </TableCell>
                    <TableCell className='pe-2 text-end whitespace-nowrap text-xs'>
                      <div>{fmtInt(row.tokens)}</div>
                      {row.done && (row.inputTokens > 0 || row.outputTokens > 0) && (
                        <div className='text-[11px] text-muted-foreground'>
                          {fmtInt(row.inputTokens)} / {fmtInt(row.outputTokens)}
                        </div>
                      )}
                    </TableCell>
                  </TableRow>
                ))}
              </TableBody>
            </Table>
          )}
        </div>

        <div className='min-w-0 border-t p-4 xl:border-t-0'>
          <div className='mb-2 flex items-center justify-between gap-2'>
            <h3 className='text-sm font-semibold'>{t('Token / 文本增量')}</h3>
            {deltas.some((d) => d.redacted) && <Badge variant='muted'>{t('已脱敏')}</Badge>}
          </div>
          <div ref={logRef} className='h-60 overflow-y-auto rounded-lg border bg-secondary/25 p-3'>
            {deltas.length === 0 ? (
              <div className='flex h-full flex-col items-center justify-center text-center'>
                <div className='text-sm font-medium'>{t('等待增量事件')}</div>
                <p className='mt-1 max-w-72 text-xs text-muted-foreground'>
                  {isAdmin
                    ? t('会话建立后会在这里滚动显示可见文本增量。')
                    : t('你的会话建立后会在这里滚动显示可见文本增量。')}
                </p>
              </div>
            ) : (
              <div className='grid gap-1.5 font-mono text-[11px] leading-relaxed'>
                {deltas.map((d) => (
                  <div key={d.key} className='flex gap-2'>
                    <span className='shrink-0 text-muted-foreground'>{clock(d.ts)}</span>
                    <span className='shrink-0 text-muted-foreground'>{d.requestId ? shortId(d.requestId) : '—'}</span>
                    {d.tokens > 0 && <span className='shrink-0 text-success'>+{fmtInt(d.tokens)}</span>}
                    <span className='min-w-0 whitespace-pre-wrap break-words text-foreground'>
                      {d.text}
                      {d.done && <span className='ms-1 text-muted-foreground'>■</span>}
                    </span>
                  </div>
                ))}
              </div>
            )}
          </div>
          <p className='mt-2 text-xs text-muted-foreground'>
            {t('增量文本在前端再次脱敏，单条最多显示 280 字。')}
          </p>
        </div>
      </div>
    </Card>
  )
}

function SessionState({ row, now }: { row: SessionRow; now: number }) {
  if (row.done) {
    return (
      <>
        <Badge variant={row.status >= 500 ? 'danger' : row.status >= 400 ? 'warning' : 'success'}>
          {row.status > 0 ? row.status : t('已完成')}
        </Badge>
        <span className='ms-1.5 text-[11px] text-muted-foreground'>{fmtMs(row.elapsedMs)}</span>
      </>
    )
  }
  if (!row.hasFirstToken) {
    return <Badge variant='warning'>{t('等待首 token')}</Badge>
  }
  return (
    <>
      <Badge variant='info'>{row.stream ? t('生成中') : t('请求中')}</Badge>
      <span className='ms-1.5 text-[11px] text-muted-foreground'>{fmtMs(Math.max(row.elapsedMs, now - row.startedAt))}</span>
    </>
  )
}

function toSessionRow(a: LiveActiveRequest): SessionRow {
  return {
    requestId: a.request_id,
    model: a.model ?? '',
    route: a.route ?? '',
    key: a.key_name ?? a.key_id ?? '',
    status: 0,
    stream: a.stream === true,
    ttftMs: 0,
    tokens: 0,
    inputTokens: 0,
    outputTokens: 0,
    elapsedMs: Math.max(0, Date.now() - a.started_at),
    costUsd: 0,
    startedAt: a.started_at,
    updatedAt: Date.now(),
    text: '',
    truncated: false,
    done: false,
    hasFirstToken: false,
  }
}
