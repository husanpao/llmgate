import { useCallback } from 'react'
import { EChart } from '@/components/charts/echart'
import { axes, baseOption, type ChartTheme } from '@/lib/chart'
import { fmtCost, fmtInt, fmtMs, fmtTokens } from '@/lib/format'
import { locale, t } from '@/i18n'
import type { DashboardSample, StatusClass, StatusSlice, TopModel, TopRoute } from './types'

const clock = (ts: number) => new Date(ts).toLocaleTimeString(locale(), { hour12: false, hour: '2-digit', minute: '2-digit', second: '2-digit' })

export function ChartPlaceholder({ message, height = 220 }: { message: string; height?: number }) {
  return (
    <div className='flex items-center justify-center rounded-lg border border-dashed text-sm text-muted-foreground' style={{ height }}>
      {message}
    </div>
  )
}

/** 请求量（柱）与 Token/s（线） */
export function ThroughputChart({ samples }: { samples: DashboardSample[] }) {
  const option = useCallback((th: ChartTheme) => {
    const labels = samples.map((s) => clock(s.ts))
    return {
      ...baseOption(th),
      ...axes(th, labels),
      xAxis: { ...axes(th, labels).xAxis, axisLabel: { color: th.muted, interval: Math.max(0, Math.floor(samples.length / 6)) } },
      yAxis: [
        { ...axes(th, []).yAxis, minInterval: 1 },
        { type: 'value', splitLine: { show: false }, axisLabel: { color: th.muted, formatter: (v: number) => fmtTokens(v) } },
      ],
      tooltip: { ...(baseOption(th).tooltip as object), valueFormatter: (v: number) => fmtInt(v) },
      series: [
        { name: t('请求/s'), type: 'bar', barMaxWidth: 10, itemStyle: { color: th.palette[0], borderRadius: [2, 2, 0, 0] }, data: samples.map((s) => s.qps) },
        { name: t('Token/s'), type: 'line', yAxisIndex: 1, smooth: true, symbol: 'none',
          lineStyle: { width: 2, color: th.palette[1] }, itemStyle: { color: th.palette[1] },
          areaStyle: { color: th.palette[1], opacity: 0.08 }, data: samples.map((s) => s.tokens) },
      ],
    }
  }, [samples])
  return <EChart option={option} height={220} />
}

/** P50 / P95 / P99 延迟（卡片里是 5 分钟滚动窗口分位） */
export function LatencyChart({ samples }: { samples: DashboardSample[] }) {
  const option = useCallback((th: ChartTheme) => {
    const labels = samples.map((s) => clock(s.ts))
    return {
      ...baseOption(th),
      ...axes(th, labels, (v) => fmtMs(v)),
      xAxis: { ...axes(th, labels).xAxis, axisLabel: { color: th.muted, interval: Math.max(0, Math.floor(samples.length / 6)) } },
      tooltip: { ...(baseOption(th).tooltip as object), valueFormatter: (v: number) => fmtMs(v) },
      series: [
        { name: 'P50', type: 'line', smooth: true, symbol: 'none', lineStyle: { width: 1.5, color: th.palette[2] }, itemStyle: { color: th.palette[2] }, data: samples.map((s) => s.p50) },
        { name: 'P95', type: 'line', smooth: true, symbol: 'none', lineStyle: { width: 2, color: th.palette[3] }, itemStyle: { color: th.palette[3] }, data: samples.map((s) => s.p95) },
        { name: 'P99', type: 'line', smooth: true, symbol: 'none', lineStyle: { width: 1.5, type: 'dashed', color: th.danger }, itemStyle: { color: th.danger }, data: samples.map((s) => s.p99) },
      ],
    }
  }, [samples])
  return <EChart option={option} height={220} />
}

/** 错误率（状态码 ≥ 400 的比例） */
export function ErrorRateChart({ samples }: { samples: DashboardSample[] }) {
  const option = useCallback((th: ChartTheme) => {
    const labels = samples.map((s) => clock(s.ts))
    return {
      ...baseOption(th),
      ...axes(th, labels, (v) => `${v.toFixed(1)}%`),
      xAxis: { ...axes(th, labels).xAxis, axisLabel: { color: th.muted, interval: Math.max(0, Math.floor(samples.length / 6)) } },
      tooltip: { ...(baseOption(th).tooltip as object), valueFormatter: (v: number) => `${v.toFixed(2)}%` },
      series: [{
        name: t('错误率'), type: 'line', smooth: true, symbol: 'none',
        lineStyle: { width: 2, color: th.danger }, itemStyle: { color: th.danger },
        areaStyle: { color: th.danger, opacity: 0.12 }, data: samples.map((s) => s.errorRate * 100),
      }],
    }
  }, [samples])
  return <EChart option={option} height={220} />
}

/** 成本：每分钟美元 */
export function CostChart({ samples }: { samples: DashboardSample[] }) {
  const option = useCallback((th: ChartTheme) => {
    const labels = samples.map((s) => clock(s.ts))
    return {
      ...baseOption(th),
      ...axes(th, labels, (v) => fmtCost(v)),
      xAxis: { ...axes(th, labels).xAxis, axisLabel: { color: th.muted, interval: Math.max(0, Math.floor(samples.length / 6)) } },
      tooltip: { ...(baseOption(th).tooltip as object), valueFormatter: (v: number) => fmtCost(v) },
      series: [{
        name: t('费用/分钟'), type: 'bar', barMaxWidth: 10,
        itemStyle: { color: th.palette[3], borderRadius: [2, 2, 0, 0] }, data: samples.map((s) => s.cost),
      }],
    }
  }, [samples])
  return <EChart option={option} height={220} />
}

/** 并发：活跃流（以及 schema 就绪后的全部 in-flight） */
export function StreamsChart({ samples }: { samples: DashboardSample[] }) {
  const hasInflight = samples.some((s) => s.inflight !== null)
  const option = useCallback((th: ChartTheme) => {
    const labels = samples.map((s) => clock(s.ts))
    return {
      ...baseOption(th),
      ...axes(th, labels),
      xAxis: { ...axes(th, labels).xAxis, axisLabel: { color: th.muted, interval: Math.max(0, Math.floor(samples.length / 6)) } },
      yAxis: { ...axes(th, []).yAxis, minInterval: 1 },
      series: [
        { name: t('活跃流'), type: 'line', smooth: true, symbol: 'none',
          lineStyle: { width: 2, color: th.palette[1] }, itemStyle: { color: th.palette[1] },
          areaStyle: { color: th.palette[1], opacity: 0.12 }, data: samples.map((s) => s.streams) },
        ...(hasInflight ? [{ name: t('全部并发'), type: 'line', smooth: true, symbol: 'none',
          lineStyle: { width: 1.5, type: 'dashed', color: th.palette[5] }, itemStyle: { color: th.palette[5] },
          data: samples.map((s) => s.inflight ?? 0) }] : []),
      ],
    }
  }, [samples, hasInflight])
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

/** Top 模型：Token 数（括号内请求数在页面列表里） */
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
