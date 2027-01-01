import { describe, expect, it } from 'vitest'
import type { Agent, AgentPhase, AgentWorkView } from './types'
import { recordActivityReceipt } from './activity'
import { AGENT_STATUS_IDS, agentStatus, type AgentStatusId } from './agentStatus'

const server = Date.parse('2026-12-31T20:00:00Z')
const NOW = 100

// A running agent with an anchored, valid activity report.
function running(patch: Partial<AgentWorkView> = {}, agentPatch: Partial<Agent> = {}): Agent {
  const a = {
    id: 'lando', phase: 'Running', runtime: 'claude-code',
    activity: { work: { state: 'working', serverTime: new Date(server).toISOString(), expiresAt: new Date(server + 60000).toISOString(), observedAt: new Date(server).toISOString(), foregroundCount: 1, backgroundCount: 0, ...patch } },
    ...agentPatch,
  } as Agent
  recordActivityReceipt([a], NOW)
  return a
}
const inPhase = (phase: AgentPhase, patch: Partial<Agent> = {}) => ({ ...running(), phase, ...patch }) as Agent
const status = (agent: Agent, waitingOnOperator = false) => agentStatus(agent, { waitingOnOperator, now: NOW })

describe('agentStatus — what a running agent reports', () => {
  it('is Working while a turn is in the foreground', () => {
    expect(status(running())).toEqual({ id: 'working', label: 'Working' })
  })

  it('is Background work, with what runs, while only background work is left', () => {
    expect(status(running({ state: 'background', foregroundCount: 0, backgroundCount: 2 }))).toEqual({ id: 'background', label: 'Background work', detail: '2 background jobs running' })
    expect(status(running({ state: 'background', foregroundCount: 0, backgroundCount: 1, subagentCount: 1, backgroundSubagentCount: 1 })).detail).toBe('1 subagent running')
  })

  it('is Idle when the agent reports it is waiting for work', () => {
    expect(status(running({ state: 'waiting', foregroundCount: 0 }))).toEqual({ id: 'idle', label: 'Idle' })
  })

  it.each([
    ['working', { state: 'working', needsInput: true }],
    ['background', { state: 'background', foregroundCount: 0, backgroundCount: 1, needsInput: true }],
    ['waiting', { state: 'waiting', foregroundCount: 0, needsInput: true }],
  ] as [string, Partial<AgentWorkView>][])('is Waiting on you when the harness needs input, over a %s report', (_state, patch) => {
    expect(status(running(patch))).toEqual({ id: 'waiting', label: 'Waiting on you' })
  })

  it.each([
    ['an older runtime that reports no work', { ...running(), activity: {} } as Agent, 'Legacy reporting'],
    ['an unanchored report', (() => { const a = running(); a.activity!.work = { ...a.activity!.work! }; return a })(), 'Activity not yet verified'],
  ])('is Running, never Idle, for %s', (_why, agent, detail) => {
    expect(status(agent)).toEqual({ id: 'running', label: 'Running', detail })
  })

  // The agent runs, but what it is doing cannot be told: said so, in the
  // warning colour, never passed off as a healthy "Running".
  it.each([
    ['a report the server marked unavailable', running({ state: 'unavailable', reason: 'contact_stale' }), 'Last contact is stale'],
    ['a report the server marked stale', running({ state: 'unavailable', reason: 'reporter_stale' }), 'No recent activity signal'],
    ['an invalid report', running({ backgroundCount: -1 }), 'Invalid activity signal'],
  ])('is "No activity report", still id running, for %s', (_why, agent, detail) => {
    expect(status(agent)).toEqual({ id: 'running', label: 'No activity report', detail, warn: true })
  })

  it('is "No activity report" once the lease has run out', () => {
    expect(agentStatus(running(), { now: NOW + 60000 })).toEqual({ id: 'running', label: 'No activity report', detail: 'No recent activity signal', warn: true })
  })

  it('is Running, with no activity, when a stop was asked for or the server left it out', () => {
    expect(status(running({}, { desiredPhase: 'Stopped' }))).toEqual({ id: 'running', label: 'Running' })
    expect(status(running({ state: 'excluded' }))).toEqual({ id: 'running', label: 'Running' })
  })
})

describe('agentStatus — the lifecycle phase', () => {
  // Every phase the API can return, so a new one fails here until it is placed.
  const phases: Record<Exclude<AgentPhase, 'Running'>, [AgentStatusId, string]> = {
    '': ['starting', 'Creating'],
    Creating: ['starting', 'Creating'],
    Starting: ['starting', 'Starting'],
    Restarting: ['starting', 'Restarting'],
    WaitingForMachine: ['starting', 'Waiting for machine'],
    NeedsAuth: ['signin', 'Needs sign-in'],
    Stopping: ['stopped', 'Stopping'],
    Draining: ['stopped', 'Draining'],
    Stopped: ['stopped', 'Stopped'],
    Deleted: ['stopped', 'Deleted'],
    Failed: ['failed', 'Failed'],
    MemoryExhausted: ['failed', 'Memory exhausted'],
    DiskExhausted: ['failed', 'Disk exhausted'],
    BrokenRuntime: ['failed', 'Broken runtime'],
  }

  it.each(Object.entries(phases) as [AgentPhase, [AgentStatusId, string]][])('%s', (phase, [id, label]) => {
    // The cached activity report of a live agent is never read for another phase.
    expect(status(inPhase(phase))).toEqual({ id, label })
  })

  it('says an API-key agent needs its key, not a sign-in', () => {
    const contract = { id: 'claude-code', name: 'Claude Code', contractVersion: '1.0', profile: 'interactive-tmux-v1', cancellation: 'notify_only', features: [], authModes: [{ id: 'api-key', name: 'API key', flow: 'api-key' }] }
    expect(status(inPhase('NeedsAuth', { authType: 'api-key', runtimeContract: contract } as Partial<Agent>))).toEqual({ id: 'signin', label: 'Needs API key' })
  })

  it('shows a phase it does not know as stopped, by name', () => {
    expect(status(inPhase('Hibernating' as AgentPhase))).toEqual({ id: 'stopped', label: 'Hibernating' })
  })
})

describe('agentStatus — the question card\'s override', () => {
  it('is Waiting on you over a Working report, over no report, and over any phase', () => {
    const waiting = { id: 'waiting', label: 'Waiting on you' }
    expect(status(running(), true)).toEqual(waiting)
    expect(status({ ...running(), activity: {} } as Agent, true)).toEqual(waiting)
    expect(status(inPhase('Starting'), true)).toEqual(waiting)
  })

  it('defaults to no override and to the current clock', () => {
    const a = running()
    recordActivityReceipt([a])
    expect(agentStatus(a).id).toBe('working')
  })
})

describe('agentStatus ids', () => {
  it('reaches every id', () => {
    const reached = new Set<AgentStatusId>([
      status(running()).id,
      status(running({ state: 'background', foregroundCount: 0, backgroundCount: 1 })).id,
      status(running(), true).id,
      status(running({ state: 'waiting', foregroundCount: 0 })).id,
      status({ ...running(), activity: {} } as Agent).id,
      status(inPhase('NeedsAuth')).id,
      status(inPhase('Starting')).id,
      status(inPhase('Stopped')).id,
      status(inPhase('Failed')).id,
    ])
    expect([...reached].sort()).toEqual([...AGENT_STATUS_IDS].sort())
  })
})
