import { ChevronDown } from 'lucide-react'

/**
 * The model an agent is on, as a chip in its header. Pressing it opens the
 * model sheet.
 */
export function ModelChip({ label, onClick, className = '' }: { label: string; onClick: () => void; className?: string }) {
  return (
    <button
      type="button"
      data-testid="model-chip"
      aria-label={`Model: ${label}. Change model`}
      onClick={onClick}
      className={`inline-flex min-h-[36px] min-w-0 max-w-[9.5rem] shrink-0 items-center gap-1 rounded-full border border-border-default bg-surface-overlay px-2.5 py-1 text-xs font-medium text-text-primary transition-colors hover:bg-border-default focus-visible:outline-none focus-visible:ring-2 focus-visible:ring-accent-ring sm:min-h-[28px] sm:max-w-[14rem] ${className}`}
    >
      <span className="truncate">{label}</span>
      <ChevronDown aria-hidden className="h-3.5 w-3.5 shrink-0 text-text-muted" />
    </button>
  )
}
