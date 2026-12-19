import { describe, it, expect } from 'vitest'
import { render, screen, fireEvent } from '@testing-library/react'
import { SubagentBlock } from './SubagentBlock'
import type { SubagentTurn } from '../lib/transcript'

const turn = (o: Partial<SubagentTurn> = {}): SubagentTurn => ({
  kind: 'subagent',
  ts: '2026-07-13T18:00:00Z',
  name: 'Explore',
  turns: [{ kind: 'assistant', ts: '2026-07-13T18:00:01Z', text: 'step text' }],
  agentId: 'aa',
  task: 'Find retries',
  prompt: 'Full prompt text',
  outcome: 'done',
  result: 'Handed back',
  durationMs: 134000,
  earlierMissing: false,
  ...o,
})

describe('SubagentBlock', () => {
  it('shows badge, type, task, duration and outcome collapsed, with the body hidden', () => {
    render(<SubagentBlock turn={turn()} />)
    expect(screen.getByText('Subagent')).toBeInTheDocument()
    expect(screen.getByText('Explore')).toBeInTheDocument()
    expect(screen.getByText('Find retries')).toBeInTheDocument()
    expect(screen.getByText('2m 14s')).toBeInTheDocument()
    expect(screen.getByText('done')).toBeInTheDocument()
    expect(screen.getByRole('button')).toHaveAttribute('aria-expanded', 'false')
    expect(screen.queryByText('step text')).not.toBeInTheDocument()
  })

  it('expands to task, prompt, steps, then result in that order', () => {
    render(<SubagentBlock turn={turn()} />)
    fireEvent.click(screen.getByRole('button'))
    const html = document.body.innerHTML
    const order = ['Full prompt text', 'step text', 'Handed back'].map((t) => html.indexOf(t))
    expect(order.every((i) => i >= 0)).toBe(true)
    expect([...order].sort((a, b) => a - b)).toEqual(order)
    expect(screen.queryByText('Earlier steps not loaded')).not.toBeInTheDocument()
  })

  it('marks failed and stopped visibly in the header', () => {
    const { rerender } = render(<SubagentBlock turn={turn({ outcome: 'failed' })} />)
    expect(screen.getByText('failed')).toHaveClass('text-danger')
    rerender(<SubagentBlock turn={turn({ outcome: 'stopped' })} />)
    expect(screen.getByText('stopped')).toHaveClass('text-warning')
  })

  it('renders the unknown outcome and a missing task honestly', () => {
    render(<SubagentBlock turn={turn({ outcome: 'unknown', task: undefined, prompt: undefined, result: undefined, earlierMissing: true })} />)
    expect(screen.getByText('outcome not recorded')).toBeInTheDocument()
    expect(screen.getByText('Task not in this window')).toBeInTheDocument()
    fireEvent.click(screen.getByRole('button'))
    expect(screen.getByText('Earlier steps not loaded')).toBeInTheDocument()
  })

  it('renders a legacy block without outcome or task text', () => {
    render(<SubagentBlock turn={turn({ outcome: undefined, task: undefined, prompt: undefined, result: undefined, durationMs: undefined, agentId: undefined, earlierMissing: undefined })} />)
    expect(screen.queryByText(/not recorded|Task not in/)).not.toBeInTheDocument()
    expect(screen.getByText(/1 step/)).toBeInTheDocument()
  })
})
