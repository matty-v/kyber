// MSW handlers for mock mode. Only the endpoints the Agent detail / list /
// create flows actually hit — not a complete backend mirror. Add more as new
// UI PRs need them. Activated conditionally via VITE_ENABLE_MOCKS=1; see
// src/mocks/init.ts.

import { http, HttpResponse, ws } from 'msw'
import {
  MOCK_AGENT_NAME,
  MOCK_MACHINE_NAME,
  mockAgent,
  mockAgentList,
  mockBootLog,
  mockComputeConfig,
  mockGitHubRepos,
  mockInboundBindings,
  mockMachine,
  mockMachineList,
  mockSecrets,
  mockStatusFromSearch,
  mockTokenUsage,
  withMockStatus,
} from './fixtures'
import { subagentFanOutJsonl, twoSessionJsonl } from '../lib/transcript-fixtures'
import { NDJSON, ndjson, subagentHandlers } from './subagents'

// Claude Code's folder-trust prompt as the control plane reports it (kind
// `prompt`): the words are the real prompt's, the folder is made up.
const mockPendingPrompt = {
  pending: true,
  id: 'screen-0123456789abcdef',
  kind: 'prompt' as const,
  questions: [
    {
      index: 0,
      text: 'Trust this folder?',
      detail: '/home/kyber/dev/newproj\nFiles here can run code without asking. Learn more',
      options: [{ label: 'No, exit' }, { label: 'Yes, I trust this folder' }],
      multiSelect: false,
    },
  ],
}

// The last avatar uploaded in mock mode.
let mockAvatar: { bytes: ArrayBuffer; type: string } | null = null

// Canned "attached to agent tmux" output for the exec WebSocket. Includes
// the Connected banner the terminal prints on onopen plus a plausible
// Claude Code prompt framing so screenshots communicate what the Shell +
// Activity tabs look like in the populated state.
const execAttachFrames: string[] = [
  '\r\x1b[32mConnected\x1b[0m\r\n',
  '\x1b[?1049h\x1b[H', // enter alt-screen + cursor home (simulated claude TUI)
  '\x1b[1m\x1b[38;5;45m╭─ Claude Code ──────────────────────────────────────────╮\x1b[0m\r\n',
  '\x1b[1m\x1b[38;5;45m│\x1b[0m Hello! I\u2019m ready to help with Kyber-related tasks.     \x1b[1m\x1b[38;5;45m│\x1b[0m\r\n',
  '\x1b[1m\x1b[38;5;45m│\x1b[0m Last job \u201cmorning-triage\u201d completed at 10:00 UTC.      \x1b[1m\x1b[38;5;45m│\x1b[0m\r\n',
  '\x1b[1m\x1b[38;5;45m│\x1b[0m Summary: 3 PRs opened overnight, 1 needs review.       \x1b[1m\x1b[38;5;45m│\x1b[0m\r\n',
  '\x1b[1m\x1b[38;5;45m╰────────────────────────────────────────────────────────╯\x1b[0m\r\n',
  '\r\n',
  '\x1b[90m> \x1b[0m',
]

const execShellFrames: string[] = [
  '\r\x1b[32mConnected\x1b[0m\r\n',
  '\r\n[Kyber agent shell — debug helpers]\r\n\r\n',
  '  agent          attach to the Claude Code tmux session (read/write)\r\n',
  '  peek           attach read-only — safer if the agent is mid-task\r\n',
  '  as-agent       become the kyber user (where the agent runs)\r\n',
  '  creds          show ~/.claude/.credentials.json (jq-formatted)\r\n',
  '  tg             show ~/.claude/channels/telegram/access.json\r\n',
  '  boot           tail bootstrap log\r\n',
  '  tokens         tail token-reporter log\r\n',
  '  cron-log       tail /persist/var/log/kyber-jobs.log\r\n',
  '  jobs           show rendered crontab\r\n',
  '  restart-agent  kill the tmux session — pod will restart cleanly\r\n',
  '\r\n',
  '\x1b[38;5;208mroot@agent-alice\x1b[0m:\x1b[38;5;39m/\x1b[0m# ',
]

const execEndpoint = ws.link('*/api/v1/agents/*/exec*')

// Counter shared by the /api/v1/fleet handler so its return values walk
// over time — used for sparkline screenshots and dev-mode demos.
let mockFleetTick = 0

// Match on path suffix — the PWA builds URLs from a base that the dev server
// reverse-proxies. Use wildcards so localhost:5173 and any configured server
// URL both resolve.
export const handlers = [
  http.get('*/api/v1/usage/events', () => HttpResponse.json({
    events: [{
      id: 'mock-usage-1', agentUID: 'mock-agent-uid', agent: MOCK_AGENT_NAME,
      observedAt: new Date().toISOString(), ingestedAt: new Date().toISOString(),
      runtime: 'claude', sourceFormat: 'claude-jsonl', sourceVersion: '1',
      sourceIdentity: 'mock:1', coverage: 'observed', configuredRoute: 'direct-api',
      routeID: 'mock-route', model: 'claude-sonnet-4-6', modelEvidence: 'observed',
      observedUpstreamProvider: null, reportedProviderLabel: null,
      inputUncached: 2000, output: 530, cacheRead: 520, cacheWrite: null,
    }],
    nextCursor: null,
    coverage: { detectedGapCount: 0, guaranteedComplete: false },
  })),
  http.get('*/api/v1/usage/limits', () => HttpResponse.json({
    subscriptions: [{
      provider: 'anthropic',
      account: { email: 'operator@example.com', plan: 'max' },
      limits: [
        { kind: 'session', percentUsed: 12, resetsAt: new Date(Date.now() + 3 * 3600_000).toISOString(), windowMinutes: 300, stale: false },
        { kind: 'weekly', percentUsed: 29, resetsAt: new Date(Date.now() + 4 * 86400_000).toISOString(), windowMinutes: 10080, stale: false },
        { kind: 'weekly', scope: 'Fable', percentUsed: 54, resetsAt: new Date(Date.now() + 4 * 86400_000).toISOString(), stale: false },
      ],
      observedAt: new Date(Date.now() - 120_000).toISOString(),
      sourceAgent: MOCK_AGENT_NAME,
      agents: [MOCK_AGENT_NAME],
    }],
  })),
  // cluster-info is the embedded app's bootstrap gate (EmbeddedClusterProvider
  // fetches it before mounting anything) — without this handler every
  // mock-backed page renders the "Could not reach the kyber control plane"
  // error and the screenshot suite fails at the gate.
  http.get('*/api/v1/cluster-info', () =>
    HttpResponse.json({ name: 'kyber-demo', version: '1.0.0', capabilities: [] }),
  ),

  // Sidebar + Settings poll this for the running build; without it the header
  // renders "version unavailable".
  http.get('*/api/v1/version', () =>
    HttpResponse.json({
      sha: 'a1b2c3d',
      buildDate: '2026-08-07T00:00:00Z',
      chartVersion: '1.0.0',
      substrate: 'k3s',
    }),
  ),

  http.get('*/api/v1/config', () => HttpResponse.json(mockComputeConfig)),

  // Rotate API key — return a deterministic-looking key so screenshots
  // are reproducible. Real backend generates 32 random bytes.
  http.post('*/api/v1/rotate-api-key', () =>
    HttpResponse.json({
      apiKey: 'rotated-mock-key-0000000000000000000000000000000000000000000000000000',
    }),
  ),

  // GitHub repo list — drives the Create Agent identity-repo dropdown (#134).
  http.get('*/api/v1/github/repos', () => HttpResponse.json(mockGitHubRepos)),

  // GitHub repo collision check — used by the create-new-from-template flow.
  // The mock returns true only for repos that already exist in mockGitHubRepos
  // (existing or templates) so the wizard's availability badge has both
  // outcomes to demonstrate.
  http.get('*/api/v1/github/repos/:owner/:name/exists', ({ params }) => {
    const fullName = `${params.owner}/${params.name}`
    const exists =
      mockGitHubRepos.repos.some((r) => r.fullName === fullName) ||
      mockGitHubRepos.templates.some((r) => r.fullName === fullName)
    return HttpResponse.json({ exists })
  }),

  // The mock agent is working with subagents, so the dashboard shows
  // "Working · 2 subagents" (MAT-231). Built per request so the activity
  // lease is fresh.
  http.get('*/api/v1/agents', () => {
    const now = Date.now()
    return HttpResponse.json({
      ...mockAgentList,
      items: mockAgentList.items.map((agent) => agent.id !== MOCK_AGENT_NAME ? agent : {
        ...agent,
        activity: {
          lastHeartbeatAt: new Date(now).toISOString(),
          work: {
            state: 'working', serverTime: new Date(now).toISOString(), observedAt: new Date(now).toISOString(),
            expiresAt: new Date(now + 60_000).toISOString(), stateSince: new Date(now - 95_000).toISOString(),
            lastWorkedAt: new Date(now).toISOString(),
            foregroundCount: 2, backgroundCount: 1, subagentCount: 2, backgroundSubagentCount: 0,
          },
        },
      }),
    })
  }),
  http.get(`*/api/v1/agents/${MOCK_AGENT_NAME}`, () => {
    // Allow screenshot / e2e tests to inject a scheduling-failure status
    // without mutating the global fixture. Set window.__mockAgentScheduling
    // before page.goto via page.addInitScript; cleared by reload.
    const mockWindow = window as unknown as {
      __mockAgentScheduling?: import('../lib/types').AgentSchedulingStatus
      __mockAgentRuntime?: string
    }
    const override = mockWindow.__mockAgentScheduling
    const hermes = mockWindow.__mockAgentRuntime === 'hermes'
    const codexOpenRouter = mockWindow.__mockAgentRuntime === 'codex-openrouter'
    const agent = codexOpenRouter ? {
      ...mockAgent,
      runtime: 'codex',
      authType: 'api-key' as const,
      model: 'cohere/north-mini-code:free',
      currentModel: 'cohere/north-mini-code:free',
      inference: { baseURL: 'https://openrouter.ai/api/v1', api: 'openai', model: 'cohere/north-mini-code:free', credentialSecret: 'mock-openrouter', credentialKey: 'api-key' },
      runtimeContract: mockComputeConfig.runtimes?.find(runtime => runtime.id === 'codex'),
    } : hermes ? {
      ...mockAgent,
      runtime: 'hermes',
      authType: 'api-key' as const,
      model: 'openai/gpt-6',
      tokenUsage: { ...mockTokenUsage, model: 'openai/gpt-6', provider: 'openrouter' },
      runtimeContract: mockComputeConfig.runtimes?.find(runtime => runtime.id === 'hermes'),
      jobs: undefined,
      lastJobRuns: undefined,
    } : mockAgent
    // Only Claude Code reports native subagents (MAT-231). Every mock runtime
    // reports its session controls, so the header menu and the phone Actions
    // sheet show "Restart session" as they do on a real running agent.
    const withCapabilities = {
      ...agent,
      runtimeCapabilities: {
        compaction: { supported: true, state: 'available' as const, reason: 'supported' },
        'session-restart': { supported: true, state: 'available' as const, reason: 'supported' },
        // Only Claude Code and Codex take a message or an interrupt.
        'session-input': agent.runtime === 'claude-code' || agent.runtime === 'codex'
          ? { supported: true, state: 'available' as const, reason: 'supported' }
          : { supported: false, state: 'unavailable' as const, reason: 'unsupported' },
        // The same runtimes take a single key (the "Terminal keys" row).
        'session-keys': agent.runtime === 'claude-code' || agent.runtime === 'codex'
          ? { supported: true, state: 'available' as const, reason: 'supported' }
          : { supported: false, state: 'unavailable' as const, reason: 'unsupported' },
        ...agent.runtimeCapabilities,
        'subagent-visibility': agent.runtime === 'claude-code'
          ? { supported: true, state: 'available' as const, reason: 'supported' }
          : { supported: false, state: 'unavailable' as const, reason: 'unsupported' },
      },
    }
    // `?mockStatus=<id>` on the page: the agent reports that status.
    const mockStatus = mockStatusFromSearch(window.location.search)
    const reported = mockStatus ? withMockStatus(withCapabilities, mockStatus) : withCapabilities
    return HttpResponse.json(override ? { ...reported, scheduling: override } : reported)
  }),
  // A prompt the agent's harness drew on its own screen (kind `prompt`,
  // MAT-264), for screenshots and e2e runs of the prompt card. Off unless
  // window.__mockPendingPrompt is set before the page loads (addInitScript);
  // answering it clears it. Without the flag the request goes unhandled, as
  // it always did in mock mode, and the card shows nothing.
  http.get(`*/api/v1/agents/${MOCK_AGENT_NAME}/pending-question`, ({ request }) => {
    const mockWindow = window as unknown as { __mockPendingPrompt?: boolean }
    if (!mockWindow.__mockPendingPrompt) return undefined
    // The prompt until it is answered, then nothing pending.
    const body = () => ({
      supported: true as const,
      ...(mockWindow.__mockPendingPrompt ? mockPendingPrompt : { pending: false }),
      observedAt: new Date().toISOString(),
    })
    const stream = new URL(request.url).searchParams.get('stream')
    if (stream !== '1' && stream !== 'true') return HttpResponse.json(body())
    return new HttpResponse(
      ndjson([{ type: 'snapshot', ...body() }], (write) => {
        write({ type: 'snapshot', ...body() })
        return true
      }, 2000),
      { headers: NDJSON },
    )
  }),
  http.post(`*/api/v1/agents/${MOCK_AGENT_NAME}/pending-question/answer`, () => {
    const mockWindow = window as unknown as { __mockPendingPrompt?: boolean }
    if (!mockWindow.__mockPendingPrompt) return undefined
    mockWindow.__mockPendingPrompt = false
    return HttpResponse.json({ result: 'closed' })
  }),
  // A message to the agent and "Interrupt": both are accepted,
  // as from a running agent that is working.
  http.post(`*/api/v1/agents/${MOCK_AGENT_NAME}/message`, () => new HttpResponse(null, { status: 204 })),
  http.post(`*/api/v1/agents/${MOCK_AGENT_NAME}/interrupt`, () => new HttpResponse(null, { status: 204 })),
  // One key into the agent's terminal ("Terminal keys"): accepted when it is
  // a key the server takes, refused like the server otherwise.
  http.post(`*/api/v1/agents/${MOCK_AGENT_NAME}/key`, async ({ request }) => {
    const body = (await request.json().catch(() => null)) as { key?: unknown } | null
    const keys = ['up', 'down', 'enter', 'escape', 'tab', 'space', '1', '2', '3', '4', '5', '6', '7', '8', '9', 'y', 'n']
    if (typeof body?.key !== 'string' || !keys.includes(body.key)) {
      return HttpResponse.json({ error: { code: 'bad_request', message: 'key must be one of the listed keys' } }, { status: 400 })
    }
    return new HttpResponse(null, { status: 204 })
  }),
  // The agent's own authenticated model catalog, for the model sheet.
  http.get(`*/api/v1/agents/${MOCK_AGENT_NAME}/models`, () =>
    HttpResponse.json({
      models: [
        { id: 'claude-sonnet-4-6', displayName: 'Sonnet 4.6', contextWindow: 200_000, contextWindowKnown: true },
        { id: 'claude-opus-4-7', displayName: 'Opus 4.7', contextWindow: 1_000_000, contextWindowKnown: true },
        { id: 'claude-haiku-4-5', displayName: 'Haiku 4.5', contextWindow: 200_000, contextWindowKnown: true },
      ],
    }),
  ),
  // The agent's skills, as its own disk scan reports them: the phone
  // screen's agent details and the console's Skills section.
  http.get(`*/api/v1/agents/${MOCK_AGENT_NAME}/skills`, () => {
    const skill = (name: string, source: 'identity' | 'platform', description: string) => ({ name, description, source, path: `skills/${name}`, linked: ['claude-code'] })
    const skills = [
      skill('sync-identity', 'identity', 'Save any change to the identity repo'),
      skill('telegram-messaging', 'platform', 'Buttons, reactions, edits, attachments'),
      skill('restart', 'identity', 'Save a summary, then exit cleanly'),
      skill('compact-memory', 'identity', 'Curate and prune long-term memory'),
      skill('a2a-client', 'platform', 'Delegate work to configured peers'),
      skill('w', 'identity', 'Save memories from this session'),
    ]
    return HttpResponse.json({
      agent: MOCK_AGENT_NAME,
      reportedAt: new Date(Date.now() - 20 * 60_000).toISOString(),
      skills,
      issues: [],
      summary: { total: skills.length, broken: 0, warnings: 0, healthy: skills.length, otherIssues: 0 },
    })
  }),
  http.get(`*/api/v1/agents/${MOCK_AGENT_NAME}/token-usage`, () => {
    const hermes = (window as unknown as { __mockAgentRuntime?: string }).__mockAgentRuntime === 'hermes'
    return HttpResponse.json(hermes ? { ...mockTokenUsage, model: 'openai/gpt-6', provider: 'openrouter' } : mockTokenUsage)
  }),
  http.get(`*/api/v1/agents/${MOCK_AGENT_NAME}/secrets`, () =>
    HttpResponse.json({ items: mockSecrets }),
  ),

  // Inbound bindings — list, plus a no-op PATCH used by the edit dialog
  // (#222). The PATCH handler echoes the incoming body merged onto the
  // matched binding so the wizard's success path reflects the operator's
  // edits.
  http.get(`*/api/v1/agents/${MOCK_AGENT_NAME}/inbound-bindings`, () =>
    HttpResponse.json({ bindings: mockInboundBindings }),
  ),
  http.patch(
    `*/api/v1/agents/${MOCK_AGENT_NAME}/inbound-bindings/:bindingName`,
    async ({ request, params }) => {
      const body = (await request.json()) as Record<string, unknown>
      const target = mockInboundBindings.find((b) => b.name === params.bindingName)
      if (!target) {
        return HttpResponse.json(
          { error: { code: 'not_found', message: 'binding not found' } },
          { status: 404 },
        )
      }
      return HttpResponse.json({ ...target, ...body })
    },
  ),
  // Pod boot log endpoint streams — LogViewer is happy with a single blob
  // returned synchronously for screenshot purposes. source=archive (#431)
  // returns a distinct durable-window blob so the Archive view has content.
  http.get(`*/api/v1/agents/${MOCK_AGENT_NAME}/logs`, ({ request }) => {
    const url = new URL(request.url)
    const source = url.searchParams.get('source')
    if (source === 'transcript') {
      return HttpResponse.text(`${twoSessionJsonl}\n${subagentFanOutJsonl}`, {
        headers: { 'Content-Type': 'text/plain; charset=utf-8' },
      })
    }
    const body =
      source === 'archive'
        ? `[archive ${url.searchParams.get('since') ?? ''} → ${url.searchParams.get('until') ?? ''}]\n${mockBootLog}`
        : mockBootLog
    return HttpResponse.text(body, {
      headers: { 'Content-Type': 'text/plain; charset=utf-8' },
    })
  }),

  ...subagentHandlers(MOCK_AGENT_NAME),

  http.get('*/api/v1/machines', () => HttpResponse.json(mockMachineList)),
  http.get(`*/api/v1/machines/${MOCK_MACHINE_NAME}`, () => HttpResponse.json(mockMachine)),

  // Fleet summary endpoint. Returns a baseline snapshot, but jitters the
  // counts across calls so the sparkline screenshots (#104) show a real
  // trend as the rolling window fills. The jitter only affects mock
  // mode — production responses are still authoritative.
  http.get('*/api/v1/fleet', () => {
    const tick = mockFleetTick++
    // A small periodic walk that visits 0–3 in each phase. Looks like a
    // fleet that's restarting / scaling, not a flat line.
    const wave = (offset: number) => Math.abs((tick + offset) % 7 - 3)
    return HttpResponse.json({
      machineCount: 2 + wave(0) % 2,
      agentCount: 3 + wave(2) % 3,
      machinesByPhase: {
        Running: 2 + (wave(0) % 2),
        Failed: wave(1) > 2 ? 1 : 0,
      },
      agentsByPhase: {
        Running: 3 + (wave(2) % 2),
        Restarting: wave(3) > 2 ? 1 : 0,
      },
    })
  }),

  // PATCH / mutation endpoints — echo the request body so optimistic updates
  // resolve cleanly in the mock. Screenshots don't interact with these but
  // toasts fire on unhandled mutations.
  http.patch(`*/api/v1/agents/${MOCK_AGENT_NAME}`, async ({ request }) => {
    const body = (await request.json()) as Partial<typeof mockAgent>
    return HttpResponse.json({ ...mockAgent, ...body })
  }),

  // Avatar upload/remove echo a versioned avatarUrl; GET serves back the last
  // uploaded image, so the General settings row can be exercised in mock mode.
  http.put(`*/api/v1/agents/${MOCK_AGENT_NAME}/profile/avatar`, async ({ request }) => {
    mockAvatar = { bytes: await request.arrayBuffer(), type: request.headers.get('Content-Type') ?? 'image/png' }
    const avatarUrl = `/api/v1/agents/${MOCK_AGENT_NAME}/profile/avatar?v=${Date.now().toString(36)}`
    return HttpResponse.json({ ...mockAgent, profile: { ...mockAgent.profile, avatarUrl } })
  }),
  http.get(`*/api/v1/agents/${MOCK_AGENT_NAME}/profile/avatar`, () =>
    mockAvatar
      ? new HttpResponse(mockAvatar.bytes, { headers: { 'Content-Type': mockAvatar.type } })
      : HttpResponse.json({ error: { code: 'not_found', message: 'agent has no avatar' } }, { status: 404 }),
  ),
  http.delete(`*/api/v1/agents/${MOCK_AGENT_NAME}/profile/avatar`, () => {
    mockAvatar = null
    return new HttpResponse(null, { status: 204 })
  }),

  // WebSocket mock for the exec endpoint — picks frames based on ?mode=…
  // query param. Pushes the canned banner + a few frames, then stays open
  // so the terminal shows a populated screen instead of [connection error].
  execEndpoint.addEventListener('connection', ({ client }) => {
    const encoder = new TextEncoder()
    const url = new URL(client.url)
    const frames = url.searchParams.get('mode') === 'shell' ? execShellFrames : execAttachFrames
    // Small stagger so the terminal can paint intermediate frames rather
    // than receiving everything in a single write — makes screenshots of
    // in-progress rendering more realistic.
    frames.forEach((frame, i) => {
      setTimeout(() => client.send(encoder.encode(frame)), 20 * i)
    })
  }),
]
