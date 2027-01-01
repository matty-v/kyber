import { describe, expect, it, vi } from 'vitest'
import { render, screen, within } from '@testing-library/react'
import userEvent from '@testing-library/user-event'
// The terminal keys send through this hook; each key is held until settled.
const keySends: { agent: string; key: string; settle: (o: { kind: 'ok' | 'warning' | 'error'; message: string }) => void }[] = []
vi.mock('../hooks/useSessionInput', () => ({
  useSendAgentKey: (agent: string) => (key: string) =>
    new Promise((settle) => {
      keySends.push({ agent, key, settle })
    }),
}))

import { AgentActionsSheet } from './AgentActionsSheet'
import type { Agent, AgentPhase, RuntimeFeatureAvailability } from '../lib/types'

// The sheet's own buttons, without the header's close button (Sheet.test.tsx covers that).
const rowsOf = (sheet: HTMLElement) => within(sheet).queryAllByRole('button').filter((b) => b.dataset.testid !== 'sheet-close')

const contract = (flow: string) => ({
  id: 'claude-code', name: 'Claude Code', contractVersion: '1.0', profile: 'interactive-tmux-v1', cancellation: 'notify_only',
  features: [], authModes: [{ id: flow === 'api-key' ? 'api-key' : 'oauth', name: 'Sign-in', flow }],
})

const base = {
  id: 'han',
  phase: 'Running',
  machine: 'falcon',
  runtime: 'claude-code',
  authType: 'oauth',
  model: 'claude-opus-5',
  resources: { cpu: '1', memory: '1Gi', disk: '10Gi' },
  status: {},
  createdAt: '2026-12-29T10:00:00Z',
  runtimeContract: contract('authorization-code'),
} as unknown as Agent

const available: RuntimeFeatureAvailability = { supported: true, state: 'available', reason: 'supported' }
const unknown: RuntimeFeatureAvailability = { supported: true, state: 'unknown', reason: 'evidence_missing_or_stale' }

function show(agent: Partial<Agent> = {}) {
  const handlers = { onClose: vi.fn(), onAction: vi.fn() }
  render(<AgentActionsSheet open agent={{ ...base, ...agent } as Agent} {...handlers} />)
  const sheet = screen.getByRole('dialog', { name: 'Actions for han' })
  const rows = () => rowsOf(sheet).map((b) => b.textContent)
  return { ...handlers, sheet, rows }
}

describe('AgentActionsSheet', () => {
  it('offers a running agent only things to do, Restart pod last, apart and red', () => {
    const { sheet, rows } = show()
    expect(rows()).toEqual(['Restart session', 'Sign in again', 'Restart pod'])
    const restartPod = within(sheet).getByRole('button', { name: 'Restart pod' })
    expect(restartPod.className).toContain('text-danger')
    expect(restartPod.closest('ul')?.className).toContain('border-t')
    expect(restartPod.closest('ul')).not.toBe(within(sheet).getByRole('button', { name: 'Restart session' }).closest('ul'))
    for (const b of rowsOf(sheet)) expect(b.className).toContain('min-h-[48px]')
    // Every row acts, and all carry an icon. The screens about the agent
    // (Secrets, the full console) are in its details, not here.
    const kinds = Object.fromEntries(rowsOf(sheet).map((b) => [b.textContent, b.getAttribute('data-kind')]))
    expect(kinds).toEqual({ 'Restart session': 'action', 'Restart pod': 'action', 'Sign in again': 'action' })
    expect(within(sheet).queryByRole('button', { name: 'Secrets' })).not.toBeInTheDocument()
    expect(within(sheet).queryByRole('button', { name: /Full console/ })).not.toBeInTheDocument()
    for (const b of rowsOf(sheet)) expect(b.querySelector('svg')).not.toBeNull()
  })

  it.each<[AgentPhase, string[]]>([
    ['Running', ['Restart session', 'Sign in again', 'Restart pod']],
    ['Starting', ['Sign in again']],
    ['Stopped', ['Start', 'Sign in again', 'Restart pod']],
    ['Failed', ['Start', 'Sign in again']],
    ['MemoryExhausted', ['Start', 'Sign in again']],
    ['NeedsAuth', ['Restart pod']],
    ['Restarting', []],
    ['Creating', []],
    ['BrokenRuntime', []],
  ])('follows the phase rules for a %s agent', (phase, expected) => {
    expect(show({ phase }).rows()).toEqual(expected)
  })

  it('fires the action for each row', async () => {
    const user = userEvent.setup()
    const { sheet, onAction } = show()
    await user.click(within(sheet).getByRole('button', { name: 'Sign in again' }))
    await user.click(within(sheet).getByRole('button', { name: 'Restart session' }))
    await user.click(within(sheet).getByRole('button', { name: 'Restart pod' }))
    expect(onAction.mock.calls.map(([kind]) => kind)).toEqual(['sign-in', 'restart-session', 'restart'])
  })

  it('says so when there is nothing to do', () => {
    const { sheet, rows } = show({ phase: 'Creating' })
    expect(rows()).toEqual([])
    expect(within(sheet).getByText('Nothing to do to han right now.')).toBeInTheDocument()
  })

  it('offers Start to a stopped agent', async () => {
    const user = userEvent.setup()
    const { sheet, onAction } = show({ phase: 'Stopped' })
    await user.click(within(sheet).getByRole('button', { name: 'Start' }))
    expect(onAction).toHaveBeenCalledWith('start')
  })

  it('out of NeedsAuth, Restart pod is the retry-startup action and sign-in is not offered', async () => {
    const user = userEvent.setup()
    const { sheet, onAction } = show({ phase: 'NeedsAuth' })
    expect(within(sheet).queryByRole('button', { name: /Sign in/ })).not.toBeInTheDocument()
    await user.click(within(sheet).getByRole('button', { name: 'Restart pod' }))
    expect(onAction).toHaveBeenCalledWith('retry-startup')
  })

  it('hides Restart session when the runtime does not report it available', () => {
    expect(show({ runtimeCapabilities: { compaction: available, 'session-restart': unknown } }).rows()).not.toContain('Restart session')
    expect(show({ runtimeCapabilities: {} }).rows()).not.toContain('Restart session')
  })

  it('shows Restart session when the runtime reports it, and on a control plane without discovery', () => {
    expect(show({ runtimeCapabilities: { 'session-restart': available } }).rows()).toContain('Restart session')
    expect(show({ runtimeCapabilities: undefined }).rows()).toContain('Restart session')
  })

  it('has no sign-in row for an agent on a custom inference endpoint', () => {
    const { rows } = show({ inference: { baseURL: 'https://llm.example.test/v1', api: 'openai', credentialSecret: 's', credentialKey: 'k' } } as Partial<Agent>)
    expect(rows()).toEqual(['Restart session', 'Restart pod'])
  })

  it('says "Update API key" for an API-key agent, and still pauses through sign-in', async () => {
    const user = userEvent.setup()
    const { sheet, rows, onAction } = show({ authType: 'api-key', runtimeContract: contract('api-key') } as Partial<Agent>)
    expect(rows()).toContain('Update API key')
    expect(rows()).not.toContain('Sign in again')
    await user.click(within(sheet).getByRole('button', { name: 'Update API key' }))
    expect(onAction).toHaveBeenCalledWith('sign-in')
  })

  it('has no sign-in row for a harness with no sign-in flow', () => {
    const { rows } = show({ runtimeContract: { ...contract('authorization-code'), authModes: [] } } as Partial<Agent>)
    expect(rows()).not.toContain('Sign in again')
  })

  describe('Interrupt (current turn)', () => {
    const sessionInput = { 'session-restart': available, 'session-input': available }
    function showWithInterrupt(agent: Partial<Agent> = {}) {
      const handlers = { onClose: vi.fn(), onAction: vi.fn(), onInterrupt: vi.fn() }
      render(<AgentActionsSheet open agent={{ ...base, runtimeCapabilities: sessionInput, ...agent } as Agent} {...handlers} />)
      const sheet = screen.getByRole('dialog', { name: 'Actions for han' })
      const rows = () => rowsOf(sheet).map((b) => b.textContent)
      return { ...handlers, sheet, rows }
    }

    it('is the first row for a running agent whose runtime takes input', () => {
      expect(showWithInterrupt().rows()).toEqual(['Interrupt', 'Restart session', 'Sign in again', 'Restart pod'])
    })

    it('goes straight to its own handler, not the confirm path', async () => {
      const user = userEvent.setup()
      const { sheet, onInterrupt, onAction } = showWithInterrupt()
      await user.click(within(sheet).getByRole('button', { name: 'Interrupt' }))
      expect(onInterrupt).toHaveBeenCalledTimes(1)
      expect(onAction).not.toHaveBeenCalled()
    })

    it.each<[string, Partial<Agent>]>([
      ['the runtime does not report session-input', { runtimeCapabilities: { 'session-restart': available } }],
      ['the runtime reports it unsupported', { runtimeCapabilities: { 'session-input': { supported: false, state: 'unavailable', reason: 'unsupported' } } }],
      ['the state is unknown', { runtimeCapabilities: { 'session-input': unknown } }],
      ['a control plane without discovery', { runtimeCapabilities: undefined }],
      ['the agent is stopped', { phase: 'Stopped' }],
      ['the agent needs sign-in', { phase: 'NeedsAuth' }],
    ])('is hidden when %s', (_why, agent) => {
      expect(showWithInterrupt(agent).rows()).not.toContain('Interrupt')
    })

    it('is hidden when the page gives no interrupt handler', () => {
      expect(show({ runtimeCapabilities: sessionInput }).rows()).not.toContain('Interrupt')
    })
  })

  describe('Terminal keys', () => {
    const sessionKeys = { 'session-restart': available, 'session-keys': available }
    const keyNames = ['Up', 'Down', 'Enter', 'Escape', '1', '2', '3']

    it('sit above Restart pod, in a group of their own, for a running agent whose runtime takes keys', () => {
      const { sheet } = show({ runtimeCapabilities: sessionKeys })
      const keys = within(sheet).getByRole('group', { name: 'Terminal keys' })
      expect(within(keys).getAllByRole('button').map((b) => b.getAttribute('aria-label'))).toEqual(keyNames)
      const restartPod = within(sheet).getByRole('button', { name: 'Restart pod' })
      const signIn = within(sheet).getByRole('button', { name: 'Sign in again' })
      // After the other actions, before the danger button.
      expect(signIn.compareDocumentPosition(keys) & Node.DOCUMENT_POSITION_FOLLOWING).toBeTruthy()
      expect(keys.compareDocumentPosition(restartPod) & Node.DOCUMENT_POSITION_FOLLOWING).toBeTruthy()
      // Separated like the other groups, and not inside one of them.
      const section = within(sheet).getByTestId('sheet-terminal-keys')
      expect(section.className).toContain('border-t')
      expect(section.contains(restartPod)).toBe(false)
      expect(section.contains(signIn)).toBe(false)
      // The rows are what they were.
      const rows = rowsOf(sheet).filter((b) => !keys.contains(b)).map((b) => b.textContent)
      expect(rows).toEqual(['Restart session', 'Sign in again', 'Restart pod'])
    })

    it('send the key at once and leave the sheet open: no confirm, no close', async () => {
      const user = userEvent.setup()
      keySends.length = 0
      const { sheet, onAction, onClose } = show({ runtimeCapabilities: sessionKeys })
      await user.click(within(sheet).getByRole('button', { name: 'Enter' }))
      expect(keySends.map((s) => [s.agent, s.key])).toEqual([['han', 'enter']])
      expect(onAction).not.toHaveBeenCalled()
      expect(onClose).not.toHaveBeenCalled()
      expect(screen.getByRole('dialog', { name: 'Actions for han' })).toBeInTheDocument()
    })

    it('do not need an interrupt handler or session-input', () => {
      const { sheet, rows } = show({ runtimeCapabilities: sessionKeys })
      expect(within(sheet).getByRole('group', { name: 'Terminal keys' })).toBeInTheDocument()
      expect(rows()).not.toContain('Interrupt')
    })

    it.each<[string, Partial<Agent>]>([
      ['the runtime does not report session-keys', { runtimeCapabilities: { 'session-restart': available, 'session-input': available } }],
      ['the runtime reports it unsupported', { runtimeCapabilities: { 'session-keys': { supported: false, state: 'unavailable', reason: 'unsupported' } } }],
      ['the state is unknown', { runtimeCapabilities: { 'session-keys': unknown } }],
      ['a control plane without discovery', { runtimeCapabilities: undefined }],
      ['the agent is stopped', { phase: 'Stopped', runtimeCapabilities: sessionKeys }],
      ['the agent needs sign-in', { phase: 'NeedsAuth', runtimeCapabilities: sessionKeys }],
    ])('are hidden when %s', (_why, agent) => {
      const { sheet } = show(agent)
      expect(within(sheet).queryByRole('group', { name: 'Terminal keys' })).not.toBeInTheDocument()
      expect(within(sheet).queryByTestId('sheet-terminal-keys')).not.toBeInTheDocument()
    })
  })

  it('renders nothing while closed', () => {
    render(<AgentActionsSheet open={false} agent={base} onClose={() => {}} onAction={() => {}} />)
    expect(screen.queryByRole('dialog')).not.toBeInTheDocument()
  })
})
