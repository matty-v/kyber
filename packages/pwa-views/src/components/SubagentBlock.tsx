import { useState } from 'react'
import { ChevronRight, Bot } from 'lucide-react'
import { subagentOutcomeLabel, type SubagentTurn } from '../lib/transcript'
import { formatDuration } from '../lib/duration'
import { ConversationTurn } from './ConversationTurn'

// Outcome styling, shared with the live subagent list and peek so an outcome
// looks the same live and in history.
export const OUTCOME_CLASS: Record<string, string> = {
  done: 'text-success',
  failed: 'rounded-full border border-danger bg-danger-muted px-1.5 py-px font-semibold text-danger',
  stopped: 'rounded-full border border-warning px-1.5 py-px font-semibold text-warning',
  unknown: 'italic text-text-muted',
}

function SectionLabel({ children }: { children: string }) {
  return <div className="mb-1 text-[11px] font-semibold uppercase tracking-wider text-text-muted">{children}</div>
}

// A subagent (behind-the-scenes) invocation, rendered as a collapsible block —
// same expand/collapse affordance as a tool call, but clearly marked as a
// subagent (violet accent + badge). The header carries type, task, duration and
// outcome; the body shows the task, the nested steps, then the result.
export function SubagentBlock({ turn }: { turn: SubagentTurn }) {
  const { name, turns, task, prompt, outcome, result, durationMs, earlierMissing } = turn
  const [open, setOpen] = useState(false)
  const toolCount = turns.filter((t) => t.kind === 'tool').length
  // Legacy blocks (no agentId) have no outcome and no parent-call metadata.
  const detailed = outcome !== undefined
  const outcomeLabel = subagentOutcomeLabel(outcome)

  return (
    <div className="rounded-lg border border-[#a78bfa]/40 border-l-2 border-l-[#a78bfa] bg-[#a78bfa]/[0.06] text-sm">
      <button
        type="button"
        onClick={() => setOpen((o) => !o)}
        aria-expanded={open}
        className="flex w-full items-center gap-2 p-2.5 text-left"
      >
        <ChevronRight
          className={`h-3.5 w-3.5 shrink-0 text-[#a78bfa] transition-transform ${open ? 'rotate-90' : ''}`}
        />
        <Bot className="h-3.5 w-3.5 shrink-0 text-[#a78bfa]" />
        <span className="shrink-0 rounded-full border border-[#a78bfa]/50 bg-[#a78bfa]/10 px-1.5 py-px text-[10px] font-bold uppercase tracking-wide text-[#a78bfa]">
          Subagent
        </span>
        <span className="shrink-0 font-medium text-text-primary">{name}</span>
        {detailed && (
          <span className={`min-w-0 flex-1 truncate ${task ? 'text-text-secondary' : 'italic text-text-muted'}`}>
            {task ?? 'Task not in this window'}
          </span>
        )}
        <span className="ml-auto flex shrink-0 items-center gap-1.5 text-xs text-text-muted">
          {durationMs !== undefined && <span className="tabular-nums">{formatDuration(durationMs / 1000)}</span>}
          {outcomeLabel && outcome && <span className={`text-xs ${OUTCOME_CLASS[outcome]}`}>{outcomeLabel}</span>}
          <span>
            {turns.length} {turns.length === 1 ? 'step' : 'steps'}
            {toolCount > 0 && ` · ${toolCount} ${toolCount === 1 ? 'tool' : 'tools'}`}
          </span>
        </span>
      </button>

      {open && (
        <div className="space-y-3 border-t border-[#a78bfa]/20 p-2.5">
          {earlierMissing && <div className="text-xs text-text-muted">Earlier steps not loaded</div>}
          {detailed && (task || prompt) && (
            <div>
              <SectionLabel>Task</SectionLabel>
              {task && <div className="whitespace-pre-wrap text-text-primary">{task}</div>}
              {prompt && (
                <pre className="mt-1 max-h-64 overflow-y-auto whitespace-pre-wrap rounded-md bg-surface-sunken p-2 text-xs text-text-muted">
                  {prompt}
                </pre>
              )}
            </div>
          )}
          <div className="space-y-2">
            {detailed && <SectionLabel>Steps</SectionLabel>}
            {turns.map((t, i) => (
              <ConversationTurn key={i} turn={t} />
            ))}
          </div>
          {result && (
            <div>
              <SectionLabel>Result</SectionLabel>
              <pre className="max-h-64 overflow-y-auto whitespace-pre-wrap rounded-md bg-surface-sunken p-2 text-xs text-text-primary">
                {result}
              </pre>
            </div>
          )}
        </div>
      )}
    </div>
  )
}
