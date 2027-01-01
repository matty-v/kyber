import { describe, expect, it, vi } from 'vitest'
import { render, screen, within } from '@testing-library/react'
import userEvent from '@testing-library/user-event'
import { AgentStatusCard, AgentStatusLabel, type AgentStatusMotion } from './AgentStatusCard'
import { AGENT_STATUS_IDS, type AgentStatusId, type AgentStatusView } from '../../lib/agentStatus'
import type { Agent } from '../../lib/types'

const GOAL = 'Mini app refinements: plan the status card and agent details, then mock up the new top area'
const agent = {
  id: 'han', phase: 'Running', machine: 'falcon', runtime: 'claude-code', model: 'claude-fable-5-2',
  resources: { cpu: '2', memory: '8Gi', disk: '50Gi' }, status: {}, createdAt: '2026-12-29T10:00:00Z',
  goal: { summary: GOAL, source: 'agent', acceptedAt: '2026-12-31T10:00:00Z', updatedAt: '2026-12-31T10:00:00Z' },
} as unknown as Agent

function show(status: AgentStatusView, patch: Partial<Agent> = {}) {
  const onOpen = vi.fn()
  render(<AgentStatusCard agent={{ ...agent, ...patch } as Agent} status={status} modelLabel="Fable 5.2" onOpen={onOpen} />)
  return { card: screen.getByTestId('agent-status-card'), onOpen }
}

// Each status: its label, and how the card moves.
const STATUSES: Record<AgentStatusId, [string, AgentStatusMotion]> = {
  working: ['Working', 'drift'],
  background: ['Background work', 'breathe'],
  waiting: ['Waiting on you', 'pulse'],
  idle: ['Idle', 'none'],
  running: ['Running', 'none'],
  signin: ['Needs sign-in', 'none'],
  starting: ['Starting', 'drift-fast'],
  stopped: ['Stopped', 'none'],
  failed: ['Failed', 'none'],
}

describe('AgentStatusCard', () => {
  it('covers every status id', () => {
    expect(Object.keys(STATUSES).sort()).toEqual([...AGENT_STATUS_IDS].sort())
  })

  it.each(Object.entries(STATUSES) as [AgentStatusId, [string, AgentStatusMotion]][])('shows %s by label, state attribute and motion, never by colour alone', (id, [label, motion]) => {
    const { card } = show({ id, label })
    expect(card).toHaveAttribute('data-status', id)
    expect(card).toHaveAttribute('data-motion', motion)
    expect(within(card).getByTestId('agent-status-label')).toHaveTextContent(label)
    const overlay = within(card).queryByTestId('agent-status-motion')
    if (motion === 'none') {
      expect(overlay).not.toBeInTheDocument()
      expect(card.innerHTML).not.toContain('animate-')
    } else {
      // Decoration only, off under reduced motion, and never a spinner.
      expect(overlay).toHaveAttribute('aria-hidden', 'true')
      expect(overlay!.className).toContain('pointer-events-none')
      expect(overlay!.className).toMatch(/motion-safe:animate-status-(drift|drift-fast|breathe|breathe-fast)(\s|$)/)
      expect(overlay!.className).not.toMatch(/(^|\s)animate-/)
    }
    expect(card.innerHTML).not.toContain('animate-spin')
  })

  it('gives the two moving lights and the two fades their own speed', () => {
    const motionClass = (status: AgentStatusView) => {
      const { unmount } = render(<AgentStatusCard agent={agent} status={status} modelLabel="Fable 5.2" onOpen={() => {}} />)
      const cls = screen.getByTestId('agent-status-motion').className
      unmount()
      return cls
    }
    expect(motionClass({ id: 'working', label: 'Working' })).toMatch(/motion-safe:animate-status-drift$/)
    expect(motionClass({ id: 'starting', label: 'Starting' })).toMatch(/motion-safe:animate-status-drift-fast$/)
    expect(motionClass({ id: 'background', label: 'Background work' })).toMatch(/motion-safe:animate-status-breathe$/)
    expect(motionClass({ id: 'waiting', label: 'Waiting on you' })).toMatch(/motion-safe:animate-status-breathe-fast$/)
  })

  it('shows the avatar, the name, the model and the goal on one line', () => {
    const { card } = show({ id: 'working', label: 'Working' })
    expect(within(card).getByRole('img', { name: 'han avatar' })).toBeInTheDocument()
    expect(within(card).getByText('han')).toBeInTheDocument()
    expect(within(card).getByTestId('agent-status-model')).toHaveTextContent('Fable 5.2')
    const goal = within(card).getByTestId('agent-goal')
    expect(goal).toHaveTextContent(GOAL)
    expect(goal.className).toContain('truncate')
    expect(goal).toHaveAttribute('title', GOAL)
  })

  it('keeps its height when the agent has no goal', () => {
    const { card } = show({ id: 'idle', label: 'Idle' }, { goal: undefined })
    expect(within(card).getByTestId('agent-goal')).toHaveTextContent('No current goal')
  })

  it('steps the avatar and the name back for an agent that is not running', () => {
    const { card } = show({ id: 'stopped', label: 'Stopped' })
    expect(within(card).getByRole('img', { name: 'han avatar' }).className).toContain('opacity-60')
    expect(within(card).getByText('han').className).toContain('opacity-60')
  })

  it('is one button, at least 44 px tall with a pressed state, that opens the agent details', async () => {
    const user = userEvent.setup()
    const { card, onOpen } = show({ id: 'working', label: 'Working' })
    expect(card.tagName).toBe('BUTTON')
    expect(screen.getAllByRole('button')).toEqual([card])
    expect(card).toHaveAccessibleName(/Open agent details/)
    expect(card).toHaveAttribute('aria-haspopup', 'dialog')
    expect(card.className).toContain('min-h-16')
    expect(card.className).toContain('active:scale-[0.98]')
    await user.click(card)
    expect(onOpen).toHaveBeenCalledTimes(1)
  })
})

describe('the status word on the card', () => {
  it('is not shown: the card says the status by colour and motion, and keeps the word for screen readers', () => {
    const { card } = show({ id: 'waiting', label: 'Waiting on you' })
    const label = within(card).getByTestId('agent-status-label')
    expect(within(label).getByText('Waiting on you').className).toContain('sr-only')
    // No dot either: the tint and the motion say it.
    expect(label.className).toContain('sr-only')
    expect(within(card).queryByTestId('agent-status-dot')).not.toBeInTheDocument()
    // The model is never cut short to make room.
    expect(within(card).getByTestId('agent-status-model').className).not.toContain('truncate')
  })
})

describe('AgentStatusLabel', () => {
  it('says "No activity report" in the warning colour for a running agent whose report cannot be trusted; a plain Running stays neutral', () => {
    const { card } = show({ id: 'running', label: 'No activity report', detail: 'No recent activity signal', warn: true })
    const label = within(card).getByTestId('agent-status-label')
    expect(label).toHaveTextContent('No activity report')
    expect(label).toHaveAttribute('data-warn', 'true')
    expect(label.className).toContain('text-warn')
    expect(label.className).not.toContain('text-text-secondary')
    render(<AgentStatusLabel status={{ id: 'running', label: 'Running' }} />)
    const plain = screen.getAllByTestId('agent-status-label')[1]
    expect(plain).not.toHaveAttribute('data-warn')
    expect(plain.className).toContain('text-text-secondary')
  })

  it('pulses its dot only while waiting on the operator', () => {
    const { container, rerender } = render(<AgentStatusLabel status={{ id: 'waiting', label: 'Waiting on you' }} />)
    expect(container.querySelector('[aria-hidden]')!.className).toContain('motion-safe:animate-status-breathe-fast')
    rerender(<AgentStatusLabel status={{ id: 'working', label: 'Working' }} />)
    expect(container.querySelector('[aria-hidden]')!.className).not.toContain('animate-')
    expect(screen.getByTestId('agent-status-label')).toHaveAttribute('data-status', 'working')
  })
})
