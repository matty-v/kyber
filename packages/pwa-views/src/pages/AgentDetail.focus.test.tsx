import { afterEach, beforeEach, describe, expect, it, vi } from 'vitest'

// The phone agent screen: agents/:name below `sm` is one focused screen (the
// status card, which opens the agent's details, the live terminal, one
// Actions button, or the question being asked), and every
// section route is the full console. These mount the real page with a phone
// `matchMedia`; without one (every other page test) the page is unchanged.

vi.mock('../components/ReasoningEffort', () => ({ AgentEffortSettings: () => null, CreateEffortSelect: () => null }))
import { useEffect } from 'react'
import { act, fireEvent, render, screen, waitFor, within } from '@testing-library/react'
import userEvent from '@testing-library/user-event'
import { MemoryRouter, Route, Routes, useLocation } from 'react-router-dom'
import type { Agent } from '../lib/types'
import type { PendingQuestionState } from '../hooks/usePendingQuestion'
import type { PendingAnswerOutcome } from '../lib/pendingQuestion'

const { forceAuth, startAgent, restartAgent, restartSession, setAgentModel, idleMutation, agentModels, terminal, question, input, toasts } = vi.hoisted(() => ({
  // The message box and the interrupt: what was asked for, and each request
  // held until the test settles it.
  input: {
    messages: [] as { agent: string; text: string; settle: (outcome: unknown) => void }[],
    interrupts: [] as { agent: string; settle: (outcome: unknown) => void }[],
    keys: [] as { agent: string; key: string; settle: (outcome: unknown) => void }[],
  },
  toasts: { success: vi.fn(), warning: vi.fn(), error: vi.fn() },
  forceAuth: { mutate: vi.fn(), mutateAsync: vi.fn(), isPending: false },
  startAgent: { mutate: vi.fn(), mutateAsync: vi.fn(), isPending: false },
  restartAgent: { mutate: vi.fn(), mutateAsync: vi.fn(), isPending: false },
  restartSession: { mutate: vi.fn(), mutateAsync: vi.fn(), isPending: false },
  setAgentModel: { mutate: vi.fn(), mutateAsync: vi.fn(), isPending: false },
  idleMutation: () => ({ mutate: vi.fn(), mutateAsync: vi.fn(), isPending: false }),
  agentModels: vi.fn(),
  terminal: { mounts: 0 },
  question: {
    state: { status: 'none' } as unknown,
    calls: [] as [string, boolean][],
    settle: undefined as ((outcome: unknown) => void) | undefined,
  },
}))

vi.mock('../hooks/useAPI', () => ({
  useAgent: vi.fn(),
  useStartAgent: () => startAgent,
  useRestartAgent: () => restartAgent,
  useStopAgent: idleMutation,
  useRestartAgentSession: () => restartSession,
  useCompactAgentSession: idleMutation,
  useForceNeedsAuthAgent: () => forceAuth,
  useRepairAgentRuntime: idleMutation,
  useSwitchAgentRuntime: idleMutation,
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
  useAgentResourceOptions: () => ({ data: undefined, isLoading: false, isError: false }),
  useAgentDiskOptions: () => ({ data: { supported: false, reason: 'Test storage', currentTargetGiB: 50, stepGiB: 1, suggestedTargetsGiB: [] }, isLoading: false, isError: false }),
  useIncreaseAgentDisk: idleMutation,
  usePatchAgent: idleMutation,
  useUpdateAgentProfile: idleMutation,
  useUploadAgentAvatar: idleMutation,
  useDeleteAgentAvatar: idleMutation,
  useSetSessionResume: idleMutation,
  useSetRequestReplyEnabled: idleMutation,
  useSetSubscriptionUsage: idleMutation,
  useSetPublicCapabilities: idleMutation,
  useAgentSkills: () => ({ data: null, isLoading: false, isError: false }),
  usePatchAgentJobs: () => ({ mutate: vi.fn(), isPending: false }),
  useRunAgentJob: () => ({ mutate: vi.fn(), isPending: false }),
  useDeleteAgent: idleMutation,
  useReauthorizeAgent: idleMutation,
  useReauthorizeAPIKey: idleMutation,
  useStartCodexDeviceAuth: idleMutation,
  useCodexDeviceAuthStatus: () => ({ data: { state: 'absent' }, isLoading: false }),
  useTokenUsage: () => ({ data: undefined }),
  useComputeConfig: () => ({ data: undefined }),
}))
vi.mock('../lib/models', () => ({
  useEffectiveModelList: () => ({ models: [], claudeCodeVersions: [], codexVersions: [], hermesVersions: [], source: 'empty', isLoading: false }),
}))
// The terminal itself needs a pod; the page tests record how it is asked for.
vi.mock('../components/TerminalPeek', () => ({
  AgentTerminalPeek: function MockPeek({ agentName, hasPod, heightPx, bare }: { agentName: string; hasPod: boolean; heightPx?: number; bare?: boolean }) {
    useEffect(() => { terminal.mounts += 1 }, [])
    return <div data-testid="agent-terminal-peek" data-agent-name={agentName} data-has-pod={String(hasPod)} data-height={String(heightPx)} data-bare={String(Boolean(bare))} />
  },
}))
// The Secrets section has its own tests; here it is only a destination.
vi.mock('../components/SecretsTab', () => ({ SecretsTab: () => <div data-testid="secrets-tab" /> }))
vi.mock('../hooks/usePendingQuestion', () => ({
  usePendingQuestion: (name: string, enabled: boolean) => {
    question.calls.push([name, enabled])
    return enabled ? question.state : { status: 'none' }
  },
  useAnswerPendingQuestion: () => () => new Promise((settle) => { question.settle = settle }),
}))

vi.mock('../hooks/useSessionInput', () => ({
  useSendAgentMessage: (agent: string) => (text: string) => new Promise((settle) => { input.messages.push({ agent, text, settle }) }),
  useInterruptAgent: (agent: string) => () => new Promise((settle) => { input.interrupts.push({ agent, settle }) }),
  useSendAgentKey: (agent: string) => (key: string) => new Promise((settle) => { input.keys.push({ agent, key, settle }) }),
}))
vi.mock('sonner', async (original) => ({ ...(await original<typeof import('sonner')>()), toast: toasts }))

import * as useAPIModule from '../hooks/useAPI'
import { AgentDetail } from './AgentDetail'
import { ChromelessContext } from '../lib/chromeless'
import { focusTerminalHeight } from '../components/agent-focus/AgentFocusScreen'
import { recordActivityReceipt } from '../lib/activity'

// The sheet's own buttons, without the header's close button (Sheet.test.tsx covers that).
const rowsOf = (sheet: HTMLElement) => within(sheet).queryAllByRole('button').filter((b) => b.dataset.testid !== 'sheet-close')

if (typeof Element !== 'undefined') {
  if (typeof Element.prototype.scrollIntoView !== 'function') Element.prototype.scrollIntoView = function () {}
  if (typeof Element.prototype.hasPointerCapture !== 'function') Element.prototype.hasPointerCapture = function () { return false }
  if (typeof Element.prototype.releasePointerCapture !== 'function') Element.prototype.releasePointerCapture = function () {}
}
if (typeof globalThis.ResizeObserver === 'undefined') {
  globalThis.ResizeObserver = class {
    observe() {}
    unobserve() {}
    disconnect() {}
  }
}

const running: Agent = {
  id: 'lando',
  phase: 'Running',
  machine: 'falcon',
  runtime: 'claude-code',
  authType: 'oauth',
  model: 'claude-fable-5-2',
  resources: { cpu: '1', memory: '1Gi', disk: '10Gi' },
  status: { podName: 'lando-0', startTime: '2026-12-29T10:00:00Z' } as Agent['status'],
  createdAt: '2026-08-09T11:37:00Z',
  runtimeContract: {
    id: 'claude-code', name: 'Claude Code', contractVersion: '1.0', profile: 'interactive-tmux-v1', cancellation: 'notify_only',
    features: ['model-catalog'], authModes: [{ id: 'oauth', name: 'Claude subscription', flow: 'authorization-code' }],
  },
} as Agent

const asking: PendingQuestionState = {
  status: 'pending',
  question: { id: 'toolu_1', kind: 'question', askedAt: '2026-12-29T10:00:00Z', questions: [{ index: 0, text: 'Which database?', options: [{ label: 'Postgres' }, { label: 'SQLite' }], multiSelect: false }] },
}
const SENT: PendingAnswerOutcome = { kind: 'sent', message: 'Sent' }

function useAgentReturns(agent: Agent) {
  vi.mocked(useAPIModule.useAgent).mockReturnValue({ data: agent, isLoading: false, error: null } as ReturnType<typeof useAPIModule.useAgent>)
}

function phoneViewport(phone: boolean) {
  vi.stubGlobal('matchMedia', vi.fn((query: string) => ({ matches: phone && query === '(max-width: 639px)', addEventListener() {}, removeEventListener() {} })))
}

function Location() {
  return <output data-testid="location">{useLocation().pathname}</output>
}

function Page({ url, chromeless = false }: { url: string; chromeless?: boolean }) {
  return (
    <ChromelessContext.Provider value={chromeless}>
      <MemoryRouter initialEntries={[url]}>
        <Routes>
          <Route path="/agents" element={<><p>agent list</p><Location /></>} />
          <Route path="/agents/:name" element={<><AgentDetail /><Location /></>} />
          <Route path="/agents/:name/:section" element={<><AgentDetail /><Location /></>} />
        </Routes>
      </MemoryRouter>
    </ChromelessContext.Provider>
  )
}

const focus = () => screen.getByTestId('agent-focus')
const statusCard = () => within(focus()).getByTestId('agent-status-card')
const statusLabel = () => within(statusCard()).getByTestId('agent-status-label')
const actionsButton = () => screen.getByRole('button', { name: 'Actions' })
const location = () => screen.getByTestId('location').textContent

beforeEach(() => {
  vi.clearAllMocks()
  terminal.mounts = 0
  question.state = { status: 'none' }
  question.calls.length = 0
  question.settle = undefined
  input.messages.length = 0
  input.interrupts.length = 0
  input.keys.length = 0
  agentModels.mockReturnValue({ data: undefined, isLoading: false, isError: false })
  restartSession.mutateAsync.mockResolvedValue(undefined)
  forceAuth.mutateAsync.mockResolvedValue(undefined)
  setAgentModel.mutateAsync.mockResolvedValue(undefined)
  useAgentReturns(running)
  phoneViewport(true)
})

afterEach(() => {
  vi.useRealTimers()
  vi.unstubAllGlobals()
})

describe('phone agent screen', () => {
  it('shows the status card, the terminal and one Actions button, and none of the console', () => {
    render(<Page url="/agents/lando" />)
    const screenEl = focus()
    expect(within(screenEl).getByRole('heading', { level: 1, name: 'lando' })).toBeInTheDocument()
    expect(within(screenEl).getByRole('button', { name: 'Back to agents' })).toBeInTheDocument()
    // One card carries who it is, the model, the status and the goal; the
    // separate model chip and state pill are gone.
    const card = statusCard()
    expect(within(card).getByText('lando')).toBeInTheDocument()
    expect(within(card).getByTestId('agent-status-model')).toHaveTextContent('claude-fable-5-2')
    expect(within(card).getByTestId('agent-goal')).toHaveTextContent('No current goal')
    expect(within(screenEl).queryByTestId('model-chip')).not.toBeInTheDocument()
    expect(within(screenEl).queryByTestId('agent-activity-badge')).not.toBeInTheDocument()
    const peek = within(screenEl).getByTestId('agent-terminal-peek')
    expect(peek).toHaveAttribute('data-agent-name', 'lando')
    expect(peek).toHaveAttribute('data-has-pod', 'true')
    expect(peek).toHaveAttribute('data-bare', 'true')
    const actions = actionsButton()
    expect(actions.className).toContain('w-full')
    expect(actions.className).toContain('min-h-[44px]')
    // Terminal first, then the dock with the button.
    expect(peek.compareDocumentPosition(actions) & Node.DOCUMENT_POSITION_FOLLOWING).toBeTruthy()
    // The full console is not on this screen.
    expect(screen.queryByRole('navigation', { name: 'Section pages' })).not.toBeInTheDocument()
    expect(screen.queryByRole('button', { name: 'More actions' })).not.toBeInTheDocument()
    expect(screen.queryByText('Live pod resources')).not.toBeInTheDocument()
    expect(screen.queryByRole('dialog')).not.toBeInTheDocument()
  })

  it('names the agent\'s state on the card: what it is doing, or its phase when it is not running', () => {
    const now = Date.now()
    const work = { state: 'working', needsInput: true, serverTime: new Date(now).toISOString(), observedAt: new Date(now).toISOString(), expiresAt: new Date(now + 60000).toISOString(), foregroundCount: 1, backgroundCount: 0 }
    const [waiting] = recordActivityReceipt([{ ...running, activity: { work } } as Agent])
    useAgentReturns(waiting)
    const { unmount } = render(<Page url="/agents/lando" />)
    expect(statusLabel()).toHaveTextContent('Waiting on you')
    expect(statusCard()).toHaveAttribute('data-status', 'waiting')
    unmount()

    useAgentReturns({ ...running, phase: 'Stopped', status: {} as Agent['status'] })
    render(<Page url="/agents/lando" />)
    expect(statusLabel()).toHaveTextContent('Stopped')
    expect(statusCard()).toHaveAttribute('data-status', 'stopped')
  })

  it('puts the goal on the card, not over the terminal', () => {
    useAgentReturns({ ...running, goal: { summary: 'Ship the status card', source: 'agent', acceptedAt: '2026-12-31T10:00:00Z', updatedAt: '2026-12-31T10:00:00Z' } })
    render(<Page url="/agents/lando" />)
    expect(within(focus()).getAllByTestId('agent-goal')).toHaveLength(1)
    expect(within(statusCard()).getByTestId('agent-goal')).toHaveTextContent('Ship the status card')
  })

  it('gives the terminal a height measured once at mount', () => {
    vi.stubGlobal('innerHeight', 844)
    const { rerender } = render(<Page url="/agents/lando" />)
    const expected = String(focusTerminalHeight(844, false))
    expect(screen.getByTestId('agent-terminal-peek')).toHaveAttribute('data-height', expected)
    // The keyboard opens, the URL bar hides, the phone rotates: nothing moves.
    vi.stubGlobal('innerHeight', 420)
    phoneViewport(false)
    rerender(<Page url="/agents/lando" />)
    expect(screen.getByTestId('agent-terminal-peek')).toHaveAttribute('data-height', expected)
    expect(focus()).toBeInTheDocument()
    expect(terminal.mounts).toBe(1)
  })

  it('goes back to the agent list', async () => {
    const user = userEvent.setup()
    render(<Page url="/agents/lando" />)
    await user.click(screen.getByRole('button', { name: 'Back to agents' }))
    expect(location()).toBe('/agents')
  })

  it('has no back arrow, and a taller terminal, when opened from Telegram', () => {
    vi.stubGlobal('innerHeight', 844)
    render(<Page url="/agents/lando" chromeless />)
    expect(within(focus()).queryByRole('button', { name: /Back/ })).not.toBeInTheDocument()
    expect(screen.getByTestId('agent-terminal-peek')).toHaveAttribute('data-height', String(focusTerminalHeight(844, true)))
    expect(focusTerminalHeight(844, true)).toBeGreaterThan(focusTerminalHeight(844, false))
    expect(actionsButton()).toBeInTheDocument()
  })

  it('keeps today\'s page from sm up', () => {
    phoneViewport(false)
    render(<Page url="/agents/lando" />)
    expect(screen.queryByTestId('agent-focus')).not.toBeInTheDocument()
    expect(screen.getByRole('navigation', { name: 'Section pages' })).toBeInTheDocument()
    expect(screen.getByRole('button', { name: 'More actions' })).toBeInTheDocument()
    expect(screen.getByRole('button', { name: 'Back to agents' })).toBeInTheDocument()
    // The header gains the model chip.
    expect(screen.getByTestId('model-chip')).toHaveTextContent('claude-fable-5-2')
    expect(screen.getByTestId('agent-terminal-peek')).toHaveAttribute('data-bare', 'false')
    expect(screen.queryByRole('button', { name: 'Actions' })).not.toBeInTheDocument()
  })
})

describe('phone agent screen — the question', () => {
  it('puts the question in place of the Actions button, under the terminal', () => {
    question.state = asking
    render(<Page url="/agents/lando" />)
    expect(question.calls.every(([name, enabled]) => name === 'lando' && enabled)).toBe(true)
    const dock = screen.getByTestId('agent-focus-dock')
    expect(within(dock).getByRole('heading', { name: 'lando is asking' })).toBeInTheDocument()
    expect(within(dock).getByText('Which database?')).toBeInTheDocument()
    expect(within(dock).getByTestId('question-handle')).toBeInTheDocument()
    expect(within(dock).getByRole('button', { name: 'Postgres' }).className).toContain('w-full')
    expect(within(dock).getByRole('button', { name: 'Send' })).toBeInTheDocument()
    // The full-width button is gone; the sheet stays reachable from the card.
    expect(screen.queryByText('Actions')).not.toBeInTheDocument()
    expect(within(dock).getByRole('button', { name: 'Actions' }).className).not.toContain('w-full')
    expect(screen.getByTestId('agent-terminal-peek')).toBeInTheDocument()
  })

  it('says what was answered for about eight seconds once the answer went through, with Actions back', async () => {
    vi.useFakeTimers({ toFake: ['setTimeout', 'clearTimeout'] })
    question.state = asking
    const { rerender } = render(<Page url="/agents/lando" />)
    fireEvent.click(screen.getByRole('button', { name: 'Postgres' }))
    expect(screen.queryByTestId('answered-line')).not.toBeInTheDocument()
    await act(async () => question.settle?.(SENT))
    // The stream then reports that nothing is being asked.
    question.state = { status: 'none' }
    rerender(<Page url="/agents/lando" />)
    const line = screen.getByTestId('answered-line')
    expect(line).toHaveTextContent('✓ Answered: Postgres')
    expect(line.className).toContain('text-success')
    expect(line).toHaveAttribute('role', 'status')
    expect(screen.getByText('Actions')).toBeInTheDocument()
    expect(screen.queryByRole('heading', { name: 'lando is asking' })).not.toBeInTheDocument()
    act(() => { vi.advanceTimersByTime(7900) })
    expect(screen.getByTestId('answered-line')).toBeInTheDocument()
    act(() => { vi.advanceTimersByTime(200) })
    expect(screen.queryByTestId('answered-line')).not.toBeInTheDocument()
    expect(screen.getByText('Actions')).toBeInTheDocument()
  })

  it('says nothing was answered when the answer did not go through', async () => {
    question.state = asking
    render(<Page url="/agents/lando" />)
    fireEvent.click(screen.getByRole('button', { name: 'Postgres' }))
    await act(async () => question.settle?.({ kind: 'failed', message: 'That did not go through. Open the terminal.' }))
    expect(screen.getByText('That did not go through. Open the terminal.')).toBeInTheDocument()
    expect(screen.queryByTestId('answered-line')).not.toBeInTheDocument()
  })

  it('does not open the question stream for an agent that is not running', () => {
    question.state = asking
    useAgentReturns({ ...running, phase: 'Stopped', status: {} as Agent['status'] })
    render(<Page url="/agents/lando" />)
    expect(question.calls.length).toBeGreaterThan(0)
    expect(question.calls.every(([, enabled]) => !enabled)).toBe(true)
    expect(screen.getByText('Actions')).toBeInTheDocument()
  })
})

// A running agent whose runtime takes a message and an interrupt.
const available = { supported: true, state: 'available', reason: 'supported' } as const
const takesInput: Agent = { ...running, runtimeCapabilities: { 'session-restart': available, 'session-input': available } }
const messageBox = () => screen.getByRole('textbox', { name: 'Message lando' }) as HTMLTextAreaElement

describe('phone agent screen — the message box', () => {
  it('sits in the dock above the Actions button, full width, with Send beneath it once there is text', () => {
    useAgentReturns(takesInput)
    render(<Page url="/agents/lando" />)
    const dock = screen.getByTestId('agent-focus-dock')
    const box = within(dock).getByRole('textbox', { name: 'Message lando' })
    expect(box).toHaveAttribute('placeholder', 'Message lando…')
    expect(box.className).toContain('w-full')
    expect(within(dock).queryByRole('button', { name: 'Send' })).not.toBeInTheDocument()
    expect(box.compareDocumentPosition(actionsButton()) & Node.DOCUMENT_POSITION_FOLLOWING).toBeTruthy()
    fireEvent.change(box, { target: { value: 'hello' } })
    const send = within(dock).getByRole('button', { name: 'Send' })
    expect(send.className).toContain('w-full')
    expect(box.compareDocumentPosition(send) & Node.DOCUMENT_POSITION_FOLLOWING).toBeTruthy()
    expect(send.compareDocumentPosition(actionsButton()) & Node.DOCUMENT_POSITION_FOLLOWING).toBeTruthy()
  })

  it('sends the message, clears the box and shows no success text', async () => {
    useAgentReturns(takesInput)
    render(<Page url="/agents/lando" />)
    fireEvent.change(messageBox(), { target: { value: 'Reply with only: KIWI' } })
    fireEvent.click(screen.getByRole('button', { name: 'Send' }))
    expect(input.messages).toHaveLength(1)
    expect(input.messages[0]).toMatchObject({ agent: 'lando', text: 'Reply with only: KIWI' })
    await act(async () => input.messages[0].settle({ kind: 'ok', message: '' }))
    expect(messageBox().value).toBe('')
    expect(screen.queryByRole('button', { name: 'Send' })).not.toBeInTheDocument()
    expect(screen.queryByText(/sent/i)).not.toBeInTheDocument()
    expect(toasts.success).not.toHaveBeenCalled()
  })

  it('keeps the text and says why when the agent has a dialog open', async () => {
    useAgentReturns(takesInput)
    render(<Page url="/agents/lando" />)
    fireEvent.change(messageBox(), { target: { value: 'hello' } })
    fireEvent.click(screen.getByRole('button', { name: 'Send' }))
    await act(async () => input.messages[0].settle({ kind: 'warning', message: 'lando has a dialog open in its terminal. Answer it first.' }))
    expect(messageBox().value).toBe('hello')
    expect(screen.getByText('lando has a dialog open in its terminal. Answer it first.')).toBeInTheDocument()
  })

  it('keeps the draft while the question card takes the box\'s place', () => {
    useAgentReturns(takesInput)
    const { rerender } = render(<Page url="/agents/lando" />)
    fireEvent.change(messageBox(), { target: { value: 'half typed' } })
    question.state = asking
    rerender(<Page url="/agents/lando" />)
    expect(screen.queryByRole('textbox', { name: 'Message lando' })).not.toBeInTheDocument()
    expect(screen.getByRole('heading', { name: 'lando is asking' })).toBeInTheDocument()
    question.state = { status: 'none' }
    rerender(<Page url="/agents/lando" />)
    expect(messageBox().value).toBe('half typed')
  })

  it.each<[string, Agent]>([
    ['the runtime does not report session-input', { ...running, runtimeCapabilities: { 'session-restart': available } }],
    ['a control plane without capability discovery', running],
    ['the runtime reports it unsupported', { ...running, runtime: 'hermes', runtimeCapabilities: { 'session-input': { supported: false, state: 'unavailable', reason: 'unsupported' } } }],
    ['the agent is not running', { ...takesInput, phase: 'Stopped', status: {} as Agent['status'], runtimeCapabilities: { 'session-input': { supported: true, state: 'unavailable', reason: 'agent_not_running' } } }],
  ])('is not shown when %s, and neither is the interrupt row', async (_why, agent) => {
    const user = userEvent.setup()
    useAgentReturns(agent)
    render(<Page url="/agents/lando" />)
    expect(screen.queryByTestId('agent-message-box')).not.toBeInTheDocument()
    await user.click(actionsButton())
    expect(within(screen.getByRole('dialog', { name: 'Actions for lando' })).queryByRole('button', { name: 'Interrupt' })).not.toBeInTheDocument()
  })

  it('reserves room for the box so it does not cover the terminal\'s last lines', () => {
    // 844 px with the app shell: 368 reserved before the box, 52 for the box.
    expect(focusTerminalHeight(844, false)).toBe(844 - 368 - 52)
    // Opened from Telegram: the status card (66), the terminal's short status
    // row (31), the Actions button in its dock (60), two gaps (32), the page
    // padding (48) and 3 px of slack.
    expect(focusTerminalHeight(844, true)).toBe(844 - 240 - 52)
    expect(66 + 31 + 60 + 32 + 48 + 3).toBe(240)
  })
})

describe('phone agent screen — interrupt', () => {
  it('is the first row of the sheet and acts at once: the sheet closes and no confirm opens', async () => {
    const user = userEvent.setup()
    useAgentReturns(takesInput)
    render(<Page url="/agents/lando" />)
    await user.click(actionsButton())
    const sheet = screen.getByRole('dialog', { name: 'Actions for lando' })
    expect(rowsOf(sheet).map((b) => b.textContent)).toEqual(['Interrupt', 'Restart session', 'Sign in again', 'Restart pod'])
    await user.click(within(sheet).getByRole('button', { name: 'Interrupt' }))
    expect(input.interrupts).toHaveLength(1)
    expect(input.interrupts[0].agent).toBe('lando')
    await waitFor(() => expect(screen.queryByRole('dialog')).not.toBeInTheDocument())
    await act(async () => input.interrupts[0].settle({ kind: 'ok', message: '' }))
    expect(toasts.success).not.toHaveBeenCalled()
    expect(screen.queryByRole('dialog')).not.toBeInTheDocument()
  })

  it('says in plain words when the agent was not working', async () => {
    const user = userEvent.setup()
    useAgentReturns(takesInput)
    render(<Page url="/agents/lando" />)
    await user.click(actionsButton())
    await user.click(screen.getByRole('button', { name: 'Interrupt' }))
    await act(async () => input.interrupts[0].settle({ kind: 'warning', message: 'lando is not working on anything right now.' }))
    expect(toasts.warning).toHaveBeenCalledWith('lando is not working on anything right now.')
    expect(toasts.success).not.toHaveBeenCalled()
  })

  it('says when the agent needs an update', async () => {
    const user = userEvent.setup()
    useAgentReturns(takesInput)
    render(<Page url="/agents/lando" />)
    await user.click(actionsButton())
    await user.click(screen.getByRole('button', { name: 'Interrupt' }))
    await act(async () => input.interrupts[0].settle({ kind: 'error', message: 'lando needs an update before it can be interrupted from here.' }))
    expect(toasts.error).toHaveBeenCalledWith('lando needs an update before it can be interrupted from here.')
  })
})

describe('the desktop Overview — the message box', () => {
  it('sits directly under the terminal with Send beside it', () => {
    phoneViewport(false)
    useAgentReturns(takesInput)
    render(<Page url="/agents/lando" />)
    const peek = screen.getByTestId('agent-terminal-peek')
    const form = screen.getByTestId('agent-message-box')
    expect(peek.nextElementSibling).toBe(form)
    expect(messageBox().parentElement!.className).toContain('flex-row')
    expect(within(form).getByRole('button', { name: 'Send' })).toBeDisabled()
  })

  it('is not shown for an agent whose runtime does not take input', () => {
    phoneViewport(false)
    render(<Page url="/agents/lando" />)
    expect(screen.queryByTestId('agent-message-box')).not.toBeInTheDocument()
  })
})

describe('phone agent screen — a blocked agent', () => {
  it('shows the sign-in card above the terminal, and still offers Actions', () => {
    useAgentReturns({ ...running, phase: 'NeedsAuth', status: {} as Agent['status'], blockedReason: 'The OAuth credential expired.' })
    render(<Page url="/agents/lando" />)
    const screenEl = focus()
    const card = within(screenEl).getByRole('heading', { name: 'Re-authorization required' })
    expect(within(screenEl).getByText('The OAuth credential expired.')).toBeInTheDocument()
    const peek = within(screenEl).getByTestId('agent-terminal-peek')
    expect(peek).toHaveAttribute('data-has-pod', 'false')
    expect(card.compareDocumentPosition(peek) & Node.DOCUMENT_POSITION_FOLLOWING).toBeTruthy()
    expect(statusLabel()).toHaveTextContent('Needs sign-in')
    expect(statusCard()).toHaveAttribute('data-status', 'signin')
    expect(actionsButton()).toBeInTheDocument()
  })

  it('shows the scheduling failure and the mismatch cards', () => {
    useAgentReturns({
      ...running,
      modelUnresolved: true,
      scheduling: { category: 'Capacity', lastError: '0/1 nodes are available', firstObservedAt: new Date(Date.now() - 7 * 60_000).toISOString() },
    } as Agent)
    render(<Page url="/agents/lando" />)
    expect(within(focus()).getByRole('heading', { name: 'No model resolved' })).toBeInTheDocument()
    expect(within(focus()).getByTestId('scheduling-failure-banner')).toBeInTheDocument()
  })
})

describe('phone agent screen — sheets', () => {
  it('opens the agent details from the card and switches the model there, through the confirm step', async () => {
    const user = userEvent.setup()
    agentModels.mockReturnValue({ data: { models: [
      { id: 'claude-fable-5-2', displayName: 'Fable 5.2', contextWindow: 1_000_000, contextWindowKnown: true },
      { id: 'claude-opus-5-6', displayName: 'Opus 5.6', contextWindow: 200_000, contextWindowKnown: true },
    ] }, isLoading: false, isError: false })
    render(<Page url="/agents/lando" />)
    expect(within(statusCard()).getByTestId('agent-status-model')).toHaveTextContent('Fable 5.2')
    // The catalog (a cached read) is asked for with the screen, so the card
    // names the model as the details do.
    expect(agentModels).toHaveBeenLastCalledWith('lando', true)
    await user.click(statusCard())
    const sheet = screen.getByRole('dialog', { name: 'Details for lando' })
    await user.click(within(sheet).getByRole('button', { name: /^Model/ }))
    expect(within(sheet).getByRole('button', { name: /Fable 5\.2.*running/ })).toBeDisabled()
    await user.click(within(sheet).getByRole('button', { name: /Opus 5\.6/ }))
    expect(within(sheet).getByText('Switch lando to Opus 5.6?')).toBeInTheDocument()
    // In place: the details are still the only dialog.
    expect(screen.getAllByRole('dialog')).toHaveLength(1)
    expect(setAgentModel.mutateAsync).not.toHaveBeenCalled()
    await user.click(within(sheet).getByRole('button', { name: 'Switch' }))
    expect(setAgentModel.mutateAsync).toHaveBeenCalledWith({ name: 'lando', model: 'claude-opus-5-6' })
    await waitFor(() => expect(within(sheet).getByRole('button', { name: /^Model/ })).toHaveAttribute('aria-expanded', 'false'))
    await user.keyboard('{Escape}')
    await waitFor(() => expect(screen.queryByRole('dialog')).not.toBeInTheDocument())
  })

  it('shows the goal in full, the properties and the skills in the details', async () => {
    const user = userEvent.setup()
    const goal = 'Plan the status card and agent details, then mock up the new top area'
    useAgentReturns({ ...running, goal: { summary: goal, source: 'agent', acceptedAt: '2026-12-31T10:00:00Z', updatedAt: '2026-12-31T10:00:00Z' } })
    render(<Page url="/agents/lando" />)
    await user.click(statusCard())
    const sheet = screen.getByRole('dialog', { name: 'Details for lando' })
    expect(within(sheet).getByTestId('agent-goal-full')).toHaveTextContent(goal)
    expect(within(sheet).getByTestId('agent-status-label')).toHaveTextContent('Running')
    expect(within(within(sheet).getByRole('region', { name: 'Properties' })).getByText('falcon')).toBeInTheDocument()
    // Jobs and Skills are there, closed until pressed.
    const skills = within(sheet).getByRole('region', { name: 'Skills' })
    expect(within(sheet).getByRole('region', { name: 'Jobs' })).toBeInTheDocument()
    expect(within(skills).queryByText('This agent has not reported its skills yet.')).not.toBeInTheDocument()
    await user.click(within(skills).getByRole('button', { name: /^Skills/ }))
    expect(within(skills).getByText('This agent has not reported its skills yet.')).toBeInTheDocument()
  })

  it('never has the details and the actions open together', async () => {
    const user = userEvent.setup()
    render(<Page url="/agents/lando" />)
    await user.click(statusCard())
    expect(screen.getAllByRole('dialog')).toHaveLength(1)
    expect(screen.getByRole('dialog', { name: 'Details for lando' })).toBeInTheDocument()
    await user.keyboard('{Escape}')
    await waitFor(() => expect(screen.queryByRole('dialog')).not.toBeInTheDocument())
    await user.click(actionsButton())
    expect(screen.getAllByRole('dialog')).toHaveLength(1)
    expect(screen.getByRole('dialog', { name: 'Actions for lando' })).toBeInTheDocument()
    // The card is behind the sheet; opening the details from it replaces the actions.
    fireEvent.click(statusCard())
    await waitFor(() => expect(screen.getByRole('dialog', { name: 'Details for lando' })).toBeInTheDocument())
    expect(screen.getAllByRole('dialog')).toHaveLength(1)
  })

  it('closes the Actions sheet before the confirm opens, then restarts the session and re-attaches the terminal', async () => {
    const user = userEvent.setup()
    render(<Page url="/agents/lando" />)
    expect(terminal.mounts).toBe(1)
    await user.click(actionsButton())
    const sheet = screen.getByRole('dialog', { name: 'Actions for lando' })
    expect(rowsOf(sheet).map((b) => b.textContent)).toEqual(['Restart session', 'Sign in again', 'Restart pod'])
    await user.click(within(sheet).getByRole('button', { name: 'Restart session' }))
    const dialogs = await screen.findAllByRole('dialog')
    expect(dialogs).toHaveLength(1)
    expect(dialogs[0]).toHaveTextContent('Restart session?')
    expect(restartSession.mutateAsync).not.toHaveBeenCalled()
    await user.click(within(dialogs[0]).getByRole('button', { name: 'Confirm' }))
    expect(restartSession.mutateAsync).toHaveBeenCalledWith('lando')
    await waitFor(() => expect(terminal.mounts).toBe(2))
    expect(screen.queryByRole('dialog')).not.toBeInTheDocument()
  })

  it('pauses for sign-in from the sheet and stays on the screen, where the sign-in card appears', async () => {
    const user = userEvent.setup()
    render(<Page url="/agents/lando" />)
    await user.click(actionsButton())
    await user.click(screen.getByRole('button', { name: 'Sign in again' }))
    expect(forceAuth.mutateAsync).not.toHaveBeenCalled()
    expect(await screen.findByRole('dialog')).toHaveTextContent('interrupts current work')
    await user.click(screen.getByRole('button', { name: 'Pause and continue' }))
    expect(forceAuth.mutateAsync).toHaveBeenCalledWith('lando')
    await waitFor(() => expect(screen.queryByRole('dialog')).not.toBeInTheDocument())
    expect(location()).toBe('/agents/lando')
    expect(focus()).toBeInTheDocument()
  })

  it('restarts the pod of a NeedsAuth agent through start, never restart', async () => {
    const user = userEvent.setup()
    useAgentReturns({ ...running, phase: 'NeedsAuth', status: {} as Agent['status'] })
    render(<Page url="/agents/lando" />)
    await user.click(actionsButton())
    await user.click(screen.getByRole('button', { name: 'Restart pod' }))
    await user.click(within(await screen.findByRole('dialog')).getByRole('button', { name: 'Confirm' }))
    expect(startAgent.mutateAsync).toHaveBeenCalledWith('lando')
    expect(restartAgent.mutateAsync).not.toHaveBeenCalled()
  })

  it('opens Secrets and the full console from the agent details, not from Actions', async () => {
    const user = userEvent.setup()
    const { unmount } = render(<Page url="/agents/lando" />)
    await user.click(actionsButton())
    expect(within(screen.getByRole('dialog', { name: 'Actions for lando' })).queryByRole('button', { name: 'Secrets' })).not.toBeInTheDocument()
    expect(within(screen.getByRole('dialog', { name: 'Actions for lando' })).queryByRole('button', { name: /Full console/ })).not.toBeInTheDocument()
    await user.keyboard('{Escape}')
    await user.click(statusCard())
    await user.click(within(screen.getByRole('dialog', { name: 'Details for lando' })).getByRole('button', { name: 'Secrets' }))
    expect(location()).toBe('/agents/lando/secrets')
    expect(screen.getByTestId('secrets-tab')).toBeInTheDocument()
    expect(screen.queryByTestId('agent-focus')).not.toBeInTheDocument()
    unmount()

    render(<Page url="/agents/lando" />)
    await user.click(statusCard())
    await user.click(within(screen.getByRole('dialog', { name: 'Details for lando' })).getByRole('button', { name: 'Full console' }))
    expect(location()).toBe('/agents/lando/overview')
    expect(screen.queryByTestId('agent-focus')).not.toBeInTheDocument()
    expect(screen.getByRole('navigation', { name: 'Section pages' })).toBeInTheDocument()
    expect(screen.getByText('Live pod resources')).toBeInTheDocument()
  })
})

describe('the full console on a phone', () => {
  it('goes to agents/:name/overview from the section menu, not back to the focused screen', async () => {
    const user = userEvent.setup()
    render(<Page url="/agents/lando/general" />)
    expect(screen.queryByTestId('agent-focus')).not.toBeInTheDocument()
    const navigation = screen.getByRole('navigation', { name: 'Section pages' })
    await user.click(within(navigation).getByRole('button', { name: /^Overview/ }))
    expect(location()).toBe('/agents/lando/overview')
    expect(screen.queryByTestId('agent-focus')).not.toBeInTheDocument()
    expect(screen.getByText('Live pod resources')).toBeInTheDocument()
  })

  it('goes back to the focused screen from the header arrow', async () => {
    const user = userEvent.setup()
    render(<Page url="/agents/lando/overview" />)
    await user.click(screen.getByRole('button', { name: 'Back to agent' }))
    expect(location()).toBe('/agents/lando')
    expect(focus()).toBeInTheDocument()
  })

  it('keeps Overview at agents/:name from sm up', async () => {
    phoneViewport(false)
    const user = userEvent.setup()
    render(<Page url="/agents/lando/general" />)
    await user.click(within(screen.getByRole('navigation', { name: 'Section pages' })).getByRole('button', { name: /^Overview/ }))
    expect(location()).toBe('/agents/lando')
    expect(screen.getByText('Live pod resources')).toBeInTheDocument()
  })
})

describe('the console\'s Skills section', () => {
  it('is a section of its own, and A2A no longer carries the skills', async () => {
    phoneViewport(false)
    const user = userEvent.setup()
    render(<Page url="/agents/lando/skills" />)
    const navigation = screen.getByRole('navigation', { name: 'Section pages' })
    const sections = within(navigation).getAllByRole('button').map((button) => button.textContent)
    expect(sections.slice(-3)).toEqual(['SecretsInjected credentials', 'SkillsWhat the agent can do', 'A2APublished capabilities'])
    // The skills report (here: none yet), and nothing of A2A.
    expect(screen.getByText('No report yet')).toBeInTheDocument()
    expect(screen.queryByRole('heading', { name: 'A2A' })).not.toBeInTheDocument()

    await user.click(within(navigation).getByRole('button', { name: /^A2A/ }))
    expect(location()).toBe('/agents/lando/a2a')
    expect(screen.getByRole('heading', { name: 'A2A' })).toBeInTheDocument()
    expect(screen.queryByText('No report yet')).not.toBeInTheDocument()
  })
})

// A prompt the harness drew itself never reaches the activity report, which
// goes on saying Working. The question card's own read decides the status
// (the phone screen's card, the desktop header's pill).
describe('the status while a question or prompt is showing', () => {
  const prompt: PendingQuestionState = {
    status: 'pending',
    question: { id: 'screen-0123456789abcdef', kind: 'prompt', questions: [{ index: 0, text: 'Trust this folder?', detail: '/tmp/newproj', options: [{ label: 'No, exit' }, { label: 'Yes, I trust this folder' }], multiSelect: false }] },
  }
  const workingAgent = () => {
    const now = Date.now()
    const work = { state: 'working', needsInput: false, serverTime: new Date(now).toISOString(), observedAt: new Date(now).toISOString(), expiresAt: new Date(now + 60000).toISOString(), foregroundCount: 1, backgroundCount: 0 }
    return recordActivityReceipt([{ ...running, activity: { work } } as Agent])[0]
  }

  it('says Waiting on you on the phone screen, over an activity report that says Working, and docks the prompt with no text box', async () => {
    useAgentReturns(workingAgent())
    const { rerender } = render(<Page url="/agents/lando" />)
    expect(statusLabel()).toHaveTextContent('Working')
    expect(statusCard()).toHaveAttribute('data-status', 'working')

    question.state = prompt
    rerender(<Page url="/agents/lando" />)
    await waitFor(() => expect(statusLabel()).toHaveTextContent('Waiting on you'))
    expect(statusCard()).toHaveAttribute('data-status', 'waiting')
    expect(statusCard()).toHaveAttribute('data-motion', 'pulse')
    expect(statusLabel().className).toContain('text-warn')
    const dock = screen.getByTestId('agent-focus-dock')
    expect(within(dock).getByText('Trust this folder?')).toBeInTheDocument()
    expect(within(dock).getByRole('button', { name: 'Yes, I trust this folder' })).toBeInTheDocument()
    expect(within(dock).queryByRole('textbox')).not.toBeInTheDocument()

    // The prompt is gone: the card follows the activity report again.
    question.state = { status: 'none' }
    rerender(<Page url="/agents/lando" />)
    await waitFor(() => expect(statusLabel()).toHaveTextContent('Working'))
  })

  it('says it for a question too, and with no activity report at all', async () => {
    question.state = asking
    render(<Page url="/agents/lando" />)
    await waitFor(() => expect(statusLabel()).toHaveTextContent('Waiting on you'))
    // The details, opened while the question is showing, say the same.
    fireEvent.click(statusCard())
    expect(within(screen.getByRole('dialog', { name: 'Details for lando' })).getByTestId('agent-status-label')).toHaveTextContent('Waiting on you')
  })

  it('says Waiting on you in the desktop header, with the prompt card over the terminal', async () => {
    phoneViewport(false)
    useAgentReturns(workingAgent())
    question.state = prompt
    render(<Page url="/agents/lando" />)
    await waitFor(() => expect(screen.getByTestId('agent-activity-badge')).toHaveTextContent('Waiting on you'))
    const card = screen.getByRole('heading', { name: 'lando is asking' })
    const peek = screen.getByTestId('agent-terminal-peek')
    expect(card.compareDocumentPosition(peek) & Node.DOCUMENT_POSITION_FOLLOWING).toBeTruthy()
    expect(screen.getByRole('button', { name: 'No, exit' })).toBeInTheDocument()
    expect(screen.queryByRole('textbox', { name: /Type an answer/ })).not.toBeInTheDocument()
  })
})

// A wait the console cannot read (a permission prompt): the card says where
// to look and offers single keys, and the same keys are in the Actions sheet.
describe('terminal keys for a wait that cannot be read', () => {
  const available = { supported: true, state: 'available', reason: 'supported' } as const
  const takesKeys = { ...running, runtimeCapabilities: { 'session-restart': available, 'session-keys': available } } as Agent
  const waiting: PendingQuestionState = { status: 'pending', question: { id: 'wait-11111111-2222-3333-4444-555555555555', kind: 'other', questions: [] } }
  const keyNames = ['Up', 'Down', 'Enter', 'Escape', '1', '2', '3']

  it('docks the keys under the terminal line on the phone screen and sends the one pressed', async () => {
    useAgentReturns(takesKeys)
    question.state = waiting
    render(<Page url="/agents/lando" />)
    const dock = screen.getByTestId('agent-focus-dock')
    expect(within(dock).getByText('Open the terminal to see it.')).toBeInTheDocument()
    const keys = within(dock).getByRole('group', { name: 'Terminal keys' })
    expect(within(keys).getAllByRole('button').map((b) => b.getAttribute('aria-label'))).toEqual(keyNames)
    fireEvent.click(within(keys).getByRole('button', { name: '2' }))
    expect(input.keys.map((k) => [k.agent, k.key])).toEqual([['lando', '2']])
    await act(async () => input.keys[0].settle({ kind: 'ok', message: '' }))
    expect(toasts.success).not.toHaveBeenCalled()
    await waitFor(() => expect(statusLabel()).toHaveTextContent('Waiting on you'))
    // The details, opened while the question is showing, say the same.
    fireEvent.click(statusCard())
    expect(within(screen.getByRole('dialog', { name: 'Details for lando' })).getByTestId('agent-status-label')).toHaveTextContent('Waiting on you')
  })

  it('shows them in the desktop card too', () => {
    phoneViewport(false)
    useAgentReturns(takesKeys)
    question.state = waiting
    render(<Page url="/agents/lando" />)
    expect(screen.getByText('Open the terminal to see it.')).toBeInTheDocument()
    const keys = screen.getByRole('group', { name: 'Terminal keys' })
    fireEvent.click(within(keys).getByRole('button', { name: 'Escape' }))
    expect(input.keys.map((k) => [k.agent, k.key])).toEqual([['lando', 'escape']])
  })

  it('leaves the card with only the terminal line for an agent whose runtime takes no keys', () => {
    question.state = waiting
    render(<Page url="/agents/lando" />)
    expect(screen.getByText('Open the terminal to see it.')).toBeInTheDocument()
    expect(screen.queryByRole('group', { name: 'Terminal keys' })).not.toBeInTheDocument()
  })

  it('does not offer them in the Actions sheet: they are the fallback on the card only', async () => {
    const user = userEvent.setup()
    useAgentReturns(takesKeys)
    render(<Page url="/agents/lando" />)
    await user.click(actionsButton())
    const sheet = screen.getByRole('dialog', { name: 'Actions for lando' })
    expect(within(sheet).queryByRole('group', { name: 'Terminal keys' })).not.toBeInTheDocument()
    expect(within(sheet).getByRole('button', { name: 'Restart pod' })).toBeInTheDocument()
  })
})
