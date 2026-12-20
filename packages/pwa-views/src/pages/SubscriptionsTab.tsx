import { Skeleton } from '../components/Skeleton'
import { useSubscriptionLimits } from '../hooks/useAPI'
import { useActivityClock } from '../hooks/useActivityClock'
import type { Subscription, SubscriptionLimit, SubscriptionProvider } from '../lib/types'

// Settings → Subscriptions (MAT-237): one card per provider account showing
// how full each of its limits is and when it resets.

const PROVIDER_NAMES: Record<SubscriptionProvider, string> = {
  anthropic: 'Claude',
  openai: 'Codex',
}

// A reading older than this is shown in the warning colour: pollers report
// every few minutes, so half an hour of silence means the numbers are old.
const OLD_READING_MS = 30 * 60_000

export type LimitState = 'ok' | 'warn' | 'danger' | 'stale'

const FILL_CLASS: Record<LimitState, string> = {
  ok: 'bg-accent',
  warn: 'bg-warn',
  danger: 'bg-danger',
  stale: 'bg-border-strong',
}

export function limitName(limit: SubscriptionLimit): string {
  if (limit.kind === 'session') return limit.scope ? `Session · ${limit.scope}` : 'Session'
  if (limit.kind === 'weekly') return limit.scope ? `Weekly · ${limit.scope}` : 'Weekly'
  return limit.scope || 'Other'
}

export function limitState(limit: SubscriptionLimit): LimitState {
  if (limit.stale) return 'stale'
  if (limit.percentUsed >= 100) return 'danger'
  if (limit.percentUsed >= 80) return 'warn'
  return 'ok'
}

// "3:10 pm" when the reset is today, "Thu 9:00 am" otherwise, in the viewer's
// locale and time zone. Empty for a missing or unparseable time.
export function formatReset(resetsAt: string | undefined, now: Date): string {
  if (!resetsAt) return ''
  const at = new Date(resetsAt)
  if (Number.isNaN(at.getTime())) return ''
  const time = at
    .toLocaleTimeString(undefined, { hour: 'numeric', minute: '2-digit' })
    .replace(/\u202f/g, ' ')
    .toLowerCase()
  if (at.toDateString() === now.toDateString()) return time
  return `${at.toLocaleDateString(undefined, { weekday: 'short' })} ${time}`
}

export function formatAge(ageMs: number): string {
  const minutes = Math.floor(ageMs / 60_000)
  if (minutes < 1) return 'now'
  if (minutes < 60) return `${minutes}m ago`
  const hours = Math.floor(minutes / 60)
  if (hours < 24) return `${hours}h ago`
  return `${Math.floor(hours / 24)}d ago`
}

function LimitRow({ limit, now }: { limit: SubscriptionLimit; now: Date }) {
  const name = limitName(limit)
  const state = limitState(limit)
  const percent = Math.round(limit.percentUsed)
  const reset = formatReset(limit.resetsAt, now)
  const stale = state === 'stale'
  return (
    <div className="flex flex-col gap-1.5">
      <div className="flex items-baseline gap-2.5">
        <span className="min-w-0 wrap-anywhere text-[13px] text-text-secondary">{name}</span>
        {reset && <span className="ml-auto shrink-0 text-xs text-text-muted">resets {reset}</span>}
        <span className={`min-w-[3.2em] shrink-0 text-right font-mono text-[15px] font-medium tabular-nums ${reset ? '' : 'ml-auto'} ${stale ? 'text-text-muted' : 'text-text-primary'}`}>
          {percent}%
        </span>
      </div>
      <div
        role="img"
        aria-label={`${name} ${percent} percent used${stale ? ', out of date' : ''}`}
        className="h-2 overflow-hidden rounded-full bg-surface-overlay"
      >
        <div
          data-state={state}
          className={`h-full rounded-full ${FILL_CLASS[state]}`}
          style={{ width: `${Math.min(100, Math.max(0, limit.percentUsed))}%` }}
        />
      </div>
    </div>
  )
}

function SubscriptionCard({ subscription, now }: { subscription: Subscription; now: Date }) {
  const observedAt = new Date(subscription.observedAt)
  const ageMs = now.getTime() - observedAt.getTime()
  const hasAge = !Number.isNaN(ageMs)
  return (
    <section className="flex min-w-0 flex-col gap-3 rounded-xl border border-border-subtle bg-surface-sunken p-4">
      <div>
        <div className="flex items-center justify-between gap-2">
          <h2 className="text-sm font-semibold text-text-primary">
            {PROVIDER_NAMES[subscription.provider] ?? subscription.provider}
          </h2>
          {subscription.account.plan && (
            <span className="rounded-full border border-border-default px-2 py-0.5 text-[11px] text-text-secondary">
              {subscription.account.plan}
            </span>
          )}
        </div>
        <p className="mt-1.5 wrap-anywhere font-mono text-xs text-text-secondary">{subscription.account.email}</p>
      </div>
      {subscription.limits.map((limit, i) => (
        <LimitRow key={`${limit.kind}:${limit.scope ?? ''}:${i}`} limit={limit} now={now} />
      ))}
      <div className="flex justify-between gap-2 border-t border-border-subtle pt-2.5 text-xs text-text-muted">
        <span className="min-w-0 wrap-anywhere">{subscription.agents.join(', ')}</span>
        {hasAge && (
          <time
            dateTime={subscription.observedAt}
            title={observedAt.toLocaleString()}
            className={`shrink-0 ${ageMs > OLD_READING_MS ? 'text-warn' : ''}`}
          >
            {formatAge(ageMs)}
          </time>
        )}
      </div>
    </section>
  )
}

const GRID_CLASS = 'grid grid-cols-[repeat(auto-fit,minmax(min(260px,100%),1fr))] gap-3'

export function SubscriptionsTab() {
  const { data, isLoading, isError } = useSubscriptionLimits()
  // Re-render on the shared clock so reading ages and "today" stay current
  // between refetches.
  useActivityClock()
  const now = new Date()

  if (isLoading) {
    return (
      <div className={GRID_CLASS}>
        {[0, 1].map((i) => (
          <Skeleton key={i} className="h-44 rounded-xl border border-border-subtle" />
        ))}
      </div>
    )
  }
  if (isError) {
    return <p className="py-1.5 text-[13px] text-text-muted">Subscription limits are unavailable right now.</p>
  }
  const subscriptions = data?.subscriptions ?? []
  if (subscriptions.length === 0) {
    return <p className="py-1.5 text-[13px] text-text-muted">No subscriptions yet.</p>
  }
  return (
    <div className={GRID_CLASS}>
      {subscriptions.map((subscription) => (
        <SubscriptionCard
          key={`${subscription.provider}:${subscription.account.email}`}
          subscription={subscription}
          now={now}
        />
      ))}
    </div>
  )
}
