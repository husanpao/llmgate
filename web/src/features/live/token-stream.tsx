import { useCallback, useEffect, useRef, useState } from 'react'
import { ArrowDown, Copy, Lock, ShieldCheck } from 'lucide-react'
import { Badge } from '@/components/ui/badge'
import { Button } from '@/components/ui/button'
import { fmtInt, fmtMs } from '@/lib/format'
import { cn } from '@/lib/utils'
import { t } from '@/i18n'
import type { SessionRow } from '@/features/dashboard/types'
import { clearCursor, streamText } from './token-buffer'

/** 单个会话的 token/文本流：50ms 合并、单文本节点、64KB 上限、跟随/暂停/清屏/复制。 */
export function TokenStream({ session, paused, masked, onMasked, clearSignal, canRead }: {
  session: SessionRow | null
  paused: boolean
  masked: boolean
  onMasked: (v: boolean) => void
  clearSignal: number
  canRead: boolean
}) {
  const preRef = useRef<HTMLPreElement>(null)
  const textRef = useRef<Text | null>(null)
  const sessionRef = useRef(session)
  const pausedRef = useRef(paused)
  const maskedRef = useRef(masked)
  const fromRef = useRef(0)
  const lastTextRef = useRef('')
  const lastCountRef = useRef(0)
  const followRef = useRef(true)
  const [follow, setFollow] = useState(true)
  const [buffered, setBuffered] = useState(0)
  const [copied, setCopied] = useState(false)

  useEffect(() => {
    sessionRef.current = session
    pausedRef.current = paused
    maskedRef.current = masked
  })

  // 每次切换请求：从当前文本末尾开始，避免把已清屏的历史重新灌回 DOM
  useEffect(() => {
    fromRef.current = 0
    lastTextRef.current = ''
    lastCountRef.current = sessionRef.current?.deltaCount ?? 0
    followRef.current = true
    if (preRef.current) {
      preRef.current.replaceChildren()
      const node = document.createTextNode('')
      preRef.current.appendChild(node)
      const caret = document.createElement('span')
      caret.className = 'ms-0.5 inline-block h-3 w-1 animate-pulse bg-primary align-middle'
      preRef.current.appendChild(caret)
      textRef.current = node
    }
  }, [session?.requestId])

  useEffect(() => {
    if (clearSignal > 0) {
      fromRef.current = clearCursor(sessionRef.current)
      lastTextRef.current = ''
    }
  }, [clearSignal])

  useEffect(() => {
    const timer = setInterval(() => {
      const s = sessionRef.current
      if (!s || !canRead) return
      const count = s.deltaCount
      if (pausedRef.current) {
        setBuffered((b) => b + Math.max(0, count - lastCountRef.current))
        lastCountRef.current = count
        return
      }
      lastCountRef.current = count
      setBuffered(0)
      const text = streamText(s, fromRef.current, maskedRef.current, t('（前文已截断）'))
      if (text === lastTextRef.current) return
      lastTextRef.current = text
      if (textRef.current) textRef.current.nodeValue = text
      if (followRef.current && preRef.current) {
        preRef.current.scrollTop = preRef.current.scrollHeight
      }
    }, 50)
    return () => clearInterval(timer)
  }, [canRead])

  const onScroll = useCallback(() => {
    const el = preRef.current
    if (!el) return
    const near = el.scrollHeight - el.scrollTop - el.clientHeight < 24
    if (near !== followRef.current) {
      followRef.current = near
      setFollow(near)
    }
  }, [])

  const copy = async () => {
    const text = streamText(sessionRef.current, fromRef.current, maskedRef.current, t('（前文已截断）'))
    try {
      await navigator.clipboard.writeText(text)
      setCopied(true)
      setTimeout(() => setCopied(false), 1500)
    } catch {
      // 无剪贴板权限时保持按钮状态
    }
  }

  const stateChip = session
    ? session.done
      ? <Badge variant={session.status >= 400 ? 'danger' : 'success'}>{session.status || t('已完成')}</Badge>
      : session.hasFirstToken
        ? <Badge variant='info'>{t('流式输出')}</Badge>
        : <Badge variant='warning'>{t('等待首 token')}</Badge>
    : <Badge variant='muted'>{t('未选择')}</Badge>

  return (
    <div className='flex h-full min-w-0 flex-col overflow-hidden rounded-xl border bg-card'>
      <div className='border-b px-3 py-2.5'>
        <div className='flex flex-wrap items-center justify-between gap-1.5'>
          <span className='min-w-0 truncate font-mono text-xs font-semibold'>{session?.requestId ?? t('未选择请求')}</span>
          {stateChip}
        </div>
        <div className='mt-1 flex flex-wrap items-center gap-x-2 gap-y-0.5 text-[10.5px] text-muted-foreground'>
          <span className='truncate font-mono'>{session?.model || '—'}</span>
          <span className='rounded bg-secondary px-1 py-0.5 font-mono'>{session?.route || '—'}</span>
          <span className='truncate'>{session?.key || '—'}</span>
        </div>
        <div className='mt-1 flex flex-wrap gap-x-3 gap-y-0.5 text-[10.5px]'>
          <span>TTFT <b className='num'>{session?.ttftMs ? fmtMs(session.ttftMs) : '—'}</b></span>
          <span>Token <b className='num'>{fmtInt(session?.tokens ?? 0)}</b></span>
          <span>{t('速率')} <b className='num'>{fmtInt(session?.rate ?? 0)}</b>/s</span>
          <span>{t('增量')} <b className='num'>{fmtInt(session?.deltaCount ?? 0)}</b></span>
        </div>
      </div>

      <div className='relative min-h-[300px] flex-1'>
        {!canRead ? (
          <div className='flex h-[300px] flex-col items-center justify-center gap-2 px-6 text-center'>
            <Lock className='size-5 text-muted-foreground' />
            <div className='text-sm font-medium'>{t('普通用户不返回上游正文')}</div>
            <p className='max-w-72 text-xs text-muted-foreground'>{t('只显示自己的请求元数据；正文需管理员开启 live_text_for_users 并逐请求脱敏后下发。')}</p>
          </div>
        ) : !session ? (
          <div className='flex h-[300px] flex-col items-center justify-center gap-1.5 text-center'>
            <div className='text-sm font-medium'>{t('点击左侧任意请求查看实时输出')}</div>
            <p className='text-xs text-muted-foreground'>{t('增量在浏览器侧按 50ms 合并渲染')}</p>
          </div>
        ) : (
          <pre ref={preRef} onScroll={onScroll}
            className='h-[300px] overflow-y-auto overflow-x-hidden px-3 py-2 font-mono text-[12px] leading-[1.65] whitespace-pre-wrap break-words' />
        )}
        {paused && (
          <div className='absolute inset-x-2 bottom-2 rounded-md bg-warning/90 px-2 py-1 text-center text-[11px] text-background'>
            {t('已暂停渲染 · 缓冲 {n} 个增量', { n: buffered })}
          </div>
        )}
        {!follow && session && canRead && (
          <Button variant='secondary' size='sm' className='absolute end-2 bottom-2 h-7'
            onClick={() => {
              followRef.current = true
              setFollow(true)
              if (preRef.current) preRef.current.scrollTop = preRef.current.scrollHeight
            }}>
            <ArrowDown /> {t('回到底部')}
          </Button>
        )}
      </div>

      <div className='flex items-center gap-1 border-t px-2 py-1.5'>
        <Button variant='ghost' size='sm' className='h-7 px-2' onClick={() => {
          followRef.current = !followRef.current
          setFollow(followRef.current)
        }}>{follow ? t('跟随滚动') : t('暂停跟随')}</Button>
        <Button variant='ghost' size='sm' className='h-7 px-2' onClick={() => onMasked(!masked)}>
          <ShieldCheck /> {t('脱敏：{state}', { state: masked ? t('开') : t('关') })}
        </Button>
        <Button variant='ghost' size='sm' className='h-7 px-2' onClick={copy}><Copy /> {copied ? t('已复制') : t('复制')}</Button>
        <span className={cn('ms-auto text-[10px] text-muted-foreground', paused && 'text-warning')}>
          {t('{n} 缓冲', { n: fmtInt(buffered) })}
        </span>
      </div>
    </div>
  )
}
