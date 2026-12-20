import { describe, it, expect, vi } from 'vitest'
import { render, screen } from '@testing-library/react'
import userEvent from '@testing-library/user-event'
import { AuthSection } from './AuthSection'
import { initialWizardState } from './types'
import type { RuntimeDescriptor } from '../../lib/types'
import { OPENROUTER_INFERENCE_URL } from '../../lib/openrouter-inference'
import { wizardSubscriptionUsage } from '../../lib/runtime-contract'

/** A runtime contract that declares the custom-inference-endpoint feature. */
const hermesContract: RuntimeDescriptor = {
  id: 'hermes',
  name: 'Hermes',
  contractVersion: '1.0',
  profile: 'interactive-tmux-v1',
  cancellation: 'notify_only',
  features: ['model-catalog', 'custom-inference-endpoint'],
  authModes: [{ id: 'api-key', name: 'OpenRouter API key', flow: 'api-key', inputField: 'openrouterApiKey', channels: ['telegram'] }],
} as RuntimeDescriptor

const hermesState = () => ({
  ...initialWizardState([]),
  runtime: 'hermes',
  authType: 'api-key' as const,
  runtimeContract: hermesContract,
  runtimes: [hermesContract],
})

describe('AuthSection', () => {
  it('offers Codex OpenRouter as an explicit route and clears credentials when switching', async () => {
    const user = userEvent.setup()
    const set = vi.fn()
    const codexContract: RuntimeDescriptor = { ...hermesContract, id: 'codex', name: 'Codex' }
    render(<AuthSection state={{ ...initialWizardState([]), runtime: 'codex', runtimeContract: codexContract }} set={set} />)
    await user.selectOptions(screen.getByLabelText('Model source'), 'openrouter')
    expect(set).toHaveBeenCalledWith('inferenceEnabled', true)
    expect(set).toHaveBeenCalledWith('inferenceBaseURL', OPENROUTER_INFERENCE_URL)
    expect(set).toHaveBeenCalledWith('inferenceApiKey', '')
  })
  it('switching auth type to api-key clears telegramEnabled', async () => {
    const user = userEvent.setup()
    const set = vi.fn()
    render(
      <AuthSection
        state={{ ...initialWizardState([]), telegramEnabled: true }}
        set={set}
      />,
    )
    const authSelect = screen.getByLabelText('Authentication')
    await user.selectOptions(authSelect, 'api-key')
    // Verify both setter calls fired (order may vary).
    const calls = set.mock.calls.map((c) => c[0])
    expect(calls).toContain('authType')
    expect(calls).toContain('telegramEnabled')
    const telegramCall = set.mock.calls.find((c) => c[0] === 'telegramEnabled')
    expect(telegramCall?.[1]).toBe(false)
  })

  it('renders the API-key input only when authType === "api-key"', () => {
    const { rerender } = render(
      <AuthSection state={initialWizardState([])} set={vi.fn()} />,
    )
    expect(screen.queryByLabelText(/anthropic api key/i)).not.toBeInTheDocument()

    rerender(
      <AuthSection
        state={{ ...initialWizardState([]), authType: 'api-key' }}
        set={vi.fn()}
      />,
    )
    expect(screen.getByLabelText(/anthropic api key/i)).toBeInTheDocument()
  })

  it('uses device login by default for Codex and never asks for auth.json', () => {
    render(
      <AuthSection
        state={{ ...initialWizardState([]), runtime: 'codex' }}
        set={vi.fn()}
      />,
    )
    expect(screen.getByText(/Kyber will show a device code/i)).toBeInTheDocument()
    expect(screen.queryByText(/auth\.json/i)).not.toBeInTheDocument()
  })

  it('shows an OpenAI key field for Codex api-key mode', () => {
    render(
      <AuthSection
        state={{ ...initialWizardState([]), runtime: 'codex', authType: 'api-key' }}
        set={vi.fn()}
      />,
    )
    expect(screen.getByLabelText(/openai api key/i)).toBeInTheDocument()
    expect(screen.queryByLabelText(/anthropic api key/i)).not.toBeInTheDocument()
  })

  it('offers every declared channel to a Hermes api-key agent', () => {
    const state = {
      ...initialWizardState([]),
      runtime: 'hermes',
      authType: 'api-key' as const,
      runtimes: [{
        id: 'hermes', name: 'Hermes', contractVersion: '1.0', profile: 'interactive-tmux-v1',
        cancellation: 'notify_only', features: [],
        authModes: [{ id: 'api-key' as const, name: 'OpenRouter API key', flow: 'api-key', inputField: 'openrouterApiKey', channels: ['telegram', 'discord', 'slack'] as Array<'telegram' | 'discord' | 'slack'> }],
      }],
    }
    render(<AuthSection state={state} set={vi.fn()} />)
    expect(screen.getByText('Telegram')).toBeInTheDocument()
    expect(screen.getByText('Discord')).toBeInTheDocument()
    expect(screen.getByText('Slack')).toBeInTheDocument()
  })

  it('renders the Telegram bot-token input when the selected mode supports Telegram and it is enabled', () => {
    const { rerender } = render(
      <AuthSection
        state={{ ...initialWizardState([]), telegramEnabled: false }}
        set={vi.fn()}
      />,
    )
    expect(screen.queryByLabelText(/telegram bot token/i)).not.toBeInTheDocument()

    rerender(
      <AuthSection
        state={{ ...initialWizardState([]), telegramEnabled: true }}
        set={vi.fn()}
      />,
    )
    expect(screen.getByLabelText(/telegram bot token/i)).toBeInTheDocument()
  })

  // ---- Discord (kyber#664) ----

  it('keeps Discord collapsed until it is checked', () => {
    const { rerender } = render(
      <AuthSection state={initialWizardState([])} set={vi.fn()} />,
    )
    // The checkbox is offered, but none of its six fields cost the user
    // any scrolling until they ask for it.
    expect(screen.getByText('Discord')).toBeInTheDocument()
    expect(screen.queryByLabelText(/discord bot token/i)).not.toBeInTheDocument()

    rerender(
      <AuthSection
        state={{ ...initialWizardState([]), discordEnabled: true }}
        set={vi.fn()}
      />,
    )
    expect(screen.getByLabelText(/discord bot token/i)).toBeInTheDocument()
    expect(screen.getByLabelText(/who can talk to it/i)).toBeInTheDocument()
    expect(screen.getByLabelText(/only when mentioned/i)).toBeInTheDocument()
  })

  it('says Discord can be set up later, since it needs a bot that already exists', () => {
    render(
      <AuthSection
        state={{ ...initialWizardState([]), discordEnabled: true }}
        set={vi.fn()}
      />,
    )
    expect(screen.getByText(/Comms tab/i)).toBeInTheDocument()
  })

  it('switching auth type to api-key clears Discord too', async () => {
    const user = userEvent.setup()
    const set = vi.fn()
    render(
      <AuthSection
        state={{ ...initialWizardState([]), discordEnabled: true }}
        set={set}
      />,
    )
    await user.selectOptions(screen.getByLabelText('Authentication'), 'api-key')
    const discordCall = set.mock.calls.find((c) => c[0] === 'discordEnabled')
    expect(discordCall?.[1]).toBe(false)
  })

  it('routes the mention-only toggle through the boolean setter, not the text one', async () => {
    const user = userEvent.setup()
    const set = vi.fn()
    render(
      <AuthSection
        state={{ ...initialWizardState([]), discordEnabled: true }}
        set={set}
      />,
    )
    await user.click(screen.getByLabelText(/only when mentioned/i))
    const call = set.mock.calls.find((c) => c[0] === 'discordMentionOnly')
    expect(call?.[1]).toBe(true)
  })

  it('waits for a prepared PKCE link before showing the code input', async () => {
    const { rerender } = render(
      <AuthSection state={initialWizardState([])} set={vi.fn()} />,
    )
    expect(screen.queryByLabelText(/paste authorization code/i)).not.toBeInTheDocument()

    rerender(
      <AuthSection
        state={{ ...initialWizardState([]), pkceVerifier: 'abc123', pkceState: 'attempt-state' }}
        set={vi.fn()}
      />,
    )
    expect(await screen.findByLabelText(/paste authorization code/i)).toBeInTheDocument()
  })

  // The block is contract-driven, not hardcoded to a runtime id: a harness
  // that does not declare the feature ignores spec.inference, and offering it
  // there would produce a setting the agent silently drops.
  it('offers the inference endpoint only for runtimes that declare the feature', () => {
    const withoutFeature = {
      ...hermesState(),
      runtimeContract: { ...hermesContract, features: ['model-catalog'] } as RuntimeDescriptor,
    }
    const { rerender } = render(<AuthSection state={withoutFeature} set={vi.fn()} />)
    expect(screen.queryByLabelText(/use a custom inference endpoint/i)).not.toBeInTheDocument()

    rerender(<AuthSection state={hermesState()} set={vi.fn()} />)
    expect(screen.getByLabelText(/use a custom inference endpoint/i)).toBeInTheDocument()
  })

  it('keeps the endpoint fields hidden until the operator opts in', async () => {
    const user = userEvent.setup()
    const set = vi.fn()
    const { rerender } = render(<AuthSection state={hermesState()} set={set} />)
    expect(screen.queryByLabelText(/endpoint url/i)).not.toBeInTheDocument()

    await user.click(screen.getByLabelText(/use a custom inference endpoint/i))
    expect(set).toHaveBeenCalledWith('inferenceEnabled', true)

    rerender(<AuthSection state={{ ...hermesState(), inferenceEnabled: true }} set={set} />)
    expect(screen.getByLabelText(/endpoint url/i)).toBeInTheDocument()
    // The key is entered as a value, not as the name of a Secret the operator
    // had to create themselves with kubectl.
    expect(screen.getByLabelText(/endpoint api key/i)).toBeInTheDocument()
    expect(screen.queryByLabelText(/^OpenRouter API key$/i)).not.toBeInTheDocument()
    expect(screen.queryByText(/OpenRouter \(direct\)/i)).not.toBeInTheDocument()
  })

  it('explains the direct OpenRouter billing and policy boundary for Hermes', () => {
    render(<AuthSection state={hermesState()} set={vi.fn()} />)
    expect(screen.getByLabelText(/^OpenRouter API key$/i)).toBeInTheDocument()
    expect(screen.getByText(/Model source: OpenRouter \(direct\)/i)).toBeInTheDocument()
    expect(screen.getByText(/subscription does not cover/i)).toBeInTheDocument()
    expect(screen.getByRole('link', { name: /OpenRouter guardrails and privacy/i })).toHaveAttribute('href', 'https://openrouter.ai/docs/guides/features/guardrails/overview')
  })
})

// MAT-237: the operator's consent to store subscription usage in Kyber.
describe('AuthSection subscription usage', () => {
  const label = 'Store subscription usage in Kyber'
  const descriptor = (id: string, features: string[], flow: string): RuntimeDescriptor => ({
    id, name: id, contractVersion: '1.0', profile: 'interactive-tmux-v1', cancellation: 'notify_only', features,
    authModes: [
      { id: 'oauth', name: 'Subscription', flow, channels: ['telegram'] },
      { id: 'api-key', name: 'API key', flow: 'api-key', inputField: 'anthropicApiKey', channels: ['slack'] },
    ],
  })
  const stateFor = (contract: RuntimeDescriptor, overrides: Partial<ReturnType<typeof initialWizardState>> = {}) => ({
    ...initialWizardState([]), runtime: contract.id, runtimeContract: contract, runtimes: [contract], ...overrides,
  })
  const claude = descriptor('claude-code', ['model-catalog', 'subscription-limits'], 'authorization-code')
  const codex = descriptor('codex', ['model-catalog', 'subscription-limits', 'custom-inference-endpoint'], 'device-code')

  it.each([['Claude Code OAuth', claude], ['Codex ChatGPT sign-in', codex]])('is shown checked by default for %s', (_name, contract) => {
    render(<AuthSection state={stateFor(contract)} set={vi.fn()} />)
    expect(screen.getByRole('checkbox', { name: new RegExp(label) })).toBeChecked()
    expect(screen.getByText('Stores the account email and usage percentages.')).toBeInTheDocument()
  })

  it('toggling reports the new value', async () => {
    const user = userEvent.setup()
    const set = vi.fn()
    const { rerender } = render(<AuthSection state={stateFor(claude)} set={set} />)
    await user.click(screen.getByRole('checkbox', { name: new RegExp(label) }))
    expect(set).toHaveBeenCalledWith('subscriptionUsageEnabled', false)
    rerender(<AuthSection state={stateFor(claude, { subscriptionUsageEnabled: false })} set={set} />)
    expect(screen.getByRole('checkbox', { name: new RegExp(label) })).not.toBeChecked()
    await user.click(screen.getByRole('checkbox', { name: new RegExp(label) }))
    expect(set).toHaveBeenCalledWith('subscriptionUsageEnabled', true)
  })

  it.each([
    ['API-key auth', stateFor(claude, { authType: 'api-key' })],
    ['a custom inference endpoint', stateFor(codex, { inferenceEnabled: true })],
    ['a harness that does not declare the feature', stateFor(descriptor('claude-code', ['model-catalog'], 'authorization-code'))],
    ['an older control plane (legacy contracts)', initialWizardState([])],
  ])('is hidden for %s', (_name, state) => {
    render(<AuthSection state={state} set={vi.fn()} />)
    expect(screen.queryByRole('checkbox', { name: new RegExp(label) })).not.toBeInTheDocument()
  })

  it('sends the field only where the setting applies', () => {
    expect(wizardSubscriptionUsage(stateFor(claude))).toEqual({ enabled: true })
    expect(wizardSubscriptionUsage(stateFor(codex, { subscriptionUsageEnabled: false }))).toEqual({ enabled: false })
    expect(wizardSubscriptionUsage(stateFor(claude, { authType: 'api-key', subscriptionUsageEnabled: false }))).toBeUndefined()
    expect(wizardSubscriptionUsage(stateFor(codex, { inferenceEnabled: true, subscriptionUsageEnabled: false }))).toBeUndefined()
    expect(wizardSubscriptionUsage(initialWizardState([]))).toBeUndefined()
  })
})
