import { beforeEach, describe, expect, it, vi } from 'vitest'
import { act, fireEvent, render, screen, within } from '@testing-library/react'
import type { SessionInputOutcome } from '../lib/sessionInput'

// Each key is held until the test settles it.
const sends: { agent: string; key: string; settle: (o: SessionInputOutcome) => void }[] = []
vi.mock('../hooks/useSessionInput', () => ({
  useSendAgentKey: (agent: string) => (key: string) =>
    new Promise<SessionInputOutcome>((settle) => {
      sends.push({ agent, key, settle })
    }),
}))

import { TerminalKeys } from './TerminalKeys'

const OK: SessionInputOutcome = { kind: 'ok', message: '' }
const BUSY: SessionInputOutcome = { kind: 'warning', message: 'Something else is typing into han. Try again in a moment.' }
const TOO_OLD: SessionInputOutcome = { kind: 'error', message: 'han needs an update before it can take keys from here.' }

const group = () => screen.getByRole('group', { name: 'Terminal keys' })
const keys = () => within(group()).getAllByRole('button') as HTMLButtonElement[]
const key = (name: string) => within(group()).getByRole('button', { name }) as HTMLButtonElement
const settle = (outcome: SessionInputOutcome, at = sends.length - 1) => act(async () => sends[at].settle(outcome))

beforeEach(() => {
  sends.length = 0
})

describe('TerminalKeys', () => {
  it('is a labelled row of seven real buttons in order, each named for a screen reader and tall enough to tap', () => {
    render(<TerminalKeys agentName="han" />)
    expect(screen.getByText('Terminal keys')).toBeInTheDocument()
    expect(keys().map((b) => b.textContent)).toEqual(['↑', '↓', '⏎', 'esc', '1', '2', '3'])
    expect(keys().map((b) => b.getAttribute('aria-label'))).toEqual(['Up', 'Down', 'Enter', 'Escape', '1', '2', '3'])
    for (const b of keys()) {
      expect(b.tagName).toBe('BUTTON')
      expect(b).toHaveAttribute('type', 'button')
      expect(b.className).toContain('min-h-[44px]')
      // A pressed look while the finger is down.
      expect(b.className).toContain('active:')
      expect(b).toBeEnabled()
    }
    // No text can be typed here, and nothing is said before a key is pressed.
    expect(screen.queryByRole('textbox')).not.toBeInTheDocument()
    expect(screen.getByRole('status')).toBeEmptyDOMElement()
  })

  it.each<[string, string]>([
    ['Up', 'up'],
    ['Down', 'down'],
    ['Enter', 'enter'],
    ['Escape', 'escape'],
    ['1', '1'],
    ['2', '2'],
    ['3', '3'],
  ])('%s sends exactly the key "%s" to this agent, once', async (name, sent) => {
    render(<TerminalKeys agentName="han" />)
    fireEvent.click(key(name))
    expect(sends.map((s) => [s.agent, s.key])).toEqual([['han', sent]])
    await settle(OK)
  })

  it('disables every key while one is on its way, shows which, and takes no second tap', async () => {
    render(<TerminalKeys agentName="han" />)
    fireEvent.click(key('Down'))
    for (const b of keys()) expect(b).toBeDisabled()
    expect(key('Down')).toHaveAttribute('data-pressed', 'true')
    expect(key('Down')).toHaveAttribute('aria-busy', 'true')
    expect(key('Enter')).not.toHaveAttribute('data-pressed')
    fireEvent.click(key('Enter'))
    fireEvent.click(key('Down'))
    expect(sends).toHaveLength(1)
    await settle(OK)
    for (const b of keys()) expect(b).toBeEnabled()
    expect(key('Down')).not.toHaveAttribute('data-pressed')
    // The next key goes out on its own.
    fireEvent.click(key('Enter'))
    expect(sends.map((s) => s.key)).toEqual(['down', 'enter'])
    await settle(OK)
  })

  it('says nothing when a key went through', async () => {
    render(<TerminalKeys agentName="han" />)
    fireEvent.click(key('Enter'))
    await settle(OK)
    expect(screen.getByRole('status')).toBeEmptyDOMElement()
  })

  it('says why in one line when a key did not go through, and clears it at the next press', async () => {
    render(<TerminalKeys agentName="han" />)
    fireEvent.click(key('Enter'))
    await settle(BUSY)
    expect(screen.getByRole('status')).toHaveTextContent('Something else is typing into han. Try again in a moment.')
    expect(screen.getByRole('status').className).toContain('text-warning')
    for (const b of keys()) expect(b).toBeEnabled()
    fireEvent.click(key('Enter'))
    expect(screen.getByRole('status')).toBeEmptyDOMElement()
    await settle(TOO_OLD)
    expect(screen.getByRole('status')).toHaveTextContent('han needs an update before it can take keys from here.')
    expect(screen.getByRole('status').className).toContain('text-danger')
  })
})
