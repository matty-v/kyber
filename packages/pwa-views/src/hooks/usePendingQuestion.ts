// The question an agent's harness is asking its operator (MAT-259). Holds one
// streamed request open while enabled and the tab is visible, and reconnects by
// the rules in lib/subagents.ts. A stream, not polling: each request is one
// audited read, so a viewing session costs one audit record.

import { useEffect, useMemo, useRef, useState } from 'react'
import { createApiClient } from '../lib/api'
import { useCluster } from '../lib/cluster-context'
import { parsePendingQuestion } from '../lib/pendingQuestion'
import { startSubagentLoop, SUBAGENT_STATE_RETRY_MS, type LoopDecision, type SubagentRequestError } from '../lib/subagents'
import type { PendingQuestion, PendingQuestionStreamLine } from '../lib/types'
import { usePageVisible } from './usePageVisible'

/**
 * Where the read stands.
 * - none: nothing is being asked, or no answer has arrived yet
 * - pending: the harness is waiting on `question`
 * - unsupported: this runtime's questions are not read
 * - unavailable: the question cannot be read: the viewer lacks transcript
 *   access, the control plane predates the endpoint, the agent is not running
 *   or was restarted, or the in-pod reader is absent or busy
 */
export type PendingQuestionState =
  | { status: 'none' }
  | { status: 'pending'; question: PendingQuestion }
  | { status: 'unsupported' }
  | { status: 'unavailable' }

const NONE: PendingQuestionState = { status: 'none' }
const UNSUPPORTED: PendingQuestionState = { status: 'unsupported' }
const UNAVAILABLE: PendingQuestionState = { status: 'unavailable' }

/**
 * The agent's pending question. Pauses while the tab is hidden (what was
 * shown stays) and stops on unmount or when disabled. A transient failure
 * keeps what was shown; an answer that means it no longer holds clears it.
 */
export function usePendingQuestion(agentName: string, enabled: boolean): PendingQuestionState {
  const cluster = useCluster()
  const api = useMemo(() => createApiClient(cluster), [cluster.id, cluster.baseURL, cluster.apiKey])
  const visible = usePageVisible()
  const [state, setState] = useState<PendingQuestionState>(NONE)
  // A terminal answer (denied, unsupported, no such route or agent) is not
  // asked again when the tab is hidden and shown: each ask is an audit record.
  const done = useRef(false)

  // A different agent, or one that stopped, starts from nothing.
  useEffect(() => {
    done.current = false
    setState(NONE)
  }, [agentName, enabled])

  useEffect(() => {
    if (!enabled || !visible || !agentName || done.current) return
    const stop = (s: PendingQuestionState): LoopDecision => {
      done.current = true
      setState(s)
      return { kind: 'stop' }
    }
    const retry = (delayMs: number): LoopDecision => {
      setState(UNAVAILABLE)
      return { kind: 'retry', delayMs }
    }
    return startSubagentLoop<PendingQuestionStreamLine>({
      open: (signal) => api.openPendingQuestionStream(agentName, signal),
      onLine: (line) => {
        // error and heartbeat lines change nothing: the stream stays open.
        if (line.type !== 'snapshot') return
        const question = parsePendingQuestion(line)
        setState(question ? { status: 'pending', question } : NONE)
      },
      onUnsupported: () => void stop(UNSUPPORTED),
      onEnd: (line) => {
        switch (line.reason) {
          case 'max_duration':
            return { kind: 'retry', delayMs: 0 }
          case 'agent_not_running':
          case 'pod_replaced':
          case 'pending_question_reader_absent':
            return retry(SUBAGENT_STATE_RETRY_MS)
          case 'runtime_unsupported':
            return stop(UNSUPPORTED)
        }
        return stop(UNAVAILABLE)
      },
      onRequestError: (err: SubagentRequestError) => {
        switch (err.code) {
          case 'agent_not_running':
            return retry(SUBAGENT_STATE_RETRY_MS)
          case 'pending_question_reader_absent':
          case 'pending_question_reader_unavailable':
          case 'service_unavailable':
            return retry(err.retryAfterMs ?? SUBAGENT_STATE_RETRY_MS)
          case 'pending_question_stream_limit':
            return retry(err.retryAfterMs ?? 5_000)
        }
        // A failed or timed-out read: keep what is shown and retry.
        if (err.status >= 500 || err.status === 408 || err.status === 429) return { kind: 'backoff' }
        // 401/403 (no transcript access), 404 (no such agent, or a control
        // plane without this route) and anything else: show nothing, stop.
        return stop(UNAVAILABLE)
      },
      onDrop: () => {},
    })
  }, [api, agentName, enabled, visible])

  return state
}
