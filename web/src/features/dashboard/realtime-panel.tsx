import { useEffect, useRef, useState } from 'react'
import { Eraser, Pause, Play, Radio, RefreshCw } from 'lucide-react'
import { fmtCost, fmtInt, fmtMs } from '@/lib/format'
import { locale, t, tk } from '@/i18n'
import { cn } from '@/lib/utils'
import { Badge } from '@/components/ui/badge'
import { Button } from '@/components/ui/button'
import { Card } from '@/components/ui/card'
import { Table, TableBody, TableCell, TableHead, TableHeader, TableRow } from '@/components/ui/table'
import { Empty } from '@/components/query-state'
import { shortId } from './derive'
import { useLiveSessions } from './use-live-sessions'
import type { RecentRequest, RealtimeTransport } from './types'

const TRANSPORT_LABEL: Record<RealtimeTransport, string> = {
  connecting: tk('连接中'),
  sse: tk('SSE 实时'),
  poll: tk('5 秒轮询'),
  paused: tk('已暂停'),
  off: tk('未启用'),
}

const clock = (ts: number) => new Date(ts).toLocaleTimeString(locale(), { hour12: false, hour: '2-digit', minute: '2-digit', second: '2-digit' })

/** 实时会话面板：in-flight 列表 + token/文本增量滚动。管理员看全量，普通用户只看自己的请求。 */
export function RealtimePanel({ isAdmin, recent }: { isAdmin: boolean; recent: RecentRequest[] }) {
  const live = useLiveSessions(isAdmin)
  const [now, setNow] = useState(() => Date.now())
  const logRef = useRef<HTMLDivElement>(null)
  const paused = isAdmin && live.paused

  useEffect(() => {
    const timer = setInterval(() => setNow(Date.now()), 1000)
    return () => clearInterval(timer)
  }, [])

  useEffect(() => {
    if (paused || live.deltas.length === 0) return
    logRef.current?.scrollTo({ top: logRef.current.scrollHeight })
  }, [live.deltas.length, paused])

  const streams = live.active.filter((a) => a.stream).length
  const deltaCount = live.deltas.length

  return (
    <Card className='mt-4 min-w-0 gap-0 overflow-hidden py-0'>
      <div className='flex flex-wrap items-center gap-x-3 gap-y-2 border-b px-5 py-3'>
        <div className='flex items-center gap-2'>
          <Radio className={cn('size-4', isAdmin && live.transport === 'sse' ? 'text-success' : 'text-muted-foreground')} />
          <span className='font-semibold'>{t('实时会话')}</span>
          <Badge variant={isAdmin && live.transport === 'sse' ? 'success' : 'muted'}>
            {isAdmin ? t(TRANSPORT_LABEL[live.transport]) : t('仅显示你的请求')}
          </Badge>
        </div>
        {isAdmin && (
          <span className='flex flex-wrap items-center gap-x-3 gap-y-1 text-xs text-muted-foreground'>
            <span>{t('{n} 个进行中', { n: live.active.length })}</span>
            <span>{t('{n} 个流式', { n: streams })}</span>
            <span>{t('{n} 条增量', { n: deltaCount })}</span>
            {live.dropped > 0 && <span className='text-warning'>{t('丢弃 {n}', { n: live.dropped })}</span>}
          </span>
        )}
        <div className='ms-auto flex items-center gap-1'>
          {isAdmin && (
            <>
              <Button variant='ghost' size='sm' onClick={live.paused ? live.resume : live.pause}>
                {live.paused ? <Play /> : <Pause />} {live.paused ? t('继续') : t('暂停')}
              </Button>
              <Button variant='ghost' size='sm' onClick={live.clear}><Eraser /> {t('清屏')}</Button>
              <Button variant='ghost' size='sm' onClick={live.reconnect}><RefreshCw /> {t('重连')}</Button>
            </>
          )}
        </div>
      </div>

      <div className='grid min-w-0 xl:grid-cols-[minmax(0,3fr)_minmax(0,2fr)] xl:divide-x'>
        <div className='min-w-0 p-4'>
          <div className='mb-2 flex items-center justify-between gap-2'>
            <h3 className='text-sm font-semibold'>{isAdmin ? t('进行中的请求') : t('我的最近请求')}</h3>
            <span className='text-xs text-muted-foreground'>
              {isAdmin ? t('按开始时间') : t('来自实时仪表盘，仅你的请求')}
            </span>
          </div>
          {isAdmin ? (
            live.active.length === 0 ? <Empty>{t('暂无进行中的请求')}</Empty> : (
              <Table>
                <TableHeader>
                  <TableRow className='[&>th]:h-9 [&>th]:text-xs [&>th]:whitespace-nowrap [&>th]:text-muted-foreground'>
                    <TableHead className='ps-2'>{t('开始')}</TableHead>
                    <TableHead>{t('请求')}</TableHead>
                    <TableHead>{t('路由 / 模型')}</TableHead>
                    <TableHead>{t('上游')}</TableHead>
                    <TableHead className='pe-2 text-end'>{t('状态')}</TableHead>
                  </TableRow>
                </TableHeader>
                <TableBody>
                  {live.active.map((a) => (
                    <TableRow key={a.request_id}>
                      <TableCell className='ps-2 whitespace-nowrap text-xs text-muted-foreground'>{fmtMs(Math.max(0, now - a.started_at))}</TableCell>
                      <TableCell className='font-mono text-xs' title={a.request_id}>{shortId(a.request_id)}</TableCell>
                      <TableCell className='max-w-52'>
                        <div className='truncate font-mono text-[13px]'>{a.route || '—'}</div>
                        <div className='truncate text-xs text-muted-foreground'>{a.model ?? ''}</div>
                      </TableCell>
                      <TableCell className='max-w-48'>
                        <div className='truncate text-xs'>{a.credential_name ?? a.credential ?? '—'}</div>
                        <div className='truncate font-mono text-xs text-muted-foreground'>{a.upstream_model ?? ''}</div>
                      </TableCell>
                      <TableCell className='pe-2 text-end whitespace-nowrap'>
                        <Badge variant={a.state === 'attempting' ? 'info' : 'warning'}>
                          {a.state === 'attempting' ? t('请求中') : t('等待')}
                        </Badge>
                        {a.stream && <Badge variant='muted' className='ms-1'>{t('流')}</Badge>}
                      </TableCell>
                    </TableRow>
                  ))}
                </TableBody>
              </Table>
            )
          ) : (
            recent.length === 0 ? <Empty>{t('还没有你的请求')}</Empty> : (
              <Table>
                <TableHeader>
                  <TableRow className='[&>th]:h-9 [&>th]:text-xs [&>th]:whitespace-nowrap [&>th]:text-muted-foreground'>
                    <TableHead className='ps-2'>{t('时间')}</TableHead>
                    <TableHead>{t('路由 / 模型')}</TableHead>
                    <TableHead className='text-end'>{t('状态')}</TableHead>
                    <TableHead className='text-end'>{t('耗时')}</TableHead>
                    <TableHead className='pe-2 text-end'>{t('费用')}</TableHead>
                  </TableRow>
                </TableHeader>
                <TableBody>
                  {recent.slice(0, 20).map((r) => (
                    <TableRow key={r.id}>
                      <TableCell className='ps-2 whitespace-nowrap text-xs text-muted-foreground'>{clock(r.ts)}</TableCell>
                      <TableCell className='max-w-56'>
                        <div className='truncate font-mono text-[13px]'>{r.route}</div>
                        <div className='truncate text-xs text-muted-foreground'>{r.model}</div>
                      </TableCell>
                      <TableCell className='text-end'>
                        <Badge variant={r.status >= 500 ? 'danger' : r.status >= 400 ? 'warning' : 'success'}>{r.status}</Badge>
                      </TableCell>
                      <TableCell className='text-end whitespace-nowrap text-xs text-muted-foreground'>{fmtMs(r.duration_ms)}</TableCell>
                      <TableCell className='pe-2 text-end whitespace-nowrap text-xs text-muted-foreground'>{fmtCost(r.cost_usd)}</TableCell>
                    </TableRow>
                  ))}
                </TableBody>
              </Table>
            )
          )}
        </div>

        <div className='min-w-0 border-t p-4 xl:border-t-0'>
          <div className='mb-2 flex items-center justify-between gap-2'>
            <h3 className='text-sm font-semibold'>{t('Token / 文本增量')}</h3>
            {live.deltas.some((d) => d.redacted) && <Badge variant='muted'>{t('已脱敏')}</Badge>}
          </div>
          <div ref={logRef} className='h-56 overflow-y-auto rounded-lg border bg-secondary/25 p-3'>
            {live.deltas.length === 0 ? (
              <div className='flex h-full flex-col items-center justify-center text-center'>
                <div className='text-sm font-medium'>{t('等待增量事件')}</div>
                <p className='mt-1 max-w-72 text-xs text-muted-foreground'>
                  {isAdmin
                    ? t('当前实时通道只推送请求状态；per-session token/文本增量字段就绪后会自动出现在这里。')
                    : t('等待你的会话增量事件。当前字段只包含请求级汇总，尚无用户级 token/文本增量。')}
                </p>
              </div>
            ) : (
              <div className='grid gap-1.5 font-mono text-[11px] leading-relaxed'>
                {live.deltas.map((d) => (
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
