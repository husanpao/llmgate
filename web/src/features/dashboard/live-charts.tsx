import { useCallback } from 'react'
import { EChart } from '@/components/charts/echart'
import { axes, baseOption, type ChartTheme } from '@/lib/chart'
import { fmtCost, fmtInt, fmtMs, fmtTokens } from '@/lib/format'
import { locale, t } from '@/i18n'
import type { ChartTotals, LivePoint, StatusClass, StatusSlice, TopModel, TopRoute } from './types'
import type { TrafficRange } from './traffic-series'

const timeLabel = (ts: number, range: TrafficRange) => {
  const d = new Date(ts)
  if (range === '7d') return `${d.getMonth() + 1}/${d.getDate()}`
  if (range === '24h') return d.toLocaleTimeString(locale(), { hour12: false, hour: '2-digit', minute: '2-digit' })
  return d.toLocaleTimeString(locale(), { hour12: false, hour: '2-digit', minute: '2-digit', second: range === '5m' ? '2-digit' : undefined })
}

const labelsOf = (points: LivePoint[], range: TrafficRange) => points.map((p) => timeLabel(p.ts, range))
const labelInterval = (count: number) => Math.max(0, Math.floor(count / 6))

function timeAxis(t: ChartTheme, labels: string[], count: number) {
  return { ...axes(t, labels).xAxis, axisLabel: { color: t.muted, interval: labelInterval(count), hideOverlap: true } }
}

/** ① 请求量与错误率：成功/4xx/5xx 堆叠柱 + 右轴错误率折线 */
export function RequestVolumeChart({ points, range }: { points: LivePoint[]; range: TrafficRange }) {
  const option = useCallback((th: ChartTheme) => {
    const labels = labelsOf(points, range)
    return {
      ...baseOption(th),
      ...axes(th, labels),
      xAxis: timeAxis(th, labels, points.length),
      yAxis: [
        { ...axes(th, []).yAxis, minInterval: 1 },
        { type: 'value', min: 0, splitLine: { show: false }, axisLabel: { color: th.muted, formatter: (v: number) => `${v.toFixed(1)}%` } },
      ],
      tooltip: { ...(baseOption(th).tooltip as object), valueFormatter: undefined },
      series: [
        { name: t('成功'), type: 'bar', stack: 'req', barMaxWidth: range === '5m' ? 5 : 12, itemStyle: { color: th.palette[0] }, data: points.map((p) => p.ok) },
        { name: '4xx', type: 'bar', stack: 'req', barMaxWidth: range === '5m' ? 5 : 12, itemStyle: { color: th.warning }, data: points.map((p) => p.err4) },
        { name: '5xx', type: 'bar', stack: 'req', barMaxWidth: range === '5m' ? 5 : 12, itemStyle: { color: th.danger }, data: points.map((p) => p.err5) },
        { name: t('错误率'), type: 'line', yAxisIndex: 1, smooth: true, symbol: 'none',
          lineStyle: { width: 1.6, color: th.palette[1] }, itemStyle: { color: th.palette[1] },
          data: points.map((p) => p.errorRate * 100) },
      ],
    }
  }, [points, range])
  return <EChart option={option} height={248} />
}

/** ② 状态码分布：2xx/3xx/4xx/5xx/other 环形饼 */
const STATUS_ORDER: StatusClass[] = ['2xx', '3xx', '4xx', '5xx', 'other']

function statusColor(name: StatusClass, th: ChartTheme) {
  if (name === '2xx') return th.success
  if (name === '3xx') return th.palette[1]
  if (name === '4xx') return th.warning
  if (name === '5xx') return th.danger
  return th.muted
}

export function StatusDonut({ slices, total }: { slices: StatusSlice[]; total: number }) {
  const option = useCallback((th: ChartTheme) => ({
    ...baseOption(th),
    tooltip: { ...(baseOption(th).tooltip as object), trigger: 'item', valueFormatter: (v: number) => fmtInt(v) },
    title: {
      text: fmtInt(total), subtext: t('请求'), left: 'center', top: '35%', textAlign: 'center',
      textStyle: { color: th.fg, fontSize: 22, fontWeight: 650 },
      subtextStyle: { color: th.muted, fontSize: 11 },
    },
    legend: { bottom: 0, left: 'center', icon: 'circle', itemWidth: 8, itemHeight: 8, itemGap: 8, textStyle: { color: th.muted, fontSize: 10 } },
    series: [{
      type: 'pie', radius: ['54%', '74%'], center: ['50%', '44%'], avoidLabelOverlap: true,
      itemStyle: { borderColor: th.card, borderWidth: 2, borderRadius: 4 }, label: { show: false },
      data: STATUS_ORDER.filter((name) => slices.some((s) => s.name === name)).map((name) => ({
        name, value: slices.find((s) => s.name === name)?.count ?? 0, itemStyle: { color: statusColor(name, th) },
      })),
    }],
  }), [slices, total])
  return <EChart option={option} height={248} />
}

/** ③ 延迟分位：P50/P95/P99 + 首 token P95 虚线 */
export function LatencyChart({ points, range }: { points: LivePoint[]; range: TrafficRange }) {
  const hasTtft = points.some((p) => p.ttftP95 !== null)
  const option = useCallback((th: ChartTheme) => {
    const labels = labelsOf(points, range)
    return {
      ...baseOption(th),
      ...axes(th, labels, (v) => fmtMs(v)),
      xAxis: timeAxis(th, labels, points.length),
      tooltip: { ...(baseOption(th).tooltip as object), valueFormatter: (v: number) => fmtMs(v) },
      series: [
        { name: 'P50', type: 'line', smooth: true, symbol: 'none', lineStyle: { width: 1.4, color: th.palette[2] }, itemStyle: { color: th.palette[2] }, data: points.map((p) => p.p50) },
        { name: 'P95', type: 'line', smooth: true, symbol: 'none', lineStyle: { width: 1.9, color: th.palette[0] }, itemStyle: { color: th.palette[0] },
          areaStyle: { color: th.palette[0], opacity: 0.08 }, data: points.map((p) => p.p95) },
        { name: 'P99', type: 'line', smooth: true, symbol: 'none', lineStyle: { width: 1.3, color: th.palette[6] }, itemStyle: { color: th.palette[6] }, data: points.map((p) => p.p99) },
        ...(hasTtft ? [{ name: t('首 token P95'), type: 'line', smooth: true, symbol: 'none',
          lineStyle: { width: 1.3, type: 'dashed', color: th.palette[3] }, itemStyle: { color: th.palette[3] },
          data: points.map((p) => p.ttftP95) }] : []),
      ],
    }
  }, [points, range, hasTtft])
  return <EChart option={option} height={236} />
}

/** ④ Token 吞吐构成：未命中输入 / 缓存读取 / 输出 */
export function TokenCompositionChart({ points, totals, range }: { points: LivePoint[]; totals: ChartTotals | null; range: TrafficRange }) {
  const option = useCallback((th: ChartTheme) => {
    const labels = labelsOf(points, range)
    const outShare = totals && totals.tokens > 0 ? totals.output_tokens / totals.tokens : 0.4
    const input = (p: LivePoint) => {
      if (p.tokensIn !== null) return p.tokensIn
      const rest = Math.max(0, p.tokens - p.cacheRead)
      return Math.max(0, rest * (1 - outShare))
    }
    const output = (p: LivePoint) => p.tokensOut ?? Math.max(0, (p.tokens - p.cacheRead) * outShare)
    return {
      ...baseOption(th),
      ...axes(th, labels, (v) => fmtTokens(v)),
      xAxis: timeAxis(th, labels, points.length),
      tooltip: { ...(baseOption(th).tooltip as object), valueFormatter: (v: number) => fmtTokens(v) },
      series: [
        { name: t('未命中输入'), type: 'line', stack: 'tok', smooth: true, symbol: 'none', lineStyle: { width: 0 },
          areaStyle: { opacity: 0.2 }, itemStyle: { color: th.palette[0] }, data: points.map(input) },
        { name: t('缓存读取'), type: 'line', stack: 'tok', smooth: true, symbol: 'none', lineStyle: { width: 0 },
          areaStyle: { opacity: 0.32 }, itemStyle: { color: th.palette[1] }, data: points.map((p) => p.cacheRead) },
        { name: t('输出'), type: 'line', stack: 'tok', smooth: true, symbol: 'none', lineStyle: { width: 0 },
          areaStyle: { opacity: 0.2 }, itemStyle: { color: th.palette[2] }, data: points.map(output) },
      ],
    }
  }, [points, totals, range])
  return <EChart option={option} height={236} />
}

/** ⑤ 成本：柱 + 7 点移动平均 */
export function CostChart({ points, range }: { points: LivePoint[]; range: TrafficRange }) {
  const option = useCallback((th: ChartTheme) => {
    const labels = labelsOf(points, range)
    const ma = points.map((_, i) => {
      const win = points.slice(Math.max(0, i - 6), i + 1)
      return win.reduce((s, p) => s + p.cost, 0) / win.length
    })
    return {
      ...baseOption(th),
      ...axes(th, labels, (v) => fmtCost(v)),
      xAxis: timeAxis(th, labels, points.length),
      legend: { show: false },
      tooltip: { ...(baseOption(th).tooltip as object), valueFormatter: (v: number) => fmtCost(v) },
      series: [
        { name: t('费用'), type: 'bar', barMaxWidth: range === '5m' ? 4 : 12,
          itemStyle: { color: th.palette[4], opacity: 0.55, borderRadius: [2, 2, 0, 0] }, data: points.map((p) => p.cost) },
        { name: t('移动平均'), type: 'line', smooth: true, symbol: 'none',
          lineStyle: { width: 1.6, color: th.palette[4] }, itemStyle: { color: th.palette[4] }, data: ma },
      ],
    }
  }, [points, range])
  return <EChart option={option} height={212} />
}

/** ⑥ 缓存命中率：折线 + 40% 目标线 */
export function CacheHitChart({ points, range }: { points: LivePoint[]; range: TrafficRange }) {
  const option = useCallback((th: ChartTheme) => {
    const labels = labelsOf(points, range)
    const rate = (p: LivePoint) => {
      const input = p.tokensIn ?? Math.max(0, p.tokens - p.cacheRead)
      return input + p.cacheRead > 0 ? (p.cacheRead / (input + p.cacheRead)) * 100 : 0
    }
    return {
      ...baseOption(th),
      ...axes(th, labels, (v) => `${v.toFixed(0)}%`),
      xAxis: timeAxis(th, labels, points.length),
      yAxis: { ...axes(th, []).yAxis, min: 0, max: 100 },
      legend: { show: false },
      tooltip: { ...(baseOption(th).tooltip as object), valueFormatter: (v: number) => `${v.toFixed(1)}%` },
      series: [{
        name: t('缓存命中率'), type: 'line', smooth: true, symbol: 'none',
        lineStyle: { width: 1.8, color: th.palette[2] }, itemStyle: { color: th.palette[2] },
        areaStyle: { color: th.palette[2], opacity: 0.12 }, data: points.map(rate),
        markLine: { silent: true, symbol: 'none', label: { formatter: t('目标 40%'), color: th.muted, fontSize: 10, position: 'insideEndTop' },
          lineStyle: { color: th.warning, type: 'dashed', width: 1 }, data: [{ yAxis: 40 }] },
      }],
    }
  }, [points, range])
  return <EChart option={option} height={212} />
}

/** ⑦ 并发与背压：在途/活跃流 + 上限 + 排队 */
export function ConcurrencyChart({ points, max, range }: { points: LivePoint[]; max: number | null; range: TrafficRange }) {
  const option = useCallback((th: ChartTheme) => {
    const labels = labelsOf(points, range)
    const explicitMax = max ?? points.find((p) => p.maxConcurrency !== null)?.maxConcurrency ?? null
    const yMax = explicitMax ? Math.ceil(explicitMax * 1.1) : undefined
    return {
      ...baseOption(th),
      ...axes(th, labels),
      xAxis: timeAxis(th, labels, points.length),
      yAxis: { ...axes(th, []).yAxis, minInterval: 1, max: yMax },
      legend: { show: false },
      tooltip: { ...(baseOption(th).tooltip as object), valueFormatter: (v: number) => fmtInt(v) },
      series: [
        { name: t('在途'), type: 'line', smooth: true, symbol: 'none', lineStyle: { width: 1.7, color: th.palette[0] },
          itemStyle: { color: th.palette[0] }, areaStyle: { color: th.palette[0], opacity: 0.14 },
          data: points.map((p) => p.concurrency),
          markLine: explicitMax ? { silent: true, symbol: 'none', label: { formatter: t('并发上限 {n}', { n: explicitMax }), color: th.muted, fontSize: 10, position: 'insideEndTop' },
            lineStyle: { color: th.danger, type: 'dashed', width: 1 }, data: [{ yAxis: explicitMax }] } : undefined },
        { name: t('活跃流'), type: 'line', smooth: true, symbol: 'none', lineStyle: { width: 1.3, type: 'dashed', color: th.palette[2] },
          itemStyle: { color: th.palette[2] }, data: points.map((p) => p.streams) },
        { name: t('排队'), type: 'bar', barMaxWidth: 4, itemStyle: { color: th.warning, opacity: 0.65 }, data: points.map((p) => p.queued) },
      ],
    }
  }, [points, range, max])
  return <EChart option={option} height={212} />
}

/** ⑧ Top 模型：横向条形，按请求数 */
export function TopModelsChart({ rows }: { rows: TopModel[] }) {
  const data = rows.slice(0, 5).reverse()
  const option = useCallback((th: ChartTheme) => {
    const names = data.map((r) => r.upstream_model ?? r.model)
    return {
      ...baseOption(th),
      legend: { show: false },
      grid: { left: 4, right: 44, top: 8, bottom: 4, containLabel: true },
      tooltip: { ...(baseOption(th).tooltip as object), trigger: 'item', valueFormatter: (v: number) => fmtInt(v) },
      xAxis: { type: 'value', splitNumber: 3, splitLine: { lineStyle: { color: th.border, type: 'dashed' } },
        axisLabel: { color: th.muted, formatter: (v: number) => fmtTokens(v) } },
      yAxis: { type: 'category', data: names, axisLine: { show: false }, axisTick: { show: false },
        axisLabel: { color: th.muted, fontSize: 10, fontFamily: 'ui-monospace, Menlo, monospace', width: 124, overflow: 'truncate' } },
      series: [{
        name: t('请求'), type: 'bar', barWidth: 11, itemStyle: { color: th.palette[0], borderRadius: [0, 3, 3, 0] },
        label: { show: true, position: 'right', color: th.muted, fontSize: 10, formatter: (p: { value?: unknown }) => fmtInt(Number(p.value ?? 0)) },
        data: data.map((r) => r.requests),
      }],
    }
  }, [data])
  return <EChart option={option} height={232} />
}

/** ⑨ Top 路由：成功/失败堆叠条，右侧标签为总请求数 */
export function TopRoutesChart({ rows }: { rows: TopRoute[] }) {
  const data = rows.slice(0, 5).reverse()
  const option = useCallback((th: ChartTheme) => {
    const names = data.map((r) => r.route)
    return {
      ...baseOption(th),
      legend: { show: false },
      grid: { left: 4, right: 44, top: 8, bottom: 4, containLabel: true },
      tooltip: { ...(baseOption(th).tooltip as object), trigger: 'item', valueFormatter: (v: number) => fmtInt(v) },
      xAxis: { type: 'value', splitNumber: 3, splitLine: { lineStyle: { color: th.border, type: 'dashed' } },
        axisLabel: { color: th.muted, formatter: (v: number) => fmtInt(v) } },
      yAxis: { type: 'category', data: names, axisLine: { show: false }, axisTick: { show: false },
        axisLabel: { color: th.muted, fontSize: 10, fontFamily: 'ui-monospace, Menlo, monospace', width: 124, overflow: 'truncate' } },
      series: [
        { name: t('成功'), type: 'bar', stack: 'route', barWidth: 11, itemStyle: { color: th.palette[1] },
          data: data.map((r) => Math.max(0, r.requests - r.errors)) },
        { name: t('失败'), type: 'bar', stack: 'route', barWidth: 11, itemStyle: { color: th.danger, borderRadius: [0, 3, 3, 0] },
          data: data.map((r) => r.errors),
          label: { show: true, position: 'right', color: th.muted, fontSize: 10,
            formatter: (p: { dataIndex: number }) => fmtInt(data[p.dataIndex]?.requests ?? 0) } },
      ],
    }
  }, [data])
  return <EChart option={option} height={232} />
}
