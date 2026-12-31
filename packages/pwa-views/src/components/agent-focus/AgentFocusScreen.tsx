import type { ReactNode } from 'react'
import { ArrowLeft } from 'lucide-react'
import { AgentActivityBadge } from '../AgentActivityBadge'
import { AgentAvatar } from '../AgentAvatar'
import { StatusBadge } from '../StatusBadge'
import { activityEligible } from '../../lib/activity'
import { AGENT_MESSAGE_BOX_PX } from '../../lib/sessionInput'
import type { Agent } from '../../lib/types'

// Space the phone screen needs around the terminal, in CSS pixels: the page
// padding, the header row, the terminal's own toolbar, the message box, the
// Actions button and some slack for the goal line. With the app shell shown,
// its top bar and bottom tabs come on top. The message box is counted at its
// empty height (AGENT_MESSAGE_BOX_PX) whether or not this agent has one: the
// height is measured once at mount, before the agent is known.
const RESERVED_BARE = 262 + AGENT_MESSAGE_BOX_PX
const RESERVED_WITH_SHELL = 390 + AGENT_MESSAGE_BOX_PX
const MIN_TERMINAL = 200
const MAX_TERMINAL = 720

/**
 * The terminal's height on the phone screen. The caller computes it ONCE at
 * mount and never again: every terminal size change is sent to the agent's
 * real tmux window, so a height that followed the question card, the keyboard
 * or the browser's URL bar would reflow the agent's own screen.
 */
export function focusTerminalHeight(viewportHeight: number, chromeless: boolean): number {
  const room = viewportHeight - (chromeless ? RESERVED_BARE : RESERVED_WITH_SHELL)
  return Math.max(MIN_TERMINAL, Math.min(MAX_TERMINAL, Math.round(room)))
}

/**
 * One agent on a phone: who it is and what it is doing, its live terminal,
 * and one thing to press. Presentation only; AgentDetail owns every piece of
 * state and hands in the parts.
 */
export function AgentFocusScreen({
  agent,
  onBack,
  modelChip,
  notices,
  terminal,
  dock,
  waitingOnOperator = false,
}: {
  agent: Agent
  /** Absent when the console was opened from Telegram: there is no list to go back to. */
  onBack?: () => void
  modelChip?: ReactNode
  /** Why the agent is blocked: scheduling failure, sign-in cards, mismatch cards. */
  notices?: ReactNode
  terminal: ReactNode
  /** The question card while the agent is asking, else the message box and the Actions button. */
  dock: ReactNode
  /** The dock is showing a question or prompt: the pill says "Waiting on you". */
  waitingOnOperator?: boolean
}) {
  return (
    <div data-testid="agent-focus" className="flex min-w-0 flex-col gap-4">
      <div className="flex min-w-0 flex-col gap-3">
      <div className="flex min-w-0 items-center gap-3">
          {onBack && (
            <button
              type="button"
              aria-label="Back to agents"
              onClick={onBack}
              className="-ml-2 flex h-9 w-9 shrink-0 items-center justify-center rounded-lg text-text-secondary transition-colors hover:bg-surface-overlay hover:text-text-primary focus-visible:outline-none focus-visible:ring-2 focus-visible:ring-accent-ring"
            >
              <ArrowLeft className="h-5 w-5" />
            </button>
          )}
          <AgentAvatar name={agent.id} alias={agent.profile?.alias} avatarUrl={agent.profile?.avatarUrl} size="md" />
          <h1 className="min-w-0 flex-1 truncate text-lg font-bold leading-tight text-text-primary">{agent.id}</h1>
          {modelChip && <span className="flex shrink-0">{modelChip}</span>}
        </div>
        <div className="flex min-w-0 items-center">{waitingOnOperator || activityEligible(agent) ? <AgentActivityBadge agent={agent} waitingOnOperator={waitingOnOperator} /> : <StatusBadge phase={agent.phase} className="shrink-0" />}</div>
      </div>
      {notices}
      {terminal}
      {/* Pinned to the bottom of the screen and drawn over the terminal's last
          lines, so a question is in reach without scrolling. The terminal
          keeps its height: resizing it would resize the agent's real window. */}
      <div
        data-testid="agent-focus-dock"
        className={`sticky z-10 -mx-4 space-y-2 bg-surface-base px-4 pb-[calc(env(safe-area-inset-bottom)+0.5rem)] pt-2 ${onBack ? 'bottom-[calc(4rem+env(safe-area-inset-bottom))]' : 'bottom-0'}`}
      >
        {dock}
      </div>
    </div>
  )
}
