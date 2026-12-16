import type { ReactNode } from 'react'
import { AlertTriangle } from 'lucide-react'
import { Card } from '@/components/ui/card'
import { cn } from '@/lib/utils'
import { t } from '@/i18n'

export type ChartState = 'ready' | 'loading' | 'empty' | 'error' | 'partial'

/** 仪表盘图表卡：标题、副标题、右上工具、统一空/加载/错误占位。 */
export function ChartCard({ title, subtitle, actions, state = 'ready', height = 220, emptyText, errorText, onRetry, children, className }: {
  title: ReactNode
  subtitle?: ReactNode
  actions?: ReactNode
  state?: ChartState
  height?: number
  emptyText?: string
  errorText?: string
  onRetry?: () => void
  children: ReactNode
  className?: string
}) {
  return (
    <Card className={cn('min-w-0 gap-0 overflow-hidden py-0', className)}>
      <div className='flex min-h-[52px] flex-wrap items-start justify-between gap-2 px-4 pt-3 pb-1.5'>
        <div className='min-w-0'>
          <div className='truncate text-[13px] font-semibold'>{title}</div>
          {subtitle && <div className='mt-0.5 truncate text-[10.5px] text-muted-foreground'>{subtitle}</div>}
        </div>
        {actions && <div className='flex shrink-0 flex-wrap items-center gap-1.5'>{actions}</div>}
      </div>
      <div className='min-w-0 px-2 pb-2'>
        {state === 'loading' ? (
          <div className='m-1 animate-pulse rounded-lg bg-secondary/70' style={{ height }} />
        ) : state === 'empty' ? (
          <div className='flex flex-col items-center justify-center gap-1.5 rounded-lg border border-dashed text-center' style={{ height }}>
            <span className='text-2xl text-muted-foreground/50'>∅</span>
            <span className='text-xs font-medium'>{emptyText ?? t('这个窗口没有流量')}</span>
            <span className='text-[10.5px] text-muted-foreground'>{t('调整时间范围，或检查 API Key 是否在发送请求')}</span>
          </div>
        ) : state === 'error' ? (
          <div className='flex flex-col items-center justify-center gap-1.5 rounded-lg border border-destructive/30 bg-destructive/5 text-center' style={{ height }}>
            <AlertTriangle className='size-4 text-destructive' />
            <span className='text-xs font-medium text-destructive'>{errorText ?? t('图表数据加载失败')}</span>
            {onRetry && <button className='text-[11px] underline' onClick={onRetry}>{t('立即重试')}</button>}
          </div>
        ) : (
          <div className={cn('relative min-w-0', state === 'partial' && 'opacity-80')}>{children}</div>
        )}
      </div>
    </Card>
  )
}
