import type { ReactNode } from 'react'
import { ChevronRight, KeyRound, Lock, OctagonX, PanelsTopLeft, Play, RotateCcw, type LucideIcon } from 'lucide-react'
import { Sheet } from './Sheet'
import { TerminalKeys } from './TerminalKeys'
import { agentSignInEntry, lifecycleItemsInMore, sessionInputAvailable, sessionItemsInMore, sessionKeysAvailable } from '../lib/design/agent-actions'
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

const FOCUS = 'focus-visible:outline-none focus-visible:ring-2 focus-visible:ring-accent-ring'

/**
 * A row that DOES something to the agent: a filled button, no chevron. It
 * looks unlike a Link row so the operator can tell a tap that acts from a tap
 * that opens a screen.
 */
function Action({ icon: Icon, children, danger = false, onClick }: { icon: LucideIcon; children: ReactNode; danger?: boolean; onClick: () => void }) {
  return (
    <li>
      <button
        type="button"
        data-kind="action"
        onClick={onClick}
        className={`flex min-h-[48px] w-full items-center gap-3 rounded-lg border px-3 py-2 text-left text-sm font-semibold transition-colors ${FOCUS} ${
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

/** A row that OPENS another screen: flat, with a chevron. */
function Link({ icon: Icon, children, onClick }: { icon: LucideIcon; children: ReactNode; onClick: () => void }) {
  return (
    <li>
      <button
        type="button"
        data-kind="link"
        onClick={onClick}
        className={`flex min-h-[48px] w-full items-center gap-3 rounded-lg px-3 py-2 text-left text-sm font-medium text-text-primary transition-colors hover:bg-surface-overlay ${FOCUS}`}
      >
        <Icon aria-hidden className="h-4 w-4 shrink-0 text-text-muted" />
        <span className="min-w-0 flex-1">{children}</span>
        <ChevronRight aria-hidden className="h-4 w-4 shrink-0 text-text-muted" />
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
  const canPressKeys = sessionKeysAvailable(agent.phase, agent.runtimeCapabilities)
  // Out of NeedsAuth "Restart pod" has to fire /start (kyber#26).
  const restartPod: AgentSheetAction | null = lifecycle.includes('restart') ? 'restart' : lifecycle.includes('retry-startup') ? 'retry-startup' : null

  return (
    <Sheet open={open} title={`Actions for ${agent.id}`} onClose={onClose}>
      {/* Actions first (they do something), then links (they open a screen). */}
      {(canInterrupt || lifecycle.includes('start') || session.includes('restart-session')) && (
        <ul className="space-y-2">
          {/* First: the one row an operator reaches for in a hurry. */}
          {canInterrupt && <Action icon={OctagonX} onClick={() => onInterrupt?.()}>Interrupt</Action>}
          {lifecycle.includes('start') && <Action icon={Play} onClick={() => onAction('start')}>Start</Action>}
          {session.includes('restart-session') && <Action icon={RotateCcw} onClick={() => onAction('restart-session')}>Restart session</Action>}
        </ul>
      )}
      <ul className="-mx-1 mt-3 space-y-1 border-t border-border-subtle pt-2">
        {signIn && !signIn.paused && (
          <Link icon={KeyRound} onClick={() => onAction('sign-in')}>{signIn.apiKey ? 'Update API key' : 'Sign in again'}</Link>
        )}
        <Link icon={Lock} onClick={onOpenSecrets}>Secrets</Link>
        <Link icon={PanelsTopLeft} onClick={onOpenConsole}>
          Full console <span className="font-normal text-text-muted">— everything else</span>
        </Link>
      </ul>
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
