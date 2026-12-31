import { describe, it, expect, vi, beforeEach } from 'vitest'
import { fireEvent, render, screen, waitFor } from '@testing-library/react'
import { QueryClient, QueryClientProvider } from '@tanstack/react-query'

const setAgentPermissionMode = vi.fn()
const getAgentPermissionDenials = vi.fn()
vi.mock('../lib/cluster-context', () => ({
  useCluster: () => ({ id: 'c1', baseURL: 'http://kyber.test', apiKey: 'k' }),
}))
vi.mock('../lib/api', () => ({
  createApiClient: () => ({ setAgentPermissionMode, getAgentPermissionDenials }),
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
  beforeEach(() => {
    setAgentPermissionMode.mockReset(); setAgentPermissionMode.mockResolvedValue({})
    getAgentPermissionDenials.mockReset()
  })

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

  it('reads the blocked actions only when asked, and lists both kinds', async () => {
    getAgentPermissionDenials.mockResolvedValue({ supported: true, more: true, observedAt: '2026-12-30T19:13:00Z', denials: [
      { at: '2026-12-30T19:12:52.000Z', kind: 'approval', toolName: 'Write', toolInput: '{"file_path":"/etc/x"}', reason: 'Needed an approval, and nobody can be asked.' },
      { at: '2026-12-30T19:12:50.000Z', kind: 'classifier', toolName: 'Bash', toolInput: '{"command":"git push --force"}', reason: 'Force push to a shared branch.' },
    ] })
    show({ ...mockAgent, phase: 'Running', runtimeContract: reviewed, permissionMode: 'auto' })
    expect(getAgentPermissionDenials).not.toHaveBeenCalled()
    fireEvent.click(screen.getByRole('button', { name: 'Show blocked actions' }))
    const items = await screen.findAllByRole('listitem')
    expect(getAgentPermissionDenials).toHaveBeenCalledWith(mockAgent.id)
    expect(items).toHaveLength(2)
    expect(items[0]).toHaveTextContent('Needed approval · Write')
    expect(items[1]).toHaveTextContent('Blocked by the reviewer · Bash')
    expect(items[1]).toHaveTextContent('git push --force')
    expect(items[1]).toHaveTextContent('Force push to a shared branch.')
    expect(screen.getByText(/Showing the newest 2/)).toBeInTheDocument()
    expect(screen.getByRole('button', { name: 'Refresh' })).toBeInTheDocument()
  })

  it('says when nothing has been blocked, and shows a failed read', async () => {
    getAgentPermissionDenials.mockResolvedValueOnce({ supported: true, denials: [], more: false })
    show({ ...mockAgent, phase: 'Running', runtimeContract: reviewed, permissionMode: 'auto' })
    fireEvent.click(screen.getByRole('button', { name: 'Show blocked actions' }))
    expect(await screen.findByText('No action has been blocked.')).toBeInTheDocument()
    getAgentPermissionDenials.mockRejectedValueOnce(new Error('transcripts:read is required'))
    fireEvent.click(screen.getByRole('button', { name: 'Refresh' }))
    expect(await screen.findByRole('alert')).toHaveTextContent('transcripts:read is required')
  })

  it('offers no blocked actions when the agent skips checks or is not running', () => {
    show({ ...mockAgent, phase: 'Running', runtimeContract: reviewed, permissionMode: undefined })
    expect(screen.queryByRole('button', { name: 'Show blocked actions' })).toBeNull()
    show({ ...mockAgent, phase: 'Stopped', runtimeContract: reviewed, permissionMode: 'auto' })
    expect(screen.queryByRole('button', { name: 'Show blocked actions' })).toBeNull()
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
