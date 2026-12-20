import { describe, expect, it, vi } from 'vitest'
import { render, screen, within } from '@testing-library/react'
import userEvent from '@testing-library/user-event'
import { MemoryRouter, Route, Routes, useLocation } from 'react-router-dom'

// Hook-level mock (same pattern as Layout.test.tsx); the Logs section is
// stubbed so the test starts from a neighbouring section without its data.
vi.mock('../hooks/useAPI', () => ({
  useFleetDefaults: () => ({ data: undefined, isLoading: false, isError: false }),
  useUpdateFleetDefaults: () => ({ isPending: false, isSuccess: false, mutateAsync: vi.fn() }),
  useRotateApiKey: () => ({ isPending: false, mutateAsync: vi.fn() }),
  useSubscriptionLimits: () => ({
    data: {
      subscriptions: [{
        provider: 'anthropic',
        account: { email: 'matt@example.com', plan: 'Max 20x' },
        limits: [{ kind: 'weekly', percentUsed: 27, stale: false }],
        observedAt: new Date().toISOString(),
        sourceAgent: 'dave',
        agents: ['dave'],
      }],
    },
    isLoading: false,
    isError: false,
  }),
}))

vi.mock('./Logs', () => ({ Logs: () => <p>Logs section</p> }))

import { Settings } from './Settings'
import { ClusterProvider, type Cluster } from '../lib/cluster-context'

const cluster: Cluster = {
  id: 'abc',
  name: 'kyber-test',
  baseURL: 'https://test.example/',
  apiKey: 'sk-test',
  version: '1.6.0',
  capabilities: ['agents', 'machines'],
}

function LocationProbe() {
  return <span data-testid="loc">{useLocation().pathname}</span>
}

function renderSettings(path: string) {
  return render(
    <MemoryRouter initialEntries={[path]}>
      <ClusterProvider value={cluster}>
        <Routes>
          <Route path="settings" element={<Settings />} />
          <Route path="settings/:section" element={<Settings />} />
        </Routes>
        <LocationProbe />
      </ClusterProvider>
    </MemoryRouter>,
  )
}

describe('Settings navigation: Subscriptions', () => {
  it('lists Subscriptions in Observe after Metrics and Logs', () => {
    renderSettings('/settings/logs')

    const observe = screen.getByRole('heading', { name: 'Observe' }).parentElement as HTMLElement
    expect(within(observe).getAllByRole('button').map((button) => button.textContent)).toEqual([
      'MetricsFleet performance',
      'LogsFleet and agent logs',
      'SubscriptionsLimits and resets',
    ])
  })

  it('opens the section at /settings/subscriptions when selected', async () => {
    const user = userEvent.setup()
    renderSettings('/settings/logs')
    expect(screen.getByText('Logs section')).toBeInTheDocument()

    const nav = screen.getByRole('navigation', { name: 'Section pages' })
    await user.click(within(nav).getByRole('button', { name: /subscriptions/i }))

    expect(screen.getByTestId('loc').textContent).toBe('/settings/subscriptions')
    expect(within(nav).getByRole('button', { name: /subscriptions/i })).toHaveAttribute('aria-current', 'page')
    expect(screen.queryByText('Logs section')).not.toBeInTheDocument()
    expect(screen.getByRole('img', { name: 'Weekly 27 percent used' })).toBeInTheDocument()
  })

  it('renders the section on a direct visit', () => {
    renderSettings('/settings/subscriptions')

    expect(screen.getByRole('heading', { name: 'Claude' })).toBeInTheDocument()
    expect(screen.getByText('matt@example.com')).toBeInTheDocument()
  })
})
