import { redactSnippet } from '@/features/dashboard/derive'
import type { SessionRow } from '@/features/dashboard/types'

export const MAX_STREAM_TEXT = 64 * 1024

/** 展示文本：从清屏位置开始，按当前脱敏开关处理，并限制在 64KB。 */
export function streamText(session: SessionRow | null, from: number, masked: boolean, truncatedLabel = '(earlier text truncated)'): string {
  if (!session) return ''
  let text = session.text.length > from ? session.text.slice(from) : ''
  if (masked) text = redactSnippet(text, MAX_STREAM_TEXT + 16).text
  if (!text) return ''
  const prefix = `${truncatedLabel}\n`
  if (text.length > MAX_STREAM_TEXT) return prefix + text.slice(text.length - MAX_STREAM_TEXT)
  if (from > 0 || session.truncated) return prefix + text
  return text
}

/** 清屏后只显示新到达的文本，不把旧内容重新灌回 DOM。 */
export function clearCursor(session: SessionRow | null): number {
  return session?.text.length ?? 0
}
