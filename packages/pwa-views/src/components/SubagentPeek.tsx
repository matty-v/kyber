import { useEffect, useLayoutEffect, useMemo, useRef, useState } from 'react'
import { ArrowDown, X } from 'lucide-react'
import { useSubagentSteps, type SubagentStreamStatus } from '../hooks/useSubagents'
import {
  formatElapsed,
  subagentElapsedMs,
  subagentStateLabel,
  subagentTaskLabel,
  subagentTypeLabel,
} from '../lib/subagents'
import { subagentRecordsToTurns } from '../lib/transcript'
import type { SubagentRow } from '../lib/types'
import { ConversationTurn } from './ConversationTurn'
import { PeekBadge, PeekFrame } from './PeekFrame'
import { SUBAGENT_STATE_CLASS, SUBAGENT_STATUS_LINES } from './subagentStyles'

// How close to the bottom (px) still counts as "at the bottom" for auto-scroll.
const BOTTOM_SLACK = 24

function peekStatusLine(status: SubagentStreamStatus): string | undefined {
  switch (status) {
    case 'pruned':
      return "This subagent's steps are no longer on the agent's disk. See history."
    case 'not_found':
      return 'Subagent not found.'
    case 'forbidden':
      return SUBAGENT_STATUS_LINES.forbidden
    case 'not_running':
      return SUBAGENT_STATUS_LINES.notRunning
    case 'restarting':
      return SUBAGENT_STATUS_LINES.restarting
    case 'unavailable':
      return SUBAGENT_STATUS_LINES.unavailable
    case 'stream_limit':
      return SUBAGENT_STATUS_LINES.streamLimit
    case 'unsupported':
      return SUBAGENT_STATUS_LINES.unsupported
  }
  return undefined
}

/**
 * A read-only live view of one subagent's steps, in the same frame as Terminal
 * peek. The steps render with the history's components. `row` is the list's
 * row for this subagent, when the list has it (a deep link may arrive first).
 */
export function SubagentPeek({
  agentName,
  id,
  row,
  now,
  onClose,
}: {
  agentName: string
  id: string
  row?: SubagentRow
  now: number
  onClose: () => void
}) {
  const steps = useSubagentSteps(agentName, id, true)
  // The first record is the task the parent gave the subagent. Show it as the
  // task, not as a message from "You": the operator did not write it.
  const { turns, taskPrompt } = useMemo(() => {
    const all = subagentRecordsToTurns(steps.records)
    const first = all[0]
    return first?.kind === 'user' ? { turns: all.slice(1), taskPrompt: first.text } : { turns: all, taskPrompt: undefined }
  }, [steps.records])
  const scroller = useRef<HTMLDivElement>(null)
  const closeButton = useRef<HTMLButtonElement>(null)
  const [atBottom, setAtBottom] = useState(true)

  // Escape closes the peek from anywhere on the page.
  useEffect(() => {
    const onKey = (e: KeyboardEvent) => {
      if (e.key === 'Escape' && !e.defaultPrevented) {
        e.preventDefault()
        onClose()
      }
    }
    document.addEventListener('keydown', onKey)
    return () => document.removeEventListener('keydown', onKey)
  }, [onClose])

  // Move focus into the peek when it opens (or switches subagent).
  useEffect(() => {
    closeButton.current?.focus()
  }, [id])

  // Follow the newest step while the reader is at the bottom.
  useLayoutEffect(() => {
    const el = scroller.current
    if (el && atBottom) el.scrollTop = el.scrollHeight
  }, [turns.length, atBottom])

  const onScroll = () => {
    const el = scroller.current
    if (!el) return
    setAtBottom(el.scrollHeight - el.scrollTop - el.clientHeight <= BOTTOM_SLACK)
  }
  const jumpToLatest = () => {
    const el = scroller.current
    if (el) el.scrollTop = el.scrollHeight
    setAtBottom(true)
  }

  const type = row ? subagentTypeLabel(row) : 'subagent'
  const task = row ? subagentTaskLabel(row) : undefined
  const elapsed = row ? subagentElapsedMs(row, now) : undefined
  const running = row?.state === 'running' && steps.status !== 'finished'
  const statusLine = peekStatusLine(steps.status)

  return (
    <section aria-label={`Subagent peek: ${type}`} data-testid="subagent-peek">
      <PeekFrame
        label="Subagent peek"
        header={
          <span className="flex min-w-0 items-baseline gap-2">
            <span className="shrink-0 text-sm font-medium text-text-primary">{type}</span>
            {task && (
              <span className="min-w-0 truncate text-sm text-text-secondary" title={row?.task ?? undefined}>
                {task}
              </span>
            )}
          </span>
        }
        badge={<PeekBadge live={running}>{running ? 'LIVE · Read-only view' : 'Read-only view'}</PeekBadge>}
        actions={
          <button
            ref={closeButton}
            type="button"
            onClick={onClose}
            aria-label="Close subagent peek"
            title="Close (Esc)"
            className="rounded-md p-1 text-text-muted hover:bg-surface-sunken hover:text-text-primary focus-visible:outline-none focus-visible:ring-2 focus-visible:ring-accent-ring"
          >
            <X className="h-4 w-4" />
          </button>
        }
      >
        {row && (
          <div className="mb-2 flex flex-wrap items-center gap-x-3 gap-y-1 text-xs text-text-muted">
            <span className={SUBAGENT_STATE_CLASS[row.state]}>{subagentStateLabel(row.state)}</span>
            {elapsed !== undefined && <span className="tabular-nums">{formatElapsed(elapsed)}</span>}
            <span>
              {row.toolCalls} {row.toolCalls === 1 ? 'tool call' : 'tool calls'}
            </span>
          </div>
        )}
        {steps.omitted > 0 && (
          <div className="mb-2 text-xs text-text-muted">
            {steps.omitted} oversized {steps.omitted === 1 ? 'step' : 'steps'} not shown
          </div>
        )}
        <div className="relative">
          <div
            ref={scroller}
            onScroll={onScroll}
            data-testid="subagent-peek-steps"
            className="max-h-[28rem] space-y-2 overflow-y-auto rounded-lg border border-border-subtle bg-surface-sunken/40 p-2"
          >
            {taskPrompt && (
              <div>
                <div className="mb-1 text-[11px] font-semibold uppercase tracking-wider text-text-muted">Task</div>
                <pre className="max-h-40 overflow-y-auto whitespace-pre-wrap rounded-md bg-surface-sunken p-2 text-xs text-text-muted">
                  {taskPrompt}
                </pre>
              </div>
            )}
            {turns.map((t, i) => (
              <ConversationTurn key={i} turn={t} />
            ))}
            {turns.length === 0 && !taskPrompt && (
              <div className="p-2 text-xs text-text-muted">
                {steps.status === 'connecting' ? 'Loading steps…' : statusLine ? '' : 'No steps yet.'}
              </div>
            )}
          </div>
          {!atBottom && turns.length > 0 && (
            <button
              type="button"
              onClick={jumpToLatest}
              className="absolute bottom-2 right-2 inline-flex items-center gap-1 rounded-full border border-border-default bg-surface-raised px-2.5 py-1 text-xs text-text-primary shadow focus-visible:outline-none focus-visible:ring-2 focus-visible:ring-accent-ring"
            >
              <ArrowDown className="h-3 w-3" /> Jump to latest
            </button>
          )}
        </div>
        <div className="mt-2 space-y-1 text-xs text-text-muted" role="status">
          {steps.interrupted && steps.status !== 'finished' && <div>{SUBAGENT_STATUS_LINES.interrupted}</div>}
          {steps.status === 'finished' && (
            <div>
              Subagent finished
              {row && row.state !== 'running' && (
                <>
                  {' · '}
                  <span className={SUBAGENT_STATE_CLASS[row.state]}>{subagentStateLabel(row.state)}</span>
                </>
              )}
            </div>
          )}
          {statusLine && <div>{statusLine}</div>}
        </div>
      </PeekFrame>
    </section>
  )
}
