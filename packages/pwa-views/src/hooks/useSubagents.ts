// Live native subagent list and steps (MAT-231). Each hook holds one streamed
// request open while enabled and the tab is visible, and reconnects by the
// rules in lib/subagents.ts. Streams, not polling: each request is one audited
// read, so a viewing session costs one audit record, not one every few seconds.

import { useEffect, useMemo, useRef, useState } from 'react'
import { createApiClient } from '../lib/api'
import { useCluster } from '../lib/cluster-context'
import {
  startSubagentLoop,
  SUBAGENT_STATE_RETRY_MS,
  type LoopDecision,
  type SubagentRequestError,
} from '../lib/subagents'
import type { SubagentList, SubagentListStreamLine, SubagentStepsStreamLine } from '../lib/types'
import { usePageVisible } from './usePageVisible'

/**
 * Where a live subagent read stands.
 * - connecting: no answer yet
 * - live: lines are arriving
 * - unsupported: the runtime does not report subagents
 * - forbidden: the viewer lacks transcript access
 * - not_running: the agent has no running pod (retrying every 15 s)
 * - restarting: the agent's pod was replaced (retrying every 15 s)
 * - unavailable: the in-pod reader is absent or failing (retrying)
 * - stream_limit: too many viewers (retrying after Retry-After)
 * - not_found: no such agent, or (steps) no such subagent
 * - finished / pruned: steps only, terminal
 */
export type SubagentStreamStatus =
  | 'connecting'
  | 'live'
  | 'unsupported'
  | 'forbidden'
  | 'not_running'
  | 'restarting'
  | 'unavailable'
  | 'stream_limit'
  | 'not_found'
  | 'finished'
  | 'pruned'

export interface SubagentListState {
  status: SubagentStreamStatus
  /** The last snapshot; kept through transient failures. */
  list?: SubagentList
  /** A transient failure or silence since the last good line; retrying. */
  interrupted: boolean
}

export interface SubagentStepsState {
  status: SubagentStreamStatus
  /** Raw records accumulated across lines and reconnects, in file order. */
  records: Record<string, unknown>[]
  /** Records too large to send, skipped by the server. */
  omitted: number
  interrupted: boolean
}

const retryAfter = (err: SubagentRequestError, fallback: number): LoopDecision => ({
  kind: 'retry',
  delayMs: err.retryAfterMs ?? fallback,
})

// Shared mapping of an error answer made before streaming.
function requestErrorDecision(
  err: SubagentRequestError,
  set: (status: SubagentStreamStatus, interrupted?: boolean) => void,
): LoopDecision {
  switch (err.code) {
    case 'agent_not_running':
      set('not_running')
      return { kind: 'retry', delayMs: SUBAGENT_STATE_RETRY_MS }
    case 'subagent_reader_absent':
    case 'subagent_reader_unavailable':
    case 'service_unavailable':
      set('unavailable')
      return retryAfter(err, SUBAGENT_STATE_RETRY_MS)
    case 'subagent_stream_limit':
      set('stream_limit')
      return retryAfter(err, 5_000)
    case 'subagent_pruned':
      set('pruned')
      return { kind: 'stop' }
    case 'subagent_not_found':
    case 'invalid_subagent_id':
    case 'not_found':
      set('not_found')
      return { kind: 'stop' }
  }
  if (err.status === 401 || err.status === 403) {
    set('forbidden')
    return { kind: 'stop' }
  }
  if (err.status === 404) {
    set('not_found')
    return { kind: 'stop' }
  }
  if (err.status >= 500 || err.status === 408 || err.status === 429) {
    // A failed or timed-out read: keep what is shown and retry.
    set('unavailable', true)
    return { kind: 'backoff' }
  }
  set('unavailable')
  return { kind: 'stop' }
}

// Shared mapping of the end reasons both streams can send.
function sharedEndDecision(
  reason: string,
  set: (status: SubagentStreamStatus) => void,
): LoopDecision | undefined {
  switch (reason) {
    case 'max_duration':
      return { kind: 'retry', delayMs: 0 }
    case 'agent_not_running':
      set('not_running')
      return { kind: 'retry', delayMs: SUBAGENT_STATE_RETRY_MS }
    case 'pod_replaced':
      set('restarting')
      return { kind: 'retry', delayMs: SUBAGENT_STATE_RETRY_MS }
    case 'subagent_reader_absent':
      set('unavailable')
      return { kind: 'retry', delayMs: SUBAGENT_STATE_RETRY_MS }
    case 'runtime_unsupported':
      set('unsupported')
      return { kind: 'stop' }
    case 'agent_not_found':
      set('not_found')
      return { kind: 'stop' }
  }
  return undefined
}

function useSubagentApi() {
  const cluster = useCluster()
  return useMemo(() => createApiClient(cluster), [cluster.id, cluster.baseURL, cluster.apiKey])
}

/**
 * The agent's live subagent rows. Pauses while the tab is hidden (the last
 * rows stay on screen) and stops on unmount or when disabled.
 */
export function useSubagentList(agentName: string, enabled: boolean): SubagentListState {
  const api = useSubagentApi()
  const visible = usePageVisible()
  const [state, setState] = useState<SubagentListState>({ status: 'connecting', interrupted: false })

  // A different agent starts from nothing.
  useEffect(() => {
    setState({ status: 'connecting', interrupted: false })
  }, [agentName])

  useEffect(() => {
    if (!enabled || !visible || !agentName) return
    const set = (status: SubagentStreamStatus, interrupted = false) =>
      setState((s) => ({
        status,
        interrupted,
        // Rows survive a transient failure; a state change that means the
        // rows are no longer this pod's clears them.
        list: interrupted ? s.list : status === 'live' ? s.list : undefined,
      }))
    return startSubagentLoop<SubagentListStreamLine>({
      open: (signal) => api.openSubagentListStream(agentName, signal),
      onLine: (line) => {
        if (line.type === 'snapshot') {
          setState({ status: 'live', list: line, interrupted: false })
        } else if (line.type === 'error') {
          setState((s) => ({ ...s, interrupted: true }))
        } else if (line.type === 'heartbeat') {
          setState((s) => (s.status === 'live' ? s : { ...s, status: 'live' }))
        }
      },
      onUnsupported: () => set('unsupported'),
      onEnd: (line) => sharedEndDecision(line.reason, set) ?? (set('unavailable'), { kind: 'stop' }),
      onRequestError: (err) => requestErrorDecision(err, set),
      onDrop: () => setState((s) => ({ ...s, interrupted: true })),
    })
  }, [api, agentName, enabled, visible])

  return state
}

/**
 * One subagent's steps, accumulated across lines and reconnects. Resumes from
 * the last cursor after a reconnect; a cursor the server no longer accepts
 * restarts from the beginning and clears what was shown.
 */
export function useSubagentSteps(agentName: string, id: string, enabled: boolean): SubagentStepsState {
  const api = useSubagentApi()
  const visible = usePageVisible()
  const [state, setState] = useState<SubagentStepsState>({ status: 'connecting', records: [], omitted: 0, interrupted: false })
  const cursor = useRef(0)
  // Terminal answers stop reconnecting for this subagent, including after the
  // tab is hidden and shown again.
  const done = useRef(false)

  useEffect(() => {
    cursor.current = 0
    done.current = false
    setState({ status: 'connecting', records: [], omitted: 0, interrupted: false })
  }, [agentName, id])

  useEffect(() => {
    if (!enabled || !visible || !agentName || !id || done.current) return
    const set = (status: SubagentStreamStatus, interrupted = false) =>
      setState((s) => ({ ...s, status, interrupted }))
    const stop = (status: SubagentStreamStatus): LoopDecision => {
      done.current = true
      set(status)
      return { kind: 'stop' }
    }
    const restart = (): LoopDecision => {
      // The file was replaced or truncated: start over, immediately the
      // first time, with backoff if it keeps happening.
      const wasAtStart = cursor.current === 0
      cursor.current = 0
      setState({ status: 'connecting', records: [], omitted: 0, interrupted: false })
      return wasAtStart ? { kind: 'backoff' } : { kind: 'retry', delayMs: 0 }
    }
    return startSubagentLoop<SubagentStepsStreamLine>({
      open: (signal) => api.openSubagentStepsStream(agentName, id, cursor.current, signal),
      onLine: (line) => {
        if (line.type === 'steps') {
          cursor.current = line.nextCursor
          setState((s) => ({
            status: 'live',
            interrupted: false,
            records: line.records.length > 0 ? [...s.records, ...line.records] : s.records,
            omitted: s.omitted + (line.omitted || 0),
          }))
        } else if (line.type === 'error') {
          setState((s) => ({ ...s, interrupted: true }))
        } else if (line.type === 'heartbeat') {
          setState((s) => (s.status === 'live' && !s.interrupted ? s : { ...s, status: 'live' }))
        }
      },
      onUnsupported: () => stop('unsupported'),
      onEnd: (line) => {
        if (line.reason === 'cursor_out_of_range' || line.reason === 'invalid_cursor') return restart()
        if (typeof line.nextCursor === 'number') cursor.current = line.nextCursor
        switch (line.reason) {
          case 'finished':
            return stop('finished')
          case 'subagent_pruned':
            return stop('pruned')
          case 'subagent_not_found':
          case 'invalid_subagent_id':
            return stop('not_found')
        }
        const shared = sharedEndDecision(line.reason, set)
        if (!shared) return stop('unavailable')
        if (shared.kind === 'stop') done.current = true
        return shared
      },
      onRequestError: (err) => {
        if (err.code === 'cursor_out_of_range' || err.code === 'invalid_cursor') return restart()
        const d = requestErrorDecision(err, set)
        if (d.kind === 'stop') done.current = true
        return d
      },
      onDrop: () => setState((s) => ({ ...s, interrupted: true })),
    })
  }, [api, agentName, id, enabled, visible])

  return state
}
