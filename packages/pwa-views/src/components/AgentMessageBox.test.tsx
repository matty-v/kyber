import { useState } from 'react'
import { afterEach, beforeEach, describe, expect, it, vi } from 'vitest'
import { act, fireEvent, render, screen } from '@testing-library/react'
import type { SessionInputOutcome } from '../lib/sessionInput'

// Each send is held until the test settles it.
const sends: { agent: string; text: string; settle: (o: SessionInputOutcome) => void }[] = []
vi.mock('../hooks/useSessionInput', () => ({
  useSendAgentMessage: (agent: string) => (text: string) =>
    new Promise<SessionInputOutcome>((settle) => {
      sends.push({ agent, text, settle })
    }),
}))

import { AgentMessageBox } from './AgentMessageBox'

const OK: SessionInputOutcome = { kind: 'ok', message: '' }
const DIALOG: SessionInputOutcome = { kind: 'warning', message: 'han has a dialog open in its terminal. Answer it first.' }
const TOO_OLD: SessionInputOutcome = { kind: 'error', message: 'han needs an update before it can take messages.' }

// The page holds the draft; this stands in for it.
function Host({ variant, initial = '' }: { variant?: 'docked' | 'inline'; initial?: string }) {
  const [text, setText] = useState(initial)
  return (
    <>
      <AgentMessageBox agentName="han" value={text} onChange={setText} variant={variant} />
      <span data-testid="draft">{text}</span>
    </>
  )
}

const box = () => screen.getByRole('textbox', { name: 'Message han' }) as HTMLTextAreaElement
const sendButton = () => screen.queryByRole('button', { name: 'Send' }) as HTMLButtonElement | null
const type = (value: string) => fireEvent.change(box(), { target: { value } })
const settle = (outcome: SessionInputOutcome, at = sends.length - 1) => act(async () => sends[at].settle(outcome))

// jsdom has no matchMedia; each test says what kind of pointer the device has.
function pointer(fine: boolean) {
  vi.stubGlobal('matchMedia', (query: string) => ({ matches: fine && query === '(pointer: fine)', media: query, addEventListener: () => {}, removeEventListener: () => {} }))
}

beforeEach(() => {
  sends.length = 0
  pointer(false)
})
afterEach(() => vi.unstubAllGlobals())

describe('AgentMessageBox', () => {
  it('is a box named for the agent, styled like the answer box', () => {
    render(<Host variant="docked" />)
    expect(box()).toHaveAttribute('placeholder', 'Message han…')
    expect(box().className).toContain('text-base')
    expect(box().className).toContain('sm:text-sm')
    expect(box().className).toContain('min-h-[44px]')
    expect(box().className).toContain('w-full')
  })

  it('docked: Send appears beneath the box once there is text, full width', () => {
    render(<Host variant="docked" />)
    expect(sendButton()).toBeNull()
    type('   ')
    expect(sendButton()).toBeNull()
    type('hello')
    expect(sendButton()).toBeEnabled()
    expect(sendButton()!.className).toContain('w-full')
    expect(box().parentElement!.className).toContain('flex-col')
  })

  it('inline: Send sits beside the box and is disabled until there is text', () => {
    render(<Host />)
    expect(box().parentElement!.className).toContain('flex-row')
    expect(sendButton()).toBeDisabled()
    type('hello')
    expect(sendButton()).toBeEnabled()
  })

  it('sends the trimmed text once, clears the box and says nothing', async () => {
    render(<Host variant="docked" />)
    type('  Reply with KIWI\nand nothing else  ')
    fireEvent.click(sendButton()!)
    expect(sends).toHaveLength(1)
    expect(sends[0]).toMatchObject({ agent: 'han', text: 'Reply with KIWI\nand nothing else' })
    // While it is on its way: no second send, and the box keeps the keyboard.
    expect(sendButton()).toBeDisabled()
    expect(box()).not.toBeDisabled()
    expect(box()).toHaveAttribute('readonly')
    fireEvent.submit(box().closest('form')!)
    expect(sends).toHaveLength(1)
    await settle(OK)
    expect(box().value).toBe('')
    expect(screen.getByTestId('draft').textContent).toBe('')
    expect(sendButton()).toBeNull()
    expect(screen.getByRole('status').textContent).toBe('')
    expect(box()).not.toHaveAttribute('readonly')
  })

  it('a failure keeps the text and says why in plain words; the next send clears the line', async () => {
    render(<Host variant="docked" />)
    type('hello')
    fireEvent.click(sendButton()!)
    await settle(DIALOG)
    expect(box().value).toBe('hello')
    expect(screen.getByRole('status').textContent).toBe('han has a dialog open in its terminal. Answer it first.')
    expect(screen.getByRole('status').className).toContain('text-warning')
    expect(sendButton()).toBeEnabled()
    fireEvent.click(sendButton()!)
    expect(screen.getByRole('status').textContent).toBe('')
    await settle(TOO_OLD)
    expect(screen.getByRole('status').textContent).toBe('han needs an update before it can take messages.')
    expect(screen.getByRole('status').className).toContain('text-danger')
    expect(box().value).toBe('hello')
  })

  it('refuses text over 4000 bytes, counted as the server counts it', () => {
    render(<Host variant="docked" />)
    type('a'.repeat(4000))
    expect(screen.queryByText('That is too long to send.')).toBeNull()
    expect(sendButton()).toBeEnabled()
    type('é'.repeat(2001))
    expect(screen.getByText('That is too long to send.')).toBeInTheDocument()
    expect(sendButton()).toBeDisabled()
    fireEvent.submit(box().closest('form')!)
    expect(sends).toHaveLength(0)
  })

  it('on a phone Enter is a new line, never a send', () => {
    pointer(false)
    render(<Host variant="docked" />)
    type('hello')
    const notPrevented = fireEvent.keyDown(box(), { key: 'Enter' })
    expect(notPrevented).toBe(true)
    expect(sends).toHaveLength(0)
  })

  it('with a keyboard and mouse Enter sends and Shift+Enter is a new line', () => {
    pointer(true)
    render(<Host />)
    type('hello')
    expect(fireEvent.keyDown(box(), { key: 'Enter', shiftKey: true })).toBe(true)
    expect(sends).toHaveLength(0)
    // Never while an input method is composing.
    expect(fireEvent.keyDown(box(), { key: 'Enter', isComposing: true })).toBe(true)
    expect(sends).toHaveLength(0)
    expect(fireEvent.keyDown(box(), { key: 'Enter' })).toBe(false)
    expect(sends).toHaveLength(1)
    expect(sends[0].text).toBe('hello')
  })

  it('Enter on an empty box sends nothing', () => {
    pointer(true)
    render(<Host />)
    fireEvent.keyDown(box(), { key: 'Enter' })
    expect(sends).toHaveLength(0)
  })

  it('grows with the text and goes back to one row when cleared', async () => {
    render(<Host variant="docked" />)
    Object.defineProperty(box(), 'scrollHeight', { configurable: true, value: 120 })
    type('one\ntwo\nthree')
    expect(box().style.height).toBe('122px')
    fireEvent.click(sendButton()!)
    await settle(OK)
    expect(box().style.height).toBe('auto')
  })

  it('shows the draft the page hands it', () => {
    render(<Host variant="docked" initial="half typed" />)
    expect(box().value).toBe('half typed')
    expect(sendButton()).toBeEnabled()
  })
})
