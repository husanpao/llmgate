import { describe, expect, it } from 'vitest'
import { clearCursor, MAX_STREAM_TEXT, streamText } from './token-buffer'
import type { SessionRow } from '@/features/dashboard/types'

const session = (text: string, truncated = false): SessionRow => ({
  requestId: 'req_1', model: 'gpt-x', upstreamModel: '', route: 'r', key: 'k', user: '',
  status: 200, stream: true, ttftMs: 100, tokens: 10, inputTokens: 1, outputTokens: 9, elapsedMs: 100,
  costUsd: 0, startedAt: 1, updatedAt: 2, text, truncated, done: false,
  hasFirstToken: true, rate: 1, rateHistory: [], deltaCount: 1, error: '',
})

describe('token stream buffer', () => {
  it('caps rendered text at 64KB and marks truncation', () => {
    const out = streamText(session('x'.repeat(MAX_STREAM_TEXT + 1000)), 0, false, '[truncated]')
    expect(out.startsWith('[truncated]')).toBe(true)
    expect(out.length).toBeLessThanOrEqual(MAX_STREAM_TEXT + 20)
  })

  it('starts at the clear cursor and hides old text', () => {
    const s = session('hello world')
    expect(streamText(s, clearCursor(s), false, '[truncated]')).toBe('')
    expect(streamText({ ...s, text: 'hello world new' }, 11, false, '[truncated]')).toBe('[truncated]\n new')
  })

  it('applies browser-side redaction when masked', () => {
    const out = streamText(session('mail user@example.com key sk-1234567890'), 0, true, '[truncated]')
    expect(out).toContain('[email]')
    expect(out).toContain('[key]')
    expect(out).not.toContain('user@example.com')
  })
})
