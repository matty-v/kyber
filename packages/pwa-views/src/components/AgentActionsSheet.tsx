import type { ReactNode } from 'react'
import { ChevronRight } from 'lucide-react'
import { Sheet } from './Sheet'
import { agentSignInEntry, lifecycleItemsInMore, sessionInputAvailable, sessionItemsInMore } from '../lib/design/agent-actions'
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
  onOpenSecrets: () => void
  onOpenConsole: () => void
}

function Row({ children, danger = false, onClick }: { children: ReactNode; danger?: boolean; onClick: () => void }) {
  return (
    <li>
      <button
        type="button"
        onClick={onClick}
        className={`flex min-h-[48px] w-full items-center gap-3 rounded-lg px-3 py-2 text-left text-sm font-medium transition-colors focus-visible:outline-none focus-visible:ring-2 focus-visible:ring-accent-ring ${
          danger ? 'text-danger hover:bg-danger-muted' : 'text-text-primary hover:bg-surface-overlay'
        }`}
      >
        <span className="min-w-0 flex-1">{children}</span>
        {!danger && <ChevronRight aria-hidden className="h-4 w-4 shrink-0 text-text-muted" />}
      </button>
    </li>
  )
}

/**
 * The phone screen's short list of actions. Every row follows the rules the
 * full console's header follows (phase rules and runtime capabilities in
 * lib/design/agent-actions); a row that would do nothing is not shown.
 * Everything else lives in the full console.
 */
export function AgentActionsSheet({ open, agent, onClose, onAction, onInterrupt, onOpenSecrets, onOpenConsole }: Props) {
  const lifecycle = lifecycleItemsInMore(agent.phase)
  const session = sessionItemsInMore(agent.phase, agent.runtimeCapabilities)
  const signIn = agentSignInEntry(agent)
  const canInterrupt = Boolean(onInterrupt) && sessionInputAvailable(agent.phase, agent.runtimeCapabilities)
  // Out of NeedsAuth "Restart pod" has to fire /start (kyber#26).
  const restartPod: AgentSheetAction | null = lifecycle.includes('restart') ? 'restart' : lifecycle.includes('retry-startup') ? 'retry-startup' : null

  return (
    <Sheet open={open} title={`Actions for ${agent.id}`} onClose={onClose}>
      <ul className="-mx-1 space-y-1">
        {/* First: the one row an operator reaches for in a hurry. */}
        {canInterrupt && <Row onClick={() => onInterrupt?.()}>Interrupt current turn</Row>}
        {lifecycle.includes('start') && <Row onClick={() => onAction('start')}>Start</Row>}
        {signIn && !signIn.paused && (
          <Row onClick={() => onAction('sign-in')}>{signIn.apiKey ? 'Update API key' : 'Sign in again'}</Row>
        )}
        <Row onClick={onOpenSecrets}>Secrets</Row>
        {session.includes('restart-session') && <Row onClick={() => onAction('restart-session')}>Restart session</Row>}
        <Row onClick={onOpenConsole}>
          Full console <span className="font-normal text-text-muted">— everything else</span>
        </Row>
      </ul>
      {restartPod && (
        <ul className="-mx-1 mt-2 border-t border-border-subtle pt-2">
          <Row danger onClick={() => onAction(restartPod)}>Restart pod</Row>
        </ul>
      )}
    </Sheet>
  )
}
