import { afterEach, beforeEach, describe, expect, it, vi } from 'vitest'
import { act, renderHook } from '@testing-library/react'
import type { ReactNode } from 'react'
import { ClusterProvider, type Cluster } from '../lib/cluster-context'
import { SubagentRequestError, SUBAGENT_STALE_MS, type SubagentStreamOpen } from '../lib/subagents'
import type { PendingQuestionStreamLine } from '../lib/types'

let visible = true
vi.mock('./usePageVisible', () => ({ usePageVisible: () => visible }))

type Line = PendingQuestionStreamLine
interface Conn {
  args: unknown[]
  signal: AbortSignal
  push: (line: Line) => void
  close: () => void
}

// A fake endpoint; each open() is a connection the test drives.
function endpoint() {
  const conns: Conn[] = []
  const answers: (unknown | 'unsupported')[] = []
  const open = vi.fn(async (...args: unknown[]): Promise<SubagentStreamOpen<Line>> => {
    const signal = args[args.length - 1] as AbortSignal
    const answer = answers.shift()
    if (answer === 'unsupported') return { kind: 'unsupported' }
    if (answer) throw answer
    let onLine: (l: Line) => void = () => {}
    let resolve!: () => void
    let reject!: (e: unknown) => void
    const done = new Promise<void>((res, rej) => {
      resolve = res
      reject = rej
    })
    signal.addEventListener('abort', () => reject(new DOMException('aborted', 'AbortError')))
    conns.push({ args, signal, push: (l) => onLine(l), close: () => resolve() })
    return { kind: 'stream', read: (cb) => ((onLine = cb), done) }
  })
  return { conns, answers, open }
}

let ep = endpoint()
const answerRoute = vi.fn()
vi.mock('../lib/api', () => ({
  createApiClient: () => ({
    openPendingQuestionStream: (...a: unknown[]) => ep.open(...a),
    answerPendingQuestion: (...a: unknown[]) => answerRoute(...a),
  }),
}))

import { useAnswerPendingQuestion, usePendingQuestion } from './usePendingQuestion'

const cluster: Cluster = { id: 'c', name: 'c', baseURL: 'http://x/', apiKey: '', version: '1', capabilities: [] }
const wrapper = ({ children }: { children: ReactNode }) => <ClusterProvider value={cluster}>{children}</ClusterProvider>

const asking = (text = 'Which database?'): Line => ({
  type: 'snapshot', supported: true, pending: true, id: 'toolu_1', kind: 'question', askedAt: '2026-12-28T10:00:00Z', observedAt: 't',
  questions: [{ text, options: [{ label: 'Postgres' }], multiSelect: false }],
})
const idle: Line = { type: 'snapshot', supported: true, pending: false, observedAt: 't' }
const end = (reason: string) => ({ type: 'end', reason }) as Line

const flush = () => act(async () => { await vi.advanceTimersByTimeAsync(0) })
const advance = (ms: number) => act(async () => { await vi.advanceTimersByTimeAsync(ms) })

beforeEach(() => {
  vi.useFakeTimers()
  visible = true
  ep = endpoint()
})
afterEach(() => vi.useRealTimers())

describe('usePendingQuestion', () => {
  it('starts with nothing, shows the question, and clears it when the harness stops asking', async () => {
    const { result } = renderHook(() => usePendingQuestion('alice', true), { wrapper })
    expect(result.current).toEqual({ status: 'none' })
    await flush()
    expect(ep.open).toHaveBeenCalledTimes(1)
    expect(ep.conns[0].args[0]).toBe('alice')
    act(() => ep.conns[0].push(asking()))
    expect(result.current).toMatchObject({ status: 'pending', question: { id: 'toolu_1', questions: [{ text: 'Which database?' }] } })
    act(() => ep.conns[0].push(idle))
    expect(result.current).toEqual({ status: 'none' })
  })

  it('treats a malformed or unknown-kind snapshot as nothing pending', async () => {
    const { result } = renderHook(() => usePendingQuestion('alice', true), { wrapper })
    await flush()
    act(() => ep.conns[0].push(asking()))
    act(() => ep.conns[0].push({ ...asking(), kind: 'approval' } as unknown as Line))
    expect(result.current).toEqual({ status: 'none' })
    act(() => ep.conns[0].push(asking()))
    act(() => ep.conns[0].push({ ...asking(), questions: 'x' } as unknown as Line))
    expect(result.current).toEqual({ status: 'none' })
  })

  it('keeps the question through heartbeats, on one stream', async () => {
    const { result } = renderHook(() => usePendingQuestion('alice', true), { wrapper })
    await flush()
    act(() => ep.conns[0].push(asking()))
    act(() => ep.conns[0].push({ type: 'heartbeat', observedAt: 't' }))
    await advance(10_000)
    act(() => ep.conns[0].push({ type: 'heartbeat', observedAt: 't' }))
    expect(ep.open).toHaveBeenCalledTimes(1)
    expect(result.current.status).toBe('pending')
  })

  it('stops showing the question at an error line, and shows it again on the next snapshot of the same stream', async () => {
    const { result } = renderHook(() => usePendingQuestion('alice', true), { wrapper })
    await flush()
    act(() => ep.conns[0].push(asking()))
    act(() => ep.conns[0].push({ type: 'error', error: { code: 'pending_question_read_failed', message: 'x' } }))
    expect(result.current).toEqual({ status: 'unavailable' })
    act(() => ep.conns[0].push({ type: 'heartbeat', observedAt: 't' }))
    expect(result.current).toEqual({ status: 'unavailable' })
    await advance(10_000)
    expect(ep.open).toHaveBeenCalledTimes(1)
    act(() => ep.conns[0].push(asking()))
    expect(result.current).toMatchObject({ status: 'pending', question: { id: 'toolu_1' } })
  })

  it('stops showing the question when the connection drops, until the next stream answers', async () => {
    const { result } = renderHook(() => usePendingQuestion('alice', true), { wrapper })
    await flush()
    act(() => ep.conns[0].push(asking()))
    await act(async () => { ep.conns[0].close() })
    expect(result.current).toEqual({ status: 'unavailable' })
    await advance(2_000)
    expect(ep.open).toHaveBeenCalledTimes(2)
    expect(result.current).toEqual({ status: 'unavailable' })
    act(() => ep.conns[1].push(asking()))
    expect(result.current.status).toBe('pending')
    act(() => ep.conns[1].push(idle))
    expect(result.current).toEqual({ status: 'none' })
  })

  it('stops showing the question when the stream goes quiet', async () => {
    const { result } = renderHook(() => usePendingQuestion('alice', true), { wrapper })
    await flush()
    act(() => ep.conns[0].push(asking()))
    await advance(SUBAGENT_STALE_MS)
    expect(ep.conns[0].signal.aborted).toBe(true)
    expect(result.current).toEqual({ status: 'unavailable' })
  })

  it('stops showing the question when a request fails on the network', async () => {
    const { result } = renderHook(() => usePendingQuestion('alice', true), { wrapper })
    await flush()
    act(() => ep.conns[0].push(asking()))
    ep.answers.push(new TypeError('Failed to fetch'))
    await act(async () => { ep.conns[0].push(end('max_duration')) })
    await flush()
    expect(ep.open).toHaveBeenCalledTimes(2)
    expect(result.current).toEqual({ status: 'unavailable' })
    await advance(2_000)
    expect(ep.open).toHaveBeenCalledTimes(3)
    act(() => ep.conns[1].push(asking()))
    expect(result.current.status).toBe('pending')
  })

  it('reconnects at once after max_duration, showing nothing until the new stream answers', async () => {
    const { result } = renderHook(() => usePendingQuestion('alice', true), { wrapper })
    await flush()
    act(() => ep.conns[0].push(asking()))
    await act(async () => { ep.conns[0].push(end('max_duration')) })
    await flush()
    expect(ep.open).toHaveBeenCalledTimes(2)
    expect(result.current).toEqual({ status: 'none' })
    act(() => ep.conns[1].push(asking()))
    expect(result.current.status).toBe('pending')
  })

  it.each(['pod_replaced', 'agent_not_running', 'pending_question_reader_absent'])('clears the question and retries in 15 s after end %s', async (reason) => {
    const { result } = renderHook(() => usePendingQuestion('alice', true), { wrapper })
    await flush()
    act(() => ep.conns[0].push(asking()))
    await act(async () => { ep.conns[0].push(end(reason)) })
    await flush()
    expect(result.current).toEqual({ status: 'unavailable' })
    await advance(14_999)
    expect(ep.open).toHaveBeenCalledTimes(1)
    await advance(1)
    expect(ep.open).toHaveBeenCalledTimes(2)
  })

  it.each([
    ['runtime_unsupported', 'unsupported'],
    ['agent_not_found', 'unavailable'],
    ['something_new', 'unavailable'],
  ])('stops after end %s', async (reason, status) => {
    const { result } = renderHook(() => usePendingQuestion('alice', true), { wrapper })
    await flush()
    await act(async () => { ep.conns[0].push(end(reason)) })
    await flush()
    expect(result.current).toEqual({ status })
    await advance(120_000)
    expect(ep.open).toHaveBeenCalledTimes(1)
  })

  it('reports an unsupported runtime and does not ask again', async () => {
    ep.answers.push('unsupported')
    const { result } = renderHook(() => usePendingQuestion('alice', true), { wrapper })
    await flush()
    expect(result.current).toEqual({ status: 'unsupported' })
    await advance(120_000)
    expect(ep.open).toHaveBeenCalledTimes(1)
  })

  it.each([
    ['denied (403)', new SubagentRequestError(403, 'forbidden', 'x')],
    ['unauthenticated (401)', new SubagentRequestError(401, 'unauthorized', 'x')],
    ['an older control plane without the route (404)', new SubagentRequestError(404, 'UNKNOWN', 'HTTP 404')],
    ['a missing agent (404)', new SubagentRequestError(404, 'not_found', 'x')],
    ['a bad request (400)', new SubagentRequestError(400, 'invalid_stream', 'x')],
  ])('shows nothing and never asks again when %s, even after the tab is hidden and shown', async (_name, err) => {
    ep.answers.push(err)
    const { result, rerender } = renderHook(() => usePendingQuestion('alice', true), { wrapper })
    await flush()
    expect(result.current).toEqual({ status: 'unavailable' })
    await advance(120_000)
    visible = false
    rerender()
    visible = true
    rerender()
    await advance(120_000)
    expect(ep.open).toHaveBeenCalledTimes(1)
  })

  it('retries the retryable error answers on their delays', async () => {
    ep.answers.push(new SubagentRequestError(429, 'pending_question_stream_limit', 'x', 7_000))
    ep.answers.push(new SubagentRequestError(409, 'agent_not_running', 'x'))
    ep.answers.push(new SubagentRequestError(503, 'pending_question_reader_unavailable', 'x', 3_000))
    ep.answers.push(new SubagentRequestError(409, 'pending_question_reader_absent', 'x'))
    const { result } = renderHook(() => usePendingQuestion('alice', true), { wrapper })
    await flush()
    expect(result.current).toEqual({ status: 'unavailable' })
    await advance(6_999)
    expect(ep.open).toHaveBeenCalledTimes(1)
    await advance(1)
    expect(ep.open).toHaveBeenCalledTimes(2)
    await advance(15_000)
    expect(ep.open).toHaveBeenCalledTimes(3)
    await advance(3_000)
    expect(ep.open).toHaveBeenCalledTimes(4)
    await advance(15_000)
    expect(ep.open).toHaveBeenCalledTimes(5)
    act(() => ep.conns[0].push(asking()))
    expect(result.current.status).toBe('pending')
  })

  it.each([502, 500, 408, 429])('stops showing the question and backs off after a failed request (%i)', async (status) => {
    const { result } = renderHook(() => usePendingQuestion('alice', true), { wrapper })
    await flush()
    act(() => ep.conns[0].push(asking()))
    ep.answers.push(new SubagentRequestError(status, 'pending_question_read_failed', 'x'))
    await act(async () => { ep.conns[0].push(end('max_duration')) })
    await flush()
    expect(ep.open).toHaveBeenCalledTimes(2)
    expect(result.current).toEqual({ status: 'unavailable' })
    await advance(2_000)
    expect(ep.open).toHaveBeenCalledTimes(3)
    expect(result.current).toEqual({ status: 'unavailable' })
    act(() => ep.conns[1].push(asking()))
    expect(result.current.status).toBe('pending')
  })

  it('opens nothing while disabled, and clears the question when disabled', async () => {
    const { result, rerender } = renderHook(({ enabled }) => usePendingQuestion('alice', enabled), { wrapper, initialProps: { enabled: false } })
    await advance(60_000)
    expect(ep.open).not.toHaveBeenCalled()
    rerender({ enabled: true })
    await flush()
    expect(ep.open).toHaveBeenCalledTimes(1)
    act(() => ep.conns[0].push(asking()))
    expect(result.current.status).toBe('pending')
    rerender({ enabled: false })
    expect(ep.conns[0].signal.aborted).toBe(true)
    expect(result.current).toEqual({ status: 'none' })
    await advance(60_000)
    expect(ep.open).toHaveBeenCalledTimes(1)
  })

  it('pauses while the tab is hidden, resumes when visible, and aborts on unmount', async () => {
    const { result, rerender, unmount } = renderHook(() => usePendingQuestion('alice', true), { wrapper })
    await flush()
    act(() => ep.conns[0].push(asking()))
    visible = false
    rerender()
    expect(ep.conns[0].signal.aborted).toBe(true)
    await advance(60_000)
    expect(ep.open).toHaveBeenCalledTimes(1)
    visible = true
    rerender()
    // What was read before the tab was hidden is not shown on return.
    expect(result.current).toEqual({ status: 'none' })
    await flush()
    expect(ep.open).toHaveBeenCalledTimes(2)
    act(() => ep.conns[1].push(asking()))
    expect(result.current.status).toBe('pending')
    unmount()
    expect(ep.conns[1].signal.aborted).toBe(true)
    await advance(60_000)
    expect(ep.open).toHaveBeenCalledTimes(2)
  })

  it('shows nothing when the re-open after the tab becomes visible fails, until a good snapshot', async () => {
    const { result, rerender } = renderHook(() => usePendingQuestion('alice', true), { wrapper })
    await flush()
    act(() => ep.conns[0].push(asking()))
    expect(result.current.status).toBe('pending')
    visible = false
    rerender()
    ep.answers.push(new SubagentRequestError(502, 'pending_question_read_failed', 'x'))
    visible = true
    rerender()
    await flush()
    expect(ep.open).toHaveBeenCalledTimes(2)
    expect(result.current).toEqual({ status: 'unavailable' })
    await advance(2_000)
    expect(ep.open).toHaveBeenCalledTimes(3)
    expect(result.current).toEqual({ status: 'unavailable' })
    act(() => ep.conns[1].push(asking('Still asking?')))
    expect(result.current).toMatchObject({ status: 'pending', question: { questions: [{ text: 'Still asking?' }] } })
  })

  it('starts from nothing for a different agent', async () => {
    const { result, rerender } = renderHook(({ name }) => usePendingQuestion(name, true), { wrapper, initialProps: { name: 'alice' } })
    await flush()
    act(() => ep.conns[0].push(asking()))
    rerender({ name: 'bob' })
    await flush()
    expect(result.current).toEqual({ status: 'none' })
    expect(ep.conns[0].signal.aborted).toBe(true)
    expect(ep.conns[1].args[0]).toBe('bob')
  })

  it("never returns one agent's question under another agent's name, in any render", async () => {
    const seen: { name: string; status: string }[] = []
    const { result, rerender } = renderHook(
      ({ name }) => {
        const state = usePendingQuestion(name, true)
        seen.push({ name, status: state.status })
        return state
      },
      { wrapper, initialProps: { name: 'alice' } },
    )
    await flush()
    act(() => ep.conns[0].push(asking("Alice's question?")))
    expect(result.current.status).toBe('pending')
    rerender({ name: 'bob' })
    await flush()
    expect(seen.filter((r) => r.name === 'bob').length).toBeGreaterThan(0)
    expect(seen.filter((r) => r.name === 'bob' && r.status === 'pending')).toEqual([])
    // A late line from alice's aborted stream changes nothing for bob.
    act(() => ep.conns[0].push(asking("Alice's question?")))
    expect(result.current).toEqual({ status: 'none' })
    act(() => ep.conns[1].push(asking("Bob's question?")))
    expect(result.current).toMatchObject({ status: 'pending', question: { questions: [{ text: "Bob's question?" }] } })
    // And back: bob's question is not alice's.
    rerender({ name: 'alice' })
    expect(result.current).toEqual({ status: 'none' })
  })
})

describe('useAnswerPendingQuestion', () => {
  const body = { id: 'toolu_1', answers: [{ index: 0, option: 1 }] }

  it('sends the answer for its agent once and reports the result', async () => {
    answerRoute.mockReset().mockResolvedValue({ result: 'closed' })
    const { result } = renderHook(() => useAnswerPendingQuestion('alice'), { wrapper })
    await expect(result.current(body)).resolves.toEqual({ kind: 'sent', message: 'Sent' })
    expect(answerRoute.mock.calls).toEqual([['alice', body]])
  })

  it.each([
    [{ result: 'still_open' }, 'failed'],
    [{ result: 'unconfirmed' }, 'unconfirmed'],
  ])('reports %o as %s', async (response, kind) => {
    answerRoute.mockReset().mockResolvedValue(response)
    const { result } = renderHook(() => useAnswerPendingQuestion('alice'), { wrapper })
    expect((await result.current(body)).kind).toBe(kind)
  })

  it.each([
    [{ status: 409, code: 'question_changed' }, 'changed'],
    [{ status: 409, code: 'not_on_screen' }, 'failed'],
    [{ status: 403, code: 'forbidden' }, 'denied'],
    [{ status: 501, code: 'runtime_image_too_old' }, 'too_old'],
    [new TypeError('Failed to fetch'), 'unconfirmed'],
  ])('never rejects, and does not retry: %o is %s', async (error, kind) => {
    answerRoute.mockReset().mockRejectedValue(error)
    const { result } = renderHook(() => useAnswerPendingQuestion('alice'), { wrapper })
    expect((await result.current(body)).kind).toBe(kind)
    expect(answerRoute).toHaveBeenCalledTimes(1)
  })
})
