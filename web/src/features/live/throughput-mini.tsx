import { useCallback } from 'react'
import { EChart } from '@/components/charts/echart'
import { axes, baseOption, type ChartTheme } from '@/lib/chart'
import { fmtInt, fmtMs, fmtTokens } from '@/lib/format'
import { t } from '@/i18n'
import type { LiveHistory, LiveMetrics } from './use-live-metrics'

const labels = (n: number) => Array.from({ length: n }, (_, i) => (i % 15 === 0 ? `-${n - i}s` : ''))

/** 实时吞吐 3 连图：并发 / TTFT 分位 / 输出 token/s。 */
export function ThroughputMini({ history, current }: { history: LiveHistory; current: LiveMetrics }) {
  const conc = useCallback((th: ChartTheme) => ({
    ...baseOption(th),
    ...axes(th, labels(history.concurrency.length)),
    legend: { show: false },
    grid: { left: 2, right: 6, top: 8, bottom: 2, containLabel: true },
    tooltip: { ...(baseOption(th).tooltip as object), valueFormatter: (v: number) => fmtInt(v) },
    series: [
      { name: t('并发'), type: 'line', smooth: true, symbol: 'none', lineStyle: { width: 1.5, color: th.palette[0] },
        itemStyle: { color: th.palette[0] }, areaStyle: { color: th.palette[0], opacity: 0.12 }, data: history.concurrency },
      { name: t('流式'), type: 'line', smooth: true, symbol: 'none', lineStyle: { width: 1.2, type: 'dashed', color: th.palette[2] },
        itemStyle: { color: th.palette[2] }, data: history.ttftP95.map((_, i) => Math.max(0, (history.concurrency[i] ?? 0) - 2)) },
    ],
  }), [history])

  const ttft = useCallback((th: ChartTheme) => ({
    ...baseOption(th),
    ...axes(th, labels(history.ttftP95.length), (v) => fmtMs(v)),
    legend: { show: false },
    grid: { left: 2, right: 6, top: 8, bottom: 2, containLabel: true },
    tooltip: { ...(baseOption(th).tooltip as object), valueFormatter: (v: number) => fmtMs(v) },
    series: [
      { name: 'P50', type: 'line', smooth: true, symbol: 'none', lineStyle: { width: 1.3, color: th.palette[2] }, itemStyle: { color: th.palette[2] }, data: history.ttftP50 },
      { name: 'P95', type: 'line', smooth: true, symbol: 'none', lineStyle: { width: 1.5, color: th.palette[0] },
        itemStyle: { color: th.palette[0] }, areaStyle: { color: th.palette[0], opacity: 0.08 }, data: history.ttftP95 },
    ],
  }), [history])

  const tps = useCallback((th: ChartTheme) => ({
    ...baseOption(th),
    ...axes(th, labels(history.tps.length), (v) => fmtTokens(v)),
    legend: { show: false },
    grid: { left: 2, right: 6, top: 8, bottom: 2, containLabel: true },
    tooltip: { ...(baseOption(th).tooltip as object), valueFormatter: (v: number) => fmtTokens(v) },
    series: [{ name: 'token/s', type: 'line', smooth: true, symbol: 'none', lineStyle: { width: 1.5, color: th.palette[1] },
      itemStyle: { color: th.palette[1] }, areaStyle: { color: th.palette[1], opacity: 0.14 }, data: history.tps }],
  }), [history])

  return (
    <div className='grid min-w-0 gap-2 sm:grid-cols-3'>
      <Mini title={t('并发 / 流式')} value={`${fmtInt(current.inflight)} / ${fmtInt(current.streaming)}`} option={conc} />
      <Mini title={t('首 token 分位')} value={current.ttftP95 ? fmtMs(current.ttftP95) : '—'} option={ttft} />
      <Mini title={t('输出 token/s')} value={`${fmtTokens(current.tps)} tok/s`} option={tps} />
    </div>
  )
}

function Mini({ title, value, option }: {
  title: string
  value: string
  option: (t: ChartTheme) => import('@/lib/chart').ChartOption
}) {
  return (
    <div className='min-w-0 rounded-lg border p-1.5'>
      <div className='flex items-center justify-between gap-2 px-1 text-[10px] text-muted-foreground'>
        <span className='truncate'>{title}</span>
        <span className='num shrink-0'>{value}</span>
      </div>
      <EChart option={option} height={118} />
    </div>
  )
}
