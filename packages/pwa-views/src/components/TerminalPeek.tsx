import { useMemo, useState, type ReactNode } from 'react'
import type { Agent, AgentGoalStatus } from '../lib/types'
import { Card } from './Card'
import { EmptyState } from './EmptyState'
import { ExecTerminal } from './ExecTerminal'
import { activityEligible, activityGroups } from '../lib/activity'
import { useActivityClock } from '../hooks/useActivityClock'
import { usePageVisible } from '../hooks/usePageVisible'
import { Select, SelectTrigger, SelectValue, SelectContent, SelectItem } from './ui/select'
import { AgentGoalLine } from './AgentGoalLine'
import { AgentAvatar } from './AgentAvatar'
import { PeekBadge, PeekFrame } from './PeekFrame'

function TerminalPeekFrame({
  name,
  selector,
  heightClassName,
  heightPx,
  bare = false,
  goal,
}: {
  name: string
  selector?: ReactNode
  heightClassName: string
  /** A fixed height in pixels; overrides `heightClassName`. */
  heightPx?: number
  /**
   * No card around the terminal: the phone screen gives it the full width.
   * The goal line and the terminal's search and copy buttons are left out
   * too: the goal is on that screen's status card.
   */
  bare?: boolean
  goal?: AgentGoalStatus
}) {
  const visible = usePageVisible()

  const body = (
    <>
      {!bare && <AgentGoalLine goal={goal} className="mb-2" />}
      {visible ? (
        <ExecTerminal key={name} kind="agent" name={name} mode="attach" heightClassName={heightClassName} heightPx={heightPx} hideTools={bare} />
      ) : (
        <div
          style={heightPx ? { height: heightPx } : undefined}
          className={`flex ${heightPx ? '' : heightClassName} items-center justify-center rounded-lg border border-border-subtle bg-surface-sunken text-xs text-text-muted`}
        >
          Paused — return to this tab to resume the live view.
        </div>
      )}
    </>
  )
  if (bare) return <section aria-label="Live terminal, read-only" data-testid="terminal-frame">{body}</section>
  return (
    <PeekFrame label="Terminal peek" header={selector} badge={<PeekBadge>LIVE · read-only</PeekBadge>}>
      {body}
    </PeekFrame>
  )
}

export function TerminalPeek({ agents }: { agents: Agent[] }) {
  const now = useActivityClock()
  const defaultName = useMemo(() => {
    const eligible = agents.filter(a => activityEligible(a) && a.status?.podName)
    const groups = activityGroups(eligible, now)
    return groups.working[0]?.id ?? groups.background[0]?.id ?? eligible[0]?.id ?? ''
  }, [agents, now])
  const [selected, setSelected] = useState('')
  const name = selected || defaultName
  const goal = agents.find((agent) => agent.id === name)?.goal

  if (!name) {
    return (
      <Card>
        <EmptyState title="No running agents to preview" />
      </Card>
    )
  }

  const selector = (
    <Select value={name} onValueChange={setSelected}>
          {/* The trigger mirrors the selected item, avatar included. */}
          <SelectTrigger className="h-7 w-44 text-xs">
            <SelectValue placeholder="Select agent" />
          </SelectTrigger>
          <SelectContent>
            {agents.map((agent) => (
              <SelectItem key={agent.id} value={agent.id}>
                <span className="flex items-center gap-2">
                  <AgentAvatar name={agent.id} alias={agent.profile?.alias} avatarUrl={agent.profile?.avatarUrl} size="xs" />
                  {agent.id}
                </span>
              </SelectItem>
            ))}
          </SelectContent>
    </Select>
  )

  const target = agents.find(agent => agent.id === name)
  if (!target || !activityEligible(target) || !target.status?.podName) return <Card>{selector}<EmptyState title="Terminal unavailable" description="The selected agent has no running pod. Choose a running agent to preview." /></Card>
  return <TerminalPeekFrame name={name} selector={selector} heightClassName="h-64" goal={goal} />
}

export function AgentTerminalPeek({
  agentName,
  hasPod,
  goal,
  heightPx,
  bare,
}: {
  agentName: string
  hasPod: boolean
  goal?: AgentGoalStatus
  /** A fixed terminal height in pixels (the phone agent screen). */
  heightPx?: number
  bare?: boolean
}) {
  if (!agentName || !hasPod) {
    return (
      <Card>
        {!bare && <AgentGoalLine goal={goal} className="mb-2" />}
        <EmptyState title="Terminal unavailable" description="The live terminal appears while this agent has a running pod." />
      </Card>
    )
  }

  return <TerminalPeekFrame name={agentName} heightClassName="h-56 sm:h-80" heightPx={heightPx} bare={bare} goal={goal} />
}
