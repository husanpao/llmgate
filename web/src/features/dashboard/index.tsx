import { useEffect, useMemo, useState } from 'react'
import { Link } from '@tanstack/react-router'
import { AlertTriangle, Pause, Play, RefreshCw } from 'lucide-react'
import { type Credential, type Overview } from '@/lib/api'
import { fmtCost, fmtInt, fmtMs, fmtTime } from '@/lib/format'
import { useGet } from '@/lib/query'
import { cn } from '@/lib/utils'
import { useAuth } from '@/context/auth-context'
import { t, tk } from '@/i18n'
import { Alert, AlertDescription } from '@/components/ui/alert'
import { Badge } from '@/components/ui/badge'
import { Button } from '@/components/ui/button'
import { Skeleton } from '@/components/ui/skeleton'
import { PageHeader, SectionTitle } from '@/components/page'
import { ErrorAlert } from '@/components/query-state'
import { useDashboardStream, type DashboardMode } from './use-dashboard-stream'
import { ChartCard, type ChartState } from './chart-card'
import { PulseStrip } from './pulse-strip'
import {
  CacheHitChart, ConcurrencyChart, CostChart, LatencyChart, RequestVolumeChart, StatusDonut,
  TokenCompositionChart, TopModelsChart, TopRoutesChart,
} from './live-charts'
import { ProviderHealthGrid, TopKeysTable } from './top-keys'
import { CacheChart, ConfigStats, DailyChart, HistorySummary, HourlyChart, Onboarding, Quotas } from './overview'
import { cacheHitRate, livePoints, statusSlices, statusSlicesFromTop } from './derive'
import { TRAFFIC_RANGES, rangeGranularity, trafficPoints, type TrafficRange } from './traffic-series'

const MODE_LABEL: Record<DashboardMode, string> = {
  connecting: tk('连接中'),
  ws: tk('WebSocket 实时'),
  sse: tk('SSE 实时'),
  poll: tk('60 秒轮询'),
  paused: tk('已暂停'),
}

export function Dashboard() {
  const { user } = useAuth()
  const isAdmin = user?.role === 'admin'
  const overview = useGet<Overview>('/overview', { refetchInterval: 60_000 })
  const creds = useGet<Credential[]>(isAdmin ? '/credentials' : null)
  const stream = useDashboardStream()
  const data = overview.data
  const cards = stream.cards
  const totals = stream.chartTotals
  const usage = data?.usage_24h
  const [range, setRange] = useState<TrafficRange>(() => readRange())
  const [now, setNow] = useState(() => Date.now())

  useEffect(() => {
    const timer = setInterval(() => setNow(Date.now()), 1000)
    return () => clearInterval(timer)
  }, [])

  useEffect(() => {
    if (typeof window === 'undefined') return
    const url = new URL(window.location.href)
    url.searchParams.set('range', range)
    window.history.replaceState(null, '', url)
  }, [range])

  const status = useMemo(
    () => stream.topStatuses.length > 0
      ? statusSlicesFromTop(stream.topStatuses)
      : statusSlices(stream.recent, cards?.status_codes),
    [stream.topStatuses, stream.recent, cards?.status_codes],
  )
  const streamPoints = useMemo(() => livePoints(stream.chartSeries, stream.samples), [stream.chartSeries, stream.samples])
  const points = useMemo(() => trafficPoints(range, streamPoints, data?.hourly ?? []), [range, streamPoints, data?.hourly])
  const hit24 = cacheHitRate(usage)
  const loading = !cards && !totals
  const waitingHistorical = (range === '24h' || range === '7d') && !data
  const empty = !loading && !waitingHistorical && (points.length === 0 || points.every((p) => p.requests === 0 && p.tokens === 0))
  const chartState: ChartState = loading || waitingHistorical ? 'loading' : empty ? 'empty' : 'ready'
  const lastPoint = points[points.length - 1]
  const cacheNow = lastPoint && lastPoint.cacheRead + (lastPoint.tokensIn ?? 0) > 0
    ? (lastPoint.cacheRead / (lastPoint.cacheRead + (lastPoint.tokensIn ?? 0))) * 100
    : null
  const windowCost = points.reduce((s, p) => s + p.cost, 0)
  const stale = stream.lastAt ? Math.max(0, now - stream.lastAt) : null
  const scope = isAdmin ? t('管理员视图') : t('我的流量')
  const banner = dashboardBanner(stream.mode, stale, stream.paused, data?.counts)

  return (
    <>
      <PageHeader
        title={t('仪表盘')}
        subtitle={
          <span className='flex flex-wrap items-center gap-x-2 gap-y-1'>
            <span className={cn('size-2 rounded-full', stream.mode === 'ws' || stream.mode === 'sse' ? 'bg-success' : stream.mode === 'poll' ? 'bg-warning' : 'bg-muted-foreground/50')} />
            <span>{t(MODE_LABEL[stream.mode])}</span>
            <span className='text-muted-foreground'>·</span>
            <span className='text-muted-foreground'>{t('1 秒聚合帧')}</span>
            <Badge variant='muted' className='ms-1'>{scope}</Badge>
            <span className='text-muted-foreground'>
              {stream.lastAt ? t('最后更新 {time}', { time: fmtTime(stream.lastAt) }) : t('等待连接')}
            </span>
          </span>
        }
        actions={<DashboardActions stream={stream} range={range} onRange={setRange} />}
      />

      {banner && (
        <Alert className={cn('mb-3', banner.tone === 'danger' ? 'border-destructive/40 text-destructive' : 'border-warning/40 text-warning')}>
          <AlertTriangle />
          <AlertDescription className={banner.tone === 'danger' ? 'text-destructive' : 'text-warning'}>
            <div className='flex flex-wrap items-center gap-2'>
              <span>{banner.text}</span>
              {banner.retry && <Button variant='ghost' size='sm' onClick={stream.reconnect}>{t('立即重试')}</Button>}
            </div>
          </AlertDescription>
        </Alert>
      )}
      {overview.error && <ErrorAlert message={overview.error.message} />}
      {stream.alerts[0] && (
        <Alert className='mb-3 border-warning/40 text-warning'>
          <AlertTriangle />
          <AlertDescription className='text-warning'>
            {stream.alerts[0].message} <span className='text-muted-foreground'>({stream.alerts[0].code})</span>
          </AlertDescription>
        </Alert>
      )}
      {data?.counts && <Onboarding counts={data.counts} />}

      <PulseStrip cards={cards} totals={totals} points={points} status={status} loading={loading} />

      <section className='mt-3.5 grid min-w-0 gap-3.5 lg:grid-cols-12'>
        <ChartCard className='lg:col-span-6 xl:col-span-8' title={t('请求量与错误率')}
          subtitle={`${t('成功 / 4xx / 5xx 堆叠柱 · 错误率折线（右轴）')} · ${t('粒度')} ${rangeGranularity(range)}`}
          state={chartState} height={248}
          actions={<Badge variant='muted'>{t('错误预算 0.2%')}</Badge>}>
          <RequestVolumeChart points={points} range={range} />
        </ChartCard>

        <ChartCard className='lg:col-span-6 xl:col-span-4' title={t('状态码分布')}
          subtitle={t('当前窗口 · 点击扇区查看请求日志')}
          state={chartState} height={248}
          actions={<Badge variant={status.total > 0 && (status.slices.find((s) => s.name === '5xx')?.count ?? 0) > 0 ? 'danger' : 'muted'}>
            {status.total > 0 ? `${(((status.slices.find((s) => s.name === '4xx')?.count ?? 0) + (status.slices.find((s) => s.name === '5xx')?.count ?? 0)) / status.total * 100).toFixed(2)}% ${t('失败')}` : '—'}
          </Badge>}>
          <StatusDonut slices={status.slices} total={status.total} />
        </ChartCard>

        <ChartCard className='lg:col-span-6' title={t('延迟分位')}
          subtitle={t('P50 / P95 / P99 · 首 token P95（虚线）')}
          state={chartState} height={236}
          actions={<Badge variant='muted'>{`P95 ${fmtMs(totals?.p95_ms ?? cards?.p95_ms)}`}</Badge>}>
          <LatencyChart points={points} range={range} />
        </ChartCard>

        <ChartCard className='lg:col-span-6' title={t('Token 吞吐构成')}
          subtitle={t('未命中输入 / 缓存读取 / 输出 · 堆叠面积')}
          state={chartState} height={236}
          actions={<Badge variant='muted'>{`${t('缓存')} ${Math.round(cacheNow ?? hit24 ?? 0)}%`}</Badge>}>
          <TokenCompositionChart points={points} totals={totals} range={range} />
        </ChartCard>

        <ChartCard className='lg:col-span-6 xl:col-span-4' title={t('成本')}
          subtitle={`${t('每 {g} 费用 · 7 点移动平均', { g: rangeGranularity(range) })}`}
          state={chartState} height={212}
          actions={<Badge variant='muted'>{`${t('窗口')} ${fmtCost(windowCost)}`}</Badge>}>
          <CostChart points={points} range={range} />
        </ChartCard>

        <ChartCard className='lg:col-span-6 xl:col-span-4' title={t('缓存命中率')}
          subtitle={t('缓存读取 / 全部输入 token')}
          state={chartState} height={212}
          actions={<Badge variant={(cacheNow ?? 0) >= 40 ? 'success' : 'warning'}>{t('目标 ≥ 40%')}</Badge>}>
          <CacheHitChart points={points} range={range} />
        </ChartCard>

        <ChartCard className='lg:col-span-6 xl:col-span-4' title={t('并发与背压')}
          subtitle={t('在途请求 · 并发上限 · 排队')}
          state={chartState} height={212}
          actions={<Badge variant='muted'>{`${fmtInt(totals?.inflight ?? cards?.inflight ?? 0)} ${t('在途')}`}</Badge>}>
          <ConcurrencyChart points={points} max={totals?.max_concurrency ?? null} range={range} />
        </ChartCard>

        <ChartCard className='lg:col-span-6 xl:col-span-4' title={t('Top 模型')}
          subtitle={t('按请求数 · 上游模型（非路由名）')}
          state={stream.topModels.length === 0 ? 'empty' : 'ready'} height={232}
          actions={<Link to='/usage' className='text-[11px] text-muted-foreground hover:text-foreground'>{t('用量明细')}</Link>}>
          <TopModelsChart rows={stream.topModels} />
        </ChartCard>

        <ChartCard className='lg:col-span-6 xl:col-span-4' title={t('Top 路由')}
          subtitle={t('请求数堆叠失败数 · 悬停看 P95')}
          state={stream.topRoutes.length === 0 ? 'empty' : 'ready'} height={232}
          actions={<Link to='/routes' className='text-[11px] text-muted-foreground hover:text-foreground'>{t('路由表')}</Link>}>
          <TopRoutesChart rows={stream.topRoutes} />
        </ChartCard>

        <ChartCard className='lg:col-span-12 xl:col-span-4' title={t('Top API Key')}
          subtitle={t('请求 / Token / 费用 / 失败率')}
          state={stream.topKeys.length === 0 ? 'empty' : 'ready'} height={232}
          actions={<Link to='/keys' className='text-[11px] text-muted-foreground hover:text-foreground'>{t('全部 Key')}</Link>}>
          <TopKeysTable rows={stream.topKeys} />
        </ChartCard>

        {isAdmin && (
          <ChartCard className='lg:col-span-12' title={t('上游健康')}
            subtitle={t('成功率 · P95 · 冷却状态（仅管理员）')}
            state={stream.health.length === 0 ? 'empty' : 'ready'} height={96}
            actions={<Link to='/health' className='text-[11px] text-muted-foreground hover:text-foreground'>{t('上游健康')}</Link>}>
            <ProviderHealthGrid rows={stream.health} />
          </ChartCard>
        )}
      </section>

      <div className='mt-3 text-[10.5px] text-muted-foreground'>
        {t('口径：实时帧来自 /api/dashboard/ws（1s）；24h / 7d 由 /api/usage 小时数据聚合；延迟分位来自服务端直方图。')}
      </div>

      <SectionTitle actions={<Link to='/usage' className='text-xs text-muted-foreground hover:text-foreground'>{t('查看用量')}</Link>}>
        {t('历史趋势')}
      </SectionTitle>
      {usage ? <HistorySummary usage={usage} /> : <Skeleton className='h-[106px] rounded-xl' />}
      <div className='mt-4 grid min-w-0 gap-4 lg:grid-cols-2'>
        <ChartCard title={t('每小时请求与延迟')}>
          {data ? <HourlyChart rows={data.hourly} /> : <Skeleton className='h-[220px]' />}
        </ChartCard>
        <ChartCard title={t('最近 14 天 Token')}>
          {data ? <DailyChart rows={data.hourly} /> : <Skeleton className='h-[220px]' />}
        </ChartCard>
      </div>
      <ChartCard className='mt-4' title={t('缓存命中率')} subtitle={t('最近 24 小时 · 按小时')}>
        {data ? <CacheChart rows={data.hourly} /> : <Skeleton className='h-[220px]' />}
      </ChartCard>

      {isAdmin && creds.data && <Quotas creds={creds.data} />}
      {data?.counts && (
        <>
          <SectionTitle>{t('配置')}</SectionTitle>
          <ConfigStats counts={data.counts} syncedAt={data.catalog_sync?.at} syncError={data.catalog_sync?.error} />
          {data.catalog_sync?.status === 'error' && (
            <Alert className='mt-3 border-warning/40 text-warning'>
              <AlertTriangle />
              <AlertDescription className='text-warning'>{t('最近一次模型目录同步失败：{error}', { error: data.catalog_sync.error ?? '' })}</AlertDescription>
            </Alert>
          )}
        </>
      )}
    </>
  )
}

function readRange(): TrafficRange {
  if (typeof window === 'undefined') return '5m'
  const value = new URLSearchParams(window.location.search).get('range')
  return TRAFFIC_RANGES.some((r) => r.value === value) ? value as TrafficRange : '5m'
}

function dashboardBanner(mode: DashboardMode, stale: number | null, paused: boolean, counts: Overview['counts']) {
  if (paused) return { tone: 'warning' as const, text: t('实时连接已暂停，图表停在最后一次快照。'), retry: true }
  if (mode === 'poll') return { tone: 'warning' as const, text: t('WebSocket 已断开，已降级为 60 秒轮询；实时数字最多滞后 60 秒。'), retry: true }
  if (stale != null && stale > 15_000) return { tone: 'danger' as const, text: t('实时连接失败，图表停在最后一次快照。'), retry: true }
  if (stale != null && stale > 3_000) return { tone: 'warning' as const, text: t('数据延迟 {s}s，正在等待下一帧。', { s: Math.round(stale / 1000) }), retry: false }
  if (mode === 'connecting' && !counts) return { tone: 'warning' as const, text: t('正在建立实时连接…'), retry: false }
  return null
}

function DashboardActions({ stream, range, onRange }: {
  stream: ReturnType<typeof useDashboardStream>
  range: TrafficRange
  onRange: (r: TrafficRange) => void
}) {
  return (
    <div className='flex flex-wrap items-center gap-2'>
      <div className='flex rounded-lg border bg-card p-0.5'>
        {TRAFFIC_RANGES.map((r) => (
          <button key={r.value} onClick={() => onRange(r.value)}
            className={cn('rounded-md px-2 py-1 text-[11px] font-medium transition-colors',
              range === r.value ? 'bg-secondary text-foreground' : 'text-muted-foreground hover:text-foreground')}>
            {t(r.label)}
          </button>
        ))}
      </div>
      <Button variant='ghost' size='sm' onClick={stream.paused ? stream.resume : stream.pause}>
        {stream.paused ? <Play /> : <Pause />} {stream.paused ? t('继续') : t('暂停')}
      </Button>
      <Button variant='ghost' size='sm' onClick={stream.reconnect}><RefreshCw /> {t('刷新')}</Button>
    </div>
  )
}
