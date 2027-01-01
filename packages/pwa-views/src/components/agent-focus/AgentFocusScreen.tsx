import type { ReactNode } from 'react'
import { ArrowLeft } from 'lucide-react'
import { AgentStatusCard } from './AgentStatusCard'
import { useActivityClock } from '../../hooks/useActivityClock'
import { agentStatus } from '../../lib/agentStatus'
import { AGENT_MESSAGE_BOX_PX } from '../../lib/sessionInput'
import type { Agent } from '../../lib/types'

// Space the phone screen needs around the terminal, in CSS pixels, with the
// message box (AGENT_MESSAGE_BOX_PX) counted apart:
//   24  page padding above
//   66  the status card (two lines of text, its padding and border)
//   16  gap
//   31  the terminal's status row and borders (its buttons are hidden here)
//   16  gap
//   60  the dock: 8 above, the 44 px Actions button, 8 below
//   24  page padding below
//    3  slack
// With the app shell shown, its top bar and bottom tabs (128) come on top.
// The message box is counted at its empty height whether or not this agent
// has one: the height is measured once at mount, before the agent is known.
// Notices (a sign-in card, a scheduling failure) are not counted: they are
// rare, and the page scrolls while one is showing.
const RESERVED_BARE = 240 + AGENT_MESSAGE_BOX_PX
const RESERVED_WITH_SHELL = 368 + AGENT_MESSAGE_BOX_PX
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
 * One agent on a phone: who it is and what it is doing (one card, which opens
 * its details), its live terminal, and one thing to press. Presentation
 * only; AgentDetail owns every piece of state and hands in the parts.
 */
export function AgentFocusScreen({
  agent,
  onBack,
  modelLabel,
  onOpenDetails,
  notices,
  terminal,
  dock,
  waitingOnOperator = false,
}: {
  agent: Agent
  /** Absent when the console was opened from Telegram: there is no list to go back to. */
  onBack?: () => void
  /** The model the agent is on, as the card's tag. */
  modelLabel: string
  /** The card was pressed. */
  onOpenDetails: () => void
  /** Why the agent is blocked: scheduling failure, sign-in cards, mismatch cards. */
  notices?: ReactNode
  terminal: ReactNode
  /** The question card while the agent is asking, else the message box and the Actions button. */
  dock: ReactNode
  /** The dock is showing a question or prompt: the card says "Waiting on you". */
  waitingOnOperator?: boolean
}) {
  const status = agentStatus(agent, { waitingOnOperator, now: useActivityClock() })
  return (
    <div data-testid="agent-focus" className="flex min-w-0 flex-col gap-4">
      {/* The card is one button, so the page's heading sits beside it. */}
      <h1 className="sr-only">{agent.id}</h1>
      <div className="flex min-w-0 items-center gap-1">
        {onBack && (
          <button
            type="button"
            aria-label="Back to agents"
            onClick={onBack}
            className="-ml-2 flex h-11 w-11 shrink-0 items-center justify-center rounded-lg text-text-secondary transition-colors hover:bg-surface-overlay hover:text-text-primary active:bg-surface-overlay focus-visible:outline-none focus-visible:ring-2 focus-visible:ring-accent-ring"
          >
            <ArrowLeft className="h-5 w-5" />
          </button>
        )}
        <AgentStatusCard agent={agent} status={status} modelLabel={modelLabel} onOpen={onOpenDetails} />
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
