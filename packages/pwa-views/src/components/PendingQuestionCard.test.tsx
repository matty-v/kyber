import { beforeEach, describe, expect, it, vi } from 'vitest'
import { render, screen, within } from '@testing-library/react'
import type { PendingQuestionState } from '../hooks/usePendingQuestion'
import type { PendingQuestionItem } from '../lib/types'

let state: PendingQuestionState
const calls: [string, boolean][] = []
vi.mock('../hooks/usePendingQuestion', () => ({
  usePendingQuestion: (name: string, enabled: boolean) => {
    calls.push([name, enabled])
    return state
  },
}))

import { PendingQuestionCard } from './PendingQuestionCard'

const pending = (questions: PendingQuestionItem[]): PendingQuestionState => ({
  status: 'pending',
  question: { id: 'toolu_1', kind: 'question', askedAt: '2026-12-28T10:00:00Z', questions },
})

beforeEach(() => {
  calls.length = 0
})

describe('PendingQuestionCard', () => {
  it('shows one question with its header and its options in order', () => {
    state = pending([
      {
        text: 'Which database should I use?',
        header: 'Storage',
        options: [{ label: 'Postgres', description: 'Already deployed' }, { label: 'SQLite' }],
        multiSelect: false,
      },
    ])
    render(<PendingQuestionCard agentName="alice" enabled />)
    expect(calls).toEqual([['alice', true]])
    expect(screen.getByRole('heading', { level: 2, name: 'alice is asking' })).toBeInTheDocument()
    expect(screen.getByText('Storage')).toBeInTheDocument()
    expect(screen.getByText('Which database should I use?')).toBeInTheDocument()
    const items = within(screen.getByRole('list')).getAllByRole('listitem')
    expect(items.map((li) => li.textContent)).toEqual(['PostgresAlready deployed', 'SQLite'])
  })

  it('shows every question of one call, in order, each with its own options', () => {
    state = pending([
      { text: 'First question', options: [{ label: 'A' }, { label: 'B' }], multiSelect: false },
      { text: 'Second question', header: 'Scope', options: [], multiSelect: true },
      { text: 'Third question', options: [{ label: 'C', description: 'c detail' }], multiSelect: false },
    ])
    const { container } = render(<PendingQuestionCard agentName="alice" enabled />)
    expect(screen.getAllByRole('heading')).toHaveLength(1)
    const text = container.textContent ?? ''
    const order = ['First question', 'A', 'B', 'Scope', 'Second question', 'Third question', 'C', 'c detail'].map((s) => text.indexOf(s))
    expect(order.every((at) => at >= 0)).toBe(true)
    expect([...order].sort((a, b) => a - b)).toEqual(order)
    // A question without options has no list.
    expect(screen.getAllByRole('list')).toHaveLength(2)
  })

  it('says where to look when the question could not be read, and shows no choices', () => {
    state = { status: 'pending', question: { id: 'wait-11111111-2222-3333-4444-555555555555', kind: 'other', questions: [] } }
    const { container } = render(<PendingQuestionCard agentName="alice" enabled />)
    expect(screen.getByRole('heading', { level: 2, name: 'alice is asking' })).toBeInTheDocument()
    expect(screen.getByText('Open the terminal to see it.')).toBeInTheDocument()
    expect(screen.queryByRole('list')).not.toBeInTheDocument()
    expect(container.querySelectorAll('button, input, textarea, select, a, [role="button"], [tabindex]')).toHaveLength(0)
  })

  it('does not show the terminal line when the question is known', () => {
    state = pending([{ text: 'Q', options: [], multiSelect: false }])
    render(<PendingQuestionCard agentName="alice" enabled />)
    expect(screen.queryByText('Open the terminal to see it.')).not.toBeInTheDocument()
  })

  it('offers nothing to press or type', () => {
    state = pending([{ text: 'Q', options: [{ label: 'A' }], multiSelect: true }])
    const { container } = render(<PendingQuestionCard agentName="alice" enabled />)
    expect(container.querySelectorAll('button, input, textarea, select, a, [role="button"], [tabindex]')).toHaveLength(0)
  })

  it.each<[string, PendingQuestionState]>([
    ['nothing is pending', { status: 'none' }],
    ['the runtime is unsupported', { status: 'unsupported' }],
    ['the question cannot be read', { status: 'unavailable' }],
  ])('renders nothing when %s', (_name, s) => {
    state = s
    const { container } = render(<PendingQuestionCard agentName="alice" enabled />)
    expect(container).toBeEmptyDOMElement()
  })

  it('passes enabled through to the stream', () => {
    state = { status: 'none' }
    render(<PendingQuestionCard agentName="bob" enabled={false} />)
    expect(calls).toEqual([['bob', false]])
  })
})
