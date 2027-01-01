import { NEEDS_INPUT_LABEL, backgroundSummary, projectWork, workReasons } from './activity'
import { agentSignInEntry } from './design/agent-actions'
import type { Agent, AgentPhase } from './types'

/**
 * The one status an agent is shown with on its own screen. Every id has its
 * own tint, label and motion (AgentStatusCard), so none is told apart by
 * colour alone.
 *
 * - working / background / waiting / idle: what a running agent reports.
 * - running: it is running, and what it is doing is not known (an older
 *   runtime, a stale or invalid report, or a stop already asked for).
 * - signin / starting / stopped / failed: the lifecycle phase.
 */
export const AGENT_STATUS_IDS = ['working', 'background', 'waiting', 'idle', 'running', 'signin', 'starting', 'stopped', 'failed'] as const
export type AgentStatusId = typeof AGENT_STATUS_IDS[number]

export interface AgentStatusView {
  id: AgentStatusId
  /** One to three words. */
  label: string
  /** One more line for the details sheet: what runs in the background, or why the activity is unknown. */
  detail?: string
  /** The status is not to be trusted as it stands: shown in the warning colour. */
  warn?: boolean
}

/** A running agent whose activity report is stale, invalid or incomplete. */
export const NO_REPORT_LABEL = 'No activity report'
const QUIET_REASONS = ['legacy_reporting', 'observation_unanchored']

const PHASES: Record<Exclude<AgentPhase, 'Running' | 'NeedsAuth'>, AgentStatusView> = {
  // A new agent the controller has not written a phase for yet.
  '': { id: 'starting', label: 'Creating' },
  Creating: { id: 'starting', label: 'Creating' },
  Starting: { id: 'starting', label: 'Starting' },
  Restarting: { id: 'starting', label: 'Restarting' },
  WaitingForMachine: { id: 'starting', label: 'Waiting for machine' },
  Stopping: { id: 'stopped', label: 'Stopping' },
  Draining: { id: 'stopped', label: 'Draining' },
  Stopped: { id: 'stopped', label: 'Stopped' },
  Deleted: { id: 'stopped', label: 'Deleted' },
  Failed: { id: 'failed', label: 'Failed' },
  MemoryExhausted: { id: 'failed', label: 'Memory exhausted' },
  DiskExhausted: { id: 'failed', label: 'Disk exhausted' },
  BrokenRuntime: { id: 'failed', label: 'Broken runtime' },
}

/**
 * Folds everything the agent page knows into one status. Pure: the same
 * agent, override and clock give the same answer.
 *
 * `waitingOnOperator` is the question card's own read (a question or prompt
 * is on screen) and comes first, as it does for the state pill: a prompt the
 * harness drew itself never reaches the activity report.
 */
export function agentStatus(agent: Agent, { waitingOnOperator = false, now }: { waitingOnOperator?: boolean; now?: number } = {}): AgentStatusView {
  if (waitingOnOperator) return { id: 'waiting', label: NEEDS_INPUT_LABEL }
  if (agent.phase === 'NeedsAuth') return { id: 'signin', label: agentSignInEntry(agent)?.apiKey ? 'Needs API key' : 'Needs sign-in' }
  if (agent.phase !== 'Running') return PHASES[agent.phase] ?? { id: 'stopped', label: String(agent.phase) }

  const work = projectWork(agent, now)
  if (work.needsInput) return { id: 'waiting', label: NEEDS_INPUT_LABEL }
  switch (work.state) {
    case 'working':
      return { id: 'working', label: 'Working' }
    case 'background':
      return { id: 'background', label: 'Background work', detail: backgroundSummary(work) }
    case 'waiting':
      return { id: 'idle', label: 'Idle' }
    case 'unavailable':
      // A runtime that never reports, or a report not yet verified, is
      // plainly Running. A report that went stale, invalid or incomplete is
      // said so: the agent may be fine, but the console cannot tell.
      return QUIET_REASONS.includes(work.reason ?? '')
        ? { id: 'running', label: 'Running', detail: workReasons[work.reason ?? ''] }
        : { id: 'running', label: NO_REPORT_LABEL, detail: workReasons[work.reason ?? ''], warn: true }
    default:
      // Left out of activity: a stop was asked for, or the server excluded it.
      return { id: 'running', label: 'Running' }
  }
}
