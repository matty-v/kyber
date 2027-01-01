import { ChevronRight } from 'lucide-react'
import { AgentAvatar } from '../AgentAvatar'
import type { AgentStatusId, AgentStatusView } from '../../lib/agentStatus'
import type { Agent } from '../../lib/types'

/** How the card moves: a light crossing it, a tint fading in and out, an edge pulsing, or not at all. */
export type AgentStatusMotion = 'drift' | 'drift-fast' | 'breathe' | 'pulse' | 'none'

interface Look {
  /** Border and the two ends of the card's tint. */
  card: string
  /** The status word and its dot. */
  text: string
  motion: AgentStatusMotion
  /** The avatar and the name step back: nothing is running. */
  dim?: boolean
}

// A status is never told apart by colour alone: each has its own label, and
// the ones that mean "something is happening" or "you are needed" move.
const LOOK: Record<AgentStatusId, Look> = {
  working: { card: 'border-success/40 from-success/15 to-success/5', text: 'text-success', motion: 'drift' },
  background: { card: 'border-info/40 from-info/15 to-info/5', text: 'text-info', motion: 'breathe' },
  waiting: { card: 'border-warn/40 from-warn/15 to-warn/5', text: 'text-warn', motion: 'pulse' },
  idle: { card: 'border-border-default from-surface-overlay to-surface-raised', text: 'text-text-secondary', motion: 'none' },
  running: { card: 'border-border-default from-surface-overlay to-surface-raised', text: 'text-text-secondary', motion: 'none' },
  signin: { card: 'border-danger/70 from-danger/15 to-danger/5', text: 'text-danger', motion: 'none' },
  starting: { card: 'border-accent/40 from-accent/15 to-accent/5', text: 'text-accent', motion: 'drift-fast' },
  stopped: { card: 'border-border-subtle from-surface-raised to-surface-raised', text: 'text-text-muted', motion: 'none', dim: true },
  failed: { card: 'border-danger/40 from-danger/10 to-surface-raised', text: 'text-danger', motion: 'none', dim: true },
}

// The one overlay that moves, on transform or opacity only. Under reduced
// motion (`motion-safe:` here, and the global rule in index.css) the light and
// the breathing tint are simply absent and the edge stays on, still.
const OVERLAY: Record<Exclude<AgentStatusMotion, 'none'>, string> = {
  drift: 'bg-linear-to-r from-transparent from-30% via-success/20 to-transparent to-70% opacity-0 motion-safe:opacity-100 motion-safe:animate-status-drift',
  'drift-fast': 'bg-linear-to-r from-transparent from-30% via-accent/20 to-transparent to-70% opacity-0 motion-safe:opacity-100 motion-safe:animate-status-drift-fast',
  breathe: 'bg-info/15 opacity-0 motion-safe:animate-status-breathe',
  pulse: 'ring-2 ring-inset ring-warn motion-safe:animate-status-breathe-fast',
}

/** The status's border and tint, for a `border bg-linear-to-r` box. */
export function agentStatusTint(id: AgentStatusId): string {
  return LOOK[id].card
}

/** The status word with its dot, in the status's colour. */
export function AgentStatusLabel({ status, className = '', unseen = false }: { status: AgentStatusView; className?: string; unseen?: boolean }) {
  const look = LOOK[status.id]
  return (
    <span data-testid="agent-status-label" data-status={status.id} data-warn={status.warn ? 'true' : undefined} className={`flex items-center gap-1.5 whitespace-nowrap font-semibold ${status.warn ? 'text-warn' : look.text} ${unseen ? 'sr-only' : ''} ${className}`}>
      {/* unseen: the card says the status by its tint and motion alone, with
          no dot and no word; the word stays for screen readers and is shown,
          with its dot, in the details sheet. */}
      {!unseen && <span aria-hidden data-testid="agent-status-dot" className={`h-2 w-2 shrink-0 rounded-full bg-current ${look.motion === 'pulse' ? 'motion-safe:animate-status-breathe-fast' : ''}`} />}
      {unseen ? <span className="sr-only">{status.label}</span> : status.label}
    </span>
  )
}

/**
 * Who the agent is and what it is doing, as one button at the top of the
 * phone screen: avatar, name, model, status and the current goal on one line.
 * Pressing it opens the agent's details. Presentation only: the status comes
 * from `agentStatus()`.
 */
export function AgentStatusCard({
  agent,
  status,
  modelLabel,
  onOpen,
}: {
  agent: Agent
  status: AgentStatusView
  modelLabel: string
  onOpen: () => void
}) {
  const look = LOOK[status.id]
  const goal = agent.goal?.summary
  const dim = look.dim ? 'opacity-60' : ''
  return (
    <button
      type="button"
      data-testid="agent-status-card"
      data-status={status.id}
      data-motion={look.motion}
      aria-haspopup="dialog"
      onClick={onOpen}
      className={`relative flex min-h-16 w-full min-w-0 items-center gap-3 overflow-hidden rounded-2xl border bg-linear-to-r px-3 py-2.5 text-left transition-[scale,border-color] duration-100 active:scale-[0.98] focus-visible:outline-none focus-visible:ring-2 focus-visible:ring-accent-ring ${look.card}`}
    >
      {look.motion !== 'none' && (
        <span aria-hidden data-testid="agent-status-motion" className={`pointer-events-none absolute inset-0 rounded-[inherit] ${OVERLAY[look.motion]}`} />
      )}
      <AgentAvatar name={agent.id} alias={agent.profile?.alias} avatarUrl={agent.profile?.avatarUrl} size="md" className={`relative ${dim}`} />
      <span className="relative min-w-0 flex-1">
        <span className="flex min-w-0 items-center gap-2">
          <span className={`min-w-[3ch] truncate text-[17px] font-bold leading-6 text-text-primary ${dim}`}>{agent.id}</span>
          {/* The model is always readable in full: on a narrow card the name
              gives way, never the model. */}
          <span data-testid="agent-status-model" className="shrink-0 whitespace-nowrap rounded-md border border-border-default px-1.5 text-xs leading-5 text-text-secondary">{modelLabel}</span>
          <AgentStatusLabel status={status} unseen />
        </span>
        <span
          data-testid="agent-goal"
          title={goal}
          className={`block truncate text-[13px] leading-5 ${goal && agent.goal?.source !== 'platform' ? 'text-text-secondary' : 'text-text-muted'}`}
        >
          {goal || 'No current goal'}
        </span>
      </span>
      <ChevronRight aria-hidden className="relative h-4 w-4 shrink-0 text-text-muted" />
      <span className="sr-only">Open agent details</span>
    </button>
  )
}
