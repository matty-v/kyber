import { describe, it, expect, beforeEach, vi } from 'vitest'
import { createApiClient } from './api'
import { projectWork } from './activity'
import type { Agent } from './types'
import type { Cluster } from './cluster-context'

// Minimal localStorage polyfill for the node test environment.
// jsdom / happy-dom are not installed; we stub the global directly.
function makeLocalStorage(): Storage {
  const store: Record<string, string> = {}
  return {
    getItem: (k: string) => store[k] ?? null,
    setItem: (k: string, v: string) => { store[k] = v },
    removeItem: (k: string) => { delete store[k] },
    clear: () => { Object.keys(store).forEach(k => delete store[k]) },
    key: (i: number) => Object.keys(store)[i] ?? null,
    get length() { return Object.keys(store).length },
  } as Storage
}

const localStorageMock = makeLocalStorage()
vi.stubGlobal('localStorage', localStorageMock)

const mockCluster: Cluster = {
  id: 'local',
  name: 'kyber-test',
  baseURL: 'http://localhost:8080',
  apiKey: 'test-key',
  version: '1.0.0',
  capabilities: [],
}

function mockFetch(body: unknown, status = 200): void {
  const fetchMock = vi.fn().mockResolvedValue({
    ok: status < 400,
    status,
    json: async () => body,
  }) as unknown as typeof fetch
  vi.stubGlobal('fetch', fetchMock)
}

describe('getComputeConfig', () => {
  beforeEach(() => {
    // reset localStorage so API key doesn't leak across tests
    localStorage.clear()
  })

  it('returns the parsed response', async () => {
    mockFetch({
      compute: { provider: 'mock' },
      models: [{ id: 'claude-opus-4-7', contextWindow: 1_000_000 }],
    })
    const api = createApiClient(mockCluster)
    const cfg = await api.getComputeConfig()
    expect(cfg.compute.provider).toBe('mock')
    expect(cfg.models[0].id).toBe('claude-opus-4-7')
    expect(cfg.models[0].contextWindow).toBe(1_000_000)
  })

  it('works for provider=gce', async () => {
    mockFetch({
      compute: { provider: 'gce' },
      models: [{ id: 'claude-sonnet-4-6', contextWindow: 1_000_000 }],
    })
    const api = createApiClient(mockCluster)
    const cfg = await api.getComputeConfig()
    expect(cfg.compute.provider).toBe('gce')
    expect(cfg.models.length).toBe(1)
  })

  it('surfaces empty provider when server has none configured', async () => {
    mockFetch({ compute: { provider: '' }, models: [] })
    const api = createApiClient(mockCluster)
    const cfg = await api.getComputeConfig()
    expect(cfg.compute.provider).toBe('')
    expect(cfg.models).toEqual([])
  })
})

describe('security history', () => {
  it('encodes filters and preserves wide counter strings', async () => {
    const page = { observedAt: '2026-10-23T00:00:00Z', snapshot: '9007199254740993',
      coverage: 'partial-sensitive-access', warnings: [], items: [{ credentialGeneration: '18446744073709551615' }] }
    mockFetch(page)
    const result = await createApiClient(mockCluster).getSecurityEvents({ credentialId: 'issuer/monitor', action: 'logs:read', limit: 2, cursor: 'opaque-continuation', includeHistoryViews: false })
    expect(fetch).toHaveBeenCalledWith('http://localhost:8080/api/v1/security-events?credentialId=issuer%2Fmonitor&action=logs%3Aread&limit=2&cursor=opaque-continuation&includeHistoryViews=false', expect.any(Object))
    expect(result.snapshot).toBe('9007199254740993')
    expect(result.items[0].credentialGeneration).toBe('18446744073709551615')
  })
})

describe('logging discovery', () => {
  beforeEach(() => {
    localStorage.clear()
  })

  it('loads logging settings', async () => {
    mockFetch({
      globalLevel: 'info',
      componentOverrides: { 'status-sidecar': 'debug' },
      archiveRetentionDays: 30,
      managedBy: 'helm',
    })
    const settings = await createApiClient(mockCluster).getLoggingSettings()
    expect(settings.componentOverrides['status-sidecar']).toBe('debug')
    expect(fetch).toHaveBeenCalledWith(
      'http://localhost:8080/api/v1/logging/settings',
      expect.any(Object),
    )
  })

  it('loads logging targets', async () => {
    mockFetch({ targets: [], selector: 'app.kubernetes.io/part-of=kyber' })
    const response = await createApiClient(mockCluster).getLoggingTargets()
    expect(response.targets).toEqual([])
    expect(response.selector).toBe('app.kubernetes.io/part-of=kyber')
  })
})

describe('kyber_server_url migration (kyber#123)', () => {
  // The migration runs once at module-import time. vitest caches modules
  // across test files, so we re-import with a fresh localStorage to observe
  // the behavior deterministically.
  beforeEach(() => {
    localStorage.clear()
    vi.resetModules()
  })

  it('evicts a stored server URL equal to current origin', async () => {
    localStorage.setItem('kyber_server_url', 'http://localhost:3000')
    // Stub window.location.origin to match what's stored — the original D5
    // rule would fire here; the unconditional rule fires here too.
    vi.stubGlobal('window', { location: { origin: 'http://localhost:3000' } })
    await import('./api')
    expect(localStorage.getItem('kyber_server_url')).toBeNull()
  })

  it('evicts a stored server URL that differs from current origin (the tunnel-flip case)', async () => {
    localStorage.setItem('kyber_server_url', 'https://old-tunnel.example.com')
    vi.stubGlobal('window', { location: { origin: 'https://new-tunnel.example.com' } })
    await import('./api')
    expect(localStorage.getItem('kyber_server_url')).toBeNull()
  })

  it('is a no-op when the key is absent', async () => {
    // Neither get nor set should throw, and no spurious key should appear.
    await import('./api')
    expect(localStorage.getItem('kyber_server_url')).toBeNull()
  })
})

describe('getVersion', () => {
  beforeEach(() => {
    localStorage.clear()
  })

  it('returns the parsed VersionInfo', async () => {
    mockFetch({
      sha: 'abc1234',
      buildDate: '2026-04-21T17:30:00Z',
      chartVersion: '0.1.0',
      substrate: 'kyber-razer',
    })
    const api = createApiClient(mockCluster)
    const v = await api.getVersion()
    expect(v.sha).toBe('abc1234')
    expect(v.buildDate).toBe('2026-04-21T17:30:00Z')
    expect(v.chartVersion).toBe('0.1.0')
    expect(v.substrate).toBe('kyber-razer')
  })

  it('handles an all-empty response (pre-auth or dev build)', async () => {
    mockFetch({ sha: '', buildDate: '', chartVersion: '', substrate: '' })
    const api = createApiClient(mockCluster)
    const v = await api.getVersion()
    expect(v.sha).toBe('')
    expect(v.substrate).toBe('')
  })
})

describe('getSubscriptionLimits (MAT-237)', () => {
  beforeEach(() => {
    localStorage.clear()
  })

  it('GETs /api/v1/usage/limits and returns the subscriptions as sent', async () => {
    const body = {
      subscriptions: [{
        provider: 'anthropic',
        account: { email: 'operator@example.com', plan: 'max' },
        limits: [
          { kind: 'weekly', percentUsed: 29, resetsAt: '2026-12-24T09:00:00Z', windowMinutes: 10080, stale: false },
          { kind: 'weekly', scope: 'Fable', percentUsed: 54, resetsAt: '2026-12-24T09:00:00Z', stale: false },
          { kind: 'other', scope: 'codex_other', percentUsed: 3, stale: false },
        ],
        observedAt: '2026-12-20T12:00:00Z',
        sourceAgent: 'dave',
        agents: ['dave', 'k2so'],
      }],
    }
    const fetchMock = vi.fn().mockResolvedValue({ ok: true, status: 200, json: async () => body }) as unknown as typeof fetch
    vi.stubGlobal('fetch', fetchMock)

    const api = createApiClient(mockCluster)
    const got = await api.getSubscriptionLimits()

    const [url, init] = (fetchMock as unknown as { mock: { calls: [string, RequestInit][] } }).mock.calls[0]
    expect(url).toBe('http://localhost:8080/api/v1/usage/limits')
    expect(init.method).toBe('GET')
    expect(got).toEqual(body)
    // A scoped limit keeps its scope; an absent reset time stays absent.
    expect(got.subscriptions[0].limits[1].scope).toBe('Fable')
    expect(got.subscriptions[0].limits[2].resetsAt).toBeUndefined()
  })

  it('returns an empty list when no agent has reported', async () => {
    mockFetch({ subscriptions: [] })
    const api = createApiClient(mockCluster)
    expect((await api.getSubscriptionLimits()).subscriptions).toEqual([])
  })
})

describe('forceNeedsAuthAgent (#395)', () => {
  beforeEach(() => {
    localStorage.clear()
  })

  it('POSTs to the force-needs-auth sub-action for the named agent', async () => {
    const fetchMock = vi.fn().mockResolvedValue({
      ok: true,
      status: 200,
      json: async () => ({}),
    }) as unknown as typeof fetch
    vi.stubGlobal('fetch', fetchMock)

    const api = createApiClient(mockCluster)
    await api.forceNeedsAuthAgent('dave')

    const calls = (fetchMock as unknown as { mock: { calls: unknown[][] } }).mock.calls
    expect(calls.length).toBe(1)
    const [url, init] = calls[0] as [string, RequestInit]
    expect(url).toBe('http://localhost:8080/api/v1/agents/dave/force-needs-auth')
    expect(init.method).toBe('POST')
  })
})

describe('repairAgentRuntime', () => {
  it('POSTs to the encoded repair-runtime sub-action', async () => {
    const fetchMock = vi.fn().mockResolvedValue({
      ok: true,
      status: 202,
      json: async () => ({ agent: 'han solo', runtime: 'codex', message: 'ok', output: 'verified' }),
    }) as unknown as typeof fetch
    vi.stubGlobal('fetch', fetchMock)

    await createApiClient(mockCluster).repairAgentRuntime('han solo')

    const [[url, init]] = (fetchMock as unknown as { mock: { calls: [string, RequestInit][][] } }).mock.calls
    expect(url).toBe('http://localhost:8080/api/v1/agents/han%20solo/repair-runtime')
    expect(init.method).toBe('POST')
  })
})

describe('switchAgentRuntime', () => {
  it('sends the target to the encoded lifecycle action', async () => {
    const fetchMock = vi.fn().mockResolvedValue({
      ok: true, status: 202,
      json: async () => ({ agent: 'han solo', runtime: 'claude-code', message: 'moving to NeedsAuth', jobTurnHooksSupported: true }),
    }) as unknown as typeof fetch
    vi.stubGlobal('fetch', fetchMock)
    await createApiClient(mockCluster).switchAgentRuntime('han solo', 'claude-code')
    const [[url, init]] = (fetchMock as unknown as { mock: { calls: [string, RequestInit][][] } }).mock.calls
    expect(url).toBe('http://localhost:8080/api/v1/agents/han%20solo/switch-runtime')
    expect(init.method).toBe('POST')
    expect(JSON.parse(init.body as string)).toEqual({ runtime: 'claude-code' })
  })

  it('sends a chosen target auth mode', async () => {
    const fetchMock = vi.fn().mockResolvedValue({
      ok: true, status: 202,
      json: async () => ({ agent: 'han', runtime: 'hermes', authType: 'api-key', message: 'moving to NeedsAuth', jobTurnHooksSupported: false }),
    }) as unknown as typeof fetch
    vi.stubGlobal('fetch', fetchMock)
    await createApiClient(mockCluster).switchAgentRuntime('han', 'hermes', 'api-key')
    const [[, init]] = (fetchMock as unknown as { mock: { calls: [string, RequestInit][][] } }).mock.calls
    expect(JSON.parse(init.body as string)).toEqual({ runtime: 'hermes', authType: 'api-key' })
  })
})

describe('reauthorizeAPIKey', () => {
  it('sends the target key through the runtime auth action', async () => {
    const fetchMock = vi.fn().mockResolvedValue({ ok: true, status: 204 }) as unknown as typeof fetch
    vi.stubGlobal('fetch', fetchMock)
    await createApiClient(mockCluster).reauthorizeAPIKey('han solo', 'new-key')
    const [[url, init]] = (fetchMock as unknown as { mock: { calls: [string, RequestInit][][] } }).mock.calls
    expect(url).toBe('http://localhost:8080/api/v1/agents/han%20solo/auth')
    expect(init.method).toBe('POST')
    expect(JSON.parse(init.body as string)).toEqual({ apiKey: 'new-key' })
  })
})

describe('logStream — source/window query building (kyber#431)', () => {
  beforeEach(() => {
    localStorage.clear()
  })

  // Stubs fetch to capture the request URL and return a tiny readable body so
  // logStream's ReadableStream resolves. Returns a fn to read the captured URL.
  function mockLogFetch(text: string): () => string {
    let captured = ''
    const fetchMock = vi.fn().mockImplementation((url: string) => {
      captured = url
      const body = new ReadableStream<Uint8Array>({
        start(c) {
          c.enqueue(new TextEncoder().encode(text))
          c.close()
        },
      })
      return Promise.resolve({ ok: true, status: 200, body, headers: new Headers() })
    }) as unknown as typeof fetch
    vi.stubGlobal('fetch', fetchMock)
    return () => captured
  }

  async function drain(stream: ReadableStream<string>): Promise<string> {
    const reader = stream.getReader()
    let out = ''
    for (;;) {
      const { done, value } = await reader.read()
      if (done) break
      out += value
    }
    return out
  }

  it('builds source=archive with RFC3339 since/until and omits follow/tail', async () => {
    const getURL = mockLogFetch('archived line\n')
    const api = createApiClient(mockCluster)
    const text = await drain(
      api.logStream('agent', 'dave', {
        source: 'archive',
        since: '2026-06-03T10:00:00Z',
        until: '2026-06-03T11:00:00Z',
      }),
    )
    const url = getURL()
    expect(url).toContain('/api/v1/agents/dave/logs?')
    expect(url).toContain('source=archive')
    expect(url).toContain('since=2026-06-03T10%3A00%3A00Z')
    expect(url).toContain('until=2026-06-03T11%3A00%3A00Z')
    expect(url).not.toContain('follow=')
    expect(url).not.toContain('tail=')
    expect(text).toBe('archived line\n')
  })

  it('defaults to the live path (follow/tail) with no source param', async () => {
    const getURL = mockLogFetch('live line\n')
    const api = createApiClient(mockCluster)
    await drain(api.logStream('agent', 'dave', { follow: true, tail: 200 }))
    const url = getURL()
    expect(url).toContain('follow=true')
    expect(url).toContain('tail=200')
    expect(url).not.toContain('source=')
    expect(url).not.toContain('until=')
  })
})

describe('generic logging client (kyber#105)', () => {
  it('streams an identity-bound live target', async () => {
    let captured = ''
    vi.stubGlobal('fetch', vi.fn().mockImplementation((url: string) => {
      captured = url
      const body = new ReadableStream<Uint8Array>({
        start(c) { c.enqueue(new TextEncoder().encode('hello\n')); c.close() },
      })
      return Promise.resolve({ ok: true, status: 200, body, headers: new Headers() })
    }))
    const result = await createApiClient(mockCluster).loggingStream({
      pod: 'agent-sol-0', podUid: 'uid-1', container: 'agent', component: 'agent', workload: 'sol', follow: true, tail: 500,
    })
    const reader = result.stream.getReader()
    expect((await reader.read()).value).toBe('hello\n')
    expect(captured).toContain('/api/v1/logging/logs?')
    expect(captured).toContain('podUid=uid-1')
    expect(captured).toContain('container=agent')
    expect(captured).toContain('follow=true')
  })

  it('downloads a bounded text export and reports truncation', async () => {
    vi.stubGlobal('fetch', vi.fn().mockResolvedValue(new Response('hello\n', {
      status: 200,
      headers: {
        'Content-Disposition': 'attachment; filename="kyber-agent.log"',
        'X-Kyber-Log-Truncated': 'true',
      },
    })))
    const result = await createApiClient(mockCluster).exportLogging({
      pod: 'agent-sol-0', podUid: 'uid-1', container: 'agent', component: 'agent', workload: 'sol', format: 'text',
      since: '2026-06-03T10:00:00Z', until: '2026-06-03T11:00:00Z',
    })
    expect(result.filename).toBe('kyber-agent.log')
    expect(result.truncated).toBe(true)
    expect(await result.blob.text()).toBe('hello\n')
    expect(fetch).toHaveBeenCalledWith(expect.stringContaining('format=text'), expect.any(Object))
  })

  it('propagates archive truncation headers with the stream', async () => {
    vi.stubGlobal('fetch', vi.fn().mockResolvedValue(new Response('partial\n', {
      status: 200,
      headers: { 'X-Kyber-Log-Truncated': 'true' },
    })))
    const result = await createApiClient(mockCluster).loggingStream({
      pod: 'archived-uid-old', podUid: 'uid-old', container: 'control-plane',
      component: 'control-plane', workload: 'control-plane', source: 'archive',
    })
    expect(result.truncated).toBe(true)
    expect((await result.stream.getReader().read()).value).toBe('partial\n')
  })
})

describe('disk export', () => {
  it('starts, lists and cancels exports on the encoded agent path', async () => {
    const job = { id: 'j1', kind: 'export', agent: 'han solo', state: 'queued', bytesDone: 0, createdAt: '2026-09-22T00:00:00Z', cancelable: true, downloadable: false }
    const fetchMock = vi.fn()
      .mockResolvedValueOnce({ ok: true, status: 202, json: async () => job })
      .mockResolvedValueOnce({ ok: true, status: 200, json: async () => ({ exports: [job] }) })
      .mockResolvedValueOnce({ ok: true, status: 202, json: async () => job }) as unknown as typeof fetch
    vi.stubGlobal('fetch', fetchMock)
    const api = createApiClient(mockCluster)
    await api.startAgentExport('han solo')
    expect(await api.listAgentExports('han solo')).toEqual([job])
    await api.cancelAgentExport('han solo', 'j1')
    const calls = (fetchMock as unknown as { mock: { calls: [string, RequestInit][] } }).mock.calls
    expect(calls.map(([url, init]) => `${init.method} ${url}`)).toEqual([
      'POST http://localhost:8080/api/v1/agents/han%20solo/exports',
      'GET http://localhost:8080/api/v1/agents/han%20solo/exports',
      'POST http://localhost:8080/api/v1/agents/han%20solo/exports/j1/cancel',
    ])
  })

  it('deletes exports and uploads on their encoded paths', async () => {
    const fetchMock = vi.fn().mockResolvedValue({ ok: true, status: 204, json: async () => undefined }) as unknown as typeof fetch
    vi.stubGlobal('fetch', fetchMock)
    const api = createApiClient(mockCluster)
    await api.deleteAgentExport('han solo', 'j1')
    await api.deleteArchiveUpload('u 1')
    const calls = (fetchMock as unknown as { mock: { calls: [string, RequestInit][] } }).mock.calls
    expect(calls.map(([url, init]) => `${init.method} ${url}`)).toEqual([
      'DELETE http://localhost:8080/api/v1/agents/han%20solo/exports/j1',
      'DELETE http://localhost:8080/api/v1/archive-uploads/u%201',
    ])
  })

  it('resolves the download link against the cluster base URL', async () => {
    mockFetch({ url: '/api/v1/archive-downloads/tok', expiresAt: '2026-09-22T00:10:00Z', filename: 'han-disk.zip' })
    const link = await createApiClient(mockCluster).createExportDownloadLink('han', 'j1')
    expect(link.url).toBe('http://localhost:8080/api/v1/archive-downloads/tok')
    expect(link.filename).toBe('han-disk.zip')
  })
})

describe('create from archive', () => {
  it('creates an agent from an export on the imports endpoint', async () => {
    const fetchMock = vi.fn().mockResolvedValue({ ok: true, status: 202, json: async () => ({ import: { id: 'i1' }, agent: { id: 'leia' } }) }) as unknown as typeof fetch
    vi.stubGlobal('fetch', fetchMock)
    const agent = { name: 'leia', machine: 'm1', runtime: 'claude-code', resources: { cpu: '1', memory: '2Gi', disk: '20Gi' }, secrets: { authType: 'oauth' } }
    await createApiClient(mockCluster).createAgentFromArchive({ source: { exportId: 'e1' }, agent: agent as never })
    const [[url, init]] = (fetchMock as unknown as { mock: { calls: [string, RequestInit][] } }).mock.calls
    expect(url).toBe('http://localhost:8080/api/v1/agent-imports')
    expect(JSON.parse(init.body as string)).toEqual({ source: { exportId: 'e1' }, agent })
  })

  it('lists imports for one agent', async () => {
    mockFetch({ imports: [{ id: 'i1' }] })
    const got = await createApiClient(mockCluster).listAgentImports('han solo')
    expect(got).toEqual([{ id: 'i1' }])
    const [[url]] = (fetch as unknown as { mock: { calls: [string][] } }).mock.calls
    expect(url).toBe('http://localhost:8080/api/v1/agent-imports?agent=han%20solo')
  })
})

describe('agent avatar', () => {
  it('PUTs the raw image with its own content type', async () => {
    mockFetch({ id: 'vault', profile: { avatarUrl: '/api/v1/agents/vault/profile/avatar?v=1' } })
    const api = createApiClient(mockCluster)
    const file = new Blob(['img'], { type: 'image/webp' })
    const agent = await api.uploadAgentAvatar('vault', file)
    expect(agent.profile?.avatarUrl).toContain('?v=1')
    const [url, init] = vi.mocked(fetch).mock.calls[0]
    expect(url).toBe('http://localhost:8080/api/v1/agents/vault/profile/avatar')
    expect(init).toMatchObject({ method: 'PUT', body: file, headers: { 'Content-Type': 'image/webp', Authorization: 'Bearer test-key' } })
  })

  it('surfaces the server error code on a rejected upload', async () => {
    mockFetch({ error: { code: 'avatar_too_large', message: 'avatar must be at most 1 MiB' } }, 413)
    const api = createApiClient(mockCluster)
    await expect(api.uploadAgentAvatar('vault', new Blob(['x'], { type: 'image/png' }))).rejects.toMatchObject({
      status: 413,
      code: 'avatar_too_large',
    })
  })

  it('DELETEs the avatar', async () => {
    mockFetch(undefined, 204)
    const api = createApiClient(mockCluster)
    await api.deleteAgentAvatar('vault')
    const [url, init] = vi.mocked(fetch).mock.calls[0]
    expect(url).toBe('http://localhost:8080/api/v1/agents/vault/profile/avatar')
    expect(init).toMatchObject({ method: 'DELETE' })
  })
})

describe('managed operator credential changes', () => {
  beforeEach(() => localStorage.clear())

  it('sends the reviewed version once and keeps prepared material out of storage', async () => {
    mockFetch({ operationId: 'operation-fixture', action: 'credential:create', credentialId: 'credential-fixture', status: 'pending', observedAt: '2026-10-24T12:00:00Z' }, 202)
    const api = createApiClient(mockCluster)
    const result = await api.mutateOperatorCredential({
      operationId: 'operation-fixture', action: 'create', key: 'prepared-key-fixture',
      policy: { name: 'Build integration', role: 'restricted', scopes: ['tasks:read'], agentResources: [], machineResources: [] },
    }, '"reviewed-version"')
    expect(result.status).toBe('pending')
    expect(fetch).toHaveBeenCalledTimes(1)
    const [url, options] = vi.mocked(fetch).mock.calls[0]
    expect(url).toBe('http://localhost:8080/api/v1/operator-credentials/mutations')
    expect(options?.headers).toMatchObject({ 'If-Match': '"reviewed-version"', Authorization: 'Bearer test-key' })
    expect(JSON.parse(String(options?.body)).key).toBe('prepared-key-fixture')
    for (let i = 0; i < localStorage.length; i++) {
      const name = localStorage.key(i) ?? ''
      expect(name).not.toContain('prepared-key-fixture')
      expect(localStorage.getItem(name) ?? '').not.toContain('prepared-key-fixture')
    }
  })

  it('does not resubmit a change when admission is unconfirmed', async () => {
    mockFetch({ error: { code: 'credential_admission_unconfirmed', message: 'Check this operation before retrying.' } }, 503)
    const api = createApiClient(mockCluster)
    await expect(api.mutateOperatorCredential({ operationId: 'operation-fixture', action: 'revoke', credentialId: 'credential-fixture' }, '"reviewed-version"'))
      .rejects.toMatchObject({ status: 503, code: 'credential_admission_unconfirmed' })
    expect(fetch).toHaveBeenCalledTimes(1)
  })

  it('checks the existing operation without sending key material again', async () => {
    mockFetch({ operationId: 'operation-fixture', action: 'credential:rotate', credentialId: 'credential-fixture', status: 'success', observedAt: '2026-10-24T12:00:00Z' })
    const api = createApiClient(mockCluster)
    await api.getOperatorCredentialOperation('operation-fixture')
    expect(fetch).toHaveBeenCalledTimes(1)
    const [url, options] = vi.mocked(fetch).mock.calls[0]
    expect(url).toBe('http://localhost:8080/api/v1/operator-credential-operations?operationId=operation-fixture')
    expect(options?.method).toBe('GET')
    expect(options?.body).toBeUndefined()
  })
})

describe('interrupted credential change recovery', () => {
  it('sends an explicit recovery request with only the operation identity', async () => {
    mockFetch({ operationId: 'operation-fixture', action: 'credential:create', credentialId: 'credential-fixture', status: 'failure', observedAt: '2026-10-24T12:00:00Z' })
    const result = await createApiClient(mockCluster).reconcileOperatorCredentialOperation('operation-fixture')
    expect(result.status).toBe('failure')
    expect(fetch).toHaveBeenCalledTimes(1)
    const [url, options] = vi.mocked(fetch).mock.calls[0]
    expect(url).toBe('http://localhost:8080/api/v1/operator-credential-operations/reconcile')
    expect(options?.method).toBe('POST')
    expect(JSON.parse(String(options?.body))).toEqual({ operationId: 'operation-fixture' })
  })
})

describe('key management choices and pending changes', () => {
  it('reads choices without key material and encodes pending continuations', async () => {
    mockFetch({ version: 1, namespace: 'kyber-system', permissions: [] })
    const api = createApiClient(mockCluster)
    await api.getOperatorCredentialOptions()
    expect(vi.mocked(fetch).mock.calls[0][0]).toBe('http://localhost:8080/api/v1/operator-credentials/options')
    mockFetch({ items: [], next: 'next-fixture' })
    await api.getPendingOperatorCredentialOperations('cursor /?')
    const [url, options] = vi.mocked(fetch).mock.calls.at(-1)!
    expect(url).toBe('http://localhost:8080/api/v1/operator-credential-operations/pending?after=cursor+%2F%3F')
    expect(options?.method).toBe('GET'); expect(options?.body).toBeUndefined()
  })
})


describe('activity request freshness', () => {
  it('charges network delay against a server work lease', async () => {
    let monotonic = 100
    const clock = vi.spyOn(performance, 'now').mockImplementation(() => monotonic)
    const server = Date.parse('2026-11-22T20:00:00Z')
    const agent = { id: 'delayed', phase: 'Running', activity: { work: {
      state: 'working', serverTime: new Date(server).toISOString(),
      observedAt: new Date(server).toISOString(), expiresAt: new Date(server + 60000).toISOString(),
      foregroundCount: 1, backgroundCount: 0,
    } } } as Agent
    const fetchMock = vi.fn().mockImplementation(async () => {
      monotonic = 90100
      return new Response(JSON.stringify({ items: [agent] }), { status: 200, headers: { 'Content-Type': 'application/json' } })
    })
    vi.stubGlobal('fetch', fetchMock)
    try {
      const result = await createApiClient(mockCluster).listAgents()
      expect(projectWork(result[0], monotonic).state).toBe('unavailable')
    } finally {
      clock.mockRestore()
      vi.unstubAllGlobals()
      vi.stubGlobal('localStorage', localStorageMock)
    }
  })
})
