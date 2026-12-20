import { afterEach, beforeEach, describe, expect, it, vi } from 'vitest'
import { render, screen, within } from '@testing-library/react'
import type { Subscription, SubscriptionLimitsResponse } from '../lib/types'

// Hook-level mock, as in Layout.test.tsx: the page renders without a server.
const limitsQuery = vi.hoisted(() => ({
  current: { data: undefined, isLoading: false, isError: false } as {
    data: SubscriptionLimitsResponse | undefined
    isLoading: boolean
    isError: boolean
  },
}))

vi.mock('../hooks/useAPI', () => ({
  useSubscriptionLimits: () => limitsQuery.current,
}))

import { SubscriptionsTab, formatAge, formatReset, limitName } from './SubscriptionsTab'

// Local-time constructors keep the reset labels independent of the runner's
// time zone. Sunday 20 December 2026, 1:00 pm.
const NOW = new Date(2026, 11, 20, 13, 0, 0)
const today = (hour: number, minute: number) => new Date(2026, 11, 20, hour, minute).toISOString()
const thursday = new Date(2026, 11, 24, 9, 0).toISOString()
const ago = (minutes: number) => new Date(NOW.getTime() - minutes * 60_000).toISOString()

const claude: Subscription = {
  provider: 'anthropic',
  account: { email: 'matt@example.com', plan: 'Max 20x' },
  limits: [
    { kind: 'session', percentUsed: 62, resetsAt: today(15, 10), windowMinutes: 300, stale: false },
    { kind: 'weekly', percentUsed: 27, resetsAt: thursday, windowMinutes: 10080, stale: false },
    { kind: 'weekly', scope: 'Fable', percentUsed: 53, resetsAt: thursday, stale: false },
  ],
  observedAt: ago(2),
  sourceAgent: 'dave',
  agents: ['dave', 'jack'],
}

const codex: Subscription = {
  provider: 'openai',
  account: { email: 'second-account@example.com' },
  limits: [
    { kind: 'session', percentUsed: 100, resetsAt: today(13, 59), stale: false },
    { kind: 'weekly', percentUsed: 84, resetsAt: thursday, stale: false },
    { kind: 'other', scope: 'codex-spark', percentUsed: 9, stale: false },
  ],
  observedAt: ago(41),
  sourceAgent: 'r2-d2',
  agents: ['r2-d2'],
}

function show(subscriptions: Subscription[]) {
  limitsQuery.current = { data: { subscriptions }, isLoading: false, isError: false }
  return render(<SubscriptionsTab />)
}

function card(name: string) {
  const section = screen.getByRole('heading', { name }).closest('section')
  if (!section) throw new Error(`no card for ${name}`)
  return within(section)
}

function fill(scope: ReturnType<typeof within>, label: string) {
  return scope.getByRole('img', { name: label }).firstElementChild as HTMLElement
}

beforeEach(() => {
  vi.useFakeTimers()
  vi.setSystemTime(NOW)
})

afterEach(() => {
  vi.useRealTimers()
})

describe('SubscriptionsTab', () => {
  it('renders one card per subscription with provider, plan, account, agents and age', () => {
    show([claude, codex])

    const first = card('Claude')
    expect(first.getByText('Max 20x')).toBeInTheDocument()
    expect(first.getByText('matt@example.com')).toBeInTheDocument()
    expect(first.getByText('dave, jack')).toBeInTheDocument()
    expect(first.getByText('2m ago')).toBeInTheDocument()
    expect(first.getByText('62%')).toBeInTheDocument()
    expect(first.getByText('resets 3:10 pm')).toBeInTheDocument()
    expect(first.getAllByText('resets Thu 9:00 am')).toHaveLength(2)

    const second = card('Codex')
    expect(second.getByText('second-account@example.com')).toBeInTheDocument()
    expect(second.getByText('r2-d2')).toBeInTheDocument()
  })

  it('names a scoped limit after its kind and scope, and an other limit after its scope', () => {
    show([claude, codex])

    expect(card('Claude').getByText('Weekly · Fable')).toBeInTheDocument()
    expect(card('Claude').getByRole('img', { name: 'Weekly · Fable 53 percent used' })).toBeInTheDocument()
    expect(card('Codex').getByText('codex-spark')).toBeInTheDocument()
  })

  it('colours the bar by how full the limit is', () => {
    show([claude, codex])

    const ok = fill(card('Claude'), 'Session 62 percent used')
    expect(ok).toHaveAttribute('data-state', 'ok')
    expect(ok).toHaveClass('bg-accent')
    expect(ok).toHaveStyle({ width: '62%' })

    const warn = fill(card('Codex'), 'Weekly 84 percent used')
    expect(warn).toHaveAttribute('data-state', 'warn')
    expect(warn).toHaveClass('bg-warn')

    const danger = fill(card('Codex'), 'Session 100 percent used')
    expect(danger).toHaveAttribute('data-state', 'danger')
    expect(danger).toHaveClass('bg-danger')
  })

  it('switches colour exactly at 80 and 100 percent and never overfills the bar', () => {
    show([{
      ...claude,
      limits: [
        { kind: 'session', percentUsed: 79, stale: false },
        { kind: 'weekly', percentUsed: 80, stale: false },
        { kind: 'other', scope: 'credits', percentUsed: 140, stale: false },
      ],
    }])

    const scope = card('Claude')
    expect(fill(scope, 'Session 79 percent used')).toHaveAttribute('data-state', 'ok')
    expect(fill(scope, 'Weekly 80 percent used')).toHaveAttribute('data-state', 'warn')
    const over = fill(scope, 'credits 140 percent used')
    expect(over).toHaveAttribute('data-state', 'danger')
    expect(over).toHaveStyle({ width: '100%' })
  })

  it('mutes a stale limit and says so to assistive tech', () => {
    show([{
      ...claude,
      limits: [{ kind: 'session', percentUsed: 96, resetsAt: today(12, 0), stale: true }],
    }])

    const scope = card('Claude')
    const stale = fill(scope, 'Session 96 percent used, out of date')
    expect(stale).toHaveAttribute('data-state', 'stale')
    expect(stale).not.toHaveClass('bg-warn')
    expect(scope.getByText('96%')).toHaveClass('text-text-muted')
  })

  it('warns on a reading older than 30 minutes only', () => {
    show([claude, codex])

    expect(card('Codex').getByText('41m ago')).toHaveClass('text-warn')
    expect(card('Claude').getByText('2m ago')).not.toHaveClass('text-warn')
  })

  it('omits the reset when the provider reported none', () => {
    show([codex])

    const scope = card('Codex')
    expect(scope.getByText('9%')).toBeInTheDocument()
    expect(scope.getAllByText(/^resets /)).toHaveLength(2)
  })

  it('omits the plan badge when the plan is unknown', () => {
    show([codex])

    expect(card('Codex').queryByText('Max 20x')).not.toBeInTheDocument()
    expect(screen.getByRole('heading', { name: 'Codex' }).parentElement?.children).toHaveLength(1)
  })

  it('shows one short line when there are no subscriptions', () => {
    show([])

    expect(screen.getByText('No subscriptions yet.')).toBeInTheDocument()
    expect(screen.queryByRole('heading')).not.toBeInTheDocument()
  })

  it('shows one line when the limits cannot be loaded', () => {
    limitsQuery.current = { data: undefined, isLoading: false, isError: true }
    render(<SubscriptionsTab />)

    expect(screen.getByText('Subscription limits are unavailable right now.')).toBeInTheDocument()
    expect(screen.queryByText('No subscriptions yet.')).not.toBeInTheDocument()
  })

  it('shows neither cards nor the empty line while loading', () => {
    limitsQuery.current = { data: undefined, isLoading: true, isError: false }
    render(<SubscriptionsTab />)

    expect(screen.queryByText('No subscriptions yet.')).not.toBeInTheDocument()
    expect(screen.queryByRole('heading')).not.toBeInTheDocument()
  })
})

describe('subscription formatting', () => {
  it('names limits', () => {
    expect(limitName({ kind: 'session', percentUsed: 1, stale: false })).toBe('Session')
    expect(limitName({ kind: 'weekly', percentUsed: 1, stale: false })).toBe('Weekly')
    expect(limitName({ kind: 'weekly', scope: 'Fable', percentUsed: 1, stale: false })).toBe('Weekly · Fable')
    expect(limitName({ kind: 'other', scope: 'credits', percentUsed: 1, stale: false })).toBe('credits')
    expect(limitName({ kind: 'other', percentUsed: 1, stale: false })).toBe('Other')
  })

  it('shows the time alone for a reset today and adds the weekday otherwise', () => {
    expect(formatReset(today(15, 10), NOW)).toBe('3:10 pm')
    expect(formatReset(thursday, NOW)).toBe('Thu 9:00 am')
    expect(formatReset(undefined, NOW)).toBe('')
    expect(formatReset('not a time', NOW)).toBe('')
  })

  it('formats the reading age', () => {
    expect(formatAge(0)).toBe('now')
    expect(formatAge(59_000)).toBe('now')
    expect(formatAge(2 * 60_000)).toBe('2m ago')
    expect(formatAge(41 * 60_000)).toBe('41m ago')
    expect(formatAge(3 * 3600_000)).toBe('3h ago')
    expect(formatAge(2 * 86400_000)).toBe('2d ago')
    expect(formatAge(-5_000)).toBe('now')
  })
})
