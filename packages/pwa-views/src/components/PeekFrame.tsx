import type { ReactNode } from 'react'
import { Card } from './Card'

// The shared frame for read-only peeks (Terminal peek, Subagent peek): a small
// uppercase label, optional header content, a status badge and the body.
export function PeekFrame({
  label,
  header,
  badge,
  actions,
  children,
}: {
  /** Small uppercase label, e.g. "Terminal peek". */
  label: string
  /** Inline header content after the label (a selector, a title). */
  header?: ReactNode
  badge?: ReactNode
  /** Right-aligned header controls, e.g. a close button. */
  actions?: ReactNode
  children: ReactNode
}) {
  return (
    <Card>
      <div className="mb-2 flex flex-wrap items-center gap-2">
        <span className="font-mono text-[10px] uppercase tracking-[0.2em] text-text-muted">{label}</span>
        {header}
        {badge}
        {actions && <span className="ml-auto flex items-center gap-1">{actions}</span>}
      </div>
      {children}
    </Card>
  )
}

// The green pill the peeks show beside their label. `live` adds the dot.
export function PeekBadge({ children, live = true }: { children: ReactNode; live?: boolean }) {
  return live ? (
    <span className="inline-flex items-center gap-1 rounded-md border border-success/30 bg-success-muted px-2 py-0.5 text-[10px] text-success">
      <span className="h-1.5 w-1.5 rounded-full bg-success" aria-hidden /> {children}
    </span>
  ) : (
    <span className="inline-flex items-center gap-1 rounded-md border border-border-subtle px-2 py-0.5 text-[10px] text-text-muted">
      {children}
    </span>
  )
}
