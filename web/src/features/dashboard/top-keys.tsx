import { fmtCost, fmtInt, fmtTokens } from '@/lib/format'
import { t } from '@/i18n'
import { cn } from '@/lib/utils'
import type { TopKey } from './types'

/** ⑩ Top API Key：HTML 表 + 请求量 meter + 失败率。 */
export function TopKeysTable({ rows }: { rows: TopKey[] }) {
  const data = rows.slice(0, 5)
  const max = Math.max(1, ...data.map((r) => r.requests))
  if (data.length === 0) {
    return <div className='flex h-[232px] items-center justify-center text-xs text-muted-foreground'>{t('暂无 Key 调用')}</div>
  }
  return (
    <div className='overflow-x-auto'>
      <table className='w-full text-[11.5px]'>
        <thead>
          <tr className='text-[10.5px] text-muted-foreground'>
            <th className='py-1.5 text-left font-normal'>Key</th>
            <th className='py-1.5 text-right font-normal'>{t('请求')}</th>
            <th className='py-1.5 text-right font-normal'>Token</th>
            <th className='py-1.5 text-right font-normal'>{t('费用')}</th>
            <th className='py-1.5 text-right font-normal'>{t('失败')}</th>
          </tr>
        </thead>
        <tbody>
          {data.map((r) => {
            const rate = r.requests > 0 ? (r.errors / r.requests) * 100 : 0
            return (
              <tr key={r.key} className='border-t'>
                <td className='max-w-36 py-2 pe-2'>
                  <div className='truncate font-medium' title={r.key}>{r.key || '—'}</div>
                  <div className='mt-1 h-1 overflow-hidden rounded-full bg-secondary'>
                    <div className='h-full rounded-full bg-primary' style={{ width: `${Math.max(2, (r.requests / max) * 100)}%` }} />
                  </div>
                </td>
                <td className='num py-2 text-right whitespace-nowrap'>{fmtTokens(r.requests)}</td>
                <td className='num py-2 text-right whitespace-nowrap'>{fmtTokens(r.tokens)}</td>
                <td className='num py-2 text-right whitespace-nowrap'>{fmtCost(r.cost_usd)}</td>
                <td className='py-2 text-right whitespace-nowrap'>
                  <span className={cn('num', rate > 1 ? 'text-warning' : 'text-muted-foreground')}>{rate.toFixed(1)}%</span>
                </td>
              </tr>
            )
          })}
        </tbody>
      </table>
    </div>
  )
}

/** ⑪ 上游健康：成功率 meter + P95/冷却。 */
export function ProviderHealthGrid({ rows }: { rows: import('./types').ProviderHealth[] }) {
  if (rows.length === 0) {
    return <div className='flex h-24 items-center justify-center text-xs text-muted-foreground'>{t('暂无上游健康数据')}</div>
  }
  return (
    <div className='grid gap-2 sm:grid-cols-2 xl:grid-cols-4'>
      {rows.map((h, i) => {
        const cooling = (h.cooldown_ms ?? 0) > 0
        const pct = h.success_rate != null ? h.success_rate * 100 : null
        return (
          <div key={`${h.credential}-${h.upstream_model}-${i}`} className='rounded-lg border px-3 py-2'>
            <div className='flex items-start justify-between gap-2'>
              <div className='min-w-0'>
                <div className='truncate text-xs font-semibold'>{h.credential_name ?? h.credential}</div>
                <div className='truncate font-mono text-[10px] text-muted-foreground'>{h.upstream_model}</div>
              </div>
              <span className={cn('shrink-0 rounded-full px-1.5 py-0.5 text-[10px]',
                cooling ? 'bg-destructive/10 text-destructive' : 'bg-success-soft text-success')}>
                {cooling ? t('冷却 {s}s', { s: Math.round((h.cooldown_ms ?? 0) / 1000) }) : pct != null ? `${pct.toFixed(1)}%` : '—'}
              </span>
            </div>
            <div className='mt-2 h-1.5 overflow-hidden rounded-full bg-secondary'>
              <div className={cn('h-full rounded-full', cooling ? 'bg-destructive' : (pct ?? 100) < 98 ? 'bg-warning' : 'bg-success')}
                style={{ width: `${cooling ? 100 : Math.max(2, Math.min(100, pct ?? 0))}%` }} />
            </div>
            <div className='mt-1 flex justify-between text-[10px] text-muted-foreground'>
              <span>{t('成功率')}</span>
              <span className='num'>{cooling ? '—' : h.avg_ms != null ? t('平均 {v}ms', { v: fmtInt(h.avg_ms) }) : '—'}</span>
            </div>
          </div>
        )
      })}
    </div>
  )
}
