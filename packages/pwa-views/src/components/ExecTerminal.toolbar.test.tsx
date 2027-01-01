import { afterEach, beforeEach, describe, expect, it, vi } from 'vitest'
import { render, screen } from '@testing-library/react'

// The toolbar only: xterm and the socket are stubbed, nothing is attached.
vi.mock('@xterm/xterm', () => ({
  Terminal: class {
    cols = 80
    rows = 24
    loadAddon() {}
    open() {}
    focus() {}
    dispose() {}
    attachCustomKeyEventHandler() {}
    onData() { return { dispose() {} } }
  },
}))
vi.mock('@xterm/addon-fit', () => ({ FitAddon: class { fit() {} } }))
vi.mock('@xterm/addon-search', () => ({ SearchAddon: class {} }))
vi.mock('@xterm/addon-unicode-graphemes', () => ({ UnicodeGraphemesAddon: class {} }))
vi.mock('@xterm/addon-web-links', () => ({ WebLinksAddon: class {} }))
vi.mock('@xterm/xterm/css/xterm.css', () => ({}))
vi.mock('../lib/cluster-context', () => ({ useCluster: () => ({ id: 'c', baseURL: '', apiKey: '' }) }))
vi.mock('../lib/api', () => ({
  createApiClient: () => ({ execWebSocket: () => ({ readyState: 0, send() {}, close() {} }) }),
}))

import { ExecTerminal } from './ExecTerminal'

beforeEach(() => {
  vi.stubGlobal('matchMedia', vi.fn(() => ({ matches: false, addEventListener() {}, removeEventListener() {} })))
  vi.stubGlobal('ResizeObserver', class { observe() {} unobserve() {} disconnect() {} })
})
afterEach(() => vi.unstubAllGlobals())

describe('ExecTerminal toolbar', () => {
  it('has search and copy, and paste in an interactive session', () => {
    const { unmount } = render(<ExecTerminal kind="agent" name="lando" mode="attach" />)
    expect(screen.getByRole('button', { name: 'Search terminal' })).toBeInTheDocument()
    expect(screen.getByRole('button', { name: 'Copy selection' })).toBeInTheDocument()
    expect(screen.queryByRole('button', { name: 'Paste' })).not.toBeInTheDocument()
    expect(screen.getByTestId('terminal-toolbar').className).toContain('min-h-10')
    unmount()

    render(<ExecTerminal kind="agent" name="lando" mode="shell" />)
    expect(screen.getByRole('button', { name: 'Paste' })).toBeInTheDocument()
  })

  it('keeps only the connection state, on a shorter row, with hideTools (the phone agent screen)', () => {
    render(<ExecTerminal kind="agent" name="lando" mode="attach" hideTools />)
    const toolbar = screen.getByTestId('terminal-toolbar')
    expect(toolbar).toHaveTextContent('connecting')
    expect(toolbar.className).toContain('min-h-7')
    expect(toolbar.querySelectorAll('button')).toHaveLength(0)
    expect(screen.queryByRole('button', { name: 'Search terminal' })).not.toBeInTheDocument()
    expect(screen.queryByRole('button', { name: 'Copy selection' })).not.toBeInTheDocument()
    expect(screen.queryByRole('button', { name: 'Paste' })).not.toBeInTheDocument()
  })
})
