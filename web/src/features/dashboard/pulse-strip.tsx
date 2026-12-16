import { type ReactNode } from 'react'
import { cn } from '@/lib/utils'
import { fmtCost, fmtInt, fmtMs, fmtTokens } from '@/lib/format'
import { t } from '@/i18n'
import { Sparkline } from './kpi'
import type { ChartTotals, DashboardCards, LivePoint, StatusSlice } from './types'

function Pulse({ label, value, unit, sub, series, color, tone, loading }: {
  label: ReactNode
  value: ReactNode
  unit?: ReactNode
  sub: ReactNode
  series: number[]
  color: string
  tone?: 'danger' | 'warning'
  loading?: boolean
}) {
  return (
    <div className='min-w-0 rounded-xl border bg-card px-4 py-3'>
      <div className='truncate text-[11.5px] font-medium tracking-wide text-subtle-foreground'>{label}</div>
      <div className='mt-1 flex items-end justify-between gap-2'>
        <div className={cn('num min-w-0 truncate text-[24px] leading-none font-semibold tracking-tight',
          tone === 'danger' ? 'text-destructive' : tone === 'warning' ? 'text-warning' : 'text-foreground')}>
          {loading ? '—' : value}
          {unit && !loading && <span className='ms-0.5 text-[11px] font-normal text-muted-foreground'>{unit}</span>}
        </div>
        <Sparkline values={series} color={color} width={64} height={24} className='mb-0.5' />
      </div>
      <div className='mt-1 truncate text-[10.5px] text-muted-foreground'>{loading ? '—' : sub}</div>
    </div>
  )
}

/** 6 格 KPI 脉搏条：与图表共用同一批 points，sparkline 用内联 SVG。 */
export function PulseStrip({ cards, totals, points, status, loading }: {
  cards: DashboardCards | null
  totals: ChartTotals | null
  points: LivePoint[]
  status: { slices: StatusSlice[]; total: number }
  loading: boolean
}) {
  const series = (get: (p: LivePoint) => number) => points.slice(-60).map(get)
  const peak = points.length > 0 ? Math.max(...points.map((p) => p.requests)) : 0
  const err4 = status.slices.find((s) => s.name === '4xx')?.count ?? 0
  const err5 = status.slices.find((s) => s.name === '5xx')?.count ?? 0
  const errorRate = totals?.error_rate ?? cards?.error_rate ?? 0
  const inflight = totals?.inflight ?? cards?.inflight ?? cards?.active_streams ?? 0
  const maxConc = totals?.max_concurrency
  const queued = totals?.queued

  return (
    <div className='grid grid-cols-2 gap-3 md:grid-cols-3 xl:grid-cols-6'>
      <Pulse label={t('请求速率')} value={cards ? cards.qps.toFixed(1) : '—'} unit='QPS'
        sub={t('峰值 {n}', { n: peak.toFixed(1) })} series={series((p) => p.requests)} color='var(--chart-1)' loading={loading} />
      <Pulse label={t('延迟 P95')} value={fmtMs(totals?.p95_ms ?? cards?.p95_ms)}
        sub={`P50 ${fmtMs(totals?.p50_ms ?? cards?.p50_ms)} · P99 ${fmtMs(totals?.p99_ms ?? cards?.p99_ms)}`}
        series={series((p) => p.p95)} color='var(--chart-4)' loading={loading} />
      <Pulse label={t('Token 吞吐')} value={fmtTokens(cards?.tokens_per_s)} unit='/s'
        sub={totals
          ? t('输入 {input} · 输出 {output}', { input: fmtTokens(totals.input_tokens), output: fmtTokens(totals.output_tokens) })
          : t('输入 + 输出 / 秒')}
        series={series((p) => p.tokens)} color='var(--chart-2)' loading={loading} />
      <Pulse label={t('错误率')} value={`${(errorRate * 100).toFixed(2)}%`}
        tone={errorRate > 0.02 ? 'danger' : errorRate > 0.005 ? 'warning' : undefined}
        sub={t('{e4} 个 4xx · {e5} 个 5xx', { e4: fmtInt(err4), e5: fmtInt(err5) })}
        series={series((p) => p.errorRate * 100)} color={errorRate > 0.005 ? 'var(--warning)' : 'var(--success)'} loading={loading} />
      <Pulse label={t('在途 / 并发')} value={fmtInt(inflight)}
        sub={t('上限 {max} · 排队 {queue}', { max: maxConc != null ? fmtInt(maxConc) : '—', queue: queued != null ? fmtInt(queued) : '—' })}
        series={series((p) => p.concurrency)} color='var(--chart-3)' loading={loading}
        tone={maxConc ? (inflight > maxConc * 0.95 ? 'danger' : inflight > maxConc * 0.8 ? 'warning' : undefined) : undefined} />
      <Pulse label={t('成本 / 分钟')} value={fmtCost(cards?.cost_usd_per_min)} unit={t('/min')}
        sub={t('今日累计 {cost}', { cost: fmtCost(cards?.cost_usd_24h) })}
        series={series((p) => p.cost)} color='var(--chart-5)' loading={loading} />
    </div>
  )
}
