import { type ReactNode } from 'react'
import { cn } from '@/lib/utils'

/** 迷你趋势线：纯 SVG，避免为每张 KPI 再起一个 ECharts 实例。 */
export function Sparkline({ values, color, height = 36, width = 96, className }: {
  values: number[]
  color: string
  height?: number
  width?: number
  className?: string
}) {
  const data = values.filter((v) => Number.isFinite(v))
  if (data.length < 2) {
    return <div className={cn('shrink-0', className)} style={{ height, width }} aria-hidden />
  }
  const min = Math.min(...data)
  const max = Math.max(...data)
  const range = max - min || 1
  const points = data.map((v, i) => {
    const x = (i / (data.length - 1)) * width
    const y = height - 3 - ((v - min) / range) * (height - 6)
    return [x, y] as const
  })
  const line = points.map(([x, y], i) => `${i === 0 ? 'M' : 'L'}${x.toFixed(1)},${y.toFixed(1)}`).join(' ')
  const area = `${line} L${width},${height} L0,${height} Z`
  return (
    <svg width={width} height={height} viewBox={`0 0 ${width} ${height}`} className={cn('shrink-0', className)}
      style={{ color }} aria-hidden>
      <path d={area} fill='currentColor' opacity={0.1} />
      <path d={line} fill='none' stroke='currentColor' strokeWidth={1.5} strokeLinejoin='round' strokeLinecap='round' />
    </svg>
  )
}

/** KPI 卡片：数字优先，右侧迷你趋势线，底部说明。 */
export function KpiCard({ label, value, sub, series, color, loading }: {
  label: ReactNode
  value: ReactNode
  sub?: ReactNode
  series: number[]
  color: string
  loading?: boolean
}) {
  return (
    <div className='flex min-w-0 items-start justify-between gap-3 rounded-xl border bg-card px-4 py-3.5'>
      <div className='min-w-0'>
        <div className='truncate text-xs font-medium tracking-wide text-subtle-foreground'>{label}</div>
        <div className='num mt-1 truncate text-[26px] leading-tight font-semibold tracking-tight'>
          {loading ? <span className='text-muted-foreground'>—</span> : value}
        </div>
        <div className='mt-1 truncate text-xs text-muted-foreground'>{sub}</div>
      </div>
      <Sparkline values={series} color={color} className='mt-1' />
    </div>
  )
}
