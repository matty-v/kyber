import { beforeEach, describe, expect, it, vi } from 'vitest'
import { fireEvent, render, screen } from '@testing-library/react'
import type { SubagentStepsState } from '../hooks/useSubagents'
import type { SubagentRow } from '../lib/types'

let stepsState: SubagentStepsState
const stepsCalls: unknown[][] = []
vi.mock('../hooks/useSubagents', () => ({
  useSubagentSteps: (...args: unknown[]) => {
    stepsCalls.push(args)
    return stepsState
  },
}))

import { SubagentPeek } from './SubagentPeek'

const NOW = Date.parse('2026-12-19T10:02:00Z')
const row = (o: Partial<SubagentRow> = {}): SubagentRow => ({
  id: 'ab12', type: 'Explore', task: 'Find retry sites', depth: 0, startedAt: '2026-12-19T10:00:00Z',
  lastActivityAt: '2026-12-19T10:01:30Z', toolCalls: 2, state: 'running', ...o,
})
const base = { agentId: 'ab12', isSidechain: true }
const records = [
  { ...base, type: 'user', timestamp: '2026-12-19T10:00:00Z', message: { content: 'List the retry loops.' } },
  { ...base, type: 'assistant', timestamp: '2026-12-19T10:00:05Z', message: { content: [{ type: 'tool_use', id: 't1', name: 'Grep', input: { pattern: 'retry' } }] } },
  { ...base, type: 'user', timestamp: '2026-12-19T10:00:06Z', message: { content: [{ type: 'tool_result', tool_use_id: 't1', content: 'client.go' }] } },
  { ...base, type: 'assistant', timestamp: '2026-12-19T10:00:09Z', message: { content: [{ type: 'text', text: 'One loop in client.go.' }] } },
]
const steps = (o: Partial<SubagentStepsState> = {}): SubagentStepsState => ({ status: 'live', records, omitted: 0, interrupted: false, ...o })

function renderPeek(r: SubagentRow | null = row(), onClose = vi.fn()) {
  render(<SubagentPeek agentName="alice" id="ab12" row={r ?? undefined} now={NOW} onClose={onClose} />)
  return onClose
}

beforeEach(() => {
  stepsState = steps()
  stepsCalls.length = 0
})

describe('SubagentPeek', () => {
  it('streams this subagent and shows its title, state, elapsed and tool count, read-only', () => {
    renderPeek()
    expect(stepsCalls[0]).toEqual(['alice', 'ab12', true])
    expect(screen.getByRole('region', { name: 'Subagent peek: Explore' })).toBeInTheDocument()
    expect(screen.getByText('Find retry sites')).toBeInTheDocument()
    expect(screen.getByText('Running')).toBeInTheDocument()
    expect(screen.getByText('2m 0s')).toBeInTheDocument()
    expect(screen.getByText('2 tool calls')).toBeInTheDocument()
    expect(screen.getByText(/Read-only view/)).toBeInTheDocument()
  })

  it('renders the steps with the history components', () => {
    renderPeek()
    expect(screen.getByText('List the retry loops.')).toBeInTheDocument()
    expect(screen.getByText('Grep')).toBeInTheDocument()
    expect(screen.getByText('One loop in client.go.')).toBeInTheDocument()
  })

  it('falls back to generic labels when the row is not known yet (deep link)', () => {
    renderPeek(null)
    expect(screen.getByRole('region', { name: 'Subagent peek: subagent' })).toBeInTheDocument()
    expect(screen.queryByText('Running')).toBeNull()
  })

  it('counts oversized steps that are not shown', () => {
    stepsState = steps({ omitted: 2 })
    renderPeek()
    expect(screen.getByText('2 oversized steps not shown')).toBeInTheDocument()
  })

  it('shows a finished footer with the outcome from the list row', () => {
    stepsState = steps({ status: 'finished' })
    renderPeek(row({ state: 'failed' }))
    expect(screen.getByRole('status')).toHaveTextContent('Subagent finished · Failed')
  })

  it.each([
    ['pruned', "This subagent's steps are no longer on the agent's disk. See history."],
    ['not_found', 'Subagent not found.'],
    ['forbidden', "You need transcript access to see this agent's subagents."],
  ] as const)('explains the %s end state', (status, text) => {
    stepsState = steps({ status, records: [] })
    renderPeek()
    expect(screen.getByText(text)).toBeInTheDocument()
  })

  it('notes interrupted live updates', () => {
    stepsState = steps({ interrupted: true })
    renderPeek()
    expect(screen.getByText('Live updates interrupted, retrying')).toBeInTheDocument()
  })

  it('closes on Escape and from the close button, which takes focus on open', () => {
    const onClose = renderPeek()
    expect(screen.getByRole('button', { name: 'Close subagent peek' })).toHaveFocus()
    fireEvent.keyDown(document, { key: 'Escape' })
    expect(onClose).toHaveBeenCalledTimes(1)
    fireEvent.click(screen.getByRole('button', { name: 'Close subagent peek' }))
    expect(onClose).toHaveBeenCalledTimes(2)
  })

  it('offers "Jump to latest" once the reader scrolls up, and follows new steps again after it', () => {
    renderPeek()
    const box = screen.getByTestId('subagent-peek-steps')
    Object.defineProperty(box, 'scrollHeight', { configurable: true, value: 1000 })
    Object.defineProperty(box, 'clientHeight', { configurable: true, value: 200 })
    expect(screen.queryByRole('button', { name: /jump to latest/i })).toBeNull()
    box.scrollTop = 100
    fireEvent.scroll(box)
    const jump = screen.getByRole('button', { name: /jump to latest/i })
    fireEvent.click(jump)
    expect(box.scrollTop).toBe(1000)
    expect(screen.queryByRole('button', { name: /jump to latest/i })).toBeNull()
  })
})
