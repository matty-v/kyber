import { describe, expect, it, vi } from 'vitest'
import { render, screen, within } from '@testing-library/react'
import userEvent from '@testing-library/user-event'
import { ModelSheet, agentModelLabel, modelChangeNote, type ModelCatalogState } from './ModelSheet'
import type { Agent, AgentPhase } from '../lib/types'

// The sheet's own buttons, without the header's close button (Sheet.test.tsx covers that).
const rowsOf = (sheet: HTMLElement) => within(sheet).queryAllByRole('button').filter((b) => b.dataset.testid !== 'sheet-close')

const base: Agent = {
  id: 'han',
  phase: 'Running',
  machine: 'falcon',
  runtime: 'claude-code',
  model: 'claude-opus-5',
  resources: { cpu: '1', memory: '1Gi', disk: '10Gi' },
  status: {} as Agent['status'],
  createdAt: '2026-12-29T10:00:00Z',
}

const catalog: ModelCatalogState = {
  data: { models: [
    { id: 'claude-opus-5', displayName: 'Opus 5', contextWindow: 200_000, contextWindowKnown: true },
    { id: 'claude-fable-5-2', displayName: 'Fable 5.2', contextWindow: 1_000_000, contextWindowKnown: true },
    { id: 'claude-haiku-5', displayName: '', contextWindow: 0, contextWindowKnown: false },
  ] },
  isLoading: false,
  isError: false,
}
const empty: ModelCatalogState = { data: undefined, isLoading: false, isError: false }

function show(agent: Partial<Agent> = {}, state: ModelCatalogState = catalog, applying = false) {
  const onApply = vi.fn()
  const onClose = vi.fn()
  render(<ModelSheet open agent={{ ...base, ...agent }} catalog={state} applying={applying} onApply={onApply} onClose={onClose} />)
  return { onApply, onClose, sheet: screen.getByRole('dialog', { name: 'Model for han' }) }
}

describe('ModelSheet — catalog runtimes', () => {
  it('lists one row per model with its context window, the current one marked and disabled', () => {
    const { sheet } = show()
    const rows = within(within(sheet).getByRole('list', { name: 'Models' })).getAllByRole('button')
    expect(rows.map((r) => r.textContent)).toEqual(['Opus 5200K ctx✓ running', 'Fable 5.21M ctx', 'claude-haiku-5context unknown'])
    expect(rows[0]).toBeDisabled()
    expect(rows[0]).toHaveAttribute('aria-current', 'true')
    expect(rows[1]).toBeEnabled()
    for (const r of rows) expect(r.className).toContain('min-h-[44px]')
    expect(within(sheet).getByText("This restarts han's pod; work in progress is interrupted.")).toBeInTheDocument()
  })

  it('prefers the model the agent reports over the one it is configured for', () => {
    const { sheet } = show({ currentModel: 'claude-fable-5-2' })
    expect(within(sheet).getByRole('button', { name: /Fable 5\.2/ })).toBeDisabled()
    expect(within(sheet).getByRole('button', { name: /Opus 5/ })).toBeEnabled()
  })

  it('shows a current model that is not in the catalog as a disabled row', () => {
    const { sheet } = show({ model: 'claude-retired-1' })
    const row = within(sheet).getByRole('button', { name: /claude-retired-1/ })
    expect(row).toBeDisabled()
    expect(row).toHaveTextContent('not in catalog')
    expect(row).toHaveTextContent('✓ running')
  })

  it('marks nothing when the agent runs the harness default', () => {
    const { sheet } = show({ model: '' })
    expect(within(sheet).queryByText(/✓/)).not.toBeInTheDocument()
    for (const r of rowsOf(sheet)) expect(r).toBeEnabled()
  })

  it('asks before switching, and Cancel goes back to the list without sending', async () => {
    const user = userEvent.setup()
    const { sheet, onApply, onClose } = show()
    await user.click(within(sheet).getByRole('button', { name: /Fable 5\.2/ }))
    expect(onApply).not.toHaveBeenCalled()
    expect(within(sheet).getByText('Switch han to Fable 5.2?')).toBeInTheDocument()
    expect(within(sheet).getByText("This restarts han's pod; work in progress is interrupted.")).toBeInTheDocument()
    expect(within(sheet).queryByRole('list')).not.toBeInTheDocument()
    await user.click(within(sheet).getByRole('button', { name: 'Cancel' }))
    expect(within(sheet).getByRole('list', { name: 'Models' })).toBeInTheDocument()
    expect(onApply).not.toHaveBeenCalled()
    expect(onClose).not.toHaveBeenCalled()
  })

  it('sends the chosen model id on Switch', async () => {
    const user = userEvent.setup()
    const { sheet, onApply } = show()
    await user.click(within(sheet).getByRole('button', { name: /claude-haiku-5/ }))
    expect(within(sheet).getByText('Switch han to claude-haiku-5?')).toBeInTheDocument()
    await user.click(within(sheet).getByRole('button', { name: 'Switch' }))
    expect(onApply).toHaveBeenCalledWith('claude-haiku-5')
  })

  it('says it is loading, and offers no rows yet', () => {
    const { sheet } = show({}, { data: undefined, isLoading: true, isError: false })
    expect(within(sheet).getByText('Loading models from the authenticated agent…')).toBeInTheDocument()
    expect(rowsOf(sheet)).toHaveLength(0)
  })

  it('says to sign in when the agent has no authenticated catalog yet (409 authentication_required)', () => {
    const error = Object.assign(new Error('the agent has not reported an authenticated model catalog yet'), { status: 409, code: 'authentication_required' })
    const { sheet } = show({}, { data: undefined, isLoading: false, isError: true, error })
    expect(within(sheet).getByRole('alert')).toHaveTextContent('Sign in to see models.')
    // Nothing to choose: only the current model, disabled.
    expect(rowsOf(sheet).every((b) => (b as HTMLButtonElement).disabled)).toBe(true)
  })

  it('keeps the general wording for any other catalog failure', () => {
    const { sheet } = show({}, { data: undefined, isLoading: false, isError: true, error: new Error('boom') })
    expect(within(sheet).getByRole('alert')).toHaveTextContent('No authenticated model catalog is available yet.')
    expect(within(sheet).queryByText(/Sign in to see models/)).not.toBeInTheDocument()
  })

  it('cannot be left while the change is being sent', async () => {
    const user = userEvent.setup()
    const onApply = vi.fn()
    const onClose = vi.fn()
    const { rerender } = render(<ModelSheet open agent={base} catalog={catalog} applying={false} onApply={onApply} onClose={onClose} />)
    await user.click(screen.getByRole('button', { name: /Fable 5\.2/ }))
    rerender(<ModelSheet open agent={base} catalog={catalog} applying onApply={onApply} onClose={onClose} />)
    expect(screen.getByRole('button', { name: 'Cancel' })).toBeDisabled()
    expect(screen.getByRole('button', { name: 'Switch' })).toBeDisabled()
    await user.keyboard('{Escape}')
    expect(onClose).not.toHaveBeenCalled()
  })
})

describe('ModelSheet — custom endpoints', () => {
  const endpoint: Partial<Agent> = {
    runtime: 'hermes',
    model: 'acme/large-1',
    inference: { baseURL: 'https://llm.example.test/v1', api: 'openai', model: 'acme/large-1', credentialSecret: 's', credentialKey: 'k' },
  }
  const openRouter: Partial<Agent> = {
    runtime: 'codex',
    model: 'openai/gpt-4.1-mini',
    inference: { baseURL: 'https://openrouter.ai/api/v1', api: 'openai', model: 'openai/gpt-4.1-mini', credentialSecret: 's', credentialKey: 'k' },
  }

  it('offers the endpoint model field, not a list, at a font size iOS does not zoom', () => {
    const { sheet } = show(endpoint, empty)
    const input = within(sheet).getByLabelText('Endpoint model ID')
    expect(input).toHaveValue('acme/large-1')
    expect(input.className).toContain('text-base')
    expect(within(sheet).queryByRole('list')).not.toBeInTheDocument()
    expect(within(sheet).queryByText(/Loading models/)).not.toBeInTheDocument()
  })

  it('disables Apply for an empty or unchanged id, and confirms a new one before sending it trimmed', async () => {
    const user = userEvent.setup()
    const { sheet, onApply } = show(endpoint, empty)
    const input = within(sheet).getByLabelText('Endpoint model ID')
    const apply = () => within(sheet).getByRole('button', { name: 'Apply' })
    expect(apply()).toBeDisabled()
    await user.clear(input)
    expect(apply()).toBeDisabled()
    await user.type(input, ' acme/small-2 ')
    expect(apply()).toBeEnabled()
    await user.click(apply())
    expect(onApply).not.toHaveBeenCalled()
    expect(within(sheet).getByText('Switch han to acme/small-2?')).toBeInTheDocument()
    await user.click(within(sheet).getByRole('button', { name: 'Switch' }))
    expect(onApply).toHaveBeenCalledWith('acme/small-2')
  })

  it('keeps the OpenRouter id validation for a direct Codex route', async () => {
    const user = userEvent.setup()
    const { sheet } = show(openRouter, empty)
    const input = within(sheet).getByLabelText('Endpoint model ID')
    await user.clear(input)
    await user.type(input, 'invalid')
    expect(within(sheet).getByRole('button', { name: 'Apply' })).toBeDisabled()
    await user.clear(input)
    await user.type(input, 'cohere/north-mini-code:free')
    expect(within(sheet).getByRole('button', { name: 'Apply' })).toBeEnabled()
  })

  it('closes from Cancel', async () => {
    const user = userEvent.setup()
    const { sheet, onClose } = show(endpoint, empty)
    await user.click(within(sheet).getByRole('button', { name: 'Cancel' }))
    expect(onClose).toHaveBeenCalledTimes(1)
  })
})

describe('what a model change does, by phase', () => {
  it.each<[AgentPhase, string]>([
    ['Running', "This restarts han's pod; work in progress is interrupted."],
    ['Starting', "This restarts han's pod; work in progress is interrupted."],
    ['Restarting', "This restarts han's pod; work in progress is interrupted."],
    ['Failed', 'This starts han.'],
    ['Stopped', 'Saved now; used the next time han starts.'],
    ['NeedsAuth', 'Saved now; used the next time han starts.'],
    ['MemoryExhausted', 'Saved now; used the next time han starts.'],
  ])('%s', (phase, note) => {
    expect(modelChangeNote({ ...base, phase })).toBe(note)
  })

  it.each<[AgentPhase, string, string]>([
    ['Running', "This restarts han's pod; work in progress is interrupted.", '✓ running'],
    ['Failed', 'This starts han.', '✓ current'],
    ['Stopped', 'Saved now; used the next time han starts.', '✓ current'],
  ])('the sheet says it for a %s agent, in the list and on the confirm step', async (phase, note, mark) => {
    const user = userEvent.setup()
    const { sheet } = show({ phase })
    expect(within(sheet).getByText(note)).toBeInTheDocument()
    expect(within(sheet).getByRole('button', { name: /Opus 5/ })).toHaveTextContent(mark)
    await user.click(within(sheet).getByRole('button', { name: /Fable 5\.2/ }))
    expect(within(sheet).getByText(note)).toBeInTheDocument()
  })
})

describe('agentModelLabel', () => {
  it('uses the catalog name when it is at hand, the id otherwise, and says when there is none', () => {
    expect(agentModelLabel(base, catalog.data?.models)).toBe('Opus 5')
    expect(agentModelLabel(base)).toBe('claude-opus-5')
    expect(agentModelLabel({ ...base, currentModel: 'claude-fable-5-2' }, catalog.data?.models)).toBe('Fable 5.2')
    expect(agentModelLabel({ ...base, model: '' })).toBe('Harness default')
  })
})
