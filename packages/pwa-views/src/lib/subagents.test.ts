import { afterEach, beforeEach, describe, expect, it, vi } from 'vitest'
import { createApiClient } from './api'
import type { Cluster } from './cluster-context'
import {
  formatElapsed,
  lastActivityText,
  readJsonLines,
  startSubagentLoop,
  SubagentRequestError,
  subagentElapsedMs,
  subagentStateLabel,
  type LoopDecision,
  type SubagentStreamOpen,
} from './subagents'
import type { SubagentListStreamLine, SubagentRow } from './types'

const enc = new TextEncoder()
function bodyOf(chunks: (string | Uint8Array)[]): ReadableStream<Uint8Array> {
  return new ReadableStream({
    start(c) {
      for (const ch of chunks) c.enqueue(typeof ch === 'string' ? enc.encode(ch) : ch)
      c.close()
    },
  })
}

describe('readJsonLines', () => {
  it('reassembles lines split across chunks, including a split multi-byte character', async () => {
    const full = enc.encode('{"type":"heartbeat","observedAt":"é"}\n')
    const cut = full.indexOf(0xc3) + 1 // inside the two-byte é
    const lines: unknown[] = []
    await readJsonLines(
      bodyOf(['{"type":"snap', 'shot","n":1}\n\n{"ty', 'pe":"end","reason":"finished"}\n', full.slice(0, cut), full.slice(cut)]),
      (v) => lines.push(v),
    )
    expect(lines).toEqual([
      { type: 'snapshot', n: 1 },
      { type: 'end', reason: 'finished' },
      { type: 'heartbeat', observedAt: 'é' },
    ])
  })

  it('delivers a last line without a newline and skips malformed lines', async () => {
    const lines: unknown[] = []
    await readJsonLines(bodyOf(['not json\n{"a":1}\n{"b"', ':2}']), (v) => lines.push(v))
    expect(lines).toEqual([{ a: 1 }, { b: 2 }])
  })
})

// ---- Reconnect loop ----

type Line = SubagentListStreamLine
interface FakeConn {
  signal: AbortSignal
  push: (line: Line) => void
  close: () => void
  fail: (err: unknown) => void
}

// A fake server: each open() becomes a connection the test drives.
function fakeServer() {
  const conns: FakeConn[] = []
  const openErrors: unknown[] = []
  const open = vi.fn(async (signal: AbortSignal): Promise<SubagentStreamOpen<Line>> => {
    const err = openErrors.shift()
    if (err) throw err
    let onLine: (l: Line) => void = () => {}
    let resolve!: () => void
    let reject!: (e: unknown) => void
    const done = new Promise<void>((res, rej) => {
      resolve = res
      reject = rej
    })
    signal.addEventListener('abort', () => reject(new DOMException('aborted', 'AbortError')))
    conns.push({ signal, push: (l) => onLine(l), close: () => resolve(), fail: (e) => reject(e) })
    return {
      kind: 'stream',
      read: (cb) => {
        onLine = cb
        return done
      },
    }
  })
  return { conns, open, openErrors }
}

const snapshot: Line = {
  type: 'snapshot', supported: true, turnStartedAt: null, harnessStartedAt: null, truncated: false, subagents: [], observedAt: '2026-12-19T00:00:00Z',
}

describe('startSubagentLoop', () => {
  beforeEach(() => vi.useFakeTimers())
  afterEach(() => vi.useRealTimers())

  function run(
    onEnd: (reason: string) => LoopDecision = () => ({ kind: 'stop' }),
    onRequestError: (e: SubagentRequestError) => LoopDecision = () => ({ kind: 'stop' }),
    openErrors: unknown[] = [],
  ) {
    const server = fakeServer()
    server.openErrors.push(...openErrors)
    const seen: string[] = []
    const stop = startSubagentLoop<Line>({
      open: server.open,
      onLine: (l) => seen.push(l.type),
      onUnsupported: () => seen.push('unsupported'),
      onEnd: (l) => {
        seen.push(`end:${l.reason}`)
        return onEnd(l.reason)
      },
      onRequestError: (e) => {
        seen.push(`error:${e.code}`)
        return onRequestError(e)
      },
      onDrop: () => seen.push('drop'),
    })
    return { ...server, seen, stop }
  }

  it('reconnects at once after max_duration', async () => {
    const t = run((r) => (r === 'max_duration' ? { kind: 'retry', delayMs: 0 } : { kind: 'stop' }))
    await vi.advanceTimersByTimeAsync(0)
    t.conns[0].push(snapshot)
    t.conns[0].push({ type: 'end', reason: 'max_duration' })
    await vi.advanceTimersByTimeAsync(0)
    expect(t.open).toHaveBeenCalledTimes(2)
    expect(t.seen).toEqual(['snapshot', 'end:max_duration'])
    t.stop()
  })

  it('backs off 2 s, 5 s, 15 s, then 15 s after repeated drops', async () => {
    const t = run()
    await vi.advanceTimersByTimeAsync(0)
    const expectNextOpenAfter = async (ms: number) => {
      const before = t.open.mock.calls.length
      t.conns[t.conns.length - 1].fail(new TypeError('network'))
      await vi.advanceTimersByTimeAsync(ms - 1)
      expect(t.open).toHaveBeenCalledTimes(before)
      await vi.advanceTimersByTimeAsync(1)
      expect(t.open).toHaveBeenCalledTimes(before + 1)
    }
    await expectNextOpenAfter(2_000)
    await expectNextOpenAfter(5_000)
    await expectNextOpenAfter(15_000)
    await expectNextOpenAfter(15_000)
    expect(t.seen.filter((s) => s === 'drop')).toHaveLength(4)
    t.stop()
  })

  it('resets the backoff once a line arrives', async () => {
    const t = run()
    await vi.advanceTimersByTimeAsync(0)
    t.conns[0].fail(new TypeError('network'))
    await vi.advanceTimersByTimeAsync(2_000)
    t.conns[1].push(snapshot)
    t.conns[1].fail(new TypeError('network'))
    await vi.advanceTimersByTimeAsync(2_000)
    expect(t.open).toHaveBeenCalledTimes(3)
    t.stop()
  })

  it('treats a stream that closes without an end line as a drop', async () => {
    const t = run()
    await vi.advanceTimersByTimeAsync(0)
    t.conns[0].push(snapshot)
    t.conns[0].close()
    await vi.advanceTimersByTimeAsync(0)
    expect(t.seen).toEqual(['snapshot', 'drop'])
    await vi.advanceTimersByTimeAsync(2_000)
    expect(t.open).toHaveBeenCalledTimes(2)
    t.stop()
  })

  it('aborts and reconnects a stream silent for 40 s', async () => {
    const t = run()
    await vi.advanceTimersByTimeAsync(0)
    t.conns[0].push(snapshot)
    await vi.advanceTimersByTimeAsync(39_999)
    expect(t.conns[0].signal.aborted).toBe(false)
    t.conns[0].push({ type: 'heartbeat', observedAt: '' }) // re-arms
    await vi.advanceTimersByTimeAsync(39_999)
    expect(t.conns[0].signal.aborted).toBe(false)
    await vi.advanceTimersByTimeAsync(1)
    expect(t.conns[0].signal.aborted).toBe(true)
    expect(t.seen).toContain('drop')
    await vi.advanceTimersByTimeAsync(2_000)
    expect(t.open).toHaveBeenCalledTimes(2)
    t.stop()
  })

  it('does not reconnect when the end reason says stop', async () => {
    for (const reason of ['finished', 'subagent_pruned', 'subagent_not_found', 'runtime_unsupported'] as const) {
      const t = run()
      await vi.advanceTimersByTimeAsync(0)
      t.conns[0].push({ type: 'end', reason })
      await vi.advanceTimersByTimeAsync(60_000)
      expect(t.open).toHaveBeenCalledTimes(1)
      expect(t.seen).toEqual([`end:${reason}`])
      t.stop()
    }
  })

  it('retries a state answer on the decision delay and stops on 403', async () => {
    const t = run(undefined, (e) => (e.status === 409 ? { kind: 'retry', delayMs: 15_000 } : { kind: 'stop' }), [
      new SubagentRequestError(409, 'agent_not_running', 'x'),
      new SubagentRequestError(403, 'forbidden', 'x'),
    ])
    await vi.advanceTimersByTimeAsync(14_999)
    expect(t.open).toHaveBeenCalledTimes(1)
    await vi.advanceTimersByTimeAsync(1)
    expect(t.open).toHaveBeenCalledTimes(2)
    await vi.advanceTimersByTimeAsync(120_000)
    expect(t.open).toHaveBeenCalledTimes(2)
    expect(t.seen).toEqual(['error:agent_not_running', 'error:forbidden'])
    t.stop()
  })

  it('stops on an unsupported runtime answer', async () => {
    const server = fakeServer()
    const onUnsupported = vi.fn()
    const open = vi.fn(async () => ({ kind: 'unsupported' }) as const)
    const stop = startSubagentLoop<Line>({ open, onLine: vi.fn(), onUnsupported, onEnd: () => ({ kind: 'stop' }), onRequestError: () => ({ kind: 'stop' }), onDrop: vi.fn() })
    await vi.advanceTimersByTimeAsync(60_000)
    expect(onUnsupported).toHaveBeenCalledTimes(1)
    expect(open).toHaveBeenCalledTimes(1)
    expect(server.open).not.toHaveBeenCalled()
    stop()
  })

  it('aborts the open request and cancels a pending reconnect when stopped', async () => {
    const t = run()
    await vi.advanceTimersByTimeAsync(0)
    const first = t.conns[0]
    t.stop()
    expect(first.signal.aborted).toBe(true)
    await vi.advanceTimersByTimeAsync(60_000)
    expect(t.open).toHaveBeenCalledTimes(1)
    expect(t.seen).toEqual([])
  })
})

// ---- API client ----

const cluster: Cluster = { id: 'c', name: 'c', baseURL: 'http://x/', apiKey: 'k', version: '1', capabilities: [] }

describe('openSubagentListStream / openSubagentStepsStream', () => {
  const orig = globalThis.fetch
  afterEach(() => {
    globalThis.fetch = orig
  })

  it('requests the stream with the bearer key and reads its lines', async () => {
    const calls: { url: string; init?: RequestInit }[] = []
    globalThis.fetch = (async (url: string, init?: RequestInit) => {
      calls.push({ url, init })
      return new Response(bodyOf(['{"type":"heartbeat","observedAt":"t"}\n{"type":"end","re', 'ason":"max_duration"}\n']), {
        headers: { 'Content-Type': 'application/x-ndjson' },
      })
    }) as unknown as typeof fetch
    const ctrl = new AbortController()
    const opened = await createApiClient(cluster).openSubagentListStream('alice', ctrl.signal)
    expect(calls[0].url).toBe('http://x/api/v1/agents/alice/subagents?stream=1')
    expect((calls[0].init?.headers as Record<string, string>).Authorization).toBe('Bearer k')
    expect(calls[0].init?.signal).toBe(ctrl.signal)
    const lines: unknown[] = []
    if (opened.kind !== 'stream') throw new Error('expected a stream')
    await opened.read((l) => lines.push(l))
    expect(lines).toEqual([{ type: 'heartbeat', observedAt: 't' }, { type: 'end', reason: 'max_duration' }])
  })

  it('builds the steps URL with the cursor', async () => {
    const calls: string[] = []
    globalThis.fetch = (async (url: string) => {
      calls.push(url)
      return new Response(bodyOf([]), { headers: { 'Content-Type': 'application/x-ndjson' } })
    }) as unknown as typeof fetch
    await createApiClient(cluster).openSubagentStepsStream('alice', 'ab12', 4096, new AbortController().signal)
    expect(calls[0]).toBe('http://x/api/v1/agents/alice/subagents/ab12/steps?after=4096&stream=1')
  })

  it('resolves a plain supported:false answer as unsupported', async () => {
    globalThis.fetch = (async () =>
      new Response(JSON.stringify({ supported: false, reason: 'not_reported_by_runtime' }), {
        headers: { 'Content-Type': 'application/json' },
      })) as unknown as typeof fetch
    const opened = await createApiClient(cluster).openSubagentListStream('h', new AbortController().signal)
    expect(opened.kind).toBe('unsupported')
  })

  it('rejects an error answer with its code, status and Retry-After', async () => {
    globalThis.fetch = (async () =>
      new Response(JSON.stringify({ error: { code: 'subagent_stream_limit', message: 'too many' } }), {
        status: 429,
        headers: { 'Content-Type': 'application/json', 'Retry-After': '5' },
      })) as unknown as typeof fetch
    const err = await createApiClient(cluster)
      .openSubagentListStream('alice', new AbortController().signal)
      .catch((e: unknown) => e)
    expect(err).toBeInstanceOf(SubagentRequestError)
    expect(err).toMatchObject({ status: 429, code: 'subagent_stream_limit', retryAfterMs: 5000 })
  })
})

// ---- Display helpers ----

describe('display helpers', () => {
  const row = (o: Partial<SubagentRow>): SubagentRow => ({
    id: 'a', type: 'Explore', task: 't', depth: 0, startedAt: '2026-12-19T10:00:00Z', lastActivityAt: '2026-12-19T10:01:30Z', toolCalls: 0, state: 'running', ...o,
  })
  const now = Date.parse('2026-12-19T10:02:00Z')

  it('labels every state', () => {
    expect(['running', 'done', 'failed', 'stopped', 'interrupted', 'ended'].map((s) => subagentStateLabel(s as SubagentRow['state']))).toEqual([
      'Running', 'Done', 'Failed', 'Stopped', 'Interrupted', 'Ended, outcome not recorded',
    ])
  })

  it('ticks elapsed while running and uses start to last activity once ended', () => {
    expect(formatElapsed(subagentElapsedMs(row({}), now)!)).toBe('2m 0s')
    expect(formatElapsed(subagentElapsedMs(row({ state: 'done' }), now)!)).toBe('1m 30s')
    expect(subagentElapsedMs(row({ startedAt: null }), now)).toBeUndefined()
  })

  it('describes last activity', () => {
    expect(lastActivityText('2026-12-19T10:01:56Z', now)).toBe('active 4s ago')
    expect(lastActivityText('2026-12-19T09:59:00Z', now)).toBe('active 3m ago')
    expect(lastActivityText(null, now)).toBeUndefined()
  })
})
