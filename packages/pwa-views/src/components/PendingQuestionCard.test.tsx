import { beforeEach, describe, expect, it, vi } from 'vitest'
import { act, fireEvent, render, screen, within } from '@testing-library/react'
import type { PendingQuestionState } from '../hooks/usePendingQuestion'
import type { PendingAnswerOutcome } from '../lib/pendingQuestion'
import type { PendingQuestionAnswerRequest, PendingQuestionItem } from '../lib/types'

let state: PendingQuestionState
const calls: [string, boolean][] = []
// Each send is held until the test settles it.
const sends: { agent: string; body: PendingQuestionAnswerRequest; settle: (o: PendingAnswerOutcome) => void }[] = []
vi.mock('../hooks/usePendingQuestion', () => ({
  usePendingQuestion: (name: string, enabled: boolean) => {
    calls.push([name, enabled])
    return state
  },
  useAnswerPendingQuestion: (agent: string) => (body: PendingQuestionAnswerRequest) =>
    new Promise<PendingAnswerOutcome>((settle) => {
      sends.push({ agent, body, settle })
    }),
}))

// Each terminal key is held until the test settles it.
const keySends: { agent: string; key: string; settle: (o: { kind: 'ok' | 'warning' | 'error'; message: string }) => void }[] = []
vi.mock('../hooks/useSessionInput', () => ({
  useSendAgentKey: (agent: string) => (key: string) =>
    new Promise((settle) => {
      keySends.push({ agent, key, settle })
    }),
}))

import { PendingQuestionCard } from './PendingQuestionCard'

type Q = Omit<PendingQuestionItem, 'index'> & { index?: number }
const pending = (questions: Q[], id = 'toolu_1'): PendingQuestionState => ({
  status: 'pending',
  question: { id, kind: 'question', askedAt: '2026-12-28T10:00:00Z', questions: questions.map((q, i) => ({ index: i, ...q })) },
})

const SENT: PendingAnswerOutcome = { kind: 'sent', message: 'Sent' }
const FAILED: PendingAnswerOutcome = { kind: 'failed', message: 'That did not go through. Open the terminal.' }
const UNCONFIRMED: PendingAnswerOutcome = { kind: 'unconfirmed', message: 'Could not confirm. Check the terminal.' }
const PARTIAL: PendingAnswerOutcome = { kind: 'partial', message: 'Only part of the answer went through. Open the terminal.' }
const BUSY: PendingAnswerOutcome = { kind: 'busy', message: 'The agent is busy. Try again in a moment.' }
const UNSUPPORTED: PendingAnswerOutcome = { kind: 'unsupported', message: 'This kind of question can only be answered in the terminal.' }
const CHANGED: PendingAnswerOutcome = { kind: 'changed', message: 'The question changed.' }
const DENIED: PendingAnswerOutcome = { kind: 'denied', message: 'This key cannot answer.' }
const TOO_OLD: PendingAnswerOutcome = { kind: 'too_old', message: 'This agent needs a newer version to answer from here.' }

const one: Q = { text: 'Which database should I use?', header: 'Storage', options: [{ label: 'Postgres', description: 'Already deployed' }, { label: 'SQLite' }], multiSelect: false }

const option = (name: string | RegExp) => screen.getByRole('button', { name })
const send = () => screen.getByRole('button', { name: 'Send' })
const boxes = () => screen.getAllByRole('textbox') as HTMLTextAreaElement[]
const type = (box: HTMLElement, value: string) => fireEvent.change(box, { target: { value } })
const settle = (outcome: PendingAnswerOutcome, at = sends.length - 1) => act(async () => sends[at].settle(outcome))
const controls = (c: HTMLElement) => [...c.querySelectorAll<HTMLButtonElement | HTMLTextAreaElement>('button, textarea')]

beforeEach(() => {
  calls.length = 0
  sends.length = 0
  keySends.length = 0
})

describe('PendingQuestionCard', () => {
  it('shows one question with its header and its options in order, each a button', () => {
    state = pending([one])
    render(<PendingQuestionCard agentName="alice" enabled />)
    expect(calls).toEqual([['alice', true]])
    expect(screen.getByRole('heading', { level: 2, name: 'alice is asking' })).toBeInTheDocument()
    expect(screen.getByText('Storage')).toBeInTheDocument()
    expect(screen.getByText('Which database should I use?')).toBeInTheDocument()
    const items = within(screen.getByRole('list')).getAllByRole('listitem')
    expect(items.map((li) => li.textContent)).toEqual(['PostgresAlready deployed', 'SQLite'])
    for (const li of items) {
      const button = within(li).getByRole('button')
      expect(button).toHaveAttribute('type', 'button')
      // A touch target: at least 44px tall.
      expect(button.className).toContain('min-h-[44px]')
    }
    // The buttons are a group named after the question, and the text box
    // is described by the question's text.
    const group = screen.getByRole('group', { name: 'Storage' })
    expect(within(group).getAllByRole('button')).toHaveLength(2)
    expect(boxes()[0]).toHaveAccessibleDescription('Which database should I use?')
  })

  it('names each group of options after its question: the header, or the text', () => {
    state = pending([
      { text: 'First question', options: [{ label: 'A' }, { label: 'B' }], multiSelect: false },
      { text: 'Second question', header: 'Scope', options: [{ label: 'C' }], multiSelect: true },
    ])
    render(<PendingQuestionCard agentName="alice" enabled />)
    expect(within(screen.getByRole('group', { name: 'First question' })).getAllByRole('button').map((b) => b.textContent)).toEqual(['A', 'B'])
    expect(within(screen.getByRole('group', { name: 'Scope' })).getAllByRole('button').map((b) => b.textContent)).toEqual(['C'])
    expect(boxes()[0]).toHaveAccessibleName('Type an answer to question 1')
    expect(boxes()[0]).toHaveAccessibleDescription('First question')
    expect(boxes()[1]).toHaveAccessibleDescription('Second question')
  })

  it('shows every question of one call, in order, each with its own options and its own text box', () => {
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
    // A question without options has no list, and still has its text box.
    expect(screen.getAllByRole('list')).toHaveLength(2)
    expect(boxes()).toHaveLength(3)
    expect(boxes().map((b) => b.getAttribute('aria-label'))).toEqual(['Type an answer to question 1', 'Type an answer to question 2', 'Type an answer to question 3'])
    expect(screen.getAllByRole('button', { name: 'Send' })).toHaveLength(1)
  })

  it('says where to look when the question could not be read, and offers nothing to press or type when the agent takes no keys from here', () => {
    state = { status: 'pending', question: { id: 'wait-11111111-2222-3333-4444-555555555555', kind: 'other', questions: [] } }
    const { container } = render(<PendingQuestionCard agentName="alice" enabled />)
    expect(screen.getByRole('heading', { level: 2, name: 'alice is asking' })).toBeInTheDocument()
    expect(screen.getByText('Open the terminal to see it.')).toBeInTheDocument()
    expect(screen.queryByRole('list')).not.toBeInTheDocument()
    expect(screen.queryByRole('group', { name: 'Terminal keys' })).not.toBeInTheDocument()
    expect(container.querySelectorAll('button, input, textarea, select, a, form, [role="button"], [tabindex]')).toHaveLength(0)
  })

  it.each<['card' | 'docked']>([['card'], ['docked']])('offers the terminal keys under the terminal line for a wait it cannot read (%s)', async (variant) => {
    state = { status: 'pending', question: { id: 'wait-11111111-2222-3333-4444-555555555555', kind: 'other', questions: [] } }
    const { container } = render(<PendingQuestionCard agentName="alice" enabled terminalKeys variant={variant} />)
    const line = screen.getByText('Open the terminal to see it.')
    const keys = screen.getByRole('group', { name: 'Terminal keys' })
    // Under the line, not above it.
    expect(line.compareDocumentPosition(keys) & Node.DOCUMENT_POSITION_FOLLOWING).toBeTruthy()
    expect(within(keys).getAllByRole('button').map((b) => b.getAttribute('aria-label'))).toEqual(['Up', 'Down', 'Enter', 'Escape', '1', '2', '3'])
    // Keys only: still no text box, no Send and no form.
    expect(container.querySelectorAll('input, textarea, select, form')).toHaveLength(0)
    expect(screen.queryByRole('button', { name: 'Send' })).not.toBeInTheDocument()
    fireEvent.click(within(keys).getByRole('button', { name: 'Enter' }))
    expect(keySends.map((s) => [s.agent, s.key])).toEqual([['alice', 'enter']])
    await act(async () => keySends[0].settle({ kind: 'warning', message: 'Something else is typing into alice. Try again in a moment.' }))
    expect(screen.getByText('Something else is typing into alice. Try again in a moment.')).toBeInTheDocument()
  })

  it('never shows the terminal keys with a question or a prompt it can read', () => {
    state = pending([one])
    const { rerender } = render(<PendingQuestionCard agentName="alice" enabled terminalKeys />)
    expect(screen.queryByRole('group', { name: 'Terminal keys' })).not.toBeInTheDocument()
    state = { status: 'pending', question: { id: 'screen-0123456789abcdef', kind: 'prompt', questions: [{ index: 0, text: 'Trust this folder?', options: [{ label: 'Yes' }, { label: 'No' }], multiSelect: false }] } }
    rerender(<PendingQuestionCard agentName="alice" enabled terminalKeys />)
    expect(screen.queryByRole('group', { name: 'Terminal keys' })).not.toBeInTheDocument()
    state = { status: 'none' }
    rerender(<PendingQuestionCard agentName="alice" enabled terminalKeys />)
    expect(screen.queryByRole('group', { name: 'Terminal keys' })).not.toBeInTheDocument()
  })

  it('does not show the terminal line when the question is known', () => {
    state = pending([{ text: 'Q', options: [], multiSelect: false }])
    render(<PendingQuestionCard agentName="alice" enabled />)
    expect(screen.queryByText('Open the terminal to see it.')).not.toBeInTheDocument()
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

describe('answering one single-select question', () => {
  it('sends the option at once when it is tapped, and says Sent', async () => {
    state = pending([one])
    const { container } = render(<PendingQuestionCard agentName="alice" enabled />)
    expect(screen.getByRole('status')).toBeEmptyDOMElement()
    fireEvent.click(option(/SQLite/))
    expect(sends).toHaveLength(1)
    expect(sends[0].agent).toBe('alice')
    expect(sends[0].body).toEqual({ id: 'toolu_1', answers: [{ index: 0, option: 1 }] })
    // While sending: every control disabled, the tapped option marked.
    expect(screen.getByRole('status')).toHaveTextContent('Sending…')
    expect(controls(container).length).toBeGreaterThan(0)
    for (const c of controls(container)) expect(c).toBeDisabled()
    expect(option(/SQLite/)).toHaveAttribute('aria-pressed', 'true')
    expect(option(/Postgres/)).toHaveAttribute('aria-pressed', 'false')

    await settle(SENT)
    expect(screen.getByRole('status')).toHaveTextContent('Sent')
    // Nothing more to send: the card goes when the stream says so.
    for (const c of controls(container)) expect(c).toBeDisabled()
  })

  it('always has a text box, and sends what is typed with Send', async () => {
    state = pending([one])
    render(<PendingQuestionCard agentName="alice" enabled />)
    expect(boxes()).toHaveLength(1)
    expect(boxes()[0]).toHaveAttribute('aria-label', 'Type an answer')
    expect(send()).toBeDisabled()
    type(boxes()[0], '   ')
    expect(send()).toBeDisabled()
    type(boxes()[0], '  Use MySQL,\nplease  ')
    expect(send()).toBeEnabled()
    // Typing sends nothing by itself.
    expect(sends).toHaveLength(0)
    fireEvent.click(send())
    expect(sends.map((s) => s.body)).toEqual([{ id: 'toolu_1', answers: [{ index: 0, text: 'Use MySQL,\nplease' }] }])
    await settle(SENT)
    expect(screen.getByRole('status')).toHaveTextContent('Sent')
  })

  it('has the text box and Send for a question with no options', () => {
    state = pending([{ text: 'What should the branch be called?', options: [], multiSelect: false }])
    render(<PendingQuestionCard agentName="alice" enabled />)
    expect(screen.queryByRole('list')).not.toBeInTheDocument()
    type(boxes()[0], 'feat/answer')
    fireEvent.click(send())
    expect(sends[0].body).toEqual({ id: 'toolu_1', answers: [{ index: 0, text: 'feat/answer' }] })
  })

  it('answers by the question\'s own index, not its place in the list', () => {
    state = pending([{ ...one, index: 2 }])
    render(<PendingQuestionCard agentName="alice" enabled />)
    fireEvent.click(option(/Postgres/))
    expect(sends[0].body).toEqual({ id: 'toolu_1', answers: [{ index: 2, option: 0 }] })
  })

  it('does not send twice when tapped twice', () => {
    state = pending([one])
    render(<PendingQuestionCard agentName="alice" enabled />)
    const button = option(/SQLite/)
    fireEvent.click(button)
    fireEvent.click(button)
    fireEvent.click(option(/Postgres/))
    expect(sends).toHaveLength(1)
  })

  it('will not send text over the server\'s limit, and says why', () => {
    state = pending([one])
    render(<PendingQuestionCard agentName="alice" enabled />)
    type(boxes()[0], 'é'.repeat(2000))
    expect(send()).toBeEnabled()
    expect(screen.queryByText('That is too long to send.')).not.toBeInTheDocument()
    type(boxes()[0], 'é'.repeat(2001))
    expect(send()).toBeDisabled()
    expect(screen.getByText('That is too long to send.')).toBeInTheDocument()
  })

  it.each<[string, PendingAnswerOutcome, boolean]>([
    ['it did not go through', FAILED, true],
    ['it could not be confirmed', UNCONFIRMED, true],
    ['only part of it went through', PARTIAL, true],
    ['the agent is busy', BUSY, true],
    ['the question cannot be answered from here', UNSUPPORTED, false],
    ['the question changed', CHANGED, true],
    ['the key cannot answer', DENIED, false],
    ['the agent is too old', TOO_OLD, false],
  ])('says so when %s', async (_name, outcome, retryable) => {
    state = pending([one])
    const { container } = render(<PendingQuestionCard agentName="alice" enabled />)
    type(boxes()[0], 'MySQL')
    fireEvent.click(send())
    await settle(outcome)
    expect(screen.getByRole('status')).toHaveTextContent(outcome.message)
    expect(screen.queryByText('Sending…')).not.toBeInTheDocument()
    if (retryable) {
      // What was typed is kept, and it can be sent again.
      expect(boxes()[0]).toHaveValue('MySQL')
      expect(send()).toBeEnabled()
      expect(option(/SQLite/)).toBeEnabled()
      fireEvent.click(send())
      expect(sends).toHaveLength(2)
      expect(screen.getByRole('status')).toHaveTextContent('Sending…')
    } else {
      for (const c of controls(container)) expect(c).toBeDisabled()
    }
  })
})

describe('answering several questions or a multiSelect', () => {
  const three: Q[] = [
    { text: 'Which colour?', options: [{ label: 'Teal' }, { label: 'Plum' }], multiSelect: false },
    { text: 'Which toppings?', options: [{ label: 'Cheese' }, { label: 'Olives' }, { label: 'Basil' }], multiSelect: true },
    { text: 'Which name?', options: [{ label: 'Ada' }], multiSelect: false },
  ]

  it('sends nothing on a tap, and enables Send only once every question has an answer', async () => {
    state = pending(three)
    render(<PendingQuestionCard agentName="alice" enabled />)
    expect(send()).toBeDisabled()
    fireEvent.click(option('Plum'))
    expect(option('Plum')).toHaveAttribute('aria-pressed', 'true')
    expect(send()).toBeDisabled()
    // multiSelect: taps toggle.
    fireEvent.click(option('Basil'))
    fireEvent.click(option('Cheese'))
    fireEvent.click(option('Olives'))
    fireEvent.click(option('Olives'))
    expect(option('Cheese')).toHaveAttribute('aria-pressed', 'true')
    expect(option('Olives')).toHaveAttribute('aria-pressed', 'false')
    expect(send()).toBeDisabled()
    type(boxes()[2], 'Grace')
    expect(send()).toBeEnabled()
    expect(sends).toHaveLength(0)

    fireEvent.click(send())
    expect(sends.map((s) => s.body)).toEqual([
      { id: 'toolu_1', answers: [{ index: 0, option: 1 }, { index: 1, options: [0, 2] }, { index: 2, text: 'Grace' }] },
    ])
    await settle(SENT)
    expect(screen.getByRole('status')).toHaveTextContent('Sent')
  })

  it('takes an option or text for a single-select, whichever came last', () => {
    state = pending(three.slice(0, 1).concat(three.slice(2)))
    render(<PendingQuestionCard agentName="alice" enabled />)
    fireEvent.click(option('Teal'))
    type(boxes()[0], 'Indigo')
    expect(option('Teal')).toHaveAttribute('aria-pressed', 'false')
    type(boxes()[1], 'Grace')
    fireEvent.click(option('Ada'))
    expect(boxes()[1]).toHaveValue('')
    fireEvent.click(send())
    expect(sends[0].body.answers).toEqual([{ index: 0, text: 'Indigo' }, { index: 1, option: 0 }])
  })

  it('lets a chosen single-select option be put back', () => {
    state = pending(three)
    render(<PendingQuestionCard agentName="alice" enabled />)
    fireEvent.click(option('Plum'))
    fireEvent.click(option('Plum'))
    expect(option('Plum')).toHaveAttribute('aria-pressed', 'false')
    fireEvent.click(option('Cheese'))
    fireEvent.click(option('Ada'))
    expect(send()).toBeDisabled()
  })

  it('sends a multiSelect\'s options with its text, or its text alone', async () => {
    state = pending([three[1]])
    render(<PendingQuestionCard agentName="alice" enabled />)
    expect(screen.getByText('Choose any that apply.')).toBeInTheDocument()
    // One multiSelect question is not answered by a tap.
    fireEvent.click(option('Olives'))
    expect(sends).toHaveLength(0)
    type(boxes()[0], 'extra olives')
    fireEvent.click(send())
    expect(sends[0].body).toEqual({ id: 'toolu_1', answers: [{ index: 0, options: [1], text: 'extra olives' }] })
    await settle(FAILED)

    fireEvent.click(option('Olives'))
    fireEvent.click(send())
    expect(sends[1].body).toEqual({ id: 'toolu_1', answers: [{ index: 0, options: [], text: 'extra olives' }] })
  })

  it('disables every control while sending', async () => {
    state = pending(three)
    const { container } = render(<PendingQuestionCard agentName="alice" enabled />)
    fireEvent.click(option('Teal'))
    fireEvent.click(option('Basil'))
    fireEvent.click(option('Ada'))
    fireEvent.click(send())
    expect(controls(container)).toHaveLength(6 + 3 + 1)
    for (const c of controls(container)) expect(c).toBeDisabled()
    await settle(FAILED)
    for (const c of controls(container)) expect(c).toBeEnabled()
    expect(screen.getByRole('status')).toHaveTextContent('That did not go through. Open the terminal.')
  })
})

describe('what is kept and what is reset', () => {
  it('starts over when the question id changes', async () => {
    state = pending([one])
    const { rerender } = render(<PendingQuestionCard agentName="alice" enabled />)
    type(boxes()[0], 'MySQL')
    fireEvent.click(send())
    await settle(FAILED)
    expect(screen.getByRole('status')).toHaveTextContent('That did not go through.')

    state = pending([one], 'toolu_2')
    rerender(<PendingQuestionCard agentName="alice" enabled />)
    expect(boxes()[0]).toHaveValue('')
    expect(screen.getByRole('status')).toBeEmptyDOMElement()
    fireEvent.click(option(/Postgres/))
    expect(sends[1].body).toEqual({ id: 'toolu_2', answers: [{ index: 0, option: 0 }] })
  })

  it('starts over for another agent asking under the same id', () => {
    state = pending([one])
    const { rerender } = render(<PendingQuestionCard agentName="alice" enabled />)
    type(boxes()[0], 'MySQL')
    rerender(<PendingQuestionCard agentName="bob" enabled />)
    expect(boxes()[0]).toHaveValue('')
    fireEvent.click(option(/SQLite/))
    expect(sends[0].agent).toBe('bob')
  })

  it('keeps what was typed while the same question is shown again', () => {
    state = pending([one])
    const { rerender } = render(<PendingQuestionCard agentName="alice" enabled />)
    type(boxes()[0], 'MySQL')
    state = pending([one])
    rerender(<PendingQuestionCard agentName="alice" enabled />)
    expect(boxes()[0]).toHaveValue('MySQL')
  })

  it('keeps a draft by its question\'s index when the list under one id shrinks, and unlocks', async () => {
    // Codex: two questions, answered one at a time under one id.
    const first: Q = { index: 0, text: 'Which colour?', options: [{ label: 'Teal' }], multiSelect: false }
    const second: Q = { index: 1, text: 'Which name?', options: [{ label: 'Ada' }], multiSelect: false }
    state = pending([first, second])
    const { rerender } = render(<PendingQuestionCard agentName="alice" enabled />)
    fireEvent.click(option('Teal'))
    type(boxes()[1], 'Grace')
    fireEvent.click(send())
    await settle(SENT)
    expect(send()).toBeDisabled()

    // The harness took the first answer only: the second is still listed.
    state = pending([second])
    rerender(<PendingQuestionCard agentName="alice" enabled />)
    expect(screen.queryByText('Which colour?')).not.toBeInTheDocument()
    expect(boxes()).toHaveLength(1)
    expect(boxes()[0]).toHaveValue('Grace')
    expect(screen.getByRole('status')).toBeEmptyDOMElement()
    expect(send()).toBeEnabled()
    fireEvent.click(send())
    expect(sends[1].body).toEqual({ id: 'toolu_1', answers: [{ index: 1, text: 'Grace' }] })
  })

  it.each<[string, PendingAnswerOutcome]>([
    ['went through in part', PARTIAL],
    ['did not go through', FAILED],
    ['could not be confirmed', UNCONFIRMED],
  ])('still says an answer %s after the list under one id shrinks', async (_name, outcome) => {
    const first: Q = { index: 0, text: 'Which colour?', options: [{ label: 'Teal' }], multiSelect: false }
    const second: Q = { index: 1, text: 'Which name?', options: [{ label: 'Ada' }], multiSelect: false }
    state = pending([first, second])
    const { rerender } = render(<PendingQuestionCard agentName="alice" enabled />)
    fireEvent.click(option('Teal'))
    fireEvent.click(option('Ada'))
    fireEvent.click(send())
    await settle(outcome)

    // Codex took the first answer and then the run stopped.
    state = pending([second])
    rerender(<PendingQuestionCard agentName="alice" enabled />)
    expect(screen.getByRole('status')).toHaveTextContent(outcome.message)
    // The option chosen for the question that is left is still chosen, and
    // Send sends it: no second tap.
    expect(option('Ada')).toHaveAttribute('aria-pressed', 'true')
    expect(send()).toBeEnabled()
    fireEvent.click(send())
    expect(sends[1].body).toEqual({ id: 'toolu_1', answers: [{ index: 1, option: 0 }] })
    expect(screen.getByRole('status')).toHaveTextContent('Sending…')
  })

  it('says so when the list shrank while the answer was being sent', async () => {
    const first: Q = { index: 0, text: 'Which colour?', options: [{ label: 'Teal' }], multiSelect: false }
    const second: Q = { index: 1, text: 'Which name?', options: [{ label: 'Ada' }], multiSelect: false }
    state = pending([first, second])
    const { rerender } = render(<PendingQuestionCard agentName="alice" enabled />)
    fireEvent.click(option('Teal'))
    fireEvent.click(option('Ada'))
    fireEvent.click(send())
    state = pending([second])
    rerender(<PendingQuestionCard agentName="alice" enabled />)
    await settle(PARTIAL)
    expect(screen.getByRole('status')).toHaveTextContent('Only part of the answer went through. Open the terminal.')
    expect(send()).toBeEnabled()
  })

  it('sends an option chosen before the list shrank to one question with Send, after Sent', async () => {
    const first: Q = { index: 0, text: 'Which colour?', options: [{ label: 'Teal' }], multiSelect: false }
    const second: Q = { index: 1, text: 'Which name?', options: [{ label: 'Ada' }, { label: 'Grace' }], multiSelect: false }
    state = pending([first, second])
    const { rerender } = render(<PendingQuestionCard agentName="alice" enabled />)
    fireEvent.click(option('Teal'))
    fireEvent.click(option('Grace'))
    fireEvent.click(send())
    await settle(SENT)
    state = pending([second])
    rerender(<PendingQuestionCard agentName="alice" enabled />)
    expect(screen.getByRole('status')).toBeEmptyDOMElement()
    expect(option('Grace')).toHaveAttribute('aria-pressed', 'true')
    expect(send()).toBeEnabled()
    fireEvent.click(send())
    expect(sends[1].body).toEqual({ id: 'toolu_1', answers: [{ index: 1, option: 1 }] })
  })

  it('goes when the stream reports no question', async () => {
    state = pending([one])
    const { rerender, container } = render(<PendingQuestionCard agentName="alice" enabled />)
    fireEvent.click(option(/SQLite/))
    await settle(SENT)
    state = { status: 'none' }
    rerender(<PendingQuestionCard agentName="alice" enabled />)
    expect(container).toBeEmptyDOMElement()
  })
})

// The phone agent screen shows what was answered once the card has gone, so
// the card says what went through. Nothing else about the card changes.
describe('onSent', () => {
  it('reports the chosen label once the answer went through', async () => {
    state = pending([one])
    const onSent = vi.fn()
    render(<PendingQuestionCard agentName="alice" enabled onSent={onSent} />)
    fireEvent.click(option(/SQLite/))
    expect(onSent).not.toHaveBeenCalled()
    await settle(SENT)
    expect(onSent).toHaveBeenCalledTimes(1)
    expect(onSent).toHaveBeenCalledWith('SQLite')
  })

  it('reports the typed text, on one line and cut to 80 characters', async () => {
    state = pending([one])
    const onSent = vi.fn()
    render(<PendingQuestionCard agentName="alice" enabled onSent={onSent} />)
    type(boxes()[0], `  Use the\nreplica ${'x'.repeat(100)}`)
    fireEvent.click(send())
    await settle(SENT)
    const summary = onSent.mock.calls[0][0] as string
    expect(summary).toHaveLength(80)
    expect(summary.startsWith('Use the replica xxx')).toBe(true)
    expect(summary.endsWith('…')).toBe(true)
  })

  it('reports every question\'s answer in order: labels, then text', async () => {
    state = pending([
      one,
      { text: 'Which regions?', options: [{ label: 'EU' }, { label: 'US' }, { label: 'APAC' }], multiSelect: true },
    ])
    const onSent = vi.fn()
    render(<PendingQuestionCard agentName="alice" enabled onSent={onSent} />)
    fireEvent.click(option(/Postgres/))
    fireEvent.click(option('APAC'))
    fireEvent.click(option('EU'))
    type(boxes()[1], 'and Canada')
    fireEvent.click(send())
    await settle(SENT)
    expect(onSent).toHaveBeenCalledWith('Postgres; EU, APAC, and Canada')
  })

  it.each([FAILED, UNCONFIRMED, PARTIAL, BUSY, UNSUPPORTED, CHANGED, DENIED, TOO_OLD])('is not called when the answer did not go through ($kind)', async (outcome) => {
    state = pending([one])
    const onSent = vi.fn()
    render(<PendingQuestionCard agentName="alice" enabled onSent={onSent} />)
    fireEvent.click(option(/SQLite/))
    await settle(outcome)
    expect(onSent).not.toHaveBeenCalled()
  })
})

describe('docked on the phone agent screen', () => {
  it('renders the fallback, and nothing of its own, while no question is pending', () => {
    state = { status: 'none' }
    render(<PendingQuestionCard agentName="alice" enabled variant="docked" fallback={<button type="button">Actions</button>} headerAction={<button type="button">More</button>} />)
    expect(screen.getByRole('button', { name: 'Actions' })).toBeInTheDocument()
    expect(screen.queryByRole('heading')).not.toBeInTheDocument()
    expect(screen.queryByRole('button', { name: 'More' })).not.toBeInTheDocument()
  })

  it('replaces the fallback with the question, under a decorative grab handle, with Send beneath a full-width text box', () => {
    state = pending([one])
    render(<PendingQuestionCard agentName="alice" enabled variant="docked" fallback={<button type="button">Actions</button>} headerAction={<button type="button">More</button>} />)
    expect(screen.queryByRole('button', { name: 'Actions' })).not.toBeInTheDocument()
    expect(screen.getByRole('heading', { level: 2, name: 'alice is asking' })).toBeInTheDocument()
    expect(screen.getByRole('button', { name: 'More' })).toBeInTheDocument()
    expect(screen.getByTestId('question-handle')).toHaveAttribute('aria-hidden', 'true')
    expect(send().parentElement).toBe(boxes()[0].parentElement)
    expect(send().parentElement?.className).toContain('flex-col')
    expect(send().className).toContain('w-full')
    expect(option(/Postgres/).className).toContain('w-full')
  })

  it('has no grab handle and no fallback as the Overview card', () => {
    state = pending([one])
    render(<PendingQuestionCard agentName="alice" enabled />)
    expect(screen.queryByTestId('question-handle')).not.toBeInTheDocument()
  })
})

// A prompt the harness drew on its own screen (kind `prompt`): Claude Code's
// folder-trust prompt, as the control plane reports it.
const trust: PendingQuestionState = {
  status: 'pending',
  question: {
    id: 'screen-0123456789abcdef',
    kind: 'prompt',
    questions: [{ index: 0, text: 'Trust this folder?', detail: '/tmp/newproj\nFiles here can run code without asking. Learn more', options: [{ label: 'No, exit' }, { label: 'Yes, I trust this folder' }], multiSelect: false }],
  },
}

describe('a prompt the harness drew itself', () => {
  it.each(['card', 'docked'] as const)('shows its title, its detail and one button per choice, with no text box and no Send (%s)', (variant) => {
    state = trust
    const { container } = render(<PendingQuestionCard agentName="alice" enabled variant={variant} />)
    expect(screen.getByRole('heading', { level: 2, name: 'alice is asking' })).toBeInTheDocument()
    expect(screen.getByText('Trust this folder?')).toBeInTheDocument()
    const detail = screen.getByTestId('prompt-detail')
    expect(detail).toHaveTextContent('/tmp/newproj Files here can run code without asking. Learn more')
    // Its paragraphs stay apart.
    expect(detail.className).toContain('whitespace-pre-line')
    const group = screen.getByRole('group', { name: 'Trust this folder?' })
    expect(within(group).getAllByRole('button').map((b) => b.textContent)).toEqual(['No, exit', 'Yes, I trust this folder'])
    for (const b of within(group).getAllByRole('button')) expect(b.className).toContain('min-h-[44px]')
    // Nothing to type into and nothing to press but the choices.
    expect(screen.queryByRole('textbox')).not.toBeInTheDocument()
    expect(screen.queryByRole('button', { name: 'Send' })).not.toBeInTheDocument()
    expect(container.querySelectorAll('textarea, input')).toHaveLength(0)
    expect(screen.queryByText('Open the terminal to see it.')).not.toBeInTheDocument()
  })

  it('answers with one tap: the prompt id, index 0 and the option', async () => {
    state = trust
    const onSent = vi.fn()
    const { container } = render(<PendingQuestionCard agentName="alice" enabled onSent={onSent} />)
    fireEvent.click(option('Yes, I trust this folder'))
    expect(sends).toHaveLength(1)
    expect(sends[0].body).toEqual({ id: 'screen-0123456789abcdef', answers: [{ index: 0, option: 1 }] })
    expect(screen.getByRole('status')).toHaveTextContent('Sending…')
    for (const c of controls(container)) expect(c).toBeDisabled()
    await settle(SENT)
    expect(screen.getByRole('status')).toHaveTextContent('Sent')
    expect(onSent).toHaveBeenCalledWith('Yes, I trust this folder')
  })

  it('says what went wrong as for a question, and a failed tap can be tried again', async () => {
    state = trust
    render(<PendingQuestionCard agentName="alice" enabled />)
    fireEvent.click(option('No, exit'))
    await settle(FAILED)
    expect(screen.getByRole('status')).toHaveTextContent('That did not go through. Open the terminal.')
    fireEvent.click(option('No, exit'))
    expect(sends).toHaveLength(2)
    await settle(PARTIAL)
    expect(screen.getByRole('status')).toHaveTextContent('Only part of the answer went through. Open the terminal.')
    fireEvent.click(option('Yes, I trust this folder'))
    await settle(UNSUPPORTED)
    expect(screen.getByRole('status')).toHaveTextContent('This kind of question can only be answered in the terminal.')
    // That choice cannot be reached from here (it is above the prompt's
    // cursor); the others still can, so nothing is disabled.
    expect(option('No, exit')).toBeEnabled()
    expect(option('Yes, I trust this folder')).toBeEnabled()
    fireEvent.click(option('No, exit'))
    expect(sends).toHaveLength(4)
    await settle(SENT)
    expect(screen.getByRole('status')).toHaveTextContent('Sent')
    expect(option('No, exit')).toBeDisabled()
  })
})

describe('telling the page that something is being asked', () => {
  it('reports true while a question, a prompt or an unreadable wait is shown, and false when it goes', () => {
    const showing = vi.fn()
    state = { status: 'none' }
    const { rerender, unmount } = render(<PendingQuestionCard agentName="alice" enabled onShowingChange={showing} />)
    expect(showing.mock.calls).toEqual([[false]])
    state = trust
    rerender(<PendingQuestionCard agentName="alice" enabled onShowingChange={showing} />)
    expect(showing).toHaveBeenLastCalledWith(true)
    // A new callback each render (as a page passes one) does not re-report.
    const calls = showing.mock.calls.length
    rerender(<PendingQuestionCard agentName="alice" enabled onShowingChange={(v) => showing(v)} />)
    expect(showing.mock.calls.length).toBe(calls)
    state = pending([one])
    rerender(<PendingQuestionCard agentName="alice" enabled onShowingChange={showing} />)
    expect(showing).toHaveBeenLastCalledWith(true)
    state = { status: 'unavailable' }
    rerender(<PendingQuestionCard agentName="alice" enabled onShowingChange={showing} />)
    expect(showing).toHaveBeenLastCalledWith(false)
    state = { status: 'pending', question: { id: 'wait-11111111-2222-3333-4444-555555555555', kind: 'other', questions: [] } }
    rerender(<PendingQuestionCard agentName="alice" enabled onShowingChange={showing} />)
    expect(showing).toHaveBeenLastCalledWith(true)
    unmount()
    expect(showing).toHaveBeenLastCalledWith(false)
  })
})
