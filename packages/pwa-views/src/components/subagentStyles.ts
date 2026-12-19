// Shared wording and styling for the live subagent list and peek (MAT-231).
import type { SubagentState } from '../lib/types'
import { OUTCOME_CLASS } from './SubagentBlock'

// Outcome styling matches the history block, so a failed or stopped subagent
// looks the same live and in history. Every state also has a text label, so
// colour is never the only signal.
export const SUBAGENT_STATE_CLASS: Record<SubagentState, string> = {
  running: 'font-medium text-text-primary',
  done: OUTCOME_CLASS.done,
  failed: OUTCOME_CLASS.failed,
  stopped: OUTCOME_CLASS.stopped,
  interrupted: OUTCOME_CLASS.stopped,
  ended: OUTCOME_CLASS.unknown,
}

export const SUBAGENT_STATUS_LINES = {
  unsupported: 'This runtime does not report subagents.',
  forbidden: "You need transcript access to see this agent's subagents.",
  notRunning: 'Agent is not running.',
  restarting: 'The agent restarted. Reconnecting.',
  unavailable: 'Live subagent view is unavailable for this agent right now.',
  streamLimit: "Too many viewers are watching this agent's subagents. Retrying.",
  notFound: 'Agent not found.',
  interrupted: 'Live updates interrupted, retrying',
} as const
