import { useMemo } from 'react'
import { ArrowDownUp } from 'lucide-react'
import { Badge } from '@/components/ui/badge'
import { fmtInt, fmtMs } from '@/lib/format'
import { cn } from '@/lib/utils'
import { t } from '@/i18n'
import { Sparkline } from '@/features/dashboard/kpi'
import type { SessionRow } from '@/features/dashboard/types'

function StateBadge({ row }: { row: SessionRow }) {
  if (row.done) {
    return <Badge variant={row.status >= 500 ? 'danger' : row.status >= 400 ? 'warning' : 'success'}>{row.status || t('已完成')}</Badge>
  }
  if (!row.hasFirstToken) return <Badge variant='warning'>{t('等待首 token')}</Badge>
  return <Badge variant='info'>{t('流式输出')}</Badge>
}

/** 进行中请求表：状态、模型/上游、路由、Key、TTFT、输出、速率、已用时。 */
export function InflightTable({ rows, selectedId, onSelect, now, isAdmin, onlyStream, onOnlyStream, followNew, onFollowNew }: {
  rows: SessionRow[]
  selectedId: string | null
  onSelect: (id: string) => void
  now: number
  isAdmin: boolean
  onlyStream: boolean
  onOnlyStream: (v: boolean) => void
  followNew: boolean
  onFollowNew: (v: boolean) => void
}) {
  const visible = useMemo(() => {
    const active = rows.filter((r) => !r.done)
    const list = onlyStream ? active.filter((r) => r.hasFirstToken) : active
    return list.sort((a, b) => b.startedAt - a.startedAt).slice(0, 200)
  }, [rows, onlyStream])

  return (
    <div className='flex h-full min-w-0 flex-col overflow-hidden rounded-xl border bg-card'>
      <div className='flex flex-wrap items-center justify-between gap-2 border-b px-4 py-2.5'>
        <div>
          <div className='flex items-center gap-2 text-sm font-semibold'>
            {t('进行中的请求')} <Badge variant='muted'>{visible.length}</Badge>
          </div>
          <div className='mt-0.5 text-[10.5px] text-muted-foreground'>{t('等待 → 流式输出；TTFT 从请求开始计，token 为增量估算')}</div>
        </div>
        <div className='flex items-center gap-2 text-[11px]'>
          <label className='flex items-center gap-1 text-muted-foreground'>
            <input type='checkbox' checked={onlyStream} onChange={(e) => onOnlyStream(e.target.checked)} /> {t('仅流式')}
          </label>
          <label className='flex items-center gap-1 text-muted-foreground'>
            <input type='checkbox' checked={followNew} onChange={(e) => onFollowNew(e.target.checked)} /> {t('跟随最新')}
          </label>
        </div>
      </div>
      {visible.length === 0 ? (
        <div className='flex flex-col items-center justify-center gap-1.5 px-6 py-10 text-center'>
          <span className='text-2xl text-muted-foreground/50'>∅</span>
          <div className='text-sm font-medium'>{t('当前没有在途请求')}</div>
          <p className='text-xs text-muted-foreground'>{t('发送一个流式请求后，start / delta / end 会实时出现在这里')}</p>
        </div>
      ) : (
        <div className='overflow-x-auto'>
          <table className='w-full min-w-[720px] text-[11.5px]'>
            <thead>
              <tr className='text-[10.5px] text-muted-foreground'>
                <th className='w-24 px-3 py-2 text-left font-normal'>{t('状态')}</th>
                <th className='px-2 py-2 text-left font-normal'>{t('模型 / 上游')}</th>
                <th className='px-2 py-2 text-left font-normal'>{t('路由')}</th>
                <th className='px-2 py-2 text-left font-normal'>API Key</th>
                {isAdmin && <th className='px-2 py-2 text-left font-normal'>{t('用户')}</th>}
                <th className='px-2 py-2 text-right font-normal'>TTFT</th>
                <th className='px-2 py-2 text-right font-normal'>{t('输出')}</th>
                <th className='px-2 py-2 text-left font-normal'>{t('速率')}</th>
                <th className='px-3 py-2 text-right font-normal'>{t('已用时')}</th>
              </tr>
            </thead>
            <tbody>
              {visible.map((row) => {
                const elapsed = row.elapsedMs || Math.max(0, now - row.startedAt)
                return (
                  <tr key={row.requestId} onClick={() => onSelect(row.requestId)}
                    className={cn('cursor-pointer border-t transition-colors hover:bg-secondary/50', row.requestId === selectedId && 'bg-secondary/70')}>
                    <td className='px-3 py-2 whitespace-nowrap'><StateBadge row={row} /></td>
                    <td className='max-w-56 px-2 py-2'>
                      <div className='truncate font-medium'>{row.model || '—'}</div>
                      <div className='truncate font-mono text-[10px] text-muted-foreground'>{row.upstreamModel || row.model || '—'}</div>
                    </td>
                    <td className='px-2 py-2'><span className='rounded bg-secondary px-1.5 py-0.5 font-mono text-[10px]'>{row.route || '—'}</span></td>
                    <td className='max-w-32 truncate px-2 py-2' title={row.key}>{row.key || '—'}</td>
                    {isAdmin && <td className='max-w-28 truncate px-2 py-2 text-muted-foreground'>{row.user || '—'}</td>}
                    <td className='num px-2 py-2 text-right whitespace-nowrap text-muted-foreground'>{row.ttftMs ? fmtMs(row.ttftMs) : '—'}</td>
                    <td className='num px-2 py-2 text-right whitespace-nowrap'>{row.tokens ? fmtInt(row.tokens) : '—'}</td>
                    <td className='px-2 py-2'>
                      <span className='flex items-center gap-1'>
                        <Sparkline values={row.rateHistory} color='var(--chart-2)' width={52} height={16} />
                        <span className='num text-[10px] text-muted-foreground'>{row.rate ? `${fmtInt(row.rate)}/s` : ''}</span>
                      </span>
                    </td>
                    <td className='num px-3 py-2 text-right whitespace-nowrap text-muted-foreground'>
                      {(elapsed / 1000).toFixed(1)}s
                    </td>
                  </tr>
                )
              })}
            </tbody>
          </table>
        </div>
      )}
      <div className='mt-auto flex items-center justify-between border-t px-3 py-1.5 text-[10px] text-muted-foreground'>        <span>{t('行内 token 与 TTFT 来自增量事件；结束的请求进入下方“最近完成”，保留 60 秒。')}</span>
        <span className='flex items-center gap-1'><ArrowDownUp className='size-3' /> {t('按开始时间')}</span>
      </div>
    </div>
  )
}
