import type { ReactNode } from 'react'
import { KeyRound, OctagonX, Play, RotateCcw, type LucideIcon } from 'lucide-react'
import { Sheet, type SheetPullRef } from './Sheet'
import { TerminalKeys } from './TerminalKeys'
import { agentSignInEntry, lifecycleItemsInMore, sessionInputAvailable, sessionItemsInMore, sessionKeysAvailable } from '../lib/design/agent-actions'
import { hapticImpact } from '../lib/telegram'
import type { Agent } from '../lib/types'

/** What a row of the sheet asks the page to do. */
export type AgentSheetAction = 'sign-in' | 'restart-session' | 'start' | 'restart' | 'retry-startup'

interface Props {
  open: boolean
  agent: Agent
  onClose: () => void
  /** A lifecycle or session action. The page closes the sheet, then confirms. */
  onAction: (kind: AgentSheetAction) => void
  /**
   * Interrupt the turn the agent is working on. Not an `onAction` kind: those
   * are confirmed first, and this one acts at once (the page closes the sheet
   * and sends it). The row is shown only when this is given and the agent
   * takes typed input from the console.
   */
  onInterrupt?: () => void
  /** From `useSheetPull`: the Actions button can pull this sheet up. */
  pull?: SheetPullRef
}

const FOCUS = 'focus-visible:outline-none focus-visible:ring-2 focus-visible:ring-accent-ring'

/** A row that DOES something to the agent: a filled button. */
function Action({ icon: Icon, children, danger = false, onClick }: { icon: LucideIcon; children: ReactNode; danger?: boolean; onClick: () => void }) {
  return (
    <li>
      <button
        type="button"
        data-kind="action"
        onClick={() => { hapticImpact(); onClick() }}
        className={`flex min-h-[48px] w-full items-center gap-3 rounded-lg border px-3 py-2 text-left text-sm font-semibold transition-[scale,border-color,background-color] duration-100 active:scale-[0.98] ${FOCUS} ${
          danger
            ? 'border-danger/40 bg-danger-muted text-danger hover:bg-danger/20'
            : 'border-border-subtle bg-surface-overlay text-text-primary hover:border-border-strong'
        }`}
      >
        <Icon aria-hidden className="h-4 w-4 shrink-0" />
        <span className="min-w-0 flex-1">{children}</span>
      </button>
    </li>
  )
}

/**
 * The phone screen's short list of actions. Every row follows the rules the
 * full console's header follows (phase rules and runtime capabilities in
 * lib/design/agent-actions); a row that would do nothing is not shown.
 * Only things that DO something are here: what the agent is and runs with
 * (model, settings, skills, Secrets, the full console) is in its details,
 * opened from the status card (agent-focus/AgentDetailsSheet).
 */
export function AgentActionsSheet({ open, agent, onClose, onAction, onInterrupt, pull }: Props) {
  const lifecycle = lifecycleItemsInMore(agent.phase)
  const session = sessionItemsInMore(agent.phase, agent.runtimeCapabilities)
  const signIn = agentSignInEntry(agent)
  // An agent already paused for sign-in shows its sign-in card on the screen.
  const offersSignIn = signIn !== null && !signIn.paused
  const canInterrupt = Boolean(onInterrupt) && sessionInputAvailable(agent.phase, agent.runtimeCapabilities)
  const canPressKeys = sessionKeysAvailable(agent.phase, agent.runtimeCapabilities)
  // Out of NeedsAuth "Restart pod" has to fire /start (kyber#26).
  const restartPod: AgentSheetAction | null = lifecycle.includes('restart') ? 'restart' : lifecycle.includes('retry-startup') ? 'retry-startup' : null

  const hasActions = canInterrupt || lifecycle.includes('start') || session.includes('restart-session') || offersSignIn

  return (
    <Sheet open={open} title={`Actions for ${agent.id}`} onClose={onClose} pull={pull}>
      {!hasActions && !canPressKeys && !restartPod && <p className="text-sm text-text-muted">Nothing to do to {agent.id} right now.</p>}
      {hasActions && (
        <ul className="space-y-2">
          {/* First: the one row an operator reaches for in a hurry. */}
          {canInterrupt && <Action icon={OctagonX} onClick={() => onInterrupt?.()}>Interrupt</Action>}
          {lifecycle.includes('start') && <Action icon={Play} onClick={() => onAction('start')}>Start</Action>}
          {session.includes('restart-session') && <Action icon={RotateCcw} onClick={() => onAction('restart-session')}>Restart session</Action>}
          {offersSignIn && <Action icon={KeyRound} onClick={() => onAction('sign-in')}>{signIn.apiKey ? 'Update API key' : 'Sign in again'}</Action>}
        </ul>
      )}
      {/* Always in reach, even when no question was detected: single keys
          for whatever the terminal is showing. They act at once and the
          sheet stays open, so a choice can be moved to and confirmed. */}
      {canPressKeys && (
        <div data-testid="sheet-terminal-keys" className="mt-2 border-t border-border-subtle pt-3">
          <TerminalKeys agentName={agent.id} />
        </div>
      )}
      {/* Last and apart: the one action that takes the agent down. */}
      {restartPod && (
        <ul className="mt-2 border-t border-border-subtle pt-3">
          <Action icon={RotateCcw} danger onClick={() => onAction(restartPod)}>Restart pod</Action>
        </ul>
      )}
    </Sheet>
  )
}
