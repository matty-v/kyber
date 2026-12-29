import type { Agent, AgentWorkView } from './types'

export const ACTIVITY_GROUPS = ['working', 'background', 'waiting', 'unavailable'] as const
export type ActivityGroup = typeof ACTIVITY_GROUPS[number]
export type WorkState = ActivityGroup | 'excluded'
// subagentCount/backgroundSubagentCount are subsets of the totals, present only
// when the server reported both and they are consistent with them.
export type WorkView = { state: WorkState; reason?: string; foregroundCount: number; backgroundCount: number; needsInput: boolean; lastWorkedAt?: string; observedAt?: string; stateSince?: string; subagentCount?: number; backgroundSubagentCount?: number }
const receipts = new WeakMap<AgentWorkView, number>()

// Anchor before the HTTP request starts, not on first render or arrival.
// Charging the full round trip conservatively expires a delayed response;
// network latency cannot extend the server lease. performance.now avoids skew.
export function recordActivityReceipt(agents: Agent[], receivedAt = performance.now()): Agent[] {
  for (const a of agents) if (a.activity?.work && !receipts.has(a.activity.work)) receipts.set(a.activity.work, receivedAt)
  return agents
}

// React Query can allocate new nested objects while sharing equal fields.
// Carry the source request's anchor onto those objects, never a new receipt time.
export function shareActivityReceipts(agents: Agent[], incoming: Agent[]): Agent[] {
  const anchors = new Map(incoming.map(a => [a.id, a.activity?.work ? receipts.get(a.activity.work) : undefined]))
  for (const a of agents) {
    const work = a.activity?.work
    const anchor = anchors.get(a.id)
    if (work && anchor !== undefined && !receipts.has(work)) receipts.set(work, anchor)
  }
  return agents
}

export function activityEligible(agent: Agent): boolean {
  return agent.phase === 'Running' && (!agent.desiredPhase || agent.desiredPhase === 'Running')
}

export function projectWork(agent: Agent, monotonicNow = performance.now()): WorkView {
  const unavailable = (reason: string): WorkView => ({ state: 'unavailable', reason, foregroundCount: 0, backgroundCount: 0, needsInput: false })
  if (!activityEligible(agent)) return { ...unavailable('lifecycle'), state: 'excluded' }
  const work = agent.activity?.work
  if (!work) return unavailable('legacy_reporting')
  const received = receipts.get(work)
  if (received === undefined) return unavailable('observation_unanchored')
  const serverTime = Date.parse(work.serverTime)
  const expires = Date.parse(work.expiresAt ?? '')
  if (!Number.isFinite(serverTime) || monotonicNow < received) return unavailable('observation_invalid')
  if (work.state === 'unavailable' || work.state === 'excluded') return { ...unavailable(work.reason ?? 'reporter_stale'), state: work.state }
  if (!ACTIVITY_GROUPS.includes(work.state) || !Number.isFinite(expires) || serverTime + monotonicNow - received >= expires) return unavailable('reporter_stale')
  const observed = Date.parse(work.observedAt ?? '')
  if (!Number.isFinite(observed) || observed > serverTime || expires <= observed || expires - observed > 60000) return unavailable('observation_invalid')
  if (![work.foregroundCount, work.backgroundCount].every(n => Number.isInteger(n) && n >= 0 && n <= 1024)) return unavailable('observation_invalid')
  if ((work.state === 'working' && work.foregroundCount === 0) || (work.state === 'background' && (work.foregroundCount !== 0 || work.backgroundCount === 0)) || (work.state === 'waiting' && (work.foregroundCount !== 0 || work.backgroundCount !== 0))) return unavailable('observation_invalid')
  return { state: work.state, reason: work.reason, foregroundCount: work.foregroundCount, backgroundCount: work.backgroundCount, needsInput: work.needsInput === true, lastWorkedAt: work.lastWorkedAt, observedAt: work.observedAt, stateSince: work.stateSince, ...subagentCounts(work) }
}

// Unknown or inconsistent subagent counts are omitted, never shown as zero, and
// never make the rest of the observation unavailable.
function subagentCounts(work: AgentWorkView): Pick<WorkView, 'subagentCount' | 'backgroundSubagentCount'> {
  const { subagentCount: total, backgroundSubagentCount: background } = work
  if (!Number.isInteger(total) || !Number.isInteger(background)) return {}
  const t = total as number, b = background as number
  if (b < 0 || b > work.backgroundCount || t < b || t - b > work.foregroundCount) return {}
  return { subagentCount: t, backgroundSubagentCount: b }
}

export const subagentText = (n: number) => `${n} ${n === 1 ? 'subagent' : 'subagents'}`
export const backgroundJobsText = (n: number) => `${n} background ${n === 1 ? 'job' : 'jobs'} running`

// Background work that is not a subagent (shells, monitors, ...). A subagent is
// never also counted as a background job.
export function backgroundJobCount(work: WorkView): number {
  return Math.max(0, work.backgroundCount - (work.backgroundSubagentCount ?? 0))
}

// Background-group label: "N subagents running", "M background jobs running",
// or both joined with " · ". Unknown counts read exactly as before.
export function backgroundSummary(work: WorkView): string {
  const jobs = backgroundJobCount(work)
  const parts = [work.subagentCount ? `${subagentText(work.subagentCount)} running` : '', jobs ? backgroundJobsText(jobs) : ''].filter(Boolean)
  return parts.length ? parts.join(' · ') : backgroundJobsText(work.backgroundCount)
}

export function activityGroups(agents: Agent[], monotonicNow = performance.now()): Record<ActivityGroup, Agent[]> {
  const groups: Record<ActivityGroup, Agent[]> = { working: [], background: [], waiting: [], unavailable: [] }
  for (const agent of agents) {
    const work = projectWork(agent, monotonicNow)
    if (work.state !== 'excluded') groups[work.state].push(agent)
  }
  for (const group of ACTIVITY_GROUPS) groups[group].sort((a,b) => {
    // Lease renewals are deliberately not the sort key.
    const key = (x: Agent) => {
      const work = x.activity?.work
      return Date.parse((group === 'waiting' ? work?.lastWorkedAt ?? work?.stateSince : work?.stateSince ?? work?.lastWorkedAt) ?? '') || 0
    }
    return key(b) - key(a) || a.id.localeCompare(b.id)
  })
  return groups
}

export const workLabels: Record<WorkState, string> = { working: 'Working', background: 'Background work', waiting: 'Waiting', unavailable: 'Activity unavailable', excluded: '' }
// What the operator is told when the harness is waiting for their input. It
// comes ahead of every other label: an agent that is working or has
// background jobs but is blocked on a reply needs the reply first. Known and
// accepted: `needsInput` also covers the harness's other waits for input, not
// only a question.
export const NEEDS_INPUT_LABEL = 'Waiting on you'

// The one-line state of an agent's work, as its pill shows it.
export function workLabel(work: WorkView): string {
  if (work.needsInput) return NEEDS_INPUT_LABEL
  return work.state === 'background' ? backgroundSummary(work) : workLabels[work.state]
}

export const workReasons: Record<string, string> = { legacy_reporting: 'Legacy reporting', reporter_stale: 'No recent activity signal', contact_stale: 'Last contact is stale', contact_missing: 'No contact recorded', inventory_incomplete: 'Activity coverage incomplete', observation_unanchored: 'Activity not yet verified', observation_invalid: 'Invalid activity signal', inventory_invalid: 'Invalid activity inventory' }

export function activityServerNow(agent: Agent, monotonicNow = performance.now()): number {
  const work = agent.activity?.work
  const received = work ? receipts.get(work) : undefined
  const server = Date.parse(work?.serverTime ?? '')
  return received !== undefined && Number.isFinite(server) ? server + Math.max(0, monotonicNow - received) : Date.now()
}
