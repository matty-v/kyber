import { afterEach, expect, it, vi } from 'vitest'
import { cleanup, fireEvent, render, screen, waitFor } from '@testing-library/react'
import { MemoryRouter, Route, Routes } from 'react-router-dom'
import { QueryClient, QueryClientProvider } from '@tanstack/react-query'
import { ClusterProvider, Settings, TooltipProvider } from '@matty-v/kyber-pwa-views'

afterEach(() => {
  cleanup()
  vi.unstubAllGlobals()
})

it.each([
  { name: 'embedded session', id: 'local', apiKey: '' },
  { name: 'hosted bearer connection', id: 'remote', apiKey: 'fixture-admin' },
])('requires Agent selection for usage-only keys through $name', async ({ id, apiKey }) => {
  const inventory = {
    version: 'fixture-revision',
    currentCredentialId: 'admin',
    inventoryScope: 'installation-registry',
    managementAvailable: true,
    usageAvailable: false,
    warnings: [],
    credentials: [{
      id: 'usage-reader', name: 'Existing reader', displayName: 'Existing reader',
      accessLevel: 'restricted', source: 'managed', state: 'accepted',
      permissions: [], scopes: ['usage:read'], agentResources: [],
    }],
  }
  const mutations: unknown[] = []
  vi.stubGlobal('fetch', vi.fn(async (input: string, init?: RequestInit) => {
    switch (new URL(input, 'http://localhost').pathname) {
      case '/api/v1/operator-credentials':
        return Response.json(inventory)
      case '/api/v1/operator-credentials/options':
        expect(new Headers(init?.headers).get('Authorization')).toBe(apiKey ? `Bearer ${apiKey}` : null)
        return Response.json({
          version: 1, namespace: 'kyber-system',
          permissions: [{ scope: 'usage:read', label: 'Read token usage and subscription limits', target: 'agent' }],
        })
      case '/api/v1/agents':
        return Response.json({ items: [{ id: 'alpha' }, { id: 'beta' }] })
      case '/api/v1/machines':
      case '/api/v1/operator-credential-operations/pending':
        return Response.json({ items: [] })
      case '/api/v1/operator-credentials/mutations':
        expect(new Headers(init?.headers).get('If-Match')).toBe(inventory.version)
        mutations.push(JSON.parse(String(init?.body)))
        return Response.json({ status: 'success' })
      default:
        return Response.json({}, { status: 404 })
    }
  }))

  const cluster = { id, apiKey, name: 'Kyber', baseURL: 'http://localhost', version: 'test', capabilities: [] }
  const queryClient = new QueryClient({ defaultOptions: { queries: { retry: false } } })
  render(
    <MemoryRouter initialEntries={['/settings/access']}>
      <QueryClientProvider client={queryClient}>
        <ClusterProvider value={cluster}>
          <TooltipProvider>
            <Routes><Route path="/settings/:section" element={<Settings />} /></Routes>
          </TooltipProvider>
        </ClusterProvider>
      </QueryClientProvider>
    </MemoryRouter>,
  )

  const edit = await screen.findByRole('button', { name: 'Edit' }, { timeout: 5000 })
  await waitFor(() => expect(edit).toBeEnabled(), { timeout: 5000 })
  fireEvent.click(edit)
  expect(screen.getByRole('button', { name: 'Save changes' })).toBeDisabled()
  fireEvent.click(screen.getByRole('checkbox', { name: 'alpha' }))
  expect(screen.getByRole('button', { name: 'Save changes' })).toBeEnabled()
  fireEvent.click(screen.getByRole('button', { name: 'Close' }))

  fireEvent.click(screen.getByRole('button', { name: 'New access key' }))
  fireEvent.change(screen.getByLabelText('Name'), { target: { value: 'Usage reader' } })
  fireEvent.click(screen.getByLabelText('Read token usage and subscription limits'))
  expect(screen.getByRole('button', { name: 'Next' })).toBeDisabled()
  fireEvent.click(screen.getByRole('checkbox', { name: 'alpha' }))
  fireEvent.click(screen.getByRole('button', { name: 'Next' }))
  expect(screen.getByRole('button', { name: 'Activate key' })).toBeDisabled()
  fireEvent.click(screen.getByLabelText('I’ve saved this key value.'))
  fireEvent.click(screen.getByRole('button', { name: 'Activate key' }))
  await waitFor(() => expect(mutations).toEqual([expect.objectContaining({
    action: 'create',
    policy: expect.objectContaining({ scopes: ['usage:read'], agentResources: ['kyber-system/alpha'] }),
  })]))
}, 60000)
