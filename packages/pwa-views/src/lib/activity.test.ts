import { replaceEqualDeep } from '@tanstack/react-query'
import { describe, it, expect } from 'vitest'
import type { Agent, AgentWorkView } from './types'
import { NEEDS_INPUT_LABEL, activityGroups, activityServerNow, backgroundJobCount, backgroundSummary, projectWork, recordActivityReceipt, shareActivityReceipts, workLabel } from './activity'
const server = Date.parse('2026-11-22T20:00:00Z')
function agent(id: string, patch: Partial<AgentWorkView> = {}): Agent {
  const a = { id, phase: 'Running', activity: { work: { state: 'working', serverTime: new Date(server).toISOString(), expiresAt: new Date(server + 60000).toISOString(), observedAt: new Date(server).toISOString(), stateSince: new Date(server - 1000).toISOString(), foregroundCount: 1, backgroundCount: 0, ...patch } } } as Agent
  recordActivityReceipt([a], 100)
  return a
}
describe('current-work projection', () => {
  it('excludes stopped and pending-stop agents before considering cached work', () => {
    expect(projectWork({ ...agent('stopped'), phase: 'Stopped' }, 100).state).toBe('excluded')
    expect(projectWork({ ...agent('stopping'), desiredPhase: 'Stopped' }, 100).state).toBe('excluded')
  })
  it('never uses legacy working or heartbeats as current work', () => {
    expect(projectWork({ id: 'legacy', phase: 'Running', activity: { state: 'working', lastHeartbeatAt: new Date().toISOString() } } as Agent, 100)).toMatchObject({ state: 'unavailable', reason: 'legacy_reporting' })
  })
  it('expires using a monotonic clock and server baseline, not browser wall time', () => {
    const a = agent('a')
    expect(projectWork(a, 60099).state).toBe('working')
    expect(projectWork(a, 60100).state).toBe('unavailable')
    expect(activityServerNow(a, 5100)).toBe(server + 5000)
  })
  it('fails closed for unanchored or invalid observations', () => {
    const a = agent('a'); a.activity!.work = { ...a.activity!.work! }
    expect(projectWork(a, 100).reason).toBe('observation_unanchored')
    expect(projectWork(agent('invalid', { backgroundCount: -1 }), 100).state).toBe('unavailable')
    expect(projectWork(agent('missing time', { observedAt: undefined }), 100).state).toBe('unavailable')
    expect(projectWork(agent('future time', { observedAt: new Date(server + 1).toISOString() }), 100).state).toBe('unavailable')
    expect(projectWork(agent('overlong lease', { expiresAt: new Date(server + 60001).toISOString() }), 100).state).toBe('unavailable')
    expect(projectWork(agent('inconsistent', { state: 'background', backgroundCount: 2 }), 100).state).toBe('unavailable')
  })
  it('assigns each agent once and sorts independently of lease renewals', () => {
    const a = agent('a', { backgroundCount: 2 })
    const b = agent('b', { state: 'background', foregroundCount: 0, backgroundCount: 1 })
    const c = agent('c', { state: 'waiting', foregroundCount: 0 })
    const groups = activityGroups([c, b, a], 100)
    expect(groups.working.map(a => a.id)).toEqual(['a'])
    expect(groups.background.map(a => a.id)).toEqual(['b'])
    expect(groups.waiting.map(a => a.id)).toEqual(['c'])
    expect(Object.values(groups).flat()).toHaveLength(3)
  })
  it('anchors the structurally shared query result and never rearms an identical cached view', () => {
    const original = agent('a')
    const raw = { ...agent('a'), activity: { work: { ...original.activity!.work!, serverTime: new Date(server + 1000).toISOString() } } }
    recordActivityReceipt([raw], 1100)
    const shared = replaceEqualDeep(original, raw)
    shareActivityReceipts([shared], [raw])
    expect(projectWork(shared, 60099).state).toBe('working')
    recordActivityReceipt([shared], 50000)
    expect(projectWork(shared, 60100).state).toBe('unavailable')
  })
  it('orders waiting history by actual work instead of observer contact', () => {
    const recent = agent('recent', { state: 'waiting', foregroundCount: 0, stateSince: new Date(server - 10000).toISOString(), lastWorkedAt: new Date(server - 100).toISOString() })
    const older = agent('older', { state: 'waiting', foregroundCount: 0, stateSince: new Date(server).toISOString(), lastWorkedAt: new Date(server - 1000).toISOString() })
    expect(activityGroups([older, recent], 100).waiting.map(a => a.id)).toEqual(['recent', 'older'])
  })
  it('does not renew a delayed response while React Query shares its fields', () => {
    const raw = agent('delayed')
    const shared = structuredClone(raw)
    shareActivityReceipts([shared], [raw])
    expect(projectWork(shared, 90100)).toMatchObject({ state: 'unavailable', reason: 'reporter_stale' })
  })

  it('keeps subagent counts as subsets and drops unknown or inconsistent ones', () => {
    const counts = (patch: Partial<AgentWorkView>) => { const w = projectWork(agent('s', patch), 100); return [w.state, w.subagentCount, w.backgroundSubagentCount] }
    expect(counts({ foregroundCount: 3, backgroundCount: 2, subagentCount: 3, backgroundSubagentCount: 1 })).toEqual(['working', 3, 1])
    expect(counts({ foregroundCount: 1, backgroundCount: 2 })).toEqual(['working', undefined, undefined])
    expect(counts({ subagentCount: 1 })).toEqual(['working', undefined, undefined])
    expect(counts({ backgroundCount: 1, subagentCount: 2, backgroundSubagentCount: 2 })).toEqual(['working', undefined, undefined])
    expect(counts({ foregroundCount: 1, subagentCount: 3, backgroundSubagentCount: 0 })).toEqual(['working', undefined, undefined])
    expect(counts({ subagentCount: 1.5, backgroundSubagentCount: 0 })).toEqual(['working', undefined, undefined])
    expect(counts({ state: 'unavailable', reason: 'inventory_incomplete', subagentCount: 1, backgroundSubagentCount: 0 })).toEqual(['unavailable', undefined, undefined])
  })
  it('never counts a subagent as a background job', () => {
    const view = (patch: Partial<AgentWorkView>) => projectWork(agent('b', { state: 'background', foregroundCount: 0, ...patch }), 100)
    expect(backgroundJobCount(view({ backgroundCount: 3, subagentCount: 2, backgroundSubagentCount: 2 }))).toBe(1)
    expect(backgroundSummary(view({ backgroundCount: 3, subagentCount: 2, backgroundSubagentCount: 2 }))).toBe('2 subagents running · 1 background job running')
    expect(backgroundSummary(view({ backgroundCount: 1, subagentCount: 1, backgroundSubagentCount: 1 }))).toBe('1 subagent running')
    expect(backgroundSummary(view({ backgroundCount: 2, subagentCount: 0, backgroundSubagentCount: 0 }))).toBe('2 background jobs running')
    expect(backgroundSummary(view({ backgroundCount: 2 }))).toBe('2 background jobs running')
  })
})

describe('the work label', () => {
  it('names the state when the agent is not waiting on its operator', () => {
    expect(workLabel(projectWork(agent('w'), 100))).toBe('Working')
    expect(workLabel(projectWork(agent('i', { state: 'waiting', foregroundCount: 0 }), 100))).toBe('Waiting')
    expect(workLabel(projectWork(agent('b', { state: 'background', foregroundCount: 0, backgroundCount: 2 }), 100))).toBe('2 background jobs running')
    expect(workLabel(projectWork({ id: 'legacy', phase: 'Running', activity: { state: 'working' } } as Agent, 100))).toBe('Activity unavailable')
  })
  it('says "Waiting on you" ahead of every other label when the harness needs input', () => {
    expect(NEEDS_INPUT_LABEL).toBe('Waiting on you')
    expect(workLabel(projectWork(agent('w', { needsInput: true }), 100))).toBe('Waiting on you')
    expect(workLabel(projectWork(agent('i', { state: 'waiting', foregroundCount: 0, needsInput: true }), 100))).toBe('Waiting on you')
    expect(workLabel(projectWork(agent('b', { state: 'background', foregroundCount: 0, backgroundCount: 2, needsInput: true }), 100))).toBe('Waiting on you')
  })
  it('does not say it for an observation that cannot be trusted', () => {
    expect(workLabel(projectWork(agent('stale', { needsInput: true }), 60100))).toBe('Activity unavailable')
  })
})
