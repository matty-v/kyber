import { useContext, useId, useLayoutEffect, useRef, useState } from 'react'
import { Link } from 'react-router-dom'
import { ChevronDown, ChevronRight } from 'lucide-react'
import type { Agent } from '../lib/types'
import { Card } from './Card'
import { AgentAvatar } from './AgentAvatar'
import { usePrefixedPath } from '../lib/route-prefix'
import { ClusterContext } from '../lib/cluster-context'
import { ACTIVITY_GROUPS, NEEDS_INPUT_LABEL, activityServerNow, activityGroups, backgroundJobCount, backgroundJobsText, projectWork, subagentText, workReasons, type ActivityGroup, type WorkView } from '../lib/activity'
import { useActivityClock } from '../hooks/useActivityClock'
import { formatAgo, DEFAULT_LIST_LIMIT } from '../lib/dashboard'

const headings: Record<ActivityGroup, string> = { working: 'Working now', background: 'Background work', waiting: 'Waiting', unavailable: 'Activity unavailable' }
const colors: Record<ActivityGroup, string> = { working: 'text-success', background: 'text-info', waiting: 'text-text-secondary', unavailable: 'text-warn' }
const defaults: Record<ActivityGroup, boolean> = { working: true, background: true, waiting: false, unavailable: true }

// The status line. A running subagent count is its own link to the agent's
// Activity section; background jobs exclude subagents so nothing is counted
// twice. Without a known subagent count this renders exactly as before.
function Status({ work, agentId }: { work: WorkView; agentId: string }) {
  const prefixed = usePrefixedPath()
  const subagents = work.subagentCount ?? 0
  const jobs = backgroundJobCount(work)
  const count = (text: string) => <Link data-activity-subagents={agentId} to={prefixed(`/agents/${agentId}/activity`)} aria-label={`${subagentText(subagents)} running, view`} className="relative z-10 rounded underline decoration-dotted underline-offset-2 hover:decoration-solid focus-visible:outline-none focus-visible:ring-2 focus-visible:ring-accent-ring">{text}</Link>
  if (work.state === 'background') {
    if (!subagents) return <>{backgroundJobsText(jobs || work.backgroundCount)}</>
    return <>{count(`${subagentText(subagents)} running`)}{jobs > 0 && ` · ${backgroundJobsText(jobs)}`}</>
  }
  if (work.state === 'working') return <>Working{subagents > 0 && <> · {count(subagentText(subagents))}</>}{jobs > 0 && ` · +${jobs} background jobs`}</>
  return <>{work.needsInput ? NEEDS_INPUT_LABEL : work.state === 'waiting' ? 'Ready for a request' : workReasons[work.reason ?? ''] ?? 'Activity unavailable'}</>
}

function Group({ group, agents, limit, storageKey, now }: { group: ActivityGroup; agents: Agent[]; limit: number; storageKey: string; now?: number }) {
  const prefixed = usePrefixedPath()
  const contentId = useId()
  const [open, setOpen] = useState(() => {
    try { const v = JSON.parse(localStorage.getItem(storageKey) ?? '{}')[group]; return typeof v === 'boolean' ? v : defaults[group] } catch { return defaults[group] }
  })
  function toggle() {
    const value = !open
    setOpen(value)
    try {
      const stored: unknown = JSON.parse(localStorage.getItem(storageKey) ?? '{}')
      const saved: Partial<Record<ActivityGroup, boolean>> = {}
      for (const key of ACTIVITY_GROUPS) if (stored && typeof stored === 'object' && typeof (stored as Record<string, unknown>)[key] === 'boolean') saved[key] = (stored as Record<string, boolean>)[key]
      localStorage.setItem(storageKey, JSON.stringify({ ...saved, [group]: value }))
    } catch { /* Private browsing/storage denial must not block toggling. */ }
  }
  return <section className="border-t border-border-subtle px-3 first:border-0">
    <button type="button" data-group-button={group} aria-expanded={open} aria-controls={contentId} onClick={toggle} className={`flex min-h-12 w-full items-center gap-2 rounded text-left text-xs font-medium focus-visible:outline-none focus-visible:ring-2 focus-visible:ring-accent-ring ${colors[group]}`}>
      <span>{headings[group]}</span>{' '}<span className="rounded border border-border-subtle px-1.5 text-text-secondary">{agents.length}</span>
      {group === 'unavailable' && agents.length > 0 && <span className="text-warn" aria-label="Activity signals need attention">△</span>}
      {open ? <ChevronDown className="ml-auto h-4 w-4" /> : <ChevronRight className="ml-auto h-4 w-4" />}
    </button>
    <div id={contentId} hidden={!open}>
      {!agents.length && <p className="pb-3 text-xs text-text-muted">No agents in this group.</p>}
      <ul>
        {agents.slice(0, limit).map(agent => {
          const work = projectWork(agent)
          const detailsId = `${contentId}-${agent.id}-details`
          const at = work.state === 'unavailable' ? agent.activity?.lastHeartbeatAt : work.state === 'waiting' ? work.lastWorkedAt : work.observedAt
          const timeLabel = work.state === 'unavailable' ? 'Last contact' : work.state === 'waiting' ? 'Last worked' : work.state === 'background' ? 'Job checked' : 'Work observed'
          return <li key={agent.id} data-activity-row={agent.id} data-activity-row-group={group} className="min-w-0 border-t border-border-subtle first:border-0">
            {/* Two targets without nesting anchors: the agent link's overlay
                covers the whole row, and the subagent count link sits above it. */}
            <div className="relative flex min-w-0 items-start gap-2 rounded py-3">
              <AgentAvatar name={agent.id} alias={agent.profile?.alias} avatarUrl={agent.profile?.avatarUrl} size="sm" />
              <div className="min-w-0 flex-1">
                <Link data-activity-agent={agent.id} data-activity-group={group} to={prefixed(`/agents/${agent.id}`)} aria-describedby={detailsId} className="block truncate rounded text-sm font-medium text-text-primary after:absolute after:inset-0 after:rounded focus-visible:outline-none focus-visible:after:ring-2 focus-visible:after:ring-accent-ring">{agent.profile?.alias || agent.id}</Link>
                <div id={detailsId}>
                  <span className={`block text-xs ${colors[group]}`}><Status work={work} agentId={agent.id} /></span>
                  {work.needsInput && work.state !== 'waiting' && <span className="block text-xs text-warn">{NEEDS_INPUT_LABEL}</span>}
                  <span className="mt-1 block text-[10px] text-text-muted">{at ? `${timeLabel} ${formatAgo(at, now ?? activityServerNow(agent))}` : group === 'unavailable' ? 'Last contact not recorded' : 'No work time recorded'}</span>
                </div>
              </div>
              <ChevronRight aria-hidden className="mt-1 h-3.5 w-3.5 shrink-0 text-text-disabled" />
            </div>
            {agent.goal?.summary && <details data-request className="group ml-10 min-w-0 pb-3">
              <summary className="min-h-11 cursor-pointer rounded text-xs text-accent focus-visible:outline-none focus-visible:ring-2 focus-visible:ring-accent-ring">
                Read full request
                <span data-testid="agent-goal" title={agent.goal.summary} className={`mt-1 block truncate group-open:hidden ${agent.goal.source === 'platform' ? 'text-text-muted' : 'text-text-secondary'}`}>{agent.goal.summary}</span>
              </summary>
              <p data-testid="full-request" className="mt-1 whitespace-pre-wrap text-xs text-text-secondary [overflow-wrap:anywhere]">{agent.goal.summary}</p>
            </details>}
          </li>
        })}
      </ul>
      {agents.length > limit && <p className="pb-3 text-xs text-text-muted">Showing {limit} of {agents.length}. <Link className="text-accent" to={prefixed('/agents')}>View all agents</Link></p>}
    </div>
  </section>
}

export function RecentlyActiveList({ agents, limit = DEFAULT_LIST_LIMIT, now }: { agents: Agent[]; limit?: number; now?: number }) {
  const cluster = useContext(ClusterContext)
  const monotonicNow = useActivityClock()
  const prefixed = usePrefixedPath()
  const groups = activityGroups(agents, monotonicNow)
  const clusterKey = cluster?.id ?? 'embedded'
  const storageKey = `kyber:activity-groups:v1:${clusterKey}`
  const root = useRef<HTMLDivElement>(null)
  const focused = useRef<{ id: string; group: ActivityGroup } | null>(null)
  useLayoutEffect(() => { focused.current = null }, [clusterKey])
  useLayoutEffect(() => {
    const previous = focused.current
    if (!previous || document.hidden || document.activeElement !== document.body) return
    const group = ACTIVITY_GROUPS.find(key => groups[key].some(a => a.id === previous.id)) ?? previous.group
    const row = Array.from(root.current?.querySelectorAll<HTMLAnchorElement>('a[data-activity-agent]') ?? []).find(link => link.dataset.activityAgent === previous.id)
    if (row && !row.closest('[hidden]')) row.focus()
    else root.current?.querySelector<HTMLButtonElement>(`[data-group-button="${group}"]`)?.focus()
  }, [groups])
  return <div className="min-w-0 max-w-full" ref={root} onFocusCapture={event => {
    const row = (event.target as HTMLElement).closest<HTMLElement>('[data-activity-row]')
    focused.current = row ? { id: row.dataset.activityRow!, group: row.dataset.activityRowGroup as ActivityGroup } : null
  }} onBlurCapture={event => { if (event.relatedTarget && !event.currentTarget.contains(event.relatedTarget as Node)) focused.current = null }}><Card className="min-w-0 max-w-full">
    <div className="mb-2 flex items-center justify-between gap-2"><h2 className="text-sm font-semibold text-text-primary">Agent activity</h2><Link to={prefixed('/agents')} className="text-xs text-accent">View all agents</Link></div>
    {ACTIVITY_GROUPS.map(group => <Group key={`${clusterKey}:${group}`} group={group} agents={groups[group]} limit={Number.isFinite(limit) ? Math.max(1, Math.trunc(limit)) : DEFAULT_LIST_LIMIT} storageKey={storageKey} now={now} />)}
  </Card></div>
}
