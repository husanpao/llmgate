import { useState } from 'react'
import { Activity, Waypoints } from 'lucide-react'
import { useAuth } from '@/context/auth-context'
import { cn } from '@/lib/utils'
import { t } from '@/i18n'
import { SessionTab } from './session-tab'
import { RouteTopology } from './route-topology'

type Tab = 'sessions' | 'topology'

/** 实时页：会话（默认）与路由拓扑两个 Tab；普通用户只看自己的会话，不渲染拓扑。 */
export function Live() {
  const { user } = useAuth()
  const isAdmin = user?.role === 'admin'
  const [tab, setTab] = useState<Tab>('sessions')
  const tabs = isAdmin ? (
    <div className='flex rounded-lg border bg-card p-0.5'>
      {([['sessions', t('会话'), Activity], ['topology', t('路由拓扑'), Waypoints]] as const).map(([key, label, Icon]) => (
        <button key={key} onClick={() => setTab(key)}
          className={cn('flex items-center gap-1 rounded-md px-2 py-1 text-[11px] font-medium transition-colors',
            tab === key ? 'bg-secondary text-foreground' : 'text-muted-foreground hover:text-foreground')}>
          <Icon className='size-3.5' /> {label}
        </button>
      ))}
    </div>
  ) : null

  if (tab === 'topology' && isAdmin) return <RouteTopology tabs={tabs} />
  return <SessionTab isAdmin={isAdmin} tabs={tabs} />
}
