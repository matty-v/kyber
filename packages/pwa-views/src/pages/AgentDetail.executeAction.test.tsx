import { describe, it, expect, vi, beforeEach } from 'vitest'

// Effort behavior is tested in ReasoningEffort.test.tsx; page tests keep their
// existing isolated hooks and do not establish an authenticated cluster.
vi.mock('../components/ReasoningEffort', () => ({ AgentEffortSettings: () => null, CreateEffortSelect: () => null }))
import { act, render, screen, within, waitFor } from '@testing-library/react'
import userEvent from '@testing-library/user-event'
import { MemoryRouter, Route, Routes, useLocation } from 'react-router-dom'
import type { Agent } from '../lib/types'

// kyber#26, second review round. The kind→endpoint mapping lives in a tested
// helper (lifecycleActionEndpoint), but Chewie's re-review pointed out the fix
// was half a fix: nothing pinned the seam that CONSUMES it. Replacing
// `isLifecycleKind(pending) ? lifecycleActionEndpoint(pending) : pending` with a
// bare `pending` left 670/670 vitest green, tsc clean and lint clean — and
// restored the dead button the whole issue exists to prevent, because
// 'retry-startup' is not an endpoint any mutation answers to.
//
// This mounts the real page and drives the real click path, so that edit reds.

// vi.hoisted: vi.mock's factory is lifted above the imports, so anything it
// closes over has to be hoisted with it.
const { reauthorizeOAuth, forceAuth, startAgent, restartAgent, switchAgentRuntime, reauthorizeAPIKey, setSubscriptionUsage, setAgentModel, idleMutation, effectiveModelList, agentModels } = vi.hoisted(() => ({
  setAgentModel: { mutate: vi.fn(), mutateAsync: vi.fn(), isPending: false },
  setSubscriptionUsage: { mutate: vi.fn(), mutateAsync: vi.fn(), isPending: false },
  reauthorizeOAuth: { mutate: vi.fn(), mutateAsync: vi.fn(), isPending: false },
  forceAuth: { mutate: vi.fn(), mutateAsync: vi.fn(), isPending: false },
  startAgent: { mutate: vi.fn(), mutateAsync: vi.fn(), isPending: false },
  restartAgent: { mutate: vi.fn(), mutateAsync: vi.fn(), isPending: false },
  switchAgentRuntime: { mutate: vi.fn(), mutateAsync: vi.fn(), isPending: false },
  reauthorizeAPIKey: { mutate: vi.fn(), mutateAsync: vi.fn(), isPending: false },
  idleMutation: () => ({ mutate: vi.fn(), mutateAsync: vi.fn(), isPending: false }),
  effectiveModelList: {
    models: [], claudeCodeVersions: [], codexVersions: [], hermesVersions: [],
    source: 'empty' as const, isLoading: false,
  },
  agentModels: vi.fn((): { data: { models: { id: string; displayName: string; contextWindow: number; contextWindowKnown: boolean }[] } | undefined; isLoading: boolean; isError: boolean } => ({ data: undefined, isLoading: false, isError: false })),
}))

vi.mock('../hooks/useAPI', () => ({
  useAgent: vi.fn(),
  useStartAgent: () => startAgent,
  useRestartAgent: () => restartAgent,
  useStopAgent: idleMutation,
  useRestartAgentSession: idleMutation,
  useCompactAgentSession: idleMutation,
  useForceNeedsAuthAgent: () => forceAuth,
  useRepairAgentRuntime: idleMutation,
  useSwitchAgentRuntime: () => switchAgentRuntime,
  useAgentExports: () => ({ data: [], isLoading: false }),
  useStartAgentExport: idleMutation,
  useCancelAgentExport: idleMutation,
  useExportDownloadLink: idleMutation,
  useDeleteArchive: idleMutation,
  useAgentImports: () => ({ data: [], isLoading: false }),
  useCancelAgentImport: idleMutation,
  useSetAgentModel: () => setAgentModel,
  useAgentModels: agentModels,
  useSetAgentRuntimeVersion: idleMutation,
  useSetAgentResources: idleMutation,
  useAgentResourceOptions: () => ({ data: {
    machine: 'worker-1', provider: 'gce', currentCPU: '1', currentMemory: '2Gi',
    availableCPU: '4', availableMemory: '8Gi', minimumCPU: '100m', minimumMemory: '128Mi',
    cpuStep: '50m', memoryStep: '128Mi',
    cpu: [{ value: '1' }, { value: '2' }], memory: [{ value: '2Gi' }, { value: '4Gi' }],
  }, isLoading: false, isError: false }),
  useAgentDiskOptions: () => ({ data: { supported: false, reason: 'Test storage', currentTargetGiB: 50, stepGiB: 1, suggestedTargetsGiB: [] }, isLoading: false, isError: false }),
  useIncreaseAgentDisk: idleMutation,
  usePatchAgent: idleMutation,
  useUpdateAgentProfile: idleMutation,
  useUploadAgentAvatar: idleMutation,
  useDeleteAgentAvatar: idleMutation,
  useSetSessionResume: idleMutation,
  useSetRequestReplyEnabled: idleMutation,
  useSetSubscriptionUsage: () => setSubscriptionUsage,
  useSetPublicCapabilities: idleMutation,
  useAgentSkills: () => ({ data: null, isLoading: false, isError: false }),
  useDeleteAgent: idleMutation,
  useReauthorizeAgent: () => reauthorizeOAuth,
  useReauthorizeAPIKey: () => reauthorizeAPIKey,
  useStartCodexDeviceAuth: idleMutation,
  useCodexDeviceAuthStatus: () => ({ data: { state: 'absent' }, isLoading: false }),
  useTokenUsage: () => ({ data: undefined }),
  useComputeConfig: vi.fn(() => ({ data: undefined })),
}))
vi.mock('../lib/models', () => ({ useEffectiveModelList: () => effectiveModelList }))
vi.mock('../components/TerminalPeek', () => ({
  AgentTerminalPeek: ({ agentName, hasPod }: { agentName: string; hasPod: boolean }) => (
    <div data-testid="agent-terminal-peek" data-agent-name={agentName} data-has-pod={String(hasPod)} />
  ),
}))
// The pending-question stream (MAT-259) needs a cluster; page tests record how
// the page asks for it and answer "asking" only while it is enabled.
const pendingQuestionCalls: [string, boolean][] = []
vi.mock('../hooks/usePendingQuestion', () => ({
  usePendingQuestion: (name: string, enabled: boolean) => {
    pendingQuestionCalls.push([name, enabled])
    return enabled
      ? { status: 'pending', question: { id: 'toolu_1', kind: 'question', askedAt: '2026-12-28T10:00:00Z', questions: [{ index: 0, text: 'Which database?', options: [{ label: 'Postgres' }], multiSelect: false }] } }
      : { status: 'none' }
  },
  // The card can answer the question; nothing here sends one.
  useAnswerPendingQuestion: () => async () => ({ kind: 'failed', message: 'not sent in this test' }),
}))

// The message box and the interrupt need a cluster; nothing here sends either.
vi.mock('../hooks/useSessionInput', () => ({
  useSendAgentMessage: () => async () => ({ kind: 'error', message: 'not sent in this test' }),
  useInterruptAgent: () => async () => ({ kind: 'error', message: 'not sent in this test' }),
}))

import * as useAPIModule from '../hooks/useAPI'
import { AgentDetail } from './AgentDetail'
import { RoutePrefixProvider } from '../lib/route-prefix'
import { ClusterProvider } from '../lib/cluster-context'

// Radix menus/dialogs lean on a few browser APIs jsdom doesn't implement.
if (typeof Element !== 'undefined') {
  if (typeof Element.prototype.scrollIntoView !== 'function')
    Element.prototype.scrollIntoView = function () {}
  if (typeof Element.prototype.hasPointerCapture !== 'function')
    Element.prototype.hasPointerCapture = function () {
      return false
    }
  if (typeof Element.prototype.releasePointerCapture !== 'function')
    Element.prototype.releasePointerCapture = function () {}
}
if (typeof globalThis.ResizeObserver === 'undefined') {
  globalThis.ResizeObserver = class {
    observe() {}
    unobserve() {}
    disconnect() {}
  }
}

const needsAuthAgent: Agent = {
  id: 'lando',
  phase: 'NeedsAuth',
  machine: 'falcon',
  runtime: 'claude-code',
  model: 'claude-opus-5',
  resources: { cpu: '1', memory: '1Gi', disk: '10Gi' },
  status: {} as Agent['status'],
  createdAt: '2026-08-09T11:37:00Z',
}

describe('AgentDetail executeAction — NeedsAuth Restart pod (kyber#26)', () => {
  beforeEach(() => {
    vi.clearAllMocks()
    effectiveModelList.hermesVersions = []
    vi.mocked(useAPIModule.useAgent).mockReturnValue({
      data: needsAuthAgent,
      isLoading: false,
      error: null,
    } as ReturnType<typeof useAPIModule.useAgent>)
  })

  it('does not advertise or query model selection for an unsupported runtime', () => {
    vi.mocked(useAPIModule.useAgent).mockReturnValue({
      data: {
        ...needsAuthAgent,
        id: 'fixed',
        phase: 'Running',
        runtime: 'fixed-harness',
        model: '',
        runtimeContract: {
          id: 'fixed-harness', name: 'Fixed harness', contractVersion: '1.0',
          profile: 'interactive-tmux-v1', cancellation: 'notify_only', features: [], authModes: [],
        },
      },
      isLoading: false,
      error: null,
    } as ReturnType<typeof useAPIModule.useAgent>)
    render(
      <MemoryRouter initialEntries={['/agents/fixed/general']}>
        <Routes>
          <Route path="/agents/:name/:section" element={<AgentDetail />} />
        </Routes>
      </MemoryRouter>,
    )

    expect(screen.queryByRole('button', { name: 'Model' })).not.toBeInTheDocument()
    expect(screen.queryByText('Model')).not.toBeInTheDocument()
    expect(screen.getByText('Harness version and compute allocation.')).toBeInTheDocument()
    expect(agentModels).toHaveBeenCalledWith('fixed', false)
  })

  it('lets an OpenRouter endpoint agent change model without a built-in catalog', async () => {
    const user = userEvent.setup()
    vi.mocked(useAPIModule.useAgent).mockReturnValue({
      data: { ...needsAuthAgent, phase: 'Running', runtime: 'codex', model: 'openai/gpt-4.1-mini',
        inference: { baseURL: 'https://openrouter.ai/api/v1', api: 'openai', model: 'openai/gpt-4.1-mini', credentialSecret: 'test-key', credentialKey: 'api-key' },
        runtimeContract: { id: 'codex', name: 'Codex', contractVersion: '1.0', profile: 'interactive-tmux-v1',
          cancellation: 'notify_only', features: ['model-catalog'], authModes: [{ id: 'api-key', name: 'API key', flow: 'api-key' }],
        },
      }, isLoading: false, error: null,
    } as ReturnType<typeof useAPIModule.useAgent>)
    render(<MemoryRouter initialEntries={['/agents/lando/general']}>
      <Routes><Route path="/agents/:name/:section" element={<AgentDetail />} /></Routes>
    </MemoryRouter>)
    await user.click(screen.getByRole('button', { name: 'Model' }))
    expect(agentModels).toHaveBeenCalledWith('lando', false)
    expect(screen.getByLabelText('Endpoint model ID')).toHaveValue('openai/gpt-4.1-mini')
    await user.clear(screen.getByLabelText('Endpoint model ID'))
    await user.type(screen.getByLabelText('Endpoint model ID'), 'invalid')
    expect(screen.getByRole('button', { name: 'Apply' })).toBeDisabled()
    await user.clear(screen.getByLabelText('Endpoint model ID'))
    await user.type(screen.getByLabelText('Endpoint model ID'), 'cohere/north-mini-code:free')
    expect(screen.getByRole('button', { name: 'Apply' })).toBeEnabled()
    // Apply asks first, saying what the change does to a running agent.
    await user.click(screen.getByRole('button', { name: 'Apply' }))
    expect(setAgentModel.mutateAsync).not.toHaveBeenCalled()
    const sheet = screen.getByRole('dialog', { name: 'Model for lando' })
    expect(within(sheet).getByText('Switch lando to cohere/north-mini-code:free?')).toBeInTheDocument()
    expect(within(sheet).getByText("This restarts lando's pod; work in progress is interrupted.")).toBeInTheDocument()
    await user.click(within(sheet).getByRole('button', { name: 'Switch' }))
    expect(setAgentModel.mutateAsync).toHaveBeenCalledWith({ name: 'lando', model: 'cohere/north-mini-code:free' })
    await waitFor(() => expect(screen.queryByRole('dialog')).not.toBeInTheDocument())
  })

  it('changes a catalog agent\'s model from the header chip, through the confirm step', async () => {
    const user = userEvent.setup()
    agentModels.mockReturnValue({ data: { models: [
      { id: 'claude-opus-5', displayName: 'Opus 5', contextWindow: 200000, contextWindowKnown: true },
      { id: 'claude-fable-5-2', displayName: 'Fable 5.2', contextWindow: 1000000, contextWindowKnown: true },
    ] }, isLoading: false, isError: false })
    vi.mocked(useAPIModule.useAgent).mockReturnValue({
      data: { ...needsAuthAgent, phase: 'Running',
        runtimeContract: { id: 'claude-code', name: 'Claude Code', contractVersion: '1.0', profile: 'interactive-tmux-v1',
          cancellation: 'notify_only', features: ['model-catalog'], authModes: [] },
      }, isLoading: false, error: null,
    } as ReturnType<typeof useAPIModule.useAgent>)
    render(<MemoryRouter initialEntries={['/agents/lando/general']}>
      <Routes><Route path="/agents/:name/:section" element={<AgentDetail />} /></Routes>
    </MemoryRouter>)
    // The chip names the running model and opens the same sheet as General → Runtime → Model.
    await user.click(screen.getByTestId('model-chip'))
    expect(agentModels).toHaveBeenLastCalledWith('lando', true)
    const sheet = screen.getByRole('dialog', { name: 'Model for lando' })
    expect(within(sheet).getByRole('button', { name: /Opus 5/ })).toBeDisabled()
    await user.click(within(sheet).getByRole('button', { name: /Fable 5\.2/ }))
    expect(within(sheet).getByText('Switch lando to Fable 5.2?')).toBeInTheDocument()
    await user.click(within(sheet).getByRole('button', { name: 'Switch' }))
    expect(setAgentModel.mutateAsync).toHaveBeenCalledWith({ name: 'lando', model: 'claude-fable-5-2' })
    agentModels.mockReturnValue({ data: undefined, isLoading: false, isError: false })
  })

  it('switches a running agent to a configured compatible harness', async () => {
    const user = userEvent.setup()
    vi.mocked(useAPIModule.useAgent).mockReturnValue({
      data: { ...needsAuthAgent, id: 'switcher', phase: 'Running', runtime: 'codex', authType: 'oauth' },
      isLoading: false, error: null,
    } as ReturnType<typeof useAPIModule.useAgent>)
    vi.mocked(useAPIModule.useComputeConfig).mockReturnValue({
      data: { runtimes: [
        { id: 'codex', name: 'Codex', contractVersion: '1.0', profile: 'interactive-tmux-v1', cancellation: 'notify_only', features: [], authModes: [{ id: 'oauth', name: 'Subscription', flow: 'device-code' }] },
        { id: 'claude-code', name: 'Claude Code', contractVersion: '1.0', profile: 'interactive-tmux-v1', cancellation: 'notify_only', features: ['job-turn-hooks'], authModes: [{ id: 'oauth', name: 'Subscription', flow: 'authorization-code' }] },
      ] },
    } as ReturnType<typeof useAPIModule.useComputeConfig>)
    render(
      <MemoryRouter initialEntries={['/agents/switcher/general']}>
        <Routes><Route path="/agents/:name/:section" element={<AgentDetail />} /></Routes>
      </MemoryRouter>,
    )
    await user.click(screen.getByRole('button', { name: 'Switch harness' }))
    // The harness form is the only dialog: a generic confirm stacked on top of
    // it swallowed the click and fired with no target (MAT-85).
    expect(screen.queryByText('Switch-runtime agent?')).toBeNull()
    expect(screen.queryByRole('button', { name: 'Confirm' })).toBeNull()
    await user.selectOptions(screen.getByLabelText('Target harness'), 'claude-code')
    await user.click(screen.getAllByRole('button', { name: 'Switch harness' }).at(-1)!)
    expect(switchAgentRuntime.mutateAsync).toHaveBeenCalledWith({ name: 'switcher', runtime: 'claude-code', authType: 'oauth' })
  })

  it('offers Switch harness from the More menu', async () => {
    const user = userEvent.setup()
    vi.mocked(useAPIModule.useAgent).mockReturnValue({
      data: { ...needsAuthAgent, id: 'switcher', phase: 'Running', runtime: 'codex', authType: 'oauth' },
      isLoading: false, error: null,
    } as ReturnType<typeof useAPIModule.useAgent>)
    vi.mocked(useAPIModule.useComputeConfig).mockReturnValue({
      data: { runtimes: [
        { id: 'codex', name: 'Codex', contractVersion: '1.0', profile: 'interactive-tmux-v1', cancellation: 'notify_only', features: [], authModes: [{ id: 'oauth', name: 'Subscription', flow: 'device-code' }] },
        { id: 'claude-code', name: 'Claude Code', contractVersion: '1.0', profile: 'interactive-tmux-v1', cancellation: 'notify_only', features: [], authModes: [{ id: 'oauth', name: 'Subscription', flow: 'authorization-code' }] },
      ] },
    } as ReturnType<typeof useAPIModule.useComputeConfig>)
    render(
      <MemoryRouter initialEntries={['/agents/switcher/overview']}>
        <Routes><Route path="/agents/:name/:section" element={<AgentDetail />} /></Routes>
      </MemoryRouter>,
    )
    await user.click(screen.getByRole('button', { name: 'More actions' }))
    await user.click(await screen.findByRole('menuitem', { name: 'Switch harness' }))
    expect(screen.queryByRole('button', { name: 'Confirm' })).toBeNull()
    await user.selectOptions(screen.getByLabelText('Target harness'), 'claude-code')
    await user.click(screen.getByRole('button', { name: 'Switch harness' }))
    expect(switchAgentRuntime.mutateAsync).toHaveBeenCalledWith({ name: 'switcher', runtime: 'claude-code', authType: 'oauth' })
  })

  it('switches a subscription agent to an API-key-only harness by choosing its mode', async () => {
    const user = userEvent.setup()
    switchAgentRuntime.mutateAsync.mockClear()
    vi.mocked(useAPIModule.useAgent).mockReturnValue({
      data: { ...needsAuthAgent, id: 'switcher', phase: 'Running', runtime: 'claude-code', authType: 'oauth' },
      isLoading: false, error: null,
    } as ReturnType<typeof useAPIModule.useAgent>)
    vi.mocked(useAPIModule.useComputeConfig).mockReturnValue({
      data: { runtimes: [
        { id: 'claude-code', name: 'Claude Code', contractVersion: '1.0', profile: 'interactive-tmux-v1', cancellation: 'notify_only', features: [], authModes: [{ id: 'oauth', name: 'Claude subscription', flow: 'authorization-code' }] },
        { id: 'hermes', name: 'Hermes', contractVersion: '1.0', profile: 'interactive-tmux-v1', cancellation: 'notify_only', features: [], authModes: [{ id: 'api-key', name: 'OpenRouter API key', flow: 'api-key', channels: ['telegram', 'discord', 'slack'] }] },
      ] },
    } as ReturnType<typeof useAPIModule.useComputeConfig>)
    render(
      <MemoryRouter initialEntries={['/agents/switcher/general']}>
        <Routes><Route path="/agents/:name/:section" element={<AgentDetail />} /></Routes>
      </MemoryRouter>,
    )
    await user.click(screen.getByRole('button', { name: 'Switch harness' }))
    const hermes = screen.getByRole('option', { name: 'Hermes' }) as HTMLOptionElement
    expect(hermes.disabled).toBe(false)
    await user.selectOptions(screen.getByLabelText('Target harness'), 'hermes')
    expect(screen.getByLabelText('Authentication')).toHaveValue('api-key')
    expect(screen.getByRole('option', { name: 'OpenRouter API key (telegram, discord, slack)' })).toBeInTheDocument()
    await user.click(screen.getAllByRole('button', { name: 'Switch harness' }).at(-1)!)
    expect(switchAgentRuntime.mutateAsync).toHaveBeenCalledWith({ name: 'switcher', runtime: 'hermes', authType: 'api-key' })
  })

  it('offers the target API-key authorization after a switch', async () => {
    const user = userEvent.setup()
    vi.mocked(useAPIModule.useAgent).mockReturnValue({
      data: { ...needsAuthAgent, runtime: 'hermes', authType: 'api-key', runtimeContract: {
        id: 'hermes', name: 'Hermes', contractVersion: '1.0', profile: 'interactive-tmux-v1',
        cancellation: 'notify_only', features: [], authModes: [{ id: 'api-key', name: 'OpenRouter API key', flow: 'api-key' }],
      } }, isLoading: false, error: null,
    } as ReturnType<typeof useAPIModule.useAgent>)
    render(
      <MemoryRouter initialEntries={['/agents/lando/overview']}>
        <Routes><Route path="/agents/:name/:section" element={<AgentDetail />} /></Routes>
      </MemoryRouter>,
    )
    await user.type(screen.getByLabelText('API key'), 'new-key')
    await user.click(screen.getByRole('button', { name: 'Save key and start' }))
    expect(reauthorizeAPIKey.mutateAsync).toHaveBeenCalledWith({ name: 'lando', apiKey: 'new-key' })
  })

  it('retries with the existing custom inference credential after a switch', async () => {
    const user = userEvent.setup()
    vi.mocked(useAPIModule.useAgent).mockReturnValue({
      data: { ...needsAuthAgent, runtime: 'hermes', authType: 'api-key',
        inference: { baseURL: 'https://llm.example.test/v1', api: 'openai', credentialSecret: 'endpoint-key', credentialKey: 'token' },
        runtimeContract: {
          id: 'hermes', name: 'Hermes', contractVersion: '1.0', profile: 'interactive-tmux-v1',
          cancellation: 'notify_only', features: [], authModes: [{ id: 'api-key', name: 'OpenRouter API key', flow: 'api-key' }],
        },
      }, isLoading: false, error: null,
    } as ReturnType<typeof useAPIModule.useAgent>)
    render(
      <MemoryRouter initialEntries={['/agents/lando/overview']}>
        <Routes><Route path="/agents/:name/:section" element={<AgentDetail />} /></Routes>
      </MemoryRouter>,
    )
    expect(screen.queryByLabelText('API key')).not.toBeInTheDocument()
    await user.click(screen.getByRole('button', { name: 'Retry with existing credential' }))
    expect(startAgent.mutate).toHaveBeenCalledWith('lando')
  })

  it('browses Hermes releases without offering an unsafe source install', async () => {
    const user = userEvent.setup()
    effectiveModelList.hermesVersions = ['0.21.1', '0.21.0']
    vi.mocked(useAPIModule.useAgent).mockReturnValue({
      data: {
        ...needsAuthAgent,
        id: 'hermes',
        phase: 'Running',
        runtime: 'hermes',
        runtimeContract: {
          id: 'hermes', name: 'Hermes', contractVersion: '1.0',
          profile: 'interactive-tmux-v1', cancellation: 'notify_only',
          legacyVersionsKey: 'hermesVersions', features: [], authModes: [],
        },
      },
      isLoading: false,
      error: null,
    } as ReturnType<typeof useAPIModule.useAgent>)
    render(
      <MemoryRouter initialEntries={['/agents/hermes/general']}>
        <Routes>
          <Route path="/agents/:name/:section" element={<AgentDetail />} />
        </Routes>
      </MemoryRouter>,
    )

    await user.click(screen.getByRole('button', { name: 'Harness' }))
    expect(screen.getByText('Browse Harness Versions')).toBeInTheDocument()
    expect(screen.getByRole('option', { name: '0.21.1 (latest)' })).toBeInTheDocument()
    expect(screen.getByRole('option', { name: '0.21.0' })).toBeInTheDocument()
    expect(screen.getByText(/source-pinned runtime/i)).toBeInTheDocument()
    expect(screen.queryByRole('button', { name: 'Apply' })).not.toBeInTheDocument()
  })

  it('groups agent pages into observe, automate, and configure navigation', () => {
    render(
      <MemoryRouter initialEntries={['/agents/lando']}>
        <Routes>
          <Route path="/agents/:name" element={<AgentDetail />} />
        </Routes>
      </MemoryRouter>,
    )

    const navigation = screen.getByRole('navigation', { name: 'Section pages' })
    expect(within(navigation).getAllByRole('button').map((button) => button.textContent)).toEqual([
      'OverviewHealth and live resources',
      'ActivityConversation and tool history',
      'ShellInteractive terminal',
      'JobsScheduled prompts',
      'WebhooksExternal triggers',
      'GeneralIdentity and runtime',
      'CommsConnected channels',
      'SecretsInjected credentials',
      'SkillsWhat the agent can do',
      'A2APublished capabilities',
    ])
    expect(screen.queryByRole('tab')).not.toBeInTheDocument()
  })

  it('confirming Restart pod calls the START mutation, never the restart one', async () => {
    const user = userEvent.setup()
    // Mounted under a real route so useParams supplies the agent name — the
    // page reads it from there and passes it to the mutation.
    render(
      <MemoryRouter initialEntries={['/agents/lando']}>
        <Routes>
          <Route path="/agents/:name" element={<AgentDetail />} />
        </Routes>
      </MemoryRouter>,
    )

    expect(screen.getByTestId('agent-terminal-peek')).toHaveAttribute('data-agent-name', 'lando')
    expect(screen.getByTestId('agent-terminal-peek')).toHaveAttribute('data-has-pod', 'false')

    await user.click(screen.getByRole('button', { name: /More actions/i }))
    await user.click(await screen.findByRole('menuitem', { name: /Restart pod/ }))

    // The confirm gate stands between the click and the call — drive it, so the
    // test exercises the same path an operator does.
    const dialog = await screen.findByRole('dialog')
    const confirm = within(dialog).getByRole('button', { name: /^(Confirm|Restart pod|Continue|Yes)/i })
    await user.click(confirm)

    // The assertion Chewie asked for: the seam resolves 'retry-startup' to the
    // start endpoint. `const action = pending` reds here, because nothing
    // matches the literal 'retry-startup'.
    expect(startAgent.mutateAsync).toHaveBeenCalledWith('lando')
    expect(restartAgent.mutateAsync).not.toHaveBeenCalled()
  })
})


describe('native sign-in entry', () => {
  beforeEach(() => vi.clearAllMocks())

  it.each([
    ['claude-code', 'authorization-code', 'oauth', 'Sign in'],
    ['codex', 'device-code', 'oauth', 'Sign in'],
    ['hermes', 'api-key', 'api-key', 'Update API key'],
  ])('exposes %s recovery on a Running agent and preserves the interruption gate', async (runtime, flow, authType, label) => {
    const user = userEvent.setup()
    vi.mocked(useAPIModule.useAgent).mockReturnValue({ data: {
      ...needsAuthAgent, phase: 'Running', runtime, authType,
      runtimeContract: { id: runtime, name: runtime, contractVersion: '1.0', profile: 'interactive-tmux-v1', cancellation: 'notify_only', features: [], authModes: [{ id: authType, name: runtime, flow }] },
    }, isLoading: false, error: null } as ReturnType<typeof useAPIModule.useAgent>)
    render(<MemoryRouter initialEntries={['/agents/lando/general']}><Routes><Route path="/agents/:name/:section" element={<AgentDetail />} /></Routes></MemoryRouter>)
    await user.click(screen.getByRole('button', { name: label }))
    expect(forceAuth.mutateAsync).not.toHaveBeenCalled()
    expect(screen.getByRole('dialog')).toHaveTextContent('interrupts current work')
    await user.click(screen.getByRole('button', { name: 'Pause and continue' }))
    expect(forceAuth.mutateAsync).toHaveBeenCalledWith('lando')
    expect(restartAgent.mutateAsync).not.toHaveBeenCalled()
  })

  it('does not offer native provider sign-in for a custom endpoint', () => {
    vi.mocked(useAPIModule.useAgent).mockReturnValue({ data: { ...needsAuthAgent, phase: 'Running', authType: 'oauth', inference: { baseURL: 'https://example.com/v1', model: 'custom' } }, isLoading: false, error: null } as ReturnType<typeof useAPIModule.useAgent>)
    render(<MemoryRouter initialEntries={['/agents/lando/general']}><Routes><Route path="/agents/:name/:section" element={<AgentDetail />} /></Routes></MemoryRouter>)
    expect(screen.queryByRole('button', { name: 'Sign in' })).not.toBeInTheDocument()
  })
})


it('keeps Holocron cluster routing when opening an already-paused login', async () => {
  vi.clearAllMocks()
  const user = userEvent.setup()
  vi.mocked(useAPIModule.useAgent).mockReturnValue({ data: { ...needsAuthAgent, authType: 'oauth' }, isLoading: false, error: null } as ReturnType<typeof useAPIModule.useAgent>)
  function Location() { return <output data-testid="location">{useLocation().pathname}</output> }
  render(<MemoryRouter initialEntries={['/c/test-cluster/agents/lando/general']}>
    <RoutePrefixProvider prefix="/c/test-cluster"><Routes>
      <Route path="/c/test-cluster/agents/:name/:section?" element={<><AgentDetail /><Location /></>} />
    </Routes></RoutePrefixProvider>
  </MemoryRouter>)
  await user.click(screen.getByRole('button', { name: 'Sign in', exact: true }))
  expect(screen.getByTestId('location')).toHaveTextContent('/c/test-cluster/agents/lando')
  expect(await screen.findByRole('link', { name: /Open Claude Code login/ })).toBeInTheDocument()
  expect(forceAuth.mutateAsync).not.toHaveBeenCalled()
})


it('ignores a sign-in completion after switching cluster connections', async () => {
  vi.clearAllMocks()
  const user = userEvent.setup()
  let finish!: () => void
  reauthorizeOAuth.mutateAsync.mockImplementationOnce(() => new Promise<void>(resolve => { finish = resolve }))
  vi.mocked(useAPIModule.useAgent).mockReturnValue({ data: { ...needsAuthAgent, authType: 'oauth' }, isLoading: false, error: null } as ReturnType<typeof useAPIModule.useAgent>)
  function View({ cluster }: { cluster: string }) {
    return <ClusterProvider value={{ id: cluster, name: cluster, baseURL: `https://${cluster}.example/`, apiKey: 'fixture-key', version: '1', capabilities: [] }}>
      <MemoryRouter initialEntries={['/agents/lando']}><Routes><Route path="/agents/:name" element={<AgentDetail />} /></Routes></MemoryRouter>
    </ClusterProvider>
  }
  const { rerender } = render(<View cluster="first" />)
  const oldURL = (await screen.findByRole('link', { name: /Open Claude Code login/ })).getAttribute('href')!
  await user.type(screen.getByLabelText('Paste authorization code'), 'example-code#' + new URL(oldURL).searchParams.get('state'))
  await user.click(screen.getByRole('button', { name: 'Sign in and resume' }))
  expect(reauthorizeOAuth.mutateAsync).toHaveBeenCalledTimes(1)
  rerender(<View cluster="second" />)
  await waitFor(() => expect(screen.getByRole('link', { name: /Open Claude Code login/ }).getAttribute('href')).not.toBe(oldURL))
  await act(async () => finish())
  expect(screen.getByRole('heading', { name: 'Re-authorization required' })).toBeInTheDocument()
  expect(screen.getByLabelText('Paste authorization code')).toHaveValue('')
})

it('offers a fresh login after an agent needs authentication a second time', async () => {
  vi.clearAllMocks()
  const user = userEvent.setup()
  reauthorizeOAuth.mutateAsync.mockResolvedValueOnce(undefined)
  const snapshot = (phase: Agent['phase']) => ({ data: { ...needsAuthAgent, authType: 'oauth', phase }, isLoading: false, error: null }) as ReturnType<typeof useAPIModule.useAgent>
  vi.mocked(useAPIModule.useAgent).mockReturnValue(snapshot('NeedsAuth'))
  function View() { return <MemoryRouter initialEntries={['/agents/lando']}><Routes><Route path="/agents/:name" element={<AgentDetail />} /></Routes></MemoryRouter> }
  const { rerender } = render(<View />)
  const oldURL = (await screen.findByRole('link', { name: /Open Claude Code login/ })).getAttribute('href')!
  await user.type(screen.getByLabelText('Paste authorization code'), 'example-code#' + new URL(oldURL).searchParams.get('state'))
  await user.click(screen.getByRole('button', { name: 'Sign in and resume' }))
  expect(await screen.findByText(/Re-authorized successfully/)).toBeInTheDocument()
  vi.mocked(useAPIModule.useAgent).mockReturnValue(snapshot('Running'))
  rerender(<View />)
  vi.mocked(useAPIModule.useAgent).mockReturnValue(snapshot('NeedsAuth'))
  rerender(<View />)
  await waitFor(() => expect(screen.getByRole('link', { name: /Open Claude Code login/ }).getAttribute('href')).not.toBe(oldURL))
  expect(screen.queryByText(/Re-authorized successfully/)).not.toBeInTheDocument()
  expect(screen.getByLabelText('Paste authorization code')).toHaveValue('')
})


// MAT-237: the operator's consent to store subscription usage. Shown only for
// subscription sign-ins on harnesses that declare subscription-limits.
describe('subscription usage setting', () => {
  beforeEach(() => vi.clearAllMocks())

  const label = 'Store subscription usage in Kyber'
  const contract = (runtime: string, flow: string, authType: 'oauth' | 'api-key', features: string[]) => ({
    id: runtime, name: runtime, contractVersion: '1.0', profile: 'interactive-tmux-v1', cancellation: 'notify_only',
    features, authModes: [{ id: authType, name: runtime, flow }],
  })
  function show(agent: Partial<Agent>, section: string) {
    vi.mocked(useAPIModule.useAgent).mockReturnValue({
      data: { ...needsAuthAgent, ...agent }, isLoading: false, error: null,
    } as ReturnType<typeof useAPIModule.useAgent>)
    render(<MemoryRouter initialEntries={[`/agents/lando/${section}`]}><Routes><Route path="/agents/:name/:section" element={<AgentDetail />} /></Routes></MemoryRouter>)
  }
  const claudeSubscription: Partial<Agent> = {
    phase: 'Running', runtime: 'claude-code', authType: 'oauth',
    runtimeContract: contract('claude-code', 'authorization-code', 'oauth', ['subscription-limits']),
  }
  const codexSubscription: Partial<Agent> = {
    phase: 'Running', runtime: 'codex', authType: 'oauth',
    runtimeContract: contract('codex', 'device-code', 'oauth', ['subscription-limits']),
  }

  it('is checked for an agent that predates the setting, and unchecking saves it off', async () => {
    const user = userEvent.setup()
    show(claudeSubscription, 'general')
    const box = screen.getByRole('checkbox', { name: new RegExp(label) })
    expect(box).toBeChecked()
    expect(screen.getByText('Account email and usage percentages.')).toBeInTheDocument()
    await user.click(box)
    expect(setSubscriptionUsage.mutate).toHaveBeenCalledWith({ name: 'lando', enabled: false })
  })

  it('is unchecked for an opted-out agent, and checking saves it on', async () => {
    const user = userEvent.setup()
    show({ ...codexSubscription, subscriptionUsage: { enabled: false } }, 'general')
    const box = screen.getByRole('checkbox', { name: new RegExp(label) })
    expect(box).not.toBeChecked()
    await user.click(box)
    expect(setSubscriptionUsage.mutate).toHaveBeenCalledWith({ name: 'lando', enabled: true })
  })

  it('is offered in the Claude re-authorize card', async () => {
    const user = userEvent.setup()
    show({ ...claudeSubscription, phase: 'NeedsAuth' }, 'overview')
    expect(screen.getByRole('heading', { name: 'Re-authorization required' })).toBeInTheDocument()
    await user.click(screen.getByRole('checkbox', { name: new RegExp(label) }))
    expect(setSubscriptionUsage.mutate).toHaveBeenCalledWith({ name: 'lando', enabled: false })
  })

  it('is offered in the Codex device-login panel', async () => {
    const user = userEvent.setup()
    show({ ...codexSubscription, phase: 'NeedsAuth' }, 'overview')
    expect(screen.getByRole('heading', { name: 'codex login required' })).toBeInTheDocument()
    await user.click(screen.getByRole('checkbox', { name: new RegExp(label) }))
    expect(setSubscriptionUsage.mutate).toHaveBeenCalledWith({ name: 'lando', enabled: false })
  })

  it.each([
    ['an API-key agent', { ...claudeSubscription, authType: 'api-key' as const, runtimeContract: contract('claude-code', 'api-key', 'api-key', ['subscription-limits']) }],
    ['a custom-endpoint agent', { ...codexSubscription, inference: { baseURL: 'https://example.com/v1', model: 'custom' } }],
    ['a harness that does not declare the feature', { ...claudeSubscription, runtimeContract: contract('claude-code', 'authorization-code', 'oauth', ['model-catalog']) }],
    ['an older control plane with no contract', { phase: 'Running' as const, runtime: 'claude-code', authType: 'oauth' as const }],
  ])('is hidden for %s', (_name, agent) => {
    for (const section of ['general', 'overview']) {
      show(agent as Partial<Agent>, section)
      expect(screen.queryByRole('checkbox', { name: new RegExp(label) })).not.toBeInTheDocument()
    }
  })

  it('is hidden in the API-key recovery card', () => {
    show({ ...claudeSubscription, phase: 'NeedsAuth', authType: 'api-key', runtimeContract: contract('claude-code', 'api-key', 'api-key', ['subscription-limits']) }, 'overview')
    expect(screen.getByLabelText('API key')).toBeInTheDocument()
    expect(screen.queryByRole('checkbox', { name: new RegExp(label) })).not.toBeInTheDocument()
  })
})

describe('AgentDetail pending question (MAT-259)', () => {
  const mount = (phase: Agent['phase'], url: string) => {
    pendingQuestionCalls.length = 0
    vi.mocked(useAPIModule.useAgent).mockReturnValue({
      data: { ...needsAuthAgent, phase },
      isLoading: false,
      error: null,
    } as ReturnType<typeof useAPIModule.useAgent>)
    return render(
      <MemoryRouter initialEntries={[url]}>
        <Routes>
          <Route path="/agents/:name" element={<AgentDetail />} />
          <Route path="/agents/:name/:section" element={<AgentDetail />} />
        </Routes>
      </MemoryRouter>,
    )
  }

  it('shows the question on Overview of a running agent, directly above the terminal peek', () => {
    mount('Running', '/agents/lando')
    expect(pendingQuestionCalls.length).toBeGreaterThan(0)
    expect(pendingQuestionCalls.every(([name, enabled]) => name === 'lando' && enabled)).toBe(true)
    const heading = screen.getByRole('heading', { name: 'lando is asking' })
    expect(screen.getByText('Which database?')).toBeInTheDocument()
    const card = heading.closest('.kyber-card')
    expect(card?.nextElementSibling).toBe(screen.getByTestId('agent-terminal-peek'))
  })

  it.each<Agent['phase']>(['NeedsAuth', 'Stopped', 'Starting', 'Failed'])('does not open the stream on Overview while the agent is %s', (phase) => {
    mount(phase, '/agents/lando')
    expect(screen.getByTestId('agent-terminal-peek')).toBeInTheDocument()
    expect(pendingQuestionCalls.length).toBeGreaterThan(0)
    expect(pendingQuestionCalls.every(([name, enabled]) => name === 'lando' && !enabled)).toBe(true)
    expect(screen.queryByRole('heading', { name: 'lando is asking' })).not.toBeInTheDocument()
  })

  it('does not mount it on another section of a running agent', () => {
    const section = 'general'
    mount('Running', `/agents/lando/${section}`)
    expect(pendingQuestionCalls).toEqual([])
    expect(screen.queryByRole('heading', { name: 'lando is asking' })).not.toBeInTheDocument()
  })
})
