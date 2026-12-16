import { useCallback } from 'react'
import { EChart } from '@/components/charts/echart'
import { axes, baseOption, type ChartTheme } from '@/lib/chart'
import { fmtCost, fmtInt, fmtMs, fmtTokens } from '@/lib/format'
import { locale, t } from '@/i18n'
import type { LivePoint, StatusClass, StatusSlice, TopKey, TopModel, TopRoute } from './types'

const clock = (ts: number) => new Date(ts).toLocaleTimeString(locale(), { hour12: false, hour: '2-digit', minute: '2-digit', second: '2-digit' })

export function ChartPlaceholder({ message, height = 220 }: { message: string; height?: number }) {
  return (
    <div className='flex items-center justify-center rounded-lg border border-dashed text-sm text-muted-foreground' style={{ height }}>
      {message}
    </div>
  )
}

const labelInterval = (count: number) => Math.max(0, Math.floor(count / 6))

/** 请求量（柱）与 Token/s（线） */
export function ThroughputChart({ points }: { points: LivePoint[] }) {
  const option = useCallback((th: ChartTheme) => {
    const labels = points.map((p) => clock(p.ts))
    return {
      ...baseOption(th),
      ...axes(th, labels),
      xAxis: { ...axes(th, labels).xAxis, axisLabel: { color: th.muted, interval: labelInterval(points.length) } },
      yAxis: [
        { ...axes(th, []).yAxis, minInterval: 1 },
        { type: 'value', splitLine: { show: false }, axisLabel: { color: th.muted, formatter: (v: number) => fmtTokens(v) } },
      ],
      tooltip: { ...(baseOption(th).tooltip as object), valueFormatter: (v: number) => fmtInt(v) },
      series: [
        { name: t('请求/s'), type: 'bar', barMaxWidth: 10, itemStyle: { color: th.palette[0], borderRadius: [2, 2, 0, 0] }, data: points.map((p) => p.requests) },
        { name: t('Token/s'), type: 'line', yAxisIndex: 1, smooth: true, symbol: 'none',
          lineStyle: { width: 2, color: th.palette[1] }, itemStyle: { color: th.palette[1] },
          areaStyle: { color: th.palette[1], opacity: 0.08 }, data: points.map((p) => p.tokens) },
      ],
    }
  }, [points])
  return <EChart option={option} height={220} />
}

/** P50 / P95（以及旧后端样本的 P99）延迟 */
export function LatencyChart({ points }: { points: LivePoint[] }) {
  const hasP99 = points.some((p) => p.p99 !== null)
  const option = useCallback((th: ChartTheme) => {
    const labels = points.map((p) => clock(p.ts))
    const series = [
      { name: 'P50', type: 'line', smooth: true, symbol: 'none', lineStyle: { width: 1.5, color: th.palette[2] }, itemStyle: { color: th.palette[2] }, data: points.map((p) => p.p50) },
      { name: 'P95', type: 'line', smooth: true, symbol: 'none', lineStyle: { width: 2, color: th.palette[3] }, itemStyle: { color: th.palette[3] }, data: points.map((p) => p.p95) },
      ...(hasP99 ? [{ name: 'P99', type: 'line', smooth: true, symbol: 'none', lineStyle: { width: 1.5, type: 'dashed', color: th.danger }, itemStyle: { color: th.danger }, data: points.map((p) => p.p99 ?? 0) }] : []),
    ]
    return {
      ...baseOption(th),
      ...axes(th, labels, (v) => fmtMs(v)),
      xAxis: { ...axes(th, labels).xAxis, axisLabel: { color: th.muted, interval: labelInterval(points.length) } },
      tooltip: { ...(baseOption(th).tooltip as object), valueFormatter: (v: number) => fmtMs(v) },
      series,
    }
  }, [points, hasP99])
  return <EChart option={option} height={220} />
}

/** 错误率（状态码 ≥ 400 的比例） */
export function ErrorRateChart({ points }: { points: LivePoint[] }) {
  const option = useCallback((th: ChartTheme) => {
    const labels = points.map((p) => clock(p.ts))
    return {
      ...baseOption(th),
      ...axes(th, labels, (v) => `${v.toFixed(1)}%`),
      xAxis: { ...axes(th, labels).xAxis, axisLabel: { color: th.muted, interval: labelInterval(points.length) } },
      tooltip: { ...(baseOption(th).tooltip as object), valueFormatter: (v: number) => `${v.toFixed(2)}%` },
      series: [{
        name: t('错误率'), type: 'line', smooth: true, symbol: 'none',
        lineStyle: { width: 2, color: th.danger }, itemStyle: { color: th.danger },
        areaStyle: { color: th.danger, opacity: 0.12 }, data: points.map((p) => p.errorRate * 100),
      }],
    }
  }, [points])
  return <EChart option={option} height={220} />
}

/** 成本：每分钟美元 */
export function CostChart({ points }: { points: LivePoint[] }) {
  const option = useCallback((th: ChartTheme) => {
    const labels = points.map((p) => clock(p.ts))
    return {
      ...baseOption(th),
      ...axes(th, labels, (v) => fmtCost(v)),
      xAxis: { ...axes(th, labels).xAxis, axisLabel: { color: th.muted, interval: labelInterval(points.length) } },
      tooltip: { ...(baseOption(th).tooltip as object), valueFormatter: (v: number) => fmtCost(v) },
      series: [{
        name: t('费用/分钟'), type: 'bar', barMaxWidth: 10,
        itemStyle: { color: th.palette[3], borderRadius: [2, 2, 0, 0] }, data: points.map((p) => p.cost),
      }],
    }
  }, [points])
  return <EChart option={option} height={220} />
}

/** 并发：全部 in-flight 与活跃流 */
export function StreamsChart({ points }: { points: LivePoint[] }) {
  const option = useCallback((th: ChartTheme) => {
    const labels = points.map((p) => clock(p.ts))
    return {
      ...baseOption(th),
      ...axes(th, labels),
      xAxis: { ...axes(th, labels).xAxis, axisLabel: { color: th.muted, interval: labelInterval(points.length) } },
      yAxis: { ...axes(th, []).yAxis, minInterval: 1 },
      series: [
        { name: t('并发'), type: 'line', smooth: true, symbol: 'none',
          lineStyle: { width: 2, color: th.palette[1] }, itemStyle: { color: th.palette[1] },
          areaStyle: { color: th.palette[1], opacity: 0.1 }, data: points.map((p) => p.concurrency) },
        { name: t('活跃流'), type: 'line', smooth: true, symbol: 'none',
          lineStyle: { width: 1.5, type: 'dashed', color: th.palette[5] }, itemStyle: { color: th.palette[5] },
          data: points.map((p) => p.streams) },
      ],
    }
  }, [points])
  return <EChart option={option} height={220} />
}

/** 实时缓存：缓存读 Token（柱）与响应缓存命中率（线） */
export function CacheLiveChart({ points }: { points: LivePoint[] }) {
  const option = useCallback((th: ChartTheme) => {
    const labels = points.map((p) => clock(p.ts))
    return {
      ...baseOption(th),
      ...axes(th, labels, (v) => fmtTokens(v)),
      xAxis: { ...axes(th, labels).xAxis, axisLabel: { color: th.muted, interval: labelInterval(points.length) } },
      yAxis: [
        { ...axes(th, []).yAxis, minInterval: 1 },
        { type: 'value', min: 0, max: 100, splitLine: { show: false }, axisLabel: { color: th.muted, formatter: (v: number) => `${Math.round(v)}%` } },
      ],
      legend: { top: 0, right: 0, icon: 'roundRect', itemWidth: 10, itemHeight: 10, textStyle: { color: th.muted, fontSize: 11 } },
      series: [
        { name: t('缓存读'), type: 'bar', barMaxWidth: 10, itemStyle: { color: th.palette[0] },
          data: points.map((p) => p.cacheRead) },
        { name: t('缓存命中率'), type: 'line', yAxisIndex: 1, smooth: true, symbol: 'none',
          lineStyle: { width: 2, color: th.success }, itemStyle: { color: th.success },
          data: points.map((p) => (p.requests > 0 ? (p.cacheHits / p.requests) * 100 : 0)) },
      ],
    }
  }, [points])
  return <EChart option={option} height={220} />
}

const STATUS_ORDER: StatusClass[] = ['2xx', '3xx', '4xx', '5xx', 'other']

function statusColor(name: StatusClass, th: ChartTheme) {
  if (name === '2xx') return th.success
  if (name === '3xx') return th.palette[1]
  if (name === '4xx') return th.warning
  if (name === '5xx') return th.danger
  return th.muted
}

/** 状态码分布（2xx/3xx/4xx/5xx） */
export function StatusChart({ slices, total }: { slices: StatusSlice[]; total: number }) {
  const option = useCallback((th: ChartTheme) => ({
    ...baseOption(th),
    tooltip: { ...(baseOption(th).tooltip as object), trigger: 'item', valueFormatter: (v: number) => fmtInt(v) },
    title: {
      text: fmtInt(total),
      subtext: t('请求'),
      left: 'center',
      top: '37%',
      textAlign: 'center',
      textStyle: { color: th.fg, fontSize: 20, fontWeight: 600 },
      subtextStyle: { color: th.muted, fontSize: 11 },
    },
    legend: { bottom: 0, left: 'center', icon: 'roundRect', itemWidth: 10, itemHeight: 10, textStyle: { color: th.muted, fontSize: 11 } },
    series: [{
      type: 'pie',
      radius: ['50%', '70%'],
      center: ['50%', '46%'],
      avoidLabelOverlap: true,
      itemStyle: { borderColor: th.card, borderWidth: 2 },
      label: { show: false },
      emphasis: { scaleSize: 4 },
      data: STATUS_ORDER.filter((name) => slices.some((s) => s.name === name)).map((name) => ({
        name,
        value: slices.find((s) => s.name === name)?.count ?? 0,
        itemStyle: { color: statusColor(name, th) },
      })),
    }],
  }), [slices, total])
  return <EChart option={option} height={220} />
}

/** Top 路由：请求数 + 失败数 */
export function TopRoutesChart({ rows }: { rows: TopRoute[] }) {
  const data = rows.slice(0, 5).reverse()
  const option = useCallback((th: ChartTheme) => {
    const names = data.map((r) => r.route)
    return {
      ...baseOption(th),
      grid: { left: 4, right: 44, top: 8, bottom: 4, containLabel: true },
      legend: { top: 0, right: 0, icon: 'roundRect', itemWidth: 10, itemHeight: 10, textStyle: { color: th.muted, fontSize: 11 } },
      tooltip: { ...(baseOption(th).tooltip as object), trigger: 'axis', valueFormatter: (v: number) => fmtInt(v) },
      xAxis: { type: 'value', splitNumber: 3, splitLine: { lineStyle: { color: th.border, type: 'dashed' } }, axisLabel: { color: th.muted, formatter: (v: number) => fmtInt(v) } },
      yAxis: {
        type: 'category', data: names,
        axisLine: { lineStyle: { color: th.border } }, axisTick: { show: false },
        axisLabel: { color: th.muted, width: 118, overflow: 'truncate' },
      },
      series: [
        { name: t('请求'), type: 'bar', barMaxWidth: 12, itemStyle: { color: th.palette[0], borderRadius: [0, 3, 3, 0] },
          label: { show: true, position: 'right', color: th.muted, fontSize: 11, formatter: '{c}' }, data: data.map((r) => r.requests) },
        { name: t('失败'), type: 'bar', barMaxWidth: 12, itemStyle: { color: th.danger, borderRadius: [0, 3, 3, 0] },
          data: data.map((r) => r.errors) },
      ],
    }
  }, [data])
  return <EChart option={option} height={220} />
}

/** Top 模型：Token 数 */
export function TopModelsChart({ rows }: { rows: TopModel[] }) {
  const data = rows.slice(0, 5).reverse()
  const option = useCallback((th: ChartTheme) => {
    const names = data.map((r) => r.model)
    return {
      ...baseOption(th),
      grid: { left: 4, right: 48, top: 8, bottom: 4, containLabel: true },
      tooltip: { ...(baseOption(th).tooltip as object), trigger: 'axis', valueFormatter: (v: number) => fmtTokens(v) },
      xAxis: { type: 'value', splitNumber: 3, splitLine: { lineStyle: { color: th.border, type: 'dashed' } }, axisLabel: { color: th.muted, formatter: (v: number) => fmtTokens(v) } },
      yAxis: {
        type: 'category', data: names,
        axisLine: { lineStyle: { color: th.border } }, axisTick: { show: false },
        axisLabel: { color: th.muted, width: 130, overflow: 'truncate' },
      },
      series: [{
        name: 'Token', type: 'bar', barMaxWidth: 14,
        itemStyle: { color: th.palette[1], borderRadius: [0, 3, 3, 0] },
        label: { show: true, position: 'right', color: th.muted, fontSize: 11, formatter: (p: { value?: unknown }) => fmtTokens(Number(p.value ?? 0)) },
        data: data.map((r) => r.tokens),
      }],
    }
  }, [data])
  return <EChart option={option} height={220} />
}

/** Top Key：请求数 + 失败数 */
export function TopKeysChart({ rows }: { rows: TopKey[] }) {
  const data = rows.slice(0, 5).reverse()
  const option = useCallback((th: ChartTheme) => {
    const names = data.map((r) => r.key)
    return {
      ...baseOption(th),
      grid: { left: 4, right: 44, top: 8, bottom: 4, containLabel: true },
      legend: { top: 0, right: 0, icon: 'roundRect', itemWidth: 10, itemHeight: 10, textStyle: { color: th.muted, fontSize: 11 } },
      tooltip: { ...(baseOption(th).tooltip as object), trigger: 'axis', valueFormatter: (v: number) => fmtInt(v) },
      xAxis: { type: 'value', splitNumber: 3, splitLine: { lineStyle: { color: th.border, type: 'dashed' } }, axisLabel: { color: th.muted, formatter: (v: number) => fmtInt(v) } },
      yAxis: {
        type: 'category', data: names,
        axisLine: { lineStyle: { color: th.border } }, axisTick: { show: false },
        axisLabel: { color: th.muted, width: 118, overflow: 'truncate' },
      },
      series: [
        { name: t('请求'), type: 'bar', barMaxWidth: 12, itemStyle: { color: th.palette[0], borderRadius: [0, 3, 3, 0] },
          label: { show: true, position: 'right', color: th.muted, fontSize: 11, formatter: '{c}' }, data: data.map((r) => r.requests) },
        { name: t('失败'), type: 'bar', barMaxWidth: 12, itemStyle: { color: th.danger, borderRadius: [0, 3, 3, 0] },
          data: data.map((r) => r.errors) },
      ],
    }
  }, [data])
  return <EChart option={option} height={220} />
}
