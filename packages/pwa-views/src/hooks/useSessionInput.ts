// Sending an agent a message and interrupting its turn. Like answering a
// question (useAnswerPendingQuestion), neither rejects: every failure is an
// outcome the page can say in plain words. Nothing is retried and nothing is
// cached: the keys are typed into the agent's terminal once.

import { useCallback, useMemo } from 'react'
import { createApiClient } from '../lib/api'
import { useCluster } from '../lib/cluster-context'
import { sessionInputFailed, sessionInputSucceeded, type SessionInputOutcome } from '../lib/sessionInput'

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
