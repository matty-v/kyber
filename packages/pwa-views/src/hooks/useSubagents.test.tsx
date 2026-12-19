import { afterEach, beforeEach, describe, expect, it, vi } from 'vitest'
import { act, renderHook } from '@testing-library/react'
import type { ReactNode } from 'react'
import { ClusterProvider, type Cluster } from '../lib/cluster-context'
import { SubagentRequestError, type SubagentStreamOpen } from '../lib/subagents'
import type { SubagentListStreamLine, SubagentStepsStreamLine } from '../lib/types'

let visible = true
vi.mock('./usePageVisible', () => ({ usePageVisible: () => visible }))

interface Conn<L> {
  args: unknown[]
  signal: AbortSignal
  push: (line: L) => void
  close: () => void
}

// One fake endpoint per stream kind; each open() is a connection the test drives.
function endpoint<L>() {
  const conns: Conn<L>[] = []
  const errors: unknown[] = []
  const open = vi.fn(async (...args: unknown[]): Promise<SubagentStreamOpen<L>> => {
    const signal = args[args.length - 1] as AbortSignal
    const err = errors.shift()
    if (err) throw err
    let onLine: (l: L) => void = () => {}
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
  return { conns, errors, open }
}

let list = endpoint<SubagentListStreamLine>()
let steps = endpoint<SubagentStepsStreamLine>()
vi.mock('../lib/api', () => ({
  createApiClient: () => ({
    openSubagentListStream: (...a: unknown[]) => list.open(...a),
    openSubagentStepsStream: (...a: unknown[]) => steps.open(...a),
  }),
}))

import { useSubagentList, useSubagentSteps } from './useSubagents'

const cluster: Cluster = { id: 'c', name: 'c', baseURL: 'http://x/', apiKey: '', version: '1', capabilities: [] }
const wrapper = ({ children }: { children: ReactNode }) => <ClusterProvider value={cluster}>{children}</ClusterProvider>

const snapshot = (n: number): SubagentListStreamLine => ({
  type: 'snapshot', supported: true, turnStartedAt: null, harnessStartedAt: null, truncated: false, observedAt: 't',
  subagents: Array.from({ length: n }, (_, i) => ({
    id: `a${i}`, type: 'Explore', task: 'x', depth: 0, startedAt: null, lastActivityAt: null, toolCalls: 0, state: 'running' as const,
  })),
})
const rec = (n: number) => ({ type: 'assistant', n })

const flush = () => act(async () => { await vi.advanceTimersByTimeAsync(0) })
const advance = (ms: number) => act(async () => { await vi.advanceTimersByTimeAsync(ms) })

beforeEach(() => {
  vi.useFakeTimers()
  visible = true
  list = endpoint()
  steps = endpoint()
})
afterEach(() => vi.useRealTimers())

describe('useSubagentList', () => {
  it('shows the snapshot, keeps rows through a transient error, and clears the note on the next snapshot', async () => {
    const { result } = renderHook(() => useSubagentList('alice', true), { wrapper })
    await flush()
    expect(list.open).toHaveBeenCalledTimes(1)
    expect(list.conns[0].args[0]).toBe('alice')
    act(() => list.conns[0].push(snapshot(2)))
    expect(result.current).toMatchObject({ status: 'live', interrupted: false })
    expect(result.current.list?.subagents).toHaveLength(2)
    act(() => list.conns[0].push({ type: 'error', error: { code: 'subagent_read_failed', message: 'x' } }))
    expect(result.current.interrupted).toBe(true)
    expect(result.current.list?.subagents).toHaveLength(2)
    act(() => list.conns[0].push(snapshot(1)))
    expect(result.current.interrupted).toBe(false)
  })

  it('marks a silent stream interrupted and reconnects with backoff, keeping rows', async () => {
    const { result } = renderHook(() => useSubagentList('alice', true), { wrapper })
    await flush()
    act(() => list.conns[0].push(snapshot(1)))
    await advance(40_000)
    expect(list.conns[0].signal.aborted).toBe(true)
    expect(result.current.interrupted).toBe(true)
    expect(result.current.list?.subagents).toHaveLength(1)
    await advance(2_000)
    expect(list.open).toHaveBeenCalledTimes(2)
  })

  it('shows a replaced pod and retries every 15 s', async () => {
    const { result } = renderHook(() => useSubagentList('alice', true), { wrapper })
    await flush()
    act(() => list.conns[0].push({ type: 'end', reason: 'pod_replaced' }))
    await flush()
    expect(result.current.status).toBe('restarting')
    await advance(14_999)
    expect(list.open).toHaveBeenCalledTimes(1)
    await advance(1)
    expect(list.open).toHaveBeenCalledTimes(2)
  })

  it('maps error answers to states and only retries the retryable ones', async () => {
    list.errors.push(new SubagentRequestError(429, 'subagent_stream_limit', 'x', 5_000))
    list.errors.push(new SubagentRequestError(409, 'agent_not_running', 'x'))
    list.errors.push(new SubagentRequestError(403, 'forbidden', 'x'))
    const { result } = renderHook(() => useSubagentList('alice', true), { wrapper })
    await flush()
    expect(result.current.status).toBe('stream_limit')
    await advance(5_000)
    expect(result.current.status).toBe('not_running')
    await advance(15_000)
    expect(result.current.status).toBe('forbidden')
    await advance(120_000)
    expect(list.open).toHaveBeenCalledTimes(3)
  })

  it('pauses while the tab is hidden, resumes when visible, and aborts on unmount', async () => {
    const { result, rerender, unmount } = renderHook(() => useSubagentList('alice', true), { wrapper })
    await flush()
    act(() => list.conns[0].push(snapshot(1)))
    visible = false
    rerender()
    expect(list.conns[0].signal.aborted).toBe(true)
    await advance(60_000)
    expect(list.open).toHaveBeenCalledTimes(1)
    expect(result.current.list?.subagents).toHaveLength(1)
    visible = true
    rerender()
    await flush()
    expect(list.open).toHaveBeenCalledTimes(2)
    unmount()
    expect(list.conns[1].signal.aborted).toBe(true)
  })

  it('does nothing while disabled', async () => {
    renderHook(() => useSubagentList('alice', false), { wrapper })
    await advance(60_000)
    expect(list.open).not.toHaveBeenCalled()
  })
})

describe('useSubagentSteps', () => {
  it('accumulates records across lines and resumes from the cursor after max_duration', async () => {
    const { result } = renderHook(() => useSubagentSteps('alice', 'ab', true), { wrapper })
    await flush()
    expect(steps.conns[0].args.slice(0, 3)).toEqual(['alice', 'ab', 0])
    act(() => steps.conns[0].push({ type: 'steps', records: [rec(1), rec(2)], nextCursor: 200, omitted: 1 }))
    act(() => steps.conns[0].push({ type: 'steps', records: [rec(3)], nextCursor: 300, omitted: 0 }))
    act(() => steps.conns[0].push({ type: 'end', reason: 'max_duration', nextCursor: 350 }))
    await flush()
    expect(steps.open).toHaveBeenCalledTimes(2)
    expect(steps.conns[1].args[2]).toBe(350)
    act(() => steps.conns[1].push({ type: 'steps', records: [rec(4)], nextCursor: 400, omitted: 0 }))
    expect(result.current.records).toEqual([rec(1), rec(2), rec(3), rec(4)])
    expect(result.current.omitted).toBe(1)
  })

  it('resumes from the last cursor after a dropped connection', async () => {
    renderHook(() => useSubagentSteps('alice', 'ab', true), { wrapper })
    await flush()
    act(() => steps.conns[0].push({ type: 'steps', records: [rec(1)], nextCursor: 120, omitted: 0 }))
    act(() => steps.conns[0].close())
    await advance(2_000)
    expect(steps.conns[1].args[2]).toBe(120)
  })

  it('restarts from 0 and clears on cursor_out_of_range', async () => {
    const { result } = renderHook(() => useSubagentSteps('alice', 'ab', true), { wrapper })
    await flush()
    act(() => steps.conns[0].push({ type: 'steps', records: [rec(1)], nextCursor: 500, omitted: 2 }))
    act(() => steps.conns[0].push({ type: 'end', reason: 'cursor_out_of_range', nextCursor: 0 }))
    await flush()
    expect(result.current.records).toEqual([])
    expect(result.current.omitted).toBe(0)
    expect(steps.open).toHaveBeenCalledTimes(2)
    expect(steps.conns[1].args[2]).toBe(0)
  })

  it.each([
    ['finished', 'finished'],
    ['subagent_pruned', 'pruned'],
    ['subagent_not_found', 'not_found'],
    ['runtime_unsupported', 'unsupported'],
  ] as const)('stops for good on %s, even after the tab is hidden and shown', async (reason, status) => {
    const { result, rerender } = renderHook(() => useSubagentSteps('alice', 'ab', true), { wrapper })
    await flush()
    act(() => steps.conns[0].push({ type: 'end', reason, nextCursor: 10 }))
    await flush()
    expect(result.current.status).toBe(status)
    visible = false
    rerender()
    visible = true
    rerender()
    await advance(120_000)
    expect(steps.open).toHaveBeenCalledTimes(1)
  })

  it('stops on a 410 pruned answer and a 403', async () => {
    steps.errors.push(new SubagentRequestError(410, 'subagent_pruned', 'x'))
    const { result } = renderHook(() => useSubagentSteps('alice', 'ab', true), { wrapper })
    await flush()
    expect(result.current.status).toBe('pruned')
    steps.errors.push(new SubagentRequestError(403, 'forbidden', 'x'))
    const other = renderHook(() => useSubagentSteps('alice', 'cd', true), { wrapper })
    await flush()
    expect(other.result.current.status).toBe('forbidden')
    await advance(120_000)
    expect(steps.open).toHaveBeenCalledTimes(2)
  })
})
