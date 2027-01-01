import { beforeEach, describe, expect, it, vi } from 'vitest'
import { render, screen, waitFor, within } from '@testing-library/react'
import userEvent from '@testing-library/user-event'
import type { Agent, AgentSkill, AgentSkills } from '../../lib/types'

type Mutation = { mutate: ReturnType<typeof vi.fn>; reset: ReturnType<typeof vi.fn>; isPending: boolean; error: unknown }
const { skills, effortOptions, setEffort, setPermissionMode } = vi.hoisted(() => {
  // Applies at once and reports success, as a request that went through.
  const mutation = (): Mutation => ({ mutate: vi.fn((_vars: unknown, options?: { onSuccess?: () => void }) => options?.onSuccess?.()), reset: vi.fn(), isPending: false, error: null })
  return {
    skills: vi.fn(),
    effortOptions: vi.fn(),
    setEffort: mutation(),
    setPermissionMode: mutation(),
  }
})

vi.mock('../../hooks/useAPI', () => ({ useAgentSkills: skills }))
vi.mock('../../hooks/useReasoningEffort', () => ({ useEffortOptions: effortOptions, useSetAgentEffort: () => setEffort }))
vi.mock('../PermissionMode', async (original) => ({
  ...(await original<typeof import('../PermissionMode')>()),
  useSetAgentPermissionMode: () => setPermissionMode,
}))

import { AgentDetailsSheet } from './AgentDetailsSheet'
import { recordActivityReceipt } from '../../lib/activity'

const GOAL = 'Mini app refinements: plan the status card and agent details, then mock up the new top area for the operator to try on a phone'

const agent = {
  id: 'han',
  phase: 'Running',
  machine: 'datawire-1',
  runtime: 'claude-code',
  authType: 'oauth',
  model: 'claude-fable-5-2',
  effort: 'medium',
  permissionMode: 'auto',
  resources: { cpu: '2', memory: '8Gi', disk: '50Gi' },
  status: { podName: 'han-0' },
  createdAt: '2026-12-29T10:00:00Z',
  runtimeVersion: { installedVersion: '2.1.353' },
  runtimeContract: {
    id: 'claude-code', name: 'Claude Code', contractVersion: '1.0', profile: 'interactive-tmux-v1', cancellation: 'notify_only',
    features: ['model-catalog', 'auto-permission-mode'], authModes: [{ id: 'oauth', name: 'Claude subscription', flow: 'authorization-code' }],
  },
  goal: { summary: GOAL, source: 'agent', acceptedAt: '2026-12-31T10:00:00Z', updatedAt: '2026-12-31T10:00:00Z' },
} as unknown as Agent

const catalog = { data: { models: [
  { id: 'claude-fable-5-2', displayName: 'Fable 5.2', contextWindow: 1_000_000, contextWindowKnown: true },
  { id: 'claude-opus-5-6', displayName: 'Opus 5.6', contextWindow: 200_000, contextWindowKnown: true },
] }, isLoading: false, isError: false }

const skill = (name: string, patch: Partial<AgentSkill> = {}): AgentSkill => ({ name, description: `What ${name} does`, source: 'identity', path: `skills/${name}`, linked: ['claude-code'], ...patch })
const report = (list: AgentSkill[]): AgentSkills => ({ agent: 'han', reportedAt: '2026-12-31T10:00:00Z', skills: list, issues: [], summary: { total: list.length, broken: 0, warnings: 0, healthy: list.length, otherIssues: 0 } })
const SIX = ['sync-identity', 'telegram-messaging', 'restart', 'compact-memory', 'a2a-client', 'w'].map((name, i) => skill(name, i === 1 ? { source: 'platform' } : {}))

function show(patch: Partial<Agent> = {}, props: Partial<Parameters<typeof AgentDetailsSheet>[0]> = {}) {
  const handlers = { onClose: vi.fn(), onOpenSecrets: vi.fn(), onOpenConsole: vi.fn(), onApplyModel: vi.fn().mockResolvedValue(undefined) }
  render(<AgentDetailsSheet open agent={{ ...agent, ...patch } as Agent} canSelectModel catalog={catalog} applyingModel={false} {...handlers} {...props} />)
  const sheet = screen.getByRole('dialog', { name: 'Details for han' })
  const row = (name: RegExp) => within(sheet).getByRole('button', { name })
  return { ...handlers, sheet, row }
}

beforeEach(() => {
  vi.clearAllMocks()
  skills.mockReturnValue({ data: report(SIX), isLoading: false, error: null })
  effortOptions.mockReturnValue({ data: { state: 'supported', levels: ['low', 'medium', 'high'], runtime: 'claude-code', runtimeVersion: '2.1.353', model: 'claude-fable-5-2' }, isLoading: false, isError: false })
})

describe('AgentDetailsSheet', () => {
  it('is headed by the avatar, the name and the status, with a close button; the dialog keeps its title', async () => {
    const { sheet, onClose } = show()
    const header = within(sheet).getByTestId('agent-details')
    expect(within(sheet).getByTestId('sheet-grab')).toContainElement(header)
    expect(header).toHaveTextContent('han')
    expect(within(header).getByTestId('agent-status-label')).toHaveTextContent('Running')
    // Initials stand in for an agent without an avatar image.
    expect(header.firstElementChild).toHaveTextContent(/^H/)
    expect(within(sheet).getByRole('heading', { name: 'Details for han' }).className).toContain('sr-only')
    await userEvent.setup().click(within(sheet).getByRole('button', { name: 'Close' }))
    expect(onClose).toHaveBeenCalledTimes(1)
  })

  it('has the status, the goal, and the four sections, in that order', () => {
    const { sheet } = show()
    expect(within(sheet).getByTestId('agent-status-label')).toBeInTheDocument()
    const order = [
      within(sheet).getByTestId('agent-goal-full'),
      ...['Settings', 'Properties', 'Skills', 'More'].map((name) => within(sheet).getByRole('region', { name })),
    ]
    for (let i = 1; i < order.length; i++) expect(order[i - 1].compareDocumentPosition(order[i]) & Node.DOCUMENT_POSITION_FOLLOWING).toBeTruthy()
  })

  it('shows the goal in full: wrapping and selectable, not cut to a line', () => {
    const { sheet } = show()
    const goal = within(sheet).getByTestId('agent-goal-full')
    expect(goal).toHaveTextContent(GOAL)
    expect(goal.className).toContain('whitespace-pre-wrap')
    expect(goal.className).toContain('select-text')
    expect(goal.className).not.toContain('truncate')
  })

  it('says so when there is no goal', () => {
    const { sheet } = show({ goal: undefined })
    expect(within(sheet).getByTestId('agent-goal-full')).toHaveTextContent('No current goal')
  })

  it('names the status as the card does, with what runs in the background', () => {
    const now = Date.now()
    const work = { state: 'background', serverTime: new Date(now).toISOString(), observedAt: new Date(now).toISOString(), expiresAt: new Date(now + 60000).toISOString(), foregroundCount: 0, backgroundCount: 2 }
    const [busy] = recordActivityReceipt([{ ...agent, activity: { work } } as Agent])
    const { sheet } = show(busy)
    expect(within(sheet).getByTestId('agent-status-label')).toHaveTextContent('Background work')
    expect(within(sheet).getByTestId('agent-status-label')).toHaveAttribute('data-status', 'background')
    expect(within(sheet).getByTestId('agent-status-detail')).toHaveTextContent('2 background jobs running')
  })

  it('says Waiting on you while the page is showing a question', () => {
    const { sheet } = show({}, { waitingOnOperator: true })
    expect(within(sheet).getByTestId('agent-status-label')).toHaveTextContent('Waiting on you')
  })

  describe('settings', () => {
    it('lists each setting with its current value, closed, in rows at least 44 px tall', () => {
      const { row } = show()
      expect(row(/^Model/)).toHaveTextContent('Fable 5.2')
      expect(row(/^Reasoning effort/)).toHaveTextContent('medium')
      expect(row(/^Permission mode/)).toHaveTextContent('Auto mode (actions reviewed)')
      for (const name of [/^Model/, /^Reasoning effort/, /^Permission mode/]) {
        expect(row(name)).toHaveAttribute('aria-expanded', 'false')
        expect(row(name).className).toContain('min-h-[48px]')
        expect(row(name).className).toContain('active:bg-surface-overlay')
      }
      expect(screen.queryByRole('radiogroup')).not.toBeInTheDocument()
      // The effort options are asked for only once its row is open.
      expect(effortOptions).not.toHaveBeenCalled()
    })

    it('opens one setting at a time, in place: never a second dialog', async () => {
      const user = userEvent.setup()
      const { sheet, row } = show()
      await user.click(row(/^Model/))
      expect(row(/^Model/)).toHaveAttribute('aria-expanded', 'true')
      expect(within(sheet).getByRole('list', { name: 'Models' })).toBeInTheDocument()
      await user.click(row(/^Reasoning effort/))
      expect(row(/^Model/)).toHaveAttribute('aria-expanded', 'false')
      expect(within(sheet).queryByRole('list', { name: 'Models' })).not.toBeInTheDocument()
      expect(within(sheet).getByRole('radiogroup', { name: 'Reasoning effort' })).toBeInTheDocument()
      expect(screen.getAllByRole('dialog')).toHaveLength(1)
      await user.click(row(/^Reasoning effort/))
      expect(within(sheet).queryByRole('radiogroup')).not.toBeInTheDocument()
    })

    it('switches the model through the page\'s apply path, after the picker\'s confirm step', async () => {
      const user = userEvent.setup()
      const { sheet, row, onApplyModel } = show()
      await user.click(row(/^Model/))
      expect(within(sheet).getByRole('button', { name: /Fable 5\.2.*running/ })).toBeDisabled()
      await user.click(within(sheet).getByRole('button', { name: /Opus 5\.6/ }))
      expect(within(sheet).getByText('Switch han to Opus 5.6?')).toBeInTheDocument()
      expect(within(sheet).getByText("This restarts han's pod; work in progress is interrupted.")).toBeInTheDocument()
      expect(onApplyModel).not.toHaveBeenCalled()
      await user.click(within(sheet).getByRole('button', { name: 'Switch' }))
      expect(onApplyModel).toHaveBeenCalledWith('claude-opus-5-6')
      // The picker folds away; the sheet stays.
      await waitFor(() => expect(row(/^Model/)).toHaveAttribute('aria-expanded', 'false'))
      expect(sheet).toBeInTheDocument()
    })

    it('only says the model for a runtime whose model cannot be chosen', () => {
      const { sheet } = show({}, { canSelectModel: false })
      expect(within(sheet).queryByRole('button', { name: /^Model/ })).not.toBeInTheDocument()
      expect(within(within(sheet).getByRole('region', { name: 'Settings' })).getByText('Fable 5.2')).toBeInTheDocument()
    })

    it('changes the reasoning effort through the existing mutation, after a confirm that says it restarts', async () => {
      const user = userEvent.setup()
      const { sheet, row } = show()
      await user.click(row(/^Reasoning effort/))
      expect(effortOptions).toHaveBeenCalledWith({ agent: 'han', runtime: 'claude-code', model: 'claude-fable-5-2', customEndpoint: false })
      const group = within(sheet).getByRole('radiogroup', { name: 'Reasoning effort' })
      expect(within(group).getAllByRole('radio').map((r) => r.textContent)).toEqual(['Default (no override)', 'low', 'medium✓ current', 'high'])
      expect(within(group).getByRole('radio', { name: /medium/ })).toBeChecked()
      for (const option of within(group).getAllByRole('radio')) expect(option.className).toContain('min-h-[46px]')
      expect(within(sheet).queryByTestId('setting-confirm')).not.toBeInTheDocument()
      await user.click(within(group).getByRole('radio', { name: 'high' }))
      expect(within(group).getByRole('radio', { name: 'high' })).toBeChecked()
      expect(setEffort.mutate).not.toHaveBeenCalled()
      expect(within(sheet).getByTestId('setting-confirm')).toHaveTextContent('Applying restarts a running agent.')
      await user.click(within(sheet).getByRole('button', { name: 'Apply' }))
      expect(setEffort.mutate).toHaveBeenCalledWith({ name: 'han', effort: 'high' }, expect.anything())
      expect(row(/^Reasoning effort/)).toHaveAttribute('aria-expanded', 'false')
    })

    it('can go back to the default effort, and cancel a choice', async () => {
      const user = userEvent.setup()
      const { sheet, row } = show()
      await user.click(row(/^Reasoning effort/))
      await user.click(within(sheet).getByRole('radio', { name: 'low' }))
      await user.click(within(sheet).getByRole('button', { name: 'Cancel' }))
      expect(within(sheet).queryByTestId('setting-confirm')).not.toBeInTheDocument()
      expect(within(sheet).getByRole('radio', { name: /medium/ })).toBeChecked()
      await user.click(within(sheet).getByRole('radio', { name: 'Default (no override)' }))
      await user.click(within(sheet).getByRole('button', { name: 'Apply' }))
      expect(setEffort.mutate).toHaveBeenCalledWith({ name: 'han', effort: '' }, expect.anything())
    })

    it('offers only Default, and says why, when the levels are not known', async () => {
      const user = userEvent.setup()
      effortOptions.mockReturnValue({ data: undefined, isLoading: false, isError: true })
      const { sheet, row } = show()
      await user.click(row(/^Reasoning effort/))
      expect(within(sheet).getAllByRole('radio').map((r) => r.textContent)).toEqual(['Default (no override)', 'medium (not available)✓ current'])
      expect(within(sheet).getByText('Effort settings are unavailable on this cluster.')).toBeInTheDocument()
    })

    it('shows what the harness reported against a setting without opening it', () => {
      const { sheet } = show({ effortProblem: 'xhigh is not supported by this model.', permissionModeProblem: 'Claude Code declined auto mode.', effortPending: true })
      expect(within(sheet).getAllByRole('alert').map((a) => a.textContent)).toEqual(['xhigh is not supported by this model.', 'Claude Code declined auto mode.'])
      expect(within(sheet).getByRole('button', { name: /^Reasoning effort/ })).toHaveTextContent('Pending restart')
    })

    it('switches the permission mode only after the confirm that says what changes and that the agent restarts', async () => {
      const user = userEvent.setup()
      const { sheet, row } = show()
      await user.click(row(/^Permission mode/))
      const group = within(sheet).getByRole('radiogroup', { name: 'Permission mode' })
      expect(within(group).getAllByRole('radio').map((r) => r.textContent)).toEqual(['Skip permission checks', 'Auto mode (actions reviewed)✓ current'])
      await user.click(within(group).getByRole('radio', { name: 'Skip permission checks' }))
      expect(setPermissionMode.mutate).not.toHaveBeenCalled()
      const confirm = within(sheet).getByTestId('setting-confirm')
      expect(confirm).toHaveTextContent('No action is reviewed. The agent runs everything it decides to run.')
      expect(confirm).toHaveTextContent('Applying restarts the agent.')
      await user.click(within(confirm).getByRole('button', { name: 'Apply' }))
      expect(setPermissionMode.mutate).toHaveBeenCalledWith({ name: 'han', permissionMode: '' }, expect.anything())
      expect(row(/^Permission mode/)).toHaveAttribute('aria-expanded', 'false')
    })

    it('says a stopped agent takes the permission mode at its next start', async () => {
      const user = userEvent.setup()
      const { sheet, row } = show({ phase: 'Stopped', permissionMode: '' })
      expect(row(/^Permission mode/)).toHaveTextContent('Skip permission checks')
      await user.click(row(/^Permission mode/))
      await user.click(within(sheet).getByRole('radio', { name: 'Auto mode (actions reviewed)' }))
      expect(within(sheet).getByTestId('setting-confirm')).toHaveTextContent('Applies on next start.')
    })

    it('has no permission mode row for a runtime without a reviewed mode', () => {
      const { sheet } = show({ permissionMode: undefined, runtimeContract: { ...agent.runtimeContract!, features: ['model-catalog'] } })
      expect(within(sheet).queryByRole('button', { name: /^Permission mode/ })).not.toBeInTheDocument()
    })

    it('cannot be dismissed while a change is being sent', async () => {
      const user = userEvent.setup()
      const { onClose } = show({}, { applyingModel: true })
      await user.keyboard('{Escape}')
      expect(onClose).not.toHaveBeenCalled()
    })
  })

  describe('properties', () => {
    it('lists what the agent runs on, from the agent the page already has', () => {
      const { sheet } = show()
      const properties = within(sheet).getByRole('region', { name: 'Properties' })
      const rows = [...properties.querySelectorAll('dt')].map((dt) => [dt.textContent, dt.nextElementSibling?.textContent])
      expect(rows).toEqual([
        ['Harness', 'Claude Code 2.1.353'],
        ['CPU / memory', '2 / 8Gi'],
        ['Disk', '50Gi'],
        ['Machine', 'datawire-1'],
      ])
    })

    it('leaves out what the agent does not report', () => {
      const { sheet } = show({ machine: '', runtimeVersion: undefined, runtimeContract: undefined, runtime: 'my-harness', resources: { cpu: '', memory: '', disk: '' } })
      const properties = within(sheet).getByRole('region', { name: 'Properties' })
      expect([...properties.querySelectorAll('dt')].map((dt) => [dt.textContent, dt.nextElementSibling?.textContent])).toEqual([['Harness', 'my-harness']])
    })
  })

  describe('skills', () => {
    it('asks for the agent\'s skills and lists them read-only, the first four and then all', async () => {
      const user = userEvent.setup()
      const { sheet } = show()
      expect(skills).toHaveBeenCalledWith('han', true)
      const section = within(sheet).getByRole('region', { name: 'Skills' })
      expect(within(section).getByRole('heading')).toHaveTextContent('Skills · 6')
      const names = () => within(section).getAllByRole('listitem').map((li) => li.querySelector('.font-mono')?.textContent)
      expect(names()).toEqual(['sync-identity', 'telegram-messaging', 'restart', 'compact-memory'])
      expect(within(section).getByText('What sync-identity does')).toBeInTheDocument()
      expect(within(section).getAllByRole('listitem')[0]).toHaveTextContent('Own')
      expect(within(section).getAllByRole('listitem')[1]).toHaveTextContent('Platform')
      // Nothing to press in the list itself.
      expect(within(within(section).getByRole('list')).queryByRole('button')).not.toBeInTheDocument()
      await user.click(within(section).getByRole('button', { name: 'Show all 6' }))
      expect(names()).toEqual(SIX.map((s) => s.name))
      expect(within(section).queryByRole('button')).not.toBeInTheDocument()
    })

    it('never folds away a skill with something wrong', () => {
      const list = [...SIX.slice(0, 5), skill('broken-one', { linked: [], issues: [{ code: 'not_linked', severity: 'error', detail: 'Not linked into any runtime' }] })]
      skills.mockReturnValue({ data: report(list), isLoading: false, error: null })
      const { sheet } = show()
      const section = within(sheet).getByRole('region', { name: 'Skills' })
      expect(within(section).getAllByRole('listitem')).toHaveLength(6)
      expect(within(section).getAllByRole('listitem')[5]).toHaveTextContent('Broken')
      expect(within(section).queryByRole('button', { name: /Show all/ })).not.toBeInTheDocument()
    })

    it.each([
      ['loading', { data: undefined, isLoading: true, error: null }, 'Loading skills…'],
      ['an agent that has not reported', { data: null, isLoading: false, error: null }, 'This agent has not reported its skills yet.'],
      ['no skills', { data: report([]), isLoading: false, error: null }, 'This agent has no skills installed.'],
      ['a failed read', { data: undefined, isLoading: false, error: new Error('skills: 500') }, 'Failed to load skills: skills: 500'],
    ])('says so for %s', (_what, result, text) => {
      skills.mockReturnValue(result)
      const { sheet } = show()
      expect(within(within(sheet).getByRole('region', { name: 'Skills' })).getByText(text)).toBeInTheDocument()
    })
  })

  describe('links about the agent', () => {
    it('opens Secrets and the full console', async () => {
      const user = userEvent.setup()
      const { sheet, onOpenSecrets, onOpenConsole } = show()
      const more = within(sheet).getByRole('region', { name: 'More' })
      expect(within(more).getAllByRole('button').map((b) => b.textContent)).toEqual(['Secrets', 'Full console'])
      for (const b of within(more).getAllByRole('button')) {
        expect(b).toHaveAttribute('data-kind', 'link')
        expect(b.className).toContain('min-h-[48px]')
      }
      await user.click(within(more).getByRole('button', { name: 'Secrets' }))
      expect(onOpenSecrets).toHaveBeenCalledTimes(1)
      await user.click(within(more).getByRole('button', { name: 'Full console' }))
      expect(onOpenConsole).toHaveBeenCalledTimes(1)
    })

    it('has nothing that acts on the agent: those are in Actions', () => {
      const { sheet } = show()
      for (const name of ['Interrupt', 'Restart session', 'Sign in again', 'Restart pod']) {
        expect(within(sheet).queryByRole('button', { name })).not.toBeInTheDocument()
      }
    })
  })

  it('closes on Escape', async () => {
    const user = userEvent.setup()
    const { onClose } = show()
    await user.keyboard('{Escape}')
    expect(onClose).toHaveBeenCalledTimes(1)
  })

  it('renders nothing while closed', () => {
    render(<AgentDetailsSheet open={false} agent={agent} canSelectModel catalog={catalog} applyingModel={false} onApplyModel={() => {}} onClose={() => {}} onOpenSecrets={() => {}} onOpenConsole={() => {}} />)
    expect(screen.queryByRole('dialog')).not.toBeInTheDocument()
  })
})
