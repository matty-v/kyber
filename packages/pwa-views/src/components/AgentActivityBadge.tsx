import type { Agent } from '../lib/types'
import { NEEDS_INPUT_LABEL, projectWork, workLabel, workReasons } from '../lib/activity'
import { useActivityClock } from '../hooks/useActivityClock'

export interface AgentActivityBadgeProps {
  agent: Agent
  showDot?: boolean
  /**
   * The page is showing a question or a prompt this agent is waiting on (the
   * question card's own read): the pill says "Waiting on you" whatever the
   * activity report says. A prompt the harness drew itself never reaches that
   * report, which goes on saying Working.
   */
  waitingOnOperator?: boolean
}

export function AgentActivityBadge({ agent, showDot = true, waitingOnOperator = false }: AgentActivityBadgeProps) {
  const now = useActivityClock()
  const projected = projectWork(agent, now)
  if (projected.state === 'excluded' && !waitingOnOperator) return null
  const work = waitingOnOperator ? { ...projected, needsInput: true } : projected
  const text = waitingOnOperator ? NEEDS_INPUT_LABEL : workLabel(work)
  const color = work.needsInput ? 'text-warn' : work.state === 'working' ? 'text-success' : work.state === 'background' ? 'text-info' : work.state === 'unavailable' ? 'text-warn' : 'text-text-secondary'
  return <span data-testid="agent-activity-badge" data-state={work.state} data-needs-input={work.needsInput || undefined} title={work.state === 'unavailable' && !waitingOnOperator ? workReasons[work.reason ?? ''] : undefined} className={`inline-flex items-center gap-1.5 whitespace-nowrap rounded-full bg-surface-overlay px-2 py-0.5 text-xs font-medium ${color}`}>
    {showDot && <span aria-hidden className="inline-block h-1.5 w-1.5 rounded-full bg-current" />}{text}
  </span>
}
