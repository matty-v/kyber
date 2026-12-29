// The question an agent's harness is asking its operator (MAT-259). Holds one
// streamed request open while enabled and the tab is visible, and reconnects by
// the rules in lib/subagents.ts. A stream, not polling: each request is one
// audited read, so a viewing session costs one audit record.

import { useCallback, useEffect, useMemo, useRef, useState } from 'react'
import { createApiClient } from '../lib/api'
import { useCluster } from '../lib/cluster-context'
import { parsePendingQuestion, pendingAnswerFailed, pendingAnswerSucceeded, type PendingAnswerOutcome } from '../lib/pendingQuestion'
import { startSubagentLoop, SUBAGENT_STATE_RETRY_MS, type LoopDecision, type SubagentRequestError } from '../lib/subagents'
import type { PendingQuestion, PendingQuestionAnswerRequest, PendingQuestionStreamLine } from '../lib/types'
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
 * The agent's pending question. A question is reported only while the most
 * recent contact with the control plane is a snapshot saying it is pending:
 * an error line, a dropped or ended stream, a failed request and a newly
 * opened stream (the tab shown again) all stop reporting it until the next
 * snapshot. Stops on unmount or when disabled. What is held belongs to the
 * agent it was read for and is never returned for another.
 */
export function usePendingQuestion(agentName: string, enabled: boolean): PendingQuestionState {
  const cluster = useCluster()
  const api = useMemo(() => createApiClient(cluster), [cluster.id, cluster.baseURL, cluster.apiKey])
  const visible = usePageVisible()
  const [held, setHeld] = useState<{ agent: string; state: PendingQuestionState }>({ agent: agentName, state: NONE })
  // A terminal answer (denied, unsupported, no such route or agent) is not
  // asked again when the tab is hidden and shown: each ask is an audit record.
  const done = useRef(false)

  // A different agent, or one that stopped, starts from nothing.
  useEffect(() => {
    done.current = false
    setHeld({ agent: agentName, state: NONE })
  }, [agentName, enabled])

  useEffect(() => {
    if (!enabled || !visible || !agentName || done.current) return
    const set = (state: PendingQuestionState) => setHeld({ agent: agentName, state })
    // A question shown before this stream opened (the tab was hidden) is not
    // known to be pending still.
    setHeld((h) => (h.state.status === 'pending' ? { agent: agentName, state: NONE } : h))
    const stop = (s: PendingQuestionState): LoopDecision => {
      done.current = true
      set(s)
      return { kind: 'stop' }
    }
    const retry = (delayMs: number): LoopDecision => {
      set(UNAVAILABLE)
      return { kind: 'retry', delayMs }
    }
    return startSubagentLoop<PendingQuestionStreamLine>({
      open: (signal) => api.openPendingQuestionStream(agentName, signal),
      onLine: (line) => {
        if (line.type === 'snapshot') {
          const question = parsePendingQuestion(line)
          set(question ? { status: 'pending', question } : NONE)
        } else if (line.type === 'error') {
          // A read failed: what was shown may no longer hold. The stream
          // stays open and sends a snapshot on its next good read.
          set(UNAVAILABLE)
        }
        // A heartbeat changes nothing.
      },
      onUnsupported: () => void stop(UNSUPPORTED),
      onEnd: (line) => {
        switch (line.reason) {
          case 'max_duration':
            // Reconnects at once; nothing is shown until its first snapshot.
            set(NONE)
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
        // A failed or timed-out read: show nothing and retry with backoff.
        if (err.status >= 500 || err.status === 408 || err.status === 429) {
          set(UNAVAILABLE)
          return { kind: 'backoff' }
        }
        // 401/403 (no transcript access), 404 (no such agent, or a control
        // plane without this route) and anything else: show nothing, stop.
        return stop(UNAVAILABLE)
      },
      // The connection dropped or went quiet (a network failure included).
      onDrop: () => set(UNAVAILABLE),
    })
  }, [api, agentName, enabled, visible])

  // Held state is for the agent it was read for; until the effects above have
  // run for a new agent (or a stopped one), there is nothing to report.
  return enabled && held.agent === agentName ? held.state : NONE
}

/**
 * Sends an answer to the agent's pending question (MAT-260) and resolves to
 * what became of it. It never rejects: every failure is an outcome the card
 * can say. Nothing is retried and nothing is cached: an answer is typed into
 * the agent's terminal once.
 */
export function useAnswerPendingQuestion(agentName: string): (body: PendingQuestionAnswerRequest) => Promise<PendingAnswerOutcome> {
  const cluster = useCluster()
  const api = useMemo(() => createApiClient(cluster), [cluster.id, cluster.baseURL, cluster.apiKey])
  return useCallback(
    async (body: PendingQuestionAnswerRequest) => {
      try {
        return pendingAnswerSucceeded(await api.answerPendingQuestion(agentName, body))
      } catch (err) {
        return pendingAnswerFailed(err)
      }
    },
    [api, agentName],
  )
}
