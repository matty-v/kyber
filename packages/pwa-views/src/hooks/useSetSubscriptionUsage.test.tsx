import { describe, expect, it, vi } from 'vitest'
import { act, renderHook } from '@testing-library/react'
import type { ReactNode } from 'react'
import { QueryClient, QueryClientProvider } from '@tanstack/react-query'
import { ClusterProvider, type Cluster } from '../lib/cluster-context'

const patchAgent = vi.fn(async () => ({}))
vi.mock('../lib/api', () => ({ createApiClient: () => ({ patchAgent }) }))

import { useSetSubscriptionUsage } from './useAPI'

const cluster: Cluster = { id: 'c', name: 'c', baseURL: 'http://x/', apiKey: '', version: '1', capabilities: [] }

// MAT-237: the agent-page checkbox saves through PATCH /agents/{name} with
// only the consent field, and refreshes the agent and the subscriptions view.
describe('useSetSubscriptionUsage', () => {
  it.each([false, true])('sends subscriptionUsage.enabled=%s and refreshes what depends on it', async (enabled) => {
    patchAgent.mockClear()
    const queryClient = new QueryClient()
    const invalidate = vi.spyOn(queryClient, 'invalidateQueries')
    const wrapper = ({ children }: { children: ReactNode }) => (
      <QueryClientProvider client={queryClient}><ClusterProvider value={cluster}>{children}</ClusterProvider></QueryClientProvider>
    )
    const { result } = renderHook(() => useSetSubscriptionUsage(), { wrapper })
    await act(async () => { await result.current.mutateAsync({ name: 'lando', enabled }) })
    expect(patchAgent).toHaveBeenCalledTimes(1)
    expect(patchAgent).toHaveBeenCalledWith('lando', { subscriptionUsage: { enabled } })
    expect(invalidate.mock.calls.map(([filter]) => filter?.queryKey)).toEqual([
      ['cluster', 'c', 'agents'],
      ['cluster', 'c', 'agents', 'lando'],
      ['cluster', 'c', 'usage', 'limits'],
    ])
  })
})
