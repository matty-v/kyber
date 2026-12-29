import { afterEach, beforeEach, describe, expect, it, vi } from 'vitest'
import { act, renderHook } from '@testing-library/react'
import type { ReactNode } from 'react'
import { ClusterProvider, type Cluster } from '../lib/cluster-context'
import { SubagentRequestError, type SubagentStreamOpen } from '../lib/subagents'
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
vi.mock('../lib/api', () => ({
  createApiClient: () => ({ openPendingQuestionStream: (...a: unknown[]) => ep.open(...a) }),
}))

import { usePendingQuestion } from './usePendingQuestion'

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

  it('keeps the question through heartbeats, error lines and a dropped connection, on one stream until it drops', async () => {
    const { result } = renderHook(() => usePendingQuestion('alice', true), { wrapper })
    await flush()
    act(() => ep.conns[0].push(asking()))
    act(() => ep.conns[0].push({ type: 'heartbeat', observedAt: 't' }))
    act(() => ep.conns[0].push({ type: 'error', error: { code: 'pending_question_read_failed', message: 'x' } }))
    await advance(30_000)
    expect(ep.open).toHaveBeenCalledTimes(1)
    expect(result.current.status).toBe('pending')
    await act(async () => { ep.conns[0].close() })
    expect(result.current.status).toBe('pending')
    await advance(2_000)
    expect(ep.open).toHaveBeenCalledTimes(2)
    act(() => ep.conns[1].push(idle))
    expect(result.current).toEqual({ status: 'none' })
  })

  it('reconnects at once after max_duration without clearing the question', async () => {
    const { result } = renderHook(() => usePendingQuestion('alice', true), { wrapper })
    await flush()
    act(() => ep.conns[0].push(asking()))
    await act(async () => { ep.conns[0].push(end('max_duration')) })
    await flush()
    expect(ep.open).toHaveBeenCalledTimes(2)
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

  it('keeps what is shown and backs off after a failed read (502)', async () => {
    const { result } = renderHook(() => usePendingQuestion('alice', true), { wrapper })
    await flush()
    act(() => ep.conns[0].push(asking()))
    ep.answers.push(new SubagentRequestError(502, 'pending_question_read_failed', 'x'))
    await act(async () => { ep.conns[0].push(end('max_duration')) })
    await flush()
    expect(ep.open).toHaveBeenCalledTimes(2)
    expect(result.current.status).toBe('pending')
    await advance(2_000)
    expect(ep.open).toHaveBeenCalledTimes(3)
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
    expect(result.current.status).toBe('pending')
    await advance(60_000)
    expect(ep.open).toHaveBeenCalledTimes(1)
    visible = true
    rerender()
    await flush()
    expect(ep.open).toHaveBeenCalledTimes(2)
    unmount()
    expect(ep.conns[1].signal.aborted).toBe(true)
    await advance(60_000)
    expect(ep.open).toHaveBeenCalledTimes(2)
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
})
