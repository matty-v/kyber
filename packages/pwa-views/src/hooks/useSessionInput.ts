// Sending an agent a message, interrupting its turn and pressing one key in
// its terminal. Like answering a question (useAnswerPendingQuestion), none
// rejects: every failure is an
// outcome the page can say in plain words. Nothing is retried and nothing is
// cached: the keys are typed into the agent's terminal once.

import { useCallback, useMemo } from 'react'
import { createApiClient } from '../lib/api'
import { useCluster } from '../lib/cluster-context'
import { sessionInputFailed, sessionInputSucceeded, type SessionInputOutcome } from '../lib/sessionInput'
import type { AgentTerminalKey } from '../lib/types'

/** Sends `text` to the agent as a new prompt and resolves to what became of it. */
export function useSendAgentMessage(agentName: string): (text: string) => Promise<SessionInputOutcome> {
  const cluster = useCluster()
  const api = useMemo(() => createApiClient(cluster), [cluster.id, cluster.baseURL, cluster.apiKey])
  return useCallback(
    async (text: string) => {
      try {
        await api.sendAgentMessage(agentName, text)
        return sessionInputSucceeded()
      } catch (err) {
        return sessionInputFailed(err, agentName, 'message')
      }
    },
    [api, agentName],
  )
}

/** Interrupts the turn the agent is working on and resolves to what became of it. */
export function useInterruptAgent(agentName: string): () => Promise<SessionInputOutcome> {
  const cluster = useCluster()
  const api = useMemo(() => createApiClient(cluster), [cluster.id, cluster.baseURL, cluster.apiKey])
  return useCallback(async () => {
    try {
      await api.interruptAgent(agentName)
      return sessionInputSucceeded()
    } catch (err) {
      return sessionInputFailed(err, agentName, 'interrupt')
    }
  }, [api, agentName])
}

/** Presses one key in the agent's terminal and resolves to what became of it. */
export function useSendAgentKey(agentName: string): (key: AgentTerminalKey) => Promise<SessionInputOutcome> {
  const cluster = useCluster()
  const api = useMemo(() => createApiClient(cluster), [cluster.id, cluster.baseURL, cluster.apiKey])
  return useCallback(
    async (key: AgentTerminalKey) => {
      try {
        await api.sendAgentKey(agentName, key)
        return sessionInputSucceeded()
      } catch (err) {
        return sessionInputFailed(err, agentName, 'key')
      }
    },
    [api, agentName],
  )
}
