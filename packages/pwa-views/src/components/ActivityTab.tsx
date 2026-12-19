// Activity tab for AgentDetail — read-only observation surface: the live
// native subagent list (MAT-231) above the structured, multi-session
// conversation history. Refresh and Export live in the history header
// (AgentHistory).

import { useAgent } from '../hooks/useAPI'
import { AgentHistory } from './AgentHistory'
import { SubagentLiveList } from './SubagentLiveList'

interface Props {
  agentName: string
}

export function ActivityTab({ agentName }: Props) {
  // Shares AgentDetail's cached agent query; no extra request.
  const { data: agent } = useAgent(agentName)
  return (
    <div className="space-y-4">
      <SubagentLiveList agentName={agentName} agent={agent} />
      <AgentHistory agentName={agentName} />
    </div>
  )
}
