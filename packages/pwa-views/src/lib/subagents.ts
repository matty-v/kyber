// Live native subagent reads (MAT-231): the line reader for the streamed
// endpoints and the reconnect loop the hooks drive. Kept free of React so the
// rules can be tested with fake timers alone.

import type { SubagentRow, SubagentState } from './types'

/** Subagent ids as the API accepts them; anything else is ignored. */
export const SUBAGENT_ID_RE = /^[0-9a-f]{1,64}$/

/**
 * An error answer to a subagent request, made before any stream started
 * (`{"error":{"code","message"}}` with a 4xx/5xx status). `retryAfterMs` is
 * the server's Retry-After, when it sent one.
 */
export class SubagentRequestError extends Error {
  constructor(
    public status: number,
    public code: string,
    message: string,
    public retryAfterMs?: number,
  ) {
    super(message)
    this.name = 'SubagentRequestError'
  }
}

/** What opening a subagent request produced. */
export type SubagentStreamOpen<L> =
  | { kind: 'unsupported' }
  | {
      kind: 'stream'
      /** Reads the body to its end, calling onLine for each parsed line. */
      read: (onLine: (line: L) => void) => Promise<void>
    }

/**
 * Reads a newline-delimited JSON body, calling onLine once per complete line.
 * Chunks may split a line (or a multi-byte character) anywhere; a partial
 * line is held until its newline arrives, and a final line without a newline
 * is still delivered. Blank and malformed lines are skipped.
 */
export async function readJsonLines(body: ReadableStream<Uint8Array>, onLine: (value: unknown) => void): Promise<void> {
  const reader = body.getReader()
  const decoder = new TextDecoder()
  let buffer = ''
  const emit = (text: string) => {
    const trimmed = text.trim()
    if (!trimmed) return
    let value: unknown
    try {
      value = JSON.parse(trimmed)
    } catch {
      return
    }
    onLine(value)
  }
  try {
    for (;;) {
      const { done, value } = await reader.read()
      if (done) break
      buffer += decoder.decode(value, { stream: true })
      let nl = buffer.indexOf('\n')
      while (nl >= 0) {
        emit(buffer.slice(0, nl))
        buffer = buffer.slice(nl + 1)
        nl = buffer.indexOf('\n')
      }
    }
    buffer += decoder.decode()
    emit(buffer)
  } finally {
    reader.releaseLock()
  }
}

// ---- Reconnect loop ----

/** Backoff after a dropped or silent stream: 2 s, 5 s, then 15 s. */
export const SUBAGENT_BACKOFF_MS = [2_000, 5_000, 15_000] as const
/** A stream with no line (not even a heartbeat) for this long is treated as dropped. */
export const SUBAGENT_STALE_MS = 40_000
/** Retry interval while the agent is not running or its pod was replaced. */
export const SUBAGENT_STATE_RETRY_MS = 15_000

/** What to do after a stream ends or a request fails. */
export type LoopDecision =
  | { kind: 'stop' }
  | { kind: 'retry'; delayMs: number }
  /** Reconnect after the next backoff step (2 s, 5 s, 15 s, 15 s ...). */
  | { kind: 'backoff' }

export interface LoopHandlers<L extends { type: string }> {
  open: (signal: AbortSignal) => Promise<SubagentStreamOpen<L>>
  /** Every line except `end`. */
  onLine: (line: L) => void
  onUnsupported: () => void
  /** The stream ended with an `end` line. */
  onEnd: (line: Extract<L, { type: 'end' }>) => LoopDecision
  /** The request was answered with an error body before streaming. */
  onRequestError: (err: SubagentRequestError) => LoopDecision
  /** The connection dropped, closed without an `end`, or went silent. */
  onDrop: () => void
}

/**
 * Runs one subagent stream with the console's reconnect rules until stopped.
 * Returns a function that aborts the open request and cancels any pending
 * reconnect.
 */
export function startSubagentLoop<L extends { type: string }>(h: LoopHandlers<L>): () => void {
  let disposed = false
  let drops = 0
  let timer: ReturnType<typeof setTimeout> | undefined
  let current: AbortController | undefined

  const schedule = (ms: number) => {
    if (disposed) return
    timer = setTimeout(() => void connect(), ms)
  }
  const apply = (d: LoopDecision) => {
    if (d.kind === 'stop') return
    if (d.kind === 'retry') {
      if (d.delayMs <= 0) void connect()
      else schedule(d.delayMs)
      return
    }
    schedule(SUBAGENT_BACKOFF_MS[Math.min(drops, SUBAGENT_BACKOFF_MS.length - 1)])
    drops++
  }

  async function connect() {
    if (disposed) return
    const ctrl = new AbortController()
    current = ctrl
    let stale = false
    let watchdog: ReturnType<typeof setTimeout> | undefined
    const arm = () => {
      clearTimeout(watchdog)
      watchdog = setTimeout(() => {
        stale = true
        ctrl.abort()
      }, SUBAGENT_STALE_MS)
    }
    // Held in an object: the read callback sets it, which control-flow
    // narrowing would not see on a plain local.
    const got: { end?: Extract<L, { type: 'end' }> } = {}
    arm()
    try {
      const opened = await h.open(ctrl.signal)
      if (disposed) return
      if (opened.kind === 'unsupported') {
        clearTimeout(watchdog)
        h.onUnsupported()
        return
      }
      await opened.read((line) => {
        if (disposed || got.end) return
        drops = 0
        if (line.type === 'end') {
          got.end = line as Extract<L, { type: 'end' }>
          clearTimeout(watchdog)
          // The end line is the last; release the connection now.
          ctrl.abort()
        } else {
          arm()
          h.onLine(line)
        }
      })
    } catch (err) {
      clearTimeout(watchdog)
      if (disposed) return
      if (!got.end) {
        if (!stale && err instanceof SubagentRequestError) {
          apply(h.onRequestError(err))
          return
        }
        h.onDrop()
        apply({ kind: 'backoff' })
        return
      }
    }
    clearTimeout(watchdog)
    if (disposed) return
    if (got.end) {
      apply(h.onEnd(got.end))
    } else {
      h.onDrop()
      apply({ kind: 'backoff' })
    }
  }

  void connect()
  return () => {
    disposed = true
    clearTimeout(timer)
    current?.abort()
  }
}

// ---- Display helpers ----

/** Operator-facing wording for each row state. */
export function subagentStateLabel(state: SubagentState): string {
  switch (state) {
    case 'running':
      return 'Running'
    case 'done':
      return 'Done'
    case 'failed':
      return 'Failed'
    case 'stopped':
      return 'Stopped'
    case 'interrupted':
      return 'Interrupted'
    case 'ended':
      return 'Ended, outcome not recorded'
  }
}

export const subagentTypeLabel = (row: Pick<SubagentRow, 'type'>) => row.type?.trim() || 'subagent'
export const subagentTaskLabel = (row: Pick<SubagentRow, 'task'>) => row.task?.trim() || 'Task not recorded'

/** Whole-second duration: "45s", then the two largest units ("2m 14s", "1h 3m"). */
export function formatElapsed(ms: number): string {
  const secs = Math.max(0, Math.floor(ms / 1000))
  if (secs < 60) return `${secs}s`
  if (secs < 3600) return `${Math.floor(secs / 60)}m ${secs % 60}s`
  if (secs < 86400) return `${Math.floor(secs / 3600)}h ${Math.floor((secs % 3600) / 60)}m`
  return `${Math.floor(secs / 86400)}d ${Math.floor((secs % 86400) / 3600)}h`
}

/** Elapsed time for a row: ticking while running, else first to last activity. */
export function subagentElapsedMs(row: SubagentRow, now: number): number | undefined {
  const start = Date.parse(row.startedAt ?? '')
  if (Number.isNaN(start)) return undefined
  if (row.state === 'running') return Math.max(0, now - start)
  const last = Date.parse(row.lastActivityAt ?? '')
  return Number.isNaN(last) ? undefined : Math.max(0, last - start)
}

/** "active 4s ago", "active 3m ago"; undefined when the time is unknown. */
export function lastActivityText(at: string | null, now: number): string | undefined {
  const t = Date.parse(at ?? '')
  if (Number.isNaN(t)) return undefined
  const secs = Math.max(0, Math.floor((now - t) / 1000))
  if (secs < 60) return `active ${secs}s ago`
  if (secs < 3600) return `active ${Math.floor(secs / 60)}m ago`
  if (secs < 86400) return `active ${Math.floor(secs / 3600)}h ago`
  return `active ${Math.floor(secs / 86400)}d ago`
}
