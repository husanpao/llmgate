import { useMemo, type ReactNode } from 'react'
import { Activity, AlertTriangle, Pause, Play, RefreshCw } from 'lucide-react'
import { type Credential, type Overview } from '@/lib/api'
import { fmtCost, fmtInt, fmtMs, fmtTime, fmtTokens } from '@/lib/format'
import { useGet } from '@/lib/query'
import { cn } from '@/lib/utils'
import { useAuth } from '@/context/auth-context'
import { t, tk } from '@/i18n'
import { Alert, AlertDescription } from '@/components/ui/alert'
import { Badge } from '@/components/ui/badge'
import { Button } from '@/components/ui/button'
import { Card } from '@/components/ui/card'
import { Skeleton } from '@/components/ui/skeleton'
import { PageHeader, SectionTitle } from '@/components/page'
import { ErrorAlert } from '@/components/query-state'
import { useDashboardStream, type DashboardMode } from './use-dashboard-stream'
import { KpiCard } from './kpi'
import {
  ChartPlaceholder, CostChart, ErrorRateChart, LatencyChart, StatusChart, StreamsChart,
  ThroughputChart, TopModelsChart, TopRoutesChart,
} from './live-charts'
import { RealtimePanel } from './realtime-panel'
import { CacheChart, ConfigStats, DailyChart, HistorySummary, HourlyChart, Onboarding, Quotas } from './overview'
import { cacheHitRate, statusSlices } from './derive'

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
  const usage = data?.usage_24h

  const status = useMemo(
    () => statusSlices(stream.recent, cards?.status_codes),
    [stream.recent, cards?.status_codes],
  )
  const hit24 = cacheHitRate(usage)
  const hitNow = cards?.cache_hit_rate ?? null
  const tokensSplit = cards?.tokens_in_per_s != null && cards?.tokens_out_per_s != null
  const hasRealtime = stream.samples.length >= 2

  return (
    <>
      <PageHeader
        title={t('仪表盘')}
        subtitle={isAdmin ? t('全部流量，最近 24 小时') : t('你的 API Key 的流量，最近 24 小时')}
        actions={<StreamControls stream={stream} />}
      />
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

      {/* 实时 KPI：与下方图表共用每秒样本 */}
      <div className='grid gap-3 sm:grid-cols-2 xl:grid-cols-4 2xl:grid-cols-7'>
        <KpiCard label={t('请求量')} value={cards ? cards.qps.toFixed(1) : '—'} sub={t('最近 1 秒')}
          series={stream.samples.map((s) => s.qps)} color='var(--chart-1)' loading={!cards} />
        <KpiCard label='Token/s' value={fmtTokens(cards?.tokens_per_s)} loading={!cards}
          sub={tokensSplit
            ? t('输入 {input} · 输出 {output}', { input: fmtTokens(cards?.tokens_in_per_s), output: fmtTokens(cards?.tokens_out_per_s) })
            : t('输入 + 输出')}
          series={stream.samples.map((s) => s.tokens)} color='var(--chart-2)' />
        <KpiCard label={t('延迟 P95')} value={fmtMs(cards?.p95_ms)} loading={!cards}
          sub={cards ? `P50 ${fmtMs(cards.p50_ms)} · P99 ${fmtMs(cards.p99_ms)}` : undefined}
          series={stream.samples.map((s) => s.p95)} color='var(--chart-4)' />
        <KpiCard label={t('错误率')} value={cards ? `${(cards.error_rate * 100).toFixed(2)}%` : '—'} loading={!cards}
          sub={t('状态码 ≥ 400')} series={stream.samples.map((s) => s.errorRate * 100)} color='var(--destructive)' />
        <KpiCard label={t('费用/分钟')} value={fmtCost(cards?.cost_usd_per_min)} loading={!cards}
          sub={t('最近 1 分钟')} series={stream.samples.map((s) => s.cost)} color='var(--chart-5)' />
        <KpiCard label={t('并发')} value={fmtInt(cards?.inflight ?? cards?.active_streams)} loading={!cards}
          sub={cards?.inflight != null ? t('全部 in-flight') : t('活跃流 · 正在流式输出')}
          series={stream.samples.map((s) => s.streams)} color='var(--chart-3)' />
        <KpiCard label={t('缓存命中')} value={hitNow !== null ? `${Math.round(hitNow * 100)}%` : hit24 !== null ? `${Math.round(hit24 * 100)}%` : '—'}
          sub={hitNow !== null ? t('最近 1 秒') : t('最近 24 小时')}
          series={stream.samples.map((s) => (s.cacheHit ?? 0) * 100)} color='var(--success)' loading={!cards && !usage} />
      </div>

      <div className='mt-4 grid min-w-0 gap-4 xl:grid-cols-2'>
        <ChartCard title={t('流量')} note={t('最近 3 分钟')} className='xl:col-span-2'>
          {hasRealtime ? <ThroughputChart samples={stream.samples} /> : <ChartPlaceholder message={t('等待实时数据')} />}
        </ChartCard>
        <ChartCard title={t('延迟分位')} note={t('5 分钟窗口分位')}>
          {hasRealtime ? <LatencyChart samples={stream.samples} /> : <ChartPlaceholder message={t('等待实时数据')} />}
        </ChartCard>
        <ChartCard title={t('错误率趋势')} note={t('状态码 ≥ 400')}>
          {hasRealtime ? <ErrorRateChart samples={stream.samples} /> : <ChartPlaceholder message={t('等待实时数据')} />}
        </ChartCard>
        <ChartCard title={t('成本趋势')} note={t('最近 1 分钟')}>
          {hasRealtime ? <CostChart samples={stream.samples} /> : <ChartPlaceholder message={t('等待实时数据')} />}
        </ChartCard>
        <ChartCard title={t('并发')} note={cards?.inflight != null ? t('全部 in-flight') : t('活跃流 · 仅流式')}>
          {hasRealtime ? <StreamsChart samples={stream.samples} /> : <ChartPlaceholder message={t('等待实时数据')} />}
        </ChartCard>
      </div>

      <RealtimePanel isAdmin={isAdmin} recent={stream.recent} />

      <div className='mt-4 grid min-w-0 gap-4 lg:grid-cols-2 xl:grid-cols-3'>
        <ChartCard title={t('状态码分布')} note={status.exact ? t('窗口聚合') : t('最近 {n} 条请求近似', { n: status.total })}>
          {status.slices.length === 0 ? <ChartPlaceholder message={t('窗口内没有请求')} /> : <StatusChart slices={status.slices} total={status.total} />}
        </ChartCard>
        <ChartCard title={t('Top 路由')} note={t('最近 5 分钟')}>
          {stream.topRoutes.length === 0 ? <ChartPlaceholder message={t('窗口内没有请求')} /> : <TopRoutesChart rows={stream.topRoutes} />}
        </ChartCard>
        <ChartCard title={t('Top 模型')} note={t('最近 5 分钟')}>
          {stream.topModels.length === 0 ? <ChartPlaceholder message={t('窗口内没有请求')} /> : <TopModelsChart rows={stream.topModels} />}
        </ChartCard>
      </div>

      <SectionTitle>{t('最近 24 小时')}</SectionTitle>
      {usage ? <HistorySummary usage={usage} /> : <Skeleton className='h-[106px] rounded-xl' />}
      <div className='mt-4 grid min-w-0 gap-4 lg:grid-cols-2'>
        <ChartCard title={t('每小时请求与延迟')}>
          {data ? <HourlyChart rows={data.hourly} /> : <Skeleton className='h-[220px]' />}
        </ChartCard>
        <ChartCard title={t('最近 14 天 Token')}>
          {data ? <DailyChart rows={data.hourly} /> : <Skeleton className='h-[220px]' />}
        </ChartCard>
      </div>
      <ChartCard className='mt-4' title={t('缓存命中率')} note={t('最近 24 小时 · 按小时')}>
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

/** 顶部连接状态与手动控制：仪表盘 WS → SSE → 60 秒轮询的降级过程可见。 */
function StreamControls({ stream }: { stream: ReturnType<typeof useDashboardStream> }) {
  const live = stream.mode === 'ws' || stream.mode === 'sse'
  return (
    <div className='flex flex-wrap items-center gap-2'>
      <Badge variant={live ? 'success' : stream.mode === 'poll' ? 'warning' : 'muted'}>
        <Activity /> {t(MODE_LABEL[stream.mode])}
      </Badge>
      <span className='text-xs text-muted-foreground'>
        {stream.lastAt ? t('最后更新 {time}', { time: fmtTime(stream.lastAt) }) : t('等待连接')}
      </span>
      <Button variant='ghost' size='sm' onClick={stream.paused ? stream.resume : stream.pause}>
        {stream.paused ? <Play /> : <Pause />} {stream.paused ? t('继续') : t('暂停')}
      </Button>
      <Button variant='ghost' size='sm' onClick={stream.reconnect}><RefreshCw /> {t('重连')}</Button>
    </div>
  )
}

function ChartCard({ title, note, children, className }: {
  title: ReactNode
  note?: ReactNode
  children: ReactNode
  className?: string
}) {
  return (
    <Card className={cn('min-w-0 gap-0 py-0', className)}>
      <div className='flex flex-wrap items-center justify-between gap-2 px-5 pt-4 pb-2'>
        <div className='text-sm font-semibold'>{title}</div>
        {note && <span className='text-xs text-muted-foreground'>{note}</span>}
      </div>
      <div className='min-w-0 px-3 pb-3'>{children}</div>
    </Card>
  )
}
