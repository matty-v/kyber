import { useCallback, useEffect, useRef, useState, type ReactNode } from 'react'
import { useSearchParams } from 'react-router-dom'
import { useQueryClient } from '@tanstack/react-query'
import { Bot, CornerDownRight } from 'lucide-react'
import { useCluster } from '../lib/cluster-context'
import { useSubagentList } from '../hooks/useSubagents'
import {
  formatElapsed,
  lastActivityText,
  SUBAGENT_ID_RE,
  subagentElapsedMs,
  subagentStateLabel,
  subagentTaskLabel,
  subagentTypeLabel,
} from '../lib/subagents'
import type { Agent, SubagentRow } from '../lib/types'
import { SubagentPeek } from './SubagentPeek'
import { SUBAGENT_STATE_CLASS, SUBAGENT_STATUS_LINES } from './subagentStyles'

/** How long the "Recently finished" note stays after the list clears. */
export const RECENTLY_FINISHED_MS = 120_000
/** How often history is re-read while the note is up. */
export const HISTORY_REFETCH_MS = 15_000
/** Deepest visual indent; deeper subagents line up with depth 3. */
const MAX_INDENT = 3

function Quiet({ children }: { children: string }) {
  return <p className="text-xs text-text-muted">{children}</p>
}

// Ticks once a second while `active`, for running elapsed times.
function useSecondClock(active: boolean): number {
  const [now, setNow] = useState(() => Date.now())
  useEffect(() => {
    if (!active) return
    setNow(Date.now())
    const t = setInterval(() => setNow(Date.now()), 1000)
    return () => clearInterval(t)
  }, [active])
  return now
}

function Row({
  row,
  now,
  open,
  onOpen,
  buttonRef,
}: {
  row: SubagentRow
  now: number
  open: boolean
  onOpen: () => void
  buttonRef: (el: HTMLButtonElement | null) => void
}) {
  const indent = Math.min(Math.max(row.depth, 0), MAX_INDENT)
  const elapsed = subagentElapsedMs(row, now)
  const active = lastActivityText(row.lastActivityAt, now)
  const type = subagentTypeLabel(row)
  const task = subagentTaskLabel(row)
  return (
    <li style={indent > 0 ? { paddingLeft: `${indent * 1.25}rem` } : undefined} data-depth={row.depth}>
      <button
        ref={buttonRef}
        type="button"
        onClick={onOpen}
        aria-expanded={open}
        aria-label={`${type}: ${task}. ${subagentStateLabel(row.state)}. Open subagent peek`}
        className={`flex w-full flex-wrap items-center gap-x-3 gap-y-0.5 rounded-md border px-2.5 py-1.5 text-left text-sm transition-colors hover:border-border-default focus-visible:outline-none focus-visible:ring-2 focus-visible:ring-accent-ring ${
          open ? 'border-[#a78bfa]/60 bg-[#a78bfa]/[0.06]' : 'border-border-subtle'
        }`}
      >
        <span className="flex min-w-0 basis-full items-center gap-2 sm:flex-1 sm:basis-0">
          {indent > 0 ? (
            <CornerDownRight className="h-3.5 w-3.5 shrink-0 text-text-muted" aria-hidden />
          ) : (
            <Bot className="h-3.5 w-3.5 shrink-0 text-[#a78bfa]" aria-hidden />
          )}
          <span className="max-w-[60%] shrink-0 truncate font-medium text-text-primary">{type}</span>
          <span
            className={`min-w-0 truncate ${row.task?.trim() ? 'text-text-secondary' : 'italic text-text-muted'}`}
            title={row.task ?? undefined}
          >
            {task}
          </span>
        </span>
        <span className="flex min-w-0 flex-wrap items-center gap-x-2.5 pl-5 text-xs text-text-muted sm:shrink-0 sm:pl-0">
          <span className={`text-xs ${SUBAGENT_STATE_CLASS[row.state]}`}>{subagentStateLabel(row.state)}</span>
          {elapsed !== undefined && <span className="tabular-nums">{formatElapsed(elapsed)}</span>}
          <span className="tabular-nums">
            {row.toolCalls} {row.toolCalls === 1 ? 'tool call' : 'tool calls'}
          </span>
          {active && <span>{active}</span>}
        </span>
      </button>
    </li>
  )
}

/**
 * The agent's native subagents while they run, at the top of the Activity
 * section. Read-only: rows open a peek of the subagent's steps, nothing stops
 * or changes a subagent. Shown only for runtimes that report subagents.
 */
export function SubagentLiveList({ agentName, agent }: { agentName: string; agent?: Agent }) {
  const capability = agent?.runtimeCapabilities?.['subagent-visibility']
  const supported = capability?.supported === true
  const agentStopped = supported && capability?.reason === 'agent_not_running'
  const enabled = supported && !agentStopped
  const live = useSubagentList(agentName, enabled)

  const [params, setParams] = useSearchParams()
  const requested = params.get('subagent')
  const selectedId = enabled && requested && SUBAGENT_ID_RE.test(requested) ? requested : null

  const rows = live.list?.subagents ?? []
  const now = useSecondClock(rows.length > 0 || selectedId !== null)
  // The last row seen for each id, so an open peek keeps its title and
  // outcome after the list clears at the end of the turn.
  const knownRows = useRef(new Map<string, SubagentRow>())
  for (const r of rows) knownRows.current.set(r.id, r)

  // Focus returns to the row that opened the peek.
  const rowButtons = useRef(new Map<string, HTMLButtonElement>())
  const heading = useRef<HTMLHeadingElement>(null)
  const openPeek = useCallback(
    (id: string) =>
      setParams(
        (prev) => {
          const next = new URLSearchParams(prev)
          next.set('subagent', id)
          return next
        },
        { replace: true },
      ),
    [setParams],
  )
  const closePeek = useCallback(() => {
    const id = selectedId
    setParams(
      (prev) => {
        const next = new URLSearchParams(prev)
        next.delete('subagent')
        return next
      },
      { replace: true },
    )
    // After the peek unmounts, so focus is not pulled back into it.
    setTimeout(() => {
      const target = (id && rowButtons.current.get(id)) || heading.current
      target?.focus()
    }, 0)
  }, [selectedId, setParams])

  // "Recently finished": when rows that were here clear (the parent's turn
  // ended), say so for two minutes and re-read history so their blocks arrive.
  const queryClient = useQueryClient()
  const cluster = useCluster()
  const lastCount = useRef(0)
  const [finished, setFinished] = useState<number | null>(null)
  const list = live.list
  useEffect(() => {
    if (!list) return
    const count = list.subagents.length
    if (count > 0) setFinished(null)
    else if (lastCount.current > 0) setFinished(lastCount.current)
    lastCount.current = count
  }, [list])
  useEffect(() => {
    if (finished === null) return
    const refetch = () => void queryClient.invalidateQueries({ queryKey: ['agent-transcript', cluster.id, agentName] })
    refetch()
    const every = setInterval(refetch, HISTORY_REFETCH_MS)
    const expire = setTimeout(() => setFinished(null), RECENTLY_FINISHED_MS)
    return () => {
      clearInterval(every)
      clearTimeout(expire)
    }
  }, [finished, queryClient, cluster.id, agentName])

  if (!agent) return null
  if (!supported || live.status === 'unsupported') return <Quiet>{SUBAGENT_STATUS_LINES.unsupported}</Quiet>
  if (agentStopped) return <Quiet>{SUBAGENT_STATUS_LINES.notRunning}</Quiet>

  const peek = selectedId && (
    <SubagentPeek
      key={selectedId}
      agentName={agentName}
      id={selectedId}
      row={knownRows.current.get(selectedId)}
      now={now}
      onClose={closePeek}
    />
  )

  let body: ReactNode = null
  switch (live.status) {
    case 'forbidden':
      body = <Quiet>{SUBAGENT_STATUS_LINES.forbidden}</Quiet>
      break
    case 'not_running':
      body = <Quiet>{SUBAGENT_STATUS_LINES.notRunning}</Quiet>
      break
    case 'restarting':
      body = <Quiet>{SUBAGENT_STATUS_LINES.restarting}</Quiet>
      break
    case 'stream_limit':
      body = <Quiet>{SUBAGENT_STATUS_LINES.streamLimit}</Quiet>
      break
    case 'not_found':
      body = <Quiet>{SUBAGENT_STATUS_LINES.notFound}</Quiet>
      break
    case 'unavailable':
      if (!list) body = <Quiet>{SUBAGENT_STATUS_LINES.unavailable}</Quiet>
      break
  }

  if (!body && rows.length > 0) {
    const running = rows.filter((r) => r.state === 'running').length
    body = (
      <div className="space-y-2">
        <div className="flex items-baseline gap-2">
          <h3 ref={heading} tabIndex={-1} className="text-sm font-semibold text-text-primary focus:outline-none">
            Subagents
          </h3>
          <span className="text-xs text-text-muted">{running} running</span>
          {live.interrupted && <span className="ml-auto text-xs text-warning">{SUBAGENT_STATUS_LINES.interrupted}</span>}
        </div>
        <ul className="space-y-1" aria-label="Subagents">
          {rows.map((row) => (
            <Row
              key={row.id}
              row={row}
              now={now}
              open={row.id === selectedId}
              onOpen={() => (row.id === selectedId ? closePeek() : openPeek(row.id))}
              buttonRef={(el) => {
                if (el) rowButtons.current.set(row.id, el)
                else rowButtons.current.delete(row.id)
              }}
            />
          ))}
        </ul>
        {list?.truncated && <Quiet>Showing the 50 most recent subagents.</Quiet>}
      </div>
    )
  } else if (!body && finished !== null) {
    body = (
      <div className="rounded-md border border-border-subtle bg-surface-sunken p-2 text-xs text-text-muted" role="status">
        <div className="font-medium text-text-secondary">Recently finished</div>
        <div>
          {finished} {finished === 1 ? 'subagent' : 'subagents'} finished. Their steps are in the history below once
          archived.
        </div>
      </div>
    )
  }

  if (!body && !peek) return null
  return (
    <div className="space-y-3" data-testid="subagent-live-list">
      {body}
      {peek}
    </div>
  )
}
