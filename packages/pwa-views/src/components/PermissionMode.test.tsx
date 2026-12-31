import { describe, it, expect, vi, beforeEach } from 'vitest'
import { fireEvent, render, screen, waitFor } from '@testing-library/react'
import { QueryClient, QueryClientProvider } from '@tanstack/react-query'

const setAgentPermissionMode = vi.fn()
vi.mock('../lib/cluster-context', () => ({
  useCluster: () => ({ id: 'c1', baseURL: 'http://kyber.test', apiKey: 'k' }),
}))
vi.mock('../lib/api', () => ({
  createApiClient: () => ({ setAgentPermissionMode }),
}))

import { AgentPermissionModeSettings } from './PermissionMode'
import { mockAgent } from '../mocks/fixtures'
import type { Agent, RuntimeDescriptor } from '../lib/types'

function contract(features: string[]): RuntimeDescriptor {
  return { id: 'claude-code', name: 'Claude Code', features, authModes: [] } as unknown as RuntimeDescriptor
}

function show(agent: Agent) {
  const client = new QueryClient({ defaultOptions: { queries: { retry: false }, mutations: { retry: false } } })
  return render(<QueryClientProvider client={client}><AgentPermissionModeSettings agent={agent} /></QueryClientProvider>)
}

const reviewed = contract(['auto-permission-mode'])

describe('Agent permission mode', () => {
  beforeEach(() => { setAgentPermissionMode.mockReset(); setAgentPermissionMode.mockResolvedValue({}) })

  it('is absent for a runtime that does not declare a reviewed mode', () => {
    const { container } = show({ ...mockAgent, runtimeContract: contract(['model-catalog']), permissionMode: undefined })
    expect(container).toBeEmptyDOMElement()
  })

  it('says the agent skips permission checks and switches to auto only after a confirmation', async () => {
    show({ ...mockAgent, phase: 'Running', runtimeContract: reviewed, permissionMode: undefined })
    expect(screen.getByText('Skip permission checks')).toBeInTheDocument()
    fireEvent.click(screen.getByRole('button', { name: 'Switch to auto mode' }))
    expect(setAgentPermissionMode).not.toHaveBeenCalled()
    expect(screen.getByText('Applying restarts the agent.')).toBeInTheDocument()
    fireEvent.click(screen.getByRole('button', { name: 'Apply' }))
    await waitFor(() => expect(setAgentPermissionMode).toHaveBeenCalledWith(mockAgent.id, 'auto'))
  })

  it('switches an auto agent back by sending the empty mode, and says a stopped agent applies it on next start', async () => {
    show({ ...mockAgent, phase: 'Stopped', runtimeContract: reviewed, permissionMode: 'auto' })
    expect(screen.getByText('Auto mode (actions reviewed)')).toBeInTheDocument()
    fireEvent.click(screen.getByRole('button', { name: 'Switch back to skipping checks' }))
    expect(screen.getByText('Applies on next start.')).toBeInTheDocument()
    fireEvent.click(screen.getByRole('button', { name: 'Apply' }))
    await waitFor(() => expect(setAgentPermissionMode).toHaveBeenCalledWith(mockAgent.id, ''))
  })

  it('shows the harness not being in the configured mode', () => {
    show({ ...mockAgent, runtimeContract: reviewed, permissionMode: 'auto', permissionModeProblem: 'The harness is running in its "default" permission mode, not "auto".' })
    expect(screen.getByRole('alert')).toHaveTextContent('running in its "default" permission mode')
  })

  it('cancelling changes nothing', () => {
    show({ ...mockAgent, runtimeContract: reviewed })
    fireEvent.click(screen.getByRole('button', { name: 'Switch to auto mode' }))
    fireEvent.click(screen.getByRole('button', { name: 'Cancel' }))
    expect(setAgentPermissionMode).not.toHaveBeenCalled()
    expect(screen.getByRole('button', { name: 'Switch to auto mode' })).toBeInTheDocument()
  })

  it('shows the server\'s refusal', async () => {
    setAgentPermissionMode.mockRejectedValue(new Error('Codex has no reviewed permission mode in Kyber'))
    show({ ...mockAgent, runtimeContract: reviewed })
    fireEvent.click(screen.getByRole('button', { name: 'Switch to auto mode' }))
    fireEvent.click(screen.getByRole('button', { name: 'Apply' }))
    expect(await screen.findByRole('alert')).toHaveTextContent('Codex has no reviewed permission mode in Kyber')
  })
})
