import { RefreshCw } from 'lucide-react'
import { Button } from '@/components/ui/button'
import { fmtInt } from '@/lib/format'
import { t } from '@/i18n'
import { cn } from '@/lib/utils'

const EVENTS = ['start', 'first_token', 'delta', 'end'] as const

/** 事件与背压：队列/丢弃/重连/心跳 + 事件类型分布。 */
export function EventsPanel({ counts, dropped, reconnects, eventRate, heartbeatAge, onResync }: {
  counts: Record<string, number>
  dropped: number
  reconnects: number
  eventRate: number
  heartbeatAge: number | null
  onResync: () => void
}) {
  const max = Math.max(1, ...EVENTS.map((e) => counts[e] ?? 0))
  return (
    <div className='flex min-w-0 flex-col overflow-hidden rounded-xl border bg-card'>
      <div className='flex items-center justify-between gap-2 border-b px-4 py-2.5'>
        <div>
          <div className='text-sm font-semibold'>{t('事件与背压')}</div>
          <div className='mt-0.5 text-[10.5px] text-muted-foreground'>{t('服务端队列 / 客户端 50ms 合并')}</div>
        </div>
        <Button variant='ghost' size='sm' className='h-7 px-2 text-[11px]' onClick={onResync}><RefreshCw /> {t('强制重同步')}</Button>
      </div>
      <div className='grid grid-cols-2 gap-2 px-3 pt-3'>
        <Stat label={t('服务端积压')} value={t('未上报')} muted />
        <Stat label={t('丢弃事件')} value={fmtInt(dropped)} tone={dropped > 0 ? 'danger' : undefined} />
        <Stat label={t('重连次数')} value={fmtInt(reconnects)} />
        <Stat label={t('距上次帧')} value={heartbeatAge == null ? '—' : `${Math.round(heartbeatAge / 1000)}s`} />
      </div>
      <div className='grid gap-1.5 px-4 py-3'>
        <div className='flex items-center justify-between text-[10px] text-muted-foreground'>
          <span>{t('事件类型')}</span>
          <span className='num'>{t('{n}/s', { n: fmtInt(eventRate) })}</span>
        </div>
        {EVENTS.map((e) => (
          <div key={e} className='grid grid-cols-[64px_1fr_56px] items-center gap-2 text-[10.5px]'>
            <span className='font-mono text-muted-foreground'>{e}</span>
            <span className='h-1.5 overflow-hidden rounded-full bg-secondary'>
              <i className={cn('block h-full rounded-full', e === 'delta' ? 'bg-primary' : e === 'end' ? 'bg-warning' : 'bg-[var(--chart-4)]')}
                style={{ width: `${Math.max(1, ((counts[e] ?? 0) / max) * 100)}%` }} />
            </span>
            <b className='num text-right font-medium'>{fmtInt(counts[e] ?? 0)}</b>
          </div>
        ))}
      </div>
      {dropped > 0 && (
        <div className='mx-3 mb-3 rounded-md bg-destructive/10 px-2 py-1.5 text-[10.5px] text-destructive'>
          {t('delta 已丢弃 {n}，文本可能不完整；点击“强制重同步”对齐状态。', { n: fmtInt(dropped) })}
        </div>
      )}
    </div>
  )
}

function Stat({ label, value, muted, tone }: { label: string; value: string; muted?: boolean; tone?: 'danger' }) {
  return (
    <div className='rounded-lg border px-2 py-1.5'>
      <div className='text-[10px] text-muted-foreground'>{label}</div>
      <div className={cn('num mt-0.5 text-base font-semibold', muted && 'text-muted-foreground', tone === 'danger' && 'text-destructive')}>{value}</div>
    </div>
  )
}
