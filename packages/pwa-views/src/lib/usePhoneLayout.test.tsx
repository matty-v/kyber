import { afterEach, describe, expect, it, vi } from 'vitest'
import { act, render, screen } from '@testing-library/react'
import { PHONE_LAYOUT_QUERY, usePhoneLayout } from './usePhoneLayout'

function Probe() {
  return <output>{usePhoneLayout() ? 'phone' : 'desktop'}</output>
}

afterEach(() => vi.unstubAllGlobals())

describe('usePhoneLayout', () => {
  it('is desktop when the browser has no matchMedia', () => {
    vi.stubGlobal('matchMedia', undefined)
    render(<Probe />)
    expect(screen.getByText('desktop')).toBeInTheDocument()
  })

  it('asks for the width below sm and follows the answer', () => {
    const matchMedia = vi.fn((query: string) => ({ matches: query === PHONE_LAYOUT_QUERY }))
    vi.stubGlobal('matchMedia', matchMedia)
    render(<Probe />)
    expect(matchMedia).toHaveBeenCalledWith('(max-width: 639px)')
    expect(screen.getByText('phone')).toBeInTheDocument()
  })

  it('is decided once per mount: a later change of width does not swap the layout', () => {
    let matches = true
    const matchMedia = vi.fn(() => ({ matches }))
    vi.stubGlobal('matchMedia', matchMedia)
    const { rerender } = render(<Probe />)
    matches = false
    act(() => rerender(<Probe />))
    expect(screen.getByText('phone')).toBeInTheDocument()
    expect(matchMedia).toHaveBeenCalledTimes(1)
  })

  it('is desktop when matchMedia throws', () => {
    vi.stubGlobal('matchMedia', () => { throw new Error('unsupported') })
    render(<Probe />)
    expect(screen.getByText('desktop')).toBeInTheDocument()
  })
})
