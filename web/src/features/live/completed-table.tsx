import { useMemo } from 'react'
import { Link } from '@tanstack/react-router'
import { Badge } from '@/components/ui/badge'
import { fmtCost, fmtInt, fmtMs } from '@/lib/format'
import { t } from '@/i18n'
import { shortId } from '@/features/dashboard/derive'
import type { SessionRow } from '@/features/dashboard/types'

/** 最近完成：end 事件聚合的状态、TTFT、token、耗时、费用，保留 60 秒。 */
export function CompletedTable({ rows, isAdmin }: { rows: SessionRow[]; isAdmin: boolean }) {
  const done = useMemo(() => rows.filter((r) => r.done).sort((a, b) => b.updatedAt - a.updatedAt).slice(0, 20), [rows])
  return (
    <div className='min-w-0 overflow-hidden rounded-xl border bg-card'>
      <div className='flex items-center justify-between border-b px-4 py-2.5'>
        <div>
          <div className='text-sm font-semibold'>{t('最近完成')}</div>
          <div className='mt-0.5 text-[10.5px] text-muted-foreground'>{t('end 事件聚合：状态、TTFT、token、耗时、费用')}</div>
        </div>
        <Link to='/logs' className='text-[11px] text-muted-foreground hover:text-foreground'>{t('请求日志')}</Link>
      </div>
      {done.length === 0 ? (
        <div className='px-4 py-6 text-center text-xs text-muted-foreground'>{t('还没有完成的请求')}</div>
      ) : (
        <div className='overflow-x-auto'>
          <table className='w-full min-w-[760px] text-[11.5px]'>
            <thead>
              <tr className='text-[10.5px] text-muted-foreground'>
                <th className='px-3 py-2 text-left font-normal'>{t('状态')}</th>
                <th className='px-2 py-2 text-left font-normal'>{t('请求')}</th>
                <th className='px-2 py-2 text-left font-normal'>{t('模型 / 上游')}</th>
                <th className='px-2 py-2 text-left font-normal'>{t('路由')}</th>
                <th className='px-2 py-2 text-left font-normal'>Key</th>
                {isAdmin && <th className='px-2 py-2 text-left font-normal'>{t('用户')}</th>}
                <th className='px-2 py-2 text-right font-normal'>TTFT</th>
                <th className='px-2 py-2 text-right font-normal'>{t('输出')}</th>
                <th className='px-2 py-2 text-right font-normal'>{t('总耗时')}</th>
                <th className='px-3 py-2 text-right font-normal'>{t('费用')}</th>
              </tr>
            </thead>
            <tbody>
              {done.map((r) => (
                <tr key={r.requestId} className='border-t'>
                  <td className='px-3 py-2'><Badge variant={r.status >= 400 ? 'danger' : 'success'}>{r.status || '—'}</Badge></td>
                  <td className='px-2 py-2 font-mono text-[10.5px]' title={r.requestId}>{shortId(r.requestId)}</td>
                  <td className='max-w-56 px-2 py-2'>
                    <div className='truncate'>{r.model}</div>
                    <div className='truncate font-mono text-[10px] text-muted-foreground'>{r.upstreamModel || '—'}</div>
                  </td>
                  <td className='px-2 py-2'><span className='rounded bg-secondary px-1.5 py-0.5 font-mono text-[10px]'>{r.route}</span></td>
                  <td className='max-w-28 truncate px-2 py-2'>{r.key}</td>
                  {isAdmin && <td className='max-w-28 truncate px-2 py-2 text-muted-foreground'>{r.user || '—'}</td>}
                  <td className='num px-2 py-2 text-right text-muted-foreground'>{r.ttftMs ? fmtMs(r.ttftMs) : '—'}</td>
                  <td className='num px-2 py-2 text-right'>{fmtInt(r.outputTokens || r.tokens)}</td>
                  <td className='num px-2 py-2 text-right text-muted-foreground'>{fmtMs(r.elapsedMs)}</td>
                  <td className='num px-3 py-2 text-right'>{fmtCost(r.costUsd)}</td>
                </tr>
              ))}
            </tbody>
          </table>
        </div>
      )}
    </div>
  )
}
